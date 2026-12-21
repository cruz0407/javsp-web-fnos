package sidecar

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"javsp-go/internal/contracts"
	"javsp-go/internal/contracts/pyjson"
)

// Manual browser budget constants frozen from browser_manager.py / flaresolverr.py
// (plan §7.4, inventory §6.4/§7, risk #10). Go only passes these through; the
// browser session itself remains Python so _PageWatch/UC semantics are intact.
const (
	ChallengeNoProgressWindow = 150.0
	EmptyStallAfter           = 6.0
	ReadFailureGrace          = 4.0
	SessionExtensionSeconds   = 120.0
	SessionExtensionLimit     = 240.0
	ManualFallbackSeconds     = 120.0
	ManualFallbackMinBudget   = 30.0
	RankingVerificationTTL    = 300
	BrowserMaxJobs            = 32
	BrowserMaxAttempts        = 2
	BrowserTokenTTLSeconds    = 24 * 60 * 60
	TerminalTTLSeconds        = 60.0
	TerminalLimit             = 64
	BrowserProfileErrorText   = "人工验证任务令牌已失效"
)

// ManualBudget returns the crawler network budget extension granted when a
// manual browser session is enabled: base + 2*(manual_browser_timeout+5).
// (vendor javsp/flaresolverr.py:manual_budget)
func ManualBudget(base float64, network map[string]any) float64 {
	if enabled, ok := network["manual_browser_enabled"].(bool); ok && enabled {
		return base + 2*(ManualBrowserTimeout(network)+5)
	}
	return base
}

// ManualBrowserTimeout reads network.manual_browser_timeout (default 180).
func ManualBrowserTimeout(network map[string]any) float64 {
	if v, ok := network["manual_browser_timeout"]; ok {
		switch n := v.(type) {
		case float64:
			return n
		case int:
			return float64(n)
		case int64:
			return float64(n)
		}
	}
	return 180
}

// FlareSolverrRequestTimeout mirrors the vendor solve() timeout computation:
// seconds = min(limit, remaining-2), limit = max(5, min(60, timeout)), service
// call timeout = seconds + SERVICE_OVERHEAD_SECONDS(15). FlareSolverr budget
// upstream is 2*(timeout+15) (risk #10).
func FlareSolverrSeconds(timeoutSeconds int, remaining float64) int {
	limit := timeoutSeconds
	if limit < 5 {
		limit = 5
	}
	if limit > 60 {
		limit = 60
	}
	seconds := int(math.Min(float64(limit), remaining-2))
	return seconds
}

// FlareSolverrBudget mirrors the caller-side budget reserved for a
// FlareSolverr attempt: 2*(timeout+15).
func FlareSolverrBudget(timeoutSeconds int) float64 {
	return 2 * (float64(timeoutSeconds) + 15)
}

// FlareSolverrServiceURL mirrors vendor flaresolverr.service_url.
func FlareSolverrServiceURL(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		value = strings.TrimSpace(os.Getenv(EnvFlareSolverrURL))
	}
	if value == "" {
		value = "http://flaresolverr:8191/v1"
	}
	parsed, err := url.Parse(value)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" ||
		parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || strings.HasSuffix(parsed.Host, ":") {
		return "", errors.New("FlareSolverr 地址需为 HTTP(S)，不能包含账号、密码、查询参数或片段")
	}
	path := strings.TrimRight(parsed.Path, "/")
	if !strings.HasSuffix(path, "/v1") {
		path += "/v1"
	}
	parsed.Path = path
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return parsed.String(), nil
}

// BrowserProxyURL mirrors vendor flaresolverr.browser_proxy_url: only
// http/socks4/socks5 with explicit host and port, no credentials, no path.
func BrowserProxyURL(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	parsed, err := url.Parse(value)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "socks4" && parsed.Scheme != "socks5") ||
		parsed.Hostname() == "" || parsed.Port() == "" || parsed.User != nil ||
		(parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", errors.New("浏览器代理需为 http/socks4/socks5 地址与端口；此接口不支持认证代理")
	}
	return strings.TrimRight(value, "/"), nil
}

