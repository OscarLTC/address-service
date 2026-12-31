// Package resolver resuelve una dirección normalizada a una coordenada con su nivel
// de precisión y una decisión por riesgo. Trabaja solo en memoria, sobre un snapshot
// inmutable: no hace llamadas de red ni a la base de datos por request.
//
// v0: el puntaje de confianza no está calibrado; sirve para ordenar candidatos y
// decidir, no como probabilidad (docs/plan.md, Apéndice C).
package resolver

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"addrsvc/internal/geo"
	"addrsvc/internal/normalizer"
	"addrsvc/internal/snapshot"
	"addrsvc/internal/txt"
)

// Niveles de precisión, de más fino a más grueso.
const (
	AddressPoint        = "ADDRESS_POINT"
	SegmentInterpolated = "SEGMENT_INTERPOLATED"
	Street              = "STREET"
	Zone                = "ZONE"
	District            = "DISTRICT"
)

// Decisiones internas (Apéndice C).
const (
	AutoAccept    = "AUTO_ACCEPT"
	AcceptFlagged = "ACCEPT_FLAGGED"
	Review        = "REVIEW"
	Reject        = "REJECT"
)

// Result es la respuesta del resolver.
type Result struct {
	Status         string   `json:"status"` // RESOLVED | REVIEW_REQUIRED | UNRESOLVED | OUT_OF_SCOPE
	Decision       string   `json:"decision"`
	Ubigeo         string   `json:"ubigeo,omitempty"`
	StreetID       int      `json:"street_id,omitempty"`
	Canonical      string   `json:"canonical_address,omitempty"`
	Location       *Point   `json:"location,omitempty"`
	PrecisionLevel string   `json:"precision_level,omitempty"`
	Score          float64  `json:"score"`
	ResolutionType string   `json:"resolution_type,omitempty"`
	Flags          []string `json:"flags"`
	// Source dice de dónde sale la coordenada: CATASTRO_MUNICIPAL, GPS_ENTREGA,
	// GPS_ENTREGA_CONFIRMADO, GPS_ENTREGA_PLATA, OPERADOR u OSM (puntos de dirección), LOTE_COFOPRI (centro del lote de una
	// dirección de manzana y lote), MIXED si se interpoló entre fuentes,
	// BLOCK_MODEL, STREET, AREA o DISTRICT.
	Source string `json:"source,omitempty"`
	// LocationConfidence es la probabilidad de que la coordenada caiga dentro del
	// umbral de su precisión, medida contra el GPS de entrega (locationConfidence).
	// Score es la confianza en la calle; son cosas distintas.
	LocationConfidence float64           `json:"location_confidence"`
	Candidates         []Candidate       `json:"candidates,omitempty"`
	Normalized         normalizer.Result `json:"normalized"`
	Reason             string            `json:"reason,omitempty"`
}

// Point es una coordenada en la respuesta.
type Point struct {
	Lat float64 `json:"lat"`
	Lng float64 `json:"lng"`
}

// Candidate es una calle candidata con su puntaje.
type Candidate struct {
	StreetID int     `json:"street_id"`
	Name     string  `json:"name"`
	Score    float64 `json:"score"`
	Match    string  `json:"match"`
}

type districtIndex struct {
	byKey   map[string][]*snapshot.Street
	byAlias map[string][]*snapshot.Street
	// byOtherName son los nombres de OSM que no son una variante del canónico.
	byOtherName map[string][]*snapshot.Street
	byPhon      map[string][]*snapshot.Street
	// byJoined indexa el nombre sin espacios ("MONTEVERDE" por "MONTE VERDE").
	byJoined map[string][]*snapshot.Street
	byToken     map[string][]*snapshot.Street
	areas       map[string]*snapshot.Area
	// all son las calles del distrito, para la búsqueda con errores de tipeo.
	all []*snapshot.Street
}

// Resolver es seguro para uso concurrente: no muta estado después de New.
type Resolver struct {
	norm      *normalizer.Normalizer
	snap      *snapshot.Snapshot
	districts map[string]*districtIndex
	centroids map[string]geo.Point
	verified  map[string]*snapshot.Verified
	hints     map[*snapshot.Street][]snapshot.Anchor
	byID      map[int]*snapshot.Street
	// certified son los distritos donde se acepta sin revisión (nil: todos).
	certified map[string]bool
	// directions cuenta, por nombre sin la dirección cardinal, cuántas variantes
	// hay en la ciudad ("ANGAMOS" -> ESTE y OESTE: 2).
	directions map[string]int
	// lots son las capas de lotes con manzana y lote, por distrito (lots.go).
	lots map[string]*lotIndex
}

// SetCertified limita la aceptación sin revisión a esos distritos (nil: todos).
// Se llama una vez, antes de usar el resolver.
func (r *Resolver) SetCertified(codes map[string]bool) { r.certified = codes }

// LoadCertified lee data/config/certified_districts.json. Sin archivo devuelve
// nil: sin restricción.
func LoadCertified(path string) (map[string]bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var f struct {
		Districts map[string]json.RawMessage `json:"districts"`
	}
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	out := map[string]bool{}
	for code := range f.Districts {
		out[code] = true
	}
	return out, nil
}

var cardinal = map[string]bool{"ESTE": true, "OESTE": true, "NORTE": true, "SUR": true}

// splitDirection separa la dirección cardinal final de una clave.
func splitDirection(key string) (base, dir string) {
	if i := strings.LastIndex(key, " "); i > 0 && cardinal[key[i+1:]] {
		return key[:i], key[i+1:]
	}
	return key, ""
}

