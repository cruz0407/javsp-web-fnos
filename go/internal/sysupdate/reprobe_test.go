package sysupdate

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type reprobeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newReprobeClock() *reprobeClock {
	return &reprobeClock{now: time.Date(2026, 1, 2, 0, 47, 0, 0, time.UTC)}
}

func (c *reprobeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *reprobeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

type reprobeTimeoutError struct{}

func (reprobeTimeoutError) Error() string   { return "i/o timeout" }
func (reprobeTimeoutError) Timeout() bool   { return true }
func (reprobeTimeoutError) Temporary() bool { return true }

// timeoutRoundTripper simulates a Docker API call that times out.
type timeoutRoundTripper struct {
	inner http.RoundTripper
	fail  atomic.Bool
}

func (t *timeoutRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.fail.Load() {
		return nil, reprobeTimeoutError{}
	}
	return t.inner.RoundTrip(req)
}

type countingRoundTripper struct {
	inner http.RoundTripper
	calls *atomic.Int32
}

func (t *countingRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	t.calls.Add(1)
	return t.inner.RoundTrip(req)
}

// flakyDockerHandler serves the fake Docker API unless fail is set, in which
// case every request gets HTTP 500 like a daemon that is still starting.
type flakyDockerHandler struct {
	fake     *fakeDocker
	fail     atomic.Bool
	pings    atomic.Int32
	block    atomic.Bool
	started  chan struct{}
	gate     chan struct{}
	startSeq atomic.Bool
}

func (h *flakyDockerHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/_ping" {
		h.pings.Add(1)
		if h.block.Load() {
			if h.started != nil && h.startSeq.CompareAndSwap(false, true) {
				close(h.started)
			}
			<-h.gate
		}
	}
	if h.fail.Load() {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	h.fake.handler().ServeHTTP(w, r)
}

func flakyDockerTestServer(t *testing.T, fake *fakeDocker, h *flakyDockerHandler) *url.URL {
	t.Helper()
	h.fake = fake
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	base, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	return base
}

func newReprobeService(t *testing.T, base *url.URL, hostname string, clock *reprobeClock, transport http.RoundTripper) *Service {
	t.Helper()
	if transport == nil {
		transport = &rewriteTransport{base: base}
	}
	return New(Options{
		DockerSocket:    DefaultDockerSocket,
		Hostname:        hostname,
		DockerTransport: transport,
		Version:         "1.1.44",
		Revision:        "rev-reprobe",
		Now:             clock.Now,
	})
}

func TestStatusRecoversFromStartupProbeTimeoutAndHTTP500(t *testing.T) {
	for _, mode := range []string{"timeout", "http500"} {
		t.Run(mode, func(t *testing.T) {
			fake := newFakeDocker()
			h := &flakyDockerHandler{}
			if mode == "http500" {
				h.fail.Store(true)
			}
			base := flakyDockerTestServer(t, fake, h)
			clock := newReprobeClock()

			rewrite := &rewriteTransport{base: base}
			var timeoutRT *timeoutRoundTripper
			inner := http.RoundTripper(rewrite)
			if mode == "timeout" {
				timeoutRT = &timeoutRoundTripper{inner: rewrite}
				timeoutRT.fail.Store(true)
				inner = timeoutRT
			}
			var calls atomic.Int32
			transport := &countingRoundTripper{inner: inner, calls: &calls}

			svc := newReprobeService(t, base, fake.selfHostname, clock, transport)
			startupCalls := calls.Load()
			if startupCalls == 0 {
				t.Fatal("startup probe did not call Docker")
			}
			status := svc.Status()
			if status.Configured || status.Mode != "" || status.DockerAvailable {
				t.Fatalf("startup-failed status = %+v", status)
			}
			if status.Hint != DockerUnavailableHint {
				t.Fatalf("hint = %q, want %q", status.Hint, DockerUnavailableHint)
			}
			if calls.Load() != startupCalls {
				t.Fatalf("Status within backoff re-probed Docker: %d -> %d", startupCalls, calls.Load())
			}

			// Still inside the failure backoff window: no Docker traffic.
			clock.Advance(dockerProbeFailureBackoff - time.Second)
			_ = svc.Status()
			if calls.Load() != startupCalls {
				t.Fatalf("Status inside backoff re-probed Docker: %d -> %d", startupCalls, calls.Load())
			}

			// Daemon becomes reachable after the host finished booting.
			if timeoutRT != nil {
				timeoutRT.fail.Store(false)
			} else {
				h.fail.Store(false)
			}
			clock.Advance(2 * time.Second)
			status = svc.Status()
			if !status.Configured || status.Mode != ModeDocker || !status.DockerAvailable {
				t.Fatalf("recovered status = %+v", status)
			}
			if status.Hint != "" || status.Image != DefaultImage || status.ImageID != fake.selfImageID {
				t.Fatalf("recovered status fields = %+v", status)
			}
			if !svc.Configured() || svc.Mode() != ModeDocker {
				t.Fatalf("service not recovered: configured=%v mode=%q", svc.Configured(), svc.Mode())
			}
			if calls.Load() <= startupCalls {
				t.Fatal("expected a runtime re-probe after backoff")
			}
		})
	}
}

func TestStatusWithoutSocketStaysUnavailableAcrossClock(t *testing.T) {
	clock := newReprobeClock()
	svc := New(Options{
		DockerSocket: filepath.Join(t.TempDir(), "missing.sock"),
		Version:      "1.1.44",
		Now:          clock.Now,
	})
	for _, advance := range []time.Duration{0, time.Hour, 24 * time.Hour} {
		if advance > 0 {
			clock.Advance(advance)
		}
		status := svc.Status()
		if status.Configured || status.Mode != "" || status.DockerAvailable {
			t.Fatalf("missing-socket status = %+v", status)
		}
		if status.Hint != DockerSocketHint {
			t.Fatalf("missing-socket hint = %q, want %q", status.Hint, DockerSocketHint)
		}
	}
	if _, err := svc.RunDocker(); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("RunDocker error = %v, want ErrNotConfigured", err)
	}
}

