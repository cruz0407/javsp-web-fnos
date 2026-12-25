package crawlerconfig

import (
	"os"
	"sort"
	"strings"
	"unicode"
)

// DefaultCopyCrawlers mirrors copy_crawlers.DEFAULT_COPY_CRAWLERS.
var DefaultCopyCrawlers = []string{"dmm", "jav321"}

// legacyCopySources mirrors copy_crawlers._LEGACY (order preserved).
var legacyCopySources = []struct {
	Name  string
	Label string
}{
	{"dmm", "DMM/FANZA"},
	{"jav321", "Jav321（内置简介）"},
}

var legacyCopyLabels = map[string]string{"dmm": "DMM/FANZA", "jav321": "Jav321（内置简介）"}

// CrawlerLabels mirrors copy_crawlers.CRAWLER_LABELS.
var CrawlerLabels = map[string]string{
	"airav": "AirAV", "airavfix": "AirAV（修复版）", "avsox": "Avsox", "avwiki": "AVWiki",
	"dl_getchu": "DL Getchu", "fanza": "FANZA", "fc2": "FC2", "fc2fan": "FC2Fan",
	"fc2ppvdb": "FC2PPVDB", "gyutto": "Gyutto", "jabusfix": "JavBus（修复版）",
	"jav321": "Jav321", "jav321fix": "Jav321（修复版）", "javbus": "JavBus",
	"javdb": "JavDB", "javdbfix": "JavDB（修复版）", "javlib": "JavLibrary",
	"javlibfix": "JavLibrary（修复版）", "javmenu": "JavMenu", "mgstage": "MGStage",
	"missavfix": "MissAV（修复版）", "njav": "NJav", "prestige": "Prestige", "arzon": "Arzon", "arzon_iv": "Arzon IV",
}

// CopySourceAliases mirrors copy_crawlers.COPY_SOURCE_ALIASES.
var CopySourceAliases = map[string]string{"missav": "missavfix"}

// SourceLabel mirrors copy_crawlers.source_label.
func SourceLabel(name string) string {
	if label := legacyCopyLabels[name]; label != "" {
		return label
	}
	if label := CrawlerLabels[name]; label != "" {
		return label
	}
	return name
}

// copyKind mirrors copy_crawlers._kind.
func copyKind(name, effective string) string {
	if effective == "custom" {
		return "custom"
	}
	if strings.HasSuffix(name, "fix") || name == "jabusfix" {
		return "fix"
	}
	return "built_in"
}

// SourceSupportsCopyFile reads path once and reports whether the crawler writes
// movie.plot (AST scan, never executing user code).
func SourceSupportsCopyFile(path string, raw []byte) bool {
	if raw == nil {
		if strings.TrimSpace(path) == "" {
			return false
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return false
		}
		raw = data
	}
	return SourceSupportsCopy(raw)
}

// ResolveCopyCrawlers mirrors copy_crawlers.resolve_copy_crawlers: keep the
// saved order, drop blanks/duplicates; nil/unknown shapes fall back to legacy.
func ResolveCopyCrawlers(value any) []string {
	if value == nil {
		return append([]string{}, DefaultCopyCrawlers...)
	}
	var items []string
	switch v := value.(type) {
	case string:
		items = []string{v}
	case []string:
		items = v
	case []any:
		items = make([]string, 0, len(v))
		for _, entry := range v {
			if text, ok := entry.(string); ok {
				items = append(items, text)
			}
		}
	default:
		return append([]string{}, DefaultCopyCrawlers...)
	}
	result := make([]string, 0, len(items))
	seen := map[string]bool{}
	for _, item := range items {
		name := strings.TrimSpace(item)
		if alias, ok := CopySourceAliases[name]; ok {
			name = alias
		}
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		result = append(result, name)
	}
	return result
}

// Version is the resolution view of one built-in or custom file (mirrors the
// dict shape of crawler_resolution._version). Field order matches _version()
// insertion order: exists, copy_capable, sha256, short_sha256, available, reason.
type Version struct {
	Exists      bool   `json:"exists"`
	CopyCapable bool   `json:"copy_capable"`
	SHA256      string `json:"sha256"`
	ShortSHA256 string `json:"short_sha256"`
	Available   bool   `json:"available"`
	Reason      string `json:"reason"`
	Path        string `json:"-"`
}

