package artwork

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"javsp-go/internal/httpsrv"
	"javsp-go/internal/imaging"
)

// FFmpeg hwaccel contract (javsp_web/ffmpeg_hwaccel.py).
const (
	ffmpegEnvName       = "JAVSP_FFMPEG_HWACCEL"
	ffmpegDefaultMode   = "auto"
	ffmpegProbeTimeout  = 10.0
	ffmpegVerifyTimeout = 20.0
	ffmpegHWTimeoutCap  = 10.0
	ffmpegHWTimeoutRat  = 0.5
	ffmpegProbeTTL      = 30 * time.Second
	ffmpegStatusTTL     = 30 * time.Second
	ffmpegProbeCacheMax = 8
	ffmpegProbeTextMax  = 16
	ffmpegProbeEntries  = "format=filename,size,duration:stream=codec_type,codec_name,width,height,r_frame_rate,avg_frame_rate,duration"
)

var ffmpegModes = []string{"auto", "none", "vaapi", "qsv", "cuda", "d3d11va"}

var ffmpegAliases = map[string]string{
	"off": "none", "false": "none", "0": "none", "disable": "none",
	"disabled": "none", "soft": "none", "software": "none",
}

var ffmpegBackends = []string{"vaapi", "qsv", "cuda", "d3d11va"}

// Decoder mirrors ffmpeg_hwaccel.Decoder.
type Decoder struct {
	Requested string
	Name      string
	Reason    string
	Device    string
}

func (d Decoder) IsHardware() bool { return d.Name != "none" }

// CommandResult is the captured output of one subprocess run.
type CommandResult struct {
	Stdout   []byte
	Stderr   []byte
	ExitCode int
}

// CommandRunner runs a command with a wall-clock timeout.
type CommandRunner func(ctx context.Context, name string, args []string, timeout float64) (CommandResult, error)

// ErrProbeTimeout marks an ffprobe run killed by its wall-clock deadline. The
// user-facing message stays distinct from a decoder failure so a slow NAS/ffprobe
// timeout is never reported as a corrupt video.
var ErrProbeTimeout = errors.New("ffprobe 读取超时")

// commandTimeoutError reports that the subprocess was stopped by the runner's
// own deadline (or a parent context deadline). It unwraps to
// context.DeadlineExceeded so callers can classify it with errors.Is without
// guessing from ExitCode == -1.
type commandTimeoutError struct {
	timeout time.Duration
}

func (e *commandTimeoutError) Error() string {
	return "命令执行超时（" + formatProbeSeconds(e.timeout.Seconds()) + " 秒）"
}

func (e *commandTimeoutError) Unwrap() error { return context.DeadlineExceeded }

func formatProbeSeconds(value float64) string {
	return strconv.FormatFloat(math.Round(value*1000)/1000, 'f', -1, 64)
}

// FFmpegDeps lets tests fake the toolchain and host devices.
type FFmpegDeps struct {
	Env      func(string) string
	LookPath func(string) (string, error)
	Run      CommandRunner
	Glob     func(string) []string
	Access   func(string) bool
	Platform string
	OSName   string
	Now      func() time.Time
}

// FFmpeg holds the cached capabilities, decoder selection and ffprobe text
// cache mirroring ffmpeg_hwaccel's module globals.
type FFmpeg struct {
	deps FFmpegDeps

	mu           sync.Mutex
	modeOverride *string
	cached       *Decoder

	probeGuard  sync.Mutex
	probeCache  map[string]ffmpegProbeEntry
	probeText   map[ffmpegTextKey]string
	probeLocks  map[ffmpegTextKey]chan struct{}
	probeSlots  map[string]*sync.Mutex
	probeSerial atomic.Int64
}

type ffmpegProbeEntry struct {
	expires time.Time
	value   any
}

type ffmpegTextKey struct {
	ffprobe string
	video   string
	size    int64
	mtimeNs int64
}

// NewFFmpeg builds the hwaccel helper with real defaults.
// sysPlatform mirrors Python sys.platform (ffmpeg_hwaccel settings 'platform'):
// Windows reports win32, Linux linux, macOS darwin (D7: runtime.GOOS alone
// reports "windows" which diverged from the Python label on Windows previews).
func sysPlatform() string {
	switch runtime.GOOS {
	case "windows":
		return "win32"
	case "linux":
		return "linux"
	case "darwin":
		return "darwin"
	default:
		return runtime.GOOS
	}
}

