// Package snapbuild construye el snapshot del resolver a partir de los datos de
// OpenStreetMap (cmd/osmfetch): calles por distrito con su geometría, puntos ancla
// con número de puerta y centros de urbanizaciones. Suma el GPS de entrega oro y,
// si hay base, lo verificado por operadores.
//
// Los nombres se normalizan con el mismo normalizador que usa el resolver, así las
// claves de búsqueda coinciden. Los puntos que están en la partición test del dataset
// de oro no se usan como anclas: la evaluación no debe ver su respuesta.
package snapbuild

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"log"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"addrsvc/internal/catalog"
	"addrsvc/internal/geo"
	"addrsvc/internal/golden"
	"addrsvc/internal/normalizer"
	"addrsvc/internal/snapshot"
	"addrsvc/internal/txt"
)

// skipHighway son vías que no reciben direcciones.
var skipHighway = map[string]bool{
	"footway": true, "cycleway": true, "corridor": true, "steps": true, "path": true,
	"bridleway": true, "construction": true, "proposed": true, "platform": true,
	"elevator": true, "busway": true, "raceway": true,
}

// areaMarkers son prefijos que se quitan del nombre de un área para indexarla.
var areaMarkers = []string{
	"ASENTAMIENTO HUMANO", "PUEBLO JOVEN", "ASOCIACION PRO VIVIENDA", "URBANIZACION", "URB", "AAHH", "AH",
	"ASOCIACION", "ASOC", "COOPERATIVA", "COOP", "RESIDENCIAL", "CONDOMINIO", "SECTOR", "ZONA", "GRUPO", "APV",
}

var reNum = regexp.MustCompile(`^(\d{1,5})\s*[A-Za-z]?$`)

type osmElement struct {
	Type   string  `json:"type"`
	ID     int64   `json:"id"`
	Lat    float64 `json:"lat"`
	Lon    float64 `json:"lon"`
	Center *struct {
		Lat float64 `json:"lat"`
		Lon float64 `json:"lon"`
	} `json:"center"`
	Tags     map[string]string `json:"tags"`
	Geometry []struct {
		Lat float64 `json:"lat"`
		Lon float64 `json:"lon"`
	} `json:"geometry"`
}

func readOSM(path string) ([]osmElement, string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	var f struct {
		OSM3S struct {
			Timestamp string `json:"timestamp_osm_base"`
		} `json:"osm3s"`
		Elements []osmElement `json:"elements"`
	}
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, "", fmt.Errorf("%s: %w", path, err)
	}
	return f.Elements, f.OSM3S.Timestamp, nil
}

// Options configura una construcción.
type Options struct {
	OSMDir  string // datos crudos de cmd/osmfetch
	DataDir string // catálogo, reglas, zonas y límites
	// GoldenPath es el dataset de oro: sus puntos de ExcludeSplit no son anclas.
	GoldenPath string
	// DSN, si no está vacío, suma lo verificado en la base: pines de operador,
	// calles y números editados a mano y alias promovidos.
	DSN string
	// ExcludeSplit es la partición que no entra como ancla (test o all).
	ExcludeSplit string
	// GPSPaths son datasets de cmd/gpsimport (en data/private/). Sus filas oro
	// fuera de ExcludeSplit entran como direcciones verificadas y anclas.
	GPSPaths []string
	// GPSExclude son ids de filas de GPS que tampoco entran (validación cruzada).
	GPSExclude map[string]bool
	// CatastroDirs son directorios de cmd/catastrofetch (data/catastro/<ubigeo>):
	// la numeración municipal entra como anclas.
	CatastroDirs []string
	// ViasDirs son directorios de cmd/iclfetch -vias (data/vias/<ubigeo>): sus
	// vías entran como las del catastro, sin numeración. Modo medición.
	ViasDirs []string
	// CatastroReplacesOSM quita las anclas de OSM de las calles que reciben
	// numeración del catastro, que es la fuente oficial.
	CatastroReplacesOSM bool
	// GPSIgnoreSplit hace entrar también las filas de GPS de ExcludeSplit: la
	// validación cruzada aparta sus filas con GPSExclude.
	GPSIgnoreSplit bool
	// GPSPlataAnchors suma también las direcciones plata (entregas válidas sin la
	// confirmación de dos días) como anclas de su número, nunca como direcciones
	// verificadas ni en lugar de un ancla que ya exista.
	GPSPlataAnchors bool
	// GPSCoherence confirma las anclas de GPS que no son oro con la numeración de
	// su calle: deja fuera las que caen lejos de ella, marca como confirmadas las
	// plata coherentes con sus vecinos y suma las candidatas repetidas o coherentes
	// (ver addUnconfirmed).
	GPSCoherence bool
	// LotesDirs son directorios de cmd/lotesfetch (data/lotes/<ubigeo>): los números
	// de puerta de una capa de lotes entran como anclas, sin reemplazar a ninguna.
	LotesDirs []string
	// SettlementDirs son directorios de cmd/cofoprifetch (data/cofopri/<ubigeo>): los
	// lotes con manzana y lote de sus pueblos entran al snapshot para ubicar
	// direcciones de manzana y lote (modo medición).
	SettlementDirs []string
	// DoorDecisions son las decisiones de operadores sobre puertas de GPS, por
	// DoorKey. Si es nil y hay DSN, se leen de la base (cola de puertas).
	DoorDecisions map[string][]DoorDecision
	// PendingDoors, si no es nil, recibe las puertas de GPS que quedan sin confirmar
	// con GPSCoherence: es la cola de puertas del admin.
	PendingDoors *[]PendingDoor
}

