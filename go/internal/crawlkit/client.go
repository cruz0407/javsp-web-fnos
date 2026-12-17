package crawlkit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"time"
)

// DefaultUserAgent mirrors javsp/web/base.py headers['User-Agent'].
const DefaultUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/115.0.0.0 Safari/537.36"

// DefaultRetry mirrors config.network.retry default (3).
const DefaultRetry = 3

// DefaultNonRetryableStatus mirrors parallel_crawler's retry blacklist
// (400/401/403/404/410/429 and TLS certificate failures).
var DefaultNonRetryableStatus = map[int]bool{
	400: true, 401: true, 403: true, 404: true, 410: true, 429: true,
}

// NonRetryableStatus reports whether status belongs to the frozen blacklist.
func NonRetryableStatus(statusCode int) bool { return DefaultNonRetryableStatus[statusCode] }

// ShouldRetryStatus reports whether an HTTP status is retryable (unlike the
// blacklisted 4xx statuses, 5xx and other errors may be transient).
func ShouldRetryStatus(statusCode int) bool {
	return statusCode >= 400 && !NonRetryableStatus(statusCode)
}

// HTTPStatusError mirrors requests.HTTPError with response metadata so health
// classification can inspect the 403 body / cf-mitigated header.
type HTTPStatusError struct {
	StatusCode int
	URL        string
	Headers    http.Header
	Body       []byte
	TLSFailure bool
}

// Error formats like requests: "403 Client Error: Forbidden for url: ...".
func (e *HTTPStatusError) Error() string {
	if e == nil {
		return ""
	}
	if e.TLSFailure {
		return "TLS certificate verification failed"
	}
	kind := "Client Error"
	if e.StatusCode >= 500 {
		kind = "Server Error"
	}
	text := http.StatusText(e.StatusCode)
	if text == "" {
		return fmt.Sprintf("%d %s for url: %s", e.StatusCode, kind, e.URL)
	}
	return fmt.Sprintf("%d %s: %s for url: %s", e.StatusCode, kind, text, e.URL)
}

// ClientConfig configures the client factory.
type ClientConfig struct {
	Timeout          time.Duration
	Retry            int
	ProxyURL         string
	Mirrors          map[string]string
	TrustEnv         bool // default false: ignore HTTP_PROXY/HTTPS_PROXY/NO_PROXY
	Backoff          time.Duration
	MaxResponseBytes int64
	Transport        http.RoundTripper
	UserAgent        string
	Headers          map[string]string
	// CookieProvider optionally injects domain cookies (CookieCloud / site pool)
	// before explicit per-request cookies.
	CookieProvider func(target *url.URL) map[string]string
	// Notice receives user-visible fallback notices (mirror certificate failure),
	// matching progress_event('notice', message=...).
	Notice func(message string)
}

// ClientFactory builds HTTP clients sharing one transport configuration but
// with independent cookie jars.
type ClientFactory struct {
	cfg       ClientConfig
	transport http.RoundTripper
	ua        string
}

// NewClientFactory validates config and constructs the shared transport.
func NewClientFactory(cfg ClientConfig) (*ClientFactory, error) {
	if cfg.Timeout <= 0 {
		cfg.Timeout = time.Duration(DefaultTimeout * float64(time.Second))
	}
	if cfg.Retry <= 0 {
		cfg.Retry = DefaultRetry
	}
	if cfg.MaxResponseBytes <= 0 {
		cfg.MaxResponseBytes = MaxResponseBytes
	}
	if strings.TrimSpace(cfg.UserAgent) == "" {
		cfg.UserAgent = DefaultUserAgent
	}
	transport := cfg.Transport
	if transport == nil {
		base := &http.Transport{
			Proxy:                 nil, // trust_env=False default
			MaxIdleConns:          64,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   15 * time.Second,
			ExpectContinueTimeout: time.Second,
		}
		if cfg.TrustEnv {
			base.Proxy = http.ProxyFromEnvironment
		}
		if proxy := strings.TrimSpace(cfg.ProxyURL); proxy != "" {
			parsed, err := url.Parse(proxy)
			if err != nil || parsed.Scheme == "" || parsed.Host == "" {
				return nil, errors.New("代理地址无效")
			}
			base.Proxy = http.ProxyURL(parsed)
		}
		transport = base
	}
	return &ClientFactory{cfg: cfg, transport: transport, ua: cfg.UserAgent}, nil
}

