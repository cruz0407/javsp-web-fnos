package discovery

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"log"
	"math"
	urlpkg "net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Verification/browser budget constants frozen from inventory §6.4/§7 and
// risk #10. Go only passes these through; the Python _PageWatch/UC session
// carries the real automation semantics.
const (
	RankingVerificationContinueSeconds = 25.0
	RankingVerificationPageSeconds     = 15.0
	RankingVerificationTerminalTTL     = 3600.0
	FlareSolverrMaxWaitSeconds         = 60
	FlareSolverrServiceOverheadSeconds = 15
	ChallengeNoProgressWindow          = 150.0
	EmptyStallAfter                    = 6.0
	ReadFailureGrace                   = 4.0
	SessionExtensionSeconds            = 120.0
	SessionExtensionLimit              = 240.0
	ManualFallbackSeconds              = 120.0
	ManualFallbackMinBudget            = 30.0
)

var verificationTitleRE = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)

// verificationPageDiagnostic summarizes a page that failed row parsing so a
// server log can tell a localized Cloudflare interstitial (no English marker
// in the title) from a JS shell or a changed layout. Structure-only (bytes /
// marker counts / content hash): never logs page text or titles (195).
func verificationPageDiagnostic(content string) string {
	digest := sha256.Sum256([]byte(content))
	hash := hex.EncodeToString(digest[:8])
	return "bytes=" + strconv.Itoa(len(content)) +
		" title_present=" + strconv.FormatBool(verificationTitleRE.MatchString(content)) +
		" challenge_marker=" + strconv.FormatBool(IsChallengePage(content)) +
		" videos=" + strconv.Itoa(strings.Count(content, `class="video`)) +
		" ids=" + strconv.Itoa(strings.Count(content, `class="id`)) +
		" list_container=" + strconv.Itoa(strings.Count(content, `videothumblist`)) +
		" sha256=" + hash
}

// browserErrorCodes mirrors discovery_api._BROWSER_ERROR_CODES.
var browserErrorCodes = map[string][2]string{
	"stalled":           {"failed", "stalled"},
	"empty_stalled":     {"failed", "connection"},
	"connection_lost":   {"failed", "connection"},
	"navigation_failed": {"failed", "connection"},
	"browser_start":     {"failed", "browser_start"},
	"browser_error":     {"failed", "browser_error"},
	"redirect":          {"failed", "redirect"},
	"page_too_large":    {"failed", "verify_failed"},
	"timeout":           {"expired", "timeout"},
	"cancelled":         {"cancelled", "cancelled"},
	"scope_closed":      {"cancelled", "cancelled"},
}

// verificationFailurePatterns mirrors discovery_api._VERIFICATION_FAILURES.
var verificationFailurePatterns = []struct {
	state string
	code  string
	words []string
}{
	{"cancelled", "cancelled", []string{"取消"}},
	{"expired", "timeout", []string{"超时"}},
	{"expired", "expired", []string{"过期", "失效", "不存在"}},
	{"failed", "login", []string{"登录"}},
	{"failed", "stalled", []string{"没有可操作控件", "页面长时间没有进展", "一直停在", "停滞"}},
	{"failed", "connection", []string{"连接异常", "连接可能已中断", "没有返回页面内容", "连接中断"}},
	{"failed", "browser_start", []string{"浏览器组件不可用", "需要容器的 Chromium", "人工验证需要更新后的 Web 面板", "容器缺少浏览器"}},
	{"failed", "browser_error", []string{"浏览器启动或操作失败", "浏览器环境"}},
	{"failed", "empty", []string{"空页面", "空白", "没有内容"}},
	{"failed", "permission", []string{"权限", "订阅", "付费"}},
	{"failed", "redirect", []string{"跳转", "其他网站"}},
}

// VerificationTerminal states.
func isVerificationTerminal(state string) bool {
	switch state {
	case "done", "expired", "cancelled", "failed":
		return true
	}
	return false
}

// VerificationFailure mirrors discovery_api._verification_failure: stable
// reason code mapping first, then textual pattern matching (risk #16).
func VerificationFailure(message, code string) (state, reason string) {
	if mapped, ok := browserErrorCodes[strings.ToLower(strings.TrimSpace(code))]; ok {
		return mapped[0], mapped[1]
	}
	text := message
	for _, pattern := range verificationFailurePatterns {
		for _, word := range pattern.words {
			if strings.Contains(text, word) {
				return pattern.state, pattern.code
			}
		}
	}
	return "failed", "verify_failed"
}

