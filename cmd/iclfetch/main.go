// Comando iclfetch: descarga del ArcGIS del Instituto Catastral de Lima las puertas
// de Barranco y las direcciones del Cercado, en el formato de capa de lotes, para
// medirlas como anclas (snapshotbuild -lotes, internal/snapbuild).
//
// Solo se piden la vía, el número y la geometría: el servidor expone en otras capas
// nombres de propietarios y solicitantes, que no se descargan. No se encontraron
// términos de uso: los datos sirven para medir, y usarlos con clientes es una
// decisión aparte.
//
// Las puertas de Barranco no dicen su calle; el snapshot la asigna por cercanía y
// descarta las de esquina.
//
// Con -rangos baja además, para los distritos que se indiquen, los rangos de
// numeración por cuadra de la capa "Vias LM" (toda Lima). Cada rango de un lado de
// la cuadra queda como dos puntos, el primer número y el último, cerca de los
// extremos del tramo. Medidos contra puertas de GPS confiables, ubican el número a
// 50 m o menos en Lince (97 %) y San Martín de Porres (94 %); en Surco y Surquillo
// no llegan al 65 %, y otros distritos casi no tienen rangos.
//
//	go run ./cmd/iclfetch -out data/lotes
//	go run ./cmd/iclfetch -rangos 150116,150135 -rangos-out data/rangos
//
// Con -vias baja, de la misma capa, el nombre y el trazo de las vías de un distrito
// y los guarda como una vía por nombre, en el formato de las vías del catastro
// (snapshotbuild -vias): así entran al snapshot las calles que OSM no tiene o
// tiene con otro nombre.
//
//	go run ./cmd/iclfetch -vias 150140,150103
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"addrsvc/internal/geo"
)

const server = "https://sit.icl.gob.pe/arcgis/rest/services/"

type source struct {
	ubigeo, layer, fields string
	// street indica si la capa trae el nombre de la vía.
	street bool
}

var sources = []source{
	{ubigeo: "150104", layer: server + "CONVENIOS/CARTOGRAFIA_BARRANCO/MapServer/4", fields: "NUM_PUERTA"},
	{ubigeo: "150101", layer: server + "HERRAMIENTAS/DIRECCIONES/MapServer/0", fields: "NOMBRE,NUMERO_MUNICIPAL", street: true},
}

var (
	// Puerta principal y sin letra: "190-P". Las secundarias, de garaje y "6570A-P"
	// repetirían el número en otro punto.
	mainDoor = regexp.MustCompile(`^(\d+)-P$`)
	simple   = regexp.MustCompile(`^\d+$`)
	viaType  = regexp.MustCompile(`^(JR|AV|PJ|CA|PQ|PL|PZ|CH|ML|AH)\.\s*`)
)

type feature struct {
	Type       string          `json:"type"`
	ID         any             `json:"id"`
	Geometry   json.RawMessage `json:"geometry"`
	Properties map[string]any  `json:"properties"`
}

type page struct {
	Type     string    `json:"type"`
	Features []feature `json:"features"`
	// ArcGIS avisa que quedan registros con exceededTransferLimit.
	Exceeded   bool `json:"exceededTransferLimit"`
	Properties struct {
		Exceeded bool `json:"exceededTransferLimit"`
	} `json:"properties"`
}

