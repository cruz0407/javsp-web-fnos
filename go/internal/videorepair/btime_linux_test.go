//go:build linux

package videorepair

import (
	"golang.org/x/sys/unix"
	"javsp-go/internal/mediatime"
	"os"
	"path/filepath"
	"testing"
)

func TestCaptureMatchesLockedStatx(t *testing.T) {
	p := filepath.Join(t.TempDir(), "source.mp4")
	if err := os.WriteFile(p, []byte("source"), 0600); err != nil {
		t.Fatal(err)
	}
	f, e := os.Open(p)
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	fi, e := f.Stat()
	if e != nil {
		t.Fatal(e)
	}
	src := &LockedSource{Path: p, File: f, Stat: statFromInfo(fi)}
	m := &Manager{deps: Deps{MediaTimes: mediatime.NewResolver(t.TempDir())}}
	var st unix.Statx_t
	if e = unix.Statx(int(f.Fd()), "", unix.AT_EMPTY_PATH, unix.STATX_BTIME, &st); e != nil {
		t.Skip(e)
	}
	got, e := m.captureOriginalCreationTime(src, "")
	if e != nil {
		t.Fatal(e)
	}
	var want int64
	if st.Mask&unix.STATX_BTIME != 0 {
		want = st.Btime.Sec*1e9 + int64(st.Btime.Nsec)
	}
	if want != got {
		t.Fatal(want, got)
	}
	if e = os.Remove(p); e != nil {
		t.Fatal(e)
	}
	if _, e = m.captureOriginalCreationTime(src, ""); e == nil {
		t.Fatal("missing official path")
	}
}
