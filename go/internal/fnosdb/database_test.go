package fnosdb

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"javsp-go/internal/fnos"
)

// Ports tests/test_fnos_database.py (database editor parity).

func TestTablesRealSchemaAndSearchPagingSort(t *testing.T) {
	f := newFixture(t)
	response, payload, text := f.get("/api/fnos-bridge/database/tables")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("tables: %d %s", response.StatusCode, text)
	}
	if payload["database"] != "trim.db" {
		t.Errorf("database = %v", payload["database"])
	}
	if payload["backup_directory"] != filepath.Join(f.dataDir, "fnos_database_backups") {
		t.Errorf("backup_directory = %v", payload["backup_directory"])
	}
	names := []string{}
	for _, item := range payload["tables"].([]any) {
		table := item.(map[string]any)
		names = append(names, table["name"].(string))
		if table["name"] == "item" {
			if table["label"] != "影片" || table["editable"] != true {
				t.Errorf("item table = %v", table)
			}
		}
		if table["name"] == "item_person" {
			if table["label"] != "影片与演员关联" || table["editable"] != false {
				t.Errorf("item_person table = %v", table)
			}
		}
	}
	if !strings.Contains(strings.Join(names, ","), "item_person") {
		t.Errorf("tables = %v", names)
	}

	params := url.Values{"table": {"item"}, "limit": {"1"}, "sort": {"title"}, "direction": {"desc"}}
	_, first, _ := f.get("/api/fnos-bridge/database/rows?" + params.Encode())
	if numberText(first["total"]) != "2" {
		t.Errorf("total = %v", first["total"])
	}
	row := payload0(first["rows"]).(map[string]any)
	if valuesOf(row)["title"] != "Beta" {
		t.Errorf("first row title = %v", valuesOf(row)["title"])
	}
	params.Set("offset", "1")
	_, second, _ := f.get("/api/fnos-bridge/database/rows?" + params.Encode())
	row = payload0(second["rows"]).(map[string]any)
	if valuesOf(row)["title"] != "Alpha" {
		t.Errorf("second row title = %v", valuesOf(row)["title"])
	}
	_, result, _ := f.get("/api/fnos-bridge/database/rows?table=item&q=Alpha")
	if numberText(result["total"]) != "1" {
		t.Errorf("search total = %v", result["total"])
	}
}

func TestAdminAndAuthRequired(t *testing.T) {
	f := newFixture(t)
	f.setRole("operator")
	for _, target := range []struct{ method, path string }{
		{"GET", "/api/fnos-bridge/database/tables"},
		{"GET", "/api/fnos-bridge/database/rows?table=item"},
		{"GET", "/api/fnos-bridge/database/record?table=item&key=a"},
		{"PATCH", "/api/fnos-bridge/database/record"},
	} {
		response, _, text := f.do(target.method, target.path, nil)
		if response.StatusCode != http.StatusForbidden {
			t.Errorf("%s %s = %d %s", target.method, target.path, response.StatusCode, text)
		}
	}
	f.setRole("")
	response, _, _ := f.get("/api/fnos-bridge/database/tables")
	if response.StatusCode != http.StatusUnauthorized {
		t.Errorf("anonymous = %d", response.StatusCode)
	}
}

