package httpsrv

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

// streamingRecorder records how many bytes reached the underlying writer while
// the handler is still running (before gzipMiddleware returns).
type streamingRecorder struct {
	header     http.Header
	status     int
	body       []byte
	wroteWhile bool
	done       bool
}

func (r *streamingRecorder) Header() http.Header { return r.header }
func (r *streamingRecorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
}
func (r *streamingRecorder) Write(p []byte) (int, error) {
	if !r.done {
		r.wroteWhile = true
	}
	r.body = append(r.body, p...)
	return len(p), nil
}

func TestGzipMiddlewarePassesThroughExcludedContentType(t *testing.T) {
	payload := strings.Repeat("x", 64*1024)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		w.Header().Set("ETag", `"abc"`)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, payload)
	})
	rec := &streamingRecorder{header: http.Header{}}
	req := httptest.NewRequest(http.MethodGet, "/api/tasks/x/fanart/0?width=320", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	gzipMiddleware(handler).ServeHTTP(rec, req)
	rec.done = true
	if rec.status != http.StatusOK {
		t.Fatalf("status = %d", rec.status)
	}
	if got := rec.header.Get("Content-Encoding"); got != "" {
		t.Fatalf("image response got Content-Encoding %q", got)
	}
	if rec.header.Get("Content-Type") != "image/jpeg" || rec.header.Get("ETag") != `"abc"` {
		t.Fatalf("headers = %v", rec.header)
	}
	if rec.header.Get("Content-Length") != strconv.Itoa(len(payload)) {
		t.Fatalf("Content-Length = %q", rec.header.Get("Content-Length"))
	}
	if string(rec.body) != payload {
		t.Fatalf("body mismatch: %d bytes", len(rec.body))
	}
	if !rec.wroteWhile {
		t.Fatalf("excluded content type was buffered instead of streamed through")
	}
}

func TestGzipMiddlewareStillCompressesJSON(t *testing.T) {
	payload := strings.Repeat("{\"a\":1}", 2048)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		WriteRawJSON(w, http.StatusOK, []byte(payload))
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/tasks", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	gzipMiddleware(handler).ServeHTTP(rec, req)
	if rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("JSON should still be gzipped: %v", rec.Header())
	}
	if rec.Body.Len() >= len(payload) {
		t.Fatalf("gzip body not smaller: %d vs %d", rec.Body.Len(), len(payload))
	}
}

// The streaming passthrough inside gzipMiddleware must not bypass the outer
// assetCacheMiddleware's Cache-Control rewrite for /assets/ responses: gzip
// output, excluded content types and 304s all used to be buffered by the
// asset recorder before any header reached the client.
func TestAssetCacheMiddlewareKeepsCacheControlWithGzip(t *testing.T) {
	payload := strings.Repeat("console.log('x');", 512)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		_, _ = io.WriteString(w, payload)
	})
	chain := assetCacheMiddleware(gzipMiddleware(handler), func() string { return "v1" })
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/assets/next/assets/app-abc123.js", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	chain.ServeHTTP(rec, req)
	res := rec.Result()
	if got := res.Header.Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", got)
	}
	if got := res.Header.Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Fatalf("Cache-Control = %q, want immutable", got)
	}
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", res.StatusCode)
	}
}

func TestAssetCacheMiddlewareKeepsCacheControlForExcludedImage(t *testing.T) {
	payload := strings.Repeat("p", 2048)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, payload)
	})
	chain := assetCacheMiddleware(gzipMiddleware(handler), func() string { return "v1" })
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/assets/next/assets/logo-abc.png", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	chain.ServeHTTP(rec, req)
	res := rec.Result()
	if got := res.Header.Get("Content-Encoding"); got != "" {
		t.Fatalf("image Content-Encoding = %q, want empty", got)
	}
	if got := res.Header.Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Fatalf("Cache-Control = %q, want immutable", got)
	}
	if rec.Body.Len() != len(payload) || rec.Body.String() != payload {
		t.Fatalf("body = %d bytes, want %d", rec.Body.Len(), len(payload))
	}
}

func TestAssetCacheMiddlewareKeepsCacheControlForNotModified(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"etag-1"`)
		w.WriteHeader(http.StatusNotModified)
	})
	chain := assetCacheMiddleware(gzipMiddleware(handler), func() string { return "v1" })
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/assets/next/assets/app-abc123.js", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	req.Header.Set("If-None-Match", `"etag-1"`)
	chain.ServeHTTP(rec, req)
	res := rec.Result()
	if res.StatusCode != http.StatusNotModified {
		t.Fatalf("status = %d, want 304", res.StatusCode)
	}
	if got := res.Header.Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Fatalf("Cache-Control = %q, want immutable", got)
	}
	if got := res.Header.Get("ETag"); got != `"etag-1"` {
		t.Fatalf("ETag = %q", got)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("304 body = %d bytes", rec.Body.Len())
	}
}
