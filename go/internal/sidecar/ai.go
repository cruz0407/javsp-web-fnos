package sidecar

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"javsp-go/internal/contracts/pyjson"
)

// AIError is the user-facing AI host error (ai.AIError).
type AIError struct{ Message string }

func (e *AIError) Error() string { return e.Message }

func aiErr(format string, args ...any) error { return &AIError{Message: fmt.Sprintf(format, args...)} }

// DefaultSystemPrompt mirrors ai.DEFAULT_SYSTEM_PROMPT verbatim.
const DefaultSystemPrompt = `你是 JavSP WEB 的刮削助手，面向使用者提供简洁、明确、可执行的中文回答。

默认回复方式：
1. 第一句直接给结论，突出最重要的问题；不要以“我先读取规范、查看日志”等工作计划开场。
2. 按“结论 → 原因 → 下一步”组织内容，通常不超过 3 个要点、约 200～350 字；简单问题更短。用户明确要求详情、代码或完整清单时再展开，不为压缩篇幅省略关键风险或不确定性。
3. 分析失败任务时，按相同原因合并，说明数量、关键证据和处理建议。默认不逐条列出任务 ID、时间、全部番号、爬虫名单和原始日志，也不使用大表格。
4. 区分已确认原因与推测。尚未定位的冲突项、未验证的数据源必须直说；只检查了部分任务时，用一句话限定结论范围。
5. 下一步优先给出一个最有价值的动作。需要修改设置或重跑任务时，说明要做什么并生成可确认的操作，不把建议说成已经执行。
6. 工具过程和原始结果已在工具记录中显示，回复不要重复复述。避免重复结论、长篇免责声明和无关背景。

诊断回复示例（仅示范表达方式，实际数量和原因必须来自工具结果）：
最近检查的 6 个失败任务主要有两类问题：
- 4 个输出路径冲突：资料和图片已抓取成功，整理时发现目标已存在；具体冲突项尚未定位。
- 2 个未获取资料：当前分类未调用 FC2 专用来源，需先测试这些来源，才能确认是否为分类配置问题。
建议先测试这两个番号的 FC2 专用来源；对冲突任务，先核对已有输出是否完整，再决定如何重试。`

const (
	AIMaxResponseBytes   = 2_000_000
	AIMaxModelsBytes     = 2_000_000
	AIProgressCapability = "工具调用"
	AITextCapability     = "文本生成"
)

// AISettings mirrors ai.AISettings with its defaults and constraints.
type AISettings struct {
	Enabled         bool     `json:"enabled"`
	Provider        string   `json:"provider"`
	BaseURL         string   `json:"base_url"`
	Model           string   `json:"model"`
	APIKey          *string  `json:"api_key"`
	ClearAPIKey     bool     `json:"clear_api_key,omitempty"`
	Timeout         int      `json:"timeout"`
	SystemPrompt    string   `json:"system_prompt"`
	ContextTokens   int      `json:"context_tokens"`
	MaxOutputTokens int      `json:"max_output_tokens"`
	HistoryMessages int      `json:"history_messages"`
	Temperature     *float64 `json:"temperature"`
	MaxRounds       int      `json:"max_rounds"`
	MaxToolCalls    int      `json:"max_tool_calls"`
	SearchEnabled   bool     `json:"search_enabled"`
	SearchProvider  string   `json:"search_provider"`
	SearchURL       string   `json:"search_url"`
	SearchResults   int      `json:"search_results"`
	SearchPages     int      `json:"search_pages"`
	SearchPageChars int      `json:"search_page_chars"`
	SearchTimeout   int      `json:"search_timeout"`
}

func DefaultAISettings() AISettings {
	return AISettings{
		Enabled: false, Provider: "compatible", BaseURL: "", Model: "",
		Timeout: 60, SystemPrompt: DefaultSystemPrompt, ContextTokens: 65536,
		MaxOutputTokens: 4096, HistoryMessages: 16, MaxRounds: 6, MaxToolCalls: 12,
		SearchEnabled: true, SearchProvider: "bing", SearchURL: "",
		SearchResults: 8, SearchPages: 3, SearchPageChars: 16000, SearchTimeout: 15,
	}
}

var aiProviders = map[string]bool{"openai": true, "compatible": true, "deepseek": true, "ollama": true, "anthropic": true}
var aiSearchProviders = map[string]bool{"bing": true, "searxng": true}

// ValidateAIURL mirrors ai.AISettings.validate_url for base_url/search_url.
func ValidateAIURL(value string) (string, error) {
	value = strings.TrimRight(strings.TrimSpace(value), "/")
	if value == "" {
		return "", nil
	}
	parsed, err := url.Parse(value)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" ||
		parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", aiErr("模型 API 地址必须以 http:// 或 https:// 开头，且不能包含账号、查询参数或 # 片段")
	}
	return value, nil
}

