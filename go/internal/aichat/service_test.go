package aichat

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"javsp-go/internal/sidecar"
)

type testEnv struct {
	t       *testing.T
	root    string
	dataDir string
	store   *sidecar.AISettingsStore
	service *Service
	server  *httptest.Server
}

const testAPIKey = "private-ai-key"

func newTestEnv(t *testing.T, mutate func(*Deps)) *testEnv {
	t.Helper()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	vendorDir := filepath.Join(root, "vendor")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(vendorDir, 0o755); err != nil {
		t.Fatal(err)
	}
	store := sidecar.NewAISettingsStore(dataDir)
	if _, err := store.SaveSettings(map[string]any{
		"enabled": true, "provider": "compatible", "base_url": "https://llm.test/v1",
		"model": "test-model", "api_key": testAPIKey, "timeout": 60,
	}); err != nil {
		t.Fatalf("save default AI settings: %v", err)
	}
	deps := Deps{
		DataDir:       dataDir,
		VendorDir:     vendorDir,
		SettingsStore: store,
		HTTPClient:    &http.Client{},
		CurrentUser: func(r *http.Request) (string, error) {
			if user := strings.TrimSpace(r.Header.Get("X-Test-User")); user != "" {
				return user, nil
			}
			return "admin", nil
		},
	}
	if mutate != nil {
		mutate(&deps)
	}
	service := New(deps)
	mux := http.NewServeMux()
	service.RegisterRoutes(mux)
	server := httptest.NewServer(mux)
	env := &testEnv{t: t, root: root, dataDir: dataDir, store: store, service: service, server: server}
	t.Cleanup(server.Close)
	return env
}

func (e *testEnv) configure(body map[string]any) map[string]any {
	e.t.Helper()
	saved, err := e.store.SaveSettings(body)
	if err != nil {
		e.t.Fatalf("save settings %v: %v", body, err)
	}
	return saved
}

func (e *testEnv) request(method, path, user string, body any) (*http.Response, []byte) {
	e.t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			e.t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, e.server.URL+path, reader)
	if err != nil {
		e.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if user != "" {
		req.Header.Set("X-Test-User", user)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatal(err)
	}
	return resp, raw
}

func (e *testEnv) doMap(method, path, user string, body any) (*http.Response, map[string]any) {
	e.t.Helper()
	resp, raw := e.request(method, path, user, body)
	var payload map[string]any
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &payload); err != nil {
			e.t.Fatalf("%s %s invalid JSON %q: %v", method, path, raw, err)
		}
	}
	return resp, payload
}

func (e *testEnv) doAny(method, path, user string, body any) (*http.Response, any) {
	e.t.Helper()
	resp, raw := e.request(method, path, user, body)
	var payload any
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &payload); err != nil {
			e.t.Fatalf("%s %s invalid JSON %q: %v", method, path, raw, err)
		}
	}
	return resp, payload
}

func (e *testEnv) postChat(user, message string) (*http.Response, map[string]any) {
	e.t.Helper()
	return e.doMap("POST", "/api/ai/chat", user, map[string]any{"message": message})
}

func (e *testEnv) waitConversation(id string) map[string]any {
	e.t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for {
		resp, payload := e.doMap("GET", "/api/ai/conversations/"+id, "admin", nil)
		if resp.StatusCode != http.StatusOK {
			e.t.Fatalf("GET conversation status=%d body=%v", resp.StatusCode, payload)
		}
		status, _ := payload["status"].(string)
		if status != "running" {
			return payload
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("conversation %s still running: %v", id, payload)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (e *testEnv) rawConversation(id string) Conversation {
	e.t.Helper()
	raw, err := os.ReadFile(filepath.Join(e.dataDir, "ai-conversations", id+".json"))
	if err != nil {
		e.t.Fatal(err)
	}
	conv, err := decodeConversation(raw)
	if err != nil {
		e.t.Fatal(err)
	}
	return conv
}

func toolMessage(name string, args map[string]any, id string) *sidecar.AIMessage {
	raw, _ := json.Marshal(args)
	return &sidecar.AIMessage{
		Role: "assistant",
		ToolCalls: []map[string]any{{
			"id": id, "type": "function",
			"function": map[string]any{"name": name, "arguments": string(raw)},
		}},
	}
}

func toolMessages(calls ...[2]any) *sidecar.AIMessage {
	message := &sidecar.AIMessage{Role: "assistant"}
	for i, call := range calls {
		name, _ := call[0].(string)
		args, _ := call[1].(map[string]any)
		raw, _ := json.Marshal(args)
		message.ToolCalls = append(message.ToolCalls, map[string]any{
			"id": "call-" + itoa(i+1), "type": "function",
			"function": map[string]any{"name": name, "arguments": string(raw)},
		})
	}
	return message
}

func textMessage(content string) *sidecar.AIMessage {
	return &sidecar.AIMessage{Role: "assistant", Content: content}
}

type recordedCall struct {
	Messages []map[string]any
	Tools    []map[string]any
	Config   sidecar.AISettings
}

type completeRecorder struct {
	mu    sync.Mutex
	calls []recordedCall
	steps []func(ctx context.Context, config sidecar.AISettings, messages []map[string]any, tools []map[string]any, onUpdate func(string, string)) (*sidecar.AIMessage, error)
	index int
}

func newRecorder(steps ...func(ctx context.Context, config sidecar.AISettings, messages []map[string]any, tools []map[string]any, onUpdate func(string, string)) (*sidecar.AIMessage, error)) *completeRecorder {
	return &completeRecorder{steps: steps}
}

func replyStep(message *sidecar.AIMessage) func(context.Context, sidecar.AISettings, []map[string]any, []map[string]any, func(string, string)) (*sidecar.AIMessage, error) {
	return func(context.Context, sidecar.AISettings, []map[string]any, []map[string]any, func(string, string)) (*sidecar.AIMessage, error) {
		return message, nil
	}
}

func errorStep(err error) func(context.Context, sidecar.AISettings, []map[string]any, []map[string]any, func(string, string)) (*sidecar.AIMessage, error) {
	return func(context.Context, sidecar.AISettings, []map[string]any, []map[string]any, func(string, string)) (*sidecar.AIMessage, error) {
		return nil, err
	}
}

func (r *completeRecorder) complete(ctx context.Context, config sidecar.AISettings, messages []map[string]any, tools []map[string]any, onUpdate func(string, string)) (*sidecar.AIMessage, error) {
	cloned := make([]map[string]any, len(messages))
	for i, message := range messages {
		var clone map[string]any
		raw := marshalJSONPython(message)
		_ = json.Unmarshal([]byte(raw), &clone)
		cloned[i] = clone
	}
	clonedTools := make([]map[string]any, len(tools))
	for i, tool := range tools {
		var clone map[string]any
		raw := marshalJSONPython(tool)
		_ = json.Unmarshal([]byte(raw), &clone)
		clonedTools[i] = clone
	}
	r.mu.Lock()
	r.calls = append(r.calls, recordedCall{Messages: cloned, Tools: clonedTools, Config: config})
	idx := r.index
	r.index++
	var step func(context.Context, sidecar.AISettings, []map[string]any, []map[string]any, func(string, string)) (*sidecar.AIMessage, error)
	if idx < len(r.steps) {
		step = r.steps[idx]
	}
	r.mu.Unlock()
	if step == nil {
		return textMessage("完成"), nil
	}
	return step(ctx, config, messages, tools, onUpdate)
}

func (r *completeRecorder) snapshot() []recordedCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]recordedCall, len(r.calls))
	copy(out, r.calls)
	return out
}

