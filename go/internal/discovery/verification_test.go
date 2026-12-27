package discovery

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

type vJob struct {
	token     string
	state     string
	result    map[string]any
	errMsg    string
	errorCode string
}

type fakeVerifyBackend struct {
	mu        sync.Mutex
	tokens    map[string]string // token -> scope
	jobs      map[string]*vJob
	started   []map[string]any
	cancelled []string
	closed    []string
	sessions  []map[string]any
	pending   bool
	startErr  error
	respond   func(url string) (state string, result map[string]any, errMsg string, errorCode string)
}

func newFakeVerifyBackend() *fakeVerifyBackend {
	return &fakeVerifyBackend{tokens: map[string]string{}, jobs: map[string]*vJob{}}
}

func (f *fakeVerifyBackend) RegisterScope(scope string, manualTimeout float64) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	token := "tok-" + scope
	f.tokens[token] = scope
	f.sessions = append(f.sessions, map[string]any{
		"id": "session-1", "scope": scope, "status": "waiting", "phase": "waiting",
		"viewable": true, "needs_interaction": false, "expires_at": float64(time.Now().UnixNano())/1e9 + 300,
	})
	return token, nil
}

func (f *fakeVerifyBackend) Start(token, targetURL string, timeout float64, cookies map[string]any) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.startErr != nil {
		return "", f.startErr
	}
	f.started = append(f.started, map[string]any{"url": targetURL, "timeout": timeout})
	id := "job-" + itoa(len(f.jobs)+1)
	job := &vJob{token: token}
	if f.respond != nil {
		state, result, errMsg, code := f.respond(targetURL)
		job.state, job.result, job.errMsg, job.errorCode = state, result, errMsg, code
	} else if f.pending {
		job.state = "pending"
	} else {
		job.state = "pending"
	}
	f.jobs[id] = job
	return id, nil
}

func (f *fakeVerifyBackend) Result(token, jobID string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	job := f.jobs[jobID]
	if job == nil || job.token != token {
		return map[string]any{"state": "error", "error": "人工验证请求不存在、已过期或任务不匹配"}
	}
	out := map[string]any{"state": job.state}
	if job.result != nil {
		out["result"] = job.result
	}
	if job.errMsg != "" {
		out["error"] = job.errMsg
	}
	if job.errorCode != "" {
		out["error_code"] = job.errorCode
	}
	return out
}

func (f *fakeVerifyBackend) Status() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.sessions...)
}

func (f *fakeVerifyBackend) Cancel(sessionID string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancelled = append(f.cancelled, sessionID)
	return true
}

func (f *fakeVerifyBackend) CloseScope(scope string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = append(f.closed, scope)
	return nil
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition not reached before timeout")
}

func TestVerificationFailureMapping(t *testing.T) {
	cases := []struct {
		message, code string
		state, want   string
	}{
		{"anything", "stalled", "failed", "stalled"},
		{"anything", "empty_stalled", "failed", "connection"},
		{"anything", "connection_lost", "failed", "connection"},
		{"anything", "navigation_failed", "failed", "connection"},
		{"anything", "browser_start", "failed", "browser_start"},
		{"anything", "browser_error", "failed", "browser_error"},
		{"anything", "redirect", "failed", "redirect"},
		{"anything", "page_too_large", "failed", "verify_failed"},
		{"anything", "timeout", "expired", "timeout"},
		{"anything", "cancelled", "cancelled", "cancelled"},
		{"anything", "scope_closed", "cancelled", "cancelled"},
		{"人工验证已取消", "", "cancelled", "cancelled"},
		{"人工验证等待超时", "", "expired", "timeout"},
		{"请求不存在或已过期", "", "expired", "expired"},
		{"需要登录后继续", "", "failed", "login"},
		{"页面长时间没有进展", "", "failed", "stalled"},
		{"连接异常，连接可能已中断", "", "failed", "connection"},
		{"浏览器组件不可用", "", "failed", "browser_start"},
		{"浏览器环境异常", "", "failed", "browser_error"},
		{"空页面", "", "failed", "empty"},
		{"没有权限访问", "", "failed", "permission"},
		{"跳转到其他网站", "", "failed", "redirect"},
		{"未知错误", "", "failed", "verify_failed"},
		{"", "", "failed", "verify_failed"},
	}
	for _, tc := range cases {
		state, code := VerificationFailure(tc.message, tc.code)
		if state != tc.state || code != tc.want {
			t.Errorf("VerificationFailure(%q,%q) = %s/%s, want %s/%s", tc.message, tc.code, state, code, tc.state, tc.want)
		}
	}
}