// scopeRecord mirrors browser_manager.scopes values.
type scopeRecord struct {
	Scope         string
	Deadline      *float64 // monotonic seconds; nil until first start()
	Expires       float64  // monotonic seconds (24h)
	ManualTimeout int
	Attempts      int
	MaxAttempts   int
}

// JobState mirrors manager.result() payload.
type JobState struct {
	State     string         `json:"state"`
	Result    map[string]any `json:"result,omitempty"`
	Error     string         `json:"error,omitempty"`
	ErrorCode string         `json:"error_code,omitempty"`
}

// BrowserBackend is the Python manual-browser session owner RPC (sessions stay
// in Python; Go only proxies and authorizes). Start returns the job id.
type BrowserBackend interface {
	Start(ctx context.Context, token, targetURL string, timeout float64, cookies map[string]any, proxy string) (string, error)
	Result(ctx context.Context, token, jobID string) (JobState, error)
	Status(ctx context.Context) ([]map[string]any, error)
	Cancel(ctx context.Context, sessionID string) (bool, error)
	Refresh(ctx context.Context, sessionID string) (map[string]any, error)
	Extend(ctx context.Context, sessionID string) (map[string]any, error)
	BrowserActive(ctx context.Context, sessionID string) bool
	CloseScope(ctx context.Context, scope string) error
}

// ScopedBrowserBackend is an optional extension of BrowserBackend for owners
// that need the scope name in addition to the token. The Python browser bridge
// labels every session with the scope it was started for; without the name it
// falls back to a token-derived "go-<hash>" label, which never matches the
// discovery verification scope ("discovery:<random>") so the registry cannot
// observe the live session (phase / viewable / needs_interaction / session_id).
type ScopedBrowserBackend interface {
	StartScoped(ctx context.Context, scope, token, targetURL string, timeout float64, cookies map[string]any, proxy string) (string, error)
}

// ScopeManager owns per-task tokens and the frozen budget/deadline math.
type ScopeManager struct {
	mu      sync.Mutex
	scopes  map[string]*scopeRecord
	jobs    map[string]jobRecord
	now     func() float64
	port    int
	scheme  string
	backend BrowserBackend
}

type jobRecord struct {
	Token   string
	Scope   string
	Expires float64
}

// NewScopeManager creates the token registry. port/scheme describe the loopback
// URL handed to the Python worker (JAVSP_MANUAL_BROWSER_URL).
func NewScopeManager(port int, scheme string, backend BrowserBackend) *ScopeManager {
	if port <= 0 {
		port = 8090
	}
	if scheme != "http" && scheme != "https" {
		scheme = "http"
	}
	return &ScopeManager{
		scopes: map[string]*scopeRecord{}, jobs: map[string]jobRecord{},
		now:  func() float64 { return float64(time.Now().UnixNano()) / 1e9 },
		port: port, scheme: scheme, backend: backend,
	}
}

// SetClock overrides the monotonic clock for tests.
func (m *ScopeManager) SetClock(now func() float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if now != nil {
		m.now = now
	}
}

func randomToken(nbytes int) string {
	buf := make([]byte, nbytes)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("fallback-%d", time.Now().UnixNano())
	}
	return base64.RawURLEncoding.EncodeToString(buf)
}

// RegisterScope mirrors BrowserManager.register_scope: closes any previous
// scope with the same name, issues a 24h token, clamps manual_timeout to
// 30..300, and returns the frozen env pair.
func (m *ScopeManager) RegisterScope(scope string, manualTimeout int) map[string]string {
	if manualTimeout == 0 {
		manualTimeout = 180
	}
	if manualTimeout < 30 {
		manualTimeout = 30
	}
	if manualTimeout > 300 {
		manualTimeout = 300
	}
	m.closeLocalScope(scope)
	token := randomToken(32)
	m.mu.Lock()
	m.scopes[token] = &scopeRecord{
		Scope: scope, Deadline: nil, Expires: m.now() + BrowserTokenTTLSeconds,
		ManualTimeout: manualTimeout, Attempts: 0, MaxAttempts: BrowserMaxAttempts,
	}
	m.mu.Unlock()
	return map[string]string{
		contracts.EnvManualBrowserTok: token,
		contracts.EnvManualBrowserURL: fmt.Sprintf("%s://127.0.0.1:%d/api/manual-browser/internal/fetch", m.scheme, m.port),
	}
}

