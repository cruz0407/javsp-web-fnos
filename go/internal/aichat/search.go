package aichat

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"javsp-go/internal/sidecar"
)

const (
	searchMaxBytes = 1_500_000
	searchUA       = "Mozilla/5.0 (compatible; JavSP-WEB/1.0)"
)

// SearchClient implements ai_scrape.search_web. The transport pieces are
// fields so tests can inject a deterministic address resolver/fetcher without
// touching the SSRF guard used in production.
type SearchClient struct {
	HTTPClient   *http.Client
	Resolve      func(host string) ([]net.IP, error)
	Fetch        func(ctx context.Context, rawURL string, timeout time.Duration, trusted bool) (string, []byte, error)
	PublicTarget func(rawURL string, allowFake bool) bool
}

func newSearchClient(client *http.Client) *SearchClient {
	if client == nil {
		client = &http.Client{}
	}
	return &SearchClient{HTTPClient: client}
}

func runeSlice(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit])
}

// isPublicIP mirrors ipaddress.is_global closely enough for SSRF checks.
func isPublicIP(ip net.IP, allowFake bool) bool {
	if ip == nil {
		return false
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() || ip.IsMulticast() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsInterfaceLocalMulticast() {
		return false
	}
	if !ip.IsGlobalUnicast() {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		if v4[0] == 198 && (v4[1] == 18 || v4[1] == 19) {
			return allowFake
		}
		if v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
			return false
		}
		if v4[0] == 192 && v4[1] == 0 && v4[2] == 0 {
			return false
		}
		if v4[0] == 192 && v4[1] == 0 && v4[2] == 2 {
			return false
		}
		if v4[0] == 198 && v4[1] == 51 && v4[2] == 100 {
			return false
		}
		if v4[0] == 203 && v4[1] == 0 && v4[2] == 113 {
			return false
		}
		if v4[0] == 192 && v4[1] == 88 && v4[2] == 99 {
			return false
		}
	}
	return true
}

func parsePublicTarget(rawURL string) (*url.URL, bool) {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" ||
		parsed.User != nil {
		return nil, false
	}
	if port := parsed.Port(); port != "" && port != "80" && port != "443" {
		return nil, false
	}
	return parsed, true
}

func (c *SearchClient) resolve(host string) ([]net.IP, error) {
	if c.Resolve != nil {
		return c.Resolve(host)
	}
	return net.LookupIP(host)
}

func (c *SearchClient) defaultPublicTarget(rawURL string, allowFake bool) bool {
	parsed, ok := parsePublicTarget(rawURL)
	if !ok {
		return false
	}
	addresses, err := c.resolve(parsed.Hostname())
	if err != nil || len(addresses) == 0 {
		return false
	}
	for _, ip := range addresses {
		if !isPublicIP(ip, allowFake) {
			return false
		}
	}
	return true
}

func (c *SearchClient) isPublicTarget(rawURL string, allowFake bool) bool {
	if c.PublicTarget != nil {
		return c.PublicTarget(rawURL, allowFake)
	}
	return c.defaultPublicTarget(rawURL, allowFake)
}

func resolveRedirect(base, location string) string {
	baseURL, err := url.Parse(base)
	if err != nil {
		return ""
	}
	target, err := url.Parse(location)
	if err != nil {
		return ""
	}
	return baseURL.ResolveReference(target).String()
}

func isRedirect(status int) bool {
	switch status {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	}
	return false
}

func (c *SearchClient) defaultFetch(ctx context.Context, rawURL string, timeout time.Duration, trusted bool) (string, []byte, error) {
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	deadline := time.Now().Add(timeout)
	current := rawURL
	client := c.HTTPClient
	if client == nil {
		client = &http.Client{}
	}
	noRedirect := *client
	noRedirect.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}
	for hop := 0; hop < 4; hop++ {
		if !trusted && !c.isPublicTarget(current, true) {
			return "", nil, &sidecar.AIError{Message: "AI 资料地址不是可公开访问的网页"}
		}
		trusted = false
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return "", nil, &sidecar.AIError{Message: "AI 资料网页过大或读取超时"}
		}
		reqCtx, cancel := context.WithDeadline(ctx, deadline)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, current, nil)
		if err != nil {
			cancel()
			return "", nil, &sidecar.AIError{Message: "AI 资料网页过大或读取超时"}
		}
		req.Header.Set("User-Agent", searchUA)
		resp, err := noRedirect.Do(req)
		if err != nil {
			cancel()
			return "", nil, &sidecar.AIError{Message: "AI 资料网页过大或读取超时"}
		}
		if isRedirect(resp.StatusCode) {
			location := resp.Header.Get("Location")
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
			resp.Body.Close()
			cancel()
			next := resolveRedirect(current, location)
			if next == "" {
				return "", nil, &sidecar.AIError{Message: "AI 资料网页重定向次数过多"}
			}
			current = next
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
			resp.Body.Close()
			cancel()
			return "", nil, &sidecar.AIError{Message: "AI 资料网页过大或读取超时"}
		}
		data, readErr := io.ReadAll(io.LimitReader(resp.Body, searchMaxBytes+1))
		resp.Body.Close()
		cancel()
		if readErr != nil || len(data) > searchMaxBytes || time.Now().After(deadline) {
			return "", nil, &sidecar.AIError{Message: "AI 资料网页过大或读取超时"}
		}
		return current, data, nil
	}
	return "", nil, &sidecar.AIError{Message: "AI 资料网页重定向次数过多"}
}

