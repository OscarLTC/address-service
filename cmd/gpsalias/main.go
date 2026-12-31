// Comando gpsalias: busca otros nombres de calle (alias) en el GPS de entrega.
//
// Toma las direcciones oro y plata cuya calle el resolver no encuentra en su distrito
// y mira sobre qué calle del snapshot cayó la entrega. Cuando varias direcciones
// distintas con el mismo nombre escrito caen sobre la misma calle, y nunca sobre
// otra, ese nombre es candidato a alias de esa calle. La lista es para revisar: una
// esquina o una calle vecina dan el mismo patrón que un alias, y solo el parecido
// del nombre los separa.
//
//	go run ./cmd/gpsalias -out data/private/alias_candidatos.csv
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
	"addrsvc/internal/normalizer"
	"addrsvc/internal/resolver"
	"addrsvc/internal/snapshot"
	"addrsvc/internal/txt"
)

// onStreet es la distancia máxima de una entrega a la calle sobre la que se dice
// que cae; otherStreet, la distancia a la que otra calle ya la disputa (una esquina).
const (
	onStreet    = 25.0
	otherStreet = 40.0
)

type candidate struct {
	ubigeo, typ, name string
	streets           map[int]int // calle del snapshot -> direcciones que caen en ella
	corner, far       int         // direcciones en esquina y lejos de toda calle
}

