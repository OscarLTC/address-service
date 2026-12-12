// Comando benchmark: corre un set de casos (testdata/benchmark/*.json) contra el
// resolver, escribe las respuestas en formato report y las compara con lo esperado.
//
// Un caso MATCH acierta si la respuesta es MATCH con la misma vía, el mismo número y
// el mismo distrito. Un MATCH donde no correspondía, o con otra vía o número, es el
// error peligroso: una coordenada equivocada que nadie revisa. Las coordenadas de
// referencia son de POI (hoteles, municipalidad), no de la puerta: el error en
// metros es orientativo.
//
//	go run ./cmd/benchmark -cases testdata/benchmark/miraflores.json -out data/benchmark/miraflores_resultados.json
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"addrsvc/internal/accuracy"
	"addrsvc/internal/api"
	"addrsvc/internal/geo"
	"addrsvc/internal/normalizer"
	"addrsvc/internal/resolver"
	"addrsvc/internal/snapshot"
	"addrsvc/internal/txt"
)

type benchCase struct {
	CaseID              string   `json:"case_id"`
	Difficulty          string   `json:"difficulty"`
	Category            string   `json:"category"`
	Input               string   `json:"input"`
	ExpectedAction      string   `json:"expected_action"`
	ExpectedReferenceID string   `json:"expected_reference_id"`
	ExpectedCanonical   *string  `json:"expected_canonical"`
	ExpectedHouseNumber *string  `json:"expected_house_number"`
	ExpectedUbigeo      *string  `json:"expected_ubigeo"`
	ExpectedUnit        *string  `json:"expected_unit"`
	ExpectedLatitude    *float64 `json:"expected_latitude"`
	ExpectedLongitude   *float64 `json:"expected_longitude"`
	CoordinateQuality   string   `json:"coordinate_quality"`
	Note                string   `json:"note"`
}

type reference struct {
	ReferenceID string `json:"reference_id"`
	StreetType  string `json:"street_type"`
	StreetName  string `json:"street_name"`
	HouseNumber string `json:"house_number"`
	Ubigeo      string `json:"ubigeo"`
}

type benchFile struct {
	Metadata struct {
		Version string `json:"version"`
		Scope   string `json:"scope"`
	} `json:"metadata"`
	References []reference `json:"references"`
	Cases      []benchCase `json:"cases"`
}

// verdict es la comparación de una respuesta con lo esperado.
type verdict struct {
	c        benchCase
	r        api.ReportResult
	ok       bool
	falseHit bool    // MATCH que no correspondía o con otra vía o número
	why      string  // por qué no acierta
	errM     float64 // contra la coordenada de referencia, si hay
}

func main() {
	casesPath := flag.String("cases", "testdata/benchmark/miraflores.json", "set de casos")
	snapPath := flag.String("snapshot", "data/snapshot/lima.snap", "snapshot del resolver")
	dataDir := flag.String("data", "data", "directorio de datos")
	out := flag.String("out", "data/benchmark/resultados.json", "respuestas en formato report")
	scope := flag.String("scope", "", "alcance de la solicitud: ubigeos o prefijos separados por coma (150122: solo Miraflores)")
	district := flag.String("district", "", "distrito de contexto, como lo mandaría el cliente en su campo (vacío: solo el texto)")
	verbose := flag.Bool("v", false, "lista todos los casos que no aciertan")
	reps := flag.Int("reps", 100, "repeticiones por caso para medir el tiempo (una dirección tarda decenas de microsegundos, menos que la resolución del reloj en Windows)")
	flag.Parse()

	raw, err := os.ReadFile(*casesPath)
	if err != nil {
		log.Fatal(err)
	}
	var bf benchFile
	if err := json.Unmarshal(raw, &bf); err != nil {
		log.Fatal(err)
	}
	refs := map[string]reference{}
	for _, r := range bf.References {
		refs[r.ReferenceID] = r
	}
	env, err := accuracy.LoadEnv(*dataDir)
	if err != nil {
		log.Fatal(err)
	}
	snap, err := snapshot.Load(*snapPath)
	if err != nil {
		log.Fatal(err)
	}
	res := env.Resolver(snap)
	norm := env.Normalizer()

	var results []api.ReportResult
	var verdicts []verdict
	for _, c := range bf.Cases {
		req := normalizer.Request{Address: c.Input, District: *district}
		for _, s := range strings.Split(*scope, ",") {
			if s = strings.TrimSpace(s); s != "" {
				req.Scope = append(req.Scope, s)
			}
		}
		if *district != "" {
			req.Province, req.Department = "Lima", "Lima"
		}
		// Una dirección tarda decenas de microsegundos: se promedian reps llamadas,
		// con las dos etapas medidas dentro de la misma llamada.
		n := max(1, *reps)
		var r resolver.Result
		var sum resolver.Stages
		for i := 0; i < n; i++ {
			var st resolver.Stages
			r, st = res.GeocodeTimed(req)
			sum.Normalize += st.Normalize
			sum.Resolve += st.Resolve
		}
		normD, resD := sum.Normalize/time.Duration(n), sum.Resolve/time.Duration(n)
		rep := api.Report(c.Input, r, api.Timing{NormalizationMS: api.Millis(normD), GeocodingMS: api.Millis(resD), TotalMS: api.Millis(normD + resD)})
		rep.CaseID = c.CaseID
		results = append(results, rep)
		verdicts = append(verdicts, judge(c, rep, refs[c.ExpectedReferenceID]))
	}

	meta := map[string]any{
		"benchmark_version":  bf.Metadata.Version,
		"normalizer_version": norm.VersionString(),
		"geocoder_version":   snap.Version,
		"executed_at":        time.Now().Format(time.RFC3339),
		"total_cases":        len(results),
		"scope":              bf.Metadata.Scope,
		"context_district":   *district,
		"request_scope":      *scope,
	}
	if err := os.MkdirAll(filepath.Dir(*out), 0o755); err != nil {
		log.Fatal(err)
	}
	data, _ := json.MarshalIndent(map[string]any{"metadata": meta, "results": results}, "", "  ")
	if err := os.WriteFile(*out, append(data, '\n'), 0o644); err != nil {
		log.Fatal(err)
	}
	summarize(verdicts, *district, *out, *verbose)
}

