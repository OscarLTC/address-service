package snapbuild

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"addrsvc/internal/geo"
	"addrsvc/internal/snapshot"
	"addrsvc/internal/txt"
)

// lotDistance es la distancia máxima del centro de un lote a su calle: un lote
// de esquina o de fondo puede quedar más lejos que una puerta, pero no tanto.
const lotDistance = 60.0

// lotDuplicateDistance: el mismo número en la misma calle en dos lotes más
// separados que esto no se sabe a cuál corresponde, y no entra ninguno.
const lotDuplicateDistance = 40.0

// loadLotes suma como anclas los números de puerta de una capa de lotes descargada
// con cmd/lotesfetch (data/lotes/<ubigeo>/lotes.geojson). Cada lote va a la calle
// cercana del distrito con el mismo nombre, y el ancla es el punto medio del lado
// del lote que da a esa calle (su fachada).
//
// Una capa puede traer puertas como puntos; el punto es el ancla. Si además no dice
// la vía (_meta.asignar_calle = "cercania"), la calle sale de la regla de cercanía,
// que descarta las puertas de esquina.
//
// Las capas de lotes no son la numeración oficial: un ancla de lote nunca
// reemplaza a otra que ya ubique el mismo número, y el GPS de entrega oro, que se
// carga después, la reemplaza a ella.
func (b *builder) loadLotes(dir string) (map[string]int, string, error) {
	data, err := os.ReadFile(filepath.Join(dir, "lotes.geojson"))
	if err != nil {
		return nil, "", err
	}
	var fc struct {
		Meta     map[string]string `json:"_meta"`
		Features []struct {
			ID       any `json:"id"`
			Geometry struct {
				Type        string          `json:"type"`
				Coordinates json.RawMessage `json:"coordinates"`
			} `json:"geometry"`
			Properties map[string]any `json:"properties"`
		} `json:"features"`
	}
	if err := json.Unmarshal(data, &fc); err != nil {
		return nil, "", err
	}
	ubigeo, viaField, numField := fc.Meta["ubigeo"], fc.Meta["via"], fc.Meta["numero"]
	if ubigeo == "" || viaField == "" || numField == "" {
		return nil, "", fmt.Errorf("lotes.geojson sin _meta.ubigeo, _meta.via o _meta.numero")
	}

	type cand struct {
		s    *snapshot.Street
		bbox [4]float64 // minLng, minLat, maxLng, maxLat
	}
	var streets []cand
	for _, s := range b.streets {
		if s.Ubigeo != ubigeo {
			continue
		}
		bb := [4]float64{math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)}
		for _, l := range s.Lines {
			for _, p := range l {
				bb[0], bb[1] = math.Min(bb[0], p[0]), math.Min(bb[1], p[1])
				bb[2], bb[3] = math.Max(bb[2], p[0]), math.Max(bb[3], p[1])
			}
		}
		streets = append(streets, cand{s, bb})
	}
	// Margen de lotDistance en grados, holgado.
	const margin = lotDistance / 100000

	type key struct {
		s   *snapshot.Street
		num int
	}
	type pending struct {
		a    snapshot.Anchor
		drop bool
	}
	var grid streetGrid
	if fc.Meta["asignar_calle"] == "cercania" {
		grid = b.streetGrid()
	}
	// Los rangos por cuadra (cmd/iclfetch -rangos) son extremos de cuadra, no
	// puertas: llevan su propia fuente.
	refKind := "lote"
	if fc.Meta["tipo"] == "rango" {
		refKind = "rango"
	}
	added := map[key]*pending{}
	var order []key
	st := map[string]int{}
	for _, f := range fc.Features {
		via, _ := f.Properties[viaField].(string)
		numText, _ := f.Properties[numField].(string)
		numText = strings.TrimSpace(numText)
		num, err := strconv.Atoi(numText)
		if err != nil || num <= 0 {
			st["numero_no_simple"]++
			continue
		}
		names := lotStreetNames(via)
		if len(names) == 0 && grid == nil {
			st["sin_via"]++
			continue
		}
		ring := outerRing(f.Geometry.Type, f.Geometry.Coordinates)
		if f.Geometry.Type == "Point" {
			if p, ok := midpoint(f.Geometry.Type, f.Geometry.Coordinates); ok {
				ring = []geo.Point{p}
			}
		}
		if len(ring) == 0 || f.Geometry.Type != "Point" && len(ring) < 3 {
			st["sin_geometria"]++
			continue
		}
		c := ringCenter(ring)
		if codes := b.districts.Locate(c); len(codes) != 1 || codes[0] != ubigeo {
			st["fuera_del_distrito"]++
			continue
		}
		var keys []string
		for _, n := range names {
			keys = append(keys, txt.Key(n))
		}
		var best *snapshot.Street
		bestD := math.Inf(1)
		if len(names) == 0 {
			if s := grid.near(c); s != nil && s.Ubigeo == ubigeo {
				_, bestD = nearest(c, []*snapshot.Street{s})
				best = s
			}
		}
		for _, x := range streets {
			if len(names) == 0 {
				break
			}
			if c[0] < x.bbox[0]-margin || c[0] > x.bbox[2]+margin || c[1] < x.bbox[1]-margin || c[1] > x.bbox[3]+margin {
				continue
			}
			if !lotNameMatches(keys, x.s) {
				continue
			}
			if _, d := nearest(c, []*snapshot.Street{x.s}); d < bestD {
				best, bestD = x.s, d
			}
		}
		if best == nil {
			st["calle_no_encontrada"]++
			continue
		}
		if bestD > lotDistance {
			st["lejos_de_su_calle"]++
			continue
		}
		pt := facade(ring, best)
		k := key{best, num}
		if p := added[k]; p != nil {
			if geo.DistanceM(p.a.Point, pt) > lotDuplicateDistance {
				p.drop = true
			}
			st["repetido"]++
			continue
		}
		added[k] = &pending{a: snapshot.Anchor{Number: num, Point: pt, Ref: refKind + ":" + fmt.Sprint(f.ID)}}
		order = append(order, k)
	}
	for _, k := range order {
		p := added[k]
		if p.drop {
			st["repetido_lejos_descartado"]++
			continue
		}
		taken := false
		for _, a := range k.s.Anchors {
			taken = taken || a.Number == k.num
		}
		if taken {
			st["numero_ya_ubicado"]++
			continue
		}
		k.s.Anchors = append(k.s.Anchors, p.a)
		st["ok"]++
	}
	source := fc.Meta["provider"] + " (" + fc.Meta["source"] + ", descargada " + fc.Meta["downloaded"] + ")"
	return st, source, nil
}

