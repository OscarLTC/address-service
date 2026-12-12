// Comando benchgen: arma el benchmark v2 a partir de la verdad de GPS de entrega oro
// (ADR 0005): direcciones reales de varios distritos, cada una con variantes
// generadas (tipeos, número adelante, ruido, abreviaturas...). Cada referencia cae
// en "dev" o en "holdout" según un hash de su id: el holdout no se mira caso por
// caso al ajustar reglas (cmd/benchmark solo informa sus totales).
//
// Las direcciones son de clientes: entrada y salida solo dentro de data/private/.
//
//	go run ./cmd/benchgen -truth data/private/golden_gps_v3.csv -out data/private/benchmark_v2/lima_v2.json
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"hash/fnv"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"addrsvc/internal/accuracy"
	"addrsvc/internal/golden"
	"addrsvc/internal/normalizer"
	"addrsvc/internal/txt"
)

type reference struct {
	ReferenceID string  `json:"reference_id"`
	Ubigeo      string  `json:"ubigeo"`
	District    string  `json:"district"`
	Address     string  `json:"address"`
	Latitude    float64 `json:"latitude"`
	Longitude   float64 `json:"longitude"`
	Set         string  `json:"set"` // dev | holdout
}

type benchCase struct {
	CaseID              string   `json:"case_id"`
	Difficulty          string   `json:"difficulty"`
	Category            string   `json:"category"`
	Set                 string   `json:"set"`
	Input               string   `json:"input"`
	District            string   `json:"district,omitempty"`
	ExpectedAction      string   `json:"expected_action"`
	MatchBy             string   `json:"match_by"` // distance: MATCH correcto si cae a 50 m o menos del GPS
	ExpectedReferenceID string   `json:"expected_reference_id"`
	ExpectedUbigeo      *string  `json:"expected_ubigeo"`
	ExpectedLatitude    *float64 `json:"expected_latitude"`
	ExpectedLongitude   *float64 `json:"expected_longitude"`
	CoordinateQuality   string   `json:"coordinate_quality"`
	Note                string   `json:"note,omitempty"`
}

func private(p string) bool {
	return strings.HasPrefix(filepath.ToSlash(filepath.Clean(p)), "data/private/")
}

func main() {
	truth := flag.String("truth", "data/private/golden_gps_v3.csv", "verdad de GPS de entrega (cmd/gpsimport)")
	out := flag.String("out", "data/private/benchmark_v2/lima_v2.json", "benchmark de salida")
	districts := flag.String("districts", "150122,150140,150113,150141,150132", "ubigeos de los distritos")
	perDistrict := flag.Int("per-district", 100, "referencias por distrito")
	holdoutPct := flag.Uint64("holdout-pct", 50, "porcentaje de referencias en holdout")
	dataDir := flag.String("data", "data", "directorio de datos")
	flag.Parse()
	if !private(*truth) || !private(*out) {
		log.Fatal("la verdad y el benchmark tienen direcciones de clientes: solo dentro de data/private/")
	}
	env, err := accuracy.LoadEnv(*dataDir)
	if err != nil {
		log.Fatal(err)
	}
	norm := env.Normalizer()
	rows, err := golden.ReadFile(*truth)
	if err != nil {
		log.Fatal(err)
	}

	hash := func(s string) uint64 {
		h := fnv.New64a()
		h.Write([]byte(s))
		return h.Sum64()
	}
	byDistrict := map[string][]golden.Row{}
	for _, r := range rows {
		if r.VerificationMethod == "gps_entrega_oro" && r.Lat != "" {
			byDistrict[r.ExpectedUbigeo] = append(byDistrict[r.ExpectedUbigeo], r)
		}
	}
	var refs []reference
	var cases []benchCase
	for _, code := range strings.Split(*districts, ",") {
		code = strings.TrimSpace(code)
		list := byDistrict[code]
		// Orden estable por hash: la muestra no depende del orden del archivo.
		sort.Slice(list, func(i, j int) bool { return hash("ref|"+list[i].ID) < hash("ref|"+list[j].ID) })
		if len(list) > *perDistrict {
			list = list[:*perDistrict]
		}
		for _, r := range list {
			var lat, lng float64
			fmt.Sscan(r.Lat, &lat)
			fmt.Sscan(r.Lng, &lng)
			set := "dev"
			if hash("set|"+r.ID)%100 < *holdoutPct {
				set = "holdout"
			}
			district := r.DistrictField
			if d := env.Districts.ByCode(code); d != nil {
				district = d.Name
			}
			ref := reference{ReferenceID: r.ID, Ubigeo: code, District: district, Address: r.RawAddress, Latitude: lat, Longitude: lng, Set: set}
			refs = append(refs, ref)
			n := norm.Normalize(normalizer.Request{Address: r.RawAddress, District: r.DistrictField, Province: r.ProvinceField, Department: r.DepartmentField})
			for i, v := range variants(r.RawAddress, district, n) {
				ub, la, lo := code, lat, lng
				cases = append(cases, benchCase{
					CaseID: fmt.Sprintf("%s-%02d", r.ID, i+1), Difficulty: v.difficulty, Category: v.category, Set: set,
					Input: v.text, District: district, ExpectedAction: "MATCH", MatchBy: "distance",
					ExpectedReferenceID: r.ID, ExpectedUbigeo: &ub, ExpectedLatitude: &la, ExpectedLongitude: &lo,
					CoordinateQuality: "gps_entrega_oro",
				})
			}
		}
	}
	meta := map[string]any{
		"version": "2.0", "generated_at": time.Now().Format(time.RFC3339), "source": *truth,
		"reference_count": len(refs), "case_count": len(cases), "districts": *districts,
		"notes": []string{
			"Referencias: direcciones reales con GPS de entrega oro (dos entregas en días distintos a 30 m o menos). No son puertas topográficas: el umbral es 50 m.",
			"El benchmark construye su snapshot sin estas referencias (cmd/benchmark -exclude-refs): ninguna se responde a sí misma.",
			"holdout: no se mira caso por caso al ajustar reglas; cmd/benchmark solo informa sus totales.",
			"MATCH correcto: MATCH a 50 m o menos del GPS. MATCH a más de 50 m es el error peligroso. Cualquier otro estado es una dirección que no se automatiza.",
		},
	}
	if err := os.MkdirAll(filepath.Dir(*out), 0o755); err != nil {
		log.Fatal(err)
	}
	data, _ := json.MarshalIndent(map[string]any{"metadata": meta, "references": refs, "cases": cases}, "", " ")
	if err := os.WriteFile(*out, append(data, '\n'), 0o644); err != nil {
		log.Fatal(err)
	}
	sets := map[string]int{}
	for _, r := range refs {
		sets[r.Set]++
	}
	log.Printf("%s: %d referencias (%v), %d casos", *out, len(refs), sets, len(cases))
}

