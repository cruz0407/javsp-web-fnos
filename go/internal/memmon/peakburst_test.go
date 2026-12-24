package memmon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// peakFixture builds a fake cgroup v2 tree with an explicit memory.peak
// high-water mark so peak-triggered bursts are deterministic in tests.
func peakFixture(t *testing.T, fileValue, peakValue int) (*Collector, string, string) {
	t.Helper()
	root := t.TempDir()
	cgroupRoot := filepath.Join(root, "cgroup")
	procRoot := filepath.Join(root, "proc")
	writePeakCgroup(t, cgroupRoot, fileValue, peakValue)
	writeTestFile(t, filepath.Join(cgroupRoot, "cgroup.procs"), "501\n")
	writeTestFile(t, filepath.Join(procRoot, "501", "status"), "Name:\tjavsp-go\nVmRSS:\t2048 kB\n")
	return &Collector{
		CgroupRoot: cgroupRoot, ProcRoot: procRoot, SelfPID: 501,
		PlatformOS: "linux", PlatformArch: "amd64",
	}, root, cgroupRoot
}

func writePeakCgroup(t *testing.T, cgroupRoot string, fileValue, peakValue int) {
	t.Helper()
	writeTestFile(t, filepath.Join(cgroupRoot, "memory.stat"),
		fmt.Sprintf("file %d\nanon 2000\nkernel 300\n", fileValue))
	writeTestFile(t, filepath.Join(cgroupRoot, "memory.current"),
		fmt.Sprintf("%d\n", fileValue+2300))
	writeTestFile(t, filepath.Join(cgroupRoot, "memory.peak"), fmt.Sprintf("%d\n", peakValue))
}

func peakTestMonitor(t *testing.T, dir string, collector *Collector, cooldown time.Duration, stable int) *Monitor {
	t.Helper()
	return New(Config{
		DataDir: dir, Enabled: true, Interval: time.Second,
		// File growth threshold is unreachable in these fixtures so only the
		// peak trigger can fire.
		BurstThresholdBytes:     50 << 20,
		BurstPeakThresholdBytes: 1024,
		BurstInterval:           10 * time.Millisecond,
		BurstMaxDuration:        time.Second,
		BurstStableSamples:      stable,
		BurstScanInterval:       10 * time.Millisecond,
		BurstCooldown:           cooldown,
		Collector:               collector, Logf: func(string, ...any) {},
	})
}

func sampleNow(t *testing.T, monitor *Monitor) Sample {
	t.Helper()
	status, err := monitor.SampleNow()
	if err != nil {
		t.Fatalf("SampleNow: %v", err)
	}
	var sample Sample
	if err := json.Unmarshal(status.LastSample, &sample); err != nil {
		t.Fatalf("last_sample not JSON: %v", err)
	}
	return sample
}

func opsEvents(t *testing.T, path string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimRight(string(data), "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if len(line) > MaxLineBytes {
			t.Fatalf("operation line exceeds cap: %d > %d", len(line), MaxLineBytes)
		}
		var item map[string]any
		if err := json.Unmarshal([]byte(line), &item); err != nil {
			t.Fatalf("invalid operation JSONL %q: %v", line, err)
		}
		out = append(out, item)
	}
	return out
}

func eventsOfType(events []map[string]any, kind string) []map[string]any {
	var out []map[string]any
	for _, item := range events {
		if item["type"] == kind {
			out = append(out, item)
		}
	}
	return out
}

func numField(t *testing.T, item map[string]any, key string) float64 {
	t.Helper()
	value, ok := item[key].(float64)
	if !ok {
		t.Fatalf("field %q missing or not numeric in %v", key, item)
	}
	return value
}

