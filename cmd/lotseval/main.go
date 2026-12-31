// Comando lotseval: mide la ruta de lotes del resolver (direcciones de manzana y
// lote ubicadas con una capa de lotes, internal/resolver) contra el GPS de entrega.
//
// Usa las filas oro y plata de la verdad que traen manzana y lote: el GPS plata tiene
// ruido propio, así que la cifra es un piso. La capa de lotes no sale del GPS, de modo
// que no hace falta apartar filas. Solo imprime cifras por distrito; con -lejos lista
// en un archivo privado las direcciones que quedaron lejos, para revisar las reglas.
//
//	go run ./cmd/snapshotbuild -out data/snapshot/diag_pueblos.snap -pueblos data/cofopri/150142,data/cofopri/150132
//	go run ./cmd/lotseval -snapshot data/snapshot/diag_pueblos.snap
package main

import (
	"encoding/csv"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"addrsvc/internal/catalog"
	"addrsvc/internal/geo"
	"addrsvc/internal/golden"
	"addrsvc/internal/lots"
	"addrsvc/internal/normalizer"
	"addrsvc/internal/resolver"
	"addrsvc/internal/snapshot"
)

type count struct{ rows, located, in50, in100, gold, goldIn50 int }

// missed cuenta las direcciones sin ubicar según lo que la capa tiene junto a su GPS.
type missed struct{ sameLot, otherLots, none int }

// nearRadius es la distancia al GPS dentro de la que un lote cuenta como "ahí".
const nearRadius = 60.0

