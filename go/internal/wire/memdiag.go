package wire

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/pprof"
	"os"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"javsp-go/internal/readtrace"
)

// 209 memory diagnostics.
//
// The item-209 memory harness needs three things from a running Go process
// that ordinary HTTP routes cannot provide: the exact Go heap (live vs.
// released pages) at the same instant as the process/cgroup sample, a
// diagnostic GC, and a heap profile to find the holder when live objects grow.
//
// All of it lives behind one opt-in environment variable. When
// JAVSP_GO_DIAG_ADDR is unset (the default, including every production
// container and every existing test) no listener, handler or goroutine is
// created and the route inventory is untouched. When set to a loopback
// address (127.0.0.1:PORT / [::1]:PORT / localhost:PORT) a loopback-only HTTP
// server starts with:
//
//	GET  /debug/memstats          runtime.MemStats snapshot (+ goroutines)
//	POST /debug/gc                runtime.GC() (diagnostic only)
//	POST /debug/free              debug.FreeOSMemory() (diagnostic only)
//	GET  /debug/pprof/heap        heap profile (go tool pprof)
//	GET  /debug/pprof/goroutine   goroutine profile
//
// The harness calls /debug/gc and /debug/free only to separate "post-GC live"
// from "naturally dropped back" and "returned to the OS"; neither is used by
// the server itself (no per-request GC anywhere).
const MemDiagEnv = "JAVSP_GO_DIAG_ADDR"

// MemDiagSnapshot is the JSON body of GET /debug/memstats.
type MemDiagSnapshot struct {
	HeapAlloc     uint64  `json:"heap_alloc"`
	HeapInuse     uint64  `json:"heap_inuse"`
	HeapIdle      uint64  `json:"heap_idle"`
	HeapReleased  uint64  `json:"heap_released"`
	HeapSys       uint64  `json:"heap_sys"`
	HeapObjects   uint64  `json:"heap_objects"`
	StackInuse    uint64  `json:"stack_inuse"`
	NextGC        uint64  `json:"next_gc"`
	TotalAlloc    uint64  `json:"total_alloc"`
	Sys           uint64  `json:"sys"`
	NumGC         uint32  `json:"num_gc"`
	NumForcedGC   uint32  `json:"num_forced_gc"`
	PauseTotalNs  uint64  `json:"pause_total_ns"`
	GCCPUFraction float64 `json:"gc_cpu_fraction"`
	Goroutines    int     `json:"goroutines"`
	GOGC          int     `json:"gogc"`
	MemoryLimit   int64   `json:"memory_limit"`
	UptimeSeconds float64 `json:"uptime_seconds"`
}

var (
	memDiagStart = time.Now()
	// memDiagSettingsMu serialises the read-and-restore of the runtime GC
	// settings: runtime exposes setters only (SetGCPercent(-1) returns the
	// current value), so the restore has to happen in the same critical
	// section or a concurrent snapshot could leave GC disabled.
	memDiagSettingsMu sync.Mutex
)

func readMemDiagSnapshot() MemDiagSnapshot {
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	memDiagSettingsMu.Lock()
	gogc := debug.SetGCPercent(-1)
	_ = debug.SetGCPercent(gogc)
	memoryLimit := debug.SetMemoryLimit(-1)
	_ = debug.SetMemoryLimit(memoryLimit)
	memDiagSettingsMu.Unlock()
	return MemDiagSnapshot{
		HeapAlloc:     stats.HeapAlloc,
		HeapInuse:     stats.HeapInuse,
		HeapIdle:      stats.HeapIdle,
		HeapReleased:  stats.HeapReleased,
		HeapSys:       stats.HeapSys,
		HeapObjects:   stats.HeapObjects,
		StackInuse:    stats.StackInuse,
		NextGC:        stats.NextGC,
		TotalAlloc:    stats.TotalAlloc,
		Sys:           stats.Sys,
		NumGC:         stats.NumGC,
		NumForcedGC:   stats.NumForcedGC,
		PauseTotalNs:  stats.PauseTotalNs,
		GCCPUFraction: stats.GCCPUFraction,
		Goroutines:    runtime.NumGoroutine(),
		GOGC:          gogc,
		MemoryLimit:   memoryLimit,
		UptimeSeconds: time.Since(memDiagStart).Seconds(),
	}
}

func writeMemDiagJSON(w http.ResponseWriter, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(payload)
}

func memDiagHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/memstats", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		writeMemDiagJSON(w, readMemDiagSnapshot())
	})
	withGC := func(fn func()) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			fn()
			writeMemDiagJSON(w, readMemDiagSnapshot())
		}
	}
	mux.HandleFunc("/debug/gc", withGC(runtime.GC))
	mux.HandleFunc("/debug/free", withGC(debug.FreeOSMemory))
	mux.HandleFunc("/debug/readstats", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		writeMemDiagJSON(w, readtrace.TakeSnapshot())
	})
	mux.Handle("/debug/pprof/heap", pprof.Handler("heap"))
	mux.Handle("/debug/pprof/goroutine", pprof.Handler("goroutine"))
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	return mux
}

// loopbackDiagAddr accepts only loopback host:port strings, so the diagnostic
// listener can never be exposed on a container network interface by mistake.
func loopbackDiagAddr(addr string) error {
	host, port, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return fmt.Errorf("%s: %w", MemDiagEnv, err)
	}
	if port == "" {
		return fmt.Errorf("%s: missing port", MemDiagEnv)
	}
	if strings.EqualFold(host, "localhost") {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("%s: %q is not a loopback address", MemDiagEnv, host)
	}
	return nil
}

// startMemDiag starts the loopback-only diagnostics listener when
// JAVSP_GO_DIAG_ADDR is set. It is a no-op otherwise.
func (a *App) startMemDiag() error {
	addr := strings.TrimSpace(os.Getenv(MemDiagEnv))
	if addr == "" {
		return nil
	}
	if err := loopbackDiagAddr(addr); err != nil {
		return err
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("%s listen %s: %w", MemDiagEnv, addr, err)
	}
	server := &http.Server{Handler: memDiagHandler(), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = server.Serve(listener) }()
	a.closers = append(a.closers, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
		_ = listener.Close()
	})
	return nil
}
