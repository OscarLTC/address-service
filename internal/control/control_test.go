package control

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"addrsvc/internal/accuracy"
	"addrsvc/internal/catalog"
	"addrsvc/internal/geo"
	"addrsvc/internal/normalizer"
	"addrsvc/internal/resolver"
	"addrsvc/internal/snapbuild"
	"addrsvc/internal/snapshot"
	"addrsvc/internal/txt"
)

// Prueba de integración contra PostgreSQL + PostGIS con el esquema de migrations/ y
// los ubigeos cargados (cmd/dbload). Corre solo si ADDRSVC_TEST_DB está definido.
func TestReviewFlow(t *testing.T) {
	dsn := os.Getenv("ADDRSVC_TEST_DB")
	if dsn == "" {
		t.Skip("ADDRSVC_TEST_DB no definido")
	}
	ctx := context.Background()
	store, err := NewStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	// t.Cleanup corre en orden inverso: primero se limpia y después se cierra el pool.
	t.Cleanup(store.Close)
	const tag = "prueba-integracion"
	cleanup := func() {
		for _, q := range []string{
			`DELETE FROM decision_events WHERE actor = '` + tag + `'`,
			`DELETE FROM observations WHERE author = '` + tag + `'`,
			`DELETE FROM review_tickets WHERE source = 'import:` + tag + `'`,
			`DELETE FROM canonical_addresses c WHERE NOT EXISTS (SELECT 1 FROM observations o WHERE o.canonical_address_id = c.id)`,
		} {
			if _, err := store.db.Exec(ctx, q); err != nil {
				t.Errorf("limpieza: %v", err)
			}
		}
	}
	cleanup()
	t.Cleanup(cleanup)

	root := filepath.Join("..", "..", "data")
	cat, _ := catalog.Load(filepath.Join(root, "catalog", "ubigeos.json"))
	lex, _ := normalizer.LoadLexicon(filepath.Join(root, "rules", "lexicon.json"))
	norm := normalizer.New(cat, lex, normalizer.Options{ActiveZones: map[string]bool{"LIMA_METRO": true}})
	street := func(id int, name string, lng float64) snapshot.Street {
		return snapshot.Street{ID: id, Ubigeo: "150116", Type: "CALLE", Name: name, Key: txt.Key(name), Phonetic: txt.Phonetic(name),
			Lines: [][]geo.Point{{{lng, -12.0850}, {lng + 0.0005, -12.0850}}}}
	}
	// Los ids de calle deben existir en la base (cmd/dbload): se usan dos calles reales de Lince.
	var id1, id2 int
	if err := store.db.QueryRow(ctx, `SELECT min(id), max(id) FROM streets WHERE ubigeo_code = '150116'`).Scan(&id1, &id2); err != nil || id1 == id2 {
		t.Skip("la base no tiene calles de Lince cargadas (cmd/dbload)")
	}
	snap := &snapshot.Snapshot{Format: snapshot.FormatVersion, Version: "test", Streets: []snapshot.Street{
		street(id1, "LOS NARANJOS INVENTADOS", -77.0350), street(id2, "LOS NARANJOS INVENTADOS", -77.0300),
	}}
	res := resolver.New(norm, snap, map[string]geo.Point{"150116": {-77.036, -12.083}})
	srv := httptest.NewServer(NewServer(store, res, map[string]Operator{HashToken("tok"): {Name: tag, Role: "operador"}},
		slog.New(slog.NewTextHandler(io.Discard, nil))).Handler())
	defer srv.Close()

	call := func(method, path, body string) (int, map[string]any, []any) {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header.Set("X-Admin-Token", "tok")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		var obj map[string]any
		var arr []any
		if json.Unmarshal(raw, &obj) != nil {
			_ = json.Unmarshal(raw, &arr)
		}
		return resp.StatusCode, obj, arr
	}

	// Dos veces la misma dirección ambigua (homónimas sin número) y una sin calle.
	csv := "external_id,address,district\nA,Calle Los Naranjos Inventados,Lince\nB,CALLE LOS NARANJOS INVENTADOS,Lince\nC,Jr. Inexistente 10,Lince\n"
	code, stats, _ := call("POST", "/admin/api/import", csv)
	if code != 200 || stats["REVIEW"] != float64(3) || stats["tickets_nuevos"] != float64(2) || stats["tickets_repetidos"] != float64(1) {
		t.Fatalf("importación %d: %v", code, stats)
	}

	_, _, queue := call("GET", "/admin/api/tickets?status=open&limit=500", "")
	var id float64
	for _, q := range queue {
		m := q.(map[string]any)
		if strings.Contains(m["address"].(string), "Naranjos Inventados") {
			id = m["id"].(float64)
			if m["occurrences"] != float64(2) {
				t.Errorf("la dirección repetida debía sumar ocurrencias: %v", m)
			}
			if so, _ := m["street_occurrences"].(float64); so < 2 {
				t.Errorf("la cola debía sumar las ocurrencias de la calle: %v", m)
			}
		}
	}
	if id == 0 {
		t.Fatal("el ticket no aparece en la cola")
	}
	path := "/admin/api/tickets/" + strings.TrimSuffix(strings.TrimSuffix(json.Number(jsonNum(id)).String(), ".0"), ".00")

	code, detail, _ := call("GET", path, "")
	if code != 200 || detail["district_geojson"] == nil || detail["streets_geojson"] == nil {
		t.Fatalf("detalle %d: faltan geometrías", code)
	}
	if sg, _ := detail["suggestions"].([]any); len(sg) != 2 {
		t.Errorf("se esperaba una sugerencia por calle candidata: %v", detail["suggestions"])
	}

	// Pin fuera de Lince y lejos de la calle: alertas sin confirmar.
	sid := jsonNum(float64(id1))
	if code, body, _ := call("POST", path+"/resolve", `{"action":"pin","lat":-12.0850,"lng":-77.0350,"street_id":999999999}`); code != http.StatusBadRequest {
		t.Errorf("calle inexistente: %d %v", code, body)
	}
	code, body, _ := call("POST", path+"/resolve", `{"action":"pin","lat":-12.20,"lng":-76.90,"street_id":`+sid+`}`)
	if code != http.StatusConflict || len(body["warnings"].([]any)) != 2 {
		t.Fatalf("se esperaban 2 alertas: %d %v", code, body)
	}
	// Irresoluble sin nota: error.
	if code, _, _ := call("POST", path+"/resolve", `{"action":"unresolvable"}`); code != http.StatusBadRequest {
		t.Errorf("irresoluble sin nota: %d", code)
	}
	// Pin confirmado: queda la observación y la auditoría.
	if code, body, _ := call("POST", path+"/resolve", `{"action":"pin","lat":-12.20,"lng":-76.90,"street_id":`+sid+`,"confirm":true}`); code != 200 {
		t.Fatalf("pin confirmado: %d %v", code, body)
	}
	var obs, events int
	store.db.QueryRow(ctx, `SELECT count(*) FROM observations WHERE author = $1 AND method = 'pin_operador' AND source_quality = 'oro'`, tag).Scan(&obs)
	store.db.QueryRow(ctx, `SELECT count(*) FROM decision_events WHERE actor = $1 AND before IS NOT NULL AND after->>'status' = 'resolved'`, tag).Scan(&events)
	if obs != 1 || events != 1 {
		t.Errorf("observaciones %d y eventos %d, se esperaba 1 y 1", obs, events)
	}
	if code, _, _ := call("POST", path+"/resolve", `{"action":"escalate"}`); code != http.StatusConflict {
		t.Errorf("un ticket resuelto no se puede volver a resolver: %d", code)
	}

	// Exportaciones: resultado por fila del CSV importado y tickets verificados.
	csvReq, _ := http.NewRequest("POST", srv.URL+"/admin/api/import?format=csv", strings.NewReader("external_id,address,district\nX,Calle Los Naranjos Inventados,Lince\n"))
	csvReq.Header.Set("X-Admin-Token", "tok")
	csvResp, err := http.DefaultClient.Do(csvReq)
	if err != nil {
		t.Fatal(err)
	}
	out, _ := io.ReadAll(csvResp.Body)
	csvResp.Body.Close()
	if lines := strings.Split(strings.TrimSpace(string(out)), "\n"); len(lines) != 2 || !strings.Contains(lines[1], "REVIEW_REQUIRED") {
		t.Errorf("resultado CSV inesperado: %q", out)
	}
	expReq, _ := http.NewRequest("GET", srv.URL+"/admin/api/export/verified.csv", nil)
	expReq.Header.Set("X-Admin-Token", "tok")
	expResp, err := http.DefaultClient.Do(expReq)
	if err != nil {
		t.Fatal(err)
	}
	exp, _ := io.ReadAll(expResp.Body)
	expResp.Body.Close()
	if !strings.Contains(string(exp), "Naranjos Inventados") || !strings.Contains(string(exp), tag) {
		t.Errorf("la exportación de verificadas no incluye el ticket resuelto: %q", exp)
	}
}

