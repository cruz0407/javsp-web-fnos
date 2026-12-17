package crawlkit

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"javsp-go/internal/sidecar"
)

// SelectionGroup preserves crawler.selection group order (config.yml is ordered).
type SelectionGroup struct {
	Group string
	Names []string
}

// NetworkSettings is the typed config.network view used by crawlkit/provider.
type NetworkSettings struct {
	ProxyServer          string
	Retry                int
	Timeout              time.Duration
	ProxyFree            map[string]string
	FlaresolverrEnabled  bool
	FlaresolverrURL      string
	FlaresolverrTimeout  int
	FlaresolverrProxy    string
	ManualBrowserEnabled bool
	ManualBrowserTimeout int
}

// CrawlerSettings is the typed config.crawler view.
type CrawlerSettings struct {
	AIEnabled               bool
	AIFallbackOnly          bool
	Selection               []SelectionGroup
	SelectionMap            map[string][]string
	RequiredKeys            []string
	Hardworking             bool
	RespectSiteAvid         bool
	FC2FanLocalPath         string
	SleepAfterScraping      time.Duration
	UseJavDBCover           string
	NormalizeActressName    bool
	RemoveTrailingActorName bool
}

// ConfigView holds the parsed config.yml mapping plus typed sections.
type ConfigView struct {
	Raw     *sidecar.OrderedMap
	Network NetworkSettings
	Crawler CrawlerSettings
}

// KnownConfigKeys enumerates config.yml / Python config model leaf keys. Special
// dynamic maps (selection.<group>, proxy_free.<site>, engine variants) are
// covered by ConfigKeyCovered.
var KnownConfigKeys = map[string]bool{
	"scanner": true, "scanner.ignored_id_pattern": true, "scanner.input_directory": true,
	"scanner.filename_extensions": true, "scanner.ignored_folder_name_pattern": true,
	"scanner.minimum_size": true, "scanner.strm_ignore_minimum_size": true,
	"scanner.only_match_media_types": true, "scanner.skip_nfo_dir": true,
	"scanner.manual": true, "scanner.media_types": true,
	"scanner.media_types.id": true, "scanner.media_types.name": true,
	"scanner.media_types.priority": true, "scanner.media_types.detector": true,
	"scanner.media_types.identifier_kind": true, "scanner.media_types.pattern": true,
	"scanner.media_types.avid_format": true, "scanner.media_types.fallback": true,

	"network": true, "network.proxy_server": true, "network.proxy_free": true,
	"network.retry": true, "network.timeout": true,
	"network.flaresolverr_enabled": true, "network.flaresolverr_url": true,
	"network.flaresolverr_timeout": true, "network.flaresolverr_proxy": true,
	"network.manual_browser_enabled": true, "network.manual_browser_timeout": true,

	"crawler": true, "crawler.ai_enabled": true, "crawler.ai_fallback_only": true,
	"crawler.selection": true, "crawler.required_keys": true, "crawler.hardworking": true,
	"crawler.respect_site_avid": true, "crawler.fc2fan_local_path": true,
	"crawler.sleep_after_scraping": true, "crawler.use_javdb_cover": true,
	"crawler.normalize_actress_name": true,

	"summarizer": true, "summarizer.default": true, "summarizer.default.title": true,
	"summarizer.default.actress": true, "summarizer.default.series": true,
	"summarizer.default.director": true, "summarizer.default.producer": true,
	"summarizer.default.publisher": true, "summarizer.censor_options_representation": true,
	"summarizer.title": true, "summarizer.title.remove_trailing_actor_name": true,
	"summarizer.move_files": true, "summarizer.existing_file_policy": true,
	"summarizer.path": true, "summarizer.path.output_folder_pattern": true,
	"summarizer.path.basename_pattern": true, "summarizer.path.length_maximum": true,
	"summarizer.path.length_by_byte": true, "summarizer.path.max_actress_count": true,
	"summarizer.path.hard_link": true, "summarizer.nfo": true,
	"summarizer.nfo.basename_pattern": true, "summarizer.nfo.title_pattern": true,
	"summarizer.nfo.custom_genres_fields": true, "summarizer.nfo.custom_tags_fields": true,
	"summarizer.cover": true, "summarizer.cover.basename_pattern": true,
	"summarizer.cover.highres": true, "summarizer.cover.google_search_fallback": true,
	"summarizer.cover.sakura_fallback": true, "summarizer.cover.add_label": true,
	"summarizer.cover.crop": true, "summarizer.cover.crop.engine": true,
	"summarizer.cover.crop.on_id_pattern": true, "summarizer.fanart": true,
	"summarizer.fanart.basename_pattern": true, "summarizer.extra_fanarts": true,
	"summarizer.extra_fanarts.enabled": true, "summarizer.extra_fanarts.scrap_interval": true,
	"summarizer.fc2_stills": true, "summarizer.fc2_stills.enabled": true,
	"summarizer.fc2_stills.count": true, "summarizer.download_subtitles": true,

	"translator": true, "translator.ai_enabled": true, "translator.engine": true,
	"translator.engine.name": true, "translator.engine.app_id": true,
	"translator.engine.api_key": true, "translator.engine.url": true,
	"translator.engine.model": true, "translator.translation_engines": true,
	"translator.translation_engines.name": true, "translator.translation_engines.app_id": true,
	"translator.translation_engines.api_key": true, "translator.translation_engines.url": true,
	"translator.translation_engines.model": true, "translator.fields": true,
	"translator.fields.title": true, "translator.fields.plot": true,

	"copywriting": true, "copywriting.fetch": true, "copywriting.translate": true,
	"copywriting.copy_crawlers": true,

	"other": true, "other.interactive": true, "other.check_update": true,
	"other.auto_update": true,
}