func (c *SearchClient) fetch(ctx context.Context, rawURL string, timeout time.Duration, trusted bool) (string, []byte, error) {
	if c.Fetch != nil {
		return c.Fetch(ctx, rawURL, timeout, trusted)
	}
	return c.defaultFetch(ctx, rawURL, timeout, trusted)
}

type searchRow struct {
	URL     string
	Title   string
	Snippet string
}

type bingRSS struct {
	Channel struct {
		Items []struct {
			Title       string `xml:"title"`
			Link        string `xml:"link"`
			Description string `xml:"description"`
		} `xml:"item"`
	} `xml:"channel"`
}

// SearchWeb mirrors ai_scrape.search_web.
func (c *SearchClient) SearchWeb(ctx context.Context, query string, config sidecar.AISettings) ([]map[string]any, error) {
	if !config.SearchEnabled {
		return nil, &sidecar.AIError{Message: "联网搜索已关闭，请到系统设置 → AI 接入中启用"}
	}
	provider := config.SearchProvider
	if provider == "" {
		provider = "bing"
	}
	timeoutSec := config.SearchTimeout
	if timeoutSec <= 0 {
		timeoutSec = 15
	}
	timeout := time.Duration(timeoutSec) * time.Second
	limit := config.SearchResults
	if limit <= 0 {
		limit = 8
	}
	rows, err := func() ([]searchRow, error) {
		if provider == "searxng" {
			base := strings.TrimRight(config.SearchURL, "/")
			if base == "" {
				return nil, &sidecar.AIError{Message: "请填写 SearXNG 搜索服务 URL"}
			}
			endpoint := base
			if !strings.HasSuffix(endpoint, "/search") {
				endpoint += "/search"
			}
			endpoint += "?q=" + url.QueryEscape(query) + "&format=json"
			_, raw, ferr := c.fetch(ctx, endpoint, timeout, true)
			if ferr != nil {
				return nil, ferr
			}
			var payload map[string]any
			if jerr := json.Unmarshal(raw, &payload); jerr != nil {
				return nil, jerr
			}
			entries, ok := payload["results"].([]any)
			if !ok {
				return nil, &sidecar.AIError{Message: "invalid searxng payload"}
			}
			out := make([]searchRow, 0, len(entries))
			for _, entry := range entries {
				item, ok := entry.(map[string]any)
				if !ok {
					return nil, &sidecar.AIError{Message: "invalid searxng entry"}
				}
				out = append(out, searchRow{
					URL:     stringOrEmpty(item["url"]),
					Title:   stringOrEmpty(item["title"]),
					Snippet: stringOrEmpty(item["content"]),
				})
			}
			return out, nil
		}
		endpoint := "https://www.bing.com/search?q=" + url.QueryEscape(query) + "&format=rss"
		_, raw, ferr := c.fetch(ctx, endpoint, timeout, false)
		if ferr != nil {
			return nil, ferr
		}
		var feed bingRSS
		if xerr := xml.Unmarshal(raw, &feed); xerr != nil {
			return nil, xerr
		}
		out := make([]searchRow, 0, len(feed.Channel.Items))
		for _, item := range feed.Channel.Items {
			out = append(out, searchRow{URL: item.Link, Title: item.Title, Snippet: item.Description})
		}
		return out, nil
	}()
	if err != nil {
		return nil, &sidecar.AIError{Message: "未能取得搜索结果，请检查搜索服务、JSON 输出配置及网络连接"}
	}
	output := make([]map[string]any, 0, limit)
	seen := map[string]bool{}
	if len(rows) > limit {
		rows = rows[:limit]
	}
	for _, item := range rows {
		if item.URL == "" || seen[item.URL] || !c.isPublicTarget(item.URL, true) {
			continue
		}
		seen[item.URL] = true
		output = append(output, map[string]any{
			"url":     item.URL,
			"title":   runeSlice(item.Title, 500),
			"snippet": runeSlice(item.Snippet, 2000),
		})
	}
	return output, nil
}

func stringOrEmpty(v any) string {
	if text, ok := v.(string); ok {
		return text
	}
	return ""
}
