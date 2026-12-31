package lots

import (
	"reflect"
	"strings"
	"testing"
)

func TestMainName(t *testing.T) {
	cases := map[string]string{
		"PJV  VILLA EL SALVADOR\nSECT  SEGUNDO GRUPO RESIDENCIAL  9":           "VILLA SALVADOR",
		"PROG  CIUDAD MRCAL.CACERES, SECT II\nBARRIO  3 GRUPO RESIDENCIAL  R":  "MARISCAL CACERES",
		"COOP VIV  EL VALLE LTDA. 507(3RA ETAPA Y AMPLIACION)\nETAPA  TERCERA": "VALLE",
		"AH  PANORAMA 3 DE JULIO":                      "PANORAMA 3 JULIO",
		"PJV  CRUZ DE MOTUPE\nETAPA  PRIMERA GRUPO  2": "CRUZ MOTUPE",
		"AH  PUEBLO LIBRE":                             "PUEBLO LIBRE",
		"PUEBLO JOVEN  LOS ANGELES":                    "ANGELES",
	}
	for name, want := range cases {
		if got := strings.Join(Main(name), " "); got != want {
			t.Errorf("Main(%q) = %q, se esperaba %q", name, got, want)
		}
	}
}

func TestQuals(t *testing.T) {
	cases := []struct {
		text string
		want map[string][]string
	}{
		{"PJV  VILLA EL SALVADOR\nSECT  SEGUNDO GRUPO RESIDENCIAL  9", map[string][]string{"S": {"2"}, "G": {"9"}}},
		{"Sector 2 Grupo 9 frente al parque", map[string][]string{"S": {"2"}, "G": {"9"}}},
		{"SECTOR 1 GRUPO20", map[string][]string{"S": {"1"}, "G": {"20"}}},
		{"COOPERATIVA LOS OLMOS 3 ETAPA", map[string][]string{"E": {"3"}}},
		{"PJV  CRUZ DE MOTUPE\nETAPA  PRIMERA GRUPO  2", map[string][]string{"E": {"1"}, "G": {"2"}}},
		{"BARRIO  3 GRUPO RESIDENCIAL  R", map[string][]string{"B": {"3"}, "G": {"R"}}},
		{"cooperativa los olmos, 4 ta etapa", map[string][]string{"E": {"4"}}},
		{"COOP VIV  EL VALLE LTDA. 507 (1RA Y 5TA ETAPA)\nETAPA  PRIMERA", map[string][]string{"E": {"5", "1"}}},
		{"URBANIZACION LOS ALAMOS", map[string][]string{}},
	}
	for _, c := range cases {
		if got := Quals(Words(c.text)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("Quals(%q) = %v, se esperaba %v", c.text, got, c.want)
		}
	}
}

func TestHasAndCode(t *testing.T) {
	text := Words("RAMIRO QUISPHE POR LA ESTACION TAMBOR")
	for _, w := range []string{"QUISPE", "RAMIRO", "TAMBORA"} {
		if !Has(w, text) {
			t.Errorf("%q debería estar en %v", w, text)
		}
	}
	for _, w := range []string{"RAMON", "CALDERON", "LA"} {
		if w != "LA" && Has(w, text) {
			t.Errorf("%q no debería estar en %v", w, text)
		}
	}
	for in, want := range map[string]string{"01": "1", "A-1": "A1", "0": "0", " c ": "C", "163A": "163A"} {
		if got := Code(in); got != want {
			t.Errorf("Code(%q) = %q, se esperaba %q", in, got, want)
		}
	}
}

