package snapbuild

import (
	"encoding/json"
	"math"
	"testing"
)

func TestSameNameWords(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"JOSE A LARCO", "JOSE LARCO", true}, // el catastro agrega la inicial
		{"GRAU", "MIGUEL GRAU", true},        // OSM usa el nombre completo
		{"MARISCAL OSCAR R BENAVIDES", "ALFREDO BENAVIDES", false},
		{"GENERAL RECAVARREN", "GENERAL FEDERICO RECAVARREN", true},
		{"DE LA MERCED", "LA MERCED", true},
		{"2", "4", false}, // sin palabras significativas no hay coincidencia
	}
	for _, c := range cases {
		a, b := nameWords(c.a), nameWords(c.b)
		got := len(a) > 0 && len(b) > 0 && (subset(a, b) || subset(b, a))
		if got != c.want {
			t.Errorf("%q y %q: %v, se esperaba %v", c.a, c.b, got, c.want)
		}
	}
}

func TestMidpoint(t *testing.T) {
	p, ok := midpoint("MultiLineString", json.RawMessage(`[[[-77.0,-12.0],[-77.002,-12.004]]]`))
	if !ok || math.Abs(p[0]+77.001) > 1e-9 || math.Abs(p[1]+12.002) > 1e-9 {
		t.Fatalf("punto medio: %v %v", p, ok)
	}
	if _, ok := midpoint("Polygon", json.RawMessage(`[]`)); ok {
		t.Fatal("un polígono no es una puerta")
	}
}
