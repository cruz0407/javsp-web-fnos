package browser

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"javsp-go/internal/contracts"
	"javsp-go/internal/sidecar"
)

// DesktopRevoker is the noVNC revoke seam satisfied by *sidecar.DesktopHub:
// when a session ends/cancels/scope-closes, its desktop viewer is closed.
type DesktopRevoker interface {
	Revoke(sessionID string)
}

// Config wires the Manager. Zero values keep the Python-parity defaults; the
// frozen budget constants are reused from sidecar, never redefined here.
type Config struct {
	Port   int    // loopback port for the env pair (JAVSP_WEB_PORT, default 8090)
	Scheme string // http|https for the env pair (default http)

	// Driver launches real sessions (default rod). DriverFactory overrides it
	// entirely (tests inject fakes).
	Driver        Driver
	DriverFactory func(proxy string) (Session, error)

	// Lease is the single-desktop mutual exclusion (default: xdesktop socket
	// when present, else in-process). Hub receives Revoke(sessionID) when a
	// session ends so the noVNC viewer is closed (sidecar.DesktopHub parity).
	Lease DesktopLease
	Hub   DesktopRevoker

	// Scopes optionally attaches the sidecar token registry: when set, tokens
	// issued by sidecar.ScopeManager are accepted and Start does NOT repeat
	// the BeginJob budget/attempt accounting (study §4.4). Without it the
	// Manager is self-contained (RegisterScope issues its own tokens).
	Scopes *sidecar.ScopeManager

	ChromiumPath string // default JAVSP_GOOGLE_CHROMIUM or PATH probe
	ProfileRoot  string // temp user-data-dir root (default os.TempDir)
	Stealth      *bool  // default JAVSP_BROWSER_STEALTH semantics (on)

	// ContentGate overrides JAVSP_BROWSER_CONTENT_GATE (default on): the
	// acceptance-gate-2 check that a page_problem-clean document has
	// materialized body content before it is returned as done (head-only
	// skeletons keep re-reading until content or the session deadline).
	ContentGate *bool

	NowMono func() float64 // monotonic seconds (tests inject)
	NowWall func() float64 // wall seconds (tests inject)
}

type scopeRecord struct {
	scope         string
	deadline      *float64 // monotonic; nil until first start
	expires       float64  // monotonic (24h)
	manualTimeout int
	attempts      int
	maxAttempts   int
	external      bool // shadow of a sidecar.ScopeManager token
}

type job struct {
	scope     string
	token     string
	state     string // pending|done|error
	result    map[string]any
	err       string
	errorCode string
	expires   float64 // monotonic
}

type ownerKey struct {
	token     string
	scope     string
	host      string
	proxy     string
	cookieKey string
}

type session struct {
	id               string
	scope            string
	token            string
	host             string
	status           string
	phase            string
	expiresAt        float64 // wall
	stageStartedAt   float64 // wall
	phaseDeadline    float64 // wall
	totalDeadline    float64 // wall
	terminalReason   string
	terminalAt       float64 // wall
	jobID            string
	deadlineMono     float64
	watchEpoch       int
	extendedSeconds  float64
	cancel           chan struct{}
	cancelReason     string
	refresh          chan struct{}
	terminalWritten  bool
	suppressTerminal bool
}

// Manager ports browser_manager.BrowserManager: one visible task-scoped
// browser, shared desktop lease, bounded terminal records and idle reuse. It
// implements sidecar.BrowserBackend.
type Manager struct {
	cfg       Config
	mu        sync.Mutex
	scopes    map[string]*scopeRecord
	jobs      map[string]*job
	sessions  map[string]*session
	terminals map[string]map[string]any

	driver         Session
	owner          *ownerKey
	lease          DesktopLease // currently held desktop lease
	defaultLease   DesktopLease
	idleTimer      *time.Timer
	desktopSession string
	operation      chan struct{}

	factory   func(proxy string) (Session, error)
	nowMono   func() float64
	nowWall   func() float64
	hub       DesktopRevoker
	scopesRef *sidecar.ScopeManager
}