// ValidateToken returns the scope for a live token or the frozen error.
func (m *ScopeManager) ValidateToken(token string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	record := m.scopes[token]
	if record == nil || record.Expires < m.now() {
		return "", errors.New(BrowserProfileErrorText)
	}
	return record.Scope, nil
}

// BeginJob mirrors BrowserManager.start budget accounting and returns the
// effective timeout passed to the Python browser session.
func (m *ScopeManager) BeginJob(token, targetURL string, timeout float64) (float64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	record := m.scopes[token]
	if record == nil {
		return 0, errors.New(BrowserProfileErrorText)
	}
	now := m.now()
	for id, job := range m.jobs {
		if _, live := m.scopes[job.Token]; !live || job.Expires <= now {
			delete(m.jobs, id)
		}
	}
	if len(m.jobs) >= BrowserMaxJobs {
		return 0, errors.New("人工验证请求过多，请等待当前任务结束")
	}
	if record.Attempts >= record.MaxAttempts {
		return 0, errors.New("本次任务的人工验证次数已用完，请重新开始任务")
	}
	if record.Deadline == nil {
		deadline := now + 2*(float64(record.ManualTimeout)+5)
		record.Deadline = &deadline
	}
	remaining := *record.Deadline - now
	if remaining < 2 {
		return 0, errors.New("本次任务的人工验证总时间已用完")
	}
	record.Attempts++
	effective := math.Min(timeout, float64(record.ManualTimeout))
	effective = math.Min(effective, remaining-1)
	effective = math.Min(effective, 300.0)
	expires := math.Min(record.Expires, now+effective+15)
	m.jobs[randomToken(18)] = jobRecord{Token: token, Scope: record.Scope, Expires: expires}
	return effective, nil
}

func (m *ScopeManager) closeLocalScope(scope string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var removedTokens []string
	for token, record := range m.scopes {
		if record.Scope == scope {
			delete(m.scopes, token)
			removedTokens = append(removedTokens, token)
		}
	}
	for id, job := range m.jobs {
		for _, token := range removedTokens {
			if job.Token == token {
				delete(m.jobs, id)
			}
		}
	}
}

// CloseScope drops all tokens for a scope (token invalid immediately) and
// notifies the Python browser owner to close its sessions for that scope.
func (m *ScopeManager) CloseScope(scope string) error {
	m.closeLocalScope(scope)
	if m.backend != nil {
		return m.backend.CloseScope(context.Background(), scope)
	}
	return nil
}

// Attempts reports the remaining attempts for a scope (tests/status).
func (m *ScopeManager) Attempts(scope string) (used, max int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, record := range m.scopes {
		if record.Scope == scope {
			return record.Attempts, record.MaxAttempts
		}
	}
	return 0, BrowserMaxAttempts
}

// SyncAttempts mirrors the Python behavior: a succeeded start decrements the
// attempt counter (manager.start run()).
func (m *ScopeManager) Succeeded(token string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if record := m.scopes[token]; record != nil && record.Attempts > 0 {
		record.Attempts--
	}
}

var browserJobIDRE = regexp.MustCompile(`^[\w-]+$`)

// FetchRequest is the frozen POST /api/manual-browser/internal/fetch body.
type FetchRequest struct {
	URL     string         `json:"url"`
	Timeout float64        `json:"timeout"`
	Cookies map[string]any `json:"cookies"`
	Proxy   string         `json:"proxy"`
}

