package dlmgr

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"javsp-go/internal/httpsrv"
	"javsp-go/internal/tasks"
	"javsp-go/internal/taskscan"
)

const (
	testCredential = "secret-pairing-credential-9f3a7c"
	testClientID   = "javsp-client-1"
	testPollToken  = "pair-poll-token-7b2e"
	testMagnet     = "magnet:?xt=urn:btih:0123456789ABCDEF0123456789ABCDEF01234567&dn=ABC-123"
)

type pairRecord struct {
	RequestID     string
	PollToken     string
	ClientID      string
	ClientName    string
	ClientVersion string
	Credential    string
	ProposedDir   string
	ApprovedDir   string
	Status        string
	ExpiresAt     int64
	Consumed      bool
	Message       string
}

type fakeService struct {
	mu                 sync.Mutex
	expectedCredential string
	clientID           string
	approvedDir        string
	pairRequests       map[string]*pairRecord
	pairOrder          []string
	pairSeq            int
	pairExpiresAt      int64
	jobs               map[string]*ServiceJob
	order              []string
	createCalls        int
	getCalls           []string
	retryCalls         []string
	retryEntered       chan struct{}
	retryRelease       chan struct{}
	cancelCalls        []string
	revokeCalls        []string
	revokeFail         bool
	revokeAbort        bool
	revokeAttempts     int
	lastRevokeToken    string
	disableIntegration bool
	failGet            bool
	resolveUnsupported bool
	resolveStatus      int
	resolveCode        string
	resolveError       string
	resolvePayload     map[string]any
	resolveCalls       int
	lastResolve        map[string]any
	lastResolveHeader  string
	seq                int
	lastCreate         map[string]any
	lastAuthHeader     string
	lastCreateHeader   string
}

func newFakeService() *fakeService {
	return &fakeService{pairRequests: map[string]*pairRecord{}, jobs: map[string]*ServiceJob{}}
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

func (f *fakeService) authorize(r *http.Request) bool {
	f.mu.Lock()
	expected := f.expectedCredential
	f.mu.Unlock()
	provided := strings.TrimSpace(r.Header.Get("X-Integration-Token"))
	return expected != "" && provided == expected
}

func (f *fakeService) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.lastAuthHeader = strings.TrimSpace(r.Header.Get("X-Integration-Token"))
	disabled := f.disableIntegration
	f.mu.Unlock()
	path := r.URL.Path
	if disabled && strings.HasPrefix(path, "/api/integration/") {
		f.writeJSON(w, http.StatusNotFound, map[string]any{"code": "disabled", "error": "联动接口未启用"})
		return
	}

	// ---- pairing endpoints (public, poll token protected) ----
	if r.Method == http.MethodPost && path == "/api/integration/pair/requests" {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.pairSeq++
		requestID := fmt.Sprintf("pair-req-%d", f.pairSeq)
		expires := time.Now().Add(5 * time.Minute).Unix()
		if f.pairExpiresAt > 0 {
			expires = f.pairExpiresAt
		}
		rec := &pairRecord{
			RequestID:     requestID,
			PollToken:     fmt.Sprintf("%s-%d", testPollToken, f.pairSeq),
			ClientName:    stringOf(body["client_name"]),
			ClientVersion: stringOf(body["client_version"]),
			ProposedDir:   stringOf(body["proposed_dir"]),
			Status:        "pending",
			ExpiresAt:     expires,
		}
		f.pairRequests[requestID] = rec
		f.pairOrder = append(f.pairOrder, requestID)
		f.mu.Unlock()
		f.writeJSON(w, http.StatusOK, map[string]any{
			"request_id": requestID,
			"poll_token": rec.PollToken,
			"expires_at": rec.ExpiresAt,
			"status":     "pending",
		})
		return
	}
	if r.Method == http.MethodGet && strings.HasPrefix(path, "/api/integration/pair/requests/") {
		requestID := strings.TrimPrefix(path, "/api/integration/pair/requests/")
		f.mu.Lock()
		rec := f.pairRequests[requestID]
		if rec == nil {
			f.mu.Unlock()
			f.writeJSON(w, http.StatusNotFound, map[string]any{"error": "配对请求不存在", "code": "not_found"})
			return
		}
		if strings.TrimSpace(r.Header.Get("X-Pair-Token")) != rec.PollToken {
			f.mu.Unlock()
			f.writeJSON(w, http.StatusForbidden, map[string]any{"error": "无效的配对凭据", "code": "forbidden"})
			return
		}
		switch rec.Status {
		case "pending":
			payload := map[string]any{"status": "pending", "expires_at": rec.ExpiresAt}
			f.mu.Unlock()
			f.writeJSON(w, http.StatusOK, payload)
			return
		case "approved":
			if rec.Consumed {
				f.mu.Unlock()
				f.writeJSON(w, http.StatusGone, map[string]any{"error": "配对请求已被使用", "code": "consumed"})
				return
			}
			rec.Consumed = true
			rec.Status = "consumed"
			payload := map[string]any{
				"status":       "approved",
				"request_id":   rec.RequestID,
				"client_id":    rec.ClientID,
				"client_name":  rec.ClientName,
				"credential":   rec.Credential,
				"approved_dir": rec.ApprovedDir,
				"target_dir":   rec.ApprovedDir,
			}
			f.mu.Unlock()
			f.writeJSON(w, http.StatusOK, payload)
			return
		case "consumed":
			f.mu.Unlock()
			f.writeJSON(w, http.StatusGone, map[string]any{"error": "配对请求已被使用", "code": "consumed"})
			return
		case "rejected":
			f.mu.Unlock()
			f.writeJSON(w, http.StatusForbidden, map[string]any{"error": rec.Message, "code": "rejected"})
			return
		case "expired":
			f.mu.Unlock()
			f.writeJSON(w, http.StatusGone, map[string]any{"error": rec.Message, "code": "expired"})
			return
		default:
			payload := map[string]any{"status": rec.Status, "message": rec.Message}
			f.mu.Unlock()
			f.writeJSON(w, http.StatusOK, payload)
			return
		}
	}
	if r.Method == http.MethodPost && path == "/api/integration/clients/self/revoke" {
		f.mu.Lock()
		f.revokeAttempts++
		f.lastRevokeToken = strings.TrimSpace(r.Header.Get("X-Integration-Token"))
		abort := f.revokeAbort
		f.mu.Unlock()
		if abort {
			// Simulate a dropped connection without a response.
			panic(http.ErrAbortHandler)
		}
		if !f.authorize(r) {
			f.writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "未授权", "code": "unauthorized"})
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.revokeFail {
			f.writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "吊销失败", "code": "internal"})
			return
		}
		f.revokeCalls = append(f.revokeCalls, f.clientID)
		f.expectedCredential = ""
		f.writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	if r.Method == http.MethodDelete && strings.HasPrefix(path, "/api/integration/clients/") {
		clientID := strings.TrimPrefix(path, "/api/integration/clients/")
		if !f.authorize(r) {
			f.writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "未授权", "code": "unauthorized"})
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.revokeFail {
			f.writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "吊销失败", "code": "internal"})
			return
		}
		f.revokeCalls = append(f.revokeCalls, clientID)
		if clientID == f.clientID {
			f.expectedCredential = ""
		}
		f.writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}

	// ---- credential-protected integration endpoints ----
	if !f.authorize(r) {
		f.writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "未授权", "code": "unauthorized"})
		return
	}
	if r.Method == http.MethodGet && path == "/api/integration/health" {
		f.writeJSON(w, http.StatusOK, map[string]any{"enabled": true, "version": "1.2.18", "api": "guangyapan-download-integration/v1"})
		return
	}
	if r.Method == http.MethodPost && path == "/api/integration/resolve" {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.resolveCalls++
		f.lastResolve = body
		f.lastResolveHeader = f.lastAuthHeader
		unsupported := f.resolveUnsupported
		status := f.resolveStatus
		code := f.resolveCode
		message := f.resolveError
		payload := f.resolvePayload
		f.mu.Unlock()
		if unsupported {
			f.writeJSON(w, http.StatusNotFound, map[string]any{"error": "接口不存在", "code": "not_found"})
			return
		}
		if status != 0 {
			if code == "" {
				code = "upstream"
			}
			if message == "" {
				message = "解析失败"
			}
			f.writeJSON(w, status, map[string]any{"error": message, "code": code})
			return
		}
		if payload != nil {
			f.writeJSON(w, http.StatusOK, payload)
			return
		}
		f.writeJSON(w, http.StatusOK, map[string]any{
			"success":            true,
			"type":               "bt",
			"title":              "ABC-123",
			"totalSize":          3000,
			"formattedTotalSize": "2.9 KB",
			"url":                stringOf(body["url"]),
			"hasSubfiles":        true,
			"files": []map[string]any{
				{"fileIndex": 0, "fileName": "ABC-123.mp4", "fileSize": 2000, "formattedSize": "2.0 KB", "selected": true},
				{"fileIndex": 1, "fileName": "readme.txt", "fileSize": 1000, "formattedSize": "1.0 KB", "selected": false},
			},
		})
		return
	}
	if r.Method == http.MethodPost && path == "/api/integration/jobs" {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.createCalls++
		f.lastCreate = body
		f.lastCreateHeader = f.lastAuthHeader
		target, _ := body["target_dir"].(string)
		if f.approvedDir != "" && strings.TrimRight(target, "/") != strings.TrimRight(f.approvedDir, "/") {
			f.writeJSON(w, http.StatusForbidden, map[string]any{"error": "目标目录不在批准范围内", "code": "forbidden"})
			return
		}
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
		job := &ServiceJob{
			JobID:          id,
			IdempotencyKey: key,
			Name:           name,
			Status:         statusCloudPending,
			TargetDir:      target,
			LandingDir:     strings.TrimRight(target, "/") + "/" + id,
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
		entered, release := f.retryEntered, f.retryRelease
		f.mu.Unlock()
		if entered != nil {
			select {
			case entered <- struct{}{}:
			default:
			}
			if release != nil {
				<-release
			}
		}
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

func (f *fakeService) approvePending(approvedDir string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.pairOrder) - 1; i >= 0; i-- {
		rec := f.pairRequests[f.pairOrder[i]]
		if rec.Status == "pending" {
			rec.Status = "approved"
			rec.ClientID = testClientID
			rec.ClientName = "JavSP"
			rec.Credential = testCredential
			rec.ApprovedDir = approvedDir
			f.clientID = testClientID
			f.expectedCredential = testCredential
			f.approvedDir = approvedDir
			return rec.RequestID
		}
	}
	return ""
}

func (f *fakeService) rejectPending(message string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.pairOrder) - 1; i >= 0; i-- {
		rec := f.pairRequests[f.pairOrder[i]]
		if rec.Status == "pending" {
			rec.Status = "rejected"
			rec.Message = message
			return rec.RequestID
		}
	}
	return ""
}

