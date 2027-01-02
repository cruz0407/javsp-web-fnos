package videorepair

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestOriginalMetaPersistsBTimeWithoutChangingFileMeta(t *testing.T) {
	meta := FileMeta{Dev: 7, Ino: 100, Size: 1 << 20, MTimeNS: 1_700_000_000_000_000_000,
		CTimeNS: 1_700_000_000_000_000_001, Mode: 0100644, UID: 1000, GID: 1000, Nlink: 1,
		SHA256: strings.Repeat("a", 64)}
	btime := int64(1_699_999_999_000_000_000)
	raw := originalMetaJSON(meta, btime)

	// Existing recovery paths decode original_meta into FileMeta; the extra key
	// must not disturb the identity snapshot.
	var decoded FileMeta
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded != meta {
		t.Fatalf("decoded FileMeta=%+v want %+v", decoded, meta)
	}
	var extra struct {
		BTimeNS int64 `json:"btime_ns"`
	}
	if err := json.Unmarshal([]byte(raw), &extra); err != nil {
		t.Fatal(err)
	}
	if extra.BTimeNS != btime {
		t.Fatalf("btime_ns=%d want %d", extra.BTimeNS, btime)
	}

	// Without a birth time the key is omitted entirely (old records stay byte-identical).
	rawNoBTime := originalMetaJSON(meta, 0)
	if strings.Contains(rawNoBTime, "btime_ns") {
		t.Fatalf("unexpected btime_ns in %s", rawNoBTime)
	}
}

func TestInheritOriginalBTimeAcrossConsecutiveRepairs(t *testing.T) {
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	batch := &BatchRecord{ID: "b_btime", ActorID: "admin", RequestID: "req-btime", PayloadHash: "hash",
		CreatedAt: "2027-01-02T16:00:00Z", OrderMode: "selected", Schedule: "now"}
	jobs := []*JobRecord{
		{ID: "j_first", BatchID: "b_btime", Ordinal: 0, FilmID: "HMN-446", SourceKey: "s1", RootID: "root",
			RelativeName: "HMN-446/first.mp4", Status: "queued", Version: 1, CreatedAt: "2027-01-02T16:00:00Z", UpdatedAt: "2027-01-02T16:00:00Z"},
		{ID: "j_second", BatchID: "b_btime", Ordinal: 1, FilmID: "HMN-446", SourceKey: "s2", RootID: "root",
			RelativeName: "HMN-446/second.mp4", Status: "queued", Version: 1, CreatedAt: "2027-01-03T16:00:00Z", UpdatedAt: "2027-01-03T16:00:00Z"},
		{ID: "j_other", BatchID: "b_btime", Ordinal: 2, FilmID: "OTHER-001", SourceKey: "s3", RootID: "root",
			RelativeName: "OTHER-001/film.mp4", Status: "queued", Version: 1, CreatedAt: "2027-01-03T16:00:00Z", UpdatedAt: "2027-01-03T16:00:00Z"},
	}
	if err := store.CreateBatchAndJobs(batch, jobs); err != nil {
		t.Fatal(err)
	}
	priorBTime := int64(1_797_624_299_000_000_000)
	priorMTime := int64(1_797_624_299_090_515_317)
	if err := store.UpsertCommit(&CommitRecord{
		JobID: "j_first", Phase: "cleaned", OriginalMeta: originalMetaJSON(FileMeta{MTimeNS: priorMTime}, priorBTime),
		CreatedAt: "2027-01-02T16:10:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertCommit(&CommitRecord{
		JobID: "j_other", Phase: "cleaned", OriginalMeta: originalMetaJSON(FileMeta{MTimeNS: priorMTime}, priorBTime),
		CreatedAt: "2027-01-03T16:10:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	m := &Manager{store: store}
	// The repaired output preserved the original mtime; the next repair must
	// carry the original btime forward, not the previous repair's new inode btime.
	got := m.inheritOriginalBTime(&JobRecord{ID: "j_second", FilmID: "HMN-446"}, priorMTime, 1_800_000_000_000_000_000)
	if got != priorBTime {
		t.Fatalf("inherited btime=%d want %d", got, priorBTime)
	}
	// A fresh download with a different mtime keeps its own birth time.
	fresh := m.inheritOriginalBTime(&JobRecord{ID: "j_second", FilmID: "HMN-446"}, priorMTime+1, 1_800_000_000_000_000_000)
	if fresh != 1_800_000_000_000_000_000 {
		t.Fatalf("fresh btime=%d", fresh)
	}
	// Another film never inherits this film's record.
	other := m.inheritOriginalBTime(&JobRecord{ID: "j_new", FilmID: "OTHER-002"}, priorMTime, 1_800_000_000_000_000_000)
	if other != 1_800_000_000_000_000_000 {
		t.Fatalf("other film btime=%d", other)
	}
}