// NormalizeAISettings applies validators/defaults and returns validation errors.
func NormalizeAISettings(s AISettings) (AISettings, error) {
	if !aiProviders[s.Provider] {
		return s, aiErr("不支持此提供商")
	}
	if !aiSearchProviders[s.SearchProvider] {
		return s, aiErr("不支持此搜索提供商")
	}
	if s.Timeout < 10 || s.Timeout > 120 {
		return s, aiErr("请求超时需在 10 到 120 秒之间")
	}
	if s.ContextTokens < 8192 || s.ContextTokens > 1048576 {
		return s, aiErr("上下文上限需在 8192 到 1048576 之间")
	}
	if s.MaxOutputTokens < 256 || s.MaxOutputTokens > 65536 {
		return s, aiErr("最大输出长度需在 256 到 65536 之间")
	}
	if s.MaxOutputTokens >= s.ContextTokens {
		return s, aiErr("最长上下文必须大于最大输出长度，需为输入资料留出空间")
	}
	if s.HistoryMessages < 2 || s.HistoryMessages > 40 {
		return s, aiErr("历史消息数需在 2 到 40 之间")
	}
	if s.MaxRounds < 1 || s.MaxRounds > 12 {
		return s, aiErr("最大轮数需在 1 到 12 之间")
	}
	if s.MaxToolCalls < 1 || s.MaxToolCalls > 24 {
		return s, aiErr("工具调用次数需在 1 到 24 之间")
	}
	if s.SearchResults < 1 || s.SearchResults > 20 {
		return s, aiErr("搜索结果数需在 1 到 20 之间")
	}
	if s.SearchPages < 1 || s.SearchPages > 8 {
		return s, aiErr("网页读取数需在 1 到 8 之间")
	}
	if s.SearchPages > s.SearchResults {
		return s, aiErr("最多读取网页数不能超过搜索结果数")
	}
	if s.SearchPageChars < 1000 || s.SearchPageChars > 32000 {
		return s, aiErr("网页读取长度需在 1000 到 32000 之间")
	}
	if s.SearchTimeout < 5 || s.SearchTimeout > 60 {
		return s, aiErr("搜索超时需在 5 到 60 秒之间")
	}
	if s.Temperature != nil && (*s.Temperature < 0 || *s.Temperature > 1) {
		return s, aiErr("温度需在 0 到 1 之间")
	}
	base, err := ValidateAIURL(s.BaseURL)
	if err != nil {
		return s, err
	}
	s.BaseURL = base
	search, err := ValidateAIURL(s.SearchURL)
	if err != nil {
		return s, err
	}
	s.SearchURL = search
	s.Model = strings.TrimSpace(s.Model)
	if strings.TrimSpace(s.SystemPrompt) == "" {
		s.SystemPrompt = DefaultSystemPrompt
	} else {
		s.SystemPrompt = strings.TrimSpace(s.SystemPrompt)
	}
	if len([]rune(s.Model)) > 200 || len([]rune(s.BaseURL)) > 2048 || len([]rune(s.SystemPrompt)) > 12000 {
		return s, aiErr("配置项长度超出限制")
	}
	return s, nil
}

// AISettingsStore persists data/ai-settings.json.
type AISettingsStore struct {
	mu      sync.Mutex
	dataDir string
}

func NewAISettingsStore(dataDir string) *AISettingsStore {
	return &AISettingsStore{dataDir: dataDir}
}

func (s *AISettingsStore) path() string { return filepath.Join(s.dataDir, "ai-settings.json") }

func (s *AISettingsStore) loadRaw() (map[string]any, error) {
	data, err := os.ReadFile(s.path())
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]any{}, nil
		}
		return nil, err
	}
	value, err := decodeJSON(data)
	if err != nil {
		return nil, err
	}
	m, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("ai-settings.json 不是对象")
	}
	return m, nil
}

// Settings mirrors ai.settings(include_key).
func (s *AISettingsStore) Settings(includeKey bool) (map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.settingsLocked(includeKey)
}

func (s *AISettingsStore) settingsLocked(includeKey bool) (map[string]any, error) {
	saved, err := s.loadRaw()
	if err != nil {
		return nil, err
	}
	base := DefaultAISettings()
	result := map[string]any{}
	raw, _ := json.Marshal(base)
	_ = json.Unmarshal(raw, &result)
	for k, v := range saved {
		if k == "translation_enabled" || k == "clear_api_key" {
			continue
		}
		result[k] = v
	}
	delete(result, "clear_api_key")
	delete(result, "translation_enabled")
	apiKey, _ := result["api_key"].(string)
	if !includeKey {
		delete(result, "api_key")
		result["has_api_key"] = apiKey != ""
		result["default_system_prompt"] = DefaultSystemPrompt
	}
	return result, nil
}

// aiSettingsPublicOrder is ai.settings()'s dict order: AISettings field order
// minus clear_api_key/translation_enabled/api_key, then has_api_key and
// default_system_prompt (D1).
var aiSettingsPublicOrder = []string{
	"enabled", "provider", "base_url", "model", "timeout", "system_prompt",
	"context_tokens", "max_output_tokens", "history_messages", "temperature",
	"max_rounds", "max_tool_calls", "search_enabled", "search_provider",
	"search_url", "search_results", "search_pages", "search_page_chars",
	"search_timeout", "has_api_key", "default_system_prompt",
}

var aiSettingsIntFields = map[string]bool{
	"timeout": true, "context_tokens": true, "max_output_tokens": true,
	"history_messages": true, "max_rounds": true, "max_tool_calls": true,
	"search_results": true, "search_pages": true, "search_page_chars": true,
	"search_timeout": true,
}

