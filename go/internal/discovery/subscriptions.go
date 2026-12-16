package discovery

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"javsp-go/internal/sidecar"
)

// SubscriptionCheckInterval mirrors subscriptions.CHECK_INTERVAL (6h).
const SubscriptionCheckInterval = 6 * 3600.0

// SubscriptionCatalog resolves film/actor subscription feeds.
type SubscriptionCatalog interface {
	Actor(value string) ([]map[string]any, error)
	Film(value string) ([]map[string]any, error)
}

// Subscriptions mirrors subscriptions.Subscriptions (data/subscriptions.json).
type Subscriptions struct {
	Path    string
	Catalog SubscriptionCatalog
	Clock   func() float64
	lock    sync.Mutex
	pending map[string]bool
	running bool
}

func NewSubscriptions(path string, catalog SubscriptionCatalog) *Subscriptions {
	return &Subscriptions{
		Path: path, Catalog: catalog,
		Clock:   func() float64 { return float64(time.Now().UnixNano()) / 1e9 },
		pending: map[string]bool{},
	}
}

func (s *Subscriptions) now() float64 {
	if s.Clock != nil {
		return s.Clock()
	}
	return float64(time.Now().UnixNano()) / 1e9
}

func (s *Subscriptions) readLocked() (map[string]map[string]any, error) {
	data, err := os.ReadFile(s.Path)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]map[string]any{}, nil
		}
		return nil, err
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	out := map[string]map[string]any{}
	for id, value := range raw {
		if row, ok := value.(map[string]any); ok {
			out[id] = row
		}
	}
	return out, nil
}

func (s *Subscriptions) writeLocked(records map[string]map[string]any) error {
	payload := map[string]any{}
	for id, row := range records {
		payload[id] = row
	}
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	return sidecar.WriteFileAtomic(s.Path, data, 0o644)
}

// Snapshot returns records and pending ids.
func (s *Subscriptions) Snapshot() (map[string]map[string]any, map[string]bool, error) {
	s.lock.Lock()
	defer s.lock.Unlock()
	records, err := s.readLocked()
	pending := map[string]bool{}
	for id := range s.pending {
		pending[id] = true
	}
	return records, pending, err
}

