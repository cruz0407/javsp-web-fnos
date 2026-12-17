package crawlkit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"javsp-go/internal/sidecar"
)

// Browser solve error kinds (match provider.Kind string values where applicable).
const (
	BrowserKindWebsite    = "website"
	BrowserKindChallenge  = "challenge_required"
	BrowserKindCredential = "credential"
	BrowserKindPermission = "permission"
	BrowserKindBlocked    = "blocked"
)

// BrowserSolveError mirrors the Python exception families raised by
// flaresolverr.solve/manual_solve without importing provider.
type BrowserSolveError struct {
	Kind   string
	Reason string
}

func (e *BrowserSolveError) Error() string { return e.Reason }

// ErrorKind satisfies crawlkit.KindedError.
func (e *BrowserSolveError) ErrorKind() string { return e.Kind }

// HTTPStatus satisfies crawlkit.KindedError.
func (e *BrowserSolveError) HTTPStatus() int { return 0 }

func browserWebsiteError(reason string) *BrowserSolveError {
	return &BrowserSolveError{Kind: BrowserKindWebsite, Reason: reason}
}

func browserChallengeError(reason string) *BrowserSolveError {
	return &BrowserSolveError{Kind: BrowserKindChallenge, Reason: reason}
}

func browserCredentialError(reason string) *BrowserSolveError {
	return &BrowserSolveError{Kind: BrowserKindCredential, Reason: reason}
}

func browserPermissionError(reason string) *BrowserSolveError {
	return &BrowserSolveError{Kind: BrowserKindPermission, Reason: reason}
}

func browserBlockedError(reason string) *BrowserSolveError {
	return &BrowserSolveError{Kind: BrowserKindBlocked, Reason: reason}
}

// SolveResult is a browser-provided page.
type SolveResult struct {
	StatusCode int
	URL        string
	Body       []byte
	Headers    http.Header
}

// Text returns the page body as UTF-8 text.
func (r *SolveResult) Text() string {
	if r == nil {
		return ""
	}
	return string(r.Body)
}

// BrowserPort abstracts FlareSolverr / manual browser / future Go browser.
type BrowserPort interface {
	Solve(ctx context.Context, targetURL string, timeoutSeconds int, proxy string, cookies map[string]any) (*SolveResult, error)
}

// FlareSolverrConfig configures the HTTP client for the FlareSolverr service.
type FlareSolverrConfig struct {
	Endpoint       string
	TimeoutSeconds int
	Proxy          string
	Client         *http.Client
	// SecretLookup/Headers are intentionally empty: cookies/proxy credentials
	// must never be echoed in errors (Python _service_call contract).
}

// FlareSolverr is the HTTP port to an external FlareSolverr container.
type FlareSolverr struct {
	Endpoint       string
	TimeoutSeconds int
	Proxy          string
	Client         *http.Client
}

// NewFlareSolverr validates the endpoint/proxy with sidecar parity helpers.
func NewFlareSolverr(cfg FlareSolverrConfig) (*FlareSolverr, error) {
	endpoint, err := sidecar.FlareSolverrServiceURL(cfg.Endpoint)
	if err != nil {
		return nil, browserWebsiteError(err.Error())
	}
	proxy, err := sidecar.BrowserProxyURL(cfg.Proxy)
	if err != nil {
		return nil, browserWebsiteError(err.Error())
	}
	timeout := cfg.TimeoutSeconds
	if timeout == 0 {
		timeout = 60
	}
	return &FlareSolverr{
		Endpoint: endpoint, TimeoutSeconds: timeout, Proxy: proxy, Client: cfg.Client,
	}, nil
}

