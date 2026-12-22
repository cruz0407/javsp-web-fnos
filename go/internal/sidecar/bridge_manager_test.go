package sidecar

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// TestBridgeManagerHelperProcess is the fake bridge child used by the
// lifecycle tests: it re-executes this test binary, writes pid/port/spawn logs
// into GO_FAKE_BRIDGE_STATE and serves the frozen bridge HTTP contract on
// GO_FAKE_BRIDGE_PORT. When the env var is unset it is a no-op test.
func TestBridgeManagerHelperProcess(t *testing.T) {
	stateDir := os.Getenv("GO_FAKE_BRIDGE_STATE")
	if stateDir == "" {
		return
	}
	port, err := strconv.Atoi(os.Getenv("GO_FAKE_BRIDGE_PORT"))
	if err != nil || port <= 0 {
		os.Exit(2)
	}
	os.Exit(runFakeBridgeProcess(stateDir, port))
}

func runFakeBridgeProcess(stateDir string, port int) int {
	appendLine := func(name, text string) {
		file, err := os.OpenFile(filepath.Join(stateDir, name),
			os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return
		}
		_, _ = file.WriteString(text + "\n")
		_ = file.Close()
	}
	_ = os.WriteFile(filepath.Join(stateDir, "pid"), []byte(strconv.Itoa(os.Getpid())), 0o644)
	_ = os.WriteFile(filepath.Join(stateDir, "port"), []byte(strconv.Itoa(port)), 0o644)
	appendLine("spawns.log", strconv.Itoa(os.Getpid()))
	appendLine("events.log", "listening")
	if data, err := os.ReadFile(filepath.Join(stateDir, "startup_delay")); err == nil {
		if seconds, err := strconv.ParseFloat(strings.TrimSpace(string(data)), 64); err == nil && seconds > 0 {
			time.Sleep(time.Duration(seconds * float64(time.Second)))
		}
	}
	if _, err := os.Stat(filepath.Join(stateDir, "exit_on_start")); err == nil {
		appendLine("events.log", "exit-on-start")
		return 3
	}
	var (
		mu        sync.Mutex
		seq       int
		knownJobs = map[string]bool{}
	)
	sessionsPayload := func() []map[string]any {
		data, err := os.ReadFile(filepath.Join(stateDir, "sessions.json"))
		if err != nil {
			return []map[string]any{}
		}
		var rows []map[string]any
		if json.Unmarshal(data, &rows) != nil || rows == nil {
			return []map[string]any{}
		}
		return rows
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON := func(status int, payload any) {
			data, _ := json.Marshal(payload)
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			w.WriteHeader(status)
			_, _ = w.Write(data)
		}
		path := strings.TrimRight(r.URL.Path, "/")
		switch {
		case r.Method == http.MethodGet && path == "/health":
			if _, err := os.Stat(filepath.Join(stateDir, "never_ready")); err == nil {
				writeJSON(http.StatusServiceUnavailable, map[string]any{"detail": "not ready"})
				return
			}
			writeJSON(http.StatusOK, map[string]any{
				"status":   "ok",
				"service":  BridgeServiceName,
				"sessions": len(sessionsPayload()),
			})
		case r.Method == http.MethodGet && path == "/internal/browser/sessions":
			writeJSON(http.StatusOK, map[string]any{"sessions": sessionsPayload()})
		case r.Method == http.MethodPost && path == "/internal/browser/fetch":
			body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
			appendLine("calls.log", "fetch "+string(body))
			appendLine("fetch.log", string(body))
			mu.Lock()
			seq++
			jobID := fmt.Sprintf("job-%d-%d", os.Getpid(), seq)
			knownJobs[jobID] = true
			mu.Unlock()
			appendLine("jobs.log", jobID)
			writeJSON(http.StatusOK, map[string]any{"job_id": jobID})
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/internal/browser/result/"):
			appendLine("calls.log", "result "+r.URL.RequestURI())
			id := strings.TrimPrefix(path, "/internal/browser/result/")
			mu.Lock()
			known := knownJobs[id]
			mu.Unlock()
			if !known {
				writeJSON(http.StatusNotFound, map[string]any{"detail": bridgeResultMissingTxt})
				return
			}
			if data, err := os.ReadFile(filepath.Join(stateDir, "result_state.json")); err == nil && len(data) > 0 {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Content-Length", strconv.Itoa(len(data)))
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(data)
				return
			}
			writeJSON(http.StatusOK, map[string]any{"state": "pending"})
		case r.Method == http.MethodPost && path == "/internal/browser/scopes/close":
			_, _ = io.ReadAll(io.LimitReader(r.Body, 1<<20))
			appendLine("calls.log", "scopes/close")
			writeJSON(http.StatusOK, map[string]any{"ok": true})
		case r.Method == http.MethodPost && strings.HasPrefix(path, "/internal/browser/sessions/") &&
			(strings.HasSuffix(path, "/refresh") || strings.HasSuffix(path, "/extend")):
			_, _ = io.ReadAll(io.LimitReader(r.Body, 1<<20))
			appendLine("calls.log", "session-action "+path)
			writeJSON(http.StatusOK, map[string]any{"id": "session"})
		case r.Method == http.MethodDelete && strings.HasPrefix(path, "/internal/browser/sessions/"):
			appendLine("calls.log", "cancel "+path)
			writeJSON(http.StatusOK, map[string]any{"ok": true})
		default:
			writeJSON(http.StatusNotFound, map[string]any{"detail": "not found"})
		}
	})
	listener, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		appendLine("events.log", "listen-failed "+err.Error())
		return 4
	}
	server := &http.Server{Handler: handler}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	done := make(chan struct{})
	go func() {
		<-signals
		if _, err := os.Stat(filepath.Join(stateDir, "slow_stop")); err == nil {
			time.Sleep(300 * time.Millisecond)
		}
		_ = server.Close()
		close(done)
	}()
	_ = server.Serve(listener)
	appendLine("events.log", "exit")
	select {
	case <-done:
	case <-time.After(100 * time.Millisecond):
	}
	return 0
}

