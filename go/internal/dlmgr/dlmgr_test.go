package dlmgr

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"javsp-go/internal/httpsrv"
	"javsp-go/internal/tasks"
	"javsp-go/internal/taskscan"
)

const testToken = "secret-integration-token"

type fakeService struct {
	mu          sync.Mutex
	token       string
	jobs        map[string]*ServiceJob
	order       []string
	createCalls int
	getCalls    []string
	retryCalls  []string
	cancelCalls []string
	failGet     bool
	seq         int
	lastCreate  map[string]any
}

func newFakeService() *fakeService {
	return &fakeService{token: testToken, jobs: map[string]*ServiceJob{}}
}

func (f *fakeService) cloneLocked(job *ServiceJob) ServiceJob {
	copied := *job
	copied.Files = append([]ServiceFile{}, job.Files...)
	return copied
}

func (f *fakeService) writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func (f *fakeService) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.TrimSpace(r.Header.Get("X-Integration-Token")) != f.token {
		f.writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "未授权", "code": "unauthorized"})
		return
	}
	path := r.URL.Path
	if r.Method == http.MethodGet && path == "/api/integration/health" {
		f.writeJSON(w, http.StatusOK, map[string]any{"enabled": true, "version": "1.2.18", "api": "guangyapan-download-integration/v1"})
		return
	}
	if r.Method == http.MethodPost && path == "/api/integration/jobs" {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.createCalls++
		f.lastCreate = body
		key, _ := body["idempotency_key"].(string)
		for _, id := range f.order {
			existing := f.jobs[id]
			if existing.IdempotencyKey == key {
				f.writeJSON(w, http.StatusOK, map[string]any{"job": f.cloneLocked(existing), "deduplicated": true})
				return
			}
		}
		f.seq++
		id := fmt.Sprintf("gy-test-%d", f.seq)
		name, _ := body["name"].(string)
		target, _ := body["target_dir"].(string)
		job := &ServiceJob{
			JobID:          id,
			IdempotencyKey: key,
			Name:           name,
			Status:         statusCloudPending,
			TargetDir:      target,
			LandingDir:     target + "/" + id,
			CreatedAt:      float64(time.Now().Unix()),
			UpdatedAt:      float64(time.Now().Unix()),
			Files:          []ServiceFile{},
		}
		f.jobs[id] = job
		f.order = append(f.order, id)
		f.writeJSON(w, http.StatusCreated, map[string]any{"job": f.cloneLocked(job), "deduplicated": false})
		return
	}
	if r.Method == http.MethodGet && strings.HasPrefix(path, "/api/integration/jobs/") {
		id := strings.TrimPrefix(path, "/api/integration/jobs/")
		f.mu.Lock()
		f.getCalls = append(f.getCalls, id)
		fail := f.failGet
		job := f.jobs[id]
		var copied ServiceJob
		if job != nil {
			copied = f.cloneLocked(job)
		}
		f.mu.Unlock()
		if fail {
			f.writeJSON(w, http.StatusBadGateway, map[string]any{"error": "服务不可用", "code": "upstream"})
			return
		}
		if job == nil {
			f.writeJSON(w, http.StatusNotFound, map[string]any{"error": "作业不存在", "code": "not_found"})
			return
		}
		f.writeJSON(w, http.StatusOK, map[string]any{"job": copied})
		return
	}
	if r.Method == http.MethodPost && strings.HasSuffix(path, "/retry") && strings.HasPrefix(path, "/api/integration/jobs/") {
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/api/integration/jobs/"), "/retry")
		f.mu.Lock()
		defer f.mu.Unlock()
		f.retryCalls = append(f.retryCalls, id)
		job := f.jobs[id]
		if job == nil {
			f.writeJSON(w, http.StatusNotFound, map[string]any{"error": "作业不存在", "code": "not_found"})
			return
		}
		job.Status = statusDownloading
		job.LastError = ""
		job.CanRetry = false
		f.writeJSON(w, http.StatusOK, map[string]any{"job": f.cloneLocked(job)})
		return
	}
	if r.Method == http.MethodPost && strings.HasSuffix(path, "/cancel") && strings.HasPrefix(path, "/api/integration/jobs/") {
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/api/integration/jobs/"), "/cancel")
		f.mu.Lock()
		defer f.mu.Unlock()
		f.cancelCalls = append(f.cancelCalls, id)
		job := f.jobs[id]
		if job == nil {
			f.writeJSON(w, http.StatusNotFound, map[string]any{"error": "作业不存在", "code": "not_found"})
			return
		}
		job.Status = statusCancelled
		job.CanRetry = false
		f.writeJSON(w, http.StatusOK, map[string]any{"job": f.cloneLocked(job)})
		return
	}
	f.writeJSON(w, http.StatusNotFound, map[string]any{"error": "接口不存在", "code": "not_found"})
}