func NewFFmpeg(deps FFmpegDeps) *FFmpeg {
	if deps.Env == nil {
		deps.Env = os.Getenv
	}
	if deps.LookPath == nil {
		deps.LookPath = exec.LookPath
	}
	if deps.Run == nil {
		deps.Run = defaultCommandRunner
	}
	if deps.Glob == nil {
		deps.Glob = func(pattern string) []string {
			matches, _ := filepath.Glob(pattern)
			return matches
		}
	}
	if deps.Access == nil {
		deps.Access = func(path string) bool {
			f, err := os.OpenFile(path, os.O_RDWR, 0)
			if err != nil {
				return false
			}
			_ = f.Close()
			return true
		}
	}
	if deps.Platform == "" {
		deps.Platform = sysPlatform()
	}
	if deps.OSName == "" {
		deps.OSName = runtime.GOOS
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	return &FFmpeg{
		deps:       deps,
		probeCache: map[string]ffmpegProbeEntry{},
		probeText:  map[ffmpegTextKey]string{},
		probeLocks: map[ffmpegTextKey]chan struct{}{},
		probeSlots: map[string]*sync.Mutex{},
	}
}

func defaultCommandRunner(ctx context.Context, name string, args []string, timeout float64) (CommandResult, error) {
	if timeout <= 0 {
		timeout = 10
	}
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeout*float64(time.Second)))
	defer cancel()
	cmd := exec.CommandContext(runCtx, name, args...)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	result := CommandResult{Stdout: []byte(stdout.String()), Stderr: []byte(stderr.String())}
	if err == nil {
		return result, nil
	}
	// exec.CommandContext kills the process on a deadline/cancel; the returned
	// *exec.ExitError alone would look like ExitCode=-1 with no stderr and get
	// misclassified as a decoder failure. Classify from the context first.
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		result.ExitCode = -1
		return result, &commandTimeoutError{timeout: time.Duration(timeout * float64(time.Second))}
	}
	if ctxErr := runCtx.Err(); ctxErr != nil {
		result.ExitCode = -1
		return result, ctxErr
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		result.ExitCode = exitErr.ExitCode()
		return result, nil
	}
	return result, err
}

func (f *FFmpeg) Reset() {
	f.mu.Lock()
	f.cached = nil
	f.mu.Unlock()
	f.probeGuard.Lock()
	f.probeCache = map[string]ffmpegProbeEntry{}
	f.probeText = map[ffmpegTextKey]string{}
	f.probeLocks = map[ffmpegTextKey]chan struct{}{}
	f.probeSlots = map[string]*sync.Mutex{}
	f.probeGuard.Unlock()
}

func (f *FFmpeg) NormalizeMode(value any) (string, error) {
	raw := ""
	if value != nil {
		raw = strings.ToLower(strings.TrimSpace(stringOf(value)))
	}
	mode := raw
	if alias, ok := ffmpegAliases[mode]; ok {
		mode = alias
	}
	if mode == "" {
		mode = ffmpegDefaultMode
	}
	for _, known := range ffmpegModes {
		if mode == known {
			return mode, nil
		}
	}
	display := "None"
	if value != nil {
		display = stringOf(value)
	}
	return "", fmt.Errorf("不支持的硬件解码策略：%s（可选 %s）", display, strings.Join(ffmpegModes, "|"))
}

func (f *FFmpeg) SetMode(mode *string) error {
	var value *string
	if mode != nil && strings.TrimSpace(*mode) != "" {
		normalized, err := f.NormalizeMode(*mode)
		if err != nil {
			return err
		}
		value = &normalized
	}
	f.mu.Lock()
	if (value == nil && f.modeOverride == nil) || (value != nil && f.modeOverride != nil && *value == *f.modeOverride) {
		f.mu.Unlock()
		return nil
	}
	f.modeOverride = value
	f.cached = nil
	f.mu.Unlock()
	f.probeGuard.Lock()
	f.probeCache = map[string]ffmpegProbeEntry{}
	f.probeGuard.Unlock()
	return nil
}

func (f *FFmpeg) CurrentMode() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.currentModeLocked()
}

// Reprobe only invalidates capabilities, not per-video metadata or active flights.
func (f *FFmpeg) Reprobe() {
	f.mu.Lock()
	f.cached = nil
	f.mu.Unlock()
	f.probeGuard.Lock()
	f.probeCache = map[string]ffmpegProbeEntry{}
	f.probeGuard.Unlock()
}

func (f *FFmpeg) autoOrder() []string {
	if f.deps.OSName == "windows" {
		return []string{"d3d11va", "cuda", "qsv"}
	}
	if strings.HasPrefix(f.deps.Platform, "linux") {
		return []string{"vaapi", "qsv", "cuda"}
	}
	return nil
}

func (f *FFmpeg) Detect(ffmpegPath string, force bool) Decoder {
	f.mu.Lock()
	if f.cached != nil && !force {
		decoder := *f.cached
		f.mu.Unlock()
		return decoder
	}
	requested := f.currentModeLocked()
	f.mu.Unlock()
	decoder := f.detectMode(ffmpegPath, requested)
	f.mu.Lock()
	if requested == f.currentModeLocked() {
		f.cached = &decoder
	}
	f.mu.Unlock()
	return decoder
}

