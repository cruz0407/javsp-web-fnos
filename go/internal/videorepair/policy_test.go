package videorepair

import (
	"strings"
	"testing"
	"time"
)

func TestDefaultPolicyFollows326(t *testing.T) {
	p := DefaultPolicy()
	if p.Enabled {
		t.Fatal("feature must default to disabled")
	}
	if p.MaxActive != 1 || p.Priority != "low" || p.DecodeThreads != 0 {
		t.Fatalf("unexpected default scheduling: %+v", p)
	}
	if p.CPUPercent != 0 || p.IOMiBS != 0 {
		t.Fatalf("326 default must not fix CPU/IO caps: %+v", p)
	}
	if !p.AdaptiveYield || p.WindowEnabled {
		t.Fatalf("adaptive yield on and window off by default: %+v", p)
	}
	if !p.AutoDeleteVerifiedBackup || p.RequirePlayback {
		t.Fatalf("325 defaults: auto delete on, playback confirmation off: %+v", p)
	}
	if err := p.Validate(); err != nil {
		t.Fatalf("default policy must validate: %v", err)
	}
}

func TestPolicyValidationClosedEnums(t *testing.T) {
	base := DefaultPolicy()
	bad := []func(p *Policy){
		func(p *Policy) { p.MaxActive = 2 },
		func(p *Policy) { p.Priority = "high" },
		func(p *Policy) { p.DecodeThreads = -1 },
		func(p *Policy) { p.DecodeThreads = 3 },
		func(p *Policy) { p.IOMiBS = 32 },
		func(p *Policy) { p.CPUPercent = 33 },
		func(p *Policy) { p.RSSMiB = 128 },
		func(p *Policy) { p.ReserveGiB = 4 },
		func(p *Policy) { p.WindowEnabled = true; p.WindowStart = "25:00" },
		func(p *Policy) { p.WindowEnabled = true; p.WindowStart = "06:00"; p.WindowEnd = "06:00" },
	}
	for i, mutate := range bad {
		p := base
		mutate(&p)
		if err := p.Validate(); err == nil || CodeOf(err) != CodeInvalidRequest {
			t.Fatalf("case %d should be rejected as INVALID_REQUEST, got %v", i, err)
		}
	}
	ok := base
	ok.CPUPercent = 60
	ok.IOMiBS = 24
	ok.WindowEnabled = true
	ok.WindowStart = "01:00"
	ok.WindowEnd = "06:00"
	if err := ok.Validate(); err != nil {
		t.Fatalf("explicit caps/window must validate: %v", err)
	}
}

func TestPolicyWindowLocalTimeCrossMidnight(t *testing.T) {
	p := DefaultPolicy()
	if !p.InWindow(time.Date(2026, 1, 1, 12, 0, 0, 0, time.Local)) {
		t.Fatal("window disabled must allow all day")
	}
	p.WindowEnabled = true
	p.WindowStart = "01:00"
	p.WindowEnd = "06:00"
	cases := []struct {
		hour, minute int
		want         bool
	}{
		{0, 59, false}, {1, 0, true}, {5, 59, true}, {6, 0, false}, {12, 0, false},
	}
	for _, c := range cases {
		got := p.InWindow(time.Date(2026, 1, 1, c.hour, c.minute, 0, 0, time.Local))
		if got != c.want {
			t.Fatalf("window 01:00-06:00 at %02d:%02d = %v want %v", c.hour, c.minute, got, c.want)
		}
	}
	// Crossing midnight: 22:00–04:00.
	p.WindowStart = "22:00"
	p.WindowEnd = "04:00"
	if !p.InWindow(time.Date(2026, 1, 1, 23, 0, 0, 0, time.Local)) ||
		!p.InWindow(time.Date(2026, 1, 1, 3, 30, 0, 0, time.Local)) {
		t.Fatal("cross-midnight window must include both sides")
	}
	if p.InWindow(time.Date(2026, 1, 1, 12, 0, 0, 0, time.Local)) {
		t.Fatal("cross-midnight window must exclude midday")
	}
}

func TestSettingsRequestApplyAndVersion(t *testing.T) {
	p := DefaultPolicy()
	enabled := true
	cpu := 0
	io := 0
	yield := true
	autoDelete := false
	req := SettingsRequest{
		RequestID: "r1", Version: 1, Enabled: &enabled, CPUPercent: &cpu, IOMiBS: &io,
		AdaptiveYield: &yield, AutoDeleteVerifiedBackup: &autoDelete,
	}
	next := p.Apply(req)
	if !next.Enabled || next.IOMiBS != 0 || next.CPUPercent != 0 || next.AutoDeleteVerifiedBackup {
		t.Fatalf("apply did not copy fields: %+v", next)
	}
	if next.Version != p.Version+1 {
		t.Fatalf("version must increment: %d", next.Version)
	}
}

