package sidecar

// On-demand Python browser-bridge lifecycle owned by the Go service (item 212,
// Go-side successor to the a8a5a142 Python gateway).
//
// The Go process keeps the frozen loopback bridge contract on
// 127.0.0.1:JAVSP_BROWSER_BRIDGE_PORT (default 8095) alive in-process and only
// spawns ``scripts/go_browser_bridge.py`` when a manual-browser session is
// actually started.  While nothing is using the bridge the idle stack has no
// Python gateway and no Python bridge process at all:
//
//   - GET /health and GET /internal/browser/sessions are answered locally (or
//     proxied only when the bridge is already ready) and never wake a stopped
//     child, so the Docker HEALTHCHECK (30 s), the admin UI poller (15 s) and
//     the noVNC authorization tick cannot pin the bridge.
//   - POST /internal/browser/fetch is the only request that spawns the bridge.
//     A cold fetch returns a synthetic ``pending-*`` job id immediately so the
//     crawler's 5 s POST budget is never consumed by the Selenium/UC import;
//     the spawn and forward run in a goroutine and the frozen result-poll
//     contract reports pending -> real bridge result (or state=error).
//   - The bridge is stopped again once it has no live session, no in-flight
//     request and has been idle past JAVSP_BRIDGE_IDLE_SECONDS (default 300).
//
// State machine: stopped -> starting -> ready -> stopping -> stopped.  A
// single start attempt is shared by concurrent callers (same generation), a
// request that arrives during ``stopping`` waits for the old generation and
// starts the next one, and the idle sweeper only stops the generation it
// inspected.  The child runs in its own process group and is killed on
// Close()/idle; it also receives JAVSP_PARENT_PID so a hard-killed Go process
// cannot leave an orphan bridge behind.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// EnvBridgeLazy switches the Go-managed bridge lifecycle on ("1").
	EnvBridgeLazy = "JAVSP_BRIDGE_LAZY"
	// EnvBridgePort is the frozen loopback bridge port (default 8095).
	EnvBridgePort = "JAVSP_BROWSER_BRIDGE_PORT"
	// EnvBridgeScript points at scripts/go_browser_bridge.py.
	EnvBridgeScript         = "JAVSP_BROWSER_BRIDGE_SCRIPT"
	EnvBridgeIdleSeconds    = "JAVSP_BRIDGE_IDLE_SECONDS"
	EnvBridgeStartTimeout   = "JAVSP_BRIDGE_START_TIMEOUT"
	EnvBridgeStopTimeout    = "JAVSP_BRIDGE_STOP_TIMEOUT"
	EnvBridgeForwardTimeout = "JAVSP_BRIDGE_FORWARD_TIMEOUT"
	EnvSidecarTickSeconds   = "JAVSP_SIDECAR_TICK_SECONDS"
	EnvBridgePendingTTL     = "JAVSP_PENDING_TTL_SECONDS"

	DefaultBridgePort = 8095
	// BridgeServiceName is the frozen /health service label.
	BridgeServiceName = "javsp-browser-bridge"

	bridgeMaxBodyBytes     = 1 << 20
	bridgeMaxResponseBytes = 32 << 20
	bridgeMaxPending       = 128

	bridgeUnavailableText  = "人工验证浏览器桥不可用，请稍后重试"
	bridgeResultMissingTxt = "人工验证请求不存在、已过期或任务不匹配"
	bridgeBadBodyText      = "请求内容格式无效"
	bridgeTooLargeText     = "请求内容过大"
	bridgeNoJobText        = "人工验证服务未返回请求编号"
	bridgeTokenInvalidText = "人工验证任务令牌已失效"
	bridgeExitingText      = "人工验证浏览器桥正在退出"
	bridgeStartFailedText  = "人工验证浏览器桥启动失败"
	bridgeStartTimeoutText = "人工验证浏览器桥启动超时"
)

// Bridge lifecycle states (same four states as the a8a5a142 gateway).
const (
	BridgeStateStopped  = "stopped"
	BridgeStateStarting = "starting"
	BridgeStateReady    = "ready"
	BridgeStateStopping = "stopping"
)

// BridgeManagerConfig configures the in-process bridge lifecycle manager.
type BridgeManagerConfig struct {
	Python         string
	Script         string
	Port           int
	IdleTimeout    time.Duration
	StartTimeout   time.Duration
	StopTimeout    time.Duration
	ForwardTimeout time.Duration
	TickInterval   time.Duration
	PendingTTL     time.Duration
	Logf           func(format string, args ...any)

	// Test seams (same package): replace the child command / termination.
	spawn     func(port int) (*exec.Cmd, error)
	terminate func(cmd *exec.Cmd, exited <-chan struct{}, timeout time.Duration)
}

// BridgeLazyEnabled reports whether the Go service should own the Python
// browser bridge lifecycle (JAVSP_BRIDGE_LAZY=1). The default stays false so
// docker-entrypoint-go.sh keeps the resident bridge (rollback path).
func BridgeLazyEnabled() bool {
	return strings.EqualFold(strings.TrimSpace(os.Getenv(EnvBridgeLazy)), "1")
}