var monoBase = time.Now()

func defaultNowMono() float64 { return float64(time.Since(monoBase)) / 1e9 }
func defaultNowWall() float64 { return float64(time.Now().UnixNano()) / 1e9 }

// New builds the Manager. It never launches a browser by itself.
func New(cfg Config) *Manager {
	if cfg.Port <= 0 {
		cfg.Port = 8090
		if p, err := strconv.Atoi(os.Getenv("JAVSP_WEB_PORT")); err == nil && p > 0 {
			cfg.Port = p
		}
	}
	if cfg.Scheme != "http" && cfg.Scheme != "https" {
		cfg.Scheme = "http"
	}
	m := &Manager{
		cfg:          cfg,
		scopes:       map[string]*scopeRecord{},
		jobs:         map[string]*job{},
		sessions:     map[string]*session{},
		terminals:    map[string]map[string]any{},
		operation:    make(chan struct{}, 1),
		defaultLease: cfg.Lease,
		hub:          cfg.Hub,
		scopesRef:    cfg.Scopes,
		nowMono:      cfg.NowMono,
		nowWall:      cfg.NowWall,
	}
	if m.defaultLease == nil {
		m.defaultLease = DefaultDesktopLease()
	}
	if m.nowMono == nil {
		m.nowMono = defaultNowMono
	}
	if m.nowWall == nil {
		m.nowWall = defaultNowWall
	}
	if cfg.DriverFactory != nil {
		m.factory = cfg.DriverFactory
	} else {
		m.factory = m.defaultFactory()
	}
	return m
}

// AttachScopes binds the sidecar token registry after construction. wire
// builds the ScopeManager with the Manager as its backend, then attaches it
// back so Start accepts sidecar tokens without repeating BeginJob's
// budget/attempt accounting (study §4.4; P3c wiring).
func (m *Manager) AttachScopes(scopes *sidecar.ScopeManager) {
	m.mu.Lock()
	m.scopesRef = scopes
	m.cfg.Scopes = scopes
	m.mu.Unlock()
}

func randomToken(nbytes int) string {
	buf := make([]byte, nbytes)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("fallback-%d", time.Now().UnixNano())
	}
	return base64.RawURLEncoding.EncodeToString(buf)
}

// stealthEnabled mirrors browser_stealth.enabled: on unless 0/false/off/no.
func stealthEnabled(cfg Config) bool {
	if cfg.Stealth != nil {
		return *cfg.Stealth
	}
	value := strings.ToLower(strings.TrimSpace(os.Getenv("JAVSP_BROWSER_STEALTH")))
	switch value {
	case "0", "false", "off", "no":
		return false
	}
	return true
}

// defaultFactory ports create_driver: the container Chromium/noVNC env is
// required, the binary comes from JAVSP_GOOGLE_CHROMIUM or PATH, and each
// launch gets a fresh temp profile removed on Close.
func (m *Manager) defaultFactory() func(string) (Session, error) {
	return func(proxy string) (Session, error) {
		if os.Getenv("JAVSP_GOOGLE_BROWSER_VNC") != "1" {
			return nil, errors.New(errNeedVNC)
		}
		binary := m.cfg.ChromiumPath
		if binary == "" {
			binary = strings.TrimSpace(os.Getenv("JAVSP_GOOGLE_CHROMIUM"))
		}
		if binary == "" {
			for _, name := range []string{"chromium", "chromium-browser"} {
				if path, err := execLookPath(name); err == nil {
					binary = path
					break
				}
			}
		}
		if binary == "" {
			return nil, errors.New(errNoComponents)
		}
		profileDir, err := os.MkdirTemp(m.cfg.ProfileRoot, "javsp-browser-")
		if err != nil {
			return nil, errors.New(errBrowserGeneric)
		}
		driver := m.cfg.Driver
		if driver == nil {
			driver = NewRodDriver()
		}
		sess, err := driver.Launch(context.Background(), LaunchConfig{
			Binary:      binary,
			Proxy:       proxy,
			ProfileDir:  profileDir,
			ProfileRoot: m.cfg.ProfileRoot,
			WindowSize:  [2]int{1440, 900},
			Locale:     "zh-CN",
			Stealth:    stealthEnabled(m.cfg),
		})
		if err != nil {
			_ = os.RemoveAll(profileDir)
			return nil, err
		}
		return sess, nil
	}
}