// FlareSolverrTimeoutBudget mirrors the caller-reserved FlareSolverr budget
// 2*(timeout+15) (inventory risk #10).
func FlareSolverrTimeoutBudget(timeoutSeconds int) float64 {
	return 2 * (float64(timeoutSeconds) + FlareSolverrServiceOverheadSeconds)
}

// ManualBudget extends a crawler budget by 2*(manual_browser_timeout+5) when
// manual verification is enabled (vendor flaresolverr.manual_budget).
func ManualBudget(base float64, network map[string]any) float64 {
	enabled, _ := network["manual_browser_enabled"].(bool)
	if !enabled {
		return base
	}
	timeout := 180.0
	if v, ok := numberValue(network["manual_browser_timeout"]); ok {
		timeout = v
	}
	return base + 2*(timeout+5)
}

// VerificationBackend is the browser-session seam used by the verification
// driver (mirrors BrowserManager methods used by discovery_api).
type VerificationBackend interface {
	RegisterScope(scope string, manualTimeout float64) (token string, err error)
	Start(token, targetURL string, timeout float64, cookies map[string]any) (jobID string, err error)
	Result(token, jobID string) map[string]any
	Status() []map[string]any
	Cancel(sessionID string) bool
	CloseScope(scope string) error
}

// VerificationRecord mirrors discovery_api._ranking_verifications records.
type VerificationRecord struct {
	ID               string
	OperationID      string
	Source           string
	Period           string
	URL              string
	Host             string
	Scope            string
	Token            string
	JobID            string
	SessionID        string
	State            string
	Phase            string
	Viewable         bool
	NeedsInteraction bool
	Error            string
	ErrorCode        string
	TerminalReason   string
	Version          string
	ImportScope      string
	CreatedAt        float64
	StartedClock     float64
	ExpiresAt        float64
	// LastReadAt is the moment the last successful page of this round came back
	// from the browser. Failures recorded before it belong to the same/older
	// round; a failure recorded after it is a newer refresh round.
	LastReadAt float64
	Cancel     chan struct{}
	cancelOnce sync.Once
}

// noteRead records the latest successful page read of this verification round.
func (r *VerificationRegistry) noteRead(rec *VerificationRecord) {
	now := r.Now()
	r.mu.Lock()
	if now > rec.LastReadAt {
		rec.LastReadAt = now
	}
	r.mu.Unlock()
}

func (r *VerificationRegistry) lastRead(rec *VerificationRecord) float64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	if rec.LastReadAt > 0 {
		return rec.LastReadAt
	}
	return r.Now()
}

func (r *VerificationRecord) CancelRequested() bool {
	select {
	case <-r.Cancel:
		return true
	default:
		return false
	}
}

func (r *VerificationRecord) RequestCancel() {
	r.cancelOnce.Do(func() { close(r.Cancel) })
}

// VerificationRegistry owns the in-memory verification records. Verification
// state is intentionally memory-only (restart invalidates in-progress sessions,
// matching discovery_api._ranking_verifications).
type VerificationRegistry struct {
	mu       sync.Mutex
	records  map[string]*VerificationRecord
	Now      func() float64
	Clock    func() float64
	Backend  VerificationBackend
	Importer VerificationImporter
}

func NewVerificationRegistry(backend VerificationBackend) *VerificationRegistry {
	return &VerificationRegistry{
		records: map[string]*VerificationRecord{}, Backend: backend,
		Now:   func() float64 { return float64(time.Now().UnixNano()) / 1e9 },
		Clock: func() float64 { return float64(time.Now().UnixNano()) / 1e9 },
	}
}

func randomTokenURL(bytesLen int) string {
	buf := make([]byte, bytesLen)
	if _, err := rand.Read(buf); err != nil {
		return time.Now().Format("150405.000000")
	}
	return base64.RawURLEncoding.EncodeToString(buf)
}