// -- test harness ----------------------------------------------------------

type fakeBridgeState struct {
	dir string
}

func (s *fakeBridgeState) write(name, text string) {
	_ = os.WriteFile(filepath.Join(s.dir, name), []byte(text), 0o644)
}

func (s *fakeBridgeState) writeJSON(name string, payload any) {
	data, _ := json.Marshal(payload)
	s.write(name, string(data))
}

func (s *fakeBridgeState) lines(name string) []string {
	data, err := os.ReadFile(filepath.Join(s.dir, name))
	if err != nil {
		return nil
	}
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) != "" {
			out = append(out, line)
		}
	}
	return out
}

func (s *fakeBridgeState) number(name string) int {
	data, err := os.ReadFile(filepath.Join(s.dir, name))
	if err != nil {
		return 0
	}
	value, _ := strconv.Atoi(strings.TrimSpace(string(data)))
	return value
}

func freeBridgeTestPort(t *testing.T) int {
	t.Helper()
	probe, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve port: %v", err)
	}
	port := probe.Addr().(*net.TCPAddr).Port
	_ = probe.Close()
	return port
}

func newTestBridgeManager(t *testing.T, mutate func(cfg *BridgeManagerConfig, state *fakeBridgeState)) (*BridgeManager, *fakeBridgeState) {
	t.Helper()
	state := &fakeBridgeState{dir: t.TempDir()}
	cfg := BridgeManagerConfig{
		Port:           freeBridgeTestPort(t),
		IdleTimeout:    10 * time.Minute,
		StartTimeout:   4 * time.Second,
		StopTimeout:    2 * time.Second,
		ForwardTimeout: 5 * time.Second,
		TickInterval:   30 * time.Millisecond,
		PendingTTL:     10 * time.Minute,
		Logf:           func(string, ...any) {},
		spawn: func(port int) (*exec.Cmd, error) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestBridgeManagerHelperProcess$")
			cmd.Env = append(os.Environ(),
				"GO_FAKE_BRIDGE_STATE="+state.dir,
				"GO_FAKE_BRIDGE_PORT="+strconv.Itoa(port),
			)
			cmd.Stdout = io.Discard
			cmd.Stderr = io.Discard
			return cmd, nil
		},
	}
	if mutate != nil {
		mutate(&cfg, state)
	}
	mgr, err := NewBridgeManager(cfg)
	if err != nil {
		t.Fatalf("NewBridgeManager: %v", err)
	}
	t.Cleanup(mgr.Close)
	return mgr, state
}

func bridgeRequest(t *testing.T, base, method, path string, body []byte, timeout time.Duration) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, base+path, reader)
	if err != nil {
		t.Fatalf("request %s %s: %v", method, path, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := &http.Client{Timeout: timeout}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s %s: %v", method, path, err)
	}
	return resp.StatusCode, data
}

func bridgeJSONMap(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(data, &payload); err != nil {
		t.Fatalf("decode json %q: %v", string(data), err)
	}
	return payload
}

func bridgePostFetch(t *testing.T, base string) (string, time.Duration) {
	t.Helper()
	started := time.Now()
	status, data := bridgeRequest(t, base, http.MethodPost, "/internal/browser/fetch",
		[]byte(`{"token":"t","url":"http://127.0.0.1/","timeout":30}`), 5*time.Second)
	if status != http.StatusOK {
		t.Fatalf("fetch status=%d body=%s", status, string(data))
	}
	payload := bridgeJSONMap(t, data)
	jobID, _ := payload["job_id"].(string)
	if jobID == "" {
		t.Fatalf("fetch returned no job_id: %s", string(data))
	}
	return jobID, time.Since(started)
}

