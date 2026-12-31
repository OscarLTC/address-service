// Package lots cruza el texto de una dirección de manzana y lote con los pueblos de
// una capa de lotes (COFOPRI): saca del nombre oficial de un pueblo y del texto del
// cliente las mismas piezas (palabras del nombre, sector, grupo, etapa) para poder
// compararlas. Lo usan internal/snapbuild, al leer la capa, y internal/resolver, al
// leer la dirección.
package lots

import (
	"regexp"
	"strings"

	"addrsvc/internal/txt"
)

// generic son las palabras que no distinguen a un pueblo de otro.
// "PUEBLO JOVEN" se quita como par (rePuebloJoven): "Pueblo Libre" es un nombre.
var generic = wordSet("DE DEL LA LAS LOS EL Y EN A AAHH AA HH AH ASENTAMIENTO HUMANO PJ PJV PPJJ " +
	"ASOCIACION ASOC VIVIENDA VIV URBANIZACION URB COOPERATIVA COOP PROGRAMA PROG AGRUPACION FAMILIAR AGRUP FAM " +
	"SECT SECTOR ZONA ETAPA GRUPO BARRIO RESIDENCIAL MZ LT LOTE MANZANA CENTRO POBLADO CP UPIS PROY PROYECTO INTEGRAL " +
	"ESPECIAL AMPLIACION AMP AREA PARCELA REMANENTE FRACCION LTDA CIUDAD UCV " +
	"N NRO EX FUNDO POPULAR PROP PROPIETARIOS POBLADORES POSES POSESION INFORMAL CONJ CONJUNTO HABITACIONAL PLAN INT")

var abbreviation = map[string]string{"MRCAL": "MARISCAL", "STA": "SANTA", "STO": "SANTO", "SR": "SENOR", "1RO": "1", "MUNI": "MUNICIPAL",
	"PROYS": "PROYECTOS", "ESPES": "ESPECIALES"}

// ordinal traduce las formas escritas de un número de sector, etapa o grupo.
var ordinal = map[string]string{}

func init() {
	for n, forms := range map[string]string{
		"1":  "PRIMERA PRIMER PRIMERO 1RA 1ERA 1ER I",
		"2":  "SEGUNDA SEGUNDO 2DA II",
		"3":  "TERCERA TERCERO TERCER 3RA 3ERA III",
		"4":  "CUARTA CUARTO 4TA IV",
		"5":  "QUINTA QUINTO 5TA V",
		"6":  "SEXTA SEXTO 6TA VI",
		"7":  "SETIMA SEPTIMA SETIMO SEPTIMO 7MA VII",
		"8":  "OCTAVA OCTAVO 8VA 8AVA VIII",
		"9":  "NOVENA NOVENO 9NA IX",
		"10": "DECIMA DECIMO X",
	} {
		for _, f := range strings.Fields(forms) {
			ordinal[f] = n
		}
	}
}

// numeral traduce los números escritos con letras o en romanos de un nombre ("SEIS
// DE JULIO", "LOS OLMOS II"). "I", "V" y "X" solos se quedan: también son letras.
var numeral = map[string]string{"UNO": "1", "DOS": "2", "TRES": "3", "CUATRO": "4", "CINCO": "5", "SEIS": "6",
	"SIETE": "7", "OCHO": "8", "NUEVE": "9", "DIEZ": "10", "II": "2", "III": "3", "IV": "4", "VI": "6", "VII": "7",
	"VIII": "8", "IX": "9"}

var month = wordSet("ENERO FEBRERO MARZO ABRIL MAYO JUNIO JULIO AGOSTO SETIEMBRE SEPTIEMBRE OCTUBRE NOVIEMBRE DICIEMBRE")

// kinds son las palabras que anuncian una subdivisión del pueblo y la letra con que
// se guarda: S sector, G grupo, E etapa, Z zona, B barrio.
var kinds = map[string]string{"ETAPA": "E", "GRUPO": "G", "GR": "G", "GRP": "G", "GP": "G", "GPO": "G",
	"SECT": "S", "SECTOR": "S", "STR": "S", "SEC": "S", "SCT": "S", "SC": "S", "ST": "S",
	"ZONA": "Z", "BARRIO": "B", "BR": "B"}

