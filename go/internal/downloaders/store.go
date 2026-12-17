package downloaders

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"strings"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/tasks"
)

// Store owns the data/ JSON files of the downloader subsystem:
// qbittorrent.json, qbittorrent-management.json, path-mappings.json and the
// presets.json existence check. Reads/writes go through the A2 single writer.
type Store struct {
	data      *tasks.DataStore
	dataDir   string
	vendorDir string
	uuid      func() string
	shortID   func() string
}

// NewStore builds a store over dataDir. uuid/shortID can be overridden in tests.
func NewStore(dataDir, vendorDir string, data *tasks.DataStore) *Store {
	if data == nil {
		data = tasks.NewDataStore(dataDir)
	}
	return &Store{
		data:      data,
		dataDir:   dataDir,
		vendorDir: vendorDir,
		uuid:      func() string { return randomHex(16) },
		shortID:   func() string { return randomHex(6) },
	}
}

func randomHex(bytesLen int) string {
	buf := make([]byte, bytesLen)
	if _, err := rand.Read(buf); err != nil {
		// Extremely unlikely; fall back to a fixed-length literal so IDs stay valid.
		for i := range buf {
			buf[i] = byte(i + 1)
		}
	}
	return hex.EncodeToString(buf)
}

// mapValue mirrors `isinstance(x, dict)` for JSON values decoded by
// encoding/json (map[string]any) or pyjson (*OrderedMap).
func mapValue(value any) map[string]any {
	switch v := value.(type) {
	case map[string]any:
		return v
	case *pyjson.OrderedMap:
		if v == nil {
			return nil
		}
		out := map[string]any{}
		for _, key := range v.Keys() {
			item, _ := v.Get(key)
			out[key] = item
		}
		return out
	default:
		return nil
	}
}

func listValue(value any) ([]any, bool) {
	list, ok := value.([]any)
	return list, ok
}

func stringValue(value any) string {
	if value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	return pyStr(value)
}

// normalizeDownloader mirrors storage._normalize_downloader.
func normalizeDownloader(item map[string]any) *Settings {
	if item == nil {
		return nil
	}
	id := strings.TrimSpace(stringValue(item["id"]))
	url := strings.TrimSpace(stringValue(item["url"]))
	if id == "" || url == "" {
		return nil
	}
	rawName := any("qBittorrent")
	if value, ok := item["name"]; ok && pyjson.Truthy(value) {
		rawName = value
	}
	name := strings.TrimSpace(stringValue(rawName))
	if name == "" {
		name = "qBittorrent"
	}
	return &Settings{
		ID:       id,
		Name:     name,
		Type:     "qbittorrent",
		URL:      strings.TrimRight(url, "/"),
		Username: stringValue(item["username"]),
		Password: stringValue(item["password"]),
	}
}

// ListDownloaders mirrors storage.list_downloaders, including the upgrade of
// the original single-connection format.
func (s *Store) ListDownloaders() []Settings {
	stored, err := s.data.ReadJSON(tasks.FileQbittorrent)
	if err != nil {
		return []Settings{}
	}
	root, ok := stored.(map[string]any)
	var source []any
	if ok {
		if list, isList := root["downloaders"].([]any); isList {
			source = list
		} else if pyjson.Truthy(root["url"]) {
			single := map[string]any{}
			for key, value := range root {
				single[key] = value
			}
			if !pyjson.Truthy(single["id"]) {
				single["id"] = "qbittorrent-default"
			}
			if !pyjson.Truthy(single["name"]) {
				single["name"] = "qBittorrent"
			}
			source = []any{single}
		}
	}
	out := make([]Settings, 0, len(source))
	for _, entry := range source {
		item, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		if normalized := normalizeDownloader(item); normalized != nil {
			out = append(out, *normalized)
		}
	}
	return out
}

// SaveDownloaders mirrors storage.save_downloaders.
func (s *Store) SaveDownloaders(downloaders []Settings) error {
	rows := make([]any, 0, len(downloaders))
	for _, item := range downloaders {
		rows = append(rows, httpsrvOrdered(
			"id", item.ID,
			"name", item.Name,
			"type", "qbittorrent",
			"url", item.URL,
			"username", item.Username,
			"password", item.Password,
		))
	}
	return s.data.WriteJSON(tasks.FileQbittorrent, httpsrvOrdered("downloaders", rows))
}