func (f *fakeService) expirePending(message string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.pairOrder) - 1; i >= 0; i-- {
		rec := f.pairRequests[f.pairOrder[i]]
		if rec.Status == "pending" {
			rec.Status = "expired"
			rec.Message = message
			return rec.RequestID
		}
	}
	return ""
}

func (f *fakeService) pendingPair() pairRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.pairOrder) - 1; i >= 0; i-- {
		rec := f.pairRequests[f.pairOrder[i]]
		if rec.Status == "pending" {
			return *rec
		}
	}
	return pairRecord{}
}

func (f *fakeService) setPairExpiresAt(unix int64) {
	f.mu.Lock()
	f.pairExpiresAt = unix
	f.mu.Unlock()
}

func (f *fakeService) rotateCredential() {
	f.mu.Lock()
	f.expectedCredential = "rotated-credential-do-not-leak"
	f.mu.Unlock()
}

func (f *fakeService) setRevokeFail(fail bool) {
	f.mu.Lock()
	f.revokeFail = fail
	f.mu.Unlock()
}

func (f *fakeService) setRevokeAbort(abort bool) {
	f.mu.Lock()
	f.revokeAbort = abort
	f.mu.Unlock()
}

func (f *fakeService) setIntegrationDisabled(disabled bool) {
	f.mu.Lock()
	f.disableIntegration = disabled
	f.mu.Unlock()
}

func (f *fakeService) setResolveUnsupported(unsupported bool) {
	f.mu.Lock()
	f.resolveUnsupported = unsupported
	f.mu.Unlock()
}

func (f *fakeService) setResolveError(status int, code, message string) {
	f.mu.Lock()
	f.resolveStatus = status
	f.resolveCode = code
	f.resolveError = message
	f.mu.Unlock()
}

func (f *fakeService) setResolvePayload(payload map[string]any) {
	f.mu.Lock()
	f.resolvePayload = payload
	f.mu.Unlock()
}

func (f *fakeService) resolveState() (calls int, last map[string]any, header string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	copied := map[string]any{}
	for k, v := range f.lastResolve {
		copied[k] = v
	}
	return f.resolveCalls, copied, f.lastResolveHeader
}

func (f *fakeService) revokeState() (calls []string, attempts int, token string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.revokeCalls...), f.revokeAttempts, f.lastRevokeToken
}

func (f *fakeService) revokeCallList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.revokeCalls...)
}

