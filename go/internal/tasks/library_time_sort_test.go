package tasks

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type overviewFixtureOptions struct {
	id          string
	video       string
	createdAt   string
	finishedAt  string
	addedAt     string
	rowCreated  string
	groupKey    string
	title       string
	dvdid       string
	actress     string
	producer    string
	publishDate string
	saveDir     string
	organized   []string
	inputs      []string
}

func insertOverviewFixture(t *testing.T, store *TaskStore, opts overviewFixtureOptions) {
	t.Helper()
	if opts.id == "" {
		t.Fatal("fixture id is required")
	}
	rowCreated := opts.rowCreated
	if rowCreated == "" && opts.createdAt != "" {
		rowCreated = opts.createdAt
	}
	if opts.title == "" {
		opts.title = "Film " + opts.id
	}
	if opts.dvdid == "" {
		opts.dvdid = opts.id
	}
	if opts.actress == "" {
		opts.actress = "Alice"
	}
	if opts.producer == "" {
		opts.producer = "Studio"
	}
	if opts.publishDate == "" {
		opts.publishDate = "2025-01-01"
	}
	saveDir := opts.saveDir
	if saveDir == "" && opts.video != "" {
		saveDir = filepath.Dir(opts.video)
	}
	summary := map[string]any{
		"id": opts.id, "name": opts.id, "title": opts.title, "file_name": filepath.Base(opts.video),
		"input_directory": opts.video, "status": "succeeded",
		"created_at": opts.createdAt, "finished_at": opts.finishedAt, "added_at": opts.addedAt,
		"cover_count": 1, "fanart_count": 1, "has_artwork_sources": true,
		"progress": map[string]any{
			"metadata": map[string]any{
				"dvdid": opts.dvdid, "title": opts.title, "actress": []any{opts.actress},
				"producer": opts.producer, "publish_date": opts.publishDate,
			},
			"output": map[string]any{"save_dir": saveDir},
		},
	}
	payload := map[string]any{}
	for key, value := range summary {
		payload[key] = value
	}
	if len(opts.organized) > 0 {
		payload["file_organizer"] = map[string]any{"organized_files": stringSliceAny(opts.organized)}
	}
	if len(opts.inputs) > 0 {
		payload["input_files"] = stringSliceAny(opts.inputs)
	}
	summaryText, err := DumpJSON(summary)
	if err != nil {
		t.Fatal(err)
	}
	payloadText, err := DumpJSON(payload)
	if err != nil {
		t.Fatal(err)
	}
	groupKey := opts.groupKey
	if groupKey == "" {
		groupKey = "output:" + opts.id
	}
	if _, err := store.DB().ExecContext(context.Background(),
		"INSERT INTO tasks(id,created_at,payload,summary,status,group_key) VALUES(?,?,?,?,?,?)",
		opts.id, rowCreated, payloadText, summaryText, TaskSucceeded, groupKey); err != nil {
		t.Fatal(err)
	}
}

func stringSliceAny(values []string) []any {
	out := make([]any, len(values))
	for i, value := range values {
		out[i] = value
	}
	return out
}

func writeOverviewVideo(t *testing.T, path string, when time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
}

func overviewIDs(t *testing.T, store *TaskStore, filters TaskFilters) ([]string, int, int) {
	t.Helper()
	filters.View = "overview"
	if filters.Limit == 0 {
		filters.Limit = 50
	}
	page, err := store.Page(context.Background(), filters)
	if err != nil {
		t.Fatal(err)
	}
	items := page["items"].([]map[string]any)
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, rawString(item, "id"))
	}
	return ids, anyInt(page["total"]), anyInt(page["offset"])
}

func collectOverviewPages(t *testing.T, store *TaskStore, filters TaskFilters, pageSize int) []string {
	t.Helper()
	all := make([]string, 0)
	for offset := 0; ; offset += pageSize {
		page := filters
		page.Limit = pageSize
		page.Offset = offset
		ids, total, actualOffset := overviewIDs(t, store, page)
		if actualOffset != offset {
			t.Fatalf("offset clamp: got %d want %d (total=%d)", actualOffset, offset, total)
		}
		all = append(all, ids...)
		if len(all) >= total || len(ids) == 0 {
			break
		}
	}
	return all
}

