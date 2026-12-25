package artwork

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

// TestRecordMemoRejectsStaleWriteAfterInvalidate pins the L-4 generation
// guard: a read that started before invalidateRecordMemo must not write its
// old record back into the memo after the invalidation.
func TestRecordMemoRejectsStaleWriteAfterInvalidate(t *testing.T) {
	service := New(Deps{DataDir: t.TempDir(), Tasks: newFakeRepo()})
	started := make(chan struct{})
	release := make(chan struct{})
	done := make(chan struct{})
	var stale map[string]any
	var staleErr error
	go func() {
		defer close(done)
		stale, staleErr = service.memoizeRecord("catalog-detail", "film-race", func() (map[string]any, error) {
			close(started)
			<-release
			return map[string]any{"id": "film-race", "plot": "旧简介"}, nil
		})
	}()
	<-started
	service.invalidateRecordMemo("film-race")
	close(release)
	<-done
	if staleErr != nil || stale == nil || stale["plot"] != "旧简介" {
		t.Fatalf("in-flight load = %v err=%v", stale, staleErr)
	}
	loads := 0
	got, err := service.memoizeRecord("catalog-detail", "film-race", func() (map[string]any, error) {
		loads++
		return map[string]any{"id": "film-race", "plot": "新简介"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if loads != 1 || got["plot"] != "新简介" {
		t.Fatalf("stale concurrent load repopulated memo: loads=%d got=%v", loads, got)
	}
}

// TestUpdateCatalogCopySQLBumpsRevisionAndRejectsStaleMemo reproduces the L-4
// window: an in-flight record read started before the direct-SQL commit is
// released after it. The memo must not serve the old record afterwards, and
// the TaskStore write revision must move so revision-keyed entries invalidate
// immediately.
func TestUpdateCatalogCopySQLBumpsRevisionAndRejectsStaleMemo(t *testing.T) {
	f := newTestFixture(t)
	if err := os.MkdirAll(f.dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(f.dataDir, "tasks.db"))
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
	summaryB, _ := encodeJSONMap(summary)
	payloadB, _ := encodeJSONMap(payload)
	if _, err := db.Exec("INSERT INTO library_films VALUES (?,?,?)", "film-sql", summaryB, payloadB); err != nil {
		t.Fatal(err)
	}
	f.service.deps.DB = db
	ctx := context.Background()

	readFilm := func() map[string]any {
		t.Helper()
		var summaryText string
		if err := db.QueryRow("SELECT summary FROM library_films WHERE id='film-sql'").Scan(&summaryText); err != nil {
			t.Fatal(err)
		}
		return decodeJSONMap(summaryText)
	}
	plotOf := func(record map[string]any) string {
		t.Helper()
		progress := nestedMap(record, "progress", false)
		metadata := nestedMap(progress, "metadata", false)
		return stringOf(metadata["plot"])
	}

	// Start a record load that reads the pre-commit value and blocks until the
	// direct-SQL update has committed and invalidated the memo.
	started := make(chan struct{})
	release := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = f.service.memoizeRecord("catalog-detail", "film-sql", func() (map[string]any, error) {
			old := readFilm()
			close(started)
			<-release
			return old, nil
		})
	}()
	<-started
	revBefore := f.repo.StoreRevision()
	updated, err := f.service.updateCatalogCopy(ctx, "film-sql", map[string]string{"plot": "新简介"})
	if err != nil || updated == nil {
		t.Fatalf("updateCatalogCopy: %v err=%v", updated, err)
	}
	if f.repo.StoreRevision() <= revBefore {
		t.Fatalf("TaskStore revision did not move after direct-SQL catalog write: %d -> %d", revBefore, f.repo.StoreRevision())
	}
	close(release)
	<-done

	loads := 0
	got, err := f.service.memoizeRecord("catalog-detail", "film-sql", func() (map[string]any, error) {
		loads++
		return readFilm(), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if loads != 1 || plotOf(got) != "新简介" {
		t.Fatalf("post-commit memo served stale record: loads=%d plot=%q", loads, plotOf(got))
	}

	// A second update must invalidate the freshly cached value immediately too
	// (no 5s TTL wait).
	revBefore = f.repo.StoreRevision()
	if _, err := f.service.updateCatalogCopy(ctx, "film-sql", map[string]string{"plot": "第三简介"}); err != nil {
		t.Fatal(err)
	}
	if f.repo.StoreRevision() <= revBefore {
		t.Fatal("TaskStore revision did not move on the second write")
	}
	loads = 0
	got, err = f.service.memoizeRecord("catalog-detail", "film-sql", func() (map[string]any, error) {
		loads++
		return readFilm(), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if loads != 1 || plotOf(got) != "第三简介" {
		t.Fatalf("update did not invalidate cached memo: loads=%d plot=%q", loads, plotOf(got))
	}
}
