package sidecar

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func strPtr(s string) *string { return &s }

func TestAISettingsNormalizeMessages(t *testing.T) {
	base := DefaultAISettings()
	base.Provider = "compatible"
	base.MaxOutputTokens = 8192
	base.ContextTokens = 8192
	if _, err := NormalizeAISettings(base); err == nil || err.Error() != "最长上下文必须大于最大输出长度，需为输入资料留出空间" {
		t.Fatalf("context/output error = %v", err)
	}
	base = DefaultAISettings()
	base.SearchResults = 2
	base.SearchPages = 3
	if _, err := NormalizeAISettings(base); err == nil || err.Error() != "最多读取网页数不能超过搜索结果数" {
		t.Fatalf("search pages error = %v", err)
	}
	base = DefaultAISettings()
	base.BaseURL = "ftp://example.com"
	if _, err := NormalizeAISettings(base); err == nil || !strings.Contains(err.Error(), "模型 API 地址必须以 http:// 或 https:// 开头") {
		t.Fatalf("base url error = %v", err)
	}
	base = DefaultAISettings()
	base.BaseURL = "https://api.example.com/v1/"
	base.Model = "  model-x  "
	base.SystemPrompt = "   "
	got, err := NormalizeAISettings(base)
	if err != nil {
		t.Fatalf("normalize error: %v", err)
	}
	if got.BaseURL != "https://api.example.com/v1" || got.Model != "model-x" || got.SystemPrompt != DefaultSystemPrompt {
		t.Fatalf("normalized = %+v", got)
	}
	if err := ValidateAIConnection(DefaultAISettings()); err == nil || err.Error() != "请填写模型 API 地址和模型名称" {
		t.Fatalf("connection error = %v", err)
	}
	cfg := DefaultAISettings()
	cfg.Provider = "openai"
	cfg.BaseURL = "https://api.example.com"
	cfg.Model = "m"
	if err := ValidateAIConnection(cfg); err == nil || err.Error() != "请填写 API 密钥" {
		t.Fatalf("key error = %v", err)
	}
	cfg.Provider = "ollama"
	if err := ValidateAIConnection(cfg); err != nil {
		t.Fatalf("ollama needs no key: %v", err)
	}
}

func TestAISettingsStoreSaveAndRedact(t *testing.T) {
	dir := t.TempDir()
	store := NewAISettingsStore(dir)
	// Body overrides only specified fields; clear_api_key wipes; public view hides key.
	body := map[string]any{
		"base_url": "https://api.example.com/v1/", "model": "gpt-x", "api_key": "sk-secret",
		"provider": "openai", "timeout": 30, "translation_enabled": true,
	}
	settings, err := store.SaveSettings(body)
	if err != nil {
		t.Fatalf("save settings: %v", err)
	}
	if settings["has_api_key"] != true || settings["base_url"] != "https://api.example.com/v1" {
		t.Fatalf("public settings = %#v", settings)
	}
	if _, ok := settings["api_key"]; ok {
		t.Fatal("api_key must not be returned in public settings")
	}
	if _, ok := settings["translation_enabled"]; ok {
		t.Fatal("obsolete translation_enabled must be dropped")
	}
	full, err := store.LoadAISettings()
	if err != nil || full.APIKey == nil || *full.APIKey != "sk-secret" {
		t.Fatalf("stored key = %+v, %v", full, err)
	}
	if _, err := store.SaveSettings(map[string]any{"clear_api_key": true, "enabled": true}); err == nil {
		t.Fatal("enabled without api key must fail validation")
	}
	if _, err := store.SaveSettings(map[string]any{"clear_api_key": true}); err != nil {
		t.Fatalf("clear key: %v", err)
	}
	full, _ = store.LoadAISettings()
	if full.APIKey == nil || *full.APIKey != "" {
		t.Fatalf("key not cleared: %#v", full.APIKey)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "ai-settings.json"))
	if err != nil || !strings.Contains(string(raw), `"provider":"openai"`) {
		t.Fatalf("stored file = %s (%v)", raw, err)
	}
}

