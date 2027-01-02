package videorepair

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"javsp-go/internal/mediatime"
)

// TestCaptureOriginalCreationTimePersistsDurableOriginal checks that the
// repair pipeline captures the pre-replacement original time into the stable
// creation-time store and keeps that earliest value across a consecutive
// repair, a cleared repair list and a restart.
func TestCaptureOriginalCreationTimePersistsDurableOriginal(t *testing.T) {
	dataDir := t.TempDir()
	root := filepath.Join(t.TempDir(), "media")
	filmDir := filepath.Join(root, "HMN-446")
	if err := os.MkdirAll(filmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	video := filepath.Join(filmDir, "HMN-446.mp4")
	if err := os.WriteFile(video, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	originalMTime := time.Date(2027, 1, 2, 16, 10, 0, 0, time.UTC).UnixNano()
	if err := os.Chtimes(video, time.Unix(0, originalMTime), time.Unix(0, originalMTime)); err != nil {
		t.Fatal(err)
	}

	store, err := OpenStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	manager := &Manager{store: store, deps: Deps{DataDir: dataDir}}

	job := &JobRecord{ID: "j_durable", FilmID: "HMN-446"}
	target := &FilmTarget{FilmID: "HMN-446", FilmIDs: []string{"HMN-446", "task-alias"}, Path: video}
	src := &LockedSource{Path: video, Stat: SourceStat{MTimeNS: originalMTime}}
	if _, err := manager.captureOriginalCreationTime(job, target, src); err != nil {
		t.Fatalf("capture original: %v", err)
	}
	stored, ok := mediatime.LookupOriginalTime(dataDir, []string{"HMN-446"}, []string{video})
	if !ok || stored <= 0 {
		t.Fatalf("durable original missing: value=%d ok=%v", stored, ok)
	}
	// A second capture (consecutive repair with a newer inode timestamp) must
	// keep the already recorded earliest original time.
	laterSrc := &LockedSource{Path: video, Stat: SourceStat{MTimeNS: originalMTime + int64(time.Hour)}}
	if _, err := manager.captureOriginalCreationTime(job, target, laterSrc); err != nil {
		t.Fatalf("recapture original: %v", err)
	}
	if again, ok := mediatime.LookupOriginalTime(dataDir, []string{"HMN-446"}, []string{video}); !ok || again != stored {
		t.Fatalf("durable original moved: %d -> %d (ok=%v)", stored, again, ok)
	}

	// Clearing the repair list removes the ledger rows but never the durable
	// original creation time.
	seedClearBatch(t, manager, "b_durable", []clearSeedJob{
		{id: "j_durable", status: "success", commit: &CommitRecord{Phase: "cleaned", BackupState: "deleted"}},
	})
	if _, err := manager.store.ClearTerminalRecords(); err != nil {
		t.Fatalf("clear repair list: %v", err)
	}
	if afterClear, ok := mediatime.LookupOriginalTime(dataDir, []string{"HMN-446"}, []string{video}); !ok || afterClear != stored {
		t.Fatalf("durable original lost after clear: %d -> %d (ok=%v)", stored, afterClear, ok)
	}

	// A fresh resolver (restart) still resolves the film to the durable time.
	resolver := mediatime.NewResolver(dataDir)
	resolver.SetStatFunc(func(string) (int64, bool) { return originalMTime + int64(24*time.Hour), true })
	got := resolver.ResolveQueries(nil, []mediatime.Query{
		{IDs: []string{"HMN-446"}, Paths: []string{video}},
	})
	if !got[0].OK || got[0].NS != stored {
		t.Fatalf("restarted resolve=%+v want %d", got[0], stored)
	}
}