// lotStreetNames devuelve los nombres con que puede estar la vía en el snapshot.
// La capa escribe a veces la Ñ como "¥" y la Ü como "š" (otra página de códigos) y anota entre
// paréntesis el nombre anterior o el nuevo ("D (ISABEL GRANDA)", "MARTIN (ANTES
// CA. A) DUGARD"): valen el nombre sin el paréntesis y, si es otro nombre, el de
// adentro.
func lotStreetNames(via string) []string {
	via = strings.NewReplacer("¥", "Ñ", "š", "Ü").Replace(via)
	var out []string
	add := func(s string) {
		if s = lotStreetName(s); s != "" {
			out = append(out, s)
		}
	}
	i, j := strings.Index(via, "("), strings.Index(via, ")")
	if i < 0 || j < i {
		add(via)
		return out
	}
	add(via[:i] + " " + via[j+1:])
	if inner := strings.TrimSpace(via[i+1 : j]); !strings.HasPrefix(strings.ToUpper(inner), "ANTES") {
		add(inner)
	}
	return out
}

// lotStreetName pasa el nombre de vía de la capa ("VELASCO ASTETE, ALEJANDRO",
// "NIÑA, LA") al orden de uso ("ALEJANDRO VELASCO ASTETE", "LA NIÑA").
func lotStreetName(via string) string {
	via = strings.Join(strings.Fields(via), " ")
	if i := strings.Index(via, ","); i >= 0 {
		head, tail := strings.TrimSpace(via[:i]), strings.TrimSpace(via[i+1:])
		if tail == "" {
			return head
		}
		return tail + " " + head
	}
	return via
}

