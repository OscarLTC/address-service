// Package control implementa el plano de control: la cola de revisión manual sobre
// PostgreSQL + PostGIS. Cada decisión de un operador queda como una observación
// inmutable (pin_operador) y un evento de auditoría con el antes y el después.
package control

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"addrsvc/internal/geo"
	"addrsvc/internal/resolver"
	"addrsvc/internal/snapshot"
	"addrsvc/internal/txt"
)

// Umbrales de las alertas al guardar un pin (docs/plan.md, F3).
const (
	pinFarFromStreet = 100.0 // metros
	// pinFarFromNumber es la distancia entre el pin y donde los números vecinos de la
	// calle ubican el suyo. Contra el GPS oro, la interpolación queda a 43 m o menos
	// en el p90: a más de 150 m el pin o el número probablemente están mal.
	pinFarFromNumber = 150.0
)

// Store accede a la base del plano de control.
type Store struct {
	db *pgxpool.Pool
}

// NewStore abre un pool de conexiones.
func NewStore(ctx context.Context, dsn string) (*Store, error) {
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, err
	}
	if err := db.Ping(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

// SnapshotVersion devuelve la versión de snapshot cargada en la base (cmd/dbload).
func (s *Store) SnapshotVersion(ctx context.Context) (string, error) {
	var v *string
	err := s.db.QueryRow(ctx, `SELECT max(snapshot_version) FROM coverage_zones`).Scan(&v)
	if v == nil {
		return "", err
	}
	return *v, err
}

// Close cierra el pool.
func (s *Store) Close() { s.db.Close() }

// NewTicket es una dirección que el resolver mandó a revisión.
type NewTicket struct {
	AddressKey string
	Ubigeo     string
	Raw        any // entrada original
	Parse      any // resultado del normalizador
	Candidates any // calles candidatas del resolver
	Source     string
}

// UpsertTicket crea el ticket o, si ya hay uno abierto para la misma dirección, suma
// una ocurrencia y sube su prioridad. Devuelve el id y si fue nuevo.
func (s *Store) UpsertTicket(ctx context.Context, t NewTicket) (int64, bool, error) {
	raw, _ := json.Marshal(t.Raw)
	parse, _ := json.Marshal(t.Parse)
	cands, _ := json.Marshal(t.Candidates)
	var ubigeo any
	if t.Ubigeo != "" {
		ubigeo = t.Ubigeo
	}
	var id int64
	var inserted bool
	err := s.db.QueryRow(ctx, `
		INSERT INTO review_tickets (raw_input, parse, candidates, priority, ubigeo_code, address_key, source)
		VALUES ($1, $2, $3, 1, $4, $5, $6)
		ON CONFLICT (address_key) WHERE status IN ('open','assigned','escalated')
		DO UPDATE SET occurrences = review_tickets.occurrences + 1, priority = review_tickets.priority + 1
		RETURNING id, (xmax = 0)`, raw, parse, cands, ubigeo, t.AddressKey, t.Source).Scan(&id, &inserted)
	return id, inserted, err
}

// TicketSummary es una fila de la cola.
type TicketSummary struct {
	ID          int64     `json:"id"`
	Status      string    `json:"status"`
	Priority    int       `json:"priority"`
	Occurrences int       `json:"occurrences"`
	Address     string    `json:"address"`
	Normalized  string    `json:"normalized"`
	Ubigeo      string    `json:"ubigeo"`
	District    string    `json:"district"`
	Reason      string    `json:"reason"`
	CreatedAt   time.Time `json:"created_at"`
	// StreetOccurrences suma las ocurrencias de los tickets de la cola que comparten
	// la primera calle candidata: es lo que rinde un pin en esa calle.
	StreetOccurrences int `json:"street_occurrences"`
}

// Órdenes de la cola.
const (
	SortFrequency = "frequency" // por frecuencia de la dirección y antigüedad
	SortYield     = "yield"     // por rendimiento: primero las calles con más pedidos en cola
)

// ListTickets devuelve la cola. Con SortYield agrupa los tickets por su primera
// calle candidata y pone primero las calles que más ocurrencias suman: un pin en
// una de ellas ayuda a ubicar a las demás.
func (s *Store) ListTickets(ctx context.Context, status, sortBy string, limit int) ([]TicketSummary, error) {
	order := "priority DESC, created_at"
	if sortBy == SortYield {
		order = "street_occurrences DESC, street_id NULLS LAST, priority DESC, created_at"
	}
	rows, err := s.db.Query(ctx, `
		WITH q AS (
			SELECT t.id, t.status, t.priority, t.occurrences, coalesce(t.raw_input->>'address','') AS address,
			       coalesce(t.parse->>'normalized','') AS normalized, coalesce(t.ubigeo_code,'') AS ubigeo,
			       coalesce(u.district,'') AS district, coalesce(t.candidates->>'reason','') AS reason, t.created_at,
			       t.candidates->'candidates'->0->>'street_id' AS street_id
			FROM review_tickets t LEFT JOIN ubigeos u ON u.code = t.ubigeo_code
			WHERE t.status = $1
		)
		SELECT id, status, priority, occurrences, address, normalized, ubigeo, district, reason, created_at,
		       (CASE WHEN street_id IS NULL THEN occurrences ELSE sum(occurrences) OVER (PARTITION BY street_id) END)::int AS street_occurrences
		FROM q
		ORDER BY `+order+`
		LIMIT $2`, status, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (TicketSummary, error) {
		var t TicketSummary
		err := r.Scan(&t.ID, &t.Status, &t.Priority, &t.Occurrences, &t.Address, &t.Normalized, &t.Ubigeo, &t.District, &t.Reason, &t.CreatedAt, &t.StreetOccurrences)
		return t, err
	})
}

// StreetPins devuelve, por calle, los pines de operadores con número de puerta: el
// último de cada dirección. Sirven como anclas antes de que entren al snapshot.
func (s *Store) StreetPins(ctx context.Context, streetIDs []int64) (map[int64][]snapshot.Anchor, error) {
	out := map[int64][]snapshot.Anchor{}
	if len(streetIDs) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, `
		SELECT DISTINCT ON (ca.id) ca.street_id, ca.house_number, ST_X(o.location), ST_Y(o.location), o.id
		FROM canonical_addresses ca JOIN observations o ON o.canonical_address_id = ca.id
		WHERE ca.street_id = ANY($1) AND o.method = 'pin_operador' AND ca.house_number IS NOT NULL
		ORDER BY ca.id, o.created_at DESC`, streetIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var streetID, obsID int64
		var number string
		var lng, lat float64
		if err := rows.Scan(&streetID, &number, &lng, &lat, &obsID); err != nil {
			return nil, err
		}
		n, err := strconv.Atoi(strings.TrimRightFunc(number, func(r rune) bool { return r < '0' || r > '9' }))
		if err != nil {
			continue
		}
		out[streetID] = append(out[streetID], snapshot.Anchor{Number: n, Point: geo.Point{lng, lat}, Ref: fmt.Sprintf("obs:%d", obsID)})
	}
	return out, rows.Err()
}

