package fnos

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"javsp-go/internal/contracts/pyjson"
)

// HistoryFile mirrors fnos_bridge.history's data/fnos_sync_history.json.
const HistoryFile = "fnos_sync_history.json"

const (
	historyMaxRuns    = 20
	historyMaxResults = 200
)

var historyMu sync.Mutex

// HistoryPath returns the durable run history path for one data directory.
func HistoryPath(dataDir string) string {
	return filepath.Join(dataDir, HistoryFile)
}

// LoadHistoryRuns mirrors fnos_bridge.history.load_runs: a JSON list of run
// records (dicts with a non-empty id), newest first, capped at 20. A missing
// file is an empty list; malformed JSON is an error the caller logs like
// manager.history does.
func LoadHistoryRuns(dataDir string) ([]*pyjson.OrderedMap, error) {
	historyMu.Lock()
	defer historyMu.Unlock()
	return loadHistoryRunsLocked(dataDir)
}

func loadHistoryRunsLocked(dataDir string) ([]*pyjson.OrderedMap, error) {
	data, err := os.ReadFile(HistoryPath(dataDir))
	if errors.Is(err, os.ErrNotExist) {
		return []*pyjson.OrderedMap{}, nil
	}
	if err != nil {
		return nil, err
	}
	parsed, err := pyjson.ParseJSON(data)
	if err != nil {
		return nil, err
	}
	items, ok := parsed.([]any)
	if !ok {
		return []*pyjson.OrderedMap{}, nil
	}
	out := make([]*pyjson.OrderedMap, 0, len(items))
	for _, item := range items {
		obj, ok := item.(*pyjson.OrderedMap)
		if !ok {
			continue
		}
		id, ok := obj.Get("id")
		if !ok {
			continue
		}
		if text, ok := id.(string); !ok || text == "" {
			continue
		}
		out = append(out, obj)
		if len(out) == historyMaxRuns {
			break
		}
	}
	return out, nil
}

// AppendHistoryRun mirrors fnos_bridge.history.append_run: it adds a UUID hex
// id, truncates results to 200 while recording results_total, prepends the
// record to the persisted history and keeps at most 20 runs. The returned
// record is the one Python stores in BridgeManager._last_run / status.last_run.
func AppendHistoryRun(dataDir string, summary *Summary) (*pyjson.OrderedMap, error) {
	if summary == nil {
		return nil, errors.New("fnos: nil summary")
	}
	historyMu.Lock()
	defer historyMu.Unlock()
	rows, err := loadHistoryRunsLocked(dataDir)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(summary)
	if err != nil {
		return nil, err
	}
	parsed, err := pyjson.ParseJSON(raw)
	if err != nil {
		return nil, err
	}
	record, ok := parsed.(*pyjson.OrderedMap)
	if !ok {
		return nil, errors.New("fnos: summary is not an object")
	}
	results := []any{}
	if value, ok := record.Get("results"); ok {
		if list, ok := value.([]any); ok {
			results = list
		}
	}
	total := len(results)
	if len(results) > historyMaxResults {
		results = results[:historyMaxResults]
	}
	record.Set("id", uuidHex4())
	record.Set("results", results)
	record.Set("results_total", total)
	rows = append([]*pyjson.OrderedMap{record}, rows...)
	if len(rows) > historyMaxRuns {
		rows = rows[:historyMaxRuns]
	}
	items := make([]any, len(rows))
	for index, row := range rows {
		items[index] = row
	}
	payload, err := pyjson.DumpPretty(items)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, err
	}
	path := HistoryPath(dataDir)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, payload, 0o644); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return nil, err
	}
	return record, nil
}

func uuidHex4() string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		// crypto/rand failure is practically unreachable; keep the id non-empty
		// and unique enough for the history record shape.
		return fmt.Sprintf("%032x", time.Now().UnixNano())
	}
	raw[6] = (raw[6] & 0x0f) | 0x40
	raw[8] = (raw[8] & 0x3f) | 0x80
	return hex.EncodeToString(raw[:])
}
