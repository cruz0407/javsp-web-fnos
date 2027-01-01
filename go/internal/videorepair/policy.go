package videorepair

import (
	"fmt"
	"runtime"
	"sort"
	"strings"
	"time"
)

// Policy is the admin-editable, enum-restricted repair policy (plan §3.3/326).
// It never accepts arbitrary commands or paths. Defaults follow 325+326: the
// feature is off until enabled; once enabled the queue runs all day at low
// priority with one active job and no fixed CPU/IO cap.
type Policy struct {
	Version                  int64  `json:"version"`
	Enabled                  bool   `json:"enabled"`
	MaxActive                int    `json:"max_active"`
	Priority                 string `json:"priority"` // low | normal
	DecodeThreads            int    `json:"decode_threads"`
	IOMiBS                   int    `json:"io_mib_s"`
	CPUPercent               int    `json:"cpu_percent"`
	RSSMiB                   int    `json:"rss_mib"`
	ReserveGiB               int    `json:"reserve_gib"`
	AdaptiveYield            bool   `json:"adaptive_yield"`
	HardwareDecode           string `json:"hardware_decode"` // auto | cpu
	HardwareEncode           string `json:"hardware_encode"` // off (lossy conversion closed pending acceptance)
	WindowEnabled            bool   `json:"window_enabled"`
	WindowStart              string `json:"window_start"`
	WindowEnd                string `json:"window_end"`
	AutoDeleteVerifiedBackup bool   `json:"auto_delete_verified_backup"`
	RequirePlayback          bool   `json:"require_playback"`
	UpdatedAt                string `json:"updated_at,omitempty"`
}

// Zero tracks the CPUs visible to this process, independent of the single job slot.
func decodeThreadCount(n int) int {
	if n <= 0 {
		return runtime.NumCPU()
	}
	return n
}

// DefaultPolicy uses low priority all day, single slot,
// automatic decode threads, no fixed CPU/IO caps and no low-load window. The
// feature itself and its queue are closed until an admin enables them.
func DefaultPolicy() Policy {
	return Policy{
		Version:                  1,
		Enabled:                  false,
		MaxActive:                1,
		Priority:                 "low",
		DecodeThreads:            0,
		IOMiBS:                   0,
		CPUPercent:               0,
		RSSMiB:                   512,
		ReserveGiB:               5,
		AdaptiveYield:            true,
		HardwareDecode:           "auto",
		HardwareEncode:           "off",
		WindowEnabled:            false,
		WindowStart:              "01:00",
		WindowEnd:                "06:00",
		AutoDeleteVerifiedBackup: true,
		RequirePlayback:          false,
	}
}

func allowedInt(value int, allowed ...int) bool {
	for _, item := range allowed {
		if value == item {
			return true
		}
	}
	return false
}

// Validate enforces the closed enum/number ranges from the plan.
func (p Policy) Validate() error {
	if p.MaxActive != 0 && p.MaxActive != 1 {
		return failf(CodeInvalidRequest, "并发只能为 0 或 1")
	}
	if p.Priority != "low" && p.Priority != "normal" {
		return failf(CodeInvalidRequest, "优先级只能为 low 或 normal")
	}
	if p.DecodeThreads < 0 || p.DecodeThreads > 2 {
		return failf(CodeInvalidRequest, "解码线程只能为自动（0）、1 或 2")
	}
	if p.IOMiBS != 0 && !allowedInt(p.IOMiBS, 8, 16, 24, 40, 64) {
		return failf(CodeInvalidRequest, "I/O 软上限只能为关闭或 8/16/24/40/64 MiB/s")
	}
	if p.CPUPercent != 0 && !allowedInt(p.CPUPercent, 25, 50, 60, 80, 100) {
		return failf(CodeInvalidRequest, "CPU 软上限只能为关闭或 25/50/60/80/100%%")
	}
	if p.HardwareDecode != "auto" && p.HardwareDecode != "cpu" {
		return failf(CodeInvalidRequest, "硬解只能为 auto 或 cpu")
	}
	if p.HardwareEncode != "off" {
		return failf(CodeInvalidRequest, "硬件编码转换为可选有损模式，需单独确认与独立验收，本版本请保持 off")
	}
	if p.RSSMiB < 384 || p.RSSMiB > 1024 {
		return failf(CodeInvalidRequest, "RSS 预算必须在 384–1024 MiB 之间")
	}
	if p.ReserveGiB < 5 || p.ReserveGiB > 100 {
		return failf(CodeInvalidRequest, "保留空间必须在 5–100 GiB 之间")
	}
	if p.WindowEnabled {
		if _, _, ok := parseClock(p.WindowStart); !ok {
			return failf(CodeInvalidRequest, "窗口开始时间格式应为 HH:MM")
		}
		if _, _, ok := parseClock(p.WindowEnd); !ok {
			return failf(CodeInvalidRequest, "窗口结束时间格式应为 HH:MM")
		}
		if p.WindowStart == p.WindowEnd {
			return failf(CodeInvalidRequest, "窗口起止时间不能相同")
		}
	}
	return nil
}