func main() {
	truth := flag.String("truth", "data/private/golden_gps_v5.csv", "verdad de GPS de entrega (cmd/gpsimport)")
	snapPath := flag.String("snapshot", "data/snapshot/lima.snap", "snapshot del resolver")
	dataDir := flag.String("data", "data", "directorio de datos")
	out := flag.String("out", "", "CSV con los candidatos, para revisar (solo dentro de data/private/)")
	flag.Parse()
	if *out != "" && !strings.HasPrefix(filepath.ToSlash(filepath.Clean(*out)), "data/private/") {
		log.Fatal("-out debe escribir dentro de data/private/")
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
	snap, err := snapshot.Load(*snapPath)
	if err != nil {
		log.Fatal(err)
	}
	r := resolver.New(normalizer.New(cat, lex, normalizer.Options{ActiveZones: zones}), snap, nil)
	rows, err := golden.ReadFile(*truth)
	if err != nil {
		log.Fatal(err)
	}
	byUbigeo := map[string][]*snapshot.Street{}
	byID := map[int]*snapshot.Street{}
	for i := range snap.Streets {
		s := &snap.Streets[i]
		byID[s.ID] = s
		if s.Name != "" {
			byUbigeo[s.Ubigeo] = append(byUbigeo[s.Ubigeo], s)
		}
	}

	cands := map[string]*candidate{}
	seen := map[string]bool{} // una dirección cuenta una vez
	withStreet, notFound := 0, 0
	for _, row := range rows {
		if row.VerificationMethod != "gps_entrega_oro" && row.VerificationMethod != "gps_entrega_plata" {
			continue
		}
		res := r.Geocode(normalizer.Request{Address: row.RawAddress, District: row.DistrictField, Province: row.ProvinceField, Department: row.DepartmentField})
		c := res.Normalized.Components
		if c.StreetName == "" || res.Ubigeo == "" {
			continue
		}
		withStreet++
		if !has(res.Flags, "STREET_NOT_FOUND") {
			continue
		}
		key := res.Ubigeo + "|" + txt.Key(c.StreetName)
		if seen[key+"|"+c.Number] {
			continue
		}
		seen[key+"|"+c.Number] = true
		notFound++
		lat, err1 := strconv.ParseFloat(row.Lat, 64)
		lng, err2 := strconv.ParseFloat(row.Lng, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		x := cands[key]
		if x == nil {
			x = &candidate{ubigeo: res.Ubigeo, typ: c.StreetType, name: c.StreetName, streets: map[int]int{}}
			cands[key] = x
		}
		best, second := nearestTwo(geo.Point{lng, lat}, byUbigeo[res.Ubigeo])
		switch {
		case best.street == nil || best.dist > onStreet:
			x.far++
		case second.street != nil && second.dist <= otherStreet:
			x.corner++
		default:
			x.streets[best.street.ID]++
		}
	}

	type line struct {
		c       *candidate
		street  *snapshot.Street
		n       int
		similar bool
		class   string
	}
	var list []line
	count := map[string]int{}
	for _, x := range cands {
		if len(x.streets) != 1 {
			if len(x.streets) > 1 {
				count["cae en varias calles"]++
			} else {
				count["sin calle clara (lejos o en esquina)"]++
			}
			continue
		}
		var l line
		for id, n := range x.streets {
			l = line{c: x, street: byID[id], n: n}
		}
		l.similar = similar(x.name, l.street.Name)
		switch {
		case l.similar && l.n >= 2:
			l.class = "claro"
		case l.similar:
			l.class = "parecido, una dirección"
		case l.n >= 2:
			l.class = "otro nombre, varias direcciones"
		default:
			l.class = "otro nombre, una dirección"
		}
		count[l.class]++
		list = append(list, l)
	}
	sort.Slice(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if a.class != b.class {
			return a.class < b.class
		}
		if a.n != b.n {
			return a.n > b.n
		}
		return a.c.ubigeo+a.c.name < b.c.ubigeo+b.c.name
	})
	fmt.Printf("Direcciones oro y plata con calle: %d. Sin encontrar la calle: %d direcciones distintas, %d nombres.\n\n", withStreet, notFound, len(cands))
	fmt.Println("| Qué muestra el GPS | Nombres |\n|---|---:|")
	var classes []string
	for k := range count {
		classes = append(classes, k)
	}
	sort.Strings(classes)
	for _, k := range classes {
		fmt.Printf("| %s | %d |\n", k, count[k])
	}
	if *out == "" {
		return
	}
	f, err := os.Create(*out)
	if err != nil {
		log.Fatal(err)
	}
	w := csv.NewWriter(f)
	_ = w.Write([]string{"clase", "ubigeo", "tipo_escrito", "nombre_escrito", "street_id", "calle", "direcciones", "en_esquina", "lejos"})
	for _, l := range list {
		_ = w.Write([]string{l.class, l.c.ubigeo, l.c.typ, l.c.name, strconv.Itoa(l.street.ID), strings.TrimSpace(l.street.Type + " " + l.street.Name),
			strconv.Itoa(l.n), strconv.Itoa(l.c.corner), strconv.Itoa(l.c.far)})
	}
	w.Flush()
	if err := w.Error(); err != nil {
		log.Fatal(err)
	}
	if err := f.Close(); err != nil {
		log.Fatal(err)
	}
	log.Printf("%s: %d candidatos", *out, len(list))
}

type near struct {
	street *snapshot.Street
	dist   float64
}

// nearestTwo devuelve las dos calles de nombre distinto más cercanas al punto.
func nearestTwo(p geo.Point, streets []*snapshot.Street) (near, near) {
	var best, second near
	for _, s := range streets {
		d := -1.0
		for _, l := range s.Lines {
			if x := geo.LineDistanceM(p, l); d < 0 || x < d {
				d = x
			}
		}
		if d < 0 {
			continue
		}
		switch {
		case best.street == nil || d < best.dist:
			if best.street != nil && best.street.Key != s.Key {
				second = best
			}
			best = near{s, d}
		case s.Key != best.street.Key && (second.street == nil || d < second.dist):
			second = near{s, d}
		}
	}
	return best, second
}

// similar dice si dos nombres comparten una palabra distintiva: igual, o de seis
// letras o más con hasta dos de diferencia.
func similar(written, street string) bool {
	for _, a := range strings.Fields(txt.Key(written)) {
		if len(a) < 4 {
			continue
		}
		for _, b := range strings.Fields(txt.Key(street)) {
			if a == b || len(a) >= 6 && len(b) >= 6 && txt.EditDistance(a, b) <= 2 {
				return true
			}
		}
	}
	return false
}

func has(flags []string, f string) bool {
	for _, x := range flags {
		if x == f {
			return true
		}
	}
	return false
}
