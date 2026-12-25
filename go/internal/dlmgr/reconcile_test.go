package dlmgr

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"javsp-go/internal/httpsrv"
	"javsp-go/internal/tasks"
	"javsp-go/internal/taskscan"
)

// stageLocalDone creates a unique job and moves it to local_done with real
// files on disk (no scrape yet; requires the env to be configured auto_scrape
// off at staging time). Returns the refreshed job and local file paths.
func (e *testEnv) stageLocalDone(svc *Service, fileCount int, content string, old bool) (PublicJob, []string) {
	e.t.Helper()
	e.stageSeq++
	magnet := fmt.Sprintf("magnet:?xt=urn:btih:%040X&dn=STAGE-%d", e.stageSeq, e.stageSeq)
	job, _ := e.submit(svc, magnet)
	files := make([]ServiceFile, 0, fileCount)
	locals := make([]string, 0, fileCount)
	for idx := 0; idx < fileCount; idx++ {
		name := fmt.Sprintf("STAGE-%d-F%d.mp4", e.stageSeq, idx)
		servicePath := e.svcRoot + "/" + job.ID + "/" + name
		local := filepath.Join(e.localRoot, job.ID, name)
		if err := os.MkdirAll(filepath.Dir(local), 0o755); err != nil {
			e.t.Fatal(err)
		}
		if err := os.WriteFile(local, []byte(content), 0o644); err != nil {
			e.t.Fatal(err)
		}
		if old {
			past := time.Now().Add(-time.Hour)
			_ = os.Chtimes(local, past, past)
		}
		files = append(files, ServiceFile{
			FileID: fmt.Sprintf("f%d", idx), FileName: name, Size: int64(len(content)),
			Path: servicePath, State: "verified", VerifiedSize: int64(len(content)),
		})
		locals = append(locals, local)
	}
	e.service.setJob(e.t, job.ID, func(sj *ServiceJob) {
		sj.Status = statusLocalDone
		sj.Files = files
	})
	refreshed, httpErr := svc.RefreshJob(context.Background(), job.ID)
	if httpErr != nil {
		e.t.Fatalf("RefreshJob: %v", httpErr.Detail)
	}
	return refreshed, locals
}

func setAutoScrape(t *testing.T, svc *Service, on bool) {
	t.Helper()
	if _, httpErr := svc.UpdateSettings(SettingsUpdate{AutoScrape: &on}); httpErr != nil {
		t.Fatalf("set auto_scrape=%v: %v", on, httpErr.Detail)
	}
}

// TestRestartMarkerWrittenBeforeSubmitRecovers: crash after the submitting
// marker was persisted but before taskscan was called. tasks.db has 0 tasks;
// after restart the marker is reconciled, confirmed absent, and safely submitted.
func TestRestartMarkerWrittenBeforeSubmitRecovers(t *testing.T) {
	env := newTestEnv(t, false, 0)
	svc := env.newService()
	job, locals := env.stageLocalDone(svc, 1, "0123456789", true)
	env.setScrapeState(svc, job.ID, ScrapeState{
		Status: scrapeSubmitting, ExternalRef: job.ID, Files: locals,
	})
	if env.scanCount() != 0 || env.totalTaskCount() != 0 {
		t.Fatalf("fault injection precondition failed: scans=%d tasks=%d", env.scanCount(), env.totalTaskCount())
	}

	// Auto scrape stays OFF on purpose: recovering an already-started marker
	// must not depend on the auto switch and must create exactly one task.
	restarted := env.restart()
	restarted.PollOnce(context.Background())
	if env.scanCount() != 1 || env.totalTaskCount() != 1 {
		t.Fatalf("expected 1 persisted task after recovery, scans=%d tasks=%d", env.scanCount(), env.totalTaskCount())
	}
	scanTask := env.persistedScan(job.ID)
	if got := tasks.ToStrings(scanTask["input_files"]); len(got) != 1 || filepath.Clean(got[0]) != filepath.Clean(locals[0]) {
		t.Fatalf("persisted scan files = %v want %v", got, locals)
	}
	stored, _ := restarted.GetJob(job.ID)
	if stored.Scrape.Status != scrapeSubmitted || stored.Scrape.TaskID != scanTask.ID() || stored.Scrape.Reused {
		t.Fatalf("unexpected scrape state after recovery: %+v", stored.Scrape)
	}
	// Further polls and manual reconcile never duplicate.
	restarted.PollOnce(context.Background())
	restarted.PollOnce(context.Background())
	if _, httpErr := restarted.ScrapeJob(context.Background(), job.ID); httpErr != nil {
		t.Fatalf("manual reconcile: %v", httpErr.Detail)
	}
	if env.scanCount() != 1 || env.totalTaskCount() != 1 {
		t.Fatalf("duplicate task after repeated reconcile: scans=%d tasks=%d", env.scanCount(), env.totalTaskCount())
	}
}