func TestOverviewAddedAtSortsByMediaMtimeGlobally(t *testing.T) {
	store, dir := openTestStore(t)
	root := filepath.Join(dir, "media")
	order := []string{"a", "b", "c", "d", "e", "f", "g"}
	mtimes := map[string]time.Time{
		"a": time.Date(2026, 1, 1, 2, 0, 0, 0, time.UTC),
		"b": time.Date(2025, 12, 29, 23, 0, 0, 0, time.UTC),
		"c": time.Date(2026, 1, 2, 18, 0, 0, 0, time.UTC),
		"d": time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC),
		"e": time.Date(2026, 1, 2, 16, 0, 0, 0, time.UTC),
		"f": time.Date(2026, 1, 1, 2, 30, 0, 0, time.UTC),
		"g": time.Date(2025, 12, 31, 13, 0, 0, 0, time.UTC),
	}
	for index, id := range order {
		video := filepath.Join(root, id, id+".mp4")
		writeOverviewVideo(t, video, mtimes[id])
		// Same batch created_at; added_at increases in a completely different
		// order (a..g) than the media mtimes.
		added := time.Date(2027, 1, 2, 18, 46+index, 0, 0, time.UTC).Format("2006-01-02T15:04:05")
		insertOverviewFixture(t, store, overviewFixtureOptions{
			id: id, video: video, createdAt: "2027-01-02T18:46:00",
			finishedAt: added, addedAt: added,
		})
	}
	wantDesc := []string{"c", "e", "f", "a", "d", "g", "b"}
	gotDesc := collectOverviewPages(t, store, TaskFilters{Sort: "added_at", Direction: "desc"}, 3)
	if strings.Join(gotDesc, ",") != strings.Join(wantDesc, ",") {
		t.Fatalf("desc=%v want %v", gotDesc, wantDesc)
	}
	wantAsc := []string{"b", "g", "d", "a", "f", "e", "c"}
	gotAsc := collectOverviewPages(t, store, TaskFilters{Sort: "added_at", Direction: "asc"}, 2)
	if strings.Join(gotAsc, ",") != strings.Join(wantAsc, ",") {
		t.Fatalf("asc=%v want %v", gotAsc, wantAsc)
	}
	// The second page must be built from the global order, not sorted per page.
	page, err := store.Page(context.Background(), TaskFilters{View: "overview", Sort: "added_at", Direction: "desc", Limit: 3, Offset: 3})
	if err != nil {
		t.Fatal(err)
	}
	pageIDs := make([]string, 0)
	for _, item := range page["items"].([]map[string]any) {
		pageIDs = append(pageIDs, rawString(item, "id"))
	}
	if strings.Join(pageIDs, ",") != strings.Join(wantDesc[3:6], ",") {
		t.Fatalf("page2=%v want %v", pageIDs, wantDesc[3:6])
	}
}

