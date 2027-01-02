package mediatime

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func put(t *testing.T, p, body string) string {
	t.Helper()
	if e := os.MkdirAll(filepath.Dir(p), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(p, []byte(body), 0600); e != nil {
		t.Fatal(e)
	}
	return p
}
func TestKeyOrder(t *testing.T) {
	a := Key{true, 1790000000000000000, "z"}
	b := Key{true, a.NS + 1, "a"}
	if !Less(a, b, "z", "a", true) || !Less(b, a, "a", "z", false) {
		t.Fatal("nanoseconds lost")
	}
	b.NS = a.NS
	for _, asc := range []bool{false, true} {
		if !Less(b, a, "z", "a", asc) || !Less(b, b, "a", "b", asc) || !Less(a, Key{}, "z", "a", asc) || Less(Key{}, a, "a", "z", asc) {
			t.Fatal("tie or unknown")
		}
	}
}
func TestMappedRolesRenameAndExternal(t *testing.T) {
	d := t.TempDir()
	p := put(t, filepath.Join(d, "sub", "a.mp4"), "a")
	input := put(t, filepath.Join(d, "input.mp4"), "i")
	t.Setenv("JAVSP_FNOS_PATH_MAP", d+"=/host,"+filepath.Dir(p)+"=/host/nested")
	r := NewResolver(d)
	var n atomic.Int64
	n.Store(100)
	r.SetStatFunc(func(p string) (int64, bool) {
		if filepath.Base(p) == "input.mp4" {
			return 500, true
		}
		return n.Load(), true
	})
	q := Candidates([]string{"/host/nested/a.mp4", "/host/nested/a-preview.mp4"}, []string{input}, "", "", "")
	key := r.ResolveQueries(nil, []Query{q})[0]
	if key.NS != 100 || key.Tie != canonical(p) {
		t.Fatal(key)
	}
	if got := r.Resolve(nil, []string{"/host/nested/../input.mp4"}); got.Known {
		t.Fatal(got)
	}
	renamed := filepath.Join(d, "sub", "z.mp4")
	if e := os.Rename(p, renamed); e != nil {
		t.Fatal(e)
	}
	if got := r.Resolve(nil, []string{renamed}); got != key {
		t.Fatal(got)
	}
	n.Store(200)
	if got := r.Resolve(nil, []string{renamed}); got != key {
		t.Fatal("early refresh")
	}
	r.mu.Lock()
	x := r.cache[canonical(renamed)]
	x.expires = time.Now()
	r.cache[canonical(renamed)] = x
	r.mu.Unlock()
	if got := r.Resolve(nil, []string{renamed}); got.NS != 200 || got.Tie != canonical(renamed) {
		t.Fatal(got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	n.Store(300)
	r.Invalidate()
	if k := r.Resolve(ctx, []string{renamed}); k.NS != 200 {
		t.Fatal(k)
	}
	if k := r.Resolve(nil, []string{renamed}); k.NS != 300 {
		t.Fatal(k)
	}
}
func TestNoBirthFrozenAndAbsent(t *testing.T) {
	dir := t.TempDir()
	p := put(t, filepath.Join(dir, "x.mp4"), "x")
	r := NewResolver(dir)
	r.SetStatFunc(func(string) (int64, bool) { return 0, false })
	if k := r.Resolve(nil, []string{p}); k.Known {
		t.Fatal("unverified content")
	}
	r.wg.Wait()
	first := r.Resolve(nil, []string{p})
	if !first.Known {
		t.Fatal(first)
	}
	later := time.Unix(1500000000, 0)
	if e := os.Chtimes(p, later, later); e != nil {
		t.Fatal(e)
	}
	r.Invalidate()
	if got := r.Resolve(nil, []string{p}); got != first {
		t.Fatal(got)
	}
	r.wg.Wait()
	if got := r.Resolve(nil, []string{p}); got != first {
		t.Fatal(got)
	}
	if e := os.Remove(p); e != nil {
		t.Fatal(e)
	}
	r.Invalidate()
	if got := r.Resolve(nil, []string{p}); got != first {
		t.Fatal(got)
	}
}
