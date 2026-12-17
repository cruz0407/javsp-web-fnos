// Package aichat ports the AI conversation / skill / tool loop surface from
// javsp_web/ai_router.py, ai_skills.py, ai_tools.py, ai_web.py and
// ai_scrape.search_web (item 189 phase B4b):
//
//   - POST /api/ai/chat
//   - GET /api/ai/conversations, GET/PATCH/DELETE /api/ai/conversations/{id}
//   - POST /api/ai/conversations/{id}/stop
//   - POST /api/ai/conversations/{id}/actions/{action_id}
//   - GET/PUT /api/ai/skills, GET/DELETE /api/ai/skills/{name}
//   - POST /api/ai/skills/restore-defaults
//   - POST /api/ai/test-search
//
// It reuses the A4 sidecar.AIHost settings store/client and sidecar.Complete
// (OpenAI-compatible + Anthropic SSE parsing) and persists conversations at
// data/ai-conversations/<id>.json and skills at data/ai-skills.json. The
// coordinator mounts it with RegisterRoutes(mux, Deps{...}); the four
// /api/ai/settings|test|models routes stay with A4's sidecar.AIHost.
package aichat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"javsp-go/internal/httpsrv"
	"javsp-go/internal/sidecar"
	"javsp-go/internal/tasks"
)

// GuardFunc wraps a route handler with the frozen route-table auth check.
type GuardFunc func(method, path string, next http.Handler) http.Handler

// CurrentUserFunc resolves the authenticated username for a request. The
// coordinator passes an adapter around httpsrv.Server.CurrentUser; nil falls
// back to "admin".
type CurrentUserFunc func(r *http.Request) (string, error)

// Deps carries the collaborators aichat needs.
type Deps struct {
	DataDir   string // data/ (ai-settings.json, ai-skills.json, ai-conversations/)
	VendorDir string // vendor/JavSP (presets/crawlers defaults)
	WebDir    string // optional web root (not required by aichat routes)

	// AI is the A4 AIHost built by wire (provides the settings store + HTTP
	// client). SettingsStore/HTTPClient override it individually.
	AI            *sidecar.AIHost
	SettingsStore *sidecar.AISettingsStore
	HTTPClient    *http.Client

	Guard       GuardFunc
	CurrentUser CurrentUserFunc

	// Tasks is the A2 store used by the default list_tasks/get_task tools when
	// no ToolHooks override is supplied.
	Tasks *tasks.TaskStore

	// CookieStore/CookieSync enable CookieCloud-authenticated read_webpage calls.
	CookieStore *sidecar.CookieCloudStore
	CookieSync  *sidecar.CookieCloudSync

	// Tools overrides individual tool backends (server adapters in wiring).
	Tools ToolHooks

	// Complete overrides sidecar.Complete (tests).
	Complete Completer
}

// RouteSpec describes one route owned by this package.
type RouteSpec struct {
	Method     string
	Pattern    string
	FrozenPath string
	Auth       string
	Handler    http.HandlerFunc
}

// Service implements the AI chat/skill/tool-loop routes.
type Service struct {
	deps Deps
	data *tasks.DataStore

	settingsStore *sidecar.AISettingsStore
	httpClientRef *http.Client
	skills        *SkillStore
	search        *SearchClient
	web           *WebClient

	mu        sync.Mutex
	active    map[string]bool
	cancelled map[string]bool
}

// New builds the service.
func New(deps Deps) *Service {
	if strings.TrimSpace(deps.DataDir) == "" {
		deps.DataDir = "data"
	}
	data := tasks.NewDataStore(deps.DataDir)
	settingsStore := deps.SettingsStore
	if settingsStore == nil && deps.AI != nil {
		settingsStore = deps.AI.Store
	}
	if settingsStore == nil {
		settingsStore = sidecar.NewAISettingsStore(deps.DataDir)
	}
	client := deps.HTTPClient
	if client == nil && deps.AI != nil {
		client = deps.AI.Client
	}
	if client == nil {
		client = &http.Client{}
	}
	service := &Service{
		deps:          deps,
		data:          data,
		settingsStore: settingsStore,
		httpClientRef: client,
		skills:        NewSkillStore(deps.DataDir),
		search:        newSearchClient(client),
		active:        map[string]bool{},
		cancelled:     map[string]bool{},
	}
	service.web = &WebClient{
		HTTPClient:    client,
		SettingsStore: settingsStore,
		CookieStore:   deps.CookieStore,
		CookieSync:    deps.CookieSync,
		ProxyServer:   deps.Tools.ProxyServer,
	}
	return service
}

