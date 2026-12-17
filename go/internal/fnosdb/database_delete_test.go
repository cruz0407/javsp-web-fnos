package fnosdb

import (
	"database/sql"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// Ports tests/test_fnos_database_delete.py.

func (f *fixture) preview(table, key string) map[string]any {
	f.t.Helper()
	response, payload, text := f.get("/api/fnos-bridge/database/delete-preview?table=" + table + "&key=" + key)
	if response.StatusCode != http.StatusOK {
		f.t.Fatalf("delete-preview %s/%s: %d %s", table, key, response.StatusCode, text)
	}
	return payload
}

func (f *fixture) remove(plan map[string]any) (*http.Response, map[string]any, string) {
	f.t.Helper()
	body := map[string]any{"table": plan["table"], "key": plan["key"], "revision": plan["revision"]}
	return f.do(http.MethodDelete, "/api/fnos-bridge/database/record", body)
}

func (f *fixture) seedRelations() {
	f.exec("CREATE TABLE item_tag (item_guid TEXT, tag TEXT)")
	f.exec("INSERT INTO item_person VALUES ('a','p'),('b','p')")
	f.exec("INSERT INTO item_tag VALUES ('a','tag-a'),('b','tag-b')")
}

func TestDeletesOnlyTargetAndItsLinksAndKeepsMediaAndBackup(t *testing.T) {
	f := newFixture(t)
	f.seedRelations()
	files := []string{}
	for _, name := range []string{"a.mp4", "a.nfo", "poster.jpg"} {
		path := filepath.Join(f.root, name)
		if err := os.WriteFile(path, []byte("original"), 0o644); err != nil {
			t.Fatalf("seed file: %v", err)
		}
		files = append(files, path)
	}
	plan := f.preview("item", "a")
	if plan["allowed"] != true {
		t.Fatalf("plan = %v", plan)
	}
	total := 0
	for _, item := range plan["related"].([]any) {
		total += int(asInt(item.(map[string]any)["count"]))
	}
	if total != 2 {
		t.Errorf("related total = %d", total)
	}
	response, payload, text := f.remove(plan)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("delete: %d %s", response.StatusCode, text)
	}
	if got := f.queryInt("SELECT COUNT(*) FROM item"); got != 1 {
		t.Errorf("item count = %d", got)
	}
	if got := f.queryString("SELECT guid FROM item"); got != "b" {
		t.Errorf("remaining guid = %q", got)
	}
	if got := f.queryInt("SELECT COUNT(*) FROM item_person WHERE item_guid='a'"); got != 0 {
		t.Errorf("item_person rows for a = %d", got)
	}
	if got := f.queryInt("SELECT COUNT(*) FROM item_person"); got != 1 {
		t.Errorf("item_person count = %d", got)
	}
	if got := f.queryInt("SELECT COUNT(*) FROM item_tag"); got != 1 {
		t.Errorf("item_tag count = %d", got)
	}
	if got := f.queryString("SELECT name FROM person WHERE guid='p'"); got != "Actor" {
		t.Errorf("person = %q", got)
	}
	backupDB, err := sql.Open("sqlite", payload["backup"].(string))
	if err != nil {
		t.Fatalf("open backup: %v", err)
	}
	defer func() { _ = backupDB.Close() }()
	var items, links int
	if err := backupDB.QueryRow("SELECT COUNT(*) FROM item").Scan(&items); err != nil {
		t.Fatalf("backup item count: %v", err)
	}
	if err := backupDB.QueryRow("SELECT COUNT(*) FROM item_person").Scan(&links); err != nil {
		t.Fatalf("backup link count: %v", err)
	}
	if items != 2 || links != 2 {
		t.Errorf("backup rows = %d items / %d links", items, links)
	}
	for _, path := range files {
		raw, err := os.ReadFile(path)
		if err != nil || string(raw) != "original" {
			t.Errorf("media file %s changed: %v", path, err)
		}
	}
	if asInt(payload["related_deleted"]) != 2 || asInt(payload["deleted"]) != 1 {
		t.Errorf("payload = %v", payload)
	}
}