func (r *completeRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

func toolNames(tools []map[string]any) []string {
	out := make([]string, 0, len(tools))
	for _, tool := range tools {
		if fn, ok := tool["function"].(map[string]any); ok {
			if name, ok := fn["name"].(string); ok {
				out = append(out, name)
			}
		}
	}
	return out
}

func containsString(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

func messagesContain(messages []map[string]any, needle string) bool {
	for _, message := range messages {
		content, _ := message["content"].(string)
		if strings.Contains(content, needle) {
			return true
		}
	}
	return false
}

func conversationTurnsOf(t *testing.T, payload map[string]any) []map[string]any {
	t.Helper()
	raw, _ := payload["turns"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		m, _ := item.(map[string]any)
		out = append(out, m)
	}
	return out
}

func conversationStepsOf(t *testing.T, payload map[string]any) []map[string]any {
	t.Helper()
	raw, _ := payload["steps"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		m, _ := item.(map[string]any)
		out = append(out, m)
	}
	return out
}

func conversationActionsOf(t *testing.T, payload map[string]any) []map[string]any {
	t.Helper()
	raw, _ := payload["actions"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		m, _ := item.(map[string]any)
		out = append(out, m)
	}
	return out
}

func TestChatToolLoopSkillInjectionAndPersistence(t *testing.T) {
	recorder := newRecorder(
		replyStep(toolMessage("read_skill", map[string]any{"name": "javsp-scrape"}, "call-1")),
		replyStep(textMessage("已读取 Skill")),
	)
	env := newTestEnv(t, func(deps *Deps) { deps.Complete = recorder.complete })
	resp, payload := env.postChat("admin", "请创建刮削任务")
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST chat status=%d body=%v", resp.StatusCode, payload)
	}
	id, _ := payload["id"].(string)
	if len(id) != 32 {
		t.Fatalf("conversation id = %q", id)
	}
	if payload["status"] != "running" {
		t.Fatalf("POST chat status=%v", payload["status"])
	}
	done := env.waitConversation(id)
	turns := conversationTurnsOf(t, done)
	if len(turns) != 2 || turns[0]["role"] != "user" || turns[0]["content"] != "请创建刮削任务" ||
		turns[1]["role"] != "assistant" || turns[1]["content"] != "已读取 Skill" || turns[1]["status"] != "completed" {
		t.Fatalf("turns = %v", turns)
	}
	if done["title"] != "请创建刮削任务" || done["created_at"] == "" || done["updated_at"] == "" {
		t.Fatalf("conversation metadata = %v", done)
	}
	steps := conversationStepsOf(t, done)
	if len(steps) != 1 || steps[0]["tool"] != "read_skill" || steps[0]["status"] != "completed" {
		t.Fatalf("steps = %v", steps)
	}
	if steps[0]["turn_id"] != turns[1]["id"] {
		t.Fatalf("step turn_id=%v want assistant turn %v", steps[0]["turn_id"], turns[1]["id"])
	}
	resultText, _ := steps[0]["result"].(string)
	if !strings.Contains(resultText, "# AI 刮削") {
		t.Fatalf("skill instructions missing from step result: %q", resultText)
	}
	if _, ok := done["owner"]; ok {
		t.Fatal("public conversation exposed owner")
	}
	raw := env.rawConversation(id)
	if raw["owner"] != "admin" || raw["status"] != "completed" {
		t.Fatalf("persisted conversation = %v", raw)
	}
	if _, err := os.Stat(filepath.Join(env.dataDir, "ai-conversations", id+".json")); err != nil {
		t.Fatalf("conversation file missing: %v", err)
	}

	calls := recorder.snapshot()
	if len(calls) != 2 {
		t.Fatalf("complete calls = %d want 2", len(calls))
	}
	if len(calls[0].Tools) != 18 {
		t.Fatalf("tool definitions = %d want 18", len(calls[0].Tools))
	}
	names := toolNames(calls[0].Tools)
	if !containsString(names, "read_skill") || !containsString(names, "web_search") || !containsString(names, "create_task") {
		t.Fatalf("tool names = %v", names)
	}
	system, _ := calls[0].Messages[0]["content"].(string)
	if !strings.Contains(system, "JavSP WEB 的 AI 刮削助手") || !strings.Contains(system, sidecar.DefaultSystemPrompt) ||
		!strings.Contains(system, "javsp-scrape") || !strings.Contains(system, "必须如实告诉用户点击确认") {
		t.Fatalf("system prompt missing parity text: %q", truncateRunes(system, 400))
	}
	if !messagesContain(calls[1].Messages, "# AI 刮削") {
		t.Fatalf("tool instructions not sent back to model: %v", calls[1].Messages)
	}
}

func TestFollowupIncludesPreviousToolEvidence(t *testing.T) {
	recorder := newRecorder(replyStep(textMessage("上次页面提示需要登录")))
	env := newTestEnv(t, func(deps *Deps) {
		deps.Complete = recorder.complete
	})
	// Create a conversation row with a previous completed tool step.
	id := newHexID()
	conv := Conversation{
		"id": id, "owner": "admin", "status": "completed",
		"turns": []any{
			map[string]any{"id": "u1", "role": "user", "content": "上次网页读取结果是什么？"},
		},
		"actions": []any{},
		"steps": []any{map[string]any{
			"id": "previous-call", "turn_id": "previous-turn", "tool": "read_webpage",
			"status": "completed", "result": `{"access_status":"login_or_permission_required"}`,
		}},
	}
	if err := env.service.saveConversationLocked(conv); err != nil {
		t.Fatal(err)
	}
	resp, payload := env.doMap("POST", "/api/ai/chat", "admin", map[string]any{"message": "继续", "conversation_id": id})
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST chat status=%d body=%v", resp.StatusCode, payload)
	}
	env.waitConversation(id)
	calls := recorder.snapshot()
	if len(calls) == 0 {
		t.Fatal("model was not called")
	}
	evidence := false
	for _, message := range calls[0].Messages {
		if content, _ := message["content"].(string); strings.Contains(content, "previous-call") {
			if strings.Contains(content, "login_or_permission_required") && strings.Contains(content, "本轮再次调用") {
				evidence = true
			}
		}
	}
	if !evidence {
		t.Fatalf("previous tool evidence missing: %v", calls[0].Messages)
	}
}

