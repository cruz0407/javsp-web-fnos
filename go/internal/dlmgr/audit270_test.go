package dlmgr

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"javsp-go/internal/taskscan"
)

// --- H2: ledger read/decode failure is read-only, never overwrites history ---

func TestAudit270LedgerReadFailureIsReadOnlyAndRecovers(t *testing.T) {
	env := newTestEnv(t, false, 0)
	svc := env.newService()
	history, _ := env.submit(svc, "magnet:?xt=urn:btih:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA&dn=History")
	before, err := os.ReadFile(filepath.Join(env.dataDir, jobsFileName))
	if err != nil {
		t.Fatal(err)
	}

	deps := env.deps()
	var mu sync.Mutex
	failRead := true
	deps.ReadJobsFile = func(path string) ([]byte, error) {
		mu.Lock()
		failing := failRead
		mu.Unlock()
		if failing {
			return nil, errors.New("simulated read failure")
		}
		return os.ReadFile(path)
	}
	faulty := New(deps)
	if faulty.Settings().LedgerError == "" {
		t.Fatal("read failure must surface a read-only ledger fault")
	}
	if _, _, httpErr := faulty.CreateJob(context.Background(), CreateRequest{Magnet: "magnet:?xt=urn:btih:BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB&dn=Blocked"}); httpErr == nil || httpErr.Status != http.StatusServiceUnavailable {
		t.Fatalf("create during ledger fault = %+v, want 503", httpErr)
	}
	after, err := os.ReadFile(filepath.Join(env.dataDir, jobsFileName))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("ledger bytes changed during read fault:\nbefore=%s\nafter=%s", before, after)
	}
	if env.service.countCreates() != 1 {
		t.Fatalf("create during fault must not reach remote, creates=%d", env.service.countCreates())
	}
	// Recovery: the next write re-reads the original history and keeps both.
	mu.Lock()
	failRead = false
	mu.Unlock()
	created, dedup, httpErr := faulty.CreateJob(context.Background(), CreateRequest{Magnet: "magnet:?xt=urn:btih:BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB&dn=Recovered"})
	if httpErr != nil || dedup || created.ID == "" {
		t.Fatalf("create after read recovery: %+v dedup=%v err=%+v", created, dedup, httpErr)
	}
	restarted := New(env.deps())
	ids := map[string]bool{}
	for _, item := range restarted.Jobs() {
		ids[item.ID] = true
	}
	if !ids[history.ID] || !ids[created.ID] {
		t.Fatalf("history lost after recovery: %v", ids)
	}
}

