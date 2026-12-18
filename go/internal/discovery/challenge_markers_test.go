package discovery

import "testing"

// TestIsChallengePageLocalizedCloudflare pins the challenge markers added for
// the f101w NAS egress interstitial: Cloudflare's localized (Chinese) security
// check / block page has no English "Just a moment" title and may omit
// cf_chl_opt after the widget script runs, so the wording and the Turnstile
// control text count as challenge markers. A normal board page stays clean.
func TestIsChallengePageLocalizedCloudflare(t *testing.T) {
	cases := []struct {
		name, html string
		want       bool
	}{
		{"english title", `<html><head><title>Just a moment...</title></head><body></body></html>`, true},
		{"cf_chl_opt", `<html><body><script>window._cf_chl_opt={};</script></body></html>`, true},
		{"localized interstitial", `<html><head><title>请稍候…</title></head><body>` +
			`<h1>www.f101w.com</h1><p>正在进行安全验证</p>` +
			`<p>本网站使用安全服务防护恶意自动程序。在验证您不是自动程序期间，将显示此页面。</p>` +
			`<p>Ray ID: a6c002385a7dfbc9</p></body></html>`, true},
		{"turnstile control", `<html><head><title>Rankings</title></head><body>` +
			`<div class="cf-turnstile"><span>Verify you are human</span></div></body></html>`, true},
		{"normal board", `<html><head><title>Rankings</title></head><body>` +
			`<div class="videos"><div class="video"><span class="id">ABC-123</span>` +
			`<a href="/cn/1.html">T</a></div></div></body></html>`, false},
	}
	for _, tc := range cases {
		if got := IsChallengePage(tc.html); got != tc.want {
			t.Errorf("%s: IsChallengePage = %v, want %v", tc.name, got, tc.want)
		}
	}
}