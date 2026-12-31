// Package accuracy mide el acierto del resolver contra la verdad de coordenadas del
// GPS de entrega (ADR 0005), por distrito, con validación cruzada: cada dirección se
// mide con un snapshot construido sin ella, así ninguna se responde a sí misma.
//
// Una respuesta "sin revisión" es AUTO_ACCEPT o ACCEPT_FLAGGED con una precisión que
// tiene umbral; acierta si cae dentro de él: 50 m en ADDRESS_POINT y
// SEGMENT_INTERPOLATED, 150 m en STREET y 300 m en ZONE (docs/plan.md).
package accuracy

import (
	"fmt"
	"hash/crc32"
	"math"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"addrsvc/internal/catalog"
	"addrsvc/internal/geo"
	"addrsvc/internal/golden"
	"addrsvc/internal/normalizer"
	"addrsvc/internal/resolver"
	"addrsvc/internal/snapbuild"
	"addrsvc/internal/snapshot"
)

// Threshold es, por nivel de precisión, la distancia desde la que una respuesta es error.
var Threshold = map[string]float64{
	resolver.AddressPoint: 50, resolver.SegmentInterpolated: 50, resolver.Street: 150, resolver.Zone: 300,
}

// MinRows es el mínimo de respuestas sin revisión para dar por medido el acierto de
// un distrito. Con menos, un solo caso mueve el porcentaje en más de 3 puntos.
const MinRows = 30

// Stats son las cifras de un distrito (o del total). Solo conteos: ninguna dirección.
type Stats struct {
	Ubigeo string `json:"ubigeo"`
	Name   string `json:"name"`
	Rows   int    `json:"rows"`    // direcciones medidas
	Auto   int    `json:"auto"`    // sin revisión, con precisión juzgable
	AutoOK int    `json:"auto_ok"` // de ellas, dentro del umbral
	AA     int    `json:"aa"`      // solo AUTO_ACCEPT
	AAOK   int    `json:"aa_ok"`
	Review int    `json:"review"` // a revisión, rechazadas o sin coordenada útil
}

// Add suma una respuesta. judgeable indica que su precisión tiene umbral.
func (d *Stats) Add(decision string, judgeable, ok bool) {
	d.Rows++
	switch {
	case decision == resolver.Review || decision == resolver.Reject || !judgeable:
		// Aceptada con precisión de distrito: esa coordenada no sirve para entregar.
		d.Review++
	default:
		d.Auto++
		if ok {
			d.AutoOK++
		}
		if decision == resolver.AutoAccept {
			d.AA++
			if ok {
				d.AAOK++
			}
		}
	}
}

func pct(a, b int) float64 {
	if b == 0 {
		return math.NaN()
	}
	return 100 * float64(a) / float64(b)
}

// Coverage es la parte que pasa sin revisión; Accuracy, cuánta de ella acierta;
// Solved, la parte del total resuelta bien sin intervención (la meta es el 100 %).
func (d *Stats) Coverage() float64   { return pct(d.Auto, d.Rows) }
func (d *Stats) Accuracy() float64   { return pct(d.AutoOK, d.Auto) }
func (d *Stats) AAAccuracy() float64 { return pct(d.AAOK, d.AA) }
func (d *Stats) Solved() float64     { return pct(d.AutoOK, d.Rows) }
func (d *Stats) Measured() bool      { return d.Auto >= MinRows }

// Judge compara una respuesta con la verdad.
func Judge(r resolver.Result, truth geo.Point) (judgeable, ok bool, errM float64) {
	if r.Location == nil {
		return false, false, math.NaN()
	}
	errM = resolver.Distance(truth, geo.Point{r.Location.Lng, r.Location.Lat})
	t, judgeable := Threshold[r.PrecisionLevel]
	return judgeable, judgeable && errM <= t, errM
}

// Env tiene lo necesario para construir un resolver igual al de producción.
type Env struct {
	DataDir   string
	cat       *catalog.Catalog
	lex       *normalizer.Lexicon
	zones     map[string]bool
	Districts *geo.Districts
}

// LoadEnv lee el catálogo, las reglas, las zonas y los límites de dataDir.
func LoadEnv(dataDir string) (*Env, error) {
	cat, err := catalog.Load(filepath.Join(dataDir, "catalog", "ubigeos.json"))
	if err != nil {
		return nil, err
	}
	lex, err := normalizer.LoadLexicon(filepath.Join(dataDir, "rules", "lexicon.json"))
	if err != nil {
		return nil, err
	}
	zones, err := normalizer.LoadZones(filepath.Join(dataDir, "config", "zones.json"))
	if err != nil {
		return nil, err
	}
	districts, err := geo.LoadDistricts(filepath.Join(dataDir, "geo", "districts.json"))
	if err != nil {
		return nil, err
	}
	return &Env{DataDir: dataDir, cat: cat, lex: lex, zones: zones, Districts: districts}, nil
}

// Normalizer crea un normalizador igual al del resolver.
func (e *Env) Normalizer() *normalizer.Normalizer {
	return normalizer.New(e.cat, e.lex, normalizer.Options{ActiveZones: e.zones})
}