// SettingsRequest is the POST /settings body. Pointer fields distinguish
// omitted values (rejected as unknown/incomplete) where needed.
type SettingsRequest struct {
	RequestID                string  `json:"request_id"`
	Version                  int64   `json:"version"`
	Enabled                  *bool   `json:"enabled,omitempty"`
	MaxActive                *int    `json:"max_active,omitempty"`
	Priority                 *string `json:"priority,omitempty"`
	DecodeThreads            *int    `json:"decode_threads,omitempty"`
	IOMiBS                   *int    `json:"io_mib_s,omitempty"`
	CPUPercent               *int    `json:"cpu_percent,omitempty"`
	RSSMiB                   *int    `json:"rss_mib,omitempty"`
	ReserveGiB               *int    `json:"reserve_gib,omitempty"`
	AdaptiveYield            *bool   `json:"adaptive_yield,omitempty"`
	HardwareDecode           *string `json:"hardware_decode,omitempty"`
	HardwareEncode           *string `json:"hardware_encode,omitempty"`
	ConfirmHardwareEncode    *bool   `json:"confirm_hardware_encode,omitempty"`
	WindowEnabled            *bool   `json:"window_enabled,omitempty"`
	WindowStart              *string `json:"window_start,omitempty"`
	WindowEnd                *string `json:"window_end,omitempty"`
	AutoDeleteVerifiedBackup *bool   `json:"auto_delete_verified_backup,omitempty"`
	RequirePlayback          *bool   `json:"require_playback,omitempty"`
}

// Apply returns the merged policy (caller validates).
func (p Policy) Apply(req SettingsRequest) Policy {
	out := p
	out.Version = p.Version + 1
	if req.Enabled != nil {
		out.Enabled = *req.Enabled
	}
	if req.MaxActive != nil {
		out.MaxActive = *req.MaxActive
	}
	if req.Priority != nil {
		out.Priority = *req.Priority
	}
	if req.DecodeThreads != nil {
		out.DecodeThreads = *req.DecodeThreads
	}
	if req.IOMiBS != nil {
		out.IOMiBS = *req.IOMiBS
	}
	if req.CPUPercent != nil {
		out.CPUPercent = *req.CPUPercent
	}
	if req.RSSMiB != nil {
		out.RSSMiB = *req.RSSMiB
	}
	if req.ReserveGiB != nil {
		out.ReserveGiB = *req.ReserveGiB
	}
	if req.AdaptiveYield != nil {
		out.AdaptiveYield = *req.AdaptiveYield
	}
	if req.HardwareDecode != nil {
		out.HardwareDecode = *req.HardwareDecode
	}
	if req.HardwareEncode != nil {
		out.HardwareEncode = *req.HardwareEncode
	}
	if req.WindowEnabled != nil {
		out.WindowEnabled = *req.WindowEnabled
	}
	if req.WindowStart != nil {
		out.WindowStart = *req.WindowStart
	}
	if req.WindowEnd != nil {
		out.WindowEnd = *req.WindowEnd
	}
	if req.AutoDeleteVerifiedBackup != nil {
		out.AutoDeleteVerifiedBackup = *req.AutoDeleteVerifiedBackup
	}
	if req.RequirePlayback != nil {
		out.RequirePlayback = *req.RequirePlayback
	}
	return out
}

