package normalizer_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"addrsvc/internal/catalog"
	"addrsvc/internal/normalizer"
)

type testCase struct {
	Name         string             `json:"name"`
	Input        normalizer.Request `json:"input"`
	Expect       map[string]string  `json:"expect"`
	FlagsContain []string           `json:"flags_contain"`
	FlagsAbsent  []string           `json:"flags_absent"`
}

func newNormalizer(t testing.TB) *normalizer.Normalizer {
	t.Helper()
	root := filepath.Join("..", "..")
	cat, err := catalog.Load(filepath.Join(root, "data", "catalog", "ubigeos.json"))
	if err != nil {
		t.Fatal(err)
	}
	lex, err := normalizer.LoadLexicon(filepath.Join(root, "data", "rules", "lexicon.json"))
	if err != nil {
		t.Fatal(err)
	}
	return normalizer.New(cat, lex, normalizer.Options{ActiveZones: map[string]bool{"LIMA_METRO": true}})
}

func field(r normalizer.Result, key string) (string, bool) {
	switch key {
	case "street_type":
		return r.Components.StreetType, true
	case "street_name":
		return r.Components.StreetName, true
	case "number":
		return r.Components.Number, true
	case "interior":
		return r.Components.Interior, true
	case "block":
		return r.Components.Block, true
	case "lot":
		return r.Components.Lot, true
	case "urbanization":
		return r.Components.Urbanization, true
	case "reference":
		return r.Components.Reference, true
	case "normalized":
		return r.Normalized, true
	case "ubigeo":
		return r.Location.Ubigeo, true
	case "district":
		return r.Location.District, true
	case "province":
		return r.Location.Province, true
	case "zone":
		return r.Location.Zone, true
	case "location_source":
		return r.Location.Source, true
	case "in_scope":
		return strconv.FormatBool(r.Location.InScope), true
	}
	return "", false
}

func has(flags []string, f string) bool {
	for _, x := range flags {
		if x == f {
			return true
		}
	}
	return false
}

// Los casos viven en testdata/normalize_cases.json, un formato independiente del
// lenguaje: si algún día el normalizador se porta a otro lenguaje, se reutilizan.
func TestGoldenCases(t *testing.T) {
	n := newNormalizer(t)
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "normalize_cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Cases []testCase `json:"cases"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	for _, tc := range file.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			r := n.Normalize(tc.Input)
			for key, want := range tc.Expect {
				got, ok := field(r, key)
				if !ok {
					t.Fatalf("campo desconocido en el caso: %s", key)
				}
				if got != want {
					t.Errorf("%s: obtuvo %q, esperaba %q (flags=%v)", key, got, want, r.Flags)
				}
			}
			for _, f := range tc.FlagsContain {
				if !has(r.Flags, f) {
					t.Errorf("falta el flag %s (flags=%v)", f, r.Flags)
				}
			}
			for _, f := range tc.FlagsAbsent {
				if has(r.Flags, f) {
					t.Errorf("no debía tener el flag %s (flags=%v)", f, r.Flags)
				}
			}
		})
	}
}

// La grafía distinta (Sauces / Saucez) no se corrige en la normalización, pero
// la clave fonética permite al matching relacionarlas con menor confianza.
func TestPhoneticKeyRelatesTypos(t *testing.T) {
	n := newNormalizer(t)
	a := n.Normalize(normalizer.Request{Address: "C. Los Sauces 245 Ate"})
	b := n.Normalize(normalizer.Request{Address: "Calle Los Saucez 245 - Ate"})
	if a.MatchKey == b.MatchKey {
		t.Errorf("match_key no debería corregir la grafía: %q", a.MatchKey)
	}
	if a.PhoneticKey != b.PhoneticKey {
		t.Errorf("phonetic_key debería coincidir: %q vs %q", a.PhoneticKey, b.PhoneticKey)
	}
}

// normalize(normalize(x)) == normalize(x)
func TestIdempotence(t *testing.T) {
	n := newNormalizer(t)
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "normalize_cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Cases []testCase `json:"cases"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	for _, tc := range file.Cases {
		first := n.Normalize(tc.Input)
		if first.Normalized == "" {
			continue
		}
		second := n.Normalize(normalizer.Request{Address: first.Normalized, Ubigeo: first.Location.Ubigeo})
		if first.Normalized != second.Normalized {
			t.Errorf("%s: no es idempotente: %q -> %q", tc.Name, first.Normalized, second.Normalized)
		}
	}
}