func TestVerificationBudgetConstants(t *testing.T) {
	if FlareSolverrTimeoutBudget(60) != 150 {
		t.Fatalf("FlareSolverr timeout budget = %v", FlareSolverrTimeoutBudget(60))
	}
	if got := ManualBudget(25, map[string]any{"manual_browser_enabled": true, "manual_browser_timeout": 180}); got != 25+370 {
		t.Fatalf("ManualBudget = %v", got)
	}
	if RankingVerificationContinueSeconds != 25 || RankingVerificationPageSeconds != 15 ||
		ChallengeNoProgressWindow != 150 || ManualFallbackSeconds != 120 ||
		SessionExtensionSeconds != 120 || SessionExtensionLimit != 240 ||
		EmptyStallAfter != 6 || ReadFailureGrace != 4 || ManualFallbackMinBudget != 30 {
		t.Fatal("budget constants drifted from frozen semantics")
	}
}

func TestAttachVerificationAndAutoPayload(t *testing.T) {
	chart := map[string]any{"source": "javdb", "period": "daily", "error_code": "challenge"}
	attached := AttachVerification(chart)
	ver, ok := attached["verification"].(map[string]any)
	if !ok || ver["available"] != true || ver["host"] != "javdb.com" ||
		ver["url"] != "https://javdb.com/rankings/movies?p=daily&t=censored&locale=en" {
		t.Fatalf("attached = %#v", attached)
	}
	nonChallenge := map[string]any{"source": "javdb", "period": "daily", "error_code": "rate_limit"}
	if out := AttachVerification(nonChallenge); out["verification"] != nil {
		t.Fatalf("non-challenge must not attach verification: %#v", out)
	}
	public := map[string]any{
		"id": "id1", "state": "waiting", "phase": "waiting", "viewable": true,
		"needs_interaction": false, "session_id": "s1", "started_at": "t0", "expires_at": "t1",
		"version": "", "import_scope": "", "terminal_reason": "", "error": "", "error_code": "",
	}
	payload := AutoVerificationPayload(public)
	if payload["auto"] != true || payload["id"] != "id1" || payload["operation_id"] != "id1" || payload["page"] != 1 {
		t.Fatalf("payload = %#v", payload)
	}
}

func TestRefreshRequiresConfirmationAndReusesConfirmedSession(t *testing.T) {
	backend := newFakeVerifyBackend()
	backend.pending = true
	registry := NewVerificationRegistry(backend)
	chart := AttachVerification(map[string]any{"source": "javdb", "period": "daily", "error_code": "challenge"})
	out := registry.MaybeAutoVerify(chart)
	ver, _ := out["verification"].(map[string]any)
	if ver["state"] != "pending_confirmation" || ver["id"] != nil || len(backend.started) != 0 || len(registry.SortedVerificationIDs()) != 0 {
		t.Fatal("refresh must not allocate a verification")
	}
	rec, _, err := registry.Begin("javdb", "daily")
	if err != nil {
		t.Fatal(err)
	}
	id := rec.ID
	// A second refresh joins the same active session instead of opening another desktop.
	out2 := registry.MaybeAutoVerify(chart)
	ver2, _ := out2["verification"].(map[string]any)
	if ver2["id"] != id {
		t.Fatalf("expected shared verification session, got %v vs %v", ver2["id"], id)
	}
	backend.mu.Lock()
	startCount := len(backend.started)
	backend.mu.Unlock()
	if startCount != 1 {
		t.Fatalf("browser starts = %d, want 1", startCount)
	}
	// Non-challenge charts are returned unchanged.
	same := map[string]any{"source": "javdb", "period": "daily", "error_code": "rate_limit"}
	if got := registry.MaybeAutoVerify(same); got["verification"] != nil {
		t.Fatalf("rate_limit must not auto verify: %#v", got)
	}
	// Cancel terminal state.
	if public, ok := registry.Cancel(id); !ok || public["state"] != "cancelled" || public["terminal_reason"] != "cancelled" {
		t.Fatalf("cancel = %#v, %v", public, ok)
	}
	if _, ok := registry.Cancel("missing"); ok {
		t.Fatal("cancel unknown id must fail")
	}
	// Browser unavailable keeps the ordinary challenge entry.
	failing := newFakeVerifyBackend()
	failing.startErr = &SourceError{Message: "browser unavailable"}
	registry2 := NewVerificationRegistry(failing)
	bare := AttachVerification(map[string]any{"source": "javdb", "period": "daily", "error_code": "challenge"})
	out3 := registry2.MaybeAutoVerify(bare)
	ver3, _ := out3["verification"].(map[string]any)
	if _, hasAuto := ver3["auto"]; hasAuto {
		t.Fatalf("failed auto verify must keep normal challenge entry: %#v", out3)
	}
	if _, _, err := registry2.Begin("javdb", "daily"); err == nil {
		t.Fatal("begin with failing backend must error")
	}
	if _, _, err := registry.Begin("unknown", "daily"); err == nil || !IsSelectionError(err) {
		t.Fatalf("unknown source begin error = %v", err)
	}
}

