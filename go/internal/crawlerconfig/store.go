package crawlerconfig

import (
	"os"
	"path/filepath"
	"sort"
	"sync"

	"javsp-go/internal/tasks"
)

// Store owns data/crawler-settings.json (disabled_built_ins and
// same_name_choices) on top of the A2 single-writer DataStore. Every mutation
// is a read-modify-write of the same file Python storage._update_crawler_settings
// performs, serialized in-process by mu and across processes by the DataStore
// file lock.
type Store struct {
	Data    *tasks.DataStore
	DataDir string
	mu      sync.Mutex
}

// NewStore creates a crawler settings store for dataDir.
func NewStore(dataDir string, data *tasks.DataStore) *Store {
	if data == nil {
		data = tasks.NewDataStore(dataDir)
	}
	if dataDir == "" {
		dataDir = data.Dir
	}
	return &Store{Data: data, DataDir: dataDir}
}

// CustomCrawlersDir is data/crawlers.
func (s *Store) CustomCrawlersDir() string {
	return filepath.Join(s.DataDir, tasks.DirCrawlers)
}

// readSettings mirrors storage._crawler_settings.
func (s *Store) readSettings() map[string]any {
	raw, err := s.Data.ReadJSON(tasks.FileCrawlerSettings)
	if err != nil {
		return map[string]any{}
	}
	settings, ok := raw.(map[string]any)
	if !ok {
		return map[string]any{}
	}
	return settings
}

// writeSettings mirrors storage._write_json(CRAWLER_SETTINGS_FILE, settings).
func (s *Store) writeSettings(settings map[string]any) error {
	return s.Data.WriteJSON(tasks.FileCrawlerSettings, settings)
}

// updateSettings mirrors storage._update_crawler_settings.
func (s *Store) updateSettings(updates map[string]any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	settings := s.readSettings()
	for key, value := range updates {
		settings[key] = value
	}
	return s.writeSettings(settings)
}

// DisabledBuiltIns mirrors storage.get_disabled_built_in_crawlers.
func (s *Store) DisabledBuiltIns() map[string]bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	settings := s.readSettings()
	result := map[string]bool{}
	for _, name := range toStringList(settings["disabled_built_ins"]) {
		if trimmed := trimSpace(name); trimmed != "" {
			result[trimmed] = true
		}
	}
	return result
}

// SaveDisabledBuiltIns mirrors storage.save_disabled_built_in_crawlers
// (sorted list, other keys preserved).
func (s *Store) SaveDisabledBuiltIns(names map[string]bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	settings := s.readSettings()
	list := make([]any, 0, len(names))
	for _, name := range sortedBoolKeys(names) {
		list = append(list, name)
	}
	settings["disabled_built_ins"] = list
	return s.writeSettings(settings)
}

// SameNameChoices mirrors storage.get_same_name_choices.
func (s *Store) SameNameChoices() map[string]map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	settings := s.readSettings()
	raw, ok := settings["same_name_choices"].(map[string]any)
	if !ok {
		return map[string]map[string]any{}
	}
	result := map[string]map[string]any{}
	for name, value := range raw {
		item, ok := value.(map[string]any)
		if !ok {
			continue
		}
		choice, _ := item["choice"].(string)
		if choice != ChoiceBuiltIn && choice != ChoiceCustom {
			continue
		}
		copied := map[string]any{}
		for key, val := range item {
			copied[key] = val
		}
		result[name] = copied
	}
	return result
}

// SaveSameNameChoice mirrors storage.save_same_name_choice(name, value|None).
func (s *Store) SaveSameNameChoice(name string, value map[string]any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	settings := s.readSettings()
	choices := map[string]any{}
	if existing, ok := settings["same_name_choices"].(map[string]any); ok {
		for key, val := range existing {
			choices[key] = val
		}
	}
	if value == nil {
		delete(choices, name)
	} else {
		copied := map[string]any{}
		for key, val := range value {
			copied[key] = val
		}
		choices[name] = copied
	}
	settings["same_name_choices"] = choices
	return s.writeSettings(settings)
}