// RegisterScope ports BrowserManager.register_scope: close any previous scope
// with the same name, issue a 24h token, clamp manual_timeout to 30..300 and
// return the frozen env pair. (When attached to sidecar.ScopeManager, tokens
// come from there instead; this is the self-contained path.)
func (m *Manager) RegisterScope(scope string, manualTimeout int) map[string]string {
	if manualTimeout == 0 {
		manualTimeout = 180
	}
	if manualTimeout < 30 {
		manualTimeout = 30
	}
	if manualTimeout > 300 {
		manualTimeout = 300
	}
	_ = m.CloseScope(context.Background(), scope)
	token := randomToken(32)
	m.mu.Lock()
	m.scopes[token] = &scopeRecord{
		scope: scope, deadline: nil, expires: m.nowMono() + sidecar.BrowserTokenTTLSeconds,
		manualTimeout: manualTimeout, attempts: 0, maxAttempts: sidecar.BrowserMaxAttempts,
	}
	m.mu.Unlock()
	return map[string]string{
		contracts.EnvManualBrowserTok: token,
		contracts.EnvManualBrowserURL: fmt.Sprintf("%s://127.0.0.1:%d/api/manual-browser/internal/fetch", m.cfg.Scheme, m.cfg.Port),
	}
}

// resolveScope mirrors _scope: a live local token, or (when attached) a live
// sidecar.ScopeManager token shadowed locally so Extend/fallback grants have
// a record to update. The shadow never repeats BeginJob's budget math.
func (m *Manager) resolveScope(token string) (string, *scopeRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if rec := m.scopes[token]; rec != nil && rec.expires >= m.nowMono() {
		return rec.scope, rec, nil
	}
	if m.scopesRef != nil {
		if scope, err := m.scopesRef.ValidateToken(token); err == nil {
			rec := m.scopes[token]
			if rec == nil {
				rec = &scopeRecord{scope: scope, expires: math.Inf(1), manualTimeout: 180, maxAttempts: sidecar.BrowserMaxAttempts, external: true}
				m.scopes[token] = rec
			}
			return rec.scope, rec, nil
		}
	}
	return "", nil, errors.New(errTokenInvalid)
}

// Start ports BrowserManager.start: budget accounting (self-contained mode),
// job registration and an async fetch. The returned job id is polled through
// Result. The RPC context does not bound the session: cancellation flows
// through Cancel/CloseScope/deadlines exactly like the Python thread.
func (m *Manager) Start(ctx context.Context, token, targetURL string, timeout float64, cookies map[string]any, proxy string) (string, error) {
	scope, rec, err := m.resolveScope(token)
	if err != nil {
		return "", err
	}
	jobID := randomToken(18)
	m.mu.Lock()
	now := m.nowMono()
	for id, j := range m.jobs {
		_, live := m.scopes[j.token]
		if j.expires <= now || !live {
			delete(m.jobs, id)
		}
	}
	if len(m.jobs) >= sidecar.BrowserMaxJobs {
		m.mu.Unlock()
		return "", errors.New(errTooManyJobs)
	}
	if !rec.external {
		if rec.attempts >= rec.maxAttempts {
			m.mu.Unlock()
			return "", errors.New(errAttemptsUsed)
		}
		if rec.deadline == nil {
			deadline := now + 2*(float64(rec.manualTimeout)+5)
			rec.deadline = &deadline
		}
		remaining := *rec.deadline - now
		if remaining < 2 {
			m.mu.Unlock()
			return "", errors.New(errBudgetSpent)
		}
		rec.attempts++
		timeout = math.Min(timeout, float64(rec.manualTimeout))
		timeout = math.Min(timeout, remaining-1)
	}
	m.jobs[jobID] = &job{
		scope: scope, token: token, state: "pending",
		expires: math.Min(rec.expires, now+timeout+15),
	}
	external := rec.external
	m.mu.Unlock()
	go m.runJob(jobID, token, scope, targetURL, timeout, cookies, proxy, external)
	return jobID, nil
}

