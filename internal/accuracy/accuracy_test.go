package accuracy

import (
	"math"
	"testing"

	"addrsvc/internal/geo"
	"addrsvc/internal/resolver"
)

func TestStatsAdd(t *testing.T) {
	var s Stats
	s.Add(resolver.AutoAccept, true, true)
	s.Add(resolver.AcceptFlagged, true, false)
	s.Add(resolver.AcceptFlagged, false, false) // precisión de distrito: no sirve para entregar
	s.Add(resolver.Review, true, true)
	if s.Rows != 4 || s.Auto != 2 || s.AutoOK != 1 || s.AA != 1 || s.AAOK != 1 || s.Review != 2 {
		t.Fatalf("conteos: %+v", s)
	}
	if s.Solved() != 25 || s.Coverage() != 50 || s.Accuracy() != 50 {
		t.Fatalf("porcentajes: bien %v, sin revisión %v, acierto %v", s.Solved(), s.Coverage(), s.Accuracy())
	}
	if !math.IsNaN((&Stats{}).Accuracy()) {
		t.Fatal("sin filas, el acierto no está definido")
	}
}

func TestJudge(t *testing.T) {
	truth := geo.Point{-77.03, -12.12}
	near := resolver.Result{Location: &resolver.Point{Lat: -12.1203, Lng: -77.03}, PrecisionLevel: resolver.SegmentInterpolated} // ~33 m
	far := resolver.Result{Location: &resolver.Point{Lat: -12.1210, Lng: -77.03}, PrecisionLevel: resolver.SegmentInterpolated}  // ~110 m
	street := far
	street.PrecisionLevel = resolver.Street
	if j, ok, _ := Judge(near, truth); !j || !ok {
		t.Error("a 33 m con interpolación debe acertar")
	}
	if j, ok, _ := Judge(far, truth); !j || ok {
		t.Error("a 110 m con interpolación es error")
	}
	if _, ok, _ := Judge(street, truth); !ok {
		t.Error("a 110 m con precisión de calle acierta (umbral 150 m)")
	}
	if j, _, _ := Judge(resolver.Result{}, truth); j {
		t.Error("sin ubicación no se juzga")
	}
}
