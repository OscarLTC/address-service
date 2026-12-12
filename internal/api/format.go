package api

import (
	"fmt"
	"math"
	"strings"
	"time"

	"addrsvc/internal/resolver"
)

// Formatos de respuesta de /v1/geocode y /v1/geocode/batch (parámetro ?format=).
const (
	FormatStandard = "standard" // resolver.Result completo (el de siempre)
	FormatReport   = "report"   // para reportes y benchmarks: estado, normalizado, geocodificación, tiempos
	FormatSimple   = "simple"   // lo mínimo para integrar: estado, coordenada y dirección
)

// Estados del formato report. MATCH exige vía, número y distrito con coordenada de
// puerta o interpolada; lo demás es una decisión conservadora para entregar a puerta.
const (
	StatusMatch       = "MATCH"        // vía y número ubicados: se puede entregar
	StatusApproximate = "APPROXIMATE"  // solo la calle, la cuadra o la zona: no es una puerta
	StatusClarify     = "CLARIFY"      // falta un dato o hay varias calles posibles: preguntar
	StatusUnverified  = "UNVERIFIED"   // la vía o el número no se pudieron comprobar
	StatusOutOfScope  = "OUT_OF_SCOPE" // fuera de las zonas activas
	StatusInvalid     = "INVALID"      // no es una dirección
)

// Timing son los tiempos de una respuesta.
type Timing struct {
	NormalizationMS float64 `json:"normalization_ms"`
	GeocodingMS     float64 `json:"geocoding_ms"`
	TotalMS         float64 `json:"total_ms"`
}

// ReportNormalized es la dirección normalizada del formato report.
type ReportNormalized struct {
	FullAddress string  `json:"full_address"`
	StreetType  string  `json:"street_type"`
	StreetName  string  `json:"street_name"`
	HouseNumber *string `json:"house_number"`
	Unit        *string `json:"unit"`
	District    string  `json:"district"`
	Province    string  `json:"province"`
	Department  string  `json:"department"`
	Country     string  `json:"country"`
	Ubigeo      string  `json:"ubigeo"`
	Reference   *string `json:"reference"`
}

// ReportGeocoding es la coordenada del formato report. Latitude y Longitude solo
// vienen con MATCH: son un destino de entrega. Cualquier otro punto va en
// ApproximateLocation y no sirve para entregar.
type ReportGeocoding struct {
	Latitude          *float64 `json:"latitude"`
	Longitude         *float64 `json:"longitude"`
	UsableForDelivery bool     `json:"usable_for_delivery"`
	Precision         string   `json:"precision"`
	Source            string   `json:"source"`
	// Confidence = StreetConfidence × LocationConfidence.
	Confidence          float64              `json:"confidence"`
	StreetConfidence    float64              `json:"street_confidence"`
	LocationConfidence  float64              `json:"location_confidence"`
	Decision            string               `json:"decision"`
	ApproximateLocation *ApproximateLocation `json:"approximate_location"`
}

// ApproximateLocation es un punto que orienta (la calle, la zona) pero no es una puerta.
type ApproximateLocation struct {
	Latitude          float64 `json:"latitude"`
	Longitude         float64 `json:"longitude"`
	Precision         string  `json:"precision"`
	UsableForDelivery bool    `json:"usable_for_delivery"`
}

// ReportError explica por qué no hay resultado.
type ReportError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ReportResult es una respuesta en formato report.
type ReportResult struct {
	CaseID      string           `json:"case_id,omitempty"`
	ExternalID  string           `json:"external_id,omitempty"`
	Input       string           `json:"input"`
	Status      string           `json:"status"`
	Normalized  ReportNormalized `json:"normalized"`
	Geocoding   ReportGeocoding  `json:"geocoding"`
	Performance Timing           `json:"performance"`
	Warnings    []string         `json:"warnings"`
	Error       *ReportError     `json:"error"`
}

// SimpleResult es una respuesta en formato simple. La coordenada solo viene con MATCH.
type SimpleResult struct {
	ExternalID        string   `json:"external_id,omitempty"`
	Status            string   `json:"status"`
	Address           string   `json:"address,omitempty"`
	Latitude          *float64 `json:"latitude"`
	Longitude         *float64 `json:"longitude"`
	UsableForDelivery bool     `json:"usable_for_delivery"`
	Precision         string   `json:"precision,omitempty"`
	Confidence        float64  `json:"confidence"`
}

