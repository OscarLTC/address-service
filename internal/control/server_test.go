package control

import (
	"strings"
	"testing"

	"addrsvc/internal/geo"
	"addrsvc/internal/resolver"
	"addrsvc/internal/snapshot"
)

func TestNumberWarning(t *testing.T) {
	// Calle recta de unos 550 m con los números 100 y 500 en sus extremos: el 300
	// cae a la mitad.
	s := snapshot.Street{ID: 1, Ubigeo: "150116", Type: "CALLE", Name: "PRUEBA", Key: "PRUEBA",
		Lines: [][]geo.Point{{{-77.0350, -12.0850}, {-77.0300, -12.0850}}},
		Anchors: []snapshot.Anchor{
			{Number: 100, Point: geo.Point{-77.0350, -12.0850}},
			{Number: 500, Point: geo.Point{-77.0300, -12.0850}},
		}}
	res := resolver.New(nil, &snapshot.Snapshot{Format: snapshot.FormatVersion, Version: "test", Streets: []snapshot.Street{s}}, nil)
	sg, ok := res.Suggest(1, "300", nil, nil)
	if !ok || sg.Precision != resolver.SegmentInterpolated {
		t.Fatalf("sugerencia inesperada: %+v %v", sg, ok)
	}

	if w := numberWarning(sg, ok, -12.0850, -77.0326); w != "" {
		t.Errorf("pin junto al número estimado: alerta %q", w)
	}
	if w := numberWarning(sg, ok, -12.0850, -77.0349); !strings.HasPrefix(w, "PIN_FAR_FROM_NUMBER") {
		t.Errorf("pin en el 100 para el 300: se esperaba alerta, salió %q", w)
	}
	// Sin números que la respalden, la ubicación de la calle no alcanza para alertar.
	if w := numberWarning(resolver.Suggestion{Precision: resolver.Street}, true, -12.0850, -77.0349); w != "" {
		t.Errorf("sugerencia de calle: alerta %q", w)
	}
}