// currentModeLocked requires f.mu held.
func (f *FFmpeg) currentModeLocked() string {
	if f.modeOverride != nil {
		return *f.modeOverride
	}
	raw := strings.ToLower(strings.TrimSpace(f.deps.Env(ffmpegEnvName)))
	if raw == "" {
		return ffmpegDefaultMode
	}
	if mode, err := f.NormalizeMode(raw); err == nil {
		return mode
	}
	return ffmpegDefaultMode
}

func (f *FFmpeg) detectMode(ffmpegPath, requested string) Decoder {
	valid := false
	for _, mode := range ffmpegModes {
		if requested == mode {
			valid = true
			break
		}
	}
	if !valid {
		shown := requested
		if shown == "" {
			shown = ffmpegDefaultMode
		}
		return Decoder{Requested: shown, Name: "none", Reason: fmt.Sprintf("不支持的硬件解码策略 %s，使用软件解码", requested)}
	}
	if requested == "none" {
		return Decoder{Requested: requested, Name: "none", Reason: "硬件解码已关闭"}
	}
	binary := ffmpegPath
	if binary == "" {
		if path, err := f.deps.LookPath("ffmpeg"); err == nil {
			binary = path
		}
	}
	if binary == "" {
		return Decoder{Requested: requested, Name: "none", Reason: "未找到 ffmpeg"}
	}
	methods := f.hwaccels(binary)
	if len(methods) == 0 {
		return Decoder{Requested: requested, Name: "none", Reason: "ffmpeg 未报告可用的硬件解码方法，使用软件解码"}
	}
	candidates := []string{requested}
	if requested == "auto" {
		candidates = f.autoOrder()
	}
	var failures []string
	for _, name := range candidates {
		if !methods[name] {
			failures = append(failures, "ffmpeg 不支持 "+name)
			continue
		}
		device, problem := f.devicePrereq(name)
		if problem != "" {
			failures = append(failures, problem)
			continue
		}
		ok, detail := f.probeDevice(binary, name, device)
		if ok {
			return Decoder{Requested: requested, Name: name, Reason: "硬件解码可用", Device: device}
		}
		if detail == "" {
			detail = name + " 设备初始化失败"
		}
		failures = append(failures, detail)
	}
	deduped := dedupeStrings(failures)
	reason := strings.Join(deduped, "；")
	if reason == "" {
		reason = "未发现可用的硬件解码方式"
	}
	return Decoder{Requested: requested, Name: "none", Reason: reason + "；已回退软件解码"}
}

