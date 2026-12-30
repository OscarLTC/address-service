package resolver_test

import (
	"path/filepath"
	"testing"

	"addrsvc/internal/catalog"
	"addrsvc/internal/geo"
	"addrsvc/internal/lots"
	"addrsvc/internal/normalizer"
	"addrsvc/internal/resolver"
	"addrsvc/internal/snapshot"
)

// Pueblos inventados en Villa El Salvador (150142): el que lleva el nombre del
// distrito, con dos sectores, y dos pueblos con nombre propio, uno en dos etapas.
func TestLotMatch(t *testing.T) {
	root := filepath.Join("..", "..", "data")
	cat, err := catalog.Load(filepath.Join(root, "catalog", "ubigeos.json"))
	if err != nil {
		t.Fatal(err)
	}
	lex, err := normalizer.LoadLexicon(filepath.Join(root, "rules", "lexicon.json"))
	if err != nil {
		t.Fatal(err)
	}
	norm := normalizer.New(cat, lex, normalizer.Options{ActiveZones: map[string]bool{"LIMA_METRO": true}})
	settlement := func(name string, implicit bool) snapshot.Settlement {
		return snapshot.Settlement{Ubigeo: "150142", Name: name, Main: lots.Main(name), Quals: lots.Quals(lots.Words(name)), Implicit: implicit}
	}
	lot := func(s int, block, number string, lng float64) snapshot.Lot {
		return snapshot.Lot{Settlement: s, Block: block, Lot: number, Point: geo.Point{lng, -12.21}}
	}
	snap := &snapshot.Snapshot{Format: snapshot.FormatVersion, Version: "test",
		Settlements: []snapshot.Settlement{
			settlement("PJV VILLA EL SALVADOR\nSECT SEGUNDO GRUPO RESIDENCIAL 9", true),
			settlement("PJV VILLA EL SALVADOR\nSECT TERCERO GRUPO RESIDENCIAL 9", true),
			settlement("AH LOS GIRASOLES INVENTADOS\nETAPA PRIMERA", false),
			settlement("AH LOS GIRASOLES INVENTADOS\nETAPA SEGUNDA", false),
			settlement("AH MIRADOR FICTICIO", false),
			// Relleno: con pocos nombres en el distrito, ninguna palabra pesa.
			settlement("AH UNO DE PRUEBA", false), settlement("AH DOS DE ENSAYO", false), settlement("AH TRES DE MUESTRA", false),
			settlement("AH CUATRO DE EJEMPLO", false), settlement("AH CINCO DE MODELO", false),
		},
		Lots: []snapshot.Lot{
			lot(0, "A", "5", -76.9400), lot(1, "A", "5", -76.9300),
			lot(2, "A", "5", -76.9200), lot(3, "A", "5", -76.9100),
			lot(4, "A", "5", -76.9000), lot(4, "B", "7", -76.9001),
		}}
	r := resolver.New(norm, snap, map[string]geo.Point{"150142": {-76.93, -12.21}})

	cases := []struct {
		name, address string
		flag          string
		lng           float64 // 0: no se ubica por lote
	}{
		{"sector_y_grupo", "Sector 2 Grupo 9 Mz A Lt 5", "LOT_BY_SECTOR_GROUP", -76.9400},
		{"otro_sector", "Sector 3 Grupo 9 Mz A Lote 5", "LOT_BY_SECTOR_GROUP", -76.9300},
		{"solo_grupo_no_basta", "Grupo 9 Mz A Lt 5", "", 0},
		{"nombre_del_pueblo", "AA.HH. Mirador Ficticio Mz A Lt 5", "LOT_BY_SETTLEMENT", -76.9000},
		{"nombre_con_una_letra_mal", "AA.HH. Miradoor Ficticio Mz B Lt 7", "LOT_BY_SETTLEMENT", -76.9001},
		{"nombre_en_dos_etapas_sin_etapa", "AA.HH. Los Girasoles Inventados Mz A Lt 5", "", 0},
		{"nombre_y_etapa", "AA.HH. Los Girasoles Inventados 2da etapa Mz A Lt 5", "LOT_BY_SETTLEMENT", -76.9100},
		{"sin_pueblo", "Mz A Lt 5", "", 0},
		{"lote_que_no_existe", "AA.HH. Mirador Ficticio Mz Z Lt 99", "", 0},
	}
	for _, c := range cases {
		res := r.Geocode(normalizer.Request{Address: c.address, District: "Villa El Salvador"})
		if c.lng == 0 {
			if res.Source == "LOTE_COFOPRI" {
				t.Errorf("%s: no debía ubicarse por lote: %+v %v", c.name, res.Location, res.Flags)
			}
			continue
		}
		if res.Source != "LOTE_COFOPRI" || res.Location == nil || res.PrecisionLevel != resolver.AddressPoint || res.Decision != resolver.AcceptFlagged {
			t.Errorf("%s: %s %s %s %v (parseo: %+v)", c.name, res.Source, res.PrecisionLevel, res.Decision, res.Flags, res.Normalized.Components)
			continue
		}
		if d := res.Location.Lng - c.lng; d > 1e-6 || d < -1e-6 {
			t.Errorf("%s: lng %f, se esperaba %f", c.name, res.Location.Lng, c.lng)
		}
		found := false
		for _, f := range res.Flags {
			found = found || f == c.flag
		}
		if !found {
			t.Errorf("%s: flags %v, se esperaba %s", c.name, res.Flags, c.flag)
		}
	}
}
