package aichat

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"javsp-go/internal/sidecar"
)

func TestSSEStreamingProgressPersistedAndRedacted(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	aiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"reasoning_content":"模型提供的分析 private-ai-key"}}]}`+"\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		time.Sleep(550 * time.Millisecond)
		fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"content":"部分回复"}}]}`+"\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		close(started)
		<-release
		fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"content":"完成"}}]}`+"\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer aiServer.Close()

	env := newTestEnv(t, func(deps *Deps) { deps.HTTPClient = aiServer.Client() })
	env.configure(map[string]any{"base_url": aiServer.URL})
	resp, payload := env.postChat("admin", "流式测试")
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST chat status=%d body=%v", resp.StatusCode, payload)
	}
	id := payload["id"].(string)
	<-started

	// While the stream is open, progress is persisted and secrets are hidden.
	deadline := time.Now().Add(2 * time.Second)
	var snapshot map[string]any
	for {
		_, snapshot = env.doMap("GET", "/api/ai/conversations/"+id, "admin", nil)
		turns := conversationTurnsOf(t, snapshot)
		if len(turns) >= 2 {
			content, _ := turns[len(turns)-1]["content"].(string)
			if strings.Contains(content, "部分回复") {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("progress not persisted while running: %v", snapshot)
		}
		time.Sleep(15 * time.Millisecond)
	}
	if snapshot["status"] != "running" {
		t.Fatalf("mid-stream status=%v", snapshot["status"])
	}
	midTurns := conversationTurnsOf(t, snapshot)
	assistant := midTurns[len(midTurns)-1]
	reasoning, _ := assistant["reasoning_content"].(string)
	if !strings.Contains(reasoning, "模型提供的分析") || strings.Contains(marshalJSONPython(snapshot), testAPIKey) {
		t.Fatalf("mid-stream reasoning = %q snapshot=%s", reasoning, marshalJSONPython(snapshot))
	}
	close(release)
	done := env.waitConversation(id)
	finalTurns := conversationTurnsOf(t, done)
	final := finalTurns[len(finalTurns)-1]
	if final["content"] != "部分回复完成" || final["status"] != "completed" || final["phase"] != "" {
		t.Fatalf("final turn = %v", final)
	}
	if !strings.Contains(final["reasoning_content"].(string), "[已隐藏]") || strings.Contains(marshalJSONPython(done), testAPIKey) {
		t.Fatalf("final reasoning = %v", final["reasoning_content"])
	}
}

func TestStopPreservesPartialReplyAndPreventsTools(t *testing.T) {
	var env *testEnv
	var convID string
	ready := make(chan struct{})
	var toolCalls int32
	var stopStatus int32
	completer := func(ctx context.Context, config sidecar.AISettings, messages []map[string]any, tools []map[string]any, onUpdate func(string, string)) (*sidecar.AIMessage, error) {
		<-ready
		onUpdate("已收到的回复", "")
		req, _ := http.NewRequest(http.MethodPost, env.server.URL+"/api/ai/conversations/"+convID+"/stop", nil)
		req.Header.Set("X-Test-User", "admin")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return nil, err
		}
		resp.Body.Close()
		atomic.StoreInt32(&stopStatus, int32(resp.StatusCode))
		return toolMessage("list_presets", map[string]any{}, "call-1"), nil
	}
	env = newTestEnv(t, func(deps *Deps) {
		deps.Complete = completer
		deps.Tools.ListPresets = func(ctx context.Context) ([]map[string]any, error) {
			atomic.AddInt32(&toolCalls, 1)
			return []map[string]any{}, nil
		}
	})
	resp, payload := env.postChat("admin", "停止测试")
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST chat status=%d body=%v", resp.StatusCode, payload)
	}
	convID = payload["id"].(string)
	close(ready)
	done := env.waitConversation(convID)
	if done["status"] != "stopped" || done["error"] != "" {
		t.Fatalf("stop status=%v error=%v", done["status"], done["error"])
	}
	if atomic.LoadInt32(&stopStatus) != http.StatusOK {
		t.Fatalf("stop endpoint status=%d", stopStatus)
	}
	turns := conversationTurnsOf(t, done)
	last := turns[len(turns)-1]
	if last["content"] != "已收到的回复" || last["status"] != "stopped" {
		t.Fatalf("stopped turn = %v", last)
	}
	if atomic.LoadInt32(&toolCalls) != 0 || len(conversationStepsOf(t, done)) != 0 {
		t.Fatalf("tool executed after stop: calls=%d steps=%v", toolCalls, conversationStepsOf(t, done))
	}
}

func TestStopBlockedWhileConfirmedActionExecuting(t *testing.T) {
	env := newTestEnv(t, nil)
	id := newHexID()
	conv := Conversation{
		"id": id, "owner": "admin", "title": "执行中", "status": "completed",
		"turns":   []any{},
		"actions": []any{map[string]any{"id": "action", "status": "executing", "tool": "create_task", "arguments": map[string]any{}}},
		"steps":   []any{},
	}
	if err := env.service.saveConversationLocked(conv); err != nil {
		t.Fatal(err)
	}
	resp, payload := env.doMap("POST", "/api/ai/conversations/"+id+"/stop", "admin", nil)
	if resp.StatusCode != http.StatusConflict || payload["detail"] != "已确认的操作正在执行，请等待执行结果" {
		t.Fatalf("stop executing status=%d body=%v", resp.StatusCode, payload)
	}
}

func TestSummaryIsIncrementalAndPreservesToolEvidence(t *testing.T) {
	env := newTestEnv(t, nil)
	env.configure(map[string]any{"history_messages": 2})
	id := newHexID()
	conv := Conversation{
		"id": id, "owner": "admin", "title": "摘要", "status": "completed",
		"turns": []any{
			map[string]any{"id": "u1", "role": "user", "content": "保留预设"},
			map[string]any{"id": "a1", "role": "assistant", "content": "等待确认"},
		},
		"actions": []any{},
		"steps": []any{map[string]any{
			"id": "s1", "turn_id": "a1", "tool": "list_presets", "result": "真实资料", "status": "completed",
		}},
	}
	if err := env.service.saveConversationLocked(conv); err != nil {
		t.Fatal(err)
	}
	recorder := newRecorder(
		replyStep(textMessage("保留预设，未执行")),
		replyStep(textMessage("答复")),
	)
	env.service.deps.Complete = recorder.complete
	resp, payload := env.doMap("POST", "/api/ai/chat", "admin", map[string]any{"message": "新问题", "conversation_id": id})
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST chat status=%d body=%v", resp.StatusCode, payload)
	}
	done := env.waitConversation(id)
	summary, _ := done["context_summary"].(map[string]any)
	if summarizeThrough, _ := toIntStrict(summary["through"]); summarizeThrough != 2 || summary["text"] != "保留预设，未执行" {
		t.Fatalf("context_summary=%v", done["context_summary"])
	}
	turns := conversationTurnsOf(t, done)
	if turns[0]["content"] != "保留预设" || turns[1]["content"] != "等待确认" {
		t.Fatalf("history turns mutated: %v", turns[:2])
	}
	calls := recorder.snapshot()
	if len(calls) != 2 {
		t.Fatalf("complete calls=%d want 2", len(calls))
	}
	if len(calls[0].Tools) != 0 {
		t.Fatalf("summary call included tools: %d", len(calls[0].Tools))
	}
	summarizeUser, _ := calls[0].Messages[1]["content"].(string)
	if !strings.Contains(summarizeUser, "真实资料") || !strings.Contains(summarizeUser, "已有摘要：") {
		t.Fatalf("summary material=%q", summarizeUser)
	}
	if !messagesContain(calls[1].Messages, "保留预设，未执行") || !messagesContain(calls[1].Messages, "摘要") {
		t.Fatalf("summary not injected into history: %v", calls[1].Messages)
	}

	// Second turn extends the incremental summary and keeps prior summary text.
	recorder2 := newRecorder(
		replyStep(textMessage("增量摘要")),
		replyStep(textMessage("继续答复")),
	)
	env.service.deps.Complete = recorder2.complete
	resp, payload = env.doMap("POST", "/api/ai/chat", "admin", map[string]any{"message": "继续", "conversation_id": id})
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("second POST status=%d body=%v", resp.StatusCode, payload)
	}
	done = env.waitConversation(id)
	summary, _ = done["context_summary"].(map[string]any)
	if summarizeThrough, _ := toIntStrict(summary["through"]); summarizeThrough != 4 || summary["text"] != "增量摘要" {
		t.Fatalf("incremental context_summary=%v", done["context_summary"])
	}
	calls2 := recorder2.snapshot()
	summarizeUser2, _ := calls2[0].Messages[1]["content"].(string)
	if !strings.Contains(summarizeUser2, "保留预设，未执行") || !strings.Contains(summarizeUser2, "新问题") {
		t.Fatalf("incremental material=%q", summarizeUser2)
	}
}

func TestSummaryFailureKeepsHistoryAndDoesNotExecute(t *testing.T) {
	env := newTestEnv(t, nil)
	env.configure(map[string]any{"history_messages": 2})
	id := newHexID()
	conv := Conversation{
		"id": id, "owner": "admin", "title": "失败", "status": "completed",
		"turns": []any{
			map[string]any{"id": "u0", "role": "user", "content": "old"},
			map[string]any{"id": "a0", "role": "assistant", "content": "reply"},
		},
		"actions": []any{}, "steps": []any{},
	}
	if err := env.service.saveConversationLocked(conv); err != nil {
		t.Fatal(err)
	}
	recorder := newRecorder(errorStep(&sidecar.AIError{Message: "摘要服务不可用"}))
	env.service.deps.Complete = recorder.complete
	resp, payload := env.doMap("POST", "/api/ai/chat", "admin", map[string]any{"message": "继续", "conversation_id": id})
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST chat status=%d body=%v", resp.StatusCode, payload)
	}
	done := env.waitConversation(id)
	if done["status"] != "failed" || done["error"] != "摘要服务不可用" {
		t.Fatalf("summary failure status=%v error=%v", done["status"], done["error"])
	}
	if _, hasSummary := done["context_summary"]; hasSummary {
		t.Fatal("failed summary still stored context_summary")
	}
	if conversationTurnsOf(t, done)[0]["content"] != "old" {
		t.Fatalf("history mutated after summary failure: %v", conversationTurnsOf(t, done))
	}
}

func TestSummarizeChunksLargeInput(t *testing.T) {
	recorder := newRecorder()
	env := newTestEnv(t, func(deps *Deps) { deps.Complete = recorder.complete })
	config := sidecar.DefaultAISettings()
	config.ContextTokens = 8192
	config.MaxOutputTokens = 512
	result, err := env.service.summarize(context.Background(), config, map[string]any{
		"html": strings.Repeat("网页资料", 6000),
	}, "已有要求", nil)
	if err != nil {
		t.Fatalf("summarize: %v", err)
	}
	if result != "完成" {
		t.Fatalf("summary result=%q", result)
	}
	calls := recorder.snapshot()
	if len(calls) <= 1 {
		t.Fatalf("large material not chunked: calls=%d", len(calls))
	}
	firstUser, _ := calls[0].Messages[1]["content"].(string)
	if !strings.Contains(firstUser, "已有要求") {
		t.Fatalf("first summary chunk missing previous summary: %q", truncateRunes(firstUser, 120))
	}
	secondUser, _ := calls[1].Messages[1]["content"].(string)
	if !strings.Contains(secondUser, "完成") {
		t.Fatalf("second summary chunk missing previous result: %q", truncateRunes(secondUser, 120))
	}
	for _, call := range calls {
		if len(call.Tools) != 0 {
			t.Fatal("summary request must not include tools")
		}
	}
}

func TestCompactContextReplacesWholeToolGroups(t *testing.T) {
	recorder := newRecorder()
	env := newTestEnv(t, func(deps *Deps) { deps.Complete = recorder.complete })
	firstCalls := []any{map[string]any{
		"id": "call-1", "type": "function",
		"function": map[string]any{"name": "read_webpage", "arguments": `{"url":"https://example.com"}`},
	}}
	latestCalls := []any{map[string]any{
		"id": "call-2", "type": "function",
		"function": map[string]any{"name": "list_presets", "arguments": `{}`},
	}}
	first := map[string]any{
		"role": "assistant", "content": "", "tool_calls": firstCalls,
		"anthropic_content": []any{map[string]any{"type": "tool_use", "id": "call-1", "name": "read_webpage", "input": map[string]any{}}},
	}
	messages := []map[string]any{
		{"role": "system", "content": "rules"},
		{"role": "user", "content": "完整的当前需求"},
		first,
		{"role": "tool", "tool_call_id": "call-1", "content": strings.Repeat("网页", 5000)},
		{"role": "assistant", "content": "", "tool_calls": latestCalls},
		{"role": "tool", "tool_call_id": "call-2", "content": "[]"},
	}
	config := sidecar.DefaultAISettings()
	config.ContextTokens = 8192
	config.MaxOutputTokens = 512
	fitted, err := env.service.compactContext(context.Background(), config, messages, nil, nil)
	if err != nil {
		t.Fatalf("compactContext: %v", err)
	}
	if len(messages) != 6 {
		t.Fatalf("compactContext mutated input length=%d", len(messages))
	}
	if fitted[0]["content"] != "rules" || fitted[1]["content"] != "完整的当前需求" {
		t.Fatalf("system/user prefix changed: %v", fitted[:2])
	}
	if _, keepsAnthropic := fitted[2]["anthropic_content"]; keepsAnthropic {
		t.Fatalf("compacted message kept anthropic_content: %v", fitted[2])
	}
	lastTwo := fitted[len(fitted)-2:]
	if lastTwo[0]["tool_calls"] == nil || lastTwo[1]["tool_call_id"] != "call-2" {
		t.Fatalf("latest tool pair detached: %v", fitted)
	}
	converted := sidecar.AnthropicMessages(fitted)
	lastContent := converted[len(converted)-1]["content"].([]any)
	firstBlock, _ := lastContent[0].(map[string]any)
	if firstBlock["tool_use_id"] != "call-2" {
		t.Fatalf("anthropic conversion lost latest tool pair: %v", converted)
	}
}

func TestPromptReachesModelAndUsesLatestSetting(t *testing.T) {
	recorder := newRecorder(replyStep(textMessage("答复")))
	env := newTestEnv(t, func(deps *Deps) { deps.Complete = recorder.complete })
	env.configure(map[string]any{"system_prompt": "请优先描述分类匹配问题。"})
	_, payload := env.postChat("admin", "分析失败原因")
	id := payload["id"].(string)
	env.waitConversation(id)
	calls := recorder.snapshot()
	system, _ := calls[0].Messages[0]["content"].(string)
	if !strings.Contains(system, "请优先描述分类匹配问题。") {
		t.Fatalf("custom system_prompt missing: %q", truncateRunes(system, 200))
	}
	if strings.Contains(system, sidecar.DefaultSystemPrompt) {
		t.Fatal("custom prompt still carries default prompt")
	}
	if !strings.Contains(system, "必须如实告诉用户点击确认") {
		t.Fatal("permission rules missing when custom prompt is used")
	}
}

func TestLegacySettingsPromptDefault(t *testing.T) {
	recorder := newRecorder(replyStep(textMessage("答复")))
	env := newTestEnv(t, func(deps *Deps) { deps.Complete = recorder.complete })
	// Legacy ai-settings.json without system_prompt:
	raw := map[string]any{
		"enabled": true, "provider": "compatible", "base_url": "https://llm.test/v1",
		"model": "test-model", "api_key": testAPIKey, "timeout": 60,
	}
	data, _ := json.Marshal(raw)
	if err := os.WriteFile(filepath.Join(env.dataDir, "ai-settings.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	_, payload := env.postChat("admin", "你好")
	id := payload["id"].(string)
	env.waitConversation(id)
	calls := recorder.snapshot()
	system, _ := calls[0].Messages[0]["content"].(string)
	if !strings.Contains(system, sidecar.DefaultSystemPrompt) {
		t.Fatalf("legacy settings did not fall back to default prompt: %q", truncateRunes(system, 200))
	}
}

func TestChatAgainstRealAIServerJSONResponse(t *testing.T) {
	var requests int32
	var captured map[string]any
	var authHeader string
	aiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		authHeader = r.Header.Get("Authorization")
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		captured = payload
		if r.URL.Path != "/chat/completions" {
			t.Errorf("AI path = %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"finish_reason":"stop","message":{"content":"真实回复","reasoning_content":"想了想"}}]}`)
	}))
	defer aiServer.Close()
	env := newTestEnv(t, func(deps *Deps) { deps.HTTPClient = aiServer.Client() })
	env.configure(map[string]any{"base_url": aiServer.URL})
	resp, payload := env.postChat("admin", "真实服务回复")
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST chat status=%d body=%v", resp.StatusCode, payload)
	}
	done := env.waitConversation(payload["id"].(string))
	if done["status"] != "completed" {
		t.Fatalf("conversation status=%v error=%v", done["status"], done["error"])
	}
	turns := conversationTurnsOf(t, done)
	last := turns[len(turns)-1]
	if last["content"] != "真实回复" || last["reasoning_content"] != "想了想" || last["status"] != "completed" {
		t.Fatalf("assistant turn = %v", last)
	}
	if atomic.LoadInt32(&requests) != 1 || authHeader != "Bearer "+testAPIKey {
		t.Fatalf("requests=%d auth=%q", requests, authHeader)
	}
	if captured["stream"] != true || captured["model"] != "test-model" {
		t.Fatalf("AI payload = %v", captured)
	}
	if tools, _ := captured["tools"].([]any); len(tools) != 18 {
		t.Fatalf("AI payload tools = %v", captured["tools"])
	}
}
