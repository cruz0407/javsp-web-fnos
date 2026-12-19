package tasks

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// scanBenchFixture builds the 110-film fixture under b.TempDir().
func scanBenchFixture(b *testing.B) *scanFixture {
	b.Helper()
	base := b.TempDir()
	fx := buildScanFixture(b, filepath.Join(base, "media"), filepath.Join(base, "state"), 110)
	b.Cleanup(fx.Close)
	return fx
}

func scanBenchInspector(fx *scanFixture) *Inspector {
	return NewInspector(InspectorConfig{
		Config: scanFixtureConfig(), ExcludeActive: true,
		Media: fx.Media, Tasks: fx.Store,
	})
}

// BenchmarkScanDiscoverVideos — stage 1: recursive video discovery.
func BenchmarkScanDiscoverVideos(b *testing.B) {
	fx := scanBenchFixture(b)
	restore := installFSDelay(testStatDelay())
	defer restore()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		resetFSOpCounters()
		videos, err := DiscoverVideos(fx.Root, nil, 0)
		if err != nil {
			b.Fatal(err)
		}
		if len(videos) != len(fx.AllVideos) {
			b.Fatalf("discovered %d videos, want %d", len(videos), len(fx.AllVideos))
		}
	}
	b.StopTimer()
	c := readFSOpCounters()
	b.ReportMetric(float64(c.Total()), "fsops/op")
	b.ReportMetric(float64(c.Stat), "stat/op")
	b.ReportMetric(float64(c.EntryInfo), "entryinfo/op")
}

// BenchmarkScanGroupVideos — stage 2: multipart grouping (CPU only).
func BenchmarkScanGroupVideos(b *testing.B) {
	fx := scanBenchFixture(b)
	videos := fx.AllVideos
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		groups, ambiguous := GroupVideos(videos)
		if len(groups) == 0 || len(ambiguous) == 0 {
			b.Fatalf("groups=%d ambiguous=%d", len(groups), len(ambiguous))
		}
	}
}

// BenchmarkScanGuardGroups — stage 3: whole-batch review_guard pre-check.
func BenchmarkScanGuardGroups(b *testing.B) {
	fx := scanBenchFixture(b)
	groups, _ := GroupVideos(fx.AllVideos)
	restore := installFSDelay(testStatDelay())
	defer restore()
	ctx := context.Background()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		resetFSOpCounters()
		inspector := scanBenchInspector(fx)
		if err := inspector.GuardGroups(ctx, groups); err == nil {
			b.Fatal("expected review_guard veto for the fixture (review/deferred films)")
		}
	}
	b.StopTimer()
	c := readFSOpCounters()
	b.ReportMetric(float64(c.Total()), "fsops/op")
}

// BenchmarkScanClassifyGroup — stage 4a: one complete film (NFO read, image
// checks, preview, media index lookup).
func BenchmarkScanClassifyGroup(b *testing.B) {
	fx := scanBenchFixture(b)
	groups, _ := GroupVideos(fx.AllVideos)
	var one []string
	for _, group := range groups {
		if len(group) == 1 && strings.Contains(filepath.Base(group[0]), "MVA-000") {
			one = group
			break
		}
	}
	if one == nil {
		b.Fatal("fixture film MVA-000 not found")
	}
	restore := installFSDelay(testStatDelay())
	defer restore()
	ctx := context.Background()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		resetFSOpCounters()
		inspector := scanBenchInspector(fx)
		decision, err := inspector.ClassifyGroup(ctx, one, false, false)
		if err != nil {
			b.Fatal(err)
		}
		if DecisionState(decision) != "complete" {
			b.Fatalf("state=%s reason=%s", DecisionState(decision), DecisionReason(decision))
		}
	}
	b.StopTimer()
	c := readFSOpCounters()
	b.ReportMetric(float64(c.Total()), "fsops/op")
	b.ReportMetric(float64(c.Stat), "stat/op")
	b.ReportMetric(float64(c.ReadFile), "readfile/op")
	b.ReportMetric(float64(c.Open), "open/op")
}

