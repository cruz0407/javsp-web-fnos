// Package fnos is the Go port of javsp_web/fnos_bridge: the fnOS trim.media
// bridge (direct SQLite writes with first-write backup, per-film
// transactions), the incremental sync state (fnos_sync_state.db), mount
// retention semantics, artwork versioning, WebP force refresh, and the 400px
// display-thumbnail audit.
package fnos

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// DefaultMediaExts is the default extension list (config.DEFAULT_MEDIA_EXTS).
var DefaultMediaExts = []string{
	".3gp", ".avi", ".f4v", ".flv", ".iso", ".m2ts", ".m4v", ".mkv", ".mov",
	".mp4", ".mpeg", ".rm", ".rmvb", ".ts", ".vob", ".webm", ".wmv", ".strm", ".mpg",
}

// SettingsFileName is the persisted settings file under DATA_DIR.
const SettingsFileName = "fnos_bridge.json"

// DataDir is the resolved data directory. Python keeps it in storage.DATA_DIR
// (env JAVSP_WEB_DATA_DIR, default "data"); tests and the coordinator override
// this variable (or call SetDataDir).
var DataDir = defaultDataDir()

// VendorDir mirrors storage.VENDOR_DIR for data/actress_alias.json.
var VendorDir = defaultVendorDir()

func defaultDataDir() string {
	if v := os.Getenv("JAVSP_WEB_DATA_DIR"); v != "" {
		return v
	}
	return "data"
}

func defaultVendorDir() string {
	if v := os.Getenv("JAVSP_VENDOR_DIR"); v != "" {
		return v
	}
	return filepath.Join("vendor", "JavSP")
}

// SetDataDir changes the package data directory (used by tests and wiring).
func SetDataDir(path string) { DataDir = path }

// BridgeSettings mirrors fnos_bridge/config.py BridgeSettings.
type BridgeSettings struct {
	Enabled             bool              `json:"enabled"`
	AutoSyncAfterScrape bool              `json:"auto_sync_after_scrape"`
	PlotBackfillEnabled bool              `json:"plot_backfill_enabled"`
	MediaDirs           []string          `json:"media_dirs"`
	PathMap             map[string]string `json:"path_map"`
	TrimDB              string            `json:"trim_db"`
	TrimImgDir          string            `json:"trim_img_dir"`
	Cron                string            `json:"cron"`
	ScheduleMode        string            `json:"schedule_mode"`
	Overwrite           bool              `json:"overwrite"`
	BackupDB            bool              `json:"backup_db"`
	DownloadActorImages bool              `json:"download_actor_images"`
	SyncArtwork         bool              `json:"sync_artwork"`
	SyncSubtitles       bool              `json:"sync_subtitles"`
	Proxy               string            `json:"proxy"`
	HTTPTimeout         int               `json:"http_timeout"`
	MaxImgBytes         int64             `json:"max_img_bytes"`
	MediaExts           []string          `json:"media_exts"`
}

func envBool(name string, def bool) bool {
	value, ok := os.LookupEnv(name)
	if !ok || value == "" {
		return def
	}
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes", "on", "y":
		return true
	}
	return false
}

func envList(name string, def []string, sep string) []string {
	value := os.Getenv(name)
	if value == "" {
		return append([]string(nil), def...)
	}
	parts := strings.Split(value, sep)
	out := make([]string, 0, len(parts))
	for _, item := range parts {
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func parsePathMap(value string) map[string]string {
	mapping := map[string]string{}
	for _, pair := range strings.Split(value, ",") {
		pair = strings.TrimSpace(pair)
		eq := strings.Index(pair, "=")
		if pair == "" || eq < 0 {
			continue
		}
		container := strings.TrimRight(strings.TrimSpace(pair[:eq]), "/")
		host := strings.TrimRight(strings.TrimSpace(pair[eq+1:]), "/")
		if container != "" && host != "" {
			mapping[container] = host
		}
	}
	return mapping
}

func envInt(name string, def int) int {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return def
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return def
	}
	return parsed
}

func envInt64(name string, def int64) int64 {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return def
	}
	parsed, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return def
	}
	return parsed
}