// TestRestartAcceptedTaskWithoutAckAdoptsExisting: crash after taskscan
// persisted the scan task but before dlmgr stored the task id / submitted
// status. After restart the existing persistent task is adopted (even when it
// is already completed), never duplicated and never lost.
func TestRestartAcceptedTaskWithoutAckAdoptsExisting(t *testing.T) {
	env := newTestEnv(t, false, 0)
	svc := env.newService()
	job, locals := env.stageLocalDone(svc, 1, "0123456789", true)
	// Submission was accepted in tasks.db by a previous process.
	accepted, err := env.scanner.SubmitExternalScan(context.Background(), job.ID, locals, "default")
	if err != nil || accepted.Outcome != taskscan.ExternalScanCreated {
		t.Fatalf("seed accepted task: %+v err=%v", accepted, err)
	}
	// Mark it completed to prove reconciliation is not limited to active tasks.
	record := env.persistedScan(job.ID)
	record["status"] = tasks.TaskSucceeded
	if err := env.store.Upsert(context.Background(), record); err != nil {
		t.Fatal(err)
	}
	// Simulate the crash: marker persisted, no task id / submitted ack.
	env.setScrapeState(svc, job.ID, ScrapeState{
		Status: scrapeSubmitting, ExternalRef: job.ID, Files: locals,
	})

	restarted := env.restart()
	restarted.PollOnce(context.Background())
	if env.scanCount() != 1 || env.totalTaskCount() != 1 {
		t.Fatalf("expected still 1 persisted task, scans=%d tasks=%d", env.scanCount(), env.totalTaskCount())
	}
	stored, _ := restarted.GetJob(job.ID)
	if stored.Scrape.Status != scrapeSubmitted || stored.Scrape.TaskID != accepted.TaskID || !stored.Scrape.Reused {
		t.Fatalf("expected adopted existing task %s, got %+v", accepted.TaskID, stored.Scrape)
	}
	// Manual recovery is idempotent too.
	if _, httpErr := restarted.ScrapeJob(context.Background(), job.ID); httpErr != nil {
		t.Fatalf("manual reconcile: %v", httpErr.Detail)
	}
	if env.totalTaskCount() != 1 {
		t.Fatalf("manual reconcile duplicated task: %d", env.totalTaskCount())
	}
}