func TestRedactAndTokenEstimate(t *testing.T) {
	value := map[string]any{
		"api_key": "sk-1", "Authorization": "Bearer x", "text": "use sk-secret here",
		"url": "https://user:pass@example.com/x", "nested": []any{map[string]any{"password": "p", "apiKey": "k"}},
		"log": "token=abc123&x=1",
	}
	out := Redact(value, "sk-secret").(map[string]any)
	if out["api_key"] != "[已隐藏]" || out["Authorization"] != "[已隐藏]" {
		t.Fatalf("secret fields not redacted: %#v", out)
	}
	if strings.Contains(out["text"].(string), "sk-secret") {
		t.Fatalf("secret text leaked: %q", out["text"])
	}
	if !strings.Contains(out["url"].(string), "[已隐藏]@") {
		t.Fatalf("url credentials leaked: %q", out["url"])
	}
	if !strings.Contains(out["log"].(string), "token=[已隐藏]") {
		t.Fatalf("kv token leaked: %q", out["log"])
	}
	nested := out["nested"].([]any)[0].(map[string]any)
	if nested["password"] != "[已隐藏]" || nested["apiKey"] != "[已隐藏]" {
		t.Fatalf("nested redact = %#v", nested)
	}
	if got := EstimateTokens("abc"); got != 2 {
		t.Errorf("EstimateTokens(abc) = %d, want 2", got)
	}
	if got := EstimateTokens("中文"); got != 5 {
		t.Errorf("EstimateTokens(中文) = %d, want 5", got)
	}
	cfg := DefaultAISettings()
	cfg.ContextTokens = 8192
	cfg.MaxOutputTokens = 4096
	big := make([]map[string]any, 200)
	for i := range big {
		big[i] = map[string]any{"role": "user", "content": strings.Repeat("长文本", 100)}
	}
	if _, err := FitContext(cfg, big, nil); err == nil || !strings.Contains(err.Error(), "超过上下文上限") {
		t.Fatalf("fit context error = %v", err)
	}
}

func sseServer(t *testing.T, contentType string, lines []string, status int, inspect func(*http.Request)) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if inspect != nil {
			inspect(r)
		}
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		for _, line := range lines {
			_, _ = w.Write([]byte(line + "\n"))
		}
	}))
}

func aiConfig(baseURL string) AISettings {
	cfg := DefaultAISettings()
	cfg.BaseURL = baseURL
	cfg.Model = "test-model"
	cfg.APIKey = strPtr("sk-test")
	cfg.Timeout = 30
	return cfg
}

func TestCompleteOpenAIBlockingAndToolCalls(t *testing.T) {
	var authHeader, path string
	var payload map[string]any
	server := sseServer(t, "application/json", []string{
		`{"choices":[{"index":0,"finish_reason":"stop","message":{"content":"你好","reasoning_content":"想了想","tool_calls":[{"id":"call-1","type":"function","function":{"name":"search","arguments":"{\"q\":\"x\"}"}}]}}]}`,
	}, 200, func(r *http.Request) {
		authHeader = r.Header.Get("Authorization")
		path = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&payload)
	})
	defer server.Close()
	msg, err := Complete(context.Background(), aiConfig(server.URL), []map[string]any{{"role": "user", "content": "hi"}}, CompleteOptions{
		Tools: []map[string]any{{"type": "function", "function": map[string]any{"name": "search", "description": "d", "parameters": map[string]any{"type": "object"}}}},
	})
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	if authHeader != "Bearer sk-test" || path != "/chat/completions" {
		t.Fatalf("request auth=%q path=%q", authHeader, path)
	}
	if payload["stream"] != false || payload["model"] != "test-model" {
		t.Fatalf("payload = %#v", payload)
	}
	if msg.Content != "你好" || msg.ReasoningContent != "想了想" || len(msg.ToolCalls) != 1 {
		t.Fatalf("message = %+v", msg)
	}
	// Invalid tool arguments (non-object) rejected.
	badArgs := sseServer(t, "application/json", []string{
		`{"choices":[{"finish_reason":"stop","message":{"content":"","tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"[1,2]"}}]}}]}`,
	}, 200, nil)
	defer badArgs.Close()
	if _, err := Complete(context.Background(), aiConfig(badArgs.URL), []map[string]any{{"role": "user", "content": "hi"}}, CompleteOptions{}); err == nil || err.Error() != "模型工具参数必须是对象" {
		t.Fatalf("tool args error = %v", err)
	}
	// HTTP 401 mapping.
	unauthorized := sseServer(t, "application/json", []string{`{}`}, 401, nil)
	defer unauthorized.Close()
	if _, err := Complete(context.Background(), aiConfig(unauthorized.URL), []map[string]any{{"role": "user", "content": "hi"}}, CompleteOptions{}); err == nil || !strings.Contains(err.Error(), "HTTP 401）") || !strings.Contains(err.Error(), "API 密钥无效") {
		t.Fatalf("401 error = %v", err)
	}
	// Length finish reason error.
	length := sseServer(t, "application/json", []string{`{"choices":[{"finish_reason":"length","message":{"content":"x"}}]}`}, 200, nil)
	defer length.Close()
	if _, err := Complete(context.Background(), aiConfig(length.URL), []map[string]any{{"role": "user", "content": "hi"}}, CompleteOptions{}); err == nil || !strings.Contains(err.Error(), "回复超过了输出长度限制") {
		t.Fatalf("length error = %v", err)
	}
	// Empty content without tool calls.
	empty := sseServer(t, "application/json", []string{`{"choices":[{"finish_reason":"stop","message":{"content":"   "}}]}`}, 200, nil)
	defer empty.Close()
	if _, err := Complete(context.Background(), aiConfig(empty.URL), []map[string]any{{"role": "user", "content": "hi"}}, CompleteOptions{}); err == nil || err.Error() != "模型未返回内容" {
		t.Fatalf("empty error = %v", err)
	}
}

