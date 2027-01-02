package httpsrv

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"javsp-go/internal/mediatime"
)

func libraryProbeKey(value string) string {
	value = filepath.Clean(strings.TrimSpace(value))
	if runtime.GOOS == "windows" {
		value = strings.ToLower(value)
	}
	return value
}

func libraryCreationProbe(times map[string]time.Time) func(string) (int64, bool) {
	byPath := make(map[string]int64, len(times))
	for path, when := range times {
		byPath[libraryProbeKey(path)] = when.UnixNano()
	}
	return func(path string) (int64, bool) {
		if ns, ok := byPath[libraryProbeKey(path)]; ok {
			return ns, true
		}
		return 0, false
	}
}

func createLibraryRepairDB(t *testing.T, dataDir string) *sql.DB {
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

func TestLibraryOverviewAddedAtUsesCreationAndRepairOriginalTime(t *testing.T) {
	dataDir := t.TempDir()
	root := t.TempDir()
	repairDB := createLibraryRepairDB(t, dataDir)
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
	items := make([]*OrderedMap, 0, len(times))
	for _, id := range []string{"a", "b", "c", "d", "e"} {
		video := filepath.Join(root, id, id+".mp4")
		// "c" was losslessly repaired: its replacement inode has a new mtime/btime.
		fileTime := times[id]
		if id == "c" {
			fileTime = repairedNow
		}
		writeMediaSortVideo(t, video, fileTime)
		creationTimes[video] = fileTime
		title := "title " + id
		actress := "Alice"
		if id == "e" {
			title = "alpha title"
			actress = "Bob"
		}
		item := mediaSortFilm(id, video, "2027-01-02T18:46:00", "2027-01-02T18:46:00", title, actress)
		// The repaired film is reachable through a group task id as well.
		item.Set("task_ids", []any{id, "task-" + id})
		items = append(items, item)
	}
	srv, _ := newMediaSortServer(t, items, dataDir)
	srv.lib.mediaResolver().SetStatFunc(libraryCreationProbe(creationTimes))
	if _, err := repairDB.Exec(`INSERT INTO jobs(id,film_id) VALUES('j_c','task-c')`); err != nil {
		t.Fatal(err)
	}
	if _, err := repairDB.Exec(`INSERT INTO commits(job_id,phase,original_meta,created_at) VALUES('j_c','cleaned',?,?)`,
		`{"mtime_ns":`+strconv.FormatInt(originalTime.UnixNano(), 10)+`}`, "2027-01-02T16:10:00Z"); err != nil {
		t.Fatal(err)
	}

	wantDesc := "e,d,b,c,a"
	desc := collectLibraryPages(t, srv, OverviewOptions{Sort: "added_at", Direction: "desc"}, 2)
	if got := strings.Join(desc, ","); got != wantDesc {
		t.Fatalf("desc=%s want %s", got, wantDesc)
	}
	wantAsc := "a,c,b,d,e"
	asc := collectLibraryPages(t, srv, OverviewOptions{Sort: "added_at", Direction: "asc"}, 2)
	if got := strings.Join(asc, ","); got != wantAsc {
		t.Fatalf("asc=%s want %s", got, wantAsc)
	}
	// Filter and group still walk the global creation-time order.
	filtered := srv.lib.OverviewPage(10, 0, nil, OverviewOptions{Sort: "added_at", Direction: "desc", Query: "alpha"})
	if got := strings.Join(orderedPageIDs(filtered), ","); got != "e" {
		t.Fatalf("query=%s want e", got)
	}
	grouped := srv.lib.OverviewPage(10, 0, nil, OverviewOptions{Sort: "added_at", Direction: "desc", GroupBy: "actress", Group: "Alice"})
	if got := strings.Join(orderedPageIDs(grouped), ","); got != "d,b,c,a" {
		t.Fatalf("actress group=%s want d,b,c,a", got)
	}
	// The payload must not expose repair metadata or project paths.
	page := srv.lib.OverviewPage(10, 0, nil, OverviewOptions{Sort: "added_at", Direction: "desc"})
	payload, err := json.Marshal(page)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"btime", "video-repair", "original_meta"} {
		if strings.Contains(string(payload), forbidden) {
			t.Fatalf("page payload leaks %q", forbidden)
		}
	}
}

