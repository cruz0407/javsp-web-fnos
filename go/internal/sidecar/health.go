package sidecar

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"javsp-go/internal/contracts/pyjson"
)

// Channel health circuit breaker constants (source_health.py + vendor health).
const (
	FailureThreshold   = 2
	TrialReuseSeconds  = 5.0
	BreakerClosed      = "closed"
	BreakerOpen        = "open"
	BreakerHalfOpen    = "half_open"
	HealthStateFile    = "channel-health.json"
	HealthSkipFile     = "channel-health-skip.json"
	HealthStateVersion = 1
)

var HealthStatusText = map[string]string{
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

var HealthChannelFailures = map[string]bool{
	"timeout": true, "dns_error": true, "tls_error": true, "network_error": true,
	"http_error": true, "blocked": true, "ip_banned": true, "geo_blocked": true,
	"challenge_required": true, "client_rendered": true, "source_defunct": true,
	"credential_error": true, "other": true,
}

var HealthHealthyStatuses = map[string]bool{
	"ok": true, "not_found": true, "invalid_response": true, "duplicate": true,
}

var HealthNeutralStatuses = map[string]bool{"inconclusive": true}

var HealthPermanentUnusable = map[string]bool{
	"client_rendered": true, "source_defunct": true,
}

var HealthUnusableStatuses = map[string]bool{
	"ip_banned": true, "geo_blocked": true, "challenge_required": true,
	"client_rendered": true, "source_defunct": true, "credential_error": true,
}

var HealthSeverity = map[string]int{
	"ip_banned": 1, "challenge_required": 2, "credential_error": 2, "inconclusive": 2,
	"other": 2, "blocked": 3, "geo_blocked": 3, "tls_error": 4, "http_error": 4,
	"network_error": 5, "dns_error": 6, "timeout": 7, "invalid_response": 8,
	"duplicate": 9, "not_found": 10, "client_rendered": 11, "source_defunct": 12,
	"skipped": 13, "unchecked": 14, "ok": 99,
}

var (
	healthSourceNameRE = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	codeMismatchRE     = regexp.MustCompile(`(?i)Invalid\s+\w+\s+number`)
	geoBlockRE         = regexp.MustCompile(`(?i)copyright restrictions|prohibited in the country|access to this site is prohibited|your (?:internet|network) is located|版權限制|版權限製|版权限制|版權地區|地區版權|地区版权|禁止了你的網路|屏蔽了来自日本地区`)
	ipBanRE            = regexp.MustCompile(`(?i)error\s*1005|has banned the autonomous system|you have been blocked|your ip (?:address )?(?:has been|is) (?:blocked|banned)|ip\s*(?:地址)?\s*(?:已被|被|遭)?\s*(?:封禁|封锁|封鎖|禁止)`)
	challengeRE        = regexp.MustCompile(`(?i)just a moment\.\.\.|enable javascript and cookies to continue|cf_chl_opt|cf-mitigated|正在进行安全验证|验证您不是自动程序|安全服务防护|cloudflare\s*检测|cloudflare.*(?:challenge|验证)|flaresolverr.*(?:挑战|验证)|站点挑战|人工验证`)
	clientRenderedRE   = regexp.MustCompile(`(?i)前端渲染|纯前端|client[- ]rendered|javascript.*(?:渲染|render)|空壳页|empty shell`)
	sourceDefunctRE    = regexp.MustCompile(`(?i)站点已失效|站点已(?:停止服务|关停|关闭|下线)|已关站|不是番号库|非番号库|域名(?:已)?(?:过期|失效)|domain (?:expired|parked)|site (?:is )?(?:defunct|down|retired)`)
	healthSanitizeURL1 = regexp.MustCompile(`\b[a-zA-Z][a-zA-Z0-9+.-]*://\S+`)
	healthSanitizeURL2 = regexp.MustCompile(`(?:^|[^:])//[^\s'"<>]+`)
	healthSanitizeURL3 = regexp.MustCompile(`(^|[^\w:])/[^\s'"<>?]*\?[^\s'"<>]+`)
	healthSanitizeKV   = regexp.MustCompile(`(?i)\b([a-z0-9_-]*(?:token|secret|session|sess|passwd|password|auth|cookie|key|sig|signature|phpsessid)[a-z0-9_-]*)=[^&\s'"<>]+`)
	healthSanitizeHost = regexp.MustCompile(`(?i)\b(host|proxy|server)='[^']*'(?:\s*,\s*port=\d+)?`)
	healthSanitizeIP   = regexp.MustCompile(`(^|[^\w.])((?:\d{1,3}\.){3}\d{1,3}(?::\d+)?)([^\w.]|$)`)
)

var healthEvidencePatterns = []struct {
	re     *regexp.Regexp
	status string
}{
	{ipBanRE, "ip_banned"},
	{geoBlockRE, "geo_blocked"},
	{challengeRE, "challenge_required"},
	{clientRenderedRE, "client_rendered"},
	{sourceDefunctRE, "source_defunct"},
}

// SanitizeReason collapses an exception into one display line without URLs or
// credentials (vendor javsp.web.health.sanitize_reason).
func SanitizeReason(text string, limit int) string {
	if text == "" {
		return ""
	}
	if limit <= 0 {
		limit = 180
	}
	value := healthSanitizeURL1.ReplaceAllString(text, "<url>")
	value = healthSanitizeURL2.ReplaceAllStringFunc(value, func(m string) string {
		if strings.HasPrefix(m, "//") {
			return "<url>"
		}
		return m[:1] + "<url>"
	})
	value = healthSanitizeURL3.ReplaceAllStringFunc(value, func(m string) string {
		idx := strings.IndexByte(m, '/')
		if idx >= 0 && idx+1 < len(m) && m[idx] == '/' && m[idx+1] == '/' {
			return m
		}
		prefix := ""
		if idx > 0 {
			prefix = m[:idx]
		}
		return prefix + "<url+query>"
	})
	value = healthSanitizeKV.ReplaceAllString(value, "${1}=<redacted>")
	value = healthSanitizeHost.ReplaceAllStringFunc(value, func(m string) string {
		idx := strings.IndexByte(m, '=')
		return m[:idx] + "=<addr>"
	})
	value = healthSanitizeIP.ReplaceAllString(value, "${1}<ip>${3}")
	value = strings.Join(strings.Fields(value), " ")
	if len(value) > limit {
		value = value[:limit]
	}
	return value
}

// ClassifyReason maps textual evidence (worker events, probe reasons) to a
// health status (vendor health.classify_reason).
func ClassifyReason(reason string, statusCode int, exceptionType string) string {
	if codeMismatchRE.MatchString(reason) {
		return "not_found"
	}
	for _, p := range healthEvidencePatterns {
		if p.re.MatchString(reason) {
			return p.status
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
		for _, marker := range []string{"name or service not known", "nodename nor servname", "getaddrinfo failed", "temporary failure in name resolution"} {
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
	case "SiteBlocked", "SitePermissionError":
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

// EventStatus resolves one terminal worker event to a health status (”=ignore).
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

// HealthSettings mirrors source_health.DEFAULT_SETTINGS.
type HealthSettings struct {
	AutoProbeEnabled     bool `json:"auto_probe_enabled"`
	ProbeIntervalSeconds int  `json:"probe_interval_seconds"`
	ProbeTimeoutSeconds  int  `json:"probe_timeout_seconds"`
	ProbeConcurrency     int  `json:"probe_concurrency"`
	CooldownSeconds      int  `json:"cooldown_seconds"`
	CooldownMaxSeconds   int  `json:"cooldown_max_seconds"`
}

func DefaultHealthSettings() HealthSettings {
	return HealthSettings{
		AutoProbeEnabled: true, ProbeIntervalSeconds: 300, ProbeTimeoutSeconds: 20,
		ProbeConcurrency: 3, CooldownSeconds: 60, CooldownMaxSeconds: 900,
	}
}

func clampInt(v, low, high int) int {
	if v < low {
		return low
	}
	if v > high {
		return high
	}
	return v
}

func NormalizeHealthSettings(settings HealthSettings) HealthSettings {
	settings.ProbeIntervalSeconds = clampInt(settings.ProbeIntervalSeconds, 30, 86400)
	settings.ProbeTimeoutSeconds = clampInt(settings.ProbeTimeoutSeconds, 3, 120)
	settings.ProbeConcurrency = clampInt(settings.ProbeConcurrency, 1, 8)
	settings.CooldownSeconds = clampInt(settings.CooldownSeconds, 5, 86400)
	settings.CooldownMaxSeconds = clampInt(settings.CooldownMaxSeconds, 5, 604800)
	if settings.CooldownMaxSeconds < settings.CooldownSeconds {
		settings.CooldownMaxSeconds = settings.CooldownSeconds
	}
	return settings
}

// healthRecord JSON field names mirror source_health._new_record exactly.
type healthRecord struct {
	Source              string  `json:"source"`
	Status              string  `json:"status"`
	Reason              string  `json:"reason"`
	StatusCode          int     `json:"status_code"`
	Breaker             string  `json:"breaker"`
	ConsecutiveFailures int     `json:"consecutive_failures"`
	Trips               int     `json:"trips"`
	CheckedAt           string  `json:"checked_at"`
	CheckedTS           float64 `json:"checked_ts"`
	OpenedAt            float64 `json:"opened_at"`
	LastProbeAt         string  `json:"last_probe_at"`
	LastProbeTS         float64 `json:"last_probe_ts"`
	LastScrapeAt        string  `json:"last_scrape_at"`
	LastScrapeTS        float64 `json:"last_scrape_ts"`
	LastSkippedAt       string  `json:"last_skipped_at"`
	LastSuccessAt       string  `json:"last_success_at"`
	LastError           string  `json:"last_error"`
	Origin              string  `json:"origin"`
	ElapsedMS           *int    `json:"elapsed_ms"`
	Stage               string  `json:"stage"`
	RequestTimeoutMS    int     `json:"request_timeout_ms"`
	ServiceWaitMS       int     `json:"service_wait_ms"`
	BudgetMS            int     `json:"budget_ms"`
	ParentTimeoutMS     int     `json:"parent_timeout_ms"`
	Sample              string  `json:"sample"`
	ModulePath          string  `json:"module_path"`
	ModuleSHA256        string  `json:"module_sha256"`
	ProbeSamples        int     `json:"probe_samples"`
	ScrapeSamples       int     `json:"scrape_samples"`
	ScrapeSuccess       int     `json:"scrape_success"`
	ScrapeFailures      int     `json:"scrape_failures"`
}

func newHealthRecord(source string) *healthRecord {
	return &healthRecord{
		Source: source, Status: "unchecked", Breaker: BreakerClosed,
	}
}

type healthState struct {
	Version  int                      `json:"version"`
	Settings HealthSettings           `json:"settings"`
	Sources  map[string]*healthRecord `json:"sources"`
}

// HealthService owns channel-health.json + channel-health-skip.json (Go is the
// single writer; the Python worker reads the skip file via JAVSP_WEB_SKIP_FILE
// and the env values JAVSP_WEB_SKIP_SOURCES/_SKIP_REASONS).
type HealthService struct {
	mu        sync.Mutex
	state     *healthState
	dataDir   string
	now       func() float64
	mono      func() float64
	probing   map[string]chan struct{}
	trialDone map[string]float64
}

func NewHealthService(dataDir string) *HealthService {
	svc := &HealthService{dataDir: dataDir, now: func() float64 { return float64(time.Now().UnixNano()) / 1e9 }, mono: func() float64 { return float64(time.Now().UnixNano()) / 1e9 }}
	svc.probing = map[string]chan struct{}{}
	svc.trialDone = map[string]float64{}
	return svc
}

// SetClock overrides wall and monotonic clocks (tests).
func (s *HealthService) SetClock(now, mono func() float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if now != nil {
		s.now = now
	}
	if mono != nil {
		s.mono = mono
	}
}

func (s *HealthService) stateFile() string { return filepath.Join(s.dataDir, HealthStateFile) }
func (s *HealthService) skipFile() string  { return filepath.Join(s.dataDir, HealthSkipFile) }
func (s *HealthService) SkipFile() string  { return s.skipFile() }

func (s *HealthService) loadLocked() *healthState {
	state := &healthState{Version: HealthStateVersion, Settings: DefaultHealthSettings(), Sources: map[string]*healthRecord{}}
	payload := ReadJSONFile(s.stateFile(), nil)
	if m, ok := payload.(map[string]any); ok {
		if rawSettings, ok := m["settings"]; ok {
			state.Settings = normalizeSettingsFromAny(rawSettings)
		}
		if rawSources, ok := m["sources"].(map[string]any); ok {
			for name, value := range rawSources {
				if !healthSourceNameRE.MatchString(name) {
					continue
				}
				record := newHealthRecord(name)
				applyRecordMap(record, value)
				state.Sources[name] = record
			}
		}
	}
	for _, record := range state.Sources {
		if record.Breaker == BreakerHalfOpen {
			record.Breaker = BreakerOpen
		}
		if record.Breaker == BreakerOpen && record.OpenedAt == 0 {
			record.OpenedAt = s.now()
		}
	}
	return state
}

func normalizeSettingsFromAny(value any) HealthSettings {
	settings := DefaultHealthSettings()
	m, ok := value.(map[string]any)
	if !ok {
		return settings
	}
	if v, ok := m["auto_probe_enabled"]; ok {
		settings.AutoProbeEnabled = truthy(v)
	}
	setInt := func(key string, target *int) {
		if v, ok := m[key]; ok {
			switch n := v.(type) {
			case int64:
				*target = int(n)
			case int:
				*target = n
			case float64:
				*target = int(n)
			case string:
				if parsed, err := strconv.Atoi(strings.TrimSpace(n)); err == nil {
					*target = parsed
				}
			}
		}
	}
	setInt("probe_interval_seconds", &settings.ProbeIntervalSeconds)
	setInt("probe_timeout_seconds", &settings.ProbeTimeoutSeconds)
	setInt("probe_concurrency", &settings.ProbeConcurrency)
	setInt("cooldown_seconds", &settings.CooldownSeconds)
	setInt("cooldown_max_seconds", &settings.CooldownMaxSeconds)
	return NormalizeHealthSettings(settings)
}

func truthy(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case string:
		switch strings.ToLower(strings.TrimSpace(t)) {
		case "", "0", "false", "off", "no":
			return false
		}
		return true
	case int, int64, float64:
		return fmt.Sprint(t) != "0"
	case nil:
		return false
	default:
		return true
	}
}

func applyRecordMap(record *healthRecord, value any) {
	m, ok := value.(map[string]any)
	if !ok {
		return
	}
	getStr := func(key string) (string, bool) {
		if v, ok := m[key]; ok && v != nil {
			return fmt.Sprint(v), true
		}
		return "", false
	}
	getInt := func(key string) (int, bool) {
		if v, ok := m[key]; ok && v != nil {
			switch n := v.(type) {
			case int64:
				return int(n), true
			case float64:
				return int(n), true
			case int:
				return n, true
			case string:
				if parsed, err := strconv.Atoi(strings.TrimSpace(n)); err == nil {
					return parsed, true
				}
			}
		}
		return 0, false
	}
	getFloat := func(key string) (float64, bool) {
		if v, ok := m[key]; ok && v != nil {
			switch n := v.(type) {
			case int64:
				return float64(n), true
			case float64:
				return n, true
			case int:
				return float64(n), true
			case string:
				if parsed, err := strconv.ParseFloat(strings.TrimSpace(n), 64); err == nil {
					return parsed, true
				}
			}
		}
		return 0, false
	}
	for key, setter := range map[string]func(string){
		"status":          func(v string) { record.Status = v },
		"reason":          func(v string) { record.Reason = v },
		"breaker":         func(v string) { record.Breaker = v },
		"checked_at":      func(v string) { record.CheckedAt = v },
		"last_probe_at":   func(v string) { record.LastProbeAt = v },
		"last_scrape_at":  func(v string) { record.LastScrapeAt = v },
		"last_skipped_at": func(v string) { record.LastSkippedAt = v },
		"last_success_at": func(v string) { record.LastSuccessAt = v },
		"last_error":      func(v string) { record.LastError = v },
		"origin":          func(v string) { record.Origin = v },
		"stage":           func(v string) { record.Stage = v },
		"sample":          func(v string) { record.Sample = v },
		"module_path":     func(v string) { record.ModulePath = v },
		"module_sha256":   func(v string) { record.ModuleSHA256 = v },
	} {
		if v, ok := getStr(key); ok {
			setter(v)
		}
	}
	for key, target := range map[string]*int{
		"status_code": &record.StatusCode, "consecutive_failures": &record.ConsecutiveFailures,
		"trips": &record.Trips, "request_timeout_ms": &record.RequestTimeoutMS,
		"service_wait_ms": &record.ServiceWaitMS, "budget_ms": &record.BudgetMS,
		"parent_timeout_ms": &record.ParentTimeoutMS, "probe_samples": &record.ProbeSamples,
		"scrape_samples": &record.ScrapeSamples, "scrape_success": &record.ScrapeSuccess,
		"scrape_failures": &record.ScrapeFailures,
	} {
		if v, ok := getInt(key); ok {
			*target = v
		}
	}
	for key, target := range map[string]*float64{
		"checked_ts": &record.CheckedTS, "opened_at": &record.OpenedAt,
		"last_probe_ts": &record.LastProbeTS, "last_scrape_ts": &record.LastScrapeTS,
	} {
		if v, ok := getFloat(key); ok {
			*target = v
		}
	}
	if v, ok := m["elapsed_ms"]; ok {
		if v == nil {
			record.ElapsedMS = nil
		} else if n, ok := getInt("elapsed_ms"); ok {
			record.ElapsedMS = &n
		}
	}
}

func (s *HealthService) ensureLocked() *healthState {
	if s.state == nil {
		s.state = s.loadLocked()
	}
	return s.state
}

func (s *HealthService) isoLocked(value float64) string {
	if value == 0 {
		return ""
	}
	return time.Unix(int64(value), 0).Format("2006-01-02T15:04:05")
}

func (s *HealthService) skippedNamesLocked() []string {
	state := s.ensureLocked()
	names := make([]string, 0)
	for name, record := range state.Sources {
		if HealthPermanentUnusable[record.Status] || record.Breaker == BreakerOpen || record.Breaker == BreakerHalfOpen {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

func (s *HealthService) persistLocked() error {
	state := s.ensureLocked()
	data, err := encodeJSONIndent(state)
	if err != nil {
		return err
	}
	// Python writes temp then replace without fsync; Go adds atomic + fsync.
	if err := WriteFileAtomic(s.stateFile(), data, 0o644); err != nil {
		return err
	}
	skipData, err := encodeJSONIndent(s.skippedNamesLocked())
	if err != nil {
		return err
	}
	return WriteFileAtomic(s.skipFile(), skipData, 0o644)
}

// SkippedSources returns the sorted names the worker must skip.
func (s *HealthService) SkippedSources() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.skippedNamesLocked()
}

// SkipDetails explains why each source is skipped (task log + health page).
func (s *HealthService) SkipDetails() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.ensureLocked()
	details := map[string]string{}
	for _, source := range s.skippedNamesLocked() {
		record := state.Sources[source]
		if record == nil {
			continue
		}
		reason := strings.TrimSpace(record.Reason)
		label := ""
		if record.Breaker == BreakerOpen || record.Breaker == BreakerHalfOpen {
			label = breakerText(record.Breaker)
		} else if text, ok := HealthStatusText[record.Status]; ok {
			label = text
		} else {
			label = record.Status
		}
		if reason != "" {
			details[source] = label + "：" + reason
		} else {
			details[source] = label
		}
	}
	return details
}

func breakerText(breaker string) string {
	switch breaker {
	case BreakerClosed:
		return "正常参与刮削"
	case BreakerOpen:
		return "已熔断，等待冷却"
	case BreakerHalfOpen:
		return "试探中"
	default:
		return breaker
	}
}

// IsSkipped reports whether a source is currently circuit-broken or unusable.
func (s *HealthService) IsSkipped(source string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	record := s.ensureLocked().Sources[source]
	if record == nil {
		return false
	}
	if HealthPermanentUnusable[record.Status] {
		return true
	}
	return record.Breaker == BreakerOpen || record.Breaker == BreakerHalfOpen
}

// HealthEnv is the frozen worker env pair derived from the breaker state.
type HealthEnv struct {
	SkipSources []string          `json:"skip_sources"`
	SkipReasons map[string]string `json:"skip_reasons"`
	SkipFile    string            `json:"skip_file"`
}

// Env returns JAVSP_WEB_SKIP_SOURCES / _SKIP_REASONS / _SKIP_FILE inputs.
func (s *HealthService) Env() HealthEnv {
	s.mu.Lock()
	skipped := s.skippedNamesLocked()
	file := s.skipFile()
	s.mu.Unlock()
	return HealthEnv{SkipSources: skipped, SkipReasons: s.SkipDetails(), SkipFile: file}
}

func normalizeSourceName(name string) string {
	value := strings.TrimSpace(name)
	value = strings.TrimPrefix(value, "javsp.web.")
	value = strings.TrimPrefix(value, "web.")
	if !healthSourceNameRE.MatchString(value) {
		return ""
	}
	return value
}

// NormalizeSourceName is the exported source_health._normalize_source.
func NormalizeSourceName(name string) string { return normalizeSourceName(name) }

func (s *HealthService) getLocked(source string) *healthRecord {
	state := s.ensureLocked()
	record := state.Sources[source]
	if record == nil {
		record = newHealthRecord(source)
		state.Sources[source] = record
	}
	return record
}

func (s *HealthService) cooldownFor(record *healthRecord, settings HealthSettings) float64 {
	failures := record.ConsecutiveFailures
	if failures < 1 {
		failures = 1
	}
	base := float64(settings.CooldownSeconds)
	maximum := float64(settings.CooldownMaxSeconds)
	value := base * math.Pow(2, float64(failures-1))
	if value > maximum {
		value = maximum
	}
	return value
}

func (s *HealthService) cooldownRemaining(record *healthRecord, settings HealthSettings) float64 {
	if record.Breaker != BreakerOpen {
		return 0
	}
	elapsed := s.now() - record.OpenedAt
	remaining := s.cooldownFor(record, settings) - elapsed
	if remaining < 0 {
		remaining = 0
	}
	return math.Round(remaining*10) / 10
}

func (s *HealthService) applyStatusLocked(record *healthRecord, status, reason string, statusCode int, origin string, elapsedMS *int, stage string) {
	now := s.now()
	previousBreaker := record.Breaker
	record.Status = status
	record.Reason = SanitizeReason(reason, 180)
	record.LastError = record.Reason
	record.StatusCode = statusCode
	record.CheckedAt = s.isoLocked(now)
	record.CheckedTS = now
	record.Origin = origin
	if elapsedMS != nil {
		v := *elapsedMS
		record.ElapsedMS = &v
	} else {
		record.ElapsedMS = nil
	}
	record.Stage = stage
	if HealthNeutralStatuses[status] {
		if record.Breaker == BreakerOpen || record.Breaker == BreakerHalfOpen {
			record.Breaker = BreakerOpen
			record.OpenedAt = now
		}
		return
	}
	if HealthHealthyStatuses[status] {
		record.ConsecutiveFailures = 0
		record.Breaker = BreakerClosed
		record.OpenedAt = 0
		if status == "ok" {
			record.LastSuccessAt = s.isoLocked(now)
		}
		return
	}
	if HealthChannelFailures[status] {
		failures := record.ConsecutiveFailures + 1
		record.ConsecutiveFailures = failures
		if failures >= FailureThreshold {
			record.Breaker = BreakerOpen
			record.OpenedAt = now
			if previousBreaker != BreakerOpen {
				record.Trips++
			}
		}
		return
	}
	record.ConsecutiveFailures = 0
	record.Breaker = BreakerClosed
	record.OpenedAt = 0
}

// CrawlerEvent is a terminal JAVSP_PROGRESS crawler event.
type CrawlerEvent struct {
	Name         string
	Status       string
	Reason       string
	HealthStatus string
	StatusCode   int
	ElapsedMS    *int
	Stage        string
}

// NoteCrawlerEvent records a terminal crawler event emitted by the worker.
func (s *HealthService) NoteCrawlerEvent(event CrawlerEvent) {
	source := normalizeSourceName(event.Name)
	if source == "" {
		return
	}
	status := EventStatus(event.Status, event.Reason, event.HealthStatus)
	if status == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	record := s.getLocked(source)
	now := s.now()
	if status == "skipped" {
		record.LastSkippedAt = s.isoLocked(now)
		_ = s.persistLocked()
		return
	}
	record.ScrapeSamples++
	record.LastScrapeAt = s.isoLocked(now)
	record.LastScrapeTS = now
	if status == "ok" {
		record.ScrapeSuccess++
	} else if HealthChannelFailures[status] {
		record.ScrapeFailures++
	}
	s.applyStatusLocked(record, status, event.Reason, event.StatusCode, "scrape", event.ElapsedMS, event.Stage)
	_ = s.persistLocked()
}

// HealthView is the public API row shape (source_health._decorate + _view).
type HealthView struct {
	Source              string  `json:"source"`
	Status              string  `json:"status"`
	Reason              string  `json:"reason"`
	StatusCode          int     `json:"status_code"`
	Breaker             string  `json:"breaker"`
	ConsecutiveFailures int     `json:"consecutive_failures"`
	Trips               int     `json:"trips"`
	CheckedAt           string  `json:"checked_at"`
	CheckedTS           float64 `json:"checked_ts"`
	OpenedAt            float64 `json:"opened_at"`
	LastProbeAt         string  `json:"last_probe_at"`
	LastProbeTS         float64 `json:"last_probe_ts"`
	LastScrapeAt        string  `json:"last_scrape_at"`
	LastScrapeTS        float64 `json:"last_scrape_ts"`
	LastSkippedAt       string  `json:"last_skipped_at"`
	LastSuccessAt       string  `json:"last_success_at"`
	LastError           string  `json:"last_error"`
	Origin              string  `json:"origin"`
	ElapsedMS           *int    `json:"elapsed_ms"`
	Stage               string  `json:"stage"`
	RequestTimeoutMS    int     `json:"request_timeout_ms"`
	ServiceWaitMS       int     `json:"service_wait_ms"`
	BudgetMS            int     `json:"budget_ms"`
	ParentTimeoutMS     int     `json:"parent_timeout_ms"`
	Sample              string  `json:"sample"`
	ModulePath          string  `json:"module_path"`
	ModuleSHA256        string  `json:"module_sha256"`
	ProbeSamples        int     `json:"probe_samples"`
	ScrapeSamples       int     `json:"scrape_samples"`
	ScrapeSuccess       int     `json:"scrape_success"`
	ScrapeFailures      int     `json:"scrape_failures"`
	Active              bool    `json:"active"`
	StatusText          string  `json:"status_text"`
	BreakerText         string  `json:"breaker_text"`
	Severity            int     `json:"severity"`
	CooldownRemaining   float64 `json:"cooldown_remaining"`
	CooldownSeconds     float64 `json:"cooldown_seconds"`
	Usable              bool    `json:"usable"`
	PermanentUnusable   bool    `json:"permanent_unusable"`
	Skipped             bool    `json:"skipped"`
	HitRate             *int    `json:"hit_rate"`
	Threshold           int     `json:"threshold"`
}

func (s *HealthService) decorateLocked(record *healthRecord, settings HealthSettings, activeSet map[string]bool) HealthView {
	view := HealthView{
		Source: record.Source, Status: record.Status, Reason: record.Reason,
		StatusCode: record.StatusCode, Breaker: record.Breaker,
		ConsecutiveFailures: record.ConsecutiveFailures, Trips: record.Trips,
		CheckedAt: record.CheckedAt, CheckedTS: record.CheckedTS, OpenedAt: record.OpenedAt,
		LastProbeAt: record.LastProbeAt, LastProbeTS: record.LastProbeTS,
		LastScrapeAt: record.LastScrapeAt, LastScrapeTS: record.LastScrapeTS,
		LastSkippedAt: record.LastSkippedAt, LastSuccessAt: record.LastSuccessAt,
		LastError: record.LastError, Origin: record.Origin, ElapsedMS: record.ElapsedMS,
		Stage: record.Stage, RequestTimeoutMS: record.RequestTimeoutMS,
		ServiceWaitMS: record.ServiceWaitMS, BudgetMS: record.BudgetMS,
		ParentTimeoutMS: record.ParentTimeoutMS, Sample: record.Sample,
		ModulePath: record.ModulePath, ModuleSHA256: record.ModuleSHA256,
		ProbeSamples: record.ProbeSamples, ScrapeSamples: record.ScrapeSamples,
		ScrapeSuccess: record.ScrapeSuccess, ScrapeFailures: record.ScrapeFailures,
		StatusText: statusTextOr(record.Status), BreakerText: breakerText(record.Breaker),
		Severity:          severityOr(record.Status),
		CooldownRemaining: s.cooldownRemaining(record, settings),
		CooldownSeconds:   math.Round(s.cooldownFor(record, settings)*10) / 10,
		Usable:            !HealthUnusableStatuses[record.Status],
		PermanentUnusable: HealthPermanentUnusable[record.Status],
		Skipped:           HealthPermanentUnusable[record.Status] || record.Breaker == BreakerOpen || record.Breaker == BreakerHalfOpen,
		Threshold:         FailureThreshold,
	}
	view.Active = activeSet != nil && activeSet[record.Source]
	if record.ScrapeSamples > 0 {
		rate := int(math.Round(float64(record.ScrapeSuccess) / float64(record.ScrapeSamples) * 100))
		view.HitRate = &rate
	}
	return view
}

func statusTextOr(status string) string {
	if text, ok := HealthStatusText[status]; ok {
		return text
	}
	return status
}

func severityOr(status string) int {
	if sev, ok := HealthSeverity[status]; ok {
		return sev
	}
	return 50
}

// HealthOverview returns all known source rows sorted by severity then name.
func (s *HealthService) HealthOverview(sources []string) []HealthView {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.ensureLocked()
	names := append([]string(nil), sources...)
	for name := range state.Sources {
		names = append(names, name)
	}
	seen := map[string]bool{}
	rows := make([]HealthView, 0, len(names))
	for _, name := range names {
		if seen[name] || !healthSourceNameRE.MatchString(name) {
			continue
		}
		seen[name] = true
		rows = append(rows, s.decorateLocked(s.getLocked(name), state.Settings, nil))
	}
	sortHealthViews(rows)
	return rows
}

func sortHealthViews(rows []HealthView) {
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].Severity != rows[j].Severity {
			return rows[i].Severity < rows[j].Severity
		}
		return rows[i].Source < rows[j].Source
	})
}

// StateSources returns the sorted source names already recorded in the state
// file (one input of source_health.known_sources).
func (s *HealthService) StateSources() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.ensureLocked()
	names := make([]string, 0, len(state.Sources))
	for name := range state.Sources {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// HealthSummary mirrors source_health.summary() key order. total counts the
// full known registry; every other counter covers the active rows only.
type HealthSummary struct {
	Total        int      `json:"total"`
	Active       int      `json:"active"`
	OK           int      `json:"ok"`
	Tripped      int      `json:"tripped"`
	HalfOpen     int      `json:"half_open"`
	Unusable     int      `json:"unusable"`
	Unchecked    int      `json:"unchecked"`
	SkippedNames []string `json:"skipped_names"`
}

// overviewLocked mirrors source_health.overview: decorate the requested names
// (creating unchecked records on demand), mark the active flag and sort by
// (severity, source). includeInactive=false keeps only active rows.
func (s *HealthService) overviewLocked(names []string, activeSet map[string]bool, includeInactive bool) []HealthView {
	state := s.ensureLocked()
	seen := map[string]bool{}
	rows := make([]HealthView, 0, len(names))
	for _, name := range names {
		if seen[name] || !healthSourceNameRE.MatchString(name) {
			continue
		}
		seen[name] = true
		row := s.decorateLocked(s.getLocked(name), state.Settings, activeSet)
		if !includeInactive && !row.Active {
			continue
		}
		rows = append(rows, row)
	}
	sortHealthViews(rows)
	return rows
}

func summarizeRows(rows []HealthView, total int) HealthSummary {
	summary := HealthSummary{Total: total, Active: len(rows), SkippedNames: []string{}}
	for _, row := range rows {
		if row.Status == "ok" {
			summary.OK++
		}
		if row.Breaker == BreakerOpen {
			summary.Tripped++
		}
		if row.Breaker == BreakerHalfOpen {
			summary.HalfOpen++
		}
		if !row.Usable {
			summary.Unusable++
		}
		if row.Status == "unchecked" {
			summary.Unchecked++
		}
		if row.Skipped {
			summary.SkippedNames = append(summary.SkippedNames, row.Source)
		}
	}
	return summary
}

// HealthSnapshot returns the API snapshot payload (source_health.snapshot).
// known is the full registry (known_sources: state + built-in + custom),
// active the enabled crawler selection. includeInactive selects whether the
// sources list covers the full registry or only the active rows; the summary
// always counts total=known and the remaining fields over active rows.
// The returned ordered map keeps the Python dict insertion order (sources,
// summary, settings, threshold, generated_at) and the row/summary/settings
// field order, so the payload byte-matches FastAPI's JSONResponse.
func (s *HealthService) HealthSnapshot(known, active []string, includeInactive bool) *pyjson.OrderedMap {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.ensureLocked()
	activeSet := make(map[string]bool, len(active))
	for _, name := range active {
		activeSet[name] = true
	}
	names := known
	if !includeInactive {
		names = append([]string(nil), active...)
		sort.Strings(names)
	}
	rows := s.overviewLocked(names, activeSet, includeInactive)
	activeRows := s.overviewLocked(sortedCopy(active), activeSet, false)
	summary := summarizeRows(activeRows, len(known))
	generatedAt := s.isoLocked(s.now())
	rowValues := make([]any, len(rows))
	for i, row := range rows {
		rowValues[i] = row
	}
	return pyjson.NewOrderedMap().
		Set("sources", rowValues).
		Set("summary", summary).
		Set("settings", state.Settings).
		Set("threshold", FailureThreshold).
		Set("generated_at", generatedAt)
}

func sortedCopy(values []string) []string {
	out := append([]string(nil), values...)
	sort.Strings(out)
	return out
}

// ResetAll mirrors source_health.reset_all: drop the state and skip files and
// forget the in-memory state so the next read rebuilds defaults (settings back
// to DEFAULT_SETTINGS, every source unchecked).
func (s *HealthService) ResetAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state = nil
	s.probing = map[string]chan struct{}{}
	s.trialDone = map[string]float64{}
	for _, path := range []string{s.stateFile(), s.skipFile()} {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			// Python logs and continues; the reload below still resets memory.
			continue
		}
	}
}

// ResetSource resets one source record and persists.
func (s *HealthService) ResetSource(source string) *HealthView {
	return s.ResetSourceActive(source, nil)
}

// ResetSourceActive is ResetSource with the active selection so the returned
// row carries the same active flag as source_health.reset_source's _decorate.
func (s *HealthService) ResetSourceActive(source string, active []string) *HealthView {
	source = normalizeSourceName(source)
	if source == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.ensureLocked()
	state.Sources[source] = newHealthRecord(source)
	delete(s.trialDone, source)
	_ = s.persistLocked()
	activeSet := make(map[string]bool, len(active))
	for _, name := range active {
		activeSet[name] = true
	}
	view := s.decorateLocked(state.Sources[source], state.Settings, activeSet)
	return &view
}

// HealthSettings returns a copy of the normalized breaker settings.
func (s *HealthService) HealthSettings() HealthSettings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ensureLocked().Settings
}