// New indexa el snapshot. centroids da un punto representativo por distrito.
func New(norm *normalizer.Normalizer, snap *snapshot.Snapshot, centroids map[string]geo.Point) *Resolver {
	r := &Resolver{norm: norm, snap: snap, districts: map[string]*districtIndex{}, centroids: centroids, verified: map[string]*snapshot.Verified{}}
	for i := range snap.Verified {
		v := &snap.Verified[i]
		r.verified[v.KeyHash] = v
	}
	r.directions = map[string]int{}
	seenDir := map[string]bool{}
	for i := range snap.Streets {
		if base, dir := splitDirection(snap.Streets[i].Key); dir != "" && !seenDir[base+"|"+dir] {
			seenDir[base+"|"+dir] = true
			r.directions[base]++
		}
	}
	idx := func(u string) *districtIndex {
		d := r.districts[u]
		if d == nil {
			d = &districtIndex{byKey: map[string][]*snapshot.Street{}, byAlias: map[string][]*snapshot.Street{}, byOtherName: map[string][]*snapshot.Street{}, byPhon: map[string][]*snapshot.Street{}, byJoined: map[string][]*snapshot.Street{},
				byToken: map[string][]*snapshot.Street{}, areas: map[string]*snapshot.Area{}}
			r.districts[u] = d
		}
		return d
	}
	r.byID = make(map[int]*snapshot.Street, len(snap.Streets))
	for i := range snap.Streets {
		s := &snap.Streets[i]
		r.byID[s.ID] = s
		d := idx(s.Ubigeo)
		d.byKey[s.Key] = append(d.byKey[s.Key], s)
		for _, a := range s.Promoted {
			d.byAlias[a] = append(d.byAlias[a], s)
		}
		for _, a := range s.Aliases {
			if sameName(a, s.Key) {
				d.byAlias[a] = append(d.byAlias[a], s)
			} else {
				d.byOtherName[a] = append(d.byOtherName[a], s)
			}
		}
		d.byPhon[s.Phonetic] = append(d.byPhon[s.Phonetic], s)
		if j := strings.ReplaceAll(s.Key, " ", ""); len(j) >= 6 {
			d.byJoined[j] = append(d.byJoined[j], s)
		}
		d.all = append(d.all, s)
		for _, t := range strings.Fields(s.Key) {
			if len(t) >= 3 && !stopword[t] {
				d.byToken[t] = append(d.byToken[t], s)
			}
		}
	}
	for i := range snap.Areas {
		a := &snap.Areas[i]
		idx(a.Ubigeo).areas[a.Key] = a
	}
	r.hints = ParallelHints(snap.Streets)
	r.lots = buildLotIndexes(snap)
	return r
}

var stopword = map[string]bool{"LOS": true, "LAS": true, "DEL": true, "SAN": true, "SANTA": true}

// Version identifica el snapshot cargado.
func (r *Resolver) Version() string { return r.snap.Version }

// Geocode normaliza y resuelve una dirección.
func (r *Resolver) Geocode(req normalizer.Request) Result {
	res, _ := r.GeocodeTimed(req)
	return res
}

// Stages son los tiempos de cada etapa de una resolución.
type Stages struct {
	Normalize time.Duration // texto a componentes
	Resolve   time.Duration // componentes a calle y coordenada
}

// GeocodeTimed resuelve y mide cada etapa en la misma llamada.
func (r *Resolver) GeocodeTimed(req normalizer.Request) (Result, Stages) {
	t0 := time.Now()
	n := r.norm.Normalize(req)
	t1 := time.Now()
	res := r.resolve(req, n)
	return res, Stages{Normalize: t1.Sub(t0), Resolve: time.Since(t1)}
}

func (r *Resolver) resolve(req normalizer.Request, n normalizer.Result) (res Result) {
	res = Result{Normalized: n, Ubigeo: n.Location.Ubigeo, Flags: append([]string{}, n.Flags...)}
	c := n.Components

	defer func() {
		// Fuera de un distrito certificado solo se acepta lo ya verificado: la
		// dirección misma o una puerta donde ya se entregó (GPS oro, o GPS que la
		// numeración de su calle confirma) o que marcó un operador. Fuera de
		// Miraflores esas puertas acertaron 105 de 105 (35 oro y 70 confirmadas).
		exactKnown := res.PrecisionLevel == AddressPoint && (res.Source == "GPS_ENTREGA" || res.Source == "GPS_ENTREGA_CONFIRMADO" || res.Source == "OPERADOR") &&
			!hasFlag(res.Flags, "WIDE_INTERPOLATION")
		if r.certified != nil && (res.Decision == AutoAccept || res.Decision == AcceptFlagged) &&
			res.ResolutionType != "VERIFIED" && !exactKnown && !r.certified[res.Ubigeo] {
			res.Decision, res.Status = Review, "REVIEW_REQUIRED"
			res.Flags = append(res.Flags, "DISTRICT_NOT_CERTIFIED")
		}
		if res.Location != nil {
			res.LocationConfidence = locationConfidence(res.PrecisionLevel, res.Source,
				hasFlag(res.Flags, "WIDE_INTERPOLATION") || hasFlag(res.Flags, "LONG_STREET_WITHOUT_ANCHOR"))
		}
	}()
	if len(req.Scope) > 0 && n.Location.Ubigeo != "" && !inScope(n.Location.Ubigeo, req.Scope) {
		res.Status, res.Decision, res.Reason = "OUT_OF_SCOPE", Reject, "fuera del alcance de la solicitud"
		res.Flags = append(res.Flags, "OUTSIDE_REQUEST_SCOPE")
		return res
	}
	switch {
	case hasFlag(n.Flags, "FOREIGN_COUNTRY"):
		res.Status, res.Decision, res.Reason = "OUT_OF_SCOPE", Reject, "dirección de otro país"
		return res
	case n.Location.Ubigeo == "":
		res.Status, res.Decision, res.Reason = "REVIEW_REQUIRED", Review, "sin distrito"
		return res
	case !n.Location.InScope:
		res.Status, res.Decision, res.Reason = "OUT_OF_SCOPE", Reject, "fuera de las zonas activas"
		return res
	}
	d := r.districts[n.Location.Ubigeo]

	// Dirección ya verificada por un operador o por GPS de entrega: es la respuesta.
	if v := r.verified[snapshot.AddressKeyHash(n.MatchKey, n.Location.Ubigeo)]; v != nil && n.MatchKey != "" {
		res.Location, res.PrecisionLevel, res.ResolutionType = toPoint(v.Point), AddressPoint, "VERIFIED"
		res.Source = "OPERADOR"
		if v.Method == "gps_entrega" {
			res.Source = "GPS_ENTREGA"
		}
		res.Score, res.Decision, res.Status = 1, AutoAccept, "RESOLVED"
		res.Canonical = n.Normalized
		res.Flags = append(res.Flags, "VERIFIED_"+strings.ToUpper(v.Method))
		return res
	}

	// Manzana y lote, sin número de puerta: si una capa de lotes tiene ese lote en
	// el pueblo que nombra el texto, su centro ubica la dirección mejor que la calle
	// o el centro de la urbanización. Va con marca: acierta el 82 % a 50 m.
	if c.Number == "" {
		if p, s, how, ok := r.locateLot(n.Location.Ubigeo, c); ok {
			res.Location, res.PrecisionLevel, res.ResolutionType = toPoint(p), AddressPoint, "LOT_MATCH"
			res.Source = "LOTE_COFOPRI"
			res.Score = 0.8
			res.Canonical = s.Name + " Mz " + c.Block + " Lt " + c.Lot
			res.Flags = append(res.Flags, how)
			res.Decision = AcceptFlagged
			res.Status = statusOf(res.Decision)
			return res
		}
	}

	if c.StreetName != "" && d != nil {
		cands := r.candidates(d, c.StreetType, c.StreetName)
		if len(cands) > 0 {
			// La urbanización de la dirección, si está en el índice, ubica la calle.
			var near *geo.Point
			if a := d.areas[areaKey(c.Urbanization)]; a != nil && c.Urbanization != "" {
				near = &a.Point
			}
			best, loc, ambiguous, how := pick(cands, c.Number, near, r.hints, onlyTitles(c.StreetName))
			// "Av. Angamos 700": la calle existe como Este y como Oeste. Si el
			// cliente mandó el distrito, el número en ese distrito decide (con
			// marca); si el distrito sale solo del texto, se pregunta.
			if base, dir := splitDirection(best.street.Key); dir != "" && r.directions[base] > 1 {
				if _, written := splitDirection(txt.Key(c.StreetName)); written == "" {
					if n.Location.Source == "FIELD" || n.Location.Source == "UBIGEO" {
						res.Flags = append(res.Flags, "DIRECTION_INFERRED")
					} else {
						res.Flags = append(res.Flags, "DIRECTION_MISSING")
						ambiguous = true
					}
				}
			}
			res.StreetID, res.Score, res.ResolutionType = best.street.ID, best.score, best.match
			res.Canonical = strings.TrimSpace(best.street.Type + " " + best.street.Name)
			for i, cd := range cands {
				if i == 4 {
					break
				}
				res.Candidates = append(res.Candidates, Candidate{StreetID: cd.street.ID, Name: strings.TrimSpace(cd.street.Type + " " + cd.street.Name), Score: round(cd.score), Match: cd.match})
			}
			res.Location, res.PrecisionLevel = toPoint(loc.point), loc.precision
			res.Source = loc.source
			switch {
			case res.Source != "":
			case loc.note == "BLOCK_RANGE" || loc.note == "BLOCK_SEQUENCE_FAR" || loc.note == "PARALLEL_BLOCKS":
				res.Source = "BLOCK_MODEL"
			default:
				res.Source = "STREET"
			}
			if c.Number != "" && c.Number != "S/N" {
				res.Canonical += " " + c.Number
			}
			if how != "" {
				res.Flags = append(res.Flags, how)
			}
			if ambiguous {
				res.Flags = append(res.Flags, "AMBIGUOUS_STREET")
			}
			switch {
			case loc.note != "":
				res.Flags = append(res.Flags, loc.note)
			case !loc.tight && (loc.precision == AddressPoint || loc.precision == SegmentInterpolated):
				res.Flags = append(res.Flags, "WIDE_INTERPOLATION")
			case !loc.tight && loc.precision == Street:
				res.Flags = append(res.Flags, "LONG_STREET_WITHOUT_ANCHOR")
			}
			res.Decision = decide(best, loc, ambiguous, n.Flags)
			res.Status = statusOf(res.Decision)
			return res
		}
		res.Flags = append(res.Flags, "STREET_NOT_FOUND")
	}

	if c.Urbanization != "" && d != nil {
		if a := d.areas[areaKey(c.Urbanization)]; a != nil {
			res.Location, res.PrecisionLevel, res.ResolutionType = toPoint(a.Point), Zone, "AREA_MATCH"
			res.Source = "AREA"
			res.Score = 0.7
			res.Decision = AcceptFlagged
			if c.StreetName != "" { // la calle no se encontró: la zona sola no basta
				res.Decision = Review
			}
			res.Status = statusOf(res.Decision)
			return res
		}
	}

	if p, ok := r.centroids[n.Location.Ubigeo]; ok {
		res.Location, res.PrecisionLevel, res.ResolutionType, res.Source = toPoint(p), District, "DISTRICT_CENTROID", "DISTRICT"
	}
	res.Decision, res.Status, res.Reason = Review, "REVIEW_REQUIRED", "sin calle ni zona en el índice"
	return res
}