func TestOverviewAddedAtTieBreakFiltersAndGroups(t *testing.T) {
	store, dir := openTestStore(t)
	root := filepath.Join(dir, "media")
	films := []struct {
		id      string
		mtime   time.Time
		title   string
		actress string
		year    string
	}{
		{"b", time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC), "alpha", "Alice", "2024"},
		{"a", time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC), "alpha", "Alice", "2024"},
		{"d", time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC), "beta", "Alice", "2023"},
		{"c", time.Date(2026, 1, 2, 14, 0, 0, 0, time.UTC), "alpha", "Bob", "2024"},
	}
	for _, film := range films {
		video := filepath.Join(root, film.id, film.id+".mp4")
		writeOverviewVideo(t, video, film.mtime)
		insertOverviewFixture(t, store, overviewFixtureOptions{
			id: film.id, video: video, createdAt: "2027-01-02T18:46:00",
			finishedAt: "2027-01-02T18:46:00", addedAt: "2027-01-02T18:46:00",
			title: film.title, actress: film.actress, publishDate: film.year + "-05-01",
		})
	}
	got, total, _ := overviewIDs(t, store, TaskFilters{Sort: "added_at", Direction: "desc"})
	if total != 4 || strings.Join(got, ",") != "c,a,b,d" {
		t.Fatalf("desc=%v total=%d want c,a,b,d", got, total)
	}
	got, _, _ = overviewIDs(t, store, TaskFilters{Sort: "added_at", Direction: "asc"})
	if strings.Join(got, ",") != "d,a,b,c" {
		t.Fatalf("asc=%v want d,a,b,c (ties keep id ascending)", got)
	}
	got, total, _ = overviewIDs(t, store, TaskFilters{Sort: "added_at", Direction: "desc", Query: "alpha"})
	if total != 3 || strings.Join(got, ",") != "c,a,b" {
		t.Fatalf("search=%v total=%d want c,a,b", got, total)
	}
	got, total, _ = overviewIDs(t, store, TaskFilters{Sort: "added_at", Direction: "desc", GroupBy: "actress", Group: "Alice"})
	if total != 3 || strings.Join(got, ",") != "a,b,d" {
		t.Fatalf("actress group=%v total=%d want a,b,d", got, total)
	}
	got, total, _ = overviewIDs(t, store, TaskFilters{Sort: "added_at", Direction: "desc", GroupBy: "year", Group: "2024"})
	if total != 3 || strings.Join(got, ",") != "c,a,b" {
		t.Fatalf("year group=%v total=%d want c,a,b", got, total)
	}
}

func TestOverviewAddedAtUnknownNeverUsesBusinessDates(t *testing.T) {
	store, dir := openTestStore(t)
	root := filepath.Join(dir, "media")
	present := filepath.Join(root, "file", "file.mp4")
	writeOverviewVideo(t, present, time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC))
	missing := func(name string) string { return filepath.Join(root, name, name+".mp4") }
	insertOverviewFixture(t, store, overviewFixtureOptions{
		id: "file", video: present, createdAt: "2027-01-02T18:46:00",
		addedAt: "2026-01-01T09:30:00",
	})
	insertOverviewFixture(t, store, overviewFixtureOptions{
		id: "added", video: missing("added"), createdAt: "2026-01-01T09:00:00",
		addedAt: "2026-01-01T12:00:00",
	})
	insertOverviewFixture(t, store, overviewFixtureOptions{
		id: "created", video: missing("created"), createdAt: "2026-01-01T11:00:00",
		addedAt: "",
	})
	insertOverviewFixture(t, store, overviewFixtureOptions{
		id: "column", video: missing("column"), createdAt: "", rowCreated: "2026-01-01T13:00:00",
		addedAt: "",
	})
	insertOverviewFixture(t, store, overviewFixtureOptions{
		id: "none", video: missing("none"), createdAt: "", rowCreated: "",
		addedAt: "",
	})
	desc := collectOverviewPages(t, store, TaskFilters{Sort: "added_at", Direction: "desc"}, 2)
	if strings.Join(desc, ",") != "file,added,column,created,none" {
		t.Fatalf("desc fallback=%v", desc)
	}
	asc := collectOverviewPages(t, store, TaskFilters{Sort: "added_at", Direction: "asc"}, 2)
	if strings.Join(asc, ",") != "file,added,column,created,none" {
		t.Fatalf("asc fallback=%v (missing time must stay at the tail)", asc)
	}
}

