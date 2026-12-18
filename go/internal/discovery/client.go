package discovery

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"javsp-go/internal/sidecar"
)

// BrowserUserAgent and BrowserHeaders mirror discovery.py (frozen UA/headers).
const BrowserUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/115.0.0.0 Safari/537.36"

// BrowserHeaders returns a fresh copy of the frozen request headers.
func BrowserHeaders() http.Header {
	h := http.Header{}
	h.Set("User-Agent", BrowserUserAgent)
	h.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,*/*;q=0.8")
	h.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")
	return h
}

// ClientConfig configures the net/http client equivalence to Python requests:
// connect/read timeouts (4s,8s), proxy handling and disabled redirects.
type ClientConfig struct {
	// TrustEnv mirrors requests' default trust_env=True (honors HTTP(S)_PROXY /
	// NO_PROXY). Set false for FlareSolverr's trust_env=False semantics.
	TrustEnv bool
	// Proxies maps scheme ("http","https","all") to proxy URLs. Explicit
	// proxies take precedence over environment variables.
	Proxies        map[string]string
	ConnectTimeout time.Duration
	ReadTimeout    time.Duration
	Transport      http.RoundTripper
}

// Client performs discovery HTTP reads (RankingCache fetch seam).
type Client struct {
	HTTP        *http.Client
	MoreHTTP    *http.Client
	Provider    CookieCloudProvider
	Passthrough *bool
	// HopObserver, when set, receives every MissAV hop's URL, status,
	// headers and decoded body before redirect handling. Diagnostic seam for
	// scripts/missav_probe.py's go-utls variant; nil in production.
	HopObserver func(url string, status int, header http.Header, body []byte)
}

func (c *Client) passthrough() bool {
	if c.Passthrough != nil {
		return *c.Passthrough
	}
	return CFCookiePassthroughEnabled()
}

// NewClient builds the equivalence client. Redirects are never followed
// automatically (allow_redirects=False).
func NewClient(cfg ClientConfig) *Client {
	connect := cfg.ConnectTimeout
	if connect <= 0 {
		connect = 4 * time.Second
	}
	read := cfg.ReadTimeout
	if read <= 0 {
		read = 8 * time.Second
	}
	dialer := &net.Dialer{Timeout: connect, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		DialContext:           dialer.DialContext,
		TLSHandshakeTimeout:   connect,
		ResponseHeaderTimeout: read,
		DisableKeepAlives:     false,
		ForceAttemptHTTP2:     true,
	}
	if cfg.Transport != nil {
		transport = nil
	}
	proxyURL := selectProxy(cfg)
	// proxied records whether this client's HTTPS reads go through a proxy.
	// net/http ignores Transport.DialTLSContext for proxied requests, so the
	// MissAV uTLS fingerprint hook is only installed on direct connections.
	proxied := false
	if cfg.Transport == nil && proxyURL != "" {
		parsed, err := url.Parse(proxyURL)
		if err == nil {
			switch strings.ToLower(parsed.Scheme) {
			case "socks5", "socks5h":
				addr := parsed.Host
				if !strings.Contains(addr, ":") {
					addr += ":1080"
				}
				transport.DialContext = socks5DialContext(dialer, addr)
				proxied = true
			case "socks4", "socks4a":
				addr := parsed.Host
				if !strings.Contains(addr, ":") {
					addr += ":1080"
				}
				transport.DialContext = socks4DialContext(dialer, addr)
				proxied = true
			case "http", "https":
				transport.Proxy = http.ProxyURL(parsed)
				proxied = true
			}
		}
	} else if cfg.Transport == nil && cfg.TrustEnv && len(cfg.Proxies) == 0 {
		transport.Proxy = http.ProxyFromEnvironment
		proxied = transportProxiesURL(transport, cfProxyProbeURL)
	}
	var rt http.RoundTripper = transport
	if cfg.Transport != nil {
		rt = cfg.Transport
	}
	httpClient := &http.Client{
		Transport: rt,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	client := &Client{HTTP: httpClient}
	if cfg.Transport != nil {
		client.MoreHTTP = httpClient
	} else {
		// MissAV (fetch_more_html) mirrors Python requests closely: HTTP/1.1
		// only (requests never negotiates h2) and the classic OpenSSL curve
		// set without Go 1.24+'s post-quantum hybrid, which a strict
		// Cloudflare rule can fingerprint differently from the Python arm.
		more := transport.Clone()
		more.ForceAttemptHTTP2 = false
		more.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
		tlsConfig := more.TLSClientConfig
		if tlsConfig == nil {
			tlsConfig = &tls.Config{}
		} else {
			tlsConfig = tlsConfig.Clone()
		}
		tlsConfig.CurvePreferences = []tls.CurveID{tls.X25519, tls.CurveP256, tls.CurveP384, tls.CurveP521}
		// ALPN http/1.1 only, like urllib3/requests; a cloned transport can
		// otherwise still advertise h2 and then mis-read the frames as HTTP/1.x.
		tlsConfig.NextProtos = []string{"http/1.1"}
		more.TLSClientConfig = tlsConfig
		// uTLS ClientHello fingerprint (189 P19): Go crypto/tls is answered
		// with a Cloudflare 403 on MissAV even with requests' exact headers,
		// ALPN, curves and gzip shape, while Python requests returns 200 at
		// the same moment. Direct MissAV dials therefore handshake with the
		// pinned browser ClientHello; hosts outside cfDirectHosts (JavLibrary
		// included) still use the classic requests-shaped TLS config, and a
		// proxied client keeps it everywhere (net/http only honors
		// DialTLSContext for direct connections).
		if !proxied {
			more.DialTLSContext = cfDialTLSContext(connect, tlsConfig, nil, nil)
		}
		client.MoreHTTP = &http.Client{
			Transport:     more,
			CheckRedirect: httpClient.CheckRedirect,
		}
	}
	return client
}

// cfProxyProbeURL is the MissAV URL used to ask a transport's proxy resolver
// (http.ProxyFromEnvironment) whether that host is proxied.
const cfProxyProbeURL = MissAV + "/cn/weekly-hot"

// transportProxiesURL reports whether the transport's proxy function routes
// rawURL through a proxy.
func transportProxiesURL(transport *http.Transport, rawURL string) bool {
	if transport == nil || transport.Proxy == nil {
		return false
	}
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		return false
	}
	parsed, err := transport.Proxy(req)
	return err == nil && parsed != nil
}

// decodeContentEncoding inflates gzip/deflate bodies when the client sets
// Accept-Encoding explicitly (Go only auto-decodes the gzip it requested).
func decodeContentEncoding(encoding string, body []byte) ([]byte, error) {
	switch strings.ToLower(strings.TrimSpace(encoding)) {
	case "", "identity":
		return body, nil
	case "gzip", "x-gzip":
		reader, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		defer reader.Close()
		return io.ReadAll(reader)
	case "deflate":
		if reader, err := zlib.NewReader(bytes.NewReader(body)); err == nil {
			defer reader.Close()
			if decoded, err := io.ReadAll(reader); err == nil {
				return decoded, nil
			}
		}
		reader := flate.NewReader(bytes.NewReader(body))
		defer reader.Close()
		return io.ReadAll(reader)
	default:
		return body, nil
	}
}

func selectProxy(cfg ClientConfig) string {
	if len(cfg.Proxies) > 0 {
		for _, key := range []string{"all", "https", "http"} {
			if value := strings.TrimSpace(cfg.Proxies[key]); value != "" {
				return value
			}
		}
		return ""
	}
	return ""
}

// socks5DialContext implements RFC 1928 CONNECT (no-auth) with the stdlib
// because golang.org/x/net/proxy is not in go.mod.
func socks5DialContext(dialer *net.Dialer, proxyAddr string) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, target string) (net.Conn, error) {
		conn, err := dialer.DialContext(ctx, "tcp", proxyAddr)
		if err != nil {
			return nil, err
		}
		cleanup := func() { _ = conn.Close() }
		if deadline, ok := ctx.Deadline(); ok {
			_ = conn.SetDeadline(deadline)
		}
		if _, err := conn.Write([]byte{0x05, 0x01, 0x00}); err != nil {
			cleanup()
			return nil, err
		}
		var greeting [2]byte
		if _, err := io.ReadFull(conn, greeting[:]); err != nil {
			cleanup()
			return nil, err
		}
		if greeting[0] != 0x05 || greeting[1] != 0x00 {
			cleanup()
			return nil, errors.New("SOCKS5 代理不接受无认证连接")
		}
		host, portStr, err := net.SplitHostPort(target)
		if err != nil {
			cleanup()
			return nil, err
		}
		port, err := strconv.Atoi(portStr)
		if err != nil {
			cleanup()
			return nil, err
		}
		request := []byte{0x05, 0x01, 0x00}
		if ip := net.ParseIP(host); ip != nil {
			if v4 := ip.To4(); v4 != nil {
				request = append(request, 0x01)
				request = append(request, v4...)
			} else {
				request = append(request, 0x04)
				request = append(request, ip.To16()...)
			}
		} else {
			if len(host) > 255 {
				cleanup()
				return nil, errors.New("SOCKS5 目标主机名过长")
			}
			request = append(request, 0x03, byte(len(host)))
			request = append(request, []byte(host)...)
		}
		request = append(request, byte(port>>8), byte(port))
		if _, err := conn.Write(request); err != nil {
			cleanup()
			return nil, err
		}
		var reply [4]byte
		if _, err := io.ReadFull(conn, reply[:]); err != nil {
			cleanup()
			return nil, err
		}
		if reply[0] != 0x05 || reply[1] != 0x00 {
			cleanup()
			return nil, fmt.Errorf("SOCKS5 代理连接失败（%d）", reply[1])
		}
		var skip int
		switch reply[3] {
		case 0x01:
			skip = 4
		case 0x04:
			skip = 16
		case 0x03:
			var length [1]byte
			if _, err := io.ReadFull(conn, length[:]); err != nil {
				cleanup()
				return nil, err
			}
			skip = int(length[0])
		default:
			cleanup()
			return nil, errors.New("SOCKS5 代理返回了无效地址类型")
		}
		if skip > 0 {
			discard := make([]byte, skip+2)
			if _, err := io.ReadFull(conn, discard); err != nil {
				cleanup()
				return nil, err
			}
		}
		_ = conn.SetDeadline(time.Time{})
		return conn, nil
	}
}

// socks4DialContext implements SOCKS4a CONNECT.
func socks4DialContext(dialer *net.Dialer, proxyAddr string) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, target string) (net.Conn, error) {
		conn, err := dialer.DialContext(ctx, "tcp", proxyAddr)
		if err != nil {
			return nil, err
		}
		host, portStr, err := net.SplitHostPort(target)
		if err != nil {
			_ = conn.Close()
			return nil, err
		}
		port, err := strconv.Atoi(portStr)
		if err != nil {
			_ = conn.Close()
			return nil, err
		}
		request := []byte{0x04, 0x01, byte(port >> 8), byte(port), 0, 0, 0, 1, 0}
		request = append(request, []byte(host)...)
		request = append(request, 0)
		if _, err := conn.Write(request); err != nil {
			_ = conn.Close()
			return nil, err
		}
		var reply [8]byte
		if _, err := io.ReadFull(conn, reply[:]); err != nil {
			_ = conn.Close()
			return nil, err
		}
		if reply[1] != 0x5A {
			_ = conn.Close()
			return nil, errors.New("SOCKS4 代理连接失败")
		}
		return conn, nil
	}
}

// NewFlareSolverrClient mirrors requests.Session with trust_env=False.
func NewFlareSolverrClient(timeout time.Duration) *Client {
	return NewClient(ClientConfig{TrustEnv: false, ConnectTimeout: 5 * time.Second, ReadTimeout: timeout})
}

func contentTypeOf(resp *http.Response) string {
	return resp.Header.Get("Content-Type")
}

// ReadHTML mirrors discovery._read_html.
func ReadHTML(contentType string, body []byte, host string) (string, error) {
	if !strings.Contains(strings.ToLower(contentType), "text/html") {
		return "", NewSourceError(host+" 未返回 HTML", 0, "parse")
	}
	if len(body) > 2*1024*1024 {
		return "", NewSourceError(host+" 响应超出限制", 0, "parse")
	}
	text := string(body)
	if strings.TrimSpace(text) == "" {
		return "", NewSourceError(host+" 返回空页面", 0, "empty")
	}
	if IsChallengePage(text) {
		return "", NewSourceError(host+" 返回 Cloudflare 人机验证页（未自动绕过）", 403, "challenge")
	}
	return text, nil
}

func pythonishErrorName(err error) string {
	if err == nil {
		return ""
	}
	lower := strings.ToLower(err.Error())
	// requests raises ProxyError when the configured proxy cannot be reached
	// (D10: the blackhole/proxy failure mode names ProxyError, not the generic
	// ConnectionError). Go's transport wraps these as "proxyconnect tcp: ...".
	if strings.Contains(lower, "proxyconnect") || strings.Contains(lower, "proxy connection") {
		return "ProxyError"
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		if strings.Contains(lower, "dial") {
			return "ConnectTimeout"
		}
		return "ReadTimeout"
	}
	switch {
	case strings.Contains(lower, "certificate") || strings.Contains(lower, "tls"):
		return "SSLError"
	case strings.Contains(lower, "no such host") || strings.Contains(lower, "name or service"):
		return "ConnectionError"
	default:
		return "ConnectionError"
	}
}

// FetchHTML mirrors discovery.fetch_html: CookieCloud cookies, browser
// headers, Referer for JavLibrary, no redirects, challenge/login/status
// mapping and the 2 MiB response limit.
func (c *Client) FetchHTML(rawURL string) (string, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Host == "" {
		return "", NewSourceError("来源地址无效", 0, "parse")
	}
	hostname := parsed.Hostname()
	host := parsed.Host
	cookies, cookieNote := CookieCloudCookies(rawURL, c.Provider, c.passthrough())
	headers := BrowserHeaders()
	if IsJavLibraryHost(hostname) {
		headers.Set("Referer", parsed.Scheme+"://"+parsed.Host+"/cn/")
	}
	if len(cookies) > 0 {
		parts := make([]string, 0, len(cookies))
		for name, entry := range cookies {
			parts = append(parts, name+"="+entry.Value)
		}
		headers.Set("Cookie", strings.Join(parts, "; "))
	}
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		return "", NewSourceError("来源地址无效", 0, "parse")
	}
	req.Header = headers
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", NewSourceError(fmt.Sprintf("无法读取 %s（%s）", host, pythonishErrorName(err)), 0, "offline")
	}
	defer resp.Body.Close()
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024+1))
	if readErr != nil {
		return "", NewSourceError(fmt.Sprintf("无法读取 %s（%s）", host, pythonishErrorName(readErr)), 0, "offline")
	}
	if resp.StatusCode != http.StatusOK {
		problem := ResponseProblem(resp.StatusCode, resp.Header, resp.Header.Get("Location"), host, hostname, string(body))
		if problem.Code == "challenge" && IsJavLibraryHost(hostname) {
			hint := cookieNote
			if hint == "" {
				hint = "已携带 CookieCloud 匹配 " + hostname + " 的常规登录 Cookie，站点仍要求验证"
			}
			return "", NewSourceError(problem.Message+"；"+hint, problem.Status, problem.Code)
		}
		return "", problem
	}
	if len(body) > 2*1024*1024 {
		return "", NewSourceError(host+" 响应超出限制", 0, "parse")
	}
	return ReadHTML(contentTypeOf(resp), body, host)
}

// FetchMoreHTML mirrors discovery.fetch_more_html: MissAV per-session dm*
// redirects are followed only across same-site (missav.live) hops, max 4.
func (c *Client) FetchMoreHTML(rawURL string) (string, error) {
	current := rawURL
	for hop := 0; hop < 4; hop++ {
		parsed, err := url.Parse(current)
		if err != nil {
			return "", NewSourceError("MissAV 跳转到未知地址", 0, "")
		}
		hostname := parsed.Hostname()
		if hostname != "missav.live" && !strings.HasSuffix(hostname, ".missav.live") {
			return "", NewSourceError("MissAV 跳转到未知地址", 0, "")
		}
		// Same header set as javsp_web.fetch_more_html's requests call; the
		// Accept-Encoding matches requests' default (gzip, deflate), decoded
		// below because an explicit header disables Go's own inflater.
		headers := http.Header{}
		headers.Set("Accept", "text/html")
		headers.Set("Accept-Language", "en,ja;q=0.8")
		headers.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
		headers.Set("Accept-Encoding", "gzip, deflate")
		req, err := http.NewRequest(http.MethodGet, current, nil)
		if err != nil {
			return "", NewSourceError("MissAV 跳转到未知地址", 0, "")
		}
		req.Header = headers
		httpClient := c.MoreHTTP
		if httpClient == nil {
			httpClient = c.HTTP
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			return "", NewSourceError(fmt.Sprintf("无法读取 MissAV（%s）", pythonishErrorName(err)), 0, "offline")
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024+1))
		_ = resp.Body.Close()
		if decoded, decodeErr := decodeContentEncoding(resp.Header.Get("Content-Encoding"), body); decodeErr == nil {
			body = decoded
		}
		if c.HopObserver != nil {
			c.HopObserver(current, resp.StatusCode, resp.Header.Clone(), append([]byte(nil), body...))
		}
		switch resp.StatusCode {
		case 301, 302, 303, 307, 308:
			location := resp.Header.Get("Location")
			if location == "" {
				return "", NewSourceError(fmt.Sprintf("MissAV 返回 HTTP %d 且没有跳转地址", resp.StatusCode), resp.StatusCode, "")
			}
			base, _ := url.Parse(current)
			ref, err := url.Parse(location)
			if err != nil {
				return "", NewSourceError("MissAV 跳转到未知地址", 0, "")
			}
			current = base.ResolveReference(ref).String()
			continue
		case 200:
			if len(body) > 2*1024*1024 {
				return "", NewSourceError("MissAV 响应超出限制", 0, "parse")
			}
			return ReadHTML(contentTypeOf(resp), body, "MissAV")
		default:
			problem := ResponseProblem(resp.StatusCode, resp.Header, resp.Header.Get("Location"), "MissAV", hostname, string(body))
			code := problem.Code
			if code == "" {
				if resp.StatusCode == 429 {
					code = "rate_limit"
				} else {
					code = "forbidden"
				}
			}
			return "", NewSourceError(problem.Message, problem.Status, code)
		}
	}
	return "", NewSourceError("MissAV 跳转次数过多", 0, "")
}

var _ = binary.BigEndian
var _ = sidecar.EnvCFCookiePassthrough
