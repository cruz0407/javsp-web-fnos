package artwork

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// previewProbeCalls counts ffprobe invocations in a fake runner's call log.
func previewProbeCalls(runner *fakeFFmpegCommandRunner) int {
	count := 0
	for _, call := range runner.callsSnapshot() {
		if strings.Contains(call, "-show_entries") {
			count++
		}
	}
	return count
}

func TestProbeOnceTimeoutIsReportedAsReadTimeoutNotCorrupt(t *testing.T) {
	root := t.TempDir()
	video := filepath.Join(root, "ABC-123.mp4")
	if err := os.WriteFile(video, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	timeoutRunner := CommandRunner(func(context.Context, string, []string, float64) (CommandResult, error) {
		return CommandResult{ExitCode: -1}, context.DeadlineExceeded
	})
	ff := NewFFmpeg(FFmpegDeps{
		Env:      func(string) string { return "" },
		LookPath: fakeFFmpegLookPath,
		Run:      timeoutRunner,
		Platform: "linux", OSName: "linux",
		Glob: func(string) []string { return nil },
	})
	if _, err := ff.ProbeText(context.Background(), video, "ffprobe", 60); err == nil {
		t.Fatal("timeout probe must fail")
	} else if !errors.Is(err, ErrProbeTimeout) || !strings.Contains(err.Error(), "读取超时") || strings.Contains(err.Error(), "文件不可解码") {
		t.Fatalf("timeout error = %v", err)
	}

	// A wrapped deadline (or commandTimeoutError) is classified the same way.
	wrapRunner := CommandRunner(func(context.Context, string, []string, float64) (CommandResult, error) {
		return CommandResult{}, &commandTimeoutError{timeout: 60 * time.Second}
	})
	ff = NewFFmpeg(FFmpegDeps{
		Env:      func(string) string { return "" },
		LookPath: fakeFFmpegLookPath,
		Run:      wrapRunner,
		Platform: "linux", OSName: "linux",
		Glob: func(string) []string { return nil },
	})
	if _, err := ff.ProbeText(context.Background(), video, "ffprobe", 60); !errors.Is(err, ErrProbeTimeout) {
		t.Fatalf("wrapped deadline error = %v", err)
	}

	// Cancellation stays distinct from both timeout and decoder failure.
	cancelRunner := CommandRunner(func(context.Context, string, []string, float64) (CommandResult, error) {
		return CommandResult{}, context.Canceled
	})
	ff = NewFFmpeg(FFmpegDeps{
		Env:      func(string) string { return "" },
		LookPath: fakeFFmpegLookPath,
		Run:      cancelRunner,
		Platform: "linux", OSName: "linux",
		Glob: func(string) []string { return nil },
	})
	if _, err := ff.ProbeText(context.Background(), video, "ffprobe", 60); err == nil || !strings.Contains(err.Error(), "已取消") || strings.Contains(err.Error(), "文件不可解码") {
		t.Fatalf("cancel error = %v", err)
	}
}

func TestProbeOnceNonZeroExitKeepsDecodeErrorAndGenericExitCode(t *testing.T) {
	root := t.TempDir()
	video := filepath.Join(root, "ABC-123.mp4")
	if err := os.WriteFile(video, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	newProbe := func(result CommandResult) *FFmpeg {
		return NewFFmpeg(FFmpegDeps{
			Env:      func(string) string { return "" },
			LookPath: fakeFFmpegLookPath,
			Run: func(context.Context, string, []string, float64) (CommandResult, error) {
				return result, nil
			},
			Platform: "linux", OSName: "linux",
			Glob: func(string) []string { return nil },
		})
	}

	// Real decoder error (non-empty stderr) keeps its stderr detail.
	_, err := newProbe(CommandResult{ExitCode: 1, Stderr: []byte("Invalid data found when processing input\n")}).
		ProbeText(context.Background(), video, "ffprobe", 20)
	if err == nil || !strings.Contains(err.Error(), "Invalid data found") || strings.Contains(err.Error(), "读取超时") {
		t.Fatalf("decode error = %v", err)
	}

	// Empty stderr without a timeout must not claim the file is corrupt.
	_, err = newProbe(CommandResult{ExitCode: 1}).ProbeText(context.Background(), video, "ffprobe", 20)
	if err == nil || strings.Contains(err.Error(), "文件不可解码") || !strings.Contains(err.Error(), "退出码 1") {
		t.Fatalf("generic exit error = %v", err)
	}

	// A killed process (exit code -1) without a recorded timeout is reported as
	// an abnormal termination, never as a decoder error.
	_, err = newProbe(CommandResult{ExitCode: -1}).ProbeText(context.Background(), video, "ffprobe", 20)
	if err == nil || strings.Contains(err.Error(), "文件不可解码") || !strings.Contains(err.Error(), "异常终止") {
		t.Fatalf("killed exit error = %v", err)
	}
}

func TestDefaultCommandRunnerClassifiesDeadline(t *testing.T) {
	t.Setenv("GO_WANT_HELPER_SLEEP", "1")
	t.Setenv("GO_HELPER_SLEEP_SECONDS", "5")
	result, err := defaultCommandRunner(context.Background(), os.Args[0], []string{"-test.run=TestHelperSleepProcess"}, 0.15)
	if err == nil {
		t.Fatal("expected timeout error")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout err = %v (want context.DeadlineExceeded)", err)
	}
	if result.ExitCode != -1 {
		t.Fatalf("timeout exit code=%d want -1", result.ExitCode)
	}
}

// TestHelperSleepProcess is the child process for TestDefaultCommandRunnerClassifiesDeadline.
func TestHelperSleepProcess(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_SLEEP") != "1" {
		return
	}
	delay, err := time.ParseDuration(os.Getenv("GO_HELPER_SLEEP_SECONDS") + "s")
	if err != nil {
		delay = 5 * time.Second
	}
	time.Sleep(delay)
}

func TestPreviewProbeRetriesOnceAfterTimeout(t *testing.T) {
	f := newTestFixture(t)
	runner := newFakeFFmpegRunner()
	runner.probeTimeouts = 1
	f.service.ffmpeg = newFakeFFmpeg(runner)
	previous := previewProbeRetryDelay
	previewProbeRetryDelay = time.Millisecond
	t.Cleanup(func() { previewProbeRetryDelay = previous })
	t.Setenv(previewProbeEnvName, "5")

	var logs []string
	metadata, hasVideo, err := f.service.previewVideoMetadata(context.Background(), f.video, func(line string) {
		logs = append(logs, line)
	})
	if err != nil {
		t.Fatalf("metadata after retry: %v (logs=%v)", err, logs)
	}
	if !hasVideo || metadata["resolution"] != "1920x1080" {
		t.Fatalf("metadata=%v hasVideo=%v", metadata, hasVideo)
	}
	if calls := previewProbeCalls(runner); calls != 2 {
		t.Fatalf("ffprobe calls=%d want 2", calls)
	}
	if !strings.Contains(strings.Join(logs, "\n"), "重试") {
		t.Fatalf("retry log missing: %v", logs)
	}
}

func TestPreviewProbeConsecutiveTimeoutsFailBounded(t *testing.T) {
	f := newTestFixture(t)
	runner := newFakeFFmpegRunner()
	runner.probeTimeouts = 10
	f.service.ffmpeg = newFakeFFmpeg(runner)
	previous := previewProbeRetryDelay
	previewProbeRetryDelay = time.Millisecond
	t.Cleanup(func() { previewProbeRetryDelay = previous })
	t.Setenv(previewProbeEnvName, "5")

	var logs []string
	_, _, err := f.service.previewVideoMetadata(context.Background(), f.video, func(line string) {
		logs = append(logs, line)
	})
	if err == nil {
		t.Fatal("consecutive timeouts must fail")
	}
	if !strings.Contains(err.Error(), "读取超时") || strings.Contains(err.Error(), "文件不可解码") {
		t.Fatalf("final timeout error = %v", err)
	}
	if calls := previewProbeCalls(runner); calls != 2 {
		t.Fatalf("ffprobe calls=%d want 2 (one bounded retry)", calls)
	}
	if !strings.Contains(strings.Join(logs, "\n"), "重试") {
		t.Fatalf("retry log missing: %v", logs)
	}
}

func TestPreviewProbeDecodeErrorDoesNotRetry(t *testing.T) {
	f := newTestFixture(t)
	runner := newFakeFFmpegRunner()
	runner.probeFail = true
	f.service.ffmpeg = newFakeFFmpeg(runner)
	t.Setenv(previewProbeEnvName, "5")

	_, _, err := f.service.previewVideoMetadata(context.Background(), f.video, nil)
	if err == nil || !strings.Contains(err.Error(), "Invalid data found") {
		t.Fatalf("decode error = %v", err)
	}
	if calls := previewProbeCalls(runner); calls != 1 {
		t.Fatalf("decode error must not retry: calls=%d", calls)
	}
}

func TestPreviewProbeTimeoutConfig(t *testing.T) {
	t.Setenv(previewProbeEnvName, "")
	if got := previewProbeTimeout(); got != previewProbeTimeoutDefault {
		t.Fatalf("default timeout=%v want %v", got, previewProbeTimeoutDefault)
	}
	t.Setenv(previewProbeEnvName, "120")
	if got := previewProbeTimeout(); got != 120 {
		t.Fatalf("configured timeout=%v", got)
	}
	t.Setenv(previewProbeEnvName, "not-a-number")
	if got := previewProbeTimeout(); got != previewProbeTimeoutDefault {
		t.Fatalf("invalid timeout=%v", got)
	}
	t.Setenv(previewProbeEnvName, "9999")
	if got := previewProbeTimeout(); got != previewProbeTimeoutMax {
		t.Fatalf("clamped timeout=%v", got)
	}
}