// Build construye el snapshot en memoria.
func Build(o Options) (*snapshot.Snapshot, error) {
	osmDir, dataDir, goldenPath, dsn, excludeSplit := &o.OSMDir, &o.DataDir, &o.GoldenPath, &o.DSN, &o.ExcludeSplit

	cat, err := catalog.Load(filepath.Join(*dataDir, "catalog", "ubigeos.json"))
	if err != nil {
		return nil, err
	}
	lex, err := normalizer.LoadLexicon(filepath.Join(*dataDir, "rules", "lexicon.json"))
	if err != nil {
		return nil, err
	}
	norm := normalizer.New(cat, lex, normalizer.Options{})
	districts, err := geo.LoadDistricts(filepath.Join(*dataDir, "geo", "districts.json"))
	if err != nil {
		return nil, err
	}
	excluded, err := goldenAnchors(*goldenPath, *excludeSplit)
	if err != nil {
		return nil, err
	}

	b := &builder{norm: norm, districts: districts, groups: map[string]*group{}, byKey: map[string][]*snapshot.Street{}, ids: map[int]bool{}}
	files, _ := filepath.Glob(filepath.Join(*osmDir, "streets", "*.json"))
	stamp := ""
	for _, f := range files {
		els, ts, err := readOSM(f)
		if err != nil {
			return nil, err
		}
		stamp = ts
		for _, e := range els {
			b.addWay(e)
		}
	}
	if *dsn != "" {
		n, err := b.loadManualStreets(*dsn)
		if err != nil {
			return nil, fmt.Errorf("calles trazadas a mano: %w", err)
		}
		log.Printf("calles trazadas a mano: %d", n)
	}
	for _, dir := range o.CatastroDirs {
		st, err := b.loadCatastroStreets(dir, false)
		if err != nil {
			return nil, fmt.Errorf("vías del catastro %s: %w", dir, err)
		}
		log.Printf("vías del catastro %s: %v", dir, st)
	}
	for _, dir := range o.ViasDirs {
		st, err := b.loadCatastroStreets(dir, true)
		if err != nil {
			return nil, fmt.Errorf("vías %s: %w", dir, err)
		}
		log.Printf("vías %s: %v", dir, st)
	}
	split := b.finalize()
	log.Printf("cruces: %d", b.addCrossings())
	log.Printf("calles: %d en %d nombres (%d nombres con homónimas separadas; %d alias de OSM; ways leídos %d, sin distrito %d, omitidos %d)",
		len(b.streets), len(b.groups), split, b.aliases, b.ways, b.noDistrict, b.skipped)

	addrs, _, err := readOSM(filepath.Join(*osmDir, "addresses.json"))
	if err != nil {
		return nil, err
	}
	st := b.addAnchors(addrs, excluded)
	// Puntos con número pero sin calle anotada: opcionales (cmd/osmfetch reciente).
	if loose, _, err := readOSM(filepath.Join(*osmDir, "housenumbers.json")); err == nil {
		grid := b.streetGrid()
		tried, right := b.checkNearest(grid, addrs)
		log.Printf("regla de cercanía contra los puntos con calle anotada: asigna %d, acierta %d (%.1f %%)", tried, right, 100*float64(right)/float64(max(1, tried)))
		for k, v := range b.addHouseNumbers(grid, loose) {
			st["por_cercania_"+k] = v
		}
	}
	st["descartada_inconsistente"] = b.dropInconsistent()
	log.Printf("anclas: %v", st)

	areas, _, err := readOSM(filepath.Join(*osmDir, "areas.json"))
	if err != nil {
		return nil, err
	}
	snapAreas := b.areas(areas)
	log.Printf("áreas: %d", len(snapAreas))

	var verified []snapshot.Verified
	for _, dir := range o.CatastroDirs {
		st, err := b.loadCatastro(dir, o.CatastroReplacesOSM)
		if err != nil {
			return nil, fmt.Errorf("catastro %s: %w", dir, err)
		}
		log.Printf("catastro %s: %v", dir, st)
	}
	var lotesMeta []string
	for _, dir := range o.LotesDirs {
		st, source, err := b.loadLotes(dir)
		if err != nil {
			return nil, fmt.Errorf("lotes %s: %w", dir, err)
		}
		lotesMeta = append(lotesMeta, source)
		log.Printf("lotes %s: %v", dir, st)
	}
	gpsMeta := ""
	if len(o.GPSPaths) > 0 {
		gpsSplit := *excludeSplit
		if o.GPSIgnoreSplit {
			gpsSplit = ""
		}
		b.decisions = o.DoorDecisions
		if b.decisions == nil && *dsn != "" {
			if b.decisions, err = LoadDoorDecisions(*dsn); err != nil {
				return nil, fmt.Errorf("cola de puertas: %w", err)
			}
			log.Printf("cola de puertas: %d puertas con decisión de operador", len(b.decisions))
		}
		if o.PendingDoors != nil {
			b.pending = map[string]PendingDoor{}
		}
		v, st, err := b.loadGPS(o.GPSPaths, gpsSplit, o.GPSExclude, o.GPSPlataAnchors, o.GPSCoherence)
		if err != nil {
			return nil, fmt.Errorf("gps de entrega: %w", err)
		}
		verified = append(verified, v...)
		if o.PendingDoors != nil {
			*o.PendingDoors = b.pendingDoors()
		}
		gpsMeta = fmt.Sprintf("%d direcciones oro fuera de %s de %s", len(v), *excludeSplit, strings.Join(o.GPSPaths, ","))
		log.Printf("gps de entrega: %d direcciones verificadas (%v)", len(v), st)
	}
	if *dsn != "" {
		var st map[string]int
		var dbVerified []snapshot.Verified
		dbVerified, st, err = b.loadVerified(*dsn)
		// Las de la base van después: si una dirección está en las dos, gana la
		// observación de la base (el pin de operador corrige al GPS).
		verified = append(verified, dbVerified...)
		if err != nil {
			return nil, fmt.Errorf("verificadas: %w", err)
		}
		log.Printf("direcciones verificadas: %d (%v)", len(verified), st)
		edits, err := b.loadManualEdits(*dsn)
		if err != nil {
			return nil, fmt.Errorf("ediciones manuales: %w", err)
		}
		log.Printf("ediciones manuales: %v", edits)
		promoted, total, err := b.loadAliases(*dsn)
		if err != nil {
			return nil, fmt.Errorf("alias: %w", err)
		}
		log.Printf("alias: %d promovidos ahora, %d en el snapshot", promoted, total)
	}

	log.Printf("anclas fuera de secuencia descartadas: %d", b.dropOutOfSequence())

	s := &snapshot.Snapshot{
		Format:  snapshot.FormatVersion,
		Version: time.Now().UTC().Format("2006-01-02T150405Z"),
		Meta: map[string]string{
			"source":             "OpenStreetMap, © OpenStreetMap contributors, ODbL 1.0",
			"osm_timestamp":      stamp,
			"normalizer_version": norm.VersionString(),
			"anchors_excluded":   strconv.Itoa(len(excluded)) + " puntos (" + *excludeSplit + ") de " + *goldenPath,
		},
		Areas:    snapAreas,
		Verified: verified,
	}
	for _, st := range b.streets {
		s.Streets = append(s.Streets, *st)
	}
	if gpsMeta != "" {
		s.Meta["gps_verified"] = gpsMeta
	}
	if len(o.ViasDirs) > 0 {
		s.Meta["source_vias"] = "Vías: Instituto Catastral de Lima (" + strings.Join(o.ViasDirs, ",") + ")"
	}
	if len(o.CatastroDirs) > 0 {
		// Términos de GEOIDEP - GEOPERÚ: citar al proveedor y a la plataforma.
		s.Meta["source_catastro"] = "Numeración municipal y vías: Municipalidad de Miraflores, vía GEOIDEP - GEOPERÚ (" + strings.Join(o.CatastroDirs, ",") + ")"
	}
	if len(lotesMeta) > 0 {
		s.Meta["source_lotes"] = "Números de puerta de capas de lotes: " + strings.Join(lotesMeta, "; ")
	}
	for _, dir := range o.SettlementDirs {
		st, source, err := loadSettlements(dir, cat, s)
		if err != nil {
			return nil, fmt.Errorf("pueblos %s: %w", dir, err)
		}
		s.Meta["pueblos"] = strings.TrimPrefix(s.Meta["pueblos"]+"; "+source, "; ")
		log.Printf("pueblos %s: %v", dir, st)
	}
	s.SortAnchors()
	return s, nil
}

// goldenAnchors devuelve los ids de OSM ("n123") de las filas del dataset de oro de
// la partición indicada (test, o all para todas).
func goldenAnchors(path, split string) (map[string]bool, error) {
	rows, err := golden.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, r := range rows {
		if split != "all" && r.Split != split {
			continue
		}
		id := strings.TrimPrefix(strings.TrimPrefix(r.ID, "OSM-"), "SYN-")
		if i := strings.LastIndex(id, "-"); i > 0 && strings.HasPrefix(r.ID, "SYN-") {
			id = id[:i]
		}
		out[id] = true
	}
	return out, nil
}

type builder struct {
	norm      *normalizer.Normalizer
	districts *geo.Districts
	groups    map[string]*group // tramos por distrito, tipo y nombre
	order     []string
	byKey     map[string][]*snapshot.Street // componentes por distrito, tipo y nombre
	streets   []*snapshot.Street
	ids       map[int]bool

	ways, noDistrict, skipped, aliases int

	// Cola de puertas de GPS (doors.go).
	decisions    map[string][]DoorDecision
	pending      map[string]PendingDoor
	pendingOrder []string
}

// group reúne los tramos de OSM con el mismo nombre en un distrito.
type group struct {
	ubigeo, typ, display string
	lines                [][]geo.Point
	refs                 []string
	aliases              map[string]bool // claves de los otros nombres de OSM
}

// aliasTags son las etiquetas de OSM con otros nombres de la misma calle.
var aliasTags = []string{"alt_name", "old_name", "official_name", "short_name"}

// joinDistance es la distancia máxima entre tramos para considerarlos la misma calle.
const joinDistance = 30.0

// anchorDistance es la distancia máxima de un punto addr:* a su calle.
const anchorDistance = 120.0

// streetName normaliza un nombre de calle de OSM con el mismo normalizador del resolver.
func (b *builder) streetName(name string) (typ, display string) {
	r := b.norm.Normalize(normalizer.Request{Address: name, StreetOnly: true})
	c := r.Components
	if c.StreetName == "" || c.Number != "" || c.Block != "" {
		return "", ""
	}
	return c.StreetType, c.StreetName
}

func streetKey(ubigeo, typ, key string) string { return ubigeo + "|" + typ + "|" + key }

