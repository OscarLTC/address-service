package snapbuild

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"addrsvc/internal/geo"
	"addrsvc/internal/snapshot"
)

// Cola de puertas de GPS (migrations/0008): las anclas de GPS de entrega que la
// numeración de su calle no confirma se listan para que un operador las mire. Su
// decisión no crea un ancla nueva: confirma o descarta la fila de GPS de esa puerta.
// Así la fila sigue apartándose en su partición o en su pliegue y la medición no ve
// su propia respuesta.

// decisionRadius es la distancia máxima entre el punto de una fila de GPS y el punto
// que vio el operador para que su decisión valga para esa fila (la dispersión que
// admite internal/truth dentro de una misma puerta).
const decisionRadius = 30.0

// DoorDecision es lo que decidió un operador sobre una puerta de GPS en un punto.
type DoorDecision struct {
	Point     geo.Point
	Confirmed bool // si no, rechazada
}

// PendingDoor es una puerta de GPS sin confirmar, para la cola del admin.
type PendingDoor struct {
	Key      string // DoorKey
	Ubigeo   string
	StreetID int
	Street   string // tipo y nombre, para mostrar
	Number   int
	Point    geo.Point
	// Kind dice por qué espera: "plata" (entra como ancla sin confirmar), "candidata"
	// (descartada por internal/truth, no entra) o "nombre_parecido" (plata cuya calle
	// se encontró por nombre parecido, no entra).
	Kind     string
	GPSID    string  // id de la fila de GPS
	Distance float64 // metros a su calle
}

// DoorKey identifica una puerta entre versiones del snapshot: distrito, tipo y clave
// de la calle, y número.
func DoorKey(ubigeo, typ, key string, number int) string {
	return streetKey(ubigeo, typ, key) + "|" + strconv.Itoa(number)
}

// verdict devuelve 1 si un operador confirmó la puerta de esta fila en su punto, -1
// si la rechazó y 0 si no hay decisión. Manda la decisión más reciente.
func (b *builder) verdict(u *unconfirmed) int {
	v := 0
	for _, d := range b.decisions[DoorKey(u.street.Ubigeo, u.street.Type, u.street.Key, u.number)] {
		if geo.DistanceM(d.Point, u.point) > decisionRadius {
			continue
		}
		v = -1
		if d.Confirmed {
			v = 1
		}
	}
	return v
}

// addPending anota una puerta sin confirmar. La que entra como ancla plata manda
// sobre otra fila de la misma puerta: su punto es el que usa el snapshot.
func (b *builder) addPending(u *unconfirmed, kind string) {
	if b.pending == nil || u.number < 1 { // el 0 no es un número de puerta
		return
	}
	s := u.street
	k := DoorKey(s.Ubigeo, s.Type, s.Key, u.number)
	if _, ok := b.pending[k]; ok && kind != "plata" {
		return
	}
	if _, ok := b.pending[k]; !ok {
		b.pendingOrder = append(b.pendingOrder, k)
	}
	b.pending[k] = PendingDoor{Key: k, Ubigeo: s.Ubigeo, StreetID: s.ID, Street: strings.TrimSpace(s.Type + " " + s.Name),
		Number: u.number, Point: u.point, Kind: kind, GPSID: u.id, Distance: u.distance}
}

func (b *builder) pendingDoors() []PendingDoor {
	out := make([]PendingDoor, 0, len(b.pendingOrder))
	for _, k := range b.pendingOrder {
		out = append(out, b.pending[k])
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Ubigeo != out[j].Ubigeo {
			return out[i].Ubigeo < out[j].Ubigeo
		}
		if out[i].Street != out[j].Street {
			return out[i].Street < out[j].Street
		}
		return out[i].Number < out[j].Number
	})
	return out
}

// taken dice si la calle ya tiene un ancla con ese número.
func taken(s *snapshot.Street, number int) bool {
	for _, a := range s.Anchors {
		if a.Number == number {
			return true
		}
	}
	return false
}

// LoadDoorDecisions lee de la base las decisiones vigentes de la cola de puertas.
func LoadDoorDecisions(dsn string) (map[string][]DoorDecision, error) {
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return nil, err
	}
	defer conn.Close(ctx)
	rows, err := conn.Query(ctx, `SELECT door_key, ST_X(location), ST_Y(location), status = 'confirmed'
		FROM door_reviews WHERE status IN ('confirmed', 'rejected') ORDER BY decided_at, id`)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "42P01" {
		// Una base sin migrations/0008 no tiene cola de puertas: no hay decisiones.
		return map[string][]DoorDecision{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]DoorDecision{}
	for rows.Next() {
		var key string
		var d DoorDecision
		if err := rows.Scan(&key, &d.Point[0], &d.Point[1], &d.Confirmed); err != nil {
			return nil, err
		}
		out[key] = append(out[key], d)
	}
	return out, rows.Err()
}

var pendingHeader = []string{"door_key", "ubigeo", "street_id", "calle", "numero", "lat", "lng", "tipo", "gps_id", "dist_calle"}

// WritePendingDoors escribe la cola de puertas como CSV. Lleva puntos de entrega:
// solo dentro de data/private/.
func WritePendingDoors(w io.Writer, doors []PendingDoor) error {
	cw := csv.NewWriter(w)
	_ = cw.Write(pendingHeader)
	for _, d := range doors {
		_ = cw.Write([]string{d.Key, d.Ubigeo, strconv.Itoa(d.StreetID), d.Street, strconv.Itoa(d.Number),
			strconv.FormatFloat(d.Point[1], 'f', 6, 64), strconv.FormatFloat(d.Point[0], 'f', 6, 64),
			d.Kind, d.GPSID, strconv.FormatFloat(d.Distance, 'f', 1, 64)})
	}
	cw.Flush()
	return cw.Error()
}

// ReadPendingDoors lee el CSV de WritePendingDoors.
func ReadPendingDoors(r io.Reader) ([]PendingDoor, error) {
	cr := csv.NewReader(r)
	head, err := cr.Read()
	if err != nil {
		return nil, errors.New("CSV inválido")
	}
	col := map[string]int{}
	for i, h := range head {
		col[strings.TrimSpace(h)] = i
	}
	for _, h := range pendingHeader {
		if _, ok := col[h]; !ok {
			return nil, fmt.Errorf("falta la columna %q: el archivo debe salir de snapshotbuild -cola-puertas", h)
		}
	}
	var out []PendingDoor
	for line := 2; ; line++ {
		rec, err := cr.Read()
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("línea %d: %w", line, err)
		}
		get := func(h string) string { return strings.TrimSpace(rec[col[h]]) }
		d := PendingDoor{Key: get("door_key"), Ubigeo: get("ubigeo"), Street: get("calle"), Kind: get("tipo"), GPSID: get("gps_id")}
		var errs [5]error
		d.StreetID, errs[0] = strconv.Atoi(get("street_id"))
		d.Number, errs[1] = strconv.Atoi(get("numero"))
		d.Point[1], errs[2] = strconv.ParseFloat(get("lat"), 64)
		d.Point[0], errs[3] = strconv.ParseFloat(get("lng"), 64)
		d.Distance, errs[4] = strconv.ParseFloat(get("dist_calle"), 64)
		if err := errors.Join(errs[:]...); err != nil || d.Key == "" || len(d.Ubigeo) != 6 || d.Number < 1 || d.Number > 99999 {
			return nil, fmt.Errorf("línea %d: fila inválida", line)
		}
		out = append(out, d)
	}
}