// TestPartialMultiFileAcceptedNeedsReviewAndSafeRecovery: a scan task with the
// same stable ref but only part of the multi-file list must not be adopted and
// must not be duplicated. It surfaces needs_review; after the conflicting task
// is removed the manual recovery entry submits the full list exactly once.
func TestPartialMultiFileAcceptedNeedsReviewAndSafeRecovery(t *testing.T) {
	env := newTestEnv(t, false, 0)
	svc := env.newService()
	job, locals := env.stageLocalDone(svc, 2, "0123456789", true)
	if len(locals) != 2 {
		t.Fatalf("expected 2 local files, got %d", len(locals))
	}
	partial, err := env.scanner.SubmitExternalScan(context.Background(), job.ID, locals[:1], "default")
	if err != nil || partial.Outcome != taskscan.ExternalScanCreated {
		t.Fatalf("seed partial task: %+v err=%v", partial, err)
	}
	env.setScrapeState(svc, job.ID, ScrapeState{
		Status: scrapeSubmitting, ExternalRef: job.ID, Files: locals,
	})
	setAutoScrape(t, svc, true)

	restarted := env.restart()
	restarted.PollOnce(context.Background())
	if env.scanCount() != 1 || env.totalTaskCount() != 1 {
		t.Fatalf("partial accept must not create a duplicate task: scans=%d tasks=%d", env.scanCount(), env.totalTaskCount())
	}
	stored, _ := restarted.GetJob(job.ID)
	if stored.Scrape.Status != scrapeNeedsReview || stored.Scrape.TaskID != partial.TaskID {
		t.Fatalf("expected needs_review with existing task %s, got %+v", partial.TaskID, stored.Scrape)
	}
	if !strings.Contains(stored.Scrape.Error, "文件清单不一致") {
		t.Fatalf("expected mismatch reason, got %q", stored.Scrape.Error)
	}
	// Repeated polls and manual reconcile keep needs_review without duplicates.
	restarted.PollOnce(context.Background())
	manual, httpErr := restarted.ScrapeJob(context.Background(), job.ID)
	if httpErr != nil {
		t.Fatalf("manual reconcile while conflict exists: %v", httpErr.Detail)
	}
	if manual.Scrape.Status != scrapeNeedsReview || env.totalTaskCount() != 1 {
		t.Fatalf("conflict must stay needs_review without duplicate: %+v tasks=%d", manual.Scrape, env.totalTaskCount())
	}

	// Safe recovery: after the conflicting partial task is deleted, the manual
	// entry confirms absence and creates one full multi-file task.
	if deleted, err := env.store.Delete(context.Background(), partial.TaskID); err != nil || !deleted {
		t.Fatalf("delete partial task: %v err=%v", deleted, err)
	}
	recovered, httpErr := restarted.ScrapeJob(context.Background(), job.ID)
	if httpErr != nil {
		t.Fatalf("manual recovery: %v", httpErr.Detail)
	}
	if recovered.Scrape.Status != scrapeSubmitted || recovered.Scrape.Reused || recovered.Scrape.TaskID == partial.TaskID {
		t.Fatalf("unexpected recovery scrape state: %+v", recovered.Scrape)
	}
	if env.scanCount() != 1 || env.totalTaskCount() != 1 {
		t.Fatalf("expected 1 recovered task, scans=%d tasks=%d", env.scanCount(), env.totalTaskCount())
	}
	scanTask := env.persistedScan(job.ID)
	got := tasks.ToStrings(scanTask["input_files"])
	if len(got) != 2 {
		t.Fatalf("recovered task must contain both files, got %v", got)
	}
}