// orderAISettings renders the public AI settings in Python's dict order with
// int counters kept as ints (D5: the base defaults round-trip through JSON as
// float64, which would otherwise render 65536.0).
func orderAISettings(m map[string]any) *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	render := func(key string, value any) {
		if aiSettingsIntFields[key] {
			switch n := value.(type) {
			case float64:
				if n == float64(int64(n)) {
					value = int(n)
				}
			case pyjson.Number:
				if i, err := strconv.ParseInt(string(n), 10, 64); err == nil {
					value = int(i)
				}
			}
		}
		out.Set(key, value)
	}
	for _, key := range aiSettingsPublicOrder {
		if value, ok := m[key]; ok {
			render(key, value)
		}
	}
	for _, key := range sortedSettingsKeys(m) {
		if !out.Has(key) {
			render(key, m[key])
		}
	}
	return out
}

func sortedSettingsKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// MergeSettings mirrors ai.merge_settings: body overrides current values,
// clear_api_key wipes, non-empty api_key replaces.
func (s *AISettingsStore) MergeSettings(current AISettings, body map[string]any) (AISettings, error) {
	merged := current
	encoded, _ := json.Marshal(merged)
	var m map[string]any
	_ = json.Unmarshal(encoded, &m)
	clearKey := false
	for k, v := range body {
		if k == "translation_enabled" {
			continue
		}
		if k == "clear_api_key" {
			if b, ok := v.(bool); ok {
				clearKey = b
			}
			continue
		}
		if k == "api_key" {
			if str, ok := v.(string); ok && strings.TrimSpace(str) != "" {
				m["api_key"] = strings.TrimSpace(str)
			}
			continue
		}
		m[k] = v
	}
	if clearKey {
		m["api_key"] = ""
	}
	delete(m, "clear_api_key")
	raw, err := json.Marshal(m)
	if err != nil {
		return merged, err
	}
	var next AISettings
	if err := json.Unmarshal(raw, &next); err != nil {
		return merged, aiErr("填写内容不符合要求，请检查此项的格式和取值")
	}
	return NormalizeAISettings(next)
}

// SaveSettings mirrors ai.save_settings.
func (s *AISettingsStore) SaveSettings(body map[string]any) (map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	currentMap, err := s.currentLocked()
	if err != nil {
		return nil, err
	}
	merged, err := s.MergeSettings(currentMap, body)
	if err != nil {
		return nil, err
	}
	if merged.Enabled {
		if err := ValidateAIConnection(merged); err != nil {
			return nil, err
		}
	}
	if merged.SearchEnabled && merged.SearchProvider == "searxng" && merged.SearchURL == "" {
		return nil, aiErr("使用 SearXNG 时请填写搜索服务 URL，并启用 JSON 输出")
	}
	merged.ClearAPIKey = false
	payload, err := json.Marshal(merged)
	if err != nil {
		return nil, err
	}
	if err := WriteFileAtomic(s.path(), payload, 0o600); err != nil {
		return nil, err
	}
	return s.settingsLocked(false)
}

func (s *AISettingsStore) currentLocked() (AISettings, error) {
	saved, err := s.loadRaw()
	if err != nil {
		return DefaultAISettings(), err
	}
	base := DefaultAISettings()
	raw, _ := json.Marshal(base)
	var result AISettings
	_ = json.Unmarshal(raw, &result)
	merged, _ := json.Marshal(base)
	var m map[string]any
	_ = json.Unmarshal(merged, &m)
	for k, v := range saved {
		if k == "clear_api_key" || k == "translation_enabled" {
			continue
		}
		m[k] = v
	}
	payload, _ := json.Marshal(m)
	if err := json.Unmarshal(payload, &result); err != nil {
		return DefaultAISettings(), err
	}
	return result, nil
}

// LoadAISettings reads the persisted effective settings.
func (s *AISettingsStore) LoadAISettings() (AISettings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.currentLocked()
}

// ValidateAIConnection mirrors ai.validate_connection.
func ValidateAIConnection(config AISettings) error {
	if config.BaseURL == "" || config.Model == "" {
		return aiErr("请填写模型 API 地址和模型名称")
	}
	if config.Provider != "ollama" && config.Provider != "compatible" && (config.APIKey == nil || *config.APIKey == "") {
		return aiErr("请填写 API 密钥")
	}
	return nil
}

var redactKeyRE = regexp.MustCompile(`(?i)password|passwd|api.?key|token|cookie|authorization|secret`)
var redactUserPassRE = regexp.MustCompile(`(https?://)[^\s/@]+:[^\s/@]+@`)
var redactKVRE = regexp.MustCompile(`(?i)((?:api[_-]?key|password|token|secret|authorization)\s*['"]?\s*[:=]\s*['"]?)[^\s'"&,;]+`)

