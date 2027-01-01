package videorepair

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// The container's mkvmerge is built CLI-only without translation catalogues:
// passing --ui-language fails with "no translation available", so the fixed
// rebuild argv must rely on the default (English) output instead.
func TestMkvmergeRebuildArgsOmitUILanguage(t *testing.T) {
	args := mkvmergeRebuildArgs("2997/100", "rebuilt.mkv", "raw.h264")
	for _, arg := range args {
		if arg == "--ui-language" || strings.HasPrefix(arg, "--ui-language=") {
			t.Fatalf("runtime mkvmerge args must not select a UI language: %v", args)
		}
	}
	want := []string{"--output", "rebuilt.mkv", "--default-duration", "0:2997/100p", "raw.h264"}
	if len(args) != len(want) {
		t.Fatalf("unexpected args: %v", args)
	}
	for i := range want {
		if args[i] != want[i] {
			t.Fatalf("arg %d = %q want %q (all=%v)", i, args[i], want[i], args)
		}
	}
	// The second supported rate uses the same shape.
	args2 := mkvmergeRebuildArgs("30000/1001", "rebuilt.mkv", "raw.h264")
	if args2[3] != "0:30000/1001p" {
		t.Fatalf("rate arg: %v", args2)
	}
	// A whitespace-insensitive check over the whole repository source is done
	// by the Docker contract test; here assert the Go source has no hardcoded
	// language flag in the actual build args.
	if strings.Contains(strings.Join(args, " "), "ui-language") {
		t.Fatal("ui-language leaked into args")
	}
}

// buildOrderLauncher is a portable fake launcher for build(): extract writes
// raw.h264, mkvmerge writes --output rebuilt.mkv and remux writes the last
// argv entry (candidate.part).
type buildOrderLauncher struct {
	t        *testing.T
	steps    int
	onStart  func(step int, spec ExecSpec)
	failStep int
}

func (l *buildOrderLauncher) Start(_ context.Context, spec ExecSpec) (*ExecProc, error) {
	l.steps++
	if l.onStart != nil {
		l.onStart(l.steps, spec)
	}
	out := ""
	if spec.Tool == "mkvmerge" {
		for i := 0; i+1 < len(spec.Args); i++ {
			if spec.Args[i] == "--output" {
				out = spec.Args[i+1]
				break
			}
		}
	} else if len(spec.Args) > 0 {
		out = spec.Args[len(spec.Args)-1]
	}
	if out == "" {
		return nil, errors.New("unexpected tool invocation")
	}
	if l.failStep == l.steps {
		return &ExecProc{wait: func() error { return &exitCodeError{code: 2} }}, nil
	}
	if err := os.WriteFile(filepath.Join(spec.Dir, out), []byte("tool-output-"+out), 0o600); err != nil {
		return nil, err
	}
	return &ExecProc{wait: func() error { return nil }}, nil
}

func (l *buildOrderLauncher) Capabilities(Policy) ResourceCapabilities {
	return ResourceCapabilities{}
}

func (l *buildOrderLauncher) Close() {}