// TestAutoOffCancelAndTransientInstabilityDoNotScrape covers the false-positive
// guards for auto_scrape off, cancelled jobs and files still in the stability
// window.
func TestAutoOffCancelAndTransientInstabilityDoNotScrape(t *testing.T) {
	t.Run("auto off never starts a scan", func(t *testing.T) {
		env := newTestEnv(t, false, 0)
		svc := env.newService()
		job, _ := env.stageLocalDone(svc, 1, "0123456789", true)
		for i := 0; i < 3; i++ {
			svc.PollOnce(context.Background())
			if _, httpErr := svc.RefreshJob(context.Background(), job.ID); httpErr != nil {
				t.Fatal(httpErr.Detail)
			}
		}
		if env.scanCount() != 0 || env.totalTaskCount() != 0 {
			t.Fatalf("auto_scrape off created a scan: scans=%d tasks=%d", env.scanCount(), env.totalTaskCount())
		}
		stored, _ := svc.GetJob(job.ID)
		if stored.Scrape.Status != scrapeNone || !stored.CanScrape {
			t.Fatalf("expected manual scrape available, got %+v", stored.Scrape)
		}
	})

	t.Run("cancelled job never补交 missing marker", func(t *testing.T) {
		env := newTestEnv(t, false, 0)
		svc := env.newService()
		job, locals := env.stageLocalDone(svc, 1, "0123456789", true)
		env.setScrapeState(svc, job.ID, ScrapeState{
			Status: scrapeSubmitting, ExternalRef: job.ID, Files: locals,
		})
		if _, httpErr := svc.CancelJob(context.Background(), job.ID); httpErr != nil {
			t.Fatalf("cancel: %v", httpErr.Detail)
		}
		setAutoScrape(t, svc, true)
		restarted := env.restart()
		restarted.PollOnce(context.Background())
		restarted.PollOnce(context.Background())
		if env.scanCount() != 0 || env.totalTaskCount() != 0 {
			t.Fatalf("cancelled job submitted a scan: scans=%d tasks=%d", env.scanCount(), env.totalTaskCount())
		}
		stored, _ := restarted.GetJob(job.ID)
		if stored.Scrape.Status != scrapeCancelled {
			t.Fatalf("expected scrape cancelled, got %+v", stored.Scrape)
		}
		if _, httpErr := restarted.ScrapeJob(context.Background(), job.ID); httpErr == nil || httpErr.Status != http.StatusConflict {
			t.Fatalf("manual scrape on cancelled job must be refused, got %+v", httpErr)
		}
		if env.totalTaskCount() != 0 {
			t.Fatalf("manual scrape on cancelled job created a task: %d", env.totalTaskCount())
		}
	})

	t.Run("cancelled job still records already accepted task", func(t *testing.T) {
		env := newTestEnv(t, false, 0)
		svc := env.newService()
		job, locals := env.stageLocalDone(svc, 1, "0123456789", true)
		accepted, err := env.scanner.SubmitExternalScan(context.Background(), job.ID, locals, "default")
		if err != nil || accepted.Outcome != taskscan.ExternalScanCreated {
			t.Fatalf("seed accepted task: %+v err=%v", accepted, err)
		}
		env.setScrapeState(svc, job.ID, ScrapeState{
			Status: scrapeSubmitting, ExternalRef: job.ID, Files: locals,
		})
		if _, httpErr := svc.CancelJob(context.Background(), job.ID); httpErr != nil {
			t.Fatalf("cancel: %v", httpErr.Detail)
		}
		restarted := env.restart()
		restarted.PollOnce(context.Background())
		stored, _ := restarted.GetJob(job.ID)
		if stored.Scrape.Status != scrapeSubmitted || stored.Scrape.TaskID != accepted.TaskID {
			t.Fatalf("accepted task must be recorded after cancel, got %+v", stored.Scrape)
		}
		if env.totalTaskCount() != 1 {
			t.Fatalf("expected 1 task, got %d", env.totalTaskCount())
		}
	})

	t.Run("transient instability delays then submits once", func(t *testing.T) {
		env := newTestEnv(t, false, 60)
		svc := env.newService()
		job, locals := env.stageLocalDone(svc, 1, "0123456789", true)
		// Make the file fresh so it is inside the stability window.
		now := time.Now()
		if err := os.Chtimes(locals[0], now, now); err != nil {
			t.Fatal(err)
		}
		setAutoScrape(t, svc, true)
		restarted := env.restart()
		restarted.PollOnce(context.Background())
		if env.scanCount() != 0 {
			t.Fatalf("recent file must not be scraped: %d", env.scanCount())
		}
		stored, _ := restarted.GetJob(job.ID)
		if stored.Scrape.Status != scrapeNone {
			t.Fatalf("expected no scrape marker for pending file, got %+v", stored.Scrape)
		}
		past := time.Now().Add(-time.Hour)
		if err := os.Chtimes(locals[0], past, past); err != nil {
			t.Fatal(err)
		}
		restarted.PollOnce(context.Background())
		if env.scanCount() != 1 || env.totalTaskCount() != 1 {
			t.Fatalf("expected one task after stability, scans=%d tasks=%d", env.scanCount(), env.totalTaskCount())
		}
	})

	t.Run("submitting marker with unstable file stays pending", func(t *testing.T) {
		env := newTestEnv(t, false, 60)
		svc := env.newService()
		job, locals := env.stageLocalDone(svc, 1, "0123456789", true)
		now := time.Now()
		if err := os.Chtimes(locals[0], now, now); err != nil {
			t.Fatal(err)
		}
		env.setScrapeState(svc, job.ID, ScrapeState{
			Status: scrapeSubmitting, ExternalRef: job.ID, Files: locals,
		})
		restarted := env.restart()
		restarted.PollOnce(context.Background())
		if env.scanCount() != 0 {
			t.Fatalf("unstable file must not be submitted: %d", env.scanCount())
		}
		stored, _ := restarted.GetJob(job.ID)
		if stored.Scrape.Status != scrapeSubmitting {
			t.Fatalf("marker must stay submitting while pending, got %+v", stored.Scrape)
		}
		past := time.Now().Add(-time.Hour)
		if err := os.Chtimes(locals[0], past, past); err != nil {
			t.Fatal(err)
		}
		restarted.PollOnce(context.Background())
		if env.scanCount() != 1 || env.totalTaskCount() != 1 {
			t.Fatalf("expected one task once stable, scans=%d tasks=%d", env.scanCount(), env.totalTaskCount())
		}
	})
}