func TestCompleteOpenAIStreamParsing(t *testing.T) {
	server := sseServer(t, "text/event-stream", []string{
		": keepalive",
		`data: {"choices":[{"index":0,"delta":{"reasoning_content":"思"}}]}`,
		`data: {"choices":[{"index":0,"delta":{"content":"你"}}]}`,
		`data: {"choices":[{"index":0,"delta":{"content":"好"}}]}`,
		`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call-","type":"function","function":{"name":"sea","arguments":"{\"q\":"}}]}}]}`,
		`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"1","function":{"name":"rch","arguments":"\"x\"}"}}]}}]}`,
		`data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
		`data: [DONE]`,
	}, 200, nil)
	defer server.Close()
	var updates []string
	msg, err := Complete(context.Background(), aiConfig(server.URL), []map[string]any{{"role": "user", "content": "hi"}}, CompleteOptions{
		OnUpdate: func(content, reasoning string) { updates = append(updates, content+"|"+reasoning) },
	})
	if err != nil {
		t.Fatalf("stream complete: %v", err)
	}
	if msg.Content != "你好" || msg.ReasoningContent != "思" {
		t.Fatalf("streamed message = %+v", msg)
	}
	if len(msg.ToolCalls) != 1 {
		t.Fatalf("tool calls = %#v", msg.ToolCalls)
	}
	fn := msg.ToolCalls[0]["function"].(map[string]any)
	var args map[string]any
	if err := json.Unmarshal([]byte(fn["arguments"].(string)), &args); err != nil || args["q"] != "x" {
		t.Fatalf("tool args = %#v (%v)", fn["arguments"], err)
	}
	if len(updates) == 0 || updates[len(updates)-1] != "你好|思" {
		t.Fatalf("on_update = %#v", updates)
	}
}

func TestStreamResultErrors(t *testing.T) {
	deadline := time.Now().Add(time.Minute)
	// Missing finish marker -> premature disconnect error.
	if _, err := StreamResult(strings.NewReader("data: {\"choices\":[{\"delta\":{\"content\":\"a\"}}]}\n"), false, deadline, nil); err == nil || err.Error() != "模型连接提前断开，请重试；已收到的内容已保留" {
		t.Fatalf("unfinished error = %v", err)
	}
	// Error event.
	if _, err := StreamResult(strings.NewReader("data: {\"error\":{\"message\":\"x\"}}\n"), false, deadline, nil); err == nil || err.Error() != "接收模型回复时出错，请稍后重试" {
		t.Fatalf("error event = %v", err)
	}
	// Anthropic stream: content blocks text + tool_use, message_stop.
	stream := strings.Join([]string{
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"结论"}}`,
		`data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"tool-1","name":"search","input":{}}}`,
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"q\":\"a\"}"}}`,
		`data: {"type":"message_stop"}`,
	}, "\n") + "\n"
	result, err := StreamResult(strings.NewReader(stream), true, deadline, nil)
	if err != nil {
		t.Fatalf("anthropic stream: %v", err)
	}
	blocks := result["content"].([]any)
	if len(blocks) != 2 {
		t.Fatalf("blocks = %#v", blocks)
	}
	toolBlock := blocks[1].(map[string]any)
	if toolBlock["input"].(map[string]any)["q"] != "a" {
		t.Fatalf("tool input = %#v", toolBlock)
	}
	// Anthropic max_tokens stop reason.
	tooLong := "data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"max_tokens\"}}\n"
	if _, err := StreamResult(strings.NewReader(tooLong), true, deadline, nil); err == nil || !strings.Contains(err.Error(), "回复超过了输出长度限制") {
		t.Fatalf("max_tokens error = %v", err)
	}
}

func TestCompleteAnthropicBranch(t *testing.T) {
	var path string
	var payload map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		if r.Header.Get("x-api-key") != "sk-test" || r.Header.Get("anthropic-version") != "2023-06-01" {
			t.Errorf("anthropic headers missing: %#v", r.Header)
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"stop_reason":"end_turn","content":[{"type":"text","text":"答"},{"type":"thinking","thinking":"想"}]}`))
	}))
	defer server.Close()
	cfg := aiConfig(server.URL)
	cfg.Provider = "anthropic"
	msg, err := Complete(context.Background(), cfg, []map[string]any{
		{"role": "system", "content": "sys"}, {"role": "user", "content": "hi"},
	}, CompleteOptions{})
	if err != nil {
		t.Fatalf("anthropic complete: %v", err)
	}
	if path != "/messages" || payload["system"] != "sys" {
		t.Fatalf("path=%q payload=%#v", path, payload)
	}
	if msg.Content != "答" || msg.ReasoningContent != "想" {
		t.Fatalf("message = %+v", msg)
	}
}