func TestPeakRiseTriggersBurstWhenFileDoesNotGrow(t *testing.T) {
	dir := t.TempDir()
	collector, _, cgroupRoot := peakFixture(t, 1000, 1000)
	monitor := peakTestMonitor(t, dir, collector, time.Second, 2)
	defer monitor.Close()

	baseline := sampleNow(t, monitor) // baseline: peak 1000, no trigger
	if baseline.Burst != nil {
		t.Fatalf("first sample must only establish the peak baseline: %+v", baseline.Burst)
	}
	if baseline.Cgroup.Peak == nil || *baseline.Cgroup.Peak != 1000 {
		t.Fatalf("baseline peak = %v, want 1000", baseline.Cgroup.Peak)
	}

	// file stays flat at 1000 (far below the 50 MiB file threshold) while the
	// kernel high-water mark jumps to 5096 bytes.
	writePeakCgroup(t, cgroupRoot, 1000, 5096)
	sample := sampleNow(t, monitor)
	if sample.Burst == nil || sample.Burst.Phase != "trigger" {
		t.Fatalf("peak rise must trigger a burst: %+v", sample.Burst)
	}
	if sample.Burst.Trigger != "peak_growth" {
		t.Fatalf("trigger = %q, want peak_growth", sample.Burst.Trigger)
	}
	if sample.Burst.PeakBeforeBytes != 1000 || sample.Burst.PeakAfterBytes != 5096 || sample.Burst.PeakDeltaBytes != 4096 {
		t.Fatalf("peak fields = %+v", sample.Burst)
	}
	if sample.Burst.DeltaBytes != 0 {
		t.Fatalf("file delta = %d, want 0 (file did not grow)", sample.Burst.DeltaBytes)
	}

	events := eventsOfType(opsEvents(t, filepath.Join(dir, OpsFileName)), "mem_burst_start")
	if len(events) != 1 {
		t.Fatalf("mem_burst_start events = %d, want 1: %v", len(events), events)
	}
	event := events[0]
	if event["trigger"] != "peak_growth" || event["mode"] != "burst" {
		t.Fatalf("trigger event = %v", event)
	}
	if numField(t, event, "peak_before_bytes") != 1000 ||
		numField(t, event, "peak_after_bytes") != 5096 ||
		numField(t, event, "peak_delta_bytes") != 4096 {
		t.Fatalf("trigger peak fields = %v", event)
	}
	// The trigger event carries no filesystem path.
	raw, _ := json.Marshal(event)
	if strings.Contains(string(raw), dir) || strings.Contains(string(raw), cgroupRoot) {
		t.Fatalf("trigger event leaked a path: %s", raw)
	}
}

func TestPeakPlateauDoesNotRetriggerAndBurstEnds(t *testing.T) {
	dir := t.TempDir()
	collector, _, cgroupRoot := peakFixture(t, 1000, 1000)
	monitor := peakTestMonitor(t, dir, collector, 0, 2)
	defer monitor.Close()

	sampleNow(t, monitor) // baseline peak 1000
	writePeakCgroup(t, cgroupRoot, 1000, 5096)
	if sampleNow(t, monitor).Burst == nil {
		t.Fatal("expected a peak-triggered burst")
	}

	// Same peak (plateau) for the following samples: the burst ends after two
	// stable samples and never re-triggers on the same plateau.
	var ended int
	for i := 0; i < 6; i++ {
		sample := sampleNow(t, monitor)
		if sample.Burst != nil && sample.Burst.Phase == "ended" {
			ended++
		}
	}
	if ended != 1 {
		t.Fatalf("burst ended samples = %d, want 1", ended)
	}
	events := opsEvents(t, filepath.Join(dir, OpsFileName))
	starts := eventsOfType(events, "mem_burst_start")
	ends := eventsOfType(events, "mem_burst_end")
	if len(starts) != 1 {
		t.Fatalf("mem_burst_start events = %d, want 1 (plateau must not retrigger)", len(starts))
	}
	if len(ends) != 1 || ends[0]["reason"] != "stable" {
		t.Fatalf("mem_burst_end events = %v", ends)
	}
	if numField(t, ends[0], "peak_before_bytes") != 1000 || numField(t, ends[0], "peak_after_bytes") != 5096 {
		t.Fatalf("end peak fields = %v", ends[0])
	}
	if monitor.burstActive() {
		t.Fatal("burst still active after it ended")
	}
}