// TestUncertainSubmitShowsNeedsReviewAndManualRecovery: when the submission
// outcome cannot be determined, the job must surface needs_review instead of
// silently dropping or retrying blindly; the persisted marker makes manual
// recovery safe.
func TestUncertainSubmitShowsNeedsReviewAndManualRecovery(t *testing.T) {
	env := newTestEnv(t, false, 0)
	svc := env.newService()
	job, locals := env.stageLocalDone(svc, 2, "0123456789", true)
	env.setScrapeState(svc, job.ID, ScrapeState{
		Status: scrapeSubmitting, ExternalRef: job.ID, Files: locals,
	})

	realDeps := env.deps()
	failing := realDeps
	failing.LookupScan = func(ctx context.Context, externalRef string, files []string) (taskscan.ExternalScanResult, error) {
		return taskscan.ExternalScanResult{Outcome: taskscan.ExternalScanMissing, ExistingFiles: files}, nil
	}
	failing.SubmitScan = func(ctx context.Context, externalRef string, files []string, presetID string) (taskscan.ExternalScanResult, error) {
		return taskscan.ExternalScanResult{}, errors.New("sqlite busy")
	}
	uncertainSvc := New(failing)
	uncertainSvc.PollOnce(context.Background())
	if env.scanCount() != 0 || env.totalTaskCount() != 0 {
		t.Fatalf("failed submit must not persist a task: scans=%d tasks=%d", env.scanCount(), env.totalTaskCount())
	}
	afterUncertain, _ := uncertainSvc.GetJob(job.ID)
	if afterUncertain.Scrape.Status != scrapeNeedsReview || !strings.Contains(afterUncertain.Scrape.Error, "提交结果不确定") {
		t.Fatalf("expected needs_review on uncertain outcome, got %+v", afterUncertain.Scrape)
	}
	// Safe recovery entry with the real store: confirms absence, then submits
	// the complete multi-file list exactly once.
	recoveredSvc := env.newService()
	recovered, httpErr := recoveredSvc.ScrapeJob(context.Background(), job.ID)
	if httpErr != nil {
		t.Fatalf("recovery scrape: %v", httpErr.Detail)
	}
	if recovered.Scrape.Status != scrapeSubmitted || env.totalTaskCount() != 1 {
		t.Fatalf("expected recovered single task, got %+v tasks=%d", recovered.Scrape, env.totalTaskCount())
	}
	if got := tasks.ToStrings(env.persistedScan(job.ID)["input_files"]); len(got) != 2 {
		t.Fatalf("recovered task files = %v", got)
	}
}