func TestYieldControllerHysteresisAndAntiStarvation(t *testing.T) {
	cfg := DefaultYieldConfig()
	y := NewYieldController(cfg)
	now := time.Unix(0, 0)
	// Real other-app contention: CPU some 40%, other apps use 50% of total
	// CPU. No delegated cgroup, but our own I/O is idle.
	busy := PressureSample{
		System:          PSIMetrics{CPUSome: 40, CPUFull: 20, IOSome: 1, IOFull: 0, Valid: true},
		OtherCPUUtilPct: 50, OwnIOMiBps: 0.2,
	}
	for i := 0; i < 2; i++ {
		if y.Observe(now.Add(time.Duration(i)*2*time.Second), busy) {
			t.Fatal("must not yield before 3 consecutive busy samples")
		}
	}
	if !y.Observe(now.Add(4*time.Second), busy) {
		t.Fatal("must enter yielding after 3 consecutive busy samples")
	}
	if y.Reason() != YieldReasonCPU {
		t.Fatalf("reason = %q want %q", y.Reason(), YieldReasonCPU)
	}
	wait, run := y.NextYieldPulse()
	if wait <= 0 || wait > 250*time.Millisecond {
		t.Fatalf("yield wait must be bounded to 250ms, got %v", wait)
	}
	if run < 250*time.Millisecond {
		t.Fatalf("must leave at least 250ms runnable per second, got %v", run)
	}
	busyHigh := PressureSample{
		System:          PSIMetrics{CPUSome: 80, CPUFull: 60, IOSome: 4, IOFull: 2, Valid: true},
		OtherCPUUtilPct: 80, OwnIOMiBps: 0.1,
	}
	for i := 0; i < 10; i++ {
		if !y.Observe(now.Add(time.Duration(5+i)*2*time.Second), busyHigh) {
			t.Fatal("sustained contention must not exit yielding (anti-starvation is time-based, not exit)")
		}
	}
	calm := PressureSample{
		System:          PSIMetrics{CPUSome: 2, CPUFull: 0, IOSome: 1, IOFull: 0, Valid: true},
		OtherCPUUtilPct: 3, OwnIOMiBps: 0.2,
	}
	for i := 0; i < 4; i++ {
		if !y.Observe(now.Add(time.Duration(30+i)*2*time.Second), calm) {
			t.Fatal("must not exit yielding before 5 calm samples")
		}
	}
	if y.Observe(now.Add(time.Duration(40)*2*time.Second), calm) {
		t.Fatal("must exit yielding after 5 calm samples")
	}
	if w, _ := y.NextYieldPulse(); w != 0 {
		t.Fatalf("no wait after leaving yielding, got %v", w)
	}
	// Invalid PSI keeps state unchanged.
	before := y.Yielding()
	y.Observe(now, PressureSample{})
	if y.Yielding() != before {
		t.Fatal("invalid sample must not change state")
	}
}

// The screenshot case (348): CPU utilisation is only ~10% and the repair tool
// itself is reading/writing ~55 MiB/s on disk2 (io some 38%, io full 30%).
// Neither the low CPU numbers nor the tool's own sequential I/O may trigger
// yielding, with or without a delegated cgroup.
func TestYieldIgnoresOwnSequentialIOAndLowCPU(t *testing.T) {
	cfg := DefaultYieldConfig()
	now := time.Unix(0, 0)
	screenshot := func(self PSIMetrics) PressureSample {
		return PressureSample{
			System:          PSIMetrics{CPUSome: 3, CPUFull: 0.5, IOSome: 38, IOFull: 30, Valid: true},
			Self:            self,
			OtherCPUUtilPct: 8, // total CPU 10%, tool uses ~2%
			OwnIOMiBps:      55,
		}
	}
	// (a) Default deployment: no delegated cgroup, system PSI only. The tool
	// itself is pushing 55 MiB/s, so system I/O pressure is its own work.
	noCgroup := NewYieldController(cfg)
	for i := 0; i < 20; i++ {
		if noCgroup.Observe(now.Add(time.Duration(i)*2*time.Second), screenshot(PSIMetrics{})) {
			t.Fatalf("sample %d: own sequential I/O must not trigger yielding", i)
		}
	}
	// (b) Delegated cgroup: self io some 36% explains almost all of the system
	// 38%; only ~2% remains for other apps, below IOEnter=10.
	delegated := NewYieldController(cfg)
	self := PSIMetrics{CPUSome: 2, CPUFull: 0, IOSome: 36, IOFull: 28, Valid: true}
	for i := 0; i < 20; i++ {
		d := screenshot(self)
		delegated.Observe(now.Add(time.Duration(i)*2*time.Second), d)
		if delegated.Yielding() {
			t.Fatalf("sample %d: self-subtracted other I/O pressure is 2%%, must not yield", i)
		}
	}
	if dec := delegated.Decision(); !dec.SelfAttributed || dec.OtherIOSome != 2 {
		t.Fatalf("unexpected attribution decision: %+v", dec)
	}
	// (c) High CPU some that comes from this job's own threads: other apps use
	// almost no CPU, so the utilisation gate must reject it.
	ownCPU := NewYieldController(cfg)
	ownSaturated := PressureSample{
		System:          PSIMetrics{CPUSome: 45, CPUFull: 30, IOSome: 1, IOFull: 0, Valid: true},
		OtherCPUUtilPct: 4, OwnIOMiBps: 0.1,
	}
	for i := 0; i < 10; i++ {
		if ownCPU.Observe(now.Add(time.Duration(i)*2*time.Second), ownSaturated) {
			if i >= cfg.EnterSamples {
				t.Fatalf("sample %d: own CPU pressure with 4%% other util must not yield", i)
			}
		}
	}
}

