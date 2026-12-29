// Comando geoeval: mide en metros el error del resolver contra las filas del dataset
// de oro que tienen coordenada, por nivel de precisión y por decisión, y cómo se
// reparte: aciertos por tramo de score, curva riesgo-cobertura y error por flag.
//
// El error se juzga con los umbrales del plan: más de 50 m es error en ADDRESS_POINT
// y SEGMENT_INTERPOLATED, más de 150 m en STREET y más de 300 m en ZONE.
//
// Por defecto mide la partición test, cuyos puntos se excluyen de las anclas al
// construir el snapshot. Las coordenadas de las pistas de OSM no tienen verificación
// independiente: este número es una referencia, no la exactitud real.
//
//	go run ./cmd/geoeval -snapshot data/snapshot/lima.snap
package main

import (
	"encoding/csv"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"addrsvc/internal/catalog"
	"addrsvc/internal/geo"
	"addrsvc/internal/golden"
	"addrsvc/internal/normalizer"
	"addrsvc/internal/resolver"
	"addrsvc/internal/snapshot"
)

var threshold = map[string]float64{
	resolver.AddressPoint: 50, resolver.SegmentInterpolated: 50, resolver.Street: 150, resolver.Zone: 300,
}

type bucket struct {
	errs   []float64
	failed int // fuera del umbral de su precisión
	judged int
}

func (b *bucket) add(e float64, prec string) {
	b.errs = append(b.errs, e)
	if t, ok := threshold[prec]; ok {
		b.judged++
		if e > t {
			b.failed++
		}
	}
}

func (b *bucket) pct(p float64) float64 {
	if len(b.errs) == 0 {
		return 0
	}
	s := append([]float64{}, b.errs...)
	sort.Float64s(s)
	return s[int(p*float64(len(s)-1))]
}

func (b *bucket) within(m float64) float64 {
	n := 0
	for _, e := range b.errs {
		if e <= m {
			n++
		}
	}
	return 100 * float64(n) / float64(max(1, len(b.errs)))
}