var (
	reParens = regexp.MustCompile(`\([^)]*\)`)
	// "SECTOR3GRUPO13", "ST3 GP13": la marca pegada a su número, y la que sigue pegada a él.
	reGlued    = regexp.MustCompile(`\b(SECTOR|SECT|SCT|SEC|SC|STR|ST|GRUPO|GRP|GPO|GP|GR|BARRIO|BR|ETAPA)\.?(\d{1,2}(?:[A-Z]\b)?)`)
	reMainEnd  = regexp.MustCompile(`,|\bSECT\b|\bETAPA\b|\bGRUPO\b|\bBARRIO\b`)
	reNumber   = regexp.MustCompile(`^0*(\d{1,2})(RA|ERA|DA|TA|MA|VA|AVA|NA|ER|RO|TO)?$`)
	reLetter   = regexp.MustCompile(`^[A-Z]\d?$|^[1-9]\d?[A-Z]$`)
	reLeadZero = regexp.MustCompile(`^0+(.)`)

	// "P.M.V.", "U.P.I.S.": siglas con puntos, que nadie escribe en una dirección.
	reInitials    = regexp.MustCompile(`\b(?:[A-Z]\.){2,}`)
	rePlan        = regexp.MustCompile(`^PLAN INT(?:EGRAL)? .*?\b(?:PJV|AH|ASOC|COOP|URB|AGRUP) +(.+)$`)
	rePlanEnd     = regexp.MustCompile(`^PLAN INT(?:EGRAL)? .*?\b(?:PJV|AH|ASOC|COOP|URB|AGRUP) `)
	reStageNumber = regexp.MustCompile(` (?:[IVX]{1,4}|\d{1,2}(?:RA|ERA|DA|TA|MA|VA|NA)?) *$`)
	reProHousing  = regexp.MustCompile(`\bPRO[ -]+(?:VIVIENDA|VIV|COMPRA|COMPRADORES)\b`)
	reNamedSector = regexp.MustCompile(`\bSECT(?:OR)?[ -]+((?:\d{1,2} DE )?[A-Z][A-Z ]+)`)
	reSectorEnd   = regexp.MustCompile(`\b(?:SECT|SECTOR|GRUPO|ETAPA|BARRIO|PARCELA)\b`)
	reHasDigit    = regexp.MustCompile(`\d`)

	// "4 TA ETAPA": el número y su terminación escritos aparte.
	reSplitOrdinal = regexp.MustCompile(`\b(\d{1,2}) +(RA|ERA|DA|TA|MA|VA|AVA|NA|ER|RO|TO)\b`)
	rePuebloJoven  = regexp.MustCompile(`\bPUEBLOS? +J[OÓ]VEN(ES)?\b`)
)

// Break separa las partes de un texto (la urbanización y la calle) en la lista de
// palabras: un nombre no cruza de una parte a otra.
const Break = "|"

// link son las palabras que pueden ir entre la marca de un pueblo y su nombre.
var link = wordSet("DE DEL LA LAS LOS EL Y")

func wordSet(s string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(s) {
		m[w] = true
	}
	return m
}

// Words parte un nombre o un texto en palabras comparables: sin tildes ni signos,
// con "GRUPO20" separado y las abreviaturas expandidas. Las partes separadas con
// Break siguen separadas.
func Words(s string) []string {
	s = rePuebloJoven.ReplaceAllString(strings.ToUpper(s), " PJ ")
	s = reProHousing.ReplaceAllString(s, " VIV ")
	s = reGlued.ReplaceAllString(s, "$1 $2 ")
	s = reGlued.ReplaceAllString(s, "$1 $2 ")
	s = reSplitOrdinal.ReplaceAllString(s, "$1$2")
	var out []string
	for i, part := range strings.Split(s, Break) {
		if i > 0 {
			out = append(out, Break)
		}
		out = append(out, words(part)...)
	}
	return out
}

func words(s string) []string {
	var out []string
	for _, w := range strings.Fields(txt.Key(s)) {
		if w == "RESIDENCIAL" { // "GRUPO RESIDENCIAL 4" es el grupo 4
			continue
		}
		if a, ok := abbreviation[w]; ok {
			w = a
		}
		if n, ok := numeral[w]; ok {
			w = n
		}
		// "PRIMERO DE ABRIL" y "1ro de abril" son el mismo nombre.
		if n, ok := ordinal[w]; ok && len(w) >= 4 {
			w = n
		} else if m := reNumber.FindStringSubmatch(w); m != nil && m[2] != "" {
			w = m[1]
		}
		out = append(out, w)
	}
	return out
}

