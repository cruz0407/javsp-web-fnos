package presets

import (
	"io"
	"net/http"
	"strings"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/httpsrv"
)

// GuardFunc wraps a route handler with the frozen auth level (wire's
// guard(method, path, handler)). The coordinator supplies it.
type GuardFunc func(method, path string, next http.Handler) http.Handler

// User is the authenticated caller (httpsrv.User snapshot).
type User struct {
	Username string
	Role     string
}

// Deps carries the collaborators plus optional seams.
type Deps struct {
	// DataDir is javsp_web DATA_DIR (default: env JAVSP_WEB_DATA_DIR or "data").
	DataDir string
	// VendorDir is vendor/JavSP (bundled config.yml defaults + javsp/web crawlers).
	VendorDir string
	// Guard applies the frozen auth level. Nil registers bare handlers, which
	// is only appropriate for package tests.
	Guard GuardFunc
	// CurrentUser resolves the caller role for the operator redaction on
	// GET /api/presets (wire passes httpsrv.Server.CurrentUser). Nil treats
	// callers as admin so package tests see the full payload.
	CurrentUser func(r *http.Request) (User, bool)
	// ResetBreaker mirrors crawlerconfig.Deps.ResetBreaker (source health
	// breaker reset when a same-name version changes).
	ResetBreaker func(name string)

	// GeoEndpoints overrides the proxy-test endpoints (tests).
	GeoEndpoints []string
	// GeoClient overrides the proxy-test HTTP client (tests); nil builds a
	// client that honors the submitted proxy.
	GeoClient *http.Client
	// FlareSolverrClient overrides the 5s health client (tests).
	FlareSolverrClient *http.Client
}

// Service owns the preset CRUD and network diagnostic routes.
type Service struct {
	deps  Deps
	store *Store
}

// New builds the service.
func New(deps Deps) *Service {
	if deps.DataDir == "" {
		deps.DataDir = "data"
	}
	return &Service{deps: deps, store: NewStore(deps.DataDir, deps.VendorDir)}
}

// RegisterRoutes is the package-level entry point named by PARTITION.md.
func RegisterRoutes(mux *http.ServeMux, deps Deps) {
	New(deps).RegisterRoutes(mux)
}

// routeSpec describes one route owned by this package.
type routeSpec struct {
	Method, Pattern, GuardMethod, Auth string
	Handler                            http.HandlerFunc
}

// Routes returns the 6 routes owned by this package with their frozen auth
// level. POST /api/presets/convert is already implemented by httpsrv and is
// intentionally not registered here.
func (s *Service) Routes() []routeSpec {
	return []routeSpec{
		{"GET", "/api/presets", "GET", "user", s.handleList},
		{"POST", "/api/presets", "POST", "admin", s.handleCreate},
		{"PUT", "/api/presets/{preset_id}", "PUT", "admin", s.handleUpdate},
		{"DELETE", "/api/presets/{preset_id}", "DELETE", "admin", s.handleDelete},
		{"POST", "/api/presets/network/proxy-test", "POST", "admin", s.handleProxyTest},
		{"POST", "/api/presets/network/flaresolverr-test", "POST", "admin", s.handleFlareSolverrTest},
	}
}

// RegisterRoutes mounts the 6 preset routes on mux.
func (s *Service) RegisterRoutes(mux *http.ServeMux) {
	for _, spec := range s.Routes() {
		var handler http.Handler = spec.Handler
		if s.deps.Guard != nil {
			handler = s.deps.Guard(spec.GuardMethod, spec.Pattern, handler)
		}
		mux.Handle(spec.Method+" "+spec.Pattern, handler)
	}
}

// isAdmin mirrors `user.get("role") == "admin"`.
func (s *Service) isAdmin(r *http.Request) bool {
	if s.deps.CurrentUser == nil {
		return true
	}
	user, ok := s.deps.CurrentUser(r)
	return ok && user.Role == "admin"
}

// ---------- HTTP helpers ----------

func writeJSON(w http.ResponseWriter, status int, payload any) {
	httpsrv.WriteJSON(w, status, payload)
}

