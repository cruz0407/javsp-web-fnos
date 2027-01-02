package tasks

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"javsp-go/internal/mediatime"
)

const (
	durableHMNFirstSeen = int64(1797638400000000000) // 2026-12-19T00:00:00Z
	durableJURFirstSeen = int64(1796601600000000000) // 2026-12-07T00:00:00Z
)

func TestOverviewAddedAtDurableFirstSeenSurvivesClearedRepairLedger(t *testing.T) {
	store, dir := openTestStore(t)
	root := filepath.Join(dir, "media")
	repaired := time.Date(2027, 1, 2, 16, 10, 0, 0, time.UTC)
	creation := map[string]time.Time{
		"a":   time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC),
		"hmn": repaired,
		"b":   time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC),
		"jur": repaired.Add(2 * time.Hour),
		"c":   time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
	}
	creationTimes := map[string]time.Time{}
	videos := map[string]string{}
	for _, id := range []string{"a", "hmn", "b", "jur", "c"} {
		video := filepath.Join(root, id, id+".mp4")
		videos[id] = video
		writeOverviewVideo(t, video, creation[id])
		creationTimes[video] = creation[id]
		// All task records were scraped on the same late date: only the durable
		// first-seen/original position can keep the repaired films in place.
		insertOverviewFixture(t, store, overviewFixtureOptions{
			id: id, video: video, createdAt: "2027-01-02T18:46:00",
			finishedAt: "2027-01-02T18:46:00", addedAt: "2027-01-02T18:46:00",
		})
	}
	store.mediaTimes.SetStatFunc(creationProbe(creationTimes))

	// Legacy HMN-446 / JUR-769 shapes: their repair ledger is cleared, the
	// current inodes have repair-time birth times, and only the durable
	// first-seen rows hold the original positions.
	if err := mediatime.BackfillDurableTimes(dir, []mediatime.FirstSeenRecord{
		{IDs: []string{"hmn"}, Paths: []string{videos["hmn"]}, TimeNS: durableHMNFirstSeen},
		{IDs: []string{"jur"}, Paths: []string{videos["jur"]}, TimeNS: durableJURFirstSeen},
	}); err != nil {
		t.Fatal(err)
	}
	repairDB := createTaskRepairDB(t, dir)
	defer repairDB.Close()
	for _, id := range []string{"hmn", "jur"} {
		if _, err := repairDB.Exec(`INSERT INTO jobs(id,film_id) VALUES(?,?)`, "j_"+id, id); err != nil {
			t.Fatal(err)
		}
		if _, err := repairDB.Exec(`INSERT INTO commits(job_id,phase,original_meta,created_at) VALUES(?,?,?,?)`,
			"j_"+id, "cleaned", `{"mtime_ns":1}`, "2027-01-02T16:10:00Z"); err != nil {
			t.Fatal(err)
		}
	}
	// Clear the repair list: jobs/commits/events are gone.
	if _, err := repairDB.Exec(`DELETE FROM commits`); err != nil {
		t.Fatal(err)
	}
	if _, err := repairDB.Exec(`DELETE FROM jobs`); err != nil {
		t.Fatal(err)
	}
	var remaining int
	if err := repairDB.QueryRow(`SELECT count(*) FROM commits`).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("repair commits=%d err=%v", remaining, err)
	}

	wantDesc := "a,hmn,b,jur,c"
	if got := strings.Join(collectOverviewPages(t, store, TaskFilters{Sort: "added_at", Direction: "desc"}, 2), ","); got != wantDesc {
		t.Fatalf("desc=%s want %s", got, wantDesc)
	}
	wantAsc := "c,jur,b,hmn,a"
	if got := strings.Join(collectOverviewPages(t, store, TaskFilters{Sort: "added_at", Direction: "asc"}, 2), ","); got != wantAsc {
		t.Fatalf("asc=%s want %s", got, wantAsc)
	}
	// Search/grouping still walk the same global order and page boundaries.
	page, err := store.Page(context.Background(), TaskFilters{View: "overview", Sort: "added_at", Direction: "desc", Limit: 2, Offset: 2})
	if err != nil {
		t.Fatal(err)
	}
	pageIDs := make([]string, 0)
	for _, item := range page["items"].([]map[string]any) {
		pageIDs = append(pageIDs, rawString(item, "id"))
	}
	if strings.Join(pageIDs, ",") != "b,jur" {
		t.Fatalf("page2=%v want b,jur", pageIDs)
	}
	grouped, total, _ := overviewIDs(t, store, TaskFilters{
		Sort: "added_at", Direction: "desc", GroupBy: "actress", Group: "Alice",
	})
	if total != 5 || strings.Join(grouped, ",") != wantDesc {
		t.Fatalf("grouped=%v total=%d want %s", grouped, total, wantDesc)
	}
}

