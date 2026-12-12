package control

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"addrsvc/internal/accuracy"
	"addrsvc/internal/geo"
	"addrsvc/internal/golden"
	"addrsvc/internal/snapbuild"
)

// SaveAccuracyRun guarda una medición (migrations/0007): solo cifras por distrito.
func (s *Store) SaveAccuracyRun(ctx context.Context, run *accuracy.Run, actor string) (int64, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	o := run.Overall
	var id int64
	err = tx.QueryRow(ctx, `
		INSERT INTO accuracy_runs (created_by, snapshot_version, method, truth, rows_measured, auto, auto_ok, aa, aa_ok, review)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING id`,
		actor, run.Snapshot, run.Method, run.Truth, o.Rows, o.Auto, o.AutoOK, o.AA, o.AAOK, o.Review).Scan(&id)
	if err != nil {
		return 0, err
	}
	for code, d := range run.Districts {
		if _, err := tx.Exec(ctx, `
			INSERT INTO accuracy_districts (run_id, ubigeo_code, rows_measured, auto, auto_ok, aa, aa_ok, review)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`, id, code, d.Rows, d.Auto, d.AutoOK, d.AA, d.AAOK, d.Review); err != nil {
			return 0, err
		}
	}
	return id, tx.Commit(ctx)
}

// AccuracyRun es una medición guardada.
type AccuracyRun struct {
	ID        int64                     `json:"id"`
	CreatedAt time.Time                 `json:"created_at"`
	CreatedBy string                    `json:"created_by"`
	Snapshot  string                    `json:"snapshot_version"`
	Method    string                    `json:"method"`
	Truth     string                    `json:"truth"`
	Overall   accuracy.Stats            `json:"overall"`
	Districts map[string]accuracy.Stats `json:"districts"`
}

