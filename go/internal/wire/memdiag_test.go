package wire

import (
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestLoopbackDiagAddr(t *testing.T) {
	for _, good := range []string{"127.0.0.1:12345", "localhost:9000", "[::1]:9000"} {
		if err := loopbackDiagAddr(good); err != nil {
			t.Fatalf("loopbackDiagAddr(%q) = %v, want nil", good, err)
		}
	}
	for _, bad := range []string{"0.0.0.0:9000", ":9000", "192.168.1.10:9000", "127.0.0.1", "not-an-addr"} {
		if err := loopbackDiagAddr(bad); err == nil {
			t.Fatalf("loopbackDiagAddr(%q) = nil, want error", bad)
		}
	}
}

// The diagnostics listener must be completely absent unless the opt-in
// environment variable is set, and must answer memstats/gc/free when it is.
func TestMemDiagListenerOptIn(t *testing.T) {
	t.Setenv(MemDiagEnv, "")
	app := &App{}
	if err := app.startMemDiag(); err != nil {
		t.Fatalf("startMemDiag with empty env = %v, want nil", err)
	}
	if len(app.closers) != 0 {
		t.Fatalf("startMemDiag registered %d closers with env unset, want 0", len(app.closers))
	}

	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("cannot reserve loopback port: %v", err)
	}
	addr := probe.Addr().String()
	_ = probe.Close()
	t.Setenv(MemDiagEnv, addr)
	app = &App{}
	if err := app.startMemDiag(); err != nil {
		t.Fatalf("startMemDiag = %v", err)
	}
	defer app.Close()

	base := "http://" + addr
	client := &http.Client{Timeout: 5 * time.Second}
	response, err := client.Get(base + "/debug/memstats")
	if err != nil {
		t.Fatalf("GET /debug/memstats: %v", err)
	}
	defer response.Body.Close()
	var snapshot MemDiagSnapshot
	if err := json.NewDecoder(response.Body).Decode(&snapshot); err != nil {
		t.Fatalf("decode memstats: %v", err)
	}
	if snapshot.HeapSys == 0 || snapshot.Goroutines == 0 {
		t.Fatalf("memstats snapshot empty: %+v", snapshot)
	}
	if snapshot.GOGC < 0 {
		// Runtime exposes the GC percent as a setter only; the snapshot must
		// still round-trip a real value (>=0, 100 by default).
		t.Fatalf("gogc = %d, want runtime value", snapshot.GOGC)
	}

	gcResponse, err := client.Post(base+"/debug/gc", "application/json", nil)
	if err != nil {
		t.Fatalf("POST /debug/gc: %v", err)
	}
	_ = gcResponse.Body.Close()
	var afterGC MemDiagSnapshot
	getResponse, err := client.Get(base + "/debug/memstats")
	if err != nil {
		t.Fatalf("GET /debug/memstats after gc: %v", err)
	}
	defer getResponse.Body.Close()
	if err := json.NewDecoder(getResponse.Body).Decode(&afterGC); err != nil {
		t.Fatalf("decode memstats after gc: %v", err)
	}
	if afterGC.NumGC < snapshot.NumGC || afterGC.NumForcedGC == 0 {
		t.Fatalf("forced GC not observed: before num_gc=%d after num_gc=%d forced=%d",
			snapshot.NumGC, afterGC.NumGC, afterGC.NumForcedGC)
	}

	freeResponse, err := client.Post(base+"/debug/free", "application/json", nil)
	if err != nil {
		t.Fatalf("POST /debug/free: %v", err)
	}
	_ = freeResponse.Body.Close()

	heapResponse, err := client.Get(base + "/debug/pprof/heap")
	if err != nil {
		t.Fatalf("GET /debug/pprof/heap: %v", err)
	}
	defer heapResponse.Body.Close()
	if heapResponse.StatusCode != http.StatusOK {
		t.Fatalf("pprof/heap status = %d, want 200", heapResponse.StatusCode)
	}

	// GET on a POST-only control must be rejected, not silently run a GC.
	getGC, err := client.Get(base + "/debug/gc")
	if err != nil {
		t.Fatalf("GET /debug/gc: %v", err)
	}
	_ = getGC.Body.Close()
	if getGC.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET /debug/gc status = %d, want 405", getGC.StatusCode)
	}

	app.Close()
	client.CloseIdleConnections()
	// After Close the listener must be gone.
	if _, err := net.DialTimeout("tcp", addr, 300*time.Millisecond); err == nil {
		// A closed loopback port resets the connection; a successful dial while
		// the kernel still holds the socket is possible but then the request
		// must fail.
		response, getErr := (&http.Client{Timeout: 300 * time.Millisecond}).Get(base + "/debug/memstats")
		if getErr == nil {
			_ = response.Body.Close()
			t.Fatalf("diagnostics listener still answering after Close: %s", response.Status)
		}
	}
	if !strings.HasPrefix(addr, "127.0.0.1:") {
		t.Fatalf("unexpected loopback address %q", addr)
	}
}