// ConfigKeyCovered reports whether a dotted leaf key is part of the Go config
// contract. Dynamic map keys (selection groups, proxy_free sites, engine
// variants) are accepted under their parent.
func ConfigKeyCovered(path string) bool {
	if KnownConfigKeys[path] {
		return true
	}
	switch {
	case strings.HasPrefix(path, "crawler.selection."):
		return strings.Count(path, ".") == 2
	case strings.HasPrefix(path, "network.proxy_free."):
		return strings.Count(path, ".") == 2
	case strings.HasPrefix(path, "translator.translation_engines."):
		return strings.Count(path, ".") == 2
	case strings.HasPrefix(path, "translator.engine."):
		return strings.Count(path, ".") == 2
	}
	return false
}

// WalkConfigKeys visits every dotted key path in a parsed YAML mapping/sequence
// (sequence indices are flattened away so media_types.id is stable).
func WalkConfigKeys(value any, prefix string, visit func(path string)) {
	switch node := value.(type) {
	case *sidecar.OrderedMap:
		for _, key := range node.Keys {
			path := key
			if prefix != "" {
				path = prefix + "." + key
			}
			visit(path)
			WalkConfigKeys(node.Values[key], path, visit)
		}
	case map[string]any:
		for key, child := range node {
			path := key
			if prefix != "" {
				path = prefix + "." + key
			}
			visit(path)
			WalkConfigKeys(child, path, visit)
		}
	case []any:
		for _, item := range node {
			WalkConfigKeys(item, prefix, visit)
		}
	}
}

// ParseISO8601Duration parses the pydantic Duration forms used in config.yml
// (PT10S, PT1.5S, PT1M30S, PT1H).
var isoDurationRE = regexp.MustCompile(`^P(?:(\d+(?:\.\d+)?)D)?(?:T(?:(\d+(?:\.\d+)?)H)?(?:(\d+(?:\.\d+)?)M)?(?:(\d+(?:\.\d+)?)S)?)?$`)

func ParseISO8601Duration(value string) (time.Duration, error) {
	value = strings.TrimSpace(value)
	match := isoDurationRE.FindStringSubmatch(value)
	if match == nil || value == "P" || value == "PT" {
		return 0, fmt.Errorf("invalid ISO-8601 duration: %q", value)
	}
	var seconds float64
	units := []float64{86400, 3600, 60, 1}
	for i := 1; i <= 4; i++ {
		if match[i] == "" {
			continue
		}
		parsed, err := strconv.ParseFloat(match[i], 64)
		if err != nil {
			return 0, err
		}
		seconds += parsed * units[i-1]
	}
	return time.Duration(seconds * float64(time.Second)), nil
}

