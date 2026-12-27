package wire

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"javsp-go/internal/browser"
	"javsp-go/internal/contracts"
	"javsp-go/internal/sidecar"
)

// fakeSupervisor starts a unix-socket desktop supervisor speaking the
// P3b-linux browser-acquire/browser-release protocol and points
// JAVSP_XDESKTOP_CONTROL at it, so the wired go engine's DEFAULT lease
// (Config.Lease nil -> DefaultDesktopLease) is exercised cross-process.
func fakeSupervisor(t *testing.T) (acquired, released *int32) {
	t.Helper()
	// Windows AF_UNIX caps the socket path (~108 bytes); t.TempDir() embeds
	// the (long) test name, so use a short private dir instead.
	dir, err := os.MkdirTemp("", "jvsp-x-")
	if err != nil {
		t.Fatalf("temp dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("AF_UNIX listener unavailable: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	t.Setenv("JAVSP_XDESKTOP_CONTROL", sock)
	acquired, released = new(int32), new(int32)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				reader := bufio.NewReader(conn)
				line, err := reader.ReadString('\n')
				if err != nil {
					return
				}
				if !strings.HasPrefix(line, "browser-acquire ") {
					_, _ = conn.Write([]byte("error unknown command\n"))
					return
				}
				atomic.AddInt32(acquired, 1)
				_, _ = conn.Write([]byte("ok\n"))
				line, err = reader.ReadString('\n')
				if err == nil && strings.TrimSpace(line) == "browser-release" {
					atomic.AddInt32(released, 1)
					_, _ = conn.Write([]byte("ok\n"))
				}
			}(conn)
		}
	}()
	return acquired, released
}

// TestBrowserEngineDefaultPython locks the rollback default: without
// JAVSP_BROWSER_ENGINE=go the backend stays the Python loopback bridge
// (HTTPBrowserBackend when JAVSP_MANUAL_BROWSER_URL is set, nil otherwise).
func TestBrowserEngineDefaultPython(t *testing.T) {
	t.Setenv("JAVSP_BROWSER_ENGINE", "")
	t.Setenv("JAVSP_MANUAL_BROWSER_URL", "")
	app := newTestApp(t)
	if app.BrowserEngine != "python" {
		t.Fatalf("default engine = %q, want python", app.BrowserEngine)
	}
	if app.browserBackend != nil || app.browserManager != nil {
		t.Fatalf("no bridge configured: backend must stay nil, got %T", app.browserBackend)
	}

	t.Setenv("JAVSP_MANUAL_BROWSER_URL", "http://127.0.0.1:9")
	bridged := newTestApp(t)
	if _, ok := bridged.browserBackend.(*sidecar.HTTPBrowserBackend); !ok {
		t.Fatalf("python engine backend = %T, want *sidecar.HTTPBrowserBackend", bridged.browserBackend)
	}
	if bridged.browserManager != nil {
		t.Fatal("python engine must not build the Go browser Manager")
	}
}

// TestBrowserEngineGoWiresManagerAndInternalFetch is the P3c wiring proof:
// JAVSP_BROWSER_ENGINE=go replaces HTTPBrowserBackend with the in-process
// browser.Manager even when the bridge URL is set; a sidecar scope token
// flows through POST /api/manual-browser/internal/fetch into the Manager
// (single BeginJob accounting), the default desktop lease really speaks the
// supervisor protocol, and the missing container browser fails loudly with
// the frozen browser_start code instead of a silent fallback.
func TestBrowserEngineGoWiresManagerAndInternalFetch(t *testing.T) {
	t.Setenv("JAVSP_BROWSER_ENGINE", "go")
	t.Setenv("JAVSP_MANUAL_BROWSER_URL", "http://127.0.0.1:9") // go wins over the bridge
	t.Setenv("JAVSP_GOOGLE_BROWSER_VNC", "")                   // no container browser available
	acquired, released := fakeSupervisor(t)
	app := newTestApp(t)
	if app.BrowserEngine != "go" {
		t.Fatalf("engine = %q, want go", app.BrowserEngine)
	}
	if _, ok := app.browserBackend.(*browser.Manager); !ok {
		t.Fatalf("go engine backend = %T, want *browser.Manager", app.browserBackend)
	}
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	client := login(t, server.URL)

	// Admin session surface reads the Go Manager (empty, not the bridge).
	resp, payload := client.do(t, "GET", "/api/manual-browser", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(payload), `"sessions":[]`) {
		t.Fatalf("manual-browser status=%d body=%s", resp.StatusCode, payload)
	}

	// Sidecar-issued task token -> internal fetch -> Manager job.
	env := app.Scopes.RegisterScope("T-engine", 180)
	token := env[contracts.EnvManualBrowserTok]
	if token == "" {
		t.Fatal("RegisterScope returned no token")
	}
	body, _ := json.Marshal(map[string]any{"url": "https://www.example.com/rankings", "timeout": 30})
	req, _ := http.NewRequest("POST", server.URL+"/api/manual-browser/internal/fetch", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(sidecar.HeaderBrowserToken, token)
	resp, raw := doRaw(t, req)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("internal fetch status=%d body=%s", resp.StatusCode, raw)
	}
	var started map[string]any
	if err := json.Unmarshal(raw, &started); err != nil {
		t.Fatalf("decode fetch response: %v", err)
	}
	jobID, _ := started["job_id"].(string)
	if jobID == "" {
		t.Fatalf("internal fetch returned no job_id: %s", raw)
	}

	// Poll the internal result endpoint until the job leaves pending.
	var state map[string]any
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		req, _ := http.NewRequest("GET", server.URL+"/api/manual-browser/internal/result/"+jobID, nil)
		req.Header.Set(sidecar.HeaderBrowserToken, token)
		resp, raw := doRaw(t, req)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("internal result status=%d body=%s", resp.StatusCode, raw)
		}
		state = map[string]any{}
		if err := json.Unmarshal(raw, &state); err != nil {
			t.Fatalf("decode result: %v", err)
		}
		if s, _ := state["state"].(string); s != "pending" && s != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if s, _ := state["state"].(string); s != "error" {
		t.Fatalf("job state = %v, want error (no container browser)", state)
	}
	if code, _ := state["error_code"].(string); code != "browser_start" {
		t.Fatalf("error_code = %v, want browser_start", state)
	}
	if msg, _ := state["error"].(string); !strings.Contains(msg, "Chromium/noVNC") {
		t.Fatalf("error = %v, want the frozen container-browser message", state)
	}

	// BeginJob accounted exactly once (attached Manager does not repeat it)
	// and the failed attempt is not refunded.
	used, max := app.Scopes.Attempts("T-engine")
	if used != 1 || max != sidecar.BrowserMaxAttempts {
		t.Fatalf("attempts = %d/%d, want 1/%d (no double accounting)", used, max, sidecar.BrowserMaxAttempts)
	}

	// The wired DEFAULT lease acquired and released the desktop through the
	// supervisor control socket (cross-process mutual exclusion effective).
	deadline = time.Now().Add(5 * time.Second)
	for atomic.LoadInt32(released) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if atomic.LoadInt32(acquired) != 1 || atomic.LoadInt32(released) != 1 {
		t.Fatalf("supervisor conversation acquired=%d released=%d, want 1/1",
			atomic.LoadInt32(acquired), atomic.LoadInt32(released))
	}
}