func TestAudit270LedgerDecodeFailurePreservesFile(t *testing.T) {
	env := newTestEnv(t, false, 0)
	path := filepath.Join(env.dataDir, jobsFileName)
	broken := []byte("{not-json")
	if err := os.WriteFile(path, broken, 0o600); err != nil {
		t.Fatal(err)
	}
	svc := New(env.deps())
	if svc.Settings().LedgerError == "" {
		t.Fatal("decode failure must surface a read-only ledger fault")
	}
	if _, httpErr := svc.ClearJobs(nil); httpErr == nil || httpErr.Status != http.StatusServiceUnavailable {
		t.Fatalf("clear during decode fault = %+v, want 503", httpErr)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != string(broken) {
		t.Fatalf("corrupt ledger was overwritten: %q", raw)
	}
}

// --- H3: persist submit intent first; save errors are reported, not hidden ---

func TestAudit270CreatePersistsIntentBeforeRemoteAndReportsSaveFailure(t *testing.T) {
	t.Run("intent write failure never calls remote", func(t *testing.T) {
		env := newTestEnv(t, false, 0)
		deps := env.deps()
		deps.WriteJobsFile = func(path string, data []byte, perm os.FileMode) error {
			return errors.New("simulated intent write failure")
		}
		svc := New(deps)
		if _, _, httpErr := svc.CreateJob(context.Background(), CreateRequest{Magnet: testMagnet}); httpErr == nil || httpErr.Status != http.StatusServiceUnavailable {
			t.Fatalf("intent save failure = %+v, want 503", httpErr)
		}
		if env.service.countCreates() != 0 {
			t.Fatalf("remote create called despite failed intent persist: %d", env.service.countCreates())
		}
	})

	t.Run("final write failure reports sync pending with reconciliation id and recovers", func(t *testing.T) {
		env := newTestEnv(t, false, 0)
		deps := env.deps()
		writeCalls := 0
		deps.WriteJobsFile = func(path string, data []byte, perm os.FileMode) error {
			writeCalls++
			if writeCalls == 2 {
				return errors.New("simulated final ledger write failure")
			}
			return tasksWriteFile(path, data, perm)
		}
		svc := New(deps)
		_, _, httpErr := svc.CreateJob(context.Background(), CreateRequest{Magnet: testMagnet})
		if httpErr == nil || httpErr.Status != http.StatusServiceUnavailable {
			t.Fatalf("final save failure = %+v, want 503", httpErr)
		}
		if !strings.Contains(httpErr.Detail, "同步待恢复") || !strings.Contains(httpErr.Detail, "对账标识") {
			t.Fatalf("final save failure lacks sync-pending reconciliation hint: %q", httpErr.Detail)
		}
		if env.service.countCreates() != 1 {
			t.Fatalf("create should be called once, got %d", env.service.countCreates())
		}
		// Restart immediately: the persisted intent is still present and the
		// same idempotent key reconciles to the existing remote job.
		restarted := New(env.deps())
		jobs := restarted.Jobs()
		if len(jobs) != 1 || jobs[0].Status != statusCreating {
			t.Fatalf("restart should show one sync-pending intent, got %+v", jobs)
		}
		restarted.PollOnce(context.Background())
		stored := restarted.Jobs()
		if len(stored) != 1 || stored[0].Status == statusCreating || stored[0].ID == "" {
			t.Fatalf("reconcile should adopt the remote job, got %+v", stored)
		}
		if env.service.countCreates() != 2 {
			t.Fatalf("reconcile should re-post the same idempotency key once, creates=%d", env.service.countCreates())
		}
		if env.service.jobCount() != 1 {
			t.Fatalf("idempotent reconcile created duplicate remote jobs: %d", env.service.jobCount())
		}
	})

	t.Run("scrape submitting marker write failure stops submission", func(t *testing.T) {
		env := newTestEnv(t, false, 0)
		svc := env.newService()
		job, _ := env.stageLocalDone(svc, 1, "0123456789", true)
		deps := env.deps()
		fail := true
		var mu sync.Mutex
		deps.WriteJobsFile = func(path string, data []byte, perm os.FileMode) error {
			mu.Lock()
			doFail := fail
			mu.Unlock()
			if doFail {
				return errors.New("simulated marker write failure")
			}
			return tasksWriteFile(path, data, perm)
		}
		faulty := New(deps)
		_, httpErr := faulty.ScrapeJob(context.Background(), job.ID)
		if httpErr == nil || httpErr.Status != http.StatusServiceUnavailable || !strings.Contains(httpErr.Detail, "未提交扫描任务") {
			t.Fatalf("marker write failure = %+v, want 503 without submission", httpErr)
		}
		if env.scanCount() != 0 || env.totalTaskCount() != 0 {
			t.Fatalf("scan submitted despite marker save failure: scans=%d tasks=%d", env.scanCount(), env.totalTaskCount())
		}
		mu.Lock()
		fail = false
		mu.Unlock()
		recovered, httpErr := faulty.ScrapeJob(context.Background(), job.ID)
		if httpErr != nil || recovered.Scrape.Status != scrapeSubmitted || env.scanCount() != 1 {
			t.Fatalf("manual scrape after recovery = %+v err=%+v scans=%d", recovered.Scrape, httpErr, env.scanCount())
		}
	})
}

// --- H4: retry in-flight blocks clear and response is never an empty success ---

func TestAudit270RetryInflightBlocksClear(t *testing.T) {
	env := newTestEnv(t, false, 0)
	svc := env.newService()
	job, _ := env.submit(svc, testMagnet)
	env.service.setJob(t, job.ID, func(sj *ServiceJob) {
		sj.Status = statusFailed
		sj.LastError = "下载失败"
		sj.CanRetry = true
	})
	if _, httpErr := svc.RefreshJob(context.Background(), job.ID); httpErr != nil {
		t.Fatal(httpErr.Detail)
	}
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	env.service.setRetryGate(entered, release)
	done := make(chan struct {
		job    PublicJob
		status int
		detail string
	}, 1)
	go func() {
		j, e := svc.RetryJob(context.Background(), job.ID)
		status, detail := 0, ""
		if e != nil {
			status, detail = e.Status, e.Detail
		}
		done <- struct {
			job    PublicJob
			status int
			detail string
		}{j, status, detail}
	}()
	<-entered

	bulk, httpErr := svc.ClearJobs([]string{job.ID})
	if httpErr != nil {
		t.Fatalf("bulk clear during retry: %+v", httpErr)
	}
	if len(bulk.Cleared) != 0 || len(bulk.Skipped) != 1 || !strings.Contains(bulk.Skipped[0].Reason, "处理中") {
		t.Fatalf("bulk clear during retry should skip in-flight job: %+v", bulk)
	}
	if _, httpErr := svc.ClearJob(job.ID); httpErr == nil || httpErr.Status != http.StatusConflict {
		t.Fatalf("single clear during retry = %+v, want 409", httpErr)
	}
	if _, httpErr := svc.GetJob(job.ID); httpErr != nil {
		t.Fatalf("in-flight retry job was removed: %+v", httpErr)
	}
	close(release)
	out := <-done
	if out.status != 0 {
		t.Fatalf("retry returned error: %d %s", out.status, out.detail)
	}
	if out.job.ID != job.ID || out.job.Status != statusDownloading || out.job.UpdatedAt == 0 {
		t.Fatalf("retry returned empty or stale job: %+v", out.job)
	}
}

// --- H5: service identity isolates dedup, polling and operations ---

func TestAudit270ServiceSwitchIsolatesOldJobs(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, false, 0)
	svc := env.newService()
	oldJob, _, err := svc.CreateJob(ctx, CreateRequest{
		Magnet: testMagnet, Name: "ABC-123",
		Selection: Selection{FileIndexes: []int{0}}, WrapFolder: true,
	})
	if err != nil {
		t.Fatalf("old service create: %+v", err)
	}
	if _, httpErr := svc.Disconnect(ctx); httpErr != nil {
		t.Fatalf("disconnect A: %+v", httpErr)
	}

	serviceB := newFakeService()
	serviceB.mu.Lock()
	serviceB.seq = 100
	serviceB.mu.Unlock()
	serverB := httptest.NewServer(serviceB)
	defer serverB.Close()
	if _, httpErr := svc.StartPair(ctx, serverB.URL); httpErr != nil {
		t.Fatalf("start pair B: %+v", httpErr)
	}
	if serviceB.approvePending(env.svcRoot) == "" {
		t.Fatal("no pending B pair request")
	}
	if snapshot, httpErr := svc.PollPair(ctx); httpErr != nil || !snapshot.Connected {
		t.Fatalf("poll pair B: %+v %+v", snapshot, httpErr)
	}

	created, dedup, httpErr := svc.CreateJob(ctx, CreateRequest{
		Magnet: testMagnet, Name: "ABC-123",
		Selection: Selection{FileIndexes: []int{0}}, WrapFolder: true,
	})
	if httpErr != nil || dedup || created.ID == oldJob.ID || created.ID == "" {
		t.Fatalf("same submission on B must create independently: %+v dedup=%v err=%+v", created, dedup, httpErr)
	}
	if serviceB.countCreates() != 1 {
		t.Fatalf("service B create count = %d, want 1", serviceB.countCreates())
	}
	if _, httpErr := svc.RefreshJob(ctx, oldJob.ID); httpErr == nil || httpErr.Status != http.StatusConflict {
		t.Fatalf("old service job refresh = %+v, want 409", httpErr)
	}
	if _, httpErr := svc.RetryJob(ctx, oldJob.ID); httpErr == nil || httpErr.Status != http.StatusConflict {
		t.Fatalf("old service job retry = %+v, want 409", httpErr)
	}
	svc.PollOnce(ctx)
	for _, called := range serviceB.getCallList() {
		if called == oldJob.ID {
			t.Fatalf("service B polled old service job %s", oldJob.ID)
		}
	}
	// Old active record can be explicitly archived after switching services.
	if res, httpErr := svc.ClearJob(oldJob.ID); httpErr != nil || len(res.Cleared) != 1 {
		t.Fatalf("archive old service job = %+v err=%+v", res, httpErr)
	}
}

