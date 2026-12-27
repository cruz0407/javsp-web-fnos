package httpsrv

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// classicRedirect is the exact inline JS shim served by GET /classic
// (server.py _CLASSIC_REDIRECT). It maps retired hash bookmarks to React routes.
const classicRedirect = `<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>JavSP WEB</title><link rel="icon" href="/favicon.ico"></head>
<body><p>正在打开新版 JavSP WEB…</p><noscript><a href="/">打开新版</a></noscript>
<script>
(function () {
  const fixed = {
    overview: '/library', library: '/library', scrape: '/scrape', organize: '/scrape',
    dashboard: '/scrape?tab=tasks', tasks: '/scrape?tab=tasks', discover: '/discover',
    rankings: '/discover?tab=rankings', subscriptions: '/discover?tab=subscriptions',
    'image-search': '/image-search', downloads: '/downloads', 'ai-scrape': '/ai-scrape',
    settings: '/settings', maintenance: '/settings?tab=maintenance', 'fnos-bridge': '/fnos-bridge',
    presets: '/presets', crawlers: '/crawlers', 'crawler-config': '/crawlers',
    automation: '/scrape?tab=automation', 'auto-scrape': '/scrape?tab=automation'
  };
  const raw = location.hash.replace(/^#/, '');
  const split = raw.indexOf('?');
  const path = (split < 0 ? raw : raw.slice(0, split)).replace(/^\/+|\/+$/g, '');
  const query = split < 0 ? '' : raw.slice(split + 1);
  let target = fixed[path] || (path.startsWith('film/') ? '/film/' + path.slice(5)
    : path.startsWith('task/') ? '/task/' + path.slice(6) : '/library');
  if (query) target += (target.includes('?') ? '&' : '?') + query;
  location.replace('/#' + target);
})();
</script></body></html>
`

// nextSPAPaths mirrors server.NEXT_SPA_PATHS.
var nextSPAPaths = map[string]bool{
	"library": true, "film": true, "discover": true, "rankings": true, "subscriptions": true,
	"image-search": true, "organize": true, "task": true, "downloads": true, "ai-scrape": true,
	"settings": true, "fnos-bridge": true, "scrape": true, "presets": true, "crawlers": true,
	"automation": true, "crawler-config": true, "auto-scrape": true, "overview": true,
	"dashboard": true, "tasks": true,
}

var nextSPAPrefixes = []string{"film/", "organize/", "task/"}

// AssetVersion reproduces server.ASSET_VERSION: sha256 over the concatenated
// bytes of the top-level files in web/assets sorted by path, first 16 hex.
func (s *Server) AssetVersion() string {
	s.assetVersionOne.Do(func() {
		assetsDir := filepath.Join(s.WebDir(), "assets")
		entries, err := os.ReadDir(assetsDir)
		if err != nil {
			return
		}
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			if !entry.IsDir() {
				names = append(names, entry.Name())
			}
		}
		// os.ReadDir returns entries sorted by filename, matching Python's
		// sorted((WEB_DIR/'assets').iterdir()) for top-level files.
		hasher := sha256.New()
		for _, name := range names {
			data, err := os.ReadFile(filepath.Join(assetsDir, name))
			if err != nil {
				return
			}
			_, _ = hasher.Write(data)
		}
		sum := hasher.Sum(nil)
		s.assetVersion = hex.EncodeToString(sum)[:16]
	})
	return s.assetVersion
}

// guessMediaType mirrors Starlette FileResponse's media_type + charset rule.
func guessMediaType(filename string) string {
	ext := strings.ToLower(filepath.Ext(filename))
	switch ext {
	case ".html", ".htm":
		return "text/html; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".js", ".mjs":
		return "text/javascript; charset=utf-8"
	case ".json":
		return "application/json"
	case ".svg":
		return "image/svg+xml"
	case ".ico":
		// Python mimetypes.guess_type reads the Windows registry (image/x-icon)
		// but the built-in table on Linux (image/vnd.microsoft.icon). D8.
		if runtime.GOOS == "windows" {
			return "image/x-icon"
		}
		return "image/vnd.microsoft.icon"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".woff":
		return "font/woff"
	case ".woff2":
		return "font/woff2"
	case ".txt":
		return "text/plain; charset=utf-8"
	case ".map":
		return "application/json"
	}
	if mediaType := mime.TypeByExtension(ext); mediaType != "" {
		return mediaType
	}
	return "application/octet-stream"
}

