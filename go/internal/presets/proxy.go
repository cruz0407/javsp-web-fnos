package presets

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/proxy"

	"javsp-go/internal/contracts/pyjson"
)

// geoEndpoints mirrors server._GEO_IP_ENDPOINTS.
var geoEndpoints = []string{"https://ipwho.is/", "https://ipapi.co/json/"}

// japanRestrictedCrawlers mirrors server._JAPAN_RESTRICTED_CRAWLERS (crawler
// name -> site label, domain). Iteration order is the Python dict order.
var japanRestrictedCrawlers = []struct {
	crawler string
	name    string
	domain  string
}{
	{"mgstage", "MGStage", "mgstage.com"},
	{"prestige", "Prestige", "prestige-av.com"},
	{"fc2", "FC2", "adult.contents.fc2.com"},
	{"fanza", "FANZA", "dmm.co.jp"},
}

var proxyTimeoutRE = regexp.MustCompile(`(?i)^PT(?:(\d+)M)?(?:(\d+(?:\.\d+)?)S)?$`)

// proxyTestTimeout mirrors server._proxy_test_timeout: keep the interactive
// test quick even when the preset has a long timeout.
func proxyTestTimeout(value string) int {
	match := proxyTimeoutRE.FindStringSubmatch(strings.TrimSpace(value))
	if match == nil {
		return 6
	}
	minutes := 0
	if match[1] != "" {
		minutes, _ = strconv.Atoi(match[1])
	}
	seconds := 0.0
	if match[2] != "" {
		seconds, _ = strconv.ParseFloat(match[2], 64)
	}
	total := float64(minutes*60) + seconds
	if total == 0 {
		total = 6
	}
	clamped := int(total)
	if clamped < 2 {
		clamped = 2
	}
	if clamped > 10 {
		clamped = 10
	}
	return clamped
}

// selectedCrawlers mirrors server._selected_crawlers: a selection mapping (or
// its YAML text) flattens to the lowercased crawler names.
func selectedCrawlers(value any) map[string]bool {
	switch typed := value.(type) {
	case string:
		parsed, yamlErr := parseYAML(typed)
		if yamlErr != nil {
			return map[string]bool{}
		}
		if !truthy(parsed) {
			parsed = pyjson.NewOrderedMap()
		}
		return selectedCrawlers(parsed)
	case *pyjson.OrderedMap:
		if typed == nil {
			return map[string]bool{}
		}
		if selection, has := typed.Get("selection"); has {
			switch selection.(type) {
			case *pyjson.OrderedMap, string:
				return selectedCrawlers(selection)
			}
		}
		selected := map[string]bool{}
		for _, key := range typed.Keys() {
			item, _ := typed.Get(key)
			list, isList := item.([]any)
			if !isList {
				continue
			}
			for _, crawler := range list {
				name := strings.ToLower(strings.TrimSpace(pyStr(crawler)))
				selected[name] = true
			}
		}
		return selected
	default:
		return map[string]bool{}
	}
}

// validateProxyServer mirrors the ProxyConnectivityTestBody edge plus the
// scheme/host validation in _proxy_connectivity_test.
func normalizeProxyServer(raw string) (string, *apiError) {
	trimmed := strings.TrimSpace(raw)
	switch strings.ToLower(trimmed) {
	case "", "null", "~":
		return "", nil
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "", fail(400, "代理服务器地址必须是 http、https、socks5 或 socks5h 地址")
	}
	scheme := strings.ToLower(parsed.Scheme)
	if (scheme != "http" && scheme != "https" && scheme != "socks5" && scheme != "socks5h") || parsed.Hostname() == "" {
		return "", fail(400, "代理服务器地址必须是 http、https、socks5 或 socks5h 地址")
	}
	return trimmed, nil
}

// buildProxyClient mirrors requests.Session(trust_env=False) with the proxy
// applied to http/https. socks5/socks5h go through golang.org/x/net/proxy; the
// hostname is resolved by the proxy (socks5h semantics) for both spellings.
func buildProxyClient(rawProxy string, timeout time.Duration) (*http.Client, error) {
	transport := &http.Transport{Proxy: nil}
	if rawProxy != "" {
		parsed, err := url.Parse(rawProxy)
		if err != nil {
			return nil, err
		}
		scheme := strings.ToLower(parsed.Scheme)
		if scheme == "http" || scheme == "https" {
			transport.Proxy = http.ProxyURL(parsed)
		} else {
			var auth *proxy.Auth
			if parsed.User != nil {
				password, _ := parsed.User.Password()
				auth = &proxy.Auth{User: parsed.User.Username(), Password: password}
			}
			dialer, dialErr := proxy.SOCKS5("tcp", parsed.Host, auth, proxy.Direct)
			if dialErr != nil {
				return nil, dialErr
			}
			transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
				type contextDialer interface {
					DialContext(ctx context.Context, network, address string) (net.Conn, error)
				}
				if cd, ok := dialer.(contextDialer); ok {
					return cd.DialContext(ctx, network, address)
				}
				return dialer.Dial(network, address)
			}
		}
	}
	return &http.Client{Transport: transport, Timeout: timeout}, nil
}

