package artwork

import (
	"bytes"
	"context"
	"fmt"
	"image/color"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// TestRecordMemoReducesDetailFanoutReads quantifies 259 M-3: one detail open
// fans out into cover/backdrop/fanart/preview/playback requests that all need
// the same task record. The memo answers them with two backend reads
// (logs=false for image paths, logs=true for preview/playback) instead of one
// per request, and repeated image responses keep identical bytes/ETag/304.
func TestRecordMemoReducesDetailFanoutReads(t *testing.T) {
	f := newTestFixture(t)
	for i := 2; i <= 5; i++ {
		writeJPEGFile(t, filepath.Join(f.saveDir, "extrafanart", fmt.Sprintf("%d.jpg", i)),
			640, 360, color.NRGBA{R: uint8(30 * i), G: uint8(80 + i), B: uint8(180 - i), A: 255})
	}
	f.repo.resetCallCounts()
	ctx := context.Background()

	// Detail/playback/preview/status read the record with logs; image paths
	// read it without logs. Simulate two full fan-outs (two artwork versions).
	for round := 0; round < 2; round++ {
		if f.service.getFilmDetail(ctx, f.taskID) == nil {
			t.Fatal("getFilmDetail returned nil")
		}
		if cover, _ := f.service.getCoverPath(ctx, f.taskID, 0, true); cover != f.poster {
			t.Fatalf("cover = %q, want %q", cover, f.poster)
		}
		if backdrop, _ := f.service.getBackdropPath(ctx, f.taskID); backdrop != f.backdrop {
			t.Fatalf("backdrop = %q, want %q", backdrop, f.backdrop)
		}
		for index := 0; index < 5; index++ {
			if path, _ := f.service.getFanartPath(ctx, f.taskID, index); path == "" {
				t.Fatalf("fanart/%d resolved to empty", index)
			}
		}
	}
	recordCalls, catalogCalls, catalogDetailCalls := f.repo.callCounts()
	if recordCalls != 2 {
		t.Fatalf("detail fan-out record reads = %d, want 2 (one logs=true, one logs=false)", recordCalls)
	}
	if catalogCalls != 0 || catalogDetailCalls != 0 {
		t.Fatalf("unexpected catalog reads: artwork=%d detail=%d", catalogCalls, catalogDetailCalls)
	}

	// Repeated image requests must keep bytes, ETag and 304 semantics.
	check := func(target string) {
		t.Helper()
		first := f.request(t, "GET", target, nil, "")
		if first.Code != http.StatusOK {
			t.Fatalf("%s status = %d body=%s", target, first.Code, first.Body.String())
		}
		etag := first.Header().Get("ETag")
		if etag == "" {
			t.Fatalf("%s has no ETag", target)
		}
		body := append([]byte(nil), first.Body.Bytes()...)
		for i := 0; i < 2; i++ {
			again := f.request(t, "GET", target, nil, "")
			if again.Code != http.StatusOK || !bytes.Equal(again.Body.Bytes(), body) || again.Header().Get("ETag") != etag {
				t.Fatalf("%s repeat #%d changed bytes/ETag (status=%d etag=%q want %q)", target, i, again.Code, again.Header().Get("ETag"), etag)
			}
		}
		req, _ := http.NewRequest("GET", target, nil)
		req.Header.Set("If-None-Match", etag)
		notModified := f.requestRequest(t, req)
		if notModified.Code != http.StatusNotModified || notModified.Body.Len() != 0 {
			t.Fatalf("%s conditional request = %d body=%q, want 304", target, notModified.Code, notModified.Body.String())
		}
	}
	check("/api/tasks/task-1/cover/0?thumbnail=true")
	check("/api/tasks/task-1/fanart/0")
	check("/api/tasks/task-1/backdrop")

	// The HTTP fan-out above must not have re-read the record beyond the memo.
	if calls, _, _ := f.repo.callCounts(); calls != 2 {
		t.Fatalf("repeated image requests read the record again: calls = %d, want 2", calls)
	}

	// A task write (store revision bump) invalidates immediately: the new
	// poster/backdrop paths resolve without waiting for the TTL.
	altDir := filepath.Join(f.dir, "film-alt")
	altPoster := filepath.Join(altDir, "poster.jpg")
	altBackdrop := filepath.Join(altDir, "fanart.jpg")
	writeJPEGFile(t, altPoster, 800, 538, color.NRGBA{R: 10, G: 100, B: 200, A: 255})
	writeJPEGFile(t, altBackdrop, 1280, 720, color.NRGBA{R: 200, G: 100, B: 10, A: 255})
	updated := f.repo.getRecord(f.taskID)
	updated["input_directory"] = filepath.Join(altDir, "ABC-123.mp4")
	updated["image_output"] = map[string]any{"save_dir": altDir, "poster_file": altPoster, "fanart_file": altBackdrop}
	updated["progress"] = map[string]any{"output": map[string]any{"save_dir": altDir, "poster_file": altPoster, "fanart_file": altBackdrop}}
	f.repo.setRecord(f.taskID, updated)
	if got, _ := f.service.getCoverPath(ctx, f.taskID, 0, true); got != altPoster {
		t.Fatalf("updated cover = %q, want %q (store revision did not invalidate memo)", got, altPoster)
	}
	if got, _ := f.service.getBackdropPath(ctx, f.taskID); got != altBackdrop {
		t.Fatalf("updated backdrop = %q, want %q (store revision did not invalidate memo)", got, altBackdrop)
	}

	// Deleting the record invalidates too: the stale cached record must not
	// keep serving paths after the task is removed.
	f.repo.removeRecord(f.taskID)
	if got, _ := f.service.getCoverPath(ctx, f.taskID, 0, true); got != "" {
		t.Fatalf("deleted record still resolved cover %q", got)
	}
}

// TestRecordMemoExpiresAfterTTLForExternalWrite models an out-of-process
// writer (no StoreRevision bump): the stale record is served inside the TTL
// and the new one after it.
func TestRecordMemoExpiresAfterTTLForExternalWrite(t *testing.T) {
	now := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	f := newTestFixture(t, func(deps *Deps) {
		deps.Clock = func() time.Time { return now }
	})
	ctx := context.Background()
	if got, _ := f.service.getCoverPath(ctx, f.taskID, 0, true); got != f.poster {
		t.Fatalf("baseline cover = %q, want %q", got, f.poster)
	}
	altPoster := filepath.Join(f.dir, "film-alt", "poster.jpg")
	writeJPEGFile(t, altPoster, 800, 538, color.NRGBA{R: 90, G: 20, B: 160, A: 255})
	updated := f.repo.getRecord(f.taskID)
	updated["image_output"] = map[string]any{"save_dir": filepath.Dir(altPoster), "poster_file": altPoster, "fanart_file": f.backdrop}
	updated["progress"] = map[string]any{"output": map[string]any{"save_dir": filepath.Dir(altPoster), "poster_file": altPoster, "fanart_file": f.backdrop}}
	f.repo.setRecordRaw(f.taskID, updated)

	if got, _ := f.service.getCoverPath(ctx, f.taskID, 0, true); got != f.poster {
		t.Fatalf("inside TTL cover = %q, want cached %q", got, f.poster)
	}
	now = now.Add(recordMemoTTLDefault + time.Second)
	if got, _ := f.service.getCoverPath(ctx, f.taskID, 0, true); got != altPoster {
		t.Fatalf("after TTL cover = %q, want %q", got, altPoster)
	}
}

// TestFanartScanCacheCoalescesAndInvalidates asserts the M-3 directory-scan
// contract: N sequential or concurrent fanart candidate lookups enumerate the
// gallery once, while a membership change (directory signature) invalidates
// immediately.
func TestFanartScanCacheCoalescesAndInvalidates(t *testing.T) {
	root, paths := galleryFixture(t, 4)
	output := map[string]any{"save_dir": root}
	video := filepath.Join(root, "video.mp4")
	service := &Service{}
	clearFanartScanCache()
	resetFanartScanCounters()

	first := service.fanartGalleryCandidates(video, output)
	if len(first) != len(paths) {
		t.Fatalf("candidates = %d, want %d", len(first), len(paths))
	}
	for i := 0; i < 9; i++ {
		again := service.fanartGalleryCandidates(video, output)
		if len(again) != len(first) {
			t.Fatalf("warm candidates = %d, want %d", len(again), len(first))
		}
		for j := range first {
			if again[j].path != first[j].path || again[j].key != first[j].key {
				t.Fatalf("warm candidate %d changed: %+v vs %+v", j, again[j], first[j])
			}
		}
	}
	scans, hits, _, dirChecks := fanartScanStats()
	if scans != 1 {
		t.Fatalf("sequential fanart scans = %d, want 1 (10 lookups)", scans)
	}
	if hits < 9 {
		t.Fatalf("fanart scan hits = %d, want >= 9", hits)
	}
	if dirChecks < 9 {
		t.Fatalf("fanart scan directory signature checks = %d, want >= 9", dirChecks)
	}

	// Adding an entry moves the directory signature: no TTL wait needed.
	added := filepath.Join(root, "extrafanart", "z.jpg")
	writeGalleryStill(t, added, color.NRGBA{R: 200, G: 210, B: 20, A: 255})
	got := service.fanartGalleryCandidates(video, output)
	if len(got) != len(paths)+1 {
		t.Fatalf("added still not seen: candidates = %d, want %d", len(got), len(paths)+1)
	}
	if scansAfter, _, _, _ := fanartScanStats(); scansAfter != 2 {
		t.Fatalf("added entry scans = %d, want 2", scansAfter)
	}
	if err := os.Remove(paths[0]); err != nil {
		t.Fatal(err)
	}
	got = service.fanartGalleryCandidates(video, output)
	if len(got) != len(paths) {
		t.Fatalf("removed still still listed: candidates = %d, want %d", len(got), len(paths))
	}
	if scansAfter, _, _, _ := fanartScanStats(); scansAfter != 3 {
		t.Fatalf("removed entry scans = %d, want 3", scansAfter)
	}

	// Cold concurrent fanout: the single-flight must enumerate once.
	clearFanartScanCache()
	resetFanartScanCounters()
	results := make(chan int, 8)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results <- len(service.fanartPaths(video, output, false))
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	want := len(paths) // z.jpg was added and paths[0] removed above
	for count := range results {
		if count != want {
			t.Fatalf("concurrent fanart gallery = %d, want %d", count, want)
		}
	}
	if scans, _, _, _ := fanartScanStats(); scans != 1 {
		t.Fatalf("concurrent cold fanart scans = %d, want 1", scans)
	}
}

// TestFanartScanCacheTTLExpiresForInPlaceEdit: an in-place overwrite does not
// move the directory signature, so the scan TTL bounds its staleness; after
// the TTL the candidates (and their stat keys) are refreshed.
func TestFanartScanCacheTTLExpiresForInPlaceEdit(t *testing.T) {
	root, paths := galleryFixture(t, 2)
	output := map[string]any{"save_dir": root}
	video := filepath.Join(root, "video.mp4")
	now := time.Date(2026, 5, 1, 8, 0, 0, 0, time.UTC)
	service := New(Deps{DataDir: t.TempDir(), Clock: func() time.Time { return now }})
	service.scanTTL = 10 * time.Second
	clearFanartScanCache()
	resetFanartScanCounters()

	first := service.fanartGalleryCandidates(video, output)
	if len(first) != 2 {
		t.Fatalf("candidates = %d, want 2", len(first))
	}
	// Overwrite the first still in place (same path, different bytes/size).
	writeImageFile(t, paths[0], dmmPlaceholderImage(), 95)
	inside := service.fanartGalleryCandidates(video, output)
	if scans, _, _, _ := fanartScanStats(); scans != 1 {
		t.Fatalf("in-place edit inside TTL rescanned: scans = %d, want 1", scans)
	}
	if inside[0].key != first[0].key {
		t.Fatalf("in-place edit inside TTL changed candidate stat key")
	}
	now = now.Add(service.scanTTL + time.Second)
	after := service.fanartGalleryCandidates(video, output)
	if scans, _, _, _ := fanartScanStats(); scans != 2 {
		t.Fatalf("after TTL scans = %d, want 2", scans)
	}
	if after[0].key == first[0].key {
		t.Fatalf("after TTL candidate stat key was not refreshed")
	}
}

// TestBackdropSingleReadDir asserts getBackdropPath reads the film directory
// once per call and still skips a directory named like a fanart file.
func TestBackdropSingleReadDir(t *testing.T) {
	root := t.TempDir()
	video := filepath.Join(root, "ABC-123.mp4")
	touchFile(t, video, "video-bytes")
	if err := os.MkdirAll(filepath.Join(root, "fanart.jpg"), 0o755); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(root, "fanart.png")
	writeJPEGFile(t, want, 640, 360, color.NRGBA{R: 40, G: 120, B: 200, A: 255})
	repo := newFakeRepo()
	repo.setRecord("task-b", map[string]any{
		"id": "task-b", "status": "succeeded", "task_type": "scrape",
		"input_directory": video,
		"image_output": map[string]any{
			"save_dir":    root,
			"fanart_file": filepath.Join(root, "missing.jpg"),
		},
	})
	service := New(Deps{DataDir: t.TempDir(), Tasks: repo, FFmpeg: newNeutralFFmpeg()})
	backdropDirReads.Store(0)
	for i := 0; i < 3; i++ {
		got, err := service.getBackdropPath(context.Background(), "task-b")
		if err != nil || got != want {
			t.Fatalf("backdrop #%d = %q err=%v, want %q", i, got, err, want)
		}
	}
	if reads := backdropDirReads.Load(); reads != 3 {
		t.Fatalf("backdrop directory reads = %d for 3 calls, want 3 (one per request)", reads)
	}
}
