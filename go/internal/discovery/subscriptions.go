package discovery

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"javsp-go/internal/contracts/pyjson"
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
// Row/id order follows the file (Python dict insertion order), so list
// responses and the persisted JSON keep the same order.
type Subscriptions struct {
	Path    string
	Catalog SubscriptionCatalog
	Clock   func() float64
	lock    sync.Mutex
	pending map[string]bool
	running bool
	order   []string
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
			s.order = nil
			return map[string]map[string]any{}, nil
		}
		return nil, err
	}
	parsed, err := pyjson.ParseJSON(data)
	if err != nil {
		return nil, err
	}
	obj, ok := parsed.(*pyjson.OrderedMap)
	if !ok || obj == nil {
		s.order = nil
		return map[string]map[string]any{}, nil
	}
	out := map[string]map[string]any{}
	order := make([]string, 0, obj.Len())
	for _, id := range obj.Keys() {
		value, _ := obj.Get(id)
		row, ok := value.(*pyjson.OrderedMap)
		if !ok || row == nil {
			continue
		}
		out[id] = orderedRowToMap(row)
		order = append(order, id)
	}
	s.order = order
	return out, nil
}

// orderedRowToMap flattens an ordered row for the internal map representation
// (public responses re-order canonically; the file write preserves id order).
func orderedRowToMap(row *pyjson.OrderedMap) map[string]any {
	out := make(map[string]any, row.Len())
	for _, key := range row.Keys() {
		value, _ := row.Get(key)
		out[key] = value
	}
	return out
}

// subscriptionRowKeys is the creation key order (subscriptions.create); value
// updates never reorder keys, so the persisted row matches Python's dict order.
var subscriptionRowKeys = []string{
	"id", "kind", "value", "name", "source_url", "paused", "created_at",
	"last_checked", "last_result", "last_error", "items",
}

func (s *Subscriptions) writeLocked(records map[string]map[string]any) error {
	payload := pyjson.NewOrderedMap()
	for _, id := range s.order {
		row, ok := records[id]
		if !ok {
			continue
		}
		ordered := pyjson.NewOrderedMap()
		for _, key := range subscriptionRowKeys {
			if value, exists := row[key]; exists {
				ordered.Set(key, value)
			}
		}
		for _, key := range sortedRowKeys(row) {
			if !ordered.Has(key) {
				ordered.Set(key, row[key])
			}
		}
		payload.Set(id, ordered)
	}
	data, err := pyjson.DumpPretty(payload)
	if err != nil {
		return err
	}
	return sidecar.WriteFileAtomic(s.Path, data, 0o644)
}