// proxyConnectivityTest mirrors server._proxy_connectivity_test. geoClient is
// optional (tests); nil builds a client honoring rawProxy.
func (s *Service) proxyConnectivityTest(proxyServer string, crawlerSelection any, presetID, timeout string, geoClient *http.Client) (*pyjson.OrderedMap, *apiError) {
	rawProxy, proxyErr := normalizeProxyServer(proxyServer)
	if proxyErr != nil {
		return nil, proxyErr
	}
	client := geoClient
	if client == nil {
		built, err := buildProxyClient(rawProxy, time.Duration(proxyTestTimeout(timeout))*time.Second)
		if err != nil {
			return nil, fail(400, "代理服务器地址必须是 http、https、socks5 或 socks5h 地址")
		}
		client = built
	}
	route := "直连"
	if rawProxy != "" {
		route = "配置代理"
	}
	reachable := false
	ip := ""
	country := ""
	endpoints := s.deps.GeoEndpoints
	if len(endpoints) == 0 {
		endpoints = geoEndpoints
	}
	for _, endpoint := range endpoints {
		request, err := http.NewRequest(http.MethodGet, endpoint, nil)
		if err != nil {
			continue
		}
		request.Header.Set("Accept", "application/json")
		response, err := client.Do(request)
		if err != nil {
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(response.Body, 2<<20))
		_ = response.Body.Close()
		if readErr != nil || response.StatusCode < 200 || response.StatusCode >= 300 {
			continue
		}
		data := map[string]any{}
		if err := json.Unmarshal(body, &data); err != nil {
			continue
		}
		value := firstTruthy(data["country_code"], data["country"])
		countryText := strings.ToUpper(pyStr(value))
		if countryText != "" {
			reachable = true
			ip = strings.TrimSpace(pyStr(firstTruthy(data["ip"])))
			country = countryText
			break
		}
	}
	selected := selectedCrawlers(crawlerSelection)
	if len(selected) == 0 {
		if preset := s.store.GetPreset(presetID); preset != nil {
			public := s.publicPreset(preset)
			if formValues, ok := public.Get("form_values"); ok {
				if formMap, isMap := formValues.(*pyjson.OrderedMap); isMap && formMap != nil {
					if crawlerValue, has := formMap.Get("crawler"); has {
						if crawler, isCrawler := crawlerValue.(*pyjson.OrderedMap); isCrawler && crawler != nil {
							if selection, hasSelection := crawler.Get("selection"); hasSelection {
								selected = selectedCrawlers(selection)
							}
						}
					}
				}
			}
		}
	}
	siteNames := []string{}
	domains := []string{}
	for _, entry := range japanRestrictedCrawlers {
		if selected[entry.crawler] {
			siteNames = append(siteNames, entry.name)
			domains = append(domains, entry.domain)
		}
	}
	hint := ""
	if len(domains) > 0 {
		sorted := dedupeStrings(domains)
		sort.Strings(sorted)
		rules := make([]string, 0, len(sorted))
		for _, domain := range sorted {
			rules = append(rules, "  - DOMAIN-SUFFIX,"+domain+",JP")
		}
		hint = "Clash/Mihomo 覆写提示（先确保存在名为 JP 的日本策略组）：\nrules:\n" + strings.Join(rules, "\n")
	}
	siteList := make([]any, 0, len(siteNames))
	for _, name := range siteNames {
		siteList = append(siteList, name)
	}
	japanRequired := len(siteNames) > 0
	var japanCompatible any
	if japanRequired {
		japanCompatible = reachable && country == "JP"
	}
	preflight := "网络预检：当前爬虫选择中没有需要日本出口地区的爬虫。"
	if japanRequired {
		siteText := strings.Join(siteNames, "、")
		switch {
		case reachable && country == "JP":
			preflight = fmt.Sprintf("网络预检：正在检查 %s 所需的出口地区\n网络预检通过：%s 的%s出口地区满足已知限制。", siteText, siteText, route)
		case !reachable:
			preflight = fmt.Sprintf("网络预检：正在检查 %s 所需的出口地区\n"+
				"网络预检：无法查询%s出口地区；将继续执行刮削。\n"+
				"网络预检警告：已启用的 %s 存在日本地区访问限制，但无法查询%s出口地区。"+
				"这些爬虫可能返回 403、登录页或地区限制页面；刮削会继续，其他爬虫不受影响。",
				siteText, route, siteText, route)
		default:
			preflight = fmt.Sprintf("网络预检：正在检查 %s 所需的出口地区\n"+
				"网络预检警告：已启用的 %s 存在日本地区访问限制，但当前%s出口地区为 %s。"+
				"这些爬虫可能返回 403、登录页或地区限制页面；刮削会继续，其他爬虫不受影响。",
				siteText, siteText, route, country)
		}
	}
	return pyjson.NewOrderedMap().
		Set("route", route).
		Set("proxy_configured", rawProxy != "").
		Set("reachable", reachable).
		Set("ip", ip).
		Set("country", country).
		Set("restricted_sites", siteList).
		Set("japan_required", japanRequired).
		Set("japan_compatible", japanCompatible).
		Set("clash_mihomo_hint", hint).
		Set("preflight_message", preflight), nil
}

// firstTruthy mirrors Python's `a or b`.
func firstTruthy(values ...any) any {
	for _, value := range values {
		if truthy(value) {
			return value
		}
	}
	return nil
}
