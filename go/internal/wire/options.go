// Package wire assembles the Go web/orchestration layer (plan §4): it adapts
// A2 (tasks/storage/scheduler), A3 (fnos/imaging) and A4 (sidecar/discovery)
// exported APIs onto A1's httpsrv.Deps interfaces and registers the routes
// those workstreams implement in front of the 501 stubs. main.go only calls
// wire.New + App.Start/Close; nothing in A1..A4 is modified for wiring.
package wire

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/fnos"
	"javsp-go/internal/httpsrv"
	"javsp-go/internal/sidecar"
	"javsp-go/internal/tasks"
)

// Options carries process-level configuration for the assembled app. Zero
// values fall back to the same defaults/env names the Python implementation
// and the workstream packages use.
type Options struct {
	// DataDir is javsp_web's DATA_DIR (JAVSP_WEB_DATA_DIR, default "data").
	DataDir string
	// WebDir is the static frontend root (default "javsp_web/web").
	WebDir string
	// VendorDir is the vendored JavSP checkout (default "vendor/JavSP").
	VendorDir string
	// NoVncDir is the noVNC static directory (default "/usr/share/novnc").
	NoVncDir string
	// Version / ReleaseLabel feed /health and /api/public-info.
	Version      string
	ReleaseLabel string
	// Deployment overrides runtime.deployment ("" => httpsrv default:
	// "docker" when containerized, else "exe" — the compiled-binary analogue
	// of Python's IS_FROZEN "exe"; Python run from source reports "python").
	Deployment string
	// PythonPath overrides the sidecar interpreter (JAVSP_PYTHON).
	PythonPath string
	// Workers caps the task worker pool (0 => JAVSP_WEB_TASK_WORKERS).
	Workers int
	// DisableScheduler keeps background ticks off (tests).
	DisableScheduler bool
	// DisableManager keeps the worker pool from starting (tests).
	DisableManager bool
	// ProviderEngine overrides JAVSP_PROVIDER_ENGINE (python|go|shadow;
	// empty resolves the env, default python).
	ProviderEngine string
	// ProviderExecutable overrides the self-exec sidecar binary used by the
	// go/shadow engines (tests / bundled sidecars; empty = os.Executable()).
	ProviderExecutable string
}

// resolve fills zero values from the environment / defaults.
func (o *Options) resolve() error {
	if strings.TrimSpace(o.DataDir) == "" {
		if value := strings.TrimSpace(os.Getenv("JAVSP_WEB_DATA_DIR")); value != "" {
			o.DataDir = value
		} else {
			o.DataDir = "data"
		}
	}
	abs, err := filepath.Abs(o.DataDir)
	if err != nil {
		return err
	}
	o.DataDir = abs
	if strings.TrimSpace(o.WebDir) == "" {
		if value := strings.TrimSpace(os.Getenv("JAVSP_WEB_DIR")); value != "" {
			o.WebDir = value
		} else {
			o.WebDir = filepath.Join("javsp_web", "web")
		}
	}
	if strings.TrimSpace(o.VendorDir) == "" {
		if value := strings.TrimSpace(os.Getenv("JAVSP_VENDOR_DIR")); value != "" {
			o.VendorDir = value
		} else {
			o.VendorDir = filepath.Join("vendor", "JavSP")
		}
	}
	if strings.TrimSpace(o.NoVncDir) == "" {
		if value := strings.TrimSpace(os.Getenv("JAVSP_NOVNC_DIR")); value != "" {
			o.NoVncDir = value
		} else {
			o.NoVncDir = "/usr/share/novnc"
		}
	}
	if o.Version == "" {
		o.Version = httpsrv.DefaultVersion
	}
	return nil
}

// dataFile returns a path inside the data directory.
func (o Options) dataFile(name string) string { return filepath.Join(o.DataDir, name) }

