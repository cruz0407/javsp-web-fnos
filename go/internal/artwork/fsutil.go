package artwork

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/httpsrv"
)

// imageExtensions matches javsp_web's IMAGE_EXTENSIONS / IMAGE_SUFFIXES.
var imageExtensions = map[string]bool{".jpg": true, ".jpeg": true, ".png": true, ".webp": true}

// videoExtensions mirrors scrape_status.VIDEO_EXTENSIONS.
var videoExtensions = map[string]bool{
	".3gp": true, ".avi": true, ".f4v": true, ".flv": true, ".iso": true, ".m2ts": true,
	".m4v": true, ".mkv": true, ".mov": true, ".mp4": true, ".mpeg": true, ".rm": true,
	".rmvb": true, ".ts": true, ".vob": true, ".webm": true, ".wmv": true, ".strm": true,
	".mpg": true,
}

func suffixOf(name string) string {
	idx := strings.LastIndex(name, ".")
	if idx <= 0 {
		return ""
	}
	return strings.ToLower(name[idx:])
}

func stemOf(name string) string {
	idx := strings.LastIndex(name, ".")
	if idx <= 0 {
		return strings.ToLower(name)
	}
	return strings.ToLower(name[:idx])
}

// hasInternalMediaPart mirrors scrape_status.internal_media_path.
func hasInternalMediaPart(path string) bool {
	for _, part := range strings.FieldsFunc(filepath.ToSlash(path), func(r rune) bool { return r == '/' }) {
		if strings.HasPrefix(part, ".javsp-txn-") || strings.HasPrefix(part, ".javsp-backup-") {
			return true
		}
	}
	return false
}

func localLocation() *time.Location {
	return loadLocation(httpsrv.TimezoneName())
}

func loadLocation(name string) *time.Location {
	if name == "" {
		name = httpsrv.DefaultTimezone
	}
	if loc, err := time.LoadLocation(name); err == nil {
		return loc
	}
	if name == httpsrv.DefaultTimezone {
		return time.FixedZone("CST", 8*60*60)
	}
	return time.UTC
}

// nowISO matches timeutils.now_iso (local ISO with microseconds when non-zero).
func nowISO() string { return httpsrv.NowISO() }

func nowISOAt(clock func() time.Time) string {
	if clock == nil {
		return httpsrv.NowISO()
	}
	now := clock().In(localLocation())
	if now.Nanosecond()/1000 == 0 {
		return now.Format("2006-01-02T15:04:05-07:00")
	}
	return now.Format("2006-01-02T15:04:05.000000-07:00")
}

func randomHex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%0*x", n*2, 0)
	}
	return hex.EncodeToString(buf)
}