// BridgeManagerConfigFromEnv resolves the configuration from the same env
// names the Python gateway used. python is normally opts.PythonPath
// (--python / JAVSP_PYTHON).
func BridgeManagerConfigFromEnv(python string) BridgeManagerConfig {
	cfg := BridgeManagerConfig{
		Python:         strings.TrimSpace(python),
		Script:         strings.TrimSpace(os.Getenv(EnvBridgeScript)),
		Port:           bridgeEnvInt(EnvBridgePort, DefaultBridgePort, 1, 65535),
		IdleTimeout:    bridgeEnvSeconds(EnvBridgeIdleSeconds, 300),
		StartTimeout:   bridgeEnvSeconds(EnvBridgeStartTimeout, 25),
		StopTimeout:    bridgeEnvSeconds(EnvBridgeStopTimeout, 8),
		ForwardTimeout: bridgeEnvSeconds(EnvBridgeForwardTimeout, 30),
		TickInterval:   bridgeEnvSeconds(EnvSidecarTickSeconds, 2),
		PendingTTL:     bridgeEnvSeconds(EnvBridgePendingTTL, 900),
	}
	if cfg.Python == "" {
		cfg.Python = strings.TrimSpace(os.Getenv("JAVSP_PYTHON"))
	}
	if cfg.Python == "" {
		cfg.Python = "python3"
	}
	if cfg.Script == "" {
		cfg.Script = filepath.Join("scripts", "go_browser_bridge.py")
	}
	return cfg
}

func bridgeEnvInt(name string, fallback, minimum, maximum int) int {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < minimum || value > maximum {
		return fallback
	}
	return value
}

func bridgeEnvSeconds(name string, fallback float64) time.Duration {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return time.Duration(fallback * float64(time.Second))
	}
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return time.Duration(fallback * float64(time.Second))
	}
	return time.Duration(value * float64(time.Second))
}

func bridgeNormalizeConfig(cfg BridgeManagerConfig) BridgeManagerConfig {
	if cfg.Port <= 0 || cfg.Port > 65535 {
		cfg.Port = DefaultBridgePort
	}
	if cfg.StartTimeout <= 0 {
		cfg.StartTimeout = 25 * time.Second
	}
	if cfg.StopTimeout <= 0 {
		cfg.StopTimeout = 8 * time.Second
	}
	if cfg.ForwardTimeout <= 0 {
		cfg.ForwardTimeout = 30 * time.Second
	}
	if cfg.TickInterval <= 0 {
		cfg.TickInterval = 2 * time.Second
	}
	if cfg.PendingTTL <= 0 {
		cfg.PendingTTL = 15 * time.Minute
	}
	if cfg.Python == "" {
		cfg.Python = "python3"
	}
	if cfg.Script == "" {
		cfg.Script = filepath.Join("scripts", "go_browser_bridge.py")
	}
	if cfg.Logf == nil {
		cfg.Logf = func(format string, args ...any) {
			log.Printf("javsp-bridge: "+format, args...)
		}
	}
	return cfg
}

type bridgePendingFetch struct {
	id        string
	path      string
	body      []byte
	state     string // starting | ready | error
	realJob   string
	errText   string
	errCode   string
	cancelled bool
	created   time.Time
}

// BridgeManager keeps the loopback bridge contract reachable and manages the
// Python bridge child on demand.
type BridgeManager struct {
	cfg BridgeManagerConfig

	mu           sync.Mutex
	cond         *sync.Cond
	state        string
	generation   uint64
	cmd          *exec.Cmd
	exited       chan struct{}
	exitErr      string
	innerPort    int
	startedAt    time.Time
	lastActivity time.Time
	inflight     int
	starters     int
	startErr     string
	closing      bool
	pending      map[string]*bridgePendingFetch

	listener net.Listener
	server   *http.Server
	client   *http.Client
	baseURL  string
	stopCh   chan struct{}
	wg       sync.WaitGroup
}

// NewBridgeManager binds the loopback-only contract port and starts the
// monitor. It returns an error when the port is already taken (the caller may
// then keep using an external bridge on that port).
func NewBridgeManager(cfg BridgeManagerConfig) (*BridgeManager, error) {
	cfg = bridgeNormalizeConfig(cfg)
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(cfg.Port))
	listener, err := net.Listen("tcp4", addr)
	if err != nil {
		return nil, fmt.Errorf("bridge loopback listener 127.0.0.1:%d: %w", cfg.Port, err)
	}
	m := &BridgeManager{
		cfg:      cfg,
		state:    BridgeStateStopped,
		pending:  map[string]*bridgePendingFetch{},
		listener: listener,
		client:   &http.Client{},
		baseURL:  "http://" + addr,
		stopCh:   make(chan struct{}),
	}
	m.cond = sync.NewCond(&m.mu)
	m.server = &http.Server{Handler: http.HandlerFunc(m.handleHTTP)}
	m.wg.Add(2)
	go func() {
		defer m.wg.Done()
		if serveErr := m.server.Serve(listener); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			m.cfg.Logf("bridge gateway server stopped: %v", serveErr)
		}
	}()
	go func() {
		defer m.wg.Done()
		m.monitorLoop()
	}()
	m.cfg.Logf("bridge manager listening on %s (state=stopped)", m.baseURL)
	return m, nil
}

