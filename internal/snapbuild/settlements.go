package snapbuild

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"addrsvc/internal/catalog"
	"addrsvc/internal/geo"
	"addrsvc/internal/lots"
	"addrsvc/internal/snapshot"
)

// loadSettlements lee una capa de lotes con manzana y lote descargada con
// cmd/cofoprifetch (data/cofopri/<ubigeo>/lotes.json) y la suma al snapshot: cada
// pueblo con las palabras de su nombre y sus subdivisiones, y cada lote con su
// manzana, su número y su centro. No toca las calles ni sus anclas.
func loadSettlements(dir string, cat *catalog.Catalog, s *snapshot.Snapshot) (map[string]int, string, error) {
	data, err := os.ReadFile(filepath.Join(dir, "lotes.json"))
	if err != nil {
		return nil, "", err
	}
	var f struct {
		Meta        map[string]string `json:"_meta"`
		Settlements []struct {
			ID   string `json:"id"`
			Name string `json:"nombre"`
		} `json:"pueblos"`
		Lots []struct {
			Settlement string  `json:"pueblo"`
			Block      string  `json:"mz"`
			Lot        string  `json:"lt"`
			Lng        float64 `json:"lng"`
			Lat        float64 `json:"lat"`
		} `json:"lotes"`
	}
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, "", err
	}
	ubigeo := f.Meta["ubigeo"]
	if len(ubigeo) != 6 {
		return nil, "", fmt.Errorf("lotes.json sin _meta.ubigeo")
	}
	// Las palabras del nombre del distrito: el pueblo que se llama como él no se
	// escribe en las direcciones.
	district := map[string]bool{}
	if e := cat.ByCode(ubigeo); e != nil {
		for _, w := range lots.Main(e.District) {
			district[w] = true
		}
	}
	st := map[string]int{}
	index := map[string]int{}
	for _, p := range f.Settlements {
		main := lots.Main(p.Name)
		if len(main) == 0 {
			st["pueblo_sin_nombre_util"]++
			continue
		}
		implicit := len(district) > 0
		for _, w := range main {
			implicit = implicit && district[w]
		}
		index[p.ID] = len(s.Settlements)
		s.Settlements = append(s.Settlements, snapshot.Settlement{Ubigeo: ubigeo, Name: strings.Join(strings.Fields(p.Name), " "),
			Main: main, Alt: lots.Alt(p.Name), Quals: lots.Quals(lots.Words(p.Name)), Implicit: implicit})
		st["pueblos"]++
		if implicit {
			st["pueblos_con_el_nombre_del_distrito"]++
		}
	}
	for _, l := range f.Lots {
		i, ok := index[l.Settlement]
		block, lot := lots.Code(l.Block), lots.Code(l.Lot)
		if !ok || block == "" || lot == "" {
			st["lote_sin_pueblo_manzana_o_lote"]++
			continue
		}
		s.Lots = append(s.Lots, snapshot.Lot{Settlement: i, Block: block, Lot: lot, Point: geo.Point{l.Lng, l.Lat}})
		st["lotes"]++
	}
	return st, fmt.Sprintf("%s (%s, %s)", f.Meta["fuente"], ubigeo, f.Meta["fecha"]), nil
}
