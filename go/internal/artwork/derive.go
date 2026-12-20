package artwork

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"javsp-go/internal/imaging"
	"javsp-go/internal/readtrace"
)

// derivativeError mirrors artwork._derivative_box raising ValueError.
var errUnsupportedWidth = errors.New("unsupported derivative width")

// imageResponse mirrors artwork.image_response:
//
//   - ETag = sha256("{resolved}:{mtime_ns}:{size}:{spec}:{version}") quoted
//   - Cache-Control: private, no-cache
//   - If-None-Match matching (split on ", " or "*") returns 304 with headers
//   - Boxed responses use data/thumbnails/<cache_key>.jpg + .revision handled
//     by A3 imaging.WriteDerivative with per-key single flight and 8s wait
//   - Unboxed (or too-large source / derivative failure) responses stream the
//     original file with the same ETag headers
//
// The returned apiError carries the errUnsupportedWidth case (callers map it
// to 400 "图片尺寸无效" for fanart/backdrop).
func (s *Service) imageResponse(w http.ResponseWriter, r *http.Request, sourcePath string, thumbnail bool, width int) error {
	info, err := os.Stat(sourcePath)
	if err != nil {
		return fail(http.StatusNotFound, "图片不存在")
	}
	return s.imageResponseInfo(w, r, sourcePath, info, thumbnail, width)
}

// imageResponseInfo is imageResponse for callers that already stat'ed the
// source (the fanart/cover handlers resolve the path with a stat-keyed gallery
// cache; a conditional revalidation must not stat the same file twice).
func (s *Service) imageResponseInfo(w http.ResponseWriter, r *http.Request, sourcePath string, info os.FileInfo, thumbnail bool, width int) error {
	return s.imageResponseInfoPortrait(w, r, sourcePath, info, thumbnail, width, false)
}