type candidate struct {
	street *snapshot.Street
	score  float64
	match  string
}

// candidates busca la calle en el distrito: exacto, fonético y aproximado por tokens.
func (r *Resolver) candidates(d *districtIndex, typ, name string) []candidate {
	key, phon := txt.Key(name), txt.Phonetic(name)
	best := map[*snapshot.Street]candidate{}
	add := func(s *snapshot.Street, score float64, match string) {
		if typ != "" && s.Type != "" && s.Type != typ {
			score -= 0.08 // el tipo escrito no coincide (Av. frente a Jr.)
		}
		if cur, ok := best[s]; !ok || score > cur.score {
			best[s] = candidate{s, score, match}
		}
	}
	for _, s := range d.byKey[key] {
		add(s, 1.0, "EXACT")
	}
	// "Dos de Mayo" y "2 de Mayo" son el mismo nombre.
	if alt := numeralKey(key); alt != key {
		for _, s := range d.byKey[alt] {
			add(s, 1.0, "EXACT")
		}
	}
	// Alias promovido por operadores, o grafía de OSM del mismo nombre: tan
	// confiable como el nombre canónico.
	for _, s := range d.byAlias[key] {
		add(s, 0.995, "ALIAS")
	}
	// Otro nombre de OSM (en general old_name): los nombres viejos se reusan en
	// otras calles del distrito. Contra el GPS de entrega fallaban la mitad de las
	// veces, a cientos de metros o kilómetros: va a revisión.
	for _, s := range d.byOtherName[key] {
		add(s, otherNameScore, "OSM_OTHER_NAME")
	}
	for _, s := range d.byPhon[phon] {
		add(s, 0.93, "PHONETIC")
	}
	if len(best) == 0 {
		// Las mismas letras con los espacios en otro sitio: "MONTEVERDE" por "MONTE
		// VERDE", o el tipo de vía pegado al nombre ("CALLEMONTEVERDE").
		joined := strings.ReplaceAll(key, " ", "")
		for _, s := range d.byJoined[joined] {
			add(s, joinedScore, "JOINED")
		}
		if typ == "" && len(best) == 0 {
			for _, p := range gluedTypes {
				if rest, ok := strings.CutPrefix(joined, p); ok {
					for _, s := range d.byJoined[rest] {
						add(s, joinedScore-0.03, "JOINED")
					}
				}
			}
		}
	}
	if len(best) == 0 {
		words := strings.Fields(key)
		seen := map[*snapshot.Street]bool{}
		for _, t := range words {
			for _, s := range d.byToken[t] {
				if seen[s] {
					continue
				}
				seen[s] = true
				// El nombre de uso común es parte del oficial ("Larco" por "José
				// Larco") o al revés.
				if own := strings.Fields(s.Key); subset(words, own) || subset(own, words) {
					add(s, partialScore, "PARTIAL")
				}
				if sim := similarity(key, s.Key); sim >= 0.82 {
					add(s, 0.9*sim, "FUZZY")
				}
				// "MAUNEL TOVAR": comparte "TOVAR" y la otra palabra tiene un error de
				// tipeo. La similitud de la clave entera la dejaba por debajo de 0.8.
				if edits, ok := typoMatch(key, s.Key); ok {
					add(s, typoScore-0.01*float64(edits), "TYPO")
				}
			}
		}
	}
	if len(best) == 0 {
		// Iniciales y palabras recortadas: "RAMIRO C QUISPE", "CIRCUNV DEL BOSQUE".
		for _, s := range d.all {
			if abbreviated(key, s.Key) {
				add(s, abbrevScore, "ABBREVIATED")
			}
		}
	}
	if len(best) == 0 {
		// Error de tipeo en una palabra ("LACRO" por "LARCO", "ALCANFRES"): no
		// comparte ninguna palabra exacta con la calle, así que se compara palabra
		// por palabra con todas las calles del distrito.
		for _, s := range d.all {
			if edits, ok := typoMatch(key, s.Key); ok {
				add(s, typoScore-0.01*float64(edits), "TYPO")
			}
		}
	}
	out := make([]candidate, 0, len(best))
	for _, c := range best {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].score != out[j].score {
			return out[i].score > out[j].score
		}
		if len(out[i].street.Anchors) != len(out[j].street.Anchors) {
			return len(out[i].street.Anchors) > len(out[j].street.Anchors)
		}
		// Desempate estable: sin esto el orden dependía del recorrido del mapa y la
		// misma dirección podía dar respuestas distintas en dos llamadas.
		return out[i].street.ID < out[j].street.ID
	})
	return out
}