func bridgeGetResult(t *testing.T, base, jobID string) (int, map[string]any, []byte) {
	t.Helper()
	status, data := bridgeRequest(t, base, http.MethodGet,
		"/internal/browser/result/"+jobID+"?token=t", nil, 5*time.Second)
	var payload map[string]any
	_ = json.Unmarshal(data, &payload)
	return status, payload, data
}

func bridgeHealthBody(t *testing.T, base string) map[string]any {
	t.Helper()
	status, data := bridgeRequest(t, base, http.MethodGet, "/health", nil, 3*time.Second)
	if status != http.StatusOK {
		t.Fatalf("health status=%d body=%s", status, string(data))
	}
	return bridgeJSONMap(t, data)
}

func waitBridgeCondition(t *testing.T, timeout time.Duration, description string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", description)
}

func bridgePortOpen(port int) bool {
	if port <= 0 {
		return false
	}
	connection, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 100*time.Millisecond)
	if err != nil {
		return false
	}
	_ = connection.Close()
	return true
}

func killBridgeTestPID(pid int) {
	if pid <= 0 {
		return
	}
	process, err := os.FindProcess(pid)
	if err == nil {
		_ = process.Kill()
	}
}

func waitBridgeReady(t *testing.T, mgr *BridgeManager) {
	t.Helper()
	waitBridgeCondition(t, 4*time.Second, "bridge ready", func() bool {
		return mgr.State() == BridgeStateReady
	})
}

var bridgeJobIDPattern = regexp.MustCompile(`^[\w-]+$`)

// -- tests ----------------------------------------------------------------

func TestBridgeManagerIdleProbesDoNotSpawn(t *testing.T) {
	mgr, state := newTestBridgeManager(t, nil)
	base := mgr.BaseURL()
	for i := 0; i < 4; i++ {
		health := bridgeHealthBody(t, base)
		if health["status"] != "ok" || health["service"] != BridgeServiceName {
			t.Fatalf("unexpected health: %v", health)
		}
		if health["lazy"] != true || health["bridge_running"] != false ||
			health["bridge_state"] != BridgeStateStopped {
			t.Fatalf("unexpected lazy health: %v", health)
		}
	}
	status, data := bridgeRequest(t, base, http.MethodGet, "/internal/browser/sessions", nil, 3*time.Second)
	if status != http.StatusOK || string(data) != `{"sessions":[]}` {
		t.Fatalf("sessions: %d %s", status, string(data))
	}
	status, data = bridgeRequest(t, base, http.MethodGet, "/internal/browser/result/missing?token=x", nil, 3*time.Second)
	if status != http.StatusNotFound || bridgeJSONMap(t, data)["detail"] != bridgeResultMissingTxt {
		t.Fatalf("missing result: %d %s", status, string(data))
	}
	status, data = bridgeRequest(t, base, http.MethodPost, "/internal/browser/scopes/close", []byte(`{"scope":"x"}`), 3*time.Second)
	if status != http.StatusOK || string(data) != `{"ok":true}` {
		t.Fatalf("scope close: %d %s", status, string(data))
	}
	status, data = bridgeRequest(t, base, http.MethodPost, "/internal/browser/sessions/s1/refresh", nil, 3*time.Second)
	if status != http.StatusOK || strings.TrimSpace(string(data)) != "null" {
		t.Fatalf("refresh fallback: %d %s", status, string(data))
	}
	status, data = bridgeRequest(t, base, http.MethodDelete, "/internal/browser/sessions/s1", nil, 3*time.Second)
	if status != http.StatusOK || string(data) != `{"ok":false}` {
		t.Fatalf("cancel fallback: %d %s", status, string(data))
	}
	status, data = bridgeRequest(t, base, http.MethodPost, "/internal/browser/fetch", []byte("not-json"), 3*time.Second)
	if status != http.StatusBadRequest || bridgeJSONMap(t, data)["detail"] != bridgeBadBodyText {
		t.Fatalf("bad fetch body: %d %s", status, string(data))
	}
	status, data = bridgeRequest(t, base, http.MethodGet, "/unknown", nil, 3*time.Second)
	if status != http.StatusNotFound || bridgeJSONMap(t, data)["detail"] != "not found" {
		t.Fatalf("unknown path: %d %s", status, string(data))
	}
	time.Sleep(300 * time.Millisecond)
	if spawns := state.lines("spawns.log"); len(spawns) != 0 {
		t.Fatalf("probes must not spawn a bridge: %v", spawns)
	}
	if mgr.State() != BridgeStateStopped {
		t.Fatalf("state=%s", mgr.State())
	}
}