// UpdateHealthSettings merges and clamps settings then persists.
func (s *HealthService) UpdateHealthSettings(values map[string]any) HealthSettings {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.ensureLocked()
	current := state.Settings
	merged := map[string]any{
		"auto_probe_enabled": current.AutoProbeEnabled, "probe_interval_seconds": current.ProbeIntervalSeconds,
		"probe_timeout_seconds": current.ProbeTimeoutSeconds, "probe_concurrency": current.ProbeConcurrency,
		"cooldown_seconds": current.CooldownSeconds, "cooldown_max_seconds": current.CooldownMaxSeconds,
	}
	for k, v := range values {
		merged[k] = v
	}
	state.Settings = normalizeSettingsFromAny(merged)
	_ = s.persistLocked()
	return state.Settings
}

// ProbeResult is the runner output recorded by ProbeSource.
type ProbeResult struct {
	Status           string `json:"status"`
	Reason           string `json:"reason"`
	StatusCode       int    `json:"status_code"`
	ElapsedMS        *int   `json:"elapsed_ms"`
	Stage            string `json:"stage"`
	RequestTimeoutMS int    `json:"request_timeout_ms"`
	ServiceWaitMS    int    `json:"service_wait_ms"`
	BudgetMS         int    `json:"budget_ms"`
	ParentTimeoutMS  int    `json:"parent_timeout_ms"`
	Sample           string `json:"sample"`
	ModulePath       string `json:"module_path"`
	ModuleSHA256     string `json:"module_sha256"`
}

