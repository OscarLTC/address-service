package snapbuild

import (
	"bytes"
	"strings"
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

func TestDoorDecisions(t *testing.T) {
	street := func() *snapshot.Street {
		return &snapshot.Street{ID: 7, Ubigeo: "150141", Type: "CALLE", Name: "Uno", Key: "UNO",
			Anchors: []snapshot.Anchor{{Number: 100, Point: at(0), Ref: "osm:n1"}, {Number: 200, Point: at(0.0010), Ref: "osm:n2"}}}
	}
	waiting := func(s *snapshot.Street) []*unconfirmed {
		return []*unconfirmed{
			{street: s, number: 320, point: at(0.0022), id: "B", distance: 8},                  // plata sin vecinos
			{street: s, number: 340, point: at(0.0030), id: "E", distance: 8, candidate: true}, // candidata sin confirmar
			{street: s, number: 380, point: at(0.0050), id: "I", distance: 8, similar: true},   // nombre parecido, sin confirmar
			{street: s, number: 342, point: at(0.0031), id: "J", distance: 8, candidate: true}, // candidata junto a la 340
			{street: s, number: 100, point: at(0.0001), id: "G", distance: 8, candidate: true}, // número ya ubicado
		}
	}
	key := func(n int) string { return DoorKey("150141", "CALLE", "UNO", n) }

	// Sin decisiones: las tres primeras y la 342 esperan en la cola; la 100 no.
	s := street()
	b := &builder{streets: []*snapshot.Street{s}, pending: map[string]PendingDoor{}}
	b.addUnconfirmed(waiting(s), true, map[string]int{})
	kinds := map[int]string{}
	for _, d := range b.pendingDoors() {
		kinds[d.Number] = d.Kind
		if d.StreetID != 7 || d.Street != "CALLE Uno" || d.Key != key(d.Number) {
			t.Errorf("puerta pendiente mal armada: %+v", d)
		}
	}
	if want := map[int]string{320: "plata", 340: "candidata", 380: "nombre_parecido", 342: "candidata"}; len(kinds) != len(want) ||
		kinds[320] != "plata" || kinds[340] != "candidata" || kinds[380] != "nombre_parecido" || kinds[342] != "candidata" {
		t.Fatalf("cola: %v, se esperaba %v", kinds, want)
	}

	// Con decisiones: la 340 confirmada entra y confirma a su vecina 342; la 320
	// rechazada no entra; la decisión sobre la 380 se tomó en otro punto y no vale.
	s = street()
	b = &builder{streets: []*snapshot.Street{s}, pending: map[string]PendingDoor{}, decisions: map[string][]DoorDecision{
		key(340): {{Point: at(0.0030), Confirmed: true}},
		key(320): {{Point: at(0.0022), Confirmed: true}, {Point: at(0.00221), Confirmed: false}}, // manda la última
		key(380): {{Point: at(0.0090), Confirmed: true}},
	}}
	st := map[string]int{}
	b.addUnconfirmed(waiting(s), true, st)
	got := map[int]string{}
	for _, a := range s.Anchors {
		got[a.Number] = a.Ref
	}
	want := map[int]string{100: "osm:n1", 200: "osm:n2", 340: "gpsc:E", 342: "gpsc:J"}
	if len(got) != len(want) {
		t.Fatalf("anclas: %v, se esperaba %v (%v)", got, want, st)
	}
	for n, ref := range want {
		if got[n] != ref {
			t.Errorf("número %d: %q, se esperaba %q", n, got[n], ref)
		}
	}
	if p := b.pendingDoors(); len(p) != 1 || p[0].Number != 380 {
		t.Errorf("cola con decisiones: %+v, se esperaba solo la 380", p)
	}
	if st["rechazada_por_operador"] != 1 || st["confirmada_por_operador_como_ancla"] != 1 {
		t.Errorf("conteos: %v", st)
	}

	// Sin coherencia, la plata confirmada entra como confirmada y la rechazada no entra.
	s = street()
	b = &builder{streets: []*snapshot.Street{s}, decisions: map[string][]DoorDecision{
		key(320): {{Point: at(0.0022), Confirmed: true}},
		key(380): {{Point: at(0.0050), Confirmed: false}},
	}}
	b.addUnconfirmed([]*unconfirmed{
		{street: s, number: 380, point: at(0.0050), id: "I", distance: 8},
		{street: s, number: 320, point: at(0.0022), id: "B", distance: 8},
	}, false, map[string]int{})
	got = map[int]string{}
	for _, a := range s.Anchors {
		got[a.Number] = a.Ref
	}
	if got[320] != "gpsc:B" || got[380] != "" {
		t.Errorf("sin coherencia: %v", got)
	}
}

func TestPendingDoorsCSV(t *testing.T) {
	in := []PendingDoor{{Key: DoorKey("150141", "CALLE", "UNO", 320), Ubigeo: "150141", StreetID: 7, Street: "CALLE Uno",
		Number: 320, Point: geo.Point{-77.027800, -12.080000}, Kind: "plata", GPSID: "GPS-1", Distance: 8.5}}
	var buf bytes.Buffer
	if err := WritePendingDoors(&buf, in); err != nil {
		t.Fatal(err)
	}
	out, err := ReadPendingDoors(&buf)
	if err != nil || len(out) != 1 || out[0] != in[0] {
		t.Fatalf("ida y vuelta: %+v, %v", out, err)
	}
	if _, err := ReadPendingDoors(strings.NewReader("ubigeo,calle\n")); err == nil {
		t.Error("un CSV sin las columnas de la cola debe fallar")
	}
}
