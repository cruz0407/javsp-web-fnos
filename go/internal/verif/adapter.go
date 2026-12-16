// Package verif owns the ranking verification center HTTP surface, the A4
// VerificationRegistry adapter over the task-scoped manual-browser scope
// manager, the javranking schedule/refresh surface and the retired Sakura
// plugin routes.
//
// Parity sources: javsp_web/discovery_api.py (verification endpoints,
// javranking schedule/refresh), javsp_web/javranking.py (JavRankingSync +
// MonthlyCatalog) and the owner decision to retire Sakura (410 instead of 501).
package verif

import (
	"context"
	"errors"
	"math"
	"time"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/discovery"
	"javsp-go/internal/sidecar"
)

// cookieSnapshotSeconds bounds the CookieCloud snapshot read used to pair
// cf_clearance/__cf_bm with login cookies for the browser session.
const cookieSnapshotSeconds = 10

// CookieProvider adapts the A4 CookieCloud store/sync pair onto
// discovery.CookieCloudProvider so the verification session receives the same
// domain-matched cookie metadata Python passes to manual_manager.start.
type CookieProvider struct {
	Store   *sidecar.CookieCloudStore
	Sync    *sidecar.CookieCloudSync
	Timeout time.Duration
}

// Enabled reports whether CookieCloud is enabled in settings.
func (p *CookieProvider) Enabled() bool {
	if p == nil || p.Store == nil {
		return false
	}
	return p.Store.Settings(false).Enabled
}

// SyncedCookies returns the shared CookieCloud snapshot.
func (p *CookieProvider) SyncedCookies() (sidecar.Cookies, error) {
	if p == nil || p.Store == nil || p.Sync == nil {
		return nil, errors.New("CookieCloud 未装配")
	}
	timeout := p.Timeout
	if timeout <= 0 {
		timeout = cookieSnapshotSeconds * time.Second
	}
	return p.Sync.SyncedCookies(p.Store.Settings(true), false, timeout)
}

// BrowserAdapter adapts the A4 task-scoped ScopeManager + Python browser
// backend RPC onto discovery.VerificationBackend:
//
//	RegisterScope(scope string, manualTimeout float64) (token, err)
//	Start/Result/Status/Cancel/CloseScope
//
// The token still lives in sidecar.ScopeManager (24h TTL, closed with the
// scope), budget/deadline/attempt math stays BeginJob's, and the actual
// Chromium/UC session stays in the Python browser sidecar.
type BrowserAdapter struct {
	Scopes  *sidecar.ScopeManager
	Backend sidecar.BrowserBackend
	Cookies discovery.CookieCloudProvider
	// Context builds the request context for backend RPCs (defaults to
	// context.Background).
	Context func() context.Context
}

// NewBrowserAdapter builds the adapter. Backend may be nil: verification
// sessions then fail loudly with the frozen Chinese message instead of
// pretending a browser exists.
func NewBrowserAdapter(scopes *sidecar.ScopeManager, backend sidecar.BrowserBackend, cookies discovery.CookieCloudProvider) *BrowserAdapter {
	return &BrowserAdapter{Scopes: scopes, Backend: backend, Cookies: cookies}
}

func (b *BrowserAdapter) ctx() context.Context {
	if b.Context != nil {
		if ctx := b.Context(); ctx != nil {
			return ctx
		}
	}
	return context.Background()
}

// RegisterScope mirrors BrowserManager.register_scope for a float timeout:
// sidecar clamps manual_timeout into 30..300 and returns the env pair
// (JAVSP_MANUAL_BROWSER_TOKEN / JAVSP_MANUAL_BROWSER_URL).
func (b *BrowserAdapter) RegisterScope(scope string, manualTimeout float64) (string, error) {
	if b.Scopes == nil {
		return "", errors.New("人工验证浏览器无法启动")
	}
	clamped := int(math.Round(manualTimeout))
	if manualTimeout > 0 && clamped < 1 {
		clamped = 1
	}
	env := b.Scopes.RegisterScope(scope, clamped)
	token := env["JAVSP_MANUAL_BROWSER_TOKEN"]
	if token == "" {
		return "", errors.New("人工验证浏览器无法启动")
	}
	return token, nil
}