func TestDisabledSearchHiddenAndRejected(t *testing.T) {
	searchCalls := 0
	recorder := newRecorder(
		replyStep(toolMessage("web_search", map[string]any{"query": "test"}, "call-1")),
		replyStep(toolMessage("read_webpage", map[string]any{"url": "https://example.com"}, "call-2")),
		replyStep(textMessage("搜索未启用")),
	)
	env := newTestEnv(t, func(deps *Deps) {
		deps.Complete = recorder.complete
		deps.Tools.SearchWeb = func(ctx context.Context, query string, config sidecar.AISettings) ([]map[string]any, error) {
			searchCalls++
			return []map[string]any{{"title": "x"}}, nil
		}
		deps.Tools.ReadWebpage = func(ctx context.Context, args WebpageArgs) (map[string]any, error) {
			searchCalls++
			return map[string]any{"html": "x"}, nil
		}
	})
	env.configure(map[string]any{"search_enabled": false})
	resp, payload := env.postChat("admin", "搜索一下")
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST chat status=%d body=%v", resp.StatusCode, payload)
	}
	id, _ := payload["id"].(string)
	done := env.waitConversation(id)
	if searchCalls != 0 {
		t.Fatalf("disabled search executed %d tool calls", searchCalls)
	}
	steps := conversationStepsOf(t, done)
	if len(steps) != 2 {
		t.Fatalf("steps=%v", steps)
	}
	for _, step := range steps {
		if step["status"] != "failed" {
			t.Errorf("step %v status=%v want failed", step["tool"], step["status"])
		}
		resultText, _ := step["result"].(string)
		if !strings.Contains(resultText, "联网搜索已关闭，请到系统设置 → AI 接入中启用") {
			t.Errorf("step result=%q", resultText)
		}
	}
	calls := recorder.snapshot()
	names := toolNames(calls[0].Tools)
	for _, hidden := range []string{"ai_lookup", "web_search", "read_webpage"} {
		if containsString(names, hidden) {
			t.Errorf("disabled search still advertised %s", hidden)
		}
	}
}

func TestWebpageToolAvailableAndDispatched(t *testing.T) {
	var gotArgs WebpageArgs
	recorder := newRecorder(
		replyStep(toolMessage("read_webpage", map[string]any{"url": "https://example.com/search"}, "call-1")),
		replyStep(textMessage("已读取页面")),
	)
	env := newTestEnv(t, func(deps *Deps) {
		deps.Complete = recorder.complete
		deps.Tools.ReadWebpage = func(ctx context.Context, args WebpageArgs) (map[string]any, error) {
			gotArgs = args
			return map[string]any{"html": "<h1>测试</h1>"}, nil
		}
	})
	resp, payload := env.postChat("admin", "读取 https://example.com/search")
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST chat status=%d body=%v", resp.StatusCode, payload)
	}
	id, _ := payload["id"].(string)
	done := env.waitConversation(id)
	if gotArgs.URL != "https://example.com/search" || gotArgs.Offset != 0 || gotArgs.Selector != "" || !gotArgs.UseCookieCloud {
		t.Fatalf("read_webpage args = %+v", gotArgs)
	}
	steps := conversationStepsOf(t, done)
	if len(steps) != 1 || steps[0]["status"] != "completed" || !strings.Contains(steps[0]["result"].(string), "<h1>测试</h1>") {
		t.Fatalf("steps = %v", steps)
	}
	if len(conversationActionsOf(t, done)) != 0 {
		t.Fatal("read_webpage must not create a write action")
	}
	calls := recorder.snapshot()
	if !containsString(toolNames(calls[0].Tools), "read_webpage") {
		t.Fatal("read_webpage not advertised")
	}
}

