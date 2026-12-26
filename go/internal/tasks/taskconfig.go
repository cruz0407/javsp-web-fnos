package tasks

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Task config generation (Python tasks._preset_config_data /
// _build_task_config / create_task, storage preset seed, config_merge).

// PresetSnapshot is the resolved (merged) config plus the preset metadata.
type PresetSnapshot struct {
	Config   map[string]any
	Preset   map[string]any
	Warnings []string
}

// PresetName mirrors `preset.get("name") or preset_id`.
func (s *PresetSnapshot) PresetName(presetID string) string {
	if s != nil && s.Preset != nil {
		if name := strings.TrimSpace(rawString(s.Preset, "name")); name != "" {
			return name
		}
	}
	return presetID
}

// TaskConcurrency mirrors `_preset_task_concurrency`: clamp int(preset
// .task_concurrency, 1) into 1..32; missing/invalid -> 1.
func (s *PresetSnapshot) TaskConcurrency() int {
	if s == nil || s.Preset == nil {
		return 1
	}
	value, ok := ToInt(s.Preset["task_concurrency"])
	if !ok || value < 1 {
		return 1
	}
	return ClampInt(value, MinWorkers, MaxWorkers)
}

// PresetTaskConcurrency mirrors tasks._preset_task_concurrency for a raw map.
func PresetTaskConcurrency(preset map[string]any) int {
	snapshot := &PresetSnapshot{Preset: preset}
	return snapshot.TaskConcurrency()
}

// PresetConfigOptions tunes preset loading/validation for integration.
type PresetConfigOptions struct {
	DataDir   string
	VendorDir string
	// Validate mirrors config_validation.validate_config_data; optional (nil
	// skips pydantic-equivalent validation, which A1 owns in httpsrv).
	Validate func(map[string]any) error
	// CrawlerSelection overrides effective_crawler_selection; nil uses the
	// built-in parity implementation.
	CrawlerSelection func(config map[string]any) (map[string]any, []string)
}

// DataDirOrDefault resolves the data/ directory (explicit > env > "data").
func DataDirOrDefault(value string) string {
	if strings.TrimSpace(value) != "" {
		return AbsPath(value)
	}
	if env := strings.TrimSpace(os.Getenv("JAVSP_WEB_DATA_DIR")); env != "" {
		return AbsPath(env)
	}
	return AbsPath("data")
}

// VendorDirOrDefault resolves the vendor/JavSP directory (explicit > env > "vendor/JavSP").
func VendorDirOrDefault(value string) string {
	if strings.TrimSpace(value) != "" {
		return AbsPath(value)
	}
	if env := strings.TrimSpace(os.Getenv("JAVSP_VENDOR_DIR")); env != "" {
		return AbsPath(env)
	}
	return AbsPath(filepath.Join("vendor", "JavSP"))
}

var yaml11Bools = map[string]bool{
	"yes": true, "no": false, "true": true, "false": false,
	"on": true, "off": false,
}

// yamlNodeToValue converts a yaml.Node into map[string]any/[]any/scalars,
// resolving unquoted YAML 1.1 booleans (yes/no/on/off) like PyYAML safe_load
// (go-yaml v3 otherwise keeps unquoted `yes` as the string "yes").
func yamlNodeToValue(node *yaml.Node) any {
	if node == nil {
		return nil
	}
	switch node.Kind {
	case yaml.DocumentNode:
		if len(node.Content) == 0 {
			return nil
		}
		return yamlNodeToValue(node.Content[0])
	case yaml.MappingNode:
		out := make(map[string]any, len(node.Content)/2)
		for i := 0; i+1 < len(node.Content); i += 2 {
			keyValue := yamlNodeToValue(node.Content[i])
			key := fmt.Sprint(keyValue)
			if s, ok := keyValue.(string); ok {
				key = s
			}
			out[key] = yamlNodeToValue(node.Content[i+1])
		}
		return out
	case yaml.SequenceNode:
		out := make([]any, 0, len(node.Content))
		for _, child := range node.Content {
			out = append(out, yamlNodeToValue(child))
		}
		return out
	case yaml.AliasNode:
		return yamlNodeToValue(node.Alias)
	case yaml.ScalarNode:
		if node.Style == 0 && node.Tag == "!!str" {
			if b, ok := yaml11Bools[strings.ToLower(node.Value)]; ok {
				return b
			}
		}
		var value any
		if err := node.Decode(&value); err == nil {
			return value
		}
		return node.Value
	default:
		return nil
	}
}

// ParseYAMLConfig parses YAML into map[string]any/[]any with YAML 1.1 bool
// semantics matching PyYAML safe_load for the config subset.
func ParseYAMLConfig(text string) (any, error) {
	var node yaml.Node
	if err := yaml.Unmarshal([]byte(text), &node); err != nil {
		return nil, err
	}
	if node.Kind == 0 {
		return nil, nil
	}
	return yamlNodeToValue(&node), nil
}

// DumpYAML serialises a config map with unicode allowed and 2-space indent.
// (go-yaml sorts map keys; Python sort_keys=False preserves insertion order,
// so parsed semantics match while raw key order may differ.)
func DumpYAML(value any) (string, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(value); err != nil {
		return "", err
	}
	if err := enc.Close(); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// MergeConfig mirrors config_merge.merge_config: dicts merge recursively; all
// other values (including false/0/null/lists) replace the base value; inputs
// are never mutated.
func MergeConfig(base, override map[string]any) map[string]any {
	result := make(map[string]any, len(base))
	for key, value := range base {
		result[key] = value
	}
	for key, value := range override {
		existing, hasExisting := result[key]
		existingMap, existingIsMap := existing.(map[string]any)
		valueMap, valueIsMap := value.(map[string]any)
		if hasExisting && existingIsMap && valueIsMap {
			result[key] = MergeConfig(existingMap, valueMap)
		} else {
			result[key] = value
		}
	}
	return result
}

// MigrateTranslationEngines mirrors config_validation.migrate_translation_engines.
func MigrateTranslationEngines(config map[string]any) map[string]any {
	if config == nil {
		return map[string]any{"translator": map[string]any{"translation_engines": []any{}}}
	}
	translatorRaw, hasTranslator := config["translator"]
	translator, isMap := translatorRaw.(map[string]any)
	if !hasTranslator || !isMap || translator == nil {
		out := make(map[string]any, len(config)+1)
		for key, value := range config {
			out[key] = value
		}
		out["translator"] = map[string]any{"translation_engines": []any{}}
		return out
	}
	if _, hasEngines := translator["translation_engines"]; hasEngines {
		return config
	}
	updated := make(map[string]any, len(translator)+1)
	for key, value := range translator {
		updated[key] = value
	}
	engines := make([]any, 0)
	if engine, ok := translator["engine"].(map[string]any); ok && strings.TrimSpace(rawString(engine, "name")) != "" {
		engines = append(engines, engine)
	}
	updated["translation_engines"] = engines
	out := make(map[string]any, len(config))
	for key, value := range config {
		out[key] = value
	}
	out["translator"] = updated
	return out
}

func yamlMapOrEmpty(value any) map[string]any {
	if m, ok := value.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

func parseYAMLMapFile(path string) map[string]any {
	raw, err := os.ReadFile(path)
	if err != nil {
		return map[string]any{}
	}
	parsed, err := ParseYAMLConfig(string(raw))
	if err != nil {
		return map[string]any{}
	}
	if m, ok := parsed.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

// LoadBaseConfig mirrors config_validation.load_base_config: vendor
// config.yml merged with data/config.yml (local overrides vendor).
func LoadBaseConfig(dataDir, vendorDir string) map[string]any {
	dataDir = DataDirOrDefault(dataDir)
	vendorDir = VendorDirOrDefault(vendorDir)
	defaults := parseYAMLMapFile(filepath.Join(vendorDir, FileConfig))
	localPath := filepath.Join(dataDir, FileConfig)
	local := map[string]any{}
	if raw, err := os.ReadFile(localPath); err == nil {
		if parsed, err := ParseYAMLConfig(string(raw)); err == nil {
			if m, ok := parsed.(map[string]any); ok {
				local = m
			}
		}
	}
	return MergeConfig(defaults, local)
}

// ensurePresetSeed mirrors storage.ensure_seed_data for config.yml/presets.json:
// create data/config.yml from vendor config (or a minimal scanner fallback),
// and create data/presets.json with the default preset when missing.
func ensurePresetSeed(dataDir, vendorDir string) error {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return err
	}
	store := NewDataStore(dataDir)
	configPath := filepath.Join(dataDir, FileConfig)
	configContent := ""
	if _, err := os.Stat(configPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			vendorRaw, vendorErr := os.ReadFile(filepath.Join(vendorDir, FileConfig))
			if vendorErr == nil {
				configContent = string(vendorRaw)
			} else {
				configContent = "scanner:\n  input_directory: null\n  manual: false\n"
			}
			if err := store.WriteText(FileConfig, configContent); err != nil {
				return err
			}
		} else {
			return err
		}
	} else if raw, readErr := os.ReadFile(configPath); readErr == nil {
		configContent = string(raw)
	}
	presetsPath := filepath.Join(dataDir, FilePresets)
	if _, err := os.Stat(presetsPath); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	formValues := map[string]any{}
	if parsed, err := ParseYAMLConfig(configContent); err == nil {
		if m, ok := parsed.(map[string]any); ok {
			formValues = m
		}
	}
	now := NowISO()
	defaultPreset := map[string]any{
		"id": "default", "name": "默认配置", "mode": "form",
		"content": configContent, "form": formValues,
		"created_at": now, "updated_at": now,
	}
	return store.WriteJSON(FilePresets, []any{defaultPreset})
}

// DeepCopyConfig deep-copies JSON/YAML-shaped config values.
func DeepCopyConfig(value any) any {
	switch v := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			out[key] = DeepCopyConfig(item)
		}
		return out
	case Task:
		out := make(map[string]any, len(v))
		for key, item := range v {
			out[key] = DeepCopyConfig(item)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = DeepCopyConfig(item)
		}
		return out
	case []string:
		return append([]string(nil), v...)
	case map[string]string:
		out := make(map[string]any, len(v))
		for key, item := range v {
			out[key] = item
		}
		return out
	default:
		return v
	}
}

