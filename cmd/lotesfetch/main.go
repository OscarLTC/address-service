// Comando lotesfetch: descarga una capa de lotes de un FeatureServer de ArcGIS
// (polígonos con vía y número de puerta) para usar los números como anclas en
// modo medición (snapshotbuild -lotes, internal/snapbuild).
//
// Solo se guardan la vía, el número, la urbanización, la manzana-lote y la
// geometría: estas capas suelen traer además datos tributarios del predio, que no
// se descargan. La copia queda con fecha y no se vuelve a consultar en vivo: una
// capa abierta a edición puede cambiar en cualquier momento.
//
// La capa de Santiago de Surco no es oficial (es de una cuenta personal de ArcGIS
// Online y no declara fuente ni licencia): sus anclas sirven para medir, y usarlas
// con clientes es una decisión aparte.
//
//	go run ./cmd/lotesfetch -out data/lotes/150140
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
	"strconv"
	"strings"
	"time"
)

const surco = "https://services8.arcgis.com/2qDHoDLqu6VOlf1y/ArcGIS/rest/services/LotesSantiagoSurco/FeatureServer/0"

type featureCollection struct {
	Type     string            `json:"type"`
	Features []json.RawMessage `json:"features"`
	// ArcGIS avisa que quedan registros con exceededTransferLimit.
	Exceeded   bool `json:"exceededTransferLimit"`
	Properties struct {
		Exceeded bool `json:"exceededTransferLimit"`
	} `json:"properties"`
}

func main() {
	layer := flag.String("url", surco, "capa del FeatureServer (termina en /<número de capa>)")
	out := flag.String("out", "data/lotes/150140", "directorio de salida (data/lotes/<ubigeo>)")
	ubigeo := flag.String("ubigeo", "150140", "distrito de la capa: el snapshot usa solo los lotes que caen en él")
	provider := flag.String("provider", "Cuenta de ArcGIS Online TM_Jesus (no oficial; sin fuente ni licencia declaradas)", "quién publica la capa")
	fields := flag.String("fields", "VIA,NUMERO,AGRUPACION,MZ_LOT_URB", "campos que se guardan (vía y número primero)")
	order := flag.String("order", "OBJECTID_1", "campo único para paginar")
	page := flag.Int("page", 1000, "registros por página")
	pause := flag.Duration("pause", 2*time.Second, "pausa entre páginas")
	flag.Parse()

	client := &http.Client{Timeout: 3 * time.Minute}
	var all []json.RawMessage
	for offset := 0; ; offset += *page {
		fc, err := fetch(client, *layer, *fields, *order, offset, *page)
		if err != nil {
			log.Fatalf("desde %d: %v", offset, err)
		}
		all = append(all, fc.Features...)
		log.Printf("%d lotes", len(all))
		if len(fc.Features) == 0 || !(fc.Exceeded || fc.Properties.Exceeded) && len(fc.Features) < *page {
			break
		}
		time.Sleep(*pause)
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		log.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{"type": "FeatureCollection", "features": all, "_meta": map[string]string{
		"source":     *layer,
		"provider":   *provider,
		"ubigeo":     *ubigeo,
		"via":        strings.Split(*fields, ",")[0],
		"numero":     strings.Split(*fields, ",")[1],
		"downloaded": time.Now().UTC().Format(time.RFC3339),
	}})
	if err != nil {
		log.Fatal(err)
	}
	path := filepath.Join(*out, "lotes.geojson")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		log.Fatal(err)
	}
	log.Printf("%s: %d lotes", path, len(all))
}

// fetch pide una página en WGS84 y GeoJSON, ordenada por un campo único para que
// las páginas no se pisen.
func fetch(client *http.Client, layer, fields, order string, offset, count int) (*featureCollection, error) {
	q := url.Values{
		"where": {"1=1"}, "outFields": {fields}, "outSR": {"4326"}, "f": {"geojson"},
		"orderByFields": {order}, "resultOffset": {strconv.Itoa(offset)}, "resultRecordCount": {strconv.Itoa(count)},
	}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt*15) * time.Second)
		}
		req, _ := http.NewRequest(http.MethodGet, layer+"/query?"+q.Encode(), nil)
		req.Header.Set("User-Agent", "addrsvc-lotesfetch")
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
		var fc featureCollection
		if err := json.Unmarshal(body, &fc); err != nil || fc.Type != "FeatureCollection" {
			lastErr = fmt.Errorf("respuesta no es GeoJSON: %.200s", body)
			continue
		}
		return &fc, nil
	}
	return nil, lastErr
}