func TestToolResultsRedactedBeforeSentToLLM(t *testing.T) {
	recorder := newRecorder(
		replyStep(toolMessage("get_preset", map[string]any{"preset_id": "default"}, "call-1")),
		replyStep(textMessage("完成")),
	)
	env := newTestEnv(t, func(deps *Deps) {
		deps.Complete = recorder.complete
		deps.Tools.GetPreset = func(ctx context.Context, presetID string) (map[string]any, error) {
			return map[string]any{
				"id": "default", "name": "默认", "task_concurrency": 1,
				"form_values": map[string]any{"api_key": "another-key", "nested": map[string]any{"password": "secret"}},
			}, nil
		}
	})
	resp, payload := env.postChat("admin", "读取预设")
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("status=%d body=%v", resp.StatusCode, payload)
	}
	id, _ := payload["id"].(string)
	done := env.waitConversation(id)
	if done["status"] != "completed" {
		t.Fatalf("status=%v error=%v", done["status"], done["error"])
	}
	steps := conversationStepsOf(t, done)
	if len(steps) != 1 || steps[0]["status"] != "completed" {
		t.Fatalf("steps=%v", steps)
	}
	calls := recorder.snapshot()
	sent := marshalJSONPython(calls[len(calls)-1].Messages)
	if strings.Contains(sent, "another-key") || strings.Contains(sent, `"secret"`) {
		t.Fatalf("secret leaked to model: %s", sent)
	}
	if !strings.Contains(sent, "已隐藏") && !strings.Contains(sent, "[已隐藏]") {
		t.Fatalf("redaction marker missing: %s", sent)
	}
}

func TestUnknownToolAndRoundLimitAndSecretRedaction(t *testing.T) {
	// Unknown tool is never dispatched and marks the step failed.
	recorder := newRecorder(
		replyStep(toolMessage("shell", map[string]any{"command": "echo unsafe"}, "call-1")),
		replyStep(textMessage("无法执行")),
	)
	env := newTestEnv(t, func(deps *Deps) { deps.Complete = recorder.complete })
	_, payload := env.postChat("admin", "未知工具")
	id, _ := payload["id"].(string)
	done := env.waitConversation(id)
	steps := conversationStepsOf(t, done)
	if len(steps) != 1 || steps[0]["status"] != "failed" || steps[0]["tool"] != "shell" {
		t.Fatalf("unknown tool steps=%v", steps)
	}
	if !strings.Contains(steps[0]["result"].(string), "未知工具") {
		t.Fatalf("unknown tool result=%v", steps[0]["result"])
	}

	// max_rounds bounds the loop and reports the frozen Chinese error.
	roundRecorder := newRecorder(
		replyStep(toolMessage("list_presets", map[string]any{}, "call-1")),
		replyStep(toolMessage("list_presets", map[string]any{}, "call-2")),
		replyStep(toolMessage("list_presets", map[string]any{}, "call-3")),
	)
	env2 := newTestEnv(t, func(deps *Deps) {
		deps.Complete = roundRecorder.complete
		deps.Tools.ListPresets = func(ctx context.Context) ([]map[string]any, error) { return []map[string]any{}, nil }
	})
	env2.configure(map[string]any{"max_rounds": 1, "max_tool_calls": 3})
	_, p2 := env2.postChat("admin", "循环")
	id2, _ := p2["id"].(string)
	done2 := env2.waitConversation(id2)
	if done2["status"] != "failed" || !strings.Contains(done2["error"].(string), "已达到本次分析轮数上限，请查看操作预览或继续提问") {
		t.Fatalf("round limit result status=%v error=%v", done2["status"], done2["error"])
	}
	if len(conversationStepsOf(t, done2)) != 1 {
		t.Fatalf("max_rounds=1 steps=%d", len(conversationStepsOf(t, done2)))
	}

	// Errors redact the model API key.
	secretRecorder := newRecorder(errorStep(&sidecar.AIError{Message: "failed " + testAPIKey}))
	env3 := newTestEnv(t, func(deps *Deps) { deps.Complete = secretRecorder.complete })
	_, p3 := env3.postChat("admin", "秘密")
	id3, _ := p3["id"].(string)
	done3 := env3.waitConversation(id3)
	serialized := marshalJSONPython(done3)
	if strings.Contains(serialized, testAPIKey) {
		t.Fatalf("API key leaked in conversation error: %s", serialized)
	}
	if done3["status"] != "failed" || !strings.Contains(done3["error"].(string), "[已隐藏]") {
		t.Fatalf("error redaction = %v", done3["error"])
	}
}

