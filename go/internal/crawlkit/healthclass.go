// Package crawlkit contains generic scraping primitives with no site knowledge:
// HTTP client factory, challenge detection, health classification, budgets,
// downloads, HTML helpers, CookieCloud store and FlareSolverr/browser ports.
package crawlkit

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"javsp-go/internal/sidecar"
)

// Status vocabulary shared with vendor/JavSP/javsp/web/health.py.
var StatusText = map[string]string{
	"ok":                 "正常",
	"not_found":          "可达但未收录",
	"invalid_response":   "可达但内容异常",
	"duplicate":          "可达但结果重复",
	"timeout":            "超时",
	"dns_error":          "DNS 解析失败",
	"tls_error":          "TLS/证书校验失败",
	"network_error":      "网络不可达",
	"http_error":         "HTTP 错误",
	"blocked":            "被反爬拦截",
	"ip_banned":          "IP 被封禁（需换代理 IP）",
	"geo_blocked":        "地区版权封锁（需换地区代理）",
	"challenge_required": "需人机验证（浏览器可过）",
	"client_rendered":    "前端渲染，无法静态刮削",
	"source_defunct":     "站点已失效或非番号库",
	"credential_error":   "缺少登录/API 凭据",
	"other":              "其他错误",
	"inconclusive":       "未判定（探活预算不足）",
	"skipped":            "已跳过",
	"unchecked":          "未检查",
}

var ChannelFailures = map[string]bool{
	"timeout": true, "dns_error": true, "tls_error": true, "network_error": true,
	"http_error": true, "blocked": true, "ip_banned": true, "geo_blocked": true,
	"challenge_required": true, "client_rendered": true, "source_defunct": true,
	"credential_error": true, "other": true,
}

var HealthyStatuses = map[string]bool{
	"ok": true, "not_found": true, "invalid_response": true, "duplicate": true,
}

var NeutralStatuses = map[string]bool{"inconclusive": true}

var PermanentUnusable = map[string]bool{
	"client_rendered": true, "source_defunct": true,
}

var UnusableStatuses = map[string]bool{
	"ip_banned": true, "geo_blocked": true, "challenge_required": true,
	"client_rendered": true, "source_defunct": true, "credential_error": true,
}

var Severity = map[string]int{
	"ip_banned": 1, "challenge_required": 2, "credential_error": 2, "inconclusive": 2,
	"other": 2, "blocked": 3, "geo_blocked": 3, "tls_error": 4, "http_error": 4,
	"network_error": 5, "dns_error": 6, "timeout": 7, "invalid_response": 8,
	"duplicate": 9, "not_found": 10, "client_rendered": 11, "source_defunct": 12,
	"skipped": 13, "unchecked": 14, "ok": 99,
}

var (
	codeMismatchRE   = regexp.MustCompile(`(?i)Invalid\s+\w+\s+number`)
	geoBlockRE       = regexp.MustCompile(`(?i)copyright restrictions|prohibited in the country|access to this site is prohibited|your (?:internet|network) is located|版權限制|版權限製|版权限制|版權地區|地區版權|地区版权|禁止了你的網路|屏蔽了来自日本地区`)
	ipBanRE          = regexp.MustCompile(`(?i)error\s*1005|has banned the autonomous system|you have been blocked|your ip (?:address )?(?:has been|is) (?:blocked|banned)|ip\s*(?:地址)?\s*(?:已被|被|遭)?\s*(?:封禁|封锁|封鎖|禁止)`)
	challengeRE      = regexp.MustCompile(`(?i)just a moment\.\.\.|enable javascript and cookies to continue|cf_chl_opt|cf-mitigated|正在进行安全验证|验证您不是自动程序|安全服务防护|cloudflare\s*检测|cloudflare.*(?:challenge|验证)|flaresolverr.*(?:挑战|验证)|站点挑战|人工验证`)
	clientRenderedRE = regexp.MustCompile(`(?i)前端渲染|纯前端|client[- ]rendered|javascript.*(?:渲染|render)|空壳页|empty shell`)
	sourceDefunctRE  = regexp.MustCompile(`(?i)站点已失效|站点已(?:停止服务|关停|关闭|下线)|已关站|不是番号库|非番号库|域名(?:已)?(?:过期|失效)|domain (?:expired|parked)|site (?:is )?(?:defunct|down|retired)`)
)

type evidencePattern struct {
	re     *regexp.Regexp
	status string
}

