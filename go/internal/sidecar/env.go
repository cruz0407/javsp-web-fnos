// Package sidecar owns the frozen Go<->Python sidecar contract: subprocess
// spawn/IPC (plan §6, inventory §5/§18), manual-browser callbacks, channel
// health circuit breaker files, CookieCloud snapshot files, extension/AI hosts
// and the noVNC websocket proxy.
package sidecar

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"javsp-go/internal/contracts"
)

// Frozen sidecar environment names (plan §6.4 / inventory §5.2).
const (
	EnvPythonPath          = "PYTHONPATH"
	EnvDisabledBuiltIns    = "JAVSP_WEB_DISABLED_BUILT_INS"
	EnvSourceChoices       = "JAVSP_WEB_SOURCE_CHOICES"
	EnvBackfill            = "JAVSP_BACKFILL"
	EnvSkipSources         = "JAVSP_WEB_SKIP_SOURCES"
	EnvSkipReasons         = "JAVSP_WEB_SKIP_REASONS"
	EnvFlareSolverrURL     = "FLARESOLVERR_URL"
	EnvCFCookiePassthrough = "JAVSP_CF_COOKIE_PASSTHROUGH"
	EnvFfmpegHWAccel       = "JAVSP_FFMPEG_HWACCEL"
	HeaderBrowserToken     = "X-Javsp-Browser-Token"

	// Aliases for the frozen contracts env names used across this package.
	EnvManualBrowserURL = contracts.EnvManualBrowserURL
	EnvManualBrowserTok = contracts.EnvManualBrowserTok
	EnvDataDir          = contracts.EnvDataDir
	EnvProgress         = contracts.EnvProgress
	EnvCookieCloudFile  = contracts.EnvCookieCloudFile
	EnvSkipFile         = contracts.EnvSkipFile
	EnvCustomCrawlers   = contracts.EnvCustomCrawlers
	EnvDiagnosticLog    = contracts.EnvDiagnosticLog
)

// InternalMediaPath mirrors javsp_web.scrape_status.internal_media_path: any
// path component starting with .javsp-txn- or .javsp-backup- is transaction /
// recovery evidence and must never be scanned, synchronized or treated as
// media by Go.
func InternalMediaPath(path string) bool {
	if path == "" {
		return false
	}
	for _, part := range splitPathParts(path) {
		if strings.HasPrefix(part, ".javsp-txn-") || strings.HasPrefix(part, ".javsp-backup-") {
			return true
		}
	}
	return false
}

