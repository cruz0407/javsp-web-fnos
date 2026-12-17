package sites

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"javsp-go/internal/provider"
)

func TestPrestigeParseMatchesPythonGolden(t *testing.T) {
	htmlBody := readTestFile(t, "prestige", "detail.html")
	var gotHost, gotPath, gotQuery, gotCookie string
	site := newTestSite(t, func(w http.ResponseWriter, r *http.Request) {
		gotHost = r.Host
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		gotCookie = r.Header.Get("Cookie")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(htmlBody))
	})
	prestige := NewPrestige(site.deps(nil))
	movie := provider.NewMovieInfo("ABP-647")
	if err := prestige.Parse(context.Background(), movie); err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if gotHost != "www.prestige-av.com" || gotPath != "/goods/goods_detail.php" || gotQuery != "sku=ABP-647" {
		t.Fatalf("request = host=%q path=%q query=%q", gotHost, gotPath, gotQuery)
	}
	if !strings.Contains(gotCookie, "__age_auth__=true") {
		t.Fatalf("prestige cookie missing __age_auth__=true: %q", gotCookie)
	}
	assertMovieGolden(t, movie, "prestige", "ABP-647.json")
}

func TestPrestigeErrorHealthTable(t *testing.T) {
	cases := []struct {
		name       string
		handler    http.HandlerFunc
		wantHealth string
		check      func(t *testing.T, err error)
	}{
		{
			name: "404",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusNotFound)
			},
			wantHealth: "not_found",
			check: func(t *testing.T, err error) {
				requireStatusError(t, err, 404)
			},
		},
		{
			name: "403_region_block",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte("forbidden"))
			},
			wantHealth: "blocked",
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindBlocked)
				if crawlErr.Reason != "prestige不允许从当前IP所在地区访问，请尝试更换为日本地区代理" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name: "429",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusTooManyRequests)
			},
			wantHealth: "http_error",
			check: func(t *testing.T, err error) {
				requireStatusError(t, err, 429)
			},
		},
		{
			name: "500_means_not_found",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
			},
			wantHealth: "not_found",
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindNotFound)
				if crawlErr.Reason != "javsp.web.prestige: 未找到影片: 'ABC-000'" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name: "500_with_body_still_not_found",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte("server error"))
			},
			wantHealth: "not_found",
			check: func(t *testing.T, err error) {
				requireCrawlError(t, err, provider.KindNotFound)
			},
		},
		{
			name: "empty_body",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
			},
			wantHealth: "other",
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindOther)
				if crawlErr.Reason != "Document is empty" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name: "structure_change_missing_section",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`<html><body><div>layout changed</div></body></html>`))
			},
			wantHealth: "not_found",
			check: func(t *testing.T, err error) {
				requireCrawlError(t, err, provider.KindNotFound)
			},
		},
		{
			name: "structure_change_missing_required_field",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`<html><body><section class="px-4 mb-4 md:px-8 md:mb-16"><h1><span>ABC-000</span>Title</h1></section></body></html>`))
			},
			wantHealth: "invalid_response",
			check: func(t *testing.T, err error) {
				requireCrawlError(t, err, provider.KindInvalidResponse)
			},
		},
		{
			name: "challenge_200",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`<html><head><title>Just a moment...</title></head><body><div id="cf_chl_opt">cloudflare</div><script src="/cdn-cgi/challenge-platform/orchestrate/x"></script></body></html>`))
			},
			wantHealth: "challenge_required",
			check: func(t *testing.T, err error) {
				requireCrawlError(t, err, provider.KindChallenge)
			},
		},
		{
			name: "challenge_header_200",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("cf-mitigated", "challenge")
				_, _ = w.Write([]byte(`<html><body>checking</body></html>`))
			},
			wantHealth: "challenge_required",
			check: func(t *testing.T, err error) {
				requireCrawlError(t, err, provider.KindChallenge)
			},
		},
		{
			name: "redirect_to_login_page",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/goods/goods_detail.php" {
					http.Redirect(w, r, "https://www.prestige-av.com/login/", http.StatusFound)
					return
				}
				_, _ = w.Write([]byte(`<html><body><div>login form</div></body></html>`))
			},
			wantHealth: "not_found",
			check: func(t *testing.T, err error) {
				requireCrawlError(t, err, provider.KindNotFound)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			site := newTestSite(t, tc.handler)
			prestige := NewPrestige(site.deps(nil))
			movie := provider.NewMovieInfo("ABC-000")
			err := prestige.Parse(context.Background(), movie)
			if err == nil {
				t.Fatal("expected error")
			}
			tc.check(t, err)
			if got := errorHealth(err); got != tc.wantHealth {
				t.Fatalf("health = %q, want %q (err=%v)", got, tc.wantHealth, err)
			}
		})
	}
}

func TestPrestigeIdentityAndCopy(t *testing.T) {
	prestige := NewPrestige(provider.Deps{})
	if prestige.Name() != "prestige" || prestige.Site() != "prestige" {
		t.Fatalf("identity = %q/%q", prestige.Name(), prestige.Site())
	}
	if !prestige.SupportsCopy() {
		t.Fatal("prestige should support copy")
	}
}
