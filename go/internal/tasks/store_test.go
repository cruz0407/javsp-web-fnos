package tasks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const sampleMetadataEvent = `JAVSP_PROGRESS {"stage":"metadata","title":"Title","dvdid":"ABC-123"}`

func storeTestItem(temp, id, status string, extra map[string]any) Task {
	task := Task{
		"id": id, "created_at": "2026-09-23T12:00:00+00:00", "status": status,
		"input_directory": filepath.Join(temp, "mount", id+".mp4"),
		"file_name":       id, "size_bytes": int64(1 << 30),
		"log_tail": []any{sampleMetadataEvent},
	}
	for k, v := range extra {
		task[k] = v
	}
	return task
}

func openTestStore(t *testing.T) (*TaskStore, string) {
	t.Helper()
	dir := t.TempDir()
	store, err := OpenTaskStore(dir)
	if err != nil {
		t.Fatalf("OpenTaskStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	// Fixtures set file mtimes with os.Chtimes; emulating a filesystem without
	// birth time keeps those fixtures deterministic on platforms that expose
	// btime. Tests that exercise birth time or repair records set their own
	// StatFunc after opening the store.
	store.mediaTimes.SetStatFunc(func(string) (int64, bool) { return 0, false })
	return store, dir
}

func TestSchemaPragmasAndSixTables(t *testing.T) {
	store, _ := openTestStore(t)
	ctx := context.Background()
	var journal string
	if err := store.DB().QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journal); err != nil {
		t.Fatal(err)
	}
	if strings.ToLower(journal) != "wal" {
		t.Fatalf("journal_mode=%q want wal", journal)
	}
	var fk int
	conn, err := store.DB().Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys=ON"); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fk); err != nil || fk != 1 {
		t.Fatalf("foreign_keys=%d err=%v", fk, err)
	}
	rows, err := conn.QueryContext(ctx, "SELECT name FROM sqlite_master WHERE type='table' ORDER BY name")
	if err != nil {
		t.Fatal(err)
	}
	tables := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables[name] = true
	}
	rows.Close()
	for _, want := range []string{"task_store_meta", "tasks", "task_logs", "library_films", "film_added", "film_collection"} {
		if !tables[want] {
			t.Errorf("missing table %s (have %v)", want, tables)
		}
	}
	if len(tables) != 6 {
		t.Errorf("expected 6 tables, got %d: %v", len(tables), tables)
	}
	indexRows, err := conn.QueryContext(ctx, "SELECT name, sql FROM sqlite_master WHERE type='index' AND name LIKE 'tasks_%'")
	if err != nil {
		t.Fatal(err)
	}
	indexes := map[string]string{}
	for indexRows.Next() {
		var name string
		var ddl sql.NullString
		if err := indexRows.Scan(&name, &ddl); err != nil {
			t.Fatal(err)
		}
		indexes[name] = ddl.String
	}
	indexRows.Close()
	for _, want := range []string{"tasks_created", "tasks_status", "tasks_selection", "tasks_active_flags"} {
		if _, ok := indexes[want]; !ok {
			t.Errorf("missing index %s", want)
		}
	}
	if !strings.Contains(indexes["tasks_selection"], "json_extract") {
		t.Errorf("tasks_selection lacks json_extract: %s", indexes["tasks_selection"])
	}
	if !strings.Contains(indexes["tasks_active_flags"], "WHERE") {
		t.Errorf("tasks_active_flags is not partial: %s", indexes["tasks_active_flags"])
	}
	var folded string
	if err := conn.QueryRowContext(ctx, "SELECT casefold('AbC Ä')").Scan(&folded); err != nil {
		t.Fatal(err)
	}
	if folded != "abc ä" {
		t.Fatalf("casefold=%q", folded)
	}
	for _, marker := range []string{"json_imported", "library_films_imported", "film_added_v1", "sources_migrated"} {
		var value string
		if err := conn.QueryRowContext(ctx, "SELECT value FROM task_store_meta WHERE key=?", marker).Scan(&value); err != nil {
			t.Errorf("missing marker %s: %v", marker, err)
		}
	}
}

