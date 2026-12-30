package control

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"addrsvc/internal/geo"
	"addrsvc/internal/normalizer"
	"addrsvc/internal/resolver"
)

//go:embed ui
var uiFiles embed.FS

// Operator es una persona autenticada en el admin.
type Operator struct {
	Name string `json:"name"`
	Role string `json:"role"` // operador | revisor | administrador
}

// Server expone la API y la pantalla del admin.
type Server struct {
	store    *Store
	resolver *resolver.Resolver
	tokens   map[string]Operator // sha256(token) -> operador
	logger   *slog.Logger
	// districts da nombres y límites a la vista de acierto (opcional).
	districts *geo.Districts
	accuracy  *accuracyJob
}

// SetDistricts da al admin los límites distritales para la vista de acierto.
func (s *Server) SetDistricts(d *geo.Districts) { s.districts = d }

// NewServer crea el servidor del admin.
func NewServer(store *Store, res *resolver.Resolver, tokenHashes map[string]Operator, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	return &Server{store: store, resolver: res, tokens: tokenHashes, logger: logger}
}

type ctxOperator struct{}

// Handler devuelve las rutas del admin.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	ui, _ := fs.Sub(uiFiles, "ui")
	mux.Handle("GET /admin/", http.StripPrefix("/admin/", http.FileServer(http.FS(ui))))
	mux.Handle("GET /admin/api/me", s.auth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, operatorOf(r))
	})))
	mux.Handle("POST /admin/api/import", s.auth(http.HandlerFunc(s.importCSV)))
	mux.Handle("GET /admin/api/tickets", s.auth(http.HandlerFunc(s.listTickets)))
	mux.Handle("GET /admin/api/export/verified.csv", s.auth(http.HandlerFunc(s.exportVerified)))
	mux.Handle("GET /admin/api/tickets/{id}", s.auth(http.HandlerFunc(s.getTicket)))
	mux.Handle("POST /admin/api/tickets/{id}/resolve", s.auth(http.HandlerFunc(s.resolve)))
	s.editorRoutes(mux)
	s.doorRoutes(mux)
	s.accuracyRoutes(mux)
	return mux
}

func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sum := sha256.Sum256([]byte(r.Header.Get("X-Admin-Token")))
		op, ok := s.tokens[hex.EncodeToString(sum[:])]
		if !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "token de operador inválido"})
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxOperator{}, op)))
	})
}

func operatorOf(r *http.Request) Operator {
	op, _ := r.Context().Value(ctxOperator{}).(Operator)
	return op
}

// auditThreshold es, por nivel de precisión, la distancia a la coordenada de
// referencia desde la que una respuesta aceptada cuenta como error (cmd/geoeval).
var auditThreshold = map[string]float64{
	resolver.AddressPoint: 50, resolver.SegmentInterpolated: 50, resolver.Street: 150, resolver.Zone: 300,
}