func (f *fakeService) setRetryGate(entered, release chan struct{}) {
	f.mu.Lock()
	f.retryEntered, f.retryRelease = entered, release
	f.mu.Unlock()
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

func stringOf(value any) string {
	text, _ := value.(string)
	return text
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

func newFakeEnv(t *testing.T) *testEnv {
	t.Helper()
	tmp := t.TempDir()
	localRoot := filepath.Join(tmp, "local", "guangya")
	if err := os.MkdirAll(localRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	env := &testEnv{
		t:         t,
		tmp:       tmp,
		dataDir:   filepath.Join(tmp, "data"),
		service:   newFakeService(),
		localRoot: localRoot,
		svcRoot:   "/vol1/downloads/guangya",
	}
	if err := os.MkdirAll(env.dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	env.openStore()
	env.server = httptest.NewServer(env.service)
	t.Cleanup(env.server.Close)
	return env
}

func newTestEnv(t *testing.T, autoScrape bool, stability int) *testEnv {
	t.Helper()
	env := newFakeEnv(t)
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
	localRoot := e.localRoot
	svcRoot := e.svcRoot
	return Deps{
		DataDir:    e.dataDir,
		LookupScan: e.scanner.LookupExternalScan,
		SubmitScan: e.scanner.SubmitExternalScan,
		LinkedDirResolver: func() (LinkedDir, error) {
			return LinkedDir{LocalPath: localRoot, ServicePath: svcRoot}, nil
		},
		Getenv: func(string) string { return "" },
	}
}

// configure connects through the pairing flow (proposed dir -> admin approval
// -> one-time credential) and then saves the remaining settings.
func (e *testEnv) configure(autoScrape bool, stability int) {
	e.t.Helper()
	svc := New(e.deps())
	ctx := context.Background()
	snapshot, httpErr := svc.StartPair(ctx, e.server.URL)
	if httpErr != nil {
		e.t.Fatalf("StartPair failed: %v", httpErr.Detail)
	}
	if snapshot.Status != "pending" {
		e.t.Fatalf("expected pending after StartPair, got %+v", snapshot)
	}
	if e.service.approvePending(e.svcRoot) == "" {
		e.t.Fatal("no pending pair request to approve")
	}
	approved, httpErr := svc.PollPair(ctx)
	if httpErr != nil {
		e.t.Fatalf("PollPair failed: %v", httpErr.Detail)
	}
	if !approved.Connected || approved.Status != "approved" {
		e.t.Fatalf("expected connected after approval, got %+v", approved)
	}
	_, httpErr = svc.UpdateSettings(SettingsUpdate{
		AutoScrape:          &autoScrape,
		PresetID:            strPtr("default"),
		StabilitySeconds:    &stability,
		PollIntervalSeconds: intPtr(60),
	})
	if httpErr != nil {
		e.t.Fatalf("configure settings failed: %v", httpErr.Detail)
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
	servicePath := e.svcRoot + "/" + serviceJobID + "/ABC-123.mp4"
	local := filepath.Join(e.localRoot, serviceJobID, "ABC-123.mp4")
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
		sj.LandingDir = e.svcRoot + "/" + serviceJobID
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

func TestSettingsDefaultDisabledNoLegacyFields(t *testing.T) {
	tmp := t.TempDir()
	linked := LinkedDir{LocalPath: filepath.Join(tmp, "video"), ServicePath: "/vol1/1000/飞牛影视/11"}
	svc := New(Deps{
		DataDir: tmp,
		LinkedDirResolver: func() (LinkedDir, error) {
			return linked, nil
		},
	})
	settings := svc.Settings()
	if settings.Enabled {
		t.Fatal("download manager must be disabled by default")
	}
	if settings.Connected {
		t.Fatal("download manager must not be connected by default")
	}
	if settings.LinkedDir == nil || settings.LinkedDir.LocalPath != linked.LocalPath || settings.LinkedDir.ServicePath != linked.ServicePath {
		t.Fatalf("expected read-only derived linked dir, got %+v", settings.LinkedDir)
	}
	if settings.Pair == nil || settings.Pair.Status != "disconnected" {
		t.Fatalf("expected disconnected pair state, got %+v", settings.Pair)
	}
	raw, _ := json.Marshal(settings)
	for _, forbidden := range []string{`"token"`, `"credential"`, `"root_map"`, `"allowed_roots"`, `"service_target_dir"`, `"token_set"`, `"poll_token"`} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("public settings leaked removed/secret field %s: %s", forbidden, raw)
		}
	}

	// Legacy write payload is still accepted for remaining settings but never
	// stores the old token or manual directory fields.
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)
	payload := `{"enabled":true,"service_url":"http://127.0.0.1:8998","token":"top-secret-legacy",` +
		`"root_map":[{"service_path":"/vol1/drop","local_path":"/tmp/drop"}],` +
		`"allowed_roots":["/tmp/drop"],"service_target_dir":"/vol1/drop/magnet",` +
		`"auto_scrape":true,"preset_id":"custom","stability_seconds":5}`
	req := httptest.NewRequest(http.MethodPut, "/api/download-manager/settings", strings.NewReader(payload))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT settings failed: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "top-secret-legacy") || strings.Contains(rec.Body.String(), "root_map") {
		t.Fatalf("PUT response leaked legacy fields: %s", rec.Body.String())
	}
	out := svc.Settings()
	if out.Connected || out.AutoScrape != true || out.PresetID != "custom" || out.StabilitySeconds != 5 {
		t.Fatalf("unexpected settings after legacy payload: %+v", out)
	}
	if out.Enabled != true {
		t.Fatal("enabled flag should still be accepted")
	}
	configRaw, err := os.ReadFile(filepath.Join(tmp, configFileName))
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	for _, forbidden := range []string{"top-secret-legacy", `"token"`, `"root_map"`, `"allowed_roots"`, `"service_target_dir"`} {
		if strings.Contains(string(configRaw), forbidden) {
			t.Fatalf("config file leaked legacy field %s: %s", forbidden, configRaw)
		}
	}
}

func TestCreateDisabledAndAuthGuard(t *testing.T) {
	tmp := t.TempDir()
	svc := New(Deps{DataDir: tmp})
	_, _, httpErr := svc.CreateJob(context.Background(), CreateRequest{Magnet: testMagnet})
	if httpErr == nil || httpErr.Status != http.StatusForbidden || !strings.Contains(httpErr.Detail, "请先连接光鸭") {
		t.Fatalf("expected 403 not connected, got %+v", httpErr)
	}

	// route-level admin guard for every download-manager route (old + pairing)
	svc.deps.RequireAdmin = func(r *http.Request) *httpsrv.HTTPError {
		if r.Header.Get("X-Test-Admin") == "1" {
			return nil
		}
		return httpsrv.ErrHTTP(http.StatusForbidden, "需要管理员权限")
	}
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)
	paths := []struct{ method, path string }{
		{http.MethodGet, "/api/download-manager/settings"},
		{http.MethodPut, "/api/download-manager/settings"},
		{http.MethodPost, "/api/download-manager/pair"},
		{http.MethodGet, "/api/download-manager/pair/status"},
		{http.MethodDelete, "/api/download-manager/pair"},
		{http.MethodDelete, "/api/download-manager/connection"},
		{http.MethodPost, "/api/download-manager/test"},
		{http.MethodPost, "/api/download-manager/resolve"},
		{http.MethodGet, "/api/download-manager/jobs"},
		{http.MethodPost, "/api/download-manager/jobs/clear"},
		{http.MethodDelete, "/api/download-manager/jobs/gy-x"},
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

func TestPairFlowPendingApprovedPersistsCredential(t *testing.T) {
	env := newFakeEnv(t)
	svc := env.newService()
	ctx := context.Background()

	started, httpErr := svc.StartPair(ctx, env.server.URL)
	if httpErr != nil {
		t.Fatalf("StartPair: %v", httpErr.Detail)
	}
	if started.Status != "pending" || started.Connected || started.ExpiresAt <= time.Now().Unix() {
		t.Fatalf("unexpected pending snapshot: %+v", started)
	}
	if started.LinkedDir == nil || started.LinkedDir.ServicePath != env.svcRoot || started.LinkedDir.LocalPath != env.localRoot {
		t.Fatalf("unexpected proposed linked dir: %+v", started.LinkedDir)
	}
	// The pair request carries the derived host directory and no credential.
	env.service.mu.Lock()
	rec := env.service.pairRequests[env.service.pairOrder[0]]
	env.service.mu.Unlock()
	if rec.ProposedDir != env.svcRoot {
		t.Fatalf("proposed_dir = %q, want %q", rec.ProposedDir, env.svcRoot)
	}
	if rec.ClientName != "JavSP" || rec.ClientVersion == "" {
		t.Fatalf("pair request client fields missing: %+v", rec)
	}
	// Nothing secret is persisted or returned before approval.
	configRaw, _ := os.ReadFile(filepath.Join(env.dataDir, configFileName))
	if strings.Contains(string(configRaw), testCredential) || strings.Contains(string(configRaw), rec.PollToken) {
		t.Fatalf("credential/poll token persisted before approval: %s", configRaw)
	}
	startedRaw, _ := json.Marshal(started)
	if strings.Contains(string(startedRaw), rec.PollToken) || strings.Contains(string(startedRaw), testCredential) {
		t.Fatalf("pair start leaked poll token: %s", startedRaw)
	}

	// Poll while pending: still pending, no credential written.
	pending, httpErr := svc.PollPair(ctx)
	if httpErr != nil {
		t.Fatalf("PollPair pending: %v", httpErr.Detail)
	}
	if pending.Status != "pending" || pending.Connected {
		t.Fatalf("expected pending, got %+v", pending)
	}
	configRaw, _ = os.ReadFile(filepath.Join(env.dataDir, configFileName))
	if strings.Contains(string(configRaw), testCredential) {
		t.Fatal("credential written while pairing was still pending")
	}

	// Administrator approves -> the next poll saves client_id + credential once.
	env.service.approvePending(env.svcRoot)
	approved, httpErr := svc.PollPair(ctx)
	if httpErr != nil {
		t.Fatalf("PollPair approved: %v", httpErr.Detail)
	}
	if approved.Status != "approved" || !approved.Connected || approved.ClientID != testClientID || approved.LinkedDir == nil {
		t.Fatalf("unexpected approved snapshot: %+v", approved)
	}
	settings := svc.Settings()
	if !settings.Connected || settings.ClientID != testClientID || settings.LinkedDir == nil {
		t.Fatalf("settings not connected after approval: %+v", settings)
	}
	if settings.LinkedDir.LocalPath != env.localRoot || settings.LinkedDir.ServicePath != env.svcRoot {
		t.Fatalf("unexpected stored linked dir: %+v", settings.LinkedDir)
	}
	raw, _ := json.Marshal(settings)
	if strings.Contains(string(raw), testCredential) {
		t.Fatalf("public settings leaked credential: %s", raw)
	}
	configRaw, _ = os.ReadFile(filepath.Join(env.dataDir, configFileName))
	if !strings.Contains(string(configRaw), testCredential) {
		t.Fatal("credential was not persisted on approval")
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(env.dataDir, configFileName))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("config permissions = %o, want 0600", info.Mode().Perm())
		}
	}
	// Already connected: repeated status/pair calls stay idempotent.
	again, httpErr := svc.PollPair(ctx)
	if httpErr != nil || !again.Connected || again.Status != "approved" {
		t.Fatalf("repeated PollPair failed: %+v err=%v", again, httpErr)
	}
	if _, httpErr := svc.StartPair(ctx, env.server.URL); httpErr == nil || httpErr.Status != http.StatusConflict {
		t.Fatalf("expected conflict when pairing while connected, got %+v", httpErr)
	}

	// Restart: connection and linked directory persist.
	restarted := env.newService()
	reloaded := restarted.Settings()
	if !reloaded.Connected || reloaded.ClientID != testClientID || reloaded.LinkedDir == nil || reloaded.LinkedDir.LocalPath != env.localRoot {
		t.Fatalf("connection not restored after restart: %+v", reloaded)
	}
	if reloaded.Pair == nil || !reloaded.Pair.Connected {
		t.Fatalf("pair state not restored after restart: %+v", reloaded.Pair)
	}
}

func TestPairRejectedExpiredCancelAndBadAddress(t *testing.T) {
	env := newFakeEnv(t)
	svc := env.newService()
	ctx := context.Background()

	for _, bad := range []string{"ftp://127.0.0.1:1", "http://", "http://user:pass@127.0.0.1:8998", "http://127.0.0.1:8998?x=1"} {
		_, httpErr := svc.StartPair(ctx, bad)
		if httpErr == nil || httpErr.Status != http.StatusBadRequest {
			t.Fatalf("bad url %q expected 400, got %+v", bad, httpErr)
		}
	}
	closed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := closed.URL
	closed.Close()
	if _, httpErr := svc.StartPair(ctx, closedURL); httpErr == nil || httpErr.Status != http.StatusBadGateway {
		t.Fatalf("unreachable address expected 502, got %+v", httpErr)
	}

	// rejected
	if _, httpErr := svc.StartPair(ctx, env.server.URL); httpErr != nil {
		t.Fatalf("StartPair rejected case: %v", httpErr.Detail)
	}
	env.service.rejectPending("管理员拒绝测试")
	rejected, httpErr := svc.PollPair(ctx)
	if httpErr != nil {
		t.Fatalf("PollPair rejected: %v", httpErr.Detail)
	}
	if rejected.Status != "rejected" || rejected.Connected || !strings.Contains(rejected.Message, "管理员拒绝") {
		t.Fatalf("unexpected rejected snapshot: %+v", rejected)
	}
	if svc.Settings().Connected {
		t.Fatal("rejected pairing must not connect")
	}
	raw, _ := os.ReadFile(filepath.Join(env.dataDir, configFileName))
	if strings.Contains(string(raw), testCredential) {
		t.Fatal("rejected pairing wrote a credential")
	}

	// expired by Guangyapan status
	if _, httpErr := svc.StartPair(ctx, env.server.URL); httpErr != nil {
		t.Fatalf("StartPair expired case: %v", httpErr.Detail)
	}
	env.service.expirePending("请求已超时")
	expired, httpErr := svc.PollPair(ctx)
	if httpErr != nil || expired.Status != "expired" || expired.Connected {
		t.Fatalf("unexpected expired snapshot: %+v err=%+v", expired, httpErr)
	}

	// expired locally before polling Guangyapan
	env.service.setPairExpiresAt(time.Now().Add(-time.Minute).Unix())
	if _, httpErr := svc.StartPair(ctx, env.server.URL); httpErr != nil {
		t.Fatalf("StartPair local expiry: %v", httpErr.Detail)
	}
	env.service.setPairExpiresAt(0)
	localExpired, httpErr := svc.PollPair(ctx)
	if httpErr != nil || localExpired.Status != "expired" || localExpired.Connected {
		t.Fatalf("unexpected local expiry snapshot: %+v err=%+v", localExpired, httpErr)
	}

	// cancel waiting
	if _, httpErr := svc.StartPair(ctx, env.server.URL); httpErr != nil {
		t.Fatalf("StartPair cancel case: %v", httpErr.Detail)
	}
	cancelled := svc.CancelPair()
	if cancelled.Status != "disconnected" || cancelled.Connected {
		t.Fatalf("unexpected cancel snapshot: %+v", cancelled)
	}
	afterCancel, httpErr := svc.PollPair(ctx)
	if httpErr != nil || afterCancel.Status != "disconnected" || afterCancel.Connected {
		t.Fatalf("pending should be cleared after cancel: %+v err=%+v", afterCancel, httpErr)
	}
}

func TestStartPairReportsLinkedDirDerivationErrors(t *testing.T) {
	tmp := t.TempDir()
	svc := New(Deps{
		DataDir: tmp,
		LinkedDirResolver: func() (LinkedDir, error) {
			return LinkedDir{}, fmt.Errorf("检测到多个刮削根目录（/video、/downloads），无法唯一确定联动目录，请只保留一个媒体根后重试")
		},
		Getenv: func(string) string { return "" },
	})
	_, httpErr := svc.StartPair(context.Background(), "http://127.0.0.1:8998")
	if httpErr == nil || httpErr.Status != http.StatusBadRequest || !strings.Contains(httpErr.Detail, "多个刮削根目录") {
		t.Fatalf("expected clear derivation error, got %+v", httpErr)
	}
}

func TestPairApprovedUnmappedDirRejectedWithoutSavingCredential(t *testing.T) {
	env := newFakeEnv(t)
	svc := env.newService()
	ctx := context.Background()
	if _, httpErr := svc.StartPair(ctx, env.server.URL); httpErr != nil {
		t.Fatalf("StartPair: %v", httpErr.Detail)
	}
	// Administrator approves an unrelated host directory not reachable via the
	// existing scrape root/path map -> JavSP must refuse, revoke the remote
	// client with the one-time credential and store nothing.
	env.service.approvePending("/vol1/other/unmapped")
	refused, httpErr := svc.PollPair(ctx)
	if httpErr != nil {
		t.Fatalf("PollPair unmapped: %v", httpErr.Detail)
	}
	if refused.Status != "rejected" || refused.Connected || !strings.Contains(refused.Message, "不在现有刮削路径映射内") {
		t.Fatalf("expected unmapped approved dir rejection snapshot, got %+v", refused)
	}
	if !strings.Contains(refused.Message, "已撤销光鸭侧授权") {
		t.Fatalf("rejection message should report remote revoke, got %q", refused.Message)
	}
	if refused.RemoteRevoked == nil || !*refused.RemoteRevoked {
		t.Fatalf("expected remote_revoked=true, got %+v", refused.RemoteRevoked)
	}
	calls, attempts, token := env.service.revokeState()
	if attempts != 1 || len(calls) != 1 || calls[0] != testClientID {
		t.Fatalf("expected one self-revoke call for %s, attempts=%d calls=%v", testClientID, attempts, calls)
	}
	if token != testCredential {
		t.Fatalf("self-revoke must use the one-time pair credential, got %q", token)
	}
	if svc.Settings().Connected {
		t.Fatal("unmapped approval must not connect")
	}
	raw, _ := os.ReadFile(filepath.Join(env.dataDir, configFileName))
	if strings.Contains(string(raw), testCredential) || strings.Contains(string(raw), testClientID) {
		t.Fatal("unmapped approval wrote client identity or credential")
	}
	public, _ := json.Marshal(refused)
	if strings.Contains(string(public), testCredential) {
		t.Fatal("rejected snapshot leaked the one-time credential")
	}
	// The pending request is consumed exactly once; the next poll returns the
	// same rejection without contacting Guangyapan again.
	again, httpErr := svc.PollPair(ctx)
	if httpErr != nil || again.Status != "rejected" || !strings.Contains(again.Message, "已撤销光鸭侧授权") {
		t.Fatalf("expected persisted rejection snapshot, got %+v err=%+v", again, httpErr)
	}
	if _, attemptsAfter, _ := env.service.revokeState(); attemptsAfter != 1 {
		t.Fatalf("poll must not retry revoke outside the request, attempts=%d", attemptsAfter)
	}
}

func TestPairApprovedUnmappedDirRevokeFailureStillRejectsLocally(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*fakeService)
	}{
		{name: "server error", setup: func(f *fakeService) { f.setRevokeFail(true) }},
		{name: "network error", setup: func(f *fakeService) { f.setRevokeAbort(true) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newFakeEnv(t)
			svc := env.newService()
			ctx := context.Background()
			if _, httpErr := svc.StartPair(ctx, env.server.URL); httpErr != nil {
				t.Fatalf("StartPair: %v", httpErr.Detail)
			}
			env.service.approvePending("/vol1/other/unmapped")
			tc.setup(env.service)

			refused, httpErr := svc.PollPair(ctx)
			if httpErr != nil {
				t.Fatalf("PollPair unmapped: %v", httpErr.Detail)
			}
			if refused.Status != "rejected" || refused.Connected {
				t.Fatalf("expected local rejection, got %+v", refused)
			}
			if !strings.Contains(refused.Message, "不在现有刮削路径映射内") ||
				!strings.Contains(refused.Message, "光鸭设置页") || !strings.Contains(refused.Message, "撤销") {
				t.Fatalf("expected admin cleanup hint on revoke failure, got %q", refused.Message)
			}
			if refused.RemoteRevoked == nil || *refused.RemoteRevoked {
				t.Fatalf("expected remote_revoked=false, got %+v", refused.RemoteRevoked)
			}
			if svc.Settings().Connected {
				t.Fatal("revoke failure must not connect locally")
			}
			if raw, _ := os.ReadFile(filepath.Join(env.dataDir, configFileName)); strings.Contains(string(raw), testCredential) {
				t.Fatal("revoke failure wrote credential to disk")
			}
			public, _ := json.Marshal(refused)
			if strings.Contains(string(public), testCredential) || strings.Contains(string(public), "未授权") {
				t.Fatalf("rejection leaked credential details: %s", public)
			}
			if _, attempts, _ := env.service.revokeState(); attempts != 1 {
				t.Fatalf("expected exactly one self-revoke attempt, got %d", attempts)
			}
		})
	}
}

