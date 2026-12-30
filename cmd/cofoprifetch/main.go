// Comando cofoprifetch: descarga de COFOPRI los pueblos y los lotes de un distrito,
// con su manzana y su número de lote, para ubicar direcciones de manzana y lote en
// modo medición (snapshotbuild -pueblos, internal/snapbuild).
//
// La capa es pública (geoportal de COFOPRI, formalización) y no declara licencia:
// usarla con clientes es una decisión aparte. Solo se guardan el nombre del pueblo,
// la manzana, el lote y el centro de cada lote: nada del predio ni de sus titulares.
// La copia queda con fecha y no se vuelve a consultar en vivo.
//
//	go run ./cmd/cofoprifetch -ubigeo 150142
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
	"sort"
	"strconv"
	"strings"
	"time"
)

const service = "https://geoportal.cofopri.gob.pe/giscofopri/rest/services/Cofopri/FORMALIZACION_PSAD56/MapServer"

// Capas del servicio.
const (
	layerLots        = 1
	layerSettlements = 3
)

// batch es cuántos objetos se piden por consulta: la capa no pagina, así que se
// piden por id, y el servicio devuelve hasta 1000.
const batch = 400

// File es el archivo que lee internal/snapbuild.
type File struct {
	Meta        map[string]string `json:"_meta"`
	Settlements []Settlement      `json:"pueblos"`
	Lots        []Lot             `json:"lotes"`
}

type Settlement struct {
	ID   string `json:"id"`
	Name string `json:"nombre"`
}

type Lot struct {
	Settlement string  `json:"pueblo"`
	Block      string  `json:"mz"`
	Lot        string  `json:"lt"`
	Lng        float64 `json:"lng"`
	Lat        float64 `json:"lat"`
}

type feature struct {
	Attributes map[string]any `json:"attributes"`
	Geometry   struct {
		Rings [][][2]float64 `json:"rings"`
	} `json:"geometry"`
}

var client = &http.Client{Timeout: 3 * time.Minute}

func main() {
	ubigeo := flag.String("ubigeo", "", "distrito a descargar (6 dígitos)")
	out := flag.String("out", "", "directorio de salida (por defecto data/cofopri/<ubigeo>)")
	flag.Parse()
	if len(*ubigeo) != 6 {
		log.Fatal("falta -ubigeo (6 dígitos)")
	}
	if *out == "" {
		*out = filepath.Join("data", "cofopri", *ubigeo)
	}

	f := File{Meta: map[string]string{
		"ubigeo":  *ubigeo,
		"fuente":  "COFOPRI, geoportal, formalización (capas Pueblos y Lotes)",
		"url":     service,
		"fecha":   time.Now().UTC().Format("2006-01-02"),
		"oficial": "true",
		"nota":    "sin licencia declarada; coordenadas convertidas de PSAD56 a WGS84 por el servicio",
	}}
	settlements, err := fetch(layerSettlements, *ubigeo, "ID_PUEBLO,NOM_PUEBLO")
	if err != nil {
		log.Fatal(err)
	}
	for _, s := range settlements {
		if id := str(s.Attributes["ID_PUEBLO"]); id != "" {
			f.Settlements = append(f.Settlements, Settlement{ID: id, Name: str(s.Attributes["NOM_PUEBLO"])})
		}
	}
	lots, err := fetch(layerLots, *ubigeo, "ID_PUEBLO,NRO_MZNA,NRO_LOTE")
	if err != nil {
		log.Fatal(err)
	}
	skipped, missing := 0, map[string]int{}
	for _, l := range lots {
		lot := Lot{Settlement: str(l.Attributes["ID_PUEBLO"]), Block: str(l.Attributes["NRO_MZNA"]), Lot: str(l.Attributes["NRO_LOTE"])}
		// Sin pueblo, manzana o lote no sirve para ubicar una dirección.
		if lot.Settlement == "" || lot.Block == "" || lot.Lot == "" || len(l.Geometry.Rings) == 0 || len(l.Geometry.Rings[0]) == 0 {
			skipped++
			for field, v := range map[string]string{"pueblo": lot.Settlement, "manzana": lot.Block, "lote": lot.Lot} {
				if v == "" {
					missing["sin_"+field]++
				}
			}
			continue
		}
		for _, p := range l.Geometry.Rings[0] {
			lot.Lng += p[0]
			lot.Lat += p[1]
		}
		n := float64(len(l.Geometry.Rings[0]))
		lot.Lng, lot.Lat = round6(lot.Lng/n), round6(lot.Lat/n)
		f.Lots = append(f.Lots, lot)
	}
	sort.SliceStable(f.Settlements, func(i, j int) bool { return f.Settlements[i].ID < f.Settlements[j].ID })

	if err := os.MkdirAll(*out, 0o755); err != nil {
		log.Fatal(err)
	}
	data, err := json.Marshal(f)
	if err != nil {
		log.Fatal(err)
	}
	path := filepath.Join(*out, "lotes.json")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		log.Fatal(err)
	}
	log.Printf("%s: %d pueblos, %d lotes con pueblo, manzana y lote (%d sin alguno de los tres: %v), %d KB",
		path, len(f.Settlements), len(f.Lots), skipped, missing, len(data)/1024)
}