func TestPeakRiseDuringActiveBurstMergesAndResetsStable(t *testing.T) {
	dir := t.TempDir()
	collector, _, cgroupRoot := peakFixture(t, 1000, 1000)
	monitor := peakTestMonitor(t, dir, collector, 0, 2)
	defer monitor.Close()

	sampleNow(t, monitor) // baseline peak 1000
	writePeakCgroup(t, cgroupRoot, 1000, 5096)
	if s := sampleNow(t, monitor); s.Burst == nil || s.Burst.Phase != "trigger" {
		t.Fatalf("expected trigger, got %+v", s.Burst)
	}
	// One stable sample (peak unchanged) would count towards ending.
	if s := sampleNow(t, monitor); s.Burst == nil || s.Burst.Phase != "active" {
		t.Fatalf("expected active burst, got %+v", s.Burst)
	}
	// Peak rises again inside the burst: merge instead of a second burst.
	writePeakCgroup(t, cgroupRoot, 1000, 9192)
	sample := sampleNow(t, monitor)
	if sample.Burst == nil || sample.Burst.Phase != "active" {
		t.Fatalf("merge sample = %+v", sample.Burst)
	}
	if sample.Burst.Samples != 3 || sample.Burst.Merges != 1 || sample.Burst.StableSamples != 0 {
		t.Fatalf("burst after merge = %+v", sample.Burst)
	}
	if sample.Burst.PeakAfterBytes != 9192 {
		t.Fatalf("peak after merge = %d, want 9192", sample.Burst.PeakAfterBytes)
	}
	events := opsEvents(t, filepath.Join(dir, OpsFileName))
	if len(eventsOfType(events, "mem_burst_start")) != 1 {
		t.Fatal("a second burst must not start while one is active")
	}
	merges := eventsOfType(events, "mem_burst_merge")
	if len(merges) != 1 {
		t.Fatalf("mem_burst_merge events = %d, want 1", len(merges))
	}
	if numField(t, merges[0], "peak_before_bytes") != 5096 || numField(t, merges[0], "peak_after_bytes") != 9192 ||
		numField(t, merges[0], "peak_delta_bytes") != 4096 {
		t.Fatalf("merge event = %v", merges[0])
	}
	// The burst is still bounded: plateau samples end it again.
	for i := 0; i < 4; i++ {
		sampleNow(t, monitor)
	}
	if monitor.burstActive() {
		t.Fatal("burst must still end on a stable plateau")
	}
	ends := eventsOfType(opsEvents(t, filepath.Join(dir, OpsFileName)), "mem_burst_end")
	if len(ends) != 1 {
		t.Fatalf("mem_burst_end events = %d, want 1", len(ends))
	}
	if numField(t, ends[0], "peak_after_bytes") != 9192 || numField(t, ends[0], "merges") != 1 {
		t.Fatalf("end event = %v", ends[0])
	}
}