// AccuracyRuns devuelve las últimas mediciones, de la más reciente a la más antigua.
func (s *Store) AccuracyRuns(ctx context.Context, limit int) ([]AccuracyRun, error) {
	rows, err := s.db.Query(ctx, `
		SELECT id, created_at, created_by, snapshot_version, method, truth, rows_measured, auto, auto_ok, aa, aa_ok, review
		FROM accuracy_runs ORDER BY id DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	var out []AccuracyRun
	byID := map[int64]int{}
	for rows.Next() {
		var r AccuracyRun
		o := &r.Overall
		if err := rows.Scan(&r.ID, &r.CreatedAt, &r.CreatedBy, &r.Snapshot, &r.Method, &r.Truth, &o.Rows, &o.Auto, &o.AutoOK, &o.AA, &o.AAOK, &o.Review); err != nil {
			rows.Close()
			return nil, err
		}
		o.Name = "Total"
		r.Districts = map[string]accuracy.Stats{}
		byID[r.ID] = len(out)
		out = append(out, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(out) == 0 {
		return out, err
	}
	ids := make([]int64, 0, len(out))
	for _, r := range out {
		ids = append(ids, r.ID)
	}
	drows, err := s.db.Query(ctx, `
		SELECT run_id, ubigeo_code, rows_measured, auto, auto_ok, aa, aa_ok, review
		FROM accuracy_districts WHERE run_id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer drows.Close()
	for drows.Next() {
		var id int64
		var d accuracy.Stats
		if err := drows.Scan(&id, &d.Ubigeo, &d.Rows, &d.Auto, &d.AutoOK, &d.AA, &d.AAOK, &d.Review); err != nil {
			return nil, err
		}
		out[byID[id]].Districts[d.Ubigeo] = d
	}
	return out, drows.Err()
}

// Activity es lo que los operadores cargaron en un distrito desde una fecha, más la
// cola abierta: lo que la próxima medición puede mover.
type Activity struct {
	Pins        int `json:"pins"`         // direcciones verificadas con pin
	Anchors     int `json:"anchors"`      // números de puerta puestos a mano
	Marks       int `json:"marks"`        // cuadras numeradas
	Streets     int `json:"streets"`      // calles trazadas
	OpenTickets int `json:"open_tickets"` // en la cola, sin importar la fecha
}

// ActivitySince cuenta por distrito lo cargado después de since.
func (s *Store) ActivitySince(ctx context.Context, since time.Time) (map[string]*Activity, error) {
	out := map[string]*Activity{}
	get := func(code string) *Activity {
		code = strings.TrimSpace(code)
		if out[code] == nil {
			out[code] = &Activity{}
		}
		return out[code]
	}
	queries := []struct {
		sql string
		put func(a *Activity, n int)
	}{
		{`SELECT coalesce(ca.ubigeo_code,''), count(*) FROM observations o JOIN canonical_addresses ca ON ca.id = o.canonical_address_id
		  WHERE o.method = 'pin_operador' AND o.created_at > $1 GROUP BY 1`, func(a *Activity, n int) { a.Pins += n }},
		{`SELECT st.ubigeo_code, count(*) FROM manual_anchors m JOIN streets st ON st.id = m.street_id
		  WHERE m.deleted_at IS NULL AND m.created_at > $1 GROUP BY 1`, func(a *Activity, n int) { a.Anchors += n }},
		{`SELECT st.ubigeo_code, count(*) FROM block_marks m JOIN streets st ON st.id = m.street_id
		  WHERE m.deleted_at IS NULL AND m.created_at > $1 GROUP BY 1`, func(a *Activity, n int) { a.Marks += n }},
		{`SELECT ubigeo_code, count(*) FROM manual_streets WHERE deleted_at IS NULL AND created_at > $1 GROUP BY 1`,
			func(a *Activity, n int) { a.Streets += n }},
		{`SELECT coalesce(ubigeo_code,''), count(*) FROM review_tickets
		  WHERE status IN ('open','assigned','escalated') AND $1::timestamptz IS NOT NULL GROUP BY 1`,
			func(a *Activity, n int) { a.OpenTickets += n }},
	}
	for _, q := range queries {
		rows, err := s.db.Query(ctx, q.sql, since)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var code string
			var n int
			if err := rows.Scan(&code, &n); err != nil {
				rows.Close()
				return nil, err
			}
			q.put(get(code), n)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	delete(out, "")
	return out, nil
}

// AccuracyConfig habilita "Medir ahora" en el admin: cada medición reconstruye los
// snapshots de la validación cruzada con OSM, el GPS de entrega y la base actual.
type AccuracyConfig struct {
	Env       *accuracy.Env
	Base      snapbuild.Options // con DSN, para que entre lo cargado por operadores
	TruthPath string            // dataset de cmd/gpsimport, en data/private/
	Folds     int
}

type accuracyJob struct {
	mu       sync.Mutex
	cfg      *AccuracyConfig
	running  bool
	fold     int
	started  time.Time
	lastErr  string
	finished time.Time
}

// EnableAccuracyRuns activa las mediciones desde el admin.
func (s *Server) EnableAccuracyRuns(cfg AccuracyConfig) {
	if cfg.Folds == 0 {
		cfg.Folds = 5
	}
	s.accuracy = &accuracyJob{cfg: &cfg}
}

func (s *Server) accuracyRoutes(mux *http.ServeMux) {
	mux.Handle("GET /admin/api/accuracy", s.auth(http.HandlerFunc(s.accuracyView)))
	mux.Handle("GET /admin/api/accuracy/map", s.auth(http.HandlerFunc(s.accuracyMap)))
	mux.Handle("POST /admin/api/accuracy/run", s.auth(http.HandlerFunc(s.accuracyRun)))
}

type jobStatus struct {
	Enabled  bool      `json:"enabled"`
	Running  bool      `json:"running"`
	Fold     int       `json:"fold"`
	Folds    int       `json:"folds"`
	Started  time.Time `json:"started,omitzero"`
	Finished time.Time `json:"finished,omitzero"`
	Error    string    `json:"error,omitempty"`
}

func (s *Server) jobStatus() jobStatus {
	j := s.accuracy
	if j == nil {
		return jobStatus{}
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	return jobStatus{Enabled: true, Running: j.running, Fold: j.fold, Folds: j.cfg.Folds, Started: j.started, Finished: j.finished, Error: j.lastErr}
}

// accuracyView devuelve las mediciones, la actividad desde la última y el estado de
// la medición en curso. El admin lo consulta cada pocos segundos.
func (s *Server) accuracyView(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("runs"))
	if limit <= 0 || limit > 50 {
		limit = 12
	}
	runs, err := s.store.AccuracyRuns(r.Context(), limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	since := time.Time{}
	if len(runs) > 0 {
		since = runs[0].CreatedAt
	}
	act, err := s.store.ActivitySince(r.Context(), since)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	names := map[string]string{}
	for _, run := range runs {
		for code := range run.Districts {
			names[code] = s.districtName(code)
		}
	}
	for code := range act {
		names[code] = s.districtName(code)
	}
	if runs == nil {
		runs = []AccuracyRun{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"runs": runs, "activity": act, "since": since, "names": names,
		"min_rows": accuracy.MinRows, "job": s.jobStatus(),
	})
}

func (s *Server) districtName(code string) string {
	if s.districts != nil {
		if d := s.districts.ByCode(code); d != nil {
			return d.Name
		}
	}
	return code
}

// accuracyMap devuelve los límites de los distritos de Lima simplificados para el
// mapa (unos 50 KB).
func (s *Server) accuracyMap(w http.ResponseWriter, r *http.Request) {
	if s.districts == nil {
		writeJSON(w, http.StatusOK, map[string]any{"districts": []any{}})
		return
	}
	type shape struct {
		Ubigeo string         `json:"ubigeo"`
		Name   string         `json:"name"`
		Rings  [][][2]float64 `json:"rings"`
	}
	var out []shape
	for _, d := range s.districts.All() {
		if !strings.HasPrefix(d.Ubigeo, "1501") {
			continue
		}
		sh := shape{Ubigeo: d.Ubigeo, Name: d.Name}
		for _, ring := range d.Rings {
			sh.Rings = append(sh.Rings, simplify(ring, 0.0004))
		}
		out = append(out, sh)
	}
	w.Header().Set("Cache-Control", "private, max-age=3600")
	writeJSON(w, http.StatusOK, map[string]any{"districts": out})
}

// simplify quita los vértices a menos de tol grados del anterior que se conservó.
func simplify(ring []geo.Point, tol float64) [][2]float64 {
	var out [][2]float64
	for i, p := range ring {
		if i > 0 && i < len(ring)-1 && len(out) > 0 {
			last := out[len(out)-1]
			if math.Hypot(p[0]-last[0], p[1]-last[1]) < tol {
				continue
			}
		}
		out = append(out, [2]float64{math.Round(p[0]*1e5) / 1e5, math.Round(p[1]*1e5) / 1e5})
	}
	return out
}

// accuracyRun lanza una medición en segundo plano. Solo revisores y administradores:
// reconstruye 5 snapshots y tarda alrededor de un minuto.
func (s *Server) accuracyRun(w http.ResponseWriter, r *http.Request) {
	op := operatorOf(r)
	if op.Role != "revisor" && op.Role != "administrador" {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "solo un revisor o un administrador puede lanzar una medición"})
		return
	}
	j := s.accuracy
	if j == nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "las mediciones no están habilitadas en este servidor (falta -truth)"})
		return
	}
	j.mu.Lock()
	if j.running {
		j.mu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]string{"error": "ya hay una medición en curso"})
		return
	}
	j.running, j.fold, j.started, j.lastErr = true, 0, time.Now(), ""
	j.mu.Unlock()

	go func() {
		err := s.runAccuracy(op.Name)
		j.mu.Lock()
		j.running, j.finished = false, time.Now()
		if err != nil {
			j.lastErr = err.Error()
		}
		j.mu.Unlock()
		if err != nil {
			s.logger.Error("medición de acierto fallida", "error", err)
		}
	}()
	writeJSON(w, http.StatusAccepted, s.jobStatus())
}

func (s *Server) runAccuracy(actor string) error {
	j := s.accuracy
	truth, err := golden.ReadFile(j.cfg.TruthPath)
	if err != nil {
		return fmt.Errorf("verdad: %w", err)
	}
	run, err := accuracy.CrossValidate(j.cfg.Env, j.cfg.Base, truth, j.cfg.TruthPath, j.cfg.Folds, func(f int) {
		j.mu.Lock()
		j.fold = f + 1
		j.mu.Unlock()
	})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	id, err := s.store.SaveAccuracyRun(ctx, run, actor)
	if err == nil {
		s.logger.Info("medición de acierto guardada", "id", id, "acierto", run.Overall.Accuracy(), "sin_revision", run.Overall.Coverage())
	}
	return err
}
