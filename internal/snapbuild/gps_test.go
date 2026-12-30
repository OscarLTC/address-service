package snapbuild

import (
	"testing"

	"addrsvc/internal/geo"
	"addrsvc/internal/snapshot"
)

// Una calle de oeste a este: 0.0001 de longitud son unos 11 m.
func at(lng float64) geo.Point { return geo.Point{-77.03 + lng, -12.08} }

func TestCoherent(t *testing.T) {
	anchors := []snapshot.Anchor{
		{Number: 100, Point: at(0)},
		{Number: 200, Point: at(0.0010)}, // ~109 m más allá
		{Number: 151, Point: at(0.0005)},
	}
	cases := []struct {
		name   string
		number int
		p      geo.Point
		want   bool
	}{
		{"entre_sus_vecinos_de_paridad", 150, at(0.0005), true},
		{"entre_sus_vecinos_pero_al_otro_extremo", 120, at(0.0009), false},
		{"junto_al_vecino_de_numero_proximo", 153, at(0.00052), true},
		{"sin_vecinos_que_lo_encierren_ni_cercanos", 320, at(0.0022), false},
		{"lejos_de_todo", 150, at(0.0050), false},
	}
	for _, c := range cases {
		if got := coherent(anchors, c.number, c.p); got != c.want {
			t.Errorf("%s: %v, se esperaba %v", c.name, got, c.want)
		}
	}
	// El ancla del mismo número no cuenta como vecina de sí misma.
	if coherent([]snapshot.Anchor{{Number: 150, Point: at(0.0005)}}, 150, at(0.0005)) {
		t.Error("un número no se confirma a sí mismo")
	}
	// Un salto de numeración mayor que coherentGap no confirma.
	wide := []snapshot.Anchor{{Number: 100, Point: at(0)}, {Number: 900, Point: at(0.0080)}}
	if coherent(wide, 500, at(0.0040)) {
		t.Error("vecinos a más de coherentGap números no confirman")
	}
}

func TestAddUnconfirmed(t *testing.T) {
	street := func() *snapshot.Street {
		return &snapshot.Street{ID: 1, Ubigeo: "150141", Type: "CALLE", Key: "UNO",
			Anchors: []snapshot.Anchor{{Number: 100, Point: at(0), Ref: "osm:n1"}, {Number: 200, Point: at(0.0010), Ref: "osm:n2"}}}
	}
	refs := func(s *snapshot.Street) map[int]string {
		m := map[int]string{}
		for _, a := range s.Anchors {
			m[a.Number] = a.Ref
		}
		return m
	}
	waiting := func(s *snapshot.Street) []*unconfirmed {
		return []*unconfirmed{
			{street: s, number: 150, point: at(0.0005), id: "A", distance: 8},                  // plata coherente
			{street: s, number: 320, point: at(0.0022), id: "B", distance: 8},                  // plata sin vecinos
			{street: s, number: 160, point: at(0.0006), id: "C", distance: 60},                 // plata lejos de su calle
			{street: s, number: 170, point: at(0.0007), id: "D", distance: 8, candidate: true}, // candidata coherente
			{street: s, number: 340, point: at(0.0030), id: "E", distance: 8, candidate: true}, // candidata sin confirmar
			{street: s, number: 360, point: at(0.0040), id: "F", distance: 8, candidate: true, repeated: true},
			{street: s, number: 100, point: at(0.0001), id: "G", distance: 8},                 // número ya ubicado
			{street: s, number: 152, point: at(0.00052), id: "H", distance: 8, similar: true}, // nombre parecido, coherente
			{street: s, number: 380, point: at(0.0050), id: "I", distance: 8, similar: true},  // nombre parecido, sin confirmar
		}
	}

	s := street()
	b := &builder{streets: []*snapshot.Street{s}}
	st := map[string]int{}
	b.addUnconfirmed(waiting(s), true, st)
	want := map[int]string{100: "osm:n1", 200: "osm:n2", 150: "gpsc:A", 320: "gpsp:B", 170: "gpsc:D", 360: "gpsc:F", 152: "gpsc:H"}
	got := refs(s)
	if len(got) != len(want) {
		t.Fatalf("anclas: %v, se esperaba %v (%v)", got, want, st)
	}
	for n, ref := range want {
		if got[n] != ref {
			t.Errorf("número %d: %q, se esperaba %q", n, got[n], ref)
		}
	}

	// Sin coherencia entran solo las plata, como antes, también la que está lejos.
	s = street()
	b = &builder{streets: []*snapshot.Street{s}}
	var plata []*unconfirmed
	for _, u := range waiting(s) {
		if !u.candidate {
			plata = append(plata, u)
		}
	}
	b.addUnconfirmed(plata, false, map[string]int{})
	got = refs(s)
	for n, ref := range map[int]string{150: "gpsp:A", 320: "gpsp:B", 160: "gpsp:C", 100: "osm:n1"} {
		if got[n] != ref {
			t.Errorf("sin coherencia, número %d: %q, se esperaba %q", n, got[n], ref)
		}
	}
}