// ProbeSource runs one diagnostic probe with cooldown/half-open/reuse rules.
// Runner may be nil; without a runner the probe records an inconclusive
// config-stage result instead of inventing a channel failure. origin mirrors
// source_health.probe_source(origin=...) ("manual" for API calls, "probe" for
// the background scheduler). A concurrent caller for the same source waits
// for the owner's committed result instead of probing again (Python's
// threading.Event waiter); the wait budget covers the largest possible
// flaresolverr-extended deadline plus Python's +20s margin.
func (s *HealthService) ProbeSource(source string, timeout float64, runner func(string, float64) ProbeResult, force bool, origin string) (*HealthView, error) {
	source = normalizeSourceName(source)
	if source == "" {
		return nil, fmt.Errorf("无效的渠道名称")
	}
	if origin == "" {
		origin = "manual"
	}
	s.mu.Lock()
	state := s.ensureLocked()
	if timeout <= 0 {
		timeout = float64(state.Settings.ProbeTimeoutSeconds)
	}
	record := s.getLocked(source)
	if !force && record.Breaker == BreakerOpen && s.cooldownRemaining(record, state.Settings) > 0 {
		view := s.decorateLocked(record, state.Settings, nil)
		s.mu.Unlock()
		return &view, nil
	}
	if !force {
		if done, ok := s.trialDone[source]; ok && s.mono()-done < TrialReuseSeconds {
			view := s.decorateLocked(record, state.Settings, nil)
			s.mu.Unlock()
			return &view, nil
		}
	}
	if waiter, probing := s.probing[source]; probing {
		s.mu.Unlock()
		select {
		case <-waiter:
		case <-time.After(time.Duration((timeout + 170) * float64(time.Second))):
		}
		s.mu.Lock()
		view := s.decorateLocked(s.getLocked(source), s.ensureLocked().Settings, nil)
		s.mu.Unlock()
		return &view, nil
	}
	if record.Breaker == BreakerOpen {
		record.Breaker = BreakerHalfOpen
	}
	waiter := make(chan struct{})
	s.probing[source] = waiter
	_ = s.persistLocked()
	s.mu.Unlock()
	started := s.mono()
	var result ProbeResult
	if runner == nil {
		result = ProbeResult{Status: "inconclusive", Stage: "config", Reason: "无法读取探活配置，未判定渠道状态: runner unavailable"}
	} else {
		result = runner(source, timeout)
		if result.Status == "" {
			result.Status = "other"
		}
	}
	elapsed := int((s.mono() - started) * 1000)
	if result.ElapsedMS == nil {
		result.ElapsedMS = &elapsed
	}
	if result.BudgetMS == 0 {
		result.BudgetMS = int(timeout * 1000)
	}
	if result.ParentTimeoutMS == 0 {
		result.ParentTimeoutMS = int((timeout + 15) * 1000)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.probing, source)
	close(waiter)
	s.trialDone[source] = s.mono()
	record = s.getLocked(source)
	record.ProbeSamples++
	now := s.now()
	record.LastProbeAt = s.isoLocked(now)
	record.LastProbeTS = now
	record.BudgetMS = result.BudgetMS
	record.ParentTimeoutMS = result.ParentTimeoutMS
	record.RequestTimeoutMS = result.RequestTimeoutMS
	record.ServiceWaitMS = result.ServiceWaitMS
	record.Sample = result.Sample
	record.ModulePath = result.ModulePath
	record.ModuleSHA256 = result.ModuleSHA256
	s.applyStatusLocked(record, result.Status, result.Reason, result.StatusCode, origin, result.ElapsedMS, result.Stage)
	_ = s.persistLocked()
	view := s.decorateLocked(record, s.ensureLocked().Settings, nil)
	return &view, nil
}

// SchedulerDue mirrors source_health._scheduler_due: open breakers past their
// cooldown, excluding permanently unusable sources, sorted by name.
func (s *HealthService) SchedulerDue(settings HealthSettings) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.ensureLocked()
	now := s.now()
	due := []string{}
	for source, record := range state.Sources {
		if record.Breaker != BreakerOpen {
			continue
		}
		if HealthPermanentUnusable[record.Status] {
			continue
		}
		if now-record.OpenedAt >= s.cooldownFor(record, settings) {
			due = append(due, source)
		}
	}
	sort.Strings(due)
	return due
}

// MarshalJSON keeps healthRecord fields exact for tests inspecting JSON files.
func (r *healthRecord) MarshalJSON() ([]byte, error) {
	type alias healthRecord
	return json.Marshal((*alias)(r))
}

// EnsureHealthDir makes sure the data directory exists (used before persist).
func EnsureHealthDir(dataDir string) error {
	return os.MkdirAll(filepath.Clean(dataDir), 0o755)
}