func deepCopyConfigMap(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return DeepCopyConfig(m).(map[string]any)
}

// EffectiveCrawlerSelection mirrors storage.effective_crawler_selection (the
// vendor migrate_selection + same-name availability policy subset used for
// preset/task config): retired names are replaced in order, unavailable names
// dropped, duplicate sites keep the first, warnings returned sorted/unique.
func EffectiveCrawlerSelection(config map[string]any, dataDir, vendorDir string) (map[string]any, []string) {
	if config == nil {
		return config, nil
	}
	crawler := MapValue(config["crawler"])
	var selection map[string]any
	if crawler != nil {
		selection = MapValue(crawler["selection"])
	}
	if selection == nil {
		return config, nil
	}
	dataDir = DataDirOrDefault(dataDir)
	vendorDir = VendorDirOrDefault(vendorDir)
	builtIns := scanCrawlerDir(filepath.Join(vendorDir, "javsp", "web"))
	custom := scanCrawlerDir(filepath.Join(dataDir, DirCrawlers))
	// A synthetic vendor dir without web modules would wipe every selection;
	// keep the config untouched in that case (Python's vendor tree always has
	// the modules).
	if len(builtIns) == 0 && len(custom) == 0 {
		return config, nil
	}
	disabled := map[string]bool{}
	store := NewDataStore(dataDir)
	settings := asRawMap(store.ReadJSONFallback(FileCrawlerSettings, map[string]any{}))
	decisions := map[string]map[string]any{}
	if settings != nil {
		for _, name := range ToStrings(settings["disabled_built_ins"]) {
			if trimmed := strings.TrimSpace(name); trimmed != "" {
				disabled[trimmed] = true
			}
		}
		if rawChoices, ok := settings["same_name_choices"].(map[string]any); ok {
			for name, raw := range rawChoices {
				if decision := asRawMap(raw); decision != nil {
					choice := rawString(decision, "choice")
					if choice == "built_in" || choice == "custom" {
						decisions[name] = decision
					}
				}
			}
		}
	}
	available := func(name string, choices map[string]string) bool {
		choice := choices[name]
		if choice == "" {
			if decision := decisions[name]; decision != nil && ToBool(decision["explicit"]) {
				choice = rawString(decision, "choice")
			}
		}
		switch choice {
		case "built_in":
			return builtIns[name] && !disabled[name]
		case "custom":
			return custom[name]
		case "":
			return custom[name] || (builtIns[name] && !disabled[name])
		default:
			return false
		}
	}
	choices := map[string]string{}
	names := make([]string, 0)
	for _, values := range selection {
		for _, name := range ToStrings(values) {
			names = append(names, strings.TrimSpace(name))
		}
	}
	if copywriting := MapValue(config["copywriting"]); copywriting != nil {
		names = append(names, ToStrings(copywriting["copy_crawlers"])...)
	}
	for _, name := range names {
		if name == "" {
			continue
		}
		if retired, ok := retiredCrawlers[name]; ok {
			name = retired
		}
		if !builtIns[name] && !custom[name] {
			continue
		}
		if decision := decisions[name]; decision != nil && ToBool(decision["explicit"]) {
			choice := rawString(decision, "choice")
			if choice == "built_in" || choice == "custom" {
				choices[name] = choice
				continue
			}
		}
		if builtIns[name] && !disabled[name] {
			choices[name] = "built_in"
		} else if custom[name] {
			choices[name] = "custom"
		}
	}
	filtered := make(map[string]any, len(selection))
	warnings := map[string]bool{}
	for group, rawNames := range selection {
		values, ok := rawNames.([]any)
		if !ok {
			if stringsList, isStrings := rawNames.([]string); isStrings {
				values = make([]any, len(stringsList))
				for i, value := range stringsList {
					values[i] = value
				}
			} else {
				filtered[group] = rawNames
				continue
			}
		}
		selected := make([]any, 0, len(values))
		seen := map[string]bool{}
		sites := map[string]string{}
		for _, raw := range values {
			name, isString := raw.(string)
			if !isString {
				selected = append(selected, raw)
				continue
			}
			name = strings.TrimSpace(name)
			if replacement, ok := retiredCrawlers[name]; ok {
				if !available(replacement, choices) {
					warnings[fmt.Sprintf("爬虫 %s 已退役，替代来源 %s 不可用，已跳过。", name, replacement)] = true
					continue
				}
				name = replacement
			}
			if seen[name] || !available(name, choices) {
				continue
			}
			site := name
			if name == "javlibfix" {
				site = "javlib"
			}
			if existing, ok := sites[site]; ok {
				warnings[fmt.Sprintf("爬虫 %s 与 %s 使用同一站点，已保留排序靠前的 %s。", name, existing, existing)] = true
				continue
			}
			sites[site] = name
			selected = append(selected, name)
			seen[name] = true
		}
		filtered[group] = selected
	}
	warningList := make([]string, 0, len(warnings))
	for warning := range warnings {
		warningList = append(warningList, warning)
	}
	sort.Strings(warningList)
	if reflect.DeepEqual(filtered, selection) {
		return config, warningList
	}
	out := make(map[string]any, len(config))
	for key, value := range config {
		out[key] = value
	}
	newCrawler := make(map[string]any, len(crawler))
	for key, value := range crawler {
		newCrawler[key] = value
	}
	newCrawler["selection"] = filtered
	out["crawler"] = newCrawler
	return out, warningList
}

