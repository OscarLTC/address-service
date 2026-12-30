// Comando gpsdoors: mide cuántas puertas más se pueden ubicar con el GPS de entrega
// si se relajan las reglas de la verdad (ADR 0005). No cambia ningún dato: escribe
// una fila por puerta (calle y número) con lo que se necesita para probar reglas.
//
// Agrupa las entregas por puerta (calle del snapshot y número), no por el texto de
// la dirección, y para cada puerta calcula:
//
//   - su calidad con las reglas actuales (internal/truth);
//   - si sus entregas se repiten en días distintos aunque no pasen el control de la
//     llegada;
//   - si su punto es coherente con los números vecinos de la misma calle;
//   - la distancia a la puerta oficial del mismo número, donde hay catastro o capa de
//     lotes: esa es la verdad independiente con la que se evalúa cada regla.
//
// El snapshot debe construirse sin GPS de entrega y con las capas oficiales:
//
//	go run ./cmd/snapshotbuild -out data/snapshot/diag_sin_gps.snap -catastro data/catastro/150122 -lotes data/lotes/150140,data/lotes/150104,data/lotes/150101
//	go run ./cmd/gpsdoors -in data/private/emsd_gps_all.csv -snapshot data/snapshot/diag_sin_gps.snap -out data/private/puertas_gps.csv
package main

import (
	"encoding/csv"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"addrsvc/internal/catalog"
	"addrsvc/internal/geo"
	"addrsvc/internal/normalizer"
	"addrsvc/internal/snapbuild"
	"addrsvc/internal/snapshot"
	"addrsvc/internal/truth"
	"addrsvc/internal/txt"
)

const (
	clusterSpread = 30.0 // el mismo de internal/truth
	maxArrivalGap = 50.0
)

var reNum = regexp.MustCompile(`^(\d{1,5})\s*[A-Za-z]?$`)

type delivery struct {
	id, day, ubigeo string
	matchKey        string
	point           geo.Point
	arrival         *geo.Point
}

type door struct {
	key, ubigeo, street string // street: tipo|clave de la calle del snapshot
	number              int
	ds                  []delivery
	matchKeys           map[string]bool

	quality, reason string // reglas actuales, agrupando por puerta
	point           geo.Point
	hasPoint        bool
	goldByText      bool // alguna de sus direcciones ya es oro con la agrupación por texto
	similar         bool // la calle se encontró por nombre parecido, no igual
}

type anchor struct {
	number int
	point  geo.Point
}

func private(p string) bool {
	return strings.HasPrefix(filepath.ToSlash(filepath.Clean(p)), "data/private/")
}