// DefaultSettings mirrors BridgeSettings.defaults(): environment variables
// supply the defaults, UI edits persist to data/fnos_bridge.json.
func DefaultSettings() BridgeSettings {
	exts := envList("JAVSP_FNOS_MEDIA_EXTS", DefaultMediaExts, ":")
	lowered := make([]string, 0, len(exts))
	for _, item := range exts {
		lowered = append(lowered, strings.ToLower(item))
	}
	return BridgeSettings{
		Enabled:             envBool("JAVSP_FNOS_BRIDGE_ENABLED", true),
		AutoSyncAfterScrape: envBool("JAVSP_FNOS_AUTO_SYNC_AFTER_SCRAPE", true),
		PlotBackfillEnabled: envBool("JAVSP_FNOS_PLOT_BACKFILL", true),
		MediaDirs:           envList("JAVSP_FNOS_MEDIA_DIRS", []string{"/video"}, ":"),
		PathMap:             parsePathMap(defaultEnv("JAVSP_FNOS_PATH_MAP", "/video=/vol1/1000/飞牛影视")),
		TrimDB:              defaultEnv("JAVSP_FNOS_TRIM_DB", "/trim/db/trimmedia.db"),
		TrimImgDir:          defaultEnv("JAVSP_FNOS_TRIM_IMG_DIR", "/trim/img"),
		Cron:                defaultEnv("JAVSP_FNOS_CRON", "5 2 * * *"),
		ScheduleMode:        strings.ToLower(strings.TrimSpace(defaultEnv("JAVSP_FNOS_SCHEDULE_MODE", "incremental"))),
		Overwrite:           envBool("JAVSP_FNOS_OVERWRITE", true),
		BackupDB:            envBool("JAVSP_FNOS_BACKUP_DB", true),
		DownloadActorImages: envBool("JAVSP_FNOS_DOWNLOAD_ACTOR_IMAGES", true),
		SyncArtwork:         envBool("JAVSP_FNOS_SYNC_ARTWORK", true),
		Proxy:               os.Getenv("JAVSP_FNOS_PROXY"),
		HTTPTimeout:         envInt("JAVSP_FNOS_HTTP_TIMEOUT", 25),
		MaxImgBytes:         envInt64("JAVSP_FNOS_MAX_IMG_BYTES", 8*1024*1024),
		MediaExts:           lowered,
	}
}

func defaultEnv(name, def string) string {
	if v, ok := os.LookupEnv(name); ok {
		return v
	}
	return def
}

// ToHostPath translates by longest whole path prefix, preserving the case of
// fnOS paths (config.to_host_path).
func ToHostPath(path string, pathMap map[string]string) string {
	normalized := strings.ReplaceAll(path, "\\", "/")
	type pair struct{ container, host string }
	mappings := make([]pair, 0, len(pathMap))
	for key, value := range pathMap {
		mappings = append(mappings, pair{
			container: strings.TrimRight(strings.ReplaceAll(key, "\\", "/"), "/"),
			host:      strings.TrimRight(value, "/"),
		})
	}
	sort.SliceStable(mappings, func(i, j int) bool {
		return len(mappings[i].container) > len(mappings[j].container)
	})
	for _, m := range mappings {
		if normalized == m.container || strings.HasPrefix(normalized, m.container+"/") {
			return m.host + normalized[len(m.container):]
		}
	}
	return path
}

// Merged applies a UI payload to the current settings (BridgeSettings.merged).
// Values arrive as generic JSON (map[string]any).
func (s BridgeSettings) Merged(payload map[string]any) (BridgeSettings, error) {
	if payload == nil {
		return s, nil
	}
	data := s.clone()
	for key, raw := range payload {
		switch key {
		case "media_dirs":
			data.MediaDirs = toStringList(raw, ":")
		case "media_exts":
			if text, ok := raw.(string); ok {
				text = strings.ReplaceAll(text, ",", ":")
				raw = text
			}
			items := toStringList(raw, ":")
			for i := range items {
				items[i] = strings.ToLower(items[i])
			}
			data.MediaExts = items
		case "path_map":
			switch value := raw.(type) {
			case string:
				data.PathMap = parsePathMap(value)
			case map[string]any:
				mapping := map[string]string{}
				for k, v := range value {
					ks := strings.TrimRight(strings.TrimSpace(k), "/")
					vs := strings.TrimRight(strings.TrimSpace(fmt.Sprint(v)), "/")
					if ks != "" && vs != "" {
						mapping[ks] = vs
					}
				}
				data.PathMap = mapping
			case map[string]string:
				mapping := map[string]string{}
				for k, v := range value {
					ks := strings.TrimRight(strings.TrimSpace(k), "/")
					vs := strings.TrimRight(strings.TrimSpace(v), "/")
					if ks != "" && vs != "" {
						mapping[ks] = vs
					}
				}
				data.PathMap = mapping
			}
		case "overwrite", "backup_db", "download_actor_images", "sync_artwork",
			"sync_subtitles", "enabled", "auto_sync_after_scrape", "plot_backfill_enabled":
			value := asBool(raw)
			switch key {
			case "overwrite":
				data.Overwrite = value
			case "backup_db":
				data.BackupDB = value
			case "download_actor_images":
				data.DownloadActorImages = value
			case "sync_artwork":
				data.SyncArtwork = value
			case "sync_subtitles":
				data.SyncSubtitles = value
			case "enabled":
				data.Enabled = value
			case "auto_sync_after_scrape":
				data.AutoSyncAfterScrape = value
			case "plot_backfill_enabled":
				data.PlotBackfillEnabled = value
			}
		case "schedule_mode":
			data.ScheduleMode = strings.ToLower(strings.TrimSpace(fmt.Sprint(raw)))
		case "http_timeout":
			n, err := asInt(raw)
			if err != nil {
				return s, err
			}
			data.HTTPTimeout = n
		case "max_img_bytes":
			n, err := asInt(raw)
			if err != nil {
				return s, err
			}
			data.MaxImgBytes = int64(n)
		default:
			text := strings.TrimSpace(fmt.Sprint(raw))
			switch key {
			case "cron":
				data.Cron = text
			case "trim_db":
				data.TrimDB = text
			case "trim_img_dir":
				data.TrimImgDir = text
			case "proxy":
				data.Proxy = text
			}
		}
	}
	return data, nil
}

