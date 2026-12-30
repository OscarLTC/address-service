package control

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"addrsvc/internal/snapbuild"
)

// Cola de puertas de GPS (migrations/0008): anclas de GPS de entrega que la
// numeración de su calle no confirma. El operador mira el punto en el mapa y en la
// calle y lo confirma o lo rechaza con un clic. La decisión no crea un ancla: el
// snapshot siguiente la aplica a la fila de GPS de esa puerta (internal/snapbuild),
// así la medición sigue apartando esa fila en su partición.

// doorDecisionRadius es la distancia a la que una puerta ya decidida cuenta como la
// misma al volver a importar la cola (la misma de internal/snapbuild).
const doorDecisionRadius = 30.0

// Door es una puerta de la cola.
type Door struct {
	ID         int64      `json:"id"`
	Ubigeo     string     `json:"ubigeo"`
	District   string     `json:"district"`
	StreetID   int64      `json:"street_id"`
	Street     string     `json:"street"`
	Number     int        `json:"number"`
	Lat        float64    `json:"lat"`
	Lng        float64    `json:"lng"`
	Kind       string     `json:"kind"`
	DistStreet float64    `json:"dist_street"`
	Status     string     `json:"status"`
	Note       string     `json:"note,omitempty"`
	DecidedBy  *string    `json:"decided_by,omitempty"`
	DecidedAt  *time.Time `json:"decided_at,omitempty"`
	// StreetOpen es cuántas puertas de la misma calle siguen abiertas.
	StreetOpen int `json:"street_open"`
}

// DoorDistrict resume la cola de un distrito.
type DoorDistrict struct {
	Ubigeo   string `json:"ubigeo"`
	District string `json:"district"`
	Open     int    `json:"open"`
	Decided  int    `json:"decided"`
}