func TestPhrase(t *testing.T) {
	cases := []struct {
		main, text string
		want       bool
	}{
		{"ANGELES", "AH LOS ANGELES", true},
		{"ANGELES", "LOS ANGELES", true},
		{"ANGELES", "ASENTAMIENTO HUMANO ANGELS", true}, // una letra de diferencia
		{"ANGELES", "CERRO LOS ANGELES", false},
		{"ANGELES", "PARADERO 3" + Break + "LOS ANGELES", true},
		{"RICARDO PALMA", "LOS OLMOS POR EL COLEGIO RICARDO PALMA", false},
		{"SAN FERNANDO", "AAHH MIRADOR DE SAN FERNANDO", false},
		{"SENOR MILAGROS", "SEÑOR DE LOS MILAG", true},
		{"SAN JUAN CAMPOY", "ASOC LOS OLMOS" + Break + "PRIMAVERA CAMPOY SAN JUAN", false},
		{"CRUZ MOTUPE", "GRUPO 2 CRUZ DE MOTUPE", true}, // la subdivisión puede ir antes del nombre
		{"CRUZ MOTUPE", "PARADERO 2 CRUZ DE MOTUPE", false},
		{"1 ABRIL", "AH PRIMERO DE ABRIL", true},
		{"1 ABRIL", "ASENTAMIENTO HUMANO 1RO DE ABRIL", true},
		{"CRUZ MOTUPE", "CRUZ DE MOTUPE GRUPO 2", true},
		{"GRAMA", "LOS GRAMADALES", false},
		{"VILLADALIAS", "VILLA HERMOSA", false},
		{"SANTA MARIA", "SANTA MARINA", false},
		{"LOMAS", "COMAS", false},
		{"ROSALES PRO", "LOS ROSAL DE PRO", true},
	}
	for _, c := range cases {
		if got := Phrase(strings.Fields(c.main), Words(c.text)); got != c.want {
			t.Errorf("Phrase(%q, %q) = %v, se esperaba %v", c.main, c.text, got, c.want)
		}
	}
}

func TestAgree(t *testing.T) {
	settlement := map[string][]string{"S": {"2"}, "G": {"9"}}
	if !Agree(map[string][]string{"G": {"9"}}, settlement) || Agree(map[string][]string{"G": {"8"}}, settlement) ||
		Agree(map[string][]string{"E": {"1"}}, settlement) {
		t.Error("Agree: cada subdivisión del texto debe existir en el pueblo con su valor")
	}
	if Conflict(map[string][]string{"G": {"9"}, "E": {"1"}}, settlement) || !Conflict(map[string][]string{"S": {"4"}}, settlement) {
		t.Error("Conflict: solo cuando la misma clase trae otro valor")
	}
	if !SameKinds(map[string][]string{"S": {"1"}, "G": {"1"}}, settlement) || SameKinds(map[string][]string{"S": {"2"}}, settlement) {
		t.Error("SameKinds: las mismas clases, ni más ni menos")
	}
}

func TestAltNames(t *testing.T) {
	cases := map[string]string{
		"PLAN INT  PAMPAS DE SAN JUAN PJV LOS OLMOS":         "OLMOS",
		"PJV  MONTEVERDE ALTO (EL MIRADOR)":                  "MIRADOR",
		"PJV  MONTEVERDE ALTO\nSECT  RAMIRO QUISPE":          "RAMIRO QUISPE",
		"COOP VIV  EL VALLE LTDA. 507(3RA ETAPA)":            "",
		"PJV  VILLA EL SALVADOR\nSECT  SEGUNDO GRUPO  9":     "",
		"AH  NOVENO SECT-OASIS DE VILLA GRUPO RESIDENCIAL 4": "OASIS VILLA",
	}
	for name, want := range cases {
		var got []string
		for _, a := range Alt(name) {
			got = append(got, strings.Join(a, " "))
		}
		if strings.Join(got, "|") != want {
			t.Errorf("Alt(%q) = %q, se esperaba %q", name, strings.Join(got, "|"), want)
		}
	}
	for name, want := range map[string]string{
		"PLAN INT  PAMPAS DE SAN JUAN PJV LOS OLMOS": "PAMPAS SAN JUAN",
		"PJV  P.M.V. MONTEVERDE":                     "MONTEVERDE",
		"AH  EX-FUNDO MONTEVERDE":                    "MONTEVERDE",
		"AH  MUNI MONTEVERDE":                        "MUNICIPAL MONTEVERDE",
	} {
		if got := strings.Join(Main(name), " "); got != want {
			t.Errorf("Main(%q) = %q, se esperaba %q", name, got, want)
		}
	}
}