// TicketDetail es un ticket con la geometría que necesita el mapa.
type TicketDetail struct {
	ID          int64           `json:"id"`
	Status      string          `json:"status"`
	Priority    int             `json:"priority"`
	Occurrences int             `json:"occurrences"`
	Ubigeo      string          `json:"ubigeo"`
	District    string          `json:"district"`
	Raw         json.RawMessage `json:"raw_input"`
	Parse       json.RawMessage `json:"parse"`
	Candidates  json.RawMessage `json:"candidates"`
	Resolution  json.RawMessage `json:"resolution,omitempty"`
	// DistrictGeoJSON es el polígono del distrito; StreetsGeoJSON, las calles
	// candidatas como FeatureCollection (propiedad street_id).
	DistrictGeoJSON json.RawMessage `json:"district_geojson,omitempty"`
	StreetsGeoJSON  json.RawMessage `json:"streets_geojson,omitempty"`
	// Suggestions es la ubicación estimada del número en cada calle candidata,
	// calculada al abrir el ticket con los pines guardados hasta ese momento.
	Suggestions []resolver.Suggestion `json:"suggestions,omitempty"`
}

// GetTicket devuelve un ticket con su geometría.
func (s *Store) GetTicket(ctx context.Context, id int64) (*TicketDetail, error) {
	var t TicketDetail
	err := s.db.QueryRow(ctx, `
		SELECT t.id, t.status, t.priority, t.occurrences, coalesce(t.ubigeo_code,''), coalesce(u.district,''),
		       t.raw_input, t.parse, coalesce(t.candidates,'null'), t.resolution, ST_AsGeoJSON(u.polygon, 6)::json
		FROM review_tickets t LEFT JOIN ubigeos u ON u.code = t.ubigeo_code
		WHERE t.id = $1`, id).Scan(&t.ID, &t.Status, &t.Priority, &t.Occurrences, &t.Ubigeo, &t.District,
		&t.Raw, &t.Parse, &t.Candidates, &t.Resolution, &t.DistrictGeoJSON)
	if err != nil {
		return nil, err
	}
	var cands struct {
		Candidates []struct {
			StreetID int64 `json:"street_id"`
		} `json:"candidates"`
	}
	_ = json.Unmarshal(t.Candidates, &cands)
	ids := []int64{}
	for _, c := range cands.Candidates {
		ids = append(ids, c.StreetID)
	}
	err = s.db.QueryRow(ctx, `
		SELECT json_build_object('type','FeatureCollection','features', coalesce(json_agg(json_build_object(
			'type','Feature','properties', json_build_object('street_id', st.id, 'name', trim(st.street_type||' '||st.canonical_name)),
			'geometry', ST_AsGeoJSON(sg.geom, 6)::json)), '[]'::json))
		FROM streets st JOIN street_segments sg ON sg.street_id = st.id
		WHERE st.id = ANY($1)`, ids).Scan(&t.StreetsGeoJSON)
	return &t, err
}