// TestBuildReleasesIntermediatesBeforeNextStage asserts that raw.h264 is
// removed before remux starts (right after mkvmerge produced rebuilt.mkv) and
// rebuilt.mkv is removed only after remux succeeded, not on remux failure.
func TestBuildReleasesIntermediatesBeforeNextStage(t *testing.T) {
	for _, failAtRemux := range []bool{false, true} {
		name := "success"
		if failAtRemux {
			name = "remux-failure"
		}
		t.Run(name, func(t *testing.T) {
			work := filepath.Join(t.TempDir(), "work")
			if err := os.Mkdir(work, 0o700); err != nil {
				t.Fatal(err)
			}
			exists := func(file string) bool {
				_, err := os.Lstat(filepath.Join(work, file))
				return err == nil
			}
			launcher := &buildOrderLauncher{t: t}
			if failAtRemux {
				launcher.failStep = 3
			}
			launcher.onStart = func(step int, _ ExecSpec) {
				switch step {
				case 1:
					if exists("raw.h264") || exists("rebuilt.mkv") || exists("candidate.part") {
						t.Error("extract started with stale intermediates")
					}
				case 2:
					if !exists("raw.h264") || exists("rebuilt.mkv") {
						t.Error("mkvmerge must read raw.h264 with no stale rebuilt.mkv")
					}
				case 3:
					if exists("raw.h264") {
						t.Error("raw.h264 must be released before remux starts")
					}
					if !exists("rebuilt.mkv") {
						t.Error("rebuilt.mkv must remain until remux consumed it")
					}
					if exists("candidate.part") {
						t.Error("candidate.part existed before remux")
					}
				}
			}
			var removed []string
			src := &Source{Path: "source.mp4", Size: 1024, Stat: SourceStat{Size: 1024}, Ext: ".mp4"}
			plan := &Plan{Rate: Rate{Num: 2997, Den: 100}, FrameCount: 300, SizeBytes: 1024}
			r := NewRunner(ToolPaths{}, launcher)
			_, err := r.build(context.Background(), plan, src, work, nil, func(file string) {
				if rerr := os.Remove(filepath.Join(work, file)); rerr != nil && !os.IsNotExist(rerr) {
					t.Fatalf("remove %s: %v", file, rerr)
				}
				removed = append(removed, file)
			})
			if failAtRemux {
				if err == nil || CodeOf(err) != CodeDecodeError {
					t.Fatalf("remux failure error = %v, want %s", err, CodeDecodeError)
				}
				if strings.Join(removed, ",") != "raw.h264" {
					t.Fatalf("removed on remux failure = %v", removed)
				}
				if exists("raw.h264") {
					t.Error("raw.h264 not released after rebuild")
				}
				if !exists("rebuilt.mkv") {
					t.Error("rebuilt.mkv must stay when remux never succeeded")
				}
				return
			}
			if err != nil {
				t.Fatalf("build: %v", err)
			}
			if strings.Join(removed, ",") != "raw.h264,rebuilt.mkv" {
				t.Fatalf("removed order = %v", removed)
			}
			if exists("raw.h264") || exists("rebuilt.mkv") {
				t.Error("intermediates retained after successful build")
			}
			if !exists("candidate.part") {
				t.Error("candidate.part missing after build")
			}
		})
	}
}

// Default English mkvmerge output (container CLI-only build without
// translations) must keep feeding the progress parser, including CR-separated
// progress fragments and warning/status lines. Localized developer binaries
// (e.g. Windows zh-CN printing "进度: 77%") must also parse.
func TestMkvmergeProgressParserDefaultEnglish(t *testing.T) {
	input := "mkvmerge v104.0 ('Chimera') 64-bit\n" +
		"'raw.h264': Using the demultiplexer for the format 'AVC/H.264'.\n" +
		"Progress: 12%\rProgress: 42%\r" +
		"进度: 77%\r" +
		"Progress: 100%\nThe file 'rebuilt.mkv' has been opened for writing.\n"
	var got []Progress
	capture := &bytes.Buffer{}
	var last atomic.Int64
	r := &Runner{}
	r.pumpMkvmerge(strings.NewReader(input), RunSpec{
		Stage: "rebuild",
		OnProgress: func(p Progress) {
			got = append(got, p)
		},
	}, capture, 1<<20, &last)
	if len(got) == 0 {
		t.Fatal("no progress emitted for default English mkvmerge output")
	}
	if got[len(got)-1].Percent != 100 || got[len(got)-1].Stage != "rebuild" || got[len(got)-1].Unit != "percent" {
		t.Fatalf("unexpected final progress: %+v", got)
	}
	seen := map[int]bool{}
	for _, p := range got {
		seen[p.Percent] = true
	}
	if !seen[42] || !seen[77] || !seen[100] {
		t.Fatalf("expected 42%%, 77%% (localized) and 100%% progress, got %+v", got)
	}
	if last.Load() == 0 {
		t.Fatal("stdout activity timestamp not updated")
	}
}