type variant struct{ category, difficulty, text string }

var (
	reSpaces   = regexp.MustCompile(`\s+`)
	reAvenida  = regexp.MustCompile(`(?i)\bavenida\b`)
	reAv       = regexp.MustCompile(`(?i)\bav\b\.?`)
	reCalle    = regexp.MustCompile(`(?i)\bcalle\b`)
	reJiron    = regexp.MustCompile(`(?i)\bjir[oó]n\b`)
	reJr       = regexp.MustCompile(`(?i)\bjr\b\.?`)
	reNumberIn = regexp.MustCompile(`\b(\d{1,5})\b`)
)

// variants genera las variantes de una dirección real. Las que dependen del
// parseo (número adelante) usan los componentes del normalizador.
func variants(raw, district string, n normalizer.Result) []variant {
	raw = strings.TrimSpace(reSpaces.ReplaceAllString(raw, " "))
	c := n.Components
	out := []variant{
		{"baseline", "clean", raw},
		{"case_upper", "easy", strings.ToUpper(raw)},
		{"case_lower", "easy", strings.ToLower(raw)},
		{"punctuation_whitespace", "medium", "  " + strings.ReplaceAll(strings.ReplaceAll(raw, " ", "  "), ",", " ,,, ") + " / LIMA  "},
		{"unit_and_notes", "medium", raw + ", dpto 502, piso 5, timbre 2"},
		{"noise_prefix", "hard", "ola es x " + strings.ToLower(raw) + "!!"},
	}
	if v := swapAbbreviation(raw); v != raw {
		out = append(out, variant{"case_abbreviation", "medium", v})
	}
	if v, ok := typo(raw, c.StreetName); ok {
		out = append(out, variant{"street_typo", "hard", v})
	}
	if c.Number != "" && c.Number != "S/N" && c.StreetName != "" {
		out = append(out, variant{"number_first", "hard", c.Number + " " + strings.ToLower(c.StreetName) + " - " + strings.ToLower(district)})
	}
	if c.Number != "" && reNumberIn.MatchString(c.Number) {
		if loc := reNumberIn.FindStringIndex(raw); loc != nil && raw[loc[0]:loc[1]] == c.Number {
			out = append(out, variant{"number_letter", "medium", raw[:loc[1]] + "A" + raw[loc[1]:]})
		}
	}
	return out
}

func swapAbbreviation(s string) string {
	switch {
	case reAvenida.MatchString(s):
		return reAvenida.ReplaceAllString(s, "Av.")
	case reAv.MatchString(s):
		return reAv.ReplaceAllString(s, "Avenida")
	case reCalle.MatchString(s):
		return reCalle.ReplaceAllString(s, "Ca.")
	case reJiron.MatchString(s):
		return reJiron.ReplaceAllString(s, "Jr.")
	case reJr.MatchString(s):
		return reJr.ReplaceAllString(s, "Jirón")
	}
	return s
}

// typo cambia de lugar dos letras del medio de la palabra más larga del nombre de
// la vía ("BENAVIDES" -> "BENAIVDES"), sobre el texto en mayúsculas sin tildes.
func typo(raw, streetName string) (string, bool) {
	best := ""
	for _, w := range strings.Fields(streetName) {
		if len(w) >= 5 && len(w) > len(best) && !strings.ContainsAny(w, "0123456789") {
			best = w
		}
	}
	if best == "" {
		return "", false
	}
	up := txt.Fold(raw, true)
	i := strings.Index(up, best)
	if i < 0 {
		return "", false
	}
	m := len(best) / 2
	b := []byte(best)
	if b[m] == b[m-1] {
		return "", false
	}
	b[m-1], b[m] = b[m], b[m-1]
	return up[:i] + string(b) + up[i+len(best):], true
}