// BaseURL is the loopback base URL of the in-process bridge contract.
func (m *BridgeManager) BaseURL() string { return m.baseURL }

// Port is the configured loopback bridge port.
func (m *BridgeManager) Port() int { return m.cfg.Port }

// State returns the current lifecycle state.
func (m *BridgeManager) State() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state
}

// PendingCount reports pending (synthetic) fetch jobs, for tests/observability.
func (m *BridgeManager) PendingCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.pending)
}

// Generation reports the current start generation, for tests.
func (m *BridgeManager) Generation() uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.generation
}

// Close stops the listener and the bridge child (idempotent).
func (m *BridgeManager) Close() {
	m.mu.Lock()
	if m.closing {
		m.mu.Unlock()
		return
	}
	m.closing = true
	m.cond.Broadcast()
	generation := m.generation
	var stopCmd *exec.Cmd
	var stopExited chan struct{}
	if m.state == BridgeStateReady && m.cmd != nil {
		m.state = BridgeStateStopping
		stopCmd, stopExited = m.cmd, m.exited
		m.cond.Broadcast()
	}
	m.mu.Unlock()

	close(m.stopCh)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	_ = m.server.Shutdown(ctx)
	cancel()
	if stopCmd != nil {
		m.cfg.Logf("bridge stopping (shutdown) gen=%d pid=%d", generation, bridgePID(stopCmd))
		m.terminateChild(stopCmd, stopExited, m.cfg.StopTimeout)
		m.mu.Lock()
		if m.generation == generation && m.state == BridgeStateStopping {
			m.cmd, m.exited, m.innerPort = nil, nil, 0
			m.state = BridgeStateStopped
			m.cond.Broadcast()
		}
		m.mu.Unlock()
	}
	// Let a concurrent start observe closing and clean up its own child.
	deadline := time.Now().Add(m.cfg.StopTimeout + 2*time.Second)
	m.mu.Lock()
	for m.starters > 0 && time.Now().Before(deadline) {
		m.waitLocked(deadline)
	}
	stray, strayExited := m.cmd, m.exited
	m.cmd, m.exited, m.innerPort = nil, nil, 0
	m.state = BridgeStateStopped
	m.cond.Broadcast()
	m.mu.Unlock()
	if stray != nil {
		m.terminateChild(stray, strayExited, m.cfg.StopTimeout)
	}
	_ = m.listener.Close()
	m.wg.Wait()
}

func bridgePID(cmd *exec.Cmd) int {
	if cmd == nil || cmd.Process == nil {
		return 0
	}
	return cmd.Process.Pid
}

func bridgeChannelClosed(ch <-chan struct{}) bool {
	if ch == nil {
		return true
	}
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func (m *BridgeManager) aliveLocked() bool {
	return m.cmd != nil && !bridgeChannelClosed(m.exited)
}

func (m *BridgeManager) readyPort() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state == BridgeStateReady && m.aliveLocked() {
		return m.innerPort
	}
	return 0
}

func (m *BridgeManager) startErrorSnapshot() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.startErr
}

// waitLocked waits on the condition until broadcast or deadline. The caller
// must hold m.mu; a timer wakes the condition at the deadline.
func (m *BridgeManager) waitLocked(deadline time.Time) {
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return
	}
	timer := time.AfterFunc(remaining, func() {
		m.mu.Lock()
		m.cond.Broadcast()
		m.mu.Unlock()
	})
	m.cond.Wait()
	timer.Stop()
}

func (m *BridgeManager) markStoppedLocked(reason string) {
	m.cmd = nil
	m.exited = nil
	m.innerPort = 0
	m.state = BridgeStateStopped
	if reason != "" {
		m.startErr = reason
	}
	m.cond.Broadcast()
}

// beginActive reserves the bridge for one mutating request and ensures the
// ready child exists (shared start attempt across concurrent callers).
func (m *BridgeManager) beginActive(deadline time.Time) bool {
	m.mu.Lock()
	m.inflight++
	m.lastActivity = time.Now()
	m.cond.Broadcast()
	m.mu.Unlock()
	ok := m.ensure(deadline)
	if !ok {
		m.mu.Lock()
		if m.inflight > 0 {
			m.inflight--
		}
		m.cond.Broadcast()
		m.mu.Unlock()
	}
	return ok
}

func (m *BridgeManager) endActive(touch bool) {
	m.mu.Lock()
	if m.inflight > 0 {
		m.inflight--
	}
	if touch {
		m.lastActivity = time.Now()
	}
	m.cond.Broadcast()
	m.mu.Unlock()
}

