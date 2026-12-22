// Package browser is the Go manual-browser session owner (191 P3b). It ports
// javsp_web/browser_manager.py BrowserManager/_PageWatch/page_problem/cookie
// injection semantics onto the sidecar.BrowserBackend seam so the Go engine
// can replace the Python loopback bridge without touching wire/sidecar
// internals. The default engine stays Python (JAVSP_BROWSER_ENGINE=python);
// this package is only selected by the coordinator's P3 wiring when
// JAVSP_BROWSER_ENGINE=go.
//
// Parity sources: javsp_web/browser_manager.py (sessions, budgets, terminals,
// idle reuse), javsp_web/browser_stealth.py (STEALTH_JS), the P3a browserspike
// rod driver (sanitized flags, NoDefaultDevice, zh-CN userAgentMetadata).
// Linux process governance (Setpgid/Pdeathsig/subreaper+wait4) lives in
// proc_linux.go (P3b-linux).
package browser

import (
	"context"
	"strings"
)

// CookieParam is the CDP Network.setCookie parameter shape produced by the
// ported _cdp_cookie_params (browser_manager.py). Expires/SameSite are omitted
// when the source entry does not carry them.
type CookieParam struct {
	Name     string
	Value    string
	Domain   string
	Path     string
	Secure   bool
	HTTPOnly bool
	Expires  *float64
	SameSite string
}

// LaunchConfig configures one headed Chromium launch (create_driver parity).
type LaunchConfig struct {
	Binary     string // Chromium binary (JAVSP_GOOGLE_CHROMIUM or PATH probe)
	Proxy      string // validated http/socks4/socks5 URL, no credentials
	ProfileDir  string // fresh temp user-data-dir, removed on Close
	ProfileRoot string // temp root the profile was created under (release safety)
	WindowSize  [2]int // default 1440x900
	Locale     string // default zh-CN
	Stealth    bool   // install the ported STEALTH_JS before first navigation
}

// Session is one visible browser page. It is the seam the Manager drives; the
// rod implementation lives in rod.go and tests use a fake. All reads take a
// context so cancellation/deadlines interrupt page I/O.
type Session interface {
	// SetCookies installs cookies before the first navigation (CDP
	// Network.setCookie with the Python fallback semantics).
	SetCookies(ctx context.Context, cookies []CookieParam) error
	// Navigate loads url; a page-load timeout is reported as
	// context.DeadlineExceeded and is NOT fatal (a challenge may still be
	// visible and interactive, browser_manager.fetch parity).
	Navigate(ctx context.Context, url string) error
	Refresh(ctx context.Context) error
	HTML(ctx context.Context) (string, error)
	URL(ctx context.Context) (string, error)
	// Eval evaluates a JS function expression and returns its decoded JSON
	// result (promises awaited). Used by the page-state/password probes.
	Eval(ctx context.Context, expr string) (any, error)
	Close() error
}

// Driver launches sessions. The default is rod (NewRodDriver); tests inject a
// fake. Keeping the interface tiny isolates rod/chromedp behind one seam.
type Driver interface {
	Launch(ctx context.Context, cfg LaunchConfig) (Session, error)
}

// sessionStop mirrors _SessionStop: a session-ending error with a stable,
// redaction-safe reason code from discovery's browserErrorCodes set.
type sessionStop struct {
	reason  string
	message string
}

func (e *sessionStop) Error() string { return e.message }

func stop(reason, message string) error { return &sessionStop{reason: reason, message: message} }

// endedReasons mirrors _ENDED_REASONS: these terminate as phase "ended",
// everything else as "failed".
var endedReasons = map[string]bool{
	"completed":    true,
	"cancelled":    true,
	"scope_closed": true,
	"shutdown":     true,
}

// valueErrorCode mirrors _value_error_code: setup/validation errors map to
// safe codes by frozen message fragments; anything else stays empty.
func valueErrorCode(message string) string {
	for _, group := range []struct {
		code  string
		words []string
	}{
		{"browser_start", []string{"人工验证需要容器的 Chromium", "浏览器组件不可用", "人工验证需要更新后的 Web 面板"}},
		{"browser_error", []string{"人工验证浏览器启动或操作失败"}},
	} {
		for _, word := range group.words {
			if strings.Contains(message, word) {
				return group.code
			}
		}
	}
	return ""
}

// Frozen error texts (browser_manager.py parity; discovery's
// verificationFailurePatterns matches on these fragments).
const (
	errTokenInvalid   = "人工验证任务令牌已失效"
	errTooManyJobs    = "人工验证请求过多，请等待当前任务结束"
	errAttemptsUsed   = "本次任务的人工验证次数已用完，请重新开始任务"
	errBudgetSpent    = "本次任务的人工验证总时间已用完"
	errWaitTimeout    = "人工验证等待超时"
	errJobMissing     = "人工验证请求不存在、已过期或任务不匹配"
	errCancelled      = "人工验证已取消"
	errBadURL         = "人工验证目标网址无效"
	errRedirect       = "验证页面跳转到其他网站，已停止以隔离登录 Cookie"
	errPageTooLarge   = "浏览器页面超过大小限制"
	errExtendLimit    = "本次验证已达到最长延长等待时间"
	errBrowserGeneric = "人工验证浏览器启动或操作失败，请检查容器浏览器环境"
	errFetchFailed    = "人工验证失败"
	errNeedVNC        = "人工验证需要容器的 Chromium/noVNC 远程浏览器环境"
	errNoComponents   = "人工验证浏览器组件不可用，请更新应用容器"
)

// pageLimitBytes mirrors the 12MiB rendered-page cap in fetch().
const pageLimitBytes = 12 * 1024 * 1024

// idleReuseSeconds mirrors IDLE_REUSE_SECONDS: a successful driver is
// reusable for the same owner only inside this window (and never past the
// scope budget).
const idleReuseSeconds = 60.0