func TestYieldTriggersOnRealOtherAppPressure(t *testing.T) {
	cfg := DefaultYieldConfig()
	base := time.Unix(0, 0)
	cases := []struct {
		name   string
		sample PressureSample
		reason string
	}{
		{
			name: "cpu some high with other utilisation",
			sample: PressureSample{
				System:          PSIMetrics{CPUSome: 25, CPUFull: 10, IOSome: 1, IOFull: 0, Valid: true},
				OtherCPUUtilPct: 15, OwnIOMiBps: 0.1,
			},
			reason: YieldReasonCPU,
		},
		{
			name: "cpu full high",
			sample: PressureSample{
				System:          PSIMetrics{CPUSome: 30, CPUFull: 30, IOSome: 0, IOFull: 0, Valid: true},
				OtherCPUUtilPct: 30, OwnIOMiBps: 0.1,
			},
			reason: YieldReasonCPU,
		},
		{
			name: "other io pressure (system scope, own io idle)",
			sample: PressureSample{
				System:          PSIMetrics{CPUSome: 1, CPUFull: 0, IOSome: 10, IOFull: 8, Valid: true},
				OtherCPUUtilPct: 5, OwnIOMiBps: 0.2,
			},
			reason: YieldReasonIO,
		},
		{
			name: "other io pressure (delegated cgroup subtraction)",
			sample: PressureSample{
				System:          PSIMetrics{CPUSome: 1, CPUFull: 0, IOSome: 30, IOFull: 20, Valid: true},
				Self:            PSIMetrics{CPUSome: 0, IOSome: 10, IOFull: 5, Valid: true},
				OtherCPUUtilPct: 5, OwnIOMiBps: 20,
			},
			reason: YieldReasonIO,
		},
		{
			name: "cpu and io pressure",
			sample: PressureSample{
				System:          PSIMetrics{CPUSome: 40, CPUFull: 20, IOSome: 60, IOFull: 50, Valid: true},
				Self:            PSIMetrics{CPUSome: 5, IOSome: 10, IOFull: 5, Valid: true},
				OtherCPUUtilPct: 70, OwnIOMiBps: 1,
			},
			reason: YieldReasonCPUIO,
		},
	}
	for _, tc := range cases {
		c := NewYieldController(cfg)
		for i := 0; i < 2; i++ {
			if c.Observe(base.Add(time.Duration(i)*2*time.Second), tc.sample) {
				t.Fatalf("%s: must not yield before 3 consecutive samples", tc.name)
			}
		}
		if !c.Observe(base.Add(4*time.Second), tc.sample) {
			t.Fatalf("%s: must yield after 3 consecutive contended samples", tc.name)
		}
		if c.Reason() != tc.reason {
			t.Fatalf("%s: reason = %q want %q", tc.name, c.Reason(), tc.reason)
		}
		wait, run := c.NextYieldPulse()
		if wait <= 0 || wait > 250*time.Millisecond || run < 250*time.Millisecond {
			t.Fatalf("%s: anti-starvation pulse changed: wait=%v run=%v", tc.name, wait, run)
		}
	}
}