// judge compara una respuesta con lo esperado.
func judge(c benchCase, r api.ReportResult, ref reference) verdict {
	v := verdict{c: c, r: r, errM: -1}
	if c.ExpectedLatitude != nil && c.ExpectedLongitude != nil && r.Geocoding.Latitude != nil {
		v.errM = resolver.Distance(geo.Point{*c.ExpectedLongitude, *c.ExpectedLatitude}, geo.Point{*r.Geocoding.Longitude, *r.Geocoding.Latitude})
	}
	if c.ExpectedAction != api.StatusMatch {
		v.falseHit = r.Status == api.StatusMatch
		switch c.ExpectedAction {
		case api.StatusUnverified:
			// Se acepta cualquier respuesta que no venda como exacta una dirección no comprobada.
			v.ok = !v.falseHit
		default:
			v.ok = r.Status == c.ExpectedAction
		}
		if !v.ok {
			v.why = "se esperaba " + c.ExpectedAction
		}
		return v
	}
	if r.Status != api.StatusMatch {
		v.why = "no es MATCH"
		return v
	}
	var wrong []string
	if !sameStreet(ref.StreetName, r.Normalized.StreetName) {
		wrong = append(wrong, "vía "+r.Normalized.StreetName)
	}
	if c.ExpectedHouseNumber != nil && (r.Normalized.HouseNumber == nil || *r.Normalized.HouseNumber != *c.ExpectedHouseNumber) {
		got := "sin número"
		if r.Normalized.HouseNumber != nil {
			got = *r.Normalized.HouseNumber
		}
		wrong = append(wrong, "número "+got)
	}
	if c.ExpectedUbigeo != nil && r.Normalized.Ubigeo != *c.ExpectedUbigeo {
		wrong = append(wrong, "ubigeo "+r.Normalized.Ubigeo)
	}
	if len(wrong) > 0 {
		v.falseHit = true
		v.why = "MATCH con " + strings.Join(wrong, ", ")
		return v
	}
	v.ok = true
	return v
}

var nameStop = map[string]bool{"DE": true, "DEL": true, "LA": true, "LAS": true, "LOS": true, "EL": true, "Y": true}

// sameStreet compara nombres de vía por sus palabras ("José Larco" y "Jose A Larco").
func sameStreet(want, got string) bool {
	words := func(s string) map[string]bool {
		out := map[string]bool{}
		for _, w := range strings.Fields(txt.Key(s)) {
			if len(w) >= 3 && !nameStop[w] {
				out[w] = true
			}
		}
		return out
	}
	a, b := words(want), words(got)
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	sub := func(x, y map[string]bool) bool {
		for w := range x {
			if !y[w] {
				return false
			}
		}
		return true
	}
	return sub(a, b) || sub(b, a)
}