// ReportStatus traduce la decisión del resolver al estado del formato report.
func ReportStatus(r resolver.Result) string {
	has := func(f string) bool {
		for _, x := range r.Flags {
			if x == f {
				return true
			}
		}
		return false
	}
	c := r.Normalized.Components
	switch {
	case r.Status == "OUT_OF_SCOPE":
		return StatusOutOfScope
	case has("EMPTY_ADDRESS") || has("NEGATIVE_NUMBER") || (!hasLetter(c.StreetName) && c.StreetType == "" && c.Urbanization == "" && c.Block == "" && (c.Number == "" || len(c.Number) > 5 || c.StreetName != "")):
		// Sin vía ni zona, un número de 6 cifras o más no es una puerta (un teléfono, un código).
		return StatusInvalid
	case c.StreetName == "" || c.Number == "" || c.Number == "S/N":
		// Falta la vía o el número: para entregar a puerta hay que preguntar.
		return StatusClarify
	case r.Decision == resolver.AutoAccept || r.Decision == resolver.AcceptFlagged:
		switch r.PrecisionLevel {
		case resolver.AddressPoint, resolver.SegmentInterpolated:
			return StatusMatch
		case resolver.Street, resolver.Zone:
			return StatusApproximate
		}
		return StatusClarify
	case has("DISTRICT_NOT_CERTIFIED") || has("STREET_NOT_FOUND") || has("EXTRAPOLATED_FROM_ANCHORS") || has("LONG_STREET_WITHOUT_ANCHOR"):
		return StatusUnverified
	case r.Decision == resolver.Reject:
		return StatusInvalid
	}
	return StatusClarify
}

func hasLetter(s string) bool {
	for _, r := range s {
		if r >= 'A' && r <= 'Z' || r == 'Ñ' {
			return true
		}
	}
	return false
}

var errorMessages = map[string]string{
	StatusOutOfScope: "La dirección está fuera de las zonas de cobertura activas.",
	StatusInvalid:    "El texto no tiene una vía, un número o una zona reconocible.",
}

// Report arma la respuesta en formato report.
func Report(input string, r resolver.Result, t Timing) ReportResult {
	out := ReportResult{Input: input, Status: ReportStatus(r), Performance: t, Warnings: r.Flags}
	if out.Warnings == nil {
		out.Warnings = []string{}
	}
	typ, name := matchedStreet(r)
	c := r.Normalized.Components
	loc := r.Normalized.Location
	n := ReportNormalized{
		StreetType: typ, StreetName: titleCase(name),
		HouseNumber: optional(strings.TrimSpace(strings.TrimPrefix(c.Number, "S/N"))),
		Unit:        optional(unitValue(c.Interior)), Reference: optional(strings.ToLower(c.Reference)),
		District: titleCase(loc.District), Province: titleCase(loc.Province), Department: titleCase(loc.Department),
		Ubigeo: firstNonEmpty(r.Ubigeo, loc.Ubigeo),
	}
	if n.Ubigeo != "" {
		n.Country = "PE"
	}
	n.FullAddress = fullAddress(n)
	out.Normalized = n
	out.Geocoding = ReportGeocoding{Precision: r.PrecisionLevel, Source: r.Source, Decision: r.Decision,
		StreetConfidence: round2(r.Score), LocationConfidence: round2(r.LocationConfidence),
		Confidence: round2(r.Score * r.LocationConfidence)}
	switch {
	case r.Location == nil || out.Status == StatusInvalid || out.Status == StatusOutOfScope:
	case out.Status == StatusMatch:
		lat, lng := r.Location.Lat, r.Location.Lng
		out.Geocoding.Latitude, out.Geocoding.Longitude = &lat, &lng
		out.Geocoding.UsableForDelivery = true
	default:
		out.Geocoding.ApproximateLocation = &ApproximateLocation{Latitude: r.Location.Lat, Longitude: r.Location.Lng, Precision: r.PrecisionLevel}
	}
	if msg, ok := errorMessages[out.Status]; ok {
		out.Error = &ReportError{Code: out.Status, Message: msg}
	}
	return out
}