func TestAudit270ServiceSwitchHandlesReusedRemoteJobID(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, false, 0)
	svc := env.newService()
	oldJob, _, err := svc.CreateJob(ctx, CreateRequest{
		Magnet: testMagnet, Name: "ABC-123",
		Selection: Selection{FileIndexes: []int{0}}, WrapFolder: true,
	})
	if err != nil {
		t.Fatalf("old service create: %+v", err)
	}
	if _, httpErr := svc.Disconnect(ctx); httpErr != nil {
		t.Fatalf("disconnect A: %+v", httpErr)
	}
	serviceB := newFakeService() // seq starts at 0: same remote id as service A
	serverB := httptest.NewServer(serviceB)
	defer serverB.Close()
	if _, httpErr := svc.StartPair(ctx, serverB.URL); httpErr != nil {
		t.Fatalf("start pair B: %+v", httpErr)
	}
	if serviceB.approvePending(env.svcRoot) == "" {
		t.Fatal("no pending B pair request")
	}
	if snapshot, httpErr := svc.PollPair(ctx); httpErr != nil || !snapshot.Connected {
		t.Fatalf("poll pair B: %+v %+v", snapshot, httpErr)
	}
	created, dedup, httpErr := svc.CreateJob(ctx, CreateRequest{
		Magnet: testMagnet, Name: "ABC-123",
		Selection: Selection{FileIndexes: []int{0}}, WrapFolder: true,
	})
	if httpErr != nil || dedup || created.ID == oldJob.ID {
		t.Fatalf("reused remote id must stay isolated locally: %+v dedup=%v err=%+v", created, dedup, httpErr)
	}
	jobs := svc.Jobs()
	if len(jobs) != 2 {
		t.Fatalf("expected two isolated local records, got %+v", jobs)
	}
	byID := map[string]PublicJob{}
	for _, item := range jobs {
		byID[item.ID] = item
	}
	if !byID[oldJob.ID].ServiceMismatch || byID[created.ID].ServiceMismatch {
		t.Fatalf("service ownership flags wrong: old=%+v new=%+v", byID[oldJob.ID], byID[created.ID])
	}
	if res, httpErr := svc.ClearJob(oldJob.ID); httpErr != nil || len(res.Cleared) != 1 {
		t.Fatalf("archive old record: %+v %+v", res, httpErr)
	}
	if _, httpErr := svc.GetJob(created.ID); httpErr != nil {
		t.Fatalf("new service record lost while archiving old: %+v", httpErr)
	}
}

