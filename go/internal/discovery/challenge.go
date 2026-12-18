package discovery

import (
	"net/http"
	urlpkg "net/url"
	"os"
	"regexp"
	"sort"
	"strings"

	"javsp-go/internal/sidecar"
)

// CHALLENGE_MARKERS mirrors discovery.CHALLENGE_MARKERS. Cloudflare injects
// cdn-cgi/challenge-platform JS into normal pages, so only an actual challenge
// document may match. The localized security-check / block interstitial
// wording (f101w from the NAS egress) and the Turnstile control text are
// included like sidecar/health.go already does.
var challengeMarkersRE = regexp.MustCompile(`(?i)<title[^>]*>\s*(?:just a moment|checking your browser|verifying you are human)|\b_?cf_chl_opt\b|cf-chl-(?:browser|verify|running)|enable javascript and cookies to continue|verify you are human|确认您是真人|正在进行安全验证|验证您不是自动程序|安全服务防护恶意自动程序`)

var flareChallengeTitleRE = regexp.MustCompile(`(?i)<title[^>]*>\s*(?:just a moment|attention required)`)

// IsChallengePage mirrors discovery.is_challenge_page (only first 256k chars).
func IsChallengePage(content string) bool {
	sample := content
	if len(sample) > 256_000 {
		runes := []rune(sample)
		if len(runes) > 256_000 {
			sample = string(runes[:256_000])
		} else {
			sample = sample[:minInt(len(sample), 256_000)]
		}
	}
	return challengeMarkersRE.MatchString(sample)
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// CFCookiePassthroughEnabled mirrors discovery._cf_cookie_passthrough_enabled.
// JAVSP_CF_COOKIE_PASSTHROUGH defaults to enabled; 0/false/off/no disables.
func CFCookiePassthroughEnabled() bool {
	value := strings.ToLower(strings.TrimSpace(os.Getenv(sidecar.EnvCFCookiePassthrough)))
	if value == "" {
		return true
	}
	switch value {
	case "0", "false", "off", "no":
		return false
	}
	return true
}

// UsableCookie mirrors discovery._usable_cookie: Cloudflare clearance is
// opt-out via env; in-progress challenge state (_cfuvid/__cf_chl*) always drops.
func UsableCookie(name string) bool {
	return UsableCookieWith(name, CFCookiePassthroughEnabled())
}

// UsableCookieWith is the pure form used by tests.
func UsableCookieWith(name string, passthrough bool) bool {
	lowered := strings.ToLower(name)
	if lowered == "_cfuvid" || strings.HasPrefix(lowered, "__cf_chl") {
		return false
	}
	if lowered == "cf_clearance" || lowered == "__cf_bm" {
		return passthrough
	}
	return true
}

// CookieCloudProvider supplies the shared CookieCloud snapshot.
type CookieCloudProvider interface {
	Enabled() bool
	SyncedCookies() (sidecar.Cookies, error)
}

// CookieCloudCookies mirrors discovery._cookiecloud_cookies: domain-matched
// cookie metadata plus the user-facing absence reason. Errors never include
// cookie values.
func CookieCloudCookies(rawURL string, provider CookieCloudProvider, passthrough bool) (map[string]sidecar.CookieEntry, string) {
	if provider == nil || !provider.Enabled() {
		return map[string]sidecar.CookieEntry{}, "未启用 CookieCloud，无法携带站点登录 Cookie"
	}
	collection, err := provider.SyncedCookies()
	if err != nil {
		return map[string]sidecar.CookieEntry{}, "CookieCloud 同步失败，未携带站点登录 Cookie"
	}
	host := ""
	if parsed, err := parseHost(rawURL); err == nil {
		host = parsed
	}
	cookies := map[string]sidecar.CookieEntry{}
	domains := make([]string, 0, len(collection))
	for domain := range collection {
		domains = append(domains, domain)
	}
	// Python sorts by domain length ascending so the longest matching domain wins.
	sort.SliceStable(domains, func(i, j int) bool { return len(domains[i]) < len(domains[j]) })
	for _, domain := range domains {
		clean := strings.TrimLeft(strings.ToLower(strings.TrimSpace(domain)), ".")
		if clean == "" {
			continue
		}
		if host != clean && !strings.HasSuffix(host, "."+clean) {
			continue
		}
		for name, entry := range collection[domain] {
			if UsableCookieWith(name, passthrough) {
				cookies[name] = sidecar.NormalizeCookieEntry(clean, name, cookieEntryToMap(entry))
			}
		}
	}
	if len(cookies) == 0 {
		return map[string]sidecar.CookieEntry{}, "CookieCloud 中没有 " + host + " 的常规登录 Cookie"
	}
	return cookies, ""
}

func cookieEntryToMap(entry sidecar.CookieEntry) map[string]any {
	m := map[string]any{
		"value": entry.Value, "domain": entry.Domain, "path": entry.Path,
		"secure": entry.Secure, "httpOnly": entry.HTTPOnly,
	}
	if entry.Expires != nil {
		m["expires"] = entry.Expires
	}
	if entry.SameSite != nil {
		m["sameSite"] = *entry.SameSite
	}
	return m
}

func parseHost(rawURL string) (string, error) {
	parsed, err := urlParse(rawURL)
	if err != nil {
		return "", err
	}
	return strings.ToLower(parsed), nil
}

// ResponseProblem mirrors discovery._response_problem. It maps status/headers
// into the frozen Chinese error strings and stable codes (risk #10/#16).
func ResponseProblem(status int, headers http.Header, location, host, hostname, sample string) *SourceError {
	if location == "/login" || location == JavDB+"/login" || ((status == 401 || status == 302) && strings.Contains(location, "/login")) {
		return NewSourceError(host+" 要求登录，当前无法读取公开搜索", status, "login")
	}
	headerChallenge := strings.ToLower(strings.TrimSpace(headers.Get("cf-mitigated"))) == "challenge"
	challenge := headerChallenge || (status == 403 && IsChallengePage(sample))
	if challenge {
		suffix := "（Cloudflare 人机验证，未自动绕过）"
		if IsJavLibraryHost(hostname) {
			suffix += "；站点要求人工完成验证后才能继续读取"
		}
		return NewSourceError(host+" 返回 HTTP 403"+suffix, status, "challenge")
	}
	switch {
	case status == 429:
		return NewSourceError(host+" 返回 HTTP 429（来源站限流，请稍后重试）", status, "rate_limit")
	case status == 401 || status == 302 || status == 303:
		return NewSourceError(host+" 要求登录，当前无法读取公开搜索", status, "login")
	case status == 404:
		return NewSourceError(host+" 返回 HTTP 404（来源站未收录）", status, "not_indexed")
	case status >= 500:
		return NewSourceError(host+" 返回 HTTP "+itoa(status)+"（来源站暂不可用）", status, "unavailable")
	}
	return NewSourceError(host+" 返回 HTTP "+itoa(status)+"（站点拒绝访问）", status, "forbidden")
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	digits := make([]byte, 0, 10)
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	if neg {
		return "-" + string(digits)
	}
	return string(digits)
}

// IsChallengeResponse mirrors vendor javsp/flaresolverr.is_challenge used to
// judge a FlareSolverr result page: 429 is not a challenge, cf-mitigated
// header wins, otherwise a challenge title plus a Cloudflare marker.
func IsChallengeResponse(status int, headers http.Header, body string) bool {
	if status == 429 {
		return false
	}
	if strings.ToLower(strings.TrimSpace(headers.Get("cf-mitigated"))) == "challenge" {
		return true
	}
	if status != 200 && status != 403 && status != 503 {
		return false
	}
	sample := body
	if len(sample) > 256_000 {
		sample = sample[:256_000]
	}
	lower := strings.ToLower(sample)
	if !flareChallengeTitleRE.MatchString(lower) {
		return false
	}
	return strings.Contains(lower, "cloudflare") || strings.Contains(lower, "cf-chl") ||
		strings.Contains(lower, "/cdn-cgi/challenge-platform/")
}
func urlParse(raw string) (string, error) {
	parsed, err := urlpkg.Parse(raw)
	if err != nil {
		return "", err
	}
	return parsed.Hostname(), nil
}