// SaveQbittorrentSettings mirrors storage.save_qbittorrent_settings: replace
// the primary downloader (or create one).
func (s *Store) SaveQbittorrentSettings(settings Settings) error {
	current := s.ListDownloaders()
	item := map[string]any{
		"id":       settings.ID,
		"name":     settings.Name,
		"type":     settings.Type,
		"url":      settings.URL,
		"username": settings.Username,
		"password": settings.Password,
	}
	if !pyjson.Truthy(item["id"]) && len(current) > 0 {
		item["id"] = current[0].ID
	}
	if !pyjson.Truthy(item["id"]) {
		item["id"] = "qbittorrent-default"
	}
	if !pyjson.Truthy(item["name"]) && len(current) > 0 {
		item["name"] = current[0].Name
	}
	if !pyjson.Truthy(item["name"]) {
		item["name"] = "qBittorrent"
	}
	replacement := normalizeDownloader(item)
	if replacement != nil {
		if len(current) > 0 {
			current[0] = *replacement
		} else {
			current = []Settings{*replacement}
		}
	}
	return s.SaveDownloaders(current)
}

// GetQbittorrentManagement mirrors storage.get_qbittorrent_management. The
// returned ordered object preserves the saved file spelling (numbers keep
// their int/float literal).
func (s *Store) GetQbittorrentManagement() *pyjson.OrderedMap {
	raw, err := s.data.ReadBytes(tasks.FileQbittorrentManage)
	if err != nil {
		return pyjson.NewOrderedMap()
	}
	parsed, err := pyjson.ParseJSON(raw)
	if err != nil {
		return pyjson.NewOrderedMap()
	}
	if obj, ok := parsed.(*pyjson.OrderedMap); ok {
		return obj
	}
	return pyjson.NewOrderedMap()
}

// SaveQbittorrentManagement mirrors storage.save_qbittorrent_management.
func (s *Store) SaveQbittorrentManagement(settings *pyjson.OrderedMap) error {
	return s.data.WriteJSON(tasks.FileQbittorrentManage, settings)
}

// PathMapping is one data/path-mappings.json entry.
type PathMapping struct {
	ID         string
	SourcePath string
	TargetPath string
}

// ListPathMappings mirrors storage.list_path_mappings.
func (s *Store) ListPathMappings() []PathMapping {
	raw, err := s.data.ReadBytes(tasks.FilePathMappings)
	if err != nil {
		return []PathMapping{}
	}
	parsed, err := pyjson.ParseJSON(raw)
	if err != nil {
		return []PathMapping{}
	}
	var source []any
	switch value := parsed.(type) {
	case *pyjson.OrderedMap:
		if list, ok := value.Get("mappings"); ok {
			if entries, isList := list.([]any); isList {
				source = entries
			}
		}
	case []any:
		source = value
	}
	out := make([]PathMapping, 0, len(source))
	for _, entry := range source {
		item, ok := entry.(*pyjson.OrderedMap)
		if !ok {
			continue
		}
		sourcePath := strings.TrimSpace(item.String("source_path"))
		targetPath := strings.TrimSpace(item.String("target_path"))
		if sourcePath == "" || targetPath == "" {
			continue
		}
		id := item.String("id")
		if id == "" {
			id = randomHex(8)
		}
		out = append(out, PathMapping{ID: id, SourcePath: sourcePath, TargetPath: targetPath})
	}
	return out
}

// PresetExists mirrors storage.get_preset truthiness.
func (s *Store) PresetExists(presetID string) bool {
	exists, err := s.findPreset(presetID)
	if err == nil {
		return exists
	}
	if !errors.Is(err, os.ErrNotExist) {
		return false
	}
	// Seed data/presets.json from vendor config like storage.ensure_seed_data.
	if _, seedErr := tasks.LoadPresetConfigData(s.dataDir, s.vendorDir, "default"); seedErr != nil {
		return false
	}
	exists, _ = s.findPreset(presetID)
	return exists
}

func (s *Store) findPreset(presetID string) (bool, error) {
	value, err := s.data.ReadJSON(tasks.FilePresets)
	if err != nil {
		return false, err
	}
	list, _ := value.([]any)
	for _, entry := range list {
		item, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		if id, ok := item["id"].(string); ok && id == presetID {
			return true, nil
		}
	}
	return false, nil
}

// httpsrvOrdered builds an ordered object from alternating key/value pairs.
func httpsrvOrdered(pairs ...any) *pyjson.OrderedMap {
	obj := pyjson.NewOrderedMap()
	for i := 0; i+1 < len(pairs); i += 2 {
		key, _ := pairs[i].(string)
		obj.Set(key, pairs[i+1])
	}
	return obj
}