// frozen data/ file names read or written by the wiring layer (inventory §10).
const (
	fileTasksDB         = "tasks.db"
	fileCollectionRules = "collection-rules.json"
	filePathMappings    = "path-mappings.json"
	fileRankingsCache   = "rankings-cache.json"
	fileSubscriptions   = "subscriptions.json"
	fileMediaServers    = "media-servers.json"
	fileFnosBridge      = "fnos_bridge.json"
	fileCookieCloud     = "cookiecloud.json"
	fileChannelHealth   = "channel-health.json"
	fileChannelSkip     = "channel-health-skip.json"
	fileAISettings      = "ai-settings.json"
	fileUsers           = "users.json"
	fileConfig          = "config.yml"
)

// orderedMetrics re-creates task_store._metrics' key order (the SELECT order in
// Python, which decides the overview payload bytes) from the unordered map the
// tasks package returns.
var orderedMetricKeys = []string{
	"total", "running", "executing", "queued", "failed", "cancelled", "succeeded", "latest_status",
}

func orderedMetrics(metrics map[string]any) *httpsrv.OrderedMap {
	out := httpsrv.NewOrderedMap()
	for _, key := range orderedMetricKeys {
		if value, ok := metrics[key]; ok {
			out.Set(key, orderedValue(value))
		}
	}
	for _, key := range sortedKeys(metrics) {
		if !containsString(orderedMetricKeys, key) {
			out.Set(key, orderedValue(metrics[key]))
		}
	}
	return out
}

// orderedValue deep-converts decoded Go maps/slices into the ordered types the
// httpsrv pipeline expects. Go maps keep sorted key order (map iteration order
// is unrecoverable); payloads that must byte-match Python are re-parsed from
// their stored JSON text instead (see orderedJSON).
func orderedValue(v any) any { return pyjson.ConvertToOrdered(v) }

// pathMappings reads data/path-mappings.json like storage.list_path_mappings.
func (o Options) pathMappings() []httpsrv.PathMapping {
	raw, err := os.ReadFile(o.dataFile(filePathMappings))
	if err != nil {
		return nil
	}
	parsed, err := pyjson.ParseJSON(raw)
	if err != nil {
		return nil
	}
	var entries []any
	switch t := parsed.(type) {
	case *pyjson.OrderedMap:
		if v, ok := t.Get("mappings"); ok {
			if list, ok := v.([]any); ok {
				entries = list
			}
		}
	case []any:
		entries = t
	}
	out := make([]httpsrv.PathMapping, 0, len(entries))
	for _, entry := range entries {
		obj, ok := entry.(*pyjson.OrderedMap)
		if !ok {
			continue
		}
		source := strings.TrimSpace(obj.String("source_path"))
		target := strings.TrimSpace(obj.String("target_path"))
		if source == "" || target == "" {
			continue
		}
		out = append(out, httpsrv.PathMapping{SourcePath: source, TargetPath: target})
	}
	return out
}

// collectionRules reads data/collection-rules.json (collection.load_rules);
// missing or invalid files fall back to the upstream defaults.
func (o Options) collectionRules() httpsrv.CollectionRules {
	defaults := httpsrv.DefaultCollectionRules()
	raw, err := os.ReadFile(o.dataFile(fileCollectionRules))
	if err != nil {
		return defaults
	}
	parsed, err := pyjson.ParseJSON(raw)
	if err != nil {
		return defaults
	}
	obj, ok := parsed.(*pyjson.OrderedMap)
	if !ok {
		return defaults
	}
	rules, err := httpsrv.ParseCollectionRules(obj, defaults)
	if err != nil {
		return defaults
	}
	return rules
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sortStrings(keys)
	return keys
}

func sortStrings(values []string) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}

func containsString(values []string, target string) bool {
	for _, v := range values {
		if v == target {
			return true
		}
	}
	return false
}

// mediaRoots returns the fnos bridge settings media_dirs list used by the
// overview availability pass. fnos.LoadSettings re-reads data/fnos_bridge.json
// (a small JSON file) and merges the env defaults, so a settings edit applies
// on the next request without a restart.
func (a *App) mediaRoots() []string {
	settings := fnos.LoadSettings()
	if len(settings.MediaDirs) == 0 {
		return nil
	}
	out := make([]string, 0, len(settings.MediaDirs))
	out = append(out, settings.MediaDirs...)
	return out
}