func inScope(ubigeo string, scope []string) bool {
	for _, s := range scope {
		if s = strings.TrimSpace(s); s != "" && strings.HasPrefix(ubigeo, s) {
			return true
		}
	}
	return false
}

// locationConfidence es la proporción de coordenadas que cayeron dentro del umbral
// de su precisión, por precisión y fuente, en la validación cruzada contra el GPS de
// entrega oro de Lima (2,004 direcciones, 2026-12-12). Redondeada hacia abajo; las
// combinaciones con pocas filas toman el valor de la más parecida.
func locationConfidence(precision, source string, wide bool) float64 {
	switch precision {
	case AddressPoint:
		switch {
		case source == "CATASTRO_MUNICIPAL" || source == "GPS_ENTREGA" || source == "GPS_ENTREGA_CONFIRMADO" || source == "OPERADOR":
			return 0.99 // catastro 99.5 % (441), GPS 99.1 % (111), GPS confirmado 100 % (70)
		case source == "LOTE_COFOPRI":
			return 0.82 // 82 % a 50 m en trece distritos (410): sector y grupo 88 %, nombre del pueblo 80 %
		case wide:
			return 0.5 // OSM con el mismo número repetido lejos: 40 % (5)
		default:
			return 0.92 // OSM 92.2 % (90)
		}
	case SegmentInterpolated:
		switch {
		case source == "BLOCK_MODEL":
			return 0.6 // 60.7 % (219)
		case !wide:
			return 0.88 // catastro 88.9 %, OSM 90 %, mixta 85.7 %
		case source == "GPS_ENTREGA":
			return 0.9 // 90.3 % (31)
		default:
			return 0.72 // catastro 72.2 %, OSM 74.2 %, mixta 79.1 %
		}
	case Street:
		switch {
		case source == "BLOCK_MODEL":
			return 0.72 // 72.0 % (236)
		case wide:
			return 0.32 // 32.7 % (220)
		default:
			return 0.56 // 56.1 % (239)
		}
	case Zone:
		return 0.6 // 62.5 % (8)
	}
	return 0
}

func hasFlag(flags []string, f string) bool {
	for _, x := range flags {
		if x == f {
			return true
		}
	}
	return false
}

// numerals son los números que aparecen escritos en letras en nombres de calles
// (fechas: "Dos de Mayo", "Veintiocho de Julio").
var numerals = map[string]string{"UNO": "1", "PRIMERO": "1", "DOS": "2", "TRES": "3", "CUATRO": "4", "CINCO": "5", "SEIS": "6",
	"SIETE": "7", "OCHO": "8", "NUEVE": "9", "DIEZ": "10", "ONCE": "11", "DOCE": "12", "TRECE": "13", "CATORCE": "14",
	"QUINCE": "15", "DIECISEIS": "16", "DIECISIETE": "17", "DIECIOCHO": "18", "DIECINUEVE": "19", "VEINTE": "20",
	"VEINTIUNO": "21", "VEINTIDOS": "22", "VEINTITRES": "23", "VEINTICUATRO": "24", "VEINTICINCO": "25",
	"VEINTISEIS": "26", "VEINTISIETE": "27", "VEINTIOCHO": "28", "VEINTINUEVE": "29", "TREINTA": "30"}

// numeralKey cambia un número escrito en letras al inicio de la clave por cifras,
// solo si le sigue "DE" (una fecha): "DOS DE MAYO" -> "2 DE MAYO".
func numeralKey(key string) string {
	w := strings.Fields(key)
	if len(w) >= 3 && w[1] == "DE" {
		if d, ok := numerals[w[0]]; ok {
			w[0] = d
			return strings.Join(w, " ")
		}
	}
	return key
}

// titleWords son títulos que no identifican una calle por sí solos.
var titleWords = map[string]bool{"GENERAL": true, "CORONEL": true, "MARISCAL": true, "CAPITAN": true, "COMANDANTE": true,
	"TENIENTE": true, "ALMIRANTE": true, "CONTRALMIRANTE": true, "SARGENTO": true, "MAYOR": true, "CABO": true, "DOCTOR": true,
	"INGENIERO": true, "PRESIDENTE": true, "SAN": true, "SANTA": true, "SANTO": true, "MONSENOR": true, "PADRE": true}

// onlyTitles indica si el nombre escrito no tiene más que títulos y conectores.
func onlyTitles(name string) bool {
	for _, w := range strings.Fields(txt.Key(name)) {
		if !titleWords[w] && !typoStop[w] {
			return false
		}
	}
	return true
}

// typoScore es el puntaje de una calle encontrada con errores de tipeo: alcanza para
// aceptar con marca si es la única, nunca para AUTO_ACCEPT.
const typoScore = 0.86

