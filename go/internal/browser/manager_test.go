package browser

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"javsp-go/internal/contracts"
	"javsp-go/internal/sidecar"
)

const (
	cleanHTML     = `<html><head><title>Rankings</title></head><body><table><tr><td>ABC-123</td></tr></table></body></html>`
	challengeHTML = `<html><head><title>Just a moment...</title></head><body><script>window._cf_chl_opt={};</script></body></html>`
	targetURL     = "https://www.example.com/rankings"
)

func testManager(clock *testClock, ff *fakeFactory, lease DesktopLease, hub DesktopRevoker) *Manager {
	if lease == nil {
		lease = NewLocalLease()
	}
	return New(Config{
		DriverFactory: ff.factory,
		Lease:         lease,
		Hub:           hub,
		NowMono:       clock.nowMono,
		NowWall:       clock.nowWall,
		Port:          8090,
		Scheme:        "http",
	})
}

func cleanSession() *fakeSession {
	return &fakeSession{defaultHTML: cleanHTML, defaultURL: targetURL, liveProbe: true}
}

// challengeSession keeps a challenge page with a live probe state.
func challengeSession(state *PageState) *fakeSession {
	return &fakeSession{
		defaultHTML: challengeHTML,
		defaultURL:  targetURL,
		liveProbe:   true,
		evalFunc: func(expr string) (any, error) {
			if expr == PasswordProbeJS {
				return false, nil
			}
			if state == nil {
				return nil, nil
			}
			return map[string]any{
				"ready": state.Ready, "url": targetURL, "title": state.Title,
				"text": state.Text, "resources": state.Resources,
				"interactive": state.Interactive, "controls": []any{},
			}, nil
		},
	}
}

func registerToken(t *testing.T, m *Manager, scope string, manualTimeout int) string {
	t.Helper()
	env := m.RegisterScope(scope, manualTimeout)
	token := env[contracts.EnvManualBrowserTok]
	if token == "" {
		t.Fatal("RegisterScope returned no token")
	}
	return token
}

func TestRegisterScopeEnvAndReissue(t *testing.T) {
	clock := newTestClock()
	m := testManager(clock, &fakeFactory{}, nil, nil)
	env := m.RegisterScope("task-1", 180)
	if env[contracts.EnvManualBrowserURL] != "http://127.0.0.1:8090/api/manual-browser/internal/fetch" {
		t.Fatalf("env URL = %q", env[contracts.EnvManualBrowserURL])
	}
	token := env[contracts.EnvManualBrowserTok]
	if _, _, err := m.resolveScope(token); err != nil {
		t.Fatalf("fresh token invalid: %v", err)
	}
	env2 := m.RegisterScope("task-1", 180)
	if env2[contracts.EnvManualBrowserTok] == token {
		t.Fatal("reissue must mint a new token")
	}
	if _, _, err := m.resolveScope(token); err == nil {
		t.Fatal("old token must be closed by reissue")
	}
}

func TestRegisterScopeClamp(t *testing.T) {
	cases := []struct {
		manualTimeout int
		wantEffective float64
	}{
		{0, 180},   // default
		{10, 30},   // clamp up
		{500, 300}, // clamp down
		{120, 120},
	}
	for _, tc := range cases {
		clock := newTestClock()
		release := make(chan struct{})
		s := cleanSession()
		s.htmlFunc = func() (string, error) { <-release; return cleanHTML, nil }
		ff := &fakeFactory{sessions: []*fakeSession{s}}
		m := testManager(clock, ff, nil, nil)
		token := registerToken(t, m, "task", tc.manualTimeout)
		jobID, err := m.Start(context.Background(), token, targetURL, 1000, nil, "")
		if err != nil {
			t.Fatalf("start: %v", err)
		}
		_ = jobID
		id := sessionIDFromJob(t, m, "task", 2*time.Second)
		rows, _ := m.Status(context.Background())
		var total float64
		for _, row := range rows {
			if row["id"] == id {
				total, _ = row["total_deadline"].(float64)
			}
		}
		want := clock.nowWall() + tc.wantEffective
		if total < want-0.5 || total > want+0.5 {
			t.Fatalf("manualTimeout %d: total_deadline %v, want ~%v", tc.manualTimeout, total, want)
		}
		close(release)
		waitJobState(t, m, token, jobID, 2*time.Second)
		m.Shutdown()
	}
}

