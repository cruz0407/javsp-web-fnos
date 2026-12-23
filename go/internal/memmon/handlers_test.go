package memmon

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func newHandlerServer(t *testing.T, cfg Config) (*Monitor, *httptest.Server) {
	t.Helper()
	if cfg.Collector == nil {
		cfg.Collector = fastCollector(t)
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	monitor := New(cfg)
	mux := http.NewServeMux()
	RegisterRoutes(mux, nil, monitor)
	server := httptest.NewServer(mux)
	t.Cleanup(func() { server.Close(); monitor.Close() })
	return monitor, server
}

func getBody(t *testing.T, method, url string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, body
}

func TestHandlersStatusAndManualSample(t *testing.T) {
	dir := t.TempDir()
	_, server := newHandlerServer(t, Config{DataDir: dir, Enabled: true})

	resp, body := getBody(t, "GET", server.URL+"/api/memory-monitor")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status code = %d body=%s", resp.StatusCode, body)
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("cache-control = %q", resp.Header.Get("Cache-Control"))
	}
	if strings.Contains(string(body), dir) {
		t.Fatalf("status body leaks data dir: %s", body)
	}
	var status Status
	if err := json.Unmarshal(body, &status); err != nil {
		t.Fatalf("decode status: %v (%s)", err, body)
	}
	if !status.Enabled || !status.ReadOnly || status.File != FileName || status.MaxTotalBytes != MaxTotalBytes {
		t.Fatalf("status = %+v", status)
	}
	if string(status.LastSample) != "null" || status.SamplesWritten != 0 {
		t.Fatalf("pre-sample status = %+v", status)
	}

	// Manual sample trigger collects synchronously and writes one JSONL line.
	resp, body = getBody(t, "POST", server.URL+"/api/memory-monitor/sample")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("sample code = %d body=%s", resp.StatusCode, body)
	}
	if err := json.Unmarshal(body, &status); err != nil {
		t.Fatalf("decode sample status: %v", err)
	}
	if status.SamplesWritten != 1 || status.LogWritable == nil || !*status.LogWritable {
		t.Fatalf("sample status = %+v", status)
	}
	var sample Sample
	if err := json.Unmarshal(status.LastSample, &sample); err != nil {
		t.Fatalf("last_sample decode: %v (%s)", err, status.LastSample)
	}
	if !sample.Cgroup.Available || sample.Cgroup.Current == nil || *sample.Cgroup.Current != 3300 {
		t.Fatalf("last_sample cgroup = %+v", sample.Cgroup)
	}

	// History JSON.
	resp, body = getBody(t, "GET", server.URL+"/api/memory-monitor/history?lines=5")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("history code = %d body=%s", resp.StatusCode, body)
	}
	var history HistoryResponse
	if err := json.Unmarshal(body, &history); err != nil {
		t.Fatalf("decode history: %v (%s)", err, body)
	}
	if history.Count != 1 || len(history.Lines) != 1 || history.Limit != 5 || history.Truncated {
		t.Fatalf("history = %+v", history)
	}
	if history.File != FileName || history.MaxLines != MaxHistoryLines || history.MaxExportBytes != MaxExportBytes {
		t.Fatalf("history metadata = %+v", history)
	}
	if strings.Contains(string(body), dir) {
		t.Fatalf("history body leaks data dir: %s", body)
	}

	// Export JSONL with attachment headers and bounded body.
	resp, body = getBody(t, "GET", server.URL+"/api/memory-monitor/history?export=1")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("export code = %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/x-ndjson") {
		t.Fatalf("export content-type = %q", ct)
	}
	if cd := resp.Header.Get("Content-Disposition"); cd != `attachment; filename="`+FileName+`"` {
		t.Fatalf("export disposition = %q", cd)
	}
	if resp.Header.Get("X-Memory-Monitor-Lines") != "1" || resp.Header.Get("X-Memory-Monitor-Truncated") != "false" {
		t.Fatalf("export headers = %v", resp.Header)
	}
	if !strings.HasSuffix(string(body), "\n") || !json.Valid([]byte(strings.TrimSpace(string(body)))) {
		t.Fatalf("export body not valid JSONL: %q", body)
	}

	// Export with lines=1 and download=1 alias.
	resp, body = getBody(t, "GET", server.URL+"/api/memory-monitor/history?download=1&lines=1")
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Disposition") == "" || len(strings.Split(strings.TrimSpace(string(body)), "\n")) != 1 {
		t.Fatalf("download export = %d %v %q", resp.StatusCode, resp.Header, body)
	}
}

