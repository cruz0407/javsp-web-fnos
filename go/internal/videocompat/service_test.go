package videocompat

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func waitScan(t *testing.T, svc *Service) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !svc.ScanStatus().Running {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("scan did not finish")
}

func TestServiceSnapshotPersistenceAndNoPathLeak(t *testing.T) {
	media := t.TempDir()
	data := t.TempDir()
	risky := writeFixture(t, media, "risky.mp4", fixtureSpec{
		codec: "h264", profile: 100, maxReorder: 2, restriction: true, ctts: false,
		slices: []string{"I", "P", "B"},
	})
	safe := writeFixture(t, media, "safe.mp4", fixtureSpec{
		codec: "h264", profile: 100, maxReorder: 2, restriction: true, ctts: true,
		slices: []string{"I", "P", "B"},
	})
	missingOnly := writeFixture(t, media, "missing-no-b.mp4", fixtureSpec{
		codec: "h264", profile: 100, maxReorder: 0, restriction: true, ctts: false,
		slices: []string{"I", "P", "P"},
	})
	nonMP4 := filepath.Join(media, "other.mkv")
	if err := os.WriteFile(nonMP4, []byte("not mp4"), 0o644); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(media, "gone.mp4")

	targets := []Target{
		{Path: risky, FilmIDs: []string{"film-risky"}, Title: "风险影片", DVDID: "DEMO-001"},
		{Path: safe, FilmIDs: []string{"film-safe"}, Title: "正常影片", DVDID: "DEMO-002"},
		{Path: missingOnly, FilmIDs: []string{"film-missing-only"}, Title: "仅缺 ctts", DVDID: "DEMO-003"},
		{Path: nonMP4, FilmIDs: []string{"film-mkv"}, Title: "其他容器", DVDID: "DEMO-004"},
		{Path: missing, FilmIDs: []string{"film-gone"}, Title: "路径不存在", DVDID: "DEMO-005"},
	}
	revision := "r1"
	src := Source{
		Revision: func() string { return revision },
		Targets:  func(context.Context) ([]Target, error) { return targets, nil },
	}
	svc := New(data)
	defer svc.Close()
	if !svc.EnsureScan(src, false) {
		t.Fatal("first EnsureScan must start a scan")
	}
	waitScan(t, svc)
	if svc.EnsureScan(src, false) {
		t.Fatal("unchanged revision must not start another scan")
	}

	snap := svc.Snapshot(false, "")
	if snap.Summary.Total != 5 || snap.Summary.Risky != 1 || snap.Summary.MissingCttsOnly != 1 ||
		snap.Summary.MissingPaths != 1 || snap.Summary.Unsupported != 1 || snap.Summary.Safe != 2 {
		t.Fatalf("summary = %+v", snap.Summary)
	}
	if snap.Scan.Total != 5 || snap.Scan.Checked != 5 || snap.Scan.Risky != 1 || snap.Scan.Missing != 1 {
		t.Fatalf("scan status = %+v", snap.Scan)
	}
	if len(snap.Items) != 5 {
		t.Fatalf("items = %d", len(snap.Items))
	}
	if !snap.Items[0].Risk || snap.Items[0].FilmID != "film-risky" || snap.Items[0].RiskLabel == "" {
		t.Fatalf("risky item sorted first = %+v", snap.Items[0])
	}
	for _, item := range snap.Items {
		if item.Path != "" || item.FileName != "" {
			t.Fatalf("non-admin item leaked path: %+v", item)
		}
	}
	admin := svc.Snapshot(true, "")
	foundPath := false
	for _, item := range admin.Items {
		if item.FilmID == "film-risky" {
			foundPath = item.Path == risky && item.FileName == "risky.mp4"
		}
	}
	if !foundPath {
		t.Fatal("admin snapshot must include the filesystem path")
	}
	filtered := svc.Snapshot(false, "film-risky")
	if len(filtered.Items) != 1 || filtered.Items[0].FilmID != "film-risky" {
		t.Fatalf("film filter = %+v", filtered.Items)
	}
	if filtered.Summary.Total != 5 {
		t.Fatalf("filtered summary must stay global = %+v", filtered.Summary)
	}

	// The persisted cache must serve a fresh process without rescanning.
	if _, err := os.Stat(svc.CachePath()); err != nil {
		t.Fatalf("cache file missing: %v", err)
	}
	var analyzeCalls int32
	reloaded := New(data)
	defer reloaded.Close()
	reloaded.analyze = func(path string) Result { atomic.AddInt32(&analyzeCalls, 1); return Analyze(path) }
	before := reloaded.Snapshot(false, "")
	if before.Summary.Risky != 1 || len(before.Items) != 5 {
		t.Fatalf("reloaded cache snapshot = %+v", before.Summary)
	}
	if !reloaded.EnsureScan(src, false) {
		t.Fatal("fresh process should run an incremental scan to revalidate cached files")
	}
	waitScan(t, reloaded)
	if got := atomic.LoadInt32(&analyzeCalls); got != 0 {
		t.Fatalf("unchanged cached files should be reused by mtime+size, analyze calls=%d", got)
	}
	if status := reloaded.ScanStatus(); status.Reused != 4 || status.Scanned != 1 {
		// All four existing paths with matching stat (3 MP4 + 1 non-MP4)
		// are reused without reopening; only the missing path is re-stat'ed.
		t.Fatalf("reused scan status = %+v", status)
	}
}