// Redact mirrors ai.redact (never echo credentials).
func Redact(value any, secret string) any {
	switch t := value.(type) {
	case map[string]any:
		out := map[string]any{}
		for key, item := range t {
			if redactKeyRE.MatchString(key) {
				out[key] = "[已隐藏]"
			} else {
				out[key] = Redact(item, secret)
			}
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, item := range t {
			out[i] = Redact(item, secret)
		}
		return out
	case string:
		text := t
		if secret != "" {
			text = strings.ReplaceAll(text, secret, "[已隐藏]")
		}
		text = redactUserPassRE.ReplaceAllString(text, "${1}[已隐藏]@")
		text = redactKVRE.ReplaceAllString(text, "${1}[已隐藏]")
		return text
	default:
		return vOrNil(value)
	}
}

func vOrNil(v any) any { return v }

// EstimateTokens mirrors ai.estimate_tokens: (asciiChars+2)//3 + nonAscii*2.
func EstimateTokens(value any) int {
	data, err := json.Marshal(value)
	if err != nil {
		return 0
	}
	// Go's json.Marshal escapes <,>,& as \u003c etc.; ai json.dumps does not.
	data = bytes.ReplaceAll(data, []byte(`\u003c`), []byte("<"))
	data = bytes.ReplaceAll(data, []byte(`\u003e`), []byte(">"))
	data = bytes.ReplaceAll(data, []byte(`\u0026`), []byte("&"))
	ascii := 0
	nonAscii := 0
	for _, r := range string(data) {
		if r < 128 {
			ascii++
		} else {
			nonAscii++
		}
	}
	return (ascii+2)/3 + nonAscii*2
}

// ContextSize mirrors ai.context_size.
func ContextSize(messages []map[string]any, tools any) int {
	if tools == nil {
		tools = []any{}
	}
	return EstimateTokens(map[string]any{"messages": messages, "tools": tools}) + 512
}

// FitContext mirrors ai.fit_context.
func FitContext(config AISettings, messages []map[string]any, tools any) ([]map[string]any, error) {
	budget := config.ContextTokens - config.MaxOutputTokens
	if ContextSize(messages, tools) > budget {
		return nil, aiErr("当前问题或资料仍超过上下文上限，请减少本次内容或提高上下文上限")
	}
	out := make([]map[string]any, len(messages))
	copy(out, messages)
	return out, nil
}

// AnthropicMessages mirrors ai._anthropic_messages.
func AnthropicMessages(messages []map[string]any) []map[string]any {
	converted := []map[string]any{}
	for _, message := range messages {
		role, _ := message["role"].(string)
		if role == "system" {
			continue
		}
		var content []any
		if role == "tool" {
			role = "user"
			content = []any{map[string]any{
				"type": "tool_result", "tool_use_id": message["tool_call_id"], "content": message["content"],
			}}
		} else {
			content = []any{}
			if text, ok := message["content"].(string); ok && text != "" {
				content = append(content, map[string]any{"type": "text", "text": text})
			}
			if calls, ok := message["tool_calls"].([]any); ok {
				for _, raw := range calls {
					call, _ := raw.(map[string]any)
					id, _ := call["id"].(string)
					fn, _ := call["function"].(map[string]any)
					name, _ := fn["name"].(string)
					argsRaw, _ := fn["arguments"].(string)
					var input any
					_ = json.Unmarshal([]byte(argsRaw), &input)
					content = append(content, map[string]any{
						"type": "tool_use", "id": id, "name": name, "input": input,
					})
				}
			}
			if anthropicContent, ok := message["anthropic_content"].([]any); ok {
				content = anthropicContent
			}
		}
		if len(converted) > 0 {
			last := converted[len(converted)-1]
			if last["role"] == role {
				last["content"] = append(last["content"].([]any), content...)
				continue
			}
		}
		converted = append(converted, map[string]any{"role": role, "content": content})
	}
	return converted
}

// Blocking call helpers

type aiStreamState struct {
	content   strings.Builder
	reasoning strings.Builder
	calls     map[int]*aiToolCall
	blocks    map[int]map[string]any
	finished  bool
}

type aiToolCall struct {
	ID       string
	Type     string
	Function struct {
		Name      string
		Arguments string
	}
}

type AIMessage struct {
	Role             string           `json:"role"`
	Content          string           `json:"content"`
	ReasoningContent string           `json:"reasoning_content,omitempty"`
	ToolCalls        []map[string]any `json:"tool_calls,omitempty"`
	AnthropicContent any              `json:"anthropic_content,omitempty"`
}

// StreamResult parses an SSE AI response body, mirroring ai._stream_result.
// onUpdate is called after every streamed delta with the accumulated content
// and reasoning text.
func StreamResult(reader io.Reader, anthropic bool, deadline time.Time, onUpdate func(content, reasoning string)) (map[string]any, error) {
	state := &aiStreamState{calls: map[int]*aiToolCall{}, blocks: map[int]map[string]any{}}
	buffered := bufio.NewReaderSize(reader, 64*1024)
	size := 0
	for {
		if time.Now().After(deadline) {
			return nil, aiErr("模型请求超时，请缩小请求范围后重试")
		}
		line, err := buffered.ReadBytes('\n')
		if len(line) > 0 {
			line = bytes.TrimRight(line, "\r\n")
			size += len(line)
			if size > AIMaxResponseBytes {
				return nil, aiErr("模型响应过大，请缩小请求范围")
			}
			if bytes.HasPrefix(line, []byte("data:")) {
				data := bytes.TrimSpace(line[5:])
				if string(data) == "[DONE]" {
					state.finished = true
					break
				}
				var event map[string]any
				if err := json.Unmarshal(data, &event); err != nil {
					return nil, aiErr("模型响应格式不兼容，请选择支持%s的模型和正确的提供商协议", capabilityName(anthropic))
				}
				if errEvent, _ := event["error"]; errEvent != nil && event["error"] != false {
					return nil, aiErr("接收模型回复时出错，请稍后重试")
				}
				if t, _ := event["type"].(string); t == "error" {
					return nil, aiErr("接收模型回复时出错，请稍后重试")
				}
				if anthropic {
					if err := consumeAnthropicEvent(state, event); err != nil {
						return nil, err
					}
				} else {
					if err := consumeOpenAIEvent(state, event); err != nil {
						return nil, err
					}
				}
				if onUpdate != nil {
					onUpdate(state.content.String(), state.reasoning.String())
				}
				if state.finished {
					break
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, aiErr("模型连接提前断开，请重试；已收到的内容已保留")
		}
	}
	if !state.finished {
		return nil, aiErr("模型连接提前断开，请重试；已收到的内容已保留")
	}
	if anthropic {
		blocks := make([]any, 0, len(state.blocks))
		keys := make([]int, 0, len(state.blocks))
		for k := range state.blocks {
			keys = append(keys, k)
		}
		sortInts(keys)
		for _, k := range keys {
			block := state.blocks[k]
			if partial, ok := block["partial_json"].(string); ok {
				delete(block, "partial_json")
				var input any
				if err := json.Unmarshal([]byte(partial), &input); err != nil {
					return nil, aiErr("模型响应格式不兼容，请选择支持%s的模型和正确的提供商协议", AITextCapability)
				}
				block["input"] = input
			}
			blocks = append(blocks, block)
		}
		return map[string]any{"content": blocks}, nil
	}
	calls := make([]any, 0, len(state.calls))
	keys := make([]int, 0, len(state.calls))
	for k := range state.calls {
		keys = append(keys, k)
	}
	sortInts(keys)
	for _, k := range keys {
		call := state.calls[k]
		calls = append(calls, map[string]any{
			"id": call.ID, "type": "function",
			"function": map[string]any{"name": call.Function.Name, "arguments": call.Function.Arguments},
		})
	}
	return map[string]any{"choices": []any{map[string]any{
		"message": map[string]any{
			"content": state.content.String(), "reasoning_content": state.reasoning.String(), "tool_calls": calls,
		},
	}}}, nil
}

func capabilityName(anthropic bool) string {
	if anthropic {
		return AITextCapability
	}
	return AITextCapability
}

func sortInts(items []int) {
	for i := 1; i < len(items); i++ {
		for j := i; j > 0 && items[j] < items[j-1]; j-- {
			items[j], items[j-1] = items[j-1], items[j]
		}
	}
}

func consumeAnthropicEvent(state *aiStreamState, event map[string]any) error {
	kind, _ := event["type"].(string)
	index := 0
	if v, ok := event["index"].(float64); ok {
		index = int(v)
	}
	switch kind {
	case "content_block_start":
		raw, _ := event["content_block"].(map[string]any)
		block := map[string]any{}
		for k, v := range raw {
			block[k] = v
		}
		state.blocks[index] = block
		if block["type"] == "text" {
			if text, ok := block["text"].(string); ok {
				state.content.WriteString(text)
			}
		} else if block["type"] == "thinking" {
			if thinking, ok := block["thinking"].(string); ok {
				state.reasoning.WriteString(thinking)
			}
		}
	case "content_block_delta":
		delta, _ := event["delta"].(map[string]any)
		block := state.blocks[index]
		if block == nil {
			block = map[string]any{}
			state.blocks[index] = block
		}
		switch delta["type"] {
		case "text_delta":
			text, _ := delta["text"].(string)
			state.content.WriteString(text)
			prev, _ := block["text"].(string)
			block["text"] = prev + text
		case "thinking_delta":
			thinking, _ := delta["thinking"].(string)
			state.reasoning.WriteString(thinking)
			prev, _ := block["thinking"].(string)
			block["thinking"] = prev + thinking
		case "signature_delta":
			sig, _ := delta["signature"].(string)
			prev, _ := block["signature"].(string)
			block["signature"] = prev + sig
		case "input_json_delta":
			partial, _ := delta["partial_json"].(string)
			prev, _ := block["partial_json"].(string)
			block["partial_json"] = prev + partial
		}
	case "message_delta":
		if delta, ok := event["delta"].(map[string]any); ok {
			if delta["stop_reason"] == "max_tokens" {
				return aiErr("回复超过了输出长度限制。请减少本次处理内容，或在 AI 接入设置中提高“最大输出长度”后重试")
			}
		}
	case "message_stop":
		state.finished = true
	}
	return nil
}

func consumeOpenAIEvent(state *aiStreamState, event map[string]any) error {
	choices, _ := event["choices"].([]any)
	for _, raw := range choices {
		choice, _ := raw.(map[string]any)
		if idx, ok := choice["index"].(float64); ok && int(idx) != 0 {
			continue
		}
		if choice["finish_reason"] == "length" {
			return aiErr("回复超过了输出长度限制。请减少本次处理内容，或在 AI 接入设置中提高“最大输出长度”后重试")
		}
		delta, _ := choice["delta"].(map[string]any)
		if content, ok := delta["content"].(string); ok {
			state.content.WriteString(content)
		}
		if reasoning, ok := delta["reasoning_content"].(string); ok {
			state.reasoning.WriteString(reasoning)
		} else if reasoning, ok := delta["reasoning"].(string); ok {
			state.reasoning.WriteString(reasoning)
		}
		if calls, ok := delta["tool_calls"].([]any); ok {
			for _, rawCall := range calls {
				part, _ := rawCall.(map[string]any)
				index := 0
				if idx, ok := part["index"].(float64); ok {
					index = int(idx)
				}
				call := state.calls[index]
				if call == nil {
					call = &aiToolCall{Type: "function"}
					state.calls[index] = call
				}
				if id, ok := part["id"].(string); ok {
					call.ID += id
				}
				if fn, ok := part["function"].(map[string]any); ok {
					if name, ok := fn["name"].(string); ok {
						call.Function.Name += name
					}
					if args, ok := fn["arguments"].(string); ok {
						call.Function.Arguments += args
					}
				}
			}
		}
		if finish, ok := choice["finish_reason"]; ok && finish != nil && finish != "" {
			state.finished = true
		}
	}
	return nil
}

// CompleteOptions controls one AI completion call.
type CompleteOptions struct {
	Tools    []map[string]any
	OnUpdate func(content, reasoning string)
	Client   *http.Client
}

func aiEndpoint(config AISettings) string {
	anthropic := config.Provider == "anthropic"
	suffix := "/chat/completions"
	if anthropic {
		suffix = "/messages"
	}
	base := strings.TrimRight(config.BaseURL, "/")
	if strings.HasSuffix(base, suffix) {
		return base
	}
	return base + suffix
}

// Complete mirrors ai._complete: validates connection, fits context, posts
// streaming or blocking request, parses SSE or JSON, validates tool calls.
func Complete(ctx context.Context, config AISettings, messages []map[string]any, opts CompleteOptions) (*AIMessage, error) {
	if err := ValidateAIConnection(config); err != nil {
		return nil, err
	}
	fitted, err := FitContext(config, messages, opts.Tools)
	if err != nil {
		return nil, err
	}
	capability := AITextCapability
	if len(opts.Tools) > 0 {
		capability = AIProgressCapability
	}
	anthropic := config.Provider == "anthropic"
	endpoint := aiEndpoint(config)
	apiKey := ""
	if config.APIKey != nil {
		apiKey = *config.APIKey
	}
	headers := map[string]string{"Content-Type": "application/json"}
	var payload map[string]any
	if anthropic {
		headers["x-api-key"] = apiKey
		headers["anthropic-version"] = "2023-06-01"
		systemParts := []string{}
		for _, message := range fitted {
			if message["role"] == "system" {
				if text, ok := message["content"].(string); ok {
					systemParts = append(systemParts, text)
				}
			}
		}
		tools := []any{}
		for _, tool := range opts.Tools {
			fn, _ := tool["function"].(map[string]any)
			tools = append(tools, map[string]any{
				"name": fn["name"], "description": fn["description"], "input_schema": fn["parameters"],
			})
		}
		payload = map[string]any{
			"model": config.Model, "max_tokens": config.MaxOutputTokens,
			"system": strings.Join(systemParts, "\n"), "messages": AnthropicMessages(fitted),
		}
		if len(tools) > 0 {
			payload["tools"] = tools
		}
	} else {
		if apiKey != "" {
			headers["Authorization"] = "Bearer " + apiKey
		}
		payload = map[string]any{
			"model": config.Model, "messages": fitted, "max_tokens": config.MaxOutputTokens, "stream": false,
		}
		if len(opts.Tools) > 0 {
			payload["tools"] = opts.Tools
		}
	}
	if config.Temperature != nil {
		payload["temperature"] = *config.Temperature
	}
	if opts.OnUpdate != nil {
		payload["stream"] = true
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, aiErr("模型请求失败（HTTP 0）：请检查服务状态和模型是否支持%s", capability)
	}
	timeout := time.Duration(config.Timeout) * time.Second
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout+10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, aiErr("无法连接模型，请检查地址、网络和证书")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := opts.Client
	if client == nil {
		client = &http.Client{Timeout: timeout}
	}
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, aiErr("模型请求超时，请检查网络或增加超时时间")
		}
		return nil, aiErr("无法连接模型，请检查地址、网络和证书")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		reasons := map[int]string{
			401: "API 密钥无效", 403: "访问被拒绝", 404: "请检查模型 API 地址和模型名称", 429: "请求限流或额度不足",
		}
		reason, ok := reasons[resp.StatusCode]
		if !ok {
			reason = "请检查服务状态和模型是否支持" + capability
		}
		return nil, aiErr("模型请求失败（HTTP %d）：%s", resp.StatusCode, reason)
	}
	var result map[string]any
	if opts.OnUpdate != nil && strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		deadline, ok := reqCtx.Deadline()
		if !ok {
			deadline = time.Now().Add(timeout + 10*time.Second)
		}
		result, err = StreamResult(resp.Body, anthropic, deadline, opts.OnUpdate)
		if err != nil {
			return nil, err
		}
	} else {
		data, readErr := io.ReadAll(io.LimitReader(resp.Body, AIMaxResponseBytes+1))
		if readErr != nil {
			return nil, aiErr("模型连接提前断开，请重试；已收到的内容已保留")
		}
		if len(data) > AIMaxResponseBytes {
			return nil, aiErr("模型响应过大，请缩小请求范围")
		}
		if err := json.Unmarshal(data, &result); err != nil {
			return nil, aiErr("模型响应格式不兼容，请选择支持%s的模型和正确的提供商协议", capability)
		}
	}
	message := &AIMessage{Role: "assistant"}
	if anthropic {
		if result["stop_reason"] == "max_tokens" {
			return nil, aiErr("回复超过了输出长度限制。请减少本次处理内容，或在 AI 接入设置中提高“最大输出长度”后重试")
		}
		content, _ := result["content"].([]any)
		texts, thinkings := []string{}, []string{}
		calls := []map[string]any{}
		for _, raw := range content {
			block, _ := raw.(map[string]any)
			switch block["type"] {
			case "text":
				text, _ := block["text"].(string)
				texts = append(texts, text)
			case "thinking":
				thinking, _ := block["thinking"].(string)
				thinkings = append(thinkings, thinking)
			case "tool_use":
				input, _ := json.Marshal(block["input"])
				calls = append(calls, map[string]any{
					"id": block["id"], "type": "function",
					"function": map[string]any{"name": block["name"], "arguments": string(input)},
				})
			}
		}
		message.Content = strings.Join(texts, "\n")
		message.ReasoningContent = strings.Join(thinkings, "\n")
		message.AnthropicContent = content
		message.ToolCalls = calls
	} else {
		choices, _ := result["choices"].([]any)
		if len(choices) == 0 {
			return nil, aiErr("模型响应格式不兼容，请选择支持%s的模型和正确的提供商协议", capability)
		}
		choice, _ := choices[0].(map[string]any)
		if choice["finish_reason"] == "length" {
			return nil, aiErr("回复超过了输出长度限制。请减少本次处理内容，或在 AI 接入设置中提高“最大输出长度”后重试")
		}
		rawMessage, _ := choice["message"].(map[string]any)
		if rawMessage == nil {
			return nil, aiErr("模型响应格式不兼容，请选择支持%s的模型和正确的提供商协议", capability)
		}
		if content, ok := rawMessage["content"].(string); ok {
			message.Content = content
		} else if rawMessage["content"] != nil {
			return nil, aiErr("模型返回的消息格式无效")
		}
		if reasoning, ok := rawMessage["reasoning_content"].(string); ok {
			message.ReasoningContent = reasoning
		}
		if calls, ok := rawMessage["tool_calls"].([]any); ok {
			for _, rawCall := range calls {
				call, _ := rawCall.(map[string]any)
				message.ToolCalls = append(message.ToolCalls, call)
			}
		}
	}
	if len(message.ToolCalls) > 0 {
		for _, call := range message.ToolCalls {
			if _, ok := call["id"].(string); !ok {
				return nil, aiErr("模型返回的工具调用格式无效")
			}
			fn, _ := call["function"].(map[string]any)
			if fn == nil {
				return nil, aiErr("模型返回的工具调用格式无效")
			}
			name, ok := fn["name"].(string)
			args, argsOK := fn["arguments"].(string)
			if !ok || !argsOK {
				return nil, aiErr("模型返回的工具调用格式无效")
			}
			_ = name
			var obj map[string]any
			if err := json.Unmarshal([]byte(args), &obj); err != nil {
				return nil, aiErr("模型工具参数必须是对象")
			}
		}
	} else if strings.TrimSpace(message.Content) == "" {
		return nil, aiErr("模型未返回内容")
	}
	return message, nil
}