// importCSV resuelve un CSV de direcciones y manda a la cola las que quedan en
// revisión. Columnas reconocidas: external_id (o id), address (o direccion o
// raw_address), number (o numero), reference, district (o distrito o
// district_field), province, department, ubigeo.
//
// Si el CSV trae una coordenada de referencia (lat y lng, o lat_verified y
// lng_verified, como el dataset de GPS de cmd/gpsimport) es una auditoría: a la
// cola van solo los AUTO_ACCEPT que quedan fuera del umbral de su precisión, con
// el punto de referencia para compararlo en el mapa. Las filas de la partición test
// se omiten: un pin sobre ellas entraría al snapshot y contaminaría la medición.
func (s *Server) importCSV(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 32<<20)
	cr := csv.NewReader(r.Body)
	cr.FieldsPerRecord = -1
	head, err := cr.Read()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "CSV inválido"})
		return
	}
	col := map[string]int{}
	for i, h := range head {
		col[strings.ToLower(strings.TrimSpace(h))] = i
	}
	pick := func(rec []string, names ...string) string {
		for _, n := range names {
			if i, ok := col[n]; ok && i < len(rec) {
				return strings.TrimSpace(rec[i])
			}
		}
		return ""
	}
	has := func(names ...string) bool {
		for _, n := range names {
			if _, ok := col[n]; ok {
				return true
			}
		}
		return false
	}
	if !has("address", "direccion", "raw_address") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "falta la columna address (o direccion)"})
		return
	}
	audit := has("lat", "lat_verified") && has("lng", "lng_verified")
	op := operatorOf(r)
	stats := map[string]int{}
	// Con ?format=csv se devuelve cada fila con su resultado: reemplaza el proceso
	// manual de completar coordenadas en un archivo.
	var out *csv.Writer
	if r.URL.Query().Get("format") == "csv" {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="resultado.csv"`)
		out = csv.NewWriter(w)
		_ = out.Write([]string{"external_id", "address", "district", "status", "decision", "precision_level",
			"lat", "lng", "ubigeo", "canonical_address", "ticket_id", "flags"})
	}
	for {
		rec, err := cr.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "CSV inválido: " + err.Error()})
			return
		}
		req := normalizer.Request{
			Address: pick(rec, "address", "direccion", "raw_address"), Number: pick(rec, "number", "numero"),
			Reference: pick(rec, "reference", "referencia"), District: pick(rec, "district", "distrito", "district_field"),
			Province: pick(rec, "province", "provincia", "province_field"), Department: pick(rec, "department", "departamento", "department_field"),
			Ubigeo: pick(rec, "ubigeo"),
		}
		externalID := pick(rec, "external_id", "id")
		if audit && pick(rec, "split") == "test" {
			stats["omitidas_test"]++
			continue
		}
		stats["total"]++
		res := s.resolver.Geocode(req)
		stats[res.Decision]++
		cands := map[string]any{"reason": reasonOf(res), "candidates": res.Candidates, "suggested": res.Location, "precision": res.PrecisionLevel, "flags": res.Flags}
		if audit {
			lat, err1 := strconv.ParseFloat(pick(rec, "lat", "lat_verified"), 64)
			lng, err2 := strconv.ParseFloat(pick(rec, "lng", "lng_verified"), 64)
			limit, judged := auditThreshold[res.PrecisionLevel]
			if err1 != nil || err2 != nil || res.Decision != resolver.AutoAccept || res.Location == nil || !judged {
				writeRow(out, externalID, req, res, 0)
				continue
			}
			d := resolver.Distance(geo.Point{lng, lat}, geo.Point{res.Location.Lng, res.Location.Lat})
			if d <= limit {
				stats["auditoria_ok"]++
				writeRow(out, externalID, req, res, 0)
				continue
			}
			stats["auditoria_error"]++
			cands["reason"] = "REFERENCE_DISAGREES"
			cands["reference"] = map[string]any{"lat": lat, "lng": lng, "distance_m": math.Round(d),
				"method": pick(rec, "verification_method"), "decision": res.Decision}
		} else if res.Decision != resolver.Review {
			writeRow(out, externalID, req, res, 0)
			continue
		}
		key := res.Normalized.MatchKey + "|" + res.Ubigeo
		if res.Ubigeo == "" {
			key += strings.ToUpper(req.District)
		}
		ticketID, created, err := s.store.UpsertTicket(r.Context(), NewTicket{
			AddressKey: key, Ubigeo: res.Ubigeo,
			Raw:        map[string]any{"external_id": externalID, "address": req.Address, "number": req.Number, "reference": req.Reference, "district": req.District, "province": req.Province, "ubigeo": req.Ubigeo},
			Parse:      res.Normalized,
			Candidates: cands,
			Source:     "import:" + op.Name,
		})
		if err != nil {
			s.logger.Error("ticket", "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "no se pudo crear el ticket"})
			return
		}
		if created {
			stats["tickets_nuevos"]++
		} else {
			stats["tickets_repetidos"]++
		}
		writeRow(out, externalID, req, res, ticketID)
	}
	s.logger.Info("importación", "operador", op.Name, "total", stats["total"], "revision", stats[resolver.Review])
	if out != nil {
		out.Flush()
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

func writeRow(out *csv.Writer, externalID string, req normalizer.Request, res resolver.Result, ticket int64) {
	if out == nil {
		return
	}
	lat, lng := "", ""
	// Solo se entrega coordenada de lo resuelto: lo que va a revisión no lleva una
	// coordenada dudosa.
	if res.Location != nil && res.Status == "RESOLVED" {
		lat, lng = strconv.FormatFloat(res.Location.Lat, 'f', 6, 64), strconv.FormatFloat(res.Location.Lng, 'f', 6, 64)
	}
	t := ""
	if ticket > 0 {
		t = strconv.FormatInt(ticket, 10)
	}
	_ = out.Write([]string{externalID, req.Address, req.District, res.Status, res.Decision, res.PrecisionLevel,
		lat, lng, res.Ubigeo, res.Canonical, t, strings.Join(res.Flags, " ")})
}

// exportVerified descarga los tickets resueltos con su coordenada verificada.
func (s *Server) exportVerified(w http.ResponseWriter, r *http.Request) {
	rows, err := s.store.ResolvedTickets(r.Context())
	if err != nil {
		s.logger.Error("exportación", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "no se pudo exportar"})
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="verificadas.csv"`)
	out := csv.NewWriter(w)
	_ = out.Write([]string{"ticket_id", "external_id", "address", "district", "status", "lat", "lng", "street_id", "resolved_by", "resolved_at", "note"})
	for _, row := range rows {
		_ = out.Write(row)
	}
	out.Flush()
}

func reasonOf(r resolver.Result) string {
	if r.Reason != "" {
		return r.Reason
	}
	for _, f := range r.Flags {
		switch f {
		case "AMBIGUOUS_STREET", "LONG_STREET_WITHOUT_ANCHOR", "DISTRICT_CONFLICT", "STREET_NOT_FOUND", "AMBIGUOUS_LIMA", "DUPLICATED_TEXT":
			return f
		}
	}
	return "REVIEW"
}