func TestPeakTriggerRespectsCooldownAfterBurstEnds(t *testing.T) {
	dir := t.TempDir()
	collector, _, cgroupRoot := peakFixture(t, 1000, 1000)
	monitor := peakTestMonitor(t, dir, collector, 60*time.Millisecond, 1)
	defer monitor.Close()

	sampleNow(t, monitor) // baseline
	writePeakCgroup(t, cgroupRoot, 1000, 5096)
	if s := sampleNow(t, monitor); s.Burst == nil || s.Burst.Phase != "trigger" {
		t.Fatalf("expected trigger, got %+v", s.Burst)
	}
	// One plateau sample ends the burst (stable samples = 1).
	if s := sampleNow(t, monitor); s.Burst == nil || s.Burst.Phase != "ended" {
		t.Fatalf("expected ended burst, got %+v", s.Burst)
	}
	// A fresh high inside the cooldown is recorded but suppressed.
	writePeakCgroup(t, cgroupRoot, 1000, 9192)
	suppressed := sampleNow(t, monitor)
	if suppressed.Burst == nil || suppressed.Burst.Phase != "suppressed" || suppressed.Burst.EndReason != "cooldown" {
		t.Fatalf("expected suppressed burst, got %+v", suppressed.Burst)
	}
	events := opsEvents(t, filepath.Join(dir, OpsFileName))
	if len(eventsOfType(events, "mem_burst_start")) != 1 {
		t.Fatal("cooldown must not start a second burst")
	}
	supp := eventsOfType(events, "mem_burst_suppressed")
	if len(supp) != 1 || supp[0]["reason"] != "cooldown" || supp[0]["trigger"] != "peak_growth" {
		t.Fatalf("mem_burst_suppressed events = %v", supp)
	}
	if numField(t, supp[0], "peak_delta_bytes") != 4096 {
		t.Fatalf("suppressed event = %v", supp[0])
	}

	// After the cooldown another high triggers a new burst.
	time.Sleep(90 * time.Millisecond)
	writePeakCgroup(t, cgroupRoot, 1000, 13288)
	next := sampleNow(t, monitor)
	if next.Burst == nil || next.Burst.Phase != "trigger" || next.Burst.Trigger != "peak_growth" {
		t.Fatalf("expected new trigger after cooldown, got %+v", next.Burst)
	}
	events = opsEvents(t, filepath.Join(dir, OpsFileName))
	if len(eventsOfType(events, "mem_burst_start")) != 2 {
		t.Fatalf("mem_burst_start events = %d, want 2", len(eventsOfType(events, "mem_burst_start")))
	}
}

func TestPeakBurstDisabledProducesNoEvents(t *testing.T) {
	dir := t.TempDir()
	collector, _, cgroupRoot := peakFixture(t, 1000, 1000)
	monitor := peakTestMonitor(t, dir, collector, 0, 2)
	monitor.cfg.DisableBurst = true
	defer monitor.Close()

	sampleNow(t, monitor)
	writePeakCgroup(t, cgroupRoot, 1000, 5096)
	sample := sampleNow(t, monitor)
	if sample.Burst != nil {
		t.Fatalf("disabled burst mode produced %+v", sample.Burst)
	}
	if events := opsEvents(t, filepath.Join(dir, OpsFileName)); len(events) != 0 {
		t.Fatalf("disabled burst mode wrote operations: %v", events)
	}
}

func TestPeakBurstEventsSurviveConcurrentSamplingAndClear(t *testing.T) {
	dir := t.TempDir()
	collector, _, cgroupRoot := peakFixture(t, 1000, 1000)
	monitor := peakTestMonitor(t, dir, collector, 0, 3)
	defer monitor.Close()
	sampleNow(t, monitor)

	var wg sync.WaitGroup
	for worker := 0; worker < 6; worker++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 8; i++ {
				writePeakCgroup(t, cgroupRoot, 1000, 5096+id*100+i)
				_, _ = monitor.SampleNow()
				monitor.RecordOperation("preview_start", map[string]any{
					"task_id": "task-peak", "status": "running", "peak_before_bytes": uint64(1000),
				})
			}
		}(worker)
	}
	wg.Wait()

	opsPath := filepath.Join(dir, OpsFileName)
	events := opsEvents(t, opsPath)
	if len(events) == 0 {
		t.Fatal("concurrent sampling produced no operation events")
	}
	info, err := os.Stat(opsPath)
	if err != nil {
		t.Fatalf("stat ops log: %v", err)
	}
	if info.Size() > MaxTotalBytes {
		t.Fatalf("ops log grew past cap: %d > %d", info.Size(), MaxTotalBytes)
	}
	for _, event := range events {
		if strings.Contains(fmt.Sprint(event), dir) {
			t.Fatalf("operation event leaked data dir: %v", event)
		}
	}
	// Clearing the operation log removes only the monitor log family.
	result, err := monitor.ClearLogs("operations")
	if err != nil {
		t.Fatalf("ClearLogs: %v", err)
	}
	if result.RemovedFiles == 0 || result.OpsHistory.FileExists {
		t.Fatalf("clear result = %+v", result)
	}
	if _, err := os.Stat(opsPath); !os.IsNotExist(err) {
		t.Fatalf("ops log still present after clear: %v", err)
	}
}
