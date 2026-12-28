package sysupdate

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func waitFor(t *testing.T, timeout time.Duration, cond func() bool, label string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", label)
}

func TestNewValidationKeepsSafeHints(t *testing.T) {
	cases := []struct {
		name       string
		opts       Options
		configured bool
		hintPart   string
	}{
		{"missing url", Options{Token: "tok"}, false, EnvURL},
		{"missing token", Options{URL: "http://watchtower:8080"}, false, EnvToken},
		{"bad scheme", Options{URL: "ftp://watchtower:8080", Token: "tok"}, false, EnvURL},
		{"url credentials", Options{URL: "http://user:pass@watchtower:8080", Token: "tok"}, false, EnvURL},
		{"url query", Options{URL: "http://watchtower:8080?x=1", Token: "tok"}, false, EnvURL},
		{"token control", Options{URL: "http://watchtower:8080", Token: "a\nb"}, false, EnvToken},
		{"bad image", Options{URL: "http://watchtower:8080", Token: "tok", Image: "../evil"}, false, EnvImage},
		{"image query injection", Options{URL: "http://watchtower:8080", Token: "tok", Image: "repo?image=x"}, false, EnvImage},
		{"valid default image", Options{URL: "http://watchtower:8080/", Token: "tok", Version: "1.2.3", Revision: "abc"}, true, ""},
		{"valid explicit image", Options{URL: "https://wt.example:8080", Token: "tok", Image: "ghcr.io/foo/bar:latest"}, true, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := New(tc.opts)
			if got := svc.Configured(); got != tc.configured {
				t.Fatalf("configured = %v, want %v", got, tc.configured)
			}
			status := svc.Status()
			if status.Configured != tc.configured {
				t.Fatalf("status.configured = %v, want %v", status.Configured, tc.configured)
			}
			if tc.configured {
				if status.Image != "ghcr.io/foo/bar:latest" && status.Image != DefaultImage {
					t.Fatalf("image = %q", status.Image)
				}
				if status.Hint != "" {
					t.Fatalf("configured status has hint %q", status.Hint)
				}
			} else if !strings.Contains(status.Hint, tc.hintPart) {
				t.Fatalf("hint = %q, want part %q", status.Hint, tc.hintPart)
			}
			if status.Version != tc.opts.Version || status.Revision != tc.opts.Revision {
				t.Fatalf("version/revision mismatch: %+v", status)
			}
			if status.StartedAt == "" {
				t.Fatal("started_at missing")
			}
			if strings.Contains(status.Hint, "tok\n") {
				t.Fatal("token leaked in hint")
			}
		})
	}
}

func TestStatusNeverExposesTokenOrWatchtowerURL(t *testing.T) {
	svc := New(Options{URL: "http://javsp-watchtower:8080", Token: "super-secret-token", Version: "1.1.43", Revision: "deadbeef"})
	raw, err := json.Marshal(svc.Status())
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, forbidden := range []string{"super-secret-token", "javsp-watchtower", "8080", "Authorization"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("status payload leaked %q: %s", forbidden, text)
		}
	}
	if !strings.Contains(text, `"configured":true`) || !strings.Contains(text, `"state":"idle"`) {
		t.Fatalf("unexpected status payload: %s", text)
	}
}

func TestBeginNotConfigured(t *testing.T) {
	svc := New(Options{})
	if _, err := svc.Begin(); err == nil || !strings.Contains(err.Error(), ErrNotConfigured.Error()) {
		t.Fatalf("Begin error = %v, want ErrNotConfigured", err)
	}
	if status := svc.Status(); status.Upgrading || status.State != StateIdle {
		t.Fatalf("state changed on rejected Begin: %+v", status)
	}
}

