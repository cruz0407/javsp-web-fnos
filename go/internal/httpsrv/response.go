package httpsrv

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// WriteJSON writes a Python-compatible compact JSON response. FastAPI's
// JSONResponse sets application/json and content-length.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	payload := DumpJSON(v)
	WriteRawJSON(w, status, payload)
}

// WriteRawJSON writes already-serialised compact JSON bytes.
func WriteRawJSON(w http.ResponseWriter, status int, payload []byte) {
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Content-Length", strconv.Itoa(len(payload)))
	w.WriteHeader(status)
	if len(payload) > 0 {
		_, _ = w.Write(payload)
	}
}

// WriteHTTPError writes FastAPI's HTTPException shape: {"detail":"..."} plus
// any headers such as Retry-After.
func WriteHTTPError(w http.ResponseWriter, err *HTTPError) {
	if err == nil {
		return
	}
	for k, v := range err.Headers {
		w.Header().Set(k, v)
	}
	WriteJSON(w, err.Status, NewOrderedMap().Set("detail", err.Detail))
}

// ETagForPayload returns the weak ETag used by server._etag_json and
// library._json_parts: W/"<sha256 hex of the exact UTF-8 payload>".
func ETagForPayload(payload []byte) string {
	sum := sha256.Sum256(payload)
	return `W/"` + hex.EncodeToString(sum[:]) + `"`
}

// ETagJSON writes the task/overview conditional response. The payload is
// always fully recomputed first (no early short-circuit on If-None-Match),
// matching the Python behaviour where 304 still pays the full assembly cost.
func ETagJSON(w http.ResponseWriter, r *http.Request, payload []byte) {
	etag := ETagForPayload(payload)
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "private, no-cache")
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	WriteRawJSON(w, http.StatusOK, payload)
}

// ETagForJSON is a convenience for tests and callers that still hold a value.
func ETagForJSON(v any) (string, []byte) {
	payload := DumpJSON(v)
	return ETagForPayload(payload), payload
}

// statusRecorder buffers a handler response so middleware can apply GZip and
// cache headers after the handler runs. FastAPI's pure-ASGI middleware behaves
// the same way for these web handlers.
type statusRecorder struct {
	header      http.Header
	status      int
	body        bytes.Buffer
	wroteHeader bool
	// passthrough is set when the response cannot be compressed (image,
	// video, event stream, 304, ...): headers/body are forwarded to the
	// underlying writer immediately instead of buffering the whole body in
	// memory. This is what makes streaming image responses allocation-free.
	passthrough bool
	target      http.ResponseWriter
}

func newStatusRecorder(target http.ResponseWriter) *statusRecorder {
	return &statusRecorder{header: http.Header{}, target: target}
}

// newBufferedStatusRecorder keeps the pre-streaming behaviour: the handler
// response is buffered so middleware that rewrites headers after next returns
// (assetCacheMiddleware's Cache-Control) still runs before anything is sent.
// With a nil target WriteHeader only records the status and Write buffers.
func newBufferedStatusRecorder() *statusRecorder {
	return &statusRecorder{header: http.Header{}}
}

func (r *statusRecorder) Header() http.Header { return r.header }

func (r *statusRecorder) enablePassthrough() {
	if r.passthrough {
		return
	}
	r.passthrough = true
	if r.target == nil {
		return
	}
	copyHeader(r.target.Header(), r.header)
}

func (r *statusRecorder) WriteHeader(status int) {
	if r.wroteHeader {
		return
	}
	r.status = status
	r.wroteHeader = true
	if r.target == nil {
		return
	}
	if contentTypeExcluded(r.header) || status == http.StatusNotModified ||
		status == http.StatusPartialContent || r.header.Get("Content-Encoding") != "" {
		r.enablePassthrough()
		r.target.WriteHeader(status)
	}
}

func (r *statusRecorder) Write(p []byte) (int, error) {
	if !r.wroteHeader {
		r.WriteHeader(http.StatusOK)
	}
	if r.passthrough {
		if r.target != nil {
			return r.target.Write(p)
		}
		return len(p), nil
	}
	return r.body.Write(p)
}

// excludedGzipTypes mirrors starlette.middleware.gzip.DEFAULT_EXCLUDED_CONTENT_TYPES.
var excludedGzipTypes = map[string]bool{
	"application/grpc":   true,
	"application/gzip":   true,
	"application/x-gzip": true,
	"application/zip":    true,
	"audio/*":            true,
	"font/woff":          true,
	"font/woff2":         true,
	"image/avif":         true,
	"image/gif":          true,
	"image/jpeg":         true,
	"image/png":          true,
	"image/webp":         true,
	"text/event-stream":  true,
	"video/*":            true,
}