func TestOverviewAddedAtIgnoresStaleMediaIndexAndMissingSafe(t *testing.T) {
	store, dir := openTestStore(t)
	media, err := OpenMediaIndex(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer media.Close()
	ctx := context.Background()
	root := filepath.Join(dir, "media")
	actual := filepath.Join(root, "actual", "actual.mp4")
	writeOverviewVideo(t, actual, time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC))
	// Stale media_index time for a path whose real file exists: real mtime wins.
	if err := media.Save(ctx, map[string]any{"path": actual, "size": 1, "identity": "ACT-001", "mtime_ns": int64(1000)}); err != nil {
		t.Fatal(err)
	}
	filesOnly := filepath.Join(root, "files-only", "files-only.mp4")
	if _, err := media.DB().ExecContext(ctx,
		`INSERT INTO files(path,size,mtime_ns,ctime_ns,ok,checked_at) VALUES(?,?,?,?,?,?)`,
		PathKey(filesOnly), 1, int64(time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC).UnixNano()), 0, 1, 1); err != nil {
		t.Fatal(err)
	}
	mediaOnly := filepath.Join(root, "media-only", "media-only.mp4")
	payload, err := DumpJSON(map[string]any{
		"path": PathKey(mediaOnly), "size": 1,
		"mtime_ns": time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC).UnixNano(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := media.DB().ExecContext(ctx,
		`INSERT INTO media(path,size,identity,payload) VALUES(?,?,?,?)`,
		PathKey(mediaOnly), 1, "MED-001", payload); err != nil {
		t.Fatal(err)
	}
	// Same basename as filesOnly but a different directory: must not inherit its time.
	otherDir := filepath.Join(root, "other", "files-only.mp4")
	for _, opts := range []overviewFixtureOptions{
		{id: "actual", video: actual, createdAt: "2027-01-02T18:46:00", addedAt: "2026-01-01T00:00:00"},
		{id: "files", video: filesOnly, createdAt: "2027-01-02T18:46:00", addedAt: "2026-01-01T00:00:00"},
		{id: "media", video: mediaOnly, createdAt: "2027-01-02T18:46:00", addedAt: "2026-01-01T00:00:00"},
		{id: "other", video: otherDir, createdAt: "2027-01-02T18:46:00", addedAt: "2026-01-15T00:00:00"},
	} {
		insertOverviewFixture(t, store, opts)
	}
	desc, total, _ := overviewIDs(t, store, TaskFilters{Sort: "added_at", Direction: "desc"})
	if total != 4 || strings.Join(desc, ",") != "actual,files,media,other" {
		t.Fatalf("media index desc=%v total=%d", desc, total)
	}
	asc, _, _ := overviewIDs(t, store, TaskFilters{Sort: "added_at", Direction: "asc"})
	if strings.Join(asc, ",") != "actual,files,media,other" {
		t.Fatalf("media index asc=%v", asc)
	}
}

func TestOverviewAddedAtOrganizedPathPriority(t *testing.T) {
	store, dir := openTestStore(t)
	root := filepath.Join(dir, "media")
	originalOrg := filepath.Join(root, "incoming", "org.mp4")
	organizedOrg := filepath.Join(root, "library", "org", "org.mp4")
	writeOverviewVideo(t, originalOrg, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC))
	writeOverviewVideo(t, organizedOrg, time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC))
	originalOnly := filepath.Join(root, "incoming", "orig.mp4")
	writeOverviewVideo(t, originalOnly, time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC))
	insertOverviewFixture(t, store, overviewFixtureOptions{
		id: "org", video: originalOrg, createdAt: "2027-01-02T18:46:00", addedAt: "2027-01-02T18:46:00",
		organized: []string{organizedOrg}, inputs: []string{originalOrg},
	})
	insertOverviewFixture(t, store, overviewFixtureOptions{
		id: "orig", video: originalOnly, createdAt: "2027-01-02T18:46:00", addedAt: "2027-01-02T18:47:00",
		organized: []string{filepath.Join(root, "library", "orig", "missing.mp4")},
		inputs:    []string{originalOnly},
	})
	desc, _, _ := overviewIDs(t, store, TaskFilters{Sort: "added_at", Direction: "desc"})
	if strings.Join(desc, ",") != "org,orig" {
		t.Fatalf("organized priority desc=%v", desc)
	}
}