// TestRoutesRemainAdminGuardedForRecoveryEndpoints keeps the auth path check on
// the new/reworked download-manager routes.
func TestRoutesRemainAdminGuardedForRecoveryEndpoints(t *testing.T) {
	tmp := t.TempDir()
	svc := New(Deps{
		DataDir: tmp,
		RequireAdmin: func(r *http.Request) *httpsrv.HTTPError {
			if r.Header.Get("X-Test-Admin") == "1" {
				return nil
			}
			return httpsrv.ErrHTTP(http.StatusForbidden, "需要管理员权限")
		},
	})
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)
	paths := []struct{ method, path string }{
		{http.MethodPost, "/api/download-manager/jobs/gy-x/scrape"},
		{http.MethodPost, "/api/download-manager/jobs/gy-x/refresh"},
		{http.MethodPost, "/api/download-manager/jobs/gy-x/retry"},
		{http.MethodPost, "/api/download-manager/jobs/gy-x/cancel"},
		{http.MethodGet, "/api/download-manager/jobs/gy-x"},
		{http.MethodDelete, "/api/download-manager/jobs/gy-x"},
		{http.MethodPost, "/api/download-manager/jobs/clear"},
	}
	for _, item := range paths {
		req := httptest.NewRequest(item.method, item.path, strings.NewReader("{}"))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s %s without admin = %d, want 403", item.method, item.path, rec.Code)
		}
		req = httptest.NewRequest(item.method, item.path, strings.NewReader("{}"))
		req.Header.Set("X-Test-Admin", "1")
		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code == http.StatusForbidden || rec.Code == http.StatusUnauthorized {
			t.Fatalf("%s %s with admin = %d, want not-403", item.method, item.path, rec.Code)
		}
	}
}

// TestCrossProcessRestartSingleAndMulti runs reconciliation in a real child
// process (fresh tasks.db connection + fresh dlmgr instance reading persisted
// jobs/config) and asserts the actual persisted task row count never misses or
// duplicates. Single file: marker written, no task. Multi file: partial task
// accepted, needs_review without duplicate; child re-runs stay idempotent.
func TestCrossProcessRestartSingleAndMulti(t *testing.T) {
	runChild := func(env *testEnv) {
		t.Helper()
		command := exec.Command(os.Args[0], "-test.run=^TestHelperReconcileProcess$", "-test.count=1")
		command.Env = append(os.Environ(),
			"DLMGR_HELPER_RECONCILE=1",
			"DLMGR_HELPER_DATA_DIR="+env.dataDir,
		)
		out, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("helper child failed: %v\n%s", err, out)
		}
	}

	t.Run("single file marker without task", func(t *testing.T) {
		env := newTestEnv(t, false, 0)
		svc := env.newService()
		job, locals := env.stageLocalDone(svc, 1, "0123456789", true)
		env.setScrapeState(svc, job.ID, ScrapeState{
			Status: scrapeSubmitting, ExternalRef: job.ID, Files: locals,
		})
		runChild(env)
		_ = env.store.Close()
		env.openStore()
		if env.scanCount() != 1 || env.totalTaskCount() != 1 {
			t.Fatalf("expected 1 persisted task after child process, scans=%d tasks=%d", env.scanCount(), env.totalTaskCount())
		}
		verifier := env.newService()
		stored, _ := verifier.GetJob(job.ID)
		if stored.Scrape.Status != scrapeSubmitted || stored.Scrape.TaskID != env.persistedScan(job.ID).ID() {
			t.Fatalf("unexpected scrape state after child recovery: %+v", stored.Scrape)
		}
		// Second child process: no duplicate.
		runChild(env)
		_ = env.store.Close()
		env.openStore()
		if env.totalTaskCount() != 1 {
			t.Fatalf("second child duplicated task: %d", env.totalTaskCount())
		}
	})

	t.Run("multi file partial accept stays needs_review and no duplicate", func(t *testing.T) {
		env := newTestEnv(t, false, 0)
		svc := env.newService()
		job, locals := env.stageLocalDone(svc, 2, "0123456789", true)
		partial, err := env.scanner.SubmitExternalScan(context.Background(), job.ID, locals[:1], "default")
		if err != nil || partial.Outcome != taskscan.ExternalScanCreated {
			t.Fatalf("seed partial task: %+v err=%v", partial, err)
		}
		env.setScrapeState(svc, job.ID, ScrapeState{
			Status: scrapeSubmitting, ExternalRef: job.ID, Files: locals,
		})
		runChild(env)
		runChild(env)
		_ = env.store.Close()
		env.openStore()
		if env.scanCount() != 1 || env.totalTaskCount() != 1 {
			t.Fatalf("partial multi-file must stay at 1 task, scans=%d tasks=%d", env.scanCount(), env.totalTaskCount())
		}
		verifier := env.newService()
		stored, _ := verifier.GetJob(job.ID)
		if stored.Scrape.Status != scrapeNeedsReview || stored.Scrape.TaskID != partial.TaskID {
			t.Fatalf("expected needs_review after child processes, got %+v", stored.Scrape)
		}
	})
}

