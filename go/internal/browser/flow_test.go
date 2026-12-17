package browser

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// challengeServer serves a local Cloudflare-style challenge for the first
// challengeRounds reads, then the real page. Zero external network.
func challengeServer(t *testing.T, challengeRounds int32) (*httptest.Server, *int32) {
	t.Helper()
	var reads int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&reads, 1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if n <= challengeRounds {
			_, _ = io.WriteString(w, challengeHTML)
			return
		}
		_, _ = io.WriteString(w, cleanHTML)
	}))
	t.Cleanup(server.Close)
	return server, &reads
}

// browsingSession reads its "rendered" page from the local challenge server,
// standing in for the real browser's page_source/current_url.
func browsingSession(serverURL string, liveProbe bool) *fakeSession {
	pageURL := serverURL + "/rankings"
	return &fakeSession{
		liveProbe:  liveProbe,
		defaultURL: pageURL,
		htmlFunc: func() (string, error) {
			resp, err := http.Get(pageURL)
			if err != nil {
				return "", err
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
			return string(body), err
		},
		urlFunc: func() (string, error) { return pageURL, nil },
	}
}

// TestLocalChallengeFlowMarkupOnly: conservative fake driver (no live DOM
// probe) — the challenge prompts the operator, then resolves on its own.
func TestLocalChallengeFlowMarkupOnly(t *testing.T) {
	server, reads := challengeServer(t, 2)
	s := browsingSession(server.URL, false)
	ff := &fakeFactory{sessions: []*fakeSession{s}}
	hub := &recordingRevoker{}
	m := New(Config{DriverFactory: ff.factory, Lease: NewLocalLease(), Hub: hub})
	token := registerToken(t, m, "task", 180)
	cookies := map[string]any{"sid": map[string]any{"value": "login", "domain": ".127.0.0.1"}}
	jobID, err := m.Start(context.Background(), token, server.URL+"/rankings", 30, cookies, "")
	if err != nil {
		t.Fatal(err)
	}
	out := waitJobState(t, m, token, jobID, 15*time.Second)
	if out.state != "done" {
		t.Fatalf("challenge flow = %q (%q)", out.state, out.errMsg)
	}
	response, _ := out.result["response"].(string)
	if !strings.Contains(response, "ABC-123") || strings.Contains(response, "_cf_chl_opt") {
		t.Fatal("result must be the resolved page, never the challenge")
	}
	if atomic.LoadInt32(reads) < 3 {
		t.Fatalf("expected >=3 reads, got %d", atomic.LoadInt32(reads))
	}
	// Cookies were injected before the first navigation; the parent-domain
	// metadata entry keeps its leading dot (Python _cdp_cookie_params parity).
	if s.cookieCallCount() != 1 || len(s.cookieCalls[0]) != 1 || s.cookieCalls[0][0].Domain != ".127.0.0.1" {
		t.Fatalf("cookie injection = %+v", s.cookieCalls)
	}
	if len(hub.calls()) == 0 {
		t.Fatal("desktop revoke missing at session end")
	}
	m.Shutdown()
}

// TestLocalChallengeFlowAutoSolving: a live probe reports progress (resources
// grow) while the challenge auto-solves — the operator is never prompted.
func TestLocalChallengeFlowAutoSolving(t *testing.T) {
	server, _ := challengeServer(t, 3)
	s := browsingSession(server.URL, true)
	var probes int32
	s.evalFunc = func(expr string) (any, error) {
		if expr == PasswordProbeJS {
			return false, nil
		}
		n := atomic.AddInt32(&probes, 1)
		return map[string]any{
			"ready": "complete", "url": server.URL + "/rankings", "title": "Just a moment...",
			"text": "verifying", "resources": int(n), "interactive": false, "controls": []any{},
		}, nil
	}
	ff := &fakeFactory{sessions: []*fakeSession{s}}
	m := New(Config{DriverFactory: ff.factory, Lease: NewLocalLease()})
	token := registerToken(t, m, "task", 180)
	jobID, err := m.Start(context.Background(), token, server.URL+"/rankings", 30, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	out := waitJobState(t, m, token, jobID, 15*time.Second)
	if out.state != "done" {
		t.Fatalf("auto-solving flow = %q (%q)", out.state, out.errMsg)
	}
	rows, _ := m.Status(context.Background())
	for _, row := range rows {
		if row["terminal_reason"] != "completed" {
			t.Fatalf("terminal = %v", row)
		}
	}
	m.Shutdown()
}

// TestLocalChallengeWaitingThenCancel: an unresolved challenge stays viewable
// for the operator until cancelled through the admin control path.
func TestLocalChallengeWaitingThenCancel(t *testing.T) {
	server, _ := challengeServer(t, 1_000_000)
	s := browsingSession(server.URL, false)
	ff := &fakeFactory{sessions: []*fakeSession{s}}
	hub := &recordingRevoker{}
	m := New(Config{DriverFactory: ff.factory, Lease: NewLocalLease(), Hub: hub})
	token := registerToken(t, m, "task", 180)
	if _, err := m.Start(context.Background(), token, server.URL+"/rankings", 60, nil, ""); err != nil {
		t.Fatal(err)
	}
	id := sessionIDFromJob(t, m, "task", 5*time.Second)
	row := waitPhase(t, m, id, 10*time.Second, "waiting")
	if row["viewable"] != true || row["needs_interaction"] != true {
		t.Fatalf("waiting row = %v", row)
	}
	if !m.BrowserActive(context.Background(), id) {
		t.Fatal("operator-facing session must be browser-active for noVNC")
	}
	// Operator refresh: the loop reloads and keeps waiting.
	if _, err := m.Refresh(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for s.refreshCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if s.refreshCount() == 0 {
		t.Fatal("refresh not consumed")
	}
	ok, err := m.Cancel(context.Background(), id)
	if err != nil || !ok {
		t.Fatalf("cancel = %v/%v", ok, err)
	}
	rows, _ := m.Status(context.Background())
	for _, r := range rows {
		if r["id"] == id && r["terminal_reason"] != "cancelled" {
			t.Fatalf("cancelled row = %v", r)
		}
	}
	if !s.isClosed() {
		t.Fatal("cancel must close the browser")
	}
	m.Shutdown()
}

// TestLocalChallengeScopeClose: closing the task scope ends the waiting
// session with scope_closed and invalidates the token.
func TestLocalChallengeScopeClose(t *testing.T) {
	server, _ := challengeServer(t, 1_000_000)
	s := browsingSession(server.URL, false)
	ff := &fakeFactory{sessions: []*fakeSession{s}}
	m := New(Config{DriverFactory: ff.factory, Lease: NewLocalLease()})
	token := registerToken(t, m, "task", 180)
	jobID, err := m.Start(context.Background(), token, server.URL+"/rankings", 60, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	id := sessionIDFromJob(t, m, "task", 5*time.Second)
	waitPhase(t, m, id, 10*time.Second, "waiting")
	if err := m.CloseScope(context.Background(), "task"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Result(context.Background(), token, jobID); err == nil || err.Error() != errTokenInvalid {
		t.Fatalf("result after scope close = %v", err)
	}
	rows, _ := m.Status(context.Background())
	found := false
	for _, r := range rows {
		if r["id"] == id {
			found = true
			if r["terminal_reason"] != "scope_closed" {
				t.Fatalf("scope-closed row = %v", r)
			}
		}
	}
	if !found {
		t.Fatal("scope-closed terminal record missing")
	}
	if !s.isClosed() {
		t.Fatal("scope close must close the owned browser")
	}
	m.Shutdown()
}