func TestDockerProbeSuccessTTLBackoffAndDegrade(t *testing.T) {
	fake := newFakeDocker()
	h := &flakyDockerHandler{}
	base := flakyDockerTestServer(t, fake, h)
	clock := newReprobeClock()
	svc := newReprobeService(t, base, fake.selfHostname, clock, nil)

	if !svc.Configured() || svc.Mode() != ModeDocker {
		t.Fatalf("initial service not configured: mode=%q status=%+v", svc.Mode(), svc.Status())
	}
	baseline := h.pings.Load()
	if baseline == 0 {
		t.Fatal("startup probe did not ping Docker")
	}

	// Within the success TTL Status serves the cached snapshot.
	clock.Advance(dockerProbeSuccessTTL - time.Second)
	if status := svc.Status(); !status.Configured || status.Mode != ModeDocker {
		t.Fatalf("cached status = %+v", status)
	}
	if h.pings.Load() != baseline {
		t.Fatalf("Status inside success TTL re-probed: %d -> %d", baseline, h.pings.Load())
	}

	// After the TTL the next Status re-probes; a failing daemon degrades honestly.
	clock.Advance(2 * time.Second)
	h.fail.Store(true)
	status := svc.Status()
	if status.Configured || status.Mode != "" || status.DockerAvailable {
		t.Fatalf("degraded status = %+v", status)
	}
	if status.Hint != DockerUnavailableHint {
		t.Fatalf("degraded hint = %q, want %q", status.Hint, DockerUnavailableHint)
	}
	if h.pings.Load() <= baseline {
		t.Fatal("expected re-probe after success TTL expired")
	}
	afterFail := h.pings.Load()
	if status := svc.Status(); status.Configured {
		t.Fatalf("unexpected recovery inside failure backoff: %+v", status)
	}
	if h.pings.Load() != afterFail {
		t.Fatalf("Status inside failure backoff re-probed: %d -> %d", afterFail, h.pings.Load())
	}

	// Daemon returns: recovery after the failure backoff without a restart.
	h.fail.Store(false)
	clock.Advance(dockerProbeFailureBackoff + time.Second)
	status = svc.Status()
	if !status.Configured || status.Mode != ModeDocker || !status.DockerAvailable || status.Hint != "" {
		t.Fatalf("recovered status = %+v", status)
	}
	if h.pings.Load() <= afterFail {
		t.Fatal("expected re-probe after failure backoff")
	}
}

