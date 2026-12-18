package discovery

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func gzipBytes(t *testing.T, value string) []byte {
	t.Helper()
	var buf bytes.Buffer
	writer := gzip.NewWriter(&buf)
	if _, err := writer.Write([]byte(value)); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func TestDecodeContentEncoding(t *testing.T) {
	html := "<html><body><div class=\"thumbnail group\">ok</div></body></html>"
	var zlibBuf bytes.Buffer
	zw := zlib.NewWriter(&zlibBuf)
	_, _ = zw.Write([]byte(html))
	_ = zw.Close()
	var flateBuf bytes.Buffer
	fw, _ := flate.NewWriter(&flateBuf, flate.BestCompression)
	_, _ = fw.Write([]byte(html))
	_ = fw.Close()

	cases := []struct {
		name, encoding string
		body           []byte
	}{
		{"identity", "", []byte(html)},
		{"gzip", "gzip", gzipBytes(t, html)},
		{"x-gzip", "x-gzip", gzipBytes(t, html)},
		{"zlib deflate", "deflate", zlibBuf.Bytes()},
		{"raw deflate", "deflate", flateBuf.Bytes()},
		{"unknown passthrough", "br", []byte("raw")},
	}
	for _, tc := range cases {
		got, err := decodeContentEncoding(tc.encoding, tc.body)
		if err != nil {
			t.Fatalf("%s: decode: %v", tc.name, err)
		}
		want := html
		if tc.encoding == "br" {
			want = "raw"
		}
		if string(got) != want {
			t.Fatalf("%s: decode = %q, want %q", tc.name, got, want)
		}
	}
}

// TestFetchMoreHTMLRequestsShape drives the MissAV fetch chain through the
// requests-shaped headers: the full header set javsp_web.fetch_more_html's
// requests call sends (Accept, Accept-Language, User-Agent and the requests
// default Accept-Encoding gzip, deflate) plus transparent decoding, so the Go
// arm matches the headers the working Python arm sends (189 P17/P19 parity).
func TestFetchMoreHTMLRequestsShape(t *testing.T) {
	html := `<!doctype html><html><body><div class="thumbnail group">` +
		`<a href="/cn/abc-123" alt="ABC-123"><img src="https://missav.live/a.jpg"></a></div></body></html>`
	var seenHeaders http.Header
	client := NewClient(ClientConfig{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		seenHeaders = req.Header.Clone()
		switch req.URL.Path {
		case "/cn/weekly-hot":
			return &http.Response{
				StatusCode: 301, Header: http.Header{"Location": []string{"https://missav.live/dm170/cn/weekly-hot"}},
				Body: io.NopCloser(strings.NewReader("")), Request: req,
			}, nil
		case "/dm170/cn/weekly-hot":
			return &http.Response{
				StatusCode: 200,
				Header:     http.Header{"Content-Type": []string{"text/html; charset=utf-8"}, "Content-Encoding": []string{"gzip"}},
				Body:       io.NopCloser(bytes.NewReader(gzipBytes(t, html))), Request: req,
			}, nil
		default:
			return &http.Response{StatusCode: 404, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
		}
	})})
	body, err := client.FetchMoreHTML("https://missav.live/cn/weekly-hot")
	if err != nil {
		t.Fatalf("FetchMoreHTML: %v", err)
	}
	if body != html {
		t.Fatalf("decoded body mismatch: %q", body)
	}
	wantHeaders := map[string]string{
		"Accept":          "text/html",
		"Accept-Language": "en,ja;q=0.8",
		"User-Agent":      "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36",
		"Accept-Encoding": "gzip, deflate",
	}
	for name, want := range wantHeaders {
		if got := seenHeaders.Get(name); got != want {
			t.Fatalf("%s = %q, want %q (requests shape)", name, got, want)
		}
	}
	if seenHeaders.Get("Referer") != "" {
		t.Fatalf("MissAV request must not send a Referer (requests does not): %q", seenHeaders.Get("Referer"))
	}
	if cookie := seenHeaders.Get("Cookie"); cookie != "" {
		t.Fatalf("MissAV direct read must not send CookieCloud cookies: %q", cookie)
	}
}