// TestBrowserEngineGoVerificationFlow proves the discovery/verif fetch path
// rides the Go engine: POST /api/discovery/rankings/verification starts a
// registry session whose BrowserAdapter.Start lands in the wired Manager;
// without the container browser it finishes failed/browser_start (never a
// silent success, never the Python bridge).
func TestBrowserEngineGoVerificationFlow(t *testing.T) {
	t.Setenv("JAVSP_BROWSER_ENGINE", "go")
	t.Setenv("JAVSP_GOOGLE_BROWSER_VNC", "")
	fakeSupervisor(t)
	app := newTestApp(t)
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	client := login(t, server.URL)

	resp, payload := client.do(t, "POST", "/api/discovery/rankings/verification", map[string]any{"source": "javdb", "period": "daily", "confirmed": true})
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("start verification status=%d want 202 body=%s", resp.StatusCode, payload)
	}
	var record map[string]any
	if err := json.Unmarshal(payload, &record); err != nil {
		t.Fatalf("decode verification record: %v", err)
	}
	id, _ := record["id"].(string)
	if id == "" {
		t.Fatalf("verification record missing id: %s", payload)
	}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		resp, payload = client.do(t, "GET", "/api/discovery/rankings/verification/"+id, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("verification status=%d body=%s", resp.StatusCode, payload)
		}
		record = map[string]any{}
		if err := json.Unmarshal(payload, &record); err != nil {
			t.Fatalf("decode verification status: %v", err)
		}
		switch s, _ := record["state"].(string); s {
		case "failed", "expired", "cancelled", "done":
			if s != "failed" {
				t.Fatalf("verification state = %q, want failed (no container browser): %s", s, payload)
			}
			if code, _ := record["error_code"].(string); code != "browser_start" {
				t.Fatalf("verification error_code = %v, want browser_start: %s", record, payload)
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("verification never reached a terminal state: %s", payload)
}

// TestBrowserEngineRollbackToPython is the one-key rollback: flipping the
// env back to python restores the HTTPBrowserBackend bridge wiring with no
// Go Manager left behind.
func TestBrowserEngineRollbackToPython(t *testing.T) {
	t.Setenv("JAVSP_BROWSER_ENGINE", "go")
	goApp := newTestApp(t)
	if _, ok := goApp.browserBackend.(*browser.Manager); !ok {
		t.Fatalf("go engine backend = %T", goApp.browserBackend)
	}
	goApp.Close()

	t.Setenv("JAVSP_BROWSER_ENGINE", "python")
	t.Setenv("JAVSP_MANUAL_BROWSER_URL", "http://127.0.0.1:9")
	pyApp := newTestApp(t)
	if pyApp.BrowserEngine != "python" || pyApp.browserManager != nil {
		t.Fatalf("rollback engine=%q manager=%v", pyApp.BrowserEngine, pyApp.browserManager)
	}
	if _, ok := pyApp.browserBackend.(*sidecar.HTTPBrowserBackend); !ok {
		t.Fatalf("rollback backend = %T, want *sidecar.HTTPBrowserBackend", pyApp.browserBackend)
	}
}

// doRaw performs a request with custom headers (testClient.do has no header
// seam) and returns the response plus its full body.
func doRaw(t *testing.T, req *http.Request) (*http.Response, []byte) {
	t.Helper()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", req.Method, req.URL.Path, err)
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp, payload
}
