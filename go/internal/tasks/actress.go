package tasks

import (
	"encoding/json"
	"fmt"
	"strings"
)

// CleanActorNames normalizes an actress/actor value the way the library and
// film detail display consume it: a single string or a list, every entry
// trimmed, blank entries dropped and duplicates removed while keeping source
// order. A stored [""] or ["   "] therefore never counts as "the film already
// has actors" (#215 actor backfill skip check / NFO fallback / writes).
func CleanActorNames(value any) []string {
	out := make([]string, 0)
	seen := map[string]bool{}
	add := func(raw any) {
		if raw == nil {
			return
		}
		text, ok := actorNameText(raw)
		if !ok {
			return
		}
		name := strings.TrimSpace(text)
		if name == "" || seen[name] {
			return
		}
		seen[name] = true
		out = append(out, name)
	}
	switch typed := value.(type) {
	case nil:
	case string:
		add(typed)
	case []string:
		for _, item := range typed {
			add(item)
		}
	case []any:
		for _, item := range typed {
			add(item)
		}
	default:
		add(value)
	}
	return out
}

func actorNameText(raw any) (string, bool) {
	switch typed := raw.(type) {
	case string:
		return typed, true
	case []byte:
		return string(typed), true
	case fmt.Stringer:
		return typed.String(), true
	case json.Number:
		return string(typed), true
	case bool:
		return fmt.Sprint(typed), true
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return fmt.Sprint(typed), true
	case float32, float64:
		return fmt.Sprint(typed), true
	default:
		return "", false
	}
}

// ActorNamesAny converts cleaned names to the []any shape stored in task
// records, progress maps and progress events.
func ActorNamesAny(names []string) []any {
	out := make([]any, len(names))
	for i, name := range names {
		out[i] = name
	}
	return out
}