// TestMoreHTTPTransportMatchesRequestsShape pins the dedicated MissAV client:
// HTTP/1.1 only, the classic requests-shaped TLS fallback config, and the uTLS
// ClientHello dial hook for direct connections (189 P19: Go crypto/tls is
// answered with a CF 403 on MissAV while Python requests gets 200).
func TestMoreHTTPTransportMatchesRequestsShape(t *testing.T) {
	client := NewClient(ClientConfig{})
	transport, ok := client.MoreHTTP.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("MoreHTTP transport = %T", client.MoreHTTP.Transport)
	}
	if transport.ForceAttemptHTTP2 {
		t.Fatalf("MissAV transport must not negotiate HTTP/2")
	}
	if transport.TLSNextProto == nil || len(transport.TLSNextProto) != 0 {
		t.Fatalf("MissAV transport must disable h2 via an empty TLSNextProto map")
	}
	if transport.TLSClientConfig == nil || len(transport.TLSClientConfig.CurvePreferences) == 0 {
		t.Fatalf("MissAV transport must pin the classic curve set for the non-MissAV fallback")
	}
	if len(transport.TLSClientConfig.NextProtos) != 1 || transport.TLSClientConfig.NextProtos[0] != "http/1.1" {
		t.Fatalf("MissAV transport ALPN = %v, want only http/1.1 (advertising h2 without an h2 codec mis-reads frames)",
			transport.TLSClientConfig.NextProtos)
	}
	for _, curve := range transport.TLSClientConfig.CurvePreferences {
		if curve == 0x11ec { // tls.X25519MLKEM768
			t.Fatalf("MissAV transport must not offer the ML-KEM hybrid curve")
		}
	}
	if transport.DialTLSContext == nil {
		t.Fatalf("MissAV direct transport must dial with the uTLS ClientHello fingerprint")
	}
	// The default client keeps HTTP/2 for the other sources.
	general, ok := client.HTTP.Transport.(*http.Transport)
	if !ok || !general.ForceAttemptHTTP2 {
		t.Fatalf("default discovery transport must keep HTTP/2")
	}
	// JavLibrary and every other source keep the plain client: the
	// fingerprinted dial hook lives on MoreHTTP (MissAV) only.
	if general.DialTLSContext != nil {
		t.Fatalf("default discovery transport must not use the uTLS dial hook")
	}
}

// TestMoreHTTPTransportSkipsFingerprintWhenProxied pins the proxy fallback:
// net/http ignores DialTLSContext for proxied HTTPS requests, so an explicitly
// proxied client keeps the classic requests-shaped transport instead of a
// half-broken fingerprinted one.
func TestMoreHTTPTransportSkipsFingerprintWhenProxied(t *testing.T) {
	explicit := NewClient(ClientConfig{Proxies: map[string]string{"https": "http://127.0.0.1:9"}})
	explicitTransport, ok := explicit.MoreHTTP.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("explicit-proxy MoreHTTP transport = %T", explicit.MoreHTTP.Transport)
	}
	if explicitTransport.DialTLSContext != nil {
		t.Fatalf("proxied MissAV transport must not install DialTLSContext (net/http ignores it for proxied requests)")
	}
	if explicitTransport.Proxy == nil {
		t.Fatalf("explicit proxy must stay configured on the MissAV transport")
	}
}

// TestTransportProxiesURL pins the proxy decision that gates the uTLS dial
// hook: only a resolver that actually returns a proxy for the MissAV URL keeps
// the classic transport (a NO_PROXY bypass leaves the direct path intact).
func TestTransportProxiesURL(t *testing.T) {
	if transportProxiesURL(&http.Transport{}, cfProxyProbeURL) {
		t.Fatalf("nil proxy resolver must report direct")
	}
	proxied := &http.Transport{Proxy: func(req *http.Request) (*url.URL, error) {
		return url.Parse("http://127.0.0.1:9")
	}}
	if !transportProxiesURL(proxied, cfProxyProbeURL) {
		t.Fatalf("proxy resolver returning a proxy must report proxied")
	}
	bypassed := &http.Transport{Proxy: func(req *http.Request) (*url.URL, error) { return nil, nil }}
	if transportProxiesURL(bypassed, cfProxyProbeURL) {
		t.Fatalf("proxy resolver returning nil (NO_PROXY) must report direct")
	}
}