func TestGluedMarksAndGroups(t *testing.T) {
	want := map[string][]string{"S": {"3"}, "G": {"13"}}
	for _, text := range []string{"SECTOR3GRUPO13", "ST3 GP13", "SCT 3 GR 13", "SC 3 GP 13", "sector 3 grupo13"} {
		if got := Quals(Words(text)); !reflect.DeepEqual(got, want) {
			t.Errorf("Quals(%q) = %v, se esperaba %v", text, got, want)
		}
	}
	if got := Quals(Words("SECTOR 6 GRUPO 5A")); !reflect.DeepEqual(got, map[string][]string{"S": {"6"}, "G": {"5A"}}) {
		t.Errorf("grupo con letra: %v", got)
	}
	s := map[string][]string{"S": {"2"}, "G": {"L"}}
	if !AgreeShared(map[string][]string{"S": {"2"}, "E": {"4"}}, s) || AgreeShared(map[string][]string{"E": {"4"}}, s) ||
		AgreeShared(map[string][]string{"S": {"3"}}, s) {
		t.Error("AgreeShared: coincide en lo que comparten, y comparten algo")
	}
	if !BlockGroup("L12", s) || BlockGroup("M5", s) || BlockGroup("L", s) {
		t.Error("BlockGroup: la letra de la manzana es el grupo")
	}
}

func TestNumbersAndDatesInNames(t *testing.T) {
	if got := strings.Join(Main("ASOC VIV  MAGISTERIAL SEIS DE JULIO"), " "); got != "MAGISTERIAL 6 JULIO" {
		t.Errorf("número con letras: %q", got)
	}
	if !Phrase(Main("AH  LOS OLMOS II"), Words("LOS OLMOS 2")) {
		t.Error("romanos: Los Olmos II es Los Olmos 2")
	}
	// "Sector 12 de Noviembre" es un nombre, no el sector 12.
	if got := Quals(Words("PJV  MONTEVERDE ALTO SECT 12 DE NOVIEMBRE")); len(got) != 0 {
		t.Errorf("sector con fecha: %v", got)
	}
	alt := Alt("PJV  MONTEVERDE ALTO SECT 12 DE NOVIEMBRE")
	if len(alt) != 1 || strings.Join(alt[0], " ") != "12 NOVIEMBRE" {
		t.Errorf("Alt de sector con fecha: %v", alt)
	}
	text := Words("SECTOR LOS OLMOS MONTEVERDE ALTO")
	if Phrase([]string{"MONTEVERDE", "ALTO"}, text) || !PhraseAnywhere([]string{"MONTEVERDE", "ALTO"}, text) {
		t.Error("PhraseAnywhere: el nombre tras otro nombre")
	}
}

func TestStageNumberIsNotPartOfTheName(t *testing.T) {
	for name, want := range map[string]string{
		"URBANIZACION LOS OLMOS DE MONTEVERDE I ETAPA":    "OLMOS MONTEVERDE",
		"URBANIZACION LOS OLMOS DE MONTEVERDE VIII ETAPA": "OLMOS MONTEVERDE",
		"LOS OLMOS 2DA ETAPA":                             "OLMOS",
		"MONTEVERDE LTDA N° 367":                          "MONTEVERDE",
	} {
		if got := strings.Join(Main(name), " "); got != want {
			t.Errorf("Main(%q) = %q, se esperaba %q", name, got, want)
		}
	}
	if got := Quals(Words("URBANIZACION LOS OLMOS DE MONTEVERDE VIII ETAPA")); !reflect.DeepEqual(got, map[string][]string{"E": {"8"}}) {
		t.Errorf("etapa: %v", got)
	}
}

func TestProIsAName(t *testing.T) {
	for name, want := range map[string]string{
		"AH  LOS OLMOS DE PRO SECT C":           "OLMOS PRO",
		"ASOC PRO-VIVIENDA  MONTEVERDE":         "MONTEVERDE",
		"ASOC PRO VIVIENDA  MONTEVERDE":         "MONTEVERDE",
		"ASOC PRO COMPRA DE TERRENOS MONTEALTO": "TERRENOS MONTEALTO",
	} {
		if got := strings.Join(Main(name), " "); got != want {
			t.Errorf("Main(%q) = %q, se esperaba %q", name, got, want)
		}
	}
}