// pyFloatStr formats a float like Python str(float): shortest round-trip
// decimal without exponent for the magnitudes timestamps use.
func pyFloatStr(f float64) string {
	if f == float64(int64(f)) {
		// Python str(1765911234.0) == "1765911234.0"
		return strconv.FormatFloat(f, 'f', 1, 64)
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

func fileETag(info os.FileInfo) string {
	// Starlette FileResponse builds its cache validator as
	// md5(f"{st_mtime}-{st_size}").hexdigest(); this is a cache key, not a
	// security primitive, so RFC 1321 is inlined to keep the exact historical
	// ETag bytes without importing a weak-hash primitive for authentication.
	base := pyFloatStr(float64(info.ModTime().UnixNano())/1e9) + "-" + strconv.FormatInt(info.Size(), 10)
	sum := md5Sum([]byte(base))
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

// md5Sum computes the RFC 1321 MD5 digest used only for Starlette-compatible
// static file ETags.
func md5Sum(data []byte) [16]byte {
	shifts := [64]int{
		7, 12, 17, 22, 7, 12, 17, 22, 7, 12, 17, 22, 7, 12, 17, 22,
		5, 9, 14, 20, 5, 9, 14, 20, 5, 9, 14, 20, 5, 9, 14, 20,
		4, 11, 16, 23, 4, 11, 16, 23, 4, 11, 16, 23, 4, 11, 16, 23,
		6, 10, 15, 21, 6, 10, 15, 21, 6, 10, 15, 21, 6, 10, 15, 21,
	}
	k := [64]uint32{
		0xd76aa478, 0xe8c7b756, 0x242070db, 0xc1bdceee, 0xf57c0faf, 0x4787c62a, 0xa8304613, 0xfd469501,
		0x698098d8, 0x8b44f7af, 0xffff5bb1, 0x895cd7be, 0x6b901122, 0xfd987193, 0xa679438e, 0x49b40821,
		0xf61e2562, 0xc040b340, 0x265e5a51, 0xe9b6c7aa, 0xd62f105d, 0x02441453, 0xd8a1e681, 0xe7d3fbc8,
		0x21e1cde6, 0xc33707d6, 0xf4d50d87, 0x455a14ed, 0xa9e3e905, 0xfcefa3f8, 0x676f02d9, 0x8d2a4c8a,
		0xfffa3942, 0x8771f681, 0x6d9d6122, 0xfde5380c, 0xa4beea44, 0x4bdecfa9, 0xf6bb4b60, 0xbebfbc70,
		0x289b7ec6, 0xeaa127fa, 0xd4ef3085, 0x04881d05, 0xd9d4d039, 0xe6db99e5, 0x1fa27cf8, 0xc4ac5665,
		0xf4292244, 0x432aff97, 0xab9423a7, 0xfc93a039, 0x655b59c3, 0x8f0ccc92, 0xffeff47d, 0x85845dd1,
		0x6fa87e4f, 0xfe2ce6e0, 0xa3014314, 0x4e0811a1, 0xf7537e82, 0xbd3af235, 0x2ad7d2bb, 0xeb86d391,
	}
	padded := append([]byte(nil), data...)
	bitLen := uint64(len(data)) * 8
	padded = append(padded, 0x80)
	for len(padded)%64 != 56 {
		padded = append(padded, 0)
	}
	for i := 0; i < 8; i++ {
		padded = append(padded, byte(bitLen>>(8*i)))
	}
	a0, b0, c0, d0 := uint32(0x67452301), uint32(0xefcdab89), uint32(0x98badcfe), uint32(0x10325476)
	rot := func(x uint32, n int) uint32 { return x<<n | x>>(32-n) }
	for start := 0; start < len(padded); start += 64 {
		var m [16]uint32
		for i := 0; i < 16; i++ {
			base := start + i*4
			m[i] = uint32(padded[base]) | uint32(padded[base+1])<<8 | uint32(padded[base+2])<<16 | uint32(padded[base+3])<<24
		}
		a, b, c, d := a0, b0, c0, d0
		for i := 0; i < 64; i++ {
			var f uint32
			var g int
			switch {
			case i < 16:
				f = (b & c) | (^b & d)
				g = i
			case i < 32:
				f = (d & b) | (^d & c)
				g = (5*i + 1) % 16
			case i < 48:
				f = b ^ c ^ d
				g = (3*i + 5) % 16
			default:
				f = c ^ (b | ^d)
				g = (7 * i) % 16
			}
			f += a + k[i] + m[g]
			a, d, c = d, c, b
			b += rot(f, shifts[i])
		}
		a0, b0, c0, d0 = a0+a, b0+b, c0+c, d0+d
	}
	var out [16]byte
	for i, word := range []uint32{a0, b0, c0, d0} {
		for j := 0; j < 4; j++ {
			out[i*4+j] = byte(word >> (8 * j))
		}
	}
	return out
}

// serveFileResponse mirrors Starlette FileResponse + StaticFiles.is_not_modified.
func serveFileResponse(w http.ResponseWriter, r *http.Request, fullPath string, info os.FileInfo, extraHeaders map[string]string) {
	etag := fileETag(info)
	lastModified := formatHTTPDate(info.ModTime())
	if ifNoneMatch := r.Header.Get("If-None-Match"); ifNoneMatch != "" {
		notModified := strings.TrimSpace(ifNoneMatch) == "*"
		if !notModified {
			for _, tag := range strings.Split(ifNoneMatch, ",") {
				candidate := strings.TrimPrefix(strings.TrimSpace(tag), "W/")
				if candidate == etag {
					notModified = true
					break
				}
			}
		}
		if notModified {
			// NotModifiedResponse keeps only cache-control, content-location,
			// date, etag, expires and vary.
			for _, name := range []string{"Cache-Control", "Content-Location", "ETag", "Expires", "Vary"} {
				if value := w.Header().Get(name); value != "" {
					w.Header().Set(name, value)
				}
			}
			for k, v := range extraHeaders {
				w.Header().Set(k, v)
			}
			w.Header().Set("ETag", etag)
			w.WriteHeader(http.StatusNotModified)
			return
		}
	} else if since := r.Header.Get("If-Modified-Since"); since != "" {
		if parsedSince, err := http.ParseTime(since); err == nil {
			modified := info.ModTime().Truncate(time.Second)
			if !parsedSince.Before(modified) {
				for _, name := range []string{"Cache-Control", "Content-Location", "ETag", "Expires", "Vary"} {
					if value := w.Header().Get(name); value != "" {
						w.Header().Set(name, value)
					}
				}
				for k, v := range extraHeaders {
					w.Header().Set(k, v)
				}
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
	}
	data, err := os.ReadFile(fullPath)
	if err != nil {
		WriteHTTPError(w, ErrHTTP(http.StatusNotFound, "Not Found"))
		return
	}
	for k, v := range extraHeaders {
		w.Header().Set(k, v)
	}
	w.Header().Set("Content-Type", guessMediaType(fullPath))
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("Last-Modified", lastModified)
	w.Header().Set("ETag", etag)
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}

// serveStaticUnder serves a file below root with traversal checks like
// starlette.staticfiles.StaticFiles.lookup_path.
func serveStaticUnder(w http.ResponseWriter, r *http.Request, root, rel string) {
	cleaned := path.Clean("/" + rel)
	cleaned = strings.TrimPrefix(cleaned, "/")
	if cleaned == "" || cleaned == "." || strings.HasPrefix(cleaned, "..") {
		WriteHTTPError(w, ErrHTTP(http.StatusNotFound, "Not Found"))
		return
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		WriteHTTPError(w, ErrHTTP(http.StatusNotFound, "Not Found"))
		return
	}
	full := filepath.Join(absRoot, filepath.FromSlash(cleaned))
	absFull, err := filepath.Abs(full)
	if err != nil {
		WriteHTTPError(w, ErrHTTP(http.StatusNotFound, "Not Found"))
		return
	}
	relToRoot, err := filepath.Rel(absRoot, absFull)
	if err != nil || strings.HasPrefix(relToRoot, "..") {
		WriteHTTPError(w, ErrHTTP(http.StatusNotFound, "Not Found"))
		return
	}
	info, err := os.Stat(absFull)
	if err != nil || !info.Mode().IsRegular() {
		WriteHTTPError(w, ErrHTTP(http.StatusNotFound, "Not Found"))
		return
	}
	serveFileResponse(w, r, absFull, info, nil)
}

// ServeAssets handles GET/HEAD /assets/*.
func (s *Server) ServeAssets(w http.ResponseWriter, r *http.Request) *HTTPError {
	rel := r.PathValue("rest")
	serveStaticUnder(w, r, filepath.Join(s.WebDir(), "assets"), rel)
	return nil
}

// ServeNoVnc handles GET/HEAD /google-browser/* (check_dir=False: missing dir is 404).
func (s *Server) ServeNoVnc(w http.ResponseWriter, r *http.Request) *HTTPError {
	rel := r.PathValue("rest")
	serveStaticUnder(w, r, s.NoVncDir(), rel)
	return nil
}

func serveHTML(w http.ResponseWriter, status int, document string, cacheControl string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if cacheControl != "" {
		w.Header().Set("Cache-Control", cacheControl)
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(document)))
	w.WriteHeader(status)
	_, _ = w.Write([]byte(document))
}

func redirectResponse(w http.ResponseWriter, location string) {
	w.Header().Set("Location", location)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", "0")
	w.WriteHeader(http.StatusTemporaryRedirect)
}

// LoginPageHandler implements GET /login.
func (s *Server) LoginPageHandler(w http.ResponseWriter, r *http.Request) *HTTPError {
	raw, err := os.ReadFile(filepath.Join(s.WebDir(), "login.html"))
	if err != nil {
		return ErrHTTP(http.StatusInternalServerError, "登录页面模板不存在")
	}
	document := strings.ReplaceAll(string(raw), "__ASSET_VERSION__", s.AssetVersion())
	serveHTML(w, http.StatusOK, document, "no-cache")
	return nil
}

// IndexPageHandler implements GET / (next.html, no-store).
func (s *Server) IndexPageHandler(w http.ResponseWriter, r *http.Request) *HTTPError {
	serveFileResponse(w, r, filepath.Join(s.WebDir(), "next.html"), mustStat(filepath.Join(s.WebDir(), "next.html")), map[string]string{"Cache-Control": "no-store"})
	return nil
}

func mustStat(path string) os.FileInfo {
	info, err := os.Stat(path)
	if err != nil {
		return &fakeFileInfo{name: filepath.Base(path)}
	}
	return info
}

// fakeFileInfo lets IndexPageHandler reach serveFileResponse and return the
// FileResponse read error as a clean 404 rather than panicking.
type fakeFileInfo struct{ name string }

func (f *fakeFileInfo) Name() string       { return f.name }
func (f *fakeFileInfo) Size() int64        { return 0 }
func (f *fakeFileInfo) Mode() os.FileMode  { return 0 }
func (f *fakeFileInfo) ModTime() time.Time { return time.Time{} }
func (f *fakeFileInfo) IsDir() bool        { return false }
func (f *fakeFileInfo) Sys() any           { return nil }

// NextPageHandler implements GET /next.
func (s *Server) NextPageHandler(w http.ResponseWriter, r *http.Request) *HTTPError {
	return s.IndexPageHandler(w, r)
}

// LegacyIndexHandler implements GET /index.html -> 307 /.
func (s *Server) LegacyIndexHandler(w http.ResponseWriter, r *http.Request) *HTTPError {
	redirectResponse(w, "/")
	return nil
}

// ClassicPageHandler implements GET /classic.
func (s *Server) ClassicPageHandler(w http.ResponseWriter, r *http.Request) *HTTPError {
	serveHTML(w, http.StatusOK, classicRedirect, "no-store")
	return nil
}

// FaviconHandler implements GET /favicon.ico.
func (s *Server) FaviconHandler(w http.ResponseWriter, r *http.Request) *HTTPError {
	full := filepath.Join(s.WebDir(), "assets", "javsp-logo.ico")
	info, err := os.Stat(full)
	if err != nil {
		return ErrHTTP(http.StatusNotFound, "Not Found")
	}
	serveFileResponse(w, r, full, info, map[string]string{"Cache-Control": "no-cache"})
	return nil
}

// FnosBridgePageHandler implements GET /fnos-bridge -> 307 /#fnos-bridge.
func (s *Server) FnosBridgePageHandler(w http.ResponseWriter, r *http.Request) *HTTPError {
	redirectResponse(w, "/#fnos-bridge")
	return nil
}

// SpaFallbackHandler implements GET /{path:path}.
func (s *Server) SpaFallbackHandler(w http.ResponseWriter, r *http.Request) *HTTPError {
	normalized := strings.Trim(r.PathValue("path"), "/")
	allowed := nextSPAPaths[normalized]
	if !allowed {
		for _, prefix := range nextSPAPrefixes {
			if strings.HasPrefix(normalized, prefix) {
				allowed = true
				break
			}
		}
	}
	if !allowed {
		return ErrHTTP(http.StatusNotFound, "页面不存在")
	}
	location := "/#/" + normalized
	if r.URL.RawQuery != "" {
		location += "?" + r.URL.RawQuery
	}
	redirectResponse(w, location)
	return nil
}

// avatarEntries loads the catalog once, preserving array order (needed by
// library._portraits) and the file stamp used by library._avatar_catalog.
func (s *Server) avatarEntries() ([]AvatarEntry, string) {
	s.avatarListOnce.Do(func() {
		if len(s.Deps.AvatarCatalog) > 0 {
			s.avatarListItems = append([]AvatarEntry(nil), s.Deps.AvatarCatalog...)
			s.avatarStamp = fmt.Sprintf("patched:%p", s.Deps.AvatarCatalog)
			return
		}
		catalogPath := filepath.Join(s.WebDir(), "assets", "avatar-catalog.json")
		info, err := os.Stat(catalogPath)
		if err != nil {
			s.avatarStamp = "missing"
			return
		}
		s.avatarStamp = fmt.Sprintf("%d:%d", info.ModTime().UnixNano(), info.Size())
		raw, err := os.ReadFile(catalogPath)
		if err != nil {
			return
		}
		if json.Unmarshal(raw, &s.avatarListItems) != nil {
			s.avatarListItems = nil
		}
	})
	return s.avatarListItems, s.avatarStamp
}

func (s *Server) avatarMap() map[string]AvatarEntry {
	s.avatarsOne.Do(func() {
		s.avatars = map[string]AvatarEntry{}
		entries, _ := s.avatarEntries()
		for _, entry := range entries {
			s.avatars[entry.ID] = entry
		}
	})
	return s.avatars
}

// AvatarImageHandler serves local bytes only, even on the first request.
func (s *Server) AvatarImageHandler(w http.ResponseWriter, r *http.Request) *HTTPError {
	avatarID := r.PathValue("avatar_id")
	if _, ok := s.avatarMap()[avatarID]; ok && safeAvatarID.MatchString(avatarID) {
		if s.serveAvatar(w, r, avatarID) {
			return nil
		}
		if done := s.queueAvatar(avatarID, true); done != nil {
			timer := time.NewTimer(5 * time.Second)
			defer timer.Stop()
			select {
			case <-done:
				if s.serveAvatar(w, r, avatarID) {
					return nil
				}
			case <-r.Context().Done():
			case <-timer.C:
			}
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	return ErrHTTP(http.StatusNotFound, "头像不存在")
}