func (f *fakeService) setJob(t *testing.T, id string, mutate func(*ServiceJob)) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	job := f.jobs[id]
	if job == nil {
		t.Fatalf("fake service job %s not found", id)
	}
	mutate(job)
	job.UpdatedAt = float64(time.Now().Unix())
}

func (f *fakeService) snapshot(id string) ServiceJob {
	f.mu.Lock()
	defer f.mu.Unlock()
	job := f.jobs[id]
	if job == nil {
		return ServiceJob{}
	}
	return f.cloneLocked(job)
}

type testEnv struct {
	t         *testing.T
	tmp       string
	dataDir   string
	service   *fakeService
	server    *httptest.Server
	localRoot string
	svcRoot   string
	store     *tasks.TaskStore
	scanner   *taskscan.Service
	stageSeq  int
}

func newTestEnv(t *testing.T, autoScrape bool, stability int) *testEnv {
	t.Helper()
	tmp := t.TempDir()
	env := &testEnv{
		t:         t,
		tmp:       tmp,
		dataDir:   filepath.Join(tmp, "data"),
		service:   newFakeService(),
		localRoot: filepath.Join(tmp, "local", "guangya"),
		svcRoot:   "/vol1/downloads/guangya",
	}
	if err := os.MkdirAll(env.dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	env.openStore()
	env.server = httptest.NewServer(env.service)
	t.Cleanup(env.server.Close)
	env.configure(autoScrape, stability)
	return env
}

// openStore opens a real tasks.db (SQLite) for the taskscan service so every
// scan assertion counts actual persisted task rows, not mock callbacks.
func (e *testEnv) openStore() {
	e.t.Helper()
	store, err := tasks.OpenTaskStore(e.dataDir)
	if err != nil {
		e.t.Fatalf("open task store: %v", err)
	}
	e.store = store
	e.t.Cleanup(func() { _ = store.Close() })
	e.scanner = taskscan.New(taskscan.Deps{DataDir: e.dataDir, Tasks: store})
}

// restart closes/reopens tasks.db from disk and builds a fresh dlmgr Service
// from the persisted JSON files (equivalent to a process restart).
func (e *testEnv) restart() *Service {
	e.t.Helper()
	_ = e.store.Close()
	e.openStore()
	return e.newService()
}

func (e *testEnv) deps() Deps {
	return Deps{
		DataDir:    e.dataDir,
		LookupScan: e.scanner.LookupExternalScan,
		SubmitScan: e.scanner.SubmitExternalScan,
	}
}

func (e *testEnv) configure(autoScrape bool, stability int) {
	e.t.Helper()
	svc := New(e.deps())
	yes := true
	_, httpErr := svc.UpdateSettings(SettingsUpdate{
		Enabled:             &yes,
		ServiceURL:          &e.server.URL,
		Token:               strPtr(testToken),
		RootMap:             &[]PathMapping{{ServicePath: e.svcRoot, LocalPath: e.localRoot}},
		ServiceTargetDir:    strPtr(e.svcRoot + "/magnet"),
		AutoScrape:          &autoScrape,
		PresetID:            strPtr("default"),
		StabilitySeconds:    &stability,
		PollIntervalSeconds: intPtr(60),
	})
	if httpErr != nil {
		e.t.Fatalf("configure failed: %v", httpErr.Detail)
	}
}

func (e *testEnv) newService() *Service {
	return New(e.deps())
}

func (e *testEnv) submit(svc *Service, magnet string) (PublicJob, bool) {
	e.t.Helper()
	job, dedup, httpErr := svc.CreateJob(context.Background(), CreateRequest{Magnet: magnet})
	if httpErr != nil {
		e.t.Fatalf("CreateJob failed: %v", httpErr.Detail)
	}
	return job, dedup
}

// scanCount counts real persisted scan tasks carrying a stable external_ref.
func (e *testEnv) scanCount() int {
	e.t.Helper()
	var count int
	if err := e.store.DB().QueryRow(
		`SELECT COUNT(*) FROM tasks WHERE coalesce(json_extract(payload,'$.external_ref'),'') != ''`).Scan(&count); err != nil {
		e.t.Fatalf("count persisted scans: %v", err)
	}
	return count
}

// totalTaskCount counts every persisted task row in tasks.db.
func (e *testEnv) totalTaskCount() int {
	e.t.Helper()
	var count int
	if err := e.store.DB().QueryRow(`SELECT COUNT(*) FROM tasks`).Scan(&count); err != nil {
		e.t.Fatalf("count persisted tasks: %v", err)
	}
	return count
}

// persistedScans returns the real tasks.db rows for an external ref.
func (e *testEnv) persistedScans(ref string) []tasks.Task {
	e.t.Helper()
	found, err := e.store.FindByExternalRef(context.Background(), ref)
	if err != nil {
		e.t.Fatalf("find persisted scans: %v", err)
	}
	return found
}

func (e *testEnv) persistedScan(ref string) tasks.Task {
	e.t.Helper()
	found := e.persistedScans(ref)
	if len(found) != 1 {
		e.t.Fatalf("expected exactly 1 persisted scan for %s, got %d", ref, len(found))
	}
	return found[0]
}

// setScrapeState directly rewrites the persisted scrape marker to simulate a
// crash at a specific point (after marker write, before ack, partial accept).
func (e *testEnv) setScrapeState(svc *Service, jobID string, state ScrapeState) {
	e.t.Helper()
	svc.mu.Lock()
	defer svc.mu.Unlock()
	job := svc.jobs[jobID]
	if job == nil {
		e.t.Fatalf("job %s not found", jobID)
	}
	job.Scrape = state
	job.UpdatedAt = nowUnix(svc.deps.Now)
	svc.saveJobsLocked()
}

func strPtr(v string) *string { return &v }
func intPtr(v int) *int       { return &v }
func boolPtr(v bool) *bool    { return &v }

const testMagnet = "magnet:?xt=urn:btih:0123456789ABCDEF0123456789ABCDEF01234567&dn=ABC-123"

func (e *testEnv) writeLocalFile(job PublicJob, content string, old bool) string {
	e.t.Helper()
	if len(job.Files) == 0 {
		e.t.Fatalf("job has no files")
	}
	local := job.Files[0].LocalPath
	if local == "" {
		e.t.Fatalf("job file has no local path: %+v", job.Files[0])
	}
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
	return local
}

func (e *testEnv) markLocalDone(svc *Service, serviceJobID, content string) PublicJob {
	e.t.Helper()
	servicePath := e.svcRoot + "/magnet/" + serviceJobID + "/ABC-123.mp4"
	local := filepath.Join(e.localRoot, "magnet", serviceJobID, "ABC-123.mp4")
	if err := os.MkdirAll(filepath.Dir(local), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(local, []byte(content), 0o644); err != nil {
		e.t.Fatal(err)
	}
	past := time.Now().Add(-time.Hour)
	_ = os.Chtimes(local, past, past)
	e.service.setJob(e.t, serviceJobID, func(sj *ServiceJob) {
		sj.Status = statusLocalDone
		sj.Files = []ServiceFile{{
			FileID:       "f1",
			FileName:     "ABC-123.mp4",
			Size:         int64(len(content)),
			Path:         servicePath,
			State:        "verified",
			VerifiedSize: int64(len(content)),
		}}
	})
	refreshed, httpErr := svc.RefreshJob(context.Background(), serviceJobID)
	if httpErr != nil {
		e.t.Fatalf("RefreshJob failed: %v", httpErr.Detail)
	}
	return refreshed
}

func TestSettingsDefaultDisabledAndTokenHidden(t *testing.T) {
	tmp := t.TempDir()
	svc := New(Deps{DataDir: tmp})
	settings := svc.Settings()
	if settings.Enabled {
		t.Fatal("download manager must be disabled by default")
	}
	if settings.TokenSet {
		t.Fatal("token should not be set by default")
	}
	url := "http://127.0.0.1:8998"
	_, httpErr := svc.UpdateSettings(SettingsUpdate{
		Enabled:    boolPtr(true),
		ServiceURL: &url,
		Token:      strPtr("top-secret"),
		RootMap:    &[]PathMapping{{ServicePath: "/vol1/drop", LocalPath: filepath.Join(tmp, "drop")}},
	})
	if httpErr != nil {
		t.Fatalf("update failed: %v", httpErr.Detail)
	}
	out := svc.Settings()
	if !out.TokenSet || out.TokenSet == false {
		t.Fatal("token_set should be true")
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), "top-secret") {
		t.Fatal("token leaked in public settings")
	}
	// empty token in a later update keeps the stored token
	_, httpErr = svc.UpdateSettings(SettingsUpdate{AutoScrape: boolPtr(true), Token: strPtr("")})
	if httpErr != nil {
		t.Fatalf("update failed: %v", httpErr.Detail)
	}
	svc.mu.Lock()
	if svc.cfg.Token != "top-secret" {
		t.Fatalf("token should be preserved, got %q", svc.cfg.Token)
	}
	svc.mu.Unlock()
	// invalid config rejected
	bad := "not-a-url"
	_, httpErr = svc.UpdateSettings(SettingsUpdate{ServiceURL: &bad})
	if httpErr == nil {
		t.Fatal("invalid service_url should be rejected")
	}
}

func TestCreateDisabledAndAuthGuard(t *testing.T) {
	tmp := t.TempDir()
	svc := New(Deps{DataDir: tmp})
	_, _, httpErr := svc.CreateJob(context.Background(), CreateRequest{Magnet: testMagnet})
	if httpErr == nil || httpErr.Status != http.StatusForbidden {
		t.Fatalf("expected 403 when disabled, got %+v", httpErr)
	}

	// route-level admin guard
	svc.deps.RequireAdmin = func(r *http.Request) *httpsrv.HTTPError {
		if r.Header.Get("X-Test-Admin") == "1" {
			return nil
		}
		return httpsrv.ErrHTTP(http.StatusForbidden, "需要管理员权限")
	}
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)
	req := httptest.NewRequest(http.MethodGet, "/api/download-manager/settings", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without admin, got %d", rec.Code)
	}
	req = httptest.NewRequest(http.MethodGet, "/api/download-manager/settings", nil)
	req.Header.Set("X-Test-Admin", "1")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with admin, got %d", rec.Code)
	}
}

