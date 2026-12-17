package pathbrowse

import (
	"crypto/rand"
	"encoding/hex"
	"strings"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/tasks"
)

// PathMappingsFileName is storage.PATH_MAPPINGS_FILE's base name.
const PathMappingsFileName = "path-mappings.json"

func randomHex(bytes int) string {
	buf := make([]byte, bytes)
	if _, err := rand.Read(buf); err != nil {
		return strings.Repeat("0", bytes*2)
	}
	return hex.EncodeToString(buf)
}

// ListPathMappings mirrors storage.list_path_mappings: entries missing either
// side are dropped, ids are preserved or generated (token_hex(8)).
func ListPathMappings(dataDir string) []any {
	raw, err := dataStore(dataDir).ReadBytes(PathMappingsFileName)
	if err != nil || len(raw) == 0 {
		return []any{}
	}
	parsed, err := pyjson.ParseJSON(raw)
	if err != nil {
		return []any{}
	}
	source := []any{}
	switch value := parsed.(type) {
	case []any:
		source = value
	case *pyjson.OrderedMap:
		if value != nil {
			if item, ok := value.Get("mappings"); ok {
				if list, isList := item.([]any); isList {
					source = list
				}
			}
		}
	}
	mappings := []any{}
	for _, item := range source {
		entry, ok := item.(*pyjson.OrderedMap)
		if !ok || entry == nil {
			continue
		}
		sourceValue, _ := entry.Get("source_path")
		targetValue, _ := entry.Get("target_path")
		sourcePath := strings.TrimSpace(scalarText(sourceValue))
		targetPath := strings.TrimSpace(scalarText(targetValue))
		if sourcePath == "" || targetPath == "" {
			continue
		}
		idValue, _ := entry.Get("id")
		id := scalarText(idValue)
		if id == "" {
			id = randomHex(8)
		}
		mappings = append(mappings, pyjson.NewOrderedMap().
			Set("id", id).Set("source_path", sourcePath).Set("target_path", targetPath))
	}
	return mappings
}

// scalarText mirrors Python's str(value or "") for the stored id fields.
func scalarText(value any) string {
	if value == nil {
		return ""
	}
	switch v := value.(type) {
	case string:
		return v
	case bool:
		if !v {
			return ""
		}
		return "True"
	default:
		return pyjson.DumpString(v)
	}
}

// SavePathMappings mirrors storage.save_path_mappings ({"mappings": [...]} with
// ensure_ascii=False, indent=2).
func SavePathMappings(dataDir string, mappings []any) error {
	payload := pyjson.NewOrderedMap().Set("mappings", mappings)
	text, err := tasks.DumpJSONPretty(payload)
	if err != nil {
		return err
	}
	return dataStore(dataDir).WriteBytes(PathMappingsFileName, []byte(text))
}