// value es el valor de una subdivisión ("SEGUNDA" y "2DA" son 2; "A" y "B2" quedan
// igual), o "" si la palabra no es un valor.
func value(w string) string {
	if n, ok := ordinal[w]; ok {
		return n
	}
	if m := reNumber.FindStringSubmatch(w); m != nil {
		return m[1]
	}
	if reLetter.MatchString(w) {
		return w
	}
	return ""
}

// Quals saca las subdivisiones que nombran las palabras: por cada letra de kinds,
// sus valores. El valor es la palabra que sigue a la marca o, si no lo es, la que
// la precede ("3 ETAPA").
func Quals(words []string) map[string][]string {
	out := map[string][]string{}
	for i, w := range words {
		k := kinds[w]
		if k == "" {
			continue
		}
		for _, j := range []int{i + 1, i - 1} {
			if j < 0 || j >= len(words) || kinds[words[j]] != "" {
				continue
			}
			if j == i+1 && j+2 < len(words) && words[j+1] == "DE" && month[words[j+2]] {
				break // "Sector 12 de Noviembre" es un nombre, no el sector 12
			}
			if v := value(words[j]); v != "" {
				if !contains(out[k], v) {
					out[k] = append(out[k], v)
				}
				break
			}
		}
	}
	return out
}

// Main devuelve las palabras que distinguen el nombre principal de un pueblo: las
// de su primera línea hasta la primera subdivisión, sin las genéricas ni los
// números de registro.
func Main(name string) []string {
	first, _, _ := strings.Cut(strings.ToUpper(name), "\n")
	first = reParens.ReplaceAllString(first, " ")
	first = reInitials.ReplaceAllString(first, " ")
	// "PRO VIVIENDA" no es nombre; "Los Olmos de Pro" sí.
	first = reProHousing.ReplaceAllString(first, " ")
	if loc := rePlanEnd.FindStringIndex(first); loc != nil {
		first = first[:strings.LastIndex(first[:loc[1]-1], " ")]
	}
	if loc := reMainEnd.FindStringIndex(first); loc != nil {
		// "LOS OLMOS II ETAPA": el número de la etapa no es parte del nombre.
		first = reStageNumber.ReplaceAllString(first[:loc[0]], "")
	}
	var out []string
	for _, w := range Words(first) {
		if generic[w] || len(w) > 2 && isDigits(w) || contains(out, w) {
			continue
		}
		out = append(out, w)
	}
	return out
}

// Alt devuelve los otros nombres con que se escribe un pueblo, además del principal:
// el pueblo dentro de un plan integral ("PLAN INT PAMPAS PJV LOS OLMOS" es Los
// Olmos), el nombre entre paréntesis y el de un sector con nombre propio.
func Alt(name string) [][]string {
	up := strings.ToUpper(strings.Join(strings.Fields(name), " "))
	var out [][]string
	add := func(s string) {
		m := Main(s)
		if len(m) == 0 {
			return
		}
		for _, o := range out {
			if strings.Join(o, " ") == strings.Join(m, " ") {
				return
			}
		}
		out = append(out, m)
	}
	if m := rePlan.FindStringSubmatch(up); m != nil {
		add(m[1])
	}
	for _, m := range reParens.FindAllString(up, -1) {
		if !reHasDigit.MatchString(m) && len(Quals(Words(m))) == 0 && !strings.Contains(m, "ETAPA") {
			add(strings.Trim(m, "()"))
		}
	}
	for _, m := range reNamedSector.FindAllStringSubmatch(reParens.ReplaceAllString(up, " "), -1) {
		if w := Words(m[1]); len(w) > 0 && (value(w[0]) == "" || len(w) > 2 && w[1] == "DE" && month[w[2]]) {
			add(reSectorEnd.Split(m[1], 2)[0])
		}
	}
	return out
}

// Code normaliza una manzana o un lote: sin separadores ni ceros a la izquierda.
func Code(s string) string {
	k := strings.ReplaceAll(txt.Key(s), " ", "")
	return reLeadZero.ReplaceAllString(k, "$1")
}

// Has dice si la palabra está en el texto, tolerando una letra de diferencia o un
// recorte en las palabras de cinco letras o más ("QUISPHE" por "QUISPE").
func Has(word string, text []string) bool {
	for _, t := range text {
		if same(word, t) {
			return true
		}
	}
	return false
}

