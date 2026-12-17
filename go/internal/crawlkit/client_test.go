package crawlkit

import (
	"context"
	"crypto/x509"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestClientFactoryTrustEnvAndProxy(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:9")
	factory, err := NewClientFactory(ClientConfig{})
	if err != nil {
		t.Fatal(err)
	}
	transport := factory.transport.(*http.Transport)
	if transport.Proxy != nil {
		t.Fatal("default factory must ignore environment proxies (trust_env=False equivalent)")
	}
	trustFactory, err := NewClientFactory(ClientConfig{TrustEnv: true})
	if err != nil {
		t.Fatal(err)
	}
	if trustFactory.transport.(*http.Transport).Proxy == nil {
		t.Fatal("TrustEnv=true should use ProxyFromEnvironment")
	}
	proxyFactory, err := NewClientFactory(ClientConfig{ProxyURL: "http://127.0.0.1:8888"})
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest("GET", "https://example.test/x", nil)
	proxyURL, err := proxyFactory.transport.(*http.Transport).Proxy(req)
	if err != nil || proxyURL == nil || proxyURL.Host != "127.0.0.1:8888" {
		t.Fatalf("explicit proxy = %v, %v", proxyURL, err)
	}
	if _, err := NewClientFactory(ClientConfig{ProxyURL: "://bad"}); err == nil {
		t.Fatal("invalid proxy accepted")
	}
}

func TestClientRetryPolicyAndBlacklist(t *testing.T) {
	var counts = map[string]*int32{
		"/404": new(int32), "/403": new(int32), "/500": new(int32), "/ok": new(int32),
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(counts[r.URL.Path], 1)
		switch r.URL.Path {
		case "/404":
			http.Error(w, "nope", 404)
		case "/403":
			http.Error(w, "forbidden", 403)
		case "/500":
			http.Error(w, "boom", 500)
		default:
			_, _ = w.Write([]byte("ok"))
		}
	}))
	defer server.Close()
	factory, err := NewClientFactory(ClientConfig{Retry: 3, Timeout: 2 * time.Second, Backoff: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	client, err := factory.NewClient()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	response, err := client.Get(ctx, server.URL+"/404", RequestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != 404 || atomic.LoadInt32(counts["/404"]) != 1 {
		t.Fatalf("404 should not retry: status=%d count=%d", response.StatusCode, *counts["/404"])
	}
	_, _ = client.Get(ctx, server.URL+"/403", RequestOptions{})
	if atomic.LoadInt32(counts["/403"]) != 1 {
		t.Fatal("403 should not retry")
	}
	response, err = client.Get(ctx, server.URL+"/500", RequestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != 500 || atomic.LoadInt32(counts["/500"]) != 3 {
		t.Fatalf("500 should retry 3 attempts: status=%d count=%d", response.StatusCode, *counts["/500"])
	}
	statusErr := response.RaiseForStatus()
	var httpErr *HTTPStatusError
	if !errors.As(statusErr, &httpErr) || httpErr.StatusCode != 500 || !strings.Contains(httpErr.Error(), "500 Server Error") {
		t.Fatalf("RaiseForStatus = %v", statusErr)
	}
}

func TestClientTransportRetryAndTLSNoRetry(t *testing.T) {
	var attempts int32
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		atomic.AddInt32(&attempts, 1)
		if attempts == 1 {
			return nil, &url.Error{Op: "Get", URL: req.URL.String(), Err: errors.New("connection reset")}
		}
		return &http.Response{
			StatusCode: 200, Body: io.NopCloser(strings.NewReader("ok")),
			Header: http.Header{}, Request: req,
		}, nil
	})
	factory, err := NewClientFactory(ClientConfig{Retry: 3, Transport: transport, Backoff: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	client, _ := factory.NewClient()
	response, err := client.Get(context.Background(), "http://fake.test/", RequestOptions{})
	if err != nil || response.Text() != "ok" || attempts != 2 {
		t.Fatalf("transport retry: response=%v err=%v attempts=%d", response, err, attempts)
	}

	attempts = 0
	tlsTransport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		atomic.AddInt32(&attempts, 1)
		return nil, &url.Error{Op: "Get", URL: req.URL.String(), Err: x509.UnknownAuthorityError{}}
	})
	tlsFactory, _ := NewClientFactory(ClientConfig{Retry: 3, Transport: tlsTransport, Backoff: time.Millisecond})
	tlsClient, _ := tlsFactory.NewClient()
	_, err = tlsClient.Get(context.Background(), "https://mirror.test/", RequestOptions{})
	if err == nil || !IsTLSFailure(err) || attempts != 1 {
		t.Fatalf("TLS must fail without retry: err=%v attempts=%d", err, attempts)
	}
}

func TestClientCookiesJarAndRequestOptions(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/set":
			http.SetCookie(w, &http.Cookie{Name: "session", Value: "jar-cookie", Path: "/"})
			_, _ = w.Write([]byte("set"))
		case "/check":
			if cookie, err := r.Cookie("session"); err != nil || cookie.Value != "jar-cookie" {
				http.Error(w, "missing jar cookie", 400)
				return
			}
			if r.Header.Get("Accept-Language") != "zh-TW" {
				http.Error(w, "missing header", 400)
				return
			}
			if cookie, err := r.Cookie("explicit"); err != nil || cookie.Value != "1" {
				http.Error(w, "missing explicit cookie", 400)
				return
			}
			_, _ = w.Write([]byte("ok"))
		}
	}))
	defer server.Close()
	factory, _ := NewClientFactory(ClientConfig{
		CookieProvider: func(target *url.URL) map[string]string {
			return map[string]string{"provider": "yes"}
		},
	})
	client, _ := factory.NewClient()
	ctx := context.Background()
	if _, err := client.Get(ctx, server.URL+"/set", RequestOptions{}); err != nil {
		t.Fatal(err)
	}
	response, err := client.Get(ctx, server.URL+"/check", RequestOptions{
		Headers: map[string]string{"Accept-Language": "zh-TW"}, Cookies: map[string]string{"explicit": "1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != 200 || response.Text() != "ok" {
		t.Fatalf("cookie/header check failed: %d %q", response.StatusCode, response.Text())
	}
}

func TestClientMaxResponseSize(t *testing.T) {
	var attempts int32
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		atomic.AddInt32(&attempts, 1)
		return &http.Response{
			StatusCode: 200, Body: io.NopCloser(strings.NewReader("0123456789abcdef")),
			Header: http.Header{}, Request: req,
		}, nil
	})
	factory, _ := NewClientFactory(ClientConfig{Retry: 3, Transport: transport, MaxResponseBytes: 8})
	client, _ := factory.NewClient()
	_, err := client.Get(context.Background(), "http://fake.test/", RequestOptions{})
	if err == nil || !strings.Contains(err.Error(), "exceeds maximum allowed size") || attempts != 1 {
		t.Fatalf("max size: err=%v attempts=%d", err, attempts)
	}
}

