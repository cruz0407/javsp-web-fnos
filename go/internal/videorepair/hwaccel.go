package videorepair

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// HWCaps is the truthful hardware-acceleration capability matrix (owner
// clarification for 324). The lossless raw-stream rebuild never transcodes and
// does not need hardware decode; hardware decode is only an optional backend
// for the full-film verification decode, always with CPU fallback and the same
// thresholds. Hardware encode capability is reported but the lossy conversion
// mode stays closed pending independent acceptance.
type HWCaps struct {
	Decode    HWDecodeInfo `json:"decode"`
	Encode    HWEncodeInfo `json:"encode"`
	Devices   []string     `json:"devices,omitempty"`
	CheckedAt string       `json:"checked_at,omitempty"`
}

// HWDecodeInfo describes VAAPI decode detection.
type HWDecodeInfo struct {
	Requested  string   `json:"requested"` // auto | cpu
	Available  bool     `json:"available"`
	Backend    string   `json:"backend"` // vaapi | cpu
	Device     string   `json:"device,omitempty"`
	State      string   `json:"state"` // available | unavailable | unsupported | off
	Reason     string   `json:"reason,omitempty"`
	Profiles   []string `json:"profiles,omitempty"`
	H264       bool     `json:"h264"`
	HEVCMain8  bool     `json:"hevc_main8"`
	HEVCMain10 bool     `json:"hevc_main10"`
	AV1        bool     `json:"av1"`
	Note       string   `json:"note,omitempty"`
}

// HWEncodeInfo describes VAAPI encode detection. Enabled is always false in
// this release: the lossless path never re-encodes, and a lossy hardware
// conversion mode requires separate admin confirmation and acceptance.
type HWEncodeInfo struct {
	Requested string   `json:"requested"` // off
	Available bool     `json:"available"`
	Enabled   bool     `json:"enabled"`
	Backends  []string `json:"backends,omitempty"`
	State     string   `json:"state"` // available | unavailable | unsupported | off
	Reason    string   `json:"reason,omitempty"`
}

// hwProbeEnv is injectable for unit tests (fake /dev/dri, ffmpeg, vainfo).
type hwProbeEnv struct {
	Glob     func(pattern string) ([]string, error)
	Run      func(ctx context.Context, name string, args ...string) (stdout, stderr string, err error)
	LookPath func(file string) (string, error)
}

func defaultHWProbeEnv(r *Runner) hwProbeEnv {
	run := func(ctx context.Context, name string, args ...string) (string, string, error) {
		tool := name
		if name == "ffmpeg" && r != nil {
			tool = r.pathFor("ffmpeg")
		}
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(cctx, tool, args...)
		var stdout, stderr strings.Builder
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		return stdout.String(), stderr.String(), err
	}
	return hwProbeEnv{
		Glob:     filepath.Glob,
		Run:      run,
		LookPath: exec.LookPath,
	}
}

// DetectHardware probes VAAPI without hard-coding a device name or board
// assumption. Capabilities are only reported available when the device node,
// ffmpeg hwaccel support and (for decode) vainfo profile evidence agree.
func DetectHardware(ctx context.Context, r *Runner, policy Policy) HWCaps {
	return detectHardwareWith(ctx, defaultHWProbeEnv(r), policy)
}

