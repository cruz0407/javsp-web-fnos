package imaging

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
)

// DerivativeWidths is the accepted set of explicit derivative widths
// (artwork.DERIVATIVE_WIDTHS).
var DerivativeWidths = map[int]bool{320: true, 480: true, 768: true, 1280: true}

// CoverBox is the poster cover derivative box (artwork._COVER_BOX).
var CoverBox = [2]int{360, 540}

// Derivative cache constants (artwork.py). The file/byte budgets live in
// derivative.go as variables so tests can exercise pruning.
const (
	MaxSourcePixels = 60_000_000
	DerivativeJPEGQ = 82
)

// SHA256Hex is the lowercase hex sha256 used by every cache key/digest here.
func SHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// resolvedCacheKeyDirs memoizes directory symlink resolution. Python's
// Path(path).resolve() resolves every symlink component on every cache key and
// ETag; directory components rarely change, so one EvalSymlinks per directory
// plus a final Lstat keeps the same semantics without paying a per-component
// lstat round trip on NAS mounts.
var resolvedCacheKeyDirs sync.Map

func resolveCacheKeyDir(dir string) string {
	dir = filepath.Clean(dir)
	if cached, ok := resolvedCacheKeyDirs.Load(dir); ok {
		return cached.(string)
	}
	resolved := dir
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		resolved = filepath.Clean(real)
	}
	resolvedCacheKeyDirs.Store(dir, resolved)
	return resolved
}

// AbsolutePath resolves path the way Python's Path(path).resolve() does:
// absolute, cleaned, with symlinks in the directory and the final path itself
// resolved. Source images exist when keys are computed; a missing path falls
// back to the absolute cleaned form like Path.resolve(strict=False).
func AbsolutePath(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = filepath.Clean(path)
	} else {
		abs = filepath.Clean(abs)
	}
	dir, base := filepath.Split(abs)
	if dir != "" {
		abs = filepath.Join(resolveCacheKeyDir(dir), base)
	}
	if info, err := os.Lstat(abs); err == nil && info.Mode()&os.ModeSymlink != 0 {
		if real, err := filepath.EvalSymlinks(abs); err == nil {
			return filepath.Clean(real)
		}
	}
	return abs
}

// CacheKey replicates artwork._cache_key:
//
//	key = sha256(resolved or path.resolve())
//	if version != "": key += "-" + sha256(version)[:16]
//	if width != nil: key += "-" + strconv(width)
//
// Width 0 stands for "no explicit width" (the poster/cover box case), mirroring
// the Python optional int.
func CacheKey(path string, width int, resolved, version string) string {
	base := resolved
	if base == "" {
		base = AbsolutePath(path)
	}
	key := SHA256Hex([]byte(base))
	if version != "" {
		key += "-" + SHA256Hex([]byte(version))[:16]
	}
	if width != 0 {
		key += "-" + strconv.Itoa(width)
	}
	return key
}

// DerivativeBox mirrors artwork._derivative_box. Width 0 means "not given".
// Returns (width, height, ok); ok=false means no derivative (raw passthrough).
// An unsupported explicit width returns ok=false, err != nil.
func DerivativeBox(thumbnail bool, width int) (int, int, error) {
	return derivativeBox(thumbnail, width, false)
}

// PortraitDerivativeBox mirrors _derivative_box(..., portrait=True): a poster
// cover requested with an explicit width keeps that width as the output width
// by allowing a taller box (height = 1.5x width) instead of a square bound.
func PortraitDerivativeBox(thumbnail bool, width int) (int, int, error) {
	return derivativeBox(thumbnail, width, true)
}

func derivativeBox(thumbnail bool, width int, portrait bool) (int, int, error) {
	if width != 0 {
		if !DerivativeWidths[width] {
			return 0, 0, fmt.Errorf("unsupported derivative width")
		}
		if portrait {
			return width, width * 3 / 2, nil
		}
		return width, width, nil
	}
	if thumbnail {
		return CoverBox[0], CoverBox[1], nil
	}
	return 0, 0, nil
}

// Revision replicates artwork.image_response's revision hash:
//
//	sha256("{resolved}:{mtime_ns}:{size}:{spec}:{version}")
//
// spec is "w<width>" when an explicit width is used, otherwise "true"/"false"
// (str(thumbnail)). The returned etag is the quoted revision.
func Revision(resolved string, mtimeNs, size int64, spec, version string) (revision, etag string) {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s:%d:%d:%s:%s", resolved, mtimeNs, size, spec, version)))
	revision = hex.EncodeToString(sum[:])
	return revision, `"` + revision + `"`
}

// DerivativeSpec mirrors `f'w{width}' if width is not None else str(thumbnail)`.
func DerivativeSpec(thumbnail bool, width int) string {
	if width != 0 {
		return "w" + strconv.Itoa(width)
	}
	if thumbnail {
		return "True"
	}
	return "False"
}

// PruneDerivatives mirrors artwork._prune: once the cache folder exceeds its
// file/byte budgets the oldest *.jpg derivatives are dropped (never keep).
// It lives here so the key/budget contract is testable without the HTTP layer.
type CacheFileInfo struct {
	Path    string
	ModTime float64 // seconds, like st_mtime
	Size    int64
}
