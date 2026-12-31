// Comando accuracy: mide el acierto del resolver por distrito contra el GPS de
// entrega oro, con validación cruzada (internal/accuracy), y lo guarda en la base
// para la vista de acierto del admin.
//
//	go run ./cmd/accuracy -truth data/private/golden_gps_v3.csv -db "$DATABASE_URL" -save
package main

import (
	"context"
	"encoding/csv"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"addrsvc/internal/accuracy"
	"addrsvc/internal/control"
	"addrsvc/internal/golden"
	"addrsvc/internal/snapbuild"
)

func main() {
	truth := flag.String("truth", "data/private/golden_gps_v3.csv", "verdad de GPS de entrega (cmd/gpsimport)")
	dataDir := flag.String("data", "data", "directorio de datos")
	osmDir := flag.String("osm", "data/osm", "datos crudos de OSM")
	goldenPath := flag.String("golden", "goldenset/golden_v1.csv", "dataset de oro: sus puntos test no se usan como anclas")
	dsn := flag.String("db", "", "base del plano de control: suma lo cargado por operadores a los snapshots y, con -save, guarda la medición")
	save := flag.Bool("save", false, "guarda la medición en la base (requiere -db)")
	actor := flag.String("by", "cli", "autor de la medición guardada")
	folds := flag.Int("k", 5, "pliegues de la validación cruzada")
	focus := flag.String("focus", "150122", "ubigeos en foco, separados por coma")
	rowsOut := flag.String("rows", "", "CSV con el resultado de cada fila, para diagnosticar (solo dentro de data/private/)")
	catastro := flag.String("catastro", "", "directorios de cmd/catastrofetch, separados por coma")
	catastroOSM := flag.Bool("catastro-replaces-osm", false, "quita las anclas de OSM de las calles con numeración del catastro")
	lotes := flag.String("lotes", "", "capas de lotes (data/lotes/<ubigeo>), separadas por coma")
	vias := flag.String("vias", "", "vías del Instituto Catastral (data/vias/<ubigeo>), separadas por coma")
	pueblos := flag.String("pueblos", "", "capas de lotes con manzana y lote (data/cofopri/<ubigeo>), separadas por coma")
	plata := flag.Bool("plata", true, "suma las direcciones plata del GPS como anclas")
	coherence := flag.Bool("gps-coherencia", false, "confirma las anclas de GPS que no son oro con la numeración de su calle")
	plataTruth := flag.Bool("verdad-plata", false, "mide también contra las filas plata, apartándolas en su pliegue: más filas, con GPS menos preciso")
	verbose := flag.Bool("v", false, "muestra el log de la construcción de cada snapshot")
	flag.Parse()
	if *rowsOut != "" && !strings.HasPrefix(filepath.ToSlash(filepath.Clean(*rowsOut)), "data/private/") {
		log.Fatal("-rows debe escribir dentro de data/private/: identifica direcciones de clientes")
	}
	if *save && *dsn == "" {
		log.Fatal("-save requiere -db")
	}

	env, err := accuracy.LoadEnv(*dataDir)
	if err != nil {
		log.Fatal(err)
	}
	rows, err := golden.ReadFile(*truth)
	if err != nil {
		log.Fatal(err)
	}
	base := snapbuild.Options{OSMDir: *osmDir, DataDir: *dataDir, GoldenPath: *goldenPath, DSN: *dsn, ExcludeSplit: "test", GPSPaths: []string{*truth},
		CatastroReplacesOSM: *catastroOSM, GPSPlataAnchors: *plata, GPSCoherence: *coherence}
	for _, d := range strings.Split(*catastro, ",") {
		if d = strings.TrimSpace(d); d != "" {
			base.CatastroDirs = append(base.CatastroDirs, d)
		}
	}
	for _, d := range strings.Split(*lotes, ",") {
		if d = strings.TrimSpace(d); d != "" {
			base.LotesDirs = append(base.LotesDirs, d)
		}
	}
	for _, d := range strings.Split(*vias, ",") {
		if d = strings.TrimSpace(d); d != "" {
			base.ViasDirs = append(base.ViasDirs, d)
		}
	}
	for _, d := range strings.Split(*pueblos, ",") {
		if d = strings.TrimSpace(d); d != "" {
			base.SettlementDirs = append(base.SettlementDirs, d)
		}
	}
	logOut := log.Writer()
	methods := []string{"gps_entrega_oro"}
	if *plataTruth {
		methods = append(methods, "gps_entrega_plata")
	}
	run, err := accuracy.CrossValidateMethods(env, base, rows, *truth, *folds, func(f int) {
		log.SetOutput(logOut)
		log.Printf("pliegue %d de %d", f+1, *folds)
		if !*verbose {
			log.SetOutput(io.Discard)
		}
	}, methods...)
	log.SetOutput(logOut)
	if err != nil {
		log.Fatal(err)
	}

	isFocus := map[string]bool{}
	for _, u := range strings.Split(*focus, ",") {
		isFocus[strings.TrimSpace(u)] = true
	}
	p := func(v float64) string {
		if math.IsNaN(v) {
			return "—"
		}
		return fmt.Sprintf("%.1f %%", v)
	}
	fmt.Printf("# Acierto por distrito (%s)\n\nVerdad: `%s`. Bien resuelto sin revisión = acierta y no pasa por un operador; la meta es el 100 %%.\n\n", run.Method, *truth)
	fmt.Printf("| Distrito | Filas | Bien sin revisión | Sin revisión | Acierto sin revisión | Acierto AUTO_ACCEPT |\n|---|---:|---:|---:|---:|---:|\n")
	o := run.Overall
	fmt.Printf("| **Total** | %d | %s | %s | %s | %s (%d) |\n", o.Rows, p(o.Solved()), p(o.Coverage()), p(o.Accuracy()), p(o.AAAccuracy()), o.AA)
	for _, d := range run.SortedDistricts() {
		name := d.Name
		if isFocus[d.Ubigeo] {
			name = "**" + name + "** (foco)"
		}
		if !d.Measured() {
			name += " ·"
		}
		fmt.Printf("| %s | %d | %s | %s | %s | %s (%d) |\n", name, d.Rows, p(d.Solved()), p(d.Coverage()), p(d.Accuracy()), p(d.AAAccuracy()), d.AA)
	}
	fmt.Printf("\n· menos de %d filas sin revisión: orientativo.\n", accuracy.MinRows)

	if *rowsOut != "" {
		if err := writeRows(*rowsOut, run.Results); err != nil {
			log.Fatal(err)
		}
	}
	if *save {
		ctx := context.Background()
		store, err := control.NewStore(ctx, *dsn)
		if err != nil {
			log.Fatal(err)
		}
		defer store.Close()
		id, err := store.SaveAccuracyRun(ctx, run, *actor)
		if err != nil {
			log.Fatal(err)
		}
		log.Printf("medición guardada: %d", id)
	}
}

func writeRows(path string, rs []accuracy.Result) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	w := csv.NewWriter(f)
	w.Write([]string{"id", "ubigeo", "decision", "precision", "error_m", "judgeable", "ok", "canonical", "flags", "source"})
	for _, r := range rs {
		e := ""
		if !math.IsNaN(r.ErrorM) {
			e = strconv.FormatFloat(r.ErrorM, 'f', 0, 64)
		}
		w.Write([]string{r.ID, r.Ubigeo, r.Decision, r.Precision, e, strconv.FormatBool(r.Judgeable), strconv.FormatBool(r.OK), r.Canonical, strings.Join(r.Flags, " "), r.Source})
	}
	w.Flush()
	if err := w.Error(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