func TestSubmitDedupAndTokenHeader(t *testing.T) {
	env := newTestEnv(t, false, 0)
	svc := env.newService()
	job, dedup := env.submit(svc, testMagnet)
	if dedup {
		t.Fatal("first submission must not be deduplicated")
	}
	if job.Status != statusCloudPending {
		t.Fatalf("expected cloud_pending, got %s", job.Status)
	}
	if job.Name != "ABC-123" {
		t.Fatalf("expected name from magnet dn, got %q", job.Name)
	}
	if len(job.Files) != 0 {
		t.Fatal("cloud pending job must not expose files")
	}
	// second submit with same magnet is local idempotent: no second service call
	job2, dedup2 := env.submit(svc, testMagnet)
	if !dedup2 || job2.ID != job.ID {
		t.Fatalf("expected local dedup, got %+v dedup=%v", job2, dedup2)
	}
	env.service.mu.Lock()
	createCalls := env.service.createCalls
	lastCreate := env.service.lastCreate
	env.service.mu.Unlock()
	if createCalls != 1 {
		t.Fatalf("expected 1 service create call, got %d", createCalls)
	}
	if lastCreate["idempotency_key"] == "" || lastCreate["target_dir"] != env.svcRoot+"/magnet" {
		t.Fatalf("unexpected create body: %+v", lastCreate)
	}
	// service token not exposed in public job
	raw, _ := json.Marshal(job)
	if strings.Contains(string(raw), testToken) || strings.Contains(string(raw), "magnet:") {
		t.Fatal("public job leaked token or magnet")
	}
}