func TestConcurrentConfirmationCancelDuringStart(t *testing.T) {
	backend := newFakeVerifyBackend()
	registry := NewVerificationRegistry(backend)
	starting, release := make(chan struct{}), make(chan struct{})
	backend.respond = func(string) (string, map[string]any, string, string) {
		close(starting)
		<-release
		return "pending", nil, "", ""
	}
	done := make(chan error, 1)
	go func() {
		_, _, err := registry.Begin("javdb", "daily")
		done <- err
	}()
	<-starting
	rec, shared, err := registry.Begin("javdb", "daily")
	if err != nil || !shared {
		close(release)
		t.Fatal("concurrent confirmation did not join the starting operation")
	}
	registry.Cancel(rec.ID)
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	backend.mu.Lock()
	defer backend.mu.Unlock()
	if len(backend.started) != 1 || len(backend.closed) != 1 || registry.Find(rec.ID)["state"] != "cancelled" {
		t.Fatal("a cancelled start must release the single scope and stay cancelled")
	}
}

func TestSupersedeCancelsOlderVerifications(t *testing.T) {
	backend := newFakeVerifyBackend()
	backend.pending = true
	registry := NewVerificationRegistry(backend)
	registry.Clock = func() float64 { return 1000 }
	record, _, err := registry.Begin("javdb", "daily")
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool {
		return registry.Find(record.ID)["session_id"] == "session-1"
	})
	// Newer page fetched before the verification started does not win.
	registry.Supersede("javdb", "daily", 500)
	if rec := registry.Find(record.ID); rec["state"] == "done" {
		t.Fatal("older fetched page must not supersede a newer verification")
	}
	registry.Supersede("javdb", "daily", 2000)
	rec := registry.Find(record.ID)
	if rec["state"] != "done" {
		t.Fatalf("newer page must supersede waiting verification: %#v", rec)
	}
	if !record.CancelRequested() {
		t.Fatal("superseded record cancel flag not set")
	}
	backend.mu.Lock()
	cancelledSessions := append([]string(nil), backend.cancelled...)
	closedScopes := append([]string(nil), backend.closed...)
	backend.mu.Unlock()
	if len(cancelledSessions) == 0 || cancelledSessions[0] != "session-1" {
		t.Fatalf("browser cancel not called: %v", cancelledSessions)
	}
	if len(closedScopes) == 0 {
		t.Fatal("scope not closed after supersede")
	}
}

func TestVerificationCompleteImportsVerifiedBoard(t *testing.T) {
	path := t.TempDir() + "/cache.json"
	cacheNow := 5000.0
	cache := NewRankingCache(path, func(string) (string, error) { return "", NewSourceError("no network", 0, "offline") })
	cache.Clock = func() float64 { return cacheNow }
	cache.TTL = 3600
	backend := newFakeVerifyBackend()
	pageURL := RankingPageURL("javdb", "weekly", 1)
	backend.respond = func(url string) (string, map[string]any, string, string) {
		return "done", map[string]any{
			"status": 200, "url": pageURL,
			"response": javdbBoard(movieCard("ABC-001", "First", "first")),
		}, "", ""
	}
	registry := NewVerificationRegistry(backend)
	registry.Clock = func() float64 { return 4000 }
	registry.Importer = cache
	record, _, err := registry.Begin("javdb", "weekly")
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, 3*time.Second, func() bool {
		public := registry.Find(record.ID)
		state, _ := public["state"].(string)
		return state == "done" || state == "failed"
	})
	public := registry.Find(record.ID)
	if public["state"] != "done" || public["import_scope"] != "full" || public["version"] == "" || public["error_code"] != "" {
		t.Fatalf("public = %#v", public)
	}
	chart := cache.Peek("javdb", "weekly")
	if chart == nil || chart["import_origin"] != "verification" || chart["is_complete"] != true {
		t.Fatalf("cache chart = %#v", chart)
	}
	if chart["items"].([]any)[0].(map[string]any)["code"] != "ABC-001" {
		t.Fatalf("items = %#v", chart["items"])
	}
}