// same dice si dos palabras son la misma con un error de escritura: un plural o un
// recorte de hasta dos letras, o una letra de diferencia en palabras de seis o más.
// Más tolerancia junta nombres distintos: "GRAMA" y "GRAMADAL", "MARIA" y "MARINA",
// "LOMAS" y "COMAS".
func same(word, t string) bool {
	if t == word {
		return true
	}
	short, long := word, t
	if len(short) > len(long) {
		short, long = long, short
	}
	if len(short) >= 5 && len(long)-len(short) <= 2 && strings.HasPrefix(long, short) {
		return true
	}
	return len(short) >= 6 && txt.EditDistance(word, t) <= 1
}

// cut dice si t es la palabra recortada al final de un campo ("SEÑOR DE LOS MILAG").
func cut(word string, text []string, i int) bool {
	t := text[i]
	return len(t) >= 5 && strings.HasPrefix(word, t) && (i == len(text)-1 || text[i+1] == Break)
}

// Phrase dice si el nombre principal de un pueblo está escrito en el texto como un
// nombre: empieza al inicio de una parte o después de una marca de pueblo ("AH Los
// Ángeles", no "Cerro Los Ángeles" ni "colegio Ricardo Palma") y sus palabras siguen
// en orden, con solo artículos y preposiciones en medio.
func Phrase(main, text []string) bool { return phrase(main, text, false) }

// PhraseAnywhere es Phrase sin exigir el lugar: el nombre puede venir tras otro
// ("Sector Los Olmos Monteverde Alto"). Solo vale con otro respaldo.
func PhraseAnywhere(main, text []string) bool { return phrase(main, text, true) }

func phrase(main, text []string, anywhere bool) bool {
	for i, t := range text {
		if !same(main[0], t) && !(len(main) == 1 && cut(main[0], text, i)) {
			continue
		}
		j := i - 1
		for j >= 0 && link[text[j]] {
			j--
		}
		// Antes del nombre puede ir su subdivisión: "Sector IV Los Olmos".
		if j >= 1 && kinds[text[j-1]] != "" && value(text[j]) != "" {
			j -= 2
		}
		if !anywhere && j >= 0 && text[j] != Break && !generic[text[j]] {
			continue
		}
		k, ok := i+1, true
		for _, w := range main[1:] {
			for k < len(text) && link[text[k]] {
				k++
			}
			if k >= len(text) || !same(w, text[k]) && !cut(w, text, k) {
				ok = false
				break
			}
			k++
		}
		if ok {
			return true
		}
	}
	return false
}

// Conflict dice si el texto y el pueblo nombran una misma clase de subdivisión con
// valores distintos ("4ta etapa" contra un pueblo que es la segunda).
func Conflict(text, settlement map[string][]string) bool {
	for k, vs := range text {
		other, ok := settlement[k]
		if !ok {
			continue
		}
		shared := false
		for _, v := range vs {
			shared = shared || contains(other, v)
		}
		if !shared {
			return true
		}
	}
	return false
}

// Agree dice si las subdivisiones del texto coinciden con las del pueblo: cada una
// de las que nombra el texto existe en el pueblo con alguno de sus valores.
func Agree(text, settlement map[string][]string) bool {
	for k, vs := range text {
		ok := false
		for _, v := range vs {
			ok = ok || contains(settlement[k], v)
		}
		if !ok {
			return false
		}
	}
	return true
}

// AgreeShared dice si el texto y el pueblo comparten alguna clase de subdivisión y
// coinciden en todas las que comparten: la etapa que el pueblo no tiene no cuenta.
func AgreeShared(text, settlement map[string][]string) bool {
	shared := false
	for k := range text {
		if _, ok := settlement[k]; ok {
			shared = true
		}
	}
	return shared && !Conflict(text, settlement)
}

// BlockGroup dice si el grupo del pueblo es la letra con que empieza la manzana
// ("L12" está en el grupo residencial L).
func BlockGroup(block string, settlement map[string][]string) bool {
	if len(block) < 2 || block[0] < 'A' || block[0] > 'Z' || block[1] < '0' || block[1] > '9' {
		return false
	}
	for _, g := range settlement["G"] {
		if g == block[:1] || g == value(block[:1]) {
			return true
		}
	}
	return false
}

// SameKinds dice si el texto nombra exactamente las mismas clases de subdivisión
// que el pueblo (sector y grupo, ni más ni menos).
func SameKinds(text, settlement map[string][]string) bool {
	if len(text) != len(settlement) {
		return false
	}
	for k := range text {
		if _, ok := settlement[k]; !ok {
			return false
		}
	}
	return true
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func isDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}

// Names son todos los nombres de un pueblo: el principal y los demás.
func Names(main []string, alt [][]string) [][]string {
	return append([][]string{main}, alt...)
}
