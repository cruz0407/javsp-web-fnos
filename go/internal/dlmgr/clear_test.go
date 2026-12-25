package dlmgr

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func seedLocalJob(svc *Service, job Job) {
	svc.mu.Lock()
	copied := job
	svc.jobs[job.ID] = &copied
	svc.saveJobsLocked()
	svc.mu.Unlock()
}

func TestRefreshActiveJobsOnlyContactsActiveJobs(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, false, 0)
	svc := env.newService()

	active, _ := env.submit(svc, "magnet:?xt=urn:btih:1111111111111111111111111111111111111111&dn=Active")
	done, _ := env.submit(svc, "magnet:?xt=urn:btih:2222222222222222222222222222222222222222&dn=Done")
	env.service.setJob(t, active.ID, func(sj *ServiceJob) {
		sj.Status = statusDownloading
		sj.Progress = Progress{CompletedFiles: 1, VerifiedFiles: 0, TotalFiles: 2, Percent: 50}
		sj.Files = []ServiceFile{{FileID: "f1", FileName: "ABC-123.mp4", Size: 10, State: "downloading"}}
	})
	env.service.setJob(t, done.ID, func(sj *ServiceJob) { sj.Status = statusLocalDone })

	// Mark the second job terminal locally through a normal refresh.
	if _, httpErr := svc.RefreshJob(ctx, done.ID); httpErr != nil {
		t.Fatalf("RefreshJob done: %+v", httpErr)
	}

	env.service.mu.Lock()
	before := len(env.service.getCalls)
	env.service.mu.Unlock()

	// A plain list read never contacts the remote service.
	plain := svc.Jobs()
	if len(plain) != 2 {
		t.Fatalf("plain Jobs() = %d, want 2", len(plain))
	}
	env.service.mu.Lock()
	if got := len(env.service.getCalls); got != before {
		t.Fatalf("plain Jobs() contacted remote: before=%d after=%d", before, got)
	}
	env.service.mu.Unlock()

	// refresh=active contacts only the active job and updates progress.
	list := svc.RefreshActiveJobs(ctx)
	env.service.mu.Lock()
	calls := append([]string{}, env.service.getCalls[before:]...)
	env.service.mu.Unlock()
	if len(calls) != 1 || calls[0] != active.ID {
		t.Fatalf("refresh active calls = %v, want only %s", calls, active.ID)
	}
	var activeView, doneView PublicJob
	for _, item := range list {
		if item.ID == active.ID {
			activeView = item
		}
		if item.ID == done.ID {
			doneView = item
		}
	}
	if activeView.Progress.Percent != 50 || activeView.Progress.CompletedFiles != 1 || activeView.PollError != "" {
		t.Fatalf("active job not refreshed: %+v", activeView)
	}
	if doneView.Status != statusLocalDone {
		t.Fatalf("done job status changed: %+v", doneView)
	}

	// Once every job is terminal, refresh=active makes no remote calls.
	env.service.setJob(t, active.ID, func(sj *ServiceJob) { sj.Status = statusLocalDone })
	if _, httpErr := svc.RefreshJob(ctx, active.ID); httpErr != nil {
		t.Fatalf("RefreshJob active->done: %+v", httpErr)
	}
	env.service.mu.Lock()
	before = len(env.service.getCalls)
	env.service.mu.Unlock()
	svc.RefreshActiveJobs(ctx)
	env.service.mu.Lock()
	if got := len(env.service.getCalls); got != before {
		t.Fatalf("all-terminal refresh contacted remote: before=%d after=%d", before, got)
	}
	env.service.mu.Unlock()

	// Poll failures stay transient and are recorded as PollError.
	failJob, _ := env.submit(svc, "magnet:?xt=urn:btih:3333333333333333333333333333333333333333&dn=FailPoll")
	env.service.mu.Lock()
	env.service.failGet = true
	env.service.mu.Unlock()
	list = svc.RefreshActiveJobs(ctx)
	var failed PublicJob
	for _, item := range list {
		if item.ID == failJob.ID {
			failed = item
		}
	}
	if failed.ID != failJob.ID || failed.PollError == "" {
		t.Fatalf("poll failure not recorded: %+v", failed)
	}
}

func TestListJobsRefreshActiveRoute(t *testing.T) {
	env := newTestEnv(t, false, 0)
	svc := env.newService()
	job, _ := env.submit(svc, "magnet:?xt=urn:btih:4444444444444444444444444444444444444444&dn=RouteActive")
	env.service.setJob(t, job.ID, func(sj *ServiceJob) {
		sj.Status = statusDownloading
		sj.Progress = Progress{Percent: 25, TotalFiles: 4, CompletedFiles: 1}
	})
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/download-manager/jobs?refresh=active", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET jobs refresh=active = %d %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Jobs []PublicJob `json:"jobs"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode jobs: %v", err)
	}
	if len(payload.Jobs) != 1 || payload.Jobs[0].Progress.Percent != 25 {
		t.Fatalf("refresh=active did not return updated job: %+v", payload.Jobs)
	}
}