func TestAudit270SameServiceReconnectReusesJobs(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, false, 0)
	svc := env.newService()
	first, _ := env.submit(svc, testMagnet)
	if _, httpErr := svc.Disconnect(ctx); httpErr != nil {
		t.Fatalf("disconnect: %+v", httpErr)
	}
	if _, httpErr := svc.StartPair(ctx, env.server.URL); httpErr != nil {
		t.Fatalf("reconnect pair: %+v", httpErr)
	}
	if env.service.approvePending(env.svcRoot) == "" {
		t.Fatal("no pending pair request after reconnect")
	}
	if snapshot, httpErr := svc.PollPair(ctx); httpErr != nil || !snapshot.Connected {
		t.Fatalf("reconnect poll: %+v %+v", snapshot, httpErr)
	}
	again, dedup, httpErr := svc.CreateJob(ctx, CreateRequest{Magnet: testMagnet})
	if httpErr != nil || !dedup || again.ID != first.ID {
		t.Fatalf("same service reconnect should dedup: %+v dedup=%v err=%+v", again, dedup, httpErr)
	}
	if env.service.countCreates() != 1 {
		t.Fatalf("reconnect duplicated remote create: %d", env.service.countCreates())
	}
	if _, httpErr := svc.RefreshJob(ctx, first.ID); httpErr != nil {
		t.Fatalf("same service reconnect refresh failed: %+v", httpErr)
	}
}

