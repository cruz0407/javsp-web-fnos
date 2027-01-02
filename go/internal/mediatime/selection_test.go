package mediatime

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPrimaryConvergesAfterPartialDiscovery(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a.mp4"), filepath.Join(dir, "b.mp4")
	probe := func(p string) (int64, bool) {
		if filepath.Base(p) == "a.mp4" {
			return 100, true
		}
		return 300, true
	}
	for _, p := range []string{b, a} {
		if err := os.WriteFile(p, []byte(p), 0600); err != nil {
			t.Fatal(err)
		}
		r := NewResolver(dir)
		r.SetStatFunc(probe)
		if p == b {
			if got := r.Resolve(nil, []string{a, b}); got.NS != 300 {
				t.Fatal(got)
			}
		} else {
			if got := r.Resolve(nil, []string{a}); got.NS != 100 {
				t.Fatal(got)
			}
		}
	}
	r := NewResolver(dir)
	r.SetStatFunc(probe)
	for _, paths := range [][]string{{b, a}, {a, b}, {b, b, a}} {
		if got := r.Resolve(nil, paths); got.NS != 100 || got.Tie != canonical(a) {
			t.Fatalf("primary=%+v", got)
		}
	}
	if got := r.ResolveQueries(nil, []Query{{Paths: []string{b}, Inputs: []string{a}}})[0]; got.NS != 300 {
		t.Fatal("lower role took precedence", got)
	}
}