// Begin mirrors _begin_ranking_verification: validates source/period, dedupes
// an active verification per (source, period), registers a scope (TTL 300),
// starts the patient browser job and returns the public record. When another
// active record exists it is returned with shared=true.
func (r *VerificationRegistry) Begin(source, period string) (record *VerificationRecord, shared bool, err error) {
	if !ValidSourcePeriod(source, period) {
		return nil, false, selectionErr("该来源不支持人工验证")
	}
	url := RankingPageURL(source, period, 1)
	if url == "" {
		return nil, false, selectionErr("该来源没有可验证的榜单地址")
	}
	host := hostOf(url)
	id := randomTokenURL(12)
	now := r.Now()
	rec := &VerificationRecord{
		ID: id, OperationID: id, Source: source, Period: period, URL: url, Host: host,
		State: "starting", CreatedAt: now, StartedClock: r.Clock(),
		ExpiresAt: now + 300, Cancel: make(chan struct{}),
	}
	r.mu.Lock()
	for _, existing := range r.records {
		if existing.Source == source && existing.Period == period && !isVerificationTerminal(existing.State) {
			r.mu.Unlock()
			return existing, true, nil
		}
	}
	cutoff := now - 3600
	for key, value := range r.records {
		if isVerificationTerminal(value.State) && value.ExpiresAt < cutoff {
			delete(r.records, key)
		}
	}
	r.records[id] = rec
	r.mu.Unlock()
	if r.Backend == nil {
		r.mu.Lock()
		delete(r.records, id)
		r.mu.Unlock()
		return nil, false, selectionErr("人工验证浏览器无法启动")
	}
	scope := "discovery:" + randomTokenURL(18)
	token, err := r.Backend.RegisterScope(scope, 300)
	if err != nil {
		r.mu.Lock()
		delete(r.records, id)
		r.mu.Unlock()
		return nil, false, err
	}
	if rec.CancelRequested() {
		_ = r.Backend.CloseScope(scope)
		return rec, false, nil
	}
	jobID, err := r.Backend.Start(token, url, 300, map[string]any{})
	if err != nil {
		_ = r.Backend.CloseScope(scope)
		r.mu.Lock()
		delete(r.records, id)
		r.mu.Unlock()
		return nil, false, err
	}
	r.mu.Lock()
	// A joined tab may have cancelled while Start was in flight. In that
	// case finish could not see the unpublished scope; we still own it.
	if isVerificationTerminal(rec.State) || rec.CancelRequested() {
		r.mu.Unlock()
		_ = r.Backend.CloseScope(scope)
		return rec, false, nil
	}
	rec.Scope, rec.Token, rec.JobID = scope, token, jobID
	r.mu.Unlock()
	go r.run(rec)
	return rec, false, nil
}

func hostOf(raw string) string {
	host, err := urlpkg.Parse(raw)
	if err != nil {
		return ""
	}
	return host.Hostname()
}

// run mirrors discovery_api._run_verification polling loop.
func (r *VerificationRegistry) run(rec *VerificationRecord) {
	deadline := time.Now().Add(time.Duration(300+20) * time.Second)
	for time.Now().Before(deadline) {
		if rec.CancelRequested() {
			r.finish(rec, "cancelled", "人工验证已取消", "cancelled")
			return
		}
		session := r.scopeSession(rec)
		if session != nil {
			phase, _ := session["phase"].(string)
			if phase == "" {
				legacy, _ := session["status"].(string)
				switch legacy {
				case "queued", "starting", "opening", "waiting", "verifying", "ready", "ended", "failed":
					phase = legacy
				default:
					phase = "opening"
				}
			}
			interactive := phase == "waiting" || phase == "verifying"
			viewable, hasViewable := session["viewable"].(bool)
			needs, hasNeeds := session["needs_interaction"].(bool)
			var sessionExpires float64
			sessionExpires, _ = numberValue(session["expires_at"])
			r.mu.Lock()
			if id, ok := session["id"].(string); ok && id != "" {
				rec.SessionID = id
			}
			rec.Phase = phase
			if hasViewable {
				rec.Viewable = viewable
			} else {
				rec.Viewable = interactive
			}
			if hasNeeds {
				rec.NeedsInteraction = needs
			} else {
				rec.NeedsInteraction = interactive
			}
			if reason, ok := session["terminal_reason"].(string); ok {
				rec.TerminalReason = reason
			}
			if rec.State == "starting" {
				rec.State = "waiting"
			}
			if sessionExpires > rec.ExpiresAt {
				rec.ExpiresAt = sessionExpires
			}
			if sessionExpires > r.Now() {
				extended := time.Now().Add(time.Duration(sessionExpires-r.Now()+20) * time.Second)
				if extended.After(deadline) {
					deadline = extended
				}
			}
			r.mu.Unlock()
		}
		result := r.Backend.Result(rec.Token, rec.JobID)
		state, _ := result["state"].(string)
		if state == "done" {
			payload, _ := result["result"].(map[string]any)
			r.complete(rec, payload)
			return
		}
		if state == "error" {
			message, _ := result["error"].(string)
			if message == "" {
				message = "人工验证失败"
			}
			code, _ := result["error_code"].(string)
			finishState, finishCode := VerificationFailure(message, code)
			r.finish(rec, finishState, message, finishCode)
			return
		}
		r.mu.Lock()
		if rec.State == "starting" || rec.State == "waiting" {
			if rec.SessionID != "" {
				rec.State = "verifying"
			} else {
				rec.State = "waiting"
			}
		}
		r.mu.Unlock()
		time.Sleep(400 * time.Millisecond)
	}
	r.finish(rec, "expired", "人工验证等待超时", "timeout")
}