// --- M1: idempotency key uses the selection set, independent of order ---

func TestAudit270IdempotencyKeySortsSelectionSet(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, false, 0)
	svc := env.newService()
	magnet := "magnet:?xt=urn:btih:DDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDD&dn=Order"
	first, dedup, httpErr := svc.CreateJob(ctx, CreateRequest{
		Magnet: magnet, Name: "Order",
		Selection: Selection{FileIndexes: []int{2, 1}},
	})
	if httpErr != nil || dedup {
		t.Fatalf("first unordered submit: %+v dedup=%v err=%+v", first, dedup, httpErr)
	}
	second, dedup, httpErr := svc.CreateJob(ctx, CreateRequest{
		Magnet: magnet, Name: "Order",
		Selection: Selection{FileIndexes: []int{1, 2}},
	})
	if httpErr != nil || !dedup || second.ID != first.ID {
		t.Fatalf("reordered index selection should dedup: %+v dedup=%v err=%+v", second, dedup, httpErr)
	}
	magnetNames := "magnet:?xt=urn:btih:EEEEEEEEEEEEEEEEEEEEEEEEEEEEEEEEEEEEEEEE&dn=Names"
	n1, dedup, httpErr := svc.CreateJob(ctx, CreateRequest{
		Magnet: magnetNames, Name: "Names",
		Selection: Selection{FileNames: []string{"b.mp4", "a.mp4"}},
	})
	if httpErr != nil || dedup {
		t.Fatalf("first unordered names: %+v dedup=%v err=%+v", n1, dedup, httpErr)
	}
	n2, dedup, httpErr := svc.CreateJob(ctx, CreateRequest{
		Magnet: magnetNames, Name: "Names",
		Selection: Selection{FileNames: []string{"a.mp4", "b.mp4"}},
	})
	if httpErr != nil || !dedup || n2.ID != n1.ID {
		t.Fatalf("reordered names selection should dedup: %+v dedup=%v err=%+v", n2, dedup, httpErr)
	}
	if env.service.countCreates() != 2 {
		t.Fatalf("expected 2 remote creates total, got %d", env.service.countCreates())
	}
}

// --- M2: manual scrape blocked by stability gate is persisted and resumed ---

func TestAudit270ManualScrapePendingAcrossStabilityWindow(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, false, 60)
	svc := env.newService()
	job, locals := env.stageLocalDone(svc, 1, "0123456789", false)
	pending, httpErr := svc.ScrapeJob(ctx, job.ID)
	if httpErr != nil {
		t.Fatalf("manual scrape pending returned error: %+v", httpErr)
	}
	if !pending.Scrape.ManualPending || !strings.Contains(pending.Scrape.Error, "尚未提交") {
		t.Fatalf("manual scrape pending must be explicit: %+v", pending.Scrape)
	}
	if env.scanCount() != 0 {
		t.Fatalf("recent file must not be scraped: %d", env.scanCount())
	}
	restarted := env.restart()
	stored, _ := restarted.GetJob(job.ID)
	if !stored.Scrape.ManualPending || !strings.Contains(stored.Scrape.Error, "尚未提交") {
		t.Fatalf("manual pending intent did not persist: %+v", stored.Scrape)
	}
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(locals[0], past, past); err != nil {
		t.Fatal(err)
	}
	// Auto scrape stays off; the persisted manual intent alone drives submit.
	restarted.PollOnce(ctx)
	if env.scanCount() != 1 || env.totalTaskCount() != 1 {
		t.Fatalf("manual pending did not submit once after stability: scans=%d tasks=%d", env.scanCount(), env.totalTaskCount())
	}
	final, _ := restarted.GetJob(job.ID)
	if final.Scrape.Status != scrapeSubmitted || final.Scrape.ManualPending {
		t.Fatalf("unexpected final scrape state: %+v", final.Scrape)
	}
}

// --- M3: failed job lookup error then confirmed missing ends cleanly ---