// ValidateFetchRequest mirrors BrowserFetch validation + manual_browser_api.fetch.
func ValidateFetchRequest(req FetchRequest) (FetchRequest, error) {
	if req.Timeout == 0 {
		req.Timeout = 180
	}
	if req.Timeout < 1 || req.Timeout > 300 {
		return req, errors.New("人工验证等待秒数需在 1 到 300 之间")
	}
	if len(req.URL) < 1 || len(req.URL) > 4096 {
		return req, errors.New("人工验证目标网址无效")
	}
	parsed, err := url.Parse(req.URL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" || parsed.User != nil {
		return req, errors.New("人工验证目标网址无效")
	}
	if len(req.Cookies) > 100 {
		return req, errors.New("人工验证 Cookie 数量超出限制")
	}
	if len(req.Proxy) > 2048 {
		return req, errors.New("人工验证代理地址过长")
	}
	proxy, err := BrowserProxyURL(req.Proxy)
	if err != nil {
		return req, err
	}
	req.Proxy = proxy
	if req.Cookies == nil {
		req.Cookies = map[string]any{}
	}
	return req, nil
}

func isLoopbackRemote(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	host = strings.Trim(host, "[]")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// writeJSON writes a FastAPI JSONResponse-compatible payload: plain
// application/json (no charset) and no Cache-Control. D2: the previous
// charset=utf-8 + no-store pair diverged from Python's JSONResponse on the
// AI/manual-browser/extension routes; only the extension success paths add
// no-store (extension_api sets it explicitly).
func writeJSON(w http.ResponseWriter, status int, payload any) {
	data := pyjson.Dump(payload)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

// writeJSONNoStore is writeJSON plus the extension API's explicit no-store.
func writeJSONNoStore(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, status, payload)
}

func writeError(w http.ResponseWriter, status int, detail string) {
	writeJSON(w, status, map[string]any{"detail": detail})
}

func (m *ScopeManager) internalAccess(r *http.Request) (string, bool) {
	if !isLoopbackRemote(r.RemoteAddr) {
		return "", false
	}
	token := r.Header.Get(HeaderBrowserToken)
	scope, err := m.ValidateToken(token)
	if err != nil {
		return "", false
	}
	return scope, true
}

// InternalFetchHandler serves POST /api/manual-browser/internal/fetch.
func (m *ScopeManager) InternalFetchHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if !isLoopbackRemote(r.RemoteAddr) {
			writeError(w, http.StatusForbidden, "人工验证内部接口仅供本机任务调用")
			return
		}
		token := r.Header.Get(HeaderBrowserToken)
		if _, err := m.ValidateToken(token); err != nil {
			writeError(w, http.StatusForbidden, BrowserProfileErrorText)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			writeError(w, http.StatusBadRequest, "人工验证请求格式无效")
			return
		}
		var req FetchRequest
		if err := json.Unmarshal(body, &req); err != nil {
			writeError(w, http.StatusBadRequest, "人工验证请求格式无效")
			return
		}
		req, err = ValidateFetchRequest(req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		effective, err := m.BeginJob(token, req.URL, req.Timeout)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if m.backend == nil {
			writeError(w, http.StatusServiceUnavailable, "人工验证浏览器不可用")
			return
		}
		jobID, err := m.backend.Start(r.Context(), token, req.URL, effective, req.Cookies, req.Proxy)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if !browserJobIDRE.MatchString(jobID) {
			writeError(w, http.StatusBadRequest, "人工验证服务未返回请求编号")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"job_id": jobID})
	}
}

