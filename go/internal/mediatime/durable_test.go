package mediatime

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func proof(t *testing.T, p string) FileProof {
	t.Helper()
	id, e := inspect(p, nil)
	if e != nil {
		t.Fatal(e)
	}
	return FileProof{Dev: id.Dev, Ino: id.Ino, Size: id.Size, Mtime: id.Mtime}
}
func TestPendingCrashRecoveryAndCAS(t *testing.T) {
	for _, state := range []string{"before", "after", "third", "finish"} {
		t.Run(state, func(t *testing.T) {
			d := t.TempDir()
			p := put(t, filepath.Join(d, "a.mp4"), "old")
			c := put(t, filepath.Join(d, "candidate.part"), "new")
			r := NewResolver(d)
			if _, e := r.Capture(p, proof(t, p)); e != nil {
				t.Fatal(e)
			}
			want := r.Resolve(nil, []string{p})
			if !want.Known {
				t.Fatal(want)
			}
			a, b := proof(t, p), proof(t, c)
			var wg sync.WaitGroup
			ch := make(chan string, 2)
			for i := 0; i < 2; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					if token, e := r.Begin(p, c, a, b); e == nil {
						ch <- token
					}
				}()
			}
			wg.Wait()
			close(ch)
			if len(ch) != 1 || r.Settled() {
				t.Fatal("CAS")
			}
			token := <-ch
			if r.Finish(p, "wrong") == nil {
				t.Fatal("stale token")
			}
			if got := r.Resolve(nil, []string{p}); got != want || r.Settled() {
				t.Fatal(got)
			}
			if state != "before" {
				if e := os.Rename(c, p); e != nil {
					t.Fatal(e)
				}
			}
			if state == "third" {
				other := put(t, filepath.Join(d, "third.part"), "third")
				if e := os.Rename(other, p); e != nil {
					t.Fatal(e)
				}
			}
			if state == "finish" {
				if e := r.Finish(p, token); e != nil {
					t.Fatal(e)
				}
			}
			cold := NewResolver(d)
			if e := cold.Initialize(true, nil); e != nil {
				t.Fatal(e)
			}
			got := cold.Resolve(nil, []string{p})
			if state == "third" {
				if got.Known || cold.Settled() {
					t.Fatal("third party inherited", got)
				}
				return
			}
			if got != want || !cold.Settled() {
				t.Fatal(got, want)
			}
			db, e := cold.database()
			if e != nil {
				t.Fatal(e)
			}
			defer db.Close()
			rows, e := load(context.Background(), db, []string{canonical(p)})
			if e != nil || rows[canonical(p)].Op != "" {
				t.Fatal(rows, e)
			}
		})
	}
}