func (r *VerificationRegistry) scopeSession(rec *VerificationRecord) map[string]any {
	for _, session := range r.Backend.Status() {
		if scope, _ := session["scope"].(string); scope != rec.Scope {
			continue
		}
		phase, _ := session["phase"].(string)
		status, _ := session["status"].(string)
		if phase == "ended" || phase == "failed" || status == "ended" {
			continue
		}
		return session
	}
	return nil
}

// Complete mirrors _complete_verification: first page verified rows, paged
// continuation (bounded 25s / 15s per page) in the same browser, then
// import_verified (first-page snapshot) vs import_verified_board (complete).
func (r *VerificationRegistry) complete(rec *VerificationRecord, payload map[string]any) {
	if payload == nil {
		payload = map[string]any{}
	}
	content, _ := payload["response"].(string)
	finalURL, _ := payload["url"].(string)
	// Import callbacks are injected through the optional import hooks below.
	r.completeWithImporter(rec, content, finalURL)
}

// VerificationImporter writes validated pages to the ranking cache.
type VerificationImporter interface {
	VerifiedPageRows(source, period, content, rawURL string, page int, allowEmpty bool) ([]map[string]any, error)
	ImportVerified(source, period, content, rawURL string, page int, notBefore, pageReadAt *float64, operationID string) (map[string]any, error)
	ImportVerifiedBoard(source, period string, rows []map[string]any, rawURL, pageURL string, notBefore, pageReadAt *float64, operationID string) (map[string]any, error)
	StoredTimestamp(source, period string) *float64
}

// Importer is wired by the coordinator (RankingCache satisfies it).
var _ VerificationImporter = (*RankingCache)(nil)