func TestUpsertLoadLogsSeparationAndConcurrentWrites(t *testing.T) {
	store, temp := openTestStore(t)
	ctx := context.Background()
	records := make([]Task, 0, 20)
	for i := 0; i < 20; i++ {
		records = append(records, storeTestItem(temp, itoa(i), TaskSucceeded, nil))
	}
	if err := store.Replace(ctx, records); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for worker := 0; worker < 4; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := worker; i < 20; i += 4 {
				record := storeTestItem(temp, itoa(i), TaskSucceeded, map[string]any{"error": itoa(i)})
				if err := store.Upsert(ctx, record); err != nil {
					errs <- err
					return
				}
			}
		}(worker)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	loaded, err := store.Load(ctx, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded) != 20 {
		t.Fatalf("len=%d", len(loaded))
	}
	for _, record := range loaded {
		if record.String("error") != record.ID() {
			t.Errorf("error=%q id=%s", record.String("error"), record.ID())
		}
	}
	var payloadText string
	if err := store.DB().QueryRowContext(ctx, "SELECT payload FROM tasks LIMIT 1").Scan(&payloadText); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(payloadText, "log_tail") {
		t.Fatalf("payload leaked log_tail: %s", payloadText)
	}
	var logCount int
	if err := store.DB().QueryRowContext(ctx, "SELECT count(*) FROM task_logs").Scan(&logCount); err != nil || logCount != 20 {
		t.Fatalf("task_logs=%d err=%v", logCount, err)
	}
	if ok, err := store.Delete(ctx, itoa(1)); err != nil || !ok {
		t.Fatalf("delete=%v err=%v", ok, err)
	}
	if err := store.DB().QueryRowContext(ctx, "SELECT count(*) FROM task_logs").Scan(&logCount); err != nil || logCount != 19 {
		t.Fatalf("task_logs after delete=%d err=%v", logCount, err)
	}
}

func itoa(i int) string { return fmtInt(i) }

func fmtInt(i int) string {
	if i == 0 {
		return "0"
	}
	neg := i < 0
	if neg {
		i = -i
	}
	buf := [20]byte{}
	pos := len(buf)
	for i > 0 {
		pos--
		buf[pos] = byte('0' + i%10)
		i /= 10
	}
	if neg {
		pos--
		buf[pos] = '-'
	}
	return string(buf[pos:])
}