func TestAudit270FailedJobMissingLookupEndsReconciliation(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, false, 0)
	svc := env.newService()
	job, locals := env.stageLocalDone(svc, 1, "0123456789", true)
	svc.mu.Lock()
	cur := svc.jobs[job.ID]
	cur.Status = statusFailed
	cur.Scrape = ScrapeState{Status: scrapeSubmitting, ExternalRef: job.ID, Files: locals}
	cur.UpdatedAt = nowUnix(svc.deps.Now)
	if err := svc.saveJobsErrLocked(); err != nil {
		svc.mu.Unlock()
		t.Fatal(err)
	}
	svc.mu.Unlock()

	deps := env.deps()
	lookups := 0
	deps.LookupScan = func(ctx context.Context, externalRef string, files []string) (taskscan.ExternalScanResult, error) {
		lookups++
		if lookups == 1 {
			return taskscan.ExternalScanResult{}, errors.New("temporary lookup error")
		}
		return taskscan.ExternalScanResult{Outcome: taskscan.ExternalScanMissing, ExistingFiles: files}, nil
	}
	faulty := New(deps)
	faulty.PollOnce(ctx)
	first, _ := faulty.GetJob(job.ID)
	if first.Scrape.Status != scrapeNeedsReview || !strings.Contains(first.Scrape.Error, "无法核对") {
		t.Fatalf("first lookup error should stay needs_review: %+v", first.Scrape)
	}
	faulty.PollOnce(ctx)
	second, _ := faulty.GetJob(job.ID)
	if second.Scrape.Status != scrapeFailed {
		t.Fatalf("confirmed missing failed job should end as scrape failed, got %+v", second.Scrape)
	}
	if _, httpErr := faulty.ClearJob(job.ID); httpErr != nil {
		t.Fatalf("reconciled failed job should be clearable: %+v", httpErr)
	}
}

// --- logic 05: a late GET response must not roll back cancel ---

func TestAudit270LateGetCannotRollbackCancel(t *testing.T) {
	for _, mode := range []string{"active-list", "single-refresh", "poll-once"} {
		t.Run(mode, func(t *testing.T) {
			env := newTestEnv(t, false, 0)
			svc := env.newService()
			read := make(chan struct{})
			release := make(chan struct{})
			done := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				status := statusCancelled
				if r.Method == http.MethodGet {
					status = statusDownloading
					close(read)
					<-release
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"job": ServiceJob{JobID: "sample", Status: status}})
			}))
			defer server.Close()
			svc.mu.Lock()
			svc.cfg.ServiceURL = server.URL
			svc.cfg.ServiceIdentity = "audit-service"
			svc.client = newServiceClient(svc.cfg, server.Client())
			svc.jobs["sample"] = &Job{ID: "sample", Status: statusDownloading, ServiceIdentity: "audit-service", Scrape: ScrapeState{Status: scrapeNone}}
			svc.mu.Unlock()
			go func() {
				defer close(done)
				switch mode {
				case "active-list":
					svc.RefreshActiveJobs(context.Background())
				case "single-refresh":
					_, _ = svc.RefreshJob(context.Background(), "sample")
				case "poll-once":
					svc.PollOnce(context.Background())
				}
			}()
			<-read
			cancelled, httpErr := svc.CancelJob(context.Background(), "sample")
			if httpErr != nil || cancelled.Status != statusCancelled {
				t.Fatalf("cancel: %+v %+v", cancelled, httpErr)
			}
			close(release)
			<-done
			after, _ := svc.GetJob("sample")
			if after.Status != statusCancelled {
				t.Fatalf("late GET rolled back cancel: %s", after.Status)
			}
			restarted := env.restart()
			persisted, _ := restarted.GetJob("sample")
			if persisted.Status != statusCancelled {
				t.Fatalf("late GET persisted downloading after cancel: %s", persisted.Status)
			}
		})
	}
}

func (f *fakeService) countCreates() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.createCalls
}

func (f *fakeService) jobCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.jobs)
}

func (f *fakeService) getCallList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.getCalls...)
}

func tasksWriteFile(path string, data []byte, perm os.FileMode) error {
	tmp := path + ".audit-tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