// Simple arma la respuesta en formato simple.
func Simple(r resolver.Result) SimpleResult {
	rep := Report("", r, Timing{})
	return SimpleResult{Status: rep.Status, Address: rep.Normalized.FullAddress, Latitude: rep.Geocoding.Latitude,
		Longitude: rep.Geocoding.Longitude, UsableForDelivery: rep.Geocoding.UsableForDelivery,
		Precision: rep.Geocoding.Precision, Confidence: rep.Geocoding.Confidence}
}

// matchedStreet devuelve el tipo y el nombre de la calle elegida por el resolver o,
// sin calle, los del texto.
func matchedStreet(r resolver.Result) (typ, name string) {
	for _, c := range r.Candidates {
		if c.StreetID == r.StreetID && r.StreetID != 0 {
			for t := range streetAbbrev {
				if rest, ok := strings.CutPrefix(c.Name, t+" "); ok {
					return t, rest
				}
			}
			return "", c.Name
		}
	}
	return r.Normalized.Components.StreetType, r.Normalized.Components.StreetName
}

var streetAbbrev = map[string]string{
	"AVENIDA": "Av.", "CALLE": "Calle", "JIRON": "Jr.", "PASAJE": "Psje.", "MALECON": "Malecón", "PARQUE": "Parque",
	"ALAMEDA": "Alameda", "PROLONGACION": "Prol.", "OVALO": "Óvalo", "PLAZA": "Plaza", "PASEO": "Paseo",
	"CARRETERA": "Carretera", "AUTOPISTA": "Autopista", "CAMINO": "Camino",
}

func fullAddress(n ReportNormalized) string {
	var parts []string
	street := strings.TrimSpace(firstNonEmpty(streetAbbrev[n.StreetType], titleCase(n.StreetType)) + " " + n.StreetName)
	if n.HouseNumber != nil {
		street += " " + *n.HouseNumber
	}
	dept := n.Department
	if dept == n.Province {
		dept = "" // "Miraflores, Lima, Perú", no "Lima, Lima"
	}
	for _, p := range []string{street, n.District, n.Province, dept} {
		if p = strings.TrimSpace(p); p != "" {
			parts = append(parts, p)
		}
	}
	if n.Country == "PE" {
		parts = append(parts, "Perú")
	}
	return strings.Join(parts, ", ")
}

var lowerWords = map[string]bool{"de": true, "del": true, "la": true, "las": true, "los": true, "el": true, "y": true, "e": true}

// titleCase pasa "ALFREDO BENAVIDES" a "Alfredo Benavides" y deja en minúscula
// los conectores ("Paseo de la República").
func titleCase(s string) string {
	words := strings.Fields(strings.ToLower(s))
	for i, w := range words {
		if i > 0 && lowerWords[w] {
			continue
		}
		r := []rune(w)
		r[0] = []rune(strings.ToUpper(string(r[0])))[0]
		words[i] = string(r)
	}
	return strings.Join(words, " ")
}

// unitValue quita el marcador del interior: "DPTO 302" -> "302".
func unitValue(interior string) string {
	f := strings.Fields(interior)
	if len(f) >= 2 {
		return strings.Join(f[1:], " ")
	}
	return interior
}

func optional(s string) *string {
	if s = strings.TrimSpace(s); s == "" {
		return nil
	}
	return &s
}

func firstNonEmpty(xs ...string) string {
	for _, x := range xs {
		if x != "" {
			return x
		}
	}
	return ""
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }

// Millis pasa una duración a milisegundos con tres decimales: una dirección se
// resuelve en decenas de microsegundos.
func Millis(d time.Duration) float64 { return math.Round(float64(d.Nanoseconds())/1e3) / 1e3 }

// ParseFormat valida el parámetro ?format=.
func ParseFormat(v string) (string, error) {
	switch v {
	case "", FormatStandard:
		return FormatStandard, nil
	case FormatReport, FormatSimple:
		return v, nil
	}
	return "", fmt.Errorf("formato %q desconocido: usa standard, report o simple", v)
}