func detectHardwareWith(ctx context.Context, env hwProbeEnv, policy Policy) HWCaps {
	caps := HWCaps{CheckedAt: time.Now().UTC().Format(time.RFC3339)}
	caps.Decode.Requested = policy.HardwareDecode
	if caps.Decode.Requested == "" {
		caps.Decode.Requested = "auto"
	}
	caps.Decode.Backend = "cpu"
	caps.Encode.Requested = policy.HardwareEncode
	if caps.Encode.Requested == "" {
		caps.Encode.Requested = "off"
	}

	var devices []string
	if env.Glob != nil {
		devices, _ = env.Glob("/dev/dri/renderD*")
	}
	sort.Strings(devices)
	caps.Devices = devices
	device := ""
	if len(devices) > 0 {
		for _, candidate := range devices {
			if filepath.Base(candidate) == "renderD128" {
				device = candidate
				break
			}
		}
		if device == "" {
			device = devices[0]
		}
	}

	if policy.HardwareDecode == "cpu" {
		caps.Decode.State = CapStateOff
		caps.Decode.Reason = "管理员选择 CPU 解码（无损验证默认路径）"
		caps.Decode.Backend = "cpu"
	} else if device == "" {
		caps.Decode.State = CapStateUnsupported
		caps.Decode.Reason = "未发现 /dev/dri/renderD*（无 VAAPI 渲染设备或容器未映射），使用 CPU 解码"
	} else {
		hwOut, hwErr, err := env.Run(ctx, "ffmpeg", "-hide_banner", "-hwaccels")
		if err != nil {
			caps.Decode.State = CapStateUnsupported
			caps.Decode.Reason = "ffmpeg -hwaccels 探测失败，使用 CPU 解码"
		} else if !containsLine(hwOut, "vaapi") {
			caps.Decode.State = CapStateUnsupported
			caps.Decode.Reason = "ffmpeg 未报告 vaapi 硬件加速后端，使用 CPU 解码"
		} else {
			_ = hwErr
			caps.Decode.Device = device
			probeProfiles(ctx, env, device, &caps)
			if caps.Decode.H264 {
				caps.Decode.Available = true
				caps.Decode.Backend = "vaapi"
				caps.Decode.State = CapStateAvailable
				caps.Decode.Note = "全片验证解码优先尝试 VAAPI；失败或异常自动回退 CPU 并保持同一验证阈值"
				if !caps.Decode.HEVCMain8 || !caps.Decode.HEVCMain10 || !caps.Decode.AV1 {
					caps.Decode.Note += "（当前视频为 H.264 8-bit；HEVC/AV1 仅按探测矩阵记录，不硬编码设备假设）"
				}
			} else {
				caps.Decode.State = CapStateUnverified
				if caps.Decode.Reason == "" {
					caps.Decode.Reason = "该设备未报告 H.264 VLD 解码入口，使用 CPU 解码"
				}
			}
		}
	}

	// Hardware encode capability matrix (never enabled automatically).
	probeEncode(ctx, env, device, &caps, policy)
	return caps
}

func containsLine(output, want string) bool {
	for _, line := range strings.Split(output, "\n") {
		if strings.TrimSpace(line) == want {
			return true
		}
	}
	return false
}

func containsToken(output, token string) bool {
	for _, line := range strings.Split(output, "\n") {
		for _, field := range strings.Fields(line) {
			if field == token {
				return true
			}
		}
	}
	return false
}

func probeProfiles(ctx context.Context, env hwProbeEnv, device string, caps *HWCaps) {
	vainfoPath, lookErr := env.LookPath("vainfo")
	if lookErr != nil || vainfoPath == "" {
		caps.Decode.Reason = "未找到 vainfo，无法确认设备解码能力，使用 CPU 解码"
		return
	}
	out, _, err := env.Run(ctx, "vainfo", "--display", "drm", "--device", device)
	if err != nil || strings.TrimSpace(out) == "" {
		// Never borrow capabilities from an unrelated default display.
		caps.Decode.Reason = "vainfo 无法读取该 DRM 设备，请检查设备权限和 VAAPI 驱动；使用 CPU 解码"
		return
	}
	profiles := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		profile, entry, ok := strings.Cut(line, ":")
		name := strings.TrimSpace(profile)
		if ok && strings.HasPrefix(name, "VAProfile") && strings.TrimSpace(entry) == "VAEntrypointVLD" {
			profiles[name] = true
		}
	}
	list := make([]string, 0, len(profiles))
	for name := range profiles {
		list = append(list, name)
	}
	sort.Strings(list)
	caps.Decode.Profiles = list
	caps.Decode.H264 = profiles["VAProfileH264High"] || profiles["VAProfileH264Main"] || profiles["VAProfileH264ConstrainedBaseline"]
	caps.Decode.HEVCMain8 = profiles["VAProfileHEVCMain"]
	caps.Decode.HEVCMain10 = profiles["VAProfileHEVCMain10"]
	caps.Decode.AV1 = profiles["VAProfileAV1Profile0"] || profiles["VAProfileAV1Profile1"]
}