// lotNameMatches indica si uno de los nombres de la capa es el de la calle o el de
// uno de sus alias, escrito más largo, más corto o con otra grafía ("BAYOBAR" y
// "BAYOVAR").
func lotNameMatches(keys []string, s *snapshot.Street) bool {
	for _, k := range keys {
		if lotSameName(k, s.Key) {
			return true
		}
		for _, a := range s.Aliases {
			if lotSameName(k, a) {
				return true
			}
		}
	}
	return false
}

// SameStreetName indica si key (txt.Key de un nombre de vía) puede ser el nombre de
// la calle o de uno de sus alias, escrito más corto, más largo o con otra grafía.
// Solo es evidencia junto con la posición: sola, confunde calles de nombre parecido.
func SameStreetName(key string, s *snapshot.Street) bool {
	return key != "" && lotNameMatches([]string{key}, s)
}

// lotSameName es sameName con tolerancia a la grafía: cada palabra significativa
// del nombre más corto tiene en el otro una igual, de la misma fonética, a una
// letra de distancia si es larga, o una que empieza con ella: la capa recorta los
// nombres largos ("SALAZAR BAR", "AUGU WIESE").
func lotSameName(a, b string) bool {
	if sameName(a, b) {
		return true
	}
	wa, wb := nameWords(a), nameWords(b)
	if len(wa) == 0 || len(wb) == 0 {
		return false
	}
	for w := range kindWords {
		if wa[w] != wb[w] {
			return false
		}
	}
	if len(wa) > len(wb) {
		wa, wb = wb, wa
	}
	for w := range wa {
		found := false
		for v := range wb {
			if wordsAlike(w, v) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func wordsAlike(a, b string) bool {
	if a == b || txt.Phonetic(a) == txt.Phonetic(b) {
		return true
	}
	if len(a) >= 6 && len(b) >= 6 && txt.EditDistance(a, b) <= 1 {
		return true
	}
	return len(a) >= 3 && len(b) >= 3 && (strings.HasPrefix(a, b) || strings.HasPrefix(b, a))
}

// outerRing devuelve el anillo exterior de un Polygon o del primer polígono de un
// MultiPolygon.
func outerRing(typ string, raw json.RawMessage) []geo.Point {
	var rings [][][]float64
	switch typ {
	case "Polygon":
		if json.Unmarshal(raw, &rings) != nil {
			return nil
		}
	case "MultiPolygon":
		var mp [][][][]float64
		if json.Unmarshal(raw, &mp) != nil || len(mp) == 0 {
			return nil
		}
		rings = mp[0]
	default:
		return nil
	}
	if len(rings) == 0 {
		return nil
	}
	var out []geo.Point
	for _, c := range rings[0] {
		if len(c) >= 2 {
			out = append(out, geo.Point{c[0], c[1]})
		}
	}
	return out
}

// ringCenter es el promedio de los vértices (sin repetir el de cierre): basta para
// ubicar el lote en su distrito y elegir su calle.
func ringCenter(ring []geo.Point) geo.Point {
	n := len(ring)
	if n > 1 && ring[0] == ring[n-1] {
		n--
	}
	var x, y float64
	for _, p := range ring[:n] {
		x += p[0]
		y += p[1]
	}
	return geo.Point{x / float64(n), y / float64(n)}
}

// facade devuelve el punto medio del lado del lote más cercano a la calle.
func facade(ring []geo.Point, s *snapshot.Street) geo.Point {
	best := ringCenter(ring)
	bestD := math.Inf(1)
	for i := 1; i < len(ring); i++ {
		m := geo.Point{(ring[i-1][0] + ring[i][0]) / 2, (ring[i-1][1] + ring[i][1]) / 2}
		if _, d := nearest(m, []*snapshot.Street{s}); d < bestD {
			best, bestD = m, d
		}
	}
	return best
}