func TestOverviewAddedAtDurableOriginalBeatsLaterSummaryAndBirthTime(t *testing.T) {
	store, dir := openTestStore(t)
	root := filepath.Join(dir, "media")
	video := filepath.Join(root, "HMN-446", "HMN-446.mp4")
	repaired := time.Date(2027, 1, 2, 16, 10, 0, 0, time.UTC)
	original := time.Date(2026, 12, 19, 6, 44, 59, 0, time.UTC)
	writeOverviewVideo(t, video, repaired)
	insertOverviewFixture(t, store, overviewFixtureOptions{
		id: "HMN-446", video: video, createdAt: "2027-01-02T18:46:00",
		finishedAt: "2027-01-02T18:46:00", addedAt: "2027-01-02T18:46:00",
	})
	store.mediaTimes.SetStatFunc(creationProbe(map[string]time.Time{video: repaired}))
	if err := mediatime.RecordOriginalTime(dir, []string{"HMN-446"}, []string{video}, original.UnixNano()); err != nil {
		t.Fatal(err)
	}
	resolved := store.mediaTimes.ResolveQueries(context.Background(), []mediatime.Query{
		{IDs: []string{"HMN-446"}, Paths: []string{video}, FirstSeenNS: time.Date(2027, 1, 2, 18, 46, 0, 0, time.UTC).UnixNano()},
	})
	if !resolved[0].OK || resolved[0].NS != original.UnixNano() {
		t.Fatalf("resolved=%+v want durable original %d", resolved[0], original.UnixNano())
	}
}

func TestOverviewAddedAtNewBatchKeepsBirthTimeAndMissingFallsBack(t *testing.T) {
	store, dir := openTestStore(t)
	root := filepath.Join(dir, "media")
	newBatch := filepath.Join(root, "SSIS-588", "SSIS-588.mp4")
	external := filepath.Join(root, "EXT-001", "EXT-001.mp4")
	oldExisting := filepath.Join(root, "OLD-001", "OLD-001.mp4")
	missing := filepath.Join(root, "missing", "missing.mp4")
	writeOverviewVideo(t, newBatch, time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC))
	writeOverviewVideo(t, external, time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC))
	writeOverviewVideo(t, oldExisting, time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC))
	creationTimes := map[string]time.Time{
		newBatch:    time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC),
		external:    time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC),
		oldExisting: time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC),
	}
	store.mediaTimes.SetStatFunc(creationProbe(creationTimes))
	// New batch first-seen is later than its btime; the btime must win.
	insertOverviewFixture(t, store, overviewFixtureOptions{
		id: "new", video: newBatch, createdAt: "2026-12-25T09:00:00",
		finishedAt: "2026-12-25T09:00:00", addedAt: "2026-12-25T09:00:00",
	})
	// Existing old file scraped much later still sorts by its birth time.
	insertOverviewFixture(t, store, overviewFixtureOptions{
		id: "old", video: oldExisting, createdAt: "2026-12-28T09:00:00",
		finishedAt: "2026-12-28T09:00:00", addedAt: "2026-12-28T09:00:00",
	})
	insertOverviewFixture(t, store, overviewFixtureOptions{
		id: "external", video: external, createdAt: "2026-12-23T09:00:00",
		finishedAt: "2026-12-23T09:00:00", addedAt: "2026-12-23T09:00:00",
	})
	insertOverviewFixture(t, store, overviewFixtureOptions{
		id: "missing", video: missing, createdAt: "2026-12-18T09:00:00",
		finishedAt: "2026-12-18T09:00:00", addedAt: "2026-12-18T09:00:00",
	})
	wantDesc := "external,new,missing,old"
	if got := strings.Join(collectOverviewPages(t, store, TaskFilters{Sort: "added_at", Direction: "desc"}, 2), ","); got != wantDesc {
		t.Fatalf("desc=%s want %s", got, wantDesc)
	}
	wantAsc := "old,missing,new,external"
	if got := strings.Join(collectOverviewPages(t, store, TaskFilters{Sort: "added_at", Direction: "asc"}, 2), ","); got != wantAsc {
		t.Fatalf("asc=%s want %s", got, wantAsc)
	}
}