func TestVerificationPagedPartialKeepsCompleteBoard(t *testing.T) {
	path := t.TempDir() + "/cache.json"
	cacheNow := 100.0
	cache := NewRankingCache(path, func(string) (string, error) { return "", NewSourceError("no network", 0, "offline") })
	cache.Clock = func() float64 { return cacheNow }
	cache.TTL = 3600
	// Seed a complete board older than the verification start.
	if _, err := cache.ImportItems("javlibrary_top", "monthly", makeRows("OLD", 5), pageURL("javlibrary_top", "monthly", 1), "", "full", 1); err != nil {
		t.Fatal(err)
	}
	codes := make([]string, 0, 25)
	for i := 1; i <= 25; i++ {
		codes = append(codes, "NEW-"+pad3(i))
	}
	backend := newFakeVerifyBackend()
	backend.respond = func(url string) (string, map[string]any, string, string) {
		if strings.Contains(url, "page=2") {
			return "error", nil, "后续榜单页面再次要求人工验证，已停止续取", "stalled"
		}
		return "done", map[string]any{
			"status": 200, "url": pageURL("javlibrary_top", "monthly", 1),
			"response": javlibraryPage(codes),
		}, "", ""
	}
	cacheNow = 300
	backend.mu.Lock()
	for _, session := range backend.sessions {
		session["needs_interaction"] = false
	}
	backend.mu.Unlock()
	sessionsPatched := false
	registry := NewVerificationRegistry(backend)
	registry.Clock = func() float64 { return 200 }
	registry.Importer = cache
	// Patch fake backend RegisterScope to not flag interaction on page 2 check:
	// continueVerification cancels when scope session needs_interaction; default false is fine.
	record, _, err := registry.Begin("javlibrary_top", "monthly")
	if err != nil {
		t.Fatal(err)
	}
	_ = sessionsPatched
	waitFor(t, 4*time.Second, func() bool {
		public := registry.Find(record.ID)
		state, _ := public["state"].(string)
		return state == "done" || state == "failed"
	})
	public := registry.Find(record.ID)
	if public["state"] != "done" || public["import_scope"] != "first_page" || public["error_code"] != "partial" {
		t.Fatalf("public = %#v", public)
	}
	if !strings.Contains(public["error"].(string), "仅恢复首页") {
		t.Fatalf("partial note = %v", public["error"])
	}
	// Complete board untouched; independent first-page snapshot written.
	complete := cache.Peek("javlibrary_top", "monthly")
	if complete["items"].([]any)[0].(map[string]any)["code"] != "OLD-001" {
		t.Fatalf("complete board overwritten: %#v", complete)
	}
	snapshot := cache.FirstPage("javlibrary_top", "monthly")
	if snapshot == nil || snapshot["import_origin"] != "verification" || snapshot["items"].([]any)[0].(map[string]any)["code"] != "NEW-001" {
		t.Fatalf("first page snapshot = %#v", snapshot)
	}
}

