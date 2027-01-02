package tasks

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"javsp-go/internal/mediatime"
)

func probePathKey(value string) string {
	value = filepath.Clean(strings.TrimSpace(value))
	if runtime.GOOS == "windows" {
		value = strings.ToLower(value)
	}
	return value
}

// creationProbe returns a StatFunc reporting the given birth times; paths not
// in the map fall back to the file's mtime (simulating no birth time).
func creationProbe(times map[string]time.Time) mediatime.StatFunc {
	byPath := make(map[string]int64, len(times))
	for path, when := range times {
		byPath[probePathKey(path)] = when.UnixNano()
	}
	return func(path string) (int64, bool) {
		if ns, ok := byPath[probePathKey(path)]; ok {
			return ns, true
		}
		return 0, false
	}
}

func createTaskRepairDB(t *testing.T, dataDir string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(dataDir, "video-repair.sqlite3")))
	if err != nil {
		t.Fatal(err)
	}
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS jobs (id TEXT PRIMARY KEY, film_id TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS commits (
			job_id TEXT PRIMARY KEY,
			phase TEXT NOT NULL,
			original_meta TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT ''
		)`,
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func TestOverviewAddedAtSortsByCreationTime(t *testing.T) {
	store, dir := openTestStore(t)
	root := filepath.Join(dir, "media")
	videos := map[string]string{}
	creation := map[string]time.Time{
		"a": time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		"b": time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC),
		"c": time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC),
		"d": time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC),
	}
	// The file mtimes order opposite to creation time to prove creation wins.
	mtime := map[string]time.Time{
		"a": time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
		"b": time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		"c": time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC),
		"d": time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC),
	}
	creationTimes := map[string]time.Time{}
	for _, id := range []string{"a", "b", "c", "d"} {
		video := filepath.Join(root, id, id+".mp4")
		videos[id] = video
		writeOverviewVideo(t, video, mtime[id])
		creationTimes[video] = creation[id]
		insertOverviewFixture(t, store, overviewFixtureOptions{
			id: id, video: video, createdAt: "2027-01-02T18:46:00",
			finishedAt: "2027-01-02T18:46:00", addedAt: "2027-01-02T18:46:00",
		})
	}
	store.mediaTimes.SetStatFunc(creationProbe(creationTimes))

	desc := collectOverviewPages(t, store, TaskFilters{Sort: "added_at", Direction: "desc"}, 2)
	if strings.Join(desc, ",") != "b,d,c,a" {
		t.Fatalf("desc=%v want b,d,c,a", desc)
	}
	asc := collectOverviewPages(t, store, TaskFilters{Sort: "added_at", Direction: "asc"}, 2)
	if strings.Join(asc, ",") != "a,c,d,b" {
		t.Fatalf("asc=%v want a,c,d,b", asc)
	}
	// Search and grouping keep the global creation-time order.
	got, total, _ := overviewIDs(t, store, TaskFilters{
		Sort: "added_at", Direction: "desc", Query: "Film", GroupBy: "actress", Group: "Alice",
	})
	if total != 4 || strings.Join(got, ",") != "b,d,c,a" {
		t.Fatalf("filtered=%v total=%d", got, total)
	}
}

func TestOverviewAddedAtRepairedFilmKeepsOriginalPosition(t *testing.T) {
	store, dir := openTestStore(t)
	root := filepath.Join(dir, "media")
	repairDB := createTaskRepairDB(t, dir)
	defer repairDB.Close()

	originalTime := time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC)
	repairedNow := time.Date(2027, 1, 2, 16, 10, 0, 0, time.UTC)
	times := map[string]time.Time{
		"a": time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		"b": time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC),
		"c": time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC),
		"d": time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC),
		"e": time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC),
	}
	creationTimes := map[string]time.Time{}
	for _, id := range []string{"a", "b", "c", "d", "e"} {
		video := filepath.Join(root, id, id+".mp4")
		// "c" is the repaired film: its replacement inode has a fresh mtime and btime.
		fileTime := times[id]
		if id == "c" {
			fileTime = repairedNow
		}
		writeOverviewVideo(t, video, fileTime)
		creationTimes[video] = fileTime
		insertOverviewFixture(t, store, overviewFixtureOptions{
			id: id, video: video, createdAt: "2027-01-02T18:46:00",
			finishedAt: "2027-01-02T18:46:00", addedAt: "2027-01-02T18:46:00",
		})
	}
	store.mediaTimes.SetStatFunc(creationProbe(creationTimes))
	if _, err := repairDB.Exec(`INSERT INTO jobs(id,film_id) VALUES('j_c','c')`); err != nil {
		t.Fatal(err)
	}
	if _, err := repairDB.Exec(`INSERT INTO commits(job_id,phase,original_meta,created_at) VALUES('j_c','cleaned',?,?)`,
		`{"mtime_ns":`+strconv.FormatInt(originalTime.UnixNano(), 10)+`}`, "2027-01-02T16:10:00Z"); err != nil {
		t.Fatal(err)
	}

	// Without the repair record "c" would sort first; it must keep the position
	// of its original creation time (between a and b).
	wantDesc := []string{"e", "d", "b", "c", "a"}
	desc := collectOverviewPages(t, store, TaskFilters{Sort: "added_at", Direction: "desc"}, 2)
	if strings.Join(desc, ",") != strings.Join(wantDesc, ",") {
		t.Fatalf("desc=%v want %v", desc, wantDesc)
	}
	wantAsc := []string{"a", "c", "b", "d", "e"}
	asc := collectOverviewPages(t, store, TaskFilters{Sort: "added_at", Direction: "asc"}, 2)
	if strings.Join(asc, ",") != strings.Join(wantAsc, ",") {
		t.Fatalf("asc=%v want %v", asc, wantAsc)
	}
	// Group filter still runs on the global creation-time order.
	grouped, total, _ := overviewIDs(t, store, TaskFilters{
		Sort: "added_at", Direction: "desc", GroupBy: "actress", Group: "Alice",
	})
	if total != 5 || strings.Join(grouped, ",") != strings.Join(wantDesc, ",") {
		t.Fatalf("grouped=%v total=%d", grouped, total)
	}
	// A second page comes from the same global order.
	page, err := store.Page(context.Background(), TaskFilters{View: "overview", Sort: "added_at", Direction: "desc", Limit: 2, Offset: 2})
	if err != nil {
		t.Fatal(err)
	}
	pageIDs := make([]string, 0)
	for _, item := range page["items"].([]map[string]any) {
		pageIDs = append(pageIDs, rawString(item, "id"))
	}
	if strings.Join(pageIDs, ",") != "b,c" {
		t.Fatalf("page2=%v want b,c", pageIDs)
	}
}

func TestOverviewAddedAtRepairDBMissingKeepsBirthTime(t *testing.T) {
	store, dir := openTestStore(t)
	root := filepath.Join(dir, "media")
	video := filepath.Join(root, "plain", "plain.mp4")
	btime := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	writeOverviewVideo(t, video, time.Date(2027, 1, 2, 16, 10, 0, 0, time.UTC))
	insertOverviewFixture(t, store, overviewFixtureOptions{
		id: "plain", video: video, createdAt: "2027-01-02T18:46:00", addedAt: "2027-01-02T18:46:00",
	})
	store.mediaTimes.SetStatFunc(creationProbe(map[string]time.Time{video: btime}))
	got, _, _ := overviewIDs(t, store, TaskFilters{Sort: "added_at", Direction: "desc"})
	if strings.Join(got, ",") != "plain" {
		t.Fatalf("ids=%v", got)
	}
	resolved := store.mediaTimes.ResolveQueries(context.Background(), []mediatime.Query{{Paths: []string{video}}})
	if !resolved[0].OK || resolved[0].NS != btime.UnixNano() {
		t.Fatalf("birth time=%+v want %d", resolved[0], btime.UnixNano())
	}
	// No repair DB and no extra files/dirs are created by resolution.
	if entries, err := os.ReadDir(dir); err != nil {
		t.Fatal(err)
	} else {
		for _, entry := range entries {
			if entry.Name() == "video-repair.sqlite3" {
				t.Fatal("resolver must not create video-repair.sqlite3")
			}
		}
	}
}