func TestConcurrentStatusSingleflightsDueDockerProbe(t *testing.T) {
	fake := newFakeDocker()
	h := &flakyDockerHandler{
		started: make(chan struct{}),
		gate:    make(chan struct{}),
	}
	base := flakyDockerTestServer(t, fake, h)
	clock := newReprobeClock()
	svc := newReprobeService(t, base, fake.selfHostname, clock, nil)

	baseline := h.pings.Load()
	clock.Advance(dockerProbeSuccessTTL + time.Second)
	h.block.Store(true)

	const workers = 16
	results := make(chan Status, workers)
	for i := 0; i < workers; i++ {
		go func() { results <- svc.Status() }()
	}
	select {
	case <-h.started:
	case <-time.After(3 * time.Second):
		t.Fatal("Docker probe did not start")
	}
	close(h.gate)
	for i := 0; i < workers; i++ {
		select {
		case status := <-results:
			if !status.Configured || status.Mode != ModeDocker || !status.DockerAvailable {
				t.Fatalf("concurrent status = %+v", status)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("concurrent Status did not finish")
		}
	}
	if got := h.pings.Load(); got != baseline+1 {
		t.Fatalf("Docker probes = %d, want %d (singleflight)", got, baseline+1)
	}
}

func TestRunRecoversFromFailedStartupProbeViaHandler(t *testing.T) {
	fake := newFakeDocker()
	fake.newImageID = fake.selfImageID
	h := &flakyDockerHandler{}
	h.fail.Store(true)
	base := flakyDockerTestServer(t, fake, h)
	clock := newReprobeClock()
	svc := newReprobeService(t, base, fake.selfHostname, clock, nil)
	if svc.Configured() {
		t.Fatal("service should start unconfigured after a failed startup probe")
	}

	h.fail.Store(false)
	clock.Advance(dockerProbeFailureBackoff + time.Second)
	mux := http.NewServeMux()
	RegisterRoutes(mux, nil, svc)
	server := httptest.NewServer(mux)
	defer server.Close()

	resp, err := http.Post(server.URL+"/api/system-update/run", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"already_latest":true`) {
		t.Fatalf("run after recovery = %d %s", resp.StatusCode, body)
	}
	status := svc.Status()
	if !status.Configured || status.Mode != ModeDocker || !status.DockerAvailable {
		t.Fatalf("status after recovered run = %+v", status)
	}
}

func TestWatchtowerFallbackSkipsDockerReprobe(t *testing.T) {
	fake := newFakeDocker()
	h := &flakyDockerHandler{}
	h.fail.Store(true)
	base := flakyDockerTestServer(t, fake, h)
	clock := newReprobeClock()
	rewrite := &rewriteTransport{base: base}
	var calls atomic.Int32
	transport := &countingRoundTripper{inner: rewrite, calls: &calls}
	svc := New(Options{
		URL:             "http://javsp-watchtower:8080",
		Token:           "oneclick-token",
		Image:           DefaultImage,
		DockerSocket:    DefaultDockerSocket,
		Hostname:        fake.selfHostname,
		DockerTransport: transport,
		Now:             clock.Now,
	})
	if svc.Mode() != ModeWatchtower || !svc.Configured() {
		t.Fatalf("watchtower fallback mode = %q configured=%v status=%+v", svc.Mode(), svc.Configured(), svc.Status())
	}
	startupCalls := calls.Load()
	clock.Advance(24 * time.Hour)
	status := svc.Status()
	if status.Mode != ModeWatchtower || !status.Configured || status.Hint != "" {
		t.Fatalf("watchtower status = %+v", status)
	}
	if calls.Load() != startupCalls {
		t.Fatalf("watchtower fallback kept probing Docker: %d -> %d", startupCalls, calls.Load())
	}
}

func TestDockerDegradeFallsBackToWatchtowerWhenConfigured(t *testing.T) {
	fake := newFakeDocker()
	h := &flakyDockerHandler{}
	base := flakyDockerTestServer(t, fake, h)
	clock := newReprobeClock()
	svc := New(Options{
		URL:             "http://javsp-watchtower:8080",
		Token:           "oneclick-token",
		Image:           DefaultImage,
		DockerSocket:    DefaultDockerSocket,
		Hostname:        fake.selfHostname,
		DockerTransport: &rewriteTransport{base: base},
		Now:             clock.Now,
	})
	if svc.Mode() != ModeDocker {
		t.Fatalf("initial mode = %q, want docker", svc.Mode())
	}
	clock.Advance(dockerProbeSuccessTTL + time.Second)
	h.fail.Store(true)
	status := svc.Status()
	if status.Mode != ModeWatchtower || !status.Configured || status.DockerAvailable || status.Hint != "" {
		t.Fatalf("degraded watchtower status = %+v", status)
	}
	if svc.Mode() != ModeWatchtower {
		t.Fatalf("degraded mode = %q, want watchtower", svc.Mode())
	}
}