func TestStartResultHappyPath(t *testing.T) {
	clock := newTestClock()
	s := cleanSession()
	ff := &fakeFactory{sessions: []*fakeSession{s}}
	hub := &recordingRevoker{}
	m := testManager(clock, ff, nil, hub)
	token := registerToken(t, m, "task", 180)
	jobID, err := m.Start(context.Background(), token, targetURL, 60, map[string]any{"sid": "v"}, "")
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	out := waitJobState(t, m, token, jobID, 3*time.Second)
	if out.state != "done" {
		t.Fatalf("state = %q err = %q", out.state, out.errMsg)
	}
	if out.result["status"] != 200 || out.result["url"] != targetURL || out.result["response"] != cleanHTML {
		t.Fatalf("result = %v", out.result)
	}
	if s.cookieCallCount() != 1 {
		t.Fatalf("cookies must be injected once before navigation, got %d", s.cookieCallCount())
	}
	if len(s.navigated) != 1 || s.navigated[0] != targetURL {
		t.Fatalf("navigated = %v", s.navigated)
	}
	// Success refunds the attempt: a second start is allowed (same owner
	// cookies so the idle driver is reused).
	job2, err := m.Start(context.Background(), token, targetURL, 60, map[string]any{"sid": "v"}, "")
	if err != nil {
		t.Fatalf("second start after success: %v", err)
	}
	_ = job2
	// Terminal record: completed/ended, redacted public fields.
	rows, _ := m.Status(context.Background())
	found := false
	for _, row := range rows {
		if row["terminal_reason"] == "completed" {
			found = true
			if row["phase"] != "ended" || row["viewable"] != false || row["needs_interaction"] != false {
				t.Fatalf("terminal row = %v", row)
			}
			for _, key := range []string{"id", "scope", "host", "status", "expires_at", "phase", "viewable", "needs_interaction", "stage_started_at", "phase_deadline", "total_deadline", "terminal_reason", "terminal_at"} {
				if _, ok := row[key]; !ok {
					t.Fatalf("terminal row missing %s", key)
				}
			}
		}
	}
	if !found {
		t.Fatal("no completed terminal record")
	}
	if len(hub.calls()) == 0 {
		t.Fatal("desktop must be revoked when the session ends")
	}
	m.Shutdown()
}

func TestStartAttemptLimit(t *testing.T) {
	clock := newTestClock()
	s := &fakeSession{defaultHTML: cleanHTML, defaultURL: targetURL, navigateErr: errors.New("boom")}
	ff := &fakeFactory{sessions: []*fakeSession{s, s, s}}
	m := testManager(clock, ff, nil, nil)
	token := registerToken(t, m, "task", 180)
	for i := 0; i < 2; i++ {
		jobID, err := m.Start(context.Background(), token, targetURL, 60, nil, "")
		if err != nil {
			t.Fatalf("start %d: %v", i, err)
		}
		out := waitJobState(t, m, token, jobID, 3*time.Second)
		if out.code != "navigation_failed" {
			t.Fatalf("failure %d code = %q", i, out.code)
		}
	}
	if _, err := m.Start(context.Background(), token, targetURL, 60, nil, ""); err == nil || err.Error() != errAttemptsUsed {
		t.Fatalf("third start = %v, want attempts exhausted", err)
	}
	m.Shutdown()
}

func TestStartBudgetExhausted(t *testing.T) {
	clock := newTestClock()
	s := cleanSession()
	ff := &fakeFactory{sessions: []*fakeSession{s}}
	m := testManager(clock, ff, nil, nil)
	token := registerToken(t, m, "task", 30) // total budget 2*(30+5)=70
	jobID, err := m.Start(context.Background(), token, targetURL, 60, nil, "")
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	waitJobState(t, m, token, jobID, 3*time.Second)
	clock.advance(69) // remaining 1 < 2
	if _, err := m.Start(context.Background(), token, targetURL, 10, nil, ""); err == nil || err.Error() != errBudgetSpent {
		t.Fatalf("budget start = %v, want budget spent", err)
	}
	m.Shutdown()
}

func TestResultValidationAndExpiry(t *testing.T) {
	clock := newTestClock()
	release := make(chan struct{})
	s := cleanSession()
	s.htmlFunc = func() (string, error) { <-release; return cleanHTML, nil }
	ff := &fakeFactory{sessions: []*fakeSession{s}}
	m := testManager(clock, ff, nil, nil)
	token := registerToken(t, m, "task", 180)
	other := registerToken(t, m, "other", 180)
	jobID, err := m.Start(context.Background(), token, targetURL, 20, nil, "")
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if _, err := m.Result(context.Background(), "bad-token", jobID); err == nil || err.Error() != errTokenInvalid {
		t.Fatalf("bad token = %v", err)
	}
	if _, err := m.Result(context.Background(), other, jobID); err == nil || err.Error() != errJobMissing {
		t.Fatalf("cross-token result = %v", err)
	}
	// Job expires at now+timeout+15 even while the session is blocked.
	clock.advance(36)
	if _, err := m.Result(context.Background(), token, jobID); err == nil || err.Error() != errJobMissing {
		t.Fatalf("expired job = %v", err)
	}
	close(release)
	m.Shutdown()
}