func TestToolCallLimitAndMetadataPreserve(t *testing.T) {
	several := toolMessages(
		[2]any{"list_presets", map[string]any{}},
		[2]any{"list_presets", map[string]any{}},
	)
	recorder := newRecorder(replyStep(several))
	env := newTestEnv(t, func(deps *Deps) {
		deps.Complete = recorder.complete
		deps.Tools.ListPresets = func(ctx context.Context) ([]map[string]any, error) { return []map[string]any{}, nil }
	})
	env.configure(map[string]any{"max_tool_calls": 1})
	_, payload := env.postChat("admin", "调用两个工具")
	id, _ := payload["id"].(string)
	done := env.waitConversation(id)
	if done["status"] != "failed" || !strings.Contains(done["error"].(string), "已达到本次工具调用上限，请缩小范围或继续提问") {
		t.Fatalf("tool limit status=%v error=%v", done["status"], done["error"])
	}
}

func TestMetadataPreviewPreservesFieldsAndTracksChanges(t *testing.T) {
	task := map[string]any{
		"status": "succeeded",
		"progress": map[string]any{"metadata": map[string]any{
			"dvdid": "TEST-001", "title": "old", "actress": []any{"Actor"},
		}},
	}
	env := newTestEnv(t, func(deps *Deps) {
		deps.Tools.GetTask = func(ctx context.Context, taskID string) (map[string]any, error) {
			return task, nil
		}
	})
	proposal, err := env.service.prepareAction(context.Background(), "update_metadata", map[string]any{
		"task_id": "task", "title": "new",
	})
	if err != nil {
		t.Fatalf("prepare update_metadata: %v", err)
	}
	args, _ := proposal["arguments"].(map[string]any)
	actress, _ := args["actress"].([]any)
	if args["dvdid"] != "TEST-001" || args["title"] != "new" || len(actress) != 1 || actress[0] != "Actor" {
		t.Fatalf("prepared metadata = %v", args)
	}
	progress := task["progress"].(map[string]any)
	metadata := progress["metadata"].(map[string]any)
	metadata["title"] = "changed"
	updated, err := env.service.prepareAction(context.Background(), "update_metadata", args)
	if err != nil {
		t.Fatalf("re-prepare: %v", err)
	}
	if jsonEqual(proposal["snapshot"], updated["snapshot"]) {
		t.Fatal("metadata change did not change the snapshot digest")
	}
	task["status"] = "queued"
	if _, err := env.service.prepareAction(context.Background(), "update_metadata", map[string]any{"task_id": "task"}); err == nil || err.Error() != "任务仍在执行，请结束后再更新资料" {
		t.Fatalf("running task error = %v", err)
	}
}

func TestActionConfirmRejectAndSnapshotMismatch(t *testing.T) {
	var created []map[string]any
	recorder := newRecorder(
		replyStep(toolMessage("create_task", map[string]any{"input_directory": "/video/example"}, "call-1")),
		replyStep(textMessage("请检查并确认创建任务。")),
	)
	env := newTestEnv(t, func(deps *Deps) {
		deps.Complete = recorder.complete
		deps.Tools.StartTask = func(ctx context.Context, body map[string]any) (any, error) {
			created = append(created, body)
			return map[string]any{"count": 1, "scan": true}, nil
		}
	})
	_, payload := env.postChat("admin", "请创建刮削任务")
	id, _ := payload["id"].(string)
	done := env.waitConversation(id)
	if len(created) != 0 {
		t.Fatal("create_task executed before confirmation")
	}
	actions := conversationActionsOf(t, done)
	if len(actions) != 1 || actions[0]["status"] != "pending" || actions[0]["tool"] != "create_task" {
		t.Fatalf("actions=%v", actions)
	}
	if _, exposed := actions[0]["snapshot"]; exposed {
		t.Fatal("public action exposed snapshot")
	}
	actionID := actions[0]["id"].(string)
	path := "/api/ai/conversations/" + id + "/actions/" + actionID
	resp, approved := env.doMap("POST", path, "admin", map[string]any{"approve": true})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("approve status=%d body=%v", resp.StatusCode, approved)
	}
	approvedActions := conversationActionsOf(t, approved)
	if len(created) != 1 || approvedActions[0]["status"] != "completed" || approvedActions[0]["result"] == nil {
		t.Fatalf("approved actions=%v created=%v", approvedActions, created)
	}
	resp, _ = env.doMap("POST", path, "admin", map[string]any{"approve": true})
	if resp.StatusCode != http.StatusConflict || len(created) != 1 {
		t.Fatalf("second approve status=%d created=%d", resp.StatusCode, len(created))
	}

	// Rejected action never runs and cannot later be approved.
	recorder2 := newRecorder(
		replyStep(toolMessage("create_task", map[string]any{"input_directory": "/video/example"}, "call-1")),
		replyStep(textMessage("待确认")),
	)
	env2 := newTestEnv(t, func(deps *Deps) {
		deps.Complete = recorder2.complete
		deps.Tools.StartTask = func(ctx context.Context, body map[string]any) (any, error) {
			t.Fatal("rejected action executed")
			return nil, nil
		}
	})
	_, p2 := env2.postChat("admin", "请创建刮削任务")
	id2, _ := p2["id"].(string)
	done2 := env2.waitConversation(id2)
	action2 := conversationActionsOf(t, done2)[0]
	path2 := "/api/ai/conversations/" + id2 + "/actions/" + action2["id"].(string)
	resp, rejected := env2.doMap("POST", path2, "admin", map[string]any{"approve": false})
	if resp.StatusCode != http.StatusOK || conversationActionsOf(t, rejected)[0]["status"] != "rejected" {
		t.Fatalf("reject response=%v", rejected)
	}
	resp, _ = env2.doMap("POST", path2, "admin", map[string]any{"approve": true})
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("approve rejected status=%d", resp.StatusCode)
	}

	// Snapshot mismatch blocks confirming a stale preset preview.
	preset := map[string]any{
		"id": "default", "name": "默认",
		"form_values":      map[string]any{"crawler": map[string]any{"required_keys": []any{"cover", "title"}}},
		"task_concurrency": 1,
	}
	updateCalls := 0
	recorder3 := newRecorder(
		replyStep(toolMessage("change_preset", map[string]any{
			"preset_id": "default", "changes": map[string]any{"crawler": map[string]any{"required_keys": []any{"title"}}},
		}, "call-1")),
		replyStep(textMessage("待确认")),
	)
	env3 := newTestEnv(t, func(deps *Deps) {
		deps.Complete = recorder3.complete
		deps.Tools.GetPreset = func(ctx context.Context, presetID string) (map[string]any, error) {
			return preset, nil
		}
		deps.Tools.PreparePreset = func(ctx context.Context, presetID, name string, form map[string]any) error { return nil }
		deps.Tools.UpdatePreset = func(ctx context.Context, presetID string, body map[string]any) (map[string]any, error) {
			updateCalls++
			return map[string]any{"id": presetID, "name": body["name"]}, nil
		}
	})
	_, p3 := env3.postChat("admin", "修改预设")
	id3, _ := p3["id"].(string)
	done3 := env3.waitConversation(id3)
	action3 := conversationActionsOf(t, done3)[0]
	preset["name"] = "其他修改"
	path3 := "/api/ai/conversations/" + id3 + "/actions/" + action3["id"].(string)
	resp, conflict := env3.doMap("POST", path3, "admin", map[string]any{"approve": true})
	if resp.StatusCode != http.StatusConflict || conflict["detail"] != "相关配置或资料已更改，请取消此操作并重新生成" {
		t.Fatalf("stale preset status=%d body=%v", resp.StatusCode, conflict)
	}
	if updateCalls != 0 {
		t.Fatal("stale preset action executed")
	}
}

