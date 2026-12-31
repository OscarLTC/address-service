package resolver

import (
	"math"
	"regexp"
	"sort"
	"strings"

	"addrsvc/internal/geo"
	"addrsvc/internal/lots"
	"addrsvc/internal/normalizer"
	"addrsvc/internal/snapshot"
)

// Direcciones de manzana y lote con una capa de lotes (COFOPRI, modo medición). El
// mismo par de manzana y lote existe en muchos pueblos de un distrito: lo que ubica
// la dirección es saber de qué pueblo habla el texto.
//
// Medido contra el GPS de entrega oro y plata en trece distritos (cmd/lotseval,
// docs/estado.md, 2026-12-31): por sector y grupo, 88 % a 50 m o menos (121); por el
// nombre del pueblo, 80 % (386). Por un par único en el distrito, sin pueblo, 67 %:
// no se usa.

// reCodedBlock es una manzana con código propio: letra y número, o dos o tres cifras.
var reCodedBlock = regexp.MustCompile(`^[A-Z]{1,2}\d{1,3}$|^\d{2,3}[A-Z]?$`)

const (
	// lotSpread es la mayor distancia entre los lotes que cumplen con el texto para
	// tomarlos como el mismo lugar (el mismo lote partido, o dos vecinos).
	lotSpread = 150.0
	// lotMinWeight es el peso mínimo del nombre de un pueblo para creerle: descarta
	// los nombres hechos de una sola palabra muy repetida en el distrito.
	lotMinWeight = 3.0
	// lotStreetNear es la mayor distancia del centro de un lote a su calle.
	lotStreetNear = 60.0
	// lotStreetScore es el puntaje mínimo de la calle para creerle: admite un error
	// de escritura, no una coincidencia floja.
	lotStreetScore = 0.86
)

// lotIndex son los lotes de un distrito por manzana y lote.
type lotIndex struct {
	byCode map[string][]*snapshot.Lot
	// weight es el peso de cada palabra de un nombre principal: más alto cuanto
	// menos pueblos del distrito la llevan.
	weight map[string]float64
}

func buildLotIndexes(snap *snapshot.Snapshot) map[string]*lotIndex {
	out := map[string]*lotIndex{}
	names := map[string]map[string]bool{} // nombres principales distintos por distrito
	for i := range snap.Lots {
		l := &snap.Lots[i]
		s := &snap.Settlements[l.Settlement]
		ix := out[s.Ubigeo]
		if ix == nil {
			ix = &lotIndex{byCode: map[string][]*snapshot.Lot{}, weight: map[string]float64{}}
			out[s.Ubigeo] = ix
			names[s.Ubigeo] = map[string]bool{}
		}
		ix.byCode[l.Block+"|"+l.Lot] = append(ix.byCode[l.Block+"|"+l.Lot], l)
	}
	for i := range snap.Settlements {
		s := &snap.Settlements[i]
		if names[s.Ubigeo] != nil {
			for _, n := range lots.Names(s.Main, s.Alt) {
				names[s.Ubigeo][strings.Join(n, " ")] = true
			}
		}
	}
	for u, set := range names {
		count := map[string]int{}
		for name := range set {
			for _, w := range strings.Fields(name) {
				count[w]++
			}
		}
		for w, n := range count {
			out[u].weight[w] = math.Log(float64(len(set)+1) / (float64(n) + 0.5))
		}
	}
	return out
}

func (ix *lotIndex) weightOf(name []string) float64 {
	w := 0.0
	for _, word := range name {
		w += ix.weight[word]
	}
	return w
}