func (f *FlareSolverr) client() *http.Client {
	if f.Client != nil {
		return f.Client
	}
	return &http.Client{
		Transport: &http.Transport{Proxy: nil},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// serviceCall mirrors flaresolverr._service_call (no redirects, no env proxy,
// bounded body, error messages never include body/cookies/proxy credentials).
func serviceCall(ctx context.Context, client *http.Client, method, endpoint string, payload any, headers map[string]string, challengeErrors bool) (map[string]any, error) {
	var body io.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return nil, browserWebsiteError("FlareSolverr 连接失败、超时或响应无效；请检查配套容器、地址与 Docker 网络")
		}
		body = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, browserWebsiteError("FlareSolverr 连接失败、超时或响应无效；请检查配套容器、地址与 Docker 网络")
	}
	if payload != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, browserWebsiteError("FlareSolverr 连接失败、超时或响应无效；请检查配套容器、地址与 Docker 网络")
	}
	defer response.Body.Close()
	data, readErr := ReadLimited(response.Body, MaxResponseBytes)
	if readErr != nil {
		return nil, browserWebsiteError("FlareSolverr 连接失败、超时或响应无效；请检查配套容器、地址与 Docker 网络")
	}
	if response.StatusCode != 200 {
		var parsed map[string]any
		_ = json.Unmarshal(data, &parsed)
		message := ""
		if parsed != nil {
			if value, ok := parsed["message"]; ok && value != nil {
				message = fmt.Sprint(value)
			}
		}
		if challengeErrors && message != "" && strings.Contains(strings.ToLower(message), "challenge") {
			if strings.Contains(strings.ToLower(message), "timeout") {
				return nil, browserChallengeError("FlareSolverr 在设定的浏览器等待时间内未通过站点挑战；请提高“浏览器等待秒数”或改用其他数据源")
			}
			return nil, browserChallengeError("FlareSolverr 未能通过站点挑战；请检查服务日志或改用其他数据源")
		}
		return nil, browserWebsiteError(fmt.Sprintf("FlareSolverr 服务 HTTP %d，请检查地址和容器状态", response.StatusCode))
	}
	var result map[string]any
	if err := json.Unmarshal(data, &result); err != nil || result == nil {
		return nil, browserWebsiteError("FlareSolverr 连接失败、超时或响应无效；请检查配套容器、地址与 Docker 网络")
	}
	return result, nil
}

func cfCookiePassthroughEnabled() bool {
	value := strings.ToLower(strings.TrimSpace(os.Getenv("JAVSP_CF_COOKIE_PASSTHROUGH")))
	if value == "" {
		return true
	}
	switch value {
	case "0", "false", "off", "no":
		return false
	}
	return true
}

func cookiePayload(name string, entry any, targetHost string) map[string]any {
	metadata, isMap := entry.(map[string]any)
	value := ""
	if isMap {
		if raw, ok := metadata["value"]; ok && raw != nil {
			value = fmt.Sprint(raw)
		}
	} else if entry != nil {
		value = fmt.Sprint(entry)
	}
	item := map[string]any{"name": name, "value": value, "domain": targetHost, "path": "/"}
	if isMap {
		if rawDomain, ok := metadata["domain"]; ok && rawDomain != nil {
			domain := strings.ToLower(strings.TrimSpace(fmt.Sprint(rawDomain)))
			bare := strings.TrimLeft(domain, ".")
			if bare != "" && (targetHost == bare || strings.HasSuffix(targetHost, "."+bare)) {
				item["domain"] = domain
			}
		}
		if rawPath, ok := metadata["path"]; ok && rawPath != nil {
			path := fmt.Sprint(rawPath)
			if strings.HasPrefix(path, "/") {
				item["path"] = path
			}
		}
	}
	return item
}

// payloadCookies mirrors flaresolverr._payload_cookies: bind cookies to the
// original host; only CookieCloud metadata carries CF clearance cookies.
func payloadCookies(targetURL string, cookies map[string]any) []map[string]any {
	if len(cookies) == 0 {
		return nil
	}
	parsed, err := url.Parse(targetURL)
	if err != nil {
		return nil
	}
	host := strings.ToLower(parsed.Hostname())
	names := make([]string, 0, len(cookies))
	for name := range cookies {
		names = append(names, name)
	}
	sort.Strings(names)
	result := make([]map[string]any, 0, len(names))
	for _, name := range names {
		entry := cookies[name]
		_, isMap := entry.(map[string]any)
		lowered := strings.ToLower(name)
		if lowered == "_cfuvid" || strings.HasPrefix(lowered, "__cf_chl") {
			continue
		}
		if lowered == "cf_clearance" || lowered == "__cf_bm" {
			if !isMap || !cfCookiePassthroughEnabled() {
				continue
			}
		}
		result = append(result, cookiePayload(name, entry, host))
	}
	return result
}