func seedDurableLibraryFilm(t *testing.T, store *TaskStore, id, video, createdAt, finishedAt, addedAt string, filmAddedAt string) {
	t.Helper()
	insertOverviewFixture(t, store, overviewFixtureOptions{
		id: id, video: video, createdAt: createdAt, finishedAt: finishedAt, addedAt: addedAt,
	})
	if _, err := store.DB().Exec(`INSERT OR REPLACE INTO library_films SELECT id,summary,payload FROM tasks WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	if filmAddedAt != "" {
		key := "file:" + NormalizePath(video)
		if _, err := store.DB().Exec(`INSERT OR REPLACE INTO film_added(film_key,added_at,source,first_id) VALUES(?,?,?,?)`,
			key, filmAddedAt, "scrape", id); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMigrationBackfillsDurableFirstSeenFromLibraryAndFilmAdded(t *testing.T) {
	store, dir := openTestStore(t)
	ctx := context.Background()
	root := filepath.Join(dir, "media")
	hmnVideo := filepath.Join(root, "HMN-446", "HMN-446.mp4")
	jurVideo := filepath.Join(root, "JUR-769", "JUR-769.mp4")
	// HMN-446 has summary added_at/created_at; JUR-769 has no summary time and
	// must fall back to film_added.added_at.
	seedDurableLibraryFilm(t, store, "HMN-446", hmnVideo,
		"2026-12-19T00:00:00Z", "2026-12-19T00:00:00Z", "2026-12-19T00:00:00Z", "")
	seedDurableLibraryFilm(t, store, "JUR-769", jurVideo,
		"", "", "", "2026-12-07T00:00:00Z")
	// Force the durable migration to run again on the next open.
	if _, err := store.DB().ExecContext(ctx, `DELETE FROM task_store_meta WHERE key='durable_media_times_v1'`); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, mediatime.DurableFileName)); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}

	reopened, err := OpenTaskStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	repaired := time.Date(2027, 1, 2, 16, 10, 0, 0, time.UTC)
	reopened.mediaTimes.SetStatFunc(creationProbe(map[string]time.Time{
		hmnVideo: repaired,
		jurVideo: repaired,
	}))
	got := reopened.mediaTimes.ResolveQueries(ctx, []mediatime.Query{
		{IDs: []string{"HMN-446"}, Paths: []string{hmnVideo}},
		{IDs: []string{"JUR-769"}, Paths: []string{jurVideo}},
	})
	if !got[0].OK || got[0].NS != durableHMNFirstSeen {
		t.Fatalf("HMN-446 backfill=%+v want %d", got[0], durableHMNFirstSeen)
	}
	if !got[1].OK || got[1].NS != durableJURFirstSeen {
		t.Fatalf("JUR-769 backfill=%+v want %d", got[1], durableJURFirstSeen)
	}
	// The migration also records these stable positions so later summary/film
	// cleanup cannot drop them.
	if _, err := os.Stat(filepath.Join(dir, mediatime.DurableFileName)); err != nil {
		t.Fatalf("durable store missing after migration: %v", err)
	}
}

func TestMigrationCopiesExistingRepairLedgerOriginalBeforeClear(t *testing.T) {
	store, dir := openTestStore(t)
	ctx := context.Background()
	video := filepath.Join(dir, "media", "HMN-446", "HMN-446.mp4")
	repairDB := createTaskRepairDB(t, dir)
	originalMTime := int64(1797624299090515317)
	if _, err := repairDB.Exec(`INSERT INTO jobs(id,film_id) VALUES('j_hmn','HMN-446')`); err != nil {
		t.Fatal(err)
	}
	if _, err := repairDB.Exec(`INSERT INTO commits(job_id,phase,original_meta,created_at) VALUES('j_hmn','cleaned',?,?)`,
		`{"mtime_ns":`+strconv.FormatInt(originalMTime, 10)+`}`, "2027-01-02T16:10:00Z"); err != nil {
		t.Fatal(err)
	}
	repairDB.Close()
	if _, err := store.DB().ExecContext(ctx, `DELETE FROM task_store_meta WHERE key='durable_media_times_v1'`); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenTaskStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })

	// Clear the repair ledger after the migration copied the original time.
	clearDB, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(dir, "video-repair.sqlite3")))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := clearDB.Exec(`DELETE FROM commits`); err != nil {
		t.Fatal(err)
	}
	if _, err := clearDB.Exec(`DELETE FROM jobs`); err != nil {
		t.Fatal(err)
	}
	clearDB.Close()

	repaired := time.Date(2027, 1, 2, 16, 10, 0, 0, time.UTC)
	writeOverviewVideo(t, video, repaired)
	reopened.mediaTimes.SetStatFunc(creationProbe(map[string]time.Time{video: repaired}))
	got := reopened.mediaTimes.ResolveQueries(ctx, []mediatime.Query{
		{IDs: []string{"HMN-446"}, Paths: []string{video}},
	})
	if !got[0].OK || got[0].NS != originalMTime {
		t.Fatalf("ledger-copied original=%+v want %d", got[0], originalMTime)
	}
}