func TestBridgeManagerConcurrentFirstUseSharesStart(t *testing.T) {
	mgr, state := newTestBridgeManager(t, func(cfg *BridgeManagerConfig, state *fakeBridgeState) {
		state.write("startup_delay", "0.4")
	})
	base := mgr.BaseURL()
	const workers = 8
	type result struct {
		jobID   string
		elapsed time.Duration
		err     error
	}
	results := make(chan result, workers)
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		go func() {
			<-start
			started := time.Now()
			req, err := http.NewRequest(http.MethodPost, base+"/internal/browser/fetch",
				bytes.NewReader([]byte(`{"token":"t","url":"http://127.0.0.1/","timeout":30}`)))
			if err != nil {
				results <- result{err: err}
				return
			}
			req.Header.Set("Content-Type", "application/json")
			resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
			if err != nil {
				results <- result{err: err}
				return
			}
			defer resp.Body.Close()
			data, _ := io.ReadAll(resp.Body)
			var payload map[string]any
			_ = json.Unmarshal(data, &payload)
			jobID, _ := payload["job_id"].(string)
			if resp.StatusCode != http.StatusOK {
				results <- result{err: fmt.Errorf("status %d body %s", resp.StatusCode, string(data))}
				return
			}
			results <- result{jobID: jobID, elapsed: time.Since(started)}
		}()
	}
	close(start)
	jobIDs := make([]string, 0, workers)
	for i := 0; i < workers; i++ {
		got := <-results
		if got.err != nil {
			t.Fatalf("concurrent fetch: %v", got.err)
		}
		if !strings.HasPrefix(got.jobID, "pending-") || !bridgeJobIDPattern.MatchString(got.jobID) {
			t.Fatalf("unexpected synthetic job id %q", got.jobID)
		}
		if got.elapsed > 2*time.Second {
			t.Fatalf("fetch ack too slow: %v", got.elapsed)
		}
		jobIDs = append(jobIDs, got.jobID)
	}
	waitBridgeReady(t, mgr)
	waitBridgeCondition(t, 5*time.Second, "8 forwarded fetches", func() bool {
		return len(state.lines("fetch.log")) == workers
	})
	if spawns := state.lines("spawns.log"); len(spawns) != 1 {
		t.Fatalf("shared start must spawn once, got %v", spawns)
	}
	for _, id := range jobIDs {
		status, payload, _ := bridgeGetResult(t, base, id)
		if status != http.StatusOK {
			t.Fatalf("result %s status=%d", id, status)
		}
		if payload["state"] == nil {
			t.Fatalf("result %s missing state: %v", id, payload)
		}
	}
	// Warm fetch reuses the ready bridge and returns the bridge's real job id.
	started := time.Now()
	status, data := bridgeRequest(t, base, http.MethodPost, "/internal/browser/fetch",
		[]byte(`{"token":"t","url":"http://127.0.0.1/","timeout":30}`), 5*time.Second)
	elapsed := time.Since(started)
	if status != http.StatusOK {
		t.Fatalf("warm fetch: %d %s", status, string(data))
	}
	warmID, _ := bridgeJSONMap(t, data)["job_id"].(string)
	if !strings.HasPrefix(warmID, "job-") || elapsed > 500*time.Millisecond {
		t.Fatalf("warm fetch id=%q elapsed=%v", warmID, elapsed)
	}
	if spawns := state.lines("spawns.log"); len(spawns) != 1 {
		t.Fatalf("spawns changed: %v", spawns)
	}
}

func TestBridgeManagerColdFetchMapsResult(t *testing.T) {
	mgr, state := newTestBridgeManager(t, func(cfg *BridgeManagerConfig, state *fakeBridgeState) {
		state.write("startup_delay", "0.5")
	})
	base := mgr.BaseURL()
	jobID, elapsed := bridgePostFetch(t, base)
	if !strings.HasPrefix(jobID, "pending-") {
		t.Fatalf("cold fetch must be synthetic: %q", jobID)
	}
	if elapsed > 600*time.Millisecond {
		t.Fatalf("cold fetch ack blocked on startup: %v", elapsed)
	}
	status, payload, _ := bridgeGetResult(t, base, jobID)
	if status != http.StatusOK || payload["state"] != "pending" {
		t.Fatalf("immediate result: %d %v", status, payload)
	}
	waitBridgeReady(t, mgr)
	waitBridgeCondition(t, 5*time.Second, "forwarded fetch", func() bool {
		return len(state.lines("fetch.log")) == 1
	})
	state.writeJSON("result_state.json", map[string]any{
		"state": "done",
		"result": map[string]any{
			"status": 200, "url": "http://127.0.0.1/", "response": "<html>ok</html>",
		},
	})
	var done map[string]any
	waitBridgeCondition(t, 6*time.Second, "mapped done result", func() bool {
		code, body, _ := bridgeGetResult(t, base, jobID)
		if code != http.StatusOK || body["state"] != "done" {
			return false
		}
		done = body
		return true
	})
	result, _ := done["result"].(map[string]any)
	if result == nil || result["response"] != "<html>ok</html>" {
		t.Fatalf("mapped result: %v", done)
	}
	calls := state.lines("calls.log")
	foundQuery := false
	for _, line := range calls {
		if strings.HasPrefix(line, "result ") && strings.Contains(line, "?token=t") {
			foundQuery = true
		}
	}
	if !foundQuery {
		t.Fatalf("token query was not forwarded: %v", calls)
	}
}