func main() {
	out := flag.String("out", "data/lotes", "directorio de salida (se crea <out>/<ubigeo>)")
	size := flag.Int("page", 1000, "registros por página")
	pause := flag.Duration("pause", 2*time.Second, "pausa entre páginas")
	ranges := flag.String("rangos", "", "ubigeos de los que bajar los rangos de numeración por cuadra, separados por coma (en vez de las puertas)")
	rangesOut := flag.String("rangos-out", "data/rangos", "directorio de salida de -rangos (se crea <dir>/<ubigeo>)")
	vias := flag.String("vias", "", "ubigeos de los que bajar los nombres y trazos de las vías, separados por coma (en vez de las puertas)")
	viasOut := flag.String("vias-out", "data/vias", "directorio de salida de -vias (se crea <dir>/<ubigeo>)")
	dataDir := flag.String("data", "data", "directorio de datos (límites de distritos, para -rangos y -vias)")
	flag.Parse()

	client := &http.Client{Timeout: 3 * time.Minute}
	if *vias != "" {
		districts, err := geo.LoadDistricts(filepath.Join(*dataDir, "geo", "districts.json"))
		if err != nil {
			log.Fatal(err)
		}
		for _, u := range strings.Split(*vias, ",") {
			if u = strings.TrimSpace(u); u != "" {
				if err := fetchVias(client, districts, u, *viasOut, *size, *pause); err != nil {
					log.Fatalf("vías %s: %v", u, err)
				}
			}
		}
		return
	}
	if *ranges != "" {
		districts, err := geo.LoadDistricts(filepath.Join(*dataDir, "geo", "districts.json"))
		if err != nil {
			log.Fatal(err)
		}
		for _, u := range strings.Split(*ranges, ",") {
			if u = strings.TrimSpace(u); u != "" {
				if err := fetchRanges(client, districts, u, *rangesOut, *size, *pause); err != nil {
					log.Fatalf("rangos %s: %v", u, err)
				}
			}
		}
		return
	}
	for _, s := range sources {
		var all []feature
		records := 0
		for offset := 0; ; {
			p, err := fetch(client, s, offset, *size, nil)
			if err != nil {
				log.Fatalf("%s desde %d: %v", s.ubigeo, offset, err)
			}
			for _, f := range p.Features {
				all = append(all, doors(s, f)...)
			}
			records += len(p.Features)
			offset += len(p.Features)
			log.Printf("%s: %d registros, %d números", s.ubigeo, records, len(all))
			if len(p.Features) == 0 || !(p.Exceeded || p.Properties.Exceeded) && len(p.Features) < *size {
				break
			}
			time.Sleep(*pause)
		}
		meta := map[string]string{
			"source":     s.layer,
			"provider":   "Instituto Catastral de Lima (sin términos de uso publicados)",
			"ubigeo":     s.ubigeo,
			"via":        "via",
			"numero":     "numero",
			"downloaded": time.Now().UTC().Format(time.RFC3339),
		}
		if !s.street {
			meta["asignar_calle"] = "cercania"
		}
		data, err := json.Marshal(map[string]any{"type": "FeatureCollection", "features": all, "_meta": meta})
		if err != nil {
			log.Fatal(err)
		}
		dir := filepath.Join(*out, s.ubigeo)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			log.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "lotes.geojson"), data, 0o644); err != nil {
			log.Fatal(err)
		}
		log.Printf("%s: %d números de %d registros", dir, len(all), records)
	}
}

// doors convierte un registro en un elemento por número de puerta utilizable. Una
// dirección del Cercado trae varios ("105, 109, 111") sobre el mismo lote.
func doors(s source, f feature) []feature {
	str := func(k string) string {
		v, _ := f.Properties[k].(string)
		return strings.TrimSpace(v)
	}
	var via string
	var numbers []string
	if s.street {
		via = viaType.ReplaceAllString(str("NOMBRE"), "")
		for _, n := range strings.Split(str("NUMERO_MUNICIPAL"), ",") {
			if n = strings.TrimSpace(n); simple.MatchString(n) {
				numbers = append(numbers, n)
			}
		}
	} else if m := mainDoor.FindStringSubmatch(str("NUM_PUERTA")); m != nil {
		numbers = []string{m[1]}
	}
	var out []feature
	for i, n := range numbers {
		id := fmt.Sprint(f.ID)
		if len(numbers) > 1 {
			id += "-" + strconv.Itoa(i)
		}
		out = append(out, feature{Type: "Feature", ID: s.ubigeo + ":" + id, Geometry: f.Geometry,
			Properties: map[string]any{"via": via, "numero": n}})
	}
	return out
}