func TestCancelTerminatesAndRevokes(t *testing.T) {
	clock := newTestClock()
	s := challengeSession(completeState(true, 1))
	ff := &fakeFactory{sessions: []*fakeSession{s}}
	hub := &recordingRevoker{}
	m := testManager(clock, ff, nil, hub)
	token := registerToken(t, m, "task", 180)
	if _, err := m.Start(context.Background(), token, targetURL, 60, nil, ""); err != nil {
		t.Fatalf("start: %v", err)
	}
	id := sessionIDFromJob(t, m, "task", 2*time.Second)
	row := waitPhase(t, m, id, 3*time.Second, "waiting")
	if row["viewable"] != true || row["needs_interaction"] != true {
		t.Fatalf("waiting row = %v", row)
	}
	if !m.BrowserActive(context.Background(), id) {
		t.Fatal("waiting session must be browser-active")
	}
	ok, err := m.Cancel(context.Background(), id)
	if err != nil || !ok {
		t.Fatalf("cancel = %v/%v", ok, err)
	}
	if m.BrowserActive(context.Background(), id) {
		t.Fatal("cancelled session must not be active")
	}
	rows, _ := m.Status(context.Background())
	found := false
	for _, r := range rows {
		if r["id"] == id {
			found = true
			if r["terminal_reason"] != "cancelled" || r["phase"] != "ended" {
				t.Fatalf("cancelled row = %v", r)
			}
		}
	}
	if !found {
		t.Fatal("cancelled terminal record missing")
	}
	if !s.isClosed() {
		t.Fatal("cancel must close the owned driver")
	}
	ok, _ = m.Cancel(context.Background(), id)
	if ok {
		t.Fatal("second cancel must report false")
	}
	if len(hub.calls()) == 0 {
		t.Fatal("cancel must revoke the desktop")
	}
	m.Shutdown()
}