// BenchmarkScanClassifyGroups — stage 4b: plan-mode classification of every
// group (cached=false, learn=false), as run by POST /api/tasks/plan.
func BenchmarkScanClassifyGroups(b *testing.B) {
	fx := scanBenchFixture(b)
	groups, _ := GroupVideos(fx.AllVideos)
	restore := installFSDelay(testStatDelay())
	defer restore()
	ctx := context.Background()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		resetFSOpCounters()
		inspector := scanBenchInspector(fx)
		for _, group := range groups {
			if _, err := inspector.ClassifyGroup(ctx, group, false, false); err != nil {
				b.Fatal(err)
			}
		}
	}
	b.StopTimer()
	c := readFSOpCounters()
	b.ReportMetric(float64(c.Total()), "fsops/op")
	b.ReportMetric(float64(c.Stat), "stat/op")
}

// BenchmarkScanClassifyGroupsCached — stage 4c: cached classification
// (learn=false) exercising directory signatures + media_index scan_cache reads.
func BenchmarkScanClassifyGroupsCached(b *testing.B) {
	fx := scanBenchFixture(b)
	groups, _ := GroupVideos(fx.AllVideos)
	restore := installFSDelay(testStatDelay())
	defer restore()
	ctx := context.Background()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		resetFSOpCounters()
		inspector := scanBenchInspector(fx)
		for _, group := range groups {
			if _, err := inspector.ClassifyGroup(ctx, group, true, false); err != nil {
				b.Fatal(err)
			}
		}
	}
	b.StopTimer()
	c := readFSOpCounters()
	b.ReportMetric(float64(c.Total()), "fsops/op")
}

// BenchmarkScanPrepareTasksPlan — end-to-end gap plan (SkipScraped, PlanOnly).
func BenchmarkScanPrepareTasksPlan(b *testing.B) {
	fx := scanBenchFixture(b)
	restore := installFSDelay(testStatDelay())
	defer restore()
	ctx := context.Background()
	opts := scanPlanOptions(fx)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		resetFSOpCounters()
		result, err := PrepareTasks(ctx, opts)
		if err != nil {
			b.Fatal(err)
		}
		if len(result.Decisions) < 100 {
			b.Fatalf("decisions=%d", len(result.Decisions))
		}
	}
	b.StopTimer()
	c := readFSOpCounters()
	b.ReportMetric(float64(c.Total()), "fsops/op")
}

// BenchmarkScanPrepareTasksForced — end-to-end forced scan (SkipScraped=false
// with no review guard), creating a scrape child per group.
func BenchmarkScanPrepareTasksForced(b *testing.B) {
	base := b.TempDir()
	fx := buildScanFixtureOpts(b, filepath.Join(base, "media"), filepath.Join(base, "state"),
		scanFixtureOptions{Ambiguous: false})
	b.Cleanup(fx.Close)
	restore := installFSDelay(testStatDelay())
	defer restore()
	ctx := context.Background()
	opts := scanPlanOptions(fx)
	opts.SkipScraped = false
	opts.PlanOnly = false
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		resetFSOpCounters()
		result, err := PrepareTasks(ctx, opts)
		if err != nil {
			b.Fatal(err)
		}
		if len(result.Prepared) < 100 {
			b.Fatalf("prepared=%d", len(result.Prepared))
		}
	}
	b.StopTimer()
	c := readFSOpCounters()
	b.ReportMetric(float64(c.Total()), "fsops/op")
}