func dedupeStrings(values []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, value := range values {
		if seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}

func (f *FFmpeg) devicePrereq(name string) (string, string) {
	if name == "d3d11va" {
		if f.deps.OSName == "windows" {
			return "", ""
		}
		return "", "d3d11va 仅 Windows 可用"
	}
	if (name == "vaapi" || name == "qsv") && strings.HasPrefix(f.deps.Platform, "linux") {
		nodes := f.deps.Glob("/dev/dri/renderD*")
		sort.Strings(nodes)
		for _, node := range nodes {
			if f.deps.Access(node) {
				return node, ""
			}
		}
		if len(nodes) > 0 {
			return "", fmt.Sprintf("%s 不可读写，容器缺少设备权限", nodes[0])
		}
		return "", "未发现 /dev/dri/renderD* 设备（Docker 需要 --device /dev/dri）"
	}
	if name == "cuda" && strings.HasPrefix(f.deps.Platform, "linux") {
		if len(f.deps.Glob("/dev/nvidia[0-9]*")) > 0 || len(f.deps.Glob("/dev/nvidiactl")) > 0 {
			return "", ""
		}
		if _, err := f.deps.LookPath("nvidia-smi"); err == nil {
			return "", ""
		}
		return "", "未发现 NVIDIA 设备（Docker 需要 --gpus all 或 --device nvidia.com/gpu=all）"
	}
	return "", ""
}

func (f *FFmpeg) cachedProbe(kind, key string, compute func() any) any {
	cacheKey := kind + "|" + key
	f.probeGuard.Lock()
	if hit, ok := f.probeCache[cacheKey]; ok && hit.expires.After(f.deps.Now()) {
		value := hit.value
		f.probeGuard.Unlock()
		return value
	}
	slot := f.probeSlots[cacheKey]
	if slot == nil {
		slot = &sync.Mutex{}
		f.probeSlots[cacheKey] = slot
	}
	f.probeGuard.Unlock()
	slot.Lock()
	defer slot.Unlock()
	f.probeGuard.Lock()
	if hit, ok := f.probeCache[cacheKey]; ok && hit.expires.After(f.deps.Now()) {
		value := hit.value
		f.probeGuard.Unlock()
		return value
	}
	f.probeGuard.Unlock()
	value := compute()
	ttl := ffmpegProbeTTL
	if kind == "status" {
		ttl = ffmpegStatusTTL
	}
	f.probeGuard.Lock()
	f.probeCache[cacheKey] = ffmpegProbeEntry{expires: f.deps.Now().Add(ttl), value: value}
	if len(f.probeCache) > ffmpegProbeCacheMax {
		for key := range f.probeCache {
			if key != cacheKey {
				delete(f.probeCache, key)
				if len(f.probeCache) <= ffmpegProbeCacheMax {
					break
				}
			}
		}
	}
	f.probeGuard.Unlock()
	return value
}

func (f *FFmpeg) hwaccels(binary string) map[string]bool {
	value := f.cachedProbe("hwaccels", binary, func() any {
		return f.hwaccelsUncached(binary)
	})
	return value.(map[string]bool)
}

func (f *FFmpeg) hwaccelsUncached(binary string) map[string]bool {
	result, err := f.deps.Run(context.Background(), binary, []string{"-nostdin", "-hide_banner", "-hwaccels"}, ffmpegProbeTimeout)
	methods := map[string]bool{}
	if err != nil || result.ExitCode != 0 {
		return methods
	}
	for _, line := range strings.Split(string(result.Stdout), "\n") {
		value := strings.ToLower(strings.TrimSpace(line))
		if value == "" || strings.Contains(value, ":") || value == "hardware acceleration methods" {
			continue
		}
		methods[value] = true
	}
	return methods
}

func (f *FFmpeg) probeDevice(binary, name, device string) (bool, string) {
	target := name + "=javsp_probe"
	if device != "" && name == "vaapi" {
		target += ":" + device
	}
	args := []string{
		"-nostdin", "-hide_banner", "-loglevel", "error",
		"-init_hw_device", target,
		"-f", "lavfi", "-i", "nullsrc=s=64x64:d=0.04", "-frames:v", "1", "-f", "null", "-",
	}
	result, err := f.deps.Run(context.Background(), binary, args, ffmpegProbeTimeout)
	if err != nil {
		return false, fmt.Sprintf("%s 设备探测失败：%v", name, err)
	}
	if result.ExitCode == 0 {
		return true, ""
	}
	lines := splitLines(string(result.Stderr))
	line := "初始化失败"
	if len(lines) > 0 {
		line = lines[len(lines)-1]
	}
	if strings.HasPrefix(line, "Error parsing global options") {
		line = "驱动或设备节点不可用"
	}
	return false, fmt.Sprintf("%s 设备不可用：%s", name, line)
}

func splitLines(text string) []string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "\n")
}

func (f *FFmpeg) ffmpegVersion(binary string) string {
	if binary == "" {
		return ""
	}
	result, err := f.deps.Run(context.Background(), binary, []string{"-nostdin", "-hide_banner", "-version"}, ffmpegProbeTimeout)
	if err != nil || result.ExitCode != 0 {
		return ""
	}
	lines := splitLines(string(result.Stdout))
	if len(lines) == 0 {
		return ""
	}
	first := lines[0]
	if idx := strings.Index(first, " Copyright"); idx >= 0 {
		first = first[:idx]
	}
	first = strings.Replace(first, "ffmpeg version ", "", 1)
	first = strings.TrimSpace(first)
	if runes := []rune(first); len(runes) > 120 {
		first = string(runes[:120])
	}
	return first
}

// Status mirrors ffmpeg_hwaccel.status (the payload before server adds docker).
func (f *FFmpeg) Status() *httpsrv.OrderedMap {
	requested := f.CurrentMode()
	f.mu.Lock()
	source := "default"
	if f.modeOverride != nil {
		source = "setting"
	} else if _, err := f.NormalizeMode(f.deps.Env(ffmpegEnvName)); err == nil && strings.TrimSpace(f.deps.Env(ffmpegEnvName)) != "" {
		source = "env"
	}
	f.mu.Unlock()
	binary := ""
	if path, err := f.deps.LookPath("ffmpeg"); err == nil {
		binary = path
	}
	decoder := f.Detect(binary, false)
	value := f.cachedProbe("status", binary+"|"+requested, func() any {
		return f.statusUncached(requested, source, binary, decoder)
	})
	if ordered, ok := value.(*httpsrv.OrderedMap); ok {
		return ordered.Clone()
	}
	return f.statusUncached(requested, source, binary, decoder)
}