func main() {
	goldenPaths := flag.String("golden", "goldenset/golden_v1.csv", "datasets de oro con coordenada independiente del snapshot, separados por coma (la pista Mz/Lt usa como verdad el mismo centro de área del snapshot: es circular)")
	snapPath := flag.String("snapshot", "data/snapshot/lima.snap", "snapshot del resolver")
	dataDir := flag.String("data", "data", "directorio de datos")
	split := flag.String("split", "test", "partición a medir (test, dev o all)")
	examples := flag.Int("examples", 15, "peores casos a mostrar (solo con -split dev)")
	ubigeo := flag.String("ubigeo", "", "si se indica, mide solo las filas que el resolver ubica en ese distrito")
	quality := flag.String("quality", "", "si se indica (oro o plata), usa solo filas de GPS de entrega de esa calidad o mejor")
	htmlOut := flag.String("html", "", "si se indica, escribe ahí un reporte HTML con el mapa de acierto por distrito (solo cifras agregadas)")
	rowsOut := flag.String("rows", "", "si se indica, escribe ahí un CSV con el resultado de cada fila (id, decisión, precisión, error); solo dentro de data/private/")
	focusFlag := flag.String("focus", "150122", "ubigeos en foco, separados por coma: se destacan en la tabla y el mapa por distrito")
	flag.Parse()

	cat, err := catalog.Load(filepath.Join(*dataDir, "catalog", "ubigeos.json"))
	if err != nil {
		log.Fatal(err)
	}
	lex, err := normalizer.LoadLexicon(filepath.Join(*dataDir, "rules", "lexicon.json"))
	if err != nil {
		log.Fatal(err)
	}
	zones, err := normalizer.LoadZones(filepath.Join(*dataDir, "config", "zones.json"))
	if err != nil {
		log.Fatal(err)
	}
	districts, err := geo.LoadDistricts(filepath.Join(*dataDir, "geo", "districts.json"))
	if err != nil {
		log.Fatal(err)
	}
	snap, err := snapshot.Load(*snapPath)
	if err != nil {
		log.Fatal(err)
	}
	res := resolver.New(normalizer.New(cat, lex, normalizer.Options{ActiveZones: zones}), snap, districts.Centroids())

	var rows []golden.Row
	for _, p := range strings.Split(*goldenPaths, ",") {
		rs, err := golden.ReadFile(strings.TrimSpace(p))
		if err != nil {
			log.Fatal(err)
		}
		rows = append(rows, rs...)
	}

	byPrec := map[string]*bucket{}
	byDecision := map[string]*bucket{}
	bySource := map[string]*bucket{}
	decisions := map[string]map[string]int{} // fuente -> decisión -> filas
	type worst struct {
		row golden.Row
		r   resolver.Result
		e   float64
	}
	var worsts []worst
	var perRow *csv.Writer
	if *rowsOut != "" {
		if !strings.HasPrefix(filepath.ToSlash(filepath.Clean(*rowsOut)), "data/private/") {
			log.Fatal("-rows debe escribir dentro de data/private/")
		}
		f, err := os.Create(*rowsOut)
		if err != nil {
			log.Fatal(err)
		}
		defer f.Close()
		perRow = csv.NewWriter(f)
		defer perRow.Flush()
		perRow.Write([]string{"id", "ubigeo", "decision", "precision", "resolution_type", "score", "error_m", "ok", "street_id", "canonical", "flags"})
	}
	byDistrict := map[string]*districtStats{}
	overall := &districtStats{Name: "Lima"}
	focus := map[string]bool{}
	for _, u := range strings.Split(*focusFlag, ",") {
		if u = strings.TrimSpace(u); u != "" {
			focus[u] = true
		}
	}
	var judged []judgement
	total := 0
	get := func(m map[string]*bucket, k string) *bucket {
		if m[k] == nil {
			m[k] = &bucket{}
		}
		return m[k]
	}
	for _, row := range rows {
		if (*split != "all" && row.Split != *split) || row.Lat == "" {
			continue
		}
		if *quality == "oro" && row.VerificationMethod != "gps_entrega_oro" ||
			*quality == "plata" && row.VerificationMethod != "gps_entrega_oro" && row.VerificationMethod != "gps_entrega_plata" {
			continue
		}
		lat, err1 := strconv.ParseFloat(row.Lat, 64)
		lng, err2 := strconv.ParseFloat(row.Lng, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		r := res.Geocode(normalizer.Request{Address: row.RawAddress, District: row.DistrictField,
			Province: row.ProvinceField, Department: row.DepartmentField})
		if *ubigeo != "" && r.Ubigeo != *ubigeo {
			continue
		}
		total++
		if decisions[row.Source] == nil {
			decisions[row.Source] = map[string]int{}
		}
		decisions[row.Source][r.Decision]++
		code := row.ExpectedUbigeo
		if r.Status == "OUT_OF_SCOPE" {
			// Fuera de las zonas activas (Callao, por ejemplo): no cuenta por distrito.
			code = ""
		} else if code == "" {
			code = r.Ubigeo
		}
		ds := byDistrict[code]
		if code == "" {
			ds = &districtStats{} // se descarta
		} else if ds == nil {
			name := code
			if d := districts.ByCode(code); d != nil {
				name = d.Name
			}
			ds = &districtStats{Ubigeo: code, Name: name}
			byDistrict[code] = ds
		}
		if r.Location == nil {
			ds.Add(r.Decision, false, false)
			if code != "" {
				overall.Add(r.Decision, false, false)
			}
			continue
		}
		e := resolver.Distance(geo.Point{lng, lat}, geo.Point{r.Location.Lng, r.Location.Lat})
		t, judgeable := threshold[r.PrecisionLevel]
		if perRow != nil {
			ok := ""
			if judgeable {
				ok = strconv.FormatBool(e <= t)
			}
			perRow.Write([]string{row.ID, code, r.Decision, r.PrecisionLevel, r.ResolutionType, strconv.FormatFloat(r.Score, 'f', 2, 64),
				strconv.FormatFloat(e, 'f', 0, 64), ok, strconv.Itoa(r.StreetID), r.Canonical, strings.Join(r.Flags, " ")})
		}
		ds.Add(r.Decision, judgeable, e <= t)
		if code != "" {
			overall.Add(r.Decision, judgeable, e <= t)
		}
		get(byPrec, r.PrecisionLevel).add(e, r.PrecisionLevel)
		get(byDecision, r.Decision).add(e, r.PrecisionLevel)
		get(bySource, row.Source).add(e, r.PrecisionLevel)
		if t, ok := threshold[r.PrecisionLevel]; ok {
			judged = append(judged, judgement{r.Score, r.Decision, r.Flags, e <= t})
		}
		if t, ok := threshold[r.PrecisionLevel]; *split == "dev" && r.Decision == resolver.AutoAccept && ok && e > t {
			worsts = append(worsts, worst{row, r, e})
		}
	}

	fmt.Printf("# Error del resolver en metros\n\n- Snapshot: `%s` (versión %s)\n- Partición: %s (%d filas con coordenada)\n- Umbrales de error: 50 m (punto o interpolado), 150 m (calle), 300 m (zona)\n\n", *snapPath, snap.Version, *split, total)
	table := func(title string, m map[string]*bucket, order []string) {
		fmt.Printf("| %s | Filas | Mediana | p90 | ≤ 50 m | ≤ 150 m | Error según umbral |\n|---|---:|---:|---:|---:|---:|---:|\n", title)
		for _, k := range order {
			b := m[k]
			if b == nil {
				continue
			}
			errTxt := "—"
			if b.judged > 0 {
				errTxt = fmt.Sprintf("%.1f %%", 100*float64(b.failed)/float64(b.judged))
			}
			fmt.Printf("| %s | %d | %.0f m | %.0f m | %.1f %% | %.1f %% | %s |\n", k, len(b.errs), b.pct(0.5), b.pct(0.9), b.within(50), b.within(150), errTxt)
		}
		fmt.Println()
	}
	table("Decisión", byDecision, []string{resolver.AutoAccept, resolver.AcceptFlagged, resolver.Review})
	table("Precisión", byPrec, []string{resolver.AddressPoint, resolver.SegmentInterpolated, resolver.Street, resolver.Zone, resolver.District})
	srcs := make([]string, 0, len(bySource))
	for k := range bySource {
		srcs = append(srcs, k)
	}
	sort.Strings(srcs)
	table("Fuente", bySource, srcs)

	fmt.Printf("## Decisiones por fuente\n\n| Fuente | AUTO_ACCEPT | ACCEPT_FLAGGED | REVIEW | REJECT |\n|---|---:|---:|---:|---:|\n")
	for _, s := range srcs {
		d := decisions[s]
		n := 0
		for _, v := range d {
			n += v
		}
		f := func(k string) string { return fmt.Sprintf("%d (%.0f %%)", d[k], 100*float64(d[k])/float64(max(1, n))) }
		fmt.Printf("| %s | %s | %s | %s | %s |\n", s, f(resolver.AutoAccept), f(resolver.AcceptFlagged), f(resolver.Review), f(resolver.Reject))
	}
	fmt.Println()

	calibration(judged, total)
	printDistricts(byDistrict, focus)
	if *htmlOut != "" {
		data := reportData{Snapshot: snap.Version, Split: *split, Truth: *goldenPaths, Total: total, Overall: overall}
		if err := writeHTML(*htmlOut, filepath.Join(*dataDir, "geo", "districts.json"), byDistrict, focus, data); err != nil {
			log.Fatal(err)
		}
		log.Printf("reporte por distrito: %s", *htmlOut)
	}

	if *split == "dev" && *examples > 0 {
		sort.Slice(worsts, func(i, j int) bool { return worsts[i].e > worsts[j].e })
		fmt.Printf("## Errores en AUTO_ACCEPT en dev (%d filas)\n\n", len(worsts))
		for i, w := range worsts {
			if i == *examples {
				break
			}
			fmt.Printf("- `%s` %q → %s %s (%s, %s, score %.2f) a %.0f m\n", w.row.ID, w.row.RawAddress, w.r.Canonical, w.r.PrecisionLevel, w.r.ResolutionType, w.r.Decision, w.r.Score, w.e)
		}
	}
}

// judgement es una fila con coordenada cuya precisión tiene umbral: ok si cae dentro.
type judgement struct {
	score    float64
	decision string
	flags    []string
	ok       bool
}

// calibration imprime los aciertos por tramo de score y la curva riesgo-cobertura
// por decisión. Un score calibrado acierta en la proporción que dice: 0.9 ≈ 90 %.
// La cobertura se cuenta sobre todas las filas medidas, también las que no tienen
// ubicación.
func calibration(js []judgement, total int) {
	if len(js) == 0 {
		return
	}
	edges := []float64{0, 0.5, 0.7, 0.8, 0.9, 0.95, 1.0001}
	fmt.Printf("## Calibración del score\n\nFilas con precisión juzgable: %d. Un score calibrado acierta en la proporción que indica.\n\n| Score | Filas | Score medio | Aciertos según umbral |\n|---|---:|---:|---:|\n", len(js))
	for i := 0; i+1 < len(edges); i++ {
		n, ok, sum := 0, 0, 0.0
		for _, j := range js {
			if j.score >= edges[i] && j.score < edges[i+1] {
				n++
				sum += j.score
				if j.ok {
					ok++
				}
			}
		}
		if n == 0 {
			continue
		}
		fmt.Printf("| [%.2f, %.2f) | %d | %.2f | %.1f %% |\n", edges[i], min(edges[i+1], 1), n, sum/float64(n), 100*float64(ok)/float64(n))
	}

	fmt.Printf("\n## Curva riesgo-cobertura\n\nAceptando sin revisión hasta cada decisión, sobre %d filas medidas.\n\n| Se acepta | Filas | Cobertura | Error según umbral |\n|---|---:|---:|---:|\n", total)
	accepted := map[string]bool{}
	for _, d := range []string{resolver.AutoAccept, resolver.AcceptFlagged, resolver.Review} {
		accepted[d] = true
		n, bad := 0, 0
		for _, j := range js {
			if accepted[j.decision] {
				n++
				if !j.ok {
					bad++
				}
			}
		}
		fmt.Printf("| hasta %s | %d | %.1f %% | %.1f %% |\n", d, n, 100*float64(n)/float64(max(1, total)), 100*float64(bad)/float64(max(1, n)))
	}

	// Una fila cuenta en cada flag que trae: los flags con más error son los
	// candidatos a mandar a revisión.
	type tally struct{ n, bad int }
	byFlag := map[string]*tally{}
	for _, j := range js {
		if j.decision != resolver.AcceptFlagged {
			continue
		}
		for _, f := range j.flags {
			if byFlag[f] == nil {
				byFlag[f] = &tally{}
			}
			byFlag[f].n++
			if !j.ok {
				byFlag[f].bad++
			}
		}
	}
	flags := make([]string, 0, len(byFlag))
	for f := range byFlag {
		flags = append(flags, f)
	}
	sort.Slice(flags, func(a, b int) bool {
		ta, tb := byFlag[flags[a]], byFlag[flags[b]]
		return ta.bad > tb.bad || ta.bad == tb.bad && flags[a] < flags[b]
	})
	fmt.Printf("\n## Error de ACCEPT_FLAGGED por flag\n\n| Flag | Filas | Error según umbral |\n|---|---:|---:|\n")
	for _, f := range flags {
		t := byFlag[f]
		fmt.Printf("| %s | %d | %.1f %% |\n", f, t.n, 100*float64(t.bad)/float64(t.n))
	}
	fmt.Println()
}
