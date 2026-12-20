package imaging

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"image/jpeg"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"javsp-go/internal/readtrace"
)

// Cache budgets (artwork.py). Variables so tests can exercise pruning without
// creating 4096 files; production values are the documented constants.
var (
	CacheMaxFiles = int64(4096)
	CacheMaxBytes = int64(512 * 1024 * 1024)
)

// WriteDerivative mirrors artwork._write_derivative: decode (EXIF transpose),
// thumbnail into boxW x boxH, save JPEG quality 82 atomically, write the
// revision marker, and prune the cache folder to its budgets. It returns
// ok=false (no error) when the source exceeds MaxSourcePixels, which callers
// translate into serving the original file.
func WriteDerivative(source, target, marker, revision string, boxW, boxH int) (bool, error) {
	return WriteDerivativeContext(context.Background(), source, target, marker, revision, boxW, boxH)
}

// WriteDerivativeContext is WriteDerivative with a cancellation checkpoint
// before the expensive read/decode. A request canceled while waiting in the
// per-key flight returns here without creating a temp file or touching the
// cache, so no half-written derivative or revision marker is left behind.
// Once DecodeBytes starts the work runs to completion and publishes the same
// atomic temp+rename result: a pure-Go decode cannot be interrupted safely,
// and aborting it would also interrupt another request sharing this flight.
func WriteDerivativeContext(ctx context.Context, source, target, marker, revision string, boxW, boxH int) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	folder := filepath.Dir(target)
	if err := os.MkdirAll(folder, 0o755); err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	data, err := readtrace.ReadFile(source)
	if err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	cfg, _, err := DecodeConfigBytes(data)
	if err != nil {
		return false, err
	}
	if cfg.Width*cfg.Height > MaxSourcePixels {
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	// Decode without the 210 shared-decode cache: the 2s retention/in-flight
	// table held decoded stills across concurrent detail requests and caused
	// the measured ~160-180 MiB main-process heap spike; bytes stay identical.
	img, err := DecodeBytes(data)
	if err != nil {
		return false, err
	}
	img = AutoOrient(img, data)
	thumb := Thumbnail(img, boxW, boxH)
	tmp := filepath.Join(folder, strings.TrimSuffix(filepath.Base(target), filepath.Ext(target))+"."+randomHexName()+".tmp")
	f, err := os.Create(tmp)
	if err != nil {
		return false, err
	}
	encodeErr := jpeg.Encode(f, ToRGB(thumb), &jpeg.Options{Quality: DerivativeJPEGQ})
	closeErr := f.Close()
	if encodeErr != nil {
		_ = os.Remove(tmp)
		return false, encodeErr
	}
	if closeErr != nil {
		_ = os.Remove(tmp)
		return false, closeErr
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return false, err
	}
	if err := writeAtomicText(marker, revision); err != nil {
		return false, err
	}
	if err := pruneCacheThrottled(folder, target); err != nil {
		return false, err
	}
	return true, nil
}

// cachePruneInterval throttles PruneCache. WriteDerivative used to walk the
// whole derivative folder after every write (one os.ReadDir plus a stat per
// cached .jpg): 18ms per slice at the 4096-file budget, six times per detail
// page, on the same disk the still gallery is being read from. Pruning at most
// once per interval keeps the documented file/byte budgets with a bounded
// overshoot instead of a directory walk per derivative.
var (
	cachePruneInterval = 30 * time.Second
	cachePruneLast     sync.Map // folder -> int64 unix nanos of the last prune
)

func pruneCacheThrottled(folder, keep string) error {
	now := time.Now().UnixNano()
	if last, ok := cachePruneLast.Load(folder); ok {
		if elapsed := now - last.(int64); elapsed >= 0 && elapsed < int64(cachePruneInterval) {
			return nil
		}
	}
	cachePruneLast.Store(folder, now)
	return PruneCache(folder, keep)
}

// PruneCache mirrors artwork._prune: once a folder holds more than
// CacheMaxFiles *.jpg files or more than CacheMaxBytes, drop the oldest
// derivatives (never keep).
func PruneCache(folder, keep string) error {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return err
	}
	type item struct {
		path    string
		modTime int64
		size    int64
	}
	items := []item{}
	var total int64
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".jpg") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		items = append(items, item{
			path: filepath.Join(folder, entry.Name()), modTime: info.ModTime().UnixNano(), size: info.Size(),
		})
		total += info.Size()
	}
	count := int64(len(items))
	if count <= CacheMaxFiles && total <= CacheMaxBytes {
		return nil
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].modTime != items[j].modTime {
			return items[i].modTime < items[j].modTime
		}
		if items[i].size != items[j].size {
			return items[i].size < items[j].size
		}
		return items[i].path < items[j].path
	})
	for _, entry := range items {
		if count <= CacheMaxFiles && total <= CacheMaxBytes {
			break
		}
		if entry.path == keep {
			continue
		}
		if err := os.Remove(entry.path); err != nil {
			continue
		}
		marker := strings.TrimSuffix(entry.path, filepath.Ext(entry.path)) + ".revision"
		_ = os.Remove(marker)
		count--
		total -= entry.size
	}
	return nil
}

// InvalidateDerivatives mirrors artwork.invalidate_derivatives: remove all
// cached entries sharing the base cache key (with or without -<version>/-width).
func InvalidateDerivatives(thumbDir, path string) error {
	base := CacheKey(path, 0, "", "")
	entries, err := os.ReadDir(thumbDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), base) {
			_ = os.Remove(filepath.Join(thumbDir, entry.Name()))
		}
	}
	return nil
}

func writeAtomicText(path, content string) error {
	folder := filepath.Dir(path)
	tmp := filepath.Join(folder, "."+filepath.Base(path)+"."+randomHexName()+".tmp")
	if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func randomHexName() string {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%016x", 0)
	}
	return hex.EncodeToString(buf)
}
