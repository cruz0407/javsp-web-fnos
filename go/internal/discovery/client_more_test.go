package discovery

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"io"
	"net/http"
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
// requests-shaped headers: Accept-Encoding gzip, deflate (Python requests'
// default) and transparent decoding, so the Go arm matches the headers the
// working Python arm sends (189 P17 MissAV parity).
func TestFetchMoreHTMLRequestsShape(t *testing.T) {
	html := `<!doctype html><html><body><div class="thumbnail group">` +
		`<a href="/cn/abc-123" alt="ABC-123"><img src="https://missav.live/a.jpg"></a></div></body></html>`
	var seenAcceptEncoding string
	client := NewClient(ClientConfig{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		seenAcceptEncoding = req.Header.Get("Accept-Encoding")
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
	if seenAcceptEncoding != "gzip, deflate" {
		t.Fatalf("Accept-Encoding = %q, want requests default \"gzip, deflate\"", seenAcceptEncoding)
	}
}

// TestMoreHTTPTransportMatchesRequestsShape pins the dedicated MissAV client:
// HTTP/1.1 only and no post-quantum hybrid curve (Go 1.24+ adds one that
// Python requests' OpenSSL does not offer).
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
		t.Fatalf("MissAV transport must pin the classic curve set")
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
	// The default client keeps HTTP/2 for the other sources.
	general, ok := client.HTTP.Transport.(*http.Transport)
	if !ok || !general.ForceAttemptHTTP2 {
		t.Fatalf("default discovery transport must keep HTTP/2")
	}
}