func TestBridgeManagerPendingCancelledByScopeClose(t *testing.T) {
	mgr, state := newTestBridgeManager(t, func(cfg *BridgeManagerConfig, state *fakeBridgeState) {
		state.write("startup_delay", "0.6")
	})
	base := mgr.BaseURL()
	jobID, _ := bridgePostFetch(t, base)
	status, data := bridgeRequest(t, base, http.MethodPost, "/internal/browser/scopes/close",
		[]byte(`{"scope":"go-x"}`), 3*time.Second)
	if status != http.StatusOK || string(data) != `{"ok":true}` {
		t.Fatalf("scope close: %d %s", status, string(data))
	}
	_, payload, _ := bridgeGetResult(t, base, jobID)
	if payload["state"] != "error" || payload["error_code"] != "scope_closed" {
		t.Fatalf("cancelled pending result: %v", payload)
	}
	waitBridgeReady(t, mgr)
	time.Sleep(250 * time.Millisecond)
	if fetches := state.lines("fetch.log"); len(fetches) != 0 {
		t.Fatalf("cancelled pending job must not reach the bridge: %v", fetches)
	}
	if spawns := state.lines("spawns.log"); len(spawns) != 1 {
		t.Fatalf("spawns: %v", spawns)
	}
}

func TestBridgeManagerScopeCloseDuringStartForwardsToBridge(t *testing.T) {
	mgr, state := newTestBridgeManager(t, func(cfg *BridgeManagerConfig, state *fakeBridgeState) {
		state.write("startup_delay", "0.5")
	})
	base := mgr.BaseURL()
	status, data := bridgeRequest(t, base, http.MethodPost, "/internal/browser/fetch",
		[]byte(`{"token":"t","url":"http://127.0.0.1/","timeout":30,"scope":"discovery:closed"}`),
		5*time.Second)
	if status != http.StatusOK {
		t.Fatalf("fetch status=%d body=%s", status, string(data))
	}
	jobID, _ := bridgeJSONMap(t, data)["job_id"].(string)
	if !strings.HasPrefix(jobID, "pending-") {
		t.Fatalf("cold fetch job id %q", jobID)
	}
	// The bridge is still starting; the close must wait for that generation
	// and be forwarded instead of being dropped by the passive proxy.
	status, data = bridgeRequest(t, base, http.MethodPost, "/internal/browser/scopes/close",
		[]byte(`{"scope":"discovery:closed"}`), 6*time.Second)
	if status != http.StatusOK || string(data) != `{"ok":true}` {
		t.Fatalf("scope close: %d %s", status, string(data))
	}
	waitBridgeReady(t, mgr)
	waitBridgeCondition(t, 2*time.Second, "forwarded scope close", func() bool {
		for _, line := range state.lines("calls.log") {
			if line == "scopes/close" {
				return true
			}
		}
		return false
	})
	if fetches := state.lines("fetch.log"); len(fetches) != 0 {
		// The matching-scope pending fetch was cancelled before reaching the
		// bridge; the close still reached it once the child was ready.
		t.Fatalf("cancelled pending fetch reached bridge: %v", fetches)
	}
}

func TestBridgeManagerScopeCloseDoesNotCancelOtherScopePendingFetch(t *testing.T) {
	mgr, state := newTestBridgeManager(t, func(cfg *BridgeManagerConfig, state *fakeBridgeState) {
		state.write("startup_delay", "0.5")
	})
	base := mgr.BaseURL()
	status, data := bridgeRequest(t, base, http.MethodPost, "/internal/browser/fetch",
		[]byte(`{"token":"t2","url":"http://127.0.0.1/","timeout":30,"scope":"discovery:keep"}`),
		5*time.Second)
	if status != http.StatusOK {
		t.Fatalf("fetch status=%d body=%s", status, string(data))
	}
	keepJob, _ := bridgeJSONMap(t, data)["job_id"].(string)
	status, data = bridgeRequest(t, base, http.MethodPost, "/internal/browser/scopes/close",
		[]byte(`{"scope":"discovery:closed"}`), 6*time.Second)
	if status != http.StatusOK || string(data) != `{"ok":true}` {
		t.Fatalf("scope close: %d %s", status, string(data))
	}
	// Another scope's cold fetch must still reach the bridge and keep its
	// synthetic job alive (not be marked scope_closed by the close).
	waitBridgeCondition(t, 4*time.Second, "other scope fetch forwarded", func() bool {
		return len(state.lines("fetch.log")) == 1
	})
	waitBridgeCondition(t, 2*time.Second, "other scope result not cancelled", func() bool {
		_, payload, _ := bridgeGetResult(t, base, keepJob)
		if payload["state"] == "error" {
			t.Fatalf("concurrent scope close cancelled another scope's fetch: %v", payload)
		}
		return payload["state"] == "pending"
	})
	if call := state.lines("calls.log"); len(call) == 0 {
		t.Fatalf("expected forwarded calls, got none")
	}
}