// copyVersionDetail is the tighter versions entry describe_copy_sources emits.
type copyVersionDetail struct {
	Exists      bool   `json:"exists"`
	Available   bool   `json:"available"`
	CopyCapable bool   `json:"copy_capable"`
	ShortSHA256 string `json:"short_sha256"`
	Reason      string `json:"reason"`
}

func (v Version) copyDetail() copyVersionDetail {
	return copyVersionDetail{
		Exists: v.Exists, Available: v.Available, CopyCapable: v.CopyCapable,
		ShortSHA256: v.ShortSHA256, Reason: v.Reason,
	}
}

// copySourceEntry models one list_copy_sources row. Field order matches
// copy_crawlers.list_copy_sources insertion order; legacy rows carry an empty
// versions object ("{}"), known crawlers carry both version objects.
type copySourceEntry struct {
	Name        string `json:"name"`
	Label       string `json:"label"`
	Kind        string `json:"kind"`
	Available   bool   `json:"available"`
	CopyCapable bool   `json:"copy_capable"`
	Reason      string `json:"reason"`
	Effective   string `json:"effective"`
	Conflict    bool   `json:"conflict"`
	Explicit    bool   `json:"explicit"`
	Warning     string `json:"warning"`
	Origin      string `json:"origin"`
	ShortSHA256 string `json:"short_sha256"`
	Versions    any    `json:"versions"`
}

// emptyVersions serialises as {} (the legacy rows' versions dict).
type emptyVersions struct{}

// orderedVersions keeps "built_in" before "custom" like Python dict order.
type orderedVersions struct {
	BuiltIn Version `json:"built_in"`
	Custom  Version `json:"custom"`
}

// copyVersionsPayload renders the full version objects used by
// list_copy_sources (both built_in and custom are always present).
func copyVersionsPayload(res Resolution) orderedVersions {
	return orderedVersions{BuiltIn: res.BuiltIn, Custom: res.Custom}
}

// ListCopySources mirrors copy_crawlers.list_copy_sources: every selectable
// source plus unavailable entries with a reason. A same-name built-in/custom
// pair stays one entry that reports both versions and the effective choice.
func ListCopySources(builtIns, custom map[string]string, disabled map[string]bool, decisions map[string]map[string]any) []copySourceEntry {
	entries := make([]copySourceEntry, 0, len(builtIns)+len(custom)+2)
	seen := map[string]bool{}
	add := func(entry copySourceEntry, name string) {
		if seen[name] {
			return
		}
		seen[name] = true
		entries = append(entries, entry)
	}
	for _, legacy := range legacyCopySources {
		add(makeLegacyCopyEntry(legacy.Name, legacy.Label), legacy.Name)
	}
	known := map[string]bool{}
	for name := range builtIns {
		known[name] = true
	}
	for name := range custom {
		known[name] = true
	}
	// sorted(set(built_ins) | set(custom), plus any disabled name still known).
	names := make([]string, 0, len(known))
	for name := range known {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if legacyCopyLabels[name] != "" {
			continue
		}
		resolution := ResolveSource(name, builtIns, custom, disabled, decisions[name])
		effective := resolution.Choice
		versions := map[string]Version{"built_in": resolution.BuiltIn, "custom": resolution.Custom}
		copyCapable := false
		if v, ok := versions[effective]; ok {
			copyCapable = v.CopyCapable
		}
		available := resolution.Available
		reason := resolution.Reason
		if !available && disabled[name] && custom[name] == "" {
			reason = "已在资料来源中停用"
		}
		kind := copyKind(name, effective)
		entry := copySourceEntry{
			Name: name, Label: SourceLabel(name), Kind: kind,
			Available: available, CopyCapable: copyCapable, Reason: reason,
			Effective: effective, Conflict: resolution.Conflict, Explicit: resolution.Explicit,
			Warning: resolution.Warning, Origin: resolution.Origin,
			ShortSHA256: versions[effective].ShortSHA256,
			Versions:    copyVersionsPayload(resolution),
		}
		add(entry, name)
	}
	return entries
}