// TestVerificationJavLibraryWantedShellRetry is the 195 regression: the first
// verified page is the clean 5.6KB navigation/login shell (zero list markers)
// -> VerifiedPageRows returns not_indexed -> the registry re-navigates page 1
// once in the same scope, gets the full board, continues to page 2, and
// imports 40 verified rows with the same field shape as Python.
func TestVerificationJavLibraryWantedShellRetry(t *testing.T) {
	path := t.TempDir() + "/cache.json"
	cache := NewRankingCache(path, func(string) (string, error) { return "", NewSourceError("no network", 0, "offline") })
	cache.Clock = func() float64 { return 100 }
	cache.TTL = 3600
	codes := make([]string, 40)
	for i := range codes {
		codes[i] = fmt.Sprintf("TST-%03d", i+1)
	}
	page1Codes, page2Codes := codes[:25], codes[25:]
	backend := newFakeVerifyBackend()
	var startedURLs []string
	page1Calls := 0
	backend.respond = func(url string) (string, map[string]any, string, string) {
		startedURLs = append(startedURLs, url)
		if strings.Contains(url, "page=2") {
			return "done", map[string]any{
				"status": 200, "url": pageURL("javlibrary_wanted", "monthly", 2),
				"response": javlibraryPage(page2Codes),
			}, "", ""
		}
		page1Calls++
		if page1Calls == 1 {
			return "done", map[string]any{
				"status": 200, "url": pageURL("javlibrary_wanted", "monthly", 1),
				"response": javlibraryShellFixture(),
			}, "", ""
		}
		return "done", map[string]any{
			"status": 200, "url": pageURL("javlibrary_wanted", "monthly", 1),
			"response": javlibraryPage(page1Codes),
		}, "", ""
	}
	registry := NewVerificationRegistry(backend)
	registry.Clock = func() float64 { return 50 }
	registry.Importer = cache
	record, _, err := registry.Begin("javlibrary_wanted", "monthly")
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, 4*time.Second, func() bool {
		public := registry.Find(record.ID)
		state, _ := public["state"].(string)
		return state == "done" || state == "failed"
	})
	public := registry.Find(record.ID)
	if public["state"] != "done" || public["import_scope"] != "full" || public["error_code"] != "" {
		t.Fatalf("public = %#v", public)
	}
	if len(startedURLs) != 3 || !strings.Contains(startedURLs[0], "page=1") ||
		!strings.Contains(startedURLs[1], "page=1") || !strings.Contains(startedURLs[2], "page=2") {
		t.Fatalf("started URLs = %v, want page1, page1(retry), page2", startedURLs)
	}
	chart := cache.Peek("javlibrary_wanted", "monthly")
	if chart == nil || chart["import_origin"] != "verification" || chart["is_complete"] != true {
		t.Fatalf("cache chart = %#v", chart)
	}
	if chart["total_items"] != 40 || len(chart["items"].([]any)) != 40 {
		t.Fatalf("total_items = %v items=%d, want 40", chart["total_items"], len(chart["items"].([]any)))
	}
	first := chart["items"].([]any)[0].(map[string]any)
	last := chart["items"].([]any)[39].(map[string]any)
	if first["code"] != "TST-001" || last["code"] != "TST-040" || first["source"] != "javlibrary_wanted" {
		t.Fatalf("first=%#v last=%#v", first, last)
	}
}

// TestVerificationShellRetryIsBoundedOnce: when the re-navigate also returns
// the shell, the verification fails with not_indexed after exactly one retry
// (two page-1 starts) and never writes the cache.
func TestVerificationShellRetryIsBoundedOnce(t *testing.T) {
	path := t.TempDir() + "/cache.json"
	cache := NewRankingCache(path, func(string) (string, error) { return "", NewSourceError("no network", 0, "offline") })
	backend := newFakeVerifyBackend()
	starts := 0
	backend.respond = func(url string) (string, map[string]any, string, string) {
		starts++
		return "done", map[string]any{
			"status": 200, "url": pageURL("javlibrary_wanted", "monthly", 1),
			"response": javlibraryShellFixture(),
		}, "", ""
	}
	registry := NewVerificationRegistry(backend)
	registry.Clock = func() float64 { return 50 }
	registry.Importer = cache
	record, _, err := registry.Begin("javlibrary_wanted", "monthly")
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, 4*time.Second, func() bool {
		public := registry.Find(record.ID)
		state, _ := public["state"].(string)
		return state == "done" || state == "failed"
	})
	public := registry.Find(record.ID)
	if public["state"] != "failed" || public["error_code"] != "not_indexed" {
		t.Fatalf("public = %#v", public)
	}
	if starts != 2 {
		t.Fatalf("starts = %d, want 2 (initial + one retry)", starts)
	}
	if chart := cache.Peek("javlibrary_wanted", "monthly"); chart != nil {
		t.Fatalf("shell must not write cache: %#v", chart)
	}
}