func sortedRowKeys(row map[string]any) []string {
	keys := make([]string, 0, len(row))
	for key := range row {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// Snapshot returns records, the file id order and pending ids.
func (s *Subscriptions) Snapshot() (map[string]map[string]any, []string, map[string]bool, error) {
	s.lock.Lock()
	defer s.lock.Unlock()
	records, err := s.readLocked()
	order := append([]string(nil), s.order...)
	pending := map[string]bool{}
	for id := range s.pending {
		pending[id] = true
	}
	return records, order, pending, err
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
	s.order = append(s.order, fmt.Sprint(row["id"]))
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
		for i, existing := range s.order {
			if existing == id {
				s.order = append(s.order[:i], s.order[i+1:]...)
				break
			}
		}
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
// While a refresh is already running Python returns the live future (truthy),
// so the API reports refreshing=true; the pending ids are returned here.
func (s *Subscriptions) Enqueue(dueOnly bool) ([]string, error) {
	s.lock.Lock()
	if s.running {
		ids := make([]string, 0, len(s.pending))
		for _, id := range s.order {
			if s.pending[id] {
				ids = append(ids, id)
			}
		}
		s.lock.Unlock()
		if len(ids) == 0 {
			return nil, nil
		}
		return ids, nil
	}
	records, err := s.readLocked()
	if err != nil {
		s.lock.Unlock()
		return nil, err
	}
	now := s.now()
	selected := map[string]map[string]any{}
	ids := []string{}
	for _, id := range s.order {
		row := records[id]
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
// Rows are processed in file order; items merge by code (found wins), sort by
// (released_at, code) descending, and errors join with '；' exactly like Python.
func (s *Subscriptions) Refresh(selected map[string]map[string]any) error {
	defer func() {
		s.lock.Lock()
		s.pending = map[string]bool{}
		s.lock.Unlock()
	}()
	s.lock.Lock()
	order := append([]string(nil), s.order...)
	s.lock.Unlock()
	ids := make([]string, 0, len(selected))
	for _, id := range order {
		if _, ok := selected[id]; ok {
			ids = append(ids, id)
		}
	}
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
		items := map[string]*pyjson.OrderedMap{}
		if existing, ok := row["items"].([]any); ok {
			for _, raw := range existing {
				item := asOrderedItem(raw)
				if item == nil {
					continue
				}
				if code := item.String("code"); code != "" {
					items[code] = item
				}
			}
		}
		for _, item := range found {
			if code, ok := item["code"].(string); ok && code != "" {
				items[code] = OrderedCatalogItem(item)
			}
		}
		merged := make([]*pyjson.OrderedMap, 0, len(items))
		for _, item := range items {
			merged = append(merged, item)
		}
		SortOrderedItemsDesc(merged)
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

// asOrderedItem views a stored item (ordered map from the file, or a plain map
// from tests/creation) as an ordered item.
func asOrderedItem(raw any) *pyjson.OrderedMap {
	switch item := raw.(type) {
	case *pyjson.OrderedMap:
		return item
	case map[string]any:
		return OrderedCatalogItem(item)
	}
	return nil
}

// catalogItemKeys is the JavDB movie card key order (_javdb_movies); present
// keys keep this order, extras follow sorted.
var catalogItemKeys = []string{"code", "title", "source", "source_url", "cover", "released_at", "rank", "added_at"}

// OrderedCatalogItem renders a catalog item map in the Python dict order.
func OrderedCatalogItem(item map[string]any) *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	for _, key := range catalogItemKeys {
		if value, ok := item[key]; ok {
			out.Set(key, value)
		}
	}
	extra := make([]string, 0)
	for key := range item {
		if !out.Has(key) {
			extra = append(extra, key)
		}
	}
	sort.Strings(extra)
	for _, key := range extra {
		out.Set(key, item[key])
	}
	return out
}

// SortOrderedItemsDesc mirrors SortRowsDesc over ordered items.
func SortOrderedItemsDesc(rows []*pyjson.OrderedMap) {
	sort.SliceStable(rows, func(i, j int) bool {
		ri, rj := rows[i].String("released_at"), rows[j].String("released_at")
		if ri != rj {
			return ri > rj
		}
		return rows[i].String("code") > rows[j].String("code")
	})
}

// PublicSubscriptionRow mirrors subscriptions.public_row, preserving the
// Python dict order: the stored row keys (minus items/last_checked/
// plugin_actor_sync) in creation order, then last_checked_at, refreshing, items.
func PublicSubscriptionRow(row map[string]any, mark func(*pyjson.OrderedMap) *pyjson.OrderedMap, pending map[string]bool) *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	for _, key := range subscriptionRowKeys {
		if key == "items" || key == "last_checked" {
			continue
		}
		if value, ok := row[key]; ok {
			out.Set(key, value)
		}
	}
	extra := make([]string, 0)
	for key := range row {
		if key == "items" || key == "last_checked" || key == "plugin_actor_sync" || out.Has(key) {
			continue
		}
		extra = append(extra, key)
	}
	sort.Strings(extra)
	for _, key := range extra {
		out.Set(key, row[key])
	}
	if checked, ok := numberValue(row["last_checked"]); ok {
		out.Set("last_checked_at", UtcTime(checked))
	} else {
		out.Set("last_checked_at", nil)
	}
	id, _ := row["id"].(string)
	out.Set("refreshing", pending[id])
	items := []any{}
	if list, ok := row["items"].([]any); ok {
		for _, raw := range list {
			item := asOrderedItem(raw)
			if item == nil {
				continue
			}
			if mark != nil {
				items = append(items, mark(item))
			} else {
				items = append(items, item)
			}
		}
	}
	out.Set("items", items)
	return out
}

var _ = errors.New
