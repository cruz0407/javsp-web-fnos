package browser

import (
	"context"
	"errors"
	"log"
	"math"
	"net/url"
	"os/exec"
	"strings"
	"time"

	"javsp-go/internal/sidecar"
)

// execLookPath is a seam for tests (default exec.LookPath).
var execLookPath = exec.LookPath

const (
	// navigationTimeout mirrors driver.set_page_load_timeout(15): a load
	// timeout is not fatal, a challenge may still be visible/interactive.
	navigationTimeout = 15 * time.Second
	// readTimeout bounds one HTML/URL read; persistent failure is handled by
	// the PageWatch read-failure grace, not by this cap.
	readTimeout = 20 * time.Second
	// pollInterval mirrors item['cancel'].wait(.25).
	pollInterval = 250 * time.Millisecond
	// acquireTick mirrors operation.acquire(timeout=.1)/desktop.acquire(.1).
	acquireTick = 100 * time.Millisecond
	// boardReadyFallbackSeconds bounds the stronger JavLibrary board readiness
	// gate (195): a page_problem-clean navigation/login shell (~5.6KB) can be
	// handed back before the board list appears, so the fetch loop keeps
	// polling until the list structure exists (or the page is still loading).
	// If the list never appears within this window, the latest page is returned
	// as done and the verification layer's one-shot re-navigate retry is the
	// backstop (timeout fallback instead of hanging the whole verification).
	boardReadyFallbackSeconds = 15.0
)