func TestLibraryOverviewAddedAtPublicationAndUpdatedSortsNotChanged(t *testing.T) {
	items := []*OrderedMap{}
	root := t.TempDir()
	for i, id := range []string{"f1", "f2", "f3"} {
		video := filepath.Join(root, id, id+".mp4")
		// Reversed file times must not affect publish_date/updated_at branches.
		writeMediaSortVideo(t, video, time.Date(2020+i, 1, 1, 0, 0, 0, 0, time.UTC))
		item := mediaSortFilm(id, video, "2026-01-0"+strconv.Itoa(3-i)+"T10:00:00", "2026-01-0"+strconv.Itoa(3-i)+"T10:00:00", "title", "Alice")
		item.Set("updated_at", "2026-01-0"+strconv.Itoa(i+1)+"T10:00:00")
		if metadata := item.Map("progress"); metadata != nil {
			if meta := metadata.Map("metadata"); meta != nil {
				meta.Set("publish_date", "202"+strconv.Itoa(5-i)+"-01-01")
			}
		}
		items = append(items, item)
	}
	srv, _ := newMediaSortServer(t, items, t.TempDir())
	if got := strings.Join(collectLibraryPages(t, srv, OverviewOptions{Sort: "publish_date", Direction: "desc"}, 2), ","); got != "f1,f2,f3" {
		t.Fatalf("publish_date desc=%s want f1,f2,f3", got)
	}
	if got := strings.Join(collectLibraryPages(t, srv, OverviewOptions{Sort: "updated_at", Direction: "asc"}, 2), ","); got != "f1,f2,f3" {
		t.Fatalf("updated_at asc=%s want f1,f2,f3", got)
	}
}