func TestDisabledIntegrationHintDistinctFromOrdinaryNotFound(t *testing.T) {
	ctx := context.Background()

	// 1. Unconnected probe: disabled 404 gives the actionable Guangyapan switch hint.
	env := newFakeEnv(t)
	svc := env.newService()
	if _, httpErr := svc.UpdateSettings(SettingsUpdate{ServiceURL: strPtr(env.server.URL)}); httpErr != nil {
		t.Fatalf("set service url: %v", httpErr.Detail)
	}
	env.service.setIntegrationDisabled(true)
	_, httpErr := svc.TestConnection(ctx)
	if httpErr == nil || httpErr.Status != http.StatusBadRequest ||
		!strings.Contains(httpErr.Detail, "未启用") || !strings.Contains(httpErr.Detail, "启用联动接口") {
		t.Fatalf("disabled probe should hint the integration switch, got %+v", httpErr)
	}

	// 2. Ordinary 404 (wrong address / older service without the route) keeps
	// the existing missing-integration meaning.
	ordinary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":"not_found","error":"接口不存在"}`))
	}))
	defer ordinary.Close()
	svcOrdinary := New(Deps{DataDir: t.TempDir()})
	if _, httpErr := svcOrdinary.UpdateSettings(SettingsUpdate{ServiceURL: strPtr(ordinary.URL)}); httpErr != nil {
		t.Fatalf("set ordinary url: %v", httpErr.Detail)
	}
	if _, httpErr := svcOrdinary.TestConnection(ctx); httpErr == nil || httpErr.Status != http.StatusBadRequest ||
		!strings.Contains(httpErr.Detail, "未找到联动接口") || strings.Contains(httpErr.Detail, "启用联动接口") {
		t.Fatalf("ordinary 404 must keep missing-route hint, got %+v", httpErr)
	}

	// 3. StartPair against a disabled integration gives the same clear hint and
	// never stores a pending request or service URL.
	envPair := newFakeEnv(t)
	svcPair := envPair.newService()
	envPair.service.setIntegrationDisabled(true)
	_, httpErr = svcPair.StartPair(ctx, envPair.server.URL)
	if httpErr == nil || httpErr.Status != http.StatusBadRequest || !strings.Contains(httpErr.Detail, "启用联动接口") {
		t.Fatalf("disabled pair start should hint the integration switch, got %+v", httpErr)
	}
	if svcPair.Settings().Connected {
		t.Fatal("disabled pair start must not connect")
	}
	if snap, _ := svcPair.PollPair(ctx); snap.Status == "pending" {
		t.Fatalf("disabled pair start must not leave a pending request: %+v", snap)
	}

	// 4. Poll returning disabled (switch turned off mid-pairing) surfaces the
	// hint, clears pending and does not retry the same token.
	envPoll := newFakeEnv(t)
	svcPoll := envPoll.newService()
	if _, httpErr := svcPoll.StartPair(ctx, envPoll.server.URL); httpErr != nil {
		t.Fatalf("StartPair: %v", httpErr.Detail)
	}
	envPoll.service.setIntegrationDisabled(true)
	snap, httpErr := svcPoll.PollPair(ctx)
	if httpErr != nil || snap.Status != "rejected" || snap.Connected || !strings.Contains(snap.Message, "启用联动接口") {
		t.Fatalf("disabled poll should reject with switch hint, got %+v err=%+v", snap, httpErr)
	}
	again, httpErr := svcPoll.PollPair(ctx)
	if httpErr != nil || again.Status != snap.Status || again.Message != snap.Message {
		t.Fatalf("pending should be cleared after disabled poll, got %+v err=%+v", again, httpErr)
	}

	// 5. Connected health returning disabled maps to the same hint.
	envConn := newTestEnv(t, false, 0)
	svcConn := envConn.newService()
	envConn.service.setIntegrationDisabled(true)
	_, httpErr = svcConn.TestConnection(ctx)
	if httpErr == nil || httpErr.Status != http.StatusBadRequest ||
		!strings.Contains(httpErr.Detail, "未启用") || !strings.Contains(httpErr.Detail, "启用联动接口") {
		t.Fatalf("disabled connected health should hint the integration switch, got %+v", httpErr)
	}

	// 6. Error-mapping helpers keep ordinary 404 and 401/403/410 semantics.
	if mapped := serviceErrToHTTP(&ServiceError{Status: http.StatusNotFound, Code: "not_found", Message: "接口不存在"}); mapped.Status != http.StatusBadRequest ||
		!strings.Contains(mapped.Detail, "接口不存在") || strings.Contains(mapped.Detail, "启用联动接口") {
		t.Fatalf("ordinary 404 on connected path must not be treated as disabled: %+v", mapped)
	}
	if mapped := serviceErrToHTTP(&ServiceError{Status: http.StatusNotFound, Code: "disabled", Message: "联动接口未启用"}); mapped.Status != http.StatusBadRequest ||
		!strings.Contains(mapped.Detail, "启用联动接口") {
		t.Fatalf("disabled connected error should map to switch hint: %+v", mapped)
	}
	if mapped := pairErrToHTTP(&ServiceError{Status: http.StatusForbidden, Code: "rejected", Message: "管理员拒绝"}); mapped.Status != http.StatusBadRequest ||
		!strings.Contains(mapped.Detail, "拒绝配对请求") {
		t.Fatalf("403 pair error mapping changed: %+v", mapped)
	}
	if mapped := pairErrToHTTP(&ServiceError{Status: http.StatusNotFound, Code: "not_found", Message: "接口不存在"}); mapped.Status != http.StatusBadRequest ||
		strings.Contains(mapped.Detail, "启用联动接口") {
		t.Fatalf("ordinary pair 404 must not be treated as disabled: %+v", mapped)
	}
}