// Resolver crea un resolver sobre el snapshot dado.
func (e *Env) Resolver(s *snapshot.Snapshot) *resolver.Resolver {
	return resolver.New(normalizer.New(e.cat, e.lex, normalizer.Options{ActiveZones: e.zones}), s, e.Districts.Centroids())
}

// Run es el resultado de una medición.
type Run struct {
	When      time.Time
	Snapshot  string // versión del snapshot del último pliegue (todas comparten datos)
	Method    string // "cv5": validación cruzada en 5 pliegues
	Truth     string
	Overall   Stats
	Districts map[string]*Stats
	// Results es el detalle por fila, para diagnosticar. No se guarda en la base:
	// identifica direcciones de clientes.
	Results []Result
}

// Result es la respuesta a una fila de la verdad.
type Result struct {
	ID, Ubigeo, Decision, Precision, Canonical, Source string
	Flags                                              []string
	ErrorM                                             float64
	Judgeable, OK                                      bool
}

// SortedDistricts devuelve los distritos de más a menos filas.
func (r *Run) SortedDistricts() []*Stats {
	out := make([]*Stats, 0, len(r.Districts))
	for _, d := range r.Districts {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Rows > out[j].Rows || out[i].Rows == out[j].Rows && out[i].Ubigeo < out[j].Ubigeo
	})
	return out
}

// Fold asigna una fila a uno de k pliegues, estable por su id.
func Fold(id string, k int) int { return int(crc32.ChecksumIEEE([]byte(id)) % uint32(k)) }

// CrossValidate construye k snapshots, cada uno sin las filas de un pliegue, y mide
// cada fila con el snapshot que no la tiene. Solo usa filas de GPS oro. Las filas
// fuera de las zonas activas no cuentan. progress, si no es nil, recibe el pliegue
// que empieza.
func CrossValidate(env *Env, base snapbuild.Options, truth []golden.Row, truthName string, k int, progress func(fold int)) (*Run, error) {
	return CrossValidateMethods(env, base, truth, truthName, k, progress, "gps_entrega_oro")
}

// CrossValidateMethods es CrossValidate con las filas de los métodos dados como
// verdad. Con "gps_entrega_plata" hay más filas por distrito, pero su GPS es menos
// preciso: parte de los errores que cuenta son de la verdad.
func CrossValidateMethods(env *Env, base snapbuild.Options, truth []golden.Row, truthName string, k int, progress func(fold int), methods ...string) (*Run, error) {
	if k < 2 {
		return nil, fmt.Errorf("hacen falta al menos 2 pliegues")
	}
	use := map[string]bool{}
	for _, m := range methods {
		use[m] = true
	}
	var rows []golden.Row
	for _, r := range truth {
		if use[r.VerificationMethod] && r.Lat != "" {
			rows = append(rows, r)
		}
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("la verdad no tiene filas de %s", strings.Join(methods, ", "))
	}
	run := &Run{When: time.Now(), Method: "cv" + strconv.Itoa(k), Truth: truthName,
		Overall: Stats{Name: "Total"}, Districts: map[string]*Stats{}}
	for f := 0; f < k; f++ {
		if progress != nil {
			progress(f)
		}
		o := base
		o.GPSIgnoreSplit = true
		o.GPSExclude = map[string]bool{}
		for _, r := range rows {
			if Fold(r.ID, k) == f {
				o.GPSExclude[r.ID] = true
			}
		}
		snap, err := snapbuild.Build(o)
		if err != nil {
			return nil, fmt.Errorf("pliegue %d: %w", f, err)
		}
		run.Snapshot = snap.Version
		res := env.Resolver(snap)
		for _, r := range rows {
			if !o.GPSExclude[r.ID] {
				continue
			}
			lat, err1 := strconv.ParseFloat(r.Lat, 64)
			lng, err2 := strconv.ParseFloat(r.Lng, 64)
			if err1 != nil || err2 != nil {
				continue
			}
			out := res.Geocode(normalizer.Request{Address: r.RawAddress, District: r.DistrictField,
				Province: r.ProvinceField, Department: r.DepartmentField})
			if out.Status == "OUT_OF_SCOPE" {
				continue
			}
			code := r.ExpectedUbigeo
			if code == "" {
				code = out.Ubigeo
			}
			d := run.Districts[code]
			if d == nil {
				d = &Stats{Ubigeo: code, Name: code}
				if x := env.Districts.ByCode(code); x != nil {
					d.Name = x.Name
				}
				run.Districts[code] = d
			}
			judgeable, ok, errM := Judge(out, geo.Point{lng, lat})
			run.Results = append(run.Results, Result{ID: r.ID, Ubigeo: code, Decision: out.Decision, Precision: out.PrecisionLevel,
				Canonical: out.Canonical, Source: out.Source, Flags: out.Flags, ErrorM: errM, Judgeable: judgeable, OK: ok})
			d.Add(out.Decision, judgeable, ok)
			run.Overall.Add(out.Decision, judgeable, ok)
		}
	}
	return run, nil
}