func mapAny(value any) map[string]any {
	switch node := value.(type) {
	case *sidecar.OrderedMap:
		return node.ToMap()
	case map[string]any:
		return node
	}
	return map[string]any{}
}

func asBool(value any) bool {
	if flag, ok := value.(bool); ok {
		return flag
	}
	return false
}

func asInt(value any) int {
	switch node := value.(type) {
	case int:
		return node
	case int64:
		return int(node)
	case float64:
		return int(node)
	case string:
		parsed, _ := strconv.Atoi(strings.TrimSpace(node))
		return parsed
	}
	return 0
}

func parseStringList(value any) []string {
	items, ok := value.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if item != nil {
			out = append(out, fmt.Sprint(item))
		}
	}
	return out
}

func parseDurationField(value any, fallback time.Duration) time.Duration {
	if value == nil {
		return fallback
	}
	if text, ok := value.(string); ok {
		if parsed, err := ParseISO8601Duration(text); err == nil {
			return parsed
		}
	}
	return fallback
}

// ParseNetworkSettings mirrors config.Network defaults/validators.
func ParseNetworkSettings(value any) NetworkSettings {
	raw := mapAny(value)
	settings := NetworkSettings{
		Retry:                3,
		Timeout:              30 * time.Second,
		ProxyFree:            map[string]string{},
		FlaresolverrTimeout:  60,
		ManualBrowserTimeout: 180,
		FlaresolverrEnabled:  asBool(raw["flaresolverr_enabled"]),
		ManualBrowserEnabled: asBool(raw["manual_browser_enabled"]),
	}
	if proxy, ok := raw["proxy_server"]; ok && proxy != nil {
		settings.ProxyServer = fmt.Sprint(proxy)
	}
	if _, ok := raw["retry"]; ok {
		settings.Retry = asInt(raw["retry"])
	}
	if duration := parseDurationField(raw["timeout"], settings.Timeout); duration > 0 {
		settings.Timeout = duration
	}
	if value, ok := raw["proxy_free"]; ok {
		free := mapAny(value)
		// supply_legacy_mirror_keys: legacy javbus/javdb keys are always present
		// before user values override them.
		settings.ProxyFree["javbus"] = "https://www.javbus.com"
		settings.ProxyFree["javdb"] = "https://javdb.com"
		for site, address := range free {
			if address != nil {
				settings.ProxyFree[site] = fmt.Sprint(address)
			}
		}
	}
	if value, ok := raw["flaresolverr_url"]; ok && value != nil {
		settings.FlaresolverrURL = fmt.Sprint(value)
	}
	if _, ok := raw["flaresolverr_timeout"]; ok {
		settings.FlaresolverrTimeout = asInt(raw["flaresolverr_timeout"])
	}
	if value, ok := raw["flaresolverr_proxy"]; ok && value != nil {
		settings.FlaresolverrProxy = fmt.Sprint(value)
	}
	if _, ok := raw["manual_browser_timeout"]; ok {
		settings.ManualBrowserTimeout = asInt(raw["manual_browser_timeout"])
	}
	return settings
}

// ToBudget converts NetworkSettings into the runner round budget inputs.
func (s NetworkSettings) ToBudget() NetworkBudget {
	return NetworkBudget{
		Retry:                s.Retry,
		TimeoutSeconds:       s.Timeout.Seconds(),
		FlareSolverrEnabled:  s.FlaresolverrEnabled,
		FlareSolverrTimeout:  float64(s.FlaresolverrTimeout),
		FlareSolverrProxy:    s.FlaresolverrProxy,
		ManualBrowserEnabled: s.ManualBrowserEnabled,
		ManualBrowserTimeout: float64(s.ManualBrowserTimeout),
		ProxyServer:          s.ProxyServer,
	}
}