func TestYieldHysteresisExitAndMidBand(t *testing.T) {
	cfg := DefaultYieldConfig()
	c := NewYieldController(cfg)
	now := time.Unix(0, 0)
	contended := PressureSample{
		System:          PSIMetrics{CPUSome: 40, CPUFull: 10, IOSome: 0, IOFull: 0, Valid: true},
		OtherCPUUtilPct: 60, OwnIOMiBps: 0.1,
	}
	for i := 0; i < 3; i++ {
		c.Observe(now.Add(time.Duration(i)*2*time.Second), contended)
	}
	if !c.Yielding() {
		t.Fatal("expected yielding after 3 contended samples")
	}
	// Mid-band (exit 15 <= other cpu some 20 < enter 25) is neither hot nor
	// calm: it keeps the state and resets the calm streak.
	mid := PressureSample{
		System:          PSIMetrics{CPUSome: 20, CPUFull: 5, IOSome: 0, IOFull: 0, Valid: true},
		OtherCPUUtilPct: 30, OwnIOMiBps: 0.1,
	}
	for i := 0; i < 5; i++ {
		if !c.Observe(now.Add(time.Duration(10+i)*2*time.Second), mid) {
			t.Fatal("mid-band samples must not exit yielding")
		}
	}
	calm := PressureSample{
		System:          PSIMetrics{CPUSome: 14.9, CPUFull: 0, IOSome: 4.9, IOFull: 0, Valid: true},
		OtherCPUUtilPct: 5, OwnIOMiBps: 0.1,
	}
	for i := 0; i < 4; i++ {
		if !c.Observe(now.Add(time.Duration(20+i)*2*time.Second), calm) {
			t.Fatal("must not exit before 5 calm samples")
		}
	}
	if c.Observe(now.Add(time.Duration(30)*2*time.Second), calm) {
		t.Fatal("must exit after the 5th calm sample")
	}
	// Boundary: exactly at the exit threshold (15) is not calm, so an already
	// yielding job keeps yielding there; one tenth below it is calm.
	boundaryCtl := NewYieldController(cfg)
	for i := 0; i < 3; i++ {
		boundaryCtl.Observe(now.Add(time.Duration(i)*2*time.Second), contended)
	}
	if !boundaryCtl.Yielding() {
		t.Fatal("expected yielding after 3 contended samples")
	}
	boundary := PressureSample{
		System:          PSIMetrics{CPUSome: 15, CPUFull: 0, IOSome: 0, IOFull: 0, Valid: true},
		OtherCPUUtilPct: 40, OwnIOMiBps: 0.1,
	}
	for i := 0; i < 6; i++ {
		if !boundaryCtl.Observe(now.Add(time.Duration(40+i)*2*time.Second), boundary) {
			t.Fatalf("sample %d: exactly CPUExit must not be calm", i)
		}
	}
	if dec := boundaryCtl.Decision(); dec.CPUCool || dec.CPUHot {
		t.Fatalf("boundary sample must be neither hot nor calm: %+v", dec)
	}
}

func TestYieldOwnIOBecomingBusyIsCalmWithoutCgroup(t *testing.T) {
	cfg := DefaultYieldConfig()
	c := NewYieldController(cfg)
	now := time.Unix(0, 0)
	// Own tool idle while another app loads the disk: yielding starts.
	other := PressureSample{
		System:          PSIMetrics{CPUSome: 0, IOSome: 30, IOFull: 20, Valid: true},
		OtherCPUUtilPct: 4, OwnIOMiBps: 0.1,
	}
	for i := 0; i < 3; i++ {
		c.Observe(now.Add(time.Duration(i)*2*time.Second), other)
	}
	if !c.Yielding() || c.Reason() != YieldReasonIO {
		t.Fatalf("expected io yielding, got %v %q", c.Yielding(), c.Reason())
	}
	// The tool's own stage now pushes 30 MiB/s: the system pressure is no
	// longer attributable to other apps, so it counts as calm and exits after
	// 5 samples; re-entry is then blocked while own I/O stays busy.
	own := PressureSample{
		System:          PSIMetrics{CPUSome: 0, IOSome: 30, IOFull: 20, Valid: true},
		OtherCPUUtilPct: 4, OwnIOMiBps: 30,
	}
	for i := 0; i < 4; i++ {
		if !c.Observe(now.Add(time.Duration(10+i)*2*time.Second), own) {
			t.Fatal("must exit yielding only after 5 own-io-busy samples")
		}
	}
	if c.Observe(now.Add(time.Duration(20)*2*time.Second), own) {
		t.Fatal("expected exiting yielding once the tool's own I/O explains the pressure")
	}
	for i := 0; i < 10; i++ {
		if c.Observe(now.Add(time.Duration(30+i)*2*time.Second), own) {
			t.Fatal("own busy I/O must never re-enter yielding")
		}
	}
}