func (s BridgeSettings) clone() BridgeSettings {
	out := s
	out.MediaDirs = append([]string(nil), s.MediaDirs...)
	out.MediaExts = append([]string(nil), s.MediaExts...)
	out.PathMap = map[string]string{}
	for k, v := range s.PathMap {
		out.PathMap[k] = v
	}
	return out
}

func toStringList(raw any, sep string) []string {
	items := []string{}
	switch value := raw.(type) {
	case string:
		for _, part := range strings.Split(value, sep) {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				items = append(items, trimmed)
			}
		}
	case []string:
		for _, part := range value {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				items = append(items, trimmed)
			}
		}
	case []any:
		for _, part := range value {
			if trimmed := strings.TrimSpace(fmt.Sprint(part)); trimmed != "" {
				items = append(items, trimmed)
			}
		}
	}
	return items
}

func asBool(raw any) bool {
	switch value := raw.(type) {
	case bool:
		return value
	case string:
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "1", "true", "yes", "on", "y":
			return true
		}
		return false
	default:
		return asBool(fmt.Sprint(raw))
	}
}

func asInt(raw any) (int, error) {
	switch value := raw.(type) {
	case int:
		return value, nil
	case int64:
		return int(value), nil
	case float64:
		return int(value), nil
	case json.Number:
		n, err := value.Int64()
		return int(n), err
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil {
			return 0, fmt.Errorf("设置格式不正确：%v", err)
		}
		return n, nil
	default:
		return 0, fmt.Errorf("设置格式不正确：%v", raw)
	}
}

// Validate mirrors BridgeSettings.validate, including the Chinese messages.
func (s BridgeSettings) Validate() []string {
	problems := []string{}
	if len(s.MediaDirs) == 0 {
		problems = append(problems, "媒体目录不能为空")
	}
	if !CronValid(s.Cron) {
		problems = append(problems, "cron 表达式无效（需要 5 段，例如 5 2 * * *）")
	}
	if s.ScheduleMode != "incremental" && s.ScheduleMode != "full" {
		problems = append(problems, "定时同步范围只能是增量或全库")
	}
	if s.TrimDB == "" {
		problems = append(problems, "飞牛影视数据库路径不能为空")
	}
	if s.TrimImgDir == "" {
		problems = append(problems, "飞牛影视图片目录不能为空")
	}
	if s.HTTPTimeout < 1 || s.HTTPTimeout > 600 {
		problems = append(problems, "下载超时需在 1~600 秒之间")
	}
	if s.MaxImgBytes < 65536 {
		problems = append(problems, "单张图片大小上限太小（至少 64KB）")
	}
	if s.Proxy != "" && !strings.Contains(s.Proxy, "://") {
		problems = append(problems, "代理地址需要带协议，例如 http://192.168.1.2:7890")
	}
	return problems
}

// SettingsPath is DATA_DIR/fnos_bridge.json.
func SettingsPath() string { return filepath.Join(DataDir, SettingsFileName) }

// LoadSettings reads persisted settings, falling back to defaults on any
// read/decode problem (load_settings).
func LoadSettings() BridgeSettings {
	defaults := DefaultSettings()
	data, err := os.ReadFile(SettingsPath())
	if err != nil {
		return defaults
	}
	payload := map[string]any{}
	if err := json.Unmarshal(data, &payload); err != nil {
		return defaults
	}
	merged, err := defaults.Merged(payload)
	if err != nil {
		return defaults
	}
	return merged
}

// SaveSettings writes settings atomically with mode 0600 (save_settings:
// mkstemp + chmod 0600 + os.replace).
func SaveSettings(s BridgeSettings) error {
	path := SettingsPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	payload, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic0600(path, payload)
}

// writeFileAtomic0600 mirrors tempfile.mkstemp + chmod 0600 + os.replace.
func writeFileAtomic0600(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".fnos-tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(name)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Chmod(name, 0o600); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

// nowSeconds mirrors time.time().
func nowSeconds() float64 { return float64(time.Now().UnixNano()) / 1e9 }

// nowMillis mirrors int(time.time() * 1000).
func nowMillis() int64 { return time.Now().UnixNano() / int64(time.Millisecond) }