func TestJSONImportBackupInvalidAndDuplicate(t *testing.T) {
	// Valid import + backup + deleted history does not reappear.
	dir := t.TempDir()
	record := storeTestItem(dir, "one", TaskSucceeded, nil)
	content, _ := DumpJSON([]Task{record})
	tasksFile := filepath.Join(dir, FileTasksJSON)
	if err := os.WriteFile(tasksFile, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := OpenTaskStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	loaded, err := store.Load(ctx, nil, true)
	if err != nil || len(loaded) != 1 {
		t.Fatalf("loaded=%v err=%v", loaded, err)
	}
	if loaded[0].String("source") != "manual" {
		t.Fatalf("source=%q want manual", loaded[0].String("source"))
	}
	backup, err := os.ReadFile(filepath.Join(dir, DirTasksDBBackupName))
	if err != nil || string(backup) != content {
		t.Fatalf("backup mismatch err=%v got=%s want=%s", err, backup, content)
	}
	if _, err := store.Delete(ctx, "one"); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenTaskStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	empty, err := reopened.Load(ctx, nil, true)
	if err != nil || len(empty) != 0 {
		t.Fatalf("deleted history reappeared: %v err=%v", empty, err)
	}
	current, _ := os.ReadFile(tasksFile)
	if string(current) != content {
		t.Fatalf("tasks.json modified")
	}

	// Invalid JSON must fail closed without marking import complete.
	invalidDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(invalidDir, FileTasksJSON), []byte("{broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	if badStore, err := OpenTaskStore(invalidDir); err == nil {
		_ = badStore.Close()
		t.Fatal("expected invalid tasks.json to fail")
	}
	validContent, _ := DumpJSON([]Task{storeTestItem(invalidDir, "fixed", TaskSucceeded, nil)})
	if err := os.WriteFile(filepath.Join(invalidDir, FileTasksJSON), []byte(validContent), 0o644); err != nil {
		t.Fatal(err)
	}
	fixedStore, err := OpenTaskStore(invalidDir)
	if err != nil {
		t.Fatalf("reopen after fixing tasks.json: %v", err)
	}
	fixedItems, _ := fixedStore.Load(ctx, nil, true)
	if len(fixedItems) != 1 {
		t.Fatalf("fixed items=%d", len(fixedItems))
	}
	_ = fixedStore.Close()

	// Duplicate IDs abort import.
	dupDir := t.TempDir()
	same := storeTestItem(dupDir, "dup", TaskSucceeded, nil)
	dupContent, _ := DumpJSON([]Task{same, same})
	if err := os.WriteFile(filepath.Join(dupDir, FileTasksJSON), []byte(dupContent), 0o644); err != nil {
		t.Fatal(err)
	}
	if dupStore, err := OpenTaskStore(dupDir); err == nil {
		_ = dupStore.Close()
		t.Fatal("expected duplicate import failure")
	} else if !strings.Contains(err.Error(), "重复") {
		t.Fatalf("duplicate error=%v", err)
	}
}

func TestSourcesMigrationFromSchedulesAndHistory(t *testing.T) {
	dir := t.TempDir()
	schedules := map[string]any{"schedules": []any{map[string]any{
		"id": "sched", "cron": "0 2 * * *", "input_directory": "/x", "enabled": true,
		"runs": []any{map[string]any{"id": "run1", "started_at": "t", "result": "ok", "task_ids": []any{"s1"}}},
	}}}
	schedJSON, _ := DumpJSON(schedules)
	if err := os.WriteFile(filepath.Join(dir, FileAutoScrapeSchedules), []byte(schedJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	history := map[string]any{"dl1": map[string]any{"task_ids": []any{"d1"}}}
	historyJSON, _ := DumpJSON(history)
	if err := os.WriteFile(filepath.Join(dir, FileAutoScrapeHistory), []byte(historyJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	records := []Task{
		storeTestItem(dir, "s1", TaskSucceeded, nil),
		storeTestItem(dir, "d1", TaskSucceeded, nil),
		storeTestItem(dir, "other", TaskSucceeded, nil),
	}
	content, _ := DumpJSON(records)
	if err := os.WriteFile(filepath.Join(dir, FileTasksJSON), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := OpenTaskStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	for id, want := range map[string]string{"s1": "schedule", "d1": "download", "other": "manual"} {
		record, _ := store.Record(ctx, id, false)
		if record.String("source") != want {
			t.Errorf("%s source=%q want %q", id, record.String("source"), want)
		}
	}
}

func TestUpsertManyAtomic(t *testing.T) {
	store, temp := openTestStore(t)
	ctx := context.Background()
	if err := store.Upsert(ctx, storeTestItem(temp, "existing", TaskSucceeded, nil)); err != nil {
		t.Fatal(err)
	}
	err := store.UpsertMany(ctx, []Task{storeTestItem(temp, "new", TaskSucceeded, nil), nil})
	if err == nil {
		t.Fatal("expected error for nil item")
	}
	items, _ := store.Load(ctx, nil, true)
	if len(items) != 1 || items[0].ID() != "existing" {
		t.Fatalf("items=%v", items)
	}
}

func TestGlobalFiltersBeforePaginationAndQueueOrder(t *testing.T) {
	store, temp := openTestStore(t)
	ctx := context.Background()
	records := make([]Task, 0, 120)
	for i := 0; i < 120; i++ {
		records = append(records, storeTestItem(temp, itoa(i), TaskSucceeded, map[string]any{"source": "manual"}))
	}
	records[110]["metadata_override"] = map[string]any{"title": "Hidden unique title", "actress": []any{"Alice"}}
	records[111]["status"] = TaskRunning
	records[111]["created_at"] = "2020-01-01T00:00:00Z"
	if err := store.Replace(ctx, records); err != nil {
		t.Fatal(err)
	}
	page, err := store.Page(ctx, TaskFilters{View: "manual", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	items := page["items"].([]map[string]any)
	if len(items) == 0 || items[0]["id"] != "111" {
		t.Fatalf("queue order first=%v", items)
	}
	if anyInt(page["total"]) != 120 {
		t.Fatalf("total=%v", page["total"])
	}
	queryPage, err := store.Page(ctx, TaskFilters{View: "manual", Limit: 10, Query: "alice", Field: "actress"})
	if err != nil {
		t.Fatal(err)
	}
	queryItems := queryPage["items"].([]map[string]any)
	if len(queryItems) != 1 || queryItems[0]["id"] != "110" {
		t.Fatalf("query items=%v", queryItems)
	}
	sizeMin := 1025
	sizePage, err := store.Page(ctx, TaskFilters{SizeMin: &sizeMin, Limit: 10})
	if err != nil || anyInt(sizePage["total"]) != 0 {
		t.Fatalf("size page total=%v err=%v", sizePage["total"], err)
	}
	datePage, err := store.Page(ctx, TaskFilters{DateFrom: "2026-01-01T00:00:00Z", Limit: 10})
	if err != nil || anyInt(datePage["total"]) != 119 {
		t.Fatalf("date page total=%v err=%v", datePage["total"], err)
	}
	offsetPage, err := store.Page(ctx, TaskFilters{Offset: 9999, Limit: 10})
	if err != nil || anyInt(offsetPage["offset"]) != 110 {
		t.Fatalf("offset=%v err=%v", offsetPage["offset"], err)
	}
}

func TestOverviewGroupsBeforePaginationAndMetrics(t *testing.T) {
	store, temp := openTestStore(t)
	ctx := context.Background()
	records := make([]Task, 0, 31)
	for i := 0; i < 30; i++ {
		records = append(records, storeTestItem(temp, itoa(i), TaskSucceeded, map[string]any{
			"image_sources": map[string]any{"cover_urls": []any{"https://example.test/cover"}},
		}))
	}
	for i := 0; i < 3; i++ {
		records[i]["image_output"] = map[string]any{"save_dir": "/shared", "fanart_file": "/shared/fanart.jpg"}
	}
	records[1]["status"] = TaskFailed
	records = append(records, storeTestItem(temp, "active", TaskQueued, nil))
	if err := store.Replace(ctx, records); err != nil {
		t.Fatal(err)
	}
	result, err := store.Page(ctx, TaskFilters{View: "overview", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if anyInt(result["total"]) != 28 {
		t.Fatalf("total=%v want 28", result["total"])
	}
	metrics := result["metrics"].(map[string]any)
	if anyInt(metrics["total"]) != 31 || anyInt(metrics["running"]) != 1 {
		t.Fatalf("metrics=%v", metrics)
	}
	combined := make([]map[string]any, 0)
	for _, offset := range []int{0, 10, 20} {
		page, err := store.Page(ctx, TaskFilters{View: "overview", Limit: 10, Offset: offset})
		if err != nil {
			t.Fatal(err)
		}
		combined = append(combined, page["items"].([]map[string]any)...)
	}
	if len(combined) != 28 {
		t.Fatalf("combined len=%d", len(combined))
	}
	foundGroup := false
	for _, item := range combined {
		if ids := ToStrings(item["task_ids"]); len(ids) == 3 {
			foundGroup = true
			set := map[string]bool{}
			for _, id := range ids {
				set[id] = true
			}
			if !set["0"] || !set["1"] || !set["2"] {
				t.Fatalf("group ids=%v", ids)
			}
			if rawString(item, "status") != "succeeded" {
				t.Fatalf("representative status=%v", item["status"])
			}
		}
	}
	if !foundGroup {
		t.Fatal("shared group not found")
	}
}

func TestOverviewCoverGroupsAndWalls(t *testing.T) {
	store, temp := openTestStore(t)
	ctx := context.Background()
	records := make([]Task, 0, 6)
	for i := 0; i < 6; i++ {
		records = append(records, storeTestItem(temp, itoa(i), TaskSucceeded, map[string]any{
			"image_sources": map[string]any{"cover_urls": []any{"https://example.test/cover"}},
		}))
	}
	details := []struct {
		actress  []any
		producer string
		date     string
		folder   string
	}{
		{[]any{"Alice", "Bea"}, "S1", "2024-01-02", `D:\Media\JAV\A`},
		{[]any{"Alice"}, "S1", "2023-05-06", `D:/Media/JAV/B`},
		{[]any{"Bea"}, "Moodyz", "2023", "/other/C"},
		{[]any{}, "", "unknown", "/media/jav/D"},
		{[]any{"Alice"}, "S1", "2024-03-04", "/shared"},
		{[]any{"Alice"}, "S1", "2024-03-04", "/shared"},
	}
	for i, detail := range details {
		records[i]["metadata_override"] = map[string]any{
			"title": itoa(i), "actress": detail.actress, "producer": detail.producer,
			"publish_date": detail.date, "dvdid": "ABC-" + itoa(i),
		}
		records[i]["image_output"] = map[string]any{"save_dir": detail.folder, "fanart_file": detail.folder + "/fanart.jpg"}
	}
	if err := store.Replace(ctx, records); err != nil {
		t.Fatal(err)
	}
	actress, err := store.OverviewGroups(ctx, "actress", 0, 24, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	all := MapValue(actress["all"])
	if anyInt(all["count"]) != 5 {
		t.Fatalf("all count=%v", all["count"])
	}
	groups := actress["groups"].([]map[string]any)
	if len(groups) != 3 {
		t.Fatalf("actress groups=%v", groups)
	}
	got := []string{}
	for _, g := range groups {
		got = append(got, rawString(g, "name")+":"+itoa(anyInt(g["count"])))
	}
	want := []string{"Alice:3", "Bea:2", "未知女优:1"}
	for i := range want {
		if i >= len(got) || got[i] != want[i] {
			t.Fatalf("actress groups=%v want %v", got, want)
		}
	}
	year, _ := store.OverviewGroups(ctx, "year", 0, 24, "", nil)
	yearGroups := year["groups"].([]map[string]any)
	yearKeys := []string{rawString(yearGroups[0], "key"), rawString(yearGroups[1], "key"), rawString(yearGroups[2], "key")}
	if strings.Join(yearKeys, ",") != "2024,2023," {
		t.Fatalf("year keys=%v", yearKeys)
	}
	producer, _ := store.OverviewGroups(ctx, "producer", 0, 24, "mood", nil)
	producerGroups := producer["groups"].([]map[string]any)
	if len(producerGroups) != 1 || rawString(producerGroups[0], "name") != "Moodyz" {
		t.Fatalf("producer groups=%v", producerGroups)
	}
	libraries := []map[string]any{
		{"key": "srv:lib", "name": "影片", "roots": []any{"d:/media/jav"}},
		{"key": "srv:empty", "name": "空库", "roots": []any{"/nowhere"}},
	}
	libraryGroupsResult, _ := store.OverviewGroups(ctx, "library", 0, 24, "", libraries)
	libraryGroups := libraryGroupsResult["groups"].([]map[string]any)
	if len(libraryGroups) != 2 || rawString(libraryGroups[0], "name") != "影片" || anyInt(libraryGroups[0]["count"]) != 2 ||
		rawString(libraryGroups[1], "name") != "空库" || anyInt(libraryGroups[1]["count"]) != 0 {
		t.Fatalf("library groups=%v", libraryGroups)
	}
	wall := func(filters TaskFilters) map[string]bool {
		filters.View = "overview"
		filters.Limit = 20
		page, err := store.Page(ctx, filters)
		if err != nil {
			t.Fatalf("page: %v", err)
		}
		out := map[string]bool{}
		for _, item := range page["items"].([]map[string]any) {
			id := rawString(item, "id")
			out[id] = true
			for _, member := range ToStrings(item["task_ids"]) {
				if member == id {
					// representative id is included; other member ids are accessible via task_ids.
					_ = member
				}
			}
		}
		return out
	}
	expectSet := func(gotMap map[string]bool, wantIDs ...string) {
		if len(gotMap) != len(wantIDs) {
			t.Fatalf("set=%v want %v", gotMap, wantIDs)
		}
		for _, id := range wantIDs {
			if !gotMap[id] {
				t.Fatalf("set=%v missing %s", gotMap, id)
			}
		}
	}
	// representative ids: shared group representative is 4 (first by created_at/id).
	expectSet(wall(TaskFilters{GroupBy: "actress", Group: "Alice"}), "0", "1", "4")
	expectSet(wall(TaskFilters{GroupBy: "actress", Group: "Bea"}), "0", "2")
	expectSet(wall(TaskFilters{GroupBy: "actress", Group: ""}), "3")
	expectSet(wall(TaskFilters{GroupBy: "year", Group: "2023"}), "1", "2")
	expectSet(wall(TaskFilters{GroupBy: "year", Group: ""}), "3")
	expectSet(wall(TaskFilters{GroupBy: "library", Group: "srv:lib", GroupRoots: []string{"D:/Media/JAV"}}), "0", "1")
	expectSet(wall(TaskFilters{GroupBy: "library", Group: "x", GroupRoots: nil}))
}

func TestActressAndSeriesGroupKeys(t *testing.T) {
	store, temp := openTestStore(t)
	ctx := context.Background()
	names := map[string][]any{"a": {"Alice", "Bea & 花子"}, "b": {"Alice / 爱丽丝"}, "c": {"  Alice  "}, "d": {}}
	records := make([]Task, 0)
	for _, id := range []string{"a", "b", "c", "d"} {
		record := storeTestItem(temp, id, TaskSucceeded, map[string]any{
			"image_sources":     map[string]any{"cover_urls": []any{"https://example.test/cover"}},
			"metadata_override": map[string]any{"title": id, "actress": names[id]},
		})
		records = append(records, record)
	}
	if err := store.Replace(ctx, records); err != nil {
		t.Fatal(err)
	}
	groupsResult, _ := store.OverviewGroups(ctx, "actress", 0, 24, "", nil)
	counts := map[string]int{}
	for _, g := range groupsResult["groups"].([]map[string]any) {
		counts[rawString(g, "key")] = anyInt(g["count"])
	}
	for key, want := range map[string]int{"Alice": 2, "Bea & 花子": 1, "Alice / 爱丽丝": 1, "": 1} {
		if counts[key] != want {
			t.Errorf("actress key %q count=%d want %d (all=%v)", key, counts[key], want, counts)
		}
	}

	// Series grouping follows the leading Latin letters and never merges CJOD/CJODE.
	seriesValues := map[string][3]string{
		"a": {"CJOD-522", "旧系列甲", "放映室"},
		"b": {"cjod-001", "海岸系列", "北岸制作"},
		"c": {"CJODE-001", "海岸系列", "放映室"},
		"d": {"ABC2-009", "", ""},
		"e": {"123-456", "旧系列乙", "放映室"},
		"f": {"  CJOD-777  ", "海底系列", ""},
	}
	seriesRecords := make([]Task, 0)
	for id, tuple := range seriesValues {
		event := `JAVSP_PROGRESS ` + mustJSON(map[string]any{
			"stage": "metadata", "title": id, "dvdid": tuple[0], "series": tuple[1], "producer": tuple[2],
		})
		record := storeTestItem(temp, id, TaskSucceeded, map[string]any{
			"image_sources": map[string]any{"cover_urls": []any{"https://example.test/cover"}},
			"log_tail":      []any{event},
		})
		seriesRecords = append(seriesRecords, record)
	}
	if err := store.Replace(ctx, seriesRecords); err != nil {
		t.Fatal(err)
	}
	seriesResult, _ := store.OverviewGroups(ctx, "series", 0, 24, "", nil)
	seriesCounts := map[string]int{}
	for _, g := range seriesResult["groups"].([]map[string]any) {
		if rawString(g, "name") != rawString(g, "key") || rawString(g, "producer") != "" {
			t.Errorf("series entry shape wrong: %v", g)
		}
		seriesCounts[rawString(g, "key")] = anyInt(g["count"])
	}
	for key, want := range map[string]int{"CJOD": 3, "CJODE": 1, "ABC": 1} {
		if seriesCounts[key] != want {
			t.Errorf("series key %q count=%d want %d (all=%v)", key, seriesCounts[key], want, seriesCounts)
		}
	}
	if _, exists := seriesCounts[""]; exists {
		t.Errorf("empty series key should not be grouped: %v", seriesCounts)
	}
	wall := func(prefix string) map[string]bool {
		page, err := store.Page(ctx, TaskFilters{View: "overview", Limit: 20, GroupBy: "series", Group: prefix})
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		for _, item := range page["items"].([]map[string]any) {
			out[rawString(item, "id")] = true
		}
		return out
	}
	for _, prefix := range []string{"CJOD", "cjod"} {
		got := wall(prefix)
		if len(got) != 3 || !got["a"] || !got["b"] || !got["f"] {
			t.Errorf("series wall %q=%v", prefix, got)
		}
	}
	if got := wall("CJODE"); len(got) != 1 || !got["c"] {
		t.Errorf("CJODE wall=%v", got)
	}
	if got := wall("CJODX"); len(got) != 0 {
		t.Errorf("CJODX wall=%v", got)
	}
	// Raw log metadata series remains untouched in the stored summary.
	detail, _ := store.CatalogDetail(ctx, "a")
	progress := MapValue(detail["progress"])
	metadata := MapValue(progress["metadata"])
	if rawString(metadata, "series") != "旧系列甲" {
		t.Fatalf("stored series=%v", metadata)
	}
}

func mustJSON(v any) string {
	encoded, err := DumpJSON(v)
	if err != nil {
		panic(err)
	}
	return encoded
}

func TestSelectionAndDeleteSelectedBatchParity(t *testing.T) {
	store, temp := openTestStore(t)
	ctx := context.Background()
	record := func(id, status, createdAt string, extra map[string]any) Task {
		base := storeTestItem(temp, id, status, nil)
		base["created_at"] = createdAt
		base["finished_at"] = createdAt
		for k, v := range extra {
			base[k] = v
		}
		return base
	}
	cancelled := make([]Task, 0, 39)
	for i := 0; i < 39; i++ {
		cancelled = append(cancelled, record("cancelled-"+twoDigit(i), TaskCancelled, "2026-12-01T00:"+twoDigit(i)+":00Z", nil))
	}
	if err := store.UpsertMany(ctx, append(cancelled, record("done", TaskSucceeded, "2026-12-02T00:00:00Z", nil))); err != nil {
		t.Fatal(err)
	}
	selection, err := store.Selection(ctx, "all", "", "", "cancelled")
	if err != nil {
		t.Fatal(err)
	}
	if anyInt(selection["total"]) != 39 {
		t.Fatalf("selection total=%v", selection["total"])
	}
	items := selection["items"].([]map[string]any)
	for _, item := range items {
		if !ToBool(item["clearable"]) {
			t.Fatalf("not clearable: %v", item)
		}
	}
	chosen := make([]string, 0, 38)
	for _, item := range items[:len(items)-1] {
		chosen = append(chosen, rawString(item, "id"))
	}
	page, _ := store.Page(ctx, TaskFilters{Limit: 12, Status: "cancelled"})
	if anyInt(page["total"]) != 39 || len(page["items"].([]map[string]any)) != 12 {
		t.Fatalf("page=%v", page)
	}
	outcome, err := store.DeleteSelected(ctx, chosen, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(outcome.DeletedIDs) != 38 || len(outcome.Skipped) != 0 {
		t.Fatalf("outcome=%+v", outcome)
	}
	remaining, _ := store.Selection(ctx, "all", "", "", "cancelled")
	remainingItems := remaining["items"].([]map[string]any)
	if len(remainingItems) != 1 || rawString(remainingItems[0], "id") != "cancelled-00" {
		t.Fatalf("remaining=%v", remainingItems)
	}
	clamped, _ := store.Page(ctx, TaskFilters{Limit: 12, Offset: 24, Status: "cancelled"})
	if anyInt(clamped["total"]) != 1 || anyInt(clamped["offset"]) != 0 || len(clamped["items"].([]map[string]any)) != 1 {
		t.Fatalf("clamped=%v", clamped)
	}

	// 61 selected rows clear in two batches; duplicates ignored; missing reported.
	batchDir := t.TempDir()
	batchStore, err := OpenTaskStore(batchDir)
	if err != nil {
		t.Fatal(err)
	}
	defer batchStore.Close()
	rows := make([]Task, 0, 61)
	for i := 0; i < 61; i++ {
		rows = append(rows, record("row-"+twoDigit(i), TaskCancelled, "2026-12-01T00:00:00Z", nil))
	}
	if err := batchStore.UpsertMany(ctx, rows); err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, 61)
	for _, row := range rows {
		ids = append(ids, row.ID())
	}
	first, _ := batchStore.DeleteSelected(ctx, ids[:50], nil)
	second, _ := batchStore.DeleteSelected(ctx, append([]string{ids[50], ids[50]}, ids[50:]...), nil)
	if len(first.DeletedIDs) != 50 || len(second.DeletedIDs) != 11 {
		t.Fatalf("first=%d second=%d", len(first.DeletedIDs), len(second.DeletedIDs))
	}
	if sel, _ := batchStore.Selection(ctx, "all", "", "", ""); anyInt(sel["total"]) != 0 {
		t.Fatalf("selection after clear=%v", sel["total"])
	}
	repeated, _ := batchStore.DeleteSelected(ctx, ids, nil)
	if len(repeated.DeletedIDs) != 0 || len(repeated.Skipped) != 61 {
		t.Fatalf("repeated=%+v", repeated)
	}
	for _, skip := range repeated.Skipped {
		if !strings.Contains(skip.Reason, "不存在") {
			t.Fatalf("skip reason=%q", skip.Reason)
		}
	}

	// Stale summary is revalidated against payload at delete boundary.
	staleDir := t.TempDir()
	staleStore, _ := OpenTaskStore(staleDir)
	defer staleStore.Close()
	if err := staleStore.UpsertMany(ctx, []Task{
		record("busy", TaskCancelled, "2026-12-01T00:00:00Z", map[string]any{"image_retry_running": false}),
		record("media", TaskCancelled, "2026-12-01T00:00:00Z", map[string]any{"task_type": "scrape"}),
	}); err != nil {
		t.Fatal(err)
	}
	payloadText, _ := dumpRawJSON(map[string]any{"id": "busy", "status": "cancelled", "image_retry_running": true})
	if _, err := staleStore.DB().ExecContext(ctx, "UPDATE tasks SET payload=? WHERE id='busy'", payloadText); err != nil {
		t.Fatal(err)
	}
	mediaPayload, _ := dumpRawJSON(map[string]any{"id": "media", "status": "cancelled", "task_type": "media"})
	if _, err := staleStore.DB().ExecContext(ctx, "UPDATE tasks SET payload=? WHERE id='media'", mediaPayload); err != nil {
		t.Fatal(err)
	}
	staleOutcome, _ := staleStore.DeleteSelected(ctx, []string{"busy", "media"}, nil)
	if len(staleOutcome.DeletedIDs) != 0 {
		t.Fatalf("stale delete=%v", staleOutcome)
	}
	for _, skip := range staleOutcome.Skipped {
		if !strings.Contains(skip.Reason, "状态已变化") {
			t.Fatalf("skip reason=%q", skip.Reason)
		}
	}
	sel, _ := staleStore.Selection(ctx, "all", "", "", "")
	selItem := sel["items"].([]map[string]any)[0]
	if len(selItem) != 4 {
		t.Fatalf("selection item keys=%v", selItem)
	}
}

func dumpRawJSON(v any) (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}

func twoDigit(i int) string {
	if i < 10 {
		return "0" + itoa(i)
	}
	return itoa(i)
}

func TestDeleteSelectedKeepsLibraryAndFilmAdded(t *testing.T) {
	store, temp := openTestStore(t)
	ctx := context.Background()
	video := filepath.Join(temp, "mount", "ABC-123.mp4")
	if err := os.MkdirAll(filepath.Dir(video), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(video, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	parent := storeTestItem(temp, "scan-parent", TaskSucceeded, map[string]any{
		"task_type": "scan", "created_at": "2026-12-01T00:00:00Z",
	})
	child := storeTestItem(temp, "ABC-123", TaskSucceeded, map[string]any{
		"task_type": "scrape", "batch_id": "scan-parent", "created_at": "2026-12-01T01:00:00Z",
		"finished_at": "2026-12-01T01:00:00Z", "input_files": []any{video},
		"metadata_override": map[string]any{"title": "人工标题"},
	})
	other := storeTestItem(temp, "child-unselected", TaskFailed, map[string]any{
		"batch_id": "scan-parent", "created_at": "2026-12-01T02:00:00Z",
	})
	if err := store.UpsertMany(ctx, []Task{parent, child, other}); err != nil {
		t.Fatal(err)
	}
	var addedBefore int
	if err := store.DB().QueryRowContext(ctx, "SELECT count(*) FROM film_added").Scan(&addedBefore); err != nil || addedBefore == 0 {
		t.Fatalf("film_added count=%d err=%v", addedBefore, err)
	}
	outcome, err := store.DeleteSelected(ctx, []string{"scan-parent", "ABC-123"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(outcome.DeletedIDs) != 2 {
		t.Fatalf("deleted=%v", outcome)
	}
	if kept, _ := store.Record(ctx, "child-unselected", false); kept == nil {
		t.Fatal("unselected child removed")
	}
	if detail, _ := store.CatalogDetail(ctx, "ABC-123"); detail == nil {
		t.Fatal("library_films record removed")
	}
	var addedAfter int
	_ = store.DB().QueryRowContext(ctx, "SELECT count(*) FROM film_added").Scan(&addedAfter)
	if addedAfter != addedBefore {
		t.Fatalf("film_added changed: before=%d after=%d", addedBefore, addedAfter)
	}
}

func TestFilmAddedKeepsFirstEntryDate(t *testing.T) {
	store, temp := openTestStore(t)
	ctx := context.Background()
	video := filepath.Join(temp, "mount", "ABC-123.mp4")
	first := storeTestItem(temp, "first", TaskSucceeded, map[string]any{
		"input_files": []any{video}, "finished_at": "2026-01-01T00:00:00Z", "created_at": "2026-01-01T00:00:00Z",
	})
	if err := store.Upsert(ctx, first); err != nil {
		t.Fatal(err)
	}
	detail, _ := store.CatalogDetail(ctx, "first")
	if rawString(detail, "added_at") != "2026-01-01T00:00:00Z" {
		t.Fatalf("added_at=%v", detail["added_at"])
	}
	second := storeTestItem(temp, "second", TaskSucceeded, map[string]any{
		"input_files": []any{video}, "finished_at": "2026-02-01T00:00:00Z", "created_at": "2026-02-01T00:00:00Z",
	})
	if err := store.Upsert(ctx, second); err != nil {
		t.Fatal(err)
	}
	detail2, _ := store.CatalogDetail(ctx, "second")
	if rawString(detail2, "added_at") != "2026-01-01T00:00:00Z" {
		t.Fatalf("re-scrape re-dated added_at=%v", detail2["added_at"])
	}
	var addedAt string
	if err := store.DB().QueryRowContext(ctx, "SELECT added_at FROM film_added WHERE film_key=?", "file:"+NormalizePath(video)).Scan(&addedAt); err != nil {
		t.Fatal(err)
	}
	if addedAt != "2026-01-01T00:00:00Z" {
		t.Fatalf("film_added added_at=%q", addedAt)
	}
}

func TestCatalogMetricsCacheScopedPerStore(t *testing.T) {
	store, temp := openTestStore(t)
	ctx := context.Background()
	if err := store.UpsertMany(ctx, []Task{
		storeTestItem(temp, "one", TaskSucceeded, nil),
		storeTestItem(temp, "two", TaskFailed, nil),
	}); err != nil {
		t.Fatal(err)
	}
	metrics, err := store.CatalogMetrics(ctx)
	if err != nil || anyInt(metrics["total"]) != 2 {
		t.Fatalf("metrics=%v err=%v", metrics, err)
	}
	other, err := OpenTaskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := other.Upsert(ctx, storeTestItem(t.TempDir(), "other", TaskQueued, nil)); err != nil {
		t.Fatal(err)
	}
	otherMetrics, _ := other.CatalogMetrics(ctx)
	if anyInt(otherMetrics["total"]) != 1 {
		t.Fatalf("other metrics=%v", otherMetrics)
	}
	again, _ := store.CatalogMetrics(ctx)
	if anyInt(again["total"]) != 2 {
		t.Fatalf("store metrics not scoped: %v", again)
	}
}

func TestUpsertManyRollbackOnError(t *testing.T) {
	store, temp := openTestStore(t)
	ctx := context.Background()
	err := store.UpsertMany(ctx, []Task{
		storeTestItem(temp, "new1", TaskSucceeded, nil),
		{"id": ""},
	})
	if err == nil {
		t.Fatal("expected error for missing id")
	}
	items, _ := store.Load(ctx, nil, true)
	if len(items) != 0 {
		t.Fatalf("rollback failed, got %d items", len(items))
	}
	// A nil task must also error safely.
	if err := store.UpsertMany(ctx, []Task{storeTestItem(temp, "new2", TaskSucceeded, nil), nil}); err == nil {
		t.Fatal("expected error for nil task")
	}
}

var _ = errors.Is
var _ = sql.ErrNoRows
