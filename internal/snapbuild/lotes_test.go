package snapbuild

import (
	"math"
	"os"
	"path/filepath"
	"testing"

	"addrsvc/internal/geo"
	"addrsvc/internal/snapshot"
)

func TestLotStreetName(t *testing.T) {
	cases := map[string]string{
		"VELASCO ASTETE, ALEJANDRO": "ALEJANDRO VELASCO ASTETE",
		"NIÑA, LA":                  "LA NIÑA",
		"SUR, DEL":                  "DEL SUR",
		"MORRO SOLAR":               "MORRO SOLAR",
		"  ":                        "",
		"PRIMAVERA,":                "PRIMAVERA",
	}
	for in, want := range cases {
		if got := lotStreetName(in); got != want {
			t.Errorf("%q: %q, se esperaba %q", in, got, want)
		}
	}
}

func TestLotStreetNames(t *testing.T) {
	cases := map[string][]string{
		"NI¥A, LA":                    {"LA NIÑA"},
		"D (ISABEL GRANDA)":           {"D", "ISABEL GRANDA"},
		"MARTIN (ANTES CA. A) DUGARD": {"MARTIN DUGARD"},
		"VELASCO ASTETE, ALEJANDRO":   {"ALEJANDRO VELASCO ASTETE"},
	}
	for in, want := range cases {
		got := lotStreetNames(in)
		if len(got) != len(want) {
			t.Errorf("%q: %q, se esperaba %q", in, got, want)
			continue
		}
		for i := range got {
			if got[i] != want[i] {
				t.Errorf("%q: %q, se esperaba %q", in, got, want)
			}
		}
	}
}

func TestLotSameName(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"BAYOBAR SUR", "BAYOVAR SUR", true},     // otra grafía, misma fonética
		{"LA NINA", "LA NINA", true},             // la Ñ se pliega igual en los dos
		{"BREA Y PARINAS", "BREA PARINAS", true}, // "Y" no distingue
		{"MORRO SOLAR", "PRIMAVERA", false},
		{"ALEJANDRO VELASCO ASTETE", "VELASCO ASTETE", true},
		{"PASAJE MERCURIO PERUANO", "MERCURIO PERUANO", false}, // otra clase de vía
		{"CAMINOS DEL INCA", "CAMINO REAL", false},
		{"SALAZAR BAR", "ALFREDO SALAZAR BARRETO", true}, // la capa recorta
		{"AUGU WIESE", "AUGUSTO WIESE", true},
	}
	for _, c := range cases {
		if got := lotSameName(c.a, c.b); got != c.want {
			t.Errorf("%q y %q: %v, se esperaba %v", c.a, c.b, got, c.want)
		}
	}
}

func TestFacadeFacesTheStreet(t *testing.T) {
	// Calle horizontal en lat -12.0; lote de 10 m de frente al norte de la calle.
	s := &snapshot.Street{Lines: [][]geo.Point{{{-77.001, -12.0}, {-76.999, -12.0}}}}
	d := 0.0001 // ~11 m
	ring := []geo.Point{{-77.0, -12.0 + d}, {-77.0 + d, -12.0 + d}, {-77.0 + d, -12.0 + 3*d}, {-77.0, -12.0 + 3*d}, {-77.0, -12.0 + d}}
	p := facade(ring, s)
	if math.Abs(p[1]-(-12.0+d)) > 1e-9 || math.Abs(p[0]-(-77.0+d/2)) > 1e-9 {
		t.Errorf("fachada %v, se esperaba el lado sur del lote", p)
	}
}

func TestLoadLotesPointWithoutStreetName(t *testing.T) {
	districts, err := geo.LoadDistricts("../../data/geo/districts.json")
	if err != nil {
		t.Fatal(err)
	}
	// Dos calles paralelas en Barranco a ~55 m una de otra.
	line := func(lat float64) [][]geo.Point {
		return [][]geo.Point{{{-77.022, lat}, {-77.020, lat}}}
	}
	south := &snapshot.Street{Ubigeo: "150104", Key: "SUR", Lines: line(-12.1450)}
	north := &snapshot.Street{Ubigeo: "150104", Key: "NORTE", Lines: line(-12.1445)}
	b := &builder{districts: districts, streets: []*snapshot.Street{south, north}}

	dir := t.TempDir()
	// La puerta 101 está junto a la calle sur; la 103, a media cuadra entre las dos.
	data := `{"_meta":{"ubigeo":"150104","via":"via","numero":"numero","asignar_calle":"cercania"},"features":[
		{"id":"a","geometry":{"type":"Point","coordinates":[-77.021,-12.14492]},"properties":{"via":"","numero":"101"}},
		{"id":"b","geometry":{"type":"Point","coordinates":[-77.021,-12.14475]},"properties":{"via":"","numero":"103"}}]}`
	if err := os.WriteFile(filepath.Join(dir, "lotes.geojson"), []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	st, _, err := b.loadLotes(dir)
	if err != nil {
		t.Fatal(err)
	}
	if st["ok"] != 1 || st["calle_no_encontrada"] != 1 || len(south.Anchors) != 1 || len(north.Anchors) != 0 {
		t.Fatalf("estadísticas %v, anclas sur %v y norte %v", st, south.Anchors, north.Anchors)
	}
	if a := south.Anchors[0]; a.Number != 101 || a.Point != (geo.Point{-77.021, -12.14492}) {
		t.Errorf("ancla %+v: se esperaba el punto de la puerta 101", a)
	}
}