// Start mirrors manual_manager.start: BeginJob reserves budget/attempts and
// returns the effective timeout, then the Python browser owner is asked to
// start the session. Empty cookies are filled from the shared CookieCloud
// snapshot so the cf_clearance/__cf_bm pairing matches the challenge logic.
func (b *BrowserAdapter) Start(token, targetURL string, timeout float64, cookies map[string]any) (string, error) {
	if b.Scopes == nil {
		return "", errors.New("人工验证浏览器无法启动")
	}
	effective, err := b.Scopes.BeginJob(token, targetURL, timeout)
	if err != nil {
		return "", err
	}
	if b.Backend == nil {
		return "", errors.New("人工验证浏览器无法启动")
	}
	payload := cookies
	if len(payload) == 0 && b.Cookies != nil {
		paired, _ := discovery.CookieCloudCookies(targetURL, b.Cookies, discovery.CFCookiePassthroughEnabled())
		payload = cookieEntriesToMap(paired)
	}
	jobID, err := b.Backend.Start(b.ctx(), token, targetURL, effective, payload, "")
	if err != nil {
		return "", err
	}
	b.Scopes.Succeeded(token)
	return jobID, nil
}

// Result mirrors manual_manager.result: the frozen token/expiry validation
// message is preserved, then the browser owner job state is returned as the
// {state, result?, error?, error_code?} dict the registry polls.
func (b *BrowserAdapter) Result(token, jobID string) map[string]any {
	if b.Scopes != nil {
		if _, err := b.Scopes.ValidateToken(token); err != nil {
			// No error_code: Python raises ValueError('人工验证任务令牌已失效')
			// in manual_manager.result, which _verification_failure maps by
			// message text ("失效" -> expired/expired).
			return map[string]any{"state": "error", "error": err.Error()}
		}
	}
	if b.Backend == nil {
		return map[string]any{"state": "error", "error": "人工验证浏览器无法启动", "error_code": "browser_start"}
	}
	job, err := b.Backend.Result(b.ctx(), token, jobID)
	if err != nil {
		return map[string]any{"state": "error", "error": err.Error()}
	}
	out := map[string]any{"state": job.State}
	if job.Result != nil {
		out["result"] = job.Result
	}
	if job.Error != "" {
		out["error"] = job.Error
	}
	if job.ErrorCode != "" {
		out["error_code"] = job.ErrorCode
	}
	return out
}

// Status mirrors manual_manager.status: the live browser sessions (scope,
// phase/status, viewable, needs_interaction, expires_at, terminal_reason).
func (b *BrowserAdapter) Status() []map[string]any {
	if b.Backend == nil {
		return nil
	}
	sessions, err := b.Backend.Status(b.ctx())
	if err != nil {
		return nil
	}
	return sessions
}

// Cancel mirrors manual_manager.cancel.
func (b *BrowserAdapter) Cancel(sessionID string) bool {
	if b.Backend == nil || sessionID == "" {
		return false
	}
	cancelled, err := b.Backend.Cancel(b.ctx(), sessionID)
	if err != nil {
		return false
	}
	return cancelled
}

// CloseScope drops the scope token and tells the browser owner to close its
// sessions for that scope.
func (b *BrowserAdapter) CloseScope(scope string) error {
	if b.Scopes == nil {
		return nil
	}
	return b.Scopes.CloseScope(scope)
}

// cookieEntriesToMap converts the domain-matched cookie metadata into the dict
// shape the browser owner expects (value, domain, path, expires, secure,
// httpOnly, sameSite).
func cookieEntriesToMap(entries map[string]sidecar.CookieEntry) map[string]any {
	out := make(map[string]any, len(entries))
	for name, entry := range entries {
		meta := pyjson.NewOrderedMap()
		meta.Set("value", entry.Value)
		meta.Set("domain", entry.Domain)
		meta.Set("path", entry.Path)
		if entry.Expires != nil {
			meta.Set("expires", entry.Expires)
		} else {
			meta.Set("expires", nil)
		}
		meta.Set("secure", entry.Secure)
		meta.Set("httpOnly", entry.HTTPOnly)
		if entry.SameSite != nil {
			meta.Set("sameSite", *entry.SameSite)
		} else {
			meta.Set("sameSite", nil)
		}
		out[name] = meta
	}
	return out
}