func (b *builder) addWay(e osmElement) {
	b.ways++
	name := e.Tags["name"]
	if e.Type != "way" || name == "" || skipHighway[e.Tags["highway"]] || len(e.Geometry) < 2 {
		b.skipped++
		return
	}
	typ, display := b.streetName(name)
	if display == "" {
		b.skipped++
		return
	}
	line := make([]geo.Point, len(e.Geometry))
	for i, g := range e.Geometry {
		line[i] = geo.Point{g.Lon, g.Lat}
	}
	codes := b.districts.Locate(line[len(line)/2])
	if len(codes) != 1 {
		b.noDistrict++
		return
	}
	k := streetKey(codes[0], typ, txt.Key(display))
	g := b.groups[k]
	if g == nil {
		g = &group{ubigeo: codes[0], typ: typ, display: display, aliases: map[string]bool{}}
		b.groups[k] = g
		b.order = append(b.order, k)
	}
	for _, tag := range aliasTags {
		for _, v := range strings.Split(e.Tags[tag], ";") {
			if _, alt := b.streetName(v); alt != "" && txt.Key(alt) != txt.Key(display) {
				g.aliases[txt.Key(alt)] = true
			}
		}
	}
	g.lines = append(g.lines, line)
	g.refs = append(g.refs, "w"+strconv.FormatInt(e.ID, 10))
}

// finalize separa cada nombre en componentes conectados: en Lima un mismo nombre se
// repite en urbanizaciones distintas del mismo distrito ("Calle Los Geranios"), y
// esas son calles distintas. Devuelve cuántos nombres tenían más de una componente.
func (b *builder) finalize() int {
	// Un alias que es el nombre canónico de otra calle del distrito no se usa.
	canonical := map[string]bool{}
	for _, g := range b.groups {
		canonical[g.ubigeo+"|"+txt.Key(g.display)] = true
	}
	split := 0
	for _, k := range b.order {
		g := b.groups[k]
		var aliases []string
		for a := range g.aliases {
			if !canonical[g.ubigeo+"|"+a] {
				aliases = append(aliases, a)
			}
		}
		sort.Strings(aliases)
		b.aliases += len(aliases)
		comps := components(g.lines)
		if len(comps) > 1 {
			split++
		}
		for _, comp := range comps {
			st := &snapshot.Street{
				Ubigeo: g.ubigeo, Type: g.typ, Name: g.display,
				Key: txt.Key(g.display), Phonetic: txt.Phonetic(g.display),
				Aliases: aliases,
			}
			for _, i := range comp {
				st.Lines = append(st.Lines, g.lines[i])
				st.Refs = append(st.Refs, g.refs[i])
			}
			st.ID = b.stableID(st)
			b.streets = append(b.streets, st)
			b.byKey[k] = append(b.byKey[k], st)
		}
	}
	return split
}

// addCrossings marca en cada calle los vértices que comparte con una calle de otro
// nombre: en OSM dos vías que se cruzan comparten el nodo. Devuelve cuántos marcó.
func (b *builder) addCrossings() int {
	at := map[geo.Point][]*snapshot.Street{}
	for _, s := range b.streets {
		for _, l := range s.Lines {
			for _, p := range l {
				if n := len(at[p]); n == 0 || at[p][n-1] != s {
					at[p] = append(at[p], s)
				}
			}
		}
	}
	total := 0
	for _, s := range b.streets {
		seen := map[geo.Point]bool{}
		for _, l := range s.Lines {
			for _, p := range l {
				if seen[p] {
					continue
				}
				for _, o := range at[p] {
					if o.Key != s.Key {
						seen[p] = true
						s.Crossings = append(s.Crossings, p)
						total++
						break
					}
				}
			}
		}
	}
	return total
}

// stableID deriva el id de la calle del distrito, el tipo, el nombre y el way de OSM
// más antiguo de la componente: así el id no cambia entre construcciones y las
// direcciones verificadas siguen apuntando a la misma calle. Las colisiones se
// resuelven con el siguiente id libre.
func (b *builder) stableID(s *snapshot.Street) int {
	minRef := ""
	for _, r := range s.Refs {
		if minRef == "" || len(r) < len(minRef) || (len(r) == len(minRef) && r < minRef) {
			minRef = r
		}
	}
	h := fnv.New64a()
	h.Write([]byte(s.Ubigeo + "|" + s.Type + "|" + s.Key + "|" + minRef))
	id := int(h.Sum64() >> 34) // 30 bits: entra en int y en bigint
	if id == 0 {
		id = 1
	}
	for b.ids[id] {
		id++
	}
	b.ids[id] = true
	return id
}

// components agrupa los tramos que se tocan (a joinDistance o menos).
func components(lines [][]geo.Point) [][]int {
	parent := make([]int, len(lines))
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(i int) int {
		if parent[i] != i {
			parent[i] = find(parent[i])
		}
		return parent[i]
	}
	touch := func(a, b []geo.Point) bool {
		for _, p := range []geo.Point{a[0], a[len(a)-1]} {
			if geo.LineDistanceM(p, b) <= joinDistance {
				return true
			}
		}
		return false
	}
	for i := range lines {
		for j := i + 1; j < len(lines); j++ {
			if find(i) != find(j) && (touch(lines[i], lines[j]) || touch(lines[j], lines[i])) {
				parent[find(i)] = find(j)
			}
		}
	}
	byRoot := map[int][]int{}
	var roots []int
	for i := range lines {
		r := find(i)
		if byRoot[r] == nil {
			roots = append(roots, r)
		}
		byRoot[r] = append(byRoot[r], i)
	}
	out := make([][]int, 0, len(roots))
	for _, r := range roots {
		out = append(out, byRoot[r])
	}
	return out
}

// dropInconsistent descarta anclas que contradicen a sus vecinas: dos números del
// mismo lado separados por 20 o menos no pueden estar a más de 150 m. Si ocurre, no
// se sabe cuál está mal y se descartan ambas. Devuelve cuántas se descartaron.
func (b *builder) dropInconsistent() int {
	dropped := 0
	for _, s := range b.streets {
		bad := map[int]bool{}
		for i, a := range s.Anchors {
			for j, c := range s.Anchors {
				if j <= i || a.Number%2 != c.Number%2 {
					continue
				}
				if diff := a.Number - c.Number; diff >= -20 && diff <= 20 && geo.DistanceM(a.Point, c.Point) > 150 {
					bad[i], bad[j] = true, true
				}
			}
		}
		if len(bad) == 0 {
			continue
		}
		kept := s.Anchors[:0]
		for i, a := range s.Anchors {
			if !bad[i] {
				kept = append(kept, a)
			}
		}
		dropped += len(s.Anchors) - len(kept)
		s.Anchors = kept
	}
	return dropped
}