func probeEncode(ctx context.Context, env hwProbeEnv, device string, caps *HWCaps, policy Policy) {
	if policy.HardwareEncode == "vaapi_h264" || policy.HardwareEncode == "vaapi_hevc" {
		caps.Encode.State = CapStateUnsupported
		caps.Encode.Reason = "硬件编码转换为可选有损模式，需单独确认与独立验收；本版本不开放，保持无损默认"
		return
	}
	if device == "" {
		caps.Encode.State = CapStateUnsupported
		caps.Encode.Reason = "未发现 VAAPI 渲染设备；不提供硬件编码模式"
		return
	}
	encOut, _, err := env.Run(ctx, "ffmpeg", "-hide_banner", "-encoders")
	if err != nil {
		caps.Encode.State = CapStateUnsupported
		caps.Encode.Reason = "ffmpeg -encoders 探测失败"
		return
	}
	var backends []string
	for _, candidate := range []struct {
		name string
		tag  string
	}{{"h264_vaapi", "h264_vaapi"}, {"hevc_vaapi", "hevc_vaapi"}} {
		if !containsToken(encOut, candidate.tag) {
			continue
		}
		// Short real encode probe on the detected device.
		_, _, perr := env.Run(ctx, "ffmpeg", "-hide_banner", "-v", "error",
			"-f", "lavfi", "-i", "testsrc2=size=128x72:rate=30", "-frames:v", "3",
			"-vaapi_device", device, "-vf", "format=nv12,hwupload",
			"-c:v", candidate.tag, "-f", "null", "-")
		if perr == nil {
			backends = append(backends, candidate.name)
		}
	}
	caps.Encode.Backends = backends
	if len(backends) > 0 {
		caps.Encode.Available = true
		caps.Encode.State = CapStateAvailable
		caps.Encode.Reason = "VAAPI 硬编试编码可用；仅作能力展示，无损路径不转码、不自动启用硬件重编码"
	} else {
		caps.Encode.State = CapStateUnsupported
		caps.Encode.Reason = "未检测到可用的 VAAPI 编码器（h264_vaapi/hevc_vaapi 试编码失败）"
	}
}

const CapStateAvailable = "available"

// DecodeChoice is the per-verification selection.
type DecodeChoice struct {
	Backend        string // vaapi | cpu
	Device         string
	FallbackReason string
}

// decodeChoiceFor resolves the verification decode backend from policy+caps.
func decodeChoiceFor(policy Policy, caps HWCaps) DecodeChoice {
	if policy.HardwareDecode == "cpu" {
		return DecodeChoice{Backend: "cpu", FallbackReason: "管理员选择 CPU 解码"}
	}
	if caps.Decode.Available && caps.Decode.Backend == "vaapi" && caps.Decode.Device != "" {
		return DecodeChoice{Backend: "vaapi", Device: caps.Decode.Device}
	}
	reason := caps.Decode.Reason
	if reason == "" {
		reason = "VAAPI 不可用，使用 CPU 解码"
	}
	return DecodeChoice{Backend: "cpu", FallbackReason: reason}
}

// RefreshHardware recomputes and caches the hardware capability matrix.
func (r *Runner) RefreshHardware(ctx context.Context) HWCaps {
	caps := DetectHardware(ctx, r, r.Policy())
	r.hwMu.Lock()
	r.hwCaps = &caps
	r.hwMu.Unlock()
	return caps
}

// HardwareCaps returns cached capabilities or probes on first use.
func (r *Runner) HardwareCaps(ctx context.Context) HWCaps {
	r.hwMu.Lock()
	cached := r.hwCaps
	r.hwMu.Unlock()
	if cached != nil {
		return *cached
	}
	return r.RefreshHardware(ctx)
}

func (r *Runner) setHardwareCapsForTest(caps HWCaps) {
	r.hwMu.Lock()
	r.hwCaps = &caps
	r.hwMu.Unlock()
}

// hardwareDeviceExists is a tiny convenience used by environment diagnostics.
func hardwareDeviceExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}