func writeDetail(w http.ResponseWriter, status int, detail string) {
	httpsrv.WriteJSON(w, status, httpsrv.NewOrderedMap().Set("detail", detail))
}

func writeAPIError(w http.ResponseWriter, err *apiError) {
	if err == nil {
		return
	}
	writeDetail(w, err.Status, err.Message)
}

// decodeBodyObject decodes a JSON object body (422 when missing/invalid, like
// FastAPI's BaseModel body validation).
func decodeBodyObject(r *http.Request) (*pyjson.OrderedMap, bool) {
	if r.Body == nil {
		return nil, false
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	if err != nil || len(strings.TrimSpace(string(raw))) == 0 {
		return nil, false
	}
	parsed, err := pyjson.ParseJSON(raw)
	if err != nil {
		return nil, false
	}
	object, ok := parsed.(*pyjson.OrderedMap)
	if !ok || object == nil {
		return nil, false
	}
	normalized, _ := numbersToNative(object).(*pyjson.OrderedMap)
	return normalized, true
}

// fieldString reads an optional string field (422 when the type is wrong or
// the length is out of bounds).
func fieldString(payload *pyjson.OrderedMap, name string, required bool, minLength, maxLength int) (string, bool, *apiError) {
	value, has := payload.Get(name)
	if !has || value == nil {
		if required {
			return "", false, fail(422, "请求参数无效："+name)
		}
		return "", false, nil
	}
	text, isText := value.(string)
	if !isText {
		return "", false, fail(422, "请求参数无效："+name)
	}
	length := len([]rune(text))
	if length < minLength || (maxLength > 0 && length > maxLength) {
		return "", false, fail(422, "请求参数无效："+name)
	}
	return text, true, nil
}

// presetBody is PresetBody after FastAPI validation.
type presetBody struct {
	name            string
	mode            string
	content         string
	form            *pyjson.OrderedMap
	taskConcurrency int64
}

// readPresetBody mirrors PresetBody's pydantic validation edge.
func readPresetBody(payload *pyjson.OrderedMap) (*presetBody, *apiError) {
	name, _, nameErr := fieldString(payload, "name", true, 1, 80)
	if nameErr != nil {
		return nil, nameErr
	}
	body := &presetBody{name: name, mode: "form", form: pyjson.NewOrderedMap(), taskConcurrency: 1}
	if value, has := payload.Get("mode"); has && value != nil {
		mode, isText := value.(string)
		if !isText || (mode != "yaml" && mode != "form") {
			return nil, fail(422, "请求参数无效：mode")
		}
		body.mode = mode
	}
	if value, has := payload.Get("content"); has && value != nil {
		content, isText := value.(string)
		if !isText {
			return nil, fail(422, "请求参数无效：content")
		}
		body.content = content
	}
	if value, has := payload.Get("form"); has && value != nil {
		form, isMap := value.(*pyjson.OrderedMap)
		if !isMap || form == nil {
			return nil, fail(422, "请求参数无效：form")
		}
		body.form = form
	}
	if value, has := payload.Get("task_concurrency"); has && value != nil {
		parsed, ok := pythonInt(value)
		if !ok || parsed < 1 || parsed > 32 {
			return nil, fail(422, "请求参数无效：task_concurrency")
		}
		body.taskConcurrency = parsed
	}
	return body, nil
}

// ---------- handlers ----------

func (s *Service) handleList(w http.ResponseWriter, r *http.Request) {
	presets := s.store.ListPresets()
	admin := s.isAdmin(r)
	items := make([]any, 0, len(presets))
	for _, preset := range presets {
		public := s.publicPreset(preset)
		if admin {
			items = append(items, public)
			continue
		}
		items = append(items, s.operatorPreset(public))
	}
	writeJSON(w, http.StatusOK, items)
}

func stringList(items []string) []any {
	out := make([]any, 0, len(items))
	for _, item := range items {
		out = append(out, item)
	}
	return out
}

func (s *Service) handleCreate(w http.ResponseWriter, r *http.Request) {
	payload, ok := decodeBodyObject(r)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	body, bodyErr := readPresetBody(payload)
	if bodyErr != nil {
		writeAPIError(w, bodyErr)
		return
	}
	form, content, warnings, prepErr := s.preparePreset(body.mode, body.content, body.form)
	if prepErr != nil {
		writeAPIError(w, prepErr)
		return
	}
	now := nowISO()
	preset := pyjson.NewOrderedMap().
		Set("id", randomHex(5)).
		Set("name", body.name).
		Set("mode", body.mode).
		Set("content", content).
		Set("form", form).
		Set("task_concurrency", body.taskConcurrency).
		Set("created_at", now).
		Set("updated_at", now)
	if err := s.store.SavePreset(preset); err != nil {
		writeDetail(w, http.StatusInternalServerError, "预设保存失败："+err.Error())
		return
	}
	public := s.publicPreset(preset)
	public.Set("crawler_warnings", stringList(warnings))
	writeJSON(w, http.StatusOK, public)
}

func (s *Service) handleUpdate(w http.ResponseWriter, r *http.Request) {
	presetID := r.PathValue("preset_id")
	payload, ok := decodeBodyObject(r)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	body, bodyErr := readPresetBody(payload)
	if bodyErr != nil {
		writeAPIError(w, bodyErr)
		return
	}
	current := s.store.GetPreset(presetID)
	if current == nil {
		writeDetail(w, http.StatusNotFound, "预设不存在")
		return
	}
	form, content, warnings, prepErr := s.preparePreset(body.mode, body.content, body.form)
	if prepErr != nil {
		writeAPIError(w, prepErr)
		return
	}
	current.Set("name", body.name)
	current.Set("mode", body.mode)
	current.Set("content", content)
	current.Set("form", form)
	current.Set("task_concurrency", body.taskConcurrency)
	current.Set("updated_at", nowISO())
	if err := s.store.SavePreset(current); err != nil {
		writeDetail(w, http.StatusInternalServerError, "预设保存失败："+err.Error())
		return
	}
	public := s.publicPreset(current)
	public.Set("crawler_warnings", stringList(warnings))
	writeJSON(w, http.StatusOK, public)
}

func (s *Service) handleDelete(w http.ResponseWriter, r *http.Request) {
	presetID := r.PathValue("preset_id")
	if !s.store.DeletePreset(presetID) {
		writeDetail(w, http.StatusBadRequest, "默认预设不能删除，或预设不存在")
		return
	}
	writeJSON(w, http.StatusOK, pyjson.NewOrderedMap().Set("ok", true))
}

func (s *Service) handleProxyTest(w http.ResponseWriter, r *http.Request) {
	payload, ok := decodeBodyObject(r)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	proxyServer, _, proxyErr := fieldString(payload, "proxy_server", false, 0, 2048)
	if proxyErr != nil {
		writeAPIError(w, proxyErr)
		return
	}
	presetID := "default"
	if text, has, presetErr := fieldString(payload, "preset_id", false, 0, 80); presetErr != nil {
		writeAPIError(w, presetErr)
		return
	} else if has {
		presetID = text
	}
	timeout := ""
	if text, has, timeoutErr := fieldString(payload, "timeout", false, 0, 32); timeoutErr != nil {
		writeAPIError(w, timeoutErr)
		return
	} else if has {
		timeout = text
	}
	var crawlerSelection any
	if value, has := payload.Get("crawler_selection"); has && value != nil {
		switch value.(type) {
		case *pyjson.OrderedMap, string:
			crawlerSelection = value
		default:
			writeDetail(w, http.StatusUnprocessableEntity, "请求参数无效：crawler_selection")
			return
		}
	}
	result, testErr := s.proxyConnectivityTest(proxyServer, crawlerSelection, presetID, timeout, s.deps.GeoClient)
	if testErr != nil {
		writeAPIError(w, testErr)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Service) handleFlareSolverrTest(w http.ResponseWriter, r *http.Request) {
	payload, ok := decodeBodyObject(r)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	url := ""
	if text, has, urlErr := fieldString(payload, "url", false, 0, 2048); urlErr != nil {
		writeAPIError(w, urlErr)
		return
	} else if has {
		url = text
	}
	result, testErr := s.browserServiceTest(url)
	if testErr != nil {
		writeAPIError(w, testErr)
		return
	}
	writeJSON(w, http.StatusOK, result)
}