func TestCloudDoneIsNotLocalDoneAndScrapeOnce(t *testing.T) {
	env := newTestEnv(t, true, 0)
	svc := env.newService()
	job, _ := env.submit(svc, testMagnet)

	// cloud done but local not on disk: no scrape, no verified files
	env.service.setJob(t, job.ID, func(sj *ServiceJob) {
		sj.Status = statusCloudDone
		sj.Files = []ServiceFile{{FileID: "f1", FileName: "ABC-123.mp4", Size: 10, Path: "", State: "pending"}}
	})
	refreshed, httpErr := svc.RefreshJob(context.Background(), job.ID)
	if httpErr != nil {
		t.Fatal(httpErr.Detail)
	}
	if refreshed.Status != statusCloudDone {
		t.Fatalf("expected cloud_done, got %s", refreshed.Status)
	}
	if env.scanCount() != 0 {
		t.Fatal("must not scrape before local completion")
	}

	// local done: write file and update fake service manifest
	doneJob := env.markLocalDone(svc, job.ID, "0123456789")
	local := doneJob.Files[0].LocalPath
	if len(refreshed.Files) == 0 {
		t.Fatal("expected files after refresh")
	}
	if env.scanCount() != 1 || env.totalTaskCount() != 1 {
		t.Fatalf("expected exactly one persisted scan task, scans=%d tasks=%d", env.scanCount(), env.totalTaskCount())
	}
	scanTask := env.persistedScan(job.ID)
	gotFiles := tasks.ToStrings(scanTask["input_files"])
	if len(gotFiles) != 1 || filepath.Clean(gotFiles[0]) != filepath.Clean(local) {
		t.Fatalf("scan files mismatch: got %v want %s", gotFiles, local)
	}
	if scanTask.String("preset_id") != "default" {
		t.Fatalf("unexpected preset %q", scanTask.String("preset_id"))
	}
	if !tasks.ToBool(scanTask["skip_scraped"]) {
		t.Fatalf("external scan must keep skip_scraped=true: %+v", scanTask)
	}
	stored, _ := svc.GetJob(job.ID)
	if stored.Status != statusLocalDone || stored.Scrape.Status != scrapeSubmitted || stored.Scrape.TaskID != scanTask.ID() {
		t.Fatalf("unexpected scrape state: %+v (task=%s)", stored.Scrape, scanTask.ID())
	}
	if !stored.Scrape.Reused {
		// Created on first reconciliation; Reused=false is correct for creation.
	}

	// repeated refresh/poll must not scrape again
	if _, httpErr := svc.RefreshJob(context.Background(), job.ID); httpErr != nil {
		t.Fatal(httpErr.Detail)
	}
	svc.PollOnce(context.Background())
	if env.scanCount() != 1 {
		t.Fatalf("duplicate scrape detected: %d", env.scanCount())
	}
	// manual scrape endpoint is idempotent too
	if _, httpErr := svc.ScrapeJob(context.Background(), job.ID); httpErr != nil {
		t.Fatal(httpErr.Detail)
	}
	if env.scanCount() != 1 {
		t.Fatalf("manual scrape duplicated submission: %d", env.scanCount())
	}

	// restart: persisted job must not resubmit
	restarted := env.restart()
	if _, httpErr := restarted.RefreshJob(context.Background(), job.ID); httpErr != nil {
		t.Fatal(httpErr.Detail)
	}
	restarted.PollOnce(context.Background())
	if env.scanCount() != 1 {
		t.Fatalf("restart duplicated scrape: %d", env.scanCount())
	}
}

