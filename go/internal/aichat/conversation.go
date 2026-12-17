package aichat

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/httpsrv"
	"javsp-go/internal/sidecar"
	"javsp-go/internal/tasks"
)

// Conversation is one persisted data/ai-conversations/<id>.json document
// (ai_router.py's conversation dict).
type Conversation map[string]any

var conversationIDRE = regexp.MustCompile(`^[0-9a-f]{32}$`)

const restartErrorText = "服务已重启，本次 AI 操作已中断；请查看已生成的操作后重新提问"
const restartActionErrorText = "服务重启，请核对实际结果，勿重复执行"

func normalizeJSONNumbers(v any) any {
	switch t := v.(type) {
	case json.Number:
		if i, err := t.Int64(); err == nil {
			return i
		}
		if f, err := t.Float64(); err == nil {
			return f
		}
		return t.String()
	case map[string]any:
		for k, item := range t {
			t[k] = normalizeJSONNumbers(item)
		}
		return t
	case []any:
		for i, item := range t {
			t[i] = normalizeJSONNumbers(item)
		}
		return t
	default:
		return v
	}
}

func decodeConversation(raw []byte) (Conversation, error) {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, err
	}
	value = normalizeJSONNumbers(value)
	m, ok := value.(map[string]any)
	if !ok || m == nil {
		return nil, &httpsrv.HTTPError{Status: 404, Detail: "对话不存在"}
	}
	return Conversation(m), nil
}

func cloneConversation(conv Conversation) Conversation {
	raw := marshalJSONPython(conv)
	cloned, err := decodeConversation([]byte(raw))
	if err != nil {
		out := Conversation{}
		for k, v := range conv {
			out[k] = deepCopyValue(v)
		}
		return out
	}
	return cloned
}

func (s *Service) conversationDir() string {
	return filepath.Join(s.deps.DataDir, tasks.DirAIConversations)
}

func (s *Service) conversationPath(id string) (string, error) {
	if !conversationIDRE.MatchString(id) {
		return "", &httpsrv.HTTPError{Status: 404, Detail: "对话不存在"}
	}
	return filepath.Join(s.conversationDir(), id+".json"), nil
}

func conversationTurns(conv Conversation) []any {
	list, _ := conv["turns"].([]any)
	if list == nil {
		list = []any{}
		conv["turns"] = list
	}
	return list
}

func conversationActions(conv Conversation) []any {
	list, _ := conv["actions"].([]any)
	if list == nil {
		list = []any{}
		conv["actions"] = list
	}
	return list
}

func conversationSteps(conv Conversation) []any {
	list, _ := conv["steps"].([]any)
	if list == nil {
		list = []any{}
		conv["steps"] = list
	}
	return list
}

func conversationStatus(conv Conversation) string { return stringValue(conv["status"]) }

func (s *Service) isActive(id string) bool {
	return s.active[id]
}

// loadConversationLocked mirrors ai_router._load. The caller holds s.mu.
func (s *Service) loadConversationLocked(id, username string) (Conversation, error) {
	path, pathErr := s.conversationPath(id)
	if pathErr != nil {
		return nil, pathErr
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, &httpsrv.HTTPError{Status: 404, Detail: "对话不存在"}
	}
	conv, err := decodeConversation(raw)
	if err != nil {
		return nil, &httpsrv.HTTPError{Status: 404, Detail: "对话不存在"}
	}
	if stringValue(conv["owner"]) != username {
		return nil, &httpsrv.HTTPError{Status: 404, Detail: "对话不存在"}
	}
	if _, ok := conv["title"]; !ok {
		title := "新对话"
		for _, rawTurn := range conversationTurns(conv) {
			turn := mapValue(rawTurn)
			if turn != nil && stringValue(turn["role"]) == "user" {
				if content := stringValue(turn["content"]); content != "" {
					title = truncateRunes(content, 40)
				}
				break
			}
		}
		conv["title"] = title
	}
	for index, rawTurn := range conversationTurns(conv) {
		turn := mapValue(rawTurn)
		if turn == nil {
			continue
		}
		if _, ok := turn["id"]; !ok {
			turn["id"] = "legacy-" + itoa(index)
		}
	}
	if conversationStatus(conv) == "running" && !s.isActive(id) {
		conv["status"] = "failed"
		conv["error"] = restartErrorText
		for _, rawTurn := range conversationTurns(conv) {
			if turn := mapValue(rawTurn); turn != nil && stringValue(turn["status"]) == "running" {
				turn["status"] = "failed"
			}
		}
		for _, rawAction := range conversationActions(conv) {
			if action := mapValue(rawAction); action != nil && stringValue(action["status"]) == "executing" {
				action["status"] = "unknown"
				action["error"] = restartActionErrorText
			}
		}
		if err := s.saveConversationLocked(conv); err != nil {
			return nil, err
		}
	}
	return conv, nil
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	digits := []byte{}
	negative := n < 0
	if negative {
		n = -n
	}
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	if negative {
		return "-" + string(digits)
	}
	return string(digits)
}

// saveConversationLocked mirrors ai_router._save. The caller holds s.mu.
func (s *Service) saveConversationLocked(conv Conversation) error {
	now := httpsrv.NowISO()
	conv["updated_at"] = now
	if _, ok := conv["created_at"]; !ok {
		conv["created_at"] = now
	}
	id := stringValue(conv["id"])
	path, err := s.conversationPath(id)
	if err != nil {
		return err
	}
	text, err := pyjson.EncodePrettyString(conv)
	if err != nil {
		return err
	}
	return sidecar.WriteFileAtomic(path, []byte(text), 0o644)
}

// publicConversation mirrors ai_router._public: drop owner and every action's
// snapshot (credential-bearing preview internals stay server-side).
func publicConversation(conv Conversation) *httpsrv.OrderedMap {
	out := httpsrv.NewOrderedMap()
	order := []string{
		"id", "title", "status", "created_at", "updated_at", "error",
		"turns", "actions", "steps", "context_summary",
	}
	seen := map[string]bool{}
	put := func(key string) {
		if key == "owner" || seen[key] {
			return
		}
		value, ok := conv[key]
		if !ok {
			return
		}
		if key == "actions" {
			actions := make([]any, 0)
			for _, raw := range anyList(value) {
				action := mapValue(raw)
				if action == nil {
					continue
				}
				clean := map[string]any{}
				for k, v := range action {
					if k != "snapshot" {
						clean[k] = v
					}
				}
				actions = append(actions, clean)
			}
			value = actions
		}
		out.Set(key, value)
		seen[key] = true
	}
	for _, key := range order {
		put(key)
	}
	keys := make([]string, 0, len(conv))
	for key := range conv {
		if key != "owner" && !seen[key] {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	for _, key := range keys {
		put(key)
	}
	return out
}

func anyList(v any) []any {
	if list, ok := v.([]any); ok {
		return list
	}
	return nil
}