// InternalResultHandler serves GET /api/manual-browser/internal/result/{job_id}.
func (m *ScopeManager) InternalResultHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if !isLoopbackRemote(r.RemoteAddr) {
			writeError(w, http.StatusForbidden, "人工验证内部接口仅供本机任务调用")
			return
		}
		token := r.Header.Get(HeaderBrowserToken)
		if _, err := m.ValidateToken(token); err != nil {
			writeError(w, http.StatusForbidden, BrowserProfileErrorText)
			return
		}
		jobID := strings.TrimPrefix(r.URL.Path, "/api/manual-browser/internal/result/")
		jobID = strings.Trim(jobID, "/")
		if jobID == "" || !browserJobIDRE.MatchString(jobID) || m.backend == nil {
			writeError(w, http.StatusNotFound, "人工验证请求不存在、已过期或任务不匹配")
			return
		}
		state, err := m.backend.Result(r.Context(), token, jobID)
		if err != nil {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		if state.State == "done" {
			m.Succeeded(token)
		}
		payload := map[string]any{"state": state.State}
		if state.Result != nil {
			payload["result"] = state.Result
		}
		if state.Error != "" {
			payload["error"] = state.Error
		}
		if state.ErrorCode != "" {
			payload["error_code"] = state.ErrorCode
		}
		writeJSON(w, http.StatusOK, payload)
	}
}

// HTTPBrowserBackend talks to the Python browser-session bridge. The bridge
// contract mirrors BrowserManager methods over loopback HTTP; wiring of the
// bridge process is the coordinator's integration seam.
type HTTPBrowserBackend struct {
	BaseURL string
	Client  *http.Client
}

func (b *HTTPBrowserBackend) client() *http.Client {
	if b.Client != nil {
		return b.Client
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func (b *HTTPBrowserBackend) do(ctx context.Context, method, path string, payload any, out any) error {
	base := strings.TrimRight(b.BaseURL, "/")
	var body io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, body)
	if err != nil {
		return err
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := b.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var problem struct {
			Detail string `json:"detail"`
		}
		_ = json.Unmarshal(data, &problem)
		if problem.Detail != "" {
			return errors.New(problem.Detail)
		}
		return fmt.Errorf("browser bridge HTTP %d", resp.StatusCode)
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

func (b *HTTPBrowserBackend) Start(ctx context.Context, token, targetURL string, timeout float64, cookies map[string]any, proxy string) (string, error) {
	return b.StartScoped(ctx, "", token, targetURL, timeout, cookies, proxy)
}

// StartScoped is Start plus the scope name the session belongs to. The bridge
// stores it on the Python scope record so the session's public "scope" field
// matches the verification record's scope; an empty scope keeps the legacy
// token-derived bridge label.
func (b *HTTPBrowserBackend) StartScoped(ctx context.Context, scope, token, targetURL string, timeout float64, cookies map[string]any, proxy string) (string, error) {
	var out struct {
		JobID string `json:"job_id"`
	}
	payload := map[string]any{
		"token": token, "url": targetURL, "timeout": timeout, "cookies": cookies, "proxy": proxy,
	}
	if scope != "" {
		payload["scope"] = scope
	}
	err := b.do(ctx, http.MethodPost, "/internal/browser/fetch", payload, &out)
	return out.JobID, err
}

func (b *HTTPBrowserBackend) Result(ctx context.Context, token, jobID string) (JobState, error) {
	var out JobState
	err := b.do(ctx, http.MethodGet, "/internal/browser/result/"+url.PathEscape(jobID)+"?token="+url.QueryEscape(token), nil, &out)
	return out, err
}

func (b *HTTPBrowserBackend) Status(ctx context.Context) ([]map[string]any, error) {
	var out struct {
		Sessions []map[string]any `json:"sessions"`
	}
	err := b.do(ctx, http.MethodGet, "/internal/browser/sessions", nil, &out)
	return out.Sessions, err
}

func (b *HTTPBrowserBackend) Cancel(ctx context.Context, sessionID string) (bool, error) {
	var out struct {
		OK bool `json:"ok"`
	}
	err := b.do(ctx, http.MethodDelete, "/internal/browser/sessions/"+url.PathEscape(sessionID), nil, &out)
	return out.OK, err
}

func (b *HTTPBrowserBackend) Refresh(ctx context.Context, sessionID string) (map[string]any, error) {
	var out map[string]any
	err := b.do(ctx, http.MethodPost, "/internal/browser/sessions/"+url.PathEscape(sessionID)+"/refresh", nil, &out)
	return out, err
}

func (b *HTTPBrowserBackend) Extend(ctx context.Context, sessionID string) (map[string]any, error) {
	var out map[string]any
	err := b.do(ctx, http.MethodPost, "/internal/browser/sessions/"+url.PathEscape(sessionID)+"/extend", nil, &out)
	return out, err
}

func (b *HTTPBrowserBackend) BrowserActive(ctx context.Context, sessionID string) bool {
	sessions, err := b.Status(ctx)
	if err != nil {
		return false
	}
	for _, row := range sessions {
		if fmt.Sprint(row["id"]) == sessionID {
			if viewable, ok := row["viewable"].(bool); ok {
				return viewable
			}
			phase, _ := row["phase"].(string)
			return phase == "opening" || phase == "waiting" || phase == "verifying"
		}
	}
	return false
}

func (b *HTTPBrowserBackend) CloseScope(ctx context.Context, scope string) error {
	return b.do(ctx, http.MethodPost, "/internal/browser/scopes/close", map[string]any{"scope": scope}, nil)
}

// ControlHandler exposes admin status/refresh/extend/cancel operations over
// the loopback bridge. Authorization (admin/session) is enforced by httpsrv;
// this handler assumes the caller already verified role=admin.
type ControlHandler struct {
	Manager *ScopeManager
	Backend BrowserBackend
}

func (h *ControlHandler) SessionsHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h.Backend == nil {
			writeJSON(w, http.StatusOK, map[string]any{"sessions": []any{}})
			return
		}
		sessions, err := h.Backend.Status(r.Context())
		if err != nil {
			writeError(w, http.StatusBadGateway, "人工验证会话状态不可用")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"sessions": sessions})
	}
}