func splitPathParts(path string) []string {
	normalized := strings.ReplaceAll(path, "\\", "/")
	parts := strings.Split(normalized, "/")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

// TaskPaths locates the repository/data directories used when spawning the
// Python scraper. Layout matches javsp_web.storage: data under <root>/data,
// crawlers under <data>/crawlers, vendor scraper under <root>/vendor/JavSP.
type TaskPaths struct {
	RootDir     string // repository root (contains javsp_web/, vendor/)
	DataDir     string // JAVSP_WEB_DATA_DIR
	VendorDir   string // vendor/JavSP (cwd for `python -m javsp`)
	CrawlersDir string // data/crawlers (JAVSP_WEB_CUSTOM_CRAWLERS_DIR)
}

// DefaultTaskPaths derives the standard repository layout.
func DefaultTaskPaths(root string) TaskPaths {
	root = filepath.Clean(root)
	data := filepath.Join(root, "data")
	return TaskPaths{
		RootDir:     root,
		DataDir:     data,
		VendorDir:   filepath.Join(root, "vendor", "JavSP"),
		CrawlersDir: filepath.Join(data, "crawlers"),
	}
}

// PythonPath assembles PYTHONPATH in the exact frozen order:
// data/crawlers : vendor/JavSP : repository root : existing value.
func PythonPath(paths TaskPaths, existing string) string {
	parts := []string{
		filepath.Clean(paths.CrawlersDir),
		filepath.Clean(paths.VendorDir),
		filepath.Clean(paths.RootDir),
	}
	if existing != "" {
		parts = append(parts, existing)
	}
	return strings.Join(parts, string(os.PathListSeparator))
}

// SpawnEnv carries every frozen sidecar environment input for one task.
type SpawnEnv struct {
	Paths            TaskPaths
	DisabledBuiltIns []string
	SourceChoices    map[string]string
	Backfill         any
	SkipSources      []string
	SkipReasons      map[string]string
	SkipFile         string
	ManualURL        string
	ManualToken      string
	CookieCloudFile  string
	DiagnosticLog    string
	FlareSolverrURL  string
	CFPassthrough    string
	FfmpegHWAccel    string
	BaseEnv          []string // usually os.Environ()
}

// BuildEnv produces the complete environment slice (name=value) for the
// scraper process. Values override any inherited variable of the same name.
func BuildEnv(in SpawnEnv) []string {
	base := in.BaseEnv
	if base == nil {
		base = os.Environ()
	}
	env := make(map[string]string, len(base)+16)
	order := make([]string, 0, len(base)+16)
	set := func(k, v string) {
		if _, ok := env[k]; !ok {
			order = append(order, k)
		}
		env[k] = v
	}
	for _, entry := range base {
		if i := strings.IndexByte(entry, '='); i > 0 {
			set(entry[:i], entry[i+1:])
		}
	}
	set(EnvPythonPath, PythonPath(in.Paths, env[EnvPythonPath]))
	set(contracts.EnvDataDir, filepath.Clean(in.Paths.DataDir))
	disabled := append([]string(nil), in.DisabledBuiltIns...)
	sort.Strings(disabled)
	set(EnvDisabledBuiltIns, mustJSON(disabled))
	set(contracts.EnvCustomCrawlers, filepath.Clean(in.Paths.CrawlersDir))
	choices := in.SourceChoices
	if choices == nil {
		choices = map[string]string{}
	}
	set(EnvSourceChoices, mustJSON(choices))
	if in.Backfill != nil {
		set(EnvBackfill, mustJSON(in.Backfill))
	}
	set(contracts.EnvProgress, "1")
	skips := append([]string(nil), in.SkipSources...)
	if skips == nil {
		skips = []string{}
	}
	set(EnvSkipSources, mustJSON(skips))
	reasons := in.SkipReasons
	if reasons == nil {
		reasons = map[string]string{}
	}
	set(EnvSkipReasons, mustJSONNoEscape(reasons))
	if in.SkipFile != "" {
		set(contracts.EnvSkipFile, in.SkipFile)
	}
	if in.ManualURL != "" {
		set(contracts.EnvManualBrowserURL, in.ManualURL)
	}
	if in.ManualToken != "" {
		set(contracts.EnvManualBrowserTok, in.ManualToken)
	}
	if in.CookieCloudFile != "" {
		set(contracts.EnvCookieCloudFile, in.CookieCloudFile)
	}
	if in.DiagnosticLog != "" {
		set(contracts.EnvDiagnosticLog, in.DiagnosticLog)
	}
	if in.FlareSolverrURL != "" {
		set(EnvFlareSolverrURL, in.FlareSolverrURL)
	}
	if in.CFPassthrough != "" {
		set(EnvCFCookiePassthrough, in.CFPassthrough)
	}
	if in.FfmpegHWAccel != "" {
		set(EnvFfmpegHWAccel, in.FfmpegHWAccel)
	}
	out := make([]string, 0, len(order))
	for _, k := range order {
		out = append(out, k+"="+env[k])
	}
	return out
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "null"
	}
	return string(b)
}

func mustJSONNoEscape(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "null"
	}
	out := strings.ReplaceAll(string(b), `\u003c`, "<")
	out = strings.ReplaceAll(out, `\u003e`, ">")
	out = strings.ReplaceAll(out, `\u0026`, "&")
	return out
}
