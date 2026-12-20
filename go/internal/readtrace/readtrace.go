// Package readtrace is an opt-in diagnostic read accounting layer.
//
// Phase 2 of the half-Go memory work needs to separate where file reads come
// from (original stills, cached thumbnails, the image index, databases,
// previews/videos, ...). On a Windows dev host there is no cgroup v2 file
// accounting, so this package records *logical* read operations and bytes per
// path category for the Go process. It is never a substitute for cgroup file
// page accounting: read bytes count every read syscall (including page cache
// hits), while cgroup `file` counts resident page cache pages. The benchmark
// report keeps the two separate.
//
// When JAVSP_READ_TRACE is unset (the default) every helper behaves exactly
// like os.ReadFile / os.Open and no counters are touched, so production
// behaviour and hot-path overhead are unchanged.
package readtrace

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
)

// EnvVar enables the diagnostic accounting when set to "1" / "true" / "on".
const EnvVar = "JAVSP_READ_TRACE"

var enabled atomic.Bool

func init() {
	SetEnabledFromEnv(os.Getenv(EnvVar))
}

// SetEnabledFromEnv parses the env value (shared by init and tests).
func SetEnabledFromEnv(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "on", "yes":
		enabled.Store(true)
	default:
		enabled.Store(false)
	}
	return enabled.Load()
}

// Enabled reports whether accounting is on.
func Enabled() bool { return enabled.Load() }

// SetEnabled toggles accounting (tests / diagnostics).
func SetEnabled(value bool) { enabled.Store(value) }

// Counters is one category's read total.
type Counters struct {
	Ops   uint64 `json:"ops"`
	Bytes uint64 `json:"bytes"`
}

// Snapshot is the JSON body of GET /debug/readstats.
type Snapshot struct {
	Enabled    bool                `json:"enabled"`
	Total      Counters            `json:"total"`
	ByCategory map[string]Counters `json:"by_category"`
	ByExt      map[string]Counters `json:"by_ext"`
}

type totals struct {
	mu   sync.Mutex
	all  Counters
	cats map[string]*Counters
	exts map[string]*Counters
}

var counters = totals{cats: map[string]*Counters{}, exts: map[string]*Counters{}}

// Reset clears all counters (diagnostics / tests).
func Reset() {
	counters.mu.Lock()
	defer counters.mu.Unlock()
	counters.all = Counters{}
	counters.cats = map[string]*Counters{}
	counters.exts = map[string]*Counters{}
}

// TakeSnapshot returns a copy of the current counters.
func TakeSnapshot() Snapshot {
	counters.mu.Lock()
	defer counters.mu.Unlock()
	out := Snapshot{
		Enabled:    Enabled(),
		Total:      counters.all,
		ByCategory: make(map[string]Counters, len(counters.cats)),
		ByExt:      make(map[string]Counters, len(counters.exts)),
	}
	for name, c := range counters.cats {
		out.ByCategory[name] = *c
	}
	for name, c := range counters.exts {
		out.ByExt[name] = *c
	}
	return out
}

// Category classifies a path into the coarse buckets the phase-2 report uses.
// Path shapes are the server's own conventions (extrafanart/, thumbnails/,
// preview*.jpg, *.mp4, *.sqlite3, ...); unknown files fall into "other" or
// "image_other" so the residual stays visible instead of being misattributed.
func Category(path string) string {
	norm := strings.ToLower(filepath.ToSlash(path))
	base := filepath.Base(norm)
	ext := strings.ToLower(filepath.Ext(norm))
	switch ext {
	case ".ttf", ".otf", ".ttc":
		return "font"
	case ".mp4", ".mkv", ".avi", ".wmv", ".mov", ".ts", ".m2ts", ".flv", ".rmvb", ".webm", ".iso":
		return "video"
	}
	if strings.Contains(norm, "/thumbnails/") {
		if strings.HasSuffix(base, ".revision") {
			return "thumbnail_meta"
		}
		return "thumbnail_cache"
	}
	if strings.Contains(base, "still-decisions") {
		return "decision_cache"
	}
	if strings.Contains(norm, "/image-search") || strings.Contains(base, "image-search") {
		return "index_db"
	}
	switch ext {
	case ".db", ".sqlite", ".sqlite3", ".db-wal", ".db-shm", ".sqlite-wal", ".sqlite-shm",
		".sqlite3-wal", ".sqlite3-shm", ".db-journal", ".sqlite-journal":
		return "database"
	}
	if strings.HasSuffix(base, "-wal") || strings.HasSuffix(base, "-shm") {
		return "database"
	}
	isImage := ext == ".jpg" || ext == ".jpeg" || ext == ".png" || ext == ".webp" || ext == ".bmp" || ext == ".gif"
	if isImage {
		if strings.Contains(norm, "/extrafanart/") {
			return "original_still"
		}
		if strings.HasPrefix(base, "preview") {
			return "original_preview"
		}
		if strings.Contains(base, "poster") || strings.Contains(base, "cover") {
			return "original_poster"
		}
		if strings.Contains(base, "fanart") || strings.Contains(base, "backdrop") {
			return "original_fanart"
		}
		if strings.Contains(norm, "/task-covers/") {
			return "original_poster"
		}
		return "image_other"
	}
	switch ext {
	case ".js", ".css", ".html", ".map", ".ico", ".svg":
		return "static"
	case ".json", ".yml", ".yaml", ".toml", ".ini", ".txt", ".md", ".nfo", ".log":
		return "data_state"
	}
	return "other"
}

func extKey(path string) string {
	ext := strings.ToLower(filepath.Ext(path))
	if ext == "" {
		return "(none)"
	}
	return ext
}

func record(path string, n int64) {
	if !Enabled() {
		return
	}
	if n < 0 {
		n = 0
	}
	cat := Category(path)
	ext := extKey(path)
	counters.mu.Lock()
	counters.all.Ops++
	counters.all.Bytes += uint64(n)
	c := counters.cats[cat]
	if c == nil {
		c = &Counters{}
		counters.cats[cat] = c
	}
	c.Ops++
	c.Bytes += uint64(n)
	e := counters.exts[ext]
	if e == nil {
		e = &Counters{}
		counters.exts[ext] = e
	}
	e.Ops++
	e.Bytes += uint64(n)
	counters.mu.Unlock()
}

// ReadFile is os.ReadFile with diagnostic accounting.
func ReadFile(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err == nil {
		record(path, int64(len(data)))
	} else {
		record(path, 0)
	}
	return data, err
}

// countingFile wraps an open file and records the bytes actually read when it
// is closed (streaming readers such as the JPEG header probe or the image
// index's bounded read).
type countingFile struct {
	f    *os.File
	path string
	read int64
	once sync.Once
}

func (c *countingFile) Read(p []byte) (int, error) {
	n, err := c.f.Read(p)
	c.read += int64(n)
	return n, err
}

func (c *countingFile) Close() error {
	err := c.f.Close()
	c.once.Do(func() { record(c.path, c.read) })
	return err
}

// Open is os.Open with diagnostic accounting (bytes counted on Close).
// The returned value is an io.ReadCloser, so callers that need *os.File
// methods (Seek/Stat) must keep using os.Open directly.
func Open(path string) (io.ReadCloser, error) {
	f, err := os.Open(path)
	if err != nil {
		record(path, 0)
		return nil, err
	}
	return &countingFile{f: f, path: path}, nil
}