// ensure makes sure a ready child exists, sharing one start attempt. It never
// increments inflight (callers that must block the idle sweep use beginActive).
func (m *BridgeManager) ensure(deadline time.Time) bool {
	m.mu.Lock()
	for {
		if m.closing {
			m.mu.Unlock()
			return false
		}
		if m.state == BridgeStateReady {
			if m.aliveLocked() {
				m.mu.Unlock()
				return true
			}
			m.markStoppedLocked("人工验证浏览器桥已退出")
		}
		switch m.state {
		case BridgeStateStopping:
			if !time.Now().Before(deadline) {
				m.mu.Unlock()
				return false
			}
			m.waitLocked(deadline)
		case BridgeStateStarting:
			if !time.Now().Before(deadline) {
				m.mu.Unlock()
				return false
			}
			gen := m.generation
			m.waitLocked(deadline)
			if m.generation != gen {
				continue
			}
			if m.state == BridgeStateReady {
				m.mu.Unlock()
				return true
			}
			if m.state == BridgeStateStopped {
				m.mu.Unlock()
				return false
			}
		default: // stopped
			m.state = BridgeStateStarting
			m.generation++
			gen := m.generation
			m.startErr = ""
			m.starters++
			m.cond.Broadcast()
			m.mu.Unlock()

			ok, errText, port, cmd, exited := m.startGeneration(gen, deadline)

			m.mu.Lock()
			m.starters--
			if m.generation != gen || m.state != BridgeStateStarting {
				m.cond.Broadcast()
				m.mu.Unlock()
				if cmd != nil {
					m.terminateChild(cmd, exited, m.cfg.StopTimeout)
				}
				return false
			}
			if ok && cmd != nil && !bridgeChannelClosed(exited) {
				m.cmd, m.exited, m.innerPort = cmd, exited, port
				m.state = BridgeStateReady
				m.startedAt = time.Now()
				m.startErr = ""
				m.exitErr = ""
				m.cond.Broadcast()
				m.mu.Unlock()
				return true
			}
			reason := errText
			if reason == "" {
				reason = bridgeUnavailableText
			}
			m.cmd, m.exited, m.innerPort = nil, nil, 0
			m.state = BridgeStateStopped
			m.startErr = reason
			m.cond.Broadcast()
			m.mu.Unlock()
			if cmd != nil && !bridgeChannelClosed(exited) {
				m.terminateChild(cmd, exited, m.cfg.StopTimeout)
			}
			return false
		}
	}
}

func bridgeFreeLoopbackPort() (int, error) {
	probe, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := probe.Addr().(*net.TCPAddr).Port
	_ = probe.Close()
	return port, nil
}

func (m *BridgeManager) terminateChild(cmd *exec.Cmd, exited <-chan struct{}, timeout time.Duration) {
	if m.cfg.terminate != nil {
		m.cfg.terminate(cmd, exited, timeout)
		return
	}
	terminateBridgeCommand(cmd, exited, timeout)
}