func TestAutoScrapeOffSkipsUntilManual(t *testing.T) {
	env := newTestEnv(t, false, 0)
	svc := env.newService()
	job, _ := env.submit(svc, testMagnet)
	done := env.markLocalDone(svc, job.ID, "0123456789")
	if env.scanCount() != 0 {
		t.Fatal("auto_scrape off must not submit")
	}
	if !done.CanScrape {
		t.Fatal("manual scrape should be available")
	}
	manual, httpErr := svc.ScrapeJob(context.Background(), job.ID)
	if httpErr != nil {
		t.Fatalf("manual scrape failed: %v", httpErr.Detail)
	}
	if manual.Scrape.Status != scrapeSubmitted || env.scanCount() != 1 {
		t.Fatalf("manual scrape not submitted: %+v count=%d", manual.Scrape, env.scanCount())
	}
}

func TestScrapeGateRejectsTraversalSymlinkSizeAndAria2(t *testing.T) {
	cases := []struct {
		name  string
		setup func(env *testEnv, local string) string
	}{
		{
			name: "outside whitelist",
			setup: func(env *testEnv, local string) string {
				return filepath.Join(env.tmp, "outside.mp4")
			},
		},
		{
			name: "incomplete dir segment",
			setup: func(env *testEnv, local string) string {
				return strings.Replace(local, "magnet", ".guangyapan-incomplete", 1)
			},
		},
		{
			name: "javsp txn dir",
			setup: func(env *testEnv, local string) string {
				return strings.Replace(local, "magnet", ".javsp-txn-abc", 1)
			},
		},
		{
			name: "size mismatch",
			setup: func(env *testEnv, local string) string {
				return local // fake manifest size 10 vs file 4
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newTestEnv(t, true, 0)
			svc := env.newService()
			job, _ := env.submit(svc, testMagnet)
			base := filepath.Join(env.localRoot, "magnet", job.ID, "ABC-123.mp4")
			mutated := tc.setup(env, base)
			if err := os.MkdirAll(filepath.Dir(mutated), 0o755); err != nil {
				t.Fatal(err)
			}
			content := "0123456789"
			if tc.name == "size mismatch" {
				content = "0123"
			}
			if err := os.WriteFile(mutated, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			past := time.Now().Add(-time.Hour)
			_ = os.Chtimes(mutated, past, past)
			env.service.setJob(t, job.ID, func(sj *ServiceJob) {
				sj.Status = statusLocalDone
				servicePath := "/vol1/downloads/guangya/magnet/" + job.ID + "/ABC-123.mp4"
				if tc.name == "outside whitelist" {
					servicePath = "/vol1/other/" + job.ID + "/ABC-123.mp4"
				}
				if tc.name == "incomplete dir segment" {
					servicePath = "/vol1/downloads/guangya/.guangyapan-incomplete/" + job.ID + "/ABC-123.mp4"
				}
				if tc.name == "javsp txn dir" {
					servicePath = "/vol1/downloads/guangya/.javsp-txn-abc/" + job.ID + "/ABC-123.mp4"
				}
				sj.Files = []ServiceFile{{
					FileID: "f1", FileName: "ABC-123.mp4", Size: 10, Path: servicePath, State: "verified", VerifiedSize: 10,
				}}
			})
			refreshed, httpErr := svc.RefreshJob(context.Background(), job.ID)
			if httpErr != nil {
				t.Fatal(httpErr.Detail)
			}
			if refreshed.Scrape.Status != scrapeFailed {
				t.Fatalf("expected scrape failed, got %+v", refreshed.Scrape)
			}
			if env.scanCount() != 0 {
				t.Fatal("unsafe path must never reach SubmitScan")
			}
		})
	}

	// symlink escape inside the allowed local root
	env := newTestEnv(t, true, 0)
	svc := env.newService()
	job, _ := env.submit(svc, testMagnet)
	outside := filepath.Join(env.tmp, "outside-real.mp4")
	if err := os.WriteFile(outside, []byte("0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(env.localRoot, "magnet", job.ID)
	if err := os.MkdirAll(linkDir, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(linkDir, "ABC-123.mp4")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlink not supported: %v", err)
	}
	env.service.setJob(t, job.ID, func(sj *ServiceJob) {
		sj.Status = statusLocalDone
		sj.Files = []ServiceFile{{
			FileID: "f1", FileName: "ABC-123.mp4", Size: 10,
			Path: "/vol1/downloads/guangya/magnet/" + job.ID + "/ABC-123.mp4", State: "verified", VerifiedSize: 10,
		}}
	})
	refreshed, httpErr := svc.RefreshJob(context.Background(), job.ID)
	if httpErr != nil {
		t.Fatal(httpErr.Detail)
	}
	if refreshed.Scrape.Status != scrapeFailed || env.scanCount() != 0 {
		t.Fatalf("symlink escape not rejected: %+v count=%d", refreshed.Scrape, env.scanCount())
	}
}

func TestAria2ResidualAndStabilityWindowArePending(t *testing.T) {
	env := newTestEnv(t, true, 0)
	svc := env.newService()
	job, _ := env.submit(svc, testMagnet)
	env.service.setJob(t, job.ID, func(sj *ServiceJob) {
		sj.Status = statusLocalDone
		sj.Files = []ServiceFile{{
			FileID: "f1", FileName: "ABC-123.mp4", Size: 10,
			Path: "/vol1/downloads/guangya/magnet/" + job.ID + "/ABC-123.mp4", State: "verified", VerifiedSize: 10,
		}}
	})
	local := filepath.Join(env.localRoot, "magnet", job.ID, "ABC-123.mp4")
	if err := os.MkdirAll(filepath.Dir(local), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(local, []byte("0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Hour)
	_ = os.Chtimes(local, past, past)
	aria := local + ".aria2"
	if err := os.WriteFile(aria, []byte("ctrl"), 0o644); err != nil {
		t.Fatal(err)
	}
	refreshed, httpErr := svc.RefreshJob(context.Background(), job.ID)
	if httpErr != nil {
		t.Fatal(httpErr.Detail)
	}
	if refreshed.Scrape.Status != scrapeNone || env.scanCount() != 0 {
		t.Fatalf("aria2 residual must keep scrape pending, got %+v", refreshed.Scrape)
	}
	_ = os.Remove(aria)
	// still stuck pending because the earlier poll did not mark a permanent failure
	if _, httpErr := svc.RefreshJob(context.Background(), job.ID); httpErr != nil {
		t.Fatal(httpErr.Detail)
	}
	if env.scanCount() != 1 {
		t.Fatalf("expected scrape after aria2 removed, got %d", env.scanCount())
	}

	// stability window
	env2 := newTestEnv(t, true, 60)
	svc2 := env2.newService()
	job2, _ := env2.submit(svc2, testMagnet)
	env2.service.setJob(t, job2.ID, func(sj *ServiceJob) {
		sj.Status = statusLocalDone
		sj.Files = []ServiceFile{{
			FileID: "f1", FileName: "ABC-123.mp4", Size: 10,
			Path: "/vol1/downloads/guangya/magnet/" + job2.ID + "/ABC-123.mp4", State: "verified", VerifiedSize: 10,
		}}
	})
	local2 := filepath.Join(env2.localRoot, "magnet", job2.ID, "ABC-123.mp4")
	if err := os.MkdirAll(filepath.Dir(local2), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(local2, []byte("0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
	first, httpErr := svc2.RefreshJob(context.Background(), job2.ID)
	if httpErr != nil {
		t.Fatal(httpErr.Detail)
	}
	if env2.scanCount() != 0 || first.Scrape.Status != scrapeNone {
		t.Fatalf("recent file must wait stability window: %+v", first.Scrape)
	}
	_ = os.Chtimes(local2, past, past)
	if _, httpErr := svc2.RefreshJob(context.Background(), job2.ID); httpErr != nil {
		t.Fatal(httpErr.Detail)
	}
	if env2.scanCount() != 1 {
		t.Fatalf("expected scrape after stability window, got %d", env2.scanCount())
	}
}

func TestDisconnectPollKeepsStateAndRecovers(t *testing.T) {
	env := newTestEnv(t, false, 0)
	svc := env.newService()
	job, _ := env.submit(svc, testMagnet)
	env.service.mu.Lock()
	env.service.failGet = true
	env.service.mu.Unlock()
	svc.PollOnce(context.Background())
	after, _ := svc.GetJob(job.ID)
	if after.Status != statusCloudPending {
		t.Fatalf("disconnect must keep last known status, got %s", after.Status)
	}
	if after.PollError == "" {
		t.Fatal("expected poll_error to be recorded")
	}
	env.service.mu.Lock()
	env.service.failGet = false
	env.service.mu.Unlock()
	env.service.setJob(t, job.ID, func(sj *ServiceJob) { sj.Status = statusCloudDone })
	svc.PollOnce(context.Background())
	recovered, _ := svc.GetJob(job.ID)
	if recovered.Status != statusCloudDone || recovered.PollError != "" {
		t.Fatalf("expected recovery to cloud_done, got %+v", recovered)
	}
}

func TestRetryCancelProxyAndOnlyOwnJobs(t *testing.T) {
	env := newTestEnv(t, false, 0)
	// simulate a foreign job on the service; JavSP must never track it
	env.service.mu.Lock()
	env.service.jobs["gy-foreign"] = &ServiceJob{JobID: "gy-foreign", Status: statusDownloading}
	env.service.mu.Unlock()

	svc := env.newService()
	job, _ := env.submit(svc, testMagnet)
	env.service.setJob(t, job.ID, func(sj *ServiceJob) {
		sj.Status = statusFailed
		sj.LastError = "下载失败"
		sj.CanRetry = true
	})
	failed, httpErr := svc.RefreshJob(context.Background(), job.ID)
	if httpErr != nil {
		t.Fatal(httpErr.Detail)
	}
	if failed.Status != statusFailed || !failed.CanRetry {
		t.Fatalf("expected failed retryable, got %+v", failed)
	}
	retried, httpErr := svc.RetryJob(context.Background(), job.ID)
	if httpErr != nil {
		t.Fatal(httpErr.Detail)
	}
	if retried.Status != statusDownloading {
		t.Fatalf("expected downloading after retry, got %s", retried.Status)
	}
	cancelled, httpErr := svc.CancelJob(context.Background(), job.ID)
	if httpErr != nil {
		t.Fatal(httpErr.Detail)
	}
	if cancelled.Status != statusCancelled {
		t.Fatalf("expected cancelled, got %s", cancelled.Status)
	}
	env.service.mu.Lock()
	retries := append([]string{}, env.service.retryCalls...)
	cancels := append([]string{}, env.service.cancelCalls...)
	env.service.mu.Unlock()
	if len(retries) != 1 || retries[0] != job.ID || len(cancels) != 1 || cancels[0] != job.ID {
		t.Fatalf("unexpected proxy calls retries=%v cancels=%v", retries, cancels)
	}
	list := svc.Jobs()
	if len(list) != 1 || list[0].ID != job.ID {
		t.Fatalf("JavSP must only list its own jobs, got %+v", list)
	}
}

func TestServiceAuthFailureMapsToBadGateway(t *testing.T) {
	env := newTestEnv(t, false, 0)
	svc := env.newService()
	// overwrite token to a wrong value
	url := env.server.URL
	_, httpErr := svc.UpdateSettings(SettingsUpdate{ServiceURL: &url, Token: strPtr("wrong-token")})
	if httpErr != nil {
		t.Fatal(httpErr.Detail)
	}
	_, _, httpErr = svc.CreateJob(context.Background(), CreateRequest{Magnet: testMagnet})
	if httpErr == nil {
		t.Fatal("expected error for wrong token")
	}
	if httpErr.Status != http.StatusBadGateway || !strings.Contains(httpErr.Detail, "鉴权") {
		t.Fatalf("unexpected error mapping: %+v", httpErr)
	}
}