// MarkSameNameMigration mirrors storage.mark_same_name_migration.
func (s *Store) MarkSameNameMigration() error {
	return s.updateSettings(map[string]any{"same_name_migration_version": 2})
}

func toStringList(value any) []string {
	switch list := value.(type) {
	case []string:
		return list
	case []any:
		out := make([]string, 0, len(list))
		for _, item := range list {
			out = append(out, asString(item))
		}
		return out
	}
	return nil
}

func trimSpace(value string) string {
	start, end := 0, len(value)
	for start < end && (value[start] == ' ' || value[start] == '\t' || value[start] == '\n' || value[start] == '\r') {
		start++
	}
	for end > start && (value[end-1] == ' ' || value[end-1] == '\t' || value[end-1] == '\n' || value[end-1] == '\r') {
		end--
	}
	return value[start:end]
}

func sortedBoolKeys(values map[string]bool) []string {
	keys := make([]string, 0, len(values))
	for key, on := range values {
		if on {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	return keys
}

// Context is the resolved decision context for one request
// (server._crawler_decisions_context).
type Context struct {
	BuiltIns  map[string]string
	Custom    map[string]string
	Disabled  map[string]bool
	Decisions map[string]map[string]any
}

// LoadContext mirrors server._crawler_decisions_context: it resolves built-in
// and custom files, runs ensure_same_name_decisions (which may persist
// automatic decisions and reset the affected breaker) and returns the stored
// decisions.
func (s *Store) LoadContext(vendorDir string, resetBreaker func(name string)) Context {
	builtIns := BuiltInPaths(filepath.Join(vendorDir, "javsp", "web"))
	custom := CustomPaths(s.CustomCrawlersDir())
	disabled := s.DisabledBuiltIns()
	s.EnsureSameNameDecisions(builtIns, custom, disabled, resetBreaker)
	return Context{
		BuiltIns: builtIns, Custom: custom, Disabled: disabled,
		Decisions: s.SameNameChoices(),
	}
}

// EnsureSameNameDecisions mirrors crawler_resolution.ensure_same_name_decisions:
// migrate automatic decisions and force a fresh probe on version changes.
// Explicit user choices are never overwritten; a stored non-explicit choice is
// recomputed so the bundled version wins whenever it is loadable. The affected
// same-name breaker is reset only when the effective version changes (or an old
// implicit custom choice is migrated for the first time).
func (s *Store) EnsureSameNameDecisions(builtIns, custom map[string]string, disabled map[string]bool, resetBreaker func(name string)) []string {
	disabled = disableSet(disabled)
	decisions := s.SameNameChoices()
	warnings := make([]string, 0, 4)
	changed := false
	for _, name := range commonSortedKeys(builtIns, custom) {
		stored := decisions[name]
		resolution := ResolveSource(name, builtIns, custom, disabled, stored)
		choice := resolution.Choice
		if choice == "" {
			continue
		}
		builtDigest := resolution.BuiltIn.SHA256
		customDigest := resolution.Custom.SHA256
		effective := resolution.Custom
		if choice == ChoiceBuiltIn {
			effective = resolution.BuiltIn
		}
		effectiveDigest := effective.SHA256
		if resolution.Explicit {
			updated := cloneMap(stored)
			updated["built_in_sha256"] = builtDigest
			updated["custom_sha256"] = customDigest
			updated["effective_sha256"] = effectiveDigest
			if sameDecisionValues(stored, updated, "built_in_sha256", "custom_sha256", "effective_sha256") {
				continue
			}
			previousDigest := asString(stored["effective_sha256"])
			if err := s.SaveSameNameChoice(name, updated); err != nil {
				continue
			}
			decisions[name] = updated
			changed = true
			if effective.Available && previousDigest != "" && previousDigest != effectiveDigest {
				resetSourceBreaker(resetBreaker, name)
			}
			continue
		}
		previousChoice := asString(stored["choice"])
		previousDigest := asString(stored["effective_sha256"])
		updated := map[string]any{
			"choice": choice, "explicit": false, "origin": resolution.Origin,
			"built_in_sha256": builtDigest, "custom_sha256": customDigest,
			"effective_sha256": effectiveDigest, "warning": resolution.Warning,
		}
		if len(stored) > 0 && sameDecisionValues(stored, updated,
			"choice", "origin", "built_in_sha256", "custom_sha256", "effective_sha256", "warning") {
			continue
		}
		if err := s.SaveSameNameChoice(name, updated); err != nil {
			continue
		}
		decisions[name] = updated
		changed = true
		versionChanged := (previousChoice != "" && previousChoice != choice) ||
			(previousDigest != "" && previousDigest != effectiveDigest)
		if effective.Available && (versionChanged || len(stored) == 0) {
			resetSourceBreaker(resetBreaker, name)
		}
		if warning, _ := updated["warning"].(string); warning != "" {
			warnings = append(warnings, warning)
		}
	}
	if changed {
		_ = s.MarkSameNameMigration()
	}
	return warnings
}

func resetSourceBreaker(resetBreaker func(name string), name string) {
	if resetBreaker == nil {
		return
	}
	defer func() { _ = recover() }()
	resetBreaker(name)
}

func cloneMap(source map[string]any) map[string]any {
	out := map[string]any{}
	for key, value := range source {
		out[key] = value
	}
	return out
}

func sameDecisionValues(stored, updated map[string]any, keys ...string) bool {
	for _, key := range keys {
		if !sameValue(stored[key], updated[key]) {
			return false
		}
	}
	return true
}

func sameValue(left, right any) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	switch l := left.(type) {
	case string:
		r, ok := right.(string)
		return ok && l == r
	case bool:
		r, ok := right.(bool)
		return ok && l == r
	case float64:
		switch r := right.(type) {
		case float64:
			return l == r
		case int:
			return l == float64(r)
		}
		return false
	case int:
		switch r := right.(type) {
		case int:
			return l == r
		case float64:
			return float64(l) == r
		}
		return false
	}
	return asString(left) == asString(right)
}

func commonSortedKeys(left, right map[string]string) []string {
	names := make([]string, 0)
	for name := range left {
		if _, ok := right[name]; ok {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// CatalogEntry mirrors one _crawler_catalog row. Field order matches the
// Python dict: name, kind, conflict, choice, explicit, origin, available,
// reason, warning, built_in, custom.
type CatalogEntry struct {
	Name      string  `json:"name"`
	Kind      string  `json:"kind"`
	Conflict  bool    `json:"conflict"`
	Choice    string  `json:"choice"`
	Explicit  bool    `json:"explicit"`
	Origin    string  `json:"origin"`
	Available bool    `json:"available"`
	Reason    string  `json:"reason"`
	Warning   string  `json:"warning"`
	BuiltIn   Version `json:"built_in"`
	Custom    Version `json:"custom"`
}

// Catalog mirrors server._crawler_catalog: every available source name
// (built-ins minus disabled, union custom), one entry per name, sorted.
func (s *Store) Catalog(ctx Context) []any {
	names := map[string]bool{}
	for name := range ctx.BuiltIns {
		if !ctx.Disabled[name] {
			names[name] = true
		}
	}
	for name := range ctx.Custom {
		names[name] = true
	}
	sorted := make([]string, 0, len(names))
	for name := range names {
		sorted = append(sorted, name)
	}
	sort.Strings(sorted)
	entries := make([]any, 0, len(sorted))
	for _, name := range sorted {
		resolution := ResolveSource(name, ctx.BuiltIns, ctx.Custom, ctx.Disabled, ctx.Decisions[name])
		kind := "built_in"
		if resolution.Choice == ChoiceCustom {
			kind = "custom"
		}
		entries = append(entries, CatalogEntry{
			Name: name, Kind: kind, Conflict: resolution.Conflict, Choice: resolution.Choice,
			Explicit: resolution.Explicit, Origin: resolution.Origin, Available: resolution.Available,
			Reason: resolution.Reason, Warning: resolution.Warning,
			BuiltIn: resolution.BuiltIn, Custom: resolution.Custom,
		})
	}
	return entries
}

// AvailableNames returns the catalog names (server._available_crawler_names).
func (s *Store) AvailableNames(ctx Context) map[string]bool {
	result := map[string]bool{}
	for _, entry := range s.Catalog(ctx) {
		result[entry.(CatalogEntry).Name] = true
	}
	return result
}

// CrawlerSource is the /api/crawler-config/{name} payload. Field order matches
// server._crawler_source.
type CrawlerSource struct {
	Name      string                `json:"name"`
	Kind      string                `json:"kind"`
	Source    string                `json:"source"`
	Effective string                `json:"effective"`
	Explicit  bool                  `json:"explicit"`
	Versions  orderedSourceVersions `json:"versions"`
	Available bool                  `json:"available"`
	Reason    string                `json:"reason"`
	Warning   string                `json:"warning"`
}

// orderedSourceVersions keeps built_in before custom and omits absent files.
type orderedSourceVersions struct {
	BuiltIn *sourceVersionFile `json:"built_in,omitempty"`
	Custom  *sourceVersionFile `json:"custom,omitempty"`
}

// sourceVersionFile is one entry of the versions dict.
type sourceVersionFile struct {
	Source      string `json:"source"`
	ShortSHA256 string `json:"short_sha256"`
}

// UnavailableSource is the shorter payload for a source whose effective version
// is unusable (explicit choice disappeared or file disabled).
type UnavailableSource struct {
	Name      string                `json:"name"`
	Kind      string                `json:"kind"`
	Source    string                `json:"source"`
	Effective string                `json:"effective"`
	Versions  orderedSourceVersions `json:"versions"`
	Available bool                  `json:"available"`
	Reason    string                `json:"reason"`
	Warning   string                `json:"warning"`
}

// SourceDetail mirrors server._crawler_source: name validation, availability
// and both version sources with their short fingerprints. Returns nil when the
// name is retired/invalid/unknown.
func (s *Store) SourceDetail(name string, ctx Context) any {
	if RetiredCrawlers[name] != "" || !ValidCrawlerName(name) {
		return nil
	}
	_, inBuilt := ctx.BuiltIns[name]
	_, inCustom := ctx.Custom[name]
	if !inBuilt && !inCustom {
		return nil
	}
	resolution := ResolveSource(name, ctx.BuiltIns, ctx.Custom, ctx.Disabled, ctx.Decisions[name])
	kind := "built_in"
	if resolution.Choice == ChoiceCustom {
		kind = "custom"
	}
	if !resolution.Available {
		return UnavailableSource{
			Name: name, Kind: kind, Source: "", Effective: resolution.Choice,
			Versions: orderedSourceVersions{}, Available: false,
			Reason: resolution.Reason, Warning: resolution.Warning,
		}
	}
	versions := orderedSourceVersions{}
	for _, item := range []struct {
		builtIn bool
		path    string
	}{
		{true, ctx.BuiltIns[name]},
		{false, ctx.Custom[name]},
	} {
		if item.path == "" {
			continue
		}
		data, err := os.ReadFile(item.path)
		if err != nil {
			continue
		}
		digest := FileSHA256(item.path)
		entry := &sourceVersionFile{Source: string(data), ShortSHA256: ShortSHA256(digest)}
		if item.builtIn {
			versions.BuiltIn = entry
		} else {
			versions.Custom = entry
		}
	}
	effectivePath := resolution.EffectivePath
	effectiveSource := ""
	if effectivePath != "" {
		if data, err := os.ReadFile(effectivePath); err == nil {
			effectiveSource = string(data)
		}
	}
	return CrawlerSource{
		Name: name, Kind: kind, Source: effectiveSource, Effective: resolution.Choice,
		Explicit: resolution.Explicit, Versions: versions, Available: true,
		Reason: "", Warning: resolution.Warning,
	}
}
