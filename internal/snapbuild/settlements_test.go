package snapbuild

import (
	"os"
	"path/filepath"
	"testing"

	"addrsvc/internal/catalog"
	"addrsvc/internal/snapshot"
)

// Capa inventada en Villa El Salvador: el pueblo que lleva el nombre del distrito,
// uno con nombre propio, uno sin nombre útil y un lote sin manzana.
func TestLoadSettlements(t *testing.T) {
	cat, err := catalog.Load(filepath.Join("..", "..", "data", "catalog", "ubigeos.json"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	data := `{"_meta":{"ubigeo":"150142","fuente":"prueba","fecha":"2026-12-30"},
"pueblos":[{"id":"P1","nombre":"PJV  VILLA EL SALVADOR\nSECT  SEGUNDO GRUPO  RESIDENCIAL 9"},
{"id":"P2","nombre":"AH  MIRADOR FICTICIO"},{"id":"P3","nombre":"AH"}],
"lotes":[{"pueblo":"P1","mz":"A","lt":"05","lng":-76.94,"lat":-12.21},
{"pueblo":"P2","mz":"B-1","lt":"7","lng":-76.90,"lat":-12.20},
{"pueblo":"P2","mz":"","lt":"8","lng":-76.90,"lat":-12.20},
{"pueblo":"P3","mz":"C","lt":"1","lng":-76.90,"lat":-12.20},
{"pueblo":"P9","mz":"C","lt":"1","lng":-76.90,"lat":-12.20}]}`
	if err := os.WriteFile(filepath.Join(dir, "lotes.json"), []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	s := &snapshot.Snapshot{}
	st, source, err := loadSettlements(dir, cat, s)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Settlements) != 2 || len(s.Lots) != 2 || st["lote_sin_pueblo_manzana_o_lote"] != 3 || st["pueblo_sin_nombre_util"] != 1 {
		t.Fatalf("pueblos %d, lotes %d, %v", len(s.Settlements), len(s.Lots), st)
	}
	p := s.Settlements[0]
	if !p.Implicit || p.Ubigeo != "150142" || len(p.Quals["S"]) != 1 || p.Quals["S"][0] != "2" || p.Quals["G"][0] != "9" {
		t.Errorf("pueblo con el nombre del distrito: %+v", p)
	}
	if s.Settlements[1].Implicit {
		t.Errorf("un pueblo con nombre propio no es implícito: %+v", s.Settlements[1])
	}
	if l := s.Lots[0]; l.Settlement != 0 || l.Block != "A" || l.Lot != "5" || l.Point[0] != -76.94 {
		t.Errorf("lote: %+v", l)
	}
	if s.Lots[1].Block != "B1" {
		t.Errorf("manzana sin separadores: %+v", s.Lots[1])
	}
	if source == "" {
		t.Error("falta la fuente")
	}
	if _, _, err := loadSettlements(t.TempDir(), cat, s); err == nil {
		t.Error("un directorio sin lotes.json debe fallar")
	}
}