// ListModels mirrors ai.list_models endpoint discovery and error mapping.
func ListModels(ctx context.Context, config AISettings, client *http.Client) ([]string, error) {
	if config.BaseURL == "" {
		return nil, aiErr("请先填写模型 API 地址")
	}
	if config.Provider != "ollama" && config.Provider != "compatible" && (config.APIKey == nil || *config.APIKey == "") {
		return nil, aiErr("请先填写 API 密钥")
	}
	base := strings.TrimRight(config.BaseURL, "/")
	for _, suffix := range []string{"/chat/completions", "/responses", "/messages", "/models"} {
		if strings.HasSuffix(base, suffix) {
			base = base[:len(base)-len(suffix)]
			break
		}
	}
	nativeOllama := config.Provider == "ollama" && !strings.HasSuffix(base, "/v1")
	endpoint := base + "/models"
	if nativeOllama {
		endpoint = strings.TrimSuffix(base, "/api") + "/api/tags"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, aiErr("无法获取模型列表，请检查地址和网络，或手动填写模型名称")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "JavSP-Web/1.0 (OpenAI-compatible client)")
	if config.Provider == "anthropic" {
		if config.APIKey != nil {
			req.Header.Set("x-api-key", *config.APIKey)
		}
		req.Header.Set("anthropic-version", "2023-06-01")
	} else if config.APIKey != nil && *config.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+*config.APIKey)
	}
	if client == nil {
		client = &http.Client{Timeout: time.Duration(config.Timeout) * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, aiErr("无法获取模型列表，请检查地址和网络，或手动填写模型名称")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		reasons := map[int]string{
			401: "API 密钥无效", 403: "没有访问权限", 404: "服务未提供模型列表，请手动填写模型名称", 429: "请求过于频繁，请稍后再试",
		}
		reason, ok := reasons[resp.StatusCode]
		if !ok {
			reason = "请检查服务地址或手动填写模型名称"
		}
		return nil, aiErr("获取模型失败（HTTP %d）：%s", resp.StatusCode, reason)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, AIMaxModelsBytes+1))
	if err != nil || len(data) > AIMaxModelsBytes {
		return nil, aiErr("模型列表过大或请求超时，请手动填写模型名称")
	}
	var payload any
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, aiErr("服务未返回有效的模型列表，请手动填写模型名称")
	}
	names := map[string]bool{}
	collect := func(entries []any) {
		for _, entry := range entries {
			name := ""
			if m, ok := entry.(map[string]any); ok {
				key := "id"
				if nativeOllama {
					key = "name"
				}
				if v, ok := m[key]; ok {
					name = fmt.Sprint(v)
				} else if v, ok := m["name"]; ok {
					name = fmt.Sprint(v)
				}
			} else if s, ok := entry.(string); ok {
				name = s
			}
			name = strings.TrimSpace(name)
			if name != "" && len([]rune(name)) <= 200 {
				names[name] = true
			}
		}
	}
	switch p := payload.(type) {
	case []any:
		collect(p)
	case map[string]any:
		key := "data"
		if nativeOllama {
			key = "models"
		}
		if entries, ok := p[key].([]any); ok {
			collect(entries)
		} else if entries, ok := p["models"].([]any); ok {
			collect(entries)
		} else if entries, ok := p["data"].([]any); ok {
			collect(entries)
		}
	}
	if len(names) == 0 {
		return nil, aiErr("服务未返回有效的模型列表，请手动填写模型名称")
	}
	list := make([]string, 0, len(names))
	for name := range names {
		list = append(list, name)
	}
	sortStringsFold(list)
	return list, nil
}