func (r *VerificationRegistry) completeWithImporter(rec *VerificationRecord, content, finalURL string) {
	if r.Importer == nil {
		r.finish(rec, "failed", "人工验证页面写入失败，请重试", "verify_failed")
		return
	}
	// The moment this round's latest successful page came back from the
	// browser. A refresh that failed before it belongs to the same/older round
	// and is superseded by this verified read; a failure recorded after it is a
	// newer round and must stay visible.
	r.noteRead(rec)
	pageRows, err := r.Importer.VerifiedPageRows(rec.Source, rec.Period, content, finalURL, 1, false)
	if err != nil && isNotIndexedError(err) {
		// 195: right after a challenge clears the browser can hand back a
		// clean-but-unsettled shell (head+nav, 0 board rows). Re-navigate once
		// in the same verified scope and re-read before giving up; the browser
		// settle gate is the first line of defence, this is the backstop.
		log.Printf("[人工验证页面空壳重试] source=%s period=%s url=%s %s",
			rec.Source, rec.Period, finalURL, verificationPageDiagnostic(content))
		if newContent, newURL, ok := r.renavigateFirstPage(rec); ok {
			content, finalURL = newContent, newURL
			r.noteRead(rec)
			pageRows, err = r.Importer.VerifiedPageRows(rec.Source, rec.Period, content, finalURL, 1, false)
			log.Printf("[人工验证页面空壳重试结果] source=%s period=%s url=%s %s err=%v",
				rec.Source, rec.Period, finalURL, verificationPageDiagnostic(content), err)
		}
	}
	if err != nil {
		// Bounded diagnostic for "browser returned a page the parser cannot
		// read" failures (JavLibrary not_indexed triage): never cookie values
		// or page text, only URL/byte count/marker counts/hash.
		log.Printf("[人工验证页面解析失败] source=%s period=%s url=%s %s err=%v",
			rec.Source, rec.Period, finalURL, verificationPageDiagnostic(content), err)
		if IsSelectionError(err) {
			r.finish(rec, "failed", err.Error(), "unsupported")
		} else {
			code := "verify_failed"
			if src := sourceErrorOf(err); src != nil && src.Code != "" {
				code = src.Code
			}
			r.finish(rec, "failed", err.Error(), code)
		}
		return
	}
	complete := !PagedSources[rec.Source]
	rows := pageRows
	note := ""
	if PagedSources[rec.Source] && !r.normalWon(rec) {
		complete, rows, note = r.continueVerification(rec, pageRows)
	}
	r.mu.Lock()
	if isVerificationTerminal(rec.State) || rec.CancelRequested() {
		r.mu.Unlock()
		return
	}
	if r.normalWon(rec) {
		rec.State, rec.Error, rec.ErrorCode, rec.ImportScope = "done", "", "", "full"
		r.mu.Unlock()
		r.closeScope(rec)
		return
	}
	notBefore := rec.StartedClock
	operationID := rec.OperationID
	r.mu.Unlock()
	pageReadAt := r.lastRead(rec)
	var chart map[string]any
	if complete && PagedSources[rec.Source] {
		chart, err = r.Importer.ImportVerifiedBoard(rec.Source, rec.Period, rows, finalURL, "", &notBefore, &pageReadAt, operationID)
	} else {
		chart, err = r.Importer.ImportVerified(rec.Source, rec.Period, content, finalURL, 1, &notBefore, &pageReadAt, operationID)
	}
	r.mu.Lock()
	if err != nil {
		if IsSelectionError(err) {
			rec.State, rec.Error, rec.ErrorCode = "failed", err.Error(), "unsupported"
		} else {
			code := "verify_failed"
			if src := sourceErrorOf(err); src != nil && src.Code != "" {
				code = src.Code
			}
			rec.State, rec.Error, rec.ErrorCode = "failed", err.Error(), code
		}
	} else {
		importedScope := "full"
		if scope, _ := chart["import_scope"].(string); scope != "" {
			// The cache decides how the verified pages were stored (a newer round
			// failure keeps a full paged board as the snapshot).
			importedScope = scope
		} else if PagedSources[rec.Source] && !complete {
			importedScope = "first_page"
		}
		version, _ := chart["version"].(string)
		rec.State = "done"
		rec.Error = note
		if note != "" {
			rec.ErrorCode = "partial"
		} else {
			rec.ErrorCode = ""
		}
		rec.Version = version
		rec.ImportScope = importedScope
	}
	r.mu.Unlock()
	r.closeScope(rec)
}

func (r *VerificationRegistry) normalWon(rec *VerificationRecord) bool {
	newest := r.Importer.StoredTimestamp(rec.Source, rec.Period)
	return newest != nil && *newest > rec.StartedClock
}

// isNotIndexedError reports a clean page the parser found no board rows on
// (the 195 empty-shell case), as opposed to a challenge/selection/page error.
func isNotIndexedError(err error) bool {
	src := sourceErrorOf(err)
	return src != nil && src.Code == "not_indexed"
}

// renavigateFirstPage re-reads board page 1 in the same verified browser scope
// (one bounded retry for the 195 empty-shell case). It returns the fresh
// HTML/URL and ok=true only when a new page was actually fetched; any budget,
// cancel, challenge-again or read failure keeps the original parse result.
func (r *VerificationRegistry) renavigateFirstPage(rec *VerificationRecord) (string, string, bool) {
	if r.Backend == nil || rec.CancelRequested() || isVerificationTerminal(rec.State) {
		return "", "", false
	}
	remaining := rec.ExpiresAt - r.Now() - 5
	if remaining < 1 {
		return "", "", false
	}
	timeout := math.Min(20.0, remaining)
	url := RankingPageURL(rec.Source, rec.Period, 1)
	jobID, err := r.Backend.Start(rec.Token, url, timeout, map[string]any{})
	if err != nil {
		return "", "", false
	}
	state := r.waitPage(rec, jobID, timeout)
	if state.err != nil {
		return "", "", false
	}
	resp, _ := state.payload["response"].(string)
	pageURL, _ := state.payload["url"].(string)
	return resp, pageURL, true
}

