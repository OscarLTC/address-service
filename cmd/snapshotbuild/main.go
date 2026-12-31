// Comando snapshotbuild: construye el snapshot del resolver (ver internal/snapbuild)
// y lo escribe en disco.
//
//	go run ./cmd/snapshotbuild -out data/snapshot/lima.snap -gps data/private/golden_gps_v3.csv -db "$DATABASE_URL"
//
// Con -gps-coherencia y -cola-puertas escribe además las puertas de GPS que quedan
// sin confirmar, para cargarlas en la cola de puertas del admin.
package main

import (
	"flag"
	"log"
	"os"
	"path/filepath"
	"strings"

	"addrsvc/internal/snapbuild"
	"addrsvc/internal/snapshot"
)

func main() {
	var o snapbuild.Options
	flag.StringVar(&o.OSMDir, "osm", "data/osm", "datos crudos de cmd/osmfetch")
	flag.StringVar(&o.DataDir, "data", "data", "directorio de datos (catálogo, reglas, zonas, geo)")
	flag.StringVar(&o.GoldenPath, "golden", "goldenset/golden_v1.csv", "dataset de oro: sus puntos test no se usan como anclas")
	out := flag.String("out", "data/snapshot/lima.snap", "snapshot de salida")
	flag.StringVar(&o.DSN, "db", "", "si se indica, suma las direcciones verificadas de la base (pin de operador), las ediciones manuales y los alias")
	flag.StringVar(&o.ExcludeSplit, "exclude-split", "test", "partición del dataset de oro que no se usa como ancla (test o all; all sirve para diagnosticar en dev)")
	flag.BoolVar(&o.GPSPlataAnchors, "gps-plata", true, "suma también las direcciones plata del GPS como anclas (nunca como verificadas)")
	flag.BoolVar(&o.GPSCoherence, "gps-coherencia", false, "confirma las anclas de GPS que no son oro con la numeración de su calle y suma las candidatas confirmadas (modo medición)")
	gps := flag.String("gps", "", "datasets de GPS de entrega de cmd/gpsimport, separados por coma: sus filas oro fuera de -exclude-split entran como direcciones verificadas y anclas (deben estar en data/private/)")
	catastro := flag.String("catastro", "", "directorios de cmd/catastrofetch, separados por coma: la numeración municipal entra como anclas")
	lotes := flag.String("lotes", "", "directorios de cmd/lotesfetch, separados por coma: los números de las capas de lotes entran como anclas (no oficiales: modo medición)")
	vias := flag.String("vias", "", "directorios de cmd/iclfetch -vias, separados por coma: las vías que OSM no tiene entran con su nombre y su trazo (modo medición)")
	pueblos := flag.String("pueblos", "", "directorios de cmd/cofoprifetch, separados por coma: sus lotes ubican direcciones de manzana y lote (modo medición)")
	flag.BoolVar(&o.CatastroReplacesOSM, "catastro-replaces-osm", false, "quita las anclas de OSM de las calles con numeración del catastro")
	doorQueue := flag.String("cola-puertas", "", "con -gps-coherencia: escribe aquí las puertas de GPS sin confirmar, para la cola de puertas del admin (dentro de data/private/)")
	flag.Parse()
	if *doorQueue != "" {
		if !strings.HasPrefix(filepath.ToSlash(filepath.Clean(*doorQueue)), "data/private/") {
			log.Fatal("-cola-puertas lleva puntos de entrega: debe estar dentro de data/private/")
		}
		if !o.GPSCoherence || *gps == "" {
			log.Fatal("-cola-puertas necesita -gps y -gps-coherencia")
		}
		o.PendingDoors = &[]snapbuild.PendingDoor{}
	}
	o.CatastroDirs = splitList(*catastro)
	o.LotesDirs = splitList(*lotes)
	o.ViasDirs = splitList(*vias)
	o.SettlementDirs = splitList(*pueblos)
	for _, p := range strings.Split(*gps, ",") {
		if p = strings.TrimSpace(p); p != "" {
			o.GPSPaths = append(o.GPSPaths, p)
		}
	}

	s, err := snapbuild.Build(o)
	if err != nil {
		log.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(*out), 0o755); err != nil {
		log.Fatal(err)
	}
	if err := snapshot.Save(*out, s); err != nil {
		log.Fatal(err)
	}
	if *doorQueue != "" {
		f, err := os.Create(*doorQueue)
		if err != nil {
			log.Fatal(err)
		}
		if err := snapbuild.WritePendingDoors(f, *o.PendingDoors); err != nil {
			log.Fatal(err)
		}
		if err := f.Close(); err != nil {
			log.Fatal(err)
		}
		kinds := map[string]int{}
		for _, d := range *o.PendingDoors {
			kinds[d.Kind]++
		}
		log.Printf("%s: %d puertas de GPS sin confirmar (%v)", *doorQueue, len(*o.PendingDoors), kinds)
	}
	fi, _ := os.Stat(*out)
	log.Printf("%s: versión %s, %d calles, %d áreas, %d KB", *out, s.Version, len(s.Streets), len(s.Areas), fi.Size()/1024)
}

func splitList(v string) []string {
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