// fetch pide una página en WGS84 y GeoJSON, ordenada por un campo único para que las
// páginas no se pisen.
func fetch(client *http.Client, s source, offset, count int, extra url.Values) (*page, error) {
	q := url.Values{
		"where": {"1=1"}, "outFields": {s.fields}, "outSR": {"4326"}, "f": {"geojson"},
		"orderByFields": {"OBJECTID"}, "resultOffset": {strconv.Itoa(offset)}, "resultRecordCount": {strconv.Itoa(count)},
	}
	for k, v := range extra {
		q[k] = v
	}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt*15) * time.Second)
		}
		req, _ := http.NewRequest(http.MethodGet, s.layer+"/query?"+q.Encode(), nil)
		req.Header.Set("User-Agent", "addrsvc-iclfetch")
		res, err := client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || res.StatusCode != http.StatusOK {
			lastErr = fmt.Errorf("HTTP %d: %v %.200s", res.StatusCode, err, body)
			continue
		}
		var p page
		if err := json.Unmarshal(body, &p); err != nil || p.Type != "FeatureCollection" {
			lastErr = fmt.Errorf("respuesta no es GeoJSON: %.200s", body)
			continue
		}
		return &p, nil
	}
	return nil, lastErr
}

const rangesLayer = server + "AGOL_Servicios/CAPAS_BASE_GP/MapServer/24"

// rangeInset es la distancia desde la esquina a la que se pone el primer y el
// último número de una cuadra, sin pasar de un quinto del tramo.
const rangeInset = 10.0

// fetchRanges baja los tramos con rango dentro del rectángulo del distrito y los
// guarda en el formato de capa de lotes. El snapshot descarta los puntos que caen
// fuera del distrito.
func fetchRanges(client *http.Client, districts *geo.Districts, ubigeo, out string, size int, pause time.Duration) error {
	d := districts.ByCode(ubigeo)
	if d == nil {
		return fmt.Errorf("distrito desconocido")
	}
	box := [4]float64{180, 90, -180, -90}
	for _, r := range d.Rings {
		for _, p := range r {
			box[0], box[1] = min(box[0], p[0]), min(box[1], p[1])
			box[2], box[3] = max(box[2], p[0]), max(box[3], p[1])
		}
	}
	q := url.Values{
		"where":     {"l_add_from>'0' OR r_add_from>'0'"},
		"outFields": {"OBJECTID_1,nom_calle,cuadra,l_add_from,l_add_to,r_add_from,r_add_to"},
		"geometry":  {fmt.Sprintf("%f,%f,%f,%f", box[0], box[1], box[2], box[3])}, "geometryType": {"esriGeometryEnvelope"},
		"inSR": {"4326"}, "orderByFields": {"OBJECTID_1"},
	}
	var all []feature
	st := map[string]int{}
	for offset := 0; ; {
		p, err := fetch(client, source{layer: rangesLayer}, offset, size, q)
		if err != nil {
			return err
		}
		for _, f := range p.Features {
			st["tramos"]++
			all = append(all, rangePoints(ubigeo, f, st)...)
		}
		offset += len(p.Features)
		log.Printf("%s: %d tramos, %d números", ubigeo, st["tramos"], len(all))
		if len(p.Features) == 0 || !(p.Exceeded || p.Properties.Exceeded) && len(p.Features) < size {
			break
		}
		time.Sleep(pause)
	}
	meta := map[string]string{
		"source":     rangesLayer,
		"provider":   "Instituto Catastral de Lima, rangos por cuadra (sin términos de uso publicados)",
		"ubigeo":     ubigeo,
		"via":        "via",
		"numero":     "numero",
		"tipo":       "rango",
		"downloaded": time.Now().UTC().Format(time.RFC3339),
	}
	data, err := json.Marshal(map[string]any{"type": "FeatureCollection", "features": all, "_meta": meta})
	if err != nil {
		return err
	}
	dir := filepath.Join(out, ubigeo)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "lotes.geojson"), data, 0o644); err != nil {
		return err
	}
	log.Printf("%s: %d números (%v)", dir, len(all), st)
	return nil
}