func remainingSecondsFromContext(ctx context.Context, defaultSeconds float64) float64 {
	if ctx == nil {
		return defaultSeconds
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		return defaultSeconds
	}
	remaining := time.Until(deadline).Seconds()
	if remaining < defaultSeconds {
		return remaining
	}
	return defaultSeconds
}

// Solve mirrors flaresolverr.solve for request.get.
func (f *FlareSolverr) Solve(ctx context.Context, targetURL string, timeoutSeconds int, proxy string, cookies map[string]any) (*SolveResult, error) {
	endpoint, err := sidecar.FlareSolverrServiceURL(f.Endpoint)
	if err != nil {
		return nil, browserWebsiteError(err.Error())
	}
	proxyURL, err := sidecar.BrowserProxyURL(proxy)
	if err != nil {
		return nil, browserWebsiteError(err.Error())
	}
	target, err := url.Parse(targetURL)
	if err != nil || (target.Scheme != "http" && target.Scheme != "https") ||
		target.Hostname() == "" || target.User != nil {
		return nil, browserWebsiteError("FlareSolverr 目标地址无效")
	}
	if timeoutSeconds == 0 {
		timeoutSeconds = f.TimeoutSeconds
	}
	if timeoutSeconds == 0 {
		timeoutSeconds = 60
	}
	limit := timeoutSeconds
	if limit < 5 {
		limit = 5
	}
	if limit > 60 {
		limit = 60
	}
	remaining := remainingSecondsFromContext(ctx, float64(limit+2))
	seconds := int(minFloat(float64(limit), remaining-2))
	if seconds < 1 {
		return nil, browserWebsiteError("FlareSolverr 剩余抓取时间不足，已停止浏览器请求")
	}
	payload := map[string]any{
		"cmd": "request.get", "url": targetURL, "maxTimeout": seconds * 1000,
	}
	if browserCookies := payloadCookies(targetURL, cookies); len(browserCookies) > 0 {
		payload["cookies"] = browserCookies
	}
	if proxyURL != "" {
		payload["proxy"] = map[string]any{"url": proxyURL}
	}
	callCtx, cancel := context.WithTimeout(ctx, time.Duration(seconds+15)*time.Second)
	defer cancel()
	data, err := serviceCall(callCtx, f.client(), http.MethodPost, endpoint, payload, nil, true)
	if err != nil {
		return nil, err
	}
	if status, _ := data["status"].(string); status != "ok" {
		return nil, browserChallengeError("FlareSolverr 未取得可用页面；请检查服务日志或使用其他数据源")
	}
	solution, ok := data["solution"].(map[string]any)
	if !ok {
		return nil, browserWebsiteError("FlareSolverr 响应缺少页面结果")
	}
	body, bodyOK := solution["response"].(string)
	statusRaw, statusExists := solution["status"]
	finalURL, urlOK := solution["url"].(string)
	status := 0
	switch value := statusRaw.(type) {
	case float64:
		if value == float64(int(value)) {
			status = int(value)
		}
	case int:
		status = value
	case json.Number:
		parsed, _ := value.Int64()
		status = int(parsed)
	}
	if !bodyOK || strings.TrimSpace(body) == "" || !statusExists || status == 0 || !urlOK {
		return nil, browserWebsiteError("FlareSolverr 返回空页面或无效结果")
	}
	final, err := url.Parse(finalURL)
	if err != nil || (final.Scheme != "http" && final.Scheme != "https") ||
		final.Hostname() == "" || final.User != nil {
		return nil, browserWebsiteError("FlareSolverr 返回无效页面地址")
	}
	path := strings.TrimRight(strings.ToLower(final.Path), "/")
	switch path {
	case "/login", "/signin", "/sign_in", "/users/sign_in", "/doc/driver-verify":
		return nil, browserCredentialError("浏览器返回登录或年龄确认页，请更新对应域名 Cookie 或完成站点验证")
	case "/pay", "/payments", "/subscribe":
		return nil, browserPermissionError("浏览器返回订阅或权限页面，当前账号无法读取影片资料")
	}
	if status == 429 {
		return nil, browserBlockedError("FlareSolverr 访问目标网站受到限流（HTTP 429），停止重试")
	}
	headers := http.Header{"Content-Type": []string{"text/html; charset=utf-8"}}
	if status < 200 || status >= 300 || IsChallenge(status, headers, body) {
		return nil, browserChallengeError("FlareSolverr 返回的页面仍被拦截或验证未完成，未交给影片解析器")
	}
	return &SolveResult{StatusCode: status, URL: finalURL, Body: []byte(body), Headers: headers}, nil
}