// fetch ports BrowserManager.fetch: acquire the single operation slot and the
// desktop lease, launch or reuse the owner's browser, inject cookies before
// the first navigation, then run the PageWatch loop until the page is clean,
// the operator takes over, or a frozen failure reason ends the session.
//
// All page I/O happens without the state mutex; cancel/deadline changes are
// re-checked after every blocking read (check() parity).
func (m *Manager) fetch(token, rawURL string, timeout float64, cookies map[string]any, proxy, jobID string) (result map[string]any, err error) {
	scope, _, err := m.resolveScope(token)
	if err != nil {
		return nil, err
	}
	parsed, err := url.Parse(rawURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" || parsed.User != nil {
		return nil, errors.New(errBadURL)
	}
	host := parsed.Hostname()

	m.mu.Lock()
	rec := m.scopes[token]
	if rec == nil {
		m.mu.Unlock()
		return nil, errors.New(errTokenInvalid)
	}
	nowMono := m.nowMono()
	effective := math.Min(timeout, 300.0)
	if rec.deadline != nil {
		effective = math.Min(effective, math.Max(0, *rec.deadline-nowMono))
	}
	m.mu.Unlock()
	if effective <= 0 {
		return nil, errors.New(errWaitTimeout)
	}

	sessionID := randomToken(18)
	nowWall := m.nowWall()
	deadline := nowMono + effective
	expiresAt := nowWall + effective
	item := &session{
		id: sessionID, scope: scope, token: token, host: host,
		status: "queued", phase: "queued",
		stageStartedAt: nowWall, phaseDeadline: expiresAt, totalDeadline: expiresAt,
		expiresAt: expiresAt, jobID: jobID, deadlineMono: deadline,
		cancel: make(chan struct{}), refresh: make(chan struct{}, 1),
	}
	m.mu.Lock()
	m.sessions[sessionID] = item
	m.mu.Unlock()

	watch := NewPageWatch(&deadline)
	watchEpoch := 0
	manualFallbackUsed := false
	manualFallbackEligible := effective >= sidecar.ManualFallbackMinBudget
	operatorPrompted := false
	lastProblem := ""
	acquired := false
	touched := false
	success := false
	outcomeReason := "browser_error"

	// grantManualFallback ports grant_manual_fallback: one bounded operator
	// window after the automatic budget is spent; session/scope/job deadlines
	// grow together.
	grantManualFallback := func() {
		manualFallbackUsed = true
		grant := sidecar.ManualFallbackSeconds
		m.mu.Lock()
		oldMono := item.deadlineMono
		item.expiresAt += grant
		item.totalDeadline += grant
		item.phaseDeadline = item.totalDeadline
		item.deadlineMono = oldMono + grant
		if rec := m.scopes[token]; rec != nil && rec.deadline != nil {
			*rec.deadline += grant
		}
		if j := m.jobs[item.jobID]; j != nil && j.scope == item.scope {
			j.expires += grant
		}
		deadline = oldMono + grant
		m.mu.Unlock()
		watch.Deadline = &deadline
	}

	// check ports the nested check(): scope validity/budget, cancellation and
	// the session deadline, in that order.
	check := func() error {
		m.mu.Lock()
		rec := m.scopes[token]
		var scopeErr error
		switch {
		case rec == nil || rec.expires <= m.nowMono():
			scopeErr = stop("scope_closed", errTokenInvalid)
		case rec.external:
			if m.scopesRef == nil {
				scopeErr = stop("scope_closed", errTokenInvalid)
			} else if _, err := m.scopesRef.ValidateToken(token); err != nil {
				scopeErr = stop("scope_closed", errTokenInvalid)
			}
		case rec.deadline != nil && m.nowMono() >= *rec.deadline:
			scopeErr = stop("timeout", errWaitTimeout)
		}
		deadlineMono := item.deadlineMono
		expires := item.expiresAt
		m.mu.Unlock()
		if scopeErr != nil {
			return scopeErr
		}
		if cancelled(item) {
			reason := item.cancelReason
			if reason == "" {
				reason = "cancelled"
			}
			return stop(reason, errCancelled)
		}
		if m.nowMono() >= deadlineMono || m.nowWall() >= expires {
			return stop("timeout", errWaitTimeout)
		}
		return nil
	}

	// setPhase ports set_phase: stage clock restarts on phase change; waiting
	// marks the operator as prompted (no silent auto-extension afterwards).
	setPhase := func(phase, status string) {
		m.mu.Lock()
		defer m.mu.Unlock()
		if item.terminalWritten {
			return
		}
		if item.phase != phase {
			item.phase = phase
			item.stageStartedAt = m.nowWall()
		}
		item.status = status
		item.phaseDeadline = item.totalDeadline
		if phase == "waiting" {
			operatorPrompted = true
		}
	}

	defer func() {
		reason := outcomeReason
		if success {
			reason = "completed"
		} else if cancelled(item) {
			reason = item.cancelReason
			if reason == "" {
				reason = "cancelled"
			}
		} else if err != nil {
			// Python parity (fetch except arms): _SessionStop.reason /
			// _value_error_code decide the terminal reason, not a blanket
			// browser_error (the UI/registry surface the real frozen code).
			if stopErr, ok := err.(*sessionStop); ok {
				reason = stopErr.reason
			} else if code := valueErrorCode(err.Error()); code != "" {
				reason = code
			}
		}
		m.mu.Lock()
		m.terminateLocked(item, reason)
		if m.desktopSession == sessionID {
			m.desktopSession = ""
		}
		m.mu.Unlock()
		m.revoke(sessionID)
		if acquired {
			if !success {
				if touched {
					m.closeDriver()
				}
			} else {
				m.mu.Lock()
				_, live := m.scopes[token]
				expired := false
				if live {
					expired = m.scheduleIdleLocked(token)
				}
				m.mu.Unlock()
				if !live || expired {
					m.closeDriver()
				}
			}
			<-m.operation
		}
	}()

	for !acquired {
		if err := check(); err != nil {
			return nil, err
		}
		select {
		case m.operation <- struct{}{}:
			acquired = true
		case <-time.After(acquireTick):
		}
	}
	if err := check(); err != nil {
		return nil, err
	}
	setPhase("starting", "opening")
	if err := check(); err != nil {
		return nil, err
	}

	owner := ownerKey{
		token: token, scope: scope, host: strings.ToLower(host),
		proxy: proxy, cookieKey: string(CookieKey(cookies)),
	}
	m.mu.Lock()
	reuse := m.driver != nil && m.lease != nil && m.owner != nil && *m.owner == owner
	m.mu.Unlock()
	if !reuse {
		// A different owner never waits behind another session's idle reuse
		// window: evict it and release the shared desktop first.
		m.closeDriver()
		lease := m.defaultLease
		for {
			if err := check(); err != nil {
				return nil, err
			}
			ctx, cancel := context.WithTimeout(context.Background(), acquireTick)
			err := lease.Acquire(ctx)
			cancel()
			if err == nil {
				break
			}
			if errors.Is(err, ErrLeaseUnsupported) {
				// Old supervisor without browser-acquire/browser-release:
				// fail loudly instead of sharing :99 with the Python Google
				// browser (study §4.7 integration gate).
				return nil, stop("browser_start", "人工验证需要更新后的 Web 面板")
			}
		}
		m.mu.Lock()
		m.lease = lease
		m.mu.Unlock()
		touched = true
		if err := check(); err != nil {
			return nil, err
		}
		setPhase("starting", "opening")
		sess, err := m.factory(proxy)
		if err != nil {
			if valueErrorCode(err.Error()) != "" {
				return nil, err
			}
			return nil, stop("browser_error", errBrowserGeneric)
		}
		m.mu.Lock()
		m.driver = sess
		m.owner = &owner
		m.mu.Unlock()
	} else {
		touched = true
		m.mu.Lock()
		if m.idleTimer != nil {
			m.idleTimer.Stop()
			m.idleTimer = nil
		}
		m.mu.Unlock()
	}
	m.mu.Lock()
	m.desktopSession = sessionID
	driver := m.driver
	m.mu.Unlock()
	setPhase("opening", "opening")
	if err := check(); err != nil {
		return nil, err
	}
	if !reuse {
		if params := AllowedCookieParams(cookies, host); len(params) > 0 {
			if err := driver.SetCookies(context.Background(), params); err != nil {
				return nil, stop("browser_error", errBrowserGeneric)
			}
		}
	}
	if err := check(); err != nil {
		return nil, err
	}
	navCtx, navCancel := context.WithTimeout(context.Background(), navigationTimeout)
	navErr := driver.Navigate(navCtx, rawURL)
	navCancel()
	if navErr != nil && !errors.Is(navErr, context.DeadlineExceeded) {
		if cancelled(item) {
			if err := check(); err != nil {
				return nil, err
			}
		}
		return nil, stop("navigation_failed", "无法打开 "+host+"，浏览器连接异常。可重试或跳过该来源。")
	}
	if err := check(); err != nil {
		return nil, err
	}

	liveProbe := sessionLiveProbe(driver)
	contentGate := contentGateEnabled(m.cfg)
	// boardShellSince tracks when a JavLibrary board URL first returned a
	// page_problem-clean, body-materialized document without the board list
	// (195 shell). Reset whenever the page is clean+ready or the operator
	// refreshes.
	boardShellSince := 0.0
	for {
		if lastProblem == "challenge" && manualFallbackEligible && !manualFallbackUsed && !operatorPrompted {
			m.mu.Lock()
			dl := item.deadlineMono
			exp := item.expiresAt
			m.mu.Unlock()
			if m.nowMono() >= dl || m.nowWall() >= exp {
				// Automatic budget spent while the challenge is still
				// auto-solving (never prompted): hand over to the operator
				// once. A wait already shown to the operator keeps its
				// configured timeout instead of being silently extended.
				grantManualFallback()
				setPhase("waiting", "waiting")
			}
		}
		if err := check(); err != nil {
			return nil, err
		}
		m.mu.Lock()
		refreshRequested := false
		select {
		case <-item.refresh:
			refreshRequested = true
		default:
		}
		epoch := item.watchEpoch
		watchDeadline := item.deadlineMono
		m.mu.Unlock()
		if epoch != watchEpoch {
			watchEpoch = epoch
			watch.Reset(true)
			watch.Deadline = &watchDeadline
		}
		if refreshRequested {
			setPhase("opening", "opening")
			if err := check(); err != nil {
				return nil, err
			}
			rCtx, rCancel := context.WithTimeout(context.Background(), navigationTimeout)
			rErr := driver.Refresh(rCtx)
			rCancel()
			if rErr != nil && !errors.Is(rErr, context.DeadlineExceeded) {
				if cancelled(item) {
					if err := check(); err != nil {
						return nil, err
					}
				}
				return nil, stop("connection_lost", "无法刷新 "+host+" 的浏览器页面，连接可能已中断。可重试或跳过该来源。")
			}
			watch.Reset(false)
			watch.Deadline = &watchDeadline
			boardShellSince = 0
			if err := check(); err != nil {
				return nil, err
			}
			continue
		}
		readCtx, readCancel := context.WithTimeout(context.Background(), readTimeout)
		pageHTML, htmlErr := driver.HTML(readCtx)
		finalURL, urlErr := driver.URL(readCtx)
		readCancel()
		if htmlErr != nil || urlErr != nil {
			// A manual click often navigates the page; one transient read
			// failure during that navigation must not abort the session. A
			// persistent failure is a browser/connection error, not a reason
			// to keep the desktop forever.
			if err := check(); err != nil {
				return nil, err
			}
			if watch.ReadFailed(m.nowMono()) {
				return nil, stop("connection_lost", "无法读取 "+host+" 的浏览器页面，连接可能已中断。可重试或跳过该来源。")
			}
			m.mu.Lock()
			phase := item.phase
			m.mu.Unlock()
			if phase == "waiting" || phase == "verifying" {
				setPhase("verifying", "opening")
			} else {
				setPhase("opening", "opening")
			}
			waitCancel(item, pollInterval)
			continue
		}
		watch.ReadOK()
		if err := check(); err != nil {
			return nil, err
		}
		final, err := url.Parse(finalURL)
		if err != nil || !strings.EqualFold(final.Hostname(), host) || final.User != nil {
			return nil, stop("redirect", errRedirect)
		}
		var loginVisible func() (bool, error)
		if liveProbe {
			loginVisible = func() (bool, error) {
				return hasVisiblePassword(context.Background(), driver)
			}
		}
		problem := PageProblem(finalURL, pageHTML, loginVisible)
		lastProblem = problem
		if problem == "" {
			if len(pageHTML) > pageLimitBytes {
				return nil, stop("page_too_large", errPageTooLarge)
			}
			if contentGate {
				// Acceptance gate 2 (study §5.2) + JavLibrary board list gate
				// (195): a page_problem-clean document is only returned once body
				// content has materialized. JavLibrary ranking board URLs
				// additionally require the parser's list structure (container +
				// video card + id cell) and a non-"loading" readyState, because
				// after a Cloudflare challenge clears f101w can briefly expose a
				// clean nav/login shell (~5.6KB, zero list markers) before the
				// real board streams in. If the list never materializes the
				// bounded boardReadyFallbackSeconds returns the latest page so
				// the verification retry can re-navigate once. Other sites keep
				// the exact pre-195 behavior.
				ready := pageContentReady(pageHTML)
				if ready && javLibraryBoardURL(finalURL) {
					if !pageListReady(pageHTML) {
						ready = false
					} else {
						probeCtx, probeCancel := context.WithTimeout(context.Background(), readTimeout)
						state := readReadyState(probeCtx, driver)
						probeCancel()
						if err := check(); err != nil {
							return nil, err
						}
						if state == "loading" {
							ready = false
						}
					}
					if !ready {
						if boardShellSince == 0 {
							boardShellSince = m.nowMono()
						}
						if m.nowMono()-boardShellSince >= boardReadyFallbackSeconds {
							// Bounded fallback: hand the latest clean page to the
							// importer/verification retry instead of waiting out the
							// whole session budget.
							log.Printf("[浏览器榜单列表等待超时] url=%s bytes=%d", finalURL, len(pageHTML))
							ready = true
						}
					} else {
						boardShellSince = 0
					}
				} else {
					boardShellSince = 0
				}
				if !ready {
					m.mu.Lock()
					phase := item.phase
					m.mu.Unlock()
					if phase == "waiting" || phase == "verifying" {
						setPhase("verifying", "opening")
					} else {
						setPhase("opening", "opening")
					}
					if waitCancel(item, pollInterval) {
						if err := check(); err != nil {
							return nil, err
						}
					}
					continue
				}
			}
			setPhase("ready", "opening")
			if err := check(); err != nil {
				return nil, err
			}
			success = true
			outcomeReason = "completed"
			return map[string]any{"status": 200, "url": finalURL, "response": pageHTML}, nil
		}
		boardShellSince = 0
		var state *PageState
		if liveProbe {
			state = probePageState(context.Background(), driver)
		}
		verdict := watch.Observe(problem, state, m.nowMono())
		if verdict == "manual" {
			if !manualFallbackEligible || operatorPrompted {
				return nil, stop("timeout", errWaitTimeout)
			}
			if !manualFallbackUsed {
				grantManualFallback()
			}
		}
		if verdict == "empty-stalled" {
			return nil, stop("empty_stalled", host+" 长时间没有返回页面内容，可能连接异常。可重试或跳过该来源。")
		}
		if verdict == "interactive" || verdict == "manual" || verdict == "stalled" {
			// A visible control, a truly stuck challenge or an exhausted
			// budget is the only time the operator is prompted.
			setPhase("waiting", "waiting")
		} else if manualFallbackUsed && problem == "challenge" {
			setPhase("waiting", "waiting")
		} else {
			m.mu.Lock()
			phase := item.phase
			m.mu.Unlock()
			if phase == "waiting" || phase == "verifying" {
				setPhase("verifying", "opening")
			} else {
				setPhase("opening", "opening")
			}
		}
		if waitCancel(item, pollInterval) {
			if err := check(); err != nil {
				return nil, err
			}
		}
	}
}
