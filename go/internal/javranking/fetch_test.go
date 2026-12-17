package javranking

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type timeoutError struct{}

func (timeoutError) Error() string   { return "i/o timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

type failingBody struct {
	sent bool
}

func (b *failingBody) Read(p []byte) (int, error) {
	if !b.sent {
		b.sent = true
		return copy(p, "partial"), nil
	}
	return 0, errors.New("chunked transfer error")
}

func (b *failingBody) Close() error { return nil }

func fakeClient(rt roundTripFunc) *http.Client {
	return &http.Client{
		Transport: rt,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func textResponse(status int, contentType, body string) *http.Response {
	header := http.Header{}
	if contentType != "" {
		header.Set("Content-Type", contentType)
	}
	return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body))}
}

func TestReadTextAcceptsMarkdownAndHTML(t *testing.T) {
	var captured *http.Request
	client := fakeClient(func(r *http.Request) (*http.Response, error) {
		captured = r
		return textResponse(200, "text/markdown; charset=utf-8", "\ufeff# 标题\n"), nil
	})
	body, err := readText(client, "https://javranking.cc/zh-hans/rankings/dmm-weekly.md", markdownAccept)
	if err != nil {
		t.Fatalf("readText markdown: %v", err)
	}
	if body != "# 标题\n" {
		t.Fatalf("BOM not stripped: %q", body)
	}
	if captured.Method != http.MethodGet || captured.Header.Get("Accept") != markdownAccept ||
		captured.Header.Get("User-Agent") != UserAgent {
		t.Fatalf("request headers = %v %q %q", captured.Method, captured.Header.Get("Accept"), captured.Header.Get("User-Agent"))
	}
	client = fakeClient(func(*http.Request) (*http.Response, error) {
		return textResponse(200, "text/plain", "plain"), nil
	})
	if body, err := readText(client, "https://javranking.cc/x.md", markdownAccept); err != nil || body != "plain" {
		t.Fatalf("text/plain markdown accepted = %q %v", body, err)
	}
	client = fakeClient(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Accept") != htmlAccept {
			t.Fatalf("html accept header = %q", r.Header.Get("Accept"))
		}
		return textResponse(200, "text/html; charset=utf-8", "<html></html>"), nil
	})
	if body, err := readText(client, "https://javranking.cc/videos/1/", htmlAccept); err != nil || body != "<html></html>" {
		t.Fatalf("readText html = %q %v", body, err)
	}
}

func TestReadTextRejectsStatusAndContentType(t *testing.T) {
	cases := []struct {
		name        string
		status      int
		contentType string
		accept      string
		want        string
	}{
		{"redirect", 302, "text/markdown", markdownAccept, "JavRanking 返回 HTTP 302"},
		{"not found", 404, "text/markdown", markdownAccept, "JavRanking 返回 HTTP 404"},
		{"markdown gets html", 200, "text/html", markdownAccept, "JavRanking 未返回 Markdown 页面"},
		{"markdown gets empty type", 200, "", markdownAccept, "JavRanking 未返回 Markdown 页面"},
		{"html gets plain", 200, "text/plain", htmlAccept, "JavRanking 未返回影片详情页面"},
	}
	for _, item := range cases {
		client := fakeClient(func(*http.Request) (*http.Response, error) {
			return textResponse(item.status, item.contentType, "body"), nil
		})
		_, err := readText(client, "https://javranking.cc/x", item.accept)
		if err == nil || err.Error() != item.want || !IsError(err) {
			t.Fatalf("%s: err = %v want %q", item.name, err, item.want)
		}
	}
}

