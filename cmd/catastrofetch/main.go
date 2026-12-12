// Comando catastrofetch: descarga del GeoServer de la Municipalidad de Miraflores
// (publicado en GEOIDEP) la numeración municipal y las vías del catastro, para usar
// los números de puerta como anclas (internal/snapbuild).
//
// Los datos son de la Municipalidad de Miraflores. Los términos de GEOIDEP -
// GEOPERÚ permiten reutilizarlos para servicios de valor añadido, citando al
// proveedor y a GEOPERÚ, y prohíben afectar la disponibilidad del servicio: la
// descarga va en páginas, con pausa entre una y otra.
//
//	go run ./cmd/catastrofetch -out data/catastro/150122
package main

import (
	"crypto/tls"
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
	"time"
)

const source = "https://geoserver.miraflores.gob.pe:8443/geoserver/wfs"

// layers son las capas que se descargan, con el nombre del archivo de salida.
var layers = []struct{ typeName, file string }{
	{"geocatastro:tg_numeracion", "numeracion.geojson"},
	{"geocatastro:tg_vias_principales", "vias.geojson"},
}

type featureCollection struct {
	Type          string            `json:"type"`
	Features      []json.RawMessage `json:"features"`
	NumberMatched int               `json:"numberMatched"`
}

func main() {
	out := flag.String("out", "data/catastro/150122", "directorio de salida")
	page := flag.Int("page", 1000, "registros por página")
	pause := flag.Duration("pause", 2*time.Second, "pausa entre páginas")
	insecure := flag.Bool("insecure", true, "no verificar el certificado TLS (el del servidor municipal no valida con la cadena de Windows)")
	flag.Parse()

	client := &http.Client{Timeout: 3 * time.Minute}
	if *insecure {
		client.Transport = &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		log.Fatal(err)
	}
	for _, l := range layers {
		var all []json.RawMessage
		seen := map[string]bool{}
		for start := 0; ; start += *page {
			fc, err := fetch(client, l.typeName, start, *page)
			if err != nil {
				log.Fatalf("%s desde %d: %v", l.typeName, start, err)
			}
			for _, f := range fc.Features {
				var id struct {
					ID string `json:"id"`
				}
				_ = json.Unmarshal(f, &id)
				if id.ID != "" && seen[id.ID] {
					continue
				}
				seen[id.ID] = true
				all = append(all, f)
			}
			log.Printf("%s: %d de %d", l.typeName, len(all), fc.NumberMatched)
			if len(fc.Features) < *page || len(all) >= fc.NumberMatched {
				break
			}
			time.Sleep(*pause)
		}
		data, err := json.Marshal(map[string]any{"type": "FeatureCollection", "features": all, "_meta": map[string]string{
			"source":     source + " (" + l.typeName + ")",
			"provider":   "Municipalidad de Miraflores",
			"platform":   "GEOIDEP - GEOPERÚ",
			"terms":      "https://www.geoidep.gob.pe/static/docs/terminos_condiciones.pdf",
			"downloaded": time.Now().UTC().Format(time.RFC3339),
		}})
		if err != nil {
			log.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(*out, l.file), data, 0o644); err != nil {
			log.Fatal(err)
		}
		time.Sleep(*pause)
	}
}

// fetch pide una página en WGS84. GeoServer pagina por la clave primaria.
func fetch(client *http.Client, typeName string, start, count int) (*featureCollection, error) {
	q := url.Values{
		"service": {"WFS"}, "version": {"2.0.0"}, "request": {"GetFeature"},
		"typeNames": {typeName}, "outputFormat": {"application/json"}, "srsName": {"EPSG:4326"},
		"count": {strconv.Itoa(count)}, "startIndex": {strconv.Itoa(start)},
	}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt*15) * time.Second)
		}
		req, _ := http.NewRequest(http.MethodGet, source+"?"+q.Encode(), nil)
		req.Header.Set("User-Agent", "addrsvc-catastrofetch")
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
		if err := json.Unmarshal(body, &fc); err != nil {
			lastErr = fmt.Errorf("respuesta no es GeoJSON: %.200s", body)
			continue
		}
		return &fc, nil
	}
	return nil, lastErr
}
