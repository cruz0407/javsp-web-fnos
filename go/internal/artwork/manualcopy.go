package artwork

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// manualCopyStore mirrors javsp_web/manual_copy.py (data/manual-copy.json).
type manualCopyStore struct {
	s      *Service
	path   string
	fields []string
}

func newManualCopyStore(s *Service) *manualCopyStore {
	return &manualCopyStore{s: s, path: filepath.Join(s.dataDir, "manual-copy.json"), fields: []string{"title", "plot"}}
}

func (m *manualCopyStore) read() map[string]any {
	data, err := os.ReadFile(m.path)
	if err != nil {
		return map[string]any{}
	}
	out := readJSONBytes(data)
	if out == nil {
		return map[string]any{}
	}
	return out
}

func readJSONBytes(data []byte) map[string]any {
	var out map[string]any
	if err := jsonUnmarshal(data, &out); err != nil {
		return nil
	}
	return out
}

func (m *manualCopyStore) write(data map[string]any) error {
	keys := make([]string, 0, len(data))
	for key := range data {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	ordered := map[string]any{}
	for _, key := range keys {
		ordered[key] = data[key]
	}
	return writeJSONPretty(m.path, ordered, ".manual-copy-", false)
}

func manualIdentity(dvdid, cid any) string {
	value := strings.TrimSpace(stringOf(dvdid))
	if value == "" {
		value = strings.TrimSpace(stringOf(cid))
	}
	return strings.ToUpper(value)
}

func taskManualIdentity(task map[string]any, metadata map[string]any) string {
	override := mapValue(task, "metadata_override")
	meta := metadata
	if meta == nil {
		meta = manualTaskMetadata(task)
	}
	backfill := mapValue(task, "backfill")
	dvdid := ""
	if override != nil && pythonTruthy(override["dvdid"]) {
		dvdid = stringOf(override["dvdid"])
	} else if pythonTruthy(meta["dvdid"]) {
		dvdid = stringOf(meta["dvdid"])
	} else if backfill != nil {
		dvdid = stringOf(backfill["dvdid"])
	}
	return manualIdentity(dvdid, meta["cid"])
}

func (m *manualCopyStore) update(identity string, values map[string]any) map[string]any {
	cleaned := map[string]any{}
	for _, name := range m.fields {
		text := strings.TrimSpace(stringOf(values[name]))
		if text != "" {
			cleaned[name] = text
		}
	}
	if identity == "" || len(cleaned) == 0 {
		return map[string]any{}
	}
	data := m.read()
	record := map[string]any{}
	if existing := asMap(data[identity]); existing != nil {
		record = deepCopyMap(existing)
	}
	for k, v := range cleaned {
		record[k] = v
	}
	record["updated_at"] = nowISO()
	data[identity] = record
	_ = m.write(data)
	return record
}

func (m *manualCopyStore) remove(identity string, fields []string) map[string]any {
	if identity == "" {
		return map[string]any{}
	}
	data := m.read()
	existing := asMap(data[identity])
	if existing == nil {
		return map[string]any{}
	}
	record := deepCopyMap(existing)
	for _, field := range fields {
		delete(record, field)
	}
	hasField := false
	for _, name := range m.fields {
		if _, ok := record[name]; ok {
			hasField = true
		}
	}
	if !hasField {
		delete(data, identity)
	} else {
		record["updated_at"] = nowISO()
		data[identity] = record
	}
	_ = m.write(data)
	return record
}

// manualTaskMetadata mirrors tasks._manual_task_metadata.
func manualTaskMetadata(task map[string]any) map[string]any {
	progress := mapValue(task, "progress")
	metadata := mapValue(progress, "metadata")
	if len(metadata) == 0 {
		metadata = mapValue(legacyProgress(task), "metadata")
	}
	if metadata == nil {
		return map[string]any{}
	}
	return metadata
}

func effectiveManualValue(task map[string]any, metadata map[string]any, key string) string {
	if override := mapValue(task, "metadata_override"); override != nil {
		if value, ok := override[key]; ok {
			return stringOf(value)
		}
	}
	return stringOf(metadata[key])
}

// rememberManualCopy mirrors tasks._remember_manual_copy.
func (s *Service) rememberManualCopy(task map[string]any, values map[string]any) {
	identity := taskManualIdentity(task, nil)
	if identity == "" {
		return
	}
	changed := map[string]any{}
	var cleared []string
	for _, key := range []string{"title", "plot"} {
		value, ok := values[key]
		if !ok {
			continue
		}
		text := strings.TrimSpace(stringOf(value))
		if text != "" {
			changed[key] = text
		} else {
			cleared = append(cleared, key)
		}
	}
	store := newManualCopyStore(s)
	s.manualCopyMu.Lock()
	defer s.manualCopyMu.Unlock()
	if len(changed) > 0 {
		store.update(identity, changed)
	}
	if len(cleared) > 0 {
		store.remove(identity, cleared)
	}
}
