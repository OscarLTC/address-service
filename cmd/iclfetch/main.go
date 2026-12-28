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
//	go run ./cmd/iclfetch -out data/lotes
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
	flag.Parse()

	client := &http.Client{Timeout: 3 * time.Minute}
	for _, s := range sources {
		var all []feature
		records := 0
		for offset := 0; ; {
			p, err := fetch(client, s, offset, *size)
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
func fetch(client *http.Client, s source, offset, count int) (*page, error) {
	q := url.Values{
		"where": {"1=1"}, "outFields": {s.fields}, "outSR": {"4326"}, "f": {"geojson"},
		"orderByFields": {"OBJECTID"}, "resultOffset": {strconv.Itoa(offset)}, "resultRecordCount": {strconv.Itoa(count)},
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