func TestVerificationContinuationRetriesOnceAndImportsCompleteBoard(t *testing.T) {
	pageOne := make([]string, 0, 20)
	pageTwo := make([]string, 0, 20)
	for i := 1; i <= 20; i++ {
		pageOne = append(pageOne, "P1-"+pad3(i))
		pageTwo = append(pageTwo, "P2-"+pad3(i))
	}
	path := t.TempDir() + "/cache.json"
	cache := NewRankingCache(path, func(string) (string, error) {
		return "", NewSourceError("no network", 0, "offline")
	})
	cache.Clock = func() float64 { return 500 }
	cache.TTL = 3600
	backend := newFakeVerifyBackend()
	var mu sync.Mutex
	attempts := 0
	backend.respond = func(url string) (string, map[string]any, string, string) {
		if strings.Contains(url, "page=2") {
			mu.Lock()
			attempts++
			seen := attempts
			mu.Unlock()
			if seen == 1 {
				return "error", nil, "后续榜单页面读取失败", "stalled"
			}
			return "done", map[string]any{"status": 200, "url": pageURL("javlibrary_top", "monthly", 2),
				"response": javlibraryPage(pageTwo)}, "", ""
		}
		return "done", map[string]any{"status": 200, "url": pageURL("javlibrary_top", "monthly", 1),
			"response": javlibraryPage(pageOne)}, "", ""
	}
	registry := NewVerificationRegistry(backend)
	registry.Clock = func() float64 { return 400 }
	registry.Importer = cache
	record, _, err := registry.Begin("javlibrary_top", "monthly")
	if err != nil {
		t.Fatal(err)
	}
	// The administrator already cleared the challenge: the session is not
	// asking for interaction while the continuation pages are read.
	backend.mu.Lock()
	for _, session := range backend.sessions {
		session["status"], session["phase"], session["needs_interaction"] = "ready", "ready", false
	}
	backend.mu.Unlock()
	waitFor(t, 5*time.Second, func() bool {
		public := registry.Find(record.ID)
		state, _ := public["state"].(string)
		return state == "done" || state == "failed"
	})
	public := registry.Find(record.ID)
	if public["state"] != "done" || public["import_scope"] != "full" || public["error_code"] != "" {
		t.Fatalf("public = %#v", public)
	}
	complete := cache.Peek("javlibrary_top", "monthly")
	if complete == nil || complete["is_complete"] != true || len(complete["items"].([]any)) != 40 {
		t.Fatalf("complete board = %#v", complete)
	}
	if complete["stale"] != false {
		t.Fatalf("restored board is stale: %#v", complete)
	}
	if snapshot := cache.FirstPage("javlibrary_top", "monthly"); snapshot != nil {
		t.Fatalf("complete import must drop the first-page snapshot: %#v", snapshot)
	}
	mu.Lock()
	seen := attempts
	mu.Unlock()
	if seen != 2 {
		t.Fatalf("continuation attempts = %d, want 2 (one retry)", seen)
	}
}

// A successful verification supersedes a refresh failure recorded before it
// started, because the administrator just proved the source answers again.
// A verified first-page restore supersedes the challenge failure recorded in
// the same round (a refresh that failed while the automatic browser was still
// opening/solving), but a refresh that failed AFTER the browser read the page
// is a genuinely newer round and stays current.
func TestImportVerifiedClearsSameRoundFailureAndKeepsNewerRoundFailure(t *testing.T) {
	for _, tc := range []struct {
		name       string
		pageReadAt float64
		wantError  bool
	}{
		{name: "failure before the verified page was read", pageReadAt: 260, wantError: false},
		{name: "failure after the verified page was read", pageReadAt: 120, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := t.TempDir() + "/cache.json"
			now := 100.0
			cache := NewRankingCache(path, func(string) (string, error) {
				return "", NewSourceError("www.f101w.com 返回 HTTP 403：Cloudflare 人机验证", 0, "challenge")
			})
			cache.Clock = func() float64 { return now }
			cache.TTL = 3600
			seedComplete(t, cache, "javlibrary_top", "monthly", "OLD", 40)
			now = 150
			if _, err := cache.Get("javlibrary_top", strPtr("monthly"), true); err != nil {
				t.Fatalf("failed refresh: %v", err)
			}
			now = 300
			before := 200.0
			readAt := tc.pageReadAt
			if _, err := cache.ImportVerified("javlibrary_top", "monthly", javlibraryPage([]string{"NEW-001"}),
				pageURL("javlibrary_top", "monthly", 1), 1, &before, &readAt, "op-1"); err != nil {
				t.Fatalf("ImportVerified: %v", err)
			}
			complete := cache.Peek("javlibrary_top", "monthly")
			if len(complete["items"].([]any)) != 40 {
				t.Fatalf("complete board = %#v", complete)
			}
			cleared := complete["error"] == "" && complete["error_code"] == "" && complete["stale"] == false
			if tc.wantError && cleared {
				t.Fatalf("newer round failure was cleared: %#v", complete)
			}
			if !tc.wantError && !cleared {
				t.Fatalf("same round failure stayed on the restored board: %#v", complete)
			}
		})
	}
}