func (f *FFmpeg) statusUncached(requested, source, binary string, decoder Decoder) *httpsrv.OrderedMap {
	methods := map[string]bool{}
	if binary != "" {
		methods = f.hwaccels(binary)
	}
	backends := make([]any, 0, len(ffmpegBackends))
	for _, name := range ffmpegBackends {
		device, problem := f.devicePrereq(name)
		listed := methods[name]
		reason := problem
		if reason == "" && !listed {
			reason = "ffmpeg 未报告该后端"
		}
		ready := decoder.IsHardware() && decoder.Name == name
		if ready {
			device = decoder.Device
		} else if listed && problem == "" {
			var detail string
			ready, detail = f.probeDevice(binary, name, device)
			if ready {
				reason = ""
			} else {
				reason = detail
			}
		}
		backends = append(backends, httpsrv.NewOrderedMap().
			Set("name", name).
			Set("listed", listed).
			Set("device", device).
			Set("ready", ready).
			Set("reason", reason))
	}
	mode := requested
	valid := false
	for _, known := range ffmpegModes {
		if known == mode {
			valid = true
			break
		}
	}
	if !valid {
		mode = ffmpegDefaultMode
	}
	modes := make([]any, len(ffmpegModes))
	for i, item := range ffmpegModes {
		modes[i] = item
	}
	effective := httpsrv.NewOrderedMap().
		Set("requested", decoder.Requested).
		Set("name", decoder.Name).
		Set("device", decoder.Device).
		Set("reason", decoder.Reason).
		Set("hardware", decoder.IsHardware())
	return httpsrv.NewOrderedMap().
		Set("mode", mode).
		Set("source", source).
		Set("env_mode", strings.TrimSpace(f.deps.Env(ffmpegEnvName))).
		Set("modes", modes).
		Set("effective", effective).
		Set("backends", backends).
		Set("platform", f.deps.Platform).
		Set("ffmpeg", binary).
		Set("ffmpeg_version", f.ffmpegVersion(binary))
}

// InputArgs mirrors ffmpeg_hwaccel.input_args.
func InputArgs(decoder Decoder) []string {
	if !decoder.IsHardware() {
		return nil
	}
	switch decoder.Name {
	case "vaapi":
		args := []string{"-hwaccel", "vaapi"}
		if decoder.Device != "" {
			args = append(args, "-hwaccel_device", decoder.Device)
		}
		return args
	case "qsv":
		args := []string{"-hwaccel", "qsv"}
		if decoder.Device != "" {
			args = append(args, "-qsv_device", decoder.Device)
		}
		return args
	}
	return []string{"-hwaccel", decoder.Name}
}

func FrameCommand(ffmpegPath, video string, timestamp float64, target, videoFilter string, decoder Decoder, quality string) []string {
	if quality == "" {
		quality = "3"
	}
	args := []string{"-nostdin", "-hide_banner", "-loglevel", "error", "-ss", fmt.Sprintf("%.3f", timestamp)}
	args = append(args, InputArgs(decoder)...)
	args = append(args, "-i", video, "-frames:v", "1", "-an", "-sn", "-vf", videoFilter, "-q:v", quality, "-y", target)
	return args
}

// ffmpegVAAPIHWDeviceName is the named VAAPI device FramesCommand registers
// once so every input of a multi-input hardware command shares one device.
const ffmpegVAAPIHWDeviceName = "javsp_hw"

// FramesCommand builds one FFmpeg invocation for several frames of the same
// video: each frame keeps its own -ss/-i/-map pair, so the produced JPEGs are
// byte-identical to separate FrameCommand runs while one process serves them
// all. For VAAPI the render node is registered once with -init_hw_device and
// every input references that named device: repeating
// "-hwaccel_device /dev/dri/renderD128" per input makes FFmpeg create a
// separate AVHWDevice per input (one VAAPI connection per input) instead of
// sharing one for the process.
func FramesCommand(ffmpegPath, video string, frames []FrameSpec, videoFilter string, decoder Decoder, quality string) []string {
	if quality == "" {
		quality = "3"
	}
	args := []string{"-nostdin", "-hide_banner", "-loglevel", "error"}
	sharedVAAPI := decoder.IsHardware() && decoder.Name == "vaapi" && decoder.Device != "" && len(frames) > 1
	if sharedVAAPI {
		args = append(args, "-init_hw_device", "vaapi="+ffmpegVAAPIHWDeviceName+":"+decoder.Device)
	}
	for _, frame := range frames {
		args = append(args, "-ss", fmt.Sprintf("%.3f", frame.Timestamp))
		if sharedVAAPI {
			args = append(args, "-hwaccel", "vaapi", "-hwaccel_device", ffmpegVAAPIHWDeviceName)
		} else {
			args = append(args, InputArgs(decoder)...)
		}
		args = append(args, "-i", video)
	}
	for index, frame := range frames {
		args = append(args, "-map", fmt.Sprintf("%d:v:0", index), "-frames:v", "1", "-an", "-sn", "-vf", videoFilter, "-q:v", quality, frame.Target)
	}
	return append(args, "-y")
}

// FrameSpec is one frame extraction request (local_preview/local_stills).
type FrameSpec struct {
	Timestamp float64
	Target    string
}