func TestReadTextLimitsAndDecoding(t *testing.T) {
	big := strings.Repeat("a", LimitBytes+1)
	client := fakeClient(func(*http.Request) (*http.Response, error) {
		return textResponse(200, "text/markdown", big), nil
	})
	if _, err := readText(client, "https://javranking.cc/x", markdownAccept); err == nil || err.Error() != "JavRanking 响应超出限制" {
		t.Fatalf("oversize err = %v", err)
	}
	exact := strings.Repeat("a", LimitBytes)
	client = fakeClient(func(*http.Request) (*http.Response, error) {
		return textResponse(200, "text/markdown", exact), nil
	})
	if body, err := readText(client, "https://javranking.cc/x", markdownAccept); err != nil || len(body) != LimitBytes {
		t.Fatalf("limit boundary err = %v len=%d", err, len(body))
	}
	client = fakeClient(func(*http.Request) (*http.Response, error) {
		return textResponse(200, "text/markdown", "\xff\xfe"), nil
	})
	_, err := readText(client, "https://javranking.cc/x", markdownAccept)
	if err == nil || IsError(err) || !strings.Contains(err.Error(), "utf-8") {
		t.Fatalf("invalid utf-8 err = %v", err)
	}
}

func TestReadTextMapsTransportErrors(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{
			"connect timeout",
			&url.Error{Op: "Get", URL: "https://example.invalid/x", Err: &netOpError{Op: "dial", Err: timeoutError{}}},
			"无法读取 example.invalid（ConnectTimeout）",
		},
		{
			"read timeout",
			&url.Error{Op: "Get", URL: "https://example.invalid/x", Err: &netOpError{Op: "read", Err: timeoutError{}}},
			"无法读取 example.invalid（ReadTimeout）",
		},
		{
			"tls",
			errors.New("tls: failed to verify certificate: x509: certificate signed by unknown authority"),
			"无法读取 example.invalid（SSLError）",
		},
		{
			"connection",
			errors.New("connection reset by peer"),
			"无法读取 example.invalid（ConnectionError）",
		},
	}
	for _, item := range cases {
		client := fakeClient(func(*http.Request) (*http.Response, error) { return nil, item.err })
		_, err := readText(client, "https://example.invalid/x", markdownAccept)
		if err == nil || err.Error() != item.want || !IsError(err) {
			t.Fatalf("%s: err = %v want %q", item.name, err, item.want)
		}
	}
	// A body read failure maps like a requests streaming exception.
	client := fakeClient(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/markdown"}}, Body: &failingBody{}}, nil
	})
	_, err := readText(client, "https://example.invalid/x", markdownAccept)
	if err == nil || err.Error() != "无法读取 example.invalid（ConnectionError）" {
		t.Fatalf("body error = %v", err)
	}
}

// netOpError mirrors net.OpError's net.Error surface without importing net.
type netOpError struct {
	Op  string
	Err error
}

func (e *netOpError) Error() string { return e.Op + ": " + e.Err.Error() }
func (e *netOpError) Timeout() bool {
	timeout, _ := e.Err.(interface{ Timeout() bool })
	return timeout != nil && timeout.Timeout()
}
func (e *netOpError) Temporary() bool { return false }

func TestRequestHostMirrorsNetloc(t *testing.T) {
	if got := requestHost("https://javranking.cc/zh-hans/x"); got != "javranking.cc" {
		t.Fatalf("requestHost = %q", got)
	}
	if got := requestHost("https://user:pass@host.example:8443/x"); got != "user:pass@host.example:8443" {
		t.Fatalf("requestHost userinfo = %q", got)
	}
	if got := requestHost("not a url"); got != "JavRanking" {
		t.Fatalf("requestHost fallback = %q", got)
	}
}

func TestRankingHTTPClientIsSharedAndDoesNotFollowRedirects(t *testing.T) {
	first := rankingHTTPClient()
	second := rankingHTTPClient()
	if first == nil || first != second {
		t.Fatalf("rankingHTTPClient not shared: %p %p", first, second)
	}
	if first.CheckRedirect == nil {
		t.Fatal("redirect policy missing")
	}
	if err := first.CheckRedirect(&http.Request{}, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("CheckRedirect = %v", err)
	}
}