func TestPersonRemovesLinksButPreservesMovies(t *testing.T) {
	f := newFixture(t)
	f.seedRelations()
	plan := f.preview("person", "p")
	if plan["allowed"] != true {
		t.Fatalf("plan = %v", plan)
	}
	response, _, text := f.remove(plan)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("delete person: %d %s", response.StatusCode, text)
	}
	if got := f.queryInt("SELECT COUNT(*) FROM item"); got != 2 {
		t.Errorf("item count = %d", got)
	}
	if got := f.queryInt("SELECT COUNT(*) FROM item_person"); got != 0 {
		t.Errorf("item_person count = %d", got)
	}
}

func TestRelationChangeAndRowChangeAreConflicts(t *testing.T) {
	f := newFixture(t)
	f.seedRelations()
	plan := f.preview("item", "a")
	f.exec("UPDATE item_tag SET tag='different' WHERE item_guid='a'")
	response, _, _ := f.remove(plan)
	if response.StatusCode != http.StatusConflict {
		t.Errorf("relation change = %d", response.StatusCode)
	}
	plan = f.preview("item", "a")
	f.exec("UPDATE item SET title='external' WHERE guid='a'")
	response, _, _ = f.remove(plan)
	if response.StatusCode != http.StatusConflict {
		t.Errorf("row change = %d", response.StatusCode)
	}
	if got := f.queryInt("SELECT COUNT(*) FROM item"); got != 2 {
		t.Errorf("item count = %d", got)
	}
}

func TestUnknownReferencesAndChildItemsBlockDeletion(t *testing.T) {
	f := newFixture(t)
	f.exec("CREATE TABLE watch_state (item_guid TEXT)")
	f.exec("INSERT INTO watch_state VALUES ('a')")
	f.exec("ALTER TABLE item ADD COLUMN parent_guid TEXT")
	f.exec("UPDATE item SET parent_guid='b' WHERE guid='a'")
	plan := f.preview("item", "a")
	if plan["allowed"] != false {
		t.Errorf("plan allowed = %v", plan)
	}
	blocked := asStrings(plan["blocked"])
	if !strings.Contains(strings.Join(blocked, "|"), "watch_state") {
		t.Errorf("blocked = %v", blocked)
	}
	response, _, _ := f.remove(plan)
	if response.StatusCode != http.StatusConflict {
		t.Errorf("blocked delete = %d", response.StatusCode)
	}
	parent := f.preview("item", "b")
	if parent["allowed"] != false {
		t.Errorf("parent plan allowed = %v", parent)
	}
}

func TestDeclaredForeignKeyToUnknownColumnAndDeleteTriggerBlock(t *testing.T) {
	f := newFixture(t)
	f.exec("CREATE TABLE extra (ref TEXT REFERENCES item(guid) ON DELETE CASCADE)")
	f.exec("INSERT INTO extra VALUES ('a')")
	if f.preview("item", "a")["allowed"] != false {
		t.Errorf("foreign key reference did not block deletion")
	}
	f.exec("DELETE FROM extra")
	f.exec("CREATE TRIGGER dangerous_delete AFTER DELETE ON item BEGIN DELETE FROM person; END")
	if f.preview("item", "a")["allowed"] != false {
		t.Errorf("delete trigger did not block deletion")
	}
	response, _, _ := f.remove(f.preview("item", "a"))
	if response.StatusCode != http.StatusConflict {
		t.Errorf("trigger delete = %d", response.StatusCode)
	}
}

func TestBackupFailureSyncAndAdminProtection(t *testing.T) {
	f := newFixture(t)
	plan := f.preview("item", "a")
	f.setSyncing(true)
	response, _, _ := f.remove(plan)
	if response.StatusCode != http.StatusConflict {
		t.Errorf("syncing delete = %d", response.StatusCode)
	}
	f.setSyncing(false)
	f.mu.Lock()
	f.backup = func(string) (string, error) { return "", errors.New("disk full") }
	f.mu.Unlock()
	response, _, _ = f.remove(plan)
	if response.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("backup failure delete = %d", response.StatusCode)
	}
	if got := f.queryInt("SELECT COUNT(*) FROM item"); got != 2 {
		t.Errorf("item count after failed backup = %d", got)
	}
	f.setRole("operator")
	response, _, _ = f.remove(plan)
	if response.StatusCode != http.StatusForbidden {
		t.Errorf("operator delete = %d", response.StatusCode)
	}
	response, _, _ = f.get("/api/fnos-bridge/database/delete-preview?table=item&key=a")
	if response.StatusCode != http.StatusForbidden {
		t.Errorf("operator preview = %d", response.StatusCode)
	}
}

