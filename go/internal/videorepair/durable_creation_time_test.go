package videorepair

import (
	"javsp-go/internal/mediatime"
	"os"
	"path/filepath"
	"testing"
)

func TestCaptureSurvivesClearAndRejectsChangedSource(t *testing.T) {
	d := t.TempDir()
	p := filepath.Join(t.TempDir(), "film.mp4")
	if e := os.WriteFile(p, []byte("movie"), 0600); e != nil {
		t.Fatal(e)
	}
	store, e := OpenStore(d)
	if e != nil {
		t.Fatal(e)
	}
	defer store.Close()
	r := mediatime.NewResolver(d)
	m := &Manager{store: store, deps: Deps{DataDir: d, MediaTimes: r}}
	fi, e := os.Stat(p)
	if e != nil {
		t.Fatal(e)
	}
	src := &LockedSource{Path: p, Stat: statFromInfo(fi)}
	if _, e = m.captureOriginalCreationTime(src, ""); e != nil {
		t.Fatal(e)
	}
	want := r.Resolve(nil, []string{p})
	if !want.Known {
		t.Fatal(want)
	}
	src.Stat.Size++
	if _, e = m.captureOriginalCreationTime(src, ""); e == nil {
		t.Fatal("invalid source")
	}
	seedClearBatch(t, m, "batch", []clearSeedJob{{id: "job", status: "success", commit: &CommitRecord{Phase: "cleaned", BackupState: "deleted"}}})
	if _, e = store.ClearTerminalRecords(); e != nil {
		t.Fatal(e)
	}
	if k := mediatime.NewResolver(d).Resolve(nil, []string{p}); k != want {
		t.Fatal(k, want)
	}
}