func (m *BridgeManager) startGeneration(gen uint64, deadline time.Time) (bool, string, int, *exec.Cmd, chan struct{}) {
	port, err := bridgeFreeLoopbackPort()
	if err != nil {
		return false, bridgeStartFailedText + ": " + err.Error(), 0, nil, nil
	}
	var cmd *exec.Cmd
	if m.cfg.spawn != nil {
		var spawnErr error
		cmd, spawnErr = m.cfg.spawn(port)
		if spawnErr != nil {
			return false, bridgeStartFailedText + ": " + spawnErr.Error(), 0, nil, nil
		}
	} else {
		cmd = exec.Command(m.cfg.Python, m.cfg.Script, "--port", strconv.Itoa(port))
	}
	baseEnv := cmd.Env
	if baseEnv == nil {
		baseEnv = os.Environ()
	}
	cmd.Env = append(baseEnv,
		"JAVSP_BROWSER_BRIDGE_HOST=127.0.0.1",
		"JAVSP_PARENT_PID="+strconv.Itoa(os.Getpid()),
	)
	prepareBridgeCommand(cmd)
	started := time.Now()
	if err := cmd.Start(); err != nil {
		m.cfg.Logf("bridge spawn failed: %v", err)
		return false, bridgeUnavailableText + ": " + err.Error(), 0, nil, nil
	}
	exited := make(chan struct{})
	go func() {
		waitErr := cmd.Wait()
		m.mu.Lock()
		if m.generation == gen {
			if waitErr != nil {
				m.exitErr = waitErr.Error()
			} else {
				m.exitErr = "exited"
			}
		}
		close(exited)
		m.cond.Broadcast()
		m.mu.Unlock()
	}()
	m.cfg.Logf("bridge starting gen=%d pid=%d port=%d", gen, cmd.Process.Pid, port)
	for {
		if bridgeChannelClosed(exited) {
			m.mu.Lock()
			waitErr := m.exitErr
			m.mu.Unlock()
			m.terminateChild(cmd, exited, time.Second)
			if waitErr == "" {
				waitErr = "exited"
			}
			return false, fmt.Sprintf("人工验证浏览器桥提前退出 (%s)", waitErr), 0, cmd, exited
		}
		m.mu.Lock()
		closing := m.closing
		m.mu.Unlock()
		if closing {
			m.terminateChild(cmd, exited, m.cfg.StopTimeout)
			return false, bridgeExitingText, 0, cmd, exited
		}
		if m.bridgeHealthOK(port, 500*time.Millisecond) {
			m.cfg.Logf("bridge ready gen=%d pid=%d port=%d in %.2fs",
				gen, cmd.Process.Pid, port, time.Since(started).Seconds())
			return true, "", port, cmd, exited
		}
		if !time.Now().Before(deadline) {
			m.terminateChild(cmd, exited, m.cfg.StopTimeout)
			return false, bridgeStartTimeoutText, 0, cmd, exited
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (m *BridgeManager) bridgeHealthOK(port int, timeout time.Duration) bool {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		"http://127.0.0.1:"+strconv.Itoa(port)+"/health", nil)
	if err != nil {
		return false
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil || resp.StatusCode != http.StatusOK {
		return false
	}
	var payload map[string]any
	if json.Unmarshal(data, &payload) != nil {
		return false
	}
	status, _ := payload["status"].(string)
	return status == "ok"
}

func (m *BridgeManager) bridgeSessionCount(port int, timeout time.Duration) (int, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	status, _, data, err := m.forward(ctx, port, http.MethodGet, "/internal/browser/sessions", nil)
	if err != nil || status != http.StatusOK {
		return 0, false
	}
	var payload struct {
		Sessions []map[string]any `json:"sessions"`
	}
	if json.Unmarshal(data, &payload) != nil || payload.Sessions == nil {
		return 0, false
	}
	return len(payload.Sessions), true
}

func (m *BridgeManager) monitorLoop() {
	ticker := time.NewTicker(m.cfg.TickInterval)
	defer ticker.Stop()
	for {
		select {
		case <-m.stopCh:
			return
		case <-ticker.C:
			m.tick()
		}
	}
}

func (m *BridgeManager) tick() {
	now := time.Now()
	m.mu.Lock()
	crashed := ""
	checkIdle := false
	var checkGen uint64
	checkPort := 0
	if m.state == BridgeStateReady && m.cmd != nil {
		if bridgeChannelClosed(m.exited) {
			crashed = m.exitErr
			if crashed == "" {
				crashed = "exited"
			}
			m.markStoppedLocked("bridge exited: " + crashed)
		} else if m.cfg.IdleTimeout >= 0 && m.inflight == 0 && now.Sub(m.lastActivity) >= m.cfg.IdleTimeout {
			checkIdle = true
			checkGen = m.generation
			checkPort = m.innerPort
		}
	}
	m.prunePendingLocked(now)
	m.mu.Unlock()
	if crashed != "" {
		m.cfg.Logf("bridge exited unexpectedly (%s)", crashed)
	}
	if !checkIdle {
		return
	}
	count, ok := m.bridgeSessionCount(checkPort, 2*time.Second)
	if !ok || count != 0 {
		return
	}
	m.mu.Lock()
	if m.state != BridgeStateReady || m.generation != checkGen || m.inflight != 0 ||
		m.cfg.IdleTimeout < 0 || time.Since(m.lastActivity) < m.cfg.IdleTimeout {
		m.mu.Unlock()
		return
	}
	m.state = BridgeStateStopping
	cmd, exited := m.cmd, m.exited
	idleFor := time.Since(m.lastActivity)
	m.cond.Broadcast()
	m.mu.Unlock()
	m.cfg.Logf("bridge idle for %.1fs with no sessions; stopping gen=%d pid=%d",
		idleFor.Seconds(), checkGen, bridgePID(cmd))
	m.terminateChild(cmd, exited, m.cfg.StopTimeout)
	m.mu.Lock()
	if m.generation == checkGen && m.state == BridgeStateStopping {
		m.cmd, m.exited, m.innerPort = nil, nil, 0
		m.state = BridgeStateStopped
		m.cond.Broadcast()
		m.cfg.Logf("bridge stopped gen=%d", checkGen)
	}
	m.mu.Unlock()
}

func (m *BridgeManager) prunePendingLocked(now time.Time) {
	for id, entry := range m.pending {
		if now.Sub(entry.created) > m.cfg.PendingTTL {
			delete(m.pending, id)
		}
	}
	if len(m.pending) <= bridgeMaxPending {
		return
	}
	oldest := make([]*bridgePendingFetch, 0, len(m.pending))
	for _, entry := range m.pending {
		oldest = append(oldest, entry)
	}
	// Drop the oldest entries until the cap holds.
	for len(oldest) > 0 && len(m.pending) > bridgeMaxPending {
		idx := 0
		for i := 1; i < len(oldest); i++ {
			if oldest[i].created.Before(oldest[idx].created) {
				idx = i
			}
		}
		delete(m.pending, oldest[idx].id)
		oldest = append(oldest[:idx], oldest[idx+1:]...)
	}
}

// -- HTTP contract ---------------------------------------------------------

func writeBridgeJSON(w http.ResponseWriter, status int, payload any) {
	data, err := json.Marshal(payload)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

func writeBridgeRelay(w http.ResponseWriter, status int, contentType string, data []byte) {
	if contentType == "" {
		contentType = "application/json; charset=utf-8"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

func readBridgeRequestBody(r *http.Request) ([]byte, string) {
	if r.ContentLength > bridgeMaxBodyBytes {
		return nil, bridgeTooLargeText
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, bridgeMaxBodyBytes+1))
	if err != nil {
		return nil, bridgeBadBodyText
	}
	if len(body) > bridgeMaxBodyBytes {
		return nil, bridgeTooLargeText
	}
	return body, ""
}

func (m *BridgeManager) forward(ctx context.Context, port int, method, requestURI string, body []byte) (int, string, []byte, error) {
	target := "http://127.0.0.1:" + strconv.Itoa(port) + requestURI
	var reader io.Reader
	if len(body) > 0 {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return 0, "", nil, err
	}
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return 0, "", nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, bridgeMaxResponseBytes))
	if err != nil {
		return 0, "", nil, err
	}
	return resp.StatusCode, resp.Header.Get("Content-Type"), data, nil
}

func (m *BridgeManager) beginPassive() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state != BridgeStateReady || !m.aliveLocked() {
		return 0
	}
	m.inflight++
	return m.innerPort
}

func (m *BridgeManager) endPassive() {
	m.mu.Lock()
	if m.inflight > 0 {
		m.inflight--
	}
	m.cond.Broadcast()
	m.mu.Unlock()
}

func (m *BridgeManager) proxyPassive(w http.ResponseWriter, r *http.Request, method, requestURI string, body []byte, fallback func()) {
	port := m.beginPassive()
	if port == 0 {
		fallback()
		return
	}
	defer m.endPassive()
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	status, contentType, data, err := m.forward(ctx, port, method, requestURI, body)
	if err != nil {
		fallback()
		return
	}
	writeBridgeRelay(w, status, contentType, data)
}

func bridgeRequestURI(r *http.Request) string {
	uri := r.URL.RequestURI()
	if uri == "" {
		return "/"
	}
	return uri
}

func (m *BridgeManager) handleHTTP(w http.ResponseWriter, r *http.Request) {
	if !isLoopbackRemote(r.RemoteAddr) {
		writeBridgeJSON(w, http.StatusForbidden, map[string]any{
			"detail": "人工验证内部接口仅供本机任务调用",
		})
		return
	}
	path := strings.TrimRight(r.URL.Path, "/")
	if path == "" {
		path = "/"
	}
	switch {
	case r.Method == http.MethodGet && path == "/health":
		m.handleHealth(w, r)
	case r.Method == http.MethodGet && path == "/internal/browser/sessions":
		m.proxyPassive(w, r, http.MethodGet, bridgeRequestURI(r), nil, func() {
			writeBridgeJSON(w, http.StatusOK, map[string]any{"sessions": []any{}})
		})
	case r.Method == http.MethodPost && path == "/internal/browser/fetch":
		m.handleFetch(w, r)
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/internal/browser/result/"):
		m.handleResult(w, r, path)
	case r.Method == http.MethodPost && path == "/internal/browser/scopes/close":
		m.handleScopeClose(w, r)
	case strings.HasPrefix(path, "/internal/browser/sessions/"):
		m.handleSessionAction(w, r, path)
	default:
		writeBridgeJSON(w, http.StatusNotFound, map[string]any{"detail": "not found"})
	}
}

func (m *BridgeManager) handleHealth(w http.ResponseWriter, _ *http.Request) {
	port := m.readyPort()
	sessions := 0
	running := false
	if port != 0 {
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		status, _, data, err := m.forward(ctx, port, http.MethodGet, "/health", nil)
		cancel()
		if err == nil && status == http.StatusOK {
			var parsed map[string]any
			if json.Unmarshal(data, &parsed) == nil {
				if code, _ := parsed["status"].(string); code == "ok" {
					if value, ok := parsed["sessions"].(float64); ok {
						sessions = int(value)
					}
					running = true
				}
			}
		}
	}
	writeBridgeJSON(w, http.StatusOK, map[string]any{
		"status":         "ok",
		"service":        BridgeServiceName,
		"sessions":       sessions,
		"lazy":           true,
		"bridge_running": running,
		"bridge_state":   m.State(),
	})
}

func (m *BridgeManager) handleFetch(w http.ResponseWriter, r *http.Request) {
	body, errText := readBridgeRequestBody(r)
	if errText != "" {
		writeBridgeJSON(w, http.StatusBadRequest, map[string]any{"detail": errText})
		return
	}
	// Warm path: a ready bridge answers /fetch in milliseconds, exactly like
	// the resident bridge (same synchronous job_id shape).
	if m.readyPort() != 0 && m.beginActive(time.Now().Add(time.Second)) {
		port := m.readyPort()
		var (
			status     int
			ctype      string
			data       []byte
			forwardErr error
		)
		if port != 0 {
			ctx, cancel := context.WithTimeout(r.Context(), m.cfg.ForwardTimeout)
			status, ctype, data, forwardErr = m.forward(ctx, port, http.MethodPost, bridgeRequestURI(r), body)
			cancel()
		}
		m.endActive(true)
		if forwardErr == nil && port != 0 {
			writeBridgeRelay(w, status, ctype, data)
			return
		}
	}
	// Cold path: validate JSON and hand off to the pending-fetch state machine
	// so the crawler POST (5 s budget) is never blocked by bridge startup.
	var decoded map[string]any
	if len(body) == 0 || json.Unmarshal(body, &decoded) != nil || decoded == nil {
		writeBridgeJSON(w, http.StatusBadRequest, map[string]any{"detail": bridgeBadBodyText})
		return
	}
	id := m.startPendingFetch(bridgeRequestURI(r), body)
	writeBridgeJSON(w, http.StatusOK, map[string]any{"job_id": id})
}

func (m *BridgeManager) startPendingFetch(requestURI string, body []byte) string {
	id := "pending-" + randomToken(12)
	entry := &bridgePendingFetch{
		id:      id,
		path:    requestURI,
		body:    append([]byte(nil), body...),
		state:   "starting",
		created: time.Now(),
	}
	m.mu.Lock()
	m.prunePendingLocked(time.Now())
	m.pending[id] = entry
	m.mu.Unlock()
	go m.pendingWorker(entry)
	return id
}

func (m *BridgeManager) pendingWorker(entry *bridgePendingFetch) {
	deadline := time.Now().Add(m.cfg.StartTimeout)
	if !m.beginActive(deadline) {
		errText := m.startErrorSnapshot()
		m.pendingFail(entry, errText, "browser_start")
		return
	}
	defer m.endActive(true)
	m.mu.Lock()
	cancelled := entry.cancelled
	m.mu.Unlock()
	if cancelled {
		return
	}
	port := m.readyPort()
	if port == 0 {
		m.pendingFail(entry, bridgeUnavailableText, "browser_start")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), m.cfg.ForwardTimeout)
	status, _, data, err := m.forward(ctx, port, http.MethodPost, entry.path, entry.body)
	cancel()
	if err != nil {
		m.pendingFail(entry, bridgeUnavailableText, "browser_start")
		return
	}
	var payload map[string]any
	_ = json.Unmarshal(data, &payload)
	if status != http.StatusOK {
		detail := ""
		if payload != nil {
			if text, ok := payload["detail"].(string); ok {
				detail = text
			}
		}
		if detail == "" {
			detail = bridgeUnavailableText
		}
		m.pendingFail(entry, detail, "browser_start")
		return
	}
	job, _ := payload["job_id"].(string)
	if job == "" {
		m.pendingFail(entry, bridgeNoJobText, "browser_start")
		return
	}
	m.mu.Lock()
	entry.realJob = job
	rawBody := entry.body
	entry.body = nil
	if entry.cancelled {
		entry.state = "error"
		if entry.errText == "" {
			entry.errText = bridgeTokenInvalidText
		}
		entry.errCode = "scope_closed"
		m.mu.Unlock()
		// A scope close raced with this forward: the fetch reached the bridge
		// before the cancel flag was observed, so the session it just created
		// must be closed now instead of waiting for the 30s reaper or the
		// session's own budget deadline.
		if rawBody != nil {
			m.closeAfterCancelledFetch(port, rawBody)
		}
		return
	}
	entry.state = "ready"
	m.mu.Unlock()
}

// closeAfterCancelledFetch forwards a best-effort scopes/close to the bridge
// for a fetch that was cancelled while in flight. The Go scope already dropped
// its token, so the bridge's token probe closes the matching Python scope even
// when the close body carries no scope name.
func (m *BridgeManager) closeAfterCancelledFetch(port int, body []byte) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _, _, err := m.forward(ctx, port, http.MethodPost, "/internal/browser/scopes/close", body)
	if err != nil {
		m.cfg.Logf("bridge scope close after cancelled fetch failed: %v", err)
	}
}