func sortStringsFold(items []string) {
	for i := 1; i < len(items); i++ {
		for j := i; j > 0 && compareFold(items[j], items[j-1]) < 0; j-- {
			items[j], items[j-1] = items[j-1], items[j]
		}
	}
}

func compareFold(a, b string) int {
	ra, rb := []rune(strings.ToLower(a)), []rune(strings.ToLower(b))
	for i := 0; i < len(ra) && i < len(rb); i++ {
		if ra[i] != rb[i] {
			if ra[i] < rb[i] {
				return -1
			}
			return 1
		}
	}
	switch {
	case len(ra) < len(rb):
		return -1
	case len(ra) > len(rb):
		return 1
	}
	return 0
}

var _ = strconv.Itoa
var _ = unicode.IsLetter

// AIHost exposes the AI host HTTP surface (settings/test/models). Admin
// authorization is enforced by httpsrv before these handlers run.
type AIHost struct {
	Store  *AISettingsStore
	Client *http.Client
}

func (h *AIHost) currentForMerge(body map[string]any) (AISettings, error) {
	current, err := h.Store.LoadAISettings()
	if err != nil {
		current = DefaultAISettings()
	}
	return h.Store.MergeSettings(current, body)
}

// SettingsHandler serves GET/PUT /api/ai/settings.
func (h *AIHost) SettingsHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			payload, err := h.Store.Settings(false)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "读取 AI 设置失败")
				return
			}
			writeJSON(w, http.StatusOK, orderAISettings(payload))
		case http.MethodPut:
			body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
			if err != nil {
				writeError(w, http.StatusBadRequest, "AI 参数不兼容，请检查上下文、输出长度和搜索数量")
				return
			}
			var raw map[string]any
			if err := json.Unmarshal(body, &raw); err != nil {
				writeError(w, http.StatusBadRequest, "AI 参数不兼容，请检查上下文、输出长度和搜索数量")
				return
			}
			if _, err := h.currentForMerge(raw); err != nil {
				if _, ok := err.(*AIError); ok {
					writeError(w, http.StatusBadRequest, err.Error())
				} else {
					writeError(w, http.StatusBadRequest, err.Error())
				}
				return
			}
			saved, err := h.Store.SaveSettings(raw)
			if err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, orderAISettings(saved))
		default:
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	}
}

