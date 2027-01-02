package mediatime

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

const (
	hmnFirstSeen = int64(1797638400000000000) // 2026-12-19T00:00:00Z
	jurFirstSeen = int64(1796601600000000000) // 2026-12-07T00:00:00Z
)

func TestDurableOriginalTimeSurvivesClearedRepairLedger(t *testing.T) {
	dataDir := t.TempDir()
	video := filepath.Join(t.TempDir(), "HMN-446.mp4")
	repairedAt := time.Date(2027, 1, 2, 16, 10, 0, 0, time.UTC)
	writeVideoAt(t, video, repairedAt)

	if err := RecordOriginalTime(dataDir, []string{"HMN-446"}, []string{video}, hmnOriginalMTime); err != nil {
		t.Fatal(err)
	}
	// Simulate the repair ledger, then the user clearing every list row.
	db := createRepairDB(t, dataDir)
	insertRepairCommit(t, db, "j_hmn", "HMN-446", "cleaned",
		`{"mtime_ns":`+strconvI64(hmnOriginalMTime)+`}`, "2027-01-02T16:10:00Z")
	if _, err := db.Exec(`DELETE FROM commits`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM jobs`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	resolver := NewResolver(dataDir)
	resolver.SetStatFunc(func(path string) (int64, bool) {
		if canonicalPath(path) == canonicalPath(video) {
			return repairedAt.UnixNano(), true
		}
		return 0, false
	})
	// Resolves by film id, by group task_id, and by exact path alone.
	for _, query := range []Query{
		{IDs: []string{"HMN-446"}, Paths: []string{video}},
		{IDs: []string{"merged", "HMN-446"}, Paths: []string{video}},
		{Paths: []string{video}},
	} {
		got := resolver.ResolveQueries(context.Background(), []Query{query})[0]
		if !got.OK || got.NS != hmnOriginalMTime {
			t.Fatalf("query %+v resolved=%+v want durable original %d", query, got, hmnOriginalMTime)
		}
	}

	// Restart (new resolver) after completely deleting the repair database.
	if err := os.Remove(filepath.Join(dataDir, repairDBFileName)); err != nil {
		t.Fatal(err)
	}
	restarted := NewResolver(dataDir)
	restarted.SetStatFunc(func(string) (int64, bool) { return repairedAt.UnixNano(), true })
	got := restarted.ResolveQueries(context.Background(), []Query{
		{IDs: []string{"HMN-446"}, Paths: []string{video}},
	})[0]
	if !got.OK || got.NS != hmnOriginalMTime {
		t.Fatalf("restarted resolve=%+v want %d", got, hmnOriginalMTime)
	}
}

func TestFirstSeenCapKeepsLegacyHmnAndJurAtOriginalPosition(t *testing.T) {
	root := t.TempDir()
	hmn := filepath.Join(root, "HMN-446", "HMN-446.mp4")
	jur := filepath.Join(root, "JUR-769", "JUR-769.mp4")
	hmnRepaired := time.Date(2027, 1, 2, 16, 10, 0, 0, time.UTC)
	jurRepaired := time.Date(2027, 1, 2, 18, 8, 0, 0, time.UTC)
	writeVideoAt(t, hmn, hmnRepaired)
	writeVideoAt(t, jur, jurRepaired)

	resolver := NewResolver(t.TempDir())
	resolver.SetStatFunc(func(path string) (int64, bool) {
		switch canonicalPath(path) {
		case canonicalPath(hmn):
			return hmnRepaired.UnixNano(), true
		case canonicalPath(jur):
			return jurRepaired.UnixNano(), true
		default:
			return 0, false
		}
	})
	got := resolver.ResolveQueries(context.Background(), []Query{
		{IDs: []string{"HMN-446"}, Paths: []string{hmn}, FirstSeenNS: hmnFirstSeen},
		{IDs: []string{"JUR-769"}, Paths: []string{jur}, FirstSeenNS: jurFirstSeen},
	})
	if !got[0].OK || got[0].NS != hmnFirstSeen {
		t.Fatalf("HMN-446=%+v want first-seen %d", got[0], hmnFirstSeen)
	}
	if !got[1].OK || got[1].NS != jurFirstSeen {
		t.Fatalf("JUR-769=%+v want first-seen %d", got[1], jurFirstSeen)
	}

	// Without a first-seen record the current (repaired) birth time is all we
	// know and must not be fabricated.
	plain := NewResolver(t.TempDir())
	plain.SetStatFunc(func(string) (int64, bool) { return hmnRepaired.UnixNano(), true })
	got = plain.ResolveQueries(context.Background(), []Query{
		{IDs: []string{"HMN-446"}, Paths: []string{hmn}},
	})
	if !got[0].OK || got[0].NS != hmnRepaired.UnixNano() {
		t.Fatalf("without first-seen=%+v want birth %d", got[0], hmnRepaired.UnixNano())
	}
}

func TestFirstSeenDoesNotOverrideEarlierBirthTimeForNewBatch(t *testing.T) {
	video := filepath.Join(t.TempDir(), "ssis-588.mp4")
	btime := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	firstSeen := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	writeVideoAt(t, video, time.Date(2027, 1, 2, 16, 10, 0, 0, time.UTC))

	resolver := NewResolver(t.TempDir())
	resolver.SetStatFunc(func(string) (int64, bool) { return btime.UnixNano(), true })
	got := resolver.ResolveQueries(context.Background(), []Query{
		{IDs: []string{"SSIS-588"}, Paths: []string{video}, FirstSeenNS: firstSeen.UnixNano()},
	})
	if !got[0].OK || got[0].NS != btime.UnixNano() {
		t.Fatalf("new batch=%+v want btime %d", got[0], btime.UnixNano())
	}
}

func TestBackfillDurableFirstSeenCapsLegacyWithoutCallerFirstSeen(t *testing.T) {
	dataDir := t.TempDir()
	video := filepath.Join(t.TempDir(), "JUR-769.mp4")
	repaired := time.Date(2027, 1, 2, 18, 8, 0, 0, time.UTC)
	writeVideoAt(t, video, repaired)

	if err := BackfillDurableTimes(dataDir, []FirstSeenRecord{
		{IDs: []string{"JUR-769"}, Paths: []string{video}, TimeNS: jurFirstSeen},
	}); err != nil {
		t.Fatal(err)
	}
	resolver := NewResolver(dataDir)
	resolver.SetStatFunc(func(string) (int64, bool) { return repaired.UnixNano(), true })
	got := resolver.ResolveQueries(context.Background(), []Query{
		{IDs: []string{"JUR-769"}, Paths: []string{video}},
	})[0]
	if !got.OK || got.NS != jurFirstSeen {
		t.Fatalf("backfilled legacy=%+v want %d", got, jurFirstSeen)
	}

	// The same durable first_seen row must never override an earlier btime.
	btime := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	resolver.SetStatFunc(func(string) (int64, bool) { return btime.UnixNano(), true })
	got = resolver.ResolveQueries(context.Background(), []Query{
		{IDs: []string{"JUR-769"}, Paths: []string{video}},
	})[0]
	if !got.OK || got.NS != btime.UnixNano() {
		t.Fatalf("earlier btime=%+v want %d", got, btime.UnixNano())
	}

	// A missing file still resolves to the durable first-seen position.
	missing := filepath.Join(t.TempDir(), "missing.mp4")
	if err := BackfillDurableTimes(dataDir, []FirstSeenRecord{
		{IDs: []string{"MISSING-1"}, Paths: []string{missing}, TimeNS: hmnFirstSeen},
	}); err != nil {
		t.Fatal(err)
	}
	fresh := NewResolver(dataDir)
	got = fresh.ResolveQueries(context.Background(), []Query{
		{IDs: []string{"MISSING-1"}, Paths: []string{missing}},
	})[0]
	if !got.OK || got.NS != hmnFirstSeen {
		t.Fatalf("missing durable first-seen=%+v want %d", got, hmnFirstSeen)
	}
}

func TestBackfillCopiesExistingRepairLedgerBeforeLaterClear(t *testing.T) {
	dataDir := t.TempDir()
	video := filepath.Join(t.TempDir(), "HMN-446.mp4")
	repaired := time.Date(2027, 1, 2, 16, 10, 0, 0, time.UTC)
	writeVideoAt(t, video, repaired)
	db := createRepairDB(t, dataDir)
	insertRepairCommit(t, db, "j_hmn", "HMN-446", "cleaned",
		`{"mtime_ns"`+`:`+strconvI64(hmnOriginalMTime)+`}`, "2027-01-02T16:10:00Z")
	db.Close()

	if err := BackfillDurableTimes(dataDir, []FirstSeenRecord{
		{IDs: []string{"HMN-446"}, Paths: []string{video}, TimeNS: hmnFirstSeen},
	}); err != nil {
		t.Fatal(err)
	}
	// Clear the ledger completely; the copied original time must remain.
	db = createRepairDB(t, dataDir)
	if _, err := db.Exec(`DELETE FROM commits`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM jobs`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	resolver := NewResolver(dataDir)
	resolver.SetStatFunc(func(string) (int64, bool) { return repaired.UnixNano(), true })
	got := resolver.ResolveQueries(context.Background(), []Query{
		{IDs: []string{"HMN-446"}, Paths: []string{video}},
	})[0]
	if !got.OK || got.NS != hmnOriginalMTime {
		t.Fatalf("copied ledger original=%+v want %d", got, hmnOriginalMTime)
	}
}

func TestRecordOriginalTimeKeepsEarliestAndBeatsLaterFirstSeen(t *testing.T) {
	dataDir := t.TempDir()
	video := filepath.Join(t.TempDir(), "film.mp4")
	writeVideoAt(t, video, time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC))
	if err := RecordOriginalTime(dataDir, []string{"FILM-1"}, []string{video}, hmnOriginalMTime); err != nil {
		t.Fatal(err)
	}
	// A later consecutive repair/time must not move the film forward.
	if err := RecordOriginalTime(dataDir, []string{"FILM-1"}, []string{video}, hmnOriginalMTime+1_000_000_000); err != nil {
		t.Fatal(err)
	}
	// A later first-seen backfill must not replace the authoritative original.
	if err := BackfillDurableTimes(dataDir, []FirstSeenRecord{
		{IDs: []string{"FILM-1"}, Paths: []string{video}, TimeNS: hmnFirstSeen},
	}); err != nil {
		t.Fatal(err)
	}
	got, ok := LookupOriginalTime(dataDir, []string{"FILM-1"}, nil)
	if !ok || got != hmnOriginalMTime {
		t.Fatalf("lookup=%d ok=%v want %d", got, ok, hmnOriginalMTime)
	}
}