// ResolvedTickets devuelve los tickets cerrados con su decisión, para exportar.
func (s *Store) ResolvedTickets(ctx context.Context) ([][]string, error) {
	rows, err := s.db.Query(ctx, `
		SELECT t.id::text, coalesce(t.raw_input->>'external_id',''), coalesce(t.raw_input->>'address',''),
		       coalesce(t.raw_input->>'district',''), t.status,
		       coalesce(t.resolution->>'lat',''), coalesce(t.resolution->>'lng',''), coalesce(t.resolution->>'street_id',''),
		       coalesce(t.assigned_to,''), coalesce(to_char(t.resolved_at, 'YYYY-MM-DD"T"HH24:MI:SS'),''), coalesce(t.resolution->>'note','')
		FROM review_tickets t WHERE t.status IN ('resolved','unresolvable') ORDER BY t.resolved_at`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) ([]string, error) {
		v := make([]string, 11)
		ptrs := make([]any, 11)
		for i := range v {
			ptrs[i] = &v[i]
		}
		return v, r.Scan(ptrs...)
	})
}

// Resolution es lo que decide un operador sobre un ticket.
type Resolution struct {
	Action   string   `json:"action"` // pin | unresolvable | escalate
	Lat      *float64 `json:"lat,omitempty"`
	Lng      *float64 `json:"lng,omitempty"`
	StreetID *int64   `json:"street_id,omitempty"`
	Note     string   `json:"note,omitempty"`
	// Confirm acepta guardar a pesar de las alertas.
	Confirm bool `json:"confirm,omitempty"`
	// Warnings son las alertas que se calculan con el resolver y no con la base;
	// se suman a las de Resolve.
	Warnings []string `json:"-"`
}

// TicketNumber devuelve el número de puerta parseado de un ticket, o "" si no tiene.
func (s *Store) TicketNumber(ctx context.Context, id int64) (string, error) {
	var n string
	err := s.db.QueryRow(ctx, `SELECT coalesce(parse->'components'->>'number','') FROM review_tickets WHERE id = $1`, id).Scan(&n)
	return n, err
}

// ErrWarnings indica que el pin tiene alertas y no se confirmó.
type ErrWarnings struct{ Warnings []string }

func (e *ErrWarnings) Error() string { return fmt.Sprintf("alertas sin confirmar: %v", e.Warnings) }

// ErrClosed indica que el ticket ya no está abierto.
var ErrClosed = errors.New("el ticket ya está cerrado")