// loadCatastro suma como anclas la numeración municipal descargada con
// cmd/catastrofetch. Cada número va a la calle del snapshot con el mismo nombre
// (normalizado como los de OSM) si su punto queda a menos de anchorDistance. Solo
// las puertas principales y sin letra: una puerta secundaria o "128A" repetirían
// el número en otro punto.
func (b *builder) loadCatastro(dir string, replaceOSM bool) (map[string]int, error) {
	type feature struct {
		ID       string `json:"id"`
		Geometry struct {
			Type        string          `json:"type"`
			Coordinates json.RawMessage `json:"coordinates"`
		} `json:"geometry"`
		Properties map[string]any `json:"properties"`
	}
	read := func(name string) ([]feature, error) {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		var fc struct {
			Features []feature `json:"features"`
		}
		return fc.Features, json.Unmarshal(data, &fc)
	}
	str := func(v any) string {
		switch x := v.(type) {
		case string:
			return strings.TrimSpace(x)
		case float64:
			return strconv.Itoa(int(x))
		}
		return ""
	}
	code := func(v any) string { return strings.TrimLeft(str(v), "0") }

	vias, err := read("vias.geojson")
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	for _, f := range vias {
		if n := str(f.Properties["nomenclatura"]); n != "" {
			names[code(f.Properties["cod_via"])] = n
		}
	}
	nums, err := read("numeracion.geojson")
	if err != nil {
		return nil, err
	}
	byName := map[string][]*snapshot.Street{}
	for _, s := range b.streets {
		byName[s.Ubigeo+"|"+s.Key] = append(byName[s.Ubigeo+"|"+s.Key], s)
	}
	secondary := map[string]bool{"S": true, "SECUNDARIA": true, "GARAJE": true, "SALIDA DE EMERGENCIA": true, "SUBESTACION ELECTRICA": true, "SECUNDARIA LOCAL COMERCIAL": true}
	st := map[string]int{}
	type key struct {
		s   *snapshot.Street
		num int
	}
	added := map[key]bool{}
	touched := map[*snapshot.Street]bool{}
	var pending []struct {
		s *snapshot.Street
		a snapshot.Anchor
	}
	for _, f := range nums {
		p := f.Properties
		if secondary[str(p["tipo"])] {
			st["puerta_secundaria"]++
			continue
		}
		if str(p["letra_puer"]) != "" {
			st["con_letra"]++
			continue
		}
		num, err := strconv.Atoi(str(p["nro_puerta"]))
		if err != nil || num <= 0 {
			st["numero_no_simple"]++
			continue
		}
		name := names[code(p["cod_via"])]
		if name == "" {
			st["via_sin_nombre"]++
			continue
		}
		pt, ok := midpoint(f.Geometry.Type, f.Geometry.Coordinates)
		if !ok {
			st["sin_geometria"]++
			continue
		}
		codes := b.districts.Locate(pt)
		if len(codes) != 1 {
			st["sin_distrito"]++
			continue
		}
		typ, display := b.streetName(name)
		if display == "" {
			st["nombre_no_parseable"]++
			continue
		}
		cands := b.byKey[streetKey(codes[0], typ, txt.Key(display))]
		if len(cands) == 0 {
			cands = byName[codes[0]+"|"+txt.Key(display)]
		}
		how := "nombre"
		if len(cands) == 0 {
			// El catastro escribe el nombre completo ("Av. José A. Larco") y OSM el
			// de uso ("Avenida José Larco"): una calle cercana cuyas palabras están
			// todas en el otro nombre.
			cands, how = b.sameNameNear(codes[0], display, pt), "palabras"
		}
		s, d := nearest(pt, cands)
		if s == nil {
			st["calle_no_encontrada"]++
			continue
		}
		st["calle_por_"+how]++
		if d > anchorDistance {
			st["lejos_de_su_calle"]++
			continue
		}
		if added[key{s, num}] {
			st["repetido"]++
			continue
		}
		added[key{s, num}] = true
		touched[s] = true
		pending = append(pending, struct {
			s *snapshot.Street
			a snapshot.Anchor
		}{s, snapshot.Anchor{Number: num, Point: pt, Ref: "catastro:" + f.ID}})
		st["ok"]++
	}
	for s := range touched {
		kept := s.Anchors[:0]
		for _, a := range s.Anchors {
			osm := strings.HasPrefix(a.Ref, "osm:")
			if osm && (replaceOSM || added[key{s, a.Number}]) {
				st["osm_reemplazada"]++
				continue
			}
			kept = append(kept, a)
		}
		s.Anchors = kept
	}
	for _, x := range pending {
		x.s.Anchors = append(x.s.Anchors, x.a)
	}
	return st, nil
}

// nameStop son palabras que no distinguen una calle de otra.
var nameStop = map[string]bool{"DE": true, "DEL": true, "LA": true, "LAS": true, "LOS": true, "EL": true, "Y": true,
	"GENERAL": true, "CORONEL": true, "CAPITAN": true, "MARISCAL": true, "COMANDANTE": true, "CMDTE": true, "TENIENTE": true,
	"MAYOR": true, "SARGENTO": true, "CABO": true, "ALMIRANTE": true, "DOCTOR": true, "INGENIERO": true, "SANTA": true, "SAN": true}

func nameWords(key string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(key) {
		if len(w) >= 3 && !nameStop[w] {
			out[w] = true
		}
	}
	return out
}

// kindWords son palabras que dicen qué clase de vía es: "Bajada Balta" no es el
// "Malecón Balta" aunque comparta el apellido.
var kindWords = map[string]bool{"BAJADA": true, "PROLONGACION": true, "PASAJE": true, "PARQUE": true, "PLAZA": true,
	"OVALO": true, "MALECON": true, "ALAMEDA": true, "PASEO": true, "BOULEVARD": true, "CALLEJON": true, "PSJE": true}

// sameName indica si dos nombres de calle son el mismo escrito más largo o más
// corto: las palabras de uno están todas en el otro y no difieren en la clase de vía.
func sameName(a, b string) bool {
	wa, wb := nameWords(a), nameWords(b)
	if len(wa) == 0 || len(wb) == 0 || !(subset(wa, wb) || subset(wb, wa)) {
		return false
	}
	for w := range kindWords {
		if wa[w] != wb[w] {
			return false
		}
	}
	return true
}

func subset(a, b map[string]bool) bool {
	for w := range a {
		if !b[w] {
			return false
		}
	}
	return true
}

// sameNameNear devuelve las calles del distrito a menos de anchorDistance de p
// cuyas palabras significativas están todas en el nombre dado, o al revés.
func (b *builder) sameNameNear(ubigeo, display string, p geo.Point) []*snapshot.Street {
	var out []*snapshot.Street
	for _, s := range b.streets {
		if s.Ubigeo != ubigeo || !sameName(txt.Key(display), s.Key) {
			continue
		}
		if _, d := nearest(p, []*snapshot.Street{s}); d <= anchorDistance {
			out = append(out, s)
		}
	}
	return out
}

// loadCatastroStreets suma las vías del catastro que OSM no tiene: ni con el mismo
// nombre ni, cerca, con un nombre de las mismas palabras. Entran con el nombre
// oficial y su trazo; así la numeración municipal y los textos de los clientes
// encuentran su calle ("Enrique Palacios" caía en otra calle por un alias de OSM).
//
// Con byLine la vía trae todos los tramos del distrito con ese nombre (cmd/iclfetch
// -vias), y cada tramo se compara por separado: solo entran los que no tienen cerca
// una calle con un nombre de las mismas palabras, sea cual sea su tipo de vía.
func (b *builder) loadCatastroStreets(dir string, byLine bool) (map[string]int, error) {
	data, err := os.ReadFile(filepath.Join(dir, "vias.geojson"))
	if err != nil {
		return nil, err
	}
	var fc struct {
		Features []struct {
			Geometry struct {
				Type        string          `json:"type"`
				Coordinates json.RawMessage `json:"coordinates"`
			} `json:"geometry"`
			Properties map[string]any `json:"properties"`
		} `json:"features"`
	}
	if err := json.Unmarshal(data, &fc); err != nil {
		return nil, err
	}
	st := map[string]int{}
	// Calles por distrito, para no recorrer toda la ciudad con cada tramo.
	var byDistrict map[string][]*group
	inDistrict := func(ubigeo string) []*group {
		if byDistrict == nil {
			byDistrict = map[string][]*group{}
			for _, g := range b.groups {
				byDistrict[g.ubigeo] = append(byDistrict[g.ubigeo], g)
			}
		}
		return byDistrict[ubigeo]
	}
	for _, f := range fc.Features {
		name, _ := f.Properties["nomenclatura"].(string)
		var lines [][][]float64
		switch f.Geometry.Type {
		case "MultiLineString":
			_ = json.Unmarshal(f.Geometry.Coordinates, &lines)
		case "LineString":
			var l [][]float64
			if json.Unmarshal(f.Geometry.Coordinates, &l) == nil {
				lines = [][][]float64{l}
			}
		}
		var geom [][]geo.Point
		for _, l := range lines {
			var line []geo.Point
			for _, c := range l {
				if len(c) >= 2 {
					line = append(line, geo.Point{c[0], c[1]})
				}
			}
			if len(line) >= 2 {
				geom = append(geom, line)
			}
		}
		if len(geom) == 0 || strings.TrimSpace(name) == "" {
			st["sin_nombre_o_trazo"]++
			continue
		}
		typ, display := b.streetName(name)
		if display == "" {
			st["nombre_no_parseable"]++
			continue
		}
		mid := geom[0][len(geom[0])/2]
		codes := b.districts.Locate(mid)
		if len(codes) != 1 {
			st["sin_distrito"]++
			continue
		}
		ubigeo := codes[0]
		k := streetKey(ubigeo, typ, txt.Key(display))
		// El nombre oficial de la municipalidad deja de ser alias de otra calle: un
		// nombre antiguo en OSM ("Enrique Palacios" como alias de Atahualpa) no
		// puede competir con la calle que hoy lleva ese nombre.
		owner := b.groups[k]
		if owner != nil {
			st["ya_en_osm"]++
		} else if byLine {
			var rest [][]geo.Point
			for _, line := range geom {
				if g := sameWordsNear(inDistrict(ubigeo), display, line[len(line)/2]); g != nil {
					g.aliases[txt.Key(display)] = true
					owner = g
				} else {
					rest = append(rest, line)
				}
			}
			switch {
			case len(rest) == 0:
				st["ya_en_osm_con_otro_nombre"]++
			case owner != nil:
				// Parte de la vía ya está en OSM con un nombre parecido: los tramos
				// que faltan no se suman, para no partir la calle en dos.
				st["ya_en_osm_en_parte"]++
			default:
				geom = rest
			}
		} else if owner = b.groupWithSameWordsNear(ubigeo, display, mid); owner != nil {
			st["ya_en_osm_con_otro_nombre"]++
			owner.aliases[txt.Key(display)] = true
		}
		st["alias_quitado_a_otra_calle"] += b.dropAliasElsewhere(ubigeo, txt.Key(display), owner)
		if owner != nil {
			continue
		}
		code := fmt.Sprint(f.Properties["cod_via"])
		grp := &group{ubigeo: ubigeo, typ: typ, display: display, aliases: map[string]bool{}}
		b.groups[k] = grp
		b.order = append(b.order, k)
		if byDistrict != nil {
			byDistrict[ubigeo] = append(byDistrict[ubigeo], grp)
		}
		b.dropAliasElsewhere(ubigeo, txt.Key(display), grp)
		for i, line := range geom {
			grp.lines = append(grp.lines, line)
			grp.refs = append(grp.refs, "c"+code+"-"+strconv.Itoa(i))
		}
		st["nueva"]++
	}
	return st, nil
}