var retiredCrawlers = map[string]string{
	"javbus": "jabusfix", "javdb": "javdbfix", "airav": "airavfix", "jav321": "jav321fix",
}

var (
	crawlerNameRe  = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	crawlerSupport = map[string]bool{"base": true, "exceptions": true, "health": true, "mirrors": true, "parsing": true, "proxyfree": true, "translate": true}
)

func scanCrawlerDir(dir string) map[string]bool {
	out := map[string]bool{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return out
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".py") {
			continue
		}
		stem := strings.TrimSuffix(name, ".py")
		if !crawlerNameRe.MatchString(stem) || crawlerSupport[stem] {
			continue
		}
		if _, retired := retiredCrawlers[stem]; retired {
			continue
		}
		out[stem] = true
	}
	return out
}

// LoadPresetConfigDataWithOptions mirrors tasks._preset_config_data with
// injectable validation/crawler-selection hooks.
func LoadPresetConfigDataWithOptions(opts PresetConfigOptions, presetID string) (*PresetSnapshot, error) {
	dataDir := DataDirOrDefault(opts.DataDir)
	vendorDir := VendorDirOrDefault(opts.VendorDir)
	if strings.TrimSpace(presetID) == "" {
		presetID = "default"
	}
	if err := ensurePresetSeed(dataDir, vendorDir); err != nil {
		return nil, err
	}
	store := NewDataStore(dataDir)
	rawPresets, err := store.ReadJSON(FilePresets)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, errors.New("没有可用的刮削预设")
		}
		rawPresets = []any{}
	}
	presets, _ := rawPresets.([]any)
	findPreset := func(id string) map[string]any {
		for _, entry := range presets {
			item := asRawMap(entry)
			if item != nil && rawString(item, "id") == id {
				return item
			}
		}
		return nil
	}
	preset := findPreset(presetID)
	if preset == nil {
		preset = findPreset("default")
	}
	if preset == nil {
		return nil, errors.New("没有可用的刮削预设")
	}
	var presetData map[string]any
	if rawString(preset, "mode") == "yaml" {
		content := rawString(preset, "content")
		parsed, parseErr := ParseYAMLConfig(content)
		if parseErr != nil {
			return nil, fmt.Errorf("预设 YAML 格式错误: %v", parseErr)
		}
		if m, ok := parsed.(map[string]any); ok {
			presetData = m
		} else {
			presetData = map[string]any{}
		}
	} else {
		if m := MapValue(preset["form"]); m != nil {
			presetData = m
		} else {
			presetData = map[string]any{}
		}
	}
	presetData = MigrateTranslationEngines(presetData)
	data := MergeConfig(LoadBaseConfig(dataDir, vendorDir), presetData)
	var warnings []string
	if opts.CrawlerSelection != nil {
		data, warnings = opts.CrawlerSelection(data)
	} else {
		data, warnings = EffectiveCrawlerSelection(data, dataDir, vendorDir)
	}
	if opts.Validate != nil {
		if err := opts.Validate(data); err != nil {
			return nil, err
		}
	}
	return &PresetSnapshot{Config: data, Preset: preset, Warnings: warnings}, nil
}

