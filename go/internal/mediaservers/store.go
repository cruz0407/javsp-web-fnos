package mediaservers

import (
	"crypto/rand"
	"encoding/hex"
	"strings"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/httpsrv"
	"javsp-go/internal/tasks"
)

// Store owns data/media-servers.json and reads data/path-mappings.json through
// the A2 single-writer DataStore.
type Store struct {
	data    *tasks.DataStore
	dataDir string
	uuid    func() string
	shortID func() string
}

// PathMapping is one data/path-mappings.json entry.
type PathMapping struct {
	ID         string
	SourcePath string
	TargetPath string
}

// NewStore builds a store over dataDir.
func NewStore(dataDir string, data *tasks.DataStore) *Store {
	if data == nil {
		data = tasks.NewDataStore(dataDir)
	}
	return &Store{
		data:    data,
		dataDir: dataDir,
		uuid:    func() string { return randomHex(16) },
		shortID: func() string { return randomHex(6) },
	}
}

func randomHex(bytesLen int) string {
	buf := make([]byte, bytesLen)
	if _, err := rand.Read(buf); err != nil {
		for i := range buf {
			buf[i] = byte(i + 1)
		}
	}
	return hex.EncodeToString(buf)
}

// normalizeMediaServer mirrors storage._normalize_media_server.
func normalizeMediaServer(item map[string]any) *Server {
	if item == nil {
		return nil
	}
	id := strings.TrimSpace(strOrEmpty(item["id"]))
	name := strings.TrimSpace(strOrEmpty(item["name"]))
	urlText := strings.TrimRight(strings.TrimSpace(strOrEmpty(item["url"])), "/")
	serverType := strings.ToLower(strings.TrimSpace(strOrEmptyOr(item["type"], "emby")))
	if id == "" || name == "" || urlText == "" || (serverType != "emby" && serverType != "jellyfin") {
		return nil
	}
	delayValue := intValue(item["auto_scan_delay"])
	if delayValue < 0 {
		delayValue = 0
	}
	if delayValue > 86400 {
		delayValue = 86400
	}
	delay := int(delayValue)
	libraries := make([]string, 0)
	if rawLibraries, ok := item["libraries"]; ok && rawLibraries != nil {
		if list, isList := rawLibraries.([]any); isList {
			for _, value := range list {
				text := strValue(value)
				if strings.TrimSpace(text) != "" {
					libraries = append(libraries, text)
				}
			}
		}
	}
	return &Server{
		ID:            id,
		Name:          name,
		Type:          serverType,
		URL:           urlText,
		ExternalURL:   strings.TrimRight(strings.TrimSpace(strOrEmpty(item["external_url"])), "/"),
		APIKey:        strings.TrimSpace(strOrEmpty(item["api_key"])),
		AutoScan:      pyjson.Truthy(item["auto_scan"]),
		AutoScanDelay: delay,
		Libraries:     libraries,
	}
}

// strOrEmptyOr mirrors str(value or fallback) when the key is missing or falsy.
func strOrEmptyOr(value any, fallback string) string {
	if !pyjson.Truthy(value) {
		return fallback
	}
	if text, ok := value.(string); ok {
		return text
	}
	return strValue(value)
}

// ListMediaServers mirrors storage.list_media_servers.
func (s *Store) ListMediaServers() []Server {
	value, err := s.data.ReadJSON(tasks.FileMediaServers)
	if err != nil {
		return []Server{}
	}
	var source []any
	switch stored := value.(type) {
	case map[string]any:
		if list, ok := stored["servers"].([]any); ok {
			source = list
		}
	case []any:
		source = stored
	}
	out := make([]Server, 0, len(source))
	for _, entry := range source {
		item, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		if normalized := normalizeMediaServer(item); normalized != nil {
			out = append(out, *normalized)
		}
	}
	return out
}

// SaveMediaServers mirrors storage.save_media_servers.
func (s *Store) SaveMediaServers(servers []Server) error {
	rows := make([]any, 0, len(servers))
	for _, server := range servers {
		libraries := server.Libraries
		if libraries == nil {
			libraries = []string{}
		}
		rows = append(rows, httpsrv.NewOrderedMap().
			Set("id", server.ID).
			Set("name", server.Name).
			Set("type", server.Type).
			Set("url", server.URL).
			Set("external_url", server.ExternalURL).
			Set("api_key", server.APIKey).
			Set("auto_scan", server.AutoScan).
			Set("auto_scan_delay", server.AutoScanDelay).
			Set("libraries", libraries))
	}
	return s.data.WriteJSON(tasks.FileMediaServers, httpsrv.NewOrderedMap().Set("servers", rows))
}

// ListPathMappings mirrors storage.list_path_mappings (read-only here).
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

// httpsrvPathMappings exposes the parsed data/path-mappings.json in the shape
// httpsrv LibrarySources uses, so the coordinator can reuse one read.
func (s *Store) httpsrvPathMappings() []httpsrv.PathMapping {
	mappings := s.ListPathMappings()
	out := make([]httpsrv.PathMapping, 0, len(mappings))
	for _, mapping := range mappings {
		out = append(out, httpsrv.PathMapping{SourcePath: mapping.SourcePath, TargetPath: mapping.TargetPath})
	}
	return out
}
