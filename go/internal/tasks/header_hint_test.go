package tasks

import (
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
)

func TestGapHeaderHint(t *testing.T) {
	p := filepath.Join(t.TempDir(), "header.webp")
	if err := os.WriteFile(p, []byte("RIFF0000WEBP"), 0600); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int64
	hint := func(f *os.File) error {
		if offset, err := f.Seek(0, 1); err != nil || offset != 0 {
			t.Error("hint not before first read")
		}
		calls.Add(1)
		return os.ErrPermission
	}
	t.Setenv("JAVSP_GAP_RANDOM_READ", "0")
	if gapHeaderHint(true, hint, 2) != nil {
		t.Fatal("disabled")
	}
	t.Setenv("JAVSP_GAP_RANDOM_READ", "1")
	if gapHeaderHint(false, hint, 2) != nil || gapHeaderHint(true, nil, 2) != nil {
		t.Fatal("outside gap or unsupported")
	}
	h := gapHeaderHint(true, hint, 2)
	if validateImageOpen(p+".missing", h) || calls.Load() != 0 {
		t.Fatal("missing path")
	}
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if !validateImageOpen(p, h) {
				t.Error("hint failure changed result")
			}
		}()
	}
	wg.Wait()
	if calls.Load() != 2 {
		t.Fatalf("calls=%d", calls.Load())
	}
}