var typoStop = map[string]bool{"DE": true, "DEL": true, "LA": true, "LAS": true, "LOS": true, "EL": true, "Y": true}

// typoMatch indica si cada palabra significativa de query está en name con a lo
// más un error, contando una transposición
// como un error, y devuelve el total de errores. Hace falta al menos un error y
// al menos una palabra de 4 letras.
func typoMatch(query, name string) (int, bool) {
	nw := strings.Fields(name)
	total, long := 0, false
	for _, q := range strings.Fields(query) {
		if typoStop[q] || len(q) < 3 {
			continue
		}
		if len(q) >= 4 {
			long = true
		}
		allowed := 1 // con dos, "BARRANQUILLA" daba "BARRANQUITA"
		bestD := allowed + 1
		for _, w := range nw {
			if d := txt.EditDistance(q, w); d < bestD {
				bestD = d
			}
		}
		if bestD > allowed || (bestD > 0 && len(q) < 4) {
			return 0, false
		}
		total += bestD
	}
	return total, long && total > 0
}

// joinedScore es el puntaje de una calle con las mismas letras y otros espacios, y
// abbrevScore el de una encontrada por iniciales o palabras recortadas: alcanzan
// para aceptar con marca, nunca para AUTO_ACCEPT.
const (
	joinedScore = 0.94
	abbrevScore = 0.87
)

// gluedTypes son los tipos de vía que llegan pegados al nombre.
var gluedTypes = []string{"AVENIDA", "CALLE", "JIRON", "PASAJE", "PSJE", "AV", "JR"}

// abbreviated indica si query es name con palabras recortadas o reducidas a su
// inicial: cada palabra de query, en orden, es igual a una de name o es su inicio
// (una letra, o cuatro o más). Hacen falta dos palabras, al menos una recortada,
// siete letras en común y que a name no le sobre más de una palabra.
func abbreviated(query, name string) bool {
	var nw []string
	for _, w := range strings.Fields(name) {
		if !typoStop[w] {
			nw = append(nw, w)
		}
	}
	j, words, letters, cut := 0, 0, 0, false
	for _, q := range strings.Fields(query) {
		if typoStop[q] {
			continue
		}
		found := false
		for ; j < len(nw) && !found; j++ {
			switch {
			case q == nw[j]:
				found = true
			case (len(q) == 1 || len(q) >= 4) && strings.HasPrefix(nw[j], q):
				found, cut = true, true
			}
		}
		if !found {
			return false
		}
		words++
		letters += len(q)
	}
	return cut && words >= 2 && letters >= 7 && len(nw)-words <= 1
}

// partialScore es el puntaje de una calle cuyo nombre contiene al buscado o está
// contenido en él: alcanza para aceptar con marca, nunca para AUTO_ACCEPT.
const partialScore = 0.88

// otherNameScore es el puntaje de una calle encontrada por otro nombre de OSM: no
// alcanza para aceptar.
const otherNameScore = 0.75

// sameName indica si dos claves son grafías del mismo nombre: las palabras de una
// están en la otra, iguales o con a lo más una letra de diferencia ("DALIAS" y "LOS
// DALIAS", "ALCAFORES" y "ALCANFORES", "ROCA Y BOLOGNA" y "ROCA Y BOLOÑA").
func sameName(a, b string) bool {
	wa, wb := strings.Fields(txt.NoEnye(a)), strings.Fields(txt.NoEnye(b))
	if len(wa) > len(wb) {
		wa, wb = wb, wa
	}
	if len(wa) == 0 {
		return false
	}
	for _, x := range wa {
		found := false
		for _, y := range wb {
			found = found || x == y || (len(x) >= 4 && oneEdit(x, y))
		}
		if !found {
			return false
		}
	}
	return true
}

// oneEdit indica si a y b difieren en a lo más una letra (cambio, inserción o
// borrado).
func oneEdit(a, b string) bool {
	if len(a) > len(b) {
		a, b = b, a
	}
	if len(b)-len(a) > 1 {
		return false
	}
	i := 0
	for i < len(a) && a[i] == b[i] {
		i++
	}
	if len(a) == len(b) {
		return a[i+1:] == b[i+1:]
	}
	return a[i:] == b[i+1:]
}

// subset indica si todas las palabras de a están en b.
func subset(a, b []string) bool {
	for _, x := range a {
		found := false
		for _, y := range b {
			found = found || x == y
		}
		if !found {
			return false
		}
	}
	return len(a) > 0
}

// location es la ubicación de un número sobre una calle.
type location struct {
	point     geo.Point
	precision string
	// tight indica que la ubicación es confiable para aceptar sin revisión: un
	// ancla exacta sin duplicados lejanos, o una interpolación entre anclas cercanas
	// del mismo lado.
	tight bool
	// note es el flag que explica una ubicación estimada sin interpolar.
	note string
	// source es la fuente de las anclas usadas (Result.Source).
	source string
}

// anchorSource traduce el prefijo de Anchor.Ref a la fuente pública.
func anchorSource(ref string) string {
	kind, _, _ := strings.Cut(ref, ":")
	switch kind {
	case "catastro":
		return "CATASTRO_MUNICIPAL"
	case "gps":
		return "GPS_ENTREGA"
	case "gpsp":
		return "GPS_ENTREGA_PLATA"
	case "gpsc":
		return "GPS_ENTREGA_CONFIRMADO" // plata o candidata que la numeración de su calle confirma
	case "manual", "obs":
		return "OPERADOR"
	case "osm":
		return "OSM"
	case "rango":
		return "RANGO_DE_CUADRA" // extremo de cuadra de una capa de rangos (iclfetch -rangos)
	case "lote":
		return "CAPA_DE_LOTES" // capa de lotes no oficial (snapshotbuild -lotes)
	}
	return "OTHER"
}

// maxTightGap es la mayor distancia en números entre las anclas de una interpolación
// confiable (en Lima, ~100 números por cuadra).
const maxTightGap = 40