// locateLot ubica una dirección de manzana y lote en el centro de su lote. Devuelve
// el punto, el pueblo y cómo lo reconoció (el flag de la respuesta).
func (r *Resolver) locateLot(ubigeo string, c normalizer.Components) (geo.Point, *snapshot.Settlement, string, bool) {
	ix := r.lots[ubigeo]
	if ix == nil || c.Block == "" || c.Lot == "" {
		return geo.Point{}, nil, "", false
	}
	cands := ix.byCode[lots.Code(c.Block)+"|"+lots.Code(c.Lot)]
	if len(cands) == 0 {
		return geo.Point{}, nil, "", false
	}
	// El nombre de la vía solo cuenta si no trae tipo: sin "calle" ni "avenida" suele
	// ser el pueblo, mal separado; con tipo, "Calle Los Pinos" no es el pueblo Los Pinos.
	text := lots.Words(c.Urbanization)
	if c.StreetType == "" {
		text = lots.Words(c.Urbanization + lots.Break + c.StreetName)
	}
	quals := lots.Quals(text)
	settlement := func(l *snapshot.Lot) *snapshot.Settlement { return &r.snap.Settlements[l.Settlement] }

	// Pueblos con alguno de sus nombres completo en el texto; manda el de más peso.
	// Medido y descartado (2026-12-31): aceptar el nombre en cualquier lugar del
	// texto o solo una parte de él ubica más direcciones, pero acierta la mitad.
	best := 0.0
	named := map[string]bool{}
	for _, l := range cands {
		s := settlement(l)
		if s.Implicit || lots.Conflict(quals, s.Quals) {
			continue
		}
		for _, n := range lots.Names(s.Main, s.Alt) {
			name := strings.Join(n, " ")
			if named[name] {
				continue
			}
			w := ix.weightOf(n)
			if w < lotMinWeight || !lots.Phrase(n, text) {
				continue
			}
			if w > best+1e-9 {
				best, named = w, map[string]bool{}
			}
			if w >= best-1e-9 {
				named[name] = true
			}
		}
	}
	// isNamed dice si alguno de los nombres del pueblo es el que manda.
	isNamed := func(s *snapshot.Settlement) bool {
		for _, n := range lots.Names(s.Main, s.Alt) {
			if named[strings.Join(n, " ")] {
				return true
			}
		}
		return false
	}
	var pick []*snapshot.Lot
	how := "LOT_BY_SETTLEMENT"
	switch {
	case len(named) > 0:
		for _, l := range cands {
			if s := settlement(l); isNamed(s) && !lots.Conflict(quals, s.Quals) {
				pick = append(pick, l)
			}
		}
		if spread(pick) > lotSpread {
			// El mismo pueblo tiene esa manzana y ese lote en varias etapas o grupos:
			// decide la subdivisión del texto o, si no dice nada, la letra de la manzana.
			var narrowed []*snapshot.Lot
			for _, l := range pick {
				if lots.AgreeShared(quals, settlement(l).Quals) {
					narrowed = append(narrowed, l)
				}
			}
			how = "LOT_BY_SETTLEMENT_STAGE"
			if len(narrowed) == 0 || spread(narrowed) > lotSpread {
				from := pick
				if len(narrowed) > 0 {
					from = narrowed
				}
				narrowed = nil
				for _, l := range from {
					if lots.BlockGroup(lots.Code(c.Block), settlement(l).Quals) {
						narrowed = append(narrowed, l)
					}
				}
				how = "LOT_BY_BLOCK_GROUP"
			}
			pick = narrowed
		}
	case len(quals) >= 2:
		// El pueblo que se llama como el distrito no se escribe: lo dicen su sector
		// y su grupo, y tienen que coincidir los dos.
		for _, l := range cands {
			if s := settlement(l); s.Implicit && lots.SameKinds(quals, s.Quals) && lots.Agree(quals, s.Quals) {
				pick = append(pick, l)
			}
		}
		how = "LOT_BY_SECTOR_GROUP"
	}
	if len(pick) == 0 && len(named) == 0 {
		// Sin pueblo en el texto: la calle dice cuál de los lotes con esa manzana y
		// ese lote es, si solo uno queda junto a ella.
		pick, how = r.lotsByStreet(ubigeo, c, cands), "LOT_BY_STREET"
	}
	if (len(pick) == 0 || how == "LOT_BY_STREET" && spread(pick) > lotSpread) && len(named) == 0 && reCodedBlock.MatchString(lots.Code(c.Block)) {
		// Manzana con código propio ("G45", "163A") que solo existe en un lugar del
		// distrito, y el sector o el grupo del texto es el de su pueblo. Sin ese
		// respaldo acierta el 46 %: el lote suele estar donde la capa no llega.
		pick, how = nil, "LOT_BY_UNIQUE_BLOCK"
		for _, l := range cands {
			if !lots.AgreeShared(quals, settlement(l).Quals) {
				pick = nil
				break
			}
			pick = append(pick, l)
		}
	}
	if len(pick) == 0 && len(named) == 0 && spread(cands) <= lotSpread {
		// Par único en el distrito y una parte del nombre de su pueblo en el texto
		// ("Los Olmos" por "Los Olmos de Monteverde"). Sin exigir el par único, el
		// nombre parcial acierta la mitad.
		for _, l := range cands {
			st := settlement(l)
			if st.Implicit || lots.Conflict(quals, st.Quals) {
				continue
			}
			for _, n := range lots.Names(st.Main, st.Alt) {
				for a := range n {
					for b := a + 1; b <= len(n); b++ {
						if ix.weightOf(n[a:b]) < lotMinWeight {
							continue
						}
						if lots.Phrase(n[a:b], text) || b-a == len(n) && len(n) >= 2 && lots.PhraseAnywhere(n, text) {
							pick, how = cands, "LOT_BY_PARTIAL_NAME"
						}
					}
				}
			}
		}
	}
	if len(pick) == 0 || spread(pick) > lotSpread {
		return geo.Point{}, nil, "", false
	}
	sort.Slice(pick, func(i, j int) bool { return pick[i].Point[0] < pick[j].Point[0] })
	var p geo.Point
	for _, l := range pick {
		p[0] += l.Point[0] / float64(len(pick))
		p[1] += l.Point[1] / float64(len(pick))
	}
	return p, settlement(pick[0]), how, true
}