func TestRunCallsFixedWatchtowerEndpointWithBearerToken(t *testing.T) {
	type captured struct {
		method string
		path   string
		query  string
		auth   string
	}
	got := make(chan captured, 1)
	block := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case got <- captured{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, auth: r.Header.Get("Authorization")}:
		default:
		}
		<-block
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"updated":true}`)
	}))
	defer upstream.Close()

	svc := New(Options{URL: upstream.URL, Token: "s3cret-token", Version: "1.1.43"})
	trigger, err := svc.Begin()
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if status := svc.Status(); !status.Upgrading || status.State != StateRequested {
		t.Fatalf("status after Begin: %+v", status)
	}
	// A concurrent request while the first is in flight is refused.
	if _, err := svc.Begin(); err != ErrBusy {
		t.Fatalf("second Begin error = %v, want ErrBusy", err)
	}
	done := make(chan struct{})
	go func() {
		trigger()
		close(done)
	}()

	var call captured
	select {
	case call = <-got:
	case <-time.After(3 * time.Second):
		t.Fatal("watchtower was not called")
	}
	if call.method != http.MethodGet {
		t.Fatalf("watchtower method = %s, want GET", call.method)
	}
	if call.path != "/v1/update" {
		t.Fatalf("watchtower path = %s", call.path)
	}
	if call.query != "image=ghcr.io%2Fcruz0407%2Fjavsp-web-fnos" {
		t.Fatalf("watchtower query = %s", call.query)
	}
	if call.auth != "Bearer s3cret-token" {
		t.Fatalf("watchtower Authorization = %q", call.auth)
	}
	close(block)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("trigger did not finish")
	}
	status := svc.Status()
	if status.Upgrading || status.State != StateAccepted {
		t.Fatalf("status after 200 = %+v", status)
	}
	if status.LastRequestAt == "" {
		t.Fatal("last_request_at missing")
	}
}

func TestUpstreamFailuresAreRecordedWithoutToken(t *testing.T) {
	var logs []string
	var logMu sync.Mutex
	logf := func(format string, args ...any) {
		logMu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		logMu.Unlock()
	}
	secret := "never-log-this-token"

	t.Run("http 500", func(t *testing.T) {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer upstream.Close()
		svc := New(Options{URL: upstream.URL, Token: secret, Logf: logf})
		trigger, err := svc.Begin()
		if err != nil {
			t.Fatal(err)
		}
		trigger()
		status := svc.Status()
		if status.State != StateFailed || !strings.Contains(status.Detail, "HTTP 500") {
			t.Fatalf("status = %+v", status)
		}
		if status.Upgrading {
			t.Fatal("busy flag not released")
		}
	})

	t.Run("redirect not followed", func(t *testing.T) {
		var hits int32
		other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&hits, 1)
			t.Errorf("redirect target reached with %s", r.Header.Get("Authorization"))
		}))
		defer other.Close()
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, other.URL+"/steal", http.StatusTemporaryRedirect)
		}))
		defer upstream.Close()
		svc := New(Options{URL: upstream.URL, Token: secret, Logf: logf})
		trigger, err := svc.Begin()
		if err != nil {
			t.Fatal(err)
		}
		trigger()
		status := svc.Status()
		if status.State != StateFailed || !strings.Contains(status.Detail, "重定向") {
			t.Fatalf("status = %+v", status)
		}
		if atomic.LoadInt32(&hits) != 0 {
			t.Fatal("redirect target was contacted")
		}
	})

	t.Run("unreachable", func(t *testing.T) {
		// Reserve a port then close it so the dial is refused quickly.
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := listener.Addr().String()
		listener.Close()
		svc := New(Options{URL: "http://" + addr, Token: secret, Logf: logf, Timeout: 2 * time.Second})
		trigger, err := svc.Begin()
		if err != nil {
			t.Fatal(err)
		}
		trigger()
		status := svc.Status()
		if status.State != StateFailed || !strings.Contains(status.Detail, "Watchtower") {
			t.Fatalf("status = %+v", status)
		}
	})

	logMu.Lock()
	defer logMu.Unlock()
	for _, line := range logs {
		if strings.Contains(line, secret) {
			t.Fatalf("token leaked into logs: %q", line)
		}
	}
	if len(logs) == 0 {
		t.Fatal("expected failure log lines")
	}
}

func TestConnectionCutAndTimeoutCountAsAccepted(t *testing.T) {
	t.Run("connection cut", func(t *testing.T) {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hijacker, ok := w.(http.Hijacker)
			if !ok {
				t.Error("test server cannot hijack")
				return
			}
			conn, _, err := hijacker.Hijack()
			if err == nil {
				conn.Close()
			}
		}))
		defer upstream.Close()
		svc := New(Options{URL: upstream.URL, Token: "tok", Timeout: 3 * time.Second})
		trigger, err := svc.Begin()
		if err != nil {
			t.Fatal(err)
		}
		trigger()
		if status := svc.Status(); status.State != StateAccepted {
			t.Fatalf("state after cut = %+v, want accepted", status)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		release := make(chan struct{})
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-release
		}))
		defer upstream.Close()
		defer close(release)
		svc := New(Options{URL: upstream.URL, Token: "tok", Timeout: 80 * time.Millisecond})
		trigger, err := svc.Begin()
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		trigger()
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("timeout took %v", elapsed)
		}
		if status := svc.Status(); status.State != StateAccepted {
			t.Fatalf("state after timeout = %+v, want accepted", status)
		}
	})
}

func TestHandlerStatusAndRunContract(t *testing.T) {
	t.Run("unconfigured status 200 and run 503", func(t *testing.T) {
		svc := New(Options{Version: "1.1.43"})
		mux := http.NewServeMux()
		RegisterRoutes(mux, nil, svc)
		server := httptest.NewServer(mux)
		defer server.Close()

		resp, err := http.Get(server.URL + "/api/system-update/status")
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"configured":false`) {
			t.Fatalf("status = %d %s", resp.StatusCode, body)
		}
		if !strings.Contains(string(body), `"version":"1.1.43"`) {
			t.Fatalf("status missing version: %s", body)
		}

		resp, err = http.Post(server.URL+"/api/system-update/run", "application/json", strings.NewReader(""))
		if err != nil {
			t.Fatal(err)
		}
		body, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(body), "未配置") {
			t.Fatalf("run unconfigured = %d %s", resp.StatusCode, body)
		}
	})

	t.Run("run rejects parameters and query strings", func(t *testing.T) {
		var calls int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&calls, 1)
			w.WriteHeader(http.StatusOK)
		}))
		defer upstream.Close()
		svc := New(Options{URL: upstream.URL, Token: "tok"})
		mux := http.NewServeMux()
		RegisterRoutes(mux, nil, svc)
		server := httptest.NewServer(mux)
		defer server.Close()

		for _, target := range []string{
			server.URL + "/api/system-update/run?image=evil/image",
			server.URL + "/api/system-update/run?url=http://evil",
		} {
			resp, err := http.Post(target, "application/json", nil)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("query %s = %d %s", target, resp.StatusCode, body)
			}
		}
		resp, err := http.Post(server.URL+"/api/system-update/run", "application/json",
			strings.NewReader(`{"image":"evil/image","url":"http://evil","command":"rm -rf /"}`))
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "不接受") {
			t.Fatalf("body params = %d %s", resp.StatusCode, body)
		}
		if atomic.LoadInt32(&calls) != 0 {
			t.Fatal("watchtower was called for a rejected request")
		}
		if status := svc.Status(); status.State != StateIdle || status.Upgrading {
			t.Fatalf("rejected request changed state: %+v", status)
		}
	})

	t.Run("run answers 202 immediately and passes frozen guard args", func(t *testing.T) {
		release := make(chan struct{})
		called := make(chan struct{}, 1)
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case called <- struct{}{}:
			default:
			}
			<-release
			w.WriteHeader(http.StatusOK)
		}))
		defer upstream.Close()
		defer close(release)

		svc := New(Options{URL: upstream.URL, Token: "tok", Version: "1.1.43", Revision: "rev1"})
		var guardedMu sync.Mutex
		var guarded []string
		guard := func(method, path string, next http.Handler) http.Handler {
			guardedMu.Lock()
			guarded = append(guarded, method+" "+path)
			guardedMu.Unlock()
			return next
		}
		mux := http.NewServeMux()
		RegisterRoutes(mux, guard, svc)
		server := httptest.NewServer(mux)
		defer server.Close()

		statusResp, err := http.Get(server.URL + "/api/system-update/status")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, statusResp.Body)
		statusResp.Body.Close()
		if statusResp.StatusCode != http.StatusOK {
			t.Fatalf("status code = %d", statusResp.StatusCode)
		}

		start := time.Now()
		resp, err := http.Post(server.URL+"/api/system-update/run", "application/json", nil)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("202 waited for watchtower: %v", elapsed)
		}
		if resp.StatusCode != http.StatusAccepted {
			t.Fatalf("run status = %d %s", resp.StatusCode, body)
		}
		if !strings.Contains(string(body), `"status":"requested"`) {
			t.Fatalf("run body = %s", body)
		}
		if strings.Contains(string(body), "tok") || strings.Contains(string(body), upstream.URL) {
			t.Fatalf("run body leaked configuration: %s", body)
		}
		select {
		case <-called:
		case <-time.After(3 * time.Second):
			t.Fatal("watchtower was not called")
		}

		// A second POST while the first is in flight gets 409.
		resp2, err := http.Post(server.URL+"/api/system-update/run", "application/json", nil)
		if err != nil {
			t.Fatal(err)
		}
		body2, _ := io.ReadAll(resp2.Body)
		resp2.Body.Close()
		if resp2.StatusCode != http.StatusConflict {
			t.Fatalf("second run = %d %s", resp2.StatusCode, body2)
		}
		guardedMu.Lock()
		defer guardedMu.Unlock()
		// guard wraps handlers at registration time with the frozen route key.
		if len(guarded) != 2 || guarded[0] != "GET /api/system-update/status" || guarded[1] != "POST /api/system-update/run" {
			t.Fatalf("guard args = %v", guarded)
		}
		release <- struct{}{} // unblock the mock; the deferred close runs after the handler returns
		waitFor(t, 2*time.Second, func() bool { return svc.Status().State == StateAccepted }, "accepted state")
	})
}
