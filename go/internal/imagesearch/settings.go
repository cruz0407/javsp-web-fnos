package imagesearch

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// SettingsFile is the explicit enable switch for the image-search feature.
// New installs and upgrades that have no such file stay disabled: the absence
// of explicit configuration is never treated as enabled. An explicit choice
// (enabled true or false) is persisted here and survives restarts.
const SettingsFile = "image-search-settings.json"

// Settings is the persisted feature switch.
type Settings struct {
	Enabled bool `json:"enabled"`
}

// SettingsStore reads and atomically writes data/image-search-settings.json.
type SettingsStore struct {
	path string
}

// NewSettingsStore resolves the settings path under dataDir.
func NewSettingsStore(dataDir string) *SettingsStore {
	return &SettingsStore{path: filepath.Join(resolveDataDir(dataDir), SettingsFile)}
}

// Path returns the settings file location.
func (s *SettingsStore) Path() string { return s.path }

// Load returns the persisted choice. A missing file, malformed JSON or a
// missing/non-boolean enabled field all mean disabled (default off).
func (s *SettingsStore) Load() Settings {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return Settings{}
	}
	object := map[string]any{}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if err := dec.Decode(&object); err != nil || object == nil {
		return Settings{}
	}
	enabled, ok := object["enabled"].(bool)
	if !ok {
		return Settings{}
	}
	return Settings{Enabled: enabled}
}

// Save writes the explicit choice atomically (temp file + rename).
func (s *SettingsStore) Save(enabled bool) error {
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(Settings{Enabled: enabled}, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp, err := os.CreateTemp(dir, ".image-search-settings-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		cleanup()
		return err
	}
	return nil
}

// resolveDataDir mirrors NewIndex's data directory resolution.
func resolveDataDir(dataDir string) string {
	if dataDir == "" {
		dataDir = os.Getenv("JAVSP_WEB_DATA_DIR")
	}
	if dataDir == "" {
		dataDir = "data"
	}
	if abs, err := filepath.Abs(dataDir); err == nil {
		dataDir = abs
	}
	return dataDir
}