// dropAliasElsewhere quita el alias key de las calles del distrito que no son keep.
func (b *builder) dropAliasElsewhere(ubigeo, key string, keep *group) int {
	n := 0
	for _, g := range b.groups {
		if g != keep && g.ubigeo == ubigeo && g.aliases[key] {
			delete(g.aliases, key)
			n++
		}
	}
	return n
}

// groupWithSameWordsNear devuelve, antes de consolidar, una calle del distrito a
// menos de anchorDistance de p con un nombre de las mismas palabras.
func (b *builder) groupWithSameWordsNear(ubigeo, display string, p geo.Point) *group {
	var same []*group
	for _, g := range b.groups {
		if g.ubigeo == ubigeo {
			same = append(same, g)
		}
	}
	return sameWordsNear(same, display, p)
}

// sameWordsNear devuelve, de las calles dadas, una a menos de anchorDistance de p
// con un nombre de las mismas palabras que display.
func sameWordsNear(groups []*group, display string, p geo.Point) *group {
	key := txt.Key(display)
	for _, g := range groups {
		if !sameName(key, txt.Key(g.display)) {
			continue
		}
		for _, l := range g.lines {
			if geo.LineDistanceM(p, l) <= anchorDistance {
				return g
			}
		}
	}
	return nil
}

// midpoint devuelve el punto medio del primer tramo de una línea o el punto.
func midpoint(typ string, raw json.RawMessage) (geo.Point, bool) {
	var line [][]float64
	switch typ {
	case "Point":
		var p []float64
		if json.Unmarshal(raw, &p) != nil || len(p) < 2 {
			return geo.Point{}, false
		}
		return geo.Point{p[0], p[1]}, true
	case "LineString":
		if json.Unmarshal(raw, &line) != nil {
			return geo.Point{}, false
		}
	case "MultiLineString":
		var ml [][][]float64
		if json.Unmarshal(raw, &ml) != nil || len(ml) == 0 {
			return geo.Point{}, false
		}
		line = ml[0]
	default:
		return geo.Point{}, false
	}
	if len(line) == 0 || len(line[0]) < 2 {
		return geo.Point{}, false
	}
	a, z := line[0], line[len(line)-1]
	return geo.Point{(a[0] + z[0]) / 2, (a[1] + z[1]) / 2}, true
}

// dropOutOfSequence descarta las anclas de OSM que caen lejos de las dos anclas
// vecinas en número cuando esas vecinas están cerca entre sí: un número mal
// ubicado al otro extremo de la calle. dropInconsistent no las ve si no hay otra
// ancla de la misma paridad a menos de 20 números. Las anclas de capas de lotes
// tampoco son oficiales y se tratan igual; las de GPS de entrega y de operadores
// no se tocan.
func (b *builder) dropOutOfSequence() int {
	const (
		maxGap       = 120   // números entre el ancla y cada vecina
		neighborsMax = 300.0 // las vecinas, cerca entre sí
		farFactor    = 2.5   // el ancla, a más de esto por la separación de las vecinas
		farMin       = 250.0
	)
	dropped := 0
	for _, s := range b.streets {
		if len(s.Anchors) < 3 {
			continue
		}
		a := append([]snapshot.Anchor{}, s.Anchors...)
		sort.SliceStable(a, func(i, j int) bool { return a[i].Number < a[j].Number })
		bad := map[int]bool{}
		for i := 1; i+1 < len(a); i++ {
			if !strings.HasPrefix(a[i].Ref, "osm:") && !strings.HasPrefix(a[i].Ref, "lote:") && !strings.HasPrefix(a[i].Ref, "rango:") {
				continue
			}
			p, x, q := a[i-1], a[i], a[i+1]
			if x.Number-p.Number > maxGap || q.Number-x.Number > maxGap {
				continue
			}
			pq := geo.DistanceM(p.Point, q.Point)
			if pq > neighborsMax {
				continue
			}
			far := math.Max(farMin, farFactor*pq)
			if geo.DistanceM(x.Point, p.Point) > far && geo.DistanceM(x.Point, q.Point) > far {
				bad[i] = true
			}
		}
		if len(bad) == 0 {
			continue
		}
		kept := a[:0]
		for i, x := range a {
			if !bad[i] {
				kept = append(kept, x)
			}
		}
		dropped += len(bad)
		s.Anchors = kept
	}
	return dropped
}

// loadVerified lee de la base la última observación oro de cada dirección canónica
// (el pin de operador gana al GPS de entrega). Las que tienen calle y número se suman
// además como anclas y reemplazan a las de OSM con el mismo número.
func (b *builder) loadVerified(dsn string) ([]snapshot.Verified, map[string]int, error) {
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return nil, nil, err
	}
	defer conn.Close(ctx)
	rows, err := conn.Query(ctx, `
		SELECT DISTINCT ON (ca.id) ca.address_hash, coalesce(ca.ubigeo_code,''), coalesce(ca.street_id,0),
		       coalesce(ca.house_number,''), ST_X(o.location), ST_Y(o.location), o.method, o.id
		FROM canonical_addresses ca JOIN observations o ON o.canonical_address_id = ca.id
		WHERE o.source_quality = 'oro'
		ORDER BY ca.id, (o.method = 'pin_operador') DESC, o.created_at DESC`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	byID := map[int]*snapshot.Street{}
	for _, s := range b.streets {
		byID[s.ID] = s
	}
	st := map[string]int{}
	var out []snapshot.Verified
	for rows.Next() {
		var hash, ubigeo, number, method string
		var streetID, obsID int64
		var lng, lat float64
		if err := rows.Scan(&hash, &ubigeo, &streetID, &number, &lng, &lat, &method, &obsID); err != nil {
			return nil, nil, err
		}
		p := geo.Point{lng, lat}
		ref := fmt.Sprintf("obs:%d", obsID)
		out = append(out, snapshot.Verified{KeyHash: hash, Ubigeo: ubigeo, Point: p, Method: method, Ref: ref})
		st[method]++
		n, err := strconv.Atoi(strings.TrimRightFunc(number, func(r rune) bool { return r < '0' || r > '9' }))
		s := byID[int(streetID)]
		if err != nil || s == nil {
			continue
		}
		kept := s.Anchors[:0]
		for _, a := range s.Anchors {
			if a.Number != n {
				kept = append(kept, a)
			}
		}
		s.Anchors = append(kept, snapshot.Anchor{Number: n, Point: p, Ref: ref})
		st["como_ancla"]++
	}
	return out, st, rows.Err()
}