func TestRefreshAndExtend(t *testing.T) {
	clock := newTestClock()
	s := challengeSession(completeState(true, 1))
	ff := &fakeFactory{sessions: []*fakeSession{s}}
	m := testManager(clock, ff, nil, nil)
	token := registerToken(t, m, "task", 180)
	jobID, err := m.Start(context.Background(), token, targetURL, 60, nil, "")
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	id := sessionIDFromJob(t, m, "task", 2*time.Second)
	waitPhase(t, m, id, 3*time.Second, "waiting")

	row, err := m.Refresh(context.Background(), id)
	if err != nil || row == nil {
		t.Fatalf("refresh = %v/%v", row, err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for s.refreshCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if s.refreshCount() == 0 {
		t.Fatal("refresh event was not consumed by the loop")
	}

	base, _ := row["total_deadline"].(float64)
	row, err = m.Extend(context.Background(), id)
	if err != nil || row == nil {
		t.Fatalf("extend = %v/%v", row, err)
	}
	if got, _ := row["total_deadline"].(float64); got != base+120 {
		t.Fatalf("extend total = %v, want %v", got, base+120)
	}
	row, err = m.Extend(context.Background(), id)
	if err != nil {
		t.Fatalf("extend 2: %v", err)
	}
	if got, _ := row["total_deadline"].(float64); got != base+240 {
		t.Fatalf("extend 2 total = %v, want %v", got, base+240)
	}
	if _, err := m.Extend(context.Background(), id); err == nil || err.Error() != errExtendLimit {
		t.Fatalf("extend past cap = %v", err)
	}
	// The job expiry grew with the session: Result still resolves.
	if _, err := m.Result(context.Background(), token, jobID); err != nil {
		t.Fatalf("result after extend: %v", err)
	}
	// Unknown/ended sessions are not controllable.
	if row, err := m.Refresh(context.Background(), "missing"); err != nil || row != nil {
		t.Fatalf("refresh missing = %v/%v", row, err)
	}
	if row, err := m.Extend(context.Background(), "missing"); err != nil || row != nil {
		t.Fatalf("extend missing = %v/%v", row, err)
	}
	m.Shutdown()
}

func TestCloseScope(t *testing.T) {
	clock := newTestClock()
	sA := challengeSession(completeState(true, 1))
	sB := challengeSession(completeState(true, 1))
	ff := &fakeFactory{sessions: []*fakeSession{sA, sB}}
	hub := &recordingRevoker{}
	m := testManager(clock, ff, nil, hub)
	tokenA := registerToken(t, m, "A", 180)
	tokenB := registerToken(t, m, "B", 180)
	if _, err := m.Start(context.Background(), tokenA, targetURL, 60, nil, ""); err != nil {
		t.Fatal(err)
	}
	idA := sessionIDFromJob(t, m, "A", 2*time.Second)
	waitPhase(t, m, idA, 3*time.Second, "waiting")
	if _, err := m.Start(context.Background(), tokenB, targetURL, 60, nil, ""); err != nil {
		t.Fatal(err)
	}
	if err := m.CloseScope(context.Background(), "A"); err != nil {
		t.Fatalf("close scope: %v", err)
	}
	if _, _, err := m.resolveScope(tokenA); err == nil {
		t.Fatal("scope token must be invalid after close")
	}
	rows, _ := m.Status(context.Background())
	for _, r := range rows {
		if r["id"] == idA && r["terminal_reason"] != "scope_closed" {
			t.Fatalf("scope-closed row = %v", r)
		}
	}
	if !sA.isClosed() {
		t.Fatal("closing the owning scope must close the driver")
	}
	// Scope B is untouched.
	if _, _, err := m.resolveScope(tokenB); err != nil {
		t.Fatalf("scope B token affected: %v", err)
	}
	m.Shutdown()
}

func TestShutdownSuppressesTerminals(t *testing.T) {
	clock := newTestClock()
	s := challengeSession(completeState(true, 1))
	ff := &fakeFactory{sessions: []*fakeSession{s}}
	hub := &recordingRevoker{}
	m := testManager(clock, ff, nil, hub)
	token := registerToken(t, m, "task", 180)
	if _, err := m.Start(context.Background(), token, targetURL, 60, nil, ""); err != nil {
		t.Fatal(err)
	}
	id := sessionIDFromJob(t, m, "task", 2*time.Second)
	waitPhase(t, m, id, 3*time.Second, "waiting")
	m.Shutdown()
	rows, _ := m.Status(context.Background())
	if len(rows) != 0 {
		t.Fatalf("shutdown must leave no rows: %v", rows)
	}
	if !s.isClosed() {
		t.Fatal("shutdown must close the driver")
	}
	if len(hub.calls()) == 0 {
		t.Fatal("shutdown must revoke the desktop")
	}
}

func TestRedirectIsolation(t *testing.T) {
	for _, finalURL := range []string{"https://other.com/page", "https://user:pass@www.example.com/page"} {
		clock := newTestClock()
		s := cleanSession()
		s.defaultURL = finalURL
		ff := &fakeFactory{sessions: []*fakeSession{s}}
		m := testManager(clock, ff, nil, nil)
		token := registerToken(t, m, "task", 180)
		jobID, err := m.Start(context.Background(), token, targetURL, 60, nil, "")
		if err != nil {
			t.Fatal(err)
		}
		out := waitJobState(t, m, token, jobID, 3*time.Second)
		if out.code != "redirect" {
			t.Fatalf("final %s code = %q", finalURL, out.code)
		}
		m.Shutdown()
	}
}

func TestPageTooLarge(t *testing.T) {
	clock := newTestClock()
	s := cleanSession()
	s.defaultHTML = "<html><title>Big</title><body>" + strings.Repeat("a", pageLimitBytes) + "</body></html>"
	ff := &fakeFactory{sessions: []*fakeSession{s}}
	m := testManager(clock, ff, nil, nil)
	token := registerToken(t, m, "task", 180)
	jobID, err := m.Start(context.Background(), token, targetURL, 60, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	out := waitJobState(t, m, token, jobID, 5*time.Second)
	if out.code != "page_too_large" {
		t.Fatalf("code = %q", out.code)
	}
	m.Shutdown()
}

func TestNavigationTimeoutNonFatal(t *testing.T) {
	clock := newTestClock()
	s := cleanSession()
	s.navigateErr = context.DeadlineExceeded
	s.navigateErrOnce = true
	ff := &fakeFactory{sessions: []*fakeSession{s}}
	m := testManager(clock, ff, nil, nil)
	token := registerToken(t, m, "task", 180)
	jobID, err := m.Start(context.Background(), token, targetURL, 60, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	out := waitJobState(t, m, token, jobID, 3*time.Second)
	if out.state != "done" {
		t.Fatalf("load timeout must be non-fatal: %q %q", out.state, out.errMsg)
	}
	m.Shutdown()
}

func TestReadFailureGraceAndTransient(t *testing.T) {
	// Persistent failure: 2s per read, grace 4s -> connection_lost.
	clock := newTestClock()
	s := cleanSession()
	s.htmlFunc = func() (string, error) { clock.advance(2); return "", errors.New("detached") }
	ff := &fakeFactory{sessions: []*fakeSession{s}}
	m := testManager(clock, ff, nil, nil)
	token := registerToken(t, m, "task", 180)
	jobID, err := m.Start(context.Background(), token, targetURL, 60, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	out := waitJobState(t, m, token, jobID, 5*time.Second)
	if out.code != "connection_lost" || !strings.Contains(out.errMsg, "无法读取") {
		t.Fatalf("persistent read failure = %q / %q", out.code, out.errMsg)
	}
	m.Shutdown()

	// One transient failure during a manual click navigation: session lives.
	clock2 := newTestClock()
	s2 := cleanSession()
	failed := false
	s2.htmlFunc = func() (string, error) {
		if !failed {
			failed = true
			return "", errors.New("navigating")
		}
		return cleanHTML, nil
	}
	ff2 := &fakeFactory{sessions: []*fakeSession{s2}}
	m2 := testManager(clock2, ff2, nil, nil)
	token2 := registerToken(t, m2, "task", 180)
	job2, err := m2.Start(context.Background(), token2, targetURL, 60, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	out2 := waitJobState(t, m2, token2, job2, 5*time.Second)
	if out2.state != "done" {
		t.Fatalf("transient read failure killed the session: %q", out2.errMsg)
	}
	m2.Shutdown()
}

func TestEmptyStalled(t *testing.T) {
	clock := newTestClock()
	s := cleanSession()
	s.defaultHTML = "   "
	s.htmlFunc = func() (string, error) { clock.advance(3); return "   ", nil }
	ff := &fakeFactory{sessions: []*fakeSession{s}}
	m := testManager(clock, ff, nil, nil)
	token := registerToken(t, m, "task", 180)
	jobID, err := m.Start(context.Background(), token, targetURL, 40, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	out := waitJobState(t, m, token, jobID, 5*time.Second)
	if out.code != "empty_stalled" || !strings.Contains(out.errMsg, "没有返回页面内容") {
		t.Fatalf("empty stall = %q / %q", out.code, out.errMsg)
	}
	m.Shutdown()
}

func TestChallengeStalledPromptsOperator(t *testing.T) {
	clock := newTestClock()
	s := challengeSession(completeState(false, 1))
	reads := 0
	s.htmlFunc = func() (string, error) {
		reads++
		if reads == 2 {
			// Exactly 150s without progress against a 300s budget: stalled.
			clock.advance(150)
		}
		return challengeHTML, nil
	}
	ff := &fakeFactory{sessions: []*fakeSession{s}}
	hub := &recordingRevoker{}
	m := testManager(clock, ff, nil, hub)
	token := registerToken(t, m, "task", 300)
	if _, err := m.Start(context.Background(), token, targetURL, 400, nil, ""); err != nil {
		t.Fatal(err)
	}
	id := sessionIDFromJob(t, m, "task", 2*time.Second)
	row := waitPhase(t, m, id, 5*time.Second, "waiting")
	if row["viewable"] != true || row["needs_interaction"] != true {
		t.Fatalf("stalled row = %v", row)
	}
	if !m.BrowserActive(context.Background(), id) {
		t.Fatal("stalled waiting session must be viewable")
	}
	if _, err := m.Cancel(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	m.Shutdown()
}

func TestChallengeProgressNeverPrompts(t *testing.T) {
	clock := newTestClock()
	s := challengeSession(nil)
	reads := 0
	s.evalFunc = func(expr string) (any, error) {
		if expr == PasswordProbeJS {
			return false, nil
		}
		return map[string]any{
			"ready": "complete", "url": targetURL, "title": "Just a moment...",
			"text": "solving", "resources": reads, "interactive": false, "controls": []any{},
		}, nil
	}
	s.htmlFunc = func() (string, error) {
		reads++
		clock.advance(50)
		if reads >= 5 {
			return cleanHTML, nil
		}
		return challengeHTML, nil
	}
	ff := &fakeFactory{sessions: []*fakeSession{s}}
	m := testManager(clock, ff, nil, nil)
	token := registerToken(t, m, "task", 300)
	jobID, err := m.Start(context.Background(), token, targetURL, 400, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	// While the challenge keeps progressing the phase must never be waiting.
	done := make(chan jobOutcome, 1)
	go func() { done <- waitJobState(t, m, token, jobID, 10*time.Second) }()
	sawWaiting := false
	for {
		select {
		case out := <-done:
			if out.state != "done" {
				t.Fatalf("progressing challenge ended %q (%q)", out.state, out.errMsg)
			}
			if sawWaiting {
				t.Fatal("auto-solving challenge must never prompt the operator")
			}
			m.Shutdown()
			return
		default:
		}
		rows, _ := m.Status(context.Background())
		for _, row := range rows {
			if row["phase"] == "waiting" {
				sawWaiting = true
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestManualFallbackGrantOnce(t *testing.T) {
	clock := newTestClock()
	s := challengeSession(completeState(false, 1))
	// Time advances during the state probe (after the post-read check), so
	// the deadline is crossed between iterations exactly like a real wait.
	baseEval := s.evalFunc
	s.evalFunc = func(expr string) (any, error) {
		if expr == PageStateJS {
			clock.advance(15)
		}
		return baseEval(expr)
	}
	ff := &fakeFactory{sessions: []*fakeSession{s}}
	m := testManager(clock, ff, nil, nil)
	token := registerToken(t, m, "task", 180)
	jobID, err := m.Start(context.Background(), token, targetURL, 40, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	id := sessionIDFromJob(t, m, "task", 2*time.Second)
	row := waitPhase(t, m, id, 5*time.Second, "waiting")
	base := clock.nowWall() // wall at start ≈ clock base (no advance before start)
	total, _ := row["total_deadline"].(float64)
	// effective=40 plus the one bounded 120s operator window.
	want := 1_700_000_000.0 + 40 + 120
	if total < want-1 || total > want+1 {
		t.Fatalf("manual fallback total = %v, want ~%v (base %v)", total, want, base)
	}
	// The grant is one-shot: the session eventually times out without a
	// second extension (operator was already prompted).
	out := waitJobState(t, m, token, jobID, 15*time.Second)
	if out.code != "timeout" {
		t.Fatalf("after fallback code = %q", out.code)
	}
	rows, _ := m.Status(context.Background())
	for _, r := range rows {
		if r["id"] == id {
			if got, _ := r["total_deadline"].(float64); got > want+1 {
				t.Fatalf("second grant happened: %v", got)
			}
		}
	}
	m.Shutdown()
}

func TestManualFallbackIneligibleSmallBudget(t *testing.T) {
	clock := newTestClock()
	s := challengeSession(completeState(false, 1))
	s.htmlFunc = func() (string, error) { clock.advance(2); return challengeHTML, nil }
	ff := &fakeFactory{sessions: []*fakeSession{s}}
	m := testManager(clock, ff, nil, nil)
	token := registerToken(t, m, "task", 180)
	jobID, err := m.Start(context.Background(), token, targetURL, 5, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	out := waitJobState(t, m, token, jobID, 8*time.Second)
	if out.code != "timeout" {
		t.Fatalf("small budget code = %q", out.code)
	}
	rows, _ := m.Status(context.Background())
	for _, r := range rows {
		if got, _ := r["total_deadline"].(float64); got > 1_700_000_000.0+5+1 {
			t.Fatalf("tiny budget must not get the operator window: %v", got)
		}
	}
	m.Shutdown()
}

func TestPromptedWaitKeepsConfiguredTimeout(t *testing.T) {
	clock := newTestClock()
	s := challengeSession(completeState(true, 1)) // interactive -> prompted at once
	s.htmlFunc = func() (string, error) { clock.advance(10); return challengeHTML, nil }
	ff := &fakeFactory{sessions: []*fakeSession{s}}
	m := testManager(clock, ff, nil, nil)
	token := registerToken(t, m, "task", 180)
	jobID, err := m.Start(context.Background(), token, targetURL, 40, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	out := waitJobState(t, m, token, jobID, 8*time.Second)
	if out.code != "timeout" {
		t.Fatalf("prompted wait code = %q", out.code)
	}
	rows, _ := m.Status(context.Background())
	for _, r := range rows {
		if got, _ := r["total_deadline"].(float64); got > 1_700_000_000.0+40+1 {
			t.Fatalf("prompted wait must not auto-extend: %v", got)
		}
	}
	m.Shutdown()
}

func TestIdleReuseSameOwner(t *testing.T) {
	clock := newTestClock()
	s1 := cleanSession()
	s2 := cleanSession()
	s2.defaultURL = "https://other.example.org/page"
	s2.defaultHTML = cleanHTML
	ff := &fakeFactory{sessions: []*fakeSession{s1, s2}}
	m := testManager(clock, ff, nil, nil)
	token := registerToken(t, m, "task", 180)
	cookies := map[string]any{"sid": "v"}
	job1, err := m.Start(context.Background(), token, targetURL, 60, cookies, "")
	if err != nil {
		t.Fatal(err)
	}
	waitJobState(t, m, token, job1, 3*time.Second)
	if ff.launches() != 1 || s1.cookieCallCount() != 1 {
		t.Fatalf("first launch: %d launches, %d cookie calls", ff.launches(), s1.cookieCallCount())
	}
	// Same owner inside the idle window: reuse, no re-injection.
	job2, err := m.Start(context.Background(), token, targetURL, 60, cookies, "")
	if err != nil {
		t.Fatal(err)
	}
	out := waitJobState(t, m, token, job2, 3*time.Second)
	if out.state != "done" {
		t.Fatalf("reuse job = %q", out.state)
	}
	if ff.launches() != 1 {
		t.Fatalf("same owner must reuse the driver, launches = %d", ff.launches())
	}
	if s1.cookieCallCount() != 1 {
		t.Fatal("reuse must not re-inject cookies")
	}
	if s1.isClosed() {
		t.Fatal("reuse must keep the driver alive")
	}
	// A different host evicts the idle driver and launches fresh.
	job3, err := m.Start(context.Background(), token, "https://other.example.org/page", 60, cookies, "")
	if err != nil {
		t.Fatal(err)
	}
	waitJobState(t, m, token, job3, 3*time.Second)
	if ff.launches() != 2 {
		t.Fatalf("different owner must relaunch, launches = %d", ff.launches())
	}
	if !s1.isClosed() {
		t.Fatal("evicted driver must be closed")
	}
	m.Shutdown()
	if !s2.isClosed() {
		t.Fatal("shutdown must close the remaining driver")
	}
}

func TestSingleBrowserQueue(t *testing.T) {
	clock := newTestClock()
	sA := challengeSession(completeState(true, 1))
	sB := cleanSession()
	ff := &fakeFactory{sessions: []*fakeSession{sA, sB}}
	m := testManager(clock, ff, nil, nil)
	tokenA := registerToken(t, m, "A", 180)
	tokenB := registerToken(t, m, "B", 180)
	if _, err := m.Start(context.Background(), tokenA, targetURL, 60, nil, ""); err != nil {
		t.Fatal(err)
	}
	idA := sessionIDFromJob(t, m, "A", 2*time.Second)
	waitPhase(t, m, idA, 3*time.Second, "waiting")
	jobB, err := m.Start(context.Background(), tokenB, targetURL, 60, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	idB := sessionIDFromJob(t, m, "B", 2*time.Second)
	row := waitPhase(t, m, idB, 3*time.Second, "queued")
	if row["viewable"] != false {
		t.Fatalf("queued row = %v", row)
	}
	if ff.launches() != 1 {
		t.Fatalf("only one visible browser, launches = %d", ff.launches())
	}
	if _, err := m.Cancel(context.Background(), idA); err != nil {
		t.Fatal(err)
	}
	out := waitJobState(t, m, tokenB, jobB, 5*time.Second)
	if out.state != "done" {
		t.Fatalf("queued job after cancel = %q (%q)", out.state, out.errMsg)
	}
	if ff.launches() != 2 {
		t.Fatalf("second browser must launch after the first ends, launches = %d", ff.launches())
	}
	m.Shutdown()
}

func TestAttachedScopeManagerNoDoubleAccounting(t *testing.T) {
	clock := newTestClock()
	s := cleanSession()
	ff := &fakeFactory{sessions: []*fakeSession{s}}
	sm := sidecar.NewScopeManager(8090, "http", nil)
	m := New(Config{
		DriverFactory: ff.factory, Lease: NewLocalLease(), Scopes: sm,
		NowMono: clock.nowMono, NowWall: clock.nowWall,
	})
	env := sm.RegisterScope("task-9", 180)
	token := env[contracts.EnvManualBrowserTok]
	effective, err := sm.BeginJob(token, targetURL, 60)
	if err != nil {
		t.Fatal(err)
	}
	jobID, err := m.Start(context.Background(), token, targetURL, effective, nil, "")
	if err != nil {
		t.Fatalf("attached start: %v", err)
	}
	out := waitJobState(t, m, token, jobID, 3*time.Second)
	if out.state != "done" {
		t.Fatalf("attached job = %q (%q)", out.state, out.errMsg)
	}
	// BeginJob counted one attempt; the Manager must neither add nor refund.
	used, max := sm.Attempts("task-9")
	if used != 1 || max != sidecar.BrowserMaxAttempts {
		t.Fatalf("attached attempts = %d/%d, want 1/%d", used, max, sidecar.BrowserMaxAttempts)
	}
	// Unknown tokens are rejected through the attached registry.
	if _, err := m.Start(context.Background(), "unknown", targetURL, 60, nil, ""); err == nil || err.Error() != errTokenInvalid {
		t.Fatalf("unknown attached token = %v", err)
	}
	// Extend grows the session without touching the sidecar attempt counter.
	m.Shutdown()
}

func TestMaxJobs(t *testing.T) {
	clock := newTestClock()
	release := make(chan struct{})
	ff := &fakeFactory{}
	for i := 0; i < sidecar.BrowserMaxJobs+1; i++ {
		s := cleanSession()
		s.htmlFunc = func() (string, error) { <-release; return cleanHTML, nil }
		ff.sessions = append(ff.sessions, s)
	}
	m := testManager(clock, ff, nil, nil)
	var tokens []string
	for i := 0; i < sidecar.BrowserMaxJobs; i++ {
		token := registerToken(t, m, "task-"+strconv.Itoa(i), 180)
		tokens = append(tokens, token)
		if _, err := m.Start(context.Background(), token, targetURL, 60, nil, ""); err != nil {
			t.Fatalf("start %d: %v", i, err)
		}
	}
	token := registerToken(t, m, "overflow", 180)
	if _, err := m.Start(context.Background(), token, targetURL, 60, nil, ""); err == nil || err.Error() != errTooManyJobs {
		t.Fatalf("overflow start = %v", err)
	}
	close(release)
	m.Shutdown()
}

func TestLeaseUnsupportedFailsLoudly(t *testing.T) {
	clock := newTestClock()
	s := cleanSession()
	ff := &fakeFactory{sessions: []*fakeSession{s}}
	m := testManager(clock, ff, unsupportedLease{}, nil)
	token := registerToken(t, m, "task", 180)
	jobID, err := m.Start(context.Background(), token, targetURL, 60, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	out := waitJobState(t, m, token, jobID, 3*time.Second)
	if out.code != "browser_start" {
		t.Fatalf("unsupported lease code = %q (%q)", out.code, out.errMsg)
	}
	m.Shutdown()
}

type unsupportedLease struct{}

func (unsupportedLease) Acquire(ctx context.Context) error { return ErrLeaseUnsupported }
func (unsupportedLease) Release() error                    { return nil }

func TestFactoryErrorCodes(t *testing.T) {
	clock := newTestClock()
	ff := &fakeFactory{err: errors.New(errNoComponents)}
	m := testManager(clock, ff, nil, nil)
	token := registerToken(t, m, "task", 180)
	jobID, err := m.Start(context.Background(), token, targetURL, 60, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	out := waitJobState(t, m, token, jobID, 3*time.Second)
	if out.code != "browser_start" {
		t.Fatalf("missing components code = %q", out.code)
	}
	m.Shutdown()

	clock2 := newTestClock()
	ff2 := &fakeFactory{err: errors.New("spawn failed")}
	m2 := testManager(clock2, ff2, nil, nil)
	token2 := registerToken(t, m2, "task", 180)
	job2, err := m2.Start(context.Background(), token2, targetURL, 60, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	out2 := waitJobState(t, m2, token2, job2, 3*time.Second)
	if out2.code != "browser_error" || out2.errMsg != errBrowserGeneric {
		t.Fatalf("generic launch failure = %q / %q", out2.code, out2.errMsg)
	}
	m2.Shutdown()
}

func TestBadTargetURL(t *testing.T) {
	clock := newTestClock()
	ff := &fakeFactory{}
	m := testManager(clock, ff, nil, nil)
	for i, bad := range []string{"ftp://x.com/", "https://user:pass@x.com/", "not a url", ""} {
		// Each failed start consumes an attempt (Python start() parity), so
		// every bad URL gets a fresh scope.
		token := registerToken(t, m, "bad-"+strconv.Itoa(i), 180)
		jobID, err := m.Start(context.Background(), token, bad, 60, nil, "")
		if err != nil {
			t.Fatalf("start %q: %v", bad, err)
		}
		out := waitJobState(t, m, token, jobID, 3*time.Second)
		if out.errMsg != errBadURL {
			t.Fatalf("bad url %q = %q", bad, out.errMsg)
		}
	}
	m.Shutdown()
}

func TestTerminalTTLPrune(t *testing.T) {
	clock := newTestClock()
	s := cleanSession()
	ff := &fakeFactory{sessions: []*fakeSession{s}}
	m := testManager(clock, ff, nil, nil)
	token := registerToken(t, m, "task", 180)
	jobID, err := m.Start(context.Background(), token, targetURL, 60, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	waitJobState(t, m, token, jobID, 3*time.Second)
	rows, _ := m.Status(context.Background())
	if len(rows) == 0 {
		t.Fatal("terminal record missing right after completion")
	}
	clock.advance(sidecar.TerminalTTLSeconds + 1)
	rows, _ = m.Status(context.Background())
	if len(rows) != 0 {
		t.Fatalf("terminal record must expire after TTL: %v", rows)
	}
	m.Shutdown()
}