func (s *Server) listTickets(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get("status")
	if status == "" {
		status = "open"
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	sortBy := r.URL.Query().Get("sort")
	if sortBy != SortFrequency {
		sortBy = SortYield
	}
	ts, err := s.store.ListTickets(r.Context(), status, sortBy, limit)
	if err != nil {
		s.logger.Error("cola", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "no se pudo leer la cola"})
		return
	}
	writeJSON(w, http.StatusOK, ts)
}

func (s *Server) getTicket(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "id inválido"})
		return
	}
	t, err := s.store.GetTicket(r.Context(), id)
	if errors.Is(err, pgx.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no existe"})
		return
	}
	if err != nil {
		s.logger.Error("ticket", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "no se pudo leer el ticket"})
		return
	}
	if err := s.suggest(r.Context(), t); err != nil {
		// Sin sugerencias el ticket igual se puede resolver a mano.
		s.logger.Error("sugerencias", "ticket", id, "error", err)
	}
	writeJSON(w, http.StatusOK, t)
}

// suggest calcula dónde cae el número del ticket en cada calle candidata, sumando
// los pines de operadores y las ediciones manuales guardados en esas calles desde el
// último snapshot.
func (s *Server) suggest(ctx context.Context, t *TicketDetail) error {
	var parse struct {
		Components struct {
			Number string `json:"number"`
		} `json:"components"`
	}
	var cands struct {
		Candidates []struct {
			StreetID int64 `json:"street_id"`
		} `json:"candidates"`
	}
	_ = json.Unmarshal(t.Parse, &parse)
	_ = json.Unmarshal(t.Candidates, &cands)
	ids := make([]int64, 0, len(cands.Candidates))
	for _, c := range cands.Candidates {
		ids = append(ids, c.StreetID)
	}
	edits, err := s.store.Edits(ctx, ids)
	for _, id := range ids {
		e := edits[id]
		if e == nil {
			e = &StreetEdits{}
		}
		if sg, ok := s.resolver.Suggest(int(id), parse.Components.Number, e.Anchors, e.Marks); ok {
			t.Suggestions = append(t.Suggestions, sg)
		}
	}
	return err
}

func (s *Server) resolve(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "id inválido"})
		return
	}
	var res Resolution
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&res); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "JSON inválido"})
		return
	}
	op := operatorOf(r)
	if err := s.checkNumber(r.Context(), id, &res); err != nil {
		// Sin esta alerta el pin igual se valida contra la base.
		s.logger.Error("alerta de número", "ticket", id, "error", err)
	}
	warnings, err := s.store.Resolve(r.Context(), id, op.Name, res)
	var werr *ErrWarnings
	switch {
	case errors.As(err, &werr):
		writeJSON(w, http.StatusConflict, map[string]any{"error": "el pin tiene alertas: confirma para guardar", "warnings": werr.Warnings})
	case errors.Is(err, ErrClosed):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.Is(err, pgx.ErrNoRows):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no existe"})
	case err != nil:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	default:
		s.logger.Info("ticket resuelto", "ticket", id, "operador", op.Name, "accion", res.Action)
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "warnings": warnings})
	}
}

// checkNumber agrega la alerta PIN_FAR_FROM_NUMBER cuando el pin cae lejos de donde
// los números vecinos de la calle elegida ubican el número del ticket. Solo se usa
// una ubicación respaldada por números de la calle (punto o interpolación), con los
// pines y ediciones guardados desde el último snapshot.
func (s *Server) checkNumber(ctx context.Context, id int64, res *Resolution) error {
	if res.Action != "pin" || res.StreetID == nil || res.Lat == nil || res.Lng == nil {
		return nil
	}
	number, err := s.store.TicketNumber(ctx, id)
	if err != nil || number == "" {
		return err
	}
	edits, err := s.store.Edits(ctx, []int64{*res.StreetID})
	if err != nil {
		return err
	}
	e := edits[*res.StreetID]
	if e == nil {
		e = &StreetEdits{}
	}
	sg, ok := s.resolver.Suggest(int(*res.StreetID), number, e.Anchors, e.Marks)
	if w := numberWarning(sg, ok, *res.Lat, *res.Lng); w != "" {
		res.Warnings = append(res.Warnings, w)
	}
	return nil
}

// numberWarning devuelve la alerta si el pin está a más de pinFarFromNumber de la
// sugerencia, o "" si no la hay o la sugerencia no se apoya en números de la calle.
func numberWarning(sg resolver.Suggestion, ok bool, lat, lng float64) string {
	if !ok || sg.Precision != resolver.AddressPoint && sg.Precision != resolver.SegmentInterpolated {
		return ""
	}
	d := resolver.Distance(geo.Point{lng, lat}, geo.Point{sg.Location.Lng, sg.Location.Lat})
	if d <= pinFarFromNumber {
		return ""
	}
	return fmt.Sprintf("PIN_FAR_FROM_NUMBER (%.0f m)", d)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// HashToken devuelve el sha256 en hex de un token de operador.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