// loadGPS suma las direcciones oro de los datasets de GPS de entrega (ADR 0005) que
// no están en la partición excluida. Cada una entra como dirección verificada y, si
// su calle está en el snapshot con el mismo nombre y el punto cae a menos de
// anchorDistance, también como ancla de su número (reemplaza al ancla de OSM con el
// mismo número). La partición sale de un hash de la dirección, así que una dirección
// de test nunca entra por otro archivo.
func (b *builder) loadGPS(paths []string, excludeSplit string, skip map[string]bool, plata, coherence bool) ([]snapshot.Verified, map[string]int, error) {
	byName := map[string][]*snapshot.Street{}
	byUbigeo := map[string][]*snapshot.Street{}
	for _, s := range b.streets {
		byName[s.Ubigeo+"|"+s.Key] = append(byName[s.Ubigeo+"|"+s.Key], s)
		byUbigeo[s.Ubigeo] = append(byUbigeo[s.Ubigeo], s)
	}
	st := map[string]int{}
	seen := map[string]bool{}
	var out []snapshot.Verified
	var waiting []*unconfirmed
	for _, path := range paths {
		path = strings.TrimSpace(path)
		if !strings.HasPrefix(filepath.ToSlash(filepath.Clean(path)), "data/private/") {
			return nil, nil, fmt.Errorf("%s: el GPS de entrega solo se lee desde data/private/", path)
		}
		rows, err := golden.ReadFile(path)
		if err != nil {
			return nil, nil, err
		}
		for _, r := range rows {
			isPlata := r.VerificationMethod == "gps_entrega_plata"
			isCandidate := r.VerificationMethod == "gps_entrega_candidata" || r.VerificationMethod == "gps_entrega_repetida"
			if r.VerificationMethod != "gps_entrega_oro" && !(plata && isPlata) && !(coherence && isCandidate) {
				continue
			}
			if excludeSplit == "all" || excludeSplit != "" && r.Split == excludeSplit {
				st["excluida_"+r.Split]++
				continue
			}
			if skip[r.ID] {
				st["excluida_validacion"]++
				continue
			}
			lat, err1 := strconv.ParseFloat(r.Lat, 64)
			lng, err2 := strconv.ParseFloat(r.Lng, 64)
			if err1 != nil || err2 != nil {
				st["sin_coordenada"]++
				continue
			}
			n := b.norm.Normalize(normalizer.Request{Address: r.RawAddress, District: r.DistrictField,
				Province: r.ProvinceField, Department: r.DepartmentField})
			if n.MatchKey == "" || n.Location.Ubigeo == "" {
				st["sin_parseo"]++
				continue
			}
			hash := snapshot.AddressKeyHash(n.MatchKey, n.Location.Ubigeo)
			if seen[hash] {
				st["repetida"]++
				continue
			}
			seen[hash] = true
			p := geo.Point{lng, lat}
			ref := "gps:" + r.ID
			if isPlata || isCandidate {
				ref = "gpsp:" + r.ID
			} else {
				out = append(out, snapshot.Verified{KeyHash: hash, Ubigeo: n.Location.Ubigeo, Point: p, Method: "gps_entrega", Ref: ref})
			}

			c := n.Components
			m := reNum.FindStringSubmatch(c.Number)
			if c.StreetName == "" || m == nil {
				st["sin_calle_o_numero"]++
				continue
			}
			num, _ := strconv.Atoi(m[1])
			cands := b.byKey[streetKey(n.Location.Ubigeo, c.StreetType, txt.Key(c.StreetName))]
			if len(cands) == 0 {
				cands = byName[n.Location.Ubigeo+"|"+txt.Key(c.StreetName)]
			}
			// El texto suele acortar el nombre ("Av. Larco" por "Avenida José Larco").
			// Vale una calle de nombre parecido solo si la entrega cae junto a ella.
			similar := false
			if len(cands) == 0 && coherence {
				for _, x := range byUbigeo[n.Location.Ubigeo] {
					if SameStreetName(txt.Key(c.StreetName), x) {
						cands = append(cands, x)
					}
				}
				similar = true
			}
			s, d := nearest(p, cands)
			if s != nil && similar {
				if d > doorDistance {
					s = nil
				} else {
					st["calle_por_nombre_parecido"]++
				}
			}
			if s == nil {
				st["calle_no_encontrada"]++
				continue
			}
			if d > anchorDistance {
				st["lejos_de_su_calle"]++
				continue
			}
			if isPlata || isCandidate {
				// Las anclas sin confirmar se deciden al final, cuando la calle ya
				// tiene las de oro y se conocen las demás plata.
				waiting = append(waiting, &unconfirmed{street: s, number: num, point: p, id: r.ID, distance: d,
					candidate: isCandidate, repeated: r.VerificationMethod == "gps_entrega_repetida", similar: similar})
				continue
			}
			kept := s.Anchors[:0]
			for _, a := range s.Anchors {
				if a.Number != num {
					kept = append(kept, a)
				}
			}
			s.Anchors = append(kept, snapshot.Anchor{Number: num, Point: p, Ref: ref})
			st["como_ancla"]++
		}
	}
	b.addUnconfirmed(waiting, coherence, st)
	return out, st, nil
}

// unconfirmed es una dirección de GPS que no llega a oro y espera a ser ancla.
type unconfirmed struct {
	street    *snapshot.Street
	number    int
	point     geo.Point
	id        string
	distance  float64 // a su calle
	candidate bool    // descartada por internal/truth (si no, es plata)
	repeated  bool    // candidata con entregas que coinciden en días distintos
	similar   bool    // su calle se encontró por nombre parecido, no igual
	verdict   int     // decisión de un operador: 1 confirmada, -1 rechazada, 0 ninguna
}

// Reglas de coherencia de un ancla de GPS sin confirmar. Medidas contra las puertas
// oficiales del mismo número (catastro de Miraflores y capas de Surco, Barranco y el
// Cercado), a 50 m o menos: plata coherente 99.8 % (576), candidata repetida 99.6 %
// (250), candidata coherente 100 % (338). Sin ellas: plata a doorDistance o menos
// 95.7 % (599), plata más lejos 12 % (181), candidata 86 % (459).
const (
	doorDistance       = 25.0 // metros a su calle
	coherentDistance   = 40.0 // metros a donde la ubican sus vecinos
	coherentGap        = 400  // salto máximo de numeración entre los dos vecinos
	coherentNearNumber = 20   // diferencia máxima con el vecino de número más cercano
)

// addUnconfirmed suma como anclas las direcciones plata y las candidatas. Ninguna
// reemplaza a un ancla con el mismo número. Con coherence:
//
//   - nada entra a más de doorDistance de su calle;
//   - una plata coherente con los números vecinos, o una candidata repetida o
//     coherente, entra como ancla confirmada ("gpsc:");
//   - una plata sin vecinos que la confirmen entra como plata ("gpsp:"), salvo que
//     su calle se haya encontrado por nombre parecido;
//   - las demás candidatas no entran.
//
// Sin coherence solo entran las plata, como antes.
//
// La decisión de un operador en la cola de puertas manda sobre estas reglas: la
// puerta que confirmó entra como ancla confirmada y sirve de apoyo a las demás; la
// que rechazó no entra. Con coherence, las que quedan sin confirmar y cuyo número
// nadie más ubica se anotan para la cola (addPending).
func (b *builder) addUnconfirmed(waiting []*unconfirmed, coherence bool, st map[string]int) {
	name := func(s *snapshot.Street) string { return streetKey(s.Ubigeo, s.Type, s.Key) }
	for _, u := range waiting {
		u.verdict = b.verdict(u)
	}
	// Primero las confirmadas por un operador: su punto gana el número.
	sort.SliceStable(waiting, func(i, j int) bool { return waiting[i].verdict > waiting[j].verdict })
	// Apoyo: las anclas que ya tiene la calle (todas sus componentes), las plata
	// cuya calle se encontró con el nombre igual y lo que confirmó un operador.
	support := map[string][]snapshot.Anchor{}
	if coherence {
		for _, s := range b.streets {
			support[name(s)] = append(support[name(s)], s.Anchors...)
		}
		for _, u := range waiting {
			if (u.verdict > 0 || u.verdict == 0 && !u.candidate && !u.similar) && u.distance <= doorDistance {
				support[name(u.street)] = append(support[name(u.street)], snapshot.Anchor{Number: u.number, Point: u.point})
			}
		}
	}
	for _, u := range waiting {
		s := u.street
		if u.verdict < 0 {
			st["rechazada_por_operador"]++
			continue
		}
		ref := "gpsp:" + u.id
		if u.verdict > 0 {
			ref = "gpsc:" + u.id
		}
		located := taken(s, u.number)
		if coherence {
			if u.distance > doorDistance {
				st["sin_confirmar_lejos_de_su_calle"]++
				continue
			}
			ok := u.verdict > 0 || u.repeated || coherent(support[name(s)], u.number, u.point)
			if u.candidate && !ok {
				st["candidata_sin_confirmar"]++
				if !located {
					b.addPending(u, "candidata")
				}
				continue
			}
			if u.similar && !ok {
				// Con la calle hallada por nombre parecido, la plata sin confirmar
				// acierta el 87 % (106) contra el 96 % con el nombre igual.
				st["nombre_parecido_sin_confirmar"]++
				if !located {
					b.addPending(u, "nombre_parecido")
				}
				continue
			}
			if ok {
				ref = "gpsc:" + u.id
			}
		}
		if located {
			st["plata_numero_ya_ubicado"]++
			continue
		}
		s.Anchors = append(s.Anchors, snapshot.Anchor{Number: u.number, Point: u.point, Ref: ref})
		if coherence && strings.HasPrefix(ref, "gpsp:") {
			b.addPending(u, "plata")
		}
		switch {
		case u.verdict > 0:
			st["confirmada_por_operador_como_ancla"]++
		case strings.HasPrefix(ref, "gpsc:") && u.candidate:
			st["candidata_confirmada_como_ancla"]++
		case strings.HasPrefix(ref, "gpsc:"):
			st["plata_coherente_como_ancla"]++
		default:
			st["plata_como_ancla"]++
		}
	}
}