func minFloat(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}

// Health mirrors flaresolverr.health.
func (f *FlareSolverr) Health(ctx context.Context) (map[string]any, error) {
	endpoint, err := sidecar.FlareSolverrServiceURL(f.Endpoint)
	if err != nil {
		return nil, browserWebsiteError(err.Error())
	}
	root := strings.TrimSuffix(endpoint, "/v1") + "/"
	callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	data, err := serviceCall(callCtx, f.client(), http.MethodGet, root, nil, nil, false)
	if err != nil {
		return nil, err
	}
	version, ok := data["version"].(string)
	if msg, _ := data["msg"].(string); msg != "FlareSolverr is ready!" || !ok {
		return nil, browserWebsiteError("目标服务未返回 FlareSolverr 就绪状态，请检查服务地址")
	}
	if len(version) > 80 {
		version = version[:80]
	}
	return map[string]any{"ok": true, "version": version}, nil
}

// ManualBrowserConfig configures the Python manual-browser loopback port.
type ManualBrowserConfig struct {
	URL            string
	Token          string
	TimeoutSeconds int
	Proxy          string
	Client         *http.Client
}

// ManualBrowser is the HTTP port to javsp_web's manual browser service
// (POST /api/manual-browser/internal/fetch + GET .../result/{job_id}).
type ManualBrowser struct {
	URL            string
	Token          string
	TimeoutSeconds int
	Proxy          string
	Client         *http.Client
	mu             sync.Mutex
	verified       map[string]bool
}

// NewManualBrowser builds the manual-browser HTTP port.
func NewManualBrowser(cfg ManualBrowserConfig) *ManualBrowser {
	timeout := cfg.TimeoutSeconds
	if timeout == 0 {
		timeout = 180
	}
	return &ManualBrowser{
		URL: cfg.URL, Token: cfg.Token, TimeoutSeconds: timeout,
		Proxy: cfg.Proxy, Client: cfg.Client, verified: map[string]bool{},
	}
}