// activeSources is the channel-health active source list. Python
// (source_health._active_sources) unions every crawler.selection entry from
// data/config.yml and the presets, falling back to the vendor base config; the
// YAML subset parser is A4's (sidecar.ParseYAML).
func (a *App) activeSources() []string {
	if cached, ok := a.cachedActive(); ok {
		return cached
	}
	names := map[string]bool{}
	configs := []any{}
	if content, err := a.Config.ReadConfig(); err == nil && strings.TrimSpace(content) != "" {
		if parsed, err := sidecar.ParseYAML(content); err == nil {
			configs = append(configs, parsed)
		}
	}
	if presets, err := a.Data.ReadJSON(tasks.FilePresets); err == nil {
		if list, ok := presets.([]any); ok {
			for _, entry := range list {
				preset, ok := entry.(map[string]any)
				if !ok {
					continue
				}
				if mode, _ := preset["mode"].(string); mode == "yaml" {
					content, _ := preset["content"].(string)
					if strings.TrimSpace(content) == "" {
						continue
					}
					if parsed, err := sidecar.ParseYAML(content); err == nil {
						configs = append(configs, parsed)
					}
					continue
				}
				if form, ok := preset["form"].(map[string]any); ok {
					configs = append(configs, form)
				}
			}
		}
	}
	for _, config := range configs {
		for _, name := range crawlerSelectionNames(config) {
			names[name] = true
		}
	}
	// No crawler.selection in the stored config/presets: Python falls back to
	// config_validation.load_base_config(), i.e. the vendored base config.
	if len(names) == 0 {
		if data, err := os.ReadFile(filepath.Join(a.Options.VendorDir, "config.yml")); err == nil {
			if parsed, err := sidecar.ParseYAML(string(data)); err == nil {
				for _, name := range crawlerSelectionNames(parsed) {
					names[name] = true
				}
			}
		}
	}
	out := make([]string, 0, len(names))
	for name := range names {
		out = append(out, name)
	}
	sortStrings(out)
	if len(out) == 0 {
		out = append(out, defaultHealthSources...)
	}
	a.activeMu.Lock()
	a.activeCache = out
	a.activeCacheAt = time.Now()
	a.activeMu.Unlock()
	return out
}

// crawlerSelectionNames extracts crawler.selection values from a config tree
// (either sidecar.OrderedMap from the YAML parser or a plain JSON map).
func crawlerSelectionNames(config any) []string {
	root := configMap(config)
	crawler := configMap(root["crawler"])
	selection := configMap(crawler["selection"])
	out := []string{}
	for _, values := range selection {
		list, ok := values.([]any)
		if !ok {
			continue
		}
		for _, item := range list {
			name := strings.TrimSpace(fmt.Sprint(item))
			if name == "" || name == "<nil>" {
				continue
			}
			out = append(out, name)
		}
	}
	return out
}

// configMap views sidecar.OrderedMap / map[string]any as a Go map.
func configMap(value any) map[string]any {
	switch typed := value.(type) {
	case map[string]any:
		return typed
	case *sidecar.OrderedMap:
		if typed == nil {
			return nil
		}
		return typed.ToMap()
	case *pyjson.OrderedMap:
		if typed == nil {
			return nil
		}
		out := make(map[string]any, typed.Len())
		for _, key := range typed.Keys() {
			value, _ := typed.Get(key)
			out[key] = value
		}
		return out
	}
	return nil
}

// cachedActive returns the 5s cache Python keeps for the active source set.
func (a *App) cachedActive() ([]string, bool) {
	a.activeMu.Lock()
	defer a.activeMu.Unlock()
	if a.activeCache != nil && time.Since(a.activeCacheAt) < 5*time.Second {
		return a.activeCache, true
	}
	return nil, false
}

// defaultHealthSources is the last-resort source list when neither config.yml
// nor the vendor base config yields a crawler selection (the built-in crawlers
// shipped by vendor/JavSP/javsp/web).
var defaultHealthSources = []string{
	"javbus", "javdb", "jav321", "fc2", "mgstage", "javlibrary",
	"avsox", "javpan", "sakuramedia", "ai",
}