// coherent dice si un punto cae donde los números vecinos de su calle ubican su
// número: cerca de la interpolación entre los dos vecinos de su misma paridad o
// cerca del vecino de numeración más próxima.
func coherent(anchors []snapshot.Anchor, number int, p geo.Point) bool {
	var lo, hi, near *snapshot.Anchor
	nearGap := 0
	for i := range anchors {
		a := &anchors[i]
		if a.Number == number {
			continue
		}
		gap := a.Number - number
		if gap < 0 {
			gap = -gap
		}
		if near == nil || gap < nearGap {
			near, nearGap = a, gap
		}
		if a.Number%2 != number%2 {
			continue
		}
		if a.Number < number && (lo == nil || a.Number > lo.Number) {
			lo = a
		}
		if a.Number > number && (hi == nil || a.Number < hi.Number) {
			hi = a
		}
	}
	if near != nil && nearGap <= coherentNearNumber && geo.DistanceM(p, near.Point) <= coherentDistance {
		return true
	}
	if lo == nil || hi == nil || hi.Number-lo.Number > coherentGap {
		return false
	}
	t := float64(number-lo.Number) / float64(hi.Number-lo.Number)
	at := geo.Point{lo.Point[0] + t*(hi.Point[0]-lo.Point[0]), lo.Point[1] + t*(hi.Point[1]-lo.Point[1])}
	return geo.DistanceM(p, at) <= coherentDistance
}

// loadManualStreets suma las calles trazadas a mano en el admin como tramos: si una
// toca a una calle de OSM con el mismo nombre, la extiende; si no, es una calle nueva.
func (b *builder) loadManualStreets(dsn string) (int, error) {
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return 0, err
	}
	defer conn.Close(ctx)
	rows, err := conn.Query(ctx, `SELECT id, ubigeo_code, street_type, name, ST_AsGeoJSON(geom)
		FROM manual_streets WHERE deleted_at IS NULL ORDER BY id`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var id int64
		var ubigeo, typ, name, gj string
		if err := rows.Scan(&id, &ubigeo, &typ, &name, &gj); err != nil {
			return 0, err
		}
		var g struct {
			Coordinates [][2]float64 `json:"coordinates"`
		}
		if err := json.Unmarshal([]byte(gj), &g); err != nil || len(g.Coordinates) < 2 {
			continue
		}
		ctyp, display := b.streetName(strings.TrimSpace(typ + " " + name))
		if display == "" {
			log.Printf("calle trazada %d: el nombre %q no se pudo normalizar, se omite", id, name)
			continue
		}
		line := make([]geo.Point, len(g.Coordinates))
		for i, c := range g.Coordinates {
			line[i] = geo.Point{c[0], c[1]}
		}
		k := streetKey(ubigeo, ctyp, txt.Key(display))
		grp := b.groups[k]
		if grp == nil {
			grp = &group{ubigeo: ubigeo, typ: ctyp, display: display, aliases: map[string]bool{}}
			b.groups[k] = grp
			b.order = append(b.order, k)
		}
		grp.lines = append(grp.lines, line)
		grp.refs = append(grp.refs, "m"+strconv.FormatInt(id, 10))
		n++
	}
	return n, rows.Err()
}

