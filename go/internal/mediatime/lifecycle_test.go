package mediatime

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestCancelledProbeDoesNotBlockOrCommit(t *testing.T) {
	d := t.TempDir()
	p := put(t, filepath.Join(d, "x.mp4"), "x")
	r := NewResolver(d)
	started, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	r.SetStatFunc(func(string) (int64, bool) { close(started); <-release; return 1, true })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan Key, 1)
	go func() { done <- r.Resolve(ctx, []string{p}) }()
	<-started
	cancel()
	select {
	case k := <-done:
		if k.Known || len(r.cache) != 0 {
			t.Fatal(k)
		}
	case <-time.After(time.Second):
		t.Fatal("cancel waited for stat")
	}
}
func TestInvalidateDiscardsInFlightProbe(t *testing.T) {
	d := t.TempDir()
	p := put(t, filepath.Join(d, "movie.mp4"), "movie")
	r := NewResolver(d)
	started, release := make(chan struct{}), make(chan struct{})
	var once atomic.Bool
	r.SetStatFunc(func(string) (int64, bool) {
		if once.CompareAndSwap(false, true) {
			close(started)
			<-release
		}
		return 100, true
	})
	result := make(chan Key, 1)
	go func() { result <- r.Resolve(nil, []string{p}) }()
	<-started
	r.SetStatFunc(func(string) (int64, bool) { return 300, true })
	close(release)
	select {
	case k := <-result:
		if k.NS != 300 {
			t.Fatal(k)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stale probe blocked")
	}
}
func TestRepeatRepairRollbackAndWriteFailure(t *testing.T) {
	d := t.TempDir()
	p := put(t, filepath.Join(d, "film.mp4"), "source")
	r := NewResolver(d)
	if _, e := r.Capture(p, proof(t, p)); e != nil {
		t.Fatal(e)
	}
	want := r.Resolve(nil, []string{p})
	db, e := r.database()
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	var syncMode int
	if e = db.QueryRow("PRAGMA synchronous").Scan(&syncMode); e != nil || syncMode != 2 {
		t.Fatal(syncMode, e)
	}
	for i, body := range []string{"candidate one", "candidate two", "candidate one", "source"} {
		name := "candidate.part"
		if i >= 2 {
			name = "restore.part"
		}
		c := put(t, filepath.Join(d, name), body)
		src, dst := proof(t, p), proof(t, c)
		if i == 0 {
			if _, e = db.Exec(`CREATE TRIGGER reject_pending BEFORE INSERT ON media_time_v2 WHEN new.pending_op IS NOT NULL BEGIN SELECT raise(ABORT,'disk failure');END`); e != nil {
				t.Fatal(e)
			}
			if _, e = r.Begin(p, c, src, dst); e == nil || !r.Settled() {
				t.Fatal("failed handoff did not roll back")
			}
			if _, e = db.Exec("DROP TRIGGER reject_pending"); e != nil {
				t.Fatal(e)
			}
		}
		token, e := r.Begin(p, c, src, dst)
		if e != nil {
			t.Fatal(e)
		}
		if e = os.Rename(c, p); e != nil {
			t.Fatal(e)
		}
		if got := r.Resolve(nil, []string{p}); got != want || r.Settled() {
			t.Fatal(got)
		}
		if e = r.Finish(p, token); e != nil {
			t.Fatal(e)
		}
		if got := r.Resolve(nil, []string{p}); got != want || !r.Settled() {
			t.Fatal(got)
		}
	}
	rows, e := load(context.Background(), db, []string{canonical(p)})
	if e != nil || rows[canonical(p)].NS != want.NS {
		t.Fatal(e, rows)
	}
}
func TestBoundariesRemoteAndMappingConflicts(t *testing.T) {
	d := t.TempDir()
	root := filepath.Join(d, "root")
	p := put(t, filepath.Join(root, "a.mp4"), "a")
	other := put(t, filepath.Join(d, "other", "a.mp4"), "b")
	t.Setenv("JAVSP_FNOS_MEDIA_DIRS", root)
	r := NewResolver(d)
	q := Query{Paths: []string{p}, Remote: true}
	if r.ResolveQueries(nil, []Query{q})[0].Known || r.Resolve(nil, []string{other}).Known {
		t.Fatal("outside root or remote accepted")
	}
	t.Setenv("JAVSP_FNOS_PATH_MAP", root+"=/host,"+filepath.Dir(other)+"=/host")
	q.Paths = []string{"/host/a.mp4"}
	if r.ResolveQueries(nil, []Query{q})[0].Known {
		t.Fatal("ambiguous mapping")
	}
	v := r.Version()
	t.Setenv("JAVSP_FNOS_PATH_MAP", root+"=/host")
	if x := r.ResolveQueries(nil, []Query{q})[0]; x.Tie != canonical(p) || r.Version() == v {
		t.Fatal(x)
	}
	if e := os.Symlink(other, filepath.Join(root, "escape.mp4")); e == nil && r.Resolve(nil, []string{filepath.Join(root, "escape.mp4")}).Known {
		t.Fatal("escape link")
	}
}