func TestPresetPatchPreservesExistingKeys(t *testing.T) {
	preset := map[string]any{
		"id": "default", "name": "默认", "task_concurrency": 2,
		"form_values": map[string]any{
			"network":    map[string]any{"proxy_server": "http://localhost:7890"},
			"translator": map[string]any{"engine": map[string]any{"api_key": "existing-secret"}},
			"summarizer": map[string]any{"move_files": true},
		},
	}
	var captured map[string]any
	env := newTestEnv(t, func(deps *Deps) {
		deps.Tools.GetPreset = func(ctx context.Context, presetID string) (map[string]any, error) { return preset, nil }
		deps.Tools.PreparePreset = func(ctx context.Context, presetID, name string, form map[string]any) error { return nil }
		deps.Tools.UpdatePreset = func(ctx context.Context, presetID string, body map[string]any) (map[string]any, error) {
			captured = body
			return map[string]any{"id": presetID, "name": body["name"]}, nil
		}
	})
	action, err := env.service.prepareAction(context.Background(), "change_preset", map[string]any{
		"preset_id": "default", "changes": map[string]any{"summarizer": map[string]any{"move_files": false}},
	})
	if err != nil {
		t.Fatalf("prepare change_preset: %v", err)
	}
	args, _ := action["arguments"].(map[string]any)
	if _, err := env.service.executeTool(context.Background(), "change_preset", args, true, sidecar.DefaultAISettings()); err != nil {
		t.Fatalf("execute change_preset: %v", err)
	}
	if captured == nil {
		t.Fatal("UpdatePreset was not called")
	}
	form, _ := captured["form"].(map[string]any)
	translator, _ := form["translator"].(map[string]any)
	engine, _ := translator["engine"].(map[string]any)
	summarizer, _ := form["summarizer"].(map[string]any)
	if engine["api_key"] != "existing-secret" || summarizer["move_files"] != false {
		t.Fatalf("merged form=%v", form)
	}
	if concurrency, _ := toIntStrict(captured["task_concurrency"]); concurrency != 2 {
		t.Fatalf("task_concurrency=%v", captured["task_concurrency"])
	}
}