// EvidencePatterns keeps the same precedence as health._EVIDENCE_PATTERNS.
var EvidencePatterns = []evidencePattern{
	{ipBanRE, "ip_banned"},
	{geoBlockRE, "geo_blocked"},
	{challengeRE, "challenge_required"},
	{clientRenderedRE, "client_rendered"},
	{sourceDefunctRE, "source_defunct"},
}

var dnsMarkers = []string{
	"name or service not known", "nodename nor servname", "getaddrinfo failed",
	"temporary failure in name resolution",
}

// SanitizeReason mirrors health.sanitize_reason (via the sidecar port).
func SanitizeReason(text string, limit int) string {
	return sidecar.SanitizeReason(text, limit)
}

func truncateRunes(value string, limit int) string {
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit])
}

// ClassifyResponse mirrors health.classify_response: classify a 403 response
// body/header combination (ip_banned/geo/challenge/client_rendered/source_defunct).
func ClassifyResponse(statusCode int, headers http.Header, body string) string {
	header := ""
	if headers != nil {
		header = strings.ToLower(strings.TrimSpace(headers.Get("cf-mitigated")))
	}
	text := truncateRunes(body, 8192)
	if header != "" {
		text = "cf-mitigated: " + header + "\n" + text
	}
	if strings.TrimSpace(text) == "" {
		return ""
	}
	for _, pattern := range EvidencePatterns {
		if pattern.re.MatchString(text) {
			return pattern.status
		}
	}
	return ""
}

// ClassifyReason mirrors health.classify_reason.
func ClassifyReason(reason string, statusCode int, exceptionType string) string {
	if codeMismatchRE.MatchString(reason) {
		return "not_found"
	}
	for _, pattern := range EvidencePatterns {
		if pattern.re.MatchString(reason) {
			return pattern.status
		}
	}
	switch exceptionType {
	case "Timeout", "ConnectTimeout", "ReadTimeout", "ConnectionTimeout":
		return "timeout"
	}
	if statusCode == 408 {
		return "timeout"
	}
	switch exceptionType {
	case "SSLError":
		return "tls_error"
	case "ProxyError":
		return "network_error"
	case "ConnectionError", "NewConnectionError", "MaxRetryError":
		lower := strings.ToLower(reason)
		for _, marker := range dnsMarkers {
			if strings.Contains(lower, marker) {
				return "dns_error"
			}
		}
		return "network_error"
	case "ProtocolError", "IncompleteRead":
		return "network_error"
	case "HTTPError", "WebsiteError":
		if statusCode == 404 || statusCode == 410 {
			return "not_found"
		}
		return "http_error"
	case "MovieNotFoundError":
		return "not_found"
	case "MovieDuplicateError":
		return "duplicate"
	case "CredentialError":
		return "credential_error"
	case "BrowserChallengeError":
		return "challenge_required"
	case "SiteBlocked", "SitePermissionError", "PermissionError", "BlockedError":
		return "blocked"
	case "IndexError", "KeyError", "AttributeError", "ValueError", "TypeError":
		return "invalid_response"
	}
	if statusCode == 404 || statusCode == 410 {
		return "not_found"
	}
	if statusCode == 401 || statusCode == 403 {
		return "blocked"
	}
	if statusCode >= 400 {
		return "http_error"
	}
	return "other"
}

// EventStatus mirrors health.event_status.
func EventStatus(status, reason, healthStatus string) string {
	if status == "running" || status == "retrying" || status == "start" {
		return ""
	}
	if explicit := strings.TrimSpace(healthStatus); explicit != "" {
		return explicit
	}
	switch status {
	case "success":
		return "ok"
	case "not_found":
		return "not_found"
	case "duplicate":
		return "duplicate"
	case "timeout":
		return "timeout"
	case "skipped":
		return "skipped"
	}
	if status == "failed" || status == "error" {
		return ClassifyReason(reason, 0, "")
	}
	return ""
}

// KindedError lets a provider error expose its canonical kind without crawlkit
// importing the provider package.
type KindedError interface {
	error
	ErrorKind() string
	HTTPStatus() int
}

// HTTPStatusKindedError also exposes retryability when available.
type retryableError interface {
	RetryableError() bool
}