// ImportDoors reemplaza las puertas abiertas de la cola por las de la lista, en los
// distritos que la lista trae. Las puertas que ya tienen una decisión en ese mismo
// punto no vuelven a entrar, y las abiertas de esos distritos que ya no están en la
// lista (otra fuente las confirmó o su fila salió del dataset) se retiran.
func (s *Store) ImportDoors(ctx context.Context, doors []snapbuild.PendingDoor, actor string) (map[string]int, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	st := map[string]int{}
	keys := make([]string, 0, len(doors))
	seen := map[string]bool{}
	var ubigeos []string
	for _, d := range doors {
		keys = append(keys, d.Key)
		if !seen[d.Ubigeo] {
			seen[d.Ubigeo] = true
			ubigeos = append(ubigeos, d.Ubigeo)
		}
		var decided bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM door_reviews WHERE door_key = $1 AND status <> 'open'
			AND ST_DWithin(location::geography, ST_SetSRID(ST_MakePoint($2,$3),4326)::geography, $4))`,
			d.Key, d.Point[0], d.Point[1], doorDecisionRadius).Scan(&decided); err != nil {
			return nil, err
		}
		if decided {
			st["ya_decididas"]++
			continue
		}
		var inserted bool
		if err := tx.QueryRow(ctx, `
			INSERT INTO door_reviews (door_key, ubigeo_code, street_id, street_name, house_number, location, kind, gps_id, dist_street, created_by)
			VALUES ($1, $2, $3, $4, $5, ST_SetSRID(ST_MakePoint($6,$7),4326), $8, $9, $10, $11)
			ON CONFLICT (door_key) WHERE status = 'open'
			DO UPDATE SET street_id = EXCLUDED.street_id, street_name = EXCLUDED.street_name, location = EXCLUDED.location,
				kind = EXCLUDED.kind, gps_id = EXCLUDED.gps_id, dist_street = EXCLUDED.dist_street
			RETURNING (xmax = 0)`,
			d.Key, d.Ubigeo, d.StreetID, d.Street, d.Number, d.Point[0], d.Point[1], d.Kind, d.GPSID, d.Distance, actor).Scan(&inserted); err != nil {
			return nil, err
		}
		if inserted {
			st["nuevas"]++
		} else {
			st["ya_en_cola"]++
		}
	}
	tag, err := tx.Exec(ctx, `DELETE FROM door_reviews WHERE status = 'open' AND ubigeo_code = ANY($2) AND door_key <> ALL($1)`, keys, ubigeos)
	if err != nil {
		return nil, err
	}
	st["retiradas"] = int(tag.RowsAffected())
	return st, tx.Commit(ctx)
}

// ListDoors devuelve las puertas de un estado, de un distrito o de todos (ubigeo
// vacío). Las abiertas salen agrupadas por calle, primero las calles con más puertas
// por mirar; las decididas, de la más reciente a la más antigua.
func (s *Store) ListDoors(ctx context.Context, status, ubigeo string, limit int) ([]Door, error) {
	order := "street_open DESC, q.street_id, q.house_number"
	if status != "open" {
		order = "q.decided_at DESC"
	}
	rows, err := s.db.Query(ctx, `
		WITH q AS (
			SELECT d.*, count(*) FILTER (WHERE d.status = 'open') OVER (PARTITION BY d.street_id) AS street_open
			FROM door_reviews d WHERE ($2 = '' OR d.ubigeo_code = $2)
		)
		SELECT q.id, q.ubigeo_code, coalesce(u.district,''), q.street_id, q.street_name, q.house_number,
		       ST_Y(q.location), ST_X(q.location), q.kind, q.dist_street, q.status, q.note, q.decided_by, q.decided_at, q.street_open
		FROM q LEFT JOIN ubigeos u ON u.code = q.ubigeo_code
		WHERE q.status = $1
		ORDER BY `+order+`
		LIMIT $3`, status, ubigeo, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Door, error) {
		var d Door
		err := r.Scan(&d.ID, &d.Ubigeo, &d.District, &d.StreetID, &d.Street, &d.Number, &d.Lat, &d.Lng, &d.Kind,
			&d.DistStreet, &d.Status, &d.Note, &d.DecidedBy, &d.DecidedAt, &d.StreetOpen)
		return d, err
	})
}

// DoorDistricts resume la cola por distrito, primero los que más puertas abiertas tienen.
func (s *Store) DoorDistricts(ctx context.Context) ([]DoorDistrict, error) {
	rows, err := s.db.Query(ctx, `
		SELECT d.ubigeo_code, coalesce(max(u.district),''), count(*) FILTER (WHERE d.status = 'open'), count(*) FILTER (WHERE d.status <> 'open')
		FROM door_reviews d LEFT JOIN ubigeos u ON u.code = d.ubigeo_code
		GROUP BY d.ubigeo_code ORDER BY 3 DESC, 1`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (DoorDistrict, error) {
		var d DoorDistrict
		err := r.Scan(&d.Ubigeo, &d.District, &d.Open, &d.Decided)
		return d, err
	})
}

// doorStatus es el estado en que deja a la puerta cada acción.
var doorStatus = map[string]string{"confirm": "confirmed", "reject": "rejected", "unsure": "unsure", "reopen": "open"}

// ErrDoorState indica que la puerta no está en el estado que la acción necesita.
var ErrDoorState = errors.New("la puerta ya tiene una decisión, o ya está abierta: recarga la cola")

// DecideDoor guarda la decisión de un operador sobre una puerta abierta, o la reabre
// (reopen) para corregir una decisión. Queda en la auditoría.
func (s *Store) DecideDoor(ctx context.Context, id int64, actor, action, note string) error {
	status := doorStatus[action]
	if status == "" {
		return errors.New("acción desconocida: usa confirm, reject, unsure o reopen")
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var before json.RawMessage
	var current, key string
	err = tx.QueryRow(ctx, `SELECT status, door_key, to_jsonb(d) - 'location' FROM door_reviews d WHERE id = $1 FOR UPDATE`, id).Scan(&current, &key, &before)
	if err != nil {
		return err
	}
	if (action == "reopen") == (current == "open") {
		return ErrDoorState
	}
	if action == "reopen" {
		var other bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM door_reviews WHERE door_key = $1 AND status = 'open')`, key).Scan(&other); err != nil {
			return err
		}
		if other {
			return errors.New("esa puerta ya tiene otra fila abierta en la cola")
		}
		_, err = tx.Exec(ctx, `UPDATE door_reviews SET status = 'open', decided_by = NULL, decided_at = NULL, note = $2 WHERE id = $1`, id, note)
	} else {
		_, err = tx.Exec(ctx, `UPDATE door_reviews SET status = $2, decided_by = $3, decided_at = now(), note = $4 WHERE id = $1`, id, status, actor, note)
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO decision_events (actor, action, before, after)
		VALUES ($1, $2, $3, (SELECT to_jsonb(d) - 'location' FROM door_reviews d WHERE id = $4))`,
		actor, "door:"+action, before, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// doorRoutes registra las rutas de la cola de puertas.
func (s *Server) doorRoutes(mux *http.ServeMux) {
	mux.Handle("GET /admin/api/doors", s.auth(http.HandlerFunc(s.listDoors)))
	mux.Handle("POST /admin/api/doors/import", s.auth(http.HandlerFunc(s.importDoors)))
	mux.Handle("POST /admin/api/doors/{id}/decide", s.auth(http.HandlerFunc(s.decideDoor)))
}

func (s *Server) listDoors(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	status := q.Get("status")
	if status == "" {
		status = "open"
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 1000 {
		limit = 300
	}
	doors, err := s.store.ListDoors(r.Context(), status, q.Get("ubigeo"), limit)
	if err == nil {
		var districts []DoorDistrict
		if districts, err = s.store.DoorDistricts(r.Context()); err == nil {
			if doors == nil {
				doors = []Door{}
			}
			writeJSON(w, http.StatusOK, map[string]any{"doors": doors, "districts": districts})
			return
		}
	}
	s.logger.Error("cola de puertas", "error", err)
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "no se pudo leer la cola de puertas (¿falta migrations/0008?)"})
}

// importDoors carga el CSV de cmd/snapshotbuild -cola-puertas. Solo revisores y
// administradores: reemplaza las puertas abiertas de los distritos del archivo. Las calles que el
// snapshot del admin no tiene se omiten, porque no se podrían mostrar.
func (s *Server) importDoors(w http.ResponseWriter, r *http.Request) {
	op := operatorOf(r)
	if op.Role != "revisor" && op.Role != "administrador" {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "solo un revisor o un administrador puede cargar la cola de puertas"})
		return
	}
	all, err := snapbuild.ReadPendingDoors(http.MaxBytesReader(w, r.Body, 32<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	doors := all[:0]
	missing := 0
	for _, d := range all {
		if st, ok := s.resolver.Detail(d.StreetID, nil, nil); !ok || st.Ubigeo != d.Ubigeo {
			missing++
			continue
		}
		doors = append(doors, d)
	}
	st, err := s.store.ImportDoors(r.Context(), doors, op.Name)
	if err != nil {
		s.logger.Error("cola de puertas", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "no se pudo cargar la cola de puertas (¿falta migrations/0008?)"})
		return
	}
	st["total"], st["calle_fuera_del_snapshot"] = len(all), missing
	s.logger.Info("cola de puertas cargada", "operador", op.Name, "total", len(all), "nuevas", st["nuevas"], "retiradas", st["retiradas"])
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) decideDoor(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "id inválido"})
		return
	}
	var body struct {
		Action string `json:"action"`
		Note   string `json:"note"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "JSON inválido"})
		return
	}
	op := operatorOf(r)
	err = s.store.DecideDoor(r.Context(), id, op.Name, body.Action, body.Note)
	switch {
	case errors.Is(err, ErrDoorState):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.Is(err, pgx.ErrNoRows):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no existe"})
	case err != nil:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	default:
		s.logger.Info("puerta decidida", "puerta", id, "operador", op.Name, "accion", body.Action)
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	}
}