func TestKnownLinksWithForeignKeysAreCleanedInTransaction(t *testing.T) {
	f := newFixture(t)
	f.exec("DROP TABLE item_person")
	f.exec("CREATE TABLE item_person (item_guid TEXT REFERENCES item(guid), person_guid TEXT)")
	f.exec("INSERT INTO item_person VALUES ('a','p'),('b','p')")
	plan := f.preview("item", "a")
	response, _, text := f.remove(plan)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("delete with fk: %d %s", response.StatusCode, text)
	}
	db, err := sql.Open("sqlite", f.dbPath)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.Query("PRAGMA foreign_key_check")
	if err != nil {
		t.Fatalf("fk check: %v", err)
	}
	defer func() { _ = rows.Close() }()
	if rows.Next() {
		t.Errorf("foreign_key_check reported violations")
	}
}

func TestReadonlyTableAndDuplicateGuidNeverDelete(t *testing.T) {
	f := newFixture(t)
	response, _, _ := f.get("/api/fnos-bridge/database/delete-preview?table=item_person&key=a")
	if response.StatusCode != http.StatusBadRequest {
		t.Errorf("readonly preview = %d", response.StatusCode)
	}
	response, _, _ = f.get("/api/fnos-bridge/database/delete-preview?table=person&key=duplicate")
	if response.StatusCode != http.StatusConflict {
		t.Errorf("duplicate guid preview = %d", response.StatusCode)
	}
}

func TestDeletePayloadShapeValidation(t *testing.T) {
	f := newFixture(t)
	for _, body := range []any{
		map[string]any{"table": "item", "key": "a"},
		map[string]any{"table": "item", "key": "a", "revision": ""},
		map[string]any{"table": "item", "key": "a", "revision": "x", "extra": "1"},
		map[string]any{"table": 1, "key": "a", "revision": "x"},
		map[string]any{"table": "item", "key": strings.Repeat("k", 501), "revision": "x"},
	} {
		response, payload, text := f.do(http.MethodDelete, "/api/fnos-bridge/database/record", body)
		if response.StatusCode != http.StatusBadRequest {
			t.Errorf("delete %v = %d %s", body, response.StatusCode, text)
		}
		if payload["detail"] != "删除请求格式不正确。" {
			t.Errorf("detail = %v", payload["detail"])
		}
	}
	for _, body := range []any{
		map[string]any{"table": "item", "key": "a", "revision": "x"},
		map[string]any{"table": "item", "key": "a", "revision": "x", "changes": map[string]any{}, "extra": 1},
		map[string]any{"table": "item", "key": "a", "revision": 5, "changes": map[string]any{"title": "x"}},
	} {
		response, payload, text := f.do(http.MethodPatch, "/api/fnos-bridge/database/record", body)
		if response.StatusCode != http.StatusBadRequest {
			t.Errorf("patch %v = %d %s", body, response.StatusCode, text)
		}
		if payload["detail"] != "编辑请求格式不正确。" {
			t.Errorf("detail = %v", payload["detail"])
		}
	}
	// Read-only guard happens before the payload shape check.
	f.setRole("operator")
	response, _, _ := f.do(http.MethodDelete, "/api/fnos-bridge/database/record", map[string]any{})
	if response.StatusCode != http.StatusForbidden {
		t.Errorf("operator delete = %d", response.StatusCode)
	}
}

func asStrings(value any) []string {
	list, _ := value.([]any)
	out := make([]string, 0, len(list))
	for _, item := range list {
		out = append(out, asText(item))
	}
	sort.Strings(out)
	return out
}