func (f *FFmpeg) ExtractFrame(ctx context.Context, ffmpegPath, video string, timestamp float64, target, videoFilter string, timeout float64, quality string, decoder *Decoder) bool {
	if quality == "" {
		quality = "3"
	}
	deadline := time.Now().Add(time.Duration(maxFloat(1, timeout) * float64(time.Second)))
	chosen := f.Detect(ffmpegPath, false)
	if decoder != nil {
		chosen = *decoder
	}
	if chosen.IsHardware() {
		remaining := time.Until(deadline).Seconds()
		budget := maxFloat(0.5, minFloat(maxFloat(0.5, remaining*ffmpegHWTimeoutRat), ffmpegHWTimeoutCap))
		if f.attempt(ctx, ffmpegPath, video, timestamp, target, videoFilter, chosen, budget, quality) {
			return true
		}
		f.degrade(fmt.Sprintf("%s 硬件解码失败，已回退软件解码", chosen.Name))
	}
	remaining := time.Until(deadline).Seconds()
	if remaining <= 0 {
		return false
	}
	software := Decoder{Requested: chosen.Requested, Name: "none", Reason: "软件回退"}
	return f.attempt(ctx, ffmpegPath, video, timestamp, target, videoFilter, software, maxFloat(0.5, remaining), quality)
}

func (f *FFmpeg) attempt(ctx context.Context, ffmpegPath, video string, timestamp float64, target, videoFilter string, decoder Decoder, timeout float64, quality string) bool {
	args := FrameCommand(ffmpegPath, video, timestamp, target, videoFilter, decoder, quality)
	result, err := f.deps.Run(ctx, ffmpegPath, args, timeout)
	if err != nil {
		_ = os.Remove(target)
		return false
	}
	if result.ExitCode == 0 && usableImage(target) {
		return true
	}
	_ = os.Remove(target)
	return false
}

func (f *FFmpeg) ExtractFrames(ctx context.Context, ffmpegPath, video string, frames []FrameSpec, videoFilter string, timeout float64, quality string, decoder *Decoder) []bool {
	if len(frames) == 0 {
		return nil
	}
	if quality == "" {
		quality = "3"
	}
	if len(frames) == 1 {
		return []bool{f.ExtractFrame(ctx, ffmpegPath, video, frames[0].Timestamp, frames[0].Target, videoFilter, timeout, quality, decoder)}
	}
	deadline := time.Now().Add(time.Duration(maxFloat(1, timeout) * float64(time.Second)))
	chosen := f.Detect(ffmpegPath, false)
	if decoder != nil {
		chosen = *decoder
	}
	results := make([]bool, len(frames))
	if chosen.IsHardware() {
		remaining := time.Until(deadline).Seconds()
		budget := maxFloat(0.5, minFloat(maxFloat(0.5, remaining*ffmpegHWTimeoutRat), ffmpegHWTimeoutCap))
		results = f.attemptMany(ctx, ffmpegPath, video, frames, videoFilter, chosen, budget, quality)
		allOK := true
		for _, ok := range results {
			if !ok {
				allOK = false
				break
			}
		}
		if !allOK {
			f.degrade(fmt.Sprintf("%s 硬件解码失败，已回退软件解码", chosen.Name))
		}
	}
	var pending []FrameSpec
	var pendingIdx []int
	for i, ok := range results {
		if !ok {
			pending = append(pending, frames[i])
			pendingIdx = append(pendingIdx, i)
		}
	}
	if len(pending) > 0 {
		remaining := time.Until(deadline).Seconds()
		if remaining <= 0 {
			return results
		}
		software := Decoder{Requested: chosen.Requested, Name: "none", Reason: "软件回退"}
		retried := f.attemptMany(ctx, ffmpegPath, video, pending, videoFilter, software, maxFloat(0.5, remaining), quality)
		for i, ok := range retried {
			results[pendingIdx[i]] = ok
		}
	}
	return results
}

func (f *FFmpeg) attemptMany(ctx context.Context, ffmpegPath, video string, frames []FrameSpec, videoFilter string, decoder Decoder, timeout float64, quality string) []bool {
	args := FramesCommand(ffmpegPath, video, frames, videoFilter, decoder, quality)
	result, err := f.deps.Run(ctx, ffmpegPath, args, timeout)
	results := make([]bool, len(frames))
	if err != nil {
		for _, frame := range frames {
			_ = os.Remove(frame.Target)
		}
		return results
	}
	if result.ExitCode == 0 {
		allOK := true
		for _, frame := range frames {
			if !usableImage(frame.Target) {
				allOK = false
				break
			}
		}
		if allOK {
			for i := range results {
				results[i] = true
			}
			return results
		}
	}
	for _, frame := range frames {
		_ = os.Remove(frame.Target)
	}
	return results
}