// ClassifyException mirrors health.classify_exception for Go error values.
func ClassifyException(err error) string {
	if err == nil {
		return "other"
	}
	reason := err.Error()
	if codeMismatchRE.MatchString(reason) {
		return "not_found"
	}
	for _, pattern := range EvidencePatterns {
		if pattern.re.MatchString(reason) {
			return pattern.status
		}
	}
	var statusErr *HTTPStatusError
	if errors.As(err, &statusErr) {
		if statusErr.TLSFailure {
			return "tls_error"
		}
		if statusErr.StatusCode == 403 {
			if byBody := ClassifyResponse(statusErr.StatusCode, statusErr.Headers, string(statusErr.Body)); byBody != "" {
				return byBody
			}
		}
		switch {
		case statusErr.StatusCode == 404 || statusErr.StatusCode == 410:
			return "not_found"
		case statusErr.StatusCode == 401 || statusErr.StatusCode == 403:
			return "blocked"
		case statusErr.StatusCode >= 400:
			return "http_error"
		default:
			return "invalid_response"
		}
	}
	var kinded KindedError
	if errors.As(err, &kinded) {
		switch kinded.ErrorKind() {
		case "not_found":
			return "not_found"
		case "duplicate":
			return "duplicate"
		case "credential":
			return "credential_error"
		case "challenge_required":
			return "challenge_required"
		case "blocked", "permission":
			return "blocked"
		case "website":
			if kinded.HTTPStatus() == 404 || kinded.HTTPStatus() == 410 {
				return "not_found"
			}
			return "http_error"
		case "invalid_response":
			return "invalid_response"
		case "manual_deferred":
			return "skipped"
		case "network":
			return classifyNetworkError(err, reason, kinded.HTTPStatus())
		case "other":
			if kinded.HTTPStatus() >= 400 {
				return ClassifyReason(reason, kinded.HTTPStatus(), "")
			}
			return "other"
		}
	}
	if status := classifyNetworkError(err, reason, 0); status != "other" {
		return status
	}
	// Python maps parse-time IndexError/KeyError/AttributeError/ValueError/TypeError
	// to invalid_response. Go parse helpers signal those through website errors;
	// generic runtime failures stay "other" like Python RuntimeError.
	return "other"
}

func classifyNetworkError(err error, reason string, statusCode int) string {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrNetworkDeadline) {
		return "timeout"
	}
	if statusCode == 408 {
		return "timeout"
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return "dns_error"
	}
	if isTLSError(err) {
		return "tls_error"
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "timeout"
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		if urlErr.Timeout() {
			return "timeout"
		}
		if isTLSError(urlErr.Err) {
			return "tls_error"
		}
		var dns *net.DNSError
		if errors.As(urlErr.Err, &dns) {
			return "dns_error"
		}
	}
	lower := strings.ToLower(reason)
	for _, marker := range dnsMarkers {
		if strings.Contains(lower, marker) {
			return "dns_error"
		}
	}
	if isTLSError(err) || strings.Contains(lower, "tls:") || strings.Contains(lower, "x509:") {
		return "tls_error"
	}
	if errors.Is(err, context.Canceled) {
		return "network_error"
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return "network_error"
	}
	if strings.Contains(lower, "connection refused") || strings.Contains(lower, "connection reset") ||
		strings.Contains(lower, "broken pipe") || strings.Contains(lower, "eof") ||
		strings.Contains(lower, "network is unreachable") || strings.Contains(lower, "no route to host") ||
		strings.Contains(lower, "proxyconnect") {
		return "network_error"
	}
	// An error already tagged with a network kind but carrying no transport
	// details still classifies as network_error (e.g. proxy errors).
	if _, ok := err.(interface{ ErrorKind() string }); ok {
		return "network_error"
	}
	return "other"
}

func isTLSError(err error) bool {
	if err == nil {
		return false
	}
	var unknownAuthority x509.UnknownAuthorityError
	if errors.As(err, &unknownAuthority) {
		return true
	}
	var hostnameErr x509.HostnameError
	if errors.As(err, &hostnameErr) {
		return true
	}
	var invalidCert x509.CertificateInvalidError
	if errors.As(err, &invalidCert) {
		return true
	}
	var verification *tls.CertificateVerificationError
	if errors.As(err, &verification) {
		return true
	}
	var recordHeader tls.RecordHeaderError
	if errors.As(err, &recordHeader) {
		return true
	}
	var alert tls.AlertError
	if errors.As(err, &alert) {
		return true
	}
	return false
}

// IsTLSFailure reports whether err is a non-retryable TLS/certificate failure.
func IsTLSFailure(err error) bool { return isTLSError(err) }

// ReadLimited reads up to limit bytes from r and errors when the body exceeds it.
func ReadLimited(r io.Reader, limit int64) ([]byte, error) {
	if limit <= 0 {
		limit = MaxResponseBytes
	}
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("Response exceeds maximum allowed size")
	}
	return data, nil
}