// pick elige la calle entre los mejores candidatos. Si los mejores son componentes
// homónimas del mismo distrito, desempata la única que tiene anclas para el número
// o, si no, la que queda claramente más cerca de la urbanización (near).
func pick(cands []candidate, number string, near *geo.Point, hints map[*snapshot.Street][]snapshot.Anchor, titlesOnly bool) (candidate, location, bool, string) {
	best := cands[0]
	var top []candidate
	for _, c := range cands {
		if c.score >= best.score-0.05 {
			top = append(top, c)
		}
	}
	loc := locateOnStreet(best.street, number, near, hints[best.street])
	if len(top) == 1 {
		return best, loc, false, ""
	}
	sameName := true
	for _, c := range top {
		sameName = sameName && c.street.Key == best.street.Key
	}
	if !sameName && titlesOnly {
		// "Av. Mariscal 321": un título solo no dice qué calle es.
		return best, loc, true, ""
	}
	if !sameName {
		// Nombres distintos ("Benavides" está en Alfredo Benavides y en Mariscal
		// Benavides): decide el número solo si una sola tiene esa puerta o la
		// encierra con anclas cercanas.
		pickIdx := -1
		for i, c := range top {
			l := locateOnStreet(c.street, number, near, hints[c.street])
			if l.precision == AddressPoint || (l.precision == SegmentInterpolated && l.tight) {
				if pickIdx >= 0 {
					return best, loc, true, ""
				}
				pickIdx = i
				loc = l
			}
		}
		if pickIdx < 0 {
			return best, locateOnStreet(best.street, number, near, hints[best.street]), true, ""
		}
		return top[pickIdx], loc, false, "STREET_BY_NUMBER_COVERAGE"
	}
	var covered []int
	locs := make([]location, len(top))
	for i, c := range top {
		locs[i] = locateOnStreet(c.street, number, near, hints[c.street])
		if locs[i].precision == AddressPoint || locs[i].precision == SegmentInterpolated {
			covered = append(covered, i)
		}
	}
	if len(covered) == 1 {
		return top[covered[0]], locs[covered[0]], false, "STREET_BY_NUMBER_COVERAGE"
	}
	if near != nil {
		closest, d1, d2 := 0, math.Inf(1), math.Inf(1)
		for i, c := range top {
			switch _, d := closestOnStreet(c.street, *near); {
			case d < d1:
				closest, d1, d2 = i, d, d1
			case d < d2:
				d2 = d
			}
		}
		if d1 <= maxAreaDistance && d2 >= 2*d1+areaMargin {
			return top[closest], locs[closest], false, "STREET_BY_AREA"
		}
	}
	return best, loc, true, ""
}

// maxAreaDistance es la mayor distancia entre una calle y el centro de la
// urbanización para creer que la calle pasa por ella. areaMargin es la ventaja
// mínima sobre la siguiente homónima para desempatar.
const (
	maxAreaDistance = 800.0
	areaMargin      = 200.0
)

// locateOnStreet ubica el número sobre la calle: ancla exacta, interpolación entre
// las dos anclas más cercanas (prefiriendo la misma paridad, que en Lima es el mismo
// lado), modelo de cuadras, extrapolación desde las anclas o, sin anclas útiles, un punto sobre la
// calle: el más cercano a la urbanización (near) si se conoce, o el central.
func locateOnStreet(s *snapshot.Street, number string, near *geo.Point, hints []snapshot.Anchor) location {
	num, err := strconv.Atoi(strings.TrimRightFunc(number, func(r rune) bool { return r < '0' || r > '9' }))
	// Una calle sin números de puerta pero con cuadras marcadas por operadores también
	// se ubica con el modelo de cuadras.
	if err == nil && (len(s.Anchors) > 0 || len(s.Marks) > 0) {
		if l, ok := interpolate(s.Anchors, num, true); ok {
			return l
		}
		// Sin anclas del mismo lado que encierren el número, la cuadra lo ubica mejor
		// que las anclas del otro lado o que extrapolar.
		if p, sure, ok := locateByBlocks(s, num); ok && sure {
			return location{point: p, precision: SegmentInterpolated, note: "BLOCK_RANGE"}
		} else if ok {
			// Cuadra deducida lejos de un dato: la calle es segura, la cuadra no.
			return location{point: p, precision: Street, tight: streetSpan(s) <= maxStreetSpan, note: "BLOCK_SEQUENCE_FAR"}
		}
		if l, ok := interpolate(s.Anchors, num, false); ok {
			l.tight = false // del otro lado de la calle
			return l
		}
	}
	// Sin anclas propias que sirvan, la numeración de las calles paralelas.
	if err == nil && len(hints) > 0 {
		borrowed := *s
		borrowed.Anchors = hints
		if p, _, ok := locateByBlocks(&borrowed, num); ok {
			return location{point: p, precision: Street, tight: streetSpan(s) <= maxStreetSpan, note: "PARALLEL_BLOCKS"}
		}
	}
	if err == nil && len(s.Anchors) > 0 {
		if p, ok := extrapolate(s, num); ok {
			return location{point: p, precision: Street, note: "EXTRAPOLATED_FROM_ANCHORS"}
		}
	}
	if near != nil {
		if p, d := closestOnStreet(s, *near); d <= maxAreaDistance {
			return location{point: p, precision: Street, tight: streetSpan(s) <= maxStreetSpan, note: "STREET_NEAR_AREA"}
		}
	}
	return location{point: streetPoint(s), precision: Street, tight: streetSpan(s) <= maxStreetSpan}
}

// Locate ubica un número sobre una calle y devuelve el punto, el nivel de precisión
// y, si la ubicación es estimada, el flag que dice cómo. Sirve para medir el error
// de ubicación contra anclas reservadas (cmd/anchoreval).
func Locate(s *snapshot.Street, number string, hints []snapshot.Anchor) (geo.Point, string, string) {
	l := locateOnStreet(s, number, nil, hints)
	return l.point, l.precision, l.note
}

// Suggestion es la ubicación estimada de un número sobre una calle.
type Suggestion struct {
	StreetID  int    `json:"street_id"`
	Location  Point  `json:"location"`
	Precision string `json:"precision_level"`
	How       string `json:"how,omitempty"`
	// Pins es cuántos pines de operadores, posteriores al snapshot, se usaron.
	Pins int `json:"pins"`
}

// Suggest ubica un número sobre una calle del snapshot sumando anclas que todavía
// no están en él (pines de operadores guardados después de construirlo). Así el
// admin aprovecha cada pin en las demás direcciones de la calle sin esperar al
// snapshot siguiente. No modifica el snapshot.
func (r *Resolver) Suggest(streetID int, number string, extra []snapshot.Anchor, marks []snapshot.BlockMark) (Suggestion, bool) {
	local, ok := r.withEdits(streetID, extra, marks)
	if !ok {
		return Suggestion{}, false
	}
	l := locateOnStreet(&local, number, nil, r.hints[r.byID[streetID]])
	return Suggestion{StreetID: streetID, Location: *toPoint(l.point), Precision: l.precision, How: l.note, Pins: len(extra)}, true
}

