// Package presets ports the preset repository and the preset/network
// connectivity endpoints that stayed 501 stubs after A5 (item 189 phase B4c):
//
//   - storage.list_presets/get_preset/save_preset/delete_preset on
//     data/presets.json plus ensure_seed_data's default preset
//   - server.py GET/POST/PUT/DELETE /api/presets with the exact
//     _prepare_preset / _public_preset / _operator_preset payload shapes
//     (credential redaction for non-admin callers)
//   - effective_crawler_selection (retired-name migration, same-site collapse,
//     same-name version decisions) shared by every preset view
//   - POST /api/presets/network/proxy-test (exit-region preflight)
//   - POST /api/presets/network/flaresolverr-test (flaresolverr.health)
//
// The package only imports the exported A1/A2/B2 surfaces (httpsrv YAML +
// validation helpers, tasks single-writer store, crawlerconfig resolution,
// sidecar FlareSolverr helpers) and never edits them. The coordinator mounts it
// with RegisterRoutes(mux, deps); the frozen-route auth level is applied
// through Deps.Guard (wire.App.guard).
package presets

import (
	"sync"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/tasks"
)

// File names under DATA_DIR (storage.PRESETS_FILE / CONFIG_FILE).
const (
	PresetsFileName = "presets.json"
	ConfigFileName  = "config.yml"
	CrawlersDirName = "crawlers"
)

// Store owns data/presets.json and the base config view
// (vendor defaults merged with data/config.yml).
type Store struct {
	DataDir   string
	VendorDir string
	data      *tasks.DataStore
	mu        sync.Mutex
}

// NewStore builds the preset store.
func NewStore(dataDir, vendorDir string) *Store {
	if dataDir == "" {
		dataDir = "data"
	}
	return &Store{DataDir: dataDir, VendorDir: vendorDir, data: tasks.NewDataStore(dataDir)}
}

func (s *Store) configPath() string  { return s.data.Path(ConfigFileName) }
func (s *Store) presetsPath() string { return s.data.Path(PresetsFileName) }

func fileExists(path string) bool {
	info, err := statFile(path)
	return err == nil && !info.IsDir()
}

// EnsureSeed mirrors storage.ensure_seed_data's preset slice: it materializes
// data/config.yml (from the bundled vendor config when present) and the
// default preset. Account and task seeding stays with A1/A2.
func (s *Store) EnsureSeed() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ensureSeedLocked()
}

func (s *Store) ensureSeedLocked() error {
	if !fileExists(s.configPath()) {
		content := "scanner:\n  input_directory: null\n  manual: false\n"
		if raw, err := readFile(s.VendorConfigPath()); err == nil {
			content = string(raw)
		}
		if err := s.data.WriteText(ConfigFileName, content); err != nil {
			return err
		}
	}
	if !fileExists(s.presetsPath()) {
		content, err := s.data.ReadText(ConfigFileName)
		if err != nil {
			content = ""
		}
		form := parseConfigYAML(content)
		now := tasks.NowISO()
		preset := pyjson.NewOrderedMap().
			Set("id", "default").
			Set("name", "默认配置").
			Set("mode", "form").
			Set("content", content).
			Set("form", form).
			Set("created_at", now).
			Set("updated_at", now)
		if err := s.writePresets([]any{preset}); err != nil {
			return err
		}
	}
	return nil
}

// VendorConfigPath is vendor/JavSP/config.yml.
func (s *Store) VendorConfigPath() string {
	if s.VendorDir == "" {
		return ""
	}
	return joinPath(s.VendorDir, "config.yml")
}

// readPresets mirrors storage._read_json(PRESETS_FILE, []).
func (s *Store) readPresets() []any {
	raw, err := s.data.ReadBytes(PresetsFileName)
	if err != nil || len(raw) == 0 {
		return []any{}
	}
	parsed, err := pyjson.ParseJSON(raw)
	if err != nil {
		return []any{}
	}
	list, ok := parsed.([]any)
	if !ok {
		return []any{}
	}
	return list
}

func (s *Store) writePresets(presets []any) error {
	text, err := tasks.DumpJSONPretty(presets)
	if err != nil {
		return err
	}
	return s.data.WriteBytes(PresetsFileName, []byte(text))
}

// ListPresets mirrors storage.list_presets: newest first (reversed file order).
func (s *Store) ListPresets() []*pyjson.OrderedMap {
	if err := s.EnsureSeed(); err != nil {
		return nil
	}
	s.mu.Lock()
	items := s.readPresets()
	s.mu.Unlock()
	out := make([]*pyjson.OrderedMap, 0, len(items))
	for index := len(items) - 1; index >= 0; index-- {
		if entry, ok := items[index].(*pyjson.OrderedMap); ok && entry != nil {
			out = append(out, entry)
		}
	}
	return out
}

// GetPreset mirrors storage.get_preset.
func (s *Store) GetPreset(presetID string) *pyjson.OrderedMap {
	if err := s.EnsureSeed(); err != nil {
		return nil
	}
	s.mu.Lock()
	items := s.readPresets()
	s.mu.Unlock()
	for _, item := range items {
		entry, ok := item.(*pyjson.OrderedMap)
		if !ok || entry == nil {
			continue
		}
		if id, _ := entry.Get("id"); id == presetID {
			return entry
		}
	}
	return nil
}

// SavePreset mirrors storage.save_preset: drop any same-id entry, append, write.
func (s *Store) SavePreset(preset *pyjson.OrderedMap) error {
	if err := s.EnsureSeed(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	items := s.readPresets()
	id, _ := preset.Get("id")
	filtered := make([]any, 0, len(items)+1)
	for _, item := range items {
		entry, ok := item.(*pyjson.OrderedMap)
		if !ok {
			filtered = append(filtered, item)
			continue
		}
		if existing, _ := entry.Get("id"); existing == id {
			continue
		}
		filtered = append(filtered, item)
	}
	filtered = append(filtered, preset)
	return s.writePresets(filtered)
}

// DeletePreset mirrors storage.delete_preset: the default preset is protected
// and a missing id reports false.
func (s *Store) DeletePreset(presetID string) bool {
	if err := s.EnsureSeed(); err != nil {
		return false
	}
	if presetID == "default" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	items := s.readPresets()
	filtered := make([]any, 0, len(items))
	for _, item := range items {
		entry, ok := item.(*pyjson.OrderedMap)
		if !ok {
			filtered = append(filtered, item)
			continue
		}
		if id, _ := entry.Get("id"); id == presetID {
			continue
		}
		filtered = append(filtered, item)
	}
	if len(filtered) == len(items) {
		return false
	}
	return s.writePresets(filtered) == nil
}

// ConfigContent mirrors storage.read_config.
func (s *Store) ConfigContent() string {
	if err := s.EnsureSeed(); err != nil {
		return ""
	}
	content, err := s.data.ReadText(ConfigFileName)
	if err != nil {
		return ""
	}
	return content
}

// BaseConfig mirrors config_validation.load_base_config: bundled defaults
// merged with the local config file (merge_config).
func (s *Store) BaseConfig() *pyjson.OrderedMap {
	defaults := pyjson.NewOrderedMap()
	if raw, err := readFile(s.VendorConfigPath()); err == nil {
		if parsed := parseConfigYAML(string(raw)); parsed != nil {
			defaults = parsed
		}
	}
	local := pyjson.NewOrderedMap()
	if parsed := parseConfigYAML(s.ConfigContent()); parsed != nil {
		local = parsed
	}
	return mergeConfig(defaults, local)
}