func TestConversationManagementOwnershipAndLegacyRecovery(t *testing.T) {
	recorder := newRecorder(
		replyStep(textMessage("完成")),
		replyStep(textMessage("完成")),
	)
	env := newTestEnv(t, func(deps *Deps) { deps.Complete = recorder.complete })
	_, first := env.postChat("admin", "第一段对话")
	firstID, _ := first["id"].(string)
	env.waitConversation(firstID)
	_, second := env.postChat("admin", "第二段对话")
	secondID, _ := second["id"].(string)
	env.waitConversation(secondID)

	resp, rawList := env.doAny("GET", "/api/ai/conversations", "admin", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list status=%d", resp.StatusCode)
	}
	items, _ := rawList.([]any)
	if len(items) != 2 {
		t.Fatalf("conversation list = %v", rawList)
	}
	for _, item := range items {
		m, _ := item.(map[string]any)
		if _, hasTurns := m["turns"]; hasTurns {
			t.Fatal("conversation summary must not include turns")
		}
	}

	path := "/api/ai/conversations/" + firstID
	resp, renamed := env.doMap("PATCH", path, "admin", map[string]any{"title": "新标题"})
	if resp.StatusCode != http.StatusOK || renamed["title"] != "新标题" {
		t.Fatalf("rename status=%d body=%v", resp.StatusCode, renamed)
	}
	resp, _ = env.doMap("PATCH", path, "admin", map[string]any{"title": "   "})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("blank title status=%d", resp.StatusCode)
	}
	resp, _ = env.doMap("PATCH", path, "admin", map[string]any{"title": strings.Repeat("长", 81)})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("long title status=%d", resp.StatusCode)
	}
	for _, method := range []string{"GET", "PATCH", "DELETE"} {
		var body any
		if method == "PATCH" {
			body = map[string]any{"title": "不能修改"}
		}
		resp, _ := env.doMap(method, path, "another-admin", body)
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s other owner status=%d want 404", method, resp.StatusCode)
		}
	}
	resp, _ = env.doMap("POST", path+"/stop", "another-admin", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("stop other owner status=%d", resp.StatusCode)
	}
	resp, _ = env.doMap("DELETE", path, "admin", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete status=%d", resp.StatusCode)
	}
	resp, _ = env.doMap("GET", path, "admin", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("deleted conversation status=%d", resp.StatusCode)
	}

	// Restart marks running turns/actions failed/unknown.
	restartID := newHexID()
	restartConv := Conversation{
		"id": restartID, "owner": "admin", "title": "重启", "status": "running",
		"turns": []any{map[string]any{"id": "u", "role": "user", "content": "hi"},
			map[string]any{"id": "a", "role": "assistant", "content": "", "status": "running"}},
		"actions": []any{map[string]any{"id": "action", "status": "executing", "tool": "create_task", "arguments": map[string]any{}}},
		"steps":   []any{},
	}
	if err := env.service.saveConversationLocked(restartConv); err != nil {
		t.Fatal(err)
	}
	resp, recovered := env.doMap("GET", "/api/ai/conversations/"+restartID, "admin", nil)
	if resp.StatusCode != http.StatusOK || recovered["status"] != "failed" || recovered["error"] != restartErrorText {
		t.Fatalf("restart recovery status=%d body=%v", resp.StatusCode, recovered)
	}
	if conversationActionsOf(t, recovered)[0]["status"] != "unknown" {
		t.Fatalf("restart action=%v", conversationActionsOf(t, recovered)[0])
	}

	// Legacy rows get a derived title and legacy-N turn ids.
	legacyID := newHexID()
	legacy := Conversation{
		"id": legacyID, "owner": "admin", "status": "completed",
		"turns":   []any{map[string]any{"role": "user", "content": "旧对话"}},
		"actions": []any{}, "steps": []any{},
	}
	if err := env.service.saveConversationLocked(legacy); err != nil {
		t.Fatal(err)
	}
	_, legacyPayload := env.doMap("GET", "/api/ai/conversations/"+legacyID, "admin", nil)
	if legacyPayload["title"] != "旧对话" || conversationTurnsOf(t, legacyPayload)[0]["id"] != "legacy-0" {
		t.Fatalf("legacy payload=%v", legacyPayload)
	}
}

func TestRunningConversationCannotBeDeletedOrRenamed(t *testing.T) {
	env := newTestEnv(t, nil)
	id := newHexID()
	conv := Conversation{
		"id": id, "owner": "admin", "title": "运行中", "status": "running",
		"turns": []any{}, "actions": []any{}, "steps": []any{},
	}
	if err := env.service.saveConversationLocked(conv); err != nil {
		t.Fatal(err)
	}
	env.service.mu.Lock()
	env.service.active[id] = true
	env.service.mu.Unlock()
	resp, _ := env.doMap("DELETE", "/api/ai/conversations/"+id, "admin", nil)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("delete running status=%d", resp.StatusCode)
	}
	resp, _ = env.doMap("PATCH", "/api/ai/conversations/"+id, "admin", map[string]any{"title": "新标题"})
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("rename running status=%d", resp.StatusCode)
	}
}

func TestChatValidationAndActiveLimit(t *testing.T) {
	env := newTestEnv(t, nil)
	env.configure(map[string]any{"enabled": false})
	resp, payload := env.postChat("admin", "hi")
	if resp.StatusCode != http.StatusBadRequest || payload["detail"] != "请先在系统设置中启用 AI 刮削并配置模型" {
		t.Fatalf("disabled status=%d body=%v", resp.StatusCode, payload)
	}
	env.configure(map[string]any{"enabled": true, "api_key": testAPIKey, "base_url": "https://llm.test/v1", "model": "test-model"})
	resp, _ = env.postChat("admin", "   ")
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("blank message status=%d", resp.StatusCode)
	}
	resp, _ = env.postChat("admin", strings.Repeat("a", 12001))
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("long message status=%d", resp.StatusCode)
	}
	resp, _ = env.doMap("POST", "/api/ai/chat", "admin", map[string]any{"message": "hi", "conversation_id": "bad"})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("bad conversation_id status=%d", resp.StatusCode)
	}
	env.service.mu.Lock()
	env.service.active["a"] = true
	env.service.active["b"] = true
	env.service.mu.Unlock()
	resp, payload = env.postChat("admin", "并发")
	if resp.StatusCode != http.StatusConflict || payload["detail"] != "AI 正在处理其他请求，请稍后重试" {
		t.Fatalf("active limit status=%d body=%v", resp.StatusCode, payload)
	}
}