// Config returns a copy of the factory configuration.
func (f *ClientFactory) Config() ClientConfig { return f.cfg }

// MirrorFor returns the configured proxy_free mirror for a site.
func (f *ClientFactory) MirrorFor(site string) string {
	if f == nil || f.cfg.Mirrors == nil {
		return ""
	}
	return f.cfg.Mirrors[site]
}

// NewClient builds a client with its own cookie jar.
func (f *ClientFactory) NewClient() (*Client, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	return f.newClientWithJar(jar), nil
}

// NewClientWithJar builds a client reusing an existing cookie jar.
func (f *ClientFactory) NewClientWithJar(jar http.CookieJar) *Client {
	if jar == nil {
		jar, _ = cookiejar.New(nil)
	}
	return f.newClientWithJar(jar)
}

func (f *ClientFactory) newClientWithJar(jar http.CookieJar) *Client {
	httpClient := &http.Client{
		Transport: f.transport,
		Jar:       jar,
		Timeout:   f.cfg.Timeout,
	}
	return &Client{factory: f, HTTP: httpClient, Jar: jar}
}

// Client is one site/per-source HTTP client with a cookie jar and retry policy.
type Client struct {
	factory *ClientFactory
	HTTP    *http.Client
	Jar     http.CookieJar
}

// RequestOptions customizes one request.
type RequestOptions struct {
	Headers     map[string]string
	Cookies     map[string]string
	Timeout     time.Duration
	Body        []byte
	ContentType string
	NoCookies   bool
}

// Response is a buffered response body (bounded by MaxResponseBytes).
type Response struct {
	StatusCode int
	Headers    http.Header
	Body       []byte
	URL        string
	Header     http.Header
}

// Text returns the response body as UTF-8 text.
func (r *Response) Text() string {
	if r == nil {
		return ""
	}
	return string(r.Body)
}

// RaiseForStatus returns nil for 2xx/3xx, otherwise an HTTPStatusError.
func (r *Response) RaiseForStatus() error {
	if r == nil {
		return errors.New("nil response")
	}
	if r.StatusCode >= 400 {
		headers := r.Headers
		if headers == nil {
			headers = r.Header
		}
		return &HTTPStatusError{
			StatusCode: r.StatusCode, URL: r.URL, Headers: headers, Body: r.Body,
		}
	}
	return nil
}

// RaiseForStatus converts an HTTP response to the Python-compatible error.
func RaiseForStatus(resp *http.Response, body []byte) error {
	if resp == nil || resp.StatusCode < 400 {
		return nil
	}
	headers := resp.Header.Clone()
	return &HTTPStatusError{
		StatusCode: resp.StatusCode, URL: resp.Request.URL.String(), Headers: headers, Body: body,
	}
}