// loadManualEdits suma los números de puerta puestos a mano (reemplazan al ancla de
// OSM del mismo número) y las cuadras numeradas por operadores.
func (b *builder) loadManualEdits(dsn string) (map[string]int, error) {
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return nil, err
	}
	defer conn.Close(ctx)
	byID := map[int]*snapshot.Street{}
	for _, s := range b.streets {
		byID[s.ID] = s
	}
	st := map[string]int{}
	rows, err := conn.Query(ctx, `SELECT id, street_id, house_number, ST_X(location), ST_Y(location)
		FROM manual_anchors WHERE deleted_at IS NULL ORDER BY id`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id, streetID int64
		var number int
		var lng, lat float64
		if err := rows.Scan(&id, &streetID, &number, &lng, &lat); err != nil {
			rows.Close()
			return nil, err
		}
		s := byID[int(streetID)]
		if s == nil {
			st["numero_sin_calle"]++
			continue
		}
		kept := s.Anchors[:0]
		for _, a := range s.Anchors {
			if a.Number != number {
				kept = append(kept, a)
			}
		}
		s.Anchors = append(kept, snapshot.Anchor{Number: number, Point: geo.Point{lng, lat}, Ref: "manual:" + strconv.FormatInt(id, 10)})
		st["numeros"]++
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows, err = conn.Query(ctx, `SELECT street_id, hundred, ST_X(location), ST_Y(location)
		FROM block_marks WHERE deleted_at IS NULL ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var streetID int64
		var hundred int
		var lng, lat float64
		if err := rows.Scan(&streetID, &hundred, &lng, &lat); err != nil {
			return nil, err
		}
		s := byID[int(streetID)]
		if s == nil {
			st["cuadra_sin_calle"]++
			continue
		}
		s.Marks = append(s.Marks, snapshot.BlockMark{Hundred: hundred, Point: geo.Point{lng, lat}})
		st["cuadras"]++
	}
	return st, rows.Err()
}

// minAliasConfirmations es cuántos operadores distintos deben confirmar un alias.
const minAliasConfirmations = 2

// loadAliases promueve los alias candidatos con confirmaciones de operadores
// distintos y sin conflicto (el mismo alias apuntando a otra calle del distrito, o
// siendo el nombre canónico de otra calle), y suma los promovidos al snapshot.
func (b *builder) loadAliases(dsn string) (int, int, error) {
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return 0, 0, err
	}
	defer conn.Close(ctx)
	tag, err := conn.Exec(ctx, `
		WITH support AS (
			SELECT street_id, ubigeo_code, normalized_alias, count(DISTINCT created_by) AS n
			FROM street_aliases WHERE source = 'operador' AND status = 'candidate' GROUP BY 1, 2, 3
		), ok AS (
			SELECT s.* FROM support s
			WHERE s.n >= $1
			  AND NOT EXISTS (SELECT 1 FROM street_aliases o WHERE o.ubigeo_code = s.ubigeo_code
			                  AND o.normalized_alias = s.normalized_alias AND o.street_id <> s.street_id AND o.status <> 'rejected')
			  AND NOT EXISTS (SELECT 1 FROM streets t WHERE t.ubigeo_code = s.ubigeo_code
			                  AND t.normalized_name = s.normalized_alias AND t.id <> s.street_id)
		)
		UPDATE street_aliases a SET status = 'promoted'
		FROM ok WHERE a.street_id = ok.street_id AND a.normalized_alias = ok.normalized_alias AND a.status = 'candidate'`,
		minAliasConfirmations)
	if err != nil {
		return 0, 0, err
	}
	rows, err := conn.Query(ctx, `SELECT DISTINCT street_id, normalized_alias FROM street_aliases WHERE status = 'promoted'`)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()
	byID := map[int]*snapshot.Street{}
	for _, s := range b.streets {
		byID[s.ID] = s
	}
	total := 0
	for rows.Next() {
		var id int64
		var alias string
		if err := rows.Scan(&id, &alias); err != nil {
			return 0, 0, err
		}
		if s := byID[int(id)]; s != nil {
			s.Promoted = append(s.Promoted, alias)
			total++
		}
	}
	return int(tag.RowsAffected()), total, rows.Err()
}

// nearest elige la componente más cercana al punto y su distancia.
func nearest(p geo.Point, cands []*snapshot.Street) (*snapshot.Street, float64) {
	var best *snapshot.Street
	bestD := 1e18
	for _, s := range cands {
		for _, l := range s.Lines {
			if d := geo.LineDistanceM(p, l); d < bestD {
				best, bestD = s, d
			}
		}
	}
	return best, bestD
}

// Regla de cercanía: un punto sin calle anotada se asigna a la calle más cercana
// solo si está pegado a ella y la siguiente calle de otro nombre queda claramente
// más lejos (en una esquina no se sabe a cuál de las dos pertenece).
const (
	nearMaxDistance = 40.0 // metros a la calle
	nearRatio       = 2.0  // la segunda calle debe estar a más de nearRatio veces...
	nearMargin      = 15.0 // ...más este margen en metros
	gridCell        = 0.001
)

type streetGrid map[[2]int][]*snapshot.Street

func gridKey(p geo.Point) [2]int {
	return [2]int{int(math.Floor(p[0] / gridCell)), int(math.Floor(p[1] / gridCell))}
}

// streetGrid indexa las calles por celda (~110 m) para buscar las cercanas a un punto.
func (b *builder) streetGrid() streetGrid {
	g := streetGrid{}
	for _, s := range b.streets {
		seen := map[[2]int]bool{}
		for _, l := range s.Lines {
			for i := 1; i < len(l); i++ {
				steps := int(geo.DistanceM(l[i-1], l[i])/50) + 1
				for k := 0; k <= steps; k++ {
					t := float64(k) / float64(steps)
					c := gridKey(geo.Point{l[i-1][0] + t*(l[i][0]-l[i-1][0]), l[i-1][1] + t*(l[i][1]-l[i-1][1])})
					if !seen[c] {
						seen[c] = true
						g[c] = append(g[c], s)
					}
				}
			}
		}
	}
	return g
}

// near devuelve la calle que la regla de cercanía asigna al punto, o nil.
func (g streetGrid) near(p geo.Point) *snapshot.Street {
	c := gridKey(p)
	var best *snapshot.Street
	d1, d2 := math.Inf(1), math.Inf(1)
	byName := map[string]float64{} // distancia mínima por nombre
	owner := map[string]*snapshot.Street{}
	for dx := -1; dx <= 1; dx++ {
		for dy := -1; dy <= 1; dy++ {
			for _, s := range g[[2]int{c[0] + dx, c[1] + dy}] {
				d := math.Inf(1)
				for _, l := range s.Lines {
					d = math.Min(d, geo.LineDistanceM(p, l))
				}
				if cur, ok := byName[s.Key]; !ok || d < cur {
					byName[s.Key], owner[s.Key] = d, s
				}
			}
		}
	}
	for k, d := range byName {
		switch {
		case d < d1:
			best, d1, d2 = owner[k], d, d1
		case d < d2:
			d2 = d
		}
	}
	if best == nil || d1 > nearMaxDistance || d2 < nearRatio*d1+nearMargin {
		return nil
	}
	return best
}

// checkNearest mide la regla de cercanía contra los puntos que sí traen la calle
// anotada: cuántos asigna y en cuántos coincide con el nombre anotado.
func (b *builder) checkNearest(g streetGrid, els []osmElement) (tried, right int) {
	for _, e := range els {
		_, display := b.streetName(e.Tags["addr:street"])
		if display == "" {
			continue
		}
		lat, lng := e.Lat, e.Lon
		if e.Center != nil {
			lat, lng = e.Center.Lat, e.Center.Lon
		}
		s := g.near(geo.Point{lng, lat})
		if s == nil {
			continue
		}
		tried++
		key := txt.Key(display)
		if s.Key == key {
			right++
			continue
		}
		for _, a := range s.Aliases {
			if a == key {
				right++
				break
			}
		}
	}
	return tried, right
}

// addHouseNumbers suma como anclas los puntos con número de puerta y sin calle
// anotada que la regla de cercanía puede asignar.
func (b *builder) addHouseNumbers(g streetGrid, els []osmElement) map[string]int {
	st := map[string]int{}
	for _, e := range els {
		// Con addr:plot el número es el del lote dentro de su manzana, no el de la puerta.
		if e.Tags["addr:plot"] != "" {
			st["es_lote"]++
			continue
		}
		m := reNum.FindStringSubmatch(strings.TrimSpace(e.Tags["addr:housenumber"]))
		if m == nil {
			st["numero_no_simple"]++
			continue
		}
		num, _ := strconv.Atoi(m[1])
		lat, lng := e.Lat, e.Lon
		if e.Center != nil {
			lat, lng = e.Center.Lat, e.Center.Lon
		}
		p := geo.Point{lng, lat}
		s := g.near(p)
		if s == nil {
			st["sin_calle_clara"]++
			continue
		}
		s.Anchors = append(s.Anchors, snapshot.Anchor{Number: num, Point: p, Ref: "osm:" + e.Type[:1] + strconv.FormatInt(e.ID, 10) + ":cercania"})
		st["ok"]++
	}
	return st
}

// addAnchors asocia los puntos addr:* a su calle (mismo distrito y nombre).
func (b *builder) addAnchors(els []osmElement, excluded map[string]bool) map[string]int {
	st := map[string]int{}
	byName := map[string][]*snapshot.Street{} // ubigeo|key, cualquier tipo y componente
	for _, s := range b.streets {
		byName[s.Ubigeo+"|"+s.Key] = append(byName[s.Ubigeo+"|"+s.Key], s)
	}
	for _, e := range els {
		id := e.Type[:1] + strconv.FormatInt(e.ID, 10)
		if excluded[id] {
			st["excluido_test"]++
			continue
		}
		m := reNum.FindStringSubmatch(strings.TrimSpace(e.Tags["addr:housenumber"]))
		if m == nil {
			st["numero_no_simple"]++
			continue
		}
		num, _ := strconv.Atoi(m[1])
		lat, lng := e.Lat, e.Lon
		if e.Center != nil {
			lat, lng = e.Center.Lat, e.Center.Lon
		}
		p := geo.Point{lng, lat}
		codes := b.districts.Locate(p)
		if len(codes) != 1 {
			st["sin_distrito"]++
			continue
		}
		typ, display := b.streetName(e.Tags["addr:street"])
		if display == "" {
			st["calle_no_parseable"]++
			continue
		}
		cands := b.byKey[streetKey(codes[0], typ, txt.Key(display))]
		if len(cands) == 0 {
			cands = byName[codes[0]+"|"+txt.Key(display)]
		}
		s, d := nearest(p, cands)
		if s == nil {
			st["sin_calle"]++
			continue
		}
		if d > anchorDistance {
			st["lejos_de_su_calle"]++
			continue
		}
		s.Anchors = append(s.Anchors, snapshot.Anchor{Number: num, Point: p, Ref: "osm:" + id})
		st["ok"]++
	}
	return st
}

func (b *builder) areas(els []osmElement) []snapshot.Area {
	seen := map[string]bool{}
	var out []snapshot.Area
	for _, e := range els {
		lat, lng := e.Lat, e.Lon
		if e.Center != nil {
			lat, lng = e.Center.Lat, e.Center.Lon
		}
		p := geo.Point{lng, lat}
		codes := b.districts.Locate(p)
		if len(codes) != 1 {
			continue
		}
		key := AreaKey(e.Tags["name"])
		if key == "" || seen[codes[0]+"|"+key] {
			continue
		}
		seen[codes[0]+"|"+key] = true
		out = append(out, snapshot.Area{Ubigeo: codes[0], Name: e.Tags["name"], Key: key, Point: p})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Ubigeo+out[i].Key < out[j].Ubigeo+out[j].Key })
	return out
}

// AreaKey quita el marcador (Urb., AA.HH., Asoc.…) y devuelve la clave del nombre.
func AreaKey(name string) string {
	k := txt.Key(name)
	for _, m := range areaMarkers {
		if strings.HasPrefix(k, m+" ") {
			return strings.TrimPrefix(k, m+" ")
		}
	}
	return k
}