func (s *Service) httpClient() *http.Client { return s.httpClientRef }

// RegisterRoutes is the package-level wiring entry point.
func RegisterRoutes(mux *http.ServeMux, deps Deps) *Service {
	service := New(deps)
	service.RegisterRoutes(mux)
	return service
}

// RegisterRoutes mounts the 13 AI chat/skill/tool routes on mux.
func (s *Service) RegisterRoutes(mux *http.ServeMux) {
	if mux == nil {
		return
	}
	for _, spec := range s.Routes() {
		var handler http.Handler = spec.Handler
		if s.deps.Guard != nil {
			handler = s.deps.Guard(spec.Method, spec.FrozenPath, handler)
		}
		mux.Handle(spec.Method+" "+spec.Pattern, handler)
	}
}

// Routes returns the frozen route order for this package's 13 endpoints.
func (s *Service) Routes() []RouteSpec {
	r := func(method, path, auth string, fn http.HandlerFunc) RouteSpec {
		return RouteSpec{Method: method, Pattern: path, FrozenPath: path, Auth: auth, Handler: fn}
	}
	return []RouteSpec{
		r(http.MethodPost, "/api/ai/chat", "admin", s.handleChat),
		r(http.MethodGet, "/api/ai/conversations", "admin", s.handleListConversations),
		r(http.MethodDelete, "/api/ai/conversations/{conversation_id}", "admin", s.handleDeleteConversation),
		r(http.MethodGet, "/api/ai/conversations/{conversation_id}", "admin", s.handleGetConversation),
		r(http.MethodPatch, "/api/ai/conversations/{conversation_id}", "admin", s.handleRenameConversation),
		r(http.MethodPost, "/api/ai/conversations/{conversation_id}/actions/{action_id}", "admin", s.handleDecideAction),
		r(http.MethodPost, "/api/ai/conversations/{conversation_id}/stop", "admin", s.handleStopConversation),
		r(http.MethodGet, "/api/ai/skills", "admin", s.handleListSkills),
		r(http.MethodPut, "/api/ai/skills", "admin", s.handleSaveSkill),
		r(http.MethodPost, "/api/ai/skills/restore-defaults", "admin", s.handleRestoreSkills),
		r(http.MethodDelete, "/api/ai/skills/{name}", "admin", s.handleDeleteSkill),
		r(http.MethodGet, "/api/ai/skills/{name}", "admin", s.handleGetSkill),
		r(http.MethodPost, "/api/ai/test-search", "admin", s.handleTestSearch),
	}
}

func writeDetail(w http.ResponseWriter, status int, detail string) {
	httpsrv.WriteJSON(w, status, httpsrv.NewOrderedMap().Set("detail", detail))
}

func writeErr(w http.ResponseWriter, err error) {
	var herr *httpsrv.HTTPError
	if errors.As(err, &herr) {
		httpsrv.WriteHTTPError(w, herr)
		return
	}
	var aerr *sidecar.AIError
	if errors.As(err, &aerr) {
		writeDetail(w, http.StatusInternalServerError, aerr.Message)
		return
	}
	writeDetail(w, http.StatusInternalServerError, "Internal Server Error")
}

func (s *Service) username(r *http.Request) (string, error) {
	if s.deps.CurrentUser != nil {
		name, err := s.deps.CurrentUser(r)
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(name) == "" {
			return "", errors.New("未登录")
		}
		return name, nil
	}
	return "admin", nil
}

func (s *Service) currentSettings(fallback sidecar.AISettings) sidecar.AISettings {
	if s.settingsStore == nil {
		return fallback
	}
	loaded, err := s.settingsStore.LoadAISettings()
	if err != nil {
		return fallback
	}
	return loaded
}

