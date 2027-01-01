package videorepair

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestAutoThreadsUpgrade(t *testing.T) {
	if n := decodeThreadCount(DefaultPolicy().DecodeThreads); n != runtime.NumCPU() {
		t.Fatalf("auto threads %d", n)
	}
	dir := t.TempDir()
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec("UPDATE settings SET decode_threads=1; PRAGMA user_version=1"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	for i, want := range []int{0, 1} {
		s, err = OpenStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		p, err := s.Policy()
		if err != nil || p.DecodeThreads != want {
			t.Fatalf("open %d: %d %v", i, p.DecodeThreads, err)
		}
		if _, err = s.db.Exec("UPDATE settings SET decode_threads=1"); err != nil {
			t.Fatal(err)
		}
		s.Close()
	}
}

type metadataOnly struct {
	Launcher
	t     *testing.T
	calls int
}

func (l *metadataOnly) Start(ctx context.Context, s ExecSpec) (*ExecProc, error) {
	args := strings.Join(s.Args, " ")
	if s.Tool != "ffprobe" || !strings.Contains(args, "-show_streams") || strings.Contains(args, "-show_frames") || strings.Contains(args, "-show_packets") || strings.Contains(args, "-count_frames") {
		l.t.Fatalf("unexpected full scan: %s", s.Tool)
	}
	l.calls++
	return l.Launcher.Start(ctx, s)
}
func TestIntegrationFastCheck(t *testing.T) {
	runner, m, dir := requireEditlistIntegration(t)
	ctx := context.Background()
	for tag, spec := range m.Groups {
		t.Run(tag, func(t *testing.T) {
			src, err := NewSourceFromPath(filepath.Join(dir, spec.File), ".mp4")
			if err != nil {
				t.Fatal(err)
			}
			defer src.Close()
			plan, err := runner.Probe(ctx, src)
			if err != nil {
				t.Fatal(err)
			}
			work := t.TempDir()
			if err := os.Chmod(work, 0700); err != nil {
				t.Fatal(err)
			}
			cand, err := runner.Build(ctx, plan, src, work, nil)
			if err != nil {
				t.Fatal(err)
			}
			guard := &metadataOnly{Launcher: runner.Launcher, t: t}
			r := NewRunner(ResolveToolPaths(), guard)
			checks, err := r.QuickCheck(ctx, plan, cand, nil)
			if err != nil || !checks.Passed || !checks.Quick || checks.DecodedFrames != 0 || guard.calls != 1 {
				t.Fatalf("fast check: %+v %v", checks, err)
			}
			wrong := *plan
			wrong.FrameCount++
			if _, err := r.QuickCheck(ctx, &wrong, cand, nil); err == nil {
				t.Fatal("frame count accepted")
			}
			wrong = *plan
			wrong.VideoPlannedEndSec++
			if _, err := r.QuickCheck(ctx, &wrong, cand, nil); err == nil {
				t.Fatal("wrong duration accepted")
			}
			data, err := os.ReadFile(cand.Path)
			if err != nil {
				t.Fatal(err)
			}
			for _, box := range []string{"ctts", "moov"} {
				bad := bytes.Replace(data, []byte(box), []byte("free"), 1)
				if err := os.WriteFile(cand.Path, bad, 0600); err != nil {
					t.Fatal(err)
				}
				if _, err := r.QuickCheck(ctx, plan, cand, nil); err == nil {
					t.Fatalf("missing %s accepted", box)
				}
			}
		})
	}
}
