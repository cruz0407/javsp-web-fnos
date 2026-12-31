package videorepair

import (
	"bytes"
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