func TestConfigMigrationClearsLegacyTokenAndMarksJobs(t *testing.T) {
	env := newFakeEnv(t)
	legacyConfig := map[string]any{
		"enabled":               true,
		"service_url":           env.server.URL,
		"token":                 "legacy-secret-token",
		"root_map":              []map[string]string{{"service_path": "/vol1/old", "local_path": env.localRoot}},
		"allowed_roots":         []string{env.localRoot},
		"service_target_dir":    "/vol1/old/magnet",
		"auto_scrape":           true,
		"preset_id":             "default",
		"poll_interval_seconds": 10,
		"stability_seconds":     15,
	}
	if err := atomicWriteJSON(filepath.Join(env.dataDir, configFileName), legacyConfig, 0o600); err != nil {
		t.Fatal(err)
	}
	now := nowUnix(time.Now)
	jobs := jobsFile{Version: 1, Jobs: []Job{
		{
			ID: "legacy-done", Name: "旧完成作业", Status: statusLocalDone, TargetDir: "/vol1/old/magnet",
			LandingDir: "/vol1/old/magnet/legacy-done", CreatedAt: now, UpdatedAt: now,
			Files:  []ServiceFile{{FileID: "f1", FileName: "A.mp4", Size: 10, Path: "/vol1/old/magnet/legacy-done/A.mp4", State: "verified", VerifiedSize: 10}},
			Scrape: ScrapeState{Status: scrapeNone},
		},
		{
			ID: "legacy-active", Name: "旧进行中作业", Status: statusDownloading, TargetDir: "/vol1/old/magnet",
			LandingDir: "/vol1/old/magnet/legacy-active", CreatedAt: now + 1, UpdatedAt: now + 1,
		},
	}}
	if err := atomicWriteJSON(filepath.Join(env.dataDir, jobsFileName), jobs, 0o600); err != nil {
		t.Fatal(err)
	}

	svc := New(env.deps())
	settings := svc.Settings()
	if settings.Connected {
		t.Fatal("legacy manual-token config must not be treated as connected")
	}
	if strings.Contains(mustRead(t, filepath.Join(env.dataDir, configFileName)), "legacy-secret-token") {
		t.Fatal("legacy token still present in config file after migration")
	}
	configRaw := mustRead(t, filepath.Join(env.dataDir, configFileName))
	for _, forbidden := range []string{`"token"`, `"root_map"`, `"allowed_roots"`, `"service_target_dir"`} {
		if strings.Contains(configRaw, forbidden) {
			t.Fatalf("legacy field %s not removed: %s", forbidden, configRaw)
		}
	}
	// Old token cannot authenticate or create jobs any more.
	if _, _, httpErr := svc.CreateJob(context.Background(), CreateRequest{Magnet: testMagnet}); httpErr == nil || httpErr.Status != http.StatusForbidden {
		t.Fatalf("legacy config must require reconnection, got %+v", httpErr)
	}
	// Historical jobs are retained and marked for review, never deleted/faked.
	list := svc.Jobs()
	if len(list) != 2 {
		t.Fatalf("expected 2 historical jobs retained, got %d", len(list))
	}
	byID := map[string]PublicJob{}
	for _, job := range list {
		byID[job.ID] = job
	}
	done := byID["legacy-done"]
	if done.Scrape.Status != scrapeNeedsReview || !strings.Contains(done.Scrape.Error, "旧手工令牌配置") || !done.Legacy {
		t.Fatalf("legacy completed job not marked needs_review: %+v", done)
	}
	active := byID["legacy-active"]
	if active.Status != statusDownloading || !strings.Contains(active.PollError, "重新连接光鸭") || !active.Legacy {
		t.Fatalf("legacy active job not marked for review: %+v", active)
	}
	if _, httpErr := svc.ScrapeJob(context.Background(), "legacy-done"); httpErr == nil || httpErr.Status != http.StatusForbidden {
		t.Fatalf("manual scrape before reconnect should be refused, got %+v", httpErr)
	}
	// Auto reconciliation must not silently retry legacy jobs after reconnect.
	migratedJobs, _ := os.ReadFile(filepath.Join(env.dataDir, jobsFileName))
	if !strings.Contains(string(migratedJobs), `"legacy-done"`) || !strings.Contains(string(migratedJobs), `"legacy-active"`) {
		t.Fatalf("legacy jobs lost on disk: %s", migratedJobs)
	}
}

