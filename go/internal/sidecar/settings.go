package sidecar

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// ConfigStore owns data/config.yml and presets.json read/write semantics
// (inventory §11.3 / server.py get_config & update_config).
type ConfigStore struct {
	DataDir   string
	VendorDir string
	// Validate is the integration seam for the JavSP config model (Python uses
	// pydantic Cfg; the coordinator wires an equivalent Go validator). When nil
	// only structural validation runs.
	Validate func(*OrderedMap) error
}

func NewConfigStore(dataDir, vendorDir string) *ConfigStore {
	return &ConfigStore{DataDir: dataDir, VendorDir: vendorDir}
}

func (s *ConfigStore) ConfigFile() string  { return filepath.Join(s.DataDir, "config.yml") }
func (s *ConfigStore) PresetsFile() string { return filepath.Join(s.DataDir, "presets.json") }
func (s *ConfigStore) lockFile() string    { return filepath.Join(s.DataDir, ".config.lock") }

// SeedData mirrors the config/presets part of storage.ensure_seed_data.
func (s *ConfigStore) SeedData() error {
	if _, err := os.Stat(s.ConfigFile()); os.IsNotExist(err) {
		source := filepath.Join(s.VendorDir, "config.yml")
		if data, err := os.ReadFile(source); err == nil {
			if err := WriteFileAtomic(s.ConfigFile(), data, 0o644); err != nil {
				return err
			}
		} else if err := WriteFileAtomic(s.ConfigFile(), []byte("scanner:\n  input_directory: null\n  manual: false\n"), 0o644); err != nil {
			return err
		}
	}
	if _, err := os.Stat(s.PresetsFile()); os.IsNotExist(err) {
		content, err := s.ReadConfig()
		if err != nil {
			return err
		}
		values, _ := ParseYAML(content)
		form := map[string]any{}
		if m, ok := values.(*OrderedMap); ok {
			form = m.ToMap()
		} else if m, ok := values.(map[string]any); ok {
			form = m
		}
		preset := []any{map[string]any{
			"id": "default", "name": "默认配置", "mode": "form", "content": content,
			"form": form, "created_at": "", "updated_at": "",
		}}
		payload, err := encodeJSONIndent(preset)
		if err != nil {
			return err
		}
		if err := WriteFileAtomic(s.PresetsFile(), payload, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// ReadConfig returns the raw config.yml content.
func (s *ConfigStore) ReadConfig() (string, error) {
	data, err := os.ReadFile(s.ConfigFile())
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// BaseConfig mirrors config_validation.load_base_config: vendor defaults merged
// with the local config.yml; malformed YAML on either side is ignored.
func (s *ConfigStore) BaseConfig() *OrderedMap {
	defaults := NewOrderedMap()
	if data, err := os.ReadFile(filepath.Join(s.VendorDir, "config.yml")); err == nil {
		if parsed, err := ParseConfigYAML(string(data)); err == nil {
			defaults = parsed
		}
	}
	local := NewOrderedMap()
	if data, err := os.ReadFile(s.ConfigFile()); err == nil {
		if parsed, err := ParseConfigYAML(string(data)); err == nil {
			local = parsed
		}
	}
	return MergeConfig(defaults, local)
}

// WriteConfig mirrors storage.write_config (temp .yml.tmp then replace, plus
// fsync + single-writer flock in Go).
func (s *ConfigStore) WriteConfig(content string) error {
	release, err := LockFile(s.lockFile())
	if err == nil {
		defer release()
	}
	return WriteFileAtomic(s.ConfigFile(), []byte(content), 0o644)
}

// GetConfig mirrors GET /api/config: returns raw content plus parsed mapping
// (or parsed {"_error": yaml_error_message}).
func (s *ConfigStore) GetConfig() (map[string]any, error) {
	if err := s.SeedData(); err != nil {
		return nil, err
	}
	content, err := s.ReadConfig()
	if err != nil {
		return nil, err
	}
	parsedValue, parseErr := ParseYAML(content)
	var parsed any
	if parseErr != nil {
		parsed = map[string]any{"_error": YAMLErrorMessage(parseErr, "")}
	} else if parsedValue == nil {
		parsed = NewOrderedMap()
	} else if m, ok := parsedValue.(*OrderedMap); ok {
		parsed = m
	} else {
		parsed = parsedValue
	}
	if m, ok := parsed.(*OrderedMap); ok {
		return map[string]any{"content": content, "parsed": m.ToMap(), "crawler_warnings": []any{}}, nil
	}
	if plain, ok := parsed.(map[string]any); ok {
		return map[string]any{"content": content, "parsed": plain}, nil
	}
	return map[string]any{"content": content, "parsed": parsed}, nil
}

// UpdateConfig mirrors PUT /api/config: parse YAML (Chinese error contract),
// require a top-level mapping, merge with base defaults, validate, then write
// the original submitted content.
func (s *ConfigStore) UpdateConfig(content string) error {
	parsedValue, err := ParseYAML(content)
	if err != nil {
		return errors.New(YAMLErrorMessage(err, ""))
	}
	parsed, ok := parsedValue.(*OrderedMap)
	if !ok {
		return errors.New("配置文件最外层应按“配置项: 内容”填写，不能是列表或一段普通文字")
	}
	merged := MergeConfig(s.BaseConfig(), parsed)
	if s.Validate != nil {
		if err := s.Validate(merged); err != nil {
			return err
		}
	}
	return s.WriteConfig(content)
}

// ValidateConfigData mirrors config_validation.validate_config_data's outer
// contract. Model-level validation is delegated to the injected Validate hook.
func (s *ConfigStore) ValidateConfigData(data any) error {
	switch t := data.(type) {
	case *OrderedMap:
		if s.Validate != nil {
			return s.Validate(t)
		}
		return nil
	case map[string]any:
		ordered, _ := toOrdered(t).(*OrderedMap)
		if s.Validate != nil && ordered != nil {
			return s.Validate(ordered)
		}
		return nil
	default:
		return errors.New("配置文件最外层应按“配置项: 内容”填写，不能填写列表或单个值")
	}
}

// ConfigHandlers exposes GET/PUT /api/config (admin authorization done by httpsrv).
type ConfigHandlers struct {
	Store *ConfigStore
}

func (h *ConfigHandlers) GetHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		payload, err := h.Store.GetConfig()
		if err != nil {
			writeError(w, http.StatusInternalServerError, "读取配置失败")
			return
		}
		writeJSON(w, http.StatusOK, payload)
	}
}

func (h *ConfigHandlers) PutHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		if err != nil {
			writeError(w, http.StatusBadRequest, "读取配置内容失败")
			return
		}
		var req struct {
			Content string `json:"content"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			writeError(w, http.StatusUnprocessableEntity, "填写内容不符合要求，请检查此项的格式和取值")
			return
		}
		if err := h.Store.UpdateConfig(req.Content); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

// CookieCloudStore persists data/cookiecloud.json (storage.get_cookiecloud_settings).
type CookieCloudStore struct {
	DataDir string
}

func NewCookieCloudStore(dataDir string) *CookieCloudStore {
	return &CookieCloudStore{DataDir: dataDir}
}

func (s *CookieCloudStore) path() string { return filepath.Join(s.DataDir, "cookiecloud.json") }

// Settings mirrors storage.get_cookiecloud_settings. The password is included
// only when includePassword is true.
func (s *CookieCloudStore) Settings(includePassword bool) CookieCloudSettings {
	defaults := CookieCloudSettings{CryptoType: "auto", SyncIntervalMinutes: 30}
	data, err := os.ReadFile(s.path())
	if err != nil {
		return defaults
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return defaults
	}
	apply := func(key string) string {
		if v, ok := raw[key]; ok && v != nil {
			return fmt.Sprint(v)
		}
		return ""
	}
	enabled, _ := raw["enabled"].(bool)
	out := CookieCloudSettings{
		Enabled: enabled, ServerURL: apply("server_url"), UUID: apply("uuid"),
		Password: apply("password"), CryptoType: apply("crypto_type"),
	}
	if out.CryptoType == "" {
		out.CryptoType = defaults.CryptoType
	}
	if v, ok := raw["sync_interval_minutes"].(float64); ok && v > 0 {
		out.SyncIntervalMinutes = int(v)
	} else if out.SyncIntervalMinutes == 0 {
		out.SyncIntervalMinutes = 30
	}
	if !includePassword {
		out.Password = ""
	}
	return out
}

// Save writes cookiecloud.json atomically (single writer).
func (s *CookieCloudStore) Save(settings CookieCloudSettings) error {
	payload := map[string]any{
		"enabled": settings.Enabled, "server_url": settings.ServerURL, "uuid": settings.UUID,
		"password": settings.Password, "crypto_type": settings.cryptoType(),
		"sync_interval_minutes": settings.intervalMinutes(),
	}
	data, err := encodeJSONIndent(payload)
	if err != nil {
		return err
	}
	return WriteFileAtomic(s.path(), data, 0o600)
}

// ValidateServerURL checks the CookieCloud server url prefix contract without
// leaking credentials.
func ValidateServerURL(value string) error {
	trimmed := strings.TrimSpace(value)
	if trimmed != "" && !strings.HasPrefix(trimmed, "http://") && !strings.HasPrefix(trimmed, "https://") {
		return errors.New("CookieCloud 服务地址必须以 http:// 或 https:// 开头")
	}
	return nil
}