// imageResponseInfoPortrait is imageResponseInfo for the cover route, whose
// explicit width derives a portrait poster whose output width equals width.
func (s *Service) imageResponseInfoPortrait(w http.ResponseWriter, r *http.Request, sourcePath string, info os.FileInfo, thumbnail bool, width int, portrait bool) error {
	if info.IsDir() {
		return fail(http.StatusNotFound, "图片不存在")
	}
	resolved := imaging.AbsolutePath(sourcePath)
	boxW, boxH, boxErr := imaging.DerivativeBox(thumbnail, width)
	if portrait {
		boxW, boxH, boxErr = imaging.PortraitDerivativeBox(thumbnail, width)
	}
	if boxErr != nil {
		return errUnsupportedWidth
	}
	spec := imaging.DerivativeSpec(thumbnail, width)
	version := queryString(r, "v")
	revision, etag := imaging.Revision(resolved, info.ModTime().UnixNano(), info.Size(), spec, version)
	headers := map[string]string{
		"Cache-Control": "private, no-cache",
		"ETag":          etag,
	}
	// HEAD keeps the GET headers (Content-Length/ETag) but must never stream
	// the file body: io.Copy to the raw net/http ResponseWriter would take its
	// ReadFrom/sendfile fast path, which bypasses net/http's HEAD write-eating
	// and puts the whole image on the wire.
	ctx := r.Context()
	if err := ctx.Err(); err != nil {
		return err
	}
	head := r.Method == http.MethodHead
	if ifNoneMatchMatches(r.Header.Get("If-None-Match"), etag) {
		for key, value := range headers {
			w.Header().Set(key, value)
		}
		w.WriteHeader(http.StatusNotModified)
		return nil
	}
	if boxW > 0 && boxH > 0 {
		folder := s.dataPath("thumbnails")
		key := imaging.CacheKey(sourcePath, width, resolved, version)
		target := filepath.Join(folder, key+".jpg")
		marker := filepath.Join(folder, key+".revision")
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := os.MkdirAll(folder, 0o755); err != nil {
			return s.serveFile(w, sourcePath, headers, head)
		}
		cached := func() bool {
			if !fileExists(target) {
				return false
			}
			data, err := readtrace.ReadFile(marker)
			if err != nil {
				return false
			}
			return string(data) == revision
		}
		// A canceled request must not start a derivative read/decode. If it is
		// already waiting on another request's flight it simply stops waiting
		// (that owner keeps running for itself and any other waiters). Once
		// this request owns the decode, the atomic temp+rename write completes
		// and publishes a complete product: a pure-Go decode cannot be
		// interrupted safely and a shared waiter may still need the result.
		ready := cached()
		if !ready {
			deadline := time.Now().Add(8 * time.Second)
			for !ready {
				if err := ctx.Err(); err != nil {
					return err
				}
				waitCh, owner := s.derivativeFlight(key)
				if owner {
					if err := ctx.Err(); err != nil {
						s.derivativeFlightDone(key, waitCh)
						return err
					}
					ok, writeErr := imaging.WriteDerivativeContext(ctx, sourcePath, target, marker, revision, boxW, boxH)
					s.derivativeFlightDone(key, waitCh)
					if writeErr != nil {
						if ctx.Err() != nil {
							return ctx.Err()
						}
						if errors.Is(writeErr, context.Canceled) || errors.Is(writeErr, context.DeadlineExceeded) {
							return writeErr
						}
						// Python returns FileResponse(source) whenever _write_derivative
						// reports failure (OSError/ValueError/DecompressionBomb).
						return s.serveFile(w, sourcePath, headers, head)
					}
					if !ok {
						return s.serveFile(w, sourcePath, headers, head)
					}
					ready = true
					break
				}
				remaining := time.Until(deadline)
				if remaining <= 0 {
					break
				}
				timer := time.NewTimer(remaining)
				select {
				case <-waitCh:
					timer.Stop()
				case <-timer.C:
				case <-ctx.Done():
					timer.Stop()
					return ctx.Err()
				}
				// Owner published (or failed/canceled and released): check once
				// per wake instead of re-reading the marker twice.
				ready = cached()
			}
			if !ready {
				// Timed out waiting for the flight owner (legacy 8s fallback):
				// still honor cancellation before doing our own decode.
				if err := ctx.Err(); err != nil {
					return err
				}
				ok, writeErr := imaging.WriteDerivativeContext(ctx, sourcePath, target, marker, revision, boxW, boxH)
				if writeErr != nil {
					if ctx.Err() != nil {
						return ctx.Err()
					}
					if errors.Is(writeErr, context.Canceled) || errors.Is(writeErr, context.DeadlineExceeded) {
						return writeErr
					}
					return s.serveFile(w, sourcePath, headers, head)
				}
				if !ok {
					return s.serveFile(w, sourcePath, headers, head)
				}
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		started, err := s.serveArtworkFile(w, target, "image/jpeg", headers, head)
		if err != nil {
			if started {
				// The derivative response already began; a write error (client
				// disconnect, short read) must not append the original file or
				// a JSON error to the partial body.
				return nil
			}
			return s.serveFile(w, sourcePath, headers, head)
		}
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.serveFile(w, sourcePath, headers, head)
}

// ifNoneMatchMatches mirrors:
//
//	etag in header.split(', ') or header == '*'
func ifNoneMatchMatches(header, etag string) bool {
	if header == "*" {
		return true
	}
	if header == "" {
		return false
	}
	for _, part := range strings.Split(header, ", ") {
		if part == etag {
			return true
		}
	}
	return false
}

// serveFile mirrors Starlette's FileResponse with the provided headers. The
// original file is streamed (open + io.Copy) instead of readFile + write, so
// an image response does not hold a second full copy in the Go heap.
func (s *Service) serveFile(w http.ResponseWriter, path string, headers map[string]string, head bool) error {
	info, err := os.Stat(path)
	if err != nil {
		return fail(http.StatusNotFound, "图片不存在")
	}
	allHeaders := map[string]string{}
	for k, v := range headers {
		allHeaders[k] = v
	}
	allHeaders["Last-Modified"] = info.ModTime().UTC().Format(http.TimeFormat)
	allHeaders["Accept-Ranges"] = "bytes"
	started, err := s.serveArtworkFile(w, path, contentTypeForPath(path), allHeaders, head)
	if err != nil {
		if started {
			// Headers/part of the body are already on the wire; returning a
			// 404 JSON here would append to the partial response.
			return nil
		}
		return fail(http.StatusNotFound, "图片不存在")
	}
	return nil
}

// serveArtworkFile streams one already-resolved file with explicit headers.
// It sets the same Content-Type/Content-Length/headers writeBytes used to set
// and copies the body through readtrace.Open (diagnostic accounting only).
// started reports whether the response headers were sent (so callers must not
// write a fallback response on a later error).
func (s *Service) serveArtworkFile(w http.ResponseWriter, path, contentType string, headers map[string]string, head bool) (started bool, err error) {
	info, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	file, err := readtrace.Open(path)
	if err != nil {
		return false, err
	}
	defer file.Close()
	if contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	for key, value := range headers {
		w.Header().Set(key, value)
	}
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	w.WriteHeader(http.StatusOK)
	if head {
		return true, nil
	}
	if _, err := io.Copy(w, file); err != nil {
		return true, err
	}
	return true, nil
}

func (s *Service) derivativeFlight(key string) (chan struct{}, bool) {
	s.flightMu.Lock()
	defer s.flightMu.Unlock()
	if ch, ok := s.flights[key]; ok {
		return ch, false
	}
	ch := make(chan struct{})
	s.flights[key] = ch
	return ch, true
}

func (s *Service) derivativeFlightDone(key string, ch chan struct{}) {
	s.flightMu.Lock()
	if current, ok := s.flights[key]; ok && current == ch {
		delete(s.flights, key)
	}
	s.flightMu.Unlock()
	close(ch)
}

// invalidateDerivatives mirrors artwork.invalidate_derivatives: drop cached
// thumbnails sharing the source's base cache key.
func (s *Service) invalidateDerivatives(sourcePath string) {
	folder := s.dataPath("thumbnails")
	base := imaging.CacheKey(sourcePath, 0, "", "")
	entries, err := os.ReadDir(folder)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), base) {
			_ = os.Remove(filepath.Join(folder, entry.Name()))
		}
	}
}

// derivativeBoxError converts the sentinel into the fanart/backdrop 400 detail.
func derivativeWidthError(err error) error {
	if errors.Is(err, errUnsupportedWidth) {
		return fail(http.StatusBadRequest, "图片尺寸无效")
	}
	return err
}

var _ = fmt.Sprintf