const gzipMinimumSize = 1024

func contentTypeExcluded(header http.Header) bool {
	raw := header.Get("Content-Type")
	mediaType := strings.ToLower(strings.TrimSpace(strings.SplitN(raw, ";", 2)[0]))
	if mediaType == "" {
		return false
	}
	family := mediaType
	if idx := strings.Index(mediaType, "/"); idx >= 0 {
		family = mediaType[:idx] + "/*"
	}
	return excludedGzipTypes[mediaType] || excludedGzipTypes[family]
}

// addVaryHeader mirrors Starlette's MutableHeaders.add_vary_header.
func addVaryHeader(header http.Header) {
	existing := header.Get("Vary")
	if existing == "" {
		header.Set("Vary", "Accept-Encoding")
		return
	}
	for _, part := range strings.Split(existing, ",") {
		if strings.EqualFold(strings.TrimSpace(part), "Accept-Encoding") {
			return
		}
	}
	header.Set("Vary", existing+", Accept-Encoding")
}

// gzipMiddleware reproduces GZipMiddleware(minimum_size=1024, compresslevel=9).
func gzipMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			next.ServeHTTP(w, r)
			return
		}
		rec := newStatusRecorder(w)
		next.ServeHTTP(rec, r)
		if rec.passthrough {
			// status/headers/body already went to the client (uncompressed
			// content type): never buffer or gzip these responses.
			return
		}
		status := rec.status
		if status == 0 {
			status = http.StatusOK
		}
		copyHeader(w.Header(), rec.header)
		body := rec.body.Bytes()
		skip := rec.header.Get("Content-Encoding") != "" || status == http.StatusPartialContent || contentTypeExcluded(rec.header)
		if skip || len(body) < gzipMinimumSize {
			if rec.header.Get("Content-Length") == "" && status != http.StatusNotModified {
				w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			}
			w.WriteHeader(status)
			if len(body) > 0 {
				_, _ = w.Write(body)
			}
			return
		}
		var buf bytes.Buffer
		zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
		if err != nil {
			w.WriteHeader(status)
			_, _ = w.Write(body)
			return
		}
		_, _ = zw.Write(body)
		_ = zw.Close()
		compressed := buf.Bytes()
		addVaryHeader(w.Header())
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Length", strconv.Itoa(len(compressed)))
		w.WriteHeader(status)
		_, _ = w.Write(compressed)
	})
}

// assetCacheMiddleware mirrors server.disable_asset_cache: responses under
// /assets/ are immutable only when ?v=<ASSET_VERSION> or a Vite hashed path.
func assetCacheMiddleware(next http.Handler, assetVersion func() string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Only /assets/ responses are rewritten; everything else streams
		// through untouched (no buffering, so SSE/hijack keep working).
		if !strings.HasPrefix(r.URL.Path, "/assets/") {
			next.ServeHTTP(w, r)
			return
		}
		rec := newBufferedStatusRecorder()
		next.ServeHTTP(rec, r)
		status := rec.status
		if status == 0 {
			status = http.StatusOK
		}
		copyHeader(w.Header(), rec.header)
		if strings.HasPrefix(r.URL.Path, "/assets/") {
			hashed := strings.HasPrefix(r.URL.Path, "/assets/next/assets/")
			if (assetVersion() != "" && r.URL.Query().Get("v") == assetVersion()) || hashed {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			} else {
				w.Header().Set("Cache-Control", "public, no-cache")
			}
		}
		w.WriteHeader(status)
		if rec.body.Len() > 0 {
			_, _ = w.Write(rec.body.Bytes())
		}
	})
}

func copyHeader(dst, src http.Header) {
	for k, values := range src {
		dst[k] = append([]string(nil), values...)
	}
}

// recoverMiddleware converts a handler panic into a 500 JSON response instead
// of dropping the connection; uvicorn keeps the server alive on handler errors.
func recoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if recovered := recover(); recovered != nil {
				WriteHTTPError(w, ErrHTTP(http.StatusInternalServerError, "服务器内部错误"))
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// readRequestBody reads at most limit bytes and returns an error when exceeded.
func readRequestBody(r *http.Request, limit int64) ([]byte, error) {
	if r.Body == nil {
		return nil, nil
	}
	limited := io.LimitReader(r.Body, limit+1)
	data, err := io.ReadAll(limited)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("request body exceeds %d bytes", limit)
	}
	return data, nil
}