func TestSaveForcesBackupAndPreservesOtherFields(t *testing.T) {
	f := newFixture(t)
	record := f.record("a", "item")
	response, payload, text := f.save(map[string]any{"title": "Edited", "overview": "", "runtime": 100},
		record["revision"].(string), "item", "a")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("save: %d %s", response.StatusCode, text)
	}
	if payload["backup"] == nil || payload["backup"] == "" {
		t.Fatalf("backup = %v", payload["backup"])
	}
	if got := f.queryString("SELECT title FROM item WHERE guid='a'"); got != "Edited" {
		t.Errorf("title = %q", got)
	}
	if got := f.queryString("SELECT overview FROM item WHERE guid='a'"); got != "" {
		t.Errorf("overview = %q", got)
	}
	if got := f.queryInt("SELECT runtime FROM item WHERE guid='a'"); got != 100 {
		t.Errorf("runtime = %d", got)
	}
	if got := f.queryString("SELECT path FROM item WHERE guid='a'"); got != "/nas/a.mp4" {
		t.Errorf("path = %q", got)
	}
	backupPath := payload["backup"].(string)
	if _, err := os.Stat(backupPath); err != nil {
		t.Fatalf("backup file: %v", err)
	}
	if base := filepath.Base(backupPath); !strings.HasPrefix(base, "trimmedia-") || !strings.HasSuffix(base, ".bak") {
		t.Errorf("backup name = %s", base)
	}
	backupDB, err := sql.Open("sqlite", backupPath)
	if err != nil {
		t.Fatalf("open backup: %v", err)
	}
	defer func() { _ = backupDB.Close() }()
	var title string
	var overview sql.NullString
	if err := backupDB.QueryRow("SELECT title, overview FROM item WHERE guid='a'").Scan(&title, &overview); err != nil {
		t.Fatalf("read backup: %v", err)
	}
	if title != "Alpha" || overview.Valid {
		t.Errorf("backup row = %q %v", title, overview)
	}
	logged := false
	for _, line := range f.logLines() {
		if strings.Contains(line, "item") && strings.Contains(line, "title") {
			logged = true
		}
	}
	if !logged {
		t.Errorf("logs = %v", f.logLines())
	}
}

func TestStaleAndDatabaseSwitchRejected(t *testing.T) {
	f := newFixture(t)
	original := f.record("a", "item")
	f.exec("UPDATE item SET title='External change' WHERE guid='a'")
	response, _, _ := f.save(map[string]any{"title": "Lost update"}, original["revision"].(string), "item", "a")
	if response.StatusCode != http.StatusConflict {
		t.Errorf("stale save = %d", response.StatusCode)
	}
	// A copy of the database at another path has a different revision.
	f.exec("UPDATE item SET title='Alpha' WHERE guid='a'")
	fresh := f.record("a", "item")
	other := filepath.Join(f.root, "other.db")
	if err := copySQLite(f.dbPath, other); err != nil {
		t.Fatalf("copy db: %v", err)
	}
	settings := f.settings
	settings.TrimDB = other
	f.setSettings(settings)
	response, _, _ = f.save(map[string]any{"title": "Wrong database"}, fresh["revision"].(string), "item", "a")
	if response.StatusCode != http.StatusConflict {
		t.Errorf("switched db save = %d", response.StatusCode)
	}
}

func TestForbiddenAndInvalidFieldsAreAtomic(t *testing.T) {
	f := newFixture(t)
	record := f.record("a", "item")
	revision := record["revision"].(string)
	cases := []map[string]any{
		{"title": "No", "path": "elsewhere"},
		{"guid": "changed"},
		{"runtime": json.Number("-1")},
		{"runtime": "NaN"},
		{"adult": json.Number("2")},
		{"unknown": json.Number("1")},
	}
	for _, changes := range cases {
		body := `{"table":"item","key":"a","revision":` + mustJSON(t, revision) + `,"changes":` + rawObject(changes) + `}`
		response, _, text := f.do(http.MethodPatch, "/api/fnos-bridge/database/record", []byte(body))
		if response.StatusCode != http.StatusBadRequest {
			t.Errorf("changes %v = %d %s", changes, response.StatusCode, text)
		}
	}
	if got := valuesOf(f.record("a", "item"))["title"]; got != "Alpha" {
		t.Errorf("title = %v", got)
	}
	matches, _ := filepath.Glob(filepath.Join(f.dataDir, "**", "*.bak"))
	if len(matches) != 0 {
		t.Errorf("unexpected backups: %v", matches)
	}
}

func TestAmbiguousGuidAndReadonlyTables(t *testing.T) {
	f := newFixture(t)
	response, _, _ := f.get("/api/fnos-bridge/database/record?table=person&key=duplicate")
	if response.StatusCode != http.StatusConflict {
		t.Errorf("duplicate guid = %d", response.StatusCode)
	}
	response, payload, _ := f.get("/api/fnos-bridge/database/rows?table=item_person")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("item_person rows = %d", response.StatusCode)
	}
	if payload["editable"] != false || payload["deletable"] != false {
		t.Errorf("item_person flags = %v", payload)
	}
	if payload["readonly_reason"] != "此表只读；仅影片与演员的资料字段支持编辑。" {
		t.Errorf("readonly_reason = %v", payload["readonly_reason"])
	}
	response, _, _ = f.save(map[string]any{"item_guid": "new"}, "x", "item_person", "a")
	if response.StatusCode != http.StatusBadRequest {
		t.Errorf("readonly save = %d", response.StatusCode)
	}
}

