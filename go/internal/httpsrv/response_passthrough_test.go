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
