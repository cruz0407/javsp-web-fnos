package wire

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strconv"
	"testing"

	"javsp-go/internal/sidecar"
)

func freeWireBridgePort(t *testing.T) int {
	t.Helper()
	probe, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve port: %v", err)
	}
	port := probe.Addr().(*net.TCPAddr).Port
	_ = probe.Close()
	return port
}

func newBridgeLazyTestApp(t *testing.T) *App {
	t.Helper()
	app, err := New(Options{
		DataDir:          t.TempDir(),
		WebDir:           t.TempDir(),
		VendorDir:        t.TempDir(),
		NoVncDir:         t.TempDir(),
		DisableScheduler: true,
		DisableManager:   true,
	})
	if err != nil {
		t.Fatalf("wire.New: %v", err)
	}
	t.Cleanup(app.Close)
	return app
}

// Item 212 Go-side: JAVSP_BRIDGE_LAZY=1 makes wire.New start the in-process
// loopback bridge manager and point HTTPBrowserBackend at it, so an idle Go
// process owns 127.0.0.1:8095 without any Python gateway or bridge child.
func TestBridgeLazyWiringStartsLoopbackManager(t *testing.T) {
	port := freeWireBridgePort(t)
	t.Setenv("JAVSP_BROWSER_ENGINE", "")
	t.Setenv("JAVSP_BRIDGE_LAZY", "1")
	t.Setenv("JAVSP_BROWSER_BRIDGE_PORT", strconv.Itoa(port))
	t.Setenv("JAVSP_BROWSER_BRIDGE_SCRIPT", "scripts/go_browser_bridge.py")
	t.Setenv("JAVSP_MANUAL_BROWSER_URL", "http://127.0.0.1:"+strconv.Itoa(port))

	app := newBridgeLazyTestApp(t)
	if app.BridgeManager == nil {
		t.Fatal("wire.New must create BridgeManager when JAVSP_BRIDGE_LAZY=1")
	}
	base := app.BridgeManager.BaseURL()
	if want := "http://127.0.0.1:" + strconv.Itoa(port); base != want {
		t.Fatalf("BaseURL=%q, want %q", base, want)
	}
	if _, ok := app.browserBackend.(*sidecar.HTTPBrowserBackend); !ok {
		t.Fatalf("browserBackend=%T, want *sidecar.HTTPBrowserBackend", app.browserBackend)
	}
	resp, err := http.Get(base + "/health")
	if err != nil {
		t.Fatalf("manager /health: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var health map[string]any
	if err := json.Unmarshal(raw, &health); err != nil {
		t.Fatalf("decode health %q: %v", string(raw), err)
	}
	if health["status"] != "ok" || health["service"] != sidecar.BridgeServiceName ||
		health["lazy"] != true || health["bridge_running"] != false ||
		health["bridge_state"] != sidecar.BridgeStateStopped {
		t.Fatalf("unexpected idle health: %v", health)
	}
	if got := app.BridgeManager.State(); got != sidecar.BridgeStateStopped {
		t.Fatalf("state=%q", got)
	}
	// Close releases the loopback contract port (no child was spawned).
	app.Close()
	probe, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Fatalf("bridge port %d not released after Close: %v", port, err)
	}
	_ = probe.Close()
}

// When another process already owns the frozen bridge port, wire.New must not
// fail: it logs and falls back to the external bridge URL (rollback-friendly).
func TestBridgeLazyWiringFallsBackWhenPortTaken(t *testing.T) {
	occupied, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer occupied.Close()
	port := occupied.Addr().(*net.TCPAddr).Port
	t.Setenv("JAVSP_BROWSER_ENGINE", "")
	t.Setenv("JAVSP_BRIDGE_LAZY", "1")
	t.Setenv("JAVSP_BROWSER_BRIDGE_PORT", strconv.Itoa(port))
	t.Setenv("JAVSP_MANUAL_BROWSER_URL", "http://127.0.0.1:"+strconv.Itoa(port))

	app := newBridgeLazyTestApp(t)
	if app.BridgeManager != nil {
		t.Fatal("BridgeManager must stay nil when the loopback port is taken")
	}
	backend, ok := app.browserBackend.(*sidecar.HTTPBrowserBackend)
	if !ok || backend.BaseURL != "http://127.0.0.1:"+strconv.Itoa(port) {
		t.Fatalf("fallback backend=%T %v", app.browserBackend, app.browserBackend)
	}
}

// Default JAVSP_BRIDGE_LAZY=0 keeps the baseline resident layout: no manager,
// plain HTTPBrowserBackend from JAVSP_MANUAL_BROWSER_URL.
func TestBridgeLazyOffKeepsResidentBackend(t *testing.T) {
	t.Setenv("JAVSP_BROWSER_ENGINE", "")
	t.Setenv("JAVSP_BRIDGE_LAZY", "0")
	t.Setenv("JAVSP_MANUAL_BROWSER_URL", "http://127.0.0.1:8095")
	app := newBridgeLazyTestApp(t)
	if app.BridgeManager != nil {
		t.Fatal("BridgeManager must be nil by default (resident bridge)")
	}
	if _, ok := app.browserBackend.(*sidecar.HTTPBrowserBackend); !ok {
		t.Fatalf("browserBackend=%T, want *sidecar.HTTPBrowserBackend", app.browserBackend)
	}
}
