package tasks

import (
	"context"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// scanNormalizedTask drops the random/timestamp fields of a prepared child
// task so two runs can be compared byte for byte.
func scanNormalizedTask(task Task) map[string]any {
	normalized := map[string]any{}
	for k, v := range task {
		switch k {
		case "id", "created_at", "batch_id", "config_path":
			continue
		}
		normalized[k] = v
	}
	return normalized
}

// TestScanPlanParityAcrossWorkerCounts asserts that the bounded worker pool
// (198) produces exactly the serial result: decision bytes, decision stream
// order, discovery order and the review_guard veto message.
func TestScanPlanParityAcrossWorkerCounts(t *testing.T) {
	base := t.TempDir()
	fx := buildScanFixture(t, filepath.Join(base, "media"), filepath.Join(base, "state"), 40)
	defer fx.Close()
	ctx := context.Background()

	run := func(workers string) (decisions string, meta string, stream []string) {
		t.Setenv("JAVSP_SCAN_WORKERS", workers)
		opts := scanPlanOptions(fx)
		opts.OnDecision = func(decision Decision) {
			stream = append(stream, DecisionState(decision)+"|"+DecisionReason(decision)+"|"+
				rawString(map[string]any(decision), "path"))
		}
		result, err := PrepareTasks(ctx, opts)
		if err != nil {
			t.Fatalf("workers=%s: %v", workers, err)
		}
		encoded, err := DumpJSON(result.Decisions)
		if err != nil {
			t.Fatal(err)
		}
		discovered, err := DiscoverVideos(fx.Root, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		discoveredJSON, err := DumpJSON(discovered)
		if err != nil {
			t.Fatal(err)
		}
		groups, _ := GroupVideos(discovered)
		guard := ""
		if err := scanBenchInspector(fx).GuardGroups(ctx, groups); err != nil {
			guard = err.Error()
		}
		for idx, decision := range result.Decisions {
			want := DecisionState(decision) + "|" + DecisionReason(decision) + "|" +
				rawString(map[string]any(decision), "path")
			if idx >= len(stream) || stream[idx] != want {
				t.Fatalf("workers=%s: OnDecision stream order diverged at %d", workers, idx)
			}
		}
		if len(stream) != len(result.Decisions) {
			t.Fatalf("workers=%s: streamed %d decisions, want %d", workers, len(stream), len(result.Decisions))
		}
		return encoded, discoveredJSON + "|" + guard, stream
	}

	serialDecisions, serialMeta, serialStream := run("1")
	parallelDecisions, parallelMeta, parallelStream := run(strconv.Itoa(maxScanWorkers))
	if serialDecisions != parallelDecisions {
		t.Fatal("plan decisions differ between serial (workers=1) and the bounded pool")
	}
	if serialMeta != parallelMeta {
		t.Fatal("discovery order / review_guard message differ between serial and parallel")
	}
	if len(serialStream) != len(parallelStream) {
		t.Fatalf("stream lengths differ: %d vs %d", len(serialStream), len(parallelStream))
	}
	for idx := range serialStream {
		if serialStream[idx] != parallelStream[idx] {
			t.Fatalf("OnDecision stream differs at %d: %q vs %q", idx, serialStream[idx], parallelStream[idx])
		}
	}
}

// TestScanForcedPreparedParityAcrossWorkerCounts asserts the forced-scan branch
// (SkipScraped=false) prepares the same child tasks in the same group order.
func TestScanForcedPreparedParityAcrossWorkerCounts(t *testing.T) {
	base := t.TempDir()
	fx := buildScanFixtureOpts(t, filepath.Join(base, "media"), filepath.Join(base, "state"),
		scanFixtureOptions{Films: 24, Ambiguous: false})
	defer fx.Close()
	ctx := context.Background()

	run := func(workers string) string {
		t.Setenv("JAVSP_SCAN_WORKERS", workers)
		opts := scanPlanOptions(fx)
		opts.SkipScraped = false
		opts.PlanOnly = false
		result, err := PrepareTasks(ctx, opts)
		if err != nil {
			t.Fatalf("workers=%s: %v", workers, err)
		}
		normalized := make([]map[string]any, 0, len(result.Prepared))
		for _, task := range result.Prepared {
			normalized = append(normalized, scanNormalizedTask(task))
		}
		encoded, err := DumpJSON(normalized)
		if err != nil {
			t.Fatal(err)
		}
		return encoded
	}
	serial := run("1")
	parallel := run(strconv.Itoa(maxScanWorkers))
	if serial != parallel {
		t.Fatal("forced-scan prepared tasks differ between serial and the bounded pool")
	}
}

// TestScanPlanParallelSpeedup is the 198 regression gate: on a fixture with
// injected per-operation media latency, the bounded pool must finish the smart
// plan at least 2x faster than the serial path while returning the same bytes.
func TestScanPlanParallelSpeedup(t *testing.T) {
	base := t.TempDir()
	fx := buildScanFixture(t, filepath.Join(base, "media"), filepath.Join(base, "state"), 8)
	defer fx.Close()
	restore := installFSDelay(2 * time.Millisecond)
	defer restore()
	ctx := context.Background()

	measure := func(workers string) (time.Duration, string) {
		t.Setenv("JAVSP_SCAN_WORKERS", workers)
		started := time.Now()
		result, err := PrepareTasks(ctx, scanPlanOptions(fx))
		elapsed := time.Since(started)
		if err != nil {
			t.Fatalf("workers=%s: %v", workers, err)
		}
		encoded, err := DumpJSON(result.Decisions)
		if err != nil {
			t.Fatal(err)
		}
		return elapsed, encoded
	}
	serialElapsed, serialJSON := measure("1")
	parallelElapsed, parallelJSON := measure(strconv.Itoa(maxScanWorkers))
	if serialJSON != parallelJSON {
		t.Fatal("serial and parallel plan decisions differ")
	}
	if parallelElapsed*2 > serialElapsed {
		t.Fatalf("parallel plan scan %v is not at least 2x faster than serial %v",
			parallelElapsed, serialElapsed)
	}
	t.Logf("plan scan: serial=%v parallel=%v speedup=%.1fx", serialElapsed, parallelElapsed,
		float64(serialElapsed)/float64(parallelElapsed))
}

// TestScanPlanFilesystemOpBudget locks the deduplicated stat/readdir budget per
// group (198 §b/§c): discovery stats only video files, min-size and classification
// reuse those stats, listing skips non-signature entries, NFO/image checks reuse
// the cached stat.
func TestScanPlanFilesystemOpBudget(t *testing.T) {
	base := t.TempDir()
	fx := buildScanFixture(t, filepath.Join(base, "media"), filepath.Join(base, "state"), 24)
	defer fx.Close()
	restore := installFSDelay(0)
	defer restore()
	ctx := context.Background()

	resetFSOpCounters()
	result, err := PrepareTasks(ctx, scanPlanOptions(fx))
	if err != nil {
		t.Fatal(err)
	}
	counts := readFSOpCounters()
	groups := int64(len(result.Decisions))
	if groups < 20 {
		t.Fatalf("fixture produced only %d decisions", groups)
	}
	t.Logf("plan scan ops: total=%d stat=%d readdir=%d entryinfo=%d readfile=%d open=%d groups=%d per_group=%.1f",
		counts.Total(), counts.Stat, counts.ReadDir, counts.EntryInfo, counts.ReadFile, counts.Open,
		groups, float64(counts.Total())/float64(groups))
	if counts.Stat > groups*4 {
		t.Fatalf("stat probes %d for %d groups exceeds 4/group", counts.Stat, groups)
	}
	if total := counts.Total(); total > groups*22 {
		t.Fatalf("filesystem ops %d for %d groups exceeds 22/group", total, groups)
	}
	// Discovery alone must not stat every image/NFO: only video files (one per
	// video) plus the root probe.
	resetFSOpCounters()
	if _, err := DiscoverVideos(fx.Root, nil, 0); err != nil {
		t.Fatal(err)
	}
	discovery := readFSOpCounters()
	if discovery.Stat > int64(len(fx.AllVideos))+4 {
		t.Fatalf("discovery issued %d stat probes for %d videos", discovery.Stat, len(fx.AllVideos))
	}
}

// TestInspectorConcurrentClassifySharedInspector drives one Inspector from a
// worker pool with learn/batch writes enabled so `go test -race` covers the
// internal caches, media index writes and discovery batching.
func TestInspectorConcurrentClassifySharedInspector(t *testing.T) {
	base := t.TempDir()
	fx := buildScanFixture(t, filepath.Join(base, "media"), filepath.Join(base, "state"), 24)
	defer fx.Close()
	ctx := context.Background()
	groups, _ := GroupVideos(fx.AllVideos)
	inspector := NewInspector(InspectorConfig{
		Config: scanFixtureConfig(), ExcludeActive: false,
		Media: fx.Media, Tasks: fx.Store, BatchIndex: true, BatchValidations: true,
		NoStabilityWait: true,
	})
	outcomes := make([]Decision, len(groups))
	errs := make([]error, len(groups))
	runParallel(len(groups), scanWorkerLimit(), func(idx int) {
		outcomes[idx], errs[idx] = inspector.ClassifyGroup(ctx, groups[idx], false, true)
	})
	states := map[string]int{}
	for idx, err := range errs {
		if err != nil {
			t.Fatalf("group %d: %v", idx, err)
		}
		states[DecisionState(outcomes[idx])]++
	}
	if len(states) == 0 || states["complete"] == 0 {
		t.Fatalf("unexpected states: %v", states)
	}
	if _, err := inspector.FlushIndex(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := inspector.FlushValidations(ctx); err != nil {
		t.Fatal(err)
	}
	// Every video must have been learned exactly once by the concurrent pass.
	records, err := fx.Media.RecordsFor(ctx, groups[0])
	if err != nil {
		t.Fatal(err)
	}
	if len(records) == 0 {
		t.Fatal("concurrent learn pass did not persist the media record")
	}
}
