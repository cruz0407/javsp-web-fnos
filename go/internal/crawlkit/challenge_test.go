package crawlkit

import (
	"net/http"
	"testing"
)

func TestIsChallengeMatchesPythonGate(t *testing.T) {
	headers := http.Header{"Cf-Mitigated": []string{"challenge"}}
	if IsChallenge(429, headers, "<title>Just a moment...</title> cloudflare") {
		t.Fatal("429 must never be treated as an interactive challenge")
	}
	if !IsChallenge(403, headers, "anything") {
		t.Fatal("cf-mitigated challenge header must win")
	}
	cases := []struct {
		name   string
		status int
		body   string
		want   bool
	}{
		{"just_a_moment", 403, `<html><title>Just a moment...</title><script src="/cdn-cgi/challenge-platform/h/b"></script></html>`, true},
		{"attention_required", 503, `<title>Attention Required! | Cloudflare</title>`, true},
		{"cf_chl_marker", 200, `<title>Just a moment...</title> cf-chl-bypass`, true},
		{"no_cloudflare_marker", 403, `<title>Just a moment...</title> generic page`, false},
		{"normal_page", 200, `<title>Movie - JavDB</title><body>ok</body>`, false},
		{"wrong_status", 404, `<title>Just a moment...</title> cloudflare`, false},
		{"429_title", 429, `<title>Just a moment...</title> cloudflare`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsChallenge(tc.status, nil, tc.body); got != tc.want {
				t.Fatalf("IsChallenge(%d) = %v, want %v", tc.status, got, tc.want)
			}
		})
	}
}

func TestDetectChallengeJavinizerHighConfidence(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   bool
	}{
		{"cf_chl_opt", 403, `<script>window._cf_chl_opt = {}</script>`, true},
		{"enable_js", 403, `Please Enable JavaScript and cookies to continue`, true},
		{"checking_browser", 503, `Checking your browser before accessing`, true},
		{"cf_error_details", 403, `<div class="cf-error-details">blocked</div>`, true},
		{"challenge_platform_path", 200, `<script src="/cdn-cgi/challenge-platform/orchestrate/v1"></script>`, true},
		{"title_only", 403, `<title>Just a moment...</title>`, false},
		{"title_cloudflare", 403, `<title>Just a moment...</title> cloudflare`, true},
		{"one_more_step", 403, `<title>One more step</title> cloudflare`, true},
		{"forbidden", 403, `<html>forbidden</html>`, false},
		{"429_marker", 429, `cf_chl_opt`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := DetectChallenge(tc.status, nil, tc.body)
			if result.Detected != tc.want {
				t.Fatalf("DetectChallenge = %+v, want detected=%v", result, tc.want)
			}
		})
	}
	headerResult := DetectChallenge(403, http.Header{"Cf-Mitigated": []string{"challenge"}}, "")
	if !headerResult.Detected || !headerResult.HighConfidence {
		t.Fatalf("header result = %+v", headerResult)
	}
}

func TestChallengeEvidenceMatchesHealthVocabulary(t *testing.T) {
	if !ChallengeEvidence(403, http.Header{"Cf-Mitigated": []string{"challenge"}}, "") {
		t.Fatal("cf-mitigated header should be challenge evidence")
	}
	if !ChallengeEvidence(403, nil, `站点挑战：正在进行安全验证`) {
		t.Fatal("Chinese challenge wording should be evidence")
	}
	if ChallengeEvidence(403, nil, `<html>forbidden</html>`) {
		t.Fatal("generic forbidden must not be challenge evidence")
	}
}
