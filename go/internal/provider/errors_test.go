package provider

import (
	"context"
	"crypto/x509"
	"errors"
	"net"
	"net/url"
	"testing"

	"javsp-go/internal/crawlkit"
)

func TestCrawlErrorMessagesMatchPython(t *testing.T) {
	notFound := NotFoundError("javsp.web.demo", "TEST-001")
	if notFound.Error() != "javsp.web.demo: 未找到影片: 'TEST-001'" {
		t.Fatalf("not found message = %q", notFound.Error())
	}
	duplicate := DuplicateError("javsp.web.demo", "TEST-001", 2)
	if duplicate.Error() != "javsp.web.demo: 'TEST-001': 存在2个完全匹配目标番号的搜索结果" {
		t.Fatalf("duplicate message = %q", duplicate.Error())
	}
	if notFound.Retryable || duplicate.Retryable {
		t.Fatal("terminal crawl errors must not be retryable")
	}
	if !NetworkError("x", 0, errors.New("timeout")).Retryable {
		t.Fatal("network errors should default retryable")
	}
}

func TestErrorToHealthTable(t *testing.T) {
	tlsErr := &url.Error{Op: "Get", URL: "https://example.test", Err: x509.UnknownAuthorityError{}}
	dnsErr := &url.Error{Op: "Get", URL: "https://example.test", Err: &net.DNSError{Err: "no such host", Name: "example.test", IsNotFound: true}}
	timeoutErr := NetworkError("x", 0, context.DeadlineExceeded)
	tlsCrawl := NetworkError("x", 0, tlsErr)
	dnsCrawl := NetworkError("x", 0, dnsErr)
	cases := []struct {
		name   string
		err    error
		health string
		retry  bool
	}{
		{"not_found", NotFoundError("x", "A-1"), "not_found", false},
		{"duplicate", DuplicateError("x", "A-1", 2), "duplicate", false},
		{"blocked_plain", BlockedError("x", "站点拒绝访问"), "blocked", false},
		{"blocked_ip_ban", BlockedError("x", "Error 1005: has banned the autonomous system"), "ip_banned", false},
		{"blocked_geo", BlockedError("x", "copyright restrictions"), "geo_blocked", false},
		{"blocked_challenge_evidence", BlockedError("x", "Just a moment... cloudflare"), "challenge_required", false},
		{"challenge", ChallengeError("x", "CF challenge"), "challenge_required", false},
		{"manual_deferred", ManualDeferredError("x", "deferred"), "skipped", false},
		{"permission", PermissionError("x", "VIP only"), "blocked", false},
		{"credential", CredentialError("x", "login required"), "credential_error", false},
		{"website", WebsiteError("x", "bad markup"), "http_error", false},
		{"invalid_response", InvalidResponseError("x", "missing key"), "invalid_response", false},
		{"other", OtherError("x", "runtime error"), "other", false},
		{"network_timeout", timeoutErr, "timeout", true},
		{"network_dns", dnsCrawl, "dns_error", true},
		{"network_tls", tlsCrawl, "tls_error", true},
		{"network_plain", NetworkError("x", 0, errors.New("connection refused")), "network_error", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := crawlkit.ClassifyException(tc.err); got != tc.health {
				t.Fatalf("ClassifyException(%v) = %q, want %q", tc.err, got, tc.health)
			}
			if crawlErr, ok := tc.err.(*CrawlError); ok {
				if got := crawlErr.HealthStatus(); got != tc.health {
					t.Fatalf("HealthStatus() = %q, want %q", got, tc.health)
				}
				if crawlErr.Retryable != tc.retry {
					t.Fatalf("Retryable = %v, want %v", crawlErr.Retryable, tc.retry)
				}
			}
		})
	}
}

func TestAsCrawlErrorWrapsHTTPStatus(t *testing.T) {
	statusErr := &crawlkit.HTTPStatusError{StatusCode: 404, URL: "https://example.test/x"}
	converted := AsCrawlError("x", statusErr)
	if converted.Kind != KindNetwork || converted.StatusCode != 404 || converted.Retryable {
		t.Fatalf("converted = %+v", converted)
	}
	generic := AsCrawlError("x", errors.New("boom"))
	if generic.Kind != KindOther || generic.Reason != "boom" {
		t.Fatalf("generic = %+v", generic)
	}
}