func TestBridgeManagerStartFailureReportedAndRetried(t *testing.T) {
	mgr, state := newTestBridgeManager(t, func(cfg *BridgeManagerConfig, state *fakeBridgeState) {
		state.write("never_ready", "1")
		cfg.StartTimeout = 1500 * time.Millisecond
	})
	base := mgr.BaseURL()
	jobID, elapsed := bridgePostFetch(t, base)
	if elapsed > 400*time.Millisecond {
		t.Fatalf("cold fetch ack blocked on failure: %v", elapsed)
	}
	var failed map[string]any
	waitBridgeCondition(t, 6*time.Second, "start failure result", func() bool {
		_, payload, _ := bridgeGetResult(t, base, jobID)
		if payload["state"] == "error" {
			failed = payload
			return true
		}
		return false
	})
	if failed["error_code"] != "browser_start" || failed["error"] == "" {
		t.Fatalf("start failure payload: %v", failed)
	}
	firstPid := state.number("pid")
	firstPort := state.number("port")
	waitBridgeCondition(t, 5*time.Second, "failed child exit", func() bool {
		return !bridgePortOpen(firstPort)
	})
	if spawns := state.lines("spawns.log"); len(spawns) != 1 || spawns[0] != strconv.Itoa(firstPid) {
		t.Fatalf("spawns after failure: %v", spawns)
	}
	if mgr.State() != BridgeStateStopped {
		t.Fatalf("state after failure: %s", mgr.State())
	}
	_ = os.Remove(filepath.Join(state.dir, "never_ready"))
	jobID2, _ := bridgePostFetch(t, base)
	if !strings.HasPrefix(jobID2, "pending-") {
		t.Fatalf("retry job id: %q", jobID2)
	}
	waitBridgeReady(t, mgr)
	if spawns := state.lines("spawns.log"); len(spawns) != 2 {
		t.Fatalf("retry spawns: %v", spawns)
	}
	if state.number("pid") == firstPid {
		t.Fatalf("retry reused dead pid %d", firstPid)
	}
	if status, payload, _ := bridgeGetResult(t, base, jobID2); status != http.StatusOK || payload["state"] == "error" {
		t.Fatalf("retry result: %d %v", status, payload)
	}
}