// ParseCrawlerSettings mirrors config.Crawler fields.
func ParseCrawlerSettings(selection *sidecar.OrderedMap, removingTrailingActor bool) CrawlerSettings {
	raw := mapAny(selection)
	settings := CrawlerSettings{
		AIEnabled:               asBool(raw["ai_enabled"]),
		AIFallbackOnly:          true,
		SelectionMap:            map[string][]string{},
		RequiredKeys:            parseStringList(raw["required_keys"]),
		Hardworking:             asBool(raw["hardworking"]),
		RespectSiteAvid:         asBool(raw["respect_site_avid"]),
		UseJavDBCover:           "fallback",
		NormalizeActressName:    asBool(raw["normalize_actress_name"]),
		RemoveTrailingActorName: removingTrailingActor,
	}
	if value, ok := raw["ai_fallback_only"]; ok {
		settings.AIFallbackOnly = asBool(value)
	}
	if value, ok := raw["fc2fan_local_path"]; ok && value != nil {
		settings.FC2FanLocalPath = fmt.Sprint(value)
	}
	settings.SleepAfterScraping = parseDurationField(raw["sleep_after_scraping"], time.Second)
	if policy, ok := raw["use_javdb_cover"]; ok && policy != nil && fmt.Sprint(policy) != "" {
		settings.UseJavDBCover = fmt.Sprint(policy)
	}
	if selection != nil {
		for _, group := range selection.Keys {
			value, _ := selection.Get(group)
			names := parseStringList(value)
			settings.Selection = append(settings.Selection, SelectionGroup{Group: group, Names: names})
			settings.SelectionMap[group] = names
		}
	}
	return settings
}

// LoadConfigView parses config.yml (or an already parsed mapping) into the
// typed Go view, preserving key order.
func LoadConfigView(source string) (*ConfigView, error) {
	parsed, err := sidecar.ParseYAML(source)
	if err != nil {
		return nil, err
	}
	root, ok := parsed.(*sidecar.OrderedMap)
	if !ok {
		return nil, errors.New("config root must be a mapping")
	}
	view := &ConfigView{Raw: root}
	if value, ok := root.Get("network"); ok {
		view.Network = ParseNetworkSettings(value)
	} else {
		view.Network = ParseNetworkSettings(nil)
	}
	removeTrailing := false
	if summarizerValue, ok := root.Get("summarizer"); ok {
		summarizer := mapAny(summarizerValue)
		if titleValue, ok := summarizer["title"]; ok {
			removeTrailing = asBool(mapAny(titleValue)["remove_trailing_actor_name"])
		}
	}
	if crawlerValue, ok := root.Get("crawler"); ok {
		crawlerMap, _ := crawlerValue.(*sidecar.OrderedMap)
		var selection *sidecar.OrderedMap
		if rawSelection, exists := crawlerMap.Get("selection"); exists {
			selection, _ = rawSelection.(*sidecar.OrderedMap)
		}
		settings := ParseCrawlerSettings(selection, removeTrailing)
		// Re-read scalar fields from the crawler mapping.
		raw := crawlerMap.ToMap()
		settings.AIEnabled = asBool(raw["ai_enabled"])
		settings.AIFallbackOnly = true
		if value, ok := raw["ai_fallback_only"]; ok {
			settings.AIFallbackOnly = asBool(value)
		}
		settings.Hardworking = asBool(raw["hardworking"])
		settings.RespectSiteAvid = asBool(raw["respect_site_avid"])
		settings.NormalizeActressName = asBool(raw["normalize_actress_name"])
		settings.RequiredKeys = parseStringList(raw["required_keys"])
		if value, ok := raw["fc2fan_local_path"]; ok && value != nil {
			settings.FC2FanLocalPath = fmt.Sprint(value)
		}
		if policy, ok := raw["use_javdb_cover"]; ok && policy != nil {
			settings.UseJavDBCover = fmt.Sprint(policy)
		}
		settings.SleepAfterScraping = parseDurationField(raw["sleep_after_scraping"], time.Second)
		view.Crawler = settings
	}
	return view, nil
}
