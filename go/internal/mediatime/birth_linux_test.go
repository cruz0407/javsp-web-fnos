//go:build linux

package mediatime

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestStatxBtimeParsing(t *testing.T) {
	var st unix.Statx_t
	st.Btime.Sec = 1700000000
	st.Btime.Nsec = 123
	if _, ok := statxBtimeNS(st); ok {
		t.Fatal("mask without STATX_BTIME must not report a birth time")
	}
	st.Mask = unix.STATX_BTIME
	if ns, ok := statxBtimeNS(st); !ok || ns != 1700000000*1e9+123 {
		t.Fatalf("statx btime=%d ok=%v", ns, ok)
	}
	st.Btime.Sec = 0
	if _, ok := statxBtimeNS(st); ok {
		t.Fatal("zero btime seconds must report ok=false")
	}
	st.Btime.Sec = 1700000000
	st.Btime.Nsec = 0
	if ns, ok := statxBtimeNS(st); !ok || ns != 1700000000*1e9 {
		t.Fatalf("whole-second statx btime=%d ok=%v", ns, ok)
	}
}

func TestBirthTimeOnTempFileOrMtimeFallback(t *testing.T) {
	root := t.TempDir()
	video := filepath.Join(root, "film.mp4")
	mtime := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	if err := os.WriteFile(video, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(video, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	btime, hasBtime := birthTimeNS(video)
	resolver := NewResolver(t.TempDir())
	got := resolver.Resolve(context.Background(), []string{video})
	if !hasBtime {
		resolver.wg.Wait()
		got = resolver.Resolve(nil, []string{video})
	}
	if !got.Known {
		t.Fatalf("resolve=%+v", got)
	}
	if hasBtime {
		if btime <= 0 || got.NS != btime {
			t.Fatalf("birth time=%d resolved=%d", btime, got.NS)
		}
		return
	}
	// The test filesystem has no btime: the resolver must fall back to mtime.
	if got.NS != mtime.UnixNano() {
		t.Fatalf("mtime fallback=%d want %d", got.NS, mtime.UnixNano())
	}
}