// LoadPresetConfigData mirrors tasks._preset_config_data.
func LoadPresetConfigData(dataDir, vendorDir, presetID string) (*PresetSnapshot, error) {
	return LoadPresetConfigDataWithOptions(PresetConfigOptions{DataDir: dataDir, VendorDir: vendorDir}, presetID)
}

// writeTaskConfigFile writes task-config/<id>.yml atomically (temp+fsync+rename).
func writeTaskConfigFile(dataDir, taskID, content string) (string, error) {
	dir := filepath.Join(DataDirOrDefault(dataDir), DirTaskConfig)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(dir, taskID+".yml")
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", err
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return "", err
	}
	if _, err := f.WriteString(content); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return "", err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return "", err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	_ = dirSync(dir)
	return path, nil
}

// BuildTaskConfigFromSnapshot mirrors tasks._build_task_config: deep-copy the
// snapshot config, force scanner.input_directory/input_files/manual=false/
// skip_nfo_dir=false, and write data/task-config/<task_id>.yml.
func BuildTaskConfigFromSnapshot(dataDir, taskID, inputDirectory string, inputFiles []string, snapshot *PresetSnapshot, presetID, presetName string) (string, string, error) {
	if snapshot == nil || snapshot.Config == nil {
		return "", "", errors.New("没有可用的刮削预设")
	}
	data := deepCopyConfigMap(snapshot.Config)
	scanner, _ := data["scanner"].(map[string]any)
	if scanner == nil {
		scanner = map[string]any{}
		data["scanner"] = scanner
	}
	scanner["input_directory"] = inputDirectory
	if inputFiles == nil {
		scanner["input_files"] = nil
	} else {
		scanner["input_files"] = interfaceSlice(inputFiles)
	}
	scanner["manual"] = false
	scanner["skip_nfo_dir"] = false
	content, err := DumpYAML(data)
	if err != nil {
		return "", "", err
	}
	path, err := writeTaskConfigFile(dataDir, taskID, content)
	if err != nil {
		return "", "", err
	}
	name := strings.TrimSpace(presetName)
	if name == "" {
		name = snapshot.PresetName(presetID)
	}
	return path, name, nil
}