// TestHelperReconcileProcess is invoked as a subprocess by the cross-process
// test. It acts as a fresh JavSP process: opens tasks.db and the persisted
// jobs/config, runs one poll, and exits.
func TestHelperReconcileProcess(t *testing.T) {
	if os.Getenv("DLMGR_HELPER_RECONCILE") != "1" {
		return
	}
	dataDir := os.Getenv("DLMGR_HELPER_DATA_DIR")
	store, err := tasks.OpenTaskStore(dataDir)
	if err != nil {
		t.Fatalf("helper open task store: %v", err)
	}
	defer store.Close()
	scanner := taskscan.New(taskscan.Deps{DataDir: dataDir, Tasks: store})
	svc := New(Deps{
		DataDir:    dataDir,
		LookupScan: scanner.LookupExternalScan,
		SubmitScan: scanner.SubmitExternalScan,
	})
	svc.PollOnce(context.Background())
}

// TestCreateJobUsesApprovedLinkedDir verifies the job target_dir always comes
// from the pairing-approved linked directory; a client-supplied target_dir in
// the HTTP payload is ignored and can never redirect downloads outside it.
func TestCreateJobUsesApprovedLinkedDir(t *testing.T) {
	env := newTestEnv(t, false, 0)
	svc := env.newService()
	job, _, httpErr := svc.CreateJob(context.Background(), CreateRequest{Magnet: testMagnet})
	if httpErr != nil {
		t.Fatalf("CreateJob: %v", httpErr.Detail)
	}
	if job.TargetDir != env.svcRoot {
		t.Fatalf("target dir = %q, want approved linked dir %q", job.TargetDir, env.svcRoot)
	}
	env.service.mu.Lock()
	lastTarget := env.service.lastCreate["target_dir"]
	env.service.mu.Unlock()
	if lastTarget != env.svcRoot {
		t.Fatalf("service target_dir = %v, want %q", lastTarget, env.svcRoot)
	}

	// Raw HTTP body with an arbitrary target_dir is ignored.
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)
	body := `{"magnet":"magnet:?xt=urn:btih:BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB&dn=ESCAPE","target_dir":"/etc/escape"}`
	req := httptest.NewRequest(http.MethodPost, "/api/download-manager/jobs", strings.NewReader(body))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("HTTP create failed: %d %s", rec.Code, rec.Body.String())
	}
	env.service.mu.Lock()
	secondTarget := env.service.lastCreate["target_dir"]
	env.service.mu.Unlock()
	if secondTarget != env.svcRoot {
		t.Fatalf("client-supplied target_dir leaked to service: %v", secondTarget)
	}
	if env.totalTaskCount() != 0 {
		t.Fatalf("unexpected scan tasks created: %d", env.totalTaskCount())
	}
}
