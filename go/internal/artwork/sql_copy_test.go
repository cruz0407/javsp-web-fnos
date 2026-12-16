package artwork

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

func TestUpdateCatalogCopySQLPath(t *testing.T) {
	f := newTestFixture(t)
	if err := os.MkdirAll(f.dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(f.dataDir, "tasks.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE TABLE library_films (id TEXT PRIMARY KEY, summary TEXT, payload TEXT)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE task_store_meta (key TEXT PRIMARY KEY, value TEXT)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO task_store_meta VALUES ('library_revision_v1','0')"); err != nil {
		t.Fatal(err)
	}
	summary := map[string]any{
		"id": "film-sql", "title": "旧标题", "name": "旧标题", "status": "succeeded",
		"progress": map[string]any{
			"metadata": map[string]any{"dvdid": "SQL-1", "plot": "旧简介", "title": "旧标题"},
			"output":   map[string]any{"save_dir": f.saveDir},
		},
	}
	payload := map[string]any{
		"id": "film-sql", "status": "succeeded", "input_directory": f.video,
		"progress": map[string]any{
			"metadata": map[string]any{"dvdid": "SQL-1", "plot": "旧简介"},
		},
	}
	summaryB, _ := json.Marshal(summary)
	payloadB, _ := json.Marshal(payload)
	if _, err := db.Exec("INSERT INTO library_films VALUES (?,?,?)", "film-sql", string(summaryB), string(payloadB)); err != nil {
		t.Fatal(err)
	}
	f.service.deps.DB = db
	ctx := context.Background()

	if updated, err := f.service.updateCatalogCopy(ctx, "missing", map[string]string{"plot": "x"}); err != nil || updated != nil {
		t.Errorf("missing film update = %v err=%v", updated, err)
	}
	updated, err := f.service.updateCatalogCopy(ctx, "film-sql", map[string]string{"plot": "新简介", "title": "新标题"})
	if err != nil || updated == nil {
		t.Fatalf("updateCatalogCopy: %v err=%v", updated, err)
	}
	var summaryText, payloadText string
	if err := db.QueryRow("SELECT summary,payload FROM library_films WHERE id='film-sql'").Scan(&summaryText, &payloadText); err != nil {
		t.Fatal(err)
	}
	var gotSummary, gotPayload map[string]any
	_ = json.Unmarshal([]byte(summaryText), &gotSummary)
	_ = json.Unmarshal([]byte(payloadText), &gotPayload)
	if gotSummary["title"] != "新标题" || gotSummary["name"] != "新标题" {
		t.Errorf("summary title/name = %v/%v", gotSummary["title"], gotSummary["name"])
	}
	if asMap(gotSummary["metadata_override"])["plot"] != "新简介" || asMap(gotSummary["metadata_override"])["title"] != "新标题" {
		t.Errorf("summary override = %v", gotSummary["metadata_override"])
	}
	if asMap(asMap(gotSummary["progress"])["metadata"])["plot"] != "新简介" {
		t.Errorf("summary metadata = %v", asMap(gotSummary["progress"])["metadata"])
	}
	if asMap(gotPayload["metadata_override"])["plot"] != "新简介" || asMap(gotPayload["metadata_override"])["title"] != "新标题" {
		t.Errorf("payload override = %v", gotPayload["metadata_override"])
	}
	if asMap(asMap(gotPayload["progress"])["metadata"])["plot"] != "新简介" {
		t.Errorf("payload metadata = %v", asMap(gotPayload["progress"])["metadata"])
	}
	if stringOf(gotSummary["updated_at"]) == "" || stringOf(gotPayload["updated_at"]) == "" {
		t.Errorf("updated_at missing: %v / %v", gotSummary["updated_at"], gotPayload["updated_at"])
	}
	var revision string
	if err := db.QueryRow("SELECT value FROM task_store_meta WHERE key='library_revision_v1'").Scan(&revision); err != nil || revision != "1" {
		t.Errorf("library_revision_v1 = %q err=%v, want 1", revision, err)
	}
}