// doAttempt performs one request and buffers the body within the size limit.
func (c *Client) doAttempt(ctx context.Context, method, rawurl string, opts RequestOptions) (*http.Response, []byte, error) {
	var bodyReader io.Reader
	if opts.Body != nil {
		bodyReader = bytes.NewReader(opts.Body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawurl, bodyReader)
	if err != nil {
		return nil, nil, err
	}
	for key, value := range c.factory.cfg.Headers {
		req.Header.Set(key, value)
	}
	userAgent := c.factory.ua
	if userAgent != "" {
		req.Header.Set("User-Agent", userAgent)
	}
	if opts.ContentType != "" {
		req.Header.Set("Content-Type", opts.ContentType)
	}
	for key, value := range opts.Headers {
		if strings.EqualFold(key, "User-Agent") {
			userAgent = value
		}
		req.Header.Set(key, value)
	}
	if !opts.NoCookies {
		if c.factory.cfg.CookieProvider != nil && req.URL != nil {
			for name, value := range c.factory.cfg.CookieProvider(req.URL) {
				req.AddCookie(&http.Cookie{Name: name, Value: value})
			}
		}
		for name, value := range opts.Cookies {
			req.AddCookie(&http.Cookie{Name: name, Value: value})
		}
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = c.factory.cfg.Timeout
	}
	requestCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		requestCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	req = req.WithContext(requestCtx)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	data, err := ReadLimited(resp.Body, c.factory.cfg.MaxResponseBytes)
	if err != nil {
		return resp, nil, err
	}
	return resp, data, nil
}

// Do performs a request with the frozen retry policy. It retries transport
// errors (except TLS certificate failures) and non-blacklisted HTTP errors up
// to Retry attempts. The returned response is always buffered; callers use
// RaiseForStatus or Response.RaiseForStatus to turn 4xx/5xx into errors.
func (c *Client) Do(ctx context.Context, method, rawurl string, opts RequestOptions) (*Response, error) {
	attempts := c.factory.cfg.Retry
	if attempts < 1 {
		attempts = 1
	}
	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		resp, body, err := c.doAttempt(ctx, method, rawurl, opts)
		if err != nil {
			if ctx != nil && ctx.Err() != nil {
				return nil, err
			}
			if IsTLSFailure(err) || errors.Is(err, ErrNetworkDeadline) {
				return nil, err
			}
			var statusErr *HTTPStatusError
			if errors.As(err, &statusErr) && NonRetryableStatus(statusErr.StatusCode) {
				return nil, err
			}
			// Body limit / parse errors are deterministic, do not retry.
			if strings.Contains(err.Error(), "Response exceeds maximum allowed size") {
				return nil, err
			}
			lastErr = err
			if attempt == attempts {
				break
			}
			if err := c.waitBackoff(ctx); err != nil {
				return nil, err
			}
			continue
		}
		result := &Response{
			StatusCode: resp.StatusCode,
			Headers:    resp.Header.Clone(),
			Header:     resp.Header.Clone(),
			Body:       body,
			URL:        resp.Request.URL.String(),
		}
		if ShouldRetryStatus(resp.StatusCode) && attempt < attempts {
			lastErr = result.RaiseForStatus()
			if err := c.waitBackoff(ctx); err != nil {
				return nil, err
			}
			continue
		}
		return result, nil
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, errors.New("request failed")
}

func (c *Client) waitBackoff(ctx context.Context) error {
	backoff := c.factory.cfg.Backoff
	if backoff <= 0 {
		return nil
	}
	timer := time.NewTimer(backoff)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Get performs a GET request (buffered, retry-aware).
func (c *Client) Get(ctx context.Context, rawurl string, opts RequestOptions) (*Response, error) {
	return c.Do(ctx, http.MethodGet, rawurl, opts)
}

// Post performs a POST request with body bytes (buffered, retry-aware).
func (c *Client) Post(ctx context.Context, rawurl string, body []byte, opts RequestOptions) (*Response, error) {
	opts.Body = body
	return c.Do(ctx, http.MethodPost, rawurl, opts)
}

// Head performs a HEAD request.
func (c *Client) Head(ctx context.Context, rawurl string, opts RequestOptions) (*Response, error) {
	return c.Do(ctx, http.MethodHead, rawurl, opts)
}

// GetWithMirrorFallback mirrors web/mirrors.get_with_mirror_fallback: only a
// TLS certificate failure on a configured mirror falls back to its canonical
// HTTPS site (never InsecureSkipVerify).
func (c *Client) GetWithMirrorFallback(ctx context.Context, rawurl, mirror, canonical string, opts RequestOptions) (*Response, error) {
	response, err := c.Get(ctx, rawurl, opts)
	if err == nil {
		return response, nil
	}
	if !IsTLSFailure(err) {
		return nil, err
	}
	source, parseErr := url.Parse(rawurl)
	if parseErr != nil {
		return nil, err
	}
	configured, parseErr := url.Parse(mirror)
	if parseErr != nil {
		return nil, err
	}
	target, parseErr := url.Parse(canonical)
	if parseErr != nil {
		return nil, err
	}
	if source.Host != configured.Host || source.Host == target.Host || target.Scheme != "https" {
		return nil, err
	}
	fallback := url.URL{
		Scheme:   target.Scheme,
		Host:     target.Host,
		Path:     source.Path,
		RawQuery: source.RawQuery,
	}
	message := fmt.Sprintf("%s 证书验证失败，改用官网 %s", configured.Hostname(), target.Hostname())
	if c.factory.cfg.Notice != nil {
		c.factory.cfg.Notice(message)
	}
	return c.Get(ctx, fallback.String(), opts)
}