// withEdits copia una calle del snapshot con las ediciones vigentes de la base:
// extra son los números puestos a mano y los pines de operadores, marks las cuadras
// marcadas. La base manda sobre el snapshot: los números puestos a mano y las marcas
// del snapshot se reemplazan por los de la base, así lo que un operador quita deja
// de contar sin esperar al snapshot siguiente. Un ancla nueva reemplaza a la del
// mismo número.
func (r *Resolver) withEdits(streetID int, extra []snapshot.Anchor, marks []snapshot.BlockMark) (snapshot.Street, bool) {
	s := r.byID[streetID]
	if s == nil {
		return snapshot.Street{}, false
	}
	local := *s
	local.Anchors = nil
	replaced := map[int]bool{}
	for _, a := range extra {
		replaced[a.Number] = true
	}
	for _, a := range s.Anchors {
		if !replaced[a.Number] && !strings.HasPrefix(a.Ref, "manual:") {
			local.Anchors = append(local.Anchors, a)
		}
	}
	local.Anchors = append(local.Anchors, extra...)
	sort.Slice(local.Anchors, func(i, j int) bool { return local.Anchors[i].Number < local.Anchors[j].Number })
	local.Marks = append([]snapshot.BlockMark{}, marks...)
	return local, true
}

// StreetInfo identifica una calle del snapshot.
type StreetInfo struct {
	ID      int    `json:"street_id"`
	Name    string `json:"name"`
	Ubigeo  string `json:"ubigeo"`
	Anchors int    `json:"anchors"`
	Marks   int    `json:"marks"`
}