// makeLegacyCopyEntry builds the legacy row (dmm / jav321).
func makeLegacyCopyEntry(name, label string) copySourceEntry {
	return copySourceEntry{
		Name: name, Label: label, Kind: "legacy", Available: true, CopyCapable: true,
		Reason: "", Effective: "legacy", Conflict: false, Explicit: false, Warning: "",
		Origin: "legacy", ShortSHA256: "", Versions: emptyVersions{},
	}
}

// DescribeCopySources mirrors copy_crawlers.describe_copy_sources: explain a
// saved copy chain without changing its order (details + warnings +
// all_unavailable).
func DescribeCopySources(value any, builtIns, custom map[string]string, disabled map[string]bool, decisions map[string]map[string]any) DescribeResult {
	details := make([]copyDescription, 0, 8)
	warnings := make([]string, 0, 4)
	for _, name := range ResolveCopyCrawlers(value) {
		if label, ok := legacyCopyLabels[name]; ok {
			details = append(details, copyDescription{
				Name: name, Label: label, Kind: "legacy",
				Available: true, CopyCapable: true, Effective: "legacy",
				Reason: "", Warning: "", ShortSHA256: "", Conflict: false,
			})
			continue
		}
		resolution := ResolveSource(name, builtIns, custom, disabled, decisions[name])
		versions := map[string]Version{"built_in": resolution.BuiltIn, "custom": resolution.Custom}
		effective := resolution.Choice
		copyCapable := versions[effective].CopyCapable
		available := resolution.Available
		reason := resolution.Reason
		if !available {
			if reason == "" {
				reason = "当前选择的版本不可用"
			}
			warnings = append(warnings, "文案来源 "+name+" 不可用："+reason)
		}
		if resolution.Warning != "" {
			warnings = append(warnings, "文案来源 "+name+"："+resolution.Warning)
		}
		if available && !copyCapable {
			warnings = append(warnings, "文案来源 "+name+" 当前版本的代码未写入 plot，运行时会跳过。")
		}
		kind := copyKind(name, effective)
		details = append(details, copyDescription{
			Name: name, Label: SourceLabel(name), Kind: kind,
			Available: available, CopyCapable: copyCapable, Effective: effective,
			Reason: reason, Warning: resolution.Warning, Conflict: resolution.Conflict,
			ShortSHA256: versions[effective].ShortSHA256,
			Versions: &copyVersionsDetail{
				BuiltIn: resolution.BuiltIn.copyDetail(), Custom: resolution.Custom.copyDetail(),
			},
		})
	}
	availableCount := 0
	for _, detail := range details {
		if detail.Available && detail.CopyCapable {
			availableCount++
		}
	}
	return DescribeResult{
		Details:        details,
		Warnings:       dedupeStrings(warnings),
		AllUnavailable: len(details) > 0 && availableCount == 0,
	}
}

// copyDescription is one describe_copy_sources detail row. Field order matches
// copy_crawlers.describe_copy_sources insertion order.
type copyDescription struct {
	Name        string              `json:"name"`
	Label       string              `json:"label"`
	Kind        string              `json:"kind"`
	Available   bool                `json:"available"`
	CopyCapable bool                `json:"copy_capable"`
	Effective   string              `json:"effective"`
	Reason      string              `json:"reason"`
	Warning     string              `json:"warning"`
	ShortSHA256 string              `json:"short_sha256"`
	Conflict    bool                `json:"conflict"`
	Versions    *copyVersionsDetail `json:"versions,omitempty"`
}

// copyVersionsDetail keeps "built_in" before "custom".
type copyVersionsDetail struct {
	BuiltIn copyVersionDetail `json:"built_in"`
	Custom  copyVersionDetail `json:"custom"`
}

// DescribeResult is the frozen describe_copy_sources payload.
type DescribeResult struct {
	Details        []copyDescription `json:"details"`
	Warnings       []string          `json:"warnings"`
	AllUnavailable bool              `json:"all_unavailable"`
}

func dedupeStrings(items []string) []string {
	out := make([]string, 0, len(items))
	seen := map[string]bool{}
	for _, item := range items {
		if seen[item] {
			continue
		}
		seen[item] = true
		out = append(out, item)
	}
	return out
}

var _ = unicode.IsSpace