func usableImage(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Size() <= 0 {
		return false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	_, _, err = imaging.DecodeConfigBytes(data)
	return err == nil
}

func (f *FFmpeg) degrade(reason string) {
	f.mu.Lock()
	requested := ffmpegDefaultMode
	if f.cached != nil {
		requested = f.cached.Requested
	}
	f.cached = &Decoder{Requested: requested, Name: "none", Reason: reason}
	f.mu.Unlock()
}

func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

func minFloat(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}

// ProbeText mirrors ffmpeg_hwaccel.probe_text: cached by file revision,
// failures are never cached, concurrent callers share one in-flight process.
func (f *FFmpeg) ProbeText(ctx context.Context, video, ffprobe string, timeout float64) (string, error) {
	info, err := os.Stat(video)
	if err != nil {
		return "", fmt.Errorf("无法读取视频信息：%v", err)
	}
	key := ffmpegTextKey{ffprobe: ffprobe, video: video, size: info.Size(), mtimeNs: info.ModTime().UnixNano()}
	f.probeGuard.Lock()
	if cached, ok := f.probeText[key]; ok {
		f.probeGuard.Unlock()
		return cached, nil
	}
	sem := f.probeLocks[key]
	if sem == nil {
		sem = make(chan struct{}, 1)
		f.probeLocks[key] = sem
	}
	f.probeGuard.Unlock()
	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	case <-time.After(time.Duration(maxFloat(1, timeout) * float64(time.Second))):
		return f.probeOnce(ctx, video, ffprobe, timeout)
	}
	f.probeGuard.Lock()
	cached, ok := f.probeText[key]
	f.probeGuard.Unlock()
	if ok {
		return cached, nil
	}
	text, err := f.probeOnce(ctx, video, ffprobe, timeout)
	if err != nil {
		return "", err
	}
	f.probeGuard.Lock()
	for len(f.probeText) >= ffmpegProbeTextMax {
		for oldKey := range f.probeText {
			delete(f.probeText, oldKey)
			break
		}
	}
	f.probeText[key] = text
	f.probeGuard.Unlock()
	return text, nil
}

func (f *FFmpeg) probeOnce(ctx context.Context, video, ffprobe string, timeout float64) (string, error) {
	result, err := f.deps.Run(ctx, ffprobe, []string{"-v", "error", "-show_entries", ffmpegProbeEntries, "-of", "json", video}, timeout)
	if err != nil {
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			return "", fmt.Errorf("无法读取视频信息：%w（超过 %s 秒）", ErrProbeTimeout, formatProbeSeconds(timeout))
		case errors.Is(err, context.Canceled):
			return "", fmt.Errorf("无法读取视频信息：ffprobe 已取消")
		default:
			return "", fmt.Errorf("无法读取视频信息：%v", err)
		}
	}
	if result.ExitCode != 0 {
		lines := splitLines(string(result.Stderr))
		if len(lines) > 0 {
			// A real ffprobe/decoder error keeps its own stderr line.
			return "", fmt.Errorf("无法读取视频信息：%s", lines[len(lines)-1])
		}
		// Empty stderr is not proof the file is corrupt: a killed process or
		// an environment failure reports the actual exit code instead.
		if result.ExitCode < 0 {
			return "", fmt.Errorf("无法读取视频信息：ffprobe 进程异常终止（退出码 %d）", result.ExitCode)
		}
		return "", fmt.Errorf("无法读取视频信息：ffprobe 退出码 %d（无错误输出）", result.ExitCode)
	}
	text := string(result.Stdout)
	if strings.TrimSpace(text) == "" {
		text = "{}"
	}
	if !jsonValid(text) {
		return "", fmt.Errorf("无法读取视频信息：FFprobe 返回内容无效")
	}
	return text, nil
}

func jsonValid(text string) bool {
	var value any
	return jsonUnmarshal([]byte(text), &value) == nil
}