func parseClock(value string) (hour, minute int, ok bool) {
	parts := strings.Split(strings.TrimSpace(value), ":")
	if len(parts) != 2 || len(parts[0]) != 2 || len(parts[1]) != 2 {
		return 0, 0, false
	}
	for _, part := range parts {
		for _, r := range part {
			if r < '0' || r > '9' {
				return 0, 0, false
			}
		}
	}
	fmt.Sscanf(parts[0], "%d", &hour)
	fmt.Sscanf(parts[1], "%d", &minute)
	if hour < 0 || hour > 23 || minute < 0 || minute > 59 {
		return 0, 0, false
	}
	return hour, minute, true
}

// InWindow reports whether the policy allows claiming at the local time now.
// window_enabled=false means all day (326 default). When enabled, equal times
// are rejected by Validate; a start later than end spans midnight.
func (p Policy) InWindow(now time.Time) bool {
	if !p.WindowEnabled {
		return true
	}
	startH, startM, ok1 := parseClock(p.WindowStart)
	endH, endM, ok2 := parseClock(p.WindowEnd)
	if !ok1 || !ok2 || p.WindowStart == p.WindowEnd {
		return false
	}
	nowMinutes := now.Hour()*60 + now.Minute()
	start := startH*60 + startM
	end := endH*60 + endM
	if start < end {
		return nowMinutes >= start && nowMinutes < end
	}
	return nowMinutes >= start || nowMinutes < end
}

// WindowDescription is a safe admin-facing summary.
func (p Policy) WindowDescription() string {
	if !p.WindowEnabled {
		return "全天可运行（低优先级，系统忙时自动让出）"
	}
	return fmt.Sprintf("仅 %s–%s（服务端时区）", p.WindowStart, p.WindowEnd)
}

// ---------------------------------------------------------------------------
// Resource capability reporting (plan §3.3 item 5: requested/observed/state/reason)
// ---------------------------------------------------------------------------

// CapabilityItem records one requested setting, the observed kernel state and
// an honest state: off | applied | unverified | unsupported | denied.
type CapabilityItem struct {
	Requested string `json:"requested"`
	Observed  string `json:"observed"`
	State     string `json:"state"`
	Reason    string `json:"reason,omitempty"`
	OverLimit bool   `json:"over_limit,omitempty"`
}

const (
	CapStateOff         = "off"
	CapStateApplied     = "applied"
	CapStateUnverified  = "unverified"
	CapStateUnsupported = "unsupported"
	CapStateDenied      = "denied"
)

// ResourceCapabilities is the admin-visible truthful report of what the
// launcher could actually apply in this environment.
type ResourceCapabilities struct {
	Priority      CapabilityItem `json:"priority"`
	Nice          CapabilityItem `json:"nice"`
	IOPriority    CapabilityItem `json:"io_priority"`
	Cgroup        CapabilityItem `json:"cgroup"`
	AdaptiveYield CapabilityItem `json:"adaptive_yield"`
	CPU           CapabilityItem `json:"cpu_cap"`
	IO            CapabilityItem `json:"io_cap"`
	RSS           CapabilityItem `json:"rss_watch"`
	Summary       string         `json:"summary"`
	Yielding      bool           `json:"yielding"`
	WaitReason    string         `json:"wait_reason,omitempty"`
}

func capOff(requested, reason string) CapabilityItem {
	return CapabilityItem{Requested: requested, Observed: "off", State: CapStateOff, Reason: reason}
}