func (r *VerificationRegistry) continueVerification(rec *VerificationRecord, firstRows []map[string]any) (bool, []map[string]any, string) {
	seen := map[string]bool{}
	rows := append([]map[string]any{}, firstRows...)
	for _, row := range firstRows {
		code, _ := row["code"].(string)
		seen[code] = true
	}
	pageSize := RankingPageSize[rec.Source]
	maxPages := RankingMaxPages[rec.Source]
	if maxPages < 1 {
		maxPages = 1
	}
	budget := math.Min(RankingVerificationContinueSeconds, math.Max(1.0, rec.ExpiresAt-r.Now()-5))
	deadline := time.Now().Add(time.Duration(budget * float64(time.Second)))
	page := 2
	note := ""
	complete := false
	for page <= maxPages {
		if rec.CancelRequested() || isVerificationTerminal(rec.State) {
			return false, rows, "人工验证已取消"
		}
		if r.normalWon(rec) {
			return false, rows, ""
		}
		if !time.Now().Before(deadline) {
			note = "仅恢复首页，第 " + itoa(page) + " 页续取超出时间预算"
			break
		}
		remaining := time.Until(deadline).Seconds()
		if remaining < 1 {
			note = "仅恢复首页，第 " + itoa(page) + " 页续取超出时间预算"
			break
		}
		payload, err := r.continuationPage(rec, page, deadline)
		if err != nil {
			if strings.Contains(err.Error(), "取消") {
				note = "人工验证已取消"
			} else if strings.Contains(err.Error(), "时间预算") {
				note = "仅恢复首页，第 " + itoa(page) + " 页续取超出时间预算"
			} else {
				note = "仅恢复首页，第 " + itoa(page) + " 页续取未完成"
			}
			break
		}
		resp, _ := payload["response"].(string)
		pageURL, _ := payload["url"].(string)
		pageRows, err := r.Importer.VerifiedPageRows(rec.Source, rec.Period, resp, pageURL, page, true)
		if err != nil {
			note = "仅恢复首页，第 " + itoa(page) + " 页未通过校验"
			break
		}
		r.noteRead(rec)
		fresh := []map[string]any{}
		for _, row := range pageRows {
			code, _ := row["code"].(string)
			if !seen[code] {
				fresh = append(fresh, row)
			}
		}
		if len(fresh) == 0 {
			complete = true
			break
		}
		for _, row := range fresh {
			code, _ := row["code"].(string)
			seen[code] = true
		}
		rows = append(rows, fresh...)
		if len(pageRows) < pageSize || page >= maxPages {
			complete = true
			break
		}
		page++
	}
	if page > maxPages {
		complete = true
	}
	return complete, rows, note
}

type pageWaitResult struct {
	payload map[string]any
	err     error
}

// continuationAttempts bounds how often one continuation page is requested in
// the verified browser. A single transient navigation failure must not
// downgrade a restored board to a first-page snapshot.
const continuationAttempts = 2

// continuationPage reads one more board page in the browser session the
// administrator just verified. Every attempt stays inside the same
// continuation budget and its bounded reason is logged: the public record only
// keeps the frozen "续取未完成" note, so the log is the only place that tells a
// challenge apart from a browser or budget failure.
func (r *VerificationRegistry) continuationPage(rec *VerificationRecord, page int, deadline time.Time) (map[string]any, error) {
	url := RankingPageURL(rec.Source, rec.Period, page)
	var lastErr error
	for attempt := 1; attempt <= continuationAttempts; attempt++ {
		if rec.CancelRequested() || isVerificationTerminal(rec.State) {
			return nil, newVerificationError("人工验证已取消")
		}
		remaining := time.Until(deadline).Seconds()
		if remaining < 1 {
			return nil, newVerificationError("后续榜单页面续取超出时间预算")
		}
		timeout := math.Max(1.0, math.Min(RankingVerificationPageSeconds, remaining))
		jobID, err := r.Backend.Start(rec.Token, url, timeout, map[string]any{})
		if err == nil {
			state := r.waitPage(rec, jobID, timeout)
			if state.err == nil {
				return state.payload, nil
			}
			err = state.err
		}
		lastErr = err
		if strings.Contains(err.Error(), "取消") {
			return nil, err
		}
		log.Printf("[人工验证续取失败] source=%s period=%s page=%d attempt=%d err=%v",
			rec.Source, rec.Period, page, attempt, err)
	}
	if lastErr == nil {
		lastErr = newVerificationError("后续榜单页面读取失败")
	}
	return nil, lastErr
}