// Verify mirrors ffmpeg_hwaccel.verify.
func (f *FFmpeg) Verify(mode *string) *httpsrv.OrderedMap {
	started := time.Now()
	result := httpsrv.NewOrderedMap().
		Set("ok", false).
		Set("mode", "").
		Set("backend", "none").
		Set("device", "").
		Set("error", "").
		Set("message", "").
		Set("switched_to", "")
	finish := func(ordered *httpsrv.OrderedMap) *httpsrv.OrderedMap {
		elapsed := float64(time.Since(started).Microseconds()) / 1000.0
		ordered.Set("elapsed_ms", mathRound1(elapsed))
		return ordered
	}
	requested := f.CurrentMode()
	modeDisplay := ""
	if mode != nil {
		modeDisplay = *mode
	}
	if mode != nil {
		normalized, err := f.NormalizeMode(*mode)
		if err != nil {
			result.Set("mode", modeDisplay).Set("error", err.Error()).Set("message", err.Error())
			return finish(result)
		}
		requested = normalized
	}
	result.Set("mode", requested)
	if requested == "none" {
		result.Set("error", "当前策略为关闭（软件解码），硬件解码未启用").
			Set("message", "软件解码始终可用；如需硬解请选择自动或指定后端")
		return finish(result)
	}
	binary := ""
	if path, err := f.deps.LookPath("ffmpeg"); err == nil {
		binary = path
	}
	if binary == "" {
		errText := "未找到 ffmpeg，无法验证硬件解码"
		result.Set("error", errText).Set("message", "硬件解码不可用，将回退软件解码："+errText)
		return finish(result)
	}
	decoder := f.detectMode(binary, requested)
	result.Set("backend", decoder.Name).Set("device", decoder.Device)
	if !decoder.IsHardware() {
		result.Set("error", decoder.Reason).
			Set("message", "硬件解码不可用，预览/抽帧将回退软件解码："+decoder.Reason)
		return finish(result)
	}
	folder, err := os.MkdirTemp("", "javsp-hwverify-")
	if err != nil {
		result.Set("error", err.Error()).Set("message", "无法完成硬件解码验证："+err.Error())
		return finish(result)
	}
	defer os.RemoveAll(folder)
	clip := filepath.Join(folder, "verify.mp4")
	if ok, errText := f.encodeTestClip(binary, clip); !ok {
		result.Set("error", errText).Set("message", "无法完成硬件解码验证："+errText)
		return finish(result)
	}
	target := filepath.Join(folder, "frame.jpg")
	args := []string{"-nostdin", "-hide_banner", "-loglevel", "verbose"}
	args = append(args, InputArgs(decoder)...)
	args = append(args, "-ss", "0.5", "-i", clip, "-frames:v", "1", "-an", "-sn", "-vf", "scale=320:180", "-q:v", "3", "-y", target)
	outcome, runErr := f.deps.Run(context.Background(), binary, args, ffmpegVerifyTimeout)
	if runErr != nil {
		errText := "解码验证失败：" + runErr.Error()
		result.Set("error", errText).Set("message", "硬件解码不可用，将回退软件解码："+runErr.Error())
		return finish(result)
	}
	logText := string(outcome.Stderr)
	detail := splitLines(logText)
	marker := "because of requested hwaccel method " + decoder.Name
	errorText := ""
	if outcome.ExitCode != 0 {
		if len(detail) > 0 {
			errorText = detail[len(detail)-1]
		} else {
			errorText = "解码验证失败"
		}
	} else if !usableImage(target) {
		errorText = "硬件解码未输出有效画面"
	} else if !strings.Contains(logText, marker) {
		errorText = fmt.Sprintf("FFmpeg 未实际启用 %s 硬件解码（可能已静默回退软解）", decoder.Name)
	}
	if errorText != "" {
		result.Set("error", errorText).Set("message", "硬件解码验证失败，预览/抽帧将回退软件解码："+errorText)
		return finish(result)
	}
	result.Set("ok", true).Set("message", "硬件解码验证通过："+decoder.Name)
	return finish(result)
}

func mathRound1(value float64) float64 {
	return math.RoundToEven(value*10) / 10
}

func (f *FFmpeg) encodeTestClip(binary, clip string) (bool, string) {
	args := []string{"-nostdin", "-hide_banner", "-loglevel", "error", "-f", "lavfi",
		"-i", "testsrc2=size=640x360:rate=10:duration=1", "-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-y", clip}
	outcome, err := f.deps.Run(context.Background(), binary, args, ffmpegVerifyTimeout)
	if err != nil {
		return false, "生成验证视频失败：" + err.Error()
	}
	if outcome.ExitCode != 0 || !fileExists(clip) {
		lines := splitLines(string(outcome.Stderr))
		detail := "未知错误"
		if len(lines) > 0 {
			detail = lines[len(lines)-1]
		}
		return false, "生成验证视频失败：" + detail
	}
	if info, statErr := os.Stat(clip); statErr != nil || info.Size() <= 0 {
		lines := splitLines(string(outcome.Stderr))
		detail := "未知错误"
		if len(lines) > 0 {
			detail = lines[len(lines)-1]
		}
		return false, "生成验证视频失败：" + detail
	}
	return true, ""
}

// FormatFPSLabel mirrors local_preview.video_metadata fps_label: %.2f with
// trailing zeros and dot stripped.
func FormatFPSLabel(frameRate float64) string {
	if frameRate <= 0 {
		return "未知"
	}
	text := strconv.FormatFloat(frameRate, 'f', 2, 64)
	text = strings.TrimRight(text, "0")
	text = strings.TrimRight(text, ".")
	if text == "" {
		return "0"
	}
	return text
}