func TestLibraryOverviewAddedAtDurableStoreSurvivesClearedRepairLedger(t *testing.T) {
	dataDir := t.TempDir()
	root := t.TempDir()
	repairDB := createLibraryRepairDB(t, dataDir)
	defer repairDB.Close()

	repairedNow := time.Date(2027, 1, 2, 16, 10, 0, 0, time.UTC)
	times := map[string]time.Time{
		"a":   time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC),
		"hmn": repairedNow,
		"b":   time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC),
		"jur": repairedNow.Add(2 * time.Hour),
		"c":   time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
	}
	creationTimes := map[string]time.Time{}
	items := make([]*OrderedMap, 0, len(times))
	paths := map[string]string{}
	for _, id := range []string{"a", "hmn", "b", "jur", "c"} {
		video := filepath.Join(root, id, id+".mp4")
		paths[id] = video
		writeMediaSortVideo(t, video, times[id])
		creationTimes[video] = times[id]
		item := mediaSortFilm(id, video, "2027-01-02T18:46:00", "2027-01-02T18:46:00", "title "+id, "Alice")
		item.Set("task_ids", []any{id, "task-" + id})
		items = append(items, item)
	}
	srv, _ := newMediaSortServer(t, items, dataDir)
	srv.lib.mediaResolver().SetStatFunc(libraryCreationProbe(creationTimes))

	hmnFirstSeen := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC).UnixNano()
	jurFirstSeen := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC).UnixNano()
	if err := mediatime.BackfillDurableTimes(dataDir, []mediatime.FirstSeenRecord{
		{IDs: []string{"hmn"}, Paths: []string{paths["hmn"]}, TimeNS: hmnFirstSeen},
		{IDs: []string{"jur"}, Paths: []string{paths["jur"]}, TimeNS: jurFirstSeen},
	}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"hmn", "jur"} {
		if _, err := repairDB.Exec(`INSERT INTO jobs(id,film_id) VALUES(?,?)`, "j_"+id, id); err != nil {
			t.Fatal(err)
		}
		if _, err := repairDB.Exec(`INSERT INTO commits(job_id,phase,original_meta,created_at) VALUES(?,?,?,?)`,
			"j_"+id, "cleaned", `{"mtime_ns":1}`, "2027-01-02T16:10:00Z"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := repairDB.Exec(`DELETE FROM commits`); err != nil {
		t.Fatal(err)
	}
	if _, err := repairDB.Exec(`DELETE FROM jobs`); err != nil {
		t.Fatal(err)
	}

	wantDesc := "a,hmn,b,jur,c"
	if got := strings.Join(collectLibraryPages(t, srv, OverviewOptions{Sort: "added_at", Direction: "desc"}, 2), ","); got != wantDesc {
		t.Fatalf("desc=%s want %s", got, wantDesc)
	}
	wantAsc := "c,jur,b,hmn,a"
	if got := strings.Join(collectLibraryPages(t, srv, OverviewOptions{Sort: "added_at", Direction: "asc"}, 2), ","); got != wantAsc {
		t.Fatalf("asc=%s want %s", got, wantAsc)
	}
	// Page 2 comes from the same global order and grouping keeps it too.
	page := srv.lib.OverviewPage(2, 2, nil, OverviewOptions{Sort: "added_at", Direction: "desc"})
	if got := strings.Join(orderedPageIDs(page), ","); got != "b,jur" {
		t.Fatalf("page2=%s want b,jur", got)
	}
	grouped := srv.lib.OverviewPage(10, 0, nil, OverviewOptions{Sort: "added_at", Direction: "desc", GroupBy: "actress", Group: "Alice"})
	if got := strings.Join(orderedPageIDs(grouped), ","); got != wantDesc {
		t.Fatalf("actress group=%s want %s", got, wantDesc)
	}
}

func TestLibraryOverviewAddedAtFallsBackToFirstSeenWhenLedgerGone(t *testing.T) {
	dataDir := t.TempDir()
	root := t.TempDir()
	repairedNow := time.Date(2027, 1, 2, 16, 10, 0, 0, time.UTC)
	films := []struct {
		id      string
		btime   time.Time
		addedAt string
		title   string
		actress string
	}{
		{"A", time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC), "2026-12-25T00:00:00", "title a", "Alice"},
		{"HMN-446", repairedNow, "2026-12-19T00:00:00", "title hmn", "Alice"},
		{"B", time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC), "2026-12-15T00:00:00", "title b", "Bob"},
		{"JUR-769", repairedNow, "2026-12-07T00:00:00", "title jur", "Alice"},
	}
	creationTimes := map[string]time.Time{}
	items := make([]*OrderedMap, 0, len(films))
	for _, film := range films {
		video := filepath.Join(root, film.id, film.id+".mp4")
		writeMediaSortVideo(t, video, film.btime)
		creationTimes[video] = film.btime
		items = append(items, mediaSortFilm(film.id, video, film.addedAt, film.addedAt, film.title, film.actress))
	}
	srv, _ := newMediaSortServer(t, items, dataDir)
	srv.lib.mediaResolver().SetStatFunc(libraryCreationProbe(creationTimes))
	wantDesc := "A,HMN-446,B,JUR-769"
	if got := strings.Join(collectLibraryPages(t, srv, OverviewOptions{Sort: "added_at", Direction: "desc"}, 2), ","); got != wantDesc {
		t.Fatalf("desc=%s want %s", got, wantDesc)
	}
	// Filtering happens on the same global order.
	filtered := srv.lib.OverviewPage(10, 0, nil, OverviewOptions{Sort: "added_at", Direction: "desc", GroupBy: "actress", Group: "Alice"})
	if got := strings.Join(orderedPageIDs(filtered), ","); got != "A,HMN-446,JUR-769" {
		t.Fatalf("actress group=%s want A,HMN-446,JUR-769", got)
	}
}
