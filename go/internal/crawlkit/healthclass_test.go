package crawlkit

import (
	"context"
	"errors"
	"net"
	"net/http"
	"reflect"
	"testing"

	"javsp-go/internal/sidecar"
)

func TestStatusVocabularyMatchesSidecarHealth(t *testing.T) {
	if !reflect.DeepEqual(StatusText, sidecar.HealthStatusText) {
		t.Fatal("StatusText drifted from sidecar.HealthStatusText")
	}
	if !reflect.DeepEqual(ChannelFailures, sidecar.HealthChannelFailures) {
		t.Fatal("ChannelFailures drifted")
	}
	if !reflect.DeepEqual(HealthyStatuses, sidecar.HealthHealthyStatuses) {
		t.Fatal("HealthyStatuses drifted")
	}
	if !reflect.DeepEqual(Severity, sidecar.HealthSeverity) {
		t.Fatal("Severity drifted")
	}
}

func TestClassifyResponseTable(t *testing.T) {
	cases := []struct {
		name    string
		headers http.Header
		body    string
		want    string
	}{
		{"empty", nil, "   ", ""},
		{"cf_mitigated", http.Header{"Cf-Mitigated": []string{"challenge"}}, "anything", "challenge_required"},
		{"ip_ban", nil, "Error 1005: has banned the autonomous system", "ip_banned"},
		{"ip_ban_zh", nil, "您的IP地址已被封禁", "ip_banned"},
		{"geo", nil, "This video is not available due to copyright restrictions", "geo_blocked"},
		{"geo_zh", nil, "本站屏蔽了来自日本地区", "geo_blocked"},
		{"challenge", nil, "Just a moment... enable JavaScript and cookies to continue", "challenge_required"},
		{"client_rendered", nil, "此站点为纯前端渲染", "client_rendered"},
		{"source_defunct", nil, "站点已停止服务", "source_defunct"},
		{"generic_403", nil, "<html>forbidden</html>", ""},
		{"precedence_ip_over_challenge", nil, "Error 1005 Just a moment... cloudflare", "ip_banned"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifyResponse(403, tc.headers, tc.body); got != tc.want {
				t.Fatalf("ClassifyResponse = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestClassifyReasonTable(t *testing.T) {
	cases := []struct {
		name   string
		reason string
		status int
		exType string
		want   string
	}{
		{"code_mismatch", "Invalid video number", 0, "", "not_found"},
		{"evidence_ip", "error 1005 blocked", 0, "", "ip_banned"},
		{"evidence_geo", "prohibited in the country", 0, "", "geo_blocked"},
		{"evidence_challenge", "站点挑战", 0, "", "challenge_required"},
		{"timeout_type", "x", 0, "ReadTimeout", "timeout"},
		{"timeout_408", "x", 408, "", "timeout"},
		{"ssl", "x", 0, "SSLError", "tls_error"},
		{"proxy", "x", 0, "ProxyError", "network_error"},
		{"dns_marker", "Name or service not known", 0, "ConnectionError", "dns_error"},
		{"connect", "connection reset", 0, "ConnectionError", "network_error"},
		{"protocol", "x", 0, "ProtocolError", "network_error"},
		{"http_404", "x", 404, "HTTPError", "not_found"},
		{"http_500", "x", 500, "HTTPError", "http_error"},
		{"website", "x", 0, "WebsiteError", "http_error"},
		{"python_notfound", "x", 0, "MovieNotFoundError", "not_found"},
		{"python_duplicate", "x", 0, "MovieDuplicateError", "duplicate"},
		{"credential", "x", 0, "CredentialError", "credential_error"},
		{"browser_challenge", "x", 0, "BrowserChallengeError", "challenge_required"},
		{"site_blocked", "x", 0, "SiteBlocked", "blocked"},
		{"site_permission", "x", 0, "SitePermissionError", "blocked"},
		{"value_error", "x", 0, "ValueError", "invalid_response"},
		{"status_404", "x", 404, "", "not_found"},
		{"status_410", "x", 410, "", "not_found"},
		{"status_401", "x", 401, "", "blocked"},
		{"status_403", "x", 403, "", "blocked"},
		{"status_500", "x", 500, "", "http_error"},
		{"other", "x", 0, "", "other"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifyReason(tc.reason, tc.status, tc.exType); got != tc.want {
				t.Fatalf("ClassifyReason = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestEventStatusTable(t *testing.T) {
	cases := []struct {
		status, reason, health, want string
	}{
		{"running", "x", "", ""},
		{"retrying", "x", "", ""},
		{"start", "x", "", ""},
		{"success", "", "", "ok"},
		{"not_found", "", "", "not_found"},
		{"duplicate", "", "", "duplicate"},
		{"timeout", "", "", "timeout"},
		{"skipped", "", "", "skipped"},
		{"failed", "", "explicit_status", "explicit_status"},
		{"failed", "error 1005", "", "ip_banned"},
		{"failed", "generic failure", "", "other"},
		{"error", "站点挑战", "", "challenge_required"},
		{"unknown", "x", "", ""},
	}
	for _, tc := range cases {
		if got := EventStatus(tc.status, tc.reason, tc.health); got != tc.want {
			t.Errorf("EventStatus(%q,%q,%q) = %q, want %q", tc.status, tc.reason, tc.health, got, tc.want)
		}
	}
}

func TestClassifyExceptionGoErrors(t *testing.T) {
	challenge := &HTTPStatusError{
		StatusCode: 403, URL: "https://example.test/x",
		Headers: http.Header{"Cf-Mitigated": []string{"challenge"}},
		Body:    []byte("Just a moment..."),
	}
	generic403 := &HTTPStatusError{StatusCode: 403, URL: "https://example.test/x", Body: []byte("forbidden")}
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"nil", nil, "other"},
		{"http_403_challenge", challenge, "challenge_required"},
		{"http_403_generic", generic403, "blocked"},
		{"http_404", &HTTPStatusError{StatusCode: 404}, "not_found"},
		{"http_410", &HTTPStatusError{StatusCode: 410}, "not_found"},
		{"http_500", &HTTPStatusError{StatusCode: 500}, "http_error"},
		{"http_tls", &HTTPStatusError{StatusCode: 0, TLSFailure: true}, "tls_error"},
		{"deadline", context.DeadlineExceeded, "timeout"},
		{"network_deadline", ErrNetworkDeadline, "timeout"},
		{"dns", &net.DNSError{Err: "no such host", Name: "x", IsNotFound: true}, "dns_error"},
		{"op_error", &net.OpError{Op: "dial", Err: errors.New("connection refused")}, "network_error"},
		{"browser_challenge", &BrowserSolveError{Kind: BrowserKindChallenge, Reason: "x"}, "challenge_required"},
		{"browser_credential", &BrowserSolveError{Kind: BrowserKindCredential, Reason: "x"}, "credential_error"},
		{"browser_permission", &BrowserSolveError{Kind: BrowserKindPermission, Reason: "x"}, "blocked"},
		{"browser_blocked", &BrowserSolveError{Kind: BrowserKindBlocked, Reason: "x"}, "blocked"},
		{"browser_website", &BrowserSolveError{Kind: BrowserKindWebsite, Reason: "x"}, "http_error"},
		{"generic", errors.New("runtime failure"), "other"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifyException(tc.err); got != tc.want {
				t.Fatalf("ClassifyException = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSanitizeReasonRedactsSecrets(t *testing.T) {
	got := SanitizeReason("failed https://user:pw@example.test/x?token=abc 10.0.0.1:8080 host='proxy.local', port=8080", 180)
	for _, forbidden := range []string{"user:pw", "token=abc", "example.test", "10.0.0.1", "proxy.local"} {
		if contains := len(got) > 0 && (stringContains(got, forbidden)); contains {
			t.Fatalf("SanitizeReason leaked %q: %s", forbidden, got)
		}
	}
	if SanitizeReason("", 0) != "" {
		t.Fatal("empty reason")
	}
}

func stringContains(haystack, needle string) bool {
	return len(needle) > 0 && len(haystack) >= len(needle) && (func() bool {
		for i := 0; i+len(needle) <= len(haystack); i++ {
			if haystack[i:i+len(needle)] == needle {
				return true
			}
		}
		return false
	})()
}