// rangePoints convierte los rangos de un tramo en puntos: el primer número de cada
// lado cerca del inicio del tramo y el último cerca del final. Un rango que no es
// de la cuadra que dice el tramo se descarta: suele ser de otra calle.
func rangePoints(ubigeo string, f feature, st map[string]int) []feature {
	var g struct {
		Type        string          `json:"type"`
		Coordinates json.RawMessage `json:"coordinates"`
	}
	var line [][2]float64
	if json.Unmarshal(f.Geometry, &g) == nil {
		switch g.Type {
		case "LineString":
			json.Unmarshal(g.Coordinates, &line)
		case "MultiLineString":
			var parts [][][2]float64
			if json.Unmarshal(g.Coordinates, &parts) == nil && len(parts) == 1 {
				line = parts[0]
			}
		}
	}
	if len(line) < 2 {
		st["sin_geometria"]++
		return nil
	}
	pts := make([]geo.Point, len(line))
	total := 0.0
	for i, c := range line {
		pts[i] = geo.Point{c[0], c[1]}
		if i > 0 {
			total += geo.DistanceM(pts[i-1], pts[i])
		}
	}
	if total == 0 {
		st["sin_geometria"]++
		return nil
	}
	inset := min(rangeInset, total/5)
	str := func(k string) string {
		v, _ := f.Properties[k].(string)
		return strings.TrimSpace(v)
	}
	block, _ := f.Properties["cuadra"].(float64)
	via := str("nom_calle")
	var out []feature
	for _, side := range []string{"l", "r"} {
		from, err1 := strconv.Atoi(str(side + "_add_from"))
		to, err2 := strconv.Atoi(str(side + "_add_to"))
		if err1 != nil || err2 != nil || from <= 0 || to <= 0 {
			continue
		}
		if block > 0 && (from/100 != int(block) || to/100 != int(block)) {
			st["rango_de_otra_cuadra"]++
			continue
		}
		st["rangos"]++
		ends := []struct {
			n  int
			at float64
		}{{from, inset}, {to, total - inset}}
		if from == to {
			ends = ends[:1]
			ends[0].at = total / 2
		}
		for _, e := range ends {
			p := along(pts, e.at)
			geom, _ := json.Marshal(map[string]any{"type": "Point", "coordinates": []float64{p[0], p[1]}})
			out = append(out, feature{Type: "Feature", ID: fmt.Sprintf("%s:%v-%s%d", ubigeo, f.Properties["OBJECTID_1"], side, e.n),
				Geometry: geom, Properties: map[string]any{"via": via, "numero": strconv.Itoa(e.n)}})
		}
	}
	return out
}

// along devuelve el punto a d metros del inicio de la línea.
func along(pts []geo.Point, d float64) geo.Point {
	for i := 1; i < len(pts); i++ {
		l := geo.DistanceM(pts[i-1], pts[i])
		if d <= l && l > 0 {
			t := d / l
			return geo.Point{pts[i-1][0] + t*(pts[i][0]-pts[i-1][0]), pts[i-1][1] + t*(pts[i][1]-pts[i-1][1])}
		}
		d -= l
	}
	return pts[len(pts)-1]
}