// lotsByStreet devuelve, de los lotes candidatos, los que quedan a lotStreetNear o
// menos de la calle de la dirección. Solo vale si el nombre lleva a una única
// calle del distrito y la distingue: con calles homónimas o con "Calle 4" el
// acierto a 50 m cae de 82 % a 73 % (cmd/lotseval, 2026-12-31).
func (r *Resolver) lotsByStreet(ubigeo string, c normalizer.Components, cands []*snapshot.Lot) []*snapshot.Lot {
	d := r.districts[ubigeo]
	if d == nil || c.StreetName == "" {
		return nil
	}
	var streets []*snapshot.Street
	top := 0.0
	for _, cd := range r.candidates(d, c.StreetType, c.StreetName) {
		if cd.score >= lotStreetScore {
			if cd.score > top+1e-9 {
				top, streets = cd.score, nil
			}
			if cd.score >= top-1e-9 {
				streets = append(streets, cd.street)
			}
		}
	}
	if len(streets) != 1 || !distinctive(streets[0].Key) {
		return nil
	}
	var out []*snapshot.Lot
	for _, l := range cands {
		for _, line := range streets[0].Lines {
			if geo.LineDistanceM(l.Point, line) <= lotStreetNear {
				out = append(out, l)
				break
			}
		}
	}
	return out
}

// distinctive dice si el nombre de una calle la distingue: "Calle 4", "Calle F" y
// "Avenida Principal" se repiten en cada pueblo.
func distinctive(key string) bool {
	for _, w := range strings.Fields(key) {
		if len(w) >= 4 && w != "PRINCIPAL" && w != "CENTRAL" && (w[0] < '0' || w[0] > '9') {
			return true
		}
	}
	return false
}

// spread es la mayor distancia entre dos lotes de la lista.
func spread(ls []*snapshot.Lot) float64 {
	d := 0.0
	for i := range ls {
		for j := i + 1; j < len(ls); j++ {
			d = max(d, geo.DistanceM(ls[i].Point, ls[j].Point))
		}
	}
	return d
}
