package discovery

import (
	"strings"
	"testing"

	"javsp-go/internal/contracts/pyjson"
)

type fakeCatalog struct {
	films  map[string][]map[string]any
	actors map[string][]map[string]any
	err    error
}

func (f *fakeCatalog) Actor(value string) ([]map[string]any, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.actors[value], nil
}

func (f *fakeCatalog) Film(value string) ([]map[string]any, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.films[value], nil
}

func TestSubscriptionsCRUDAndRefresh(t *testing.T) {
	dir := t.TempDir()
	catalog := &fakeCatalog{films: map[string][]map[string]any{
		"ABC-123": {
			{"code": "ABC-123", "title": "A", "released_at": "2024-01-01"},
			{"code": "ABC-124", "title": "B", "released_at": "2024-02-01"},
		},
	}}
	subs := NewSubscriptions(dir+"/subscriptions.json", catalog)
	now := 1000.0
	subs.Clock = func() float64 { return now }
	row, err := subs.Create("film", "ABC-123", "ABC-123", "https://javdb.com/v/x")
	if err != nil || row == nil {
		t.Fatalf("create = %#v, %v", row, err)
	}
	if len(row["id"].(string)) != 32 || row["last_result"] != "unchecked" || row["paused"] != false {
		t.Fatalf("row = %#v", row)
	}
	// Duplicate (kind,value) returns nil.
	if dup, err := subs.Create("film", "ABC-123", "ABC-123", ""); err != nil || dup != nil {
		t.Fatalf("duplicate create = %#v, %v", dup, err)
	}
	id := row["id"].(string)
	// Enqueue dueOnly with never-checked record selects it and refreshes.
	ids, err := subs.Enqueue(true)
	if err != nil || len(ids) != 1 || ids[0] != id {
		t.Fatalf("enqueue = %v, %v", ids, err)
	}
	waitFor(t, 2e9, func() bool {
		records, _, pending, _ := subs.Snapshot()
		checked := records[id]["last_checked"]
		return checked != nil && !pending[id]
	})
	records, _, _, _ := subs.Snapshot()
	updated := records[id]
	if checked, _ := numberValue(updated["last_checked"]); updated["last_result"] != "ok" || checked != now {
		t.Fatalf("refreshed row = %#v", updated)
	}
	items := updated["items"].([]any)
	if len(items) != 2 || items[0].(*pyjson.OrderedMap).String("code") != "ABC-124" {
		t.Fatalf("items sorted desc = %#v", items)
	}
	// Due-only within 6h does not re-enqueue.
	if ids, err := subs.Enqueue(true); err != nil || ids != nil {
		t.Fatalf("not due enqueue = %v, %v", ids, err)
	}
	now += SubscriptionCheckInterval + 1
	if ids, err := subs.Enqueue(true); err != nil || len(ids) != 1 {
		t.Fatalf("due enqueue = %v, %v", ids, err)
	}
	// Let the async refresh settle before pausing (a running refresh reports
	// refreshing=true regardless of pause, like Python's live future).
	waitFor(t, 2e9, func() bool {
		_, _, pending, _ := subs.Snapshot()
		return len(pending) == 0
	})
	// Pause then delete.
	paused := true
	if modified, err := subs.Modify(id, &paused); err != nil || modified["paused"] != true {
		t.Fatalf("pause = %#v, %v", modified, err)
	}
	// Paused records are not selected.
	now += SubscriptionCheckInterval + 1
	if ids, _ := subs.Enqueue(true); ids != nil {
		t.Fatalf("paused record enqueued: %v", ids)
	}
	if modified, err := subs.Modify(id, nil); err != nil || modified == nil {
		t.Fatalf("delete = %#v, %v", modified, err)
	}
	records, _, _, _ = subs.Snapshot()
	if len(records) != 0 {
		t.Fatalf("records after delete = %#v", records)
	}
	if missing, err := subs.Modify("missing", &paused); err != nil || missing != nil {
		t.Fatalf("modify missing = %#v, %v", missing, err)
	}
}

func TestSubscriptionRefreshErrorAndEmptyResults(t *testing.T) {
	dir := t.TempDir()
	catalog := &fakeCatalog{films: map[string][]map[string]any{}, err: &SourceError{Message: "来源不可用"}}
	subs := NewSubscriptions(dir+"/subscriptions.json", catalog)
	now := 2000.0
	subs.Clock = func() float64 { return now }
	row, _ := subs.Create("film", "NEW-001", "NEW-001", "")
	id := row["id"].(string)
	selected := map[string]map[string]any{id: row}
	if err := subs.Refresh(selected); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	records, _, _, _ := subs.Snapshot()
	updated := records[id]
	if updated["last_result"] != "error" || updated["last_error"] != "来源不可用" {
		t.Fatalf("error row = %#v", updated)
	}
	// Empty result without error -> last_result empty.
	catalog.err = nil
	selected = map[string]map[string]any{id: updated}
	if err := subs.Refresh(selected); err != nil {
		t.Fatal(err)
	}
	records, _, _, _ = subs.Snapshot()
	if records[id]["last_result"] != "empty" || records[id]["last_error"] != "" {
		t.Fatalf("empty row = %#v", records[id])
	}
}

func TestSubscriptionPublicRow(t *testing.T) {
	row := map[string]any{
		"id": "sub1", "kind": "film", "value": "ABC-123", "name": "ABC-123",
		"paused": false, "last_checked": 5000.0, "last_result": "ok", "last_error": "",
		"plugin_actor_sync": map[string]any{"x": 1},
		"items": []any{
			map[string]any{"code": "ABC-123", "title": "T"},
		},
	}
	marked := 0
	public := PublicSubscriptionRow(row, func(item *pyjson.OrderedMap) *pyjson.OrderedMap {
		marked++
		out := item.Clone()
		out.Set("owned", true)
		return out
	}, map[string]bool{"sub1": true})
	if public.String("last_checked_at") != UtcTime(5000.0) || public.String("refreshing") != "true" {
		t.Fatalf("public = %#v", public)
	}
	if public.Has("plugin_actor_sync") {
		t.Fatal("plugin_actor_sync must be stripped")
	}
	if public.Has("last_checked") {
		t.Fatal("last_checked must be stripped")
	}
	items := public.List("items")
	if marked != 1 || items[0].(*pyjson.OrderedMap).String("owned") != "true" {
		t.Fatalf("marked items = %#v", items)
	}
	// Never-checked record has nil last_checked_at.
	row2 := map[string]any{"id": "s2", "last_checked": nil, "items": []any{}}
	public2 := PublicSubscriptionRow(row2, nil, nil)
	if v, _ := public2.Get("last_checked_at"); v != nil {
		t.Fatalf("public2 last_checked_at = %#v", v)
	}
	if public2.String("refreshing") != "false" {
		t.Fatalf("public2 = %#v", public2)
	}
}

func TestSortRowsDesc(t *testing.T) {
	rows := []map[string]any{
		{"code": "B", "released_at": "2024-01-01"},
		{"code": "A", "released_at": "2024-02-01"},
		{"code": "C", "released_at": "2024-01-01"},
	}
	SortRowsDesc(rows)
	if rows[0]["code"] != "A" || rows[1]["code"] != "C" || rows[2]["code"] != "B" {
		t.Fatalf("order = %v", []any{rows[0]["code"], rows[1]["code"], rows[2]["code"]})
	}
	_ = strings.TrimSpace
}