// fetch baja todos los objetos de una capa en un distrito, en lotes por id.
func fetch(layer int, ubigeo, fields string) ([]feature, error) {
	var ids struct {
		ObjectIDs []int64 `json:"objectIds"`
	}
	if err := query(layer, url.Values{"where": {"ID_DIST='" + ubigeo + "'"}, "returnIdsOnly": {"true"}}, &ids); err != nil {
		return nil, err
	}
	sort.Slice(ids.ObjectIDs, func(i, j int) bool { return ids.ObjectIDs[i] < ids.ObjectIDs[j] })
	var out []feature
	for i := 0; i < len(ids.ObjectIDs); i += batch {
		part := ids.ObjectIDs[i:min(i+batch, len(ids.ObjectIDs))]
		list := make([]string, len(part))
		for j, id := range part {
			list[j] = strconv.FormatInt(id, 10)
		}
		var page struct {
			Features []feature `json:"features"`
		}
		// maxAllowableOffset simplifica el polígono: solo se usa su centro.
		if err := query(layer, url.Values{"objectIds": {strings.Join(list, ",")}, "outFields": {fields}, "outSR": {"4326"},
			"returnGeometry": {"true"}, "maxAllowableOffset": {"0.00002"}}, &page); err != nil {
			return nil, err
		}
		out = append(out, page.Features...)
		log.Printf("capa %d: %d de %d", layer, len(out), len(ids.ObjectIDs))
	}
	return out, nil
}

func query(layer int, params url.Values, v any) error {
	params.Set("f", "json")
	var last error
	for attempt := 0; attempt < 5; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt) * 3 * time.Second)
		}
		req, _ := http.NewRequest(http.MethodPost, fmt.Sprintf("%s/%d/query", service, layer), strings.NewReader(params.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("User-Agent", "addrsvc-cofoprifetch")
		resp, err := client.Do(req)
		if err != nil {
			last = err
			continue
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			last = err
			continue
		}
		var e struct {
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(body, &e) == nil && e.Error != nil {
			last = fmt.Errorf("el servicio respondió: %s", e.Error.Message)
			continue
		}
		if resp.StatusCode != http.StatusOK {
			last = fmt.Errorf("el servicio respondió %s", resp.Status)
			continue
		}
		return json.Unmarshal(body, v)
	}
	return last
}

func str(v any) string {
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

func round6(v float64) float64 {
	return float64(int64(v*1e6+copysign(0.5, v))) / 1e6
}

func copysign(x, sign float64) float64 {
	if sign < 0 {
		return -x
	}
	return x
}