func (m *BridgeManager) pendingFail(entry *bridgePendingFetch, errText, errCode string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if entry.state == "ready" {
		return
	}
	if errText == "" {
		errText = bridgeUnavailableText
	}
	entry.state = "error"
	entry.errText = errText
	entry.errCode = errCode
	entry.body = nil
}

// fetchBodyScope extracts the optional scope name a caller passed with a
// fetch (discovery verification sends it; worker fetches only carry the token).
func fetchBodyScope(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	var payload struct {
		Scope string `json:"scope"`
	}
	if json.Unmarshal(body, &payload) != nil {
		return ""
	}
	return strings.TrimSpace(payload.Scope)
}

// pendingCancelStarting marks cold-start pending fetches that belong to the
// scope being closed as cancelled before they ever reach the bridge. Entries
// that carry a different explicit scope belong to another live session and are
// left untouched (a concurrent scope close must never kill a newer session);
// token-only entries keep the legacy conservative cancel because the bridge
// cannot attribute their token to a scope before forwarding them, and the
// bridge's Go-token probe closes them immediately afterwards in any case.
func (m *BridgeManager) pendingCancelStarting(scope string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, entry := range m.pending {
		if entry.state != "starting" {
			continue
		}
		fetchScope := fetchBodyScope(entry.body)
		if scope != "" && fetchScope != "" && fetchScope != scope {
			continue
		}
		entry.cancelled = true
		entry.state = "error"
		entry.errText = bridgeTokenInvalidText
		entry.errCode = "scope_closed"
		entry.body = nil
	}
}