// fetchVias baja los tramos con nombre dentro del rectángulo del distrito, se queda
// con los que tienen su punto medio dentro de él y los junta por tipo y nombre.
func fetchVias(client *http.Client, districts *geo.Districts, ubigeo, out string, size int, pause time.Duration) error {
	d := districts.ByCode(ubigeo)
	if d == nil {
		return fmt.Errorf("distrito desconocido")
	}
	box := [4]float64{180, 90, -180, -90}
	for _, r := range d.Rings {
		for _, p := range r {
			box[0], box[1] = min(box[0], p[0]), min(box[1], p[1])
			box[2], box[3] = max(box[2], p[0]), max(box[3], p[1])
		}
	}
	q := url.Values{
		"where":     {"nom_calle>' '"},
		"outFields": {"OBJECTID_1,tipo_via,nom_calle"},
		"geometry":  {fmt.Sprintf("%f,%f,%f,%f", box[0], box[1], box[2], box[3])}, "geometryType": {"esriGeometryEnvelope"},
		"inSR": {"4326"}, "orderByFields": {"OBJECTID_1"},
	}
	type via struct {
		name  string
		lines [][][2]float64
	}
	byName := map[string]*via{}
	var order []string
	st := map[string]int{}
	for offset := 0; ; {
		p, err := fetch(client, source{layer: rangesLayer}, offset, size, q)
		if err != nil {
			return err
		}
		for _, f := range p.Features {
			st["tramos"]++
			name := viaName(f.Properties)
			var g struct {
				Type        string          `json:"type"`
				Coordinates json.RawMessage `json:"coordinates"`
			}
			var lines [][][2]float64
			if json.Unmarshal(f.Geometry, &g) == nil {
				switch g.Type {
				case "LineString":
					var l [][2]float64
					if json.Unmarshal(g.Coordinates, &l) == nil {
						lines = [][][2]float64{l}
					}
				case "MultiLineString":
					json.Unmarshal(g.Coordinates, &lines)
				}
			}
			if name == "" || len(lines) == 0 || len(lines[0]) < 2 {
				st["sin_nombre_o_trazo"]++
				continue
			}
			mid := lines[0][len(lines[0])/2]
			if codes := districts.Locate(geo.Point{mid[0], mid[1]}); len(codes) != 1 || codes[0] != ubigeo {
				st["fuera_del_distrito"]++
				continue
			}
			v := byName[name]
			if v == nil {
				v = &via{name: name}
				byName[name] = v
				order = append(order, name)
			}
			v.lines = append(v.lines, lines...)
		}
		offset += len(p.Features)
		log.Printf("%s: %d tramos, %d vías", ubigeo, st["tramos"], len(order))
		if len(p.Features) == 0 || !(p.Exceeded || p.Properties.Exceeded) && len(p.Features) < size {
			break
		}
		time.Sleep(pause)
	}
	features := make([]map[string]any, 0, len(order))
	for i, name := range order {
		features = append(features, map[string]any{"type": "Feature",
			"geometry":   map[string]any{"type": "MultiLineString", "coordinates": byName[name].lines},
			"properties": map[string]any{"nomenclatura": name, "cod_via": "icl" + ubigeo + "-" + strconv.Itoa(i)}})
	}
	meta := map[string]string{
		"source":     rangesLayer,
		"provider":   "Instituto Catastral de Lima, vías (sin términos de uso publicados)",
		"ubigeo":     ubigeo,
		"downloaded": time.Now().UTC().Format(time.RFC3339),
	}
	data, err := json.Marshal(map[string]any{"type": "FeatureCollection", "features": features, "_meta": meta})
	if err != nil {
		return err
	}
	dir := filepath.Join(out, ubigeo)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "vias.geojson"), data, 0o644); err != nil {
		return err
	}
	log.Printf("%s: %d vías (%v)", dir, len(features), st)
	return nil
}

// viaName arma el nombre de una vía con su tipo abreviado: "CA. LOS OLMOS".
func viaName(p map[string]any) string {
	name, _ := p["nom_calle"].(string)
	typ, _ := p["tipo_via"].(string)
	name, typ = strings.TrimSpace(name), strings.TrimSpace(typ)
	if name == "" || typ == "" {
		return name
	}
	return typ + ". " + name
}