func TestOverviewAddedAtSharedGroupUsesRepresentativeTime(t *testing.T) {
	store, dir := openTestStore(t)
	root := filepath.Join(dir, "media")
	oldVideo := filepath.Join(root, "old", "old.mp4")
	newVideo := filepath.Join(root, "new", "new.mp4")
	otherVideo := filepath.Join(root, "other", "other.mp4")
	writeOverviewVideo(t, oldVideo, time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC))
	writeOverviewVideo(t, newVideo, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	writeOverviewVideo(t, otherVideo, time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC))
	insertOverviewFixture(t, store, overviewFixtureOptions{
		id: "old", video: oldVideo, createdAt: "2026-01-01T10:00:00",
		addedAt: "2026-01-01T10:00:00", groupKey: "output:shared",
	})
	insertOverviewFixture(t, store, overviewFixtureOptions{
		id: "new", video: newVideo, createdAt: "2026-01-01T11:00:00",
		addedAt: "2026-01-01T11:00:00", groupKey: "output:shared",
	})
	insertOverviewFixture(t, store, overviewFixtureOptions{
		id: "other", video: otherVideo, createdAt: "2026-01-01T12:00:00",
		addedAt: "2026-01-01T12:00:00",
	})
	desc, total, _ := overviewIDs(t, store, TaskFilters{Sort: "added_at", Direction: "desc"})
	if total != 2 || strings.Join(desc, ",") != "new,other" {
		t.Fatalf("group desc=%v total=%d", desc, total)
	}
	page, err := store.Page(context.Background(), TaskFilters{View: "overview", Sort: "added_at", Direction: "desc", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	items := page["items"].([]map[string]any)
	if len(items) == 0 {
		t.Fatalf("group items=%v", items)
	}
	groupIDs := map[string]bool{}
	for _, id := range ToStrings(items[0]["task_ids"]) {
		groupIDs[id] = true
	}
	if len(groupIDs) != 2 || !groupIDs["old"] || !groupIDs["new"] {
		t.Fatalf("group task_ids=%v", items[0]["task_ids"])
	}
}

func TestOverviewOtherSortsNotRegressed(t *testing.T) {
	store, dir := openTestStore(t)
	root := filepath.Join(dir, "media")
	films := []struct {
		id         string
		createdAt  string
		updatedAt  string
		publish    string
		mtime      time.Time
		video      string
		finishedAt string
	}{
		{"f1", "2026-01-01T10:00:00", "2026-01-03T10:00:00", "2024-01-01", time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), "", "2026-01-01T10:05:00"},
		{"f2", "2026-01-01T11:00:00", "2026-01-01T10:00:00", "2025-01-01", time.Date(2019, 1, 1, 0, 0, 0, 0, time.UTC), "", "2026-01-01T11:05:00"},
		{"f3", "2026-01-01T12:00:00", "2026-01-02T10:00:00", "2023-01-01", time.Date(2018, 1, 1, 0, 0, 0, 0, time.UTC), "", "2026-01-01T12:05:00"},
	}
	for i := range films {
		films[i].video = filepath.Join(root, films[i].id, films[i].id+".mp4")
		writeOverviewVideo(t, films[i].video, films[i].mtime)
		insertOverviewFixture(t, store, overviewFixtureOptions{
			id: films[i].id, video: films[i].video, createdAt: films[i].createdAt,
			finishedAt: films[i].finishedAt, addedAt: films[i].finishedAt,
			publishDate: films[i].publish, title: films[i].id,
		})
	}
	publishDesc, _, _ := overviewIDs(t, store, TaskFilters{Sort: "publish_date", Direction: "desc"})
	if strings.Join(publishDesc, ",") != "f2,f1,f3" {
		t.Fatalf("publish desc=%v", publishDesc)
	}
	publishAsc, _, _ := overviewIDs(t, store, TaskFilters{Sort: "publish_date", Direction: "asc"})
	if strings.Join(publishAsc, ",") != "f3,f1,f2" {
		t.Fatalf("publish asc=%v", publishAsc)
	}
	createdDesc, _, _ := overviewIDs(t, store, TaskFilters{Sort: "created_at", Direction: "desc"})
	if strings.Join(createdDesc, ",") != "f3,f2,f1" {
		t.Fatalf("created_at desc=%v", createdDesc)
	}
	updatedDesc, _, _ := overviewIDs(t, store, TaskFilters{Sort: "updated_at", Direction: "desc"})
	if strings.Join(updatedDesc, ",") != "f3,f2,f1" {
		t.Fatalf("updated_at desc=%v (existing created_at ordering must not regress)", updatedDesc)
	}
	manualPage, err := store.Page(context.Background(), TaskFilters{View: "manual", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	manualIDs := make([]string, 0)
	for _, item := range manualPage["items"].([]map[string]any) {
		manualIDs = append(manualIDs, rawString(item, "id"))
	}
	if strings.Join(manualIDs, ",") != "f3,f2,f1" {
		t.Fatalf("task list manual=%v", manualIDs)
	}
}
