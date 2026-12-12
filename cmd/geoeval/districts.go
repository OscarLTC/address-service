package main

import (
	"encoding/json"
	"fmt"
	"html/template"
	"math"
	"os"
	"sort"
	"strings"

	"addrsvc/internal/geo"
	"addrsvc/internal/resolver"
)

// minRows es el mínimo de filas para que el acierto de un distrito se muestre como
// medido. Con menos, un solo caso mueve el porcentaje en más de 3 puntos.
const minRows = 30

// districtStats acumula, para un distrito, cuántas filas pasarían sin revisión y
// cuántas de ellas caen dentro del umbral de su precisión.
type districtStats struct {
	Ubigeo, Name string
	Rows         int // filas medidas, con o sin ubicación
	Auto         int // AUTO_ACCEPT o ACCEPT_FLAGGED con precisión juzgable
	AutoOK       int
	AA           int // solo AUTO_ACCEPT
	AAOK         int
	Review       int // REVIEW o REJECT
}

func (d *districtStats) add(decision, prec string, ok, judgeable bool) {
	d.Rows++
	switch {
	case decision == resolver.Review || decision == resolver.Reject:
		d.Review++
	case !judgeable:
		// Aceptada con precisión de distrito: no tiene umbral, se cuenta como revisión
		// porque esa coordenada no sirve para entregar.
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

func pctOf(a, b int) float64 {
	if b == 0 {
		return math.NaN()
	}
	return 100 * float64(a) / float64(b)
}

// Coverage es la proporción que pasaría sin revisión; Accuracy, cuántas de ellas aciertan.
func (d *districtStats) Coverage() float64   { return pctOf(d.Auto, d.Rows) }
func (d *districtStats) Accuracy() float64   { return pctOf(d.AutoOK, d.Auto) }
func (d *districtStats) AAAccuracy() float64 { return pctOf(d.AAOK, d.AA) }
func (d *districtStats) Measured() bool      { return d.Auto >= minRows }

func fmtPct(v float64) string {
	if math.IsNaN(v) {
		return "—"
	}
	return fmt.Sprintf("%.1f %%", v)
}

func sortedDistricts(m map[string]*districtStats) []*districtStats {
	out := make([]*districtStats, 0, len(m))
	for _, d := range m {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Rows > out[j].Rows || out[i].Rows == out[j].Rows && out[i].Ubigeo < out[j].Ubigeo
	})
	return out
}

func printDistricts(m map[string]*districtStats, focus map[string]bool) {
	if len(m) == 0 {
		return
	}
	fmt.Printf("## Acierto por distrito\n\nDistrito de la verdad (ubigeo esperado). \"Sin revisión\" son AUTO_ACCEPT y ACCEPT_FLAGGED con precisión juzgable; el acierto es la parte de ellas dentro del umbral. Con menos de %d filas sin revisión, el acierto es orientativo.\n\n", minRows)
	fmt.Printf("| Distrito | Filas | Sin revisión | Acierto sin revisión | AUTO_ACCEPT | Acierto AUTO_ACCEPT |\n|---|---:|---:|---:|---:|---:|\n")
	for _, d := range sortedDistricts(m) {
		name := d.Name
		if focus[d.Ubigeo] {
			name = "**" + name + "** (foco)"
		}
		if !d.Measured() {
			name += " ·"
		}
		fmt.Printf("| %s | %d | %s | %s | %d | %s |\n", name, d.Rows, fmtPct(d.Coverage()), fmtPct(d.Accuracy()), d.AA, fmtPct(d.AAAccuracy()))
	}
	fmt.Println()
}

// reportData es lo que recibe la plantilla HTML: solo cifras agregadas por
// distrito, ninguna dirección.
type reportData struct {
	Title, Snapshot, Split, Truth string
	Total, MinRows                int
	Width, Height                 int
	Shapes                        []shape
	Rows                          []*districtStats
	Focus                         map[string]bool
	Overall                       *districtStats
}

type shape struct {
	Ubigeo, Name, Path, Fill, Tip string
	Focus                         bool
	LabelX, LabelY                float64
	Label                         string
}

// color devuelve la clase de color de un acierto: rojo por debajo de 80 %, ámbar hasta 95 %, verde desde 98 %.
func color(d *districtStats) string {
	if d == nil || d.Auto == 0 {
		return "nodata"
	}
	if !d.Measured() {
		return "few"
	}
	a := d.Accuracy()
	switch {
	case a >= 98:
		return "good"
	case a >= 95:
		return "ok"
	case a >= 80:
		return "warn"
	default:
		return "bad"
	}
}

func writeHTML(path, districtsPath string, m map[string]*districtStats, focus map[string]bool, data reportData) error {
	raw, err := os.ReadFile(districtsPath)
	if err != nil {
		return err
	}
	var f geo.DistrictsFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return err
	}
	// Solo la provincia de Lima, la zona activa. El encuadre se ajusta a los
	// distritos con datos: la periferia sin entregas ocuparía casi todo el mapa.
	var list []*geo.District
	minX, minY, maxX, maxY := math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)
	for _, d := range f.Districts {
		if !strings.HasPrefix(d.Ubigeo, "1501") {
			continue
		}
		list = append(list, d)
		if s := m[d.Ubigeo]; s == nil || s.Rows < 5 {
			continue
		}
		for _, r := range d.Rings {
			for _, p := range r {
				minX, maxX = math.Min(minX, p[0]), math.Max(maxX, p[0])
				minY, maxY = math.Min(minY, p[1]), math.Max(maxY, p[1])
			}
		}
	}
	if math.IsInf(minX, 1) {
		return fmt.Errorf("ningún distrito de Lima con datos para el mapa")
	}
	padX, padY := (maxX-minX)*0.04, (maxY-minY)*0.04
	minX, maxX, minY, maxY = minX-padX, maxX+padX, minY-padY, maxY+padY
	k := math.Cos((minY + maxY) / 2 * math.Pi / 180)
	data.Width = 1000
	scale := float64(data.Width) / ((maxX - minX) * k)
	data.Height = int(math.Ceil((maxY - minY) * scale))
	proj := func(p geo.Point) (float64, float64) {
		return (p[0] - minX) * k * scale, (maxY - p[1]) * scale
	}
	for _, d := range list {
		var b strings.Builder
		var cx, cy, n float64
		for _, r := range d.Rings {
			lastX, lastY := math.Inf(1), math.Inf(1)
			for i, p := range r {
				x, y := proj(p)
				if i > 0 && i < len(r)-1 && math.Hypot(x-lastX, y-lastY) < 1.2 {
					continue
				}
				if i == 0 {
					fmt.Fprintf(&b, "M%.1f %.1f", x, y)
				} else {
					fmt.Fprintf(&b, "L%.1f %.1f", x, y)
				}
				lastX, lastY = x, y
				cx, cy, n = cx+x, cy+y, n+1
			}
			b.WriteString("Z")
		}
		s := m[d.Ubigeo]
		tip := d.Name + ": sin datos"
		label := ""
		if s != nil {
			tip = fmt.Sprintf("%s: %d filas; sin revisión %s; acierto %s", d.Name, s.Rows, fmtPct(s.Coverage()), fmtPct(s.Accuracy()))
			if s.Auto > 0 {
				label = fmt.Sprintf("%.0f", s.Accuracy())
			}
		}
		data.Shapes = append(data.Shapes, shape{Ubigeo: d.Ubigeo, Name: d.Name, Path: b.String(), Fill: color(s),
			Tip: tip, Focus: focus[d.Ubigeo], LabelX: cx / math.Max(n, 1), LabelY: cy / math.Max(n, 1), Label: label})
	}
	// El distrito en foco se dibuja al final para que su borde quede encima.
	sort.SliceStable(data.Shapes, func(i, j int) bool { return !data.Shapes[i].Focus && data.Shapes[j].Focus })
	data.Rows = sortedDistricts(m)
	data.Focus = focus
	data.MinRows = minRows

	out, err := os.Create(path)
	if err != nil {
		return err
	}
	defer out.Close()
	return reportTmpl.Execute(out, data)
}