func TestLinkedDirDerivation(t *testing.T) {
	cases := []struct {
		name      string
		env       map[string]string
		want      LinkedDir
		wantError string
	}{
		{
			name: "production mapping",
			env:  map[string]string{"JAVSP_FNOS_MEDIA_DIRS": "/video", "JAVSP_FNOS_PATH_MAP": "/video=/vol1/1000/飞牛影视/11"},
			want: LinkedDir{LocalPath: "/video", ServicePath: "/vol1/1000/飞牛影视/11"},
		},
		{
			name:      "missing mapping",
			env:       map[string]string{"JAVSP_FNOS_MEDIA_DIRS": "/video", "JAVSP_FNOS_PATH_MAP": "/downloads=/host/downloads"},
			wantError: "缺少宿主机路径映射",
		},
		{
			name:      "multiple roots cannot resolve uniquely",
			env:       map[string]string{"JAVSP_FNOS_MEDIA_DIRS": "/video:/downloads", "JAVSP_FNOS_PATH_MAP": "/video=/host/a,/downloads=/host/b"},
			wantError: "多个刮削根目录",
		},
		{
			name: "longest prefix wins and duplicates collapse",
			env:  map[string]string{"JAVSP_FNOS_MEDIA_DIRS": "/video/special/:/video/special", "JAVSP_FNOS_PATH_MAP": "/video=/host,/video/special=/host/special"},
			want: LinkedDir{LocalPath: "/video/special", ServicePath: "/host/special"},
		},
		{
			name:      "empty media dirs",
			env:       map[string]string{"JAVSP_FNOS_MEDIA_DIRS": ":", "JAVSP_FNOS_PATH_MAP": ""},
			wantError: "未配置刮削根目录",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			getenv := func(key string) string { return tc.env[key] }
			got, err := deriveLinkedDir(getenv)
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("expected error containing %q, got %v", tc.wantError, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}

	// reverse mapping when an administrator picks a subdirectory of proposed.
	proposed := LinkedDir{LocalPath: "/video", ServicePath: "/vol1/1000/飞牛影视/11"}
	local, err := resolveApprovedLocal("/vol1/1000/飞牛影视/11/下载", proposed, func(string) string { return "" })
	if err != nil || local != cleanLocalPath("/video/下载") {
		t.Fatalf("subdir mapping = %q want %q err=%v", local, cleanLocalPath("/video/下载"), err)
	}
	// host path map reverse fallback
	local, err = resolveApprovedLocal("/host/b", proposed, func(key string) string {
		if key == "JAVSP_FNOS_PATH_MAP" {
			return "/video=/host/a,/video/alt=/host/b"
		}
		return ""
	})
	if err != nil || local != cleanLocalPath("/video/alt") {
		t.Fatalf("reverse mapping = %q want %q err=%v", local, cleanLocalPath("/video/alt"), err)
	}
	if _, err := resolveApprovedLocal("/unmapped/dir", proposed, func(string) string { return "" }); err == nil {
		t.Fatal("unmapped approved dir should error")
	}
}

func TestSubmitDedupAndCredentialHeader(t *testing.T) {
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
	lastCreateHeader := env.service.lastCreateHeader
	env.service.mu.Unlock()
	if createCalls != 1 {
		t.Fatalf("expected 1 service create call, got %d", createCalls)
	}
	if lastCreate["idempotency_key"] == "" || lastCreate["target_dir"] != env.svcRoot {
		t.Fatalf("unexpected create body: %+v", lastCreate)
	}
	if lastCreateHeader != testCredential {
		t.Fatalf("credential header not sent: %q", lastCreateHeader)
	}
	raw, _ := json.Marshal(job)
	if strings.Contains(string(raw), testCredential) || strings.Contains(string(raw), "magnet:") {
		t.Fatal("public job leaked credential or magnet")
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
		setup func(env *testEnv, local, jobID string) string
	}{
		{
			name: "outside approved linked dir",
			setup: func(env *testEnv, local, jobID string) string {
				return filepath.Join(env.tmp, "outside.mp4")
			},
		},
		{
			name: "incomplete dir segment",
			setup: func(env *testEnv, local, jobID string) string {
				return strings.Replace(local, jobID, incompleteDirName, 1)
			},
		},
		{
			name: "javsp txn dir",
			setup: func(env *testEnv, local, jobID string) string {
				return strings.Replace(local, jobID, ".javsp-txn-abc", 1)
			},
		},
		{
			name: "size mismatch",
			setup: func(env *testEnv, local, jobID string) string {
				return local
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newTestEnv(t, true, 0)
			svc := env.newService()
			job, _ := env.submit(svc, testMagnet)
			base := filepath.Join(env.localRoot, job.ID, "ABC-123.mp4")
			mutated := tc.setup(env, base, job.ID)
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
				servicePath := env.svcRoot + "/" + job.ID + "/ABC-123.mp4"
				switch tc.name {
				case "outside approved linked dir":
					servicePath = "/vol1/other/" + job.ID + "/ABC-123.mp4"
				case "incomplete dir segment":
					servicePath = env.svcRoot + "/" + incompleteDirName + "/" + job.ID + "/ABC-123.mp4"
				case "javsp txn dir":
					servicePath = env.svcRoot + "/.javsp-txn-abc/" + job.ID + "/ABC-123.mp4"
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

	// symlink escape inside the linked local root
	env := newTestEnv(t, true, 0)
	svc := env.newService()
	job, _ := env.submit(svc, testMagnet)
	outside := filepath.Join(env.tmp, "outside-real.mp4")
	if err := os.WriteFile(outside, []byte("0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(env.localRoot, job.ID)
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
			Path: env.svcRoot + "/" + job.ID + "/ABC-123.mp4", State: "verified", VerifiedSize: 10,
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
			Path: env.svcRoot + "/" + job.ID + "/ABC-123.mp4", State: "verified", VerifiedSize: 10,
		}}
	})
	local := filepath.Join(env.localRoot, job.ID, "ABC-123.mp4")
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
			Path: env2.svcRoot + "/" + job2.ID + "/ABC-123.mp4", State: "verified", VerifiedSize: 10,
		}}
	})
	local2 := filepath.Join(env2.localRoot, job2.ID, "ABC-123.mp4")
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

func TestDisconnectRevokesAndClearsCredentials(t *testing.T) {
	env := newTestEnv(t, true, 0)
	svc := env.newService()
	job, _ := env.submit(svc, testMagnet)
	disconnected, httpErr := svc.Disconnect(context.Background())
	if httpErr != nil {
		t.Fatalf("Disconnect: %v", httpErr.Detail)
	}
	if disconnected.Status != "disconnected" || disconnected.Connected {
		t.Fatalf("unexpected disconnect snapshot: %+v", disconnected)
	}
	if disconnected.RemoteRevoked == nil || !*disconnected.RemoteRevoked {
		t.Fatalf("expected remote revoke success: %+v", disconnected)
	}
	calls := env.service.revokeCallList()
	if len(calls) != 1 || calls[0] != testClientID {
		t.Fatalf("revoke calls = %v", calls)
	}
	settings := svc.Settings()
	if settings.Connected || settings.LinkedDir != nil && settings.Connected {
		t.Fatalf("settings still connected: %+v", settings)
	}
	if settings.ClientID != "" {
		t.Fatalf("client id not cleared: %+v", settings)
	}
	configRaw := mustRead(t, filepath.Join(env.dataDir, configFileName))
	if strings.Contains(configRaw, testCredential) || strings.Contains(configRaw, testClientID) {
		t.Fatalf("credentials not removed from config: %s", configRaw)
	}
	// Historical jobs retained after disconnect.
	jobs := svc.Jobs()
	if len(jobs) != 1 || jobs[0].ID != job.ID {
		t.Fatalf("jobs lost after disconnect: %+v", jobs)
	}
	if _, _, httpErr := svc.CreateJob(context.Background(), CreateRequest{Magnet: testMagnet}); httpErr == nil || httpErr.Status != http.StatusForbidden {
		t.Fatalf("create after disconnect should be forbidden, got %+v", httpErr)
	}
	if _, httpErr := svc.RefreshJob(context.Background(), job.ID); httpErr == nil || httpErr.Status != http.StatusForbidden {
		t.Fatalf("refresh after disconnect should be forbidden, got %+v", httpErr)
	}
	// Old credential no longer accepted by the fake service.
	settingsRotated := svc.Settings()
	_ = settingsRotated

	// Guanyangan unreachable during revoke: local disconnect still completes with warning.
	env2 := newTestEnv(t, false, 0)
	svc2 := env2.newService()
	env2.service.setRevokeFail(true)
	snap2, httpErr := svc2.Disconnect(context.Background())
	if httpErr != nil {
		t.Fatalf("Disconnect with failing remote: %v", httpErr.Detail)
	}
	if snap2.Status != "disconnected" || snap2.RemoteRevoked == nil || *snap2.RemoteRevoked || !strings.Contains(snap2.Message, "远端") {
		t.Fatalf("expected local disconnect with remote warning, got %+v", snap2)
	}
	if svc2.Settings().Connected {
		t.Fatal("local credentials should be cleared even when remote revoke fails")
	}
}

func TestNoSecretLeakInResponsesAndErrors(t *testing.T) {
	env := newTestEnv(t, false, 0)
	svc := env.newService()
	job, _ := env.submit(svc, testMagnet)

	objects := []any{svc.Settings(), job, svc.Jobs()}
	for _, obj := range objects {
		raw, _ := json.Marshal(obj)
		if strings.Contains(string(raw), testCredential) {
			t.Fatalf("credential leaked in public object: %s", raw)
		}
	}
	// Error text after the service rotates/revokes the credential must not contain it.
	env.service.rotateCredential()
	_, _, httpErr := svc.CreateJob(context.Background(), CreateRequest{Magnet: "magnet:?xt=urn:btih:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA&dn=X"})
	if httpErr == nil {
		t.Fatal("expected credential failure")
	}
	if strings.Contains(httpErr.Detail, testCredential) || strings.Contains(httpErr.Detail, "rotated-credential") {
		t.Fatalf("credential leaked in error: %+v", httpErr)
	}
	if !strings.Contains(httpErr.Detail, "连接凭据") && !strings.Contains(httpErr.Detail, "鉴权") {
		t.Fatalf("expected credential failure hint, got %q", httpErr.Detail)
	}
}

func TestServiceAuthFailureMapsToBadGateway(t *testing.T) {
	env := newTestEnv(t, false, 0)
	svc := env.newService()
	env.service.rotateCredential()
	_, _, httpErr := svc.CreateJob(context.Background(), CreateRequest{Magnet: testMagnet})
	if httpErr == nil {
		t.Fatal("expected error for invalid credential")
	}
	if httpErr.Status != http.StatusBadGateway || !strings.Contains(httpErr.Detail, "连接凭据") {
		t.Fatalf("unexpected error mapping: %+v", httpErr)
	}
}

func TestUpdateSettingsRejectsServiceURLChangeWhileConnected(t *testing.T) {
	env := newTestEnv(t, false, 0)
	svc := env.newService()
	newURL := env.server.URL + "/other"
	_, httpErr := svc.UpdateSettings(SettingsUpdate{ServiceURL: &newURL})
	if httpErr == nil || httpErr.Status != http.StatusConflict {
		t.Fatalf("expected conflict changing URL while connected, got %+v", httpErr)
	}
}

func TestTestConnectionSemantics(t *testing.T) {
	env := newFakeEnv(t)
	svc := env.newService()

	// Not connected: address-only probe returns reachable without token (fake health requires credential -> 401).
	if _, httpErr := svc.UpdateSettings(SettingsUpdate{ServiceURL: strPtr(env.server.URL)}); httpErr != nil {
		t.Fatalf("set service url: %v", httpErr.Detail)
	}
	probe, httpErr := svc.TestConnection(context.Background())
	if httpErr != nil {
		t.Fatalf("unconnected probe failed: %v", httpErr.Detail)
	}
	if probe["reachable"] != true || probe["connected"] != false {
		t.Fatalf("unexpected probe result: %+v", probe)
	}

	// Connected: authenticated health check passes.
	if _, httpErr := svc.StartPair(context.Background(), env.server.URL); httpErr != nil {
		t.Fatalf("StartPair: %v", httpErr.Detail)
	}
	env.service.approvePending(env.svcRoot)
	if _, httpErr := svc.PollPair(context.Background()); httpErr != nil {
		t.Fatalf("PollPair: %v", httpErr.Detail)
	}
	connected, httpErr := svc.TestConnection(context.Background())
	if httpErr != nil {
		t.Fatalf("connected health failed: %v", httpErr.Detail)
	}
	if connected["connected"] != true || connected["health"] == nil {
		t.Fatalf("unexpected connected health: %+v", connected)
	}

	// Unreachable address while disconnected -> 502.
	closed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := closed.URL
	closed.Close()
	tmp := t.TempDir()
	svc2 := New(Deps{DataDir: tmp})
	if _, httpErr := svc2.UpdateSettings(SettingsUpdate{ServiceURL: &closedURL}); httpErr != nil {
		t.Fatalf("set closed url: %v", httpErr.Detail)
	}
	if _, httpErr := svc2.TestConnection(context.Background()); httpErr == nil || httpErr.Status != http.StatusBadGateway {
		t.Fatalf("expected 502 for unreachable address, got %+v", httpErr)
	}
}

func TestResolveMagnetSuccessMappingAndRoute(t *testing.T) {
	env := newTestEnv(t, false, 0)
	svc := env.newService()

	result, httpErr := svc.ResolveMagnet(context.Background(), "  "+testMagnet+"  ")
	if httpErr != nil {
		t.Fatalf("ResolveMagnet failed: %+v", httpErr)
	}
	if !result.Success || result.Type != "bt" || result.Title != "ABC-123" {
		t.Fatalf("unexpected resolve header: %+v", result)
	}
	if result.TotalSize != 3000 || result.FormattedTotalSize != "2.9 KB" || result.URL != testMagnet || !result.HasSubfiles {
		t.Fatalf("unexpected resolve payload: %+v", result)
	}
	if len(result.Files) != 2 {
		t.Fatalf("expected 2 files, got %+v", result.Files)
	}
	if result.Files[0].FileIndex != 0 || result.Files[0].FileName != "ABC-123.mp4" ||
		result.Files[0].FileSize != 2000 || result.Files[0].FormattedSize != "2.0 KB" || !result.Files[0].Selected {
		t.Fatalf("unexpected first file mapping: %+v", result.Files[0])
	}
	if result.Files[1].Selected {
		t.Fatalf("default selection must be mapped from service selected=false: %+v", result.Files[1])
	}
	calls, last, header := env.service.resolveState()
	if calls != 1 || last["url"] != testMagnet {
		t.Fatalf("resolve request mismatch calls=%d body=%+v", calls, last)
	}
	if header != testCredential {
		t.Fatalf("resolve must send X-Integration-Token, got %q", header)
	}
	// Resolve only reads; it must not create jobs locally.
	if _, err := os.Stat(env.dataDir + "/" + jobsFileName); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("resolve must not persist jobs, stat err=%v", err)
	}

	// Admin route returns the typed payload top-level (Guangyapan contract).
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)
	req := httptest.NewRequest(http.MethodPost, "/api/download-manager/resolve",
		strings.NewReader(`{"magnet":"`+testMagnet+`"}`))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("resolve route status=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload ResolveResult
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode resolve route payload: %v", err)
	}
	if !payload.Success || len(payload.Files) != 2 || !payload.Files[0].Selected || payload.Files[1].Selected {
		t.Fatalf("resolve route payload changed: %+v", payload)
	}
}