func TestResolverDoesNotCreateDurableStoreOnRead(t *testing.T) {
	dataDir := t.TempDir()
	video := filepath.Join(t.TempDir(), "film.mp4")
	writeVideoAt(t, video, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	resolver := NewResolver(dataDir)
	resolver.SetStatFunc(func(string) (int64, bool) { return 0, false })
	_ = resolver.Resolve(context.Background(), []string{video})
	if _, err := os.Stat(filepath.Join(dataDir, DurableFileName)); !os.IsNotExist(err) {
		t.Fatalf("resolver must not create %s: %v", DurableFileName, err)
	}
}

func strconvI64(value int64) string {
	return strconv.FormatInt(value, 10)
}

func TestDurableFirstSeenCapsMtimeOnFilesystemWithoutBirthTime(t *testing.T) {
	dataDir := t.TempDir()
	video := filepath.Join(t.TempDir(), "HMN-446.mp4")
	repaired := time.Date(2027, 1, 2, 16, 10, 0, 0, time.UTC)
	writeVideoAt(t, video, repaired)
	if err := BackfillDurableTimes(dataDir, []FirstSeenRecord{
		{IDs: []string{"HMN-446"}, Paths: []string{video}, TimeNS: hmnFirstSeen},
	}); err != nil {
		t.Fatal(err)
	}
	resolver := NewResolver(dataDir)
	// statFunc reports no btime: the resolver falls back to the repaired
	// inode's mtime, and the durable first-seen cap still restores the
	// original library position.
	resolver.SetStatFunc(func(string) (int64, bool) { return 0, false })
	got := resolver.ResolveQueries(context.Background(), []Query{
		{IDs: []string{"HMN-446"}, Paths: []string{video}},
	})[0]
	if !got.OK || got.NS != hmnFirstSeen {
		t.Fatalf("no-btime resolve=%+v want %d", got, hmnFirstSeen)
	}
}

func TestFirstSeenCapIgnoresSmallClockSkew(t *testing.T) {
	video := filepath.Join(t.TempDir(), "film.mp4")
	firstSeen := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	btime := firstSeen.Add(10 * time.Minute) // skew, not a repaired inode
	writeVideoAt(t, video, btime)
	resolver := NewResolver(t.TempDir())
	resolver.SetStatFunc(func(string) (int64, bool) { return btime.UnixNano(), true })
	got := resolver.ResolveQueries(context.Background(), []Query{
		{IDs: []string{"FILM-1"}, Paths: []string{video}, FirstSeenNS: firstSeen.UnixNano()},
	})[0]
	if !got.OK || got.NS != btime.UnixNano() {
		t.Fatalf("small skew=%+v want btime %d", got, btime.UnixNano())
	}
}