func BenchmarkNormalize(b *testing.B) {
	n := newNormalizer(b)
	req := normalizer.Request{Address: "Clle. Los Sáuces #245, Ate, Lima, Lima"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = n.Normalize(req)
	}
}

// Un nombre de vía de OSM no trae ubicación: el apellido final que coincide con un
// distrito ("Córdova", "Salaverry") es parte del nombre.
func TestStreetOnlyKeepsDistrictLikeSurname(t *testing.T) {
	n := newNormalizer(t)
	for _, name := range []string{"Avenida General Córdova", "Avenida General Salaverry"} {
		r := n.Normalize(normalizer.Request{Address: name, StreetOnly: true})
		want := strings.ToUpper(strings.Fields(name)[2])
		if got := r.Components.StreetName; !strings.HasSuffix(got, txtFold(want)) {
			t.Errorf("%q: nombre %q, se esperaba que terminara en %q", name, got, want)
		}
		if r.Location.Source == "TEXT" {
			t.Errorf("%q: tomó la ubicación del texto", name)
		}
	}
}

func txtFold(s string) string { return strings.NewReplacer("Ó", "O", "Á", "A").Replace(s) }

func TestTextAfterTheDoorNumber(t *testing.T) {
	n := newNormalizer(t)
	cases := []struct{ in, street, number string }{
		{"Calle General Recavarren 900, Entre la cuadra 2 y 3 de Pardo", "GENERAL RECAVARREN", "900"},
		{"Aristides Aljovin 900, dto 101, Entre las Av La Paz y Benavides", "ARISTIDES ALJOVIN", "900"},
		{"Jr. Entre Rios 245", "ENTRE RIOS", "245"},
		{"Av Gnrl Cordova 900", "GENERAL CORDOVA", "900"},
		{"Cmdte Aristides Aljovin 900", "COMANDANTE ARISTIDES ALJOVIN", "900"},
		{"Calle Alm Lord Nelson 900", "ALMIRANTE LORD NELSON", "900"},
	}
	for _, c := range cases {
		got := n.Normalize(normalizer.Request{Address: c.in, District: "Miraflores"}).Components
		if got.StreetName != c.street || got.Number != c.number {
			t.Errorf("%q: calle %q número %q, se esperaba %q %q", c.in, got.StreetName, got.Number, c.street, c.number)
		}
	}
}

// La puerta es el primer número que sigue al nombre cuando después vienen más
// números entre palabras de referencia. Direcciones inventadas.
func TestFirstNumberIsTheDoor(t *testing.T) {
	n := newNormalizer(t)
	cases := []struct{ address, street, number, interior string }{
		{"Av. Los Olmos 155 frente gimnasio 21", "LOS OLMOS", "155", ""},
		{"Ramiro Quispe 256 edificio azul 201", "RAMIRO QUISPE", "256", ""},
		{"Calle Los Olmos 582 301 a 5 cuadras del parque", "LOS OLMOS", "582", "301"},
		{"Jiron Los Olmos 321 321 porton 304", "LOS OLMOS", "321", ""},
		{"Calle Los Olmos280 puerta 3", "LOS OLMOS", "280", ""},
		{"Jr. Ramiro Garc\uFFFDa 671", "RAMIRO GARCA", "671", ""},
		// Tres números al final: puerta, a veces repetida, e interior.
		{"Av. Los Olmos 5355 5355 303", "LOS OLMOS", "5355", "303"},
		{"Jiron Los Olmos 1016, 901, 901", "LOS OLMOS", "1016", "901"},
		{"Calle 30 165 702", "30", "165", "702"},
		// "No" como marca de número y palabras pegadas.
		{"Calle Ramiro Quispe No 496 dpto 101", "RAMIRO QUISPE", "496", "DPTO 101"},
		{"CalleLosOlmos 433", "LOS OLMOS", "433", ""},
		// Lo que no debe cambiar.
		{"Calle 5 245", "5", "245", ""},
		{"Av. 28 de Julio 500", "28 DE JULIO", "500", ""},
		{"Los Laureles 610 204", "LOS LAURELES", "610", "204"},
		{"Av. Los Olmos 450", "LOS OLMOS", "450", ""},
	}
	for _, c := range cases {
		r := n.Normalize(normalizer.Request{Address: c.address, District: "Lince"})
		got := r.Components
		if got.StreetName != c.street || got.Number != c.number || got.Interior != c.interior {
			t.Errorf("%q: calle %q, número %q, interior %q; se esperaba %q, %q, %q", c.address, got.StreetName, got.Number, got.Interior, c.street, c.number, c.interior)
		}
	}
}