func TestBuildYieldReportIsSafeAndExplainable(t *testing.T) {
	cfg := DefaultYieldConfig()
	c := NewYieldController(cfg)
	sample := PressureSample{
		System:          PSIMetrics{CPUSome: 40, CPUFull: 12, IOSome: 45, IOFull: 30, Valid: true},
		Self:            PSIMetrics{CPUSome: 5, CPUFull: 1, IOSome: 10, IOFull: 5, Valid: true},
		OtherCPUUtilPct: 55.55, OwnIOMiBps: 12.34,
	}
	now := time.Unix(0, 0)
	for i := 0; i < 3; i++ {
		c.Observe(now.Add(time.Duration(i)*2*time.Second), sample)
	}
	report := BuildYieldReport(sample, c.Decision(), "delegated-cgroup", c.Yielding(), c.Reason())
	if !report.Yielding || report.Reason != YieldReasonCPUIO || report.Scope != "delegated-cgroup" || report.Attribution != "self-subtracted" {
		t.Fatalf("unexpected report: %+v", report)
	}
	if report.CPUPressure != 35 || report.IOPressure != 35 || report.OtherCPUUtilPct != 55.6 || report.OwnIOMiBps != 12.3 {
		t.Fatalf("unexpected numbers: %+v", report)
	}
	if !strings.Contains(report.Summary, "正在让出") || !strings.Contains(report.Summary, "CPU 压力 35%") || !strings.Contains(report.Summary, "磁盘 I/O 压力 35%") {
		t.Fatalf("summary must name both channels with numbers: %q", report.Summary)
	}
	if strings.Contains(report.Summary, "/") && strings.Contains(report.Summary, "proc") {
		t.Fatalf("summary must not leak paths: %q", report.Summary)
	}

	// Idle report when not yielding.
	idle := BuildYieldReport(sample, c.Decision(), "system", false, "")
	if idle.Yielding || idle.Reason != YieldReasonIdle || !strings.Contains(idle.Summary, "空闲") {
		t.Fatalf("idle report: %+v", idle)
	}
	// Invalid sample never claims yielding.
	invalid := BuildYieldReport(PressureSample{}, c.classify(PressureSample{}), "system", true, YieldReasonCPU)
	if invalid.Yielding || invalid.Reason != YieldReasonUnavailable || invalid.Attribution != "none" {
		t.Fatalf("invalid report: %+v", invalid)
	}
	// Off report (adaptive yield disabled / non-Linux).
	if off := yieldOffReport(YieldReasonDisabled, "disabled"); off.Yielding || off.Reason != YieldReasonDisabled {
		t.Fatalf("off report: %+v", off)
	}
}

func TestRateBucketDisabledAndBurst(t *testing.T) {
	now := time.Unix(0, 0)
	disabled := NewRateBucket(0, func() time.Time { return now })
	if disabled.Enabled() || disabled.Take(10<<20) != 0 {
		t.Fatal("zero rate must be disabled (326 default)")
	}
	bucket := NewRateBucket(24, func() time.Time { return now })
	if wait := bucket.Take(1 << 20); wait != 0 {
		t.Fatalf("burst must allow up to 2 MiB, got wait %v", wait)
	}
	if wait := bucket.Take(2 << 20); wait <= 0 {
		t.Fatal("exceeding burst must return a positive wait")
	}
	now = now.Add(10 * time.Second)
	if wait := bucket.Take(1 << 20); wait != 0 {
		t.Fatalf("tokens must refill over time, got wait %v", wait)
	}
}

func TestStubCapabilitiesNeverClaimApplied(t *testing.T) {
	p := DefaultPolicy()
	caps := StubCapabilities(p)
	for name, item := range map[string]CapabilityItem{
		"priority": caps.Priority, "nice": caps.Nice, "io": caps.IOPriority,
		"yield": caps.AdaptiveYield, "cpu": caps.CPU, "io_cap": caps.IO,
	} {
		if item.State == CapStateApplied {
			t.Fatalf("%s must not claim applied on unsupported platform: %+v", name, item)
		}
	}
	if caps.Summary == "" {
		t.Fatal("capabilities need a human summary")
	}
}

func TestNiceForPolicy(t *testing.T) {
	if niceForPolicy(DefaultPolicy()).String() != "19" {
		t.Fatal("low priority must request nice 19")
	}
	normal := DefaultPolicy()
	normal.Priority = "normal"
	if niceForPolicy(normal).String() != "0" {
		t.Fatal("normal priority must not lower nice")
	}
}
