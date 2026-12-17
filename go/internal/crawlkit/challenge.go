package crawlkit

import (
	"net/http"
	"regexp"
	"strings"
)

// Challenge detection aligns three parity sources:
//   - vendor/JavSP/javsp/flaresolverr.py:is_challenge (the runtime gate),
//   - go/internal/sidecar/health.go challenge evidence regex,
//   - javinizer-go internal/challengedetect/challenge.go (MIT) high-confidence
//     markers/title corroboration/cf-error-details/challenge-platform path.
//
// Design reference only; no GPL code copied.

var (
	challengeTitleRE = regexp.MustCompile(`(?is)<title[^>]*>\s*(?:just a moment|attention required|one more step)`)
	pythonTitleRE    = regexp.MustCompile(`(?is)<title[^>]*>\s*(?:just a moment|attention required)`)
	challengePathRE  = regexp.MustCompile(`/cdn-cgi/challenge-platform/(?:orchestrate|h/)`)
)

// javinizer challengedetect high-confidence body markers (lowercased).
var challengeHighConfidenceMarkers = []string{
	"cf-browser-verification",
	"cf_chl_",
	"cf-challenge",
	"enable javascript and cookies to continue",
	"checking your browser before accessing",
	"cf-error-details",
	"cf_chl_opt",
	"/cdn-cgi/challenge-platform/",
}

// pythonChallengeMarkers are the markers required alongside the title in
// flaresolverr.is_challenge.
var pythonChallengeMarkers = []string{
	"cloudflare",
	"cf-chl",
	"/cdn-cgi/challenge-platform/",
}

// ChallengeResult carries structured detection evidence for tests and logging.
type ChallengeResult struct {
	Detected       bool
	HighConfidence bool
	Reason         string
}

func headerChallenge(headers http.Header) bool {
	if headers == nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(headers.Get("cf-mitigated")), "challenge")
}

func sampleLower(body string) string {
	if len(body) > 256000 {
		body = body[:256000]
	}
	return strings.ToLower(body)
}

// IsChallenge mirrors flaresolverr.is_challenge exactly. HTTP 429 is never a
// challenge (it is rate limiting / blocked).
func IsChallenge(statusCode int, headers http.Header, body string) bool {
	if statusCode == 429 {
		return false
	}
	if headerChallenge(headers) {
		return true
	}
	if statusCode != 200 && statusCode != 403 && statusCode != 503 {
		return false
	}
	sample := sampleLower(body)
	if !pythonTitleRE.MatchString(sample) {
		return false
	}
	for _, marker := range pythonChallengeMarkers {
		if strings.Contains(sample, marker) {
			return true
		}
	}
	return false
}

// DetectChallenge combines the runtime is_challenge gate with javinizer-style
// high-confidence markers. HighConfidence is true for explicit CF challenge
// artifacts (markers/title corroboration/cf-mitigated/challenge-platform path).
func DetectChallenge(statusCode int, headers http.Header, body string) ChallengeResult {
	if statusCode == 429 {
		return ChallengeResult{}
	}
	if headerChallenge(headers) {
		return ChallengeResult{Detected: true, HighConfidence: true, Reason: "cf-mitigated: challenge"}
	}
	if statusCode != 200 && statusCode != 403 && statusCode != 503 {
		return ChallengeResult{}
	}
	sample := sampleLower(body)
	hasMarker := false
	markerReason := ""
	for _, marker := range challengeHighConfidenceMarkers {
		if strings.Contains(sample, marker) {
			hasMarker = true
			markerReason = marker
			break
		}
	}
	if challengePathRE.MatchString(sample) {
		hasMarker = true
		if markerReason == "" {
			markerReason = "challenge-platform path"
		}
	}
	hasTitle := challengeTitleRE.MatchString(sample)
	if hasTitle && (hasMarker || strings.Contains(sample, "cloudflare")) {
		reason := "title corroboration"
		if markerReason != "" {
			reason = "title + " + markerReason
		}
		return ChallengeResult{Detected: true, HighConfidence: true, Reason: reason}
	}
	// High-confidence inline markers alone are unambiguous CF challenge pages.
	if hasMarker {
		detected := true
		// "cf-error-details" alone is a Cloudflare block/error page rather than
		// an interactive challenge; it still counts as blocked evidence.
		return ChallengeResult{Detected: detected, HighConfidence: true, Reason: markerReason}
	}
	if IsChallenge(statusCode, headers, body) {
		return ChallengeResult{Detected: true, HighConfidence: true, Reason: "flaresolverr.is_challenge"}
	}
	return ChallengeResult{}
}

// ChallengeEvidence reports whether status/headers/body contain health.py
// challenge evidence (used by healthclass classify_response).
func ChallengeEvidence(statusCode int, headers http.Header, body string) bool {
	if IsChallenge(statusCode, headers, body) {
		return true
	}
	text := truncateRunes(body, 8192)
	if headers != nil {
		if header := strings.TrimSpace(headers.Get("cf-mitigated")); header != "" {
			text = "cf-mitigated: " + header + "\n" + text
		}
	}
	return challengeRE.MatchString(text)
}