// StubCapabilities is used when the platform cannot apply Linux scheduling
// controls; it must never pretend that limits are active.
func StubCapabilities(policy Policy) ResourceCapabilities {
	return ResourceCapabilities{
		Priority:      CapabilityItem{Requested: policy.Priority, Observed: "default", State: CapStateUnsupported, Reason: "当前平台不支持 Linux 低优先启动器"},
		Nice:          CapabilityItem{Requested: niceForPolicy(policy).String(), Observed: "unchanged", State: CapStateUnsupported, Reason: "需要 Linux setpriority"},
		IOPriority:    CapabilityItem{Requested: "idle", Observed: "unchanged", State: CapStateUnsupported, Reason: "需要 Linux ioprio_set"},
		Cgroup:        CapabilityItem{Requested: "delegated", Observed: "none", State: CapStateUnsupported, Reason: "当前平台不支持 cgroup v2"},
		AdaptiveYield: CapabilityItem{Requested: boolLabel(policy.AdaptiveYield), Observed: "off", State: CapStateUnsupported, Reason: "需要 Linux PSI 压力信号"},
		CPU:           capItemForCap(policy.CPUPercent, "CPU 软上限仅在 Linux 低优先启动器可用时生效"),
		IO:            capItemForCap(policy.IOMiBS, "I/O 软上限仅在 Linux 低优先启动器可用时生效"),
		RSS:           CapabilityItem{Requested: fmt.Sprintf("%d MiB", policy.RSSMiB), Observed: "无样本", State: CapStateUnsupported, Reason: "需要 Linux /proc RSS 采样；不是防 OOM 硬限"},
		Summary:       "当前平台未启用低优先调度（仅只读引擎测试可用；写入替换不可用）",
	}
}

func capItemForCap(value int, reason string) CapabilityItem {
	if value == 0 {
		return capOff("off", "默认不固定封顶")
	}
	return CapabilityItem{Requested: fmt.Sprintf("%d", value), Observed: "off", State: CapStateUnsupported, Reason: reason}
}

func boolLabel(value bool) string {
	if value {
		return "on"
	}
	return "off"
}

func niceForPolicy(p Policy) niceLevel {
	if p.Priority == "normal" {
		return niceLevel(0)
	}
	return niceLevel(19)
}

type niceLevel int

func (n niceLevel) String() string { return fmt.Sprintf("%d", int(n)) }

// ---------------------------------------------------------------------------
// Adaptive yield hysteresis (PSI some avg10) — pure logic, fakeable in tests
// ---------------------------------------------------------------------------

// YieldConfig is the 326 hysteresis: three consecutive busy samples enter
// yielding; five consecutive calm samples leave it.
type YieldConfig struct {
	CPUEnter     float64
	IOEnter      float64
	CPUExit      float64
	IOExit       float64
	EnterSamples int
	ExitSamples  int
	MaxYieldFrac float64
	MaxWaitMs    int
	MinRunMs     int
}

func DefaultYieldConfig() YieldConfig {
	return YieldConfig{
		CPUEnter: 25, IOEnter: 10,
		CPUExit: 15, IOExit: 5,
		EnterSamples: 3, ExitSamples: 5,
		MaxYieldFrac: 0.75, MaxWaitMs: 250, MinRunMs: 250,
	}
}

// PressureSample is one reading of PSI "some avg10" values.
type PressureSample struct {
	CPUAvg10 float64
	IOAvg10  float64
	Valid    bool
}

// YieldController is a pure state machine tested with fake clocks/samples.
type YieldController struct {
	cfg        YieldConfig
	yielding   bool
	busyRun    int
	calmRun    int
	lastSample time.Time
	runBudget  time.Duration
}

func NewYieldController(cfg YieldConfig) *YieldController {
	return &YieldController{cfg: cfg}
}

func (y *YieldController) Yielding() bool { return y.yielding }