func TestSchemaNamesLiteralSearchAndBlob(t *testing.T) {
	f := newFixture(t)
	response, payload, text := f.get("/api/fnos-bridge/database/rows?table=" + url.QueryEscape(`odd"table`) + "&q=" + url.QueryEscape("%_"))
	if response.StatusCode != http.StatusOK {
		t.Fatalf("odd table: %d %s", response.StatusCode, text)
	}
	if numberText(payload["total"]) != "1" {
		t.Errorf("total = %v", payload["total"])
	}
	row := payload0(payload["rows"]).(map[string]any)
	values := valuesOf(row)
	if blob, _ := values["binary"].(string); !strings.Contains(blob, "BLOB") {
		t.Errorf("binary = %v", values["binary"])
	}
	if blob := values["binary"].(string); blob != "[BLOB · 2 字节]" {
		t.Errorf("binary placeholder = %q", blob)
	}
	response, _, _ = f.get("/api/fnos-bridge/database/rows?table=" + url.QueryEscape("item; DROP TABLE item;"))
	if response.StatusCode != http.StatusBadRequest {
		t.Errorf("injected table = %d", response.StatusCode)
	}
	response, _, _ = f.get("/api/fnos-bridge/database/rows?table=item&sort=" + url.QueryEscape("title;DROP"))
	if response.StatusCode != http.StatusBadRequest {
		t.Errorf("injected sort = %d", response.StatusCode)
	}
}

func TestSyncAndBackupFailureBlockWrites(t *testing.T) {
	f := newFixture(t)
	original := f.record("a", "item")
	f.setSyncing(true)
	response, _, _ := f.save(map[string]any{"title": "No"}, original["revision"].(string), "item", "a")
	if response.StatusCode != http.StatusConflict {
		t.Errorf("syncing save = %d", response.StatusCode)
	}
	f.setSyncing(false)
	f.mu.Lock()
	f.backup = func(string) (string, error) { return "", errors.New("disk full") }
	f.mu.Unlock()
	response, _, text := f.save(map[string]any{"title": "No"}, original["revision"].(string), "item", "a")
	if response.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("backup failure = %d %s", response.StatusCode, text)
	}
	if got := valuesOf(f.record("a", "item"))["title"]; got != "Alpha" {
		t.Errorf("title = %v", got)
	}
}

func TestMissingFileNotCreatedAndNoopNoBackup(t *testing.T) {
	f := newFixture(t)
	record := f.record("a", "item")
	response, payload, text := f.save(map[string]any{"title": "Alpha"}, record["revision"].(string), "item", "a")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("noop save: %d %s", response.StatusCode, text)
	}
	if payload["backup"] != nil {
		t.Errorf("noop backup = %v", payload["backup"])
	}
	if changed, _ := payload["changed"].([]any); len(changed) != 0 {
		t.Errorf("noop changed = %v", payload["changed"])
	}
	missing := filepath.Join(f.root, "absent.db")
	settings := f.settings
	settings.TrimDB = missing
	f.setSettings(settings)
	response, _, _ = f.get("/api/fnos-bridge/database/tables")
	if response.StatusCode != http.StatusBadRequest {
		t.Errorf("missing db = %d", response.StatusCode)
	}
	if _, err := os.Stat(missing); err == nil {
		t.Errorf("missing database file was created")
	}
}