func decodeBodyObject(r *http.Request) (map[string]any, bool) {
	if r.Body == nil {
		return map[string]any{}, false
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		return nil, false
	}
	if strings.TrimSpace(string(data)) == "" {
		return map[string]any{}, false
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.UseNumber()
	var body map[string]any
	if err := dec.Decode(&body); err != nil || body == nil {
		return nil, false
	}
	normalized := normalizeJSONNumbers(body)
	out, _ := normalized.(map[string]any)
	return out, true
}

func hasUnknownKeys(body map[string]any, allowed ...string) (string, bool) {
	set := map[string]bool{}
	for _, key := range allowed {
		set[key] = true
	}
	for key := range body {
		if !set[key] {
			return key, true
		}
	}
	return "", false
}

func isAIError(err error) bool {
	var aerr *sidecar.AIError
	return errors.As(err, &aerr)
}

// ---------------------------------------------------------------------------
// conversations
// ---------------------------------------------------------------------------

const chatBodyMaxMessage = 12000

func (s *Service) handleChat(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeBodyObject(r)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	if key, unknown := hasUnknownKeys(body, "message", "conversation_id"); unknown {
		writeDetail(w, http.StatusUnprocessableEntity, "请求参数无效："+key)
		return
	}
	rawMessage, exists := body["message"]
	messageText, isStr := rawMessage.(string)
	if !exists || !isStr || len([]rune(messageText)) < 1 || len([]rune(messageText)) > chatBodyMaxMessage {
		writeDetail(w, http.StatusUnprocessableEntity, "请求参数无效：message")
		return
	}
	conversationID := ""
	if raw, exists := body["conversation_id"]; exists && raw != nil {
		text, isStr := raw.(string)
		if !isStr || !conversationIDRE.MatchString(text) {
			writeDetail(w, http.StatusUnprocessableEntity, "请求参数无效：conversation_id")
			return
		}
		conversationID = text
	}
	username, uerr := s.username(r)
	if uerr != nil {
		writeDetail(w, http.StatusUnauthorized, "未登录")
		return
	}
	config, err := s.settingsStore.LoadAISettings()
	if err != nil {
		writeDetail(w, http.StatusInternalServerError, "读取 AI 设置失败")
		return
	}
	if !config.Enabled {
		writeDetail(w, http.StatusBadRequest, "请先在系统设置中启用 AI 刮削并配置模型")
		return
	}
	if err := sidecar.ValidateAIConnection(config); err != nil {
		writeDetail(w, http.StatusBadRequest, errorMessage(err))
		return
	}
	if strings.TrimSpace(messageText) == "" {
		writeDetail(w, http.StatusBadRequest, "请输入需要 AI 完成的操作")
		return
	}
	secret := secretOf(config)
	s.mu.Lock()
	if len(s.active) >= 2 {
		s.mu.Unlock()
		writeDetail(w, http.StatusConflict, "AI 正在处理其他请求，请稍后重试")
		return
	}
	var conversation Conversation
	if conversationID != "" {
		loaded, lerr := s.loadConversationLocked(conversationID, username)
		if lerr != nil {
			s.mu.Unlock()
			writeErr(w, lerr)
			return
		}
		conversation = loaded
	} else {
		conversation = Conversation{
			"id": newHexID(), "owner": username,
			"turns": []any{}, "actions": []any{}, "steps": []any{}, "status": "completed",
		}
	}
	if conversationStatus(conversation) == "running" {
		s.mu.Unlock()
		writeDetail(w, http.StatusConflict, "当前对话仍在处理中")
		return
	}
	if len(conversationTurns(conversation)) >= 2000 || len(conversationActions(conversation)) >= 1000 {
		s.mu.Unlock()
		writeDetail(w, http.StatusBadRequest, "当前对话已达到长度上限，请新建对话")
		return
	}
	message := sidecar.Redact(strings.TrimSpace(messageText), secret).(string)
	if _, ok := conversation["title"]; !ok {
		conversation["title"] = truncateRunes(message, 40)
	}
	conversation["turns"] = append(conversationTurns(conversation), map[string]any{
		"id": newHexID(), "role": "user", "content": message,
	})
	conversation["status"] = "running"
	conversation["error"] = ""
	id := stringValue(conversation["id"])
	s.active[id] = true
	if err := s.saveConversationLocked(conversation); err != nil {
		delete(s.active, id)
		s.mu.Unlock()
		writeErr(w, err)
		return
	}
	snapshot := cloneConversation(conversation)
	go s.runAnalysis(context.Background(), conversation, config)
	s.mu.Unlock()
	httpsrv.WriteJSON(w, http.StatusAccepted, publicConversation(snapshot))
}

func (s *Service) handleListConversations(w http.ResponseWriter, r *http.Request) {
	username, err := s.username(r)
	if err != nil {
		writeDetail(w, http.StatusUnauthorized, "未登录")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	paths, _ := filepath.Glob(filepath.Join(s.conversationDir(), "*.json"))
	summaries := make([]*httpsrv.OrderedMap, 0)
	for _, path := range paths {
		raw, rerr := os.ReadFile(path)
		if rerr != nil {
			continue
		}
		saved, derr := decodeConversation(raw)
		if derr != nil || stringValue(saved["owner"]) != username {
			continue
		}
		id := strings.TrimSuffix(filepath.Base(path), ".json")
		conversation, lerr := s.loadConversationLocked(id, username)
		if lerr != nil {
			continue
		}
		get := func(key string) any {
			if value, ok := conversation[key]; ok {
				return value
			}
			return ""
		}
		summaries = append(summaries, httpsrv.NewOrderedMap().
			Set("id", get("id")).Set("title", get("title")).Set("status", get("status")).
			Set("created_at", get("created_at")).Set("updated_at", get("updated_at")))
	}
	sort.SliceStable(summaries, func(i, j int) bool {
		leftUpdated, _ := summaries[i].Get("updated_at")
		rightUpdated, _ := summaries[j].Get("updated_at")
		leftID, _ := summaries[i].Get("id")
		rightID, _ := summaries[j].Get("id")
		ls, rs := stringValue(leftUpdated), stringValue(rightUpdated)
		if ls != rs {
			return ls > rs
		}
		return stringValue(leftID) > stringValue(rightID)
	})
	items := make([]any, 0, len(summaries))
	for _, summary := range summaries {
		items = append(items, summary)
	}
	httpsrv.WriteJSON(w, http.StatusOK, items)
}

func (s *Service) handleGetConversation(w http.ResponseWriter, r *http.Request) {
	username, err := s.username(r)
	if err != nil {
		writeDetail(w, http.StatusUnauthorized, "未登录")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	conversation, lerr := s.loadConversationLocked(r.PathValue("conversation_id"), username)
	if lerr != nil {
		writeErr(w, lerr)
		return
	}
	httpsrv.WriteJSON(w, http.StatusOK, publicConversation(conversation))
}

func (s *Service) handleRenameConversation(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeBodyObject(r)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	if key, unknown := hasUnknownKeys(body, "title"); unknown {
		writeDetail(w, http.StatusUnprocessableEntity, "请求参数无效："+key)
		return
	}
	rawTitle, exists := body["title"]
	titleText, isStr := rawTitle.(string)
	if !exists || !isStr || len([]rune(titleText)) < 1 || len([]rune(titleText)) > 80 {
		writeDetail(w, http.StatusUnprocessableEntity, "请求参数无效：title")
		return
	}
	username, uerr := s.username(r)
	if uerr != nil {
		writeDetail(w, http.StatusUnauthorized, "未登录")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	conversation, lerr := s.loadConversationLocked(r.PathValue("conversation_id"), username)
	if lerr != nil {
		writeErr(w, lerr)
		return
	}
	if conversationStatus(conversation) == "running" {
		writeDetail(w, http.StatusConflict, "请等待当前操作结束后重命名")
		return
	}
	title := strings.TrimSpace(titleText)
	if title == "" {
		writeDetail(w, http.StatusBadRequest, "请输入对话名称")
		return
	}
	conversation["title"] = sidecar.Redact(title, secretOf(s.currentSettings(sidecar.DefaultAISettings())))
	if err := s.saveConversationLocked(conversation); err != nil {
		writeErr(w, err)
		return
	}
	httpsrv.WriteJSON(w, http.StatusOK, publicConversation(conversation))
}

func (s *Service) handleDeleteConversation(w http.ResponseWriter, r *http.Request) {
	username, err := s.username(r)
	if err != nil {
		writeDetail(w, http.StatusUnauthorized, "未登录")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	id := r.PathValue("conversation_id")
	conversation, lerr := s.loadConversationLocked(id, username)
	if lerr != nil {
		writeErr(w, lerr)
		return
	}
	if conversationStatus(conversation) == "running" {
		writeDetail(w, http.StatusConflict, "请先停止生成或等待当前操作结束后删除")
		return
	}
	path, _ := s.conversationPath(id)
	if err := os.Remove(path); err != nil {
		writeErr(w, err)
		return
	}
	httpsrv.WriteJSON(w, http.StatusOK, httpsrv.NewOrderedMap().Set("ok", true))
}

func (s *Service) handleStopConversation(w http.ResponseWriter, r *http.Request) {
	username, err := s.username(r)
	if err != nil {
		writeDetail(w, http.StatusUnauthorized, "未登录")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	id := r.PathValue("conversation_id")
	conversation, lerr := s.loadConversationLocked(id, username)
	if lerr != nil {
		writeErr(w, lerr)
		return
	}
	for _, raw := range conversationActions(conversation) {
		if action := mapValue(raw); action != nil && stringValue(action["status"]) == "executing" {
			writeDetail(w, http.StatusConflict, "已确认的操作正在执行，请等待执行结果")
			return
		}
	}
	if conversationStatus(conversation) == "running" {
		s.cancelled[id] = true
	}
	httpsrv.WriteJSON(w, http.StatusOK, httpsrv.NewOrderedMap().Set("ok", true))
}

func (s *Service) handleDecideAction(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeBodyObject(r)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	if key, unknown := hasUnknownKeys(body, "approve"); unknown {
		writeDetail(w, http.StatusUnprocessableEntity, "请求参数无效："+key)
		return
	}
	approve, isBool := body["approve"].(bool)
	if !isBool {
		writeDetail(w, http.StatusUnprocessableEntity, "请求参数无效：approve")
		return
	}
	username, uerr := s.username(r)
	if uerr != nil {
		writeDetail(w, http.StatusUnauthorized, "未登录")
		return
	}
	conversationID := r.PathValue("conversation_id")
	actionID := r.PathValue("action_id")
	s.mu.Lock()
	conversation, lerr := s.loadConversationLocked(conversationID, username)
	if lerr != nil {
		s.mu.Unlock()
		writeErr(w, lerr)
		return
	}
	if conversationStatus(conversation) == "running" {
		s.mu.Unlock()
		writeDetail(w, http.StatusConflict, "请等待当前分析完成再操作")
		return
	}
	var action map[string]any
	for _, raw := range conversationActions(conversation) {
		candidate := mapValue(raw)
		if candidate != nil && stringValue(candidate["id"]) == actionID {
			action = candidate
			break
		}
	}
	if action == nil {
		s.mu.Unlock()
		writeDetail(w, http.StatusNotFound, "操作不存在")
		return
	}
	if stringValue(action["status"]) != "pending" {
		s.mu.Unlock()
		writeDetail(w, http.StatusConflict, "此操作已处理，不能重复执行")
		return
	}
	if !approve {
		action["status"] = "rejected"
		if err := s.saveConversationLocked(conversation); err != nil {
			s.mu.Unlock()
			writeErr(w, err)
			return
		}
		result := publicConversation(conversation)
		s.mu.Unlock()
		httpsrv.WriteJSON(w, http.StatusOK, result)
		return
	}
	tool := stringValue(action["tool"])
	arguments, _ := mapValue(action["arguments"]), true
	if arguments == nil {
		arguments = map[string]any{}
	}
	current, perr := s.prepareAction(context.Background(), tool, arguments)
	if perr != nil {
		s.mu.Unlock()
		writeDetail(w, http.StatusConflict, errorMessage(perr))
		return
	}
	if !jsonEqual(current["snapshot"], action["snapshot"]) {
		s.mu.Unlock()
		writeDetail(w, http.StatusConflict, "相关配置或资料已更改，请取消此操作并重新生成")
		return
	}
	action["status"] = "executing"
	conversation["status"] = "running"
	s.active[conversationID] = true
	if err := s.saveConversationLocked(conversation); err != nil {
		delete(s.active, conversationID)
		s.mu.Unlock()
		writeErr(w, err)
		return
	}
	s.mu.Unlock()

	settings, serr := s.settingsStore.LoadAISettings()
	if serr != nil {
		settings = sidecar.DefaultAISettings()
	}
	result, execErr := s.executeTool(context.Background(), tool, arguments, true, settings)
	secret := secretOf(settings)
	s.mu.Lock()
	if execErr != nil {
		action["status"] = "failed"
		action["error"] = errorMessage(execErr)
	} else {
		action["status"] = "completed"
		action["result"] = sidecar.Redact(result, secret)
	}
	conversation["status"] = "completed"
	_ = s.saveConversationLocked(conversation)
	delete(s.active, conversationID)
	pub := publicConversation(conversation)
	s.mu.Unlock()
	httpsrv.WriteJSON(w, http.StatusOK, pub)
}

// ---------------------------------------------------------------------------
// skills
// ---------------------------------------------------------------------------

func (s *Service) handleListSkills(w http.ResponseWriter, r *http.Request) {
	httpsrv.WriteJSON(w, http.StatusOK, s.skills.SkillCatalog())
}

func (s *Service) handleGetSkill(w http.ResponseWriter, r *http.Request) {
	skill, err := s.skills.Read(r.PathValue("name"))
	if err != nil {
		writeDetail(w, http.StatusNotFound, errorMessage(err))
		return
	}
	httpsrv.WriteJSON(w, http.StatusOK, s.skills.Public(skill))
}

func (s *Service) handleSaveSkill(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeBodyObject(r)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	if key, unknown := hasUnknownKeys(body, "source"); unknown {
		writeDetail(w, http.StatusUnprocessableEntity, "请求参数无效："+key)
		return
	}
	rawSource, exists := body["source"]
	source, isStr := rawSource.(string)
	if !exists || !isStr || len([]rune(source)) < 1 || len([]rune(source)) > 32000 {
		writeDetail(w, http.StatusUnprocessableEntity, "请求参数无效：source")
		return
	}
	skill, err := s.skills.Save(source)
	if err != nil {
		if isAIError(err) {
			writeDetail(w, http.StatusBadRequest, errorMessage(err))
		} else {
			writeErr(w, err)
		}
		return
	}
	httpsrv.WriteJSON(w, http.StatusOK, s.skills.Public(skill))
}

func (s *Service) handleDeleteSkill(w http.ResponseWriter, r *http.Request) {
	if err := s.skills.Delete(r.PathValue("name")); err != nil {
		if isAIError(err) {
			writeDetail(w, http.StatusNotFound, errorMessage(err))
		} else {
			writeErr(w, err)
		}
		return
	}
	httpsrv.WriteJSON(w, http.StatusOK, httpsrv.NewOrderedMap().Set("ok", true))
}

func (s *Service) handleRestoreSkills(w http.ResponseWriter, r *http.Request) {
	if err := s.skills.RestoreDefaults(); err != nil {
		writeErr(w, err)
		return
	}
	httpsrv.WriteJSON(w, http.StatusOK, s.skills.SkillCatalog())
}

// ---------------------------------------------------------------------------
// test-search
// ---------------------------------------------------------------------------

func (s *Service) handleTestSearch(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeBodyObject(r)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, "AI 参数不兼容，请检查上下文、输出长度和搜索数量")
		return
	}
	current, err := s.settingsStore.LoadAISettings()
	if err != nil {
		current = sidecar.DefaultAISettings()
	}
	merged, merr := s.settingsStore.MergeSettings(current, body)
	if merr != nil {
		if isAIError(merr) {
			writeDetail(w, http.StatusBadRequest, errorMessage(merr))
		} else {
			writeDetail(w, http.StatusBadRequest, "AI 参数不兼容，请检查上下文、输出长度和搜索数量")
		}
		return
	}
	var results []map[string]any
	if hook := s.deps.Tools.SearchWeb; hook != nil {
		results, err = hook(r.Context(), "JavSP", merged)
	} else {
		results, err = s.search.SearchWeb(r.Context(), "JavSP", merged)
	}
	if err != nil {
		if isAIError(err) {
			writeDetail(w, http.StatusBadRequest, errorMessage(err))
		} else {
			writeDetail(w, http.StatusBadRequest, "未能取得搜索结果，请检查搜索服务、JSON 输出配置及网络连接")
		}
		return
	}
	message := "搜索服务已响应，但未返回可用的公开结果"
	if len(results) > 0 {
		message = fmt.Sprintf("搜索连接成功，取得 %d 条公开结果", len(results))
	}
	httpsrv.WriteJSON(w, http.StatusOK, httpsrv.NewOrderedMap().
		Set("message", message).
		Set("count", len(results)))
}

var _ = time.Second