func TestClientMirrorFallbackOnTLSFailureOnly(t *testing.T) {
	var canonicalCalls []string
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == "mirror.test" {
			return nil, &url.Error{Op: "Get", URL: req.URL.String(), Err: x509.UnknownAuthorityError{}}
		}
		canonicalCalls = append(canonicalCalls, req.URL.String())
		return &http.Response{
			StatusCode: 200, Body: io.NopCloser(strings.NewReader("canonical")),
			Header: http.Header{}, Request: req,
		}, nil
	})
	var notices []string
	factory, err := NewClientFactory(ClientConfig{
		Transport: transport,
		Notice:    func(message string) { notices = append(notices, message) },
	})
	if err != nil {
		t.Fatal(err)
	}
	client, _ := factory.NewClient()
	response, err := client.GetWithMirrorFallback(context.Background(),
		"https://mirror.test/a/b?x=1", "https://mirror.test", "https://canonical.test", RequestOptions{})
	if err != nil || response.Text() != "canonical" {
		t.Fatalf("fallback response=%v err=%v", response, err)
	}
	if len(canonicalCalls) != 1 || canonicalCalls[0] != "https://canonical.test/a/b?x=1" {
		t.Fatalf("canonical calls = %v", canonicalCalls)
	}
	if len(notices) != 1 || !strings.Contains(notices[0], "证书验证失败") {
		t.Fatalf("notices = %v", notices)
	}
	// Non-TLS error does not fall back.
	nonTLS := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return nil, errors.New("connection refused")
	})
	nFactory, _ := NewClientFactory(ClientConfig{Transport: nonTLS})
	nClient, _ := nFactory.NewClient()
	if _, err := nClient.GetWithMirrorFallback(context.Background(),
		"https://mirror.test/a", "https://mirror.test", "https://canonical.test", RequestOptions{}); err == nil {
		t.Fatal("non-TLS error should not fallback")
	}
	// Canonical must be https and different host.
	tlsTransport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return nil, &url.Error{Op: "Get", URL: req.URL.String(), Err: x509.UnknownAuthorityError{}}
	})
	fFactory, _ := NewClientFactory(ClientConfig{Transport: tlsTransport})
	fClient, _ := fFactory.NewClient()
	if _, err := fClient.GetWithMirrorFallback(context.Background(),
		"https://mirror.test/a", "https://mirror.test", "http://canonical.test", RequestOptions{}); err == nil {
		t.Fatal("non-https canonical should not fallback")
	}
}