func (r *VerificationRegistry) waitPage(rec *VerificationRecord, jobID string, timeout float64) pageWaitResult {
	deadline := time.Now().Add(time.Duration((timeout + 2) * float64(time.Second)))
	for time.Now().Before(deadline) {
		if rec.CancelRequested() || isVerificationTerminal(rec.State) {
			if session := r.scopeSession(rec); session != nil {
				if id, ok := session["id"].(string); ok && id != "" {
					r.Backend.Cancel(id)
				}
			}
			return pageWaitResult{err: newVerificationError("人工验证已取消")}
		}
		result := r.Backend.Result(rec.Token, jobID)
		state, _ := result["state"].(string)
		if state == "done" {
			payload, _ := result["result"].(map[string]any)
			if payload == nil {
				return pageWaitResult{err: newVerificationError("人工验证未返回有效页面")}
			}
			return pageWaitResult{payload: payload}
		}
		if state == "error" {
			message, _ := result["error"].(string)
			if message == "" {
				message = "后续榜单页面读取失败"
			}
			return pageWaitResult{err: newVerificationError(message)}
		}
		if session := r.scopeSession(rec); session != nil {
			needs, _ := session["needs_interaction"].(bool)
			status, _ := session["status"].(string)
			phase, hasPhase := session["phase"]
			if needs || (status == "waiting" && (!hasPhase || phase == nil || phase == "waiting")) {
				if id, ok := session["id"].(string); ok && id != "" {
					r.Backend.Cancel(id)
				}
				return pageWaitResult{err: newVerificationError("后续榜单页面再次要求人工验证，已停止续取")}
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	return pageWaitResult{err: newVerificationError("后续榜单页面读取超时")}
}

type verificationError struct{ msg string }

func (e *verificationError) Error() string  { return e.msg }
func newVerificationError(msg string) error { return &verificationError{msg: msg} }

func (r *VerificationRegistry) closeScope(rec *VerificationRecord) {
	if r.Backend != nil && rec.Scope != "" {
		_ = r.Backend.CloseScope(rec.Scope)
	}
}

// finish mirrors discovery_api._finish_verification.
func (r *VerificationRegistry) finish(rec *VerificationRecord, state, errMsg, code string) {
	r.mu.Lock()
	if isVerificationTerminal(rec.State) {
		r.mu.Unlock()
		return
	}
	rec.State = state
	rec.Error = errMsg
	rec.ErrorCode = code
	if state == "failed" || state == "expired" || state == "cancelled" {
		if code != "" {
			rec.TerminalReason = code
		} else if rec.TerminalReason == "" {
			rec.TerminalReason = state
		}
	}
	r.mu.Unlock()
	r.closeScope(rec)
}

// Public mirrors discovery_api._verification_public.
func (r *VerificationRegistry) Public(rec *VerificationRecord) map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return verificationPublicLocked(rec)
}

func verificationPublicLocked(rec *VerificationRecord) map[string]any {
	state := rec.State
	terminal := isVerificationTerminal(state)
	phase := rec.Phase
	if terminal {
		switch state {
		case "done":
			phase = "ready"
		case "failed":
			phase = "failed"
		default:
			phase = "ended"
		}
	}
	reason := rec.TerminalReason
	if reason == "" && (state == "failed" || state == "expired" || state == "cancelled") {
		if rec.ErrorCode != "" {
			reason = rec.ErrorCode
		} else {
			reason = state
		}
	}
	operationID := rec.OperationID
	if operationID == "" {
		operationID = rec.ID
	}
	viewable := false
	needs := false
	if !terminal {
		viewable = rec.Viewable
		needs = rec.NeedsInteraction
	}
	return map[string]any{
		"id": rec.ID, "operation_id": operationID, "state": state,
		"source": rec.Source, "period": rec.Period, "page": 1, "host": rec.Host,
		"session_id": rec.SessionID, "started_at": UtcTime(rec.CreatedAt),
		"expires_at": UtcTime(rec.ExpiresAt), "version": rec.Version,
		"import_scope": rec.ImportScope, "phase": phase, "viewable": viewable,
		"needs_interaction": needs, "terminal_reason": reason,
		"error": rec.Error, "error_code": rec.ErrorCode,
	}
}

// Find returns a public record or nil.
func (r *VerificationRegistry) Find(id string) map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec := r.records[id]
	if rec == nil {
		return nil
	}
	return verificationPublicLocked(rec)
}

// Cancel mirrors cancel_ranking_verification.
func (r *VerificationRegistry) Cancel(id string) (map[string]any, bool) {
	r.mu.Lock()
	rec := r.records[id]
	if rec == nil {
		r.mu.Unlock()
		return nil, false
	}
	if isVerificationTerminal(rec.State) {
		public := verificationPublicLocked(rec)
		r.mu.Unlock()
		return public, true
	}
	sessionID := rec.SessionID
	r.mu.Unlock()
	rec.RequestCancel()
	if sessionID != "" && r.Backend != nil {
		r.Backend.Cancel(sessionID)
	}
	r.finish(rec, "cancelled", "人工验证已取消", "cancelled")
	return r.Public(rec), true
}

// Supersede mirrors _supersede_verifications: a newer normal page wins over
// waiting manual verifications whose started_clock < fetched timestamp.
func (r *VerificationRegistry) Supersede(source, period string, fetched float64) {
	r.mu.Lock()
	var targets []*VerificationRecord
	for _, rec := range r.records {
		if rec.Source == source && rec.Period == period && !isVerificationTerminal(rec.State) && rec.StartedClock < fetched {
			targets = append(targets, rec)
		}
	}
	r.mu.Unlock()
	for _, rec := range targets {
		rec.RequestCancel()
		if rec.SessionID != "" && r.Backend != nil {
			r.Backend.Cancel(rec.SessionID)
		}
		r.finish(rec, "done", "", "")
	}
}

// AutoVerificationPayload mirrors _auto_verification_payload.
func AutoVerificationPayload(public map[string]any) map[string]any {
	page := public["page"]
	if page == nil {
		page = 1
	}
	operationID, _ := public["operation_id"].(string)
	if operationID == "" {
		operationID, _ = public["id"].(string)
	}
	viewable, _ := public["viewable"].(bool)
	needs, _ := public["needs_interaction"].(bool)
	textField := func(key string) string {
		v, _ := public[key].(string)
		return v
	}
	return map[string]any{
		"auto": true, "id": public["id"], "operation_id": operationID,
		"state": textField("state"), "phase": textField("phase"), "page": page,
		"session_id": textField("session_id"), "viewable": viewable,
		"needs_interaction": needs, "started_at": textField("started_at"),
		"expires_at": textField("expires_at"), "version": textField("version"),
		"import_scope": textField("import_scope"), "terminal_reason": textField("terminal_reason"),
		"error": textField("error"), "error_code": textField("error_code"),
	}
}

// MaybeAutoVerify only reattaches an already confirmed session on admin refresh.
// A challenge alone must never allocate a record, scope or browser job.
func (r *VerificationRegistry) MaybeAutoVerify(chart map[string]any) map[string]any {
	if code, _ := chart["error_code"].(string); code != "challenge" {
		return chart
	}
	available, ok := chart["verification"].(map[string]any)
	if !ok {
		return chart
	}
	if flag, _ := available["available"].(bool); !flag {
		return chart
	}
	source, _ := chart["source"].(string)
	period, _ := chart["period"].(string)
	r.mu.Lock()
	var public map[string]any
	for _, rec := range r.records {
		if rec.Source == source && rec.Period == period && !isVerificationTerminal(rec.State) {
			public = verificationPublicLocked(rec)
			break
		}
	}
	r.mu.Unlock()
	if public == nil {
		return chart
	}
	merged := map[string]any{}
	for k, v := range available {
		merged[k] = v
	}
	for k, v := range AutoVerificationPayload(public) {
		merged[k] = v
	}
	out := map[string]any{}
	for k, v := range chart {
		out[k] = v
	}
	out["verification"] = merged
	return out
}

// AttachVerification mirrors _attach_verification.
func AttachVerification(chart map[string]any) map[string]any {
	if code, _ := chart["error_code"].(string); code != "challenge" {
		return chart
	}
	source, _ := chart["source"].(string)
	period, _ := chart["period"].(string)
	if !ValidSourcePeriod(source, period) {
		return chart
	}
	url := RankingPageURL(source, period, 1)
	if url == "" {
		return chart
	}
	out := map[string]any{}
	for k, v := range chart {
		out[k] = v
	}
	out["verification"] = map[string]any{
		"available": true, "state": "pending_confirmation", "source": source, "period": period,
		"host": hostOf(url), "url": url,
	}
	return out
}

// SortedVerificationIDs returns record ids deterministically (helpers/tests).
func (r *VerificationRegistry) SortedVerificationIDs() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	ids := make([]string, 0, len(r.records))
	for id := range r.records {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

var _ = sync.Mutex{}