var reportTmpl = template.Must(template.New("report").Funcs(template.FuncMap{
	"pct":   fmtPct,
	"color": color,
}).Parse(`<!doctype html>
<html lang="es">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Acierto por distrito</title>
<style>
:root{--bg:#f7f7f5;--panel:#fff;--fg:#1d1d1b;--muted:#6b6b66;--line:#e2e1dc;--edge:#ffffff;
--good:#2f9e5b;--ok:#8cc63f;--warn:#e8a33d;--bad:#d64545;--few:#c9c7bf;--nodata:#ecebe6;--focus:#1d1d1b}
@media (prefers-color-scheme:dark){:root{--bg:#161615;--panel:#1f1f1d;--fg:#ecebe6;--muted:#9a9a93;--line:#33332f;--edge:#161615;
--good:#3fb871;--ok:#9bd14f;--warn:#e8a33d;--bad:#e05a5a;--few:#55544e;--nodata:#2a2a27;--focus:#ffffff}}
*{box-sizing:border-box}
body{margin:0;background:var(--bg);color:var(--fg);font:15px/1.5 system-ui,-apple-system,"Segoe UI",sans-serif}
main{max-width:1180px;margin:0 auto;padding:24px 16px 48px}
h1{font-size:22px;margin:0 0 4px}
.sub{color:var(--muted);margin:0 0 20px;font-size:13px}
.kpis{display:grid;grid-template-columns:repeat(auto-fit,minmax(170px,1fr));gap:12px;margin-bottom:20px}
.kpi{background:var(--panel);border:1px solid var(--line);border-radius:10px;padding:12px 14px}
.kpi b{display:block;font-size:24px;font-variant-numeric:tabular-nums}
.kpi span{color:var(--muted);font-size:13px}
.grid{display:grid;grid-template-columns:minmax(0,1fr) minmax(0,1fr);gap:16px;align-items:start}
@media (max-width:860px){.grid{grid-template-columns:1fr}}
.card{background:var(--panel);border:1px solid var(--line);border-radius:10px;padding:12px}
svg{width:100%;height:auto;display:block}
path{stroke:var(--edge);stroke-width:1.2}
path.focus{stroke:var(--focus);stroke-width:3}
path:hover{opacity:.8}
text{font-size:24px;font-weight:600;fill:var(--fg);text-anchor:middle;pointer-events:none;paint-order:stroke;stroke:var(--panel);stroke-width:5px}
.legend{display:flex;flex-wrap:wrap;gap:6px 14px;font-size:12px;color:var(--muted);margin-top:8px}
.legend i{display:inline-block;width:12px;height:12px;border-radius:3px;margin-right:5px;vertical-align:-2px}
.tbl{overflow-x:auto}
table{border-collapse:collapse;width:100%;font-size:13px;font-variant-numeric:tabular-nums}
th,td{padding:6px 6px;border-bottom:1px solid var(--line);text-align:right;white-space:nowrap}
th:first-child,td:first-child{text-align:left}
th{color:var(--muted);font-weight:600}
tr.focus td{font-weight:700}
tr.few td{color:var(--muted)}
.c-good{fill:var(--good);background:var(--good)}.c-ok{fill:var(--ok);background:var(--ok)}.c-warn{fill:var(--warn);background:var(--warn)}.c-bad{fill:var(--bad);background:var(--bad)}.c-few{fill:var(--few);background:var(--few)}.c-nodata{fill:var(--nodata);background:var(--nodata)}
.dot{display:inline-block;width:10px;height:10px;border-radius:50%;margin-right:6px;vertical-align:0}
.n{color:var(--muted)}
.note{color:var(--muted);font-size:12px;margin-top:10px}
</style>
</head>
<body>
<main>
<h1>Acierto por distrito</h1>
<p class="sub">Snapshot {{.Snapshot}} · partición {{.Split}} · verdad: {{.Truth}} · {{.Total}} direcciones medidas</p>
<div class="kpis">
 <div class="kpi"><b>{{pct .Overall.Accuracy}}</b><span>acierto sin revisión (Lima)</span></div>
 <div class="kpi"><b>{{pct .Overall.Coverage}}</b><span>pasa sin revisión</span></div>
 <div class="kpi"><b>{{pct .Overall.AAAccuracy}}</b><span>acierto en AUTO_ACCEPT ({{.Overall.AA}} filas)</span></div>
 {{range .Rows}}{{if index $.Focus .Ubigeo}}<div class="kpi"><b>{{pct .Accuracy}}</b><span>acierto sin revisión en {{.Name}} (foco), {{pct .Coverage}} sin revisión</span></div>{{end}}{{end}}
</div>
<div class="grid">
 <div class="card">
  <svg viewBox="0 0 {{.Width}} {{.Height}}" role="img" aria-label="Mapa de Lima por acierto sin revisión">
  {{range .Shapes}}<path d="{{.Path}}" class="c-{{.Fill}}{{if .Focus}} focus{{end}}"><title>{{.Tip}}</title></path>
  {{end}}{{range .Shapes}}{{if .Label}}<text x="{{printf "%.0f" .LabelX}}" y="{{printf "%.0f" .LabelY}}">{{.Label}}</text>{{end}}
  {{end}}</svg>
  <div class="legend">
   <span><i class="c-good"></i>≥ 98 %</span><span><i class="c-ok"></i>95-98 %</span>
   <span><i class="c-warn"></i>80-95 %</span><span><i class="c-bad"></i>&lt; 80 %</span>
   <span><i class="c-few"></i>menos de {{.MinRows}} filas</span><span><i class="c-nodata"></i>sin datos</span>
  </div>
 </div>
 <div class="card tbl">
  <table>
   <thead><tr><th>Distrito</th><th>Filas</th><th>Sin revisión</th><th>Acierto</th><th>AUTO_ACCEPT</th></tr></thead>
   <tbody>
   {{range .Rows}}<tr class="{{if index $.Focus .Ubigeo}}focus{{end}}{{if not .Measured}} few{{end}}"><td><span class="dot c-{{color .}}"></span>{{.Name}}{{if index $.Focus .Ubigeo}} (foco){{end}}</td><td>{{.Rows}}</td><td>{{pct .Coverage}}</td><td>{{pct .Accuracy}}</td><td>{{if .AA}}{{pct .AAAccuracy}} <span class="n">({{.AA}})</span>{{else}}—{{end}}</td></tr>
   {{end}}</tbody>
  </table>
 </div>
</div>
<p class="note">Distrito de la verdad (ubigeo esperado). "Sin revisión" son las respuestas AUTO_ACCEPT y ACCEPT_FLAGGED con precisión juzgable; el acierto es la parte de ellas que cae dentro del umbral de su precisión (50 m punto o interpolado, 150 m calle, 300 m zona). En gris, distritos con menos de {{.MinRows}} filas sin revisión: su porcentaje es orientativo. El reporte solo contiene cifras agregadas.</p>
</main>
</body>
</html>
`))