func TestBridgeManagerSessionsVisibleAndKeepalive(t *testing.T) {
	mgr, state := newTestBridgeManager(t, func(cfg *BridgeManagerConfig, state *fakeBridgeState) {
		cfg.IdleTimeout = 500 * time.Millisecond
		cfg.TickInterval = 40 * time.Millisecond
	})
	base := mgr.BaseURL()
	bridgePostFetch(t, base)
	waitBridgeReady(t, mgr)
	sessions := []map[string]any{
		{
			"id": "sess-1", "scope": "go-x", "host": "example.test", "status": "waiting",
			"phase": "waiting", "viewable": true, "needs_interaction": true,
			"expires_at": 123.5, "stage_started_at": 1.0, "phase_deadline": 123.5,
			"total_deadline": 123.5, "terminal_reason": "", "terminal_at": 0.0,
		},
		{
			"id": "sess-2", "scope": "go-x", "host": "example.test", "status": "ended",
			"phase": "ended", "viewable": false, "needs_interaction": false,
			"expires_at": 100.0, "stage_started_at": 1.0, "phase_deadline": 100.0,
			"total_deadline": 100.0, "terminal_reason": "completed", "terminal_at": 99.0,
		},
	}
	state.writeJSON("sessions.json", sessions)
	status, data := bridgeRequest(t, base, http.MethodGet, "/internal/browser/sessions", nil, 3*time.Second)
	if status != http.StatusOK {
		t.Fatalf("sessions status=%d", status)
	}
	var got struct {
		Sessions []map[string]any `json:"sessions"`
	}
	if json.Unmarshal(data, &got) != nil || len(got.Sessions) != 2 ||
		got.Sessions[0]["id"] != "sess-1" || got.Sessions[1]["terminal_reason"] != "completed" {
		t.Fatalf("sessions payload not passed through: %s", string(data))
	}
	health := bridgeHealthBody(t, base)
	if health["sessions"] != float64(2) || health["bridge_running"] != true {
		t.Fatalf("health sessions: %v", health)
	}
	// A live session keeps the bridge alive past the idle window.
	time.Sleep(900 * time.Millisecond)
	if mgr.State() != BridgeStateReady {
		t.Fatalf("live session must block idle stop, state=%s", mgr.State())
	}
	// Session ends; dense health/sessions polling must not pin or respawn it.
	state.writeJSON("sessions.json", []any{})
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		bridgeRequest(t, base, http.MethodGet, "/health", nil, 2*time.Second)
		bridgeRequest(t, base, http.MethodGet, "/internal/browser/sessions", nil, 2*time.Second)
		if mgr.State() == BridgeStateStopped {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	waitBridgeCondition(t, 3*time.Second, "bridge stopped after idle", func() bool {
		return mgr.State() == BridgeStateStopped && !bridgePortOpen(state.number("port"))
	})
	if spawns := state.lines("spawns.log"); len(spawns) != 1 {
		t.Fatalf("polling must not spawn/restart: %v", spawns)
	}
}

func TestBridgeManagerChildCrashRecovery(t *testing.T) {
	mgr, state := newTestBridgeManager(t, nil)
	base := mgr.BaseURL()
	bridgePostFetch(t, base)
	waitBridgeReady(t, mgr)
	firstPid := state.number("pid")
	firstPort := state.number("port")
	killBridgeTestPID(firstPid)
	waitBridgeCondition(t, 5*time.Second, "crashed bridge detected", func() bool {
		return mgr.State() == BridgeStateStopped
	})
	jobID, _ := bridgePostFetch(t, base)
	if !strings.HasPrefix(jobID, "pending-") {
		t.Fatalf("cold fetch after crash: %q", jobID)
	}
	waitBridgeReady(t, mgr)
	secondPid := state.number("pid")
	if secondPid == firstPid {
		t.Fatalf("bridge did not restart: pid %d", secondPid)
	}
	if spawns := state.lines("spawns.log"); len(spawns) != 2 {
		t.Fatalf("spawns after crash: %v", spawns)
	}
	if bridgePortOpen(firstPort) && firstPort != state.number("port") {
		t.Fatalf("old inner port %d still open", firstPort)
	}
	if status, payload, _ := bridgeGetResult(t, base, jobID); status != http.StatusOK || payload["state"] == nil {
		t.Fatalf("result after crash recovery: %d %v", status, payload)
	}
}

func TestBridgeManagerRequestDuringStopWaitsForNextGeneration(t *testing.T) {
	var (
		blockedFlag int32
		entered     = make(chan struct{})
		release     = make(chan struct{})
	)
	mgr, state := newTestBridgeManager(t, func(cfg *BridgeManagerConfig, state *fakeBridgeState) {
		cfg.IdleTimeout = 120 * time.Millisecond
		cfg.TickInterval = 25 * time.Millisecond
		cfg.terminate = func(cmd *exec.Cmd, exited <-chan struct{}, timeout time.Duration) {
			if atomic.CompareAndSwapInt32(&blockedFlag, 0, 1) {
				close(entered)
				<-release
			}
			terminateBridgeCommand(cmd, exited, timeout)
		}
	})
	base := mgr.BaseURL()
	bridgePostFetch(t, base)
	waitBridgeReady(t, mgr)
	firstPid := state.number("pid")
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("idle stop did not reach termination")
	}
	if mgr.State() != BridgeStateStopping {
		t.Fatalf("state=%s, want stopping", mgr.State())
	}
	// A request arriving while the old generation is stopping is accepted
	// immediately (synthetic ack) and its worker waits for the next generation.
	jobID, elapsed := bridgePostFetch(t, base)
	if elapsed > 600*time.Millisecond {
		t.Fatalf("fetch during stop blocked: %v", elapsed)
	}
	time.Sleep(150 * time.Millisecond)
	if spawns := state.lines("spawns.log"); len(spawns) != 1 {
		t.Fatalf("second generation started before old stop finished: %v", spawns)
	}
	close(release)
	waitBridgeCondition(t, 6*time.Second, "next generation ready", func() bool {
		return mgr.State() == BridgeStateReady && len(state.lines("spawns.log")) == 2
	})
	secondPid := state.number("pid")
	if secondPid == firstPid {
		t.Fatalf("generation pid did not change: %d", secondPid)
	}
	waitBridgeCondition(t, 5*time.Second, "two forwarded fetches", func() bool {
		return len(state.lines("fetch.log")) == 2
	})
	if status, payload, _ := bridgeGetResult(t, base, jobID); status != http.StatusOK || payload["state"] == nil {
		t.Fatalf("result for request during stop: %d %v", status, payload)
	}
	if mgr.Generation() != 2 {
		t.Fatalf("generation=%d, want 2", mgr.Generation())
	}
}

