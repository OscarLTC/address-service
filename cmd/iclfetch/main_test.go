package main

import (
	"encoding/json"
	"testing"

	"addrsvc/internal/geo"
)

func TestRangePoints(t *testing.T) {
	// Un tramo de unos 109 m de oeste a este.
	line := json.RawMessage(`{"type":"LineString","coordinates":[[-77.0300,-12.0800],[-77.0290,-12.0800]]}`)
	f := feature{Geometry: line, Properties: map[string]any{
		"OBJECTID_1": 7.0, "nom_calle": "HENRY REVETT", "cuadra": 2.0,
		"l_add_from": "219", "l_add_to": "281",
		"r_add_from": "530", "r_add_to": "598", // de otra cuadra: se descarta
	}}
	st := map[string]int{}
	out := rangePoints("150116", f, st)
	if len(out) != 2 || st["rango_de_otra_cuadra"] != 1 {
		t.Fatalf("salieron %d puntos (%v), se esperaban 2 y un rango descartado", len(out), st)
	}
	start, end := geo.Point{-77.0300, -12.0800}, geo.Point{-77.0290, -12.0800}
	for i, want := range []struct {
		num  string
		from geo.Point
	}{{"219", start}, {"281", end}} {
		var g struct {
			Coordinates [2]float64 `json:"coordinates"`
		}
		if err := json.Unmarshal(out[i].Geometry, &g); err != nil {
			t.Fatal(err)
		}
		d := geo.DistanceM(geo.Point{g.Coordinates[0], g.Coordinates[1]}, want.from)
		if out[i].Properties["numero"] != want.num || d < 9 || d > 11 {
			t.Errorf("punto %d: número %v a %.1f m del extremo; se esperaba %s a 10 m", i, out[i].Properties["numero"], d, want.num)
		}
		if out[i].Properties["via"] != "HENRY REVETT" {
			t.Errorf("vía %v", out[i].Properties["via"])
		}
	}

	// Un rango de un solo número va al centro del tramo; sin cuadra no se filtra.
	f.Properties = map[string]any{"OBJECTID_1": 8.0, "nom_calle": "X", "cuadra": 0.0, "l_add_from": "141", "l_add_to": "141", "r_add_from": " ", "r_add_to": " "}
	if out := rangePoints("150116", f, map[string]int{}); len(out) != 1 {
		t.Errorf("un rango de un solo número da %d puntos", len(out))
	}
}

func TestViaName(t *testing.T) {
	cases := []struct{ typ, name, want string }{
		{"CA", "LOS OLMOS", "CA. LOS OLMOS"},
		{" AV ", " LAS PALMERAS ", "AV. LAS PALMERAS"},
		{"", "LOS OLMOS", "LOS OLMOS"},
		{"JR", " ", ""},
	}
	for _, c := range cases {
		if got := viaName(map[string]any{"tipo_via": c.typ, "nom_calle": c.name}); got != c.want {
			t.Errorf("%q %q: %q, se esperaba %q", c.typ, c.name, got, c.want)
		}
	}
}
