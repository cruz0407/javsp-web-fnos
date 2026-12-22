package tasks

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// scrapeParallelFixture measures the Go-side layer of a 5-film scraping batch:
// one Python subprocess per film task plus the paired local preview child that
// 244 only lets start after its own film entered execution.  It asserts the Go
// scheduler adds no avoidable serialisation on the per-film critical path and
// prints the per-film / batch timeline used by the optimisation report.
type scrapeParallelFixture struct {
	mu             sync.Mutex
	scrapeStart    map[string]time.Time
	scrapeDone     map[string]time.Time
	previewStart   map[string]time.Time
	previewDone    map[string]time.Time
	landed         map[string]time.Time
	activeScrape   int
	activePreview  int
	peakScrape     int
	peakPreview    int
	activeTotal    int
	peakTotal      int
	commandBuilder func(task Task) (string, []string, error)
}

func newScrapeParallelFixture() *scrapeParallelFixture {
	return &scrapeParallelFixture{
		scrapeStart:  map[string]time.Time{},
		scrapeDone:   map[string]time.Time{},
		previewStart: map[string]time.Time{},
		previewDone:  map[string]time.Time{},
		landed:       map[string]time.Time{},
	}
}

func (f *scrapeParallelFixture) manager(t *testing.T, store Store, workers int) *Manager {
	t.Helper()
	f.commandBuilder = func(task Task) (string, []string, error) {
		f.mu.Lock()
		f.scrapeStart[task.ID()] = time.Now()
		f.activeScrape++
		if f.activeScrape > f.peakScrape {
			f.peakScrape = f.activeScrape
		}
		f.activeTotal++
		if f.activeTotal > f.peakTotal {
			f.peakTotal = f.activeTotal
		}
		f.mu.Unlock()
		return os.Args[0], []string{"-test.run=^TestHelperProcess$"}, nil
	}
	m, err := NewManager(ManagerConfig{
		Store: store, DataDir: t.TempDir(), VendorDir: t.TempDir(), Workers: workers,
		CommandBuilder: f.commandBuilder,
		EnvBuilder: func(task Task) (map[string]string, error) {
			return map[string]string{"GO_WANT_HELPER_PROCESS": "1", "HELPER_MODE": "timed"}, nil
		},
		OnFinish: func(task Task) {
			if task.String("parallel_preview_of") != "" {
				return
			}
			now := time.Now()
			f.mu.Lock()
			f.scrapeDone[task.ID()] = now
			f.activeScrape--
			f.activeTotal--
			f.landed[task.ID()] = now
			f.mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	m.RegisterHandler("preview", func(ctx context.Context, m *Manager, task Task) error {
		f.mu.Lock()
		f.previewStart[task.String("parallel_preview_of")] = time.Now()
		f.activePreview++
		if f.activePreview > f.peakPreview {
			f.peakPreview = f.activePreview
		}
		f.activeTotal++
		if f.activeTotal > f.peakTotal {
			f.peakTotal = f.activeTotal
		}
		f.mu.Unlock()
		select {
		case <-time.After(700 * time.Millisecond):
		case <-ctx.Done():
		}
		f.mu.Lock()
		f.previewDone[task.ID()] = time.Now()
		f.activePreview--
		f.activeTotal--
		f.mu.Unlock()
		task["status"] = TaskSucceeded
		return nil
	})
	return m
}

func scrapeParallelTask(id, batch, taskType, primary string, concurrency int) Task {
	task := Task{
		"id": id, "task_type": taskType, "status": TaskQueued, "batch_id": batch,
		"task_concurrency": concurrency, "config_path": "unused",
		"input_directory": filepath.Join("videos", id+".mp4"),
		"input_files":      []any{filepath.Join("videos", id+".mp4")},
		"created_at":       NowISO(),
	}
	if primary != "" {
		task["parallel_preview_of"] = primary
	}
	return task
}

// TestScrapeBatchParallelTimeline drives 5 films (scrape + paired preview) in
// one batch with the production defaults (task_concurrency 1, 4 workers) and
// verifies the scheduler timeline:
//   - only one film scrape runs at a time (batch concurrency cap),
//   - a preview starts only after its own film started, never for queued films,
//   - previews overlap their own scrape and add no extra serial slot,
//   - each film's landing callback fires as soon as that film finishes,
//   - the batch wall clock stays close to the sum of per-film scrapes.
func TestScrapeBatchParallelTimeline(t *testing.T) {
	if testing.Short() {
		t.Skip("timed measurement fixture")
	}
	const films = 5
	store := newMemStore("scrape-parallel-timeline")
	f := newScrapeParallelFixture()
	m := f.manager(t, store, 4)
	defer m.Close()

	for i := 1; i <= films; i++ {
		scrapeID := fmt.Sprintf("scrape-%d", i)
		previewID := fmt.Sprintf("preview-%d", i)
		m.Enqueue(scrapeParallelTask(scrapeID, "batch-1", "scrape", "", 1))
		m.Enqueue(scrapeParallelTask(previewID, "batch-1", "preview", scrapeID, 2))
	}

	deadline := time.Now().Add(60 * time.Second)
	for {
		f.mu.Lock()
		done := len(f.scrapeDone)
		f.mu.Unlock()
		if done == films {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("only %d/%d films completed", done, films)
		}
		time.Sleep(25 * time.Millisecond)
	}
	// Let the last preview settle too (it may finish after its scrape).
	for {
		f.mu.Lock()
		done := len(f.previewDone)
		f.mu.Unlock()
		if done == films {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("only %d/%d previews completed", done, films)
		}
		time.Sleep(25 * time.Millisecond)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if f.peakScrape != 1 {
		t.Fatalf("peak concurrent scrapes = %d want 1 (task_concurrency=1)", f.peakScrape)
	}
	if f.peakPreview != 1 {
		t.Fatalf("peak concurrent paired previews = %d want 1", f.peakPreview)
	}
	if f.peakTotal != 2 {
		t.Fatalf("peak concurrent tasks = %d want 2 (one scrape + its own preview)", f.peakTotal)
	}
	batchStart := f.scrapeStart["scrape-1"]
	var batchEnd time.Time
	t.Logf("%-10s %9s %9s %9s %9s %9s", "film", "scrape", "preview", "landed", "overlap", "prev->next")
	for i := 1; i <= films; i++ {
		scrapeID := fmt.Sprintf("scrape-%d", i)
		previewID := fmt.Sprintf("preview-%d", i)
		start, done := f.scrapeStart[scrapeID], f.scrapeDone[scrapeID]
		pStart, pDone := f.previewStart[scrapeID], f.previewDone[previewID]
		landed := f.landed[scrapeID]
		if pStart.Before(start.Add(-200 * time.Millisecond)) {
			t.Fatalf("film %d preview started before its scrape began: preview=%v scrape=%v", i, pStart, start)
		}
		if i > 1 {
			prevDone := f.scrapeDone[fmt.Sprintf("scrape-%d", i-1)]
			if pStart.Before(prevDone.Add(-200 * time.Millisecond)) {
				t.Fatalf("film %d preview pre-ran while its film was still queued: preview=%v previous scrape end=%v", i, pStart, prevDone)
			}
		}
		if !pStart.Before(done) {
			t.Fatalf("film %d preview did not overlap its own scrape: preview=%v scrape end=%v", i, pStart, done)
		}
		if landed.Sub(done) > 100*time.Millisecond {
			t.Fatalf("film %d landing callback delayed %v after finish", i, landed.Sub(done))
		}
		if done.After(batchEnd) {
			batchEnd = done
		}
		t.Logf("%-10s %9.3f %9.3f %9.3f %9.3f %9.3f", scrapeID,
			done.Sub(start).Seconds(), pDone.Sub(pStart).Seconds(), landed.Sub(start).Seconds(),
			done.Sub(pStart).Seconds(),
			func() float64 {
				if i == films {
					return 0
				}
				next := f.scrapeStart[fmt.Sprintf("scrape-%d", i+1)]
				return next.Sub(done).Seconds()
			}())
	}
	batch := batchEnd.Sub(batchStart)
	perFilm := batch / films
	t.Logf("batch=%.3fs films=%d per_film=%.3fs peak_scrape=%d peak_preview=%d peak_total=%d",
		batch.Seconds(), films, perFilm.Seconds(), f.peakScrape, f.peakPreview, f.peakTotal)
	// Each scrape is the helper's 2 x 650ms; a schedule that waited for the
	// preview before starting the next film would be >= 5 x (1.3+0.7)s.
	if batch > 5*2*time.Second {
		t.Fatalf("batch wall clock %.3fs exceeded the 10s budget (preview must overlap, not append)", batch.Seconds())
	}
	// Each film's landing happened inside its own slot, before the next started.
	if f.landed["scrape-1"].After(f.scrapeStart["scrape-2"]) {
		t.Fatalf("film 1 landed at %v after film 2 started at %v", f.landed["scrape-1"], f.scrapeStart["scrape-2"])
	}
}