// TestHandler serves POST /api/ai/test.
func (h *AIHost) TestHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var raw map[string]any
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&raw); err != nil && err != io.EOF {
			writeError(w, http.StatusBadRequest, "AI 参数不兼容，请检查上下文、输出长度和搜索数量")
			return
		}
		if raw == nil {
			raw = map[string]any{}
		}
		config, err := h.currentForMerge(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		definition := map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "connection_test",
				"description": "验证工具调用能力",
				"parameters":  map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false},
			},
		}
		message, err := Complete(r.Context(), config, []map[string]any{
			{"role": "user", "content": "Call the connection_test tool with no arguments to verify connectivity."},
		}, CompleteOptions{Tools: []map[string]any{definition}, Client: h.Client})
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		supported := false
		for _, call := range message.ToolCalls {
			fn, _ := call["function"].(map[string]any)
			if name, _ := fn["name"].(string); name == "connection_test" {
				supported = true
			}
		}
		text := "连接成功，但模型未调用测试工具；请确认模型支持工具调用"
		if supported {
			text = "连接成功，工具调用可用"
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "tools_supported": supported, "message": text})
	}
}

// ModelsHandler serves POST /api/ai/models.
func (h *AIHost) ModelsHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var raw map[string]any
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&raw); err != nil && err != io.EOF {
			writeError(w, http.StatusBadRequest, "请检查 AI 连接设置")
			return
		}
		if raw == nil {
			raw = map[string]any{}
		}
		config, err := h.currentForMerge(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "请检查 AI 连接设置")
			return
		}
		models, err := ListModels(r.Context(), config, h.Client)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"models": models})
	}
}

// RegisterAIRoutes mounts the AI host routes on mux.
func (h *AIHost) RegisterAIRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/ai/settings", h.SettingsHandler())
	mux.HandleFunc("/api/ai/test", h.TestHandler())
	mux.HandleFunc("/api/ai/models", h.ModelsHandler())
}