func main() {
	truth := flag.String("truth", "data/private/golden_gps_v4.csv", "verdad de GPS de entrega (cmd/gpsimport)")
	snapPath := flag.String("snapshot", "data/snapshot/diag_pueblos.snap", "snapshot construido con -pueblos")
	dataDir := flag.String("data", "data", "directorio de datos")
	callao := flag.Bool("callao", false, "medir también el Callao, que el servicio tiene apagado")
	farOut := flag.String("lejos", "", "CSV con las direcciones ubicadas a más de 100 m de su GPS (solo dentro de data/private/)")
	missOut := flag.String("sin-ubicar", "", "CSV con las direcciones sin ubicar y el pueblo del lote que la capa tiene junto a su GPS (solo dentro de data/private/)")
	flag.Parse()
	if *missOut != "" && !strings.HasPrefix(filepath.ToSlash(filepath.Clean(*missOut)), "data/private/") {
		log.Fatal("-sin-ubicar debe escribir dentro de data/private/: lleva direcciones de clientes")
	}
	if *farOut != "" && !strings.HasPrefix(filepath.ToSlash(filepath.Clean(*farOut)), "data/private/") {
		log.Fatal("-lejos debe escribir dentro de data/private/: lleva direcciones de clientes")
	}
	cat, err := catalog.Load(filepath.Join(*dataDir, "catalog", "ubigeos.json"))
	if err != nil {
		log.Fatal(err)
	}
	lex, err := normalizer.LoadLexicon(filepath.Join(*dataDir, "rules", "lexicon.json"))
	if err != nil {
		log.Fatal(err)
	}
	zones, err := normalizer.LoadZones(filepath.Join(*dataDir, "config", "zones.json"))
	if err != nil {
		log.Fatal(err)
	}
	if *callao {
		zones["CALLAO"] = true
	}
	snap, err := snapshot.Load(*snapPath)
	if err != nil {
		log.Fatal(err)
	}
	if len(snap.Lots) == 0 {
		log.Fatal("el snapshot no tiene lotes: constrúyelo con snapshotbuild -pueblos")
	}
	layers := map[string]bool{}
	for _, s := range snap.Settlements {
		layers[s.Ubigeo] = true
	}
	r := resolver.New(normalizer.New(cat, lex, normalizer.Options{ActiveZones: zones}), snap, nil)
	rows, err := golden.ReadFile(*truth)
	if err != nil {
		log.Fatal(err)
	}

	lotsOf := map[string][]*snapshot.Lot{}
	for i := range snap.Lots {
		u := snap.Settlements[snap.Lots[i].Settlement].Ubigeo
		lotsOf[u] = append(lotsOf[u], &snap.Lots[i])
	}
	byMiss := map[string]*missed{}
	var miss [][]string
	byDistrict := map[string]*count{}
	byHow := map[string]*count{}
	var far [][]string
	for _, row := range rows {
		gold := row.VerificationMethod == "gps_entrega_oro"
		if !gold && row.VerificationMethod != "gps_entrega_plata" {
			continue
		}
		res := r.Geocode(normalizer.Request{Address: row.RawAddress, District: row.DistrictField, Province: row.ProvinceField, Department: row.DepartmentField})
		c := res.Normalized.Components
		if c.Block == "" || c.Lot == "" || c.Number != "" || !layers[res.Ubigeo] {
			continue
		}
		d := byDistrict[res.Ubigeo]
		if d == nil {
			d = &count{}
			byDistrict[res.Ubigeo] = d
		}
		d.rows++
		lat, err1 := strconv.ParseFloat(row.Lat, 64)
		lng, err2 := strconv.ParseFloat(row.Lng, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		if res.Source != "LOTE_COFOPRI" || res.Location == nil {
			// Qué tiene la capa junto al GPS: ese lote, otros lotes o nada.
			m := byMiss[res.Ubigeo]
			if m == nil {
				m = &missed{}
				byMiss[res.Ubigeo] = m
			}
			p, code := geo.Point{lng, lat}, lots.Code(c.Block)+"|"+lots.Code(c.Lot)
			var same *snapshot.Lot
			others, best := false, nearRadius
			for _, l := range lotsOf[res.Ubigeo] {
				if dx := l.Point[0] - lng; dx > 0.001 || dx < -0.001 {
					continue
				}
				if dist := geo.DistanceM(p, l.Point); dist <= nearRadius {
					others = true
					if l.Block+"|"+l.Lot == code && dist <= best {
						same, best = l, dist
					}
				}
			}
			switch {
			case same != nil:
				m.sameLot++
				miss = append(miss, []string{row.ID, res.Ubigeo, c.Urbanization, strings.TrimSpace(c.StreetType + " " + c.StreetName), c.Block, c.Lot,
					snap.Settlements[same.Settlement].Name, row.RawAddress})
			case others:
				m.otherLots++
			default:
				m.none++
			}
			continue
		}
		how := ""
		for _, f := range res.Flags {
			if strings.HasPrefix(f, "LOT_") {
				how = f
			}
		}
		if byHow[how] == nil {
			byHow[how] = &count{}
		}
		dist := geo.DistanceM(geo.Point{lng, lat}, geo.Point{res.Location.Lng, res.Location.Lat})
		for _, x := range []*count{d, byHow[how]} {
			x.located++
			if dist <= 50 {
				x.in50++
			}
			if dist <= 100 {
				x.in100++
			}
			if gold {
				x.gold++
				if dist <= 50 {
					x.goldIn50++
				}
			}
		}
		if dist > 100 {
			far = append(far, []string{row.ID, res.Ubigeo, strconv.Itoa(int(dist)), how, row.RawAddress, res.Canonical})
		}
	}

	pct := func(a, b int) string {
		if b == 0 {
			return "—"
		}
		return fmt.Sprintf("%.0f %%", 100*float64(a)/float64(b))
	}
	name := func(u string) string {
		if e := cat.ByCode(u); e != nil {
			return e.District
		}
		return u
	}
	var codes []string
	for u := range byDistrict {
		codes = append(codes, u)
	}
	sort.Slice(codes, func(i, j int) bool { return byDistrict[codes[i]].located > byDistrict[codes[j]].located })
	fmt.Printf("# Ruta de lotes contra el GPS oro y plata\n\nVerdad: `%s`. Snapshot: %s.\n\n", *truth, snap.Version)
	fmt.Println("| Distrito | Direcciones de manzana y lote | Ubicadas por lote | A 50 m o menos | A 100 m o menos | Solo oro, a 50 m |")
	fmt.Println("|---|---:|---:|---:|---:|---:|")
	total := &count{}
	line := func(label string, c *count) {
		fmt.Printf("| %s | %d | %d (%s) | %s | %s | %d de %d |\n", label, c.rows, c.located, pct(c.located, c.rows), pct(c.in50, c.located), pct(c.in100, c.located), c.goldIn50, c.gold)
	}
	for _, u := range codes {
		c := byDistrict[u]
		line(name(u), c)
		total.rows, total.located, total.in50, total.in100 = total.rows+c.rows, total.located+c.located, total.in50+c.in50, total.in100+c.in100
		total.gold, total.goldIn50 = total.gold+c.gold, total.goldIn50+c.goldIn50
	}
	line("**Total**", total)
	fmt.Println("\n| Cómo se reconoció el pueblo | Ubicadas | A 50 m o menos | A 100 m o menos |\n|---|---:|---:|---:|")
	var hows []string
	for h := range byHow {
		hows = append(hows, h)
	}
	sort.Strings(hows)
	for _, h := range hows {
		c := byHow[h]
		fmt.Printf("| %s | %d | %s | %s |\n", h, c.located, pct(c.in50, c.located), pct(c.in100, c.located))
	}

	fmt.Printf("\n| Sin ubicar, por distrito | La capa tiene ese lote a %.0f m del GPS | Tiene otros lotes | No tiene lotes |\n|---|---:|---:|---:|\n", nearRadius)
	for _, u := range codes {
		if m := byMiss[u]; m != nil {
			fmt.Printf("| %s | %d | %d | %d |\n", name(u), m.sameLot, m.otherLots, m.none)
		}
	}
	if *missOut != "" {
		f, err := os.Create(*missOut)
		if err != nil {
			log.Fatal(err)
		}
		w := csv.NewWriter(f)
		_ = w.Write([]string{"id", "ubigeo", "urbanizacion", "calle", "mz", "lt", "pueblo_del_lote_cercano", "direccion"})
		_ = w.WriteAll(miss)
		w.Flush()
		if err := f.Close(); err != nil {
			log.Fatal(err)
		}
		log.Printf("%s: %d direcciones sin ubicar con su lote en la capa", *missOut, len(miss))
	}

	if *farOut != "" {
		f, err := os.Create(*farOut)
		if err != nil {
			log.Fatal(err)
		}
		w := csv.NewWriter(f)
		_ = w.Write([]string{"id", "ubigeo", "error_m", "como", "direccion", "lote"})
		_ = w.WriteAll(far)
		w.Flush()
		if err := f.Close(); err != nil {
			log.Fatal(err)
		}
		log.Printf("%s: %d direcciones a más de 100 m", *farOut, len(far))
	}
}
