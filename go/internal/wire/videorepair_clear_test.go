package wire

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

func newRepairClearTestApp(t *testing.T) (*App, string) {
	t.Helper()
	t.Setenv("JAVSP_REPAIR_ENABLED", "")
	t.Setenv("JAVSP_REPAIR_ROOT", "")
	t.Setenv("JAVSP_REPAIR_TEST_SANDBOX", "1")
	t.Setenv("JAVSP_FNOS_MEDIA_DIRS", t.TempDir())
	dataDir := t.TempDir()
	app, err := New(Options{
		DataDir: dataDir, WebDir: t.TempDir(), VendorDir: t.TempDir(), NoVncDir: t.TempDir(),
		DisableScheduler: true, DisableManager: true,
	})
	if err != nil {
		t.Fatalf("wire.New: %v", err)
	}
	t.Cleanup(app.Close)
	return app, dataDir
}

func seedRepairDB(t *testing.T, dataDir string) *sql.DB {
	t.Helper()
	path := filepath.Join(dataDir, "video-repair.sqlite3")
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("open repair db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	mustExec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatalf("seed sql %q: %v", query, err)
		}
	}
	batch := `INSERT INTO batches(id, actor_id, request_id, payload_hash, created_at, order_mode, schedule) VALUES(?,?,?,?,?,?,?)`
	mustExec(batch, "b_old_failed", "admin", "req-old", "h", "2026-01-02T03:04:05Z", "selected", "now")
	mustExec(batch, "b_active", "admin", "req-active", "h", "2026-01-02T03:04:06Z", "selected", "now")
	mustExec(batch, "b_backup", "admin", "req-backup", "h", "2026-01-02T03:04:07Z", "selected", "now")
	job := `INSERT INTO jobs(id, batch_id, ordinal, film_id, source_key, relative_name, status, created_at, updated_at) VALUES(?,?,?,?,?,?,?,?,?)`
	mustExec(job, "j_failed", "b_old_failed", 0, "film-failed", "src-failed", "ORIG-1/j_failed.mp4", "failed", "2026-01-02T03:04:05Z", "2026-01-02T03:04:05Z")
	mustExec(job, "j_success", "b_old_failed", 1, "film-success", "src-success", "ORIG-1/j_success.mp4", "success", "2026-01-02T03:04:05Z", "2026-01-02T03:04:05Z")
	mustExec(job, "j_running", "b_active", 0, "film-running", "src-running", "ORIG-1/j_running.mp4", "running", "2026-01-02T03:04:06Z", "2026-01-02T03:04:06Z")
	mustExec(job, "j_queued", "b_active", 1, "film-queued", "src-queued", "ORIG-1/j_queued.mp4", "queued", "2026-01-02T03:04:06Z", "2026-01-02T03:04:06Z")
	mustExec(job, "j_keep", "b_backup", 0, "film-keep", "src-keep", "ORIG-1/j_keep.mp4", "success_retained", "2026-01-02T03:04:07Z", "2026-01-02T03:04:07Z")
	mustExec(`INSERT INTO commits(job_id, phase, original_sha256, output_sha256, created_at, backup_state, backup_bytes) VALUES(?,?,?,?,?,?,?)`,
		"j_success", "cleaned", "orig", "out", "2026-01-02T03:04:05Z", "deleted", 1024)
	mustExec(`INSERT INTO commits(job_id, phase, original_sha256, output_sha256, created_at, backup_state, backup_bytes) VALUES(?,?,?,?,?,?,?)`,
		"j_keep", "verified_installed", "orig", "out", "2026-01-02T03:04:07Z", "ready", 777)
	return db
}

func countRepairRows(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var count int
	if err := db.QueryRow(query, args...).Scan(&count); err != nil {
		t.Fatalf("count query %q: %v", query, err)
	}
	return count
}

func digestFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func TestVideoRepairClearEndpoint(t *testing.T) {
	app, dataDir := newRepairClearTestApp(t)
	if _, err := app.Server.Users.UpsertUser("repair-operator", "op-pass", "operator"); err != nil {
		t.Fatal(err)
	}
	db := seedRepairDB(t, dataDir)

	mediaRoot := t.TempDir()
	mediaFile := filepath.Join(mediaRoot, "ORIG-1", "DEMO-701.mp4")
	backupFile := filepath.Join(mediaRoot, ".javsp-repair", "j_keep", "original.bak")
	if err := os.MkdirAll(filepath.Dir(mediaFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(backupFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mediaFile, []byte("keep-original-media-343"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(backupFile, []byte("keep-original-backup-343"), 0o600); err != nil {
		t.Fatal(err)
	}
	mediaDigest := digestFile(t, mediaFile)
	backupDigest := digestFile(t, backupFile)

	server := httptest.NewServer(app.Handler)
	defer server.Close()
	admin := login(t, server.URL)
	operator := loginRole(t, server.URL, "repair-operator", "op-pass")
	anon := &testClient{t: t, base: server.URL}
	origin := repairSameOriginHeaders(server.URL)

	// Auth + origin + JSON contract on the new admin route.
	for _, tc := range []struct {
		name    string
		client  *testClient
		body    any
		headers map[string]string
		want    int
	}{
		{"anonymous", anon, map[string]any{"request_id": "clear-343-0001", "confirm": true}, origin, http.StatusUnauthorized},
		{"operator", operator, map[string]any{"request_id": "clear-343-0001", "confirm": true}, origin, http.StatusForbidden},
		{"cross-origin", admin, map[string]any{"request_id": "clear-343-0001", "confirm": true},
			map[string]string{"Origin": "https://evil.example", "X-Forwarded-Host": "evil.example", "Sec-Fetch-Site": "same-site"}, http.StatusForbidden},
		{"cross-site", admin, map[string]any{"request_id": "clear-343-0001", "confirm": true},
			map[string]string{"Origin": server.URL, "Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"wrong-content-type", admin, map[string]any{"request_id": "clear-343-0001", "confirm": true},
			map[string]string{"Origin": server.URL, "Content-Type": "text/plain"}, http.StatusUnsupportedMediaType},
		{"unknown-field", admin, map[string]any{"request_id": "clear-343-0001", "confirm": true, "path": "/etc/passwd"},
			origin, http.StatusBadRequest},
		{"multiple-json", admin, `{"request_id":"clear-343-0001","confirm":true}{"x":1}`, origin, http.StatusBadRequest},
		{"missing-confirm", admin, map[string]any{"request_id": "clear-343-0001"}, origin, http.StatusBadRequest},
		{"confirm-false", admin, map[string]any{"request_id": "clear-343-0001", "confirm": false}, origin, http.StatusBadRequest},
		{"bad-request-id", admin, map[string]any{"request_id": "bad id", "confirm": true}, origin, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, payload := repairDo(t, tc.client, "POST", "/api/library/video-repairs/clear", tc.body, tc.headers)
			if resp.StatusCode != tc.want {
				t.Fatalf("status=%d want %d body=%s", resp.StatusCode, tc.want, payload)
			}
			if tc.name != "anonymous" && tc.name != "operator" {
				if got := resp.Header.Get("Cache-Control"); got != "no-store" {
					t.Fatalf("Cache-Control=%q", got)
				}
			}
		})
	}
	// Nothing was cleared by any rejected request.
	if n := countRepairRows(t, db, `SELECT COUNT(1) FROM jobs`); n != 5 {
		t.Fatalf("rejected requests must not mutate jobs, got %d rows", n)
	}

	// Admin clear: terminal unbacked rows go, active + backup-referenced rows stay.
	clearReq := map[string]any{"request_id": "clear-343-0001", "confirm": true}
	resp, payload := repairDo(t, admin, "POST", "/api/library/video-repairs/clear", clearReq, origin)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("clear = %d %s", resp.StatusCode, payload)
	}
	body := decodeJSONMap(t, payload)
	wantNums := map[string]string{
		"cleared_jobs": "2", "cleared_batches": "1", "cleared_events": "0",
		"kept_active": "2", "kept_backup": "1", "kept_other": "0", "remaining_jobs": "3",
	}
	for key, want := range wantNums {
		if got, _ := body[key].(json.Number); string(got) != want {
			t.Fatalf("%s=%v want %s body=%s", key, body[key], want, payload)
		}
	}
	if body["ok"] != true {
		t.Fatalf("ok missing: %s", payload)
	}
	for _, leaked := range []string{"DEMO-701", "ORIG-1", ".javsp-repair", "original.bak", mediaRoot} {
		if leaked != "" && strings.Contains(string(payload), leaked) {
			t.Fatalf("clear response leaked %q: %s", leaked, payload)
		}
	}

	// Idempotent replay with the same request id returns the stored summary.
	resp, replayPayload := repairDo(t, admin, "POST", "/api/library/video-repairs/clear", clearReq, origin)
	if resp.StatusCode != http.StatusOK || string(replayPayload) != string(payload) {
		t.Fatalf("idempotent replay mismatch: %d %s vs %s", resp.StatusCode, replayPayload, payload)
	}
	// A second distinct click clears nothing and reports the kept rows.
	resp, secondPayload := repairDo(t, admin, "POST", "/api/library/video-repairs/clear",
		map[string]any{"request_id": "clear-343-0002", "confirm": true}, origin)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("second clear = %d %s", resp.StatusCode, secondPayload)
	}
	second := decodeJSONMap(t, secondPayload)
	if got, _ := second["cleared_jobs"].(json.Number); string(got) != "0" {
		t.Fatalf("second clear must be a no-op: %s", secondPayload)
	}

	// DB evidence: only active + backup rows remain; ledger and batches kept.
	if n := countRepairRows(t, db, `SELECT COUNT(1) FROM jobs`); n != 3 {
		t.Fatalf("jobs %d want 3", n)
	}
	if n := countRepairRows(t, db, `SELECT COUNT(1) FROM jobs WHERE id IN ('j_running','j_queued','j_keep')`); n != 3 {
		t.Fatalf("kept jobs missing: %d", n)
	}
	if n := countRepairRows(t, db, `SELECT COUNT(1) FROM jobs WHERE id IN ('j_failed','j_success')`); n != 0 {
		t.Fatalf("terminal jobs not cleared: %d", n)
	}
	if n := countRepairRows(t, db, `SELECT COUNT(1) FROM batches WHERE id='b_old_failed'`); n != 0 {
		t.Fatalf("empty cleared batch not removed: %d", n)
	}
	if n := countRepairRows(t, db, `SELECT COUNT(1) FROM batches`); n != 2 {
		t.Fatalf("batches %d want 2", n)
	}
	if n := countRepairRows(t, db, `SELECT COUNT(1) FROM commits WHERE job_id='j_keep' AND backup_state='ready' AND backup_bytes=777`); n != 1 {
		t.Fatalf("backup ledger must stay: %d", n)
	}
	if n := countRepairRows(t, db, `SELECT COUNT(1) FROM commits WHERE job_id='j_success'`); n != 0 {
		t.Fatalf("cleaned commit row must be removed: %d", n)
	}

	// GET root reflects the cleared list and still exposes active/backup jobs.
	resp, rootPayload := admin.do(t, "GET", "/api/library/video-repairs", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("root after clear = %d %s", resp.StatusCode, rootPayload)
	}
	root := decodeRepairBody(t, rootPayload)
	seen := map[string]bool{}
	for _, raw := range root["jobs"].([]any) {
		seen[raw.(map[string]any)["id"].(string)] = true
	}
	if len(seen) != 3 || !seen["j_running"] || !seen["j_queued"] || !seen["j_keep"] {
		t.Fatalf("root jobs after clear = %v", seen)
	}
	if len(root["batches"].([]any)) != 2 {
		t.Fatalf("root batches after clear = %v", root["batches"])
	}

	// Media and the protected original.bak are physically untouched.
	if got := digestFile(t, mediaFile); got != mediaDigest {
		t.Fatalf("media file changed: %s", got)
	}
	if got := digestFile(t, backupFile); got != backupDigest {
		t.Fatalf("original.bak changed: %s", got)
	}
}
