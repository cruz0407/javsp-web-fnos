package artwork

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"javsp-go/internal/imaging"
)

// fakeFFmpegCommandRunner simulates ffmpeg/ffprobe for preview, stills and
// hwaccel tests.
type fakeFFmpegCommandRunner struct {
	mu             sync.Mutex
	duration       string
	blackAll       bool
	blackPrefixes  map[string]bool
	verifyFail     bool
	probeFail      bool
	probeTimeouts  int // return context.DeadlineExceeded for the next N probes
	hwaccels       string
	initDeviceOK   bool
	failExtraction bool // every frame extraction process exits 1
	failFirstBatch bool // only the first extraction process exits 1
	failedOnce     bool
	// maxHardwareInputs simulates a driver/process refusal above N inputs per
	// hardware ffmpeg invocation (the old job-level 27/40-input batch).
	maxHardwareInputs int
	calls             []string
}

func newFakeFFmpegRunner() *fakeFFmpegCommandRunner {
	return &fakeFFmpegCommandRunner{
		duration:      "60.0",
		blackPrefixes: map[string]bool{},
		hwaccels:      "Hardware acceleration methods:\nvaapi\nqsv\ncuda\nd3d11va\n",
		initDeviceOK:  true,
	}
}

func (r *fakeFFmpegCommandRunner) callsSnapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.calls...)
}