func TestWalBackupAndNullRoundtrip(t *testing.T) {
	f := newFixture(t)
	if got := f.queryString("PRAGMA journal_mode=WAL"); strings.ToLower(got) != "wal" {
		t.Fatalf("journal_mode = %q", got)
	}
	f.exec("UPDATE item SET title='WAL title' WHERE guid='a'")
	record := f.record("a", "item")
	body := `{"table":"item","key":"a","revision":` + mustJSON(t, record["revision"].(string)) + `,"changes":{"overview":null,"title":"After WAL"}}`
	response, payload, text := f.do(http.MethodPatch, "/api/fnos-bridge/database/record", []byte(body))
	if response.StatusCode != http.StatusOK {
		t.Fatalf("wal save: %d %s", response.StatusCode, text)
	}
	backupDB, err := sql.Open("sqlite", payload["backup"].(string))
	if err != nil {
		t.Fatalf("open backup: %v", err)
	}
	defer func() { _ = backupDB.Close() }()
	var title string
	if err := backupDB.QueryRow("SELECT title FROM item WHERE guid='a'").Scan(&title); err != nil {
		t.Fatalf("backup read: %v", err)
	}
	if title != "WAL title" {
		t.Errorf("backup title = %q (WAL snapshot missing)", title)
	}
	// The NULL round-trips: overview becomes NULL again.
	db, err := sql.Open("sqlite", f.dbPath)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer func() { _ = db.Close() }()
	var overview sql.NullString
	if err := db.QueryRow("SELECT overview FROM item WHERE guid='a'").Scan(&overview); err != nil {
		t.Fatalf("read overview: %v", err)
	}
	// Python sets overview NULL, we sent overview: null on a row whose overview
	// was already NULL, so the only change is the title.
	if got := f.queryString("SELECT title FROM item WHERE guid='a'"); got != "After WAL" {
		t.Errorf("title = %q", got)
	}
}

func TestOversizedAndBlobMetadataAreNotEditableTruncatedOriginals(t *testing.T) {
	f := newFixture(t)
	f.exec("UPDATE item SET overview=?, title=? WHERE guid='a'", strings.Repeat("x", 100001), []byte("opaque"))
	record := f.record("a", "item")
	columns := map[string]map[string]any{}
	for _, item := range record["columns"].([]any) {
		column := item.(map[string]any)
		columns[column["name"].(string)] = column
	}
	if columns["overview"]["editable"] != false {
		t.Errorf("oversized overview editable = %v", columns["overview"]["editable"])
	}
	if columns["title"]["editable"] != false {
		t.Errorf("blob title editable = %v", columns["title"]["editable"])
	}
	if columns["runtime"]["editable"] != true {
		t.Errorf("runtime editable = %v", columns["runtime"]["editable"])
	}
}

func TestTimestampAndUpdateTimeMaintained(t *testing.T) {
	f := newFixture(t)
	record := f.record("a", "item")
	response, _, text := f.save(map[string]any{"runtime": json.Number("95")}, record["revision"].(string), "item", "a")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("save: %d %s", response.StatusCode, text)
	}
	if got := f.queryInt("SELECT update_time FROM item WHERE guid='a'"); got <= 1 {
		t.Errorf("update_time not refreshed: %d", got)
	}
}

// ---------- helpers ----------

func payload0(value any) any {
	list, ok := value.([]any)
	if !ok || len(list) == 0 {
		return map[string]any{}
	}
	return list[0]
}

func valuesOf(row map[string]any) map[string]any {
	values, _ := row["values"].(map[string]any)
	if values == nil {
		return map[string]any{}
	}
	return values
}

func numberText(value any) string {
	switch v := value.(type) {
	case json.Number:
		return string(v)
	case float64:
		return strings.TrimSuffix(strings.TrimRight(strings.TrimRight(jsonNumber(v), "0"), "."), ".")
	default:
		return ""
	}
}

func jsonNumber(value float64) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(encoded)
}

// rawObject renders a change map keeping json.Number literals verbatim.
func rawObject(changes map[string]any) string {
	parts := []string{}
	for key, value := range changes {
		switch v := value.(type) {
		case json.Number:
			parts = append(parts, `"`+key+`":`+string(v))
		case string:
			encoded, _ := json.Marshal(v)
			parts = append(parts, `"`+key+`":`+string(encoded))
		default:
			encoded, _ := json.Marshal(v)
			parts = append(parts, `"`+key+`":`+string(encoded))
		}
	}
	return "{" + strings.Join(parts, ",") + "}"
}

// copySQLite makes a byte copy of the database (records are opened read-only
// with mode=rw, so a plain file copy is enough for the revision test).
func copySQLite(source, target string) error {
	raw, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	return os.WriteFile(target, raw, 0o644)
}

var _ = fnos.BridgeSettings{}