func main() {
	in := flag.String("in", "data/private/emsd_gps_all.csv", "GPS de entrega exportado")
	snapPath := flag.String("snapshot", "data/snapshot/diag_sin_gps.snap", "snapshot sin GPS de entrega, con catastro y capas de lotes")
	out := flag.String("out", "data/private/puertas_gps.csv", "una fila por puerta")
	dataDir := flag.String("data", "data", "directorio de datos")
	unknownOut := flag.String("sin-calle", "", "si se indica, escribe los nombres de calle que no están en el snapshot y la calle sobre la que caen sus entregas (dentro de data/private/)")
	flag.Parse()
	if !private(*in) || !private(*out) || *unknownOut != "" && !private(*unknownOut) {
		log.Fatal("la entrada y la salida deben estar dentro de data/private/")
	}
	cat, err := catalog.Load(filepath.Join(*dataDir, "catalog", "ubigeos.json"))
	if err != nil {
		log.Fatal(err)
	}
	lex, err := normalizer.LoadLexicon(filepath.Join(*dataDir, "rules", "lexicon.json"))
	if err != nil {
		log.Fatal(err)
	}
	norm := normalizer.New(cat, lex, normalizer.Options{})
	districts, err := geo.LoadDistricts(filepath.Join(*dataDir, "geo", "districts.json"))
	if err != nil {
		log.Fatal(err)
	}
	snap, err := snapshot.Load(*snapPath)
	if err != nil {
		log.Fatal(err)
	}

	// Calles por distrito y nombre (también por alias), y anclas por calle.
	byKey := map[string][]*snapshot.Street{}
	byName := map[string][]*snapshot.Street{}
	official := map[string][]anchor{} // catastro y capas de lotes: la verdad
	osm := map[string][]anchor{}      // apoyo para la coherencia
	for i := range snap.Streets {
		s := &snap.Streets[i]
		byKey[s.Ubigeo+"|"+s.Type+"|"+s.Key] = append(byKey[s.Ubigeo+"|"+s.Type+"|"+s.Key], s)
		names := append([]string{s.Key}, s.Aliases...)
		names = append(names, s.Promoted...)
		for _, k := range names {
			byName[s.Ubigeo+"|"+k] = append(byName[s.Ubigeo+"|"+k], s)
		}
		sk := s.Ubigeo + "|" + s.Type + "|" + s.Key
		for _, a := range s.Anchors {
			switch {
			case strings.HasPrefix(a.Ref, "catastro:"), strings.HasPrefix(a.Ref, "lote:"):
				official[sk] = append(official[sk], anchor{a.Number, a.Point})
			case strings.HasPrefix(a.Ref, "osm:"):
				osm[sk] = append(osm[sk], anchor{a.Number, a.Point})
			}
		}
	}

	byUbigeo := map[string][]*snapshot.Street{}
	for i := range snap.Streets {
		byUbigeo[snap.Streets[i].Ubigeo] = append(byUbigeo[snap.Streets[i].Ubigeo], &snap.Streets[i])
	}
	unknown := map[string]*unknownStreet{}

	ds, err := read(*in)
	if err != nil {
		log.Fatal(err)
	}
	doors := map[string]*door{}
	var order []string
	stats := map[string]int{}
	for _, d := range ds {
		r := norm.Normalize(normalizer.Request{Address: d.address, Number: d.number, District: d.district,
			Province: d.province, Department: d.department, Ubigeo: d.ubigeoField})
		if r.MatchKey == "" || r.Location.Ubigeo == "" {
			stats["sin_parseo"]++
			continue
		}
		c := r.Components
		m := reNum.FindStringSubmatch(c.Number)
		if c.StreetName == "" || m == nil {
			stats["sin_calle_o_numero"]++
			continue
		}
		num, _ := strconv.Atoi(m[1])
		u := r.Location.Ubigeo
		cands := byKey[u+"|"+c.StreetType+"|"+txt.Key(c.StreetName)]
		if len(cands) == 0 {
			cands = byName[u+"|"+txt.Key(c.StreetName)]
		}
		// Nombre acortado o con otra grafía: vale si la entrega cae junto a la calle,
		// igual que en snapbuild.
		similar := false
		if len(cands) == 0 {
			for _, x := range byUbigeo[u] {
				if snapbuild.SameStreetName(txt.Key(c.StreetName), x) {
					cands = append(cands, x)
				}
			}
			similar = true
		}
		s := nearest(d.point, cands)
		if s != nil && similar {
			if lineDist(d.point, s) > unknownDistance {
				s = nil
			} else {
				stats["calle_por_nombre_parecido"]++
			}
		}
		if s == nil {
			stats["calle_no_encontrada"]++
			if *unknownOut != "" && inDistrict(districts, d.point, u) {
				k := u + "|" + c.StreetType + "|" + txt.Key(c.StreetName)
				x := unknown[k]
				if x == nil {
					x = &unknownStreet{ubigeo: u, typ: c.StreetType, name: c.StreetName, votes: map[string]int{}, texts: map[string]bool{}}
					unknown[k] = x
				}
				x.deliveries++
				x.texts[r.MatchKey] = true
				if near, dist := nearestIn(d.point, byUbigeo[u]); near != nil && dist <= unknownDistance {
					x.votes[near.Type+"|"+near.Name]++
				} else {
					x.far++
				}
			}
			continue
		}
		stats["entregas_con_puerta"]++
		street := s.Type + "|" + s.Key
		k := u + "|" + street + "|" + strconv.Itoa(num)
		dr := doors[k]
		if dr == nil {
			dr = &door{key: k, ubigeo: u, street: street, number: num, matchKeys: map[string]bool{}, similar: similar}
			doors[k] = dr
			order = append(order, k)
		}
		dr.ds = append(dr.ds, delivery{id: d.id, day: d.day, ubigeo: u, matchKey: r.MatchKey, point: d.point, arrival: d.arrival})
		dr.matchKeys[r.MatchKey] = true
	}

	// Reglas actuales, con las dos agrupaciones: por puerta y por texto.
	var flat []truth.Delivery
	var ownerDoor, ownerText []string
	for _, k := range order {
		for _, d := range doors[k].ds {
			flat = append(flat, truth.Delivery{Day: d.day, Point: d.point, Arrival: d.arrival})
			ownerDoor = append(ownerDoor, k)
			ownerText = append(ownerText, d.matchKey+"|"+d.ubigeo)
		}
	}
	batchDoor := truth.BatchCounts(flat, ownerDoor)
	batchText := truth.BatchCounts(flat, ownerText)
	next := 0
	for _, k := range order {
		dr := doors[k]
		byText := map[string][]truth.Delivery{}
		addr := truth.Address{Key: k, Ubigeo: dr.ubigeo}
		for _, d := range dr.ds {
			t := flat[next]
			t.Batch = batchDoor[next]
			addr.Deliveries = append(addr.Deliveries, t)
			t.Batch = batchText[next]
			byText[d.matchKey] = append(byText[d.matchKey], t)
			next++
		}
		res := truth.Resolve(addr, districts)
		dr.quality, dr.reason = res.Quality, res.Reason
		if res.Quality != "" {
			dr.point, dr.hasPoint = res.Point, true
		}
		for mk, list := range byText {
			if truth.Resolve(truth.Address{Key: mk, Ubigeo: dr.ubigeo, Deliveries: list}, districts).Quality == truth.Gold {
				dr.goldByText = true
			}
		}
	}

	// Apoyo para la coherencia: puertas oro y plata de la misma calle, más OSM.
	support := map[string][]anchor{}
	for sk, as := range osm {
		support[sk] = append(support[sk], as...)
	}
	for _, k := range order {
		dr := doors[k]
		if dr.hasPoint {
			sk := dr.ubigeo + "|" + dr.street
			support[sk] = append(support[sk], anchor{dr.number, dr.point})
		}
	}

	f, err := os.Create(*out)
	if err != nil {
		log.Fatal(err)
	}
	w := csv.NewWriter(f)
	w.Write([]string{"ubigeo", "calle", "numero", "entregas", "textos", "calidad", "motivo", "oro_por_texto",
		"lat", "lng", "dist_calle", "rep_dias", "rep_fraccion", "rep_llegada_dias",
		"interp_dist", "interp_salto", "vecino_dist", "vecino_salto",
		"oficial_dist", "oficial_llegada_dist", "osm_dist", "nombre_parecido"})
	ff := func(v float64) string {
		if v < 0 {
			return ""
		}
		return strconv.FormatFloat(v, 'f', 1, 64)
	}
	for _, k := range order {
		dr := doors[k]
		sk := dr.ubigeo + "|" + dr.street
		// Repetición sin el control de la llegada: entregas dentro del distrito.
		var inside, arrivals []geo.Point
		var insideDays, arrivalDays []string
		for _, d := range dr.ds {
			if inDistrict(districts, d.point, dr.ubigeo) {
				inside = append(inside, d.point)
				insideDays = append(insideDays, d.day)
			}
			if d.arrival != nil && inDistrict(districts, *d.arrival, dr.ubigeo) {
				arrivals = append(arrivals, *d.arrival)
				arrivalDays = append(arrivalDays, d.day)
			}
		}
		p, has := dr.point, dr.hasPoint
		repDays, repFrac := 0, 0.0
		if len(inside) > 0 {
			c := medoid(inside)
			repDays, repFrac = cluster(inside, insideDays, c)
			if !has {
				p, has = c, true
			}
		}
		arrDays := 0
		var arrPoint *geo.Point
		if len(arrivals) > 0 {
			c := medoid(arrivals)
			arrDays, _ = cluster(arrivals, arrivalDays, c)
			arrPoint = &c
		}
		row := []string{dr.ubigeo, dr.street, strconv.Itoa(dr.number), strconv.Itoa(len(dr.ds)), strconv.Itoa(len(dr.matchKeys)),
			dr.quality, dr.reason, strconv.FormatBool(dr.goldByText)}
		if !has {
			row = append(row, "", "", "", "0", "0", strconv.Itoa(arrDays), "", "", "", "", "", ff(sameNumber(official[sk], dr.number, arrPoint)), "", strconv.FormatBool(dr.similar))
			w.Write(row)
			continue
		}
		distStreet := -1.0
		if s := nearest(p, byKey[sk]); s != nil {
			distStreet = lineDist(p, s)
		}
		others := without(support[sk], dr.number)
		interp, gap := interpolate(others, dr.number, p)
		vd, vgap := neighbor(others, dr.number, p)
		row = append(row,
			strconv.FormatFloat(p[1], 'f', 6, 64), strconv.FormatFloat(p[0], 'f', 6, 64), ff(distStreet),
			strconv.Itoa(repDays), strconv.FormatFloat(repFrac, 'f', 2, 64), strconv.Itoa(arrDays),
			ff(interp), intOrEmpty(gap), ff(vd), intOrEmpty(vgap),
			ff(sameNumber(official[sk], dr.number, &p)), ff(sameNumber(official[sk], dr.number, arrPoint)),
			ff(sameNumber(osm[sk], dr.number, &p)), strconv.FormatBool(dr.similar))
		w.Write(row)
	}
	w.Flush()
	if err := w.Error(); err != nil {
		log.Fatal(err)
	}
	if err := f.Close(); err != nil {
		log.Fatal(err)
	}
	log.Printf("%s: %d entregas, %d puertas; %v", *out, len(ds), len(order), stats)
	if *unknownOut != "" {
		if err := writeUnknown(*unknownOut, unknown); err != nil {
			log.Fatal(err)
		}
		log.Printf("%s: %d nombres de calle sin encontrar", *unknownOut, len(unknown))
	}
}