func (m *BridgeManager) handleResult(w http.ResponseWriter, r *http.Request, path string) {
	rawID := strings.TrimPrefix(path, "/internal/browser/result/")
	id, err := url.PathUnescape(rawID)
	if err != nil {
		id = rawID
	}
	m.mu.Lock()
	entry := m.pending[id]
	m.mu.Unlock()
	if entry != nil {
		m.pendingResult(w, r, entry)
		return
	}
	m.proxyPassive(w, r, http.MethodGet, bridgeRequestURI(r), nil, func() {
		writeBridgeJSON(w, http.StatusNotFound, map[string]any{"detail": bridgeResultMissingTxt})
	})
}

func (m *BridgeManager) pendingResult(w http.ResponseWriter, r *http.Request, entry *bridgePendingFetch) {
	m.mu.Lock()
	state, realJob, errText, errCode := entry.state, entry.realJob, entry.errText, entry.errCode
	m.mu.Unlock()
	switch state {
	case "starting":
		writeBridgeJSON(w, http.StatusOK, map[string]any{"state": "pending"})
		return
	case "error":
		writeBridgeJSON(w, http.StatusOK, map[string]any{
			"state":      "error",
			"error":      errText,
			"error_code": errCode,
		})
		return
	}
	target := "/internal/browser/result/" + url.PathEscape(realJob)
	if query := r.URL.RawQuery; query != "" {
		target += "?" + query
	}
	m.proxyPassive(w, r, http.MethodGet, target, nil, func() {
		writeBridgeJSON(w, http.StatusNotFound, map[string]any{"detail": bridgeResultMissingTxt})
	})
}