func newUUIDHex() string {
	buf := make([]byte, 16)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

// Create mirrors Subscriptions.create; duplicate (kind,value) returns nil.
func (s *Subscriptions) Create(kind, value, name, sourceURL string) (map[string]any, error) {
	s.lock.Lock()
	defer s.lock.Unlock()
	records, err := s.readLocked()
	if err != nil {
		return nil, err
	}
	for _, row := range records {
		if fmt.Sprint(row["kind"]) == kind && fmt.Sprint(row["value"]) == value {
			return nil, nil
		}
	}
	row := map[string]any{
		"id": newUUIDHex(), "kind": kind, "value": value, "name": name, "source_url": sourceURL,
		"paused": false, "created_at": UtcTime(s.now()), "last_checked": nil,
		"last_result": "unchecked", "last_error": "", "items": []any{},
	}
	records[fmt.Sprint(row["id"])] = row
	if err := s.writeLocked(records); err != nil {
		return nil, err
	}
	return row, nil
}

// Modify mirrors Subscriptions.modify: paused nil deletes; otherwise sets paused.
func (s *Subscriptions) Modify(id string, paused *bool) (map[string]any, error) {
	s.lock.Lock()
	defer s.lock.Unlock()
	records, err := s.readLocked()
	if err != nil {
		return nil, err
	}
	row, ok := records[id]
	if !ok {
		return nil, nil
	}
	if paused == nil {
		delete(records, id)
	} else {
		row["paused"] = *paused
	}
	if err := s.writeLocked(records); err != nil {
		return nil, err
	}
	return row, nil
}

// Enqueue mirrors Subscriptions.enqueue(due_only). It returns the selected
// ids and runs the refresh asynchronously; nil selection means nothing due.
func (s *Subscriptions) Enqueue(dueOnly bool) ([]string, error) {
	s.lock.Lock()
	if s.running {
		s.lock.Unlock()
		return nil, nil
	}
	records, err := s.readLocked()
	if err != nil {
		s.lock.Unlock()
		return nil, err
	}
	now := s.now()
	selected := map[string]map[string]any{}
	ids := []string{}
	for id, row := range records {
		paused, _ := row["paused"].(bool)
		if paused {
			continue
		}
		if dueOnly {
			last := row["last_checked"]
			if last != nil {
				checked, ok := numberValue(last)
				if !ok || now < checked+SubscriptionCheckInterval {
					continue
				}
			}
		}
		selected[id] = row
		ids = append(ids, id)
	}
	if len(selected) == 0 {
		s.lock.Unlock()
		return nil, nil
	}
	sort.Strings(ids)
	s.pending = map[string]bool{}
	for id := range selected {
		s.pending[id] = true
	}
	s.running = true
	s.lock.Unlock()
	go func() {
		defer func() {
			s.lock.Lock()
			s.running = false
			s.pending = map[string]bool{}
			s.lock.Unlock()
		}()
		_ = s.Refresh(selected)
	}()
	return ids, nil
}

// Refresh mirrors Subscriptions._refresh over the given selection. Exposed
// synchronously so the coordinator scheduler/tests can drive it directly.
func (s *Subscriptions) Refresh(selected map[string]map[string]any) error {
	defer func() {
		s.lock.Lock()
		s.pending = map[string]bool{}
		s.lock.Unlock()
	}()
	ids := make([]string, 0, len(selected))
	for id := range selected {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, key := range ids {
		row := selected[key]
		s.lock.Lock()
		records, err := s.readLocked()
		if err != nil {
			s.lock.Unlock()
			return err
		}
		current, ok := records[key]
		if !ok {
			s.lock.Unlock()
			continue
		}
		if paused, _ := current["paused"].(bool); paused {
			s.lock.Unlock()
			continue
		}
		s.lock.Unlock()
		errorsList := []string{}
		found := []map[string]any{}
		if s.Catalog != nil {
			kind := fmt.Sprint(row["kind"])
			value := fmt.Sprint(row["value"])
			var err error
			if kind == "actor" {
				found, err = s.Catalog.Actor(value)
			} else {
				found, err = s.Catalog.Film(value)
			}
			if err != nil {
				errorsList = append(errorsList, err.Error())
			}
		}
		items := map[string]map[string]any{}
		if existing, ok := row["items"].([]any); ok {
			for _, raw := range existing {
				if item, ok := raw.(map[string]any); ok {
					if code, ok := item["code"].(string); ok {
						items[code] = item
					}
				}
			}
		} else if existing, ok := row["items"].([]map[string]any); ok {
			for _, item := range existing {
				if code, ok := item["code"].(string); ok {
					items[code] = item
				}
			}
		}
		for _, item := range found {
			if code, ok := item["code"].(string); ok {
				items[code] = item
			}
		}
		merged := make([]map[string]any, 0, len(items))
		for _, item := range items {
			merged = append(merged, item)
		}
		SortRowsDesc(merged)
		lastResult := "empty"
		if len(found) > 0 {
			lastResult = "ok"
		} else if len(errorsList) > 0 {
			lastResult = "error"
		}
		mergedAny := make([]any, len(merged))
		for i, item := range merged {
			mergedAny[i] = item
		}
		s.lock.Lock()
		records, err = s.readLocked()
		if err != nil {
			s.lock.Unlock()
			return err
		}
		if current, ok := records[key]; ok {
			if paused, _ := current["paused"].(bool); !paused {
				current["items"] = mergedAny
				current["last_result"] = lastResult
				current["last_error"] = strings.Join(errorsList, "；")
				current["last_checked"] = s.now()
				if err := s.writeLocked(records); err != nil {
					s.lock.Unlock()
					return err
				}
			}
		}
		delete(s.pending, key)
		s.lock.Unlock()
	}
	return nil
}

// PublicSubscriptionRow mirrors subscriptions.public_row.
func PublicSubscriptionRow(row map[string]any, mark func(map[string]any) map[string]any, pending map[string]bool) map[string]any {
	out := map[string]any{}
	for k, v := range row {
		if k == "items" || k == "last_checked" || k == "plugin_actor_sync" {
			continue
		}
		out[k] = v
	}
	if checked, ok := numberValue(row["last_checked"]); ok {
		out["last_checked_at"] = UtcTime(checked)
	} else {
		out["last_checked_at"] = nil
	}
	id, _ := row["id"].(string)
	out["refreshing"] = pending[id]
	items := []any{}
	switch list := row["items"].(type) {
	case []any:
		for _, raw := range list {
			if item, ok := raw.(map[string]any); ok {
				if mark != nil {
					items = append(items, mark(item))
				} else {
					items = append(items, item)
				}
			}
		}
	case []map[string]any:
		for _, item := range list {
			if mark != nil {
				items = append(items, mark(item))
			} else {
				items = append(items, item)
			}
		}
	}
	out["items"] = items
	return out
}

var _ = errors.New
