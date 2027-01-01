package videorepair

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"
)

type decodeLauncher struct {
	Launcher
	t        *testing.T
	progress string
	stderr   string
	calls    []string
}

func (l *decodeLauncher) Start(_ context.Context, s ExecSpec) (*ExecProc, error) {
	l.calls = append(l.calls, s.Tool)
	args := strings.Join(s.Args, " ")
	out, errOut := l.progress, l.stderr
	switch s.Tool {
	case "ffmpeg":
		for _, want := range []string{"-hwaccel vaapi -hwaccel_device /dev/dri/renderD129", "-hwaccel_output_format vaapi", "hwdownload", "-fps_mode passthrough", "-f null -"} {
			if !strings.Contains(args, want) {
				l.t.Fatalf("missing %s", want)
			}
		}
	case "ffprobe":
		if strings.Contains(args, "hwaccel") || !strings.Contains(args, "-show_frames") {
			l.t.Fatal("invalid ffprobe argv")
		}
		out, errOut = "pts=0|duration=1|pict_type=I\npts=1|duration=1|pict_type=B\n", ""
	default:
		l.t.Fatal(s.Tool)
	}
	// Model exec.Cmd.Wait closing its pipes while progress is still buffered.
	reader, writer := io.Pipe()
	go func() {
		time.Sleep(time.Millisecond)
		_, _ = io.WriteString(writer, out)
		_ = writer.Close()
	}()
	return &ExecProc{Stdout: reader, Stderr: io.NopCloser(strings.NewReader(errOut)), wait: reader.Close}, nil
}

func TestVAAPIRequiresCompleteDecodeAndCPUTimingGate(t *testing.T) {
	for _, tc := range []struct{ progress, stderr, backend string }{
		{"frame=2\nprogress=end\n", "", "vaapi"}, {"frame=1\nprogress=end\n", "", "cpu"}, {"frame=2\nprogress=end\n", "decode error", "cpu"}, {"frame=2\n", "", "cpu"},
	} {
		l := &decodeLauncher{t: t, progress: tc.progress, stderr: tc.stderr}
		r := NewRunner(ToolPaths{FFmpeg: "ffmpeg", FFprobe: "ffprobe"}, l)
		scan, backend, reason, err := r.scanVideoFrames(context.Background(), &Source{Path: "fixture.mp4"}, 1, Rate{}, 0, DecodeChoice{Backend: "vaapi", Device: "/dev/dri/renderD129"}, 2)
		if err != nil || backend != tc.backend || scan.BCount != 1 || strings.Join(l.calls, ",") != "ffmpeg,ffprobe" || (backend == "cpu") != (reason != "") {
			t.Fatalf("%v %s %s %v", l.calls, backend, reason, err)
		}
	}
}
