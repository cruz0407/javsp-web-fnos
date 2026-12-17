package aichat

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"javsp-go/internal/sidecar"
)

func TestSearchWebSearxngParametersTimeoutAndLimit(t *testing.T) {
	config := sidecar.DefaultAISettings()
	config.SearchProvider = "searxng"
	config.SearchURL = "http://search.local:8080"
	config.SearchResults = 1
	config.SearchTimeout = 7
	var gotURL string
	var gotTimeout time.Duration
	var gotTrusted bool
	client := &SearchClient{
		PublicTarget: func(string, bool) bool { return true },
		Fetch: func(ctx context.Context, rawURL string, timeout time.Duration, trusted bool) (string, []byte, error) {
			gotURL, gotTimeout, gotTrusted = rawURL, timeout, trusted
			return rawURL, []byte(`{"results":[{"url":"https://public.test/one","title":"one","content":"first"},{"url":"https://public.test/two","title":"two","content":"second"}]}`), nil
		},
	}
	results, err := client.SearchWeb(context.Background(), "query", config)
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if !strings.Contains(gotURL, "/search?q=query&format=json") {
		t.Fatalf("searxng url = %q", gotURL)
	}
	if gotTimeout != 7*time.Second || !gotTrusted {
		t.Fatalf("timeout=%v trusted=%v", gotTimeout, gotTrusted)
	}
	if len(results) != 1 || results[0]["url"] != "https://public.test/one" || results[0]["title"] != "one" || results[0]["snippet"] != "first" {
		t.Fatalf("results=%v", results)
	}
}

func TestSearchWebBingRSSFilteringAndDedupe(t *testing.T) {
	config := sidecar.DefaultAISettings()
	config.SearchResults = 8
	config.SearchTimeout = 7
	rss := `<rss><channel>
		<item><title>JavSP 首页</title><link>https://public.test/home</link><description>desc one</description></item>
		<item><title>重复</title><link>https://public.test/home</link><description>dup</description></item>
		<item><title>私有地址</title><link>https://private.test/x</link><description>skip</description></item>
		<item><title>第二个</title><link>https://public.test/two</link><description>` + strings.Repeat("长", 2500) + `</description></item>
	</channel></rss>`
	var gotURL string
	client := &SearchClient{
		Fetch: func(ctx context.Context, rawURL string, timeout time.Duration, trusted bool) (string, []byte, error) {
			gotURL = rawURL
			if trusted {
				t.Fatal("bing fetch must not be trusted")
			}
			return rawURL, []byte(rss), nil
		},
		PublicTarget: func(rawURL string, allowFake bool) bool {
			return !strings.Contains(rawURL, "private.test")
		},
	}
	results, err := client.SearchWeb(context.Background(), "JavSP", config)
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if !strings.Contains(gotURL, "https://www.bing.com/search?q=JavSP&format=rss") {
		t.Fatalf("bing url = %q", gotURL)
	}
	if len(results) != 2 || results[0]["url"] != "https://public.test/home" || results[1]["url"] != "https://public.test/two" {
		t.Fatalf("results=%v", results)
	}
	if len([]rune(results[1]["snippet"].(string))) != 2000 {
		t.Fatalf("snippet length=%d", len([]rune(results[1]["snippet"].(string))))
	}
}

func TestSearchWebDisabledAndErrors(t *testing.T) {
	config := sidecar.DefaultAISettings()
	config.SearchEnabled = false
	var calls int32
	client := &SearchClient{
		Fetch: func(ctx context.Context, rawURL string, timeout time.Duration, trusted bool) (string, []byte, error) {
			atomic.AddInt32(&calls, 1)
			return rawURL, nil, nil
		},
		PublicTarget: func(string, bool) bool { return true },
	}
	if _, err := client.SearchWeb(context.Background(), "test", config); err == nil || err.Error() != "联网搜索已关闭，请到系统设置 → AI 接入中启用" {
		t.Fatalf("disabled error = %v", err)
	}
	if atomic.LoadInt32(&calls) != 0 {
		t.Fatal("disabled search made a request")
	}
	enabled := sidecar.DefaultAISettings()
	enabled.SearchProvider = "searxng"
	enabled.SearchURL = ""
	if _, err := client.SearchWeb(context.Background(), "test", enabled); err == nil || err.Error() != "未能取得搜索结果，请检查搜索服务、JSON 输出配置及网络连接" {
		t.Fatalf("missing searxng url error = %v", err)
	}
	failing := &SearchClient{
		Fetch: func(ctx context.Context, rawURL string, timeout time.Duration, trusted bool) (string, []byte, error) {
			return "", nil, errors.New("network down")
		},
		PublicTarget: func(string, bool) bool { return true },
	}
	if _, err := failing.SearchWeb(context.Background(), "test", sidecar.DefaultAISettings()); err == nil || err.Error() != "未能取得搜索结果，请检查搜索服务、JSON 输出配置及网络连接" {
		t.Fatalf("fetch error = %v", err)
	}
}

func TestPublicTargetSSRFGuard(t *testing.T) {
	client := &SearchClient{
		Resolve: func(host string) ([]net.IP, error) {
			switch host {
			case "example.test":
				return []net.IP{net.ParseIP("93.184.216.34")}, nil
			case "private.test":
				return []net.IP{net.ParseIP("127.0.0.1")}, nil
			case "fake.test":
				return []net.IP{net.ParseIP("198.18.0.5")}, nil
			default:
				return nil, errors.New("nx")
			}
		},
	}
	for _, raw := range []string{"http://user:pass@example.com", "http://127.0.0.1:8080/", "file:///etc/passwd", "https://private.test/x", "https://nx.test/x"} {
		if client.isPublicTarget(raw, true) {
			t.Errorf("isPublicTarget(%q) allowed", raw)
		}
	}
	if !client.isPublicTarget("https://example.test/a", false) {
		t.Fatal("public URL rejected")
	}
	if client.isPublicTarget("https://fake.test/a", false) {
		t.Fatal("fake-IP range must be rejected for ai_web")
	}
	if !client.isPublicTarget("https://fake.test/a", true) {
		t.Fatal("Clash fake-IP range must be allowed for AI scraping search")
	}
}

func TestSearchPrivateRedirectBlocked(t *testing.T) {
	var requests int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		http.Redirect(w, r, "http://127.0.0.1/private", http.StatusFound)
	}))
	defer server.Close()
	var checks int32
	client := &SearchClient{
		HTTPClient: server.Client(),
		PublicTarget: func(rawURL string, allowFake bool) bool {
			atomic.AddInt32(&checks, 1)
			return atomic.LoadInt32(&checks) == 1
		},
	}
	if _, _, err := client.defaultFetch(context.Background(), server.URL, time.Second, false); err == nil {
		t.Fatal("private redirect was not blocked")
	}
	if atomic.LoadInt32(&requests) != 1 {
		t.Fatalf("requests=%d want 1", requests)
	}
}