func (m *ManualBrowser) client() *http.Client {
	if m.Client != nil {
		return m.Client
	}
	return &http.Client{
		Transport: &http.Transport{Proxy: nil},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

var manualJobIDRE = regexp.MustCompile(`^[\w-]+$`)

func (m *ManualBrowser) verifyEndpoint(targetURL string) (*url.URL, string, error) {
	if strings.TrimSpace(m.Token) == "" {
		return nil, "", browserWebsiteError("人工验证需要在更新后的 Web 面板任务或爬虫测试中运行")
	}
	parsed, err := url.Parse(m.URL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") ||
		parsed.Hostname() != "127.0.0.1" || parsed.Path != "/api/manual-browser/internal/fetch" {
		return nil, "", browserWebsiteError("人工验证需要在更新后的 Web 面板任务或爬虫测试中运行")
	}
	target, err := url.Parse(targetURL)
	if err != nil || (target.Scheme != "http" && target.Scheme != "https") || target.Hostname() == "" {
		return nil, "", browserWebsiteError("人工验证返回无效网址")
	}
	return parsed, strings.ToLower(target.Hostname()), nil
}

// Solve mirrors flaresolverr.manual_solve with polling until done/error or
// context cancellation.
func (m *ManualBrowser) Solve(ctx context.Context, targetURL string, networkTimeout int, cookies map[string]any) (*SolveResult, error) {
	endpoint, targetHost, err := m.verifyEndpoint(targetURL)
	if err != nil {
		return nil, err
	}
	if networkTimeout == 0 {
		networkTimeout = m.TimeoutSeconds
	}
	limit := networkTimeout
	if limit > 310 {
		limit = 310
	}
	remaining := remainingSecondsFromContext(ctx, float64(limit+5))
	seconds := int(minFloat(float64(limit), remaining-5))
	if seconds < 1 {
		return nil, browserWebsiteError("剩余任务时间不足，无法等待人工验证")
	}
	headers := map[string]string{"X-Javsp-Browser-Token": m.Token}
	postCtx, cancel := context.WithTimeout(ctx, time.Duration(seconds+5)*time.Second)
	defer cancel()
	data, err := serviceCall(postCtx, m.client(), http.MethodPost, endpoint.String(), map[string]any{
		"url": targetURL, "timeout": seconds, "cookies": cookies, "proxy": m.Proxy,
	}, headers, false)
	if err != nil {
		return nil, err
	}
	jobID, _ := data["job_id"].(string)
	if jobID == "" || !manualJobIDRE.MatchString(jobID) {
		return nil, browserWebsiteError("人工验证服务未返回请求编号")
	}
	resultEndpoint := strings.TrimSuffix(endpoint.String(), "/fetch") + "/result/" + jobID
	for {
		if err := CheckDeadline(ctx); err != nil {
			return nil, browserWebsiteError("剩余任务时间不足，无法等待人工验证")
		}
		pollCtx, pollCancel := context.WithTimeout(ctx, 5*time.Second)
		data, err := serviceCall(pollCtx, m.client(), http.MethodGet, resultEndpoint, nil, headers, false)
		pollCancel()
		if err != nil {
			return nil, err
		}
		state, _ := data["state"].(string)
		switch state {
		case "error":
			reason := "人工验证失败"
			if value, ok := data["error"]; ok && value != nil && fmt.Sprint(value) != "" {
				reason = fmt.Sprint(value)
			}
			return nil, browserBlockedError(reason)
		case "done":
			result, _ := data["result"].(map[string]any)
			body, _ := result["response"].(string)
			finalURL, _ := result["url"].(string)
			if strings.TrimSpace(body) == "" || finalURL == "" {
				return nil, browserWebsiteError("人工验证未返回有效页面")
			}
			final, err := url.Parse(finalURL)
			if err != nil || (final.Scheme != "http" && final.Scheme != "https") || final.Hostname() == "" {
				return nil, browserWebsiteError("人工验证返回无效网址")
			}
			if strings.ToLower(final.Hostname()) != targetHost {
				return nil, browserBlockedError("人工验证跳转到其他网站，已停止解析以隔离登录 Cookie")
			}
			headers := http.Header{"Content-Type": []string{"text/html; charset=utf-8"}}
			if IsChallenge(200, headers, body) {
				return nil, browserBlockedError("人工验证仍未完成")
			}
			m.mu.Lock()
			m.verified[strings.ToLower(m.Token)+"|"+targetHost] = true
			m.mu.Unlock()
			return &SolveResult{StatusCode: 200, URL: finalURL, Body: []byte(body), Headers: headers}, nil
		case "pending":
			if err := DeadlineSleep(ctx, 0.5); err != nil {
				return nil, browserWebsiteError("剩余任务时间不足，无法等待人工验证")
			}
		default:
			return nil, browserWebsiteError("人工验证服务状态无效")
		}
	}
}

// Page mirrors manual_page: after a host was verified in this browser session,
// subsequent pages go through the same manual browser.
func (m *ManualBrowser) Page(ctx context.Context, targetURL string) (*SolveResult, error) {
	parsed, err := url.Parse(targetURL)
	if err != nil || parsed.Hostname() == "" {
		return nil, nil
	}
	key := strings.ToLower(m.Token) + "|" + strings.ToLower(parsed.Hostname())
	m.mu.Lock()
	verified := m.verified[key]
	m.mu.Unlock()
	if !verified {
		return nil, nil
	}
	return m.Solve(ctx, targetURL, m.TimeoutSeconds, nil)
}

// FlareSolverrSeconds exposes sidecar's timeout clamp helper (tests/future use).
func FlareSolverrSeconds(timeoutSeconds int, remaining float64) int {
	return sidecar.FlareSolverrSeconds(timeoutSeconds, remaining)
}

// ParseStatusCode parses a status field from JSON (helper for tests).
func ParseStatusCode(value any) int {
	switch v := value.(type) {
	case float64:
		return int(v)
	case int:
		return v
	case string:
		parsed, _ := strconv.Atoi(v)
		return parsed
	}
	return 0
}

// ErrManualDeferred mirrors ManualVerificationDeferred sentinel if callers need errors.Is.
var ErrManualDeferred = errors.New("manual verification deferred")