// waitReadyForClose reserves the bridge for one scope-close request. While the
// child is still starting because an in-flight fetch spawned it, the close
// waits (bounded) for that start generation instead of being dropped by
// proxyPassive; when the bridge is stopped no session can exist and the close
// is a local no-op (it never spawns a bridge just to close).
func (m *BridgeManager) waitReadyForClose(deadline time.Time) (int, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for {
		if m.closing {
			return 0, false
		}
		if m.state == BridgeStateReady {
			if !m.aliveLocked() {
				m.markStoppedLocked("人工验证浏览器桥已退出")
				return 0, false
			}
			m.inflight++
			m.lastActivity = time.Now()
			m.cond.Broadcast()
			return m.innerPort, true
		}
		if m.state == BridgeStateStopped || !time.Now().Before(deadline) {
			return 0, false
		}
		// starting or stopping: wait for the next state transition.
		m.waitLocked(deadline)
	}
}

func (m *BridgeManager) handleScopeClose(w http.ResponseWriter, r *http.Request) {
	body, errText := readBridgeRequestBody(r)
	if errText != "" {
		writeBridgeJSON(w, http.StatusBadRequest, map[string]any{"detail": errText})
		return
	}
	m.pendingCancelStarting(fetchBodyScope(body))
	deadline := time.Now().Add(m.cfg.StartTimeout + 2*time.Second)
	port, ok := m.waitReadyForClose(deadline)
	if !ok {
		writeBridgeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	defer m.endActive(true)
	ctx, cancel := context.WithTimeout(r.Context(), m.cfg.ForwardTimeout)
	defer cancel()
	status, contentType, data, err := m.forward(ctx, port, http.MethodPost, bridgeRequestURI(r), body)
	if err != nil {
		// The close may still have run in the bridge; report the frozen ok
		// shape rather than failing the caller's scope teardown.
		writeBridgeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	writeBridgeRelay(w, status, contentType, data)
}

func (m *BridgeManager) handleSessionAction(w http.ResponseWriter, r *http.Request, path string) {
	rest := strings.TrimPrefix(path, "/internal/browser/sessions/")
	action := ""
	if strings.HasSuffix(rest, "/refresh") {
		action, rest = "refresh", strings.TrimSuffix(rest, "/refresh")
	} else if strings.HasSuffix(rest, "/extend") {
		action, rest = "extend", strings.TrimSuffix(rest, "/extend")
	}
	body, errText := readBridgeRequestBody(r)
	if errText != "" {
		writeBridgeJSON(w, http.StatusBadRequest, map[string]any{"detail": errText})
		return
	}
	if action != "" && r.Method == http.MethodPost && rest != "" {
		m.proxyPassive(w, r, http.MethodPost, bridgeRequestURI(r), body, func() {
			writeBridgeRelay(w, http.StatusOK, "application/json; charset=utf-8", []byte("null"))
		})
		return
	}
	if r.Method == http.MethodDelete && action == "" && rest != "" {
		m.proxyPassive(w, r, http.MethodDelete, bridgeRequestURI(r), body, func() {
			writeBridgeJSON(w, http.StatusOK, map[string]any{"ok": false})
		})
		return
	}
	writeBridgeJSON(w, http.StatusNotFound, map[string]any{"detail": "not found"})
}