// unknownDistance es la distancia máxima de una entrega a la calle sobre la que se
// dice que cae.
const unknownDistance = 25.0

// unknownStreet es un nombre de calle que el snapshot no tiene en su distrito.
type unknownStreet struct {
	ubigeo, typ, name string
	deliveries, far   int
	texts             map[string]bool
	votes             map[string]int // calle del snapshot más cercana a cada entrega
}

func writeUnknown(path string, unknown map[string]*unknownStreet) error {
	list := make([]*unknownStreet, 0, len(unknown))
	for _, x := range unknown {
		list = append(list, x)
	}
	sort.Slice(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if a.deliveries != b.deliveries {
			return a.deliveries > b.deliveries
		}
		return a.ubigeo+a.typ+a.name < b.ubigeo+b.typ+b.name
	})
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	w := csv.NewWriter(f)
	w.Write([]string{"ubigeo", "tipo", "nombre", "entregas", "direcciones", "lejos_de_toda_calle",
		"calle_1", "votos_1", "calle_2", "votos_2"})
	for _, x := range list {
		type vote struct {
			street string
			n      int
		}
		var vs []vote
		for s, n := range x.votes {
			vs = append(vs, vote{s, n})
		}
		sort.Slice(vs, func(i, j int) bool { return vs[i].n > vs[j].n || vs[i].n == vs[j].n && vs[i].street < vs[j].street })
		vs = append(vs, vote{}, vote{})
		w.Write([]string{x.ubigeo, x.typ, x.name, strconv.Itoa(x.deliveries), strconv.Itoa(len(x.texts)), strconv.Itoa(x.far),
			vs[0].street, strconv.Itoa(vs[0].n), vs[1].street, strconv.Itoa(vs[1].n)})
	}
	w.Flush()
	if err := w.Error(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func nearestIn(p geo.Point, streets []*snapshot.Street) (*snapshot.Street, float64) {
	var best *snapshot.Street
	bestD := -1.0
	for _, s := range streets {
		if s.Name == "" {
			continue
		}
		if d := lineDist(p, s); d >= 0 && (bestD < 0 || d < bestD) {
			best, bestD = s, d
		}
	}
	return best, bestD
}

func intOrEmpty(v int) string {
	if v < 0 {
		return ""
	}
	return strconv.Itoa(v)
}

// cluster cuenta en cuántos días distintos hay puntos a clusterSpread o menos del
// centro y qué fracción de los puntos representan.
func cluster(ps []geo.Point, days []string, c geo.Point) (int, float64) {
	set := map[string]bool{}
	n := 0
	for i, p := range ps {
		if geo.DistanceM(p, c) <= clusterSpread {
			set[days[i]] = true
			n++
		}
	}
	return len(set), float64(n) / float64(len(ps))
}

func without(as []anchor, number int) []anchor {
	var out []anchor
	for _, a := range as {
		if a.number != number {
			out = append(out, a)
		}
	}
	return out
}

// interpolate ubica el número entre sus dos vecinos de la misma paridad y devuelve
// la distancia del punto a esa ubicación y el salto de numeración entre los vecinos.
func interpolate(as []anchor, number int, p geo.Point) (float64, int) {
	var lo, hi *anchor
	for i := range as {
		a := &as[i]
		if a.number%2 != number%2 {
			continue
		}
		if a.number < number && (lo == nil || a.number > lo.number) {
			lo = a
		}
		if a.number > number && (hi == nil || a.number < hi.number) {
			hi = a
		}
	}
	if lo == nil || hi == nil {
		return -1, -1
	}
	t := float64(number-lo.number) / float64(hi.number-lo.number)
	exp := geo.Point{lo.point[0] + t*(hi.point[0]-lo.point[0]), lo.point[1] + t*(hi.point[1]-lo.point[1])}
	return geo.DistanceM(p, exp), hi.number - lo.number
}

// neighbor devuelve la distancia al vecino de numeración más cercana (cualquier
// paridad) y la diferencia de números con él.
func neighbor(as []anchor, number int, p geo.Point) (float64, int) {
	best := -1
	var d float64
	for _, a := range as {
		g := a.number - number
		if g < 0 {
			g = -g
		}
		if best < 0 || g < best {
			best, d = g, geo.DistanceM(p, a.point)
		}
	}
	if best < 0 {
		return -1, -1
	}
	return d, best
}

func sameNumber(as []anchor, number int, p *geo.Point) float64 {
	if p == nil {
		return -1
	}
	best := -1.0
	for _, a := range as {
		if a.number == number {
			if d := geo.DistanceM(*p, a.point); best < 0 || d < best {
				best = d
			}
		}
	}
	return best
}

func lineDist(p geo.Point, s *snapshot.Street) float64 {
	best := -1.0
	for _, l := range s.Lines {
		if d := geo.LineDistanceM(p, l); best < 0 || d < best {
			best = d
		}
	}
	return best
}

func nearest(p geo.Point, cands []*snapshot.Street) *snapshot.Street {
	var best *snapshot.Street
	bestD := -1.0
	for _, s := range cands {
		if d := lineDist(p, s); d >= 0 && (bestD < 0 || d < bestD) {
			best, bestD = s, d
		}
	}
	return best
}

func inDistrict(l truth.Locator, p geo.Point, ubigeo string) bool {
	for _, c := range l.Locate(p) {
		if c == ubigeo {
			return true
		}
	}
	return false
}

func medoid(ps []geo.Point) geo.Point {
	best, bestSum := ps[0], -1.0
	for _, a := range ps {
		sum := 0.0
		for _, b := range ps {
			sum += geo.DistanceM(a, b)
		}
		if bestSum < 0 || sum < bestSum {
			best, bestSum = a, sum
		}
	}
	return best
}

type rawDelivery struct {
	id, address, number, district, province, department, ubigeoField, day string
	point                                                                 geo.Point
	arrival                                                               *geo.Point
}

func read(path string) ([]rawDelivery, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	r := csv.NewReader(f)
	head, err := r.Read()
	if err != nil {
		return nil, err
	}
	idx := map[string]int{}
	for i, h := range head {
		idx[strings.TrimSpace(h)] = i
	}
	for _, c := range []string{"id_muestra", "direccion", "numero", "distrito", "provincia", "departamento",
		"ubigeo", "fecha_entrega", "lat_entrega", "lng_entrega", "lat_llegada", "lng_llegada"} {
		if _, ok := idx[c]; !ok {
			return nil, fmt.Errorf("falta la columna %q", c)
		}
	}
	var out []rawDelivery
	for {
		rec, err := r.Read()
		if err == io.EOF {
			sort.SliceStable(out, func(i, j int) bool { return out[i].id < out[j].id })
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		get := func(c string) string { return strings.TrimSpace(rec[idx[c]]) }
		lat, err1 := strconv.ParseFloat(get("lat_entrega"), 64)
		lng, err2 := strconv.ParseFloat(get("lng_entrega"), 64)
		if err1 != nil || err2 != nil {
			continue
		}
		d := rawDelivery{id: get("id_muestra"), address: get("direccion"), number: get("numero"),
			district: get("distrito"), province: get("provincia"), department: get("departamento"),
			ubigeoField: get("ubigeo"), day: get("fecha_entrega"), point: geo.Point{lng, lat}}
		if la, e1 := strconv.ParseFloat(get("lat_llegada"), 64); e1 == nil {
			if lo, e2 := strconv.ParseFloat(get("lng_llegada"), 64); e2 == nil {
				d.arrival = &geo.Point{lo, la}
			}
		}
		out = append(out, d)
	}
}