func summarize(vs []verdict, district, out string, verbose bool) {
	ctx := "solo texto"
	if district != "" {
		ctx = "distrito de contexto " + district
	}
	unsafe := 0
	for _, v := range vs {
		if v.r.Status != api.StatusMatch && v.r.Geocoding.Latitude != nil {
			unsafe++
		}
	}
	ok, falseHits := 0, 0
	for _, v := range vs {
		if v.ok {
			ok++
		}
		if v.falseHit {
			falseHits++
		}
	}
	fmt.Printf("# Benchmark (%s)\n\nRespuestas: `%s`\n\n", ctx, out)
	fmt.Printf("- Aciertos: **%d de %d (%.1f %%)**\n- MATCH equivocados (lo peligroso): **%d**\n- Respuestas sin MATCH con coordenada de entrega: **%d**\n\n", ok, len(vs), 100*float64(ok)/float64(len(vs)), falseHits, unsafe)

	table := func(title string, key func(verdict) string) {
		type agg struct{ n, ok, fh int }
		m := map[string]*agg{}
		var keys []string
		for _, v := range vs {
			k := key(v)
			if m[k] == nil {
				m[k] = &agg{}
				keys = append(keys, k)
			}
			m[k].n++
			if v.ok {
				m[k].ok++
			}
			if v.falseHit {
				m[k].fh++
			}
		}
		sort.Slice(keys, func(i, j int) bool {
			return m[keys[i]].n > m[keys[j]].n || m[keys[i]].n == m[keys[j]].n && keys[i] < keys[j]
		})
		fmt.Printf("| %s | Casos | Aciertos | MATCH equivocados |\n|---|---:|---:|---:|\n", title)
		for _, k := range keys {
			a := m[k]
			fmt.Printf("| %s | %d | %d (%.0f %%) | %d |\n", k, a.n, a.ok, 100*float64(a.ok)/float64(a.n), a.fh)
		}
		fmt.Println()
	}
	table("Acción esperada", func(v verdict) string { return v.c.ExpectedAction })
	table("Dificultad", func(v verdict) string { return v.c.Difficulty })
	table("Categoría", func(v verdict) string { return v.c.Category })

	// Qué respondió el servicio para cada acción esperada.
	conf := map[string]map[string]int{}
	for _, v := range vs {
		if conf[v.c.ExpectedAction] == nil {
			conf[v.c.ExpectedAction] = map[string]int{}
		}
		conf[v.c.ExpectedAction][v.r.Status]++
	}
	fmt.Printf("| Esperado \\ Respuesta | MATCH | APPROXIMATE | CLARIFY | UNVERIFIED | OUT_OF_SCOPE | INVALID |\n|---|---:|---:|---:|---:|---:|---:|\n")
	for _, e := range []string{"MATCH", "APPROXIMATE", "CLARIFY", "UNVERIFIED", "OUT_OF_SCOPE", "INVALID"} {
		if conf[e] == nil {
			continue
		}
		fmt.Printf("| %s | %d | %d | %d | %d | %d | %d |\n", e, conf[e]["MATCH"], conf[e]["APPROXIMATE"], conf[e]["CLARIFY"], conf[e]["UNVERIFIED"], conf[e]["OUT_OF_SCOPE"], conf[e]["INVALID"])
	}
	fmt.Println()

	var errs []float64
	for _, v := range vs {
		if v.errM >= 0 && v.r.Status == api.StatusMatch && v.ok {
			errs = append(errs, v.errM)
		}
	}
	if len(errs) > 0 {
		sort.Float64s(errs)
		within := func(m float64) int {
			n := 0
			for _, e := range errs {
				if e <= m {
					n++
				}
			}
			return n
		}
		fmt.Printf("Distancia al POI de referencia en los MATCH correctos con coordenada (%d): mediana %.0f m, p90 %.0f m, a 50 m o menos %d, a 100 m o menos %d. Son POI, no puertas.\n\n",
			len(errs), errs[len(errs)/2], errs[int(0.9*float64(len(errs)-1))], within(50), within(100))
	}

	fmt.Printf("## Casos que no aciertan\n\n")
	shown := 0
	for _, v := range vs {
		if v.ok || (!verbose && !v.falseHit && shown >= 40) {
			continue
		}
		mark := ""
		if v.falseHit {
			mark = " ⚠"
		}
		fmt.Printf("- `%s`%s %q → %s %q (%s)\n", v.c.CaseID, mark, v.c.Input, v.r.Status, v.r.Normalized.FullAddress, v.why)
		shown++
	}
}