func TestHandlersQueryValidationAndClamping(t *testing.T) {
	_, server := newHandlerServer(t, Config{DataDir: t.TempDir(), Enabled: true})
	for _, path := range []string{
		"/api/memory-monitor/history?lines=abc",
		"/api/memory-monitor/history?lines=0",
		"/api/memory-monitor/history?lines=-3",
		"/api/memory-monitor/history?export=1&lines=abc",
	} {
		resp, body := getBody(t, "GET", server.URL+path)
		if resp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("%s status = %d body=%s", path, resp.StatusCode, body)
		}
		if !strings.Contains(string(body), `"detail"`) {
			t.Fatalf("%s detail missing: %s", path, body)
		}
	}
	// Over-limit lines are clamped to the hard caps.
	_, body := getBody(t, "GET", server.URL+"/api/memory-monitor/history?lines=999999")
	var history HistoryResponse
	if err := json.Unmarshal(body, &history); err != nil {
		t.Fatal(err)
	}
	if history.Limit != MaxHistoryLines {
		t.Fatalf("clamped limit = %d, want %d", history.Limit, MaxHistoryLines)
	}
	resp, body := getBody(t, "GET", server.URL+"/api/memory-monitor/history?export=1&lines=999999")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("export clamped status = %d body=%s", resp.StatusCode, body)
	}
	// Empty history is a normal empty result, not an error.
	resp, body = getBody(t, "GET", server.URL+"/api/memory-monitor/history")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("empty history status = %d", resp.StatusCode)
	}
	if err := json.Unmarshal(body, &history); err != nil {
		t.Fatal(err)
	}
	if history.Count != 0 || len(history.Lines) != 0 || history.ReadError != "" {
		t.Fatalf("empty history = %+v", history)
	}
	if body[0] == '{' && !strings.Contains(string(body), `"lines":[]`) {
		t.Fatalf("empty history lines must be an empty array: %s", body)
	}
}

func TestHandlersDisabledAndClosedSampleErrors(t *testing.T) {
	// Disabled monitor: status readable, manual sample refused with 409.
	_, server := newHandlerServer(t, Config{DataDir: t.TempDir(), Enabled: false})
	resp, body := getBody(t, "POST", server.URL+"/api/memory-monitor/sample")
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("disabled sample = %d body=%s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), "内存监控已关闭") {
		t.Fatalf("disabled detail = %s", body)
	}
	resp, body = getBody(t, "GET", server.URL+"/api/memory-monitor")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("disabled status = %d", resp.StatusCode)
	}
	var status Status
	if err := json.Unmarshal(body, &status); err != nil || status.Enabled {
		t.Fatalf("disabled status body = %s err=%v", body, err)
	}

	// Closed monitor: manual sample refused with 503.
	monitor, closedServer := newHandlerServer(t, Config{DataDir: t.TempDir(), Enabled: true})
	monitor.Close()
	resp, body = getBody(t, "POST", closedServer.URL+"/api/memory-monitor/sample")
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("closed sample = %d body=%s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), "已停止") {
		t.Fatalf("closed detail = %s", body)
	}
}

func TestRegisterRoutesPassesExactFrozenPathsToGuard(t *testing.T) {
	monitor := New(Config{DataDir: t.TempDir(), Enabled: false, Logf: func(string, ...any) {}})
	type call struct{ method, path string }
	var calls []call
	guard := func(method, path string, next http.Handler) http.Handler {
		calls = append(calls, call{method, path})
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Guard", "1")
			next.ServeHTTP(w, r)
		})
	}
	mux := http.NewServeMux()
	RegisterRoutes(mux, guard, monitor)
	if len(calls) != 5 {
		t.Fatalf("guard called %d times, want 5", len(calls))
	}
	want := map[string]bool{
		"GET /api/memory-monitor":            false,
		"GET /api/memory-monitor/history":    false,
		"GET /api/memory-monitor/operations": false,
		"POST /api/memory-monitor/sample":    false,
		"POST /api/memory-monitor/clear":     false,
	}
	for _, item := range calls {
		key := item.method + " " + item.path
		if _, ok := want[key]; !ok {
			t.Fatalf("guard called with unexpected route %q", key)
		}
		want[key] = true
	}
	for key, seen := range want {
		if !seen {
			t.Fatalf("guard missing route %q", key)
		}
	}
	req := httptest.NewRequest("GET", "/api/memory-monitor", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("X-Guard") != "1" {
		t.Fatalf("guarded response = %d headers=%v", rec.Code, rec.Header())
	}
}