func TestServiceInvalidatesBySizeMtimeAndForce(t *testing.T) {
	media := t.TempDir()
	data := t.TempDir()
	path := writeFixture(t, media, "video.mp4", fixtureSpec{
		codec: "h264", profile: 100, maxReorder: 2, restriction: true, ctts: false,
		slices: []string{"I", "P", "B"},
	})
	revision := "r1"
	src := Source{
		Revision: func() string { return revision },
		Targets: func(context.Context) ([]Target, error) {
			return []Target{{Path: path, FilmIDs: []string{"film-1"}, Title: "影片"}}, nil
		},
	}
	svc := New(data)
	defer svc.Close()
	var calls int32
	svc.analyze = func(p string) Result { atomic.AddInt32(&calls, 1); return Analyze(p) }
	if !svc.EnsureScan(src, false) {
		t.Fatal("initial scan did not start")
	}
	waitScan(t, svc)
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("initial analyze calls=%d", got)
	}
	if snap := svc.Snapshot(false, ""); snap.Summary.Risky != 1 {
		t.Fatalf("expected risky before repair: %+v", snap.Summary)
	}

	// Rewrite with a safe fixture (ctts present) and bump the catalog
	// revision: size/mtime invalidation must re-analyze only the changed file.
	original, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	safeBytes := buildMP4(t, fixtureSpec{
		codec: "h264", profile: 100, maxReorder: 2, restriction: true, ctts: true,
		slices: []string{"I", "P", "B"},
	})
	if err := os.WriteFile(path, safeBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	newTime := original.ModTime().Add(2 * time.Second)
	if err := os.Chtimes(path, newTime, newTime); err != nil {
		t.Fatal(err)
	}
	revision = "r2"
	if !svc.EnsureScan(src, false) {
		t.Fatal("revision change should start a scan")
	}
	waitScan(t, svc)
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("changed file should be re-analyzed once, calls=%d", got)
	}
	if snap := svc.Snapshot(false, ""); snap.Summary.Risky != 0 || snap.Summary.Safe != 1 {
		t.Fatalf("after repair summary = %+v", snap.Summary)
	}

	// Force rescan re-analyzes even when stat is unchanged.
	if !svc.EnsureScan(src, true) {
		t.Fatal("force rescan should start")
	}
	waitScan(t, svc)
	if got := atomic.LoadInt32(&calls); got != 3 {
		t.Fatalf("force rescan calls=%d", got)
	}
	// Same revision without force is skipped.
	if svc.EnsureScan(src, false) {
		t.Fatal("unchanged revision must be skipped")
	}
}

func TestServiceSingleFlightAndClose(t *testing.T) {
	media := t.TempDir()
	path := writeFixture(t, media, "v.mp4", fixtureSpec{
		codec: "h264", profile: 100, maxReorder: 2, restriction: true, ctts: false,
		slices: []string{"I", "P", "B"},
	})
	block := make(chan struct{})
	started := make(chan struct{}, 1)
	src := Source{
		Revision: func() string { return "r1" },
		Targets: func(ctx context.Context) ([]Target, error) {
			select {
			case started <- struct{}{}:
			default:
			}
			select {
			case <-block:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return []Target{{Path: path, FilmIDs: []string{"film-1"}}}, nil
		},
	}
	svc := New(t.TempDir())
	if !svc.EnsureScan(src, false) {
		t.Fatal("scan did not start")
	}
	<-started
	if svc.EnsureScan(src, true) {
		t.Fatal("concurrent scan must be rejected")
	}
	close(block)
	waitScan(t, svc)
	svc.Close()
	if svc.EnsureScan(src, true) {
		t.Fatal("closed service must not start scans")
	}
}