// FindStreets busca calles de un distrito cuyo nombre contiene el texto. Las que
// no tienen números de puerta van primero: son las que más ganan con la edición.
func (r *Resolver) FindStreets(ubigeo, q string, limit int) []StreetInfo {
	key := txt.Key(q)
	var out []StreetInfo
	for i := range r.snap.Streets {
		s := &r.snap.Streets[i]
		if s.Ubigeo != ubigeo || (key != "" && !strings.Contains(s.Key, key)) {
			continue
		}
		out = append(out, StreetInfo{ID: s.ID, Name: strings.TrimSpace(s.Type + " " + s.Name), Ubigeo: s.Ubigeo, Anchors: len(s.Anchors), Marks: len(s.Marks)})
	}
	sort.Slice(out, func(i, j int) bool {
		if (out[i].Anchors == 0) != (out[j].Anchors == 0) {
			return out[i].Anchors == 0
		}
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].ID < out[j].ID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// Estado de una calle según cuántas de sus cuadras tienen centena.
const (
	CoverageFull    = "completa" // todas las cuadras numeradas
	CoveragePartial = "parcial"  // algunas
	CoverageNone    = "sin_datos"
)

// StreetShape es una calle en la vista general de un distrito.
type StreetShape struct {
	StreetInfo
	Coverage string         `json:"coverage"`
	Blocks   int            `json:"blocks"`
	Numbered int            `json:"numbered"`
	Lines    [][][2]float64 `json:"lines"`
	Points   []AnchorInfo   `json:"anchor_points"`
}

// Overview devuelve todas las calles de un distrito con lo que se sabe de cada una:
// sus números de puerta y cuántas de sus cuadras tienen centena. edits suma, por
// calle, las anclas y marcas que todavía no están en el snapshot.
func (r *Resolver) Overview(ubigeo string, edits func(streetID int) ([]snapshot.Anchor, []snapshot.BlockMark)) []StreetShape {
	out := []StreetShape{}
	for i := range r.snap.Streets {
		if r.snap.Streets[i].Ubigeo != ubigeo {
			continue
		}
		var extra []snapshot.Anchor
		var marks []snapshot.BlockMark
		if edits != nil {
			extra, marks = edits(r.snap.Streets[i].ID)
		}
		d, ok := r.Detail(r.snap.Streets[i].ID, extra, marks)
		if !ok {
			continue
		}
		sh := StreetShape{StreetInfo: d.StreetInfo, Lines: d.Lines, Points: d.Anchors, Blocks: len(d.Blocks), Coverage: CoverageNone}
		for _, b := range d.Blocks {
			if b.Hundred != nil {
				sh.Numbered++
			}
		}
		switch {
		case sh.Blocks > 0 && sh.Numbered == sh.Blocks:
			sh.Coverage = CoverageFull
		case sh.Numbered > 0 || len(d.Anchors) > 0:
			sh.Coverage = CoveragePartial
		}
		out = append(out, sh)
	}
	return out
}

// Block es una cuadra de una calle: el tramo entre dos cruces, con su centena si se
// conoce y de dónde sale.
type Block struct {
	From    Point  `json:"from"`
	To      Point  `json:"to"`
	Hundred *int   `json:"hundred"`
	Source  string `json:"source,omitempty"`
}

// AnchorInfo es un número de puerta con ubicación conocida.
type AnchorInfo struct {
	Number   int    `json:"number"`
	Location Point  `json:"location"`
	Ref      string `json:"ref,omitempty"`
}

// StreetDetail es lo que el editor del admin dibuja de una calle.
type StreetDetail struct {
	StreetInfo
	Lines   [][][2]float64 `json:"lines"` // tramos como listas de [lng, lat]
	Blocks  []Block        `json:"blocks"`
	Anchors []AnchorInfo   `json:"anchor_points"`
}

// Detail devuelve la geometría de una calle, sus cuadras numeradas y sus números de
// puerta, sumando las anclas y marcas que todavía no están en el snapshot.
func (r *Resolver) Detail(streetID int, extra []snapshot.Anchor, marks []snapshot.BlockMark) (StreetDetail, bool) {
	s, ok := r.withEdits(streetID, extra, marks)
	if !ok {
		return StreetDetail{}, false
	}
	d := StreetDetail{StreetInfo: StreetInfo{ID: s.ID, Name: strings.TrimSpace(s.Type + " " + s.Name), Ubigeo: s.Ubigeo, Anchors: len(s.Anchors), Marks: len(s.Marks)},
		Blocks: []Block{}, Anchors: []AnchorInfo{}}
	for _, l := range s.Lines {
		line := make([][2]float64, len(l))
		for i, p := range l {
			line[i] = [2]float64{p[0], p[1]}
		}
		d.Lines = append(d.Lines, line)
	}
	for _, a := range s.Anchors {
		d.Anchors = append(d.Anchors, AnchorInfo{Number: a.Number, Location: *toPoint(a.Point), Ref: a.Ref})
	}
	m := newBlockModel(&s)
	if m == nil {
		m = bareBlocks(&s)
	}
	if m == nil {
		return d, true
	}
	for j := range m.hund {
		b := Block{From: *toPoint(m.axis.at(m.bounds[j])), To: *toPoint(m.axis.at(m.bounds[j+1])), Source: m.source[j]}
		if m.source[j] != "" {
			h := m.hund[j]
			b.Hundred = &h
		}
		d.Blocks = append(d.Blocks, b)
	}
	return d, true
}

// bareBlocks arma las cuadras de una calle sin datos, solo para dibujarlas.
func bareBlocks(s *snapshot.Street) *blockModel {
	if len(s.Lines) == 0 {
		return nil
	}
	probe := *s
	probe.Marks = []snapshot.BlockMark{{Hundred: 0, Point: s.Lines[0][0]}}
	m := newBlockModel(&probe)
	if m == nil {
		return nil
	}
	for j := range m.source {
		m.source[j] = ""
	}
	return m
}

// maxStreetSpan es la mayor extensión de una calle cuyo punto medio sirve como
// ubicación aceptable sin número (umbral de error STREET: 150 m a cada lado).
const maxStreetSpan = 300.0

// streetSpan es la mayor distancia entre dos extremos de los tramos de la calle.
func streetSpan(s *snapshot.Street) float64 {
	var ends []geo.Point
	for _, l := range s.Lines {
		ends = append(ends, l[0], l[len(l)-1])
	}
	span := 0.0
	for i := range ends {
		for j := i + 1; j < len(ends); j++ {
			span = max(span, dist(ends[i], ends[j]))
		}
	}
	return span
}

func interpolate(anchors []snapshot.Anchor, num int, sameParity bool) (location, bool) {
	var lo, hi *snapshot.Anchor
	var exact []*snapshot.Anchor
	for i := range anchors {
		a := &anchors[i]
		if sameParity && a.Number%2 != num%2 {
			continue
		}
		if a.Number == num {
			exact = append(exact, a)
		}
		if a.Number < num && (lo == nil || a.Number > lo.Number) {
			lo = a
		}
		if a.Number > num && (hi == nil || a.Number < hi.Number) {
			hi = a
		}
	}
	if len(exact) > 0 {
		tight := true
		for _, a := range exact[1:] {
			tight = tight && dist(a.Point, exact[0].Point) <= 50
		}
		return location{point: exact[0].Point, precision: AddressPoint, tight: tight, source: anchorSource(exact[0].Ref)}, true
	}
	switch {
	case lo != nil && hi != nil && hi.Number-lo.Number <= 400 && dist(lo.Point, hi.Point) <= 1500:
		t := float64(num-lo.Number) / float64(hi.Number-lo.Number)
		p := geo.Point{lo.Point[0] + t*(hi.Point[0]-lo.Point[0]), lo.Point[1] + t*(hi.Point[1]-lo.Point[1])}
		tight := hi.Number-lo.Number <= maxTightGap && dist(lo.Point, hi.Point) <= 250
		src := anchorSource(lo.Ref)
		if src != anchorSource(hi.Ref) {
			src = "MIXED"
		}
		return location{point: p, precision: SegmentInterpolated, tight: tight, source: src}, true
	case lo != nil && num-lo.Number <= 30:
		return location{point: lo.Point, precision: SegmentInterpolated, tight: false, source: anchorSource(lo.Ref)}, true
	case hi != nil && hi.Number-num <= 30:
		return location{point: hi.Point, precision: SegmentInterpolated, tight: false, source: anchorSource(hi.Ref)}, true
	}
	return location{}, false
}

// streetPoint devuelve el vértice central del tramo más largo de la calle.
func streetPoint(s *snapshot.Street) geo.Point {
	var best []geo.Point
	bestLen := -1.0
	for _, l := range s.Lines {
		total := 0.0
		for i := 1; i < len(l); i++ {
			total += dist(l[i-1], l[i])
		}
		if total > bestLen {
			best, bestLen = l, total
		}
	}
	return best[len(best)/2]
}

func decide(c candidate, loc location, ambiguous bool, flags []string) string {
	for _, f := range flags {
		if f == "DISTRICT_CONFLICT" || f == "AMBIGUOUS_LIMA" || f == "DUPLICATED_TEXT" || f == "NUMBER_RANGE" || f == "NUMBER_SUSPICIOUS" ||
			f == "MULTIPLE_NUMBERS" || f == "NEGATIVE_NUMBER" || f == "DIRECTION_MISSING" {
			return Review
		}
	}
	switch {
	case ambiguous:
		return Review
	case loc.precision == Street && !loc.tight:
		// Sin número ubicable en una calle larga, el punto puede estar a kilómetros.
		return Review
	case (c.match == "EXACT" || c.match == "ALIAS") && c.score >= 0.99 && loc.tight && loc.precision != Street:
		return AutoAccept
	case c.score >= 0.8:
		return AcceptFlagged
	}
	return Review
}

func statusOf(decision string) string {
	switch decision {
	case AutoAccept, AcceptFlagged:
		return "RESOLVED"
	case Review:
		return "REVIEW_REQUIRED"
	}
	return "UNRESOLVED"
}

func areaKey(urb string) string {
	k := txt.Key(urb)
	for _, m := range []string{"ASENTAMIENTO HUMANO", "PUEBLO JOVEN", "ASOCIACION PRO VIVIENDA", "URBANIZACION",
		"ASOCIACION", "COOPERATIVA", "RESIDENCIAL", "CONDOMINIO", "SECTOR", "ZONA", "GRUPO"} {
		if strings.HasPrefix(k, m+" ") {
			return strings.TrimPrefix(k, m+" ")
		}
	}
	return k
}

// similarity es 1 - distancia de Levenshtein normalizada.
func similarity(a, b string) float64 {
	ra, rb := []rune(a), []rune(b)
	if len(ra) == 0 && len(rb) == 0 {
		return 1
	}
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return 1 - float64(prev[len(rb)])/float64(max(len(ra), len(rb)))
}

// dist es la distancia aproximada en metros (equirectangular; suficiente en Lima).
func dist(a, b geo.Point) float64 { return Distance(a, b) }

// Distance devuelve la distancia aproximada en metros entre dos puntos.
func Distance(a, b geo.Point) float64 {
	const r = 6371000.0
	lat := (a[1] + b[1]) / 2 * math.Pi / 180
	dx := (b[0] - a[0]) * math.Pi / 180 * math.Cos(lat)
	dy := (b[1] - a[1]) * math.Pi / 180
	return r * math.Sqrt(dx*dx+dy*dy)
}

func toPoint(p geo.Point) *Point { return &Point{Lat: round6(p[1]), Lng: round6(p[0])} }

func round6(v float64) float64 { return math.Round(v*1e6) / 1e6 }

func round(v float64) float64 { return math.Round(v*1000) / 1000 }
