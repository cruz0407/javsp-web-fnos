package pathbrowse

import (
	"strings"
	"time"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/tasks"
)

// HistoryFileName is path_history.HISTORY_FILE_NAME.
const HistoryFileName = "path-history.json"

// AllowedHistoryKeys mirrors path_history.ALLOWED_KEYS.
var AllowedHistoryKeys = []string{"scrape", "schedule", "preset-output"}

// RecentLimit mirrors path_history.RECENT_LIMIT.
const RecentLimit = 5

// HistoryError is an invalid history request (path_history.HistoryError).
type HistoryError struct {
	Message string
}

func (e *HistoryError) Error() string { return e.Message }

func historyErr(message string) *HistoryError { return &HistoryError{Message: message} }

func dataStore(dataDir string) *tasks.DataStore {
	return tasks.NewDataStore(dataDir)
}

// readHistory mirrors path_history._read_all: missing or malformed files
// degrade to an empty object.
func readHistory(dataDir string) *pyjson.OrderedMap {
	raw, err := dataStore(dataDir).ReadBytes(HistoryFileName)
	if err != nil || len(raw) == 0 {
		return pyjson.NewOrderedMap()
	}
	parsed, err := pyjson.ParseJSON(raw)
	if err != nil {
		return pyjson.NewOrderedMap()
	}
	object, ok := parsed.(*pyjson.OrderedMap)
	if !ok || object == nil {
		return pyjson.NewOrderedMap()
	}
	return object
}

// writeHistory mirrors path_history._write_all: temp file + 0600 + replace,
// serialized through the A2 single-writer data store.
func writeHistory(dataDir string, payload *pyjson.OrderedMap) error {
	text, err := tasks.DumpJSONPretty(payload)
	if err != nil {
		return err
	}
	store := dataStore(dataDir)
	if err := store.WriteBytes(HistoryFileName, []byte(text)); err != nil {
		return err
	}
	if path := store.Path(HistoryFileName); path != "" {
		_ = chmodPrivate(path)
	}
	return nil
}

// LoadHistory mirrors path_history.load_history: every purpose for one
// account; an unknown or empty username yields an empty object.
func LoadHistory(dataDir, username string) *pyjson.OrderedMap {
	username = strings.TrimSpace(username)
	if username == "" {
		return pyjson.NewOrderedMap()
	}
	payload := readHistory(dataDir)
	account, ok := payload.Get(username)
	if object, isObject := account.(*pyjson.OrderedMap); ok && isObject && object != nil {
		return object
	}
	return pyjson.NewOrderedMap()
}

// normalizeHistory mirrors path_history._normalize.
func normalizeHistory(username, key, path string) (string, string, string, *HistoryError) {
	username = strings.TrimSpace(username)
	key = strings.TrimSpace(key)
	path = strings.TrimSpace(path)
	if username == "" {
		return "", "", "", historyErr("缺少用户名")
	}
	allowed := false
	for _, item := range AllowedHistoryKeys {
		if item == key {
			allowed = true
			break
		}
	}
	if !allowed {
		return "", "", "", historyErr("不支持的路径用途：" + key)
	}
	if path == "" {
		return "", "", "", historyErr("路径不能为空")
	}
	if len([]rune(path)) > 2048 {
		return "", "", "", historyErr("路径过长")
	}
	return username, key, path, nil
}

// RecordPath mirrors path_history.record_path and returns the new record
// {last, recent, updated_at}.
func RecordPath(dataDir, username, key, path string) (*pyjson.OrderedMap, *HistoryError) {
	username, key, path, normErr := normalizeHistory(username, key, path)
	if normErr != nil {
		return nil, normErr
	}
	payload := readHistory(dataDir)
	account, ok := payload.Get(username)
	accountMap, isObject := account.(*pyjson.OrderedMap)
	if !ok || !isObject || accountMap == nil {
		accountMap = pyjson.NewOrderedMap()
		payload.Set(username, accountMap)
	}
	record, hasRecord := accountMap.Get(key)
	recordMap, isRecord := record.(*pyjson.OrderedMap)
	if !hasRecord || !isRecord || recordMap == nil {
		recordMap = pyjson.NewOrderedMap()
	}
	recent := []any{}
	if previous, has := recordMap.Get("recent"); has {
		if list, isList := previous.([]any); isList {
			for _, item := range list {
				text, isText := item.(string)
				if isText && text != "" && text != path {
					recent = append(recent, text)
				}
			}
		}
	}
	recent = append([]any{path}, recent...)
	if len(recent) > RecentLimit {
		recent = recent[:RecentLimit]
	}
	updated := pyjson.NewOrderedMap().
		Set("last", path).
		Set("recent", recent).
		Set("updated_at", time.Now().UnixMilli())
	accountMap.Set(key, updated)
	if err := writeHistory(dataDir, payload); err != nil {
		return nil, historyErr("路径历史保存失败：" + err.Error())
	}
	return updated, nil
}