func (r *fakeFFmpegCommandRunner) Run(ctx context.Context, name string, args []string, timeout float64) (CommandResult, error) {
	r.mu.Lock()
	r.calls = append(r.calls, name+" "+strings.Join(args, " "))
	duration := r.duration
	blackAll := r.blackAll
	blackPrefixes := r.blackPrefixes
	verifyFail := r.verifyFail
	probeFail := r.probeFail
	hwaccels := r.hwaccels
	initOK := r.initDeviceOK
	r.mu.Unlock()
	joined := strings.Join(args, " ")
	if strings.Contains(joined, "-show_entries") {
		r.mu.Lock()
		timeoutNow := r.probeTimeouts > 0
		if timeoutNow {
			r.probeTimeouts--
		}
		r.mu.Unlock()
		if timeoutNow {
			return CommandResult{ExitCode: -1}, context.DeadlineExceeded
		}
		if probeFail {
			return CommandResult{ExitCode: 1, Stderr: []byte("Invalid data found when processing input\n")}, nil
		}
		meta := map[string]any{
			"format": map[string]any{"filename": "/movies/ABC-123.mp4", "size": "1048576", "duration": duration},
			"streams": []any{
				map[string]any{"codec_type": "video", "codec_name": "h264", "width": 1920, "height": 1080, "r_frame_rate": "30000/1001", "duration": duration},
				map[string]any{"codec_type": "audio", "codec_name": "aac"},
			},
		}
		text, _ := json.Marshal(meta)
		return CommandResult{ExitCode: 0, Stdout: text}, nil
	}
	if strings.Contains(joined, "-hwaccels") {
		return CommandResult{ExitCode: 0, Stdout: []byte(hwaccels)}, nil
	}
	if strings.Contains(joined, "-init_hw_device") && !strings.Contains(joined, ".jpg") {
		if initOK {
			return CommandResult{ExitCode: 0}, nil
		}
		return CommandResult{ExitCode: 1, Stderr: []byte("Device creation failed: -19\n")}, nil
	}
	if strings.Contains(joined, "-version") {
		return CommandResult{ExitCode: 0, Stdout: []byte("ffmpeg version 6.1 Copyright (c) 2000-2023 the FFmpeg developers\nbuilt with gcc\n")}, nil
	}
	if strings.Contains(joined, "testsrc2") {
		target := args[len(args)-1]
		_ = os.WriteFile(target, []byte("clip"), 0o644)
		return CommandResult{ExitCode: 0}, nil
	}
	if strings.Contains(joined, "verbose") {
		target := args[len(args)-1]
		if verifyFail {
			return CommandResult{ExitCode: 1, Stderr: []byte("Function not implemented\n")}, nil
		}
		writeFakeFrame(target, 320, 180, 77, 88, 99)
		mode := "none"
		for i := 0; i < len(args)-1; i++ {
			if args[i] == "-hwaccel" {
				mode = args[i+1]
			}
		}
		return CommandResult{ExitCode: 0, Stderr: []byte("auto_scale_0 @ 0x1] w:320 h:180\nbecause of requested hwaccel method " + mode + "\n")}, nil
	}
	// Frame extraction: every argument ending in .jpg is an output target.
	r.mu.Lock()
	fail := r.failExtraction
	if r.failFirstBatch && !r.failedOnce {
		r.failedOnce = true
		fail = true
	}
	maxHardwareInputs := r.maxHardwareInputs
	r.mu.Unlock()
	hardware := false
	mapCount := 0
	for _, arg := range args {
		if arg == "-hwaccel" {
			hardware = true
		}
		if arg == "-map" {
			mapCount++
		}
	}
	if hardware && maxHardwareInputs > 0 && mapCount > maxHardwareInputs {
		fail = true
	}
	if fail {
		for _, arg := range args {
			if strings.HasSuffix(strings.ToLower(arg), ".jpg") {
				_ = os.Remove(arg)
			}
		}
		return CommandResult{ExitCode: 1, Stderr: []byte("Error while decoding stream: hardware failure\n")}, nil
	}
	frameWidth, frameHeight := 320, 180
	if strings.Contains(joined, "min(1280,iw)") {
		frameWidth, frameHeight = 1280, 720
	}
	for _, arg := range args {
		if !strings.HasSuffix(strings.ToLower(arg), ".jpg") {
			continue
		}
		base := filepath.Base(arg)
		black := blackAll
		if !black {
			for prefix := range blackPrefixes {
				if strings.HasPrefix(base, prefix) && strings.Contains(base, "-0.jpg") {
					black = true
					break
				}
			}
		}
		if black {
			writeFakeFrame(arg, frameWidth, frameHeight, 0, 0, 0)
			continue
		}
		colorSeed := base
		if idx := strings.LastIndex(colorSeed, "-"); idx > 0 {
			colorSeed = colorSeed[:idx]
		}
		h := fnv.New32a()
		_, _ = h.Write([]byte(colorSeed))
		sum := h.Sum32()
		r0 := uint8(40 + sum%170)
		g0 := uint8(40 + (sum/7)%170)
		b0 := uint8(40 + (sum/13)%170)
		writeFakeFrame(arg, frameWidth, frameHeight, r0, g0, b0)
	}
	return CommandResult{ExitCode: 0}, nil
}

func writeFakeFrame(path string, w, h int, r, g, b uint8) {
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	img := imaging.Fill(w, h, color.NRGBA{R: r, G: g, B: b, A: 255})
	content, err := encodeJPEG(img, 85, 0, 0)
	if err != nil {
		return
	}
	_ = os.WriteFile(path, content, 0o644)
}

func fakeFFmpegLookPath(name string) (string, error) {
	switch name {
	case "ffmpeg", "ffprobe":
		return name, nil
	}
	return "", fmt.Errorf("%s not found", name)
}

// newFakeFFmpeg builds an FFmpeg wired to the fake runner (mode none unless the
// caller changes it).
func newFakeFFmpeg(runner *fakeFFmpegCommandRunner) *FFmpeg {
	ff := NewFFmpeg(FFmpegDeps{
		LookPath: fakeFFmpegLookPath,
		Run:      runner.Run,
		Platform: "linux",
		OSName:   "linux",
		Glob:     func(pattern string) []string { return nil },
		Access:   func(string) bool { return false },
		Env:      func(string) string { return "" },
	})
	none := "none"
	_ = ff.SetMode(&none)
	return ff
}
