package wire

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"javsp-go/internal/httpsrv"
	"javsp-go/internal/sysupdate"
)

// systemUpdateApp boots the real wiring with the Watchtower environment
// pointing at the provided mock server.
func systemUpdateApp(t *testing.T, watchtowerURL, token, image string) *App {
	t.Helper()
	t.Setenv(sysupdate.EnvURL, watchtowerURL)
	t.Setenv(sysupdate.EnvToken, token)
	t.Setenv(sysupdate.EnvImage, image)
	t.Setenv(sysupdate.EnvRevision, "abc1234")
	return newTestApp(t)
}

// TestSystemUpdateRoutesAuthAndRun covers the admin-only one-click update API
// end to end: frozen AuthAdmin declarations, anonymous 401 / operator 403 /
// admin 200, the fixed Watchtower GET with the bearer token and image filter,
// no token or Watchtower URL in any browser-visible payload, and rejection of
// request-supplied parameters.
func TestSystemUpdateRoutesAuthAndRun(t *testing.T) {
	const token = "oneclick-test-token"
	type seen struct {
		method string
		path   string
		query  string
		auth   string
	}
	calls := make(chan seen, 4)
	gate := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls <- seen{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, auth: r.Header.Get("Authorization")}
		<-gate
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"updated":true}`)
	}))
	defer upstream.Close()
	defer close(gate)

	app := systemUpdateApp(t, upstream.URL, token, "")
	server := httptest.NewServer(app.Handler)
	defer server.Close()

	// Frozen route table: both endpoints are admin-level.
	declared := map[string]httpsrv.RouteAuth{}
	for _, route := range httpsrv.Routes() {
		key := route.Method + " " + route.Path
		switch key {
		case "GET /api/system-update/status", "POST /api/system-update/run":
			declared[key] = route.Auth
		}
	}
	if len(declared) != 2 {
		t.Fatalf("system update routes missing from frozen table: %v", declared)
	}
	for key, level := range declared {
		if level != httpsrv.AuthAdmin {
			t.Fatalf("%s auth = %s, want admin", key, level)
		}
	}

	anon := &testClient{t: t, base: server.URL}
	for _, call := range []struct{ method, path string }{
		{"GET", "/api/system-update/status"},
		{"POST", "/api/system-update/run"},
	} {
		resp, payload := anon.do(t, call.method, call.path, nil)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("anonymous %s %s = %d body=%s, want 401", call.method, call.path, resp.StatusCode, payload)
		}
	}

	if _, err := app.Server.Users.UpsertUser("update-operator", "op-secret", "operator"); err != nil {
		t.Fatalf("create operator: %v", err)
	}
	operator := loginRole(t, server.URL, "update-operator", "op-secret")
	for _, call := range []struct{ method, path string }{
		{"GET", "/api/system-update/status"},
		{"POST", "/api/system-update/run"},
	} {
		resp, payload := operator.do(t, call.method, call.path, nil)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("operator %s %s = %d body=%s, want 403", call.method, call.path, resp.StatusCode, payload)
		}
	}

	admin := login(t, server.URL)

	// Status: configured, versioned, with no token or Watchtower URL leaked.
	resp, payload := admin.do(t, "GET", "/api/system-update/status", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin status = %d body=%s", resp.StatusCode, payload)
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("status cache-control = %q", resp.Header.Get("Cache-Control"))
	}
	status := decodeJSONMap(t, payload)
	if status["configured"] != true {
		t.Fatalf("configured = %v", status["configured"])
	}
	if status["state"] != sysupdate.StateIdle || status["upgrading"] != false {
		t.Fatalf("initial state = %v/%v", status["state"], status["upgrading"])
	}
	if status["version"] == "" || status["revision"] != "abc1234" || status["started_at"] == "" {
		t.Fatalf("status version fields = %v", status)
	}
	if status["image"] != sysupdate.DefaultImage {
		t.Fatalf("image = %v", status["image"])
	}
	for _, forbidden := range []string{token, upstream.URL, "Bearer"} {
		if strings.Contains(string(payload), forbidden) {
			t.Fatalf("status leaked %q: %s", forbidden, payload)
		}
	}

	// Request-supplied parameters are rejected before Watchtower is called.
	resp, payload = admin.do(t, "POST", "/api/system-update/run?image=evil/image", nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("query run = %d body=%s", resp.StatusCode, payload)
	}
	resp, payload = admin.do(t, "POST", "/api/system-update/run", map[string]any{"image": "evil/image", "url": "http://evil"})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("body run = %d body=%s", resp.StatusCode, payload)
	}
	select {
	case call := <-calls:
		t.Fatalf("watchtower called for rejected parameters: %+v", call)
	default:
	}

	// Admin run: 202, then the fixed Watchtower call.
	resp, payload = admin.do(t, "POST", "/api/system-update/run", nil)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("admin run = %d body=%s", resp.StatusCode, payload)
	}
	if !strings.Contains(string(payload), `"status":"requested"`) || strings.Contains(string(payload), token) {
		t.Fatalf("run body = %s", payload)
	}
	var call seen
	select {
	case call = <-calls:
	case <-time.After(3 * time.Second):
		t.Fatal("watchtower was not called")
	}
	if call.method != http.MethodGet || call.path != "/v1/update" {
		t.Fatalf("watchtower call = %+v", call)
	}
	if call.query != "image=ghcr.io%2Fcruz0407%2Fjavsp-web-fnos" {
		t.Fatalf("watchtower image query = %q", call.query)
	}
	if call.auth != "Bearer "+token {
		t.Fatalf("watchtower Authorization = %q", call.auth)
	}
	// While the first Watchtower call is still in flight, a second click gets
	// 409 Conflict and never reaches Watchtower.
	resp, payload = admin.do(t, "POST", "/api/system-update/run", nil)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("concurrent run = %d body=%s", resp.StatusCode, payload)
	}
	if status := app.SystemUpdate.Status(); !status.Upgrading || status.State != sysupdate.StateRequested {
		t.Fatalf("in-flight status = %+v", status)
	}
	gate <- struct{}{}
	waitWire(t, 3*time.Second, func() bool { return app.SystemUpdate.Status().State == sysupdate.StateAccepted }, "accepted state")
	select {
	case extra := <-calls:
		t.Fatalf("second watchtower call for duplicate click: %+v", extra)
	default:
	}
}

// TestSystemUpdateUnconfigured covers the default container without the
// Watchtower env vars: status is honest and run returns a clear error.
func TestSystemUpdateUnconfigured(t *testing.T) {
	t.Setenv(sysupdate.EnvURL, "")
	t.Setenv(sysupdate.EnvToken, "")
	t.Setenv(sysupdate.EnvImage, "")
	app := newTestApp(t)
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	admin := login(t, server.URL)

	resp, payload := admin.do(t, "GET", "/api/system-update/status", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d body=%s", resp.StatusCode, payload)
	}
	status := decodeJSONMap(t, payload)
	if status["configured"] != false || status["state"] != sysupdate.StateIdle {
		t.Fatalf("unconfigured status = %v", status)
	}
	if hint, _ := status["hint"].(string); !strings.Contains(hint, sysupdate.EnvURL) {
		t.Fatalf("unconfigured hint = %v", status["hint"])
	}
	if _, leaked := status["image"]; leaked {
		t.Fatalf("unconfigured status must not report an image: %v", status)
	}

	resp, payload = admin.do(t, "POST", "/api/system-update/run", nil)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured run = %d body=%s", resp.StatusCode, payload)
	}
	if !strings.Contains(string(payload), "未配置") {
		t.Fatalf("unconfigured run detail = %s", payload)
	}
}