// atomicWriteBytes mirrors cover_edit._atomic_bytes: refuse symlinks, write a
// temporary sibling, fsync, then os.replace. prefix/suffix match mkstemp args.
func atomicWriteBytes(path string, content []byte, prefix, suffix string) error {
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("file is a symlink")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp := filepath.Join(dir, prefix+randomHex(8)+suffix)
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(content)
	if writeErr == nil {
		writeErr = f.Sync()
	}
	closeErr := f.Close()
	if writeErr != nil {
		_ = os.Remove(tmp)
		return writeErr
	}
	if closeErr != nil {
		_ = os.Remove(tmp)
		return closeErr
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// writeJSONPretty writes a JSON document with Python's `indent=2,
// ensure_ascii=False` shape; trailingNewline appends the '\n' used by the
// cover/fanart sidecar markers.
func writeJSONPretty(path string, value any, prefix string, trailingNewline bool) error {
	text, err := pyjson.EncodePrettyString(value)
	if err != nil {
		return err
	}
	if trailingNewline {
		text += "\n"
	}
	return atomicWriteBytes(path, []byte(text), prefix, "")
}

func readJSONMap(path string) map[string]any {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil {
		return nil
	}
	return out
}

// readJSONMapStrict returns nil on missing or malformed documents, matching
// cover_edit._read_marker/fanart_edit._read_marker.
func readJSONMapStrict(path string) map[string]any {
	return readJSONMap(path)
}

// fileBytesLimited reads a source file while enforcing the 64 MiB cover limit.
func fileBytesLimited(path string, limit int64) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Size() > limit {
		return nil, fmt.Errorf("file exceeds %d bytes", limit)
	}
	return os.ReadFile(path)
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// folderWriteProbes counts os.CreateTemp write probes; the preview status read
// path must never increment it (M-3).
var folderWriteProbes atomic.Int64

func folderWritable(folder string) (bool, string) {
	info, err := os.Stat(folder)
	if err != nil {
		if os.IsNotExist(err) {
			return false, "封面目录不存在：" + folder
		}
		return false, "封面目录不可访问：" + err.Error()
	}
	if !info.IsDir() {
		return false, "封面目录不存在：" + folder
	}
	// Mirror os.access(dir, W_OK): try creating a probe file (works on Windows
	// where permission bits are not authoritative).
	folderWriteProbes.Add(1)
	probe, err := os.CreateTemp(folder, ".javsp-write-probe-*")
	if err != nil {
		return false, "封面目录不可写。请检查媒体目录挂载权限，或改用有写权限的本地刮削记录。"
	}
	name := probe.Name()
	_ = probe.Close()
	_ = os.Remove(name)
	return true, ""
}

// normalizePath mirrors task_store.normalize_path for library repair keys.
func normalizePath(value any) string {
	text := strings.ReplaceAll(stringOf(value), "\\", "/")
	text = strings.TrimRight(text, "/")
	return strings.ToLower(text)
}

// movieFileKey mirrors scrape_status.movie_file_key.
func movieFileKey(path string) string {
	base := filepath.Base(path)
	stem := base
	if idx := strings.LastIndex(base, "."); idx > 0 {
		stem = base[:idx]
	}
	lower := strings.ToLower(stem)
	// re.sub(r'(?i)[ ._-]+(?:cd|part|pt|p)[ ._-]*\d+$', '', stem).casefold()
	// Walk back over trailing digits / separators to find the marker.
	i := len(lower)
	// trailing digits
	j := i
	for j > 0 && lower[j-1] >= '0' && lower[j-1] <= '9' {
		j--
	}
	if j == i {
		return lower
	}
	k := j
	for k > 0 && (lower[k-1] == ' ' || lower[k-1] == '.' || lower[k-1] == '_' || lower[k-1] == '-') {
		k--
	}
	for _, tag := range []string{"part", "pt", "cd", "p"} {
		t := len(tag)
		if k >= t && lower[k-t:k] == tag {
			// Require at least one separator before the tag.
			m := k - t
			if m > 0 && (lower[m-1] == ' ' || lower[m-1] == '.' || lower[m-1] == '_' || lower[m-1] == '-') {
				// strip all separators before the tag
				for m > 0 && (lower[m-1] == ' ' || lower[m-1] == '.' || lower[m-1] == '_' || lower[m-1] == '-') {
					m--
				}
				return lower[:m]
			}
		}
	}
	return lower
}

// detectMediaType returns the Python cover_edit media type mapping for JPEG,
// PNG and WebP content.
func detectMediaType(content []byte) (string, error) {
	if len(content) >= 3 && content[0] == 0xFF && content[1] == 0xD8 && content[2] == 0xFF {
		return "image/jpeg", nil
	}
	if len(content) >= 8 && string(content[:8]) == "\x89PNG\r\n\x1a\n" {
		return "image/png", nil
	}
	if len(content) >= 12 && string(content[:4]) == "RIFF" && string(content[8:12]) == "WEBP" {
		return "image/webp", nil
	}
	return "", fmt.Errorf("unrecognized image format")
}

// contentTypeForPath mirrors Starlette FileResponse's mimetypes guess for the
// image formats served by image_response.
func contentTypeForPath(path string) string {
	switch suffixOf(path) {
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".png":
		return "image/png"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	}
	return "application/octet-stream"
}