// BuildTaskConfig mirrors tasks._build_task_config with an optional snapshot
// (nil loads the preset config for presetID first).
func BuildTaskConfig(dataDir, vendorDir, taskID, inputDirectory, presetID string, inputFiles []string, snapshot *PresetSnapshot) (string, string, error) {
	if snapshot == nil {
		loaded, err := LoadPresetConfigData(dataDir, vendorDir, presetID)
		if err != nil {
			return "", "", err
		}
		snapshot = loaded
	}
	return BuildTaskConfigFromSnapshot(dataDir, taskID, inputDirectory, inputFiles, snapshot, presetID, "")
}

// CreateTaskOptions configures CreateTask (mirrors tasks.create_task fields).
type CreateTaskOptions struct {
	DataDir         string
	VendorDir       string
	PresetID        string
	PresetName      string
	BatchID         string
	Source          string
	ScheduleID      string
	TaskConcurrency int
	InputFiles      []string
	Snapshot        *PresetSnapshot
	Config          map[string]any
}

// CreateTask mirrors tasks.create_task for the scrape path: validates the
// input path/minimum size, writes data/task-config/<id>.yml through
// _build_task_config semantics, and returns the queued task map (persistence
// and enqueueing remain with the caller/Manager).
func CreateTask(inputDirectory string, opts CreateTaskOptions) (Task, error) {
	dataDir := DataDirOrDefault(opts.DataDir)
	vendorDir := VendorDirOrDefault(opts.VendorDir)
	presetID := strings.TrimSpace(opts.PresetID)
	if presetID == "" {
		presetID = "default"
	}
	snapshot := opts.Snapshot
	if snapshot == nil {
		if opts.Config != nil {
			preset := map[string]any{"id": presetID, "name": opts.PresetName}
			if strings.TrimSpace(opts.PresetName) == "" {
				preset["name"] = presetID
			}
			snapshot = &PresetSnapshot{Config: opts.Config, Preset: preset}
		} else {
			loaded, err := LoadPresetConfigData(dataDir, vendorDir, presetID)
			if err != nil {
				return nil, err
			}
			snapshot = loaded
		}
	}
	configData := snapshot.Config
	if configData == nil {
		configData = map[string]any{}
	}
	minimumSize, err := MinSizeBytes(configData)
	if err != nil {
		return nil, err
	}
	input := AbsPath(inputDirectory)
	info, statErr := os.Stat(input)
	if statErr != nil {
		return nil, errors.New("输入路径不存在")
	}
	if !info.IsDir() && !info.Mode().IsRegular() {
		return nil, errors.New("输入路径不是目录或文件")
	}
	var selected []string
	if len(opts.InputFiles) > 0 {
		selected = make([]string, 0, len(opts.InputFiles))
		for _, raw := range opts.InputFiles {
			item := AbsPath(raw)
			selected = append(selected, item)
			itemInfo, err := os.Stat(item)
			if err != nil || !itemInfo.Mode().IsRegular() {
				return nil, errors.New("分 P 文件不存在，请重新扫描目录")
			}
		}
	}
	if info.Mode().IsRegular() {
		candidates := selected
		if len(candidates) == 0 {
			candidates = []string{input}
		}
		passes := false
		for _, candidate := range candidates {
			if PassesMinimumSize(candidate, minimumSize, configData) {
				passes = true
				break
			}
		}
		if !passes {
			return nil, fmt.Errorf("影片文件小于预设的最小匹配文件大小，未创建任务（至少 %d 字节）", minimumSize)
		}
	}
	taskID := newTaskID()
	fileName := taskName(input)
	size := fileSize(input)
	var inputFilesValue any
	if len(selected) > 0 {
		size = 0
		for _, p := range selected {
			size += fileSize(p)
		}
		inputFilesValue = interfaceSlice(selected)
	}
	batchID := strings.TrimSpace(opts.BatchID)
	if batchID == "" {
		batchID = taskID
	}
	source := strings.TrimSpace(opts.Source)
	if source == "" {
		source = "manual"
	}
	concurrency := opts.TaskConcurrency
	if concurrency <= 0 {
		concurrency = snapshot.TaskConcurrency()
	}
	concurrency = ClampInt(concurrency, MinWorkers, MaxWorkers)
	presetName := strings.TrimSpace(opts.PresetName)
	if presetName == "" {
		presetName = snapshot.PresetName(presetID)
	}
	configPath, presetNameFromSnapshot, err := BuildTaskConfigFromSnapshot(dataDir, taskID, input, selectedOrNil(selected), snapshot, presetID, presetName)
	if err != nil {
		return nil, err
	}
	if presetNameFromSnapshot != "" {
		presetName = presetNameFromSnapshot
	}
	copywriting := configCopywriting(configData)
	fetch := copywriting != nil && ToBool(copywriting["fetch"])
	crawlers := CopyCrawlerNames(configData)
	task := Task{
		"id": taskID, "name": fileName, "file_name": fileName, "size_bytes": size,
		"input_directory": input, "input_files": inputFilesValue,
		"status": TaskQueued, "created_at": NowISO(), "started_at": nil, "finished_at": nil,
		"return_code": nil, "error": nil,
		"batch_id": batchID, "task_concurrency": concurrency,
		"source": source, "schedule_id": nullableString(opts.ScheduleID),
		"config_path": configPath, "preset_id": presetID, "preset_name": presetName,
		"copywriting_enabled":   fetch && len(crawlers) > 0,
		"copywriting_translate": copywriting != nil && ToBool(copywriting["translate"]),
		"copy_crawlers":         interfaceSlice(crawlers),
		"log_tail":              []any{"任务已排队: " + input},
	}
	return task, nil
}

func selectedOrNil(selected []string) []string {
	if len(selected) == 0 {
		return nil
	}
	return selected
}

// CleanTaskConfigs removes the whole task-config directory (misses/errors ignored).
func CleanTaskConfigs(dataDir string) error {
	folder := filepath.Join(DataDirOrDefault(dataDir), DirTaskConfig)
	return os.RemoveAll(folder)
}

// DiscardPrepared deletes generated task-config files for uncommitted prepared
// tasks (mirrors task_scans.discard_prepared).
func DiscardPrepared(prepared []Task, dataDir string) {
	folder := filepath.Join(DataDirOrDefault(dataDir), DirTaskConfig)
	for _, task := range prepared {
		configPath := task.String("config_path")
		if configPath == "" {
			continue
		}
		resolved, err := filepath.Abs(configPath)
		if err != nil || filepath.Dir(resolved) != folder {
			continue
		}
		_ = os.Remove(resolved)
	}
}