// A full paged board that finished after a newer refresh already failed must
// not overwrite that newer failure: the verified rows stay as the independent
// snapshot and the complete board keeps the newer error.
func TestImportVerifiedBoardKeepsNewerRoundFailure(t *testing.T) {
	path := t.TempDir() + "/cache.json"
	now := 100.0
	cache := NewRankingCache(path, func(string) (string, error) {
		return "", NewSourceError("MissAV 返回 HTTP 403（Cloudflare 人机验证，未自动绕过）", 403, "challenge")
	})
	cache.Clock = func() float64 { return now }
	cache.TTL = 3600
	seedComplete(t, cache, "more_hot", "daily", "OLD", 12)
	now = 150
	if _, err := cache.Get("more_hot", strPtr("daily"), true); err != nil {
		t.Fatalf("failed refresh: %v", err)
	}
	now = 300
	readAt := 120.0 // the browser read page 1 before the newer refresh failure
	rows := makeRows("NEW", 12)
	for i := range rows {
		rows[i]["source"] = "more_hot"
	}
	before := 200.0
	chart, err := cache.ImportVerifiedBoard("more_hot", "daily", rows, pageURL("more_hot", "daily", 1), "", &before, &readAt, "op-1")
	if err != nil {
		t.Fatalf("ImportVerifiedBoard: %v", err)
	}
	if chart["import_scope"] != "first_page" || chart["is_complete"] != false {
		t.Fatalf("verified rows should stay a snapshot beside the newer failure: %#v", chart)
	}
	complete := cache.Peek("more_hot", "daily")
	if len(complete["items"].([]any)) != 12 || complete["error_code"] != "challenge" {
		t.Fatalf("complete board lost the newer round failure: %#v", complete)
	}
	snapshot := cache.FirstPage("more_hot", "daily")
	if snapshot == nil || snapshot["import_origin"] != "verification" || snapshot["error_code"] != "" {
		t.Fatalf("verified snapshot = %#v", snapshot)
	}
}

// A full paged board finishing in the same round writes the complete board and
// clears that round's old challenge failure.
func TestImportVerifiedBoardClearsSameRoundFailure(t *testing.T) {
	path := t.TempDir() + "/cache.json"
	now := 100.0
	cache := NewRankingCache(path, func(string) (string, error) {
		return "", NewSourceError("MissAV 返回 HTTP 403（Cloudflare 人机验证，未自动绕过）", 403, "challenge")
	})
	cache.Clock = func() float64 { return now }
	cache.TTL = 3600
	seedComplete(t, cache, "more_hot", "daily", "OLD", 12)
	now = 150
	if _, err := cache.Get("more_hot", strPtr("daily"), true); err != nil {
		t.Fatalf("failed refresh: %v", err)
	}
	now = 300
	rows := makeRows("NEW", 12)
	for i := range rows {
		rows[i]["source"] = "more_hot"
	}
	before := 200.0
	readAt := 260.0 // page read after the failure of the same round
	chart, err := cache.ImportVerifiedBoard("more_hot", "daily", rows, pageURL("more_hot", "daily", 1), "", &before, &readAt, "op-1")
	if err != nil {
		t.Fatalf("ImportVerifiedBoard: %v", err)
	}
	if chart["import_scope"] != "full" || chart["error_code"] != "" || chart["stale"] != false {
		t.Fatalf("complete verified board = %#v", chart)
	}
	complete := cache.Peek("more_hot", "daily")
	if complete["error_code"] != "" || len(complete["items"].([]any)) != 12 {
		t.Fatalf("complete board kept the old error: %#v", complete)
	}
}