// runJob ports the start() worker thread: fetch, then the frozen result shape
// and the success attempt refund (self-contained mode only; attached mode
// leaves attempts to sidecar.ScopeManager.Succeeded).
func (m *Manager) runJob(jobID, token, scope, targetURL string, timeout float64, cookies map[string]any, proxy string, external bool) {
	var state, errMsg, errorCode string
	var result map[string]any
	resp, err := m.fetch(token, targetURL, timeout, cookies, proxy, jobID)
	switch {
	case err == nil:
		state, result = "done", resp
		if !external {
			m.mu.Lock()
			if rec := m.scopes[token]; rec != nil && rec.scope == scope && rec.attempts > 0 {
				rec.attempts--
			}
			m.mu.Unlock()
		}
	default:
		state = "error"
		if stopErr, ok := err.(*sessionStop); ok {
			errMsg, errorCode = stopErr.message, stopErr.reason
		} else {
			errMsg, errorCode = err.Error(), valueErrorCode(err.Error())
		}
	}
	m.mu.Lock()
	if j := m.jobs[jobID]; j != nil {
		j.state, j.result, j.err, j.errorCode = state, result, errMsg, errorCode
	}
	m.mu.Unlock()
}

// Result ports BrowserManager.result: token validation, job ownership/expiry
// and the {state, result?, error?, error_code?} payload.
func (m *Manager) Result(ctx context.Context, token, jobID string) (sidecar.JobState, error) {
	if _, _, err := m.resolveScope(token); err != nil {
		return sidecar.JobState{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.jobs[jobID]
	if j == nil || j.token != token || j.expires <= m.nowMono() {
		if j != nil && j.token == token {
			delete(m.jobs, jobID)
		}
		return sidecar.JobState{}, errors.New(errJobMissing)
	}
	return sidecar.JobState{State: j.state, Result: j.result, Error: j.err, ErrorCode: j.errorCode}, nil
}

var knownPhases = map[string]bool{
	"queued": true, "starting": true, "opening": true, "waiting": true,
	"verifying": true, "ready": true, "ended": true, "failed": true,
}

func phaseFromStatus(status string) string {
	switch status {
	case "waiting", "opening", "queued":
		return status
	}
	return "queued"
}

func cancelled(s *session) bool {
	select {
	case <-s.cancel:
		return true
	default:
		return false
	}
}

func closeCancel(s *session) {
	select {
	case <-s.cancel:
	default:
		close(s.cancel)
	}
}

func waitCancel(s *session, d time.Duration) bool {
	select {
	case <-s.cancel:
		return true
	case <-time.After(d):
		return false
	}
}

// sessionLiveLocked mirrors _session_live_locked.
func (m *Manager) sessionLiveLocked(s *session) bool {
	rec := m.scopes[s.token]
	if rec == nil || rec.expires <= m.nowMono() {
		return false
	}
	if rec.external {
		if m.scopesRef == nil {
			return false
		}
		if _, err := m.scopesRef.ValidateToken(s.token); err != nil {
			return false
		}
	}
	if rec.deadline != nil && m.nowMono() >= *rec.deadline {
		return false
	}
	if s.expiresAt <= 0 || s.expiresAt <= m.nowWall() {
		return false
	}
	return true
}

// viewableLocked mirrors _viewable_locked: the session owns the desktop and
// its window can be watched while opening/waiting/verifying.
func (m *Manager) viewableLocked(s *session) bool {
	return (s.phase == "opening" || s.phase == "waiting" || s.phase == "verifying") &&
		m.desktopSession == s.id && m.sessions[s.id] == s && !cancelled(s) && m.sessionLiveLocked(s)
}

// publicLocked mirrors _public_locked (_PUBLIC_FIELDS exactly).
func (m *Manager) publicLocked(s *session) map[string]any {
	status := s.status
	if status == "" {
		status = "queued"
	}
	phase := s.phase
	if !knownPhases[phase] {
		phase = phaseFromStatus(status)
	}
	total := s.totalDeadline
	if total == 0 {
		total = s.expiresAt
	}
	stage := s.stageStartedAt
	if stage == 0 {
		stage = total
	}
	phaseDeadline := s.phaseDeadline
	if phaseDeadline == 0 {
		phaseDeadline = total
	}
	return map[string]any{
		"id":                s.id,
		"scope":             s.scope,
		"host":              s.host,
		"status":            status,
		"expires_at":        s.expiresAt,
		"phase":             phase,
		"viewable":          m.viewableLocked(s),
		"needs_interaction": s.phase == "waiting" && !cancelled(s) && m.sessionLiveLocked(s),
		"stage_started_at":  stage,
		"phase_deadline":    phaseDeadline,
		"total_deadline":    total,
		"terminal_reason":   s.terminalReason,
		"terminal_at":       s.terminalAt,
	}
}

// pruneTerminalsLocked mirrors _prune_terminals_locked (60s wall TTL, 64 cap).
func (m *Manager) pruneTerminalsLocked() {
	now := m.nowWall()
	for id, record := range m.terminals {
		at, _ := record["terminal_at"].(float64)
		if now-at > sidecar.TerminalTTLSeconds {
			delete(m.terminals, id)
		}
	}
	if len(m.terminals) > sidecar.TerminalLimit {
		ids := make([]string, 0, len(m.terminals))
		for id := range m.terminals {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool {
			a, _ := m.terminals[ids[i]]["terminal_at"].(float64)
			b, _ := m.terminals[ids[j]]["terminal_at"].(float64)
			if a == b {
				return ids[i] < ids[j]
			}
			return a < b
		})
		for _, id := range ids[:len(m.terminals)-sidecar.TerminalLimit] {
			delete(m.terminals, id)
		}
	}
}

// terminateLocked mirrors _terminate_locked: bounded redacted terminal record
// so the UI never has to guess why a row disappeared.
func (m *Manager) terminateLocked(s *session, reason string) bool {
	if s.terminalWritten {
		return false
	}
	s.terminalWritten = true
	phase := "failed"
	if endedReasons[reason] {
		phase = "ended"
	}
	if s.suppressTerminal {
		if m.sessions[s.id] == s {
			delete(m.sessions, s.id)
		}
		s.phase, s.status = phase, phase
		s.terminalReason, s.terminalAt = "", 0
		return false
	}
	now := m.nowWall()
	total := s.totalDeadline
	if total == 0 {
		total = s.expiresAt
	}
	if total == 0 {
		total = now
	}
	expires := s.expiresAt
	if expires == 0 {
		expires = total
	}
	stage := s.stageStartedAt
	if stage == 0 {
		stage = total
	}
	m.terminals[s.id] = map[string]any{
		"id": s.id, "scope": s.scope, "host": s.host,
		"status": phase, "expires_at": expires, "phase": phase,
		"viewable": false, "needs_interaction": false,
		"stage_started_at": stage, "phase_deadline": total, "total_deadline": total,
		"terminal_reason": reason, "terminal_at": now,
	}
	m.pruneTerminalsLocked()
	if m.sessions[s.id] == s {
		delete(m.sessions, s.id)
	}
	s.phase, s.status = phase, phase
	s.terminalReason, s.terminalAt = reason, now
	return true
}

// Status ports BrowserManager.status: live rows plus bounded terminal records.
func (m *Manager) Status(ctx context.Context) ([]map[string]any, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneTerminalsLocked()
	ids := make([]string, 0, len(m.sessions))
	for id, s := range m.sessions {
		if !cancelled(s) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	rows := make([]map[string]any, 0, len(ids)+len(m.terminals))
	for _, id := range ids {
		rows = append(rows, m.publicLocked(m.sessions[id]))
	}
	terminalIDs := make([]string, 0, len(m.terminals))
	for id := range m.terminals {
		terminalIDs = append(terminalIDs, id)
	}
	sort.Slice(terminalIDs, func(i, j int) bool {
		a, _ := m.terminals[terminalIDs[i]]["terminal_at"].(float64)
		b, _ := m.terminals[terminalIDs[j]]["terminal_at"].(float64)
		if a == b {
			return terminalIDs[i] < terminalIDs[j]
		}
		return a < b
	})
	for _, id := range terminalIDs {
		record := make(map[string]any, len(m.terminals[id]))
		for k, v := range m.terminals[id] {
			record[k] = v
		}
		rows = append(rows, record)
	}
	return rows, nil
}

// BrowserActive ports browser_active: the session owns a viewable desktop.
func (m *Manager) BrowserActive(ctx context.Context, sessionID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.sessions[sessionID]
	return s != nil && m.viewableLocked(s)
}

// controlItemLocked mirrors _control_item_locked: an active, live session
// that accepts explicit operator controls.
func (m *Manager) controlItemLocked(sessionID string) *session {
	s := m.sessions[sessionID]
	if s == nil || s.terminalWritten || cancelled(s) {
		return nil
	}
	if !m.sessionLiveLocked(s) {
		return nil
	}
	phase := s.phase
	if phase == "" {
		phase = phaseFromStatus(s.status)
	}
	if phase != "opening" && phase != "waiting" && phase != "verifying" {
		return nil
	}
	return s
}

// Cancel ports BrowserManager.cancel.
func (m *Manager) Cancel(ctx context.Context, sessionID string) (bool, error) {
	m.mu.Lock()
	s := m.sessions[sessionID]
	if s == nil {
		m.mu.Unlock()
		return false, nil
	}
	if s.cancelReason == "" {
		s.cancelReason = "cancelled"
	}
	closeCancel(s)
	m.terminateLocked(s, s.cancelReason)
	owner := m.desktopSession == sessionID
	m.mu.Unlock()
	m.revoke(sessionID)
	if owner {
		m.closeDriverIfSession(sessionID)
	}
	return true, nil
}

// Refresh ports BrowserManager.refresh: ask the active session to reload and
// restart progress timing. nil session = not controllable (404 upstream).
func (m *Manager) Refresh(ctx context.Context, sessionID string) (map[string]any, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.controlItemLocked(sessionID)
	if s == nil {
		return nil, nil
	}
	select {
	case s.refresh <- struct{}{}:
	default:
	}
	return m.publicLocked(s), nil
}

// Extend ports BrowserManager.extend: one bounded 120s step, 240s total cap,
// session/scope/job deadlines grow together and the watch epoch restarts.
func (m *Manager) Extend(ctx context.Context, sessionID string) (map[string]any, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.controlItemLocked(sessionID)
	if s == nil {
		return nil, nil
	}
	extra := s.extendedSeconds
	remainingExtra := sidecar.SessionExtensionLimit - extra
	if remainingExtra <= 0 {
		return nil, errors.New(errExtendLimit)
	}
	grant := math.Min(sidecar.SessionExtensionSeconds, remainingExtra)
	s.expiresAt += grant
	s.totalDeadline += grant
	s.phaseDeadline = s.totalDeadline
	s.deadlineMono += grant
	s.extendedSeconds = extra + grant
	s.watchEpoch++
	if rec := m.scopes[s.token]; rec != nil && rec.deadline != nil {
		*rec.deadline += grant
	}
	if j := m.jobs[s.jobID]; j != nil && j.scope == s.scope {
		j.expires += grant
	}
	return m.publicLocked(s), nil
}

// CloseScope ports BrowserManager.close_scope: tokens drop, sessions end with
// scope_closed, the owned driver closes and desktop viewers are revoked.
func (m *Manager) CloseScope(ctx context.Context, scope string) error {
	m.mu.Lock()
	tokens := map[string]bool{}
	for token, rec := range m.scopes {
		if rec.scope == scope {
			tokens[token] = true
			delete(m.scopes, token)
		}
	}
	var affected []string
	for _, s := range m.sessions {
		if s.scope == scope {
			if s.cancelReason == "" {
				s.cancelReason = "scope_closed"
			}
			closeCancel(s)
			m.terminateLocked(s, s.cancelReason)
			affected = append(affected, s.id)
		}
	}
	for id, j := range m.jobs {
		if j.scope == scope {
			delete(m.jobs, id)
		}
	}
	ownerScope := m.owner != nil && (tokens[m.owner.token] || m.owner.scope == scope)
	ownsDesktop := ownerScope
	for _, id := range affected {
		if m.desktopSession == id {
			ownsDesktop = true
		}
	}
	m.mu.Unlock()
	for _, id := range affected {
		m.revoke(id)
	}
	if ownsDesktop {
		m.closeDriver()
	}
	return nil
}

// Shutdown ports BrowserManager.shutdown: everything drops without terminal
// records, the desktop is revoked and the driver closed.
func (m *Manager) Shutdown() {
	m.mu.Lock()
	m.scopes = map[string]*scopeRecord{}
	for _, s := range m.sessions {
		closeCancel(s)
		s.suppressTerminal = true
	}
	m.sessions = map[string]*session{}
	m.jobs = map[string]*job{}
	m.terminals = map[string]map[string]any{}
	m.mu.Unlock()
	m.revoke("")
	m.closeDriver()
}

func (m *Manager) revoke(sessionID string) {
	if m.hub != nil {
		m.hub.Revoke(sessionID)
	}
}

// closeDriver ports _close_driver: cancel idle reuse, quit the browser, then
// release the desktop lease.
func (m *Manager) closeDriver() {
	m.mu.Lock()
	if m.idleTimer != nil {
		m.idleTimer.Stop()
		m.idleTimer = nil
	}
	driver := m.driver
	m.driver = nil
	m.owner = nil
	lease := m.lease
	m.lease = nil
	m.desktopSession = ""
	m.mu.Unlock()
	if driver != nil {
		_ = driver.Close()
	}
	if lease != nil {
		_ = lease.Release()
	}
}

func (m *Manager) closeDriverIfSession(sessionID string) {
	m.mu.Lock()
	owned := m.desktopSession == sessionID
	m.mu.Unlock()
	if owned {
		m.closeDriver()
	}
}

// scheduleIdleLocked ports _schedule_idle: reuse window capped by the scope
// budget; true means the driver must close immediately. Caller holds mu.
func (m *Manager) scheduleIdleLocked(token string) bool {
	if m.idleTimer != nil {
		m.idleTimer.Stop()
		m.idleTimer = nil
	}
	if m.driver == nil {
		return false
	}
	delay := idleReuseSeconds
	if rec := m.scopes[token]; rec != nil && rec.deadline != nil {
		delay = math.Min(delay, math.Max(0, *rec.deadline-m.nowMono()))
	}
	if delay <= 0 {
		return true
	}
	m.idleTimer = time.AfterFunc(time.Duration(delay*float64(time.Second)), m.expireIdle)
	return false
}

// expireIdle ports _expire_idle: close only when the operation lock is free,
// else retry shortly (never interrupt a running session).
func (m *Manager) expireIdle() {
	select {
	case m.operation <- struct{}{}:
		m.closeDriver()
		<-m.operation
		return
	default:
	}
	m.mu.Lock()
	if m.driver != nil && m.idleTimer != nil {
		m.idleTimer = time.AfterFunc(50*time.Millisecond, m.expireIdle)
	}
	m.mu.Unlock()
}

// sessionLiveProbe reports whether the session can run live DOM probes.
// Fake drivers without script execution implement LiveProbe() bool = false to
// keep the conservative markup-only path (Python hasattr(execute_script)).
func sessionLiveProbe(s Session) bool {
	if p, ok := s.(interface{ LiveProbe() bool }); ok {
		return p.LiveProbe()
	}
	return true
}

var _ sidecar.BrowserBackend = (*Manager)(nil)