// Resolve aplica la decisión de un operador en una transacción: valida, guarda la
// observación (si hay pin), la auditoría y el nuevo estado del ticket.
func (s *Store) Resolve(ctx context.Context, id int64, actor string, r Resolution) ([]string, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	var status, ubigeo, key string
	var before, parse json.RawMessage
	err = tx.QueryRow(ctx, `
		SELECT status, coalesce(ubigeo_code,''), coalesce(address_key,''), to_jsonb(t), parse
		FROM review_tickets t WHERE id = $1 FOR UPDATE`, id).Scan(&status, &ubigeo, &key, &before, &parse)
	if err != nil {
		return nil, err
	}
	if status == "resolved" || status == "unresolvable" {
		return nil, ErrClosed
	}

	var warnings []string
	newStatus := ""
	switch r.Action {
	case "pin":
		if r.Lat == nil || r.Lng == nil {
			return nil, errors.New("el pin necesita lat y lng")
		}
		warnings = append(warnings, r.Warnings...)
		if ubigeo != "" {
			var inside bool
			if err := tx.QueryRow(ctx, `SELECT coalesce(ST_Contains(polygon, ST_SetSRID(ST_MakePoint($2,$3),4326)), true)
				FROM ubigeos WHERE code = $1`, ubigeo, *r.Lng, *r.Lat).Scan(&inside); err != nil {
				return nil, err
			}
			if !inside {
				warnings = append(warnings, "PIN_OUTSIDE_DISTRICT")
			}
		}
		if r.StreetID != nil {
			var exists bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM streets WHERE id = $1)`, *r.StreetID).Scan(&exists); err != nil {
				return nil, err
			}
			if !exists {
				return nil, fmt.Errorf("la calle %d no existe en la base: ¿el snapshot del admin coincide con el cargado por dbload?", *r.StreetID)
			}
			var d float64
			if err := tx.QueryRow(ctx, `SELECT coalesce(min(ST_Distance(geom::geography, ST_SetSRID(ST_MakePoint($2,$3),4326)::geography)), 1e9)
				FROM street_segments WHERE street_id = $1`, *r.StreetID, *r.Lng, *r.Lat).Scan(&d); err != nil {
				return nil, err
			}
			if d > pinFarFromStreet {
				warnings = append(warnings, fmt.Sprintf("PIN_FAR_FROM_STREET (%.0f m)", d))
			}
		}
		if len(warnings) > 0 && !r.Confirm {
			return warnings, &ErrWarnings{warnings}
		}
		var p struct {
			Normalized string `json:"normalized"`
			Version    string `json:"normalizer_version"`
			Components struct {
				StreetName   string `json:"street_name"`
				Number       string `json:"number"`
				Block        string `json:"block"`
				Lot          string `json:"lot"`
				Urbanization string `json:"urbanization"`
			} `json:"components"`
		}
		_ = json.Unmarshal(parse, &p)
		sum := sha256.Sum256([]byte(key))
		var ubi any
		if ubigeo != "" {
			ubi = ubigeo
		}
		var addrID int64
		if err := tx.QueryRow(ctx, `
			INSERT INTO canonical_addresses (address_hash, street_id, ubigeo_code, house_number, block, lot, urbanization, normalized_address, normalizer_version)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
			ON CONFLICT (address_hash, normalizer_version) DO UPDATE SET street_id = coalesce(EXCLUDED.street_id, canonical_addresses.street_id)
			RETURNING id`, hex.EncodeToString(sum[:]), r.StreetID, ubi, nullable(p.Components.Number), nullable(p.Components.Block),
			nullable(p.Components.Lot), nullable(p.Components.Urbanization), p.Normalized, p.Version).Scan(&addrID); err != nil {
			return nil, err
		}
		// Si el nombre escrito no es el canónico de la calle elegida, queda como alias
		// candidato; se promueve con confirmaciones de operadores distintos.
		if r.StreetID != nil && p.Components.StreetName != "" {
			if _, err := tx.Exec(ctx, `
				INSERT INTO street_aliases (street_id, alias, normalized_alias, source, status, created_by, ubigeo_code)
				SELECT s.id, $2, $3, 'operador', 'candidate', $4, s.ubigeo_code FROM streets s
				WHERE s.id = $1 AND s.normalized_name <> $3`,
				*r.StreetID, p.Components.StreetName, txt.Key(p.Components.StreetName), actor); err != nil {
				return nil, err
			}
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO observations (canonical_address_id, location, method, source_quality, author, source_ref)
			VALUES ($1, ST_SetSRID(ST_MakePoint($2,$3),4326), 'pin_operador', 'oro', $4, $5)`,
			addrID, *r.Lng, *r.Lat, actor, fmt.Sprintf("ticket:%d", id)); err != nil {
			return nil, err
		}
		newStatus = "resolved"
	case "unresolvable":
		if r.Note == "" {
			return nil, errors.New("marcar como irresoluble requiere un motivo")
		}
		newStatus = "unresolvable"
	case "escalate":
		newStatus = "escalated"
	default:
		return nil, fmt.Errorf("acción desconocida %q", r.Action)
	}

	resolution, _ := json.Marshal(map[string]any{"action": r.Action, "lat": r.Lat, "lng": r.Lng, "street_id": r.StreetID,
		"note": r.Note, "warnings": warnings, "actor": actor})
	if _, err := tx.Exec(ctx, `UPDATE review_tickets SET status = $2, resolution = $3, assigned_to = $4,
		resolved_at = CASE WHEN $2 IN ('resolved','unresolvable') THEN now() END WHERE id = $1`,
		id, newStatus, resolution, actor); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO decision_events (ticket_id, actor, action, before, after)
		VALUES ($1, $2, $3, $4, (SELECT to_jsonb(t) FROM review_tickets t WHERE id = $1))`,
		id, actor, r.Action, before); err != nil {
		return nil, err
	}
	return warnings, tx.Commit(ctx)
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}