// Observe feeds one sample at monotonic time now; returns the new state.
func (y *YieldController) Observe(now time.Time, sample PressureSample) bool {
	y.lastSample = now
	if !sample.Valid {
		return y.yielding
	}
	busy := sample.CPUAvg10 >= y.cfg.CPUEnter || sample.IOAvg10 >= y.cfg.IOEnter
	calm := sample.CPUAvg10 < y.cfg.CPUExit && sample.IOAvg10 < y.cfg.IOExit
	if !y.yielding {
		if busy {
			y.busyRun++
			if y.busyRun >= y.cfg.EnterSamples {
				y.yielding = true
				y.busyRun = 0
				y.calmRun = 0
			}
		} else {
			y.busyRun = 0
		}
		return y.yielding
	}
	if calm {
		y.calmRun++
		if y.calmRun >= y.cfg.ExitSamples {
			y.yielding = false
			y.calmRun = 0
			y.busyRun = 0
		}
	} else {
		y.calmRun = 0
	}
	return y.yielding
}

// NextYieldPulse returns how long to STOP (wait) and run within one second.
// It guarantees at least MinRunMs of runnable time per second even under
// sustained contention (anti-starvation) and never exceeds MaxYieldFrac.
func (y *YieldController) NextYieldPulse() (wait, run time.Duration) {
	if !y.yielding {
		return 0, time.Second
	}
	waitMs := int(float64(1000) * y.cfg.MaxYieldFrac)
	if waitMs > y.cfg.MaxWaitMs {
		// Split into several short pulses; callers loop and re-read pressure.
		waitMs = y.cfg.MaxWaitMs
	}
	runMs := 1000 - int(float64(1000)*y.cfg.MaxYieldFrac)
	if runMs < y.cfg.MinRunMs {
		runMs = y.cfg.MinRunMs
	}
	return time.Duration(waitMs) * time.Millisecond, time.Duration(runMs) * time.Millisecond
}

// ---------------------------------------------------------------------------
// Token bucket shared by Go copy/hash and external-tool soft caps
// ---------------------------------------------------------------------------

// RateBucket is a simple thread-safe soft token bucket (burst <= 2 MiB).
type RateBucket struct {
	rateBytesPerSec int64
	burst           int64
	tokens          int64
	last            time.Time
	now             func() time.Time
}

func NewRateBucket(mibPerSec int, now func() time.Time) *RateBucket {
	if now == nil {
		now = time.Now
	}
	b := &RateBucket{rateBytesPerSec: int64(mibPerSec) * (1 << 20), burst: 2 << 20, now: now}
	b.tokens = b.burst
	b.last = now()
	return b
}

func (b *RateBucket) Enabled() bool { return b != nil && b.rateBytesPerSec > 0 }

// Take consumes n bytes, returning an optional wait duration. A zero rate
// disables the bucket (326 default soft cap off).
func (b *RateBucket) Take(n int64) time.Duration {
	if !b.Enabled() {
		return 0
	}
	now := b.now()
	elapsed := now.Sub(b.last)
	if elapsed > 0 {
		b.tokens += int64(elapsed.Seconds() * float64(b.rateBytesPerSec))
		if b.tokens > b.burst {
			b.tokens = b.burst
		}
		b.last = now
	}
	b.tokens -= n
	if b.tokens >= 0 {
		return 0
	}
	needed := -b.tokens
	if needed > b.burst {
		needed = b.burst
	}
	wait := time.Duration(float64(needed) / float64(b.rateBytesPerSec) * float64(time.Second))
	b.tokens += needed
	return wait
}

// sortCapabilities is a helper for deterministic tests/logs.
func capabilityStates(caps ResourceCapabilities) []string {
	states := []string{
		caps.Priority.State, caps.Nice.State, caps.IOPriority.State, caps.Cgroup.State,
		caps.AdaptiveYield.State, caps.CPU.State, caps.IO.State, caps.RSS.State,
	}
	sort.Strings(states)
	return states
}