// TestScanStageProfile prints a per-stage timing/call-count table for the
// 110-film fixture. Gated by JAVSP_SCAN_PROFILE=1 (each stage pays the full
// injected latency, so this is not part of the default go test run).
func TestScanStageProfile(t *testing.T) {
	if strings.TrimSpace(os.Getenv("JAVSP_SCAN_PROFILE")) == "" {
		t.Skip("set JAVSP_SCAN_PROFILE=1 to run the stage profile")
	}
	delay := testStatDelay()
	if delay == 0 {
		delay = 2 * time.Millisecond
	}
	base := t.TempDir()
	fx := buildScanFixture(t, filepath.Join(base, "media"), filepath.Join(base, "state"), 110)
	defer fx.Close()
	fxClean := buildScanFixtureOpts(t, filepath.Join(base, "media-clean"), filepath.Join(base, "state-clean"),
		scanFixtureOptions{Ambiguous: false})
	defer fxClean.Close()
	groups, _ := GroupVideos(fx.AllVideos)
	ctx := context.Background()

	type stage struct {
		name string
		run  func() error
	}
	stages := []stage{
		{"DiscoverVideos", func() error {
			resetFSOpCounters()
			videos, err := DiscoverVideos(fx.Root, nil, 0)
			if err != nil {
				return err
			}
			if len(videos) != len(fx.AllVideos) {
				return fmt.Errorf("videos=%d want %d", len(videos), len(fx.AllVideos))
			}
			return nil
		}},
		{"GroupVideos", func() error {
			resetFSOpCounters()
			_, _ = GroupVideos(fx.AllVideos)
			return nil
		}},
		{"GuardGroups", func() error {
			resetFSOpCounters()
			inspector := scanBenchInspector(fx)
			if err := inspector.GuardGroups(ctx, groups); err == nil {
				return fmt.Errorf("expected guard error")
			}
			return nil
		}},
		{"ClassifyGroup(one)", func() error {
			resetFSOpCounters()
			inspector := scanBenchInspector(fx)
			var one []string
			for _, group := range groups {
				if strings.Contains(filepath.Base(group[0]), "MVA-000") {
					one = group
					break
				}
			}
			_, err := inspector.ClassifyGroup(ctx, one, false, false)
			return err
		}},
		{"ClassifyGroups(plan)", func() error {
			resetFSOpCounters()
			inspector := scanBenchInspector(fx)
			for _, group := range groups {
				if _, err := inspector.ClassifyGroup(ctx, group, false, false); err != nil {
					return err
				}
			}
			return nil
		}},
		{"ClassifyGroups(cached)", func() error {
			resetFSOpCounters()
			inspector := scanBenchInspector(fx)
			for _, group := range groups {
				if _, err := inspector.ClassifyGroup(ctx, group, true, false); err != nil {
					return err
				}
			}
			return nil
		}},
		{"PrepareTasks(plan)", func() error {
			resetFSOpCounters()
			result, err := PrepareTasks(ctx, scanPlanOptions(fx))
			if err != nil {
				return err
			}
			if len(result.Decisions) < 100 {
				return fmt.Errorf("decisions=%d", len(result.Decisions))
			}
			return nil
		}},
		{"PrepareTasks(forced)", func() error {
			resetFSOpCounters()
			opts := scanPlanOptions(fxClean)
			opts.SkipScraped = false
			opts.PlanOnly = false
			result, err := PrepareTasks(ctx, opts)
			if err != nil {
				return err
			}
			if len(result.Prepared) < 100 {
				return fmt.Errorf("prepared=%d", len(result.Prepared))
			}
			return nil
		}},
	}
	t.Logf("stage\tms\tfsops\tstat\treaddir\tentryinfo\treadfile\topen\taccess")
	for _, item := range stages {
		restore := installFSDelay(delay)
		started := time.Now()
		err := item.run()
		elapsed := time.Since(started)
		c := readFSOpCounters()
		restore()
		if err != nil {
			t.Fatalf("%s: %v", item.name, err)
		}
		t.Logf("%s\t%.1f\t%d\t%d\t%d\t%d\t%d\t%d\t%d", item.name,
			float64(elapsed.Microseconds())/1000.0, c.Total(), c.Stat, c.ReadDir,
			c.EntryInfo, c.ReadFile, c.Open, c.Access)
	}
}