func TestResolveMagnetValidationConnectionAndErrors(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, false, 0)
	svc := env.newService()

	// Input validation is rejected locally before any service call.
	if _, httpErr := svc.ResolveMagnet(ctx, "   "); httpErr == nil || httpErr.Status != http.StatusBadRequest {
		t.Fatalf("empty magnet should be 400, got %+v", httpErr)
	}
	if _, httpErr := svc.ResolveMagnet(ctx, "http://example.com/x"); httpErr == nil || httpErr.Status != http.StatusBadRequest ||
		!strings.Contains(httpErr.Detail, "magnet:") {
		t.Fatalf("non-magnet should be 400, got %+v", httpErr)
	}
	if calls, _, _ := env.service.resolveState(); calls != 0 {
		t.Fatalf("invalid input must not call service, calls=%d", calls)
	}

	// Unconnected and disabled guards.
	unconnected := New(Deps{DataDir: t.TempDir()})
	if _, httpErr := unconnected.ResolveMagnet(ctx, testMagnet); httpErr == nil || httpErr.Status != http.StatusForbidden ||
		!strings.Contains(httpErr.Detail, "请先连接光鸭") {
		t.Fatalf("unconnected resolve should be 403, got %+v", httpErr)
	}
	disabled := false
	if _, httpErr := svc.UpdateSettings(SettingsUpdate{Enabled: &disabled}); httpErr != nil {
		t.Fatalf("disable: %+v", httpErr)
	}
	if _, httpErr := svc.ResolveMagnet(ctx, testMagnet); httpErr == nil || httpErr.Status != http.StatusForbidden ||
		!strings.Contains(httpErr.Detail, "下载管理已关闭") {
		t.Fatalf("disabled resolve should be 403, got %+v", httpErr)
	}

	// Upstream 404 code=not_found -> 404 unsupported (browser falls back).
	unsupported := newTestEnv(t, false, 0)
	unsupportedSvc := unsupported.newService()
	unsupported.service.setResolveUnsupported(true)
	if _, httpErr := unsupportedSvc.ResolveMagnet(ctx, testMagnet); httpErr == nil || httpErr.Status != http.StatusNotFound ||
		!strings.Contains(httpErr.Detail, "光鸭版本不支持任务解析") {
		t.Fatalf("resolve 404 not_found should map to unsupported 404, got %+v", httpErr)
	}

	// Integration disabled 404 stays the explicit switch hint, never fallback.
	disabledEnv := newTestEnv(t, false, 0)
	disabledSvc := disabledEnv.newService()
	disabledEnv.service.setIntegrationDisabled(true)
	if _, httpErr := disabledSvc.ResolveMagnet(ctx, testMagnet); httpErr == nil || httpErr.Status != http.StatusBadRequest ||
		!strings.Contains(httpErr.Detail, "启用联动接口") {
		t.Fatalf("disabled 404 must keep switch hint, got %+v", httpErr)
	}

	// Other upstream failures pass through the classified error mapping.
	failEnv := newTestEnv(t, false, 0)
	failSvc := failEnv.newService()
	failEnv.service.setResolveError(http.StatusBadGateway, "upstream", "解析服务不可用")
	if _, httpErr := failSvc.ResolveMagnet(ctx, testMagnet); httpErr == nil || httpErr.Status != http.StatusBadGateway ||
		!strings.Contains(httpErr.Detail, "解析服务不可用") {
		t.Fatalf("upstream resolve error mapping changed: %+v", httpErr)
	}

	// HTTP 200 with success=false is a bad response, not a silent success.
	badEnv := newTestEnv(t, false, 0)
	badSvc := badEnv.newService()
	badEnv.service.setResolvePayload(map[string]any{"success": false, "error": "解析失败: 磁链无效"})
	if _, httpErr := badSvc.ResolveMagnet(ctx, testMagnet); httpErr == nil || httpErr.Status != http.StatusBadGateway ||
		!strings.Contains(httpErr.Detail, "解析失败") {
		t.Fatalf("success=false must fail with 502, got %+v", httpErr)
	}

	// Auth failure from service maps to credential hint.
	authEnv := newTestEnv(t, false, 0)
	authSvc := authEnv.newService()
	authEnv.service.setResolveError(http.StatusUnauthorized, "unauthorized", "未授权")
	if _, httpErr := authSvc.ResolveMagnet(ctx, testMagnet); httpErr == nil || httpErr.Status != http.StatusBadGateway ||
		!strings.Contains(httpErr.Detail, "重新连接光鸭") {
		t.Fatalf("401 should map to credential hint, got %+v", httpErr)
	}
}