func TestSkillHTTPRoutes(t *testing.T) {
	env := newTestEnv(t, nil)
	resp, rawList := env.doAny("GET", "/api/ai/skills", "admin", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("skills status=%d", resp.StatusCode)
	}
	items, _ := rawList.([]any)
	if len(items) < 7 {
		t.Fatalf("skills list=%v", rawList)
	}
	first, _ := items[0].(map[string]any)
	if _, hasSource := first["source"]; hasSource {
		t.Fatal("skills catalog must not include source")
	}
	source := "---\nname: local-rule\ndescription: Test rule\n---\n\nKeep verified metadata.\n"
	resp, saved := env.doMap("PUT", "/api/ai/skills", "admin", map[string]any{"source": source})
	if resp.StatusCode != http.StatusOK || saved["source"] != source {
		t.Fatalf("save skill status=%d body=%v", resp.StatusCode, saved)
	}
	resp, got := env.doMap("GET", "/api/ai/skills/local-rule", "admin", nil)
	if resp.StatusCode != http.StatusOK || got["source"] != source {
		t.Fatalf("get skill status=%d body=%v", resp.StatusCode, got)
	}
	resp, _ = env.doMap("PUT", "/api/ai/skills", "admin", map[string]any{"source": "not a skill"})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid skill status=%d", resp.StatusCode)
	}
	resp, _ = env.doMap("DELETE", "/api/ai/skills/local-rule", "admin", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete skill status=%d", resp.StatusCode)
	}
	resp, _ = env.doMap("GET", "/api/ai/skills/local-rule", "admin", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("deleted skill GET status=%d", resp.StatusCode)
	}
	resp, _ = env.doMap("DELETE", "/api/ai/skills/javsp-scrape", "admin", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete builtin status=%d", resp.StatusCode)
	}
	resp, restored := env.doAny("POST", "/api/ai/skills/restore-defaults", "admin", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("restore status=%d", resp.StatusCode)
	}
	found := false
	for _, item := range restored.([]any) {
		if m, _ := item.(map[string]any); m["name"] == "javsp-scrape" {
			found = true
		}
	}
	if !found {
		t.Fatal("restore-defaults did not return javsp-scrape")
	}
}

func TestTestSearchUsesUnsavedSettings(t *testing.T) {
	var captured sidecar.AISettings
	calls := 0
	env := newTestEnv(t, func(deps *Deps) {
		deps.Tools.SearchWeb = func(ctx context.Context, query string, config sidecar.AISettings) ([]map[string]any, error) {
			calls++
			captured = config
			if calls == 1 {
				return []map[string]any{{"title": "result"}}, nil
			}
			if calls == 2 {
				return nil, nil
			}
			return nil, &sidecar.AIError{Message: "未能取得搜索结果，请检查搜索服务、JSON 输出配置及网络连接"}
		}
	})
	resp, payload := env.doMap("POST", "/api/ai/test-search", "admin", map[string]any{"search_results": 4})
	if resp.StatusCode != http.StatusOK || payload["message"] != "搜索连接成功，取得 1 条公开结果" || payload["count"] != float64(1) {
		t.Fatalf("test-search status=%d body=%v", resp.StatusCode, payload)
	}
	if captured.SearchResults != 4 {
		t.Fatalf("unsaved search_results = %d want 4", captured.SearchResults)
	}
	saved, _ := env.store.LoadAISettings()
	if saved.SearchResults != 8 {
		t.Fatalf("test-search mutated saved settings: %d", saved.SearchResults)
	}
	resp, payload = env.doMap("POST", "/api/ai/test-search", "admin", map[string]any{})
	if resp.StatusCode != http.StatusOK || payload["message"] != "搜索服务已响应，但未返回可用的公开结果" || payload["count"] != float64(0) {
		t.Fatalf("empty test-search status=%d body=%v", resp.StatusCode, payload)
	}
	resp, payload = env.doMap("POST", "/api/ai/test-search", "admin", map[string]any{})
	if resp.StatusCode != http.StatusBadRequest || payload["detail"] != "未能取得搜索结果，请检查搜索服务、JSON 输出配置及网络连接" {
		t.Fatalf("error test-search status=%d body=%v", resp.StatusCode, payload)
	}
	resp, payload = env.doMap("POST", "/api/ai/test-search", "admin", map[string]any{"context_tokens": 8192, "max_output_tokens": 8192})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid limits status=%d body=%v", resp.StatusCode, payload)
	}
}

func TestRoutesAndGuardCoverFrozenTable(t *testing.T) {
	root := t.TempDir()
	var guarded []string
	service := New(Deps{
		DataDir: filepath.Join(root, "data"),
		Guard: func(method, path string, next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				guarded = append(guarded, method+" "+path)
				next.ServeHTTP(w, r)
			})
		},
	})
	expected := []struct{ method, path string }{
		{"POST", "/api/ai/chat"},
		{"GET", "/api/ai/conversations"},
		{"DELETE", "/api/ai/conversations/{conversation_id}"},
		{"GET", "/api/ai/conversations/{conversation_id}"},
		{"PATCH", "/api/ai/conversations/{conversation_id}"},
		{"POST", "/api/ai/conversations/{conversation_id}/actions/{action_id}"},
		{"POST", "/api/ai/conversations/{conversation_id}/stop"},
		{"GET", "/api/ai/skills"},
		{"PUT", "/api/ai/skills"},
		{"POST", "/api/ai/skills/restore-defaults"},
		{"DELETE", "/api/ai/skills/{name}"},
		{"GET", "/api/ai/skills/{name}"},
		{"POST", "/api/ai/test-search"},
	}
	specs := service.Routes()
	if len(specs) != len(expected) {
		t.Fatalf("routes=%d want %d", len(specs), len(expected))
	}
	for i, want := range expected {
		if specs[i].Method != want.method || specs[i].FrozenPath != want.path || specs[i].Auth != "admin" {
			t.Errorf("route %d = %+v want %+v", i, specs[i], want)
		}
	}
	mux := http.NewServeMux()
	service.RegisterRoutes(mux)
	server := httptest.NewServer(mux)
	defer server.Close()
	resp, err := http.Get(server.URL + "/api/ai/skills")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(guarded) == 0 || guarded[0] != "GET /api/ai/skills" {
		t.Fatalf("guarded=%v status=%d", guarded, resp.StatusCode)
	}
}