// SessionActionHandler handles cancel/refresh/extend by suffix.
func (h *ControlHandler) SessionActionHandler(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sessionID := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/manual-browser/"), "/")
		if idx := strings.IndexByte(sessionID, '/'); idx >= 0 {
			sessionID = sessionID[:idx]
		}
		if sessionID == "" || h.Backend == nil {
			// D11: cancel reports the closed-session text; refresh/extend report
			// the not-operable text (manual_browser_api 404 details), even when
			// no browser backend is configured.
			if action == "refresh" || action == "extend" {
				writeError(w, http.StatusNotFound, "验证会话已结束或不可操作")
			} else {
				writeError(w, http.StatusNotFound, "验证会话已结束")
			}
			return
		}
		switch action {
		case "cancel":
			ok, err := h.Backend.Cancel(r.Context(), sessionID)
			if err != nil || !ok {
				writeError(w, http.StatusNotFound, "验证会话已结束")
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		case "refresh", "extend":
			var (
				session map[string]any
				err     error
			)
			if action == "refresh" {
				session, err = h.Backend.Refresh(r.Context(), sessionID)
			} else {
				session, err = h.Backend.Extend(r.Context(), sessionID)
			}
			if err != nil {
				writeError(w, http.StatusConflict, err.Error())
				return
			}
			if session == nil {
				writeError(w, http.StatusNotFound, "验证会话已结束或不可操作")
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "session": session})
		default:
			writeError(w, http.StatusNotFound, "not found")
		}
	}
}

// InternalEndpointsPath documents the frozen callback routes for wiring.
const (
	InternalFetchPath  = "/api/manual-browser/internal/fetch"
	InternalResultPath = "/api/manual-browser/internal/result/"
)

// RegisterInternalRoutes mounts the two Python-facing callback endpoints on a
// ServeMux. httpsrv/coordinator wiring can reuse this directly.
func (m *ScopeManager) RegisterInternalRoutes(mux *http.ServeMux) {
	mux.HandleFunc(InternalFetchPath, m.InternalFetchHandler())
	mux.HandleFunc(InternalResultPath, m.InternalResultHandler())
	// Pattern with trailing slash also matches /internal/result/<job>; the
	// result handler parses the suffix itself.
	mux.HandleFunc("/api/manual-browser/internal/result/{job_id}", m.InternalResultHandler())
}

func parseRemoteHost(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return remoteAddr
	}
	return host
}

var _ = strconv.Itoa