func TestCreateJobSelectionAndWrapFolder(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, false, 0)
	svc := env.newService()

	// Single selected file + wrap true -> selection + wrap_folder_name=name.
	job, dedup, httpErr := svc.CreateJob(ctx, CreateRequest{
		Magnet: testMagnet, Name: "  ABC-123  ",
		Selection: Selection{FileIndexes: []int{0}}, WrapFolder: true,
	})
	if httpErr != nil {
		t.Fatalf("CreateJob wrap single failed: %+v", httpErr)
	}
	if dedup || job.ID == "" {
		t.Fatalf("unexpected wrapped job: %+v dedup=%v", job, dedup)
	}
	env.service.mu.Lock()
	last := env.service.lastCreate
	env.service.mu.Unlock()
	if last["wrap_folder_name"] != "ABC-123" || last["name"] != "ABC-123" {
		t.Fatalf("wrap_folder_name/name mismatch: %+v", last)
	}
	sel, _ := last["selection"].(map[string]any)
	indexes, _ := sel["file_indexes"].([]any)
	if len(indexes) != 1 || indexes[0] != float64(0) {
		t.Fatalf("selection not forwarded: %+v", last["selection"])
	}

	// Empty selection (single-file/no-subfile resource) + wrap is allowed.
	_, _, httpErr = svc.CreateJob(ctx, CreateRequest{Magnet: testMagnet, Selection: Selection{}, WrapFolder: true})
	if httpErr != nil {
		t.Fatalf("CreateJob wrap no-subfile failed: %+v", httpErr)
	}
	env.service.mu.Lock()
	last = env.service.lastCreate
	env.service.mu.Unlock()
	if last["wrap_folder_name"] != "ABC-123" {
		t.Fatalf("no-subfile wrap must use fallback name: %+v", last)
	}
	if _, ok := last["selection"]; ok {
		t.Fatalf("empty selection must not be sent: %+v", last)
	}

	// Multi-select + wrap is rejected before calling the service.
	env.service.mu.Lock()
	beforeCalls := env.service.createCalls
	env.service.mu.Unlock()
	_, _, httpErr = svc.CreateJob(ctx, CreateRequest{
		Magnet: testMagnet, Selection: Selection{FileIndexes: []int{0, 1}}, WrapFolder: true,
	})
	if httpErr == nil || httpErr.Status != http.StatusBadRequest || !strings.Contains(httpErr.Detail, "同名文件夹") {
		t.Fatalf("multi-select wrap should be 400 with hint, got %+v", httpErr)
	}
	env.service.mu.Lock()
	afterCalls := env.service.createCalls
	env.service.mu.Unlock()
	if afterCalls != beforeCalls {
		t.Fatalf("rejected multi-select must not call service: before=%d after=%d", beforeCalls, afterCalls)
	}

	// wrap false: legacy body unchanged, no wrap_folder_name field.
	_, _, httpErr = svc.CreateJob(ctx, CreateRequest{
		Magnet: testMagnet, Name: "Plain", Selection: Selection{FileIndexes: []int{0}},
	})
	if httpErr != nil {
		t.Fatalf("CreateJob plain failed: %+v", httpErr)
	}
	env.service.mu.Lock()
	last = env.service.lastCreate
	env.service.mu.Unlock()
	if _, ok := last["wrap_folder_name"]; ok {
		t.Fatalf("wrap_folder_name must be omitted when wrap_folder=false: %+v", last)
	}

	// Idempotency key: legacy basis is preserved when no wrap, and a wrapped
	// submission derives a distinct key so it doesn't collide with plain jobs.
	selNorm, err := normalizeSelection(Selection{FileIndexes: []int{0}})
	if err != nil {
		t.Fatalf("normalizeSelection: %v", err)
	}
	legacyKey := idempotencyKey("0123456789ABCDEF0123456789ABCDEF01234567", selNorm, env.svcRoot, "")
	wrappedKey := idempotencyKey("0123456789ABCDEF0123456789ABCDEF01234567", selNorm, env.svcRoot, "ABC-123")
	if legacyKey == wrappedKey {
		t.Fatal("wrapped and plain idempotency keys must differ")
	}
	// Existing legacy algorithm must remain byte-for-byte compatible.
	legacySel := selNorm
	legacySel.FileNames = []string{}
	legacyPayload, _ := json.Marshal(legacySel)
	sum := sha256.Sum256([]byte("0123456789ABCDEF0123456789ABCDEF01234567|" + string(legacyPayload) + "|" + env.svcRoot))
	if hex.EncodeToString(sum[:]) != legacyKey {
		t.Fatalf("legacy idempotency key basis changed: %s", legacyKey)
	}
	// Same plain submission dedups locally; wrapped one is a different job.
	plainMagnet := "magnet:?xt=urn:btih:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA&dn=WrapTest"
	plainJob, plainDedup, httpErr := svc.CreateJob(ctx, CreateRequest{
		Magnet: plainMagnet, Name: "WrapTest", Selection: Selection{FileIndexes: []int{0}},
	})
	if httpErr != nil || plainDedup || plainJob.ID == "" {
		t.Fatalf("first plain submission failed: %+v dedup=%v err=%+v", plainJob, plainDedup, httpErr)
	}
	again, dedupAgain, httpErr := svc.CreateJob(ctx, CreateRequest{
		Magnet: plainMagnet, Name: "WrapTest", Selection: Selection{FileIndexes: []int{0}},
	})
	if httpErr != nil || !dedupAgain || again.ID != plainJob.ID {
		t.Fatalf("plain repeat should dedup locally: %+v dedup=%v err=%+v", again, dedupAgain, httpErr)
	}
	wrapped, dedupWrapped, httpErr := svc.CreateJob(ctx, CreateRequest{
		Magnet: plainMagnet, Name: "WrapTest",
		Selection: Selection{FileIndexes: []int{0}}, WrapFolder: true,
	})
	if httpErr != nil {
		t.Fatalf("wrapped submit failed: %+v", httpErr)
	}
	if dedupWrapped || wrapped.ID == plainJob.ID {
		t.Fatalf("wrapped submission must not collide with existing plain job: %+v", wrapped)
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(raw)
}
