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

// cadastre es el catastro urbano de COFOPRI: lotes con la manzana y el lote que
// les da la municipalidad y su habilitación urbana. Cubre pocos distritos de Lima
// (Lurigancho, San Martín de Porres en parte), pero llega a urbanizaciones que la
// formalización no tiene.
const cadastre = "https://geoportal.cofopri.gob.pe/giscofopri/rest/services/Cofopri/Catastro_PCDPI/MapServer"

// Capas del catastro urbano.
const (
	layerCadastreLots = 10
	layerCadastreHabs = 12
)

// Capas del servicio.
const (
	layerLots        = 1
	layerBlocks      = 2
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
	fromCadastre := flag.Bool("catastro", false, "bajar el catastro urbano (habilitaciones y lotes con manzana y lote municipal) en vez de la formalización")
	flag.Parse()
	if len(*ubigeo) != 6 {
		log.Fatal("falta -ubigeo (6 dígitos)")
	}
	if *fromCadastre {
		if *out == "" {
			*out = filepath.Join("data", "cofopri", *ubigeo+"-catastro")
		}
		fetchCadastre(*ubigeo, *out)
		return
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
	settlements, err := fetch(service, layerSettlements, *ubigeo, "ID_PUEBLO,NOM_PUEBLO", false)
	if err != nil {
		log.Fatal(err)
	}
	for _, s := range settlements {
		if id := str(s.Attributes["ID_PUEBLO"]); id != "" {
			f.Settlements = append(f.Settlements, Settlement{ID: id, Name: str(s.Attributes["NOM_PUEBLO"])})
		}
	}
	// Muchos lotes traen el id de su manzana pero no su letra: la letra está en la
	// capa de manzanas (en Ate, 16 mil de 70 mil lotes).
	blocks, err := fetch(service, layerBlocks, *ubigeo, "ID_MZNA,NRO_MZNA,ID_PUEBLO", false)
	if err != nil {
		log.Fatal(err)
	}
	type block struct{ number, settlement string }
	blockOf := map[string]block{}
	for _, b := range blocks {
		if id := str(b.Attributes["ID_MZNA"]); id != "" {
			blockOf[id] = block{str(b.Attributes["NRO_MZNA"]), str(b.Attributes["ID_PUEBLO"])}
		}
	}
	lots, err := fetch(service, layerLots, *ubigeo, "ID_PUEBLO,ID_MZNA,NRO_MZNA,NRO_LOTE", true)
	if err != nil {
		log.Fatal(err)
	}
	skipped, missing, filled := 0, map[string]int{}, 0
	for _, l := range lots {
		lot := Lot{Settlement: str(l.Attributes["ID_PUEBLO"]), Block: str(l.Attributes["NRO_MZNA"]), Lot: str(l.Attributes["NRO_LOTE"])}
		if b, ok := blockOf[str(l.Attributes["ID_MZNA"])]; ok && lot.Lot != "" && (lot.Block == "" || lot.Settlement == "") {
			if lot.Block == "" {
				lot.Block = b.number
			}
			if lot.Settlement == "" {
				lot.Settlement = b.settlement
			}
			if lot.Block != "" && lot.Settlement != "" {
				filled++
			}
		}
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
	path, size := write(f, *out)
	log.Printf("%s: %d pueblos, %d lotes con pueblo, manzana y lote (%d completados con la capa de manzanas; %d sin alguno de los tres: %v), %d KB",
		path, len(f.Settlements), len(f.Lots), filled, skipped, missing, size)
}

// write guarda el archivo y devuelve su ruta y su tamaño en KB.
func write(f File, dir string) (string, int) {
	sort.SliceStable(f.Settlements, func(i, j int) bool { return f.Settlements[i].ID < f.Settlements[j].ID })
	if err := os.MkdirAll(dir, 0o755); err != nil {
		log.Fatal(err)
	}
	data, err := json.Marshal(f)
	if err != nil {
		log.Fatal(err)
	}
	path := filepath.Join(dir, "lotes.json")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		log.Fatal(err)
	}
	return path, len(data) / 1024
}

// fetchCadastre baja el catastro urbano de un distrito con el mismo formato: la
// habilitación urbana hace de pueblo. Solo se guardan su nombre, la manzana y el
// lote municipales y el centro de cada lote.
func fetchCadastre(ubigeo, out string) {
	f := File{Meta: map[string]string{
		"ubigeo":  ubigeo,
		"fuente":  "COFOPRI, geoportal, catastro urbano (capas Habilitaciones y Lotes)",
		"url":     cadastre,
		"fecha":   time.Now().UTC().Format("2006-01-02"),
		"oficial": "true",
		"nota":    "sin licencia declarada; manzana y lote según la municipalidad",
	}}
	habs, err := fetch(cadastre, layerCadastreHabs, ubigeo, "COD_HABILITACION,NOM_HAB_UR", false)
	if err != nil {
		log.Fatal(err)
	}
	seen := map[string]bool{}
	for _, h := range habs {
		id, name := str(h.Attributes["COD_HABILITACION"]), str(h.Attributes["NOM_HAB_UR"])
		if id != "" && name != "" && !seen[id] {
			seen[id] = true
			f.Settlements = append(f.Settlements, Settlement{ID: id, Name: name})
		}
	}
	lots, err := fetch(cadastre, layerCadastreLots, ubigeo, "HAB_URBANA,MZNA_MUNI,LOTE_MUNI", true)
	if err != nil {
		log.Fatal(err)
	}
	skipped := 0
	for _, l := range lots {
		// El lote trae el código de su habilitación, a veces con el ubigeo delante.
		hab := str(l.Attributes["HAB_URBANA"])
		if len(hab) > 4 {
			hab = hab[len(hab)-4:]
		}
		lot := Lot{Settlement: hab, Block: str(l.Attributes["MZNA_MUNI"]), Lot: str(l.Attributes["LOTE_MUNI"])}
		if !seen[hab] || lot.Block == "" || lot.Lot == "" || len(l.Geometry.Rings) == 0 || len(l.Geometry.Rings[0]) == 0 {
			skipped++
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
	path, size := write(f, out)
	log.Printf("%s: %d habilitaciones, %d lotes con habilitación, manzana y lote (%d sin alguno de los tres), %d KB",
		path, len(f.Settlements), len(f.Lots), skipped, size)
}

// fetch baja todos los objetos de una capa en un distrito, en lotes por id.
func fetch(service string, layer int, ubigeo, fields string, geometry bool) ([]feature, error) {
	var ids struct {
		ObjectIDs []int64 `json:"objectIds"`
	}
	if err := query(service, layer, url.Values{"where": {"ID_DIST='" + ubigeo + "'"}, "returnIdsOnly": {"true"}}, &ids); err != nil {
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
		if err := query(service, layer, url.Values{"objectIds": {strings.Join(list, ",")}, "outFields": {fields}, "outSR": {"4326"},
			"returnGeometry": {strconv.FormatBool(geometry)}, "maxAllowableOffset": {"0.00002"}}, &page); err != nil {
			return nil, err
		}
		out = append(out, page.Features...)
		log.Printf("capa %d: %d de %d", layer, len(out), len(ids.ObjectIDs))
	}
	return out, nil
}

func query(service string, layer int, params url.Values, v any) error {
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