func TestListModelsErrorsAndSorting(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"gpt-b"},{"id":"GPT-a"},{"id":""}]}`))
	}))
	defer server.Close()
	names, err := ListModels(context.Background(), aiConfig(server.URL), server.Client())
	if err != nil {
		t.Fatalf("list models: %v", err)
	}
	if len(names) != 2 || names[0] != "GPT-a" || names[1] != "gpt-b" {
		t.Fatalf("model names = %#v", names)
	}
	uno := sseServer(t, "application/json", []string{`{}`}, 401, nil)
	defer uno.Close()
	if _, err := ListModels(context.Background(), aiConfig(uno.URL), uno.Client()); err == nil || !strings.Contains(err.Error(), "API 密钥无效") {
		t.Fatalf("401 models error = %v", err)
	}
	notFound := sseServer(t, "application/json", []string{`{}`}, 404, nil)
	defer notFound.Close()
	if _, err := ListModels(context.Background(), aiConfig(notFound.URL), notFound.Client()); err == nil || !strings.Contains(err.Error(), "服务未提供模型列表") {
		t.Fatalf("404 models error = %v", err)
	}
}
func TestAIHostHTTPHandlers(t *testing.T) {
	dir := t.TempDir()
	store := NewAISettingsStore(dir)
	modelCalls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		modelCalls++
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/models") {
			_, _ = w.Write([]byte(`{"data":[{"id":"m1"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"connection_test","arguments":"{}"}}]}}]}`))
	}))
	defer server.Close()
	host := &AIHost{Store: store, Client: server.Client()}

	// PUT settings validation error uses the Python message contract.
	bad := strings.NewReader(`{"max_output_tokens":8192,"context_tokens":8192}`)
	rec := httptest.NewRecorder()
	host.SettingsHandler()(rec, httptest.NewRequest(http.MethodPut, "/api/ai/settings", bad))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "最长上下文必须大于最大输出长度") {
		t.Fatalf("bad settings = %d %s", rec.Code, rec.Body.String())
	}
	good := strings.NewReader(`{"provider":"openai","base_url":"` + server.URL + `","model":"m1","api_key":"sk-test"}`)
	rec = httptest.NewRecorder()
	host.SettingsHandler()(rec, httptest.NewRequest(http.MethodPut, "/api/ai/settings", good))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"has_api_key":true`) {
		t.Fatalf("put settings = %d %s", rec.Code, rec.Body.String())
	}
	// GET never exposes the key.
	rec = httptest.NewRecorder()
	host.SettingsHandler()(rec, httptest.NewRequest(http.MethodGet, "/api/ai/settings", nil))
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "sk-test") {
		t.Fatalf("get settings leaked key: %d %s", rec.Code, rec.Body.String())
	}
	// Models merges body with stored settings.
	rec = httptest.NewRecorder()
	host.ModelsHandler()(rec, httptest.NewRequest(http.MethodPost, "/api/ai/models", strings.NewReader(`{}`)))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"m1"`) {
		t.Fatalf("models = %d %s", rec.Code, rec.Body.String())
	}
	// Connection test reports tool calling support.
	rec = httptest.NewRecorder()
	host.TestHandler()(rec, httptest.NewRequest(http.MethodPost, "/api/ai/test", strings.NewReader(`{}`)))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"tools_supported":true`) || !strings.Contains(rec.Body.String(), "连接成功，工具调用可用") {
		t.Fatalf("test = %d %s", rec.Code, rec.Body.String())
	}
	if modelCalls < 2 {
		t.Fatalf("model calls = %d", modelCalls)
	}
}