func TestBridgeManagerCloseStopsChildAndFreesListener(t *testing.T) {
	mgr, state := newTestBridgeManager(t, nil)
	base := mgr.BaseURL()
	bridgePostFetch(t, base)
	waitBridgeReady(t, mgr)
	pid := state.number("pid")
	innerPort := state.number("port")
	if !bridgePortOpen(innerPort) {
		t.Fatalf("inner port %d not open before Close", innerPort)
	}
	cfgPort := mgr.Port()
	mgr.Close()
	mgr.Close() // idempotent
	waitBridgeCondition(t, 5*time.Second, "child process exit", func() bool {
		return !bridgePortOpen(innerPort)
	})
	if bridgePortOpen(cfgPort) {
		t.Fatalf("contract port %d still listening after Close", cfgPort)
	}
	if pid == 0 || len(state.lines("spawns.log")) != 1 {
		t.Fatalf("unexpected spawn log: %v", state.lines("spawns.log"))
	}
	// The loopback contract port is free again.
	probe, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", cfgPort))
	if err != nil {
		t.Fatalf("port %d not released: %v", cfgPort, err)
	}
	_ = probe.Close()
	if mgr.State() != BridgeStateStopped {
		t.Fatalf("state after Close: %s", mgr.State())
	}
}

func TestBridgeManagerPortConflictReturnsError(t *testing.T) {
	occupied, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer occupied.Close()
	port := occupied.Addr().(*net.TCPAddr).Port
	if _, err := NewBridgeManager(BridgeManagerConfig{Port: port, Logf: func(string, ...any) {}}); err == nil {
		t.Fatal("NewBridgeManager must fail when the loopback port is taken")
	}
}

func TestBridgeManagerRealBridgeScriptIntegration(t *testing.T) {
	python := os.Getenv("JAVSP_PYTHON")
	if python == "" {
		for _, candidate := range []string{"python3", "python"} {
			found, err := exec.LookPath(candidate)
			if err != nil {
				continue
			}
			// A Windows Store python3 alias resolves but exits 9009; probe it.
			if probe := exec.Command(found, "--version"); probe.Run() == nil {
				python = found
				break
			}
		}
	}
	if python == "" {
		t.Skip("working python interpreter not available for real bridge script test")
	}
	script, err := filepath.Abs(filepath.Join("..", "..", "..", "scripts", "go_browser_bridge.py"))
	if err != nil {
		t.Fatalf("script path: %v", err)
	}
	if _, err := os.Stat(script); err != nil {
		t.Skipf("real bridge script not found: %v", err)
	}
	cfg := &BridgeManagerConfig{
		Python:         python,
		Script:         script,
		Port:           freeBridgeTestPort(t),
		IdleTimeout:    10 * time.Minute,
		StartTimeout:   20 * time.Second,
		StopTimeout:    5 * time.Second,
		ForwardTimeout: 20 * time.Second,
		TickInterval:   100 * time.Millisecond,
		PendingTTL:     10 * time.Minute,
		Logf:           func(string, ...any) {},
	}
	mgr, err := NewBridgeManager(*cfg)
	if err != nil {
		t.Fatalf("NewBridgeManager: %v", err)
	}
	t.Cleanup(mgr.Close)
	base := mgr.BaseURL()
	// Invalid scheme: the real bridge imports completely but its session
	// thread rejects ftp:// before launching Chromium.
	started := time.Now()
	status, data := bridgeRequest(t, base, http.MethodPost, "/internal/browser/fetch",
		[]byte(`{"token":"t","url":"ftp://invalid/","timeout":5}`), 10*time.Second)
	if status != http.StatusOK {
		t.Fatalf("real bridge fetch: %d %s", status, string(data))
	}
	jobID, _ := bridgeJSONMap(t, data)["job_id"].(string)
	if !strings.HasPrefix(jobID, "pending-") {
		t.Fatalf("cold real-bridge fetch should be synthetic: %q", jobID)
	}
	if ack := time.Since(started); ack > 2*time.Second {
		t.Fatalf("cold ack too slow: %v", ack)
	}
	var final map[string]any
	waitBridgeCondition(t, 20*time.Second, "real bridge result", func() bool {
		_, payload, _ := bridgeGetResult(t, base, jobID)
		if payload["state"] == "error" || payload["state"] == "done" {
			final = payload
			return true
		}
		return false
	})
	if final["state"] != "error" {
		t.Fatalf("invalid-scheme session should report error, got %v", final)
	}
	health := bridgeHealthBody(t, base)
	if health["bridge_running"] != true || health["lazy"] != true {
		t.Fatalf("health while bridge running: %v", health)
	}
	port := cfg.Port
	mgr.Close()
	waitBridgeCondition(t, 8*time.Second, "real bridge listener released", func() bool {
		return !bridgePortOpen(port)
	})
}