func jsonNum(f float64) string { b, _ := json.Marshal(int64(f)); return string(b) }

// Dos operadores distintos que eligen la misma calle para una misma grafía dejan dos
// alias candidatos con autores distintos (la promoción la hace cmd/snapshotbuild -db).
func TestAliasCandidates(t *testing.T) {
	dsn := os.Getenv("ADDRSVC_TEST_DB")
	if dsn == "" {
		t.Skip("ADDRSVC_TEST_DB no definido")
	}
	ctx := context.Background()
	store, err := NewStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	var sid int64
	var lng, lat float64
	if err := store.db.QueryRow(ctx, `SELECT s.id, ST_X(ST_PointOnSurface(g.geom)), ST_Y(ST_PointOnSurface(g.geom))
		FROM streets s JOIN street_segments g ON g.street_id = s.id WHERE s.ubigeo_code = '150116' ORDER BY s.id LIMIT 1`).Scan(&sid, &lng, &lat); err != nil {
		t.Skip("sin calles de Lince en la base")
	}
	authors := []string{"alias-prueba-a", "alias-prueba-b"}
	cleanup := func() {
		for _, q := range []string{
			`DELETE FROM street_aliases WHERE created_by LIKE 'alias-prueba-%'`,
			`DELETE FROM decision_events WHERE actor LIKE 'alias-prueba-%'`,
			`DELETE FROM observations WHERE author LIKE 'alias-prueba-%'`,
			`DELETE FROM review_tickets WHERE source = 'alias-prueba'`,
			`DELETE FROM canonical_addresses c WHERE NOT EXISTS (SELECT 1 FROM observations o WHERE o.canonical_address_id = c.id)`,
		} {
			if _, err := store.db.Exec(ctx, q); err != nil {
				t.Errorf("limpieza: %v", err)
			}
		}
	}
	cleanup()
	t.Cleanup(cleanup)
	for i, who := range authors {
		parse := map[string]any{"normalized": "CALLE GRAFIA INVENTADA", "components": map[string]string{"street_name": "GRAFIA INVENTADA", "number": strconv.Itoa(100 + i)}}
		id, _, err := store.UpsertTicket(ctx, NewTicket{AddressKey: "alias-prueba|" + who, Ubigeo: "150116", Raw: map[string]string{"address": "x"}, Parse: parse, Source: "alias-prueba"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.Resolve(ctx, id, who, Resolution{Action: "pin", Lat: &lat, Lng: &lng, StreetID: &sid}); err != nil {
			t.Fatal(err)
		}
	}
	var n, distinct int
	store.db.QueryRow(ctx, `SELECT count(*), count(DISTINCT created_by) FROM street_aliases
		WHERE street_id = $1 AND normalized_alias = 'GRAFIA INVENTADA' AND status = 'candidate'`, sid).Scan(&n, &distinct)
	if n != 2 || distinct != 2 {
		t.Errorf("alias candidatos %d (autores distintos %d), se esperaba 2 y 2", n, distinct)
	}
}

// Edición manual: una cuadra numerada y un número de puerta puestos sobre una calle
// cambian de inmediato su detalle y su sugerencia; lo que queda lejos de la calle
// se rechaza y lo que se quita deja de contar.
func TestManualEdits(t *testing.T) {
	dsn := os.Getenv("ADDRSVC_TEST_DB")
	if dsn == "" {
		t.Skip("ADDRSVC_TEST_DB no definido")
	}
	ctx := context.Background()
	store, err := NewStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	const tag = "edicion-prueba"
	cleanup := func() {
		for _, table := range []string{"block_marks", "manual_anchors", "manual_streets"} {
			if _, err := store.db.Exec(ctx, `DELETE FROM `+table+` WHERE created_by = $1`, tag); err != nil {
				t.Errorf("limpieza: %v", err)
			}
		}
	}
	cleanup()
	t.Cleanup(cleanup)

	// Una calle real de Lince con su primer tramo: el snapshot de la prueba la copia.
	var sid int64
	var gj string
	if err := store.db.QueryRow(ctx, `SELECT s.id, ST_AsGeoJSON(g.geom) FROM streets s JOIN street_segments g ON g.street_id = s.id
		WHERE s.ubigeo_code = '150116' AND ST_Length(g.geom::geography) > 150 ORDER BY s.id LIMIT 1`).Scan(&sid, &gj); err != nil {
		t.Skip("sin calles de Lince en la base")
	}
	var g struct {
		Coordinates [][2]float64 `json:"coordinates"`
	}
	if err := json.Unmarshal([]byte(gj), &g); err != nil || len(g.Coordinates) < 2 {
		t.Fatalf("geometría inesperada: %s", gj)
	}
	line := make([]geo.Point, len(g.Coordinates))
	for i, c := range g.Coordinates {
		line[i] = geo.Point{c[0], c[1]}
	}
	first, last := line[0], line[len(line)-1]
	mid := geo.Point{(first[0] + last[0]) / 2, (first[1] + last[1]) / 2}

	root := filepath.Join("..", "..", "data")
	cat, _ := catalog.Load(filepath.Join(root, "catalog", "ubigeos.json"))
	lex, _ := normalizer.LoadLexicon(filepath.Join(root, "rules", "lexicon.json"))
	norm := normalizer.New(cat, lex, normalizer.Options{ActiveZones: map[string]bool{"LIMA_METRO": true}})
	snap := &snapshot.Snapshot{Format: snapshot.FormatVersion, Version: "test", Streets: []snapshot.Street{{
		ID: int(sid), Ubigeo: "150116", Type: "CALLE", Name: "EDITADA INVENTADA", Key: txt.Key("EDITADA INVENTADA"),
		Phonetic: txt.Phonetic("EDITADA INVENTADA"), Lines: [][]geo.Point{line}, Crossings: []geo.Point{mid},
	}}}
	srv := httptest.NewServer(NewServer(store, resolver.New(norm, snap, nil), map[string]Operator{HashToken("tok"): {Name: tag, Role: "operador"}},
		slog.New(slog.NewTextHandler(io.Discard, nil))).Handler())
	defer srv.Close()
	call := func(method, path, body string) (int, map[string]any, []any) {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header.Set("X-Admin-Token", "tok")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		var obj map[string]any
		var arr []any
		if json.Unmarshal(raw, &obj) != nil {
			_ = json.Unmarshal(raw, &arr)
		}
		return resp.StatusCode, obj, arr
	}
	at := func(p geo.Point, value int) string {
		return `{"lat":` + strconv.FormatFloat(p[1], 'f', 7, 64) + `,"lng":` + strconv.FormatFloat(p[0], 'f', 7, 64) + `,"value":` + strconv.Itoa(value) + `}`
	}
	path := "/admin/api/streets/" + strconv.FormatInt(sid, 10)

	if code, _, found := call("GET", "/admin/api/streets?ubigeo=150116&q=editada", ""); code != 200 || len(found) != 1 {
		t.Fatalf("búsqueda de calles %d: %v", code, found)
	}
	code, detail, _ := call("GET", path, "")
	blocks, _ := detail["blocks"].([]any)
	if code != 200 || len(blocks) != 2 || blocks[0].(map[string]any)["hundred"] != nil {
		t.Fatalf("detalle %d: se esperaban 2 cuadras sin numerar: %v", code, detail["blocks"])
	}

	// Un punto lejos de la calle no se acepta.
	if code, body, _ := call("POST", path+"/marks", at(geo.Point{first[0] + 0.01, first[1]}, 12)); code != http.StatusBadRequest {
		t.Errorf("marca lejos de la calle: %d %v", code, body)
	}
	// Dos cuadras marcadas fijan las centenas y el sentido de la numeración.
	q1 := geo.Point{(first[0] + mid[0]) / 2, (first[1] + mid[1]) / 2}
	q2 := geo.Point{(mid[0] + last[0]) / 2, (mid[1] + last[1]) / 2}
	code, m1, _ := call("POST", path+"/marks", at(q1, 12))
	if code != 200 {
		t.Fatalf("marca: %d %v", code, m1)
	}
	if code, body, _ := call("POST", path+"/marks", at(q2, 13)); code != 200 {
		t.Fatalf("marca: %d %v", code, body)
	}
	if code, body, _ := call("POST", path+"/anchors", at(q2, 1350)); code != 200 {
		t.Fatalf("número de puerta: %d %v", code, body)
	}
	_, detail, _ = call("GET", path, "")
	blocks, _ = detail["blocks"].([]any)
	var got []any
	for _, b := range blocks {
		got = append(got, b.(map[string]any)["hundred"], b.(map[string]any)["source"])
	}
	if len(got) != 4 || !((got[0] == float64(12) && got[2] == float64(13)) || (got[0] == float64(13) && got[2] == float64(12))) || got[1] != "marca" {
		t.Errorf("cuadras tras marcar: %v", got)
	}
	if ma, _ := detail["manual_anchors"].([]any); len(ma) != 1 {
		t.Errorf("números puestos a mano: %v", detail["manual_anchors"])
	}
	// La sugerencia del resolver ya usa las marcas: el 1250 cae en la cuadra 12.
	edits, err := store.Edits(ctx, []int64{sid})
	if err != nil || edits[sid] == nil {
		t.Fatalf("ediciones: %v", err)
	}
	sg, ok := resolver.New(norm, snap, nil).Suggest(int(sid), "1250", edits[sid].Anchors, edits[sid].Marks)
	if !ok || sg.How != "BLOCK_RANGE" {
		t.Errorf("la sugerencia debía salir del modelo de cuadras: %+v", sg)
	}

	// Quitar una marca: deja de contar y no se puede quitar dos veces.
	del := "/admin/api/edits/marks/" + jsonNum(m1["id"].(float64))
	if code, body, _ := call("DELETE", del, ""); code != 200 {
		t.Errorf("quitar marca: %d %v", code, body)
	}
	if code, _, _ := call("DELETE", del, ""); code != http.StatusBadRequest {
		t.Errorf("quitar dos veces: %d", code)
	}
	_, detail, _ = call("GET", path, "")
	if mp, _ := detail["mark_points"].([]any); len(mp) != 1 {
		t.Errorf("marcas tras quitar una: %v", detail["mark_points"])
	}

	// Calle trazada a mano: debe tocar el distrito y tener nombre.
	draw := func(name string, dx float64) string {
		return `{"ubigeo":"150116","street_type":"Pasaje","name":"` + name + `","line":[[` +
			strconv.FormatFloat(first[0]+dx, 'f', 7, 64) + `,` + strconv.FormatFloat(first[1], 'f', 7, 64) + `],[` +
			strconv.FormatFloat(last[0]+dx, 'f', 7, 64) + `,` + strconv.FormatFloat(last[1], 'f', 7, 64) + `]]}`
	}
	if code, body, _ := call("POST", "/admin/api/streets", draw("Trazado Inventado", 0)); code != 200 {
		t.Errorf("calle trazada: %d %v", code, body)
	}
	if code, _, _ := call("POST", "/admin/api/streets", draw("", 0)); code != http.StatusBadRequest {
		t.Errorf("calle sin nombre: %d", code)
	}
	if code, _, _ := call("POST", "/admin/api/streets", draw("Fuera Del Distrito", 1.0)); code != http.StatusBadRequest {
		t.Errorf("calle fuera del distrito: %d", code)
	}
}

// Una calle trazada a mano se lista en su distrito apenas se guarda y deja de
// listarse al quitarla.
func TestDrawnStreets(t *testing.T) {
	dsn := os.Getenv("ADDRSVC_TEST_DB")
	if dsn == "" {
		t.Skip("ADDRSVC_TEST_DB no definido")
	}
	ctx := context.Background()
	store, err := NewStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	const actor = "trazo-prueba"
	t.Cleanup(func() { _, _ = store.db.Exec(ctx, `DELETE FROM manual_streets WHERE created_by = $1`, actor) })
	var lng, lat float64
	if err := store.db.QueryRow(ctx, `SELECT ST_X(ST_PointOnSurface(polygon)), ST_Y(ST_PointOnSurface(polygon)) FROM ubigeos WHERE code = '150116'`).Scan(&lng, &lat); err != nil {
		t.Skip("sin el polígono de Lince en la base")
	}
	id, err := store.AddManualStreet(ctx, "150116", "Calle", "Trazada De Prueba", [][2]float64{{lng, lat}, {lng + 0.001, lat}}, actor)
	if err != nil {
		t.Fatal(err)
	}
	has := func() bool {
		ms, err := store.ManualStreets(ctx, "150116")
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range ms {
			if m.ID == id {
				return len(m.Geometry) > 0
			}
		}
		return false
	}
	if !has() {
		t.Fatal("la calle trazada no aparece en su distrito")
	}
	if err := store.RemoveEdit(ctx, "streets", id); err != nil {
		t.Fatal(err)
	}
	if has() {
		t.Error("la calle quitada sigue apareciendo")
	}
}

// Una medición guardada vuelve con sus cifras por distrito, y lo cargado en el
// editor después de ella aparece como actividad pendiente de su distrito.
func TestAccuracyRunsAndActivity(t *testing.T) {
	dsn := os.Getenv("ADDRSVC_TEST_DB")
	if dsn == "" {
		t.Skip("ADDRSVC_TEST_DB no definido")
	}
	ctx := context.Background()
	store, err := NewStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	const tag = "medicion-prueba"
	cleanup := func() {
		if _, err := store.db.Exec(ctx, `DELETE FROM accuracy_runs WHERE created_by = $1`, tag); err != nil {
			t.Errorf("limpieza: %v", err)
		}
		if _, err := store.db.Exec(ctx, `DELETE FROM manual_anchors WHERE created_by = $1`, tag); err != nil {
			t.Errorf("limpieza: %v", err)
		}
	}
	cleanup()
	t.Cleanup(cleanup)

	run := &accuracy.Run{Snapshot: "prueba", Method: "cv5", Truth: "prueba.csv",
		Overall:   accuracy.Stats{Rows: 10, Auto: 8, AutoOK: 7, AA: 3, AAOK: 3, Review: 2},
		Districts: map[string]*accuracy.Stats{"150116": {Ubigeo: "150116", Rows: 10, Auto: 8, AutoOK: 7, AA: 3, AAOK: 3, Review: 2}}}
	id, err := store.SaveAccuracyRun(ctx, run, tag)
	if err != nil {
		t.Fatal(err)
	}
	runs, err := store.AccuracyRuns(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || runs[0].ID != id || runs[0].Overall.AutoOK != 7 || runs[0].Districts["150116"].Auto != 8 {
		t.Fatalf("medición leída: %+v", runs)
	}

	var sid int64
	if err := store.db.QueryRow(ctx, `SELECT id FROM streets WHERE ubigeo_code = '150116' ORDER BY id LIMIT 1`).Scan(&sid); err != nil {
		t.Skip("sin calles de Lince en la base")
	}
	if _, err := store.db.Exec(ctx, `INSERT INTO manual_anchors (street_id, house_number, location, created_by)
		VALUES ($1, 123, ST_SetSRID(ST_MakePoint(-77.03, -12.08), 4326), $2)`, sid, tag); err != nil {
		t.Fatal(err)
	}
	act, err := store.ActivitySince(ctx, runs[0].CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	if act["150116"] == nil || act["150116"].Anchors < 1 {
		t.Fatalf("actividad de Lince: %+v", act["150116"])
	}
}

// Cola de puertas contra la base (migrations/0008). Usa un distrito inventado para
// no tocar la cola real. Corre solo si ADDRSVC_TEST_DB está definido.
func TestDoorQueue(t *testing.T) {
	dsn := os.Getenv("ADDRSVC_TEST_DB")
	if dsn == "" {
		t.Skip("ADDRSVC_TEST_DB no definido")
	}
	ctx := context.Background()
	store, err := NewStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	const tag, ubigeo = "prueba-puertas", "999999"
	cleanup := func() {
		for _, q := range []string{
			`DELETE FROM decision_events WHERE actor = '` + tag + `'`,
			`DELETE FROM door_reviews WHERE ubigeo_code = '` + ubigeo + `'`,
		} {
			if _, err := store.db.Exec(ctx, q); err != nil {
				t.Errorf("limpieza: %v", err)
			}
		}
	}
	cleanup()
	t.Cleanup(cleanup)

	door := func(n int, lng float64) snapbuild.PendingDoor {
		return snapbuild.PendingDoor{Key: snapbuild.DoorKey(ubigeo, "CALLE", "INVENTADA", n), Ubigeo: ubigeo, StreetID: 1, Street: "CALLE Inventada",
			Number: n, Point: geo.Point{lng, -12.08}, Kind: "plata", GPSID: "GPS-" + strconv.Itoa(n), Distance: 8}
	}
	st, err := store.ImportDoors(ctx, []snapbuild.PendingDoor{door(100, -77.0300), door(120, -77.0302), door(140, -77.0304)}, tag)
	if err != nil || st["nuevas"] != 3 {
		t.Fatalf("carga: %v, %v", st, err)
	}
	open, err := store.ListDoors(ctx, "open", ubigeo, 10)
	if err != nil || len(open) != 3 || open[0].Number != 100 || open[0].StreetOpen != 3 {
		t.Fatalf("cola: %+v, %v", open, err)
	}
	if err := store.DecideDoor(ctx, open[0].ID, tag, "confirm", ""); err != nil {
		t.Fatal(err)
	}
	if err := store.DecideDoor(ctx, open[1].ID, tag, "reject", ""); err != nil {
		t.Fatal(err)
	}
	if err := store.DecideDoor(ctx, open[0].ID, tag, "reject", ""); !errors.Is(err, ErrDoorState) {
		t.Errorf("decidir dos veces: %v, se esperaba ErrDoorState", err)
	}

	// Las decisiones llegan al snapshot por su puerta y su punto.
	dec, err := snapbuild.LoadDoorDecisions(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if d := dec[door(100, 0).Key]; len(d) != 1 || !d[0].Confirmed {
		t.Errorf("decisión de la 100: %+v", d)
	}
	if d := dec[door(120, 0).Key]; len(d) != 1 || d[0].Confirmed {
		t.Errorf("decisión de la 120: %+v", d)
	}

	// Al volver a cargar: la 100 ya decidida en ese punto no vuelve, la 120 en otro
	// punto sí, la 140 sigue y la 160 es nueva. Sin la 140 en la lista, se retira.
	st, err = store.ImportDoors(ctx, []snapbuild.PendingDoor{door(100, -77.03001), door(120, -77.0350), door(140, -77.0304), door(160, -77.0306)}, tag)
	if err != nil || st["ya_decididas"] != 1 || st["nuevas"] != 2 || st["ya_en_cola"] != 1 || st["retiradas"] != 0 {
		t.Fatalf("segunda carga: %v, %v", st, err)
	}
	st, err = store.ImportDoors(ctx, []snapbuild.PendingDoor{door(160, -77.0306)}, tag)
	if err != nil || st["retiradas"] != 2 {
		t.Fatalf("tercera carga: %v, %v", st, err)
	}

	// Reabrir corrige una decisión.
	if err := store.DecideDoor(ctx, open[0].ID, tag, "reopen", ""); err != nil {
		t.Fatal(err)
	}
	if err := store.DecideDoor(ctx, open[0].ID, tag, "reopen", ""); !errors.Is(err, ErrDoorState) {
		t.Errorf("reabrir una abierta: %v", err)
	}
	ds, err := store.DoorDistricts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range ds {
		if d.Ubigeo == ubigeo && (d.Open != 2 || d.Decided != 1) {
			t.Errorf("resumen del distrito: %+v", d)
		}
	}
}