func TestClearOnlyTerminalLocalRecords(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, false, 0)
	svc := env.newService()

	// Realistic terminal job with a media file on disk and a persisted scrape
	// task sharing its stable external ref.
	doneJob, locals := env.stageLocalDone(svc, 1, "0123456789", true)
	if _, err := env.scanner.SubmitExternalScan(ctx, doneJob.ID, locals, "default"); err != nil {
		t.Fatalf("seed persisted scan: %v", err)
	}
	if env.totalTaskCount() != 1 {
		t.Fatalf("expected 1 persisted task, got %d", env.totalTaskCount())
	}
	mediaBefore := mustRead(t, locals[0])

	// Active job, recovery-protected jobs and a legacy terminal record.
	activeJob, _ := env.submit(svc, "magnet:?xt=urn:btih:5555555555555555555555555555555555555555&dn=ActiveClear")
	protected := Job{ID: "gy-protected", Name: "protected", Status: statusLocalDone,
		Scrape: ScrapeState{Status: scrapeNeedsReview, ExternalRef: "gy-protected"}, CreatedAt: 10, UpdatedAt: 10}
	submitting := Job{ID: "gy-submitting", Name: "submitting", Status: statusFailed,
		Scrape: ScrapeState{Status: scrapeSubmitting, ExternalRef: "gy-submitting"}, CreatedAt: 11, UpdatedAt: 11}
	failed := Job{ID: "gy-failed", Name: "failed", Status: statusFailed,
		Scrape: ScrapeState{Status: scrapeNone}, CreatedAt: 12, UpdatedAt: 12}
	cancelled := Job{ID: "gy-cancelled", Name: "cancelled", Status: statusCancelled,
		Scrape: ScrapeState{Status: scrapeFailed}, CreatedAt: 13, UpdatedAt: 13}
	legacy := Job{ID: "gy-legacy", Name: "legacy", Status: statusLocalDone, Legacy: true,
		Scrape: ScrapeState{Status: scrapeSubmitted}, CreatedAt: 14, UpdatedAt: 14}
	seedLocalJob(svc, protected)
	seedLocalJob(svc, submitting)
	seedLocalJob(svc, failed)
	seedLocalJob(svc, cancelled)
	seedLocalJob(svc, legacy)

	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)
	do := func(method, path, body string) (int, ClearResult) {
		t.Helper()
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		var out ClearResult
		if rec.Code == http.StatusOK {
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatalf("decode clear response: %v body=%s", err, rec.Body.String())
			}
		}
		return rec.Code, out
	}

	env.service.mu.Lock()
	cancelBefore := len(env.service.cancelCalls)
	revokeBefore := len(env.service.revokeCalls)
	env.service.mu.Unlock()

	// Active jobs cannot be cleared, even by explicit DELETE.
	if code, _ := do(http.MethodDelete, "/api/download-manager/jobs/"+activeJob.ID, ""); code != http.StatusConflict {
		t.Fatalf("clear active = %d, want 409", code)
	}
	if _, httpErr := svc.GetJob(activeJob.ID); httpErr != nil {
		t.Fatalf("active job was removed: %+v", httpErr)
	}
	// Recovery-sensitive terminal records are protected with a clear reason.
	for _, id := range []string{protected.ID, submitting.ID} {
		code, _ := do(http.MethodDelete, "/api/download-manager/jobs/"+id, "")
		if code != http.StatusConflict {
			t.Fatalf("clear protected %s = %d, want 409", id, code)
		}
	}
	// Single terminal record clears and keeps files/remote/tasks intact.
	code, out := do(http.MethodDelete, "/api/download-manager/jobs/"+doneJob.ID, "")
	if code != http.StatusOK || len(out.Cleared) != 1 || out.Cleared[0] != doneJob.ID {
		t.Fatalf("clear done = %d %+v", code, out)
	}
	for _, item := range out.Jobs {
		if item.ID == doneJob.ID {
			t.Fatalf("cleared job still in response list: %+v", item)
		}
	}
	if mustRead(t, locals[0]) != mediaBefore {
		t.Fatal("media file was modified or removed by clearing the local record")
	}
	if env.totalTaskCount() != 1 || len(env.persistedScans(doneJob.ID)) != 1 {
		t.Fatalf("persisted scrape task was affected: tasks=%d scans=%d", env.totalTaskCount(), len(env.persistedScans(doneJob.ID)))
	}
	rawJobs, err := os.ReadFile(filepath.Join(env.dataDir, jobsFileName))
	if err != nil {
		t.Fatalf("read jobs file: %v", err)
	}
	if strings.Contains(string(rawJobs), doneJob.ID) {
		t.Fatalf("cleared job remains in download-manager-jobs.json: %s", rawJobs)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(env.dataDir, jobsFileName))
		if err != nil {
			t.Fatalf("stat jobs file: %v", err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("jobs file perm = %o, want 0600", info.Mode().Perm())
		}
	}

	// Repeat delete is idempotent from the caller's perspective (404 missing).
	if code, _ := do(http.MethodDelete, "/api/download-manager/jobs/"+doneJob.ID, ""); code != http.StatusNotFound {
		t.Fatalf("repeat clear = %d, want 404", code)
	}

	// Explicit bulk clear skips active/protected/missing and clears legacy.
	bulkBody, _ := json.Marshal(map[string]any{"ids": []string{
		activeJob.ID, protected.ID, legacy.ID, "gy-missing", legacy.ID,
	}})
	code, out = do(http.MethodPost, "/api/download-manager/jobs/clear", string(bulkBody))
	if code != http.StatusOK {
		t.Fatalf("bulk clear = %d", code)
	}
	if len(out.Cleared) != 1 || out.Cleared[0] != legacy.ID {
		t.Fatalf("explicit bulk cleared = %v, want [%s]", out.Cleared, legacy.ID)
	}
	if len(out.Skipped) != 3 {
		t.Fatalf("explicit bulk skipped = %+v, want active+protected+missing", out.Skipped)
	}

	// An explicit empty list clears nothing; an omitted list clears all clearable.
	code, out = do(http.MethodPost, "/api/download-manager/jobs/clear", `{"ids":[]}`)
	if code != http.StatusOK || len(out.Cleared) != 0 || len(out.Skipped) != 0 {
		t.Fatalf("empty explicit clear = %d cleared=%v skipped=%v", code, out.Cleared, out.Skipped)
	}
	code, out = do(http.MethodPost, "/api/download-manager/jobs/clear", "{}")
	if code != http.StatusOK {
		t.Fatalf("clear all = %d", code)
	}
	if len(out.Cleared) != 2 {
		t.Fatalf("clear all cleared = %v, want failed+cancelled", out.Cleared)
	}
	for _, item := range out.Jobs {
		if item.ID == failed.ID || item.ID == cancelled.ID || item.ID == legacy.ID {
			t.Fatalf("terminal record survived clear all: %+v", item)
		}
	}
	// Protected + active remain, and a restart/load sees the same state.
	if _, httpErr := svc.GetJob(protected.ID); httpErr != nil {
		t.Fatalf("protected job vanished: %+v", httpErr)
	}
	if _, httpErr := svc.GetJob(activeJob.ID); httpErr != nil {
		t.Fatalf("active job vanished: %+v", httpErr)
	}
	restarted := env.restart()
	ids := map[string]bool{}
	for _, item := range restarted.Jobs() {
		ids[item.ID] = true
	}
	for _, gone := range []string{doneJob.ID, failed.ID, cancelled.ID, legacy.ID} {
		if ids[gone] {
			t.Fatalf("cleared job %s returned after restart: %v", gone, ids)
		}
	}
	for _, kept := range []string{activeJob.ID, protected.ID, submitting.ID} {
		if !ids[kept] {
			t.Fatalf("protected/active job %s lost after restart: %v", kept, ids)
		}
	}

	// No remote cancel/revoke or other side effect happened.
	env.service.mu.Lock()
	cancelAfter := len(env.service.cancelCalls)
	revokeAfter := len(env.service.revokeCalls)
	env.service.mu.Unlock()
	if cancelAfter != cancelBefore || revokeAfter != revokeBefore {
		t.Fatalf("clear touched remote: cancel %d->%d revoke %d->%d", cancelBefore, cancelAfter, revokeBefore, revokeAfter)
	}
	// The remote job record still exists for the cleared job id.
	if snapshot := env.service.snapshot(doneJob.ID); snapshot.JobID != doneJob.ID {
		t.Fatalf("remote job record disappeared: %+v", snapshot)
	}

	// Clearing concurrency safety: simultaneous clear attempts yield one
	// winner and no panic/corruption.
	raceJob := Job{ID: "gy-race", Name: "race", Status: statusFailed, Scrape: ScrapeState{Status: scrapeNone}, CreatedAt: 20, UpdatedAt: 20}
	seedLocalJob(svc, raceJob)
	results := make(chan int, 2)
	for i := 0; i < 2; i++ {
		go func() {
			code, _ := do(http.MethodDelete, "/api/download-manager/jobs/"+raceJob.ID, "")
			results <- code
		}()
	}
	codes := []int{<-results, <-results}
	okCount := 0
	for _, c := range codes {
		if c == http.StatusOK {
			okCount++
		} else if c != http.StatusNotFound {
			t.Fatalf("concurrent clear returned unexpected %d", c)
		}
	}
	if okCount != 1 {
		t.Fatalf("concurrent clear winners = %d, codes=%v", okCount, codes)
	}
}
