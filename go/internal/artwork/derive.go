package artwork

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"javsp-go/internal/imaging"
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
		if err := os.MkdirAll(folder, 0o755); err != nil {
			return s.serveFile(w, sourcePath, headers)
		}
		cached := func() bool {
			if !fileExists(target) {
				return false
			}
			data, err := os.ReadFile(marker)
			if err != nil {
				return false
			}
			return string(data) == revision
		}
		if !cached() {
			waitCh, owner := s.derivativeFlight(key)
			if !owner {
				select {
				case <-waitCh:
				case <-time.After(8 * time.Second):
				}
			}
			if owner || !cached() {
				var writeErr error
				ok := false
				if !cached() {
					ok, writeErr = imaging.WriteDerivative(sourcePath, target, marker, revision, boxW, boxH)
				}
				if owner {
					s.derivativeFlightDone(key, waitCh)
				}
				if writeErr != nil {
					// Python returns FileResponse(source) whenever _write_derivative
					// reports failure (OSError/ValueError/DecompressionBomb).
					return s.serveFile(w, sourcePath, headers)
				}
				if !ok {
					return s.serveFile(w, sourcePath, headers)
				}
			}
		}
		content, err := os.ReadFile(target)
		if err != nil {
			return s.serveFile(w, sourcePath, headers)
		}
		writeBytes(w, http.StatusOK, "image/jpeg", content, headers)
		return nil
	}
	return s.serveFile(w, sourcePath, headers)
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

// serveFile mirrors Starlette's FileResponse with the provided headers.
func (s *Service) serveFile(w http.ResponseWriter, path string, headers map[string]string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fail(http.StatusNotFound, "图片不存在")
	}
	info, _ := os.Stat(path)
	allHeaders := map[string]string{}
	for k, v := range headers {
		allHeaders[k] = v
	}
	if info != nil {
		allHeaders["Last-Modified"] = info.ModTime().UTC().Format(http.TimeFormat)
		allHeaders["Accept-Ranges"] = "bytes"
	}
	writeBytes(w, http.StatusOK, contentTypeForPath(path), data, allHeaders)
	return nil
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
