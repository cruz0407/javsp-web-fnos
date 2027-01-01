package videorepair

import (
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
	busy := PressureSample{CPUAvg10: 40, IOAvg10: 20, Valid: true}
	for i := 0; i < 2; i++ {
		if y.Observe(now.Add(time.Duration(i)*2*time.Second), busy) {
			t.Fatal("must not yield before 3 consecutive busy samples")
		}
	}
	if !y.Observe(now.Add(4*time.Second), busy) {
		t.Fatal("must enter yielding after 3 consecutive busy samples")
	}
	wait, run := y.NextYieldPulse()
	if wait <= 0 || wait > 250*time.Millisecond {
		t.Fatalf("yield wait must be bounded to 250ms, got %v", wait)
	}
	if run < 250*time.Millisecond {
		t.Fatalf("must leave at least 250ms runnable per second, got %v", run)
	}
	busyHigh := PressureSample{CPUAvg10: 80, IOAvg10: 50, Valid: true}
	for i := 0; i < 10; i++ {
		if !y.Observe(now.Add(time.Duration(5+i)*2*time.Second), busyHigh) {
			t.Fatal("sustained contention must not exit yielding (anti-starvation is time-based, not exit)")
		}
	}
	calm := PressureSample{CPUAvg10: 2, IOAvg10: 1, Valid: true}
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
