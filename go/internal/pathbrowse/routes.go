package pathbrowse

import (
	"io"
	"net/http"
	"os"
	"strings"
	"sync"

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
	// Guard applies the frozen auth level. Nil registers bare handlers, which
	// is only appropriate for package tests.
	Guard GuardFunc
	// CurrentUser resolves the caller for /api/path-history account isolation
	// (wire passes httpsrv.Server.CurrentUser). Nil means an anonymous-empty
	// username: reads answer {}, writes fail with "缺少用户名".
	CurrentUser func(r *http.Request) (User, bool)
	// Docker overrides the /.dockerenv / JAVSP_WEB_DOCKER=1 detection used by
	// the container path browser and the native picker guard.
	Docker *bool
	// BrowseRoot overrides CONTAINER_BROWSE_ROOT ("/").
	BrowseRoot string
	// VideoExtensions overrides server.VIDEO_EXTENSIONS (tests).
	VideoExtensions map[string]bool
	// NativePicker replaces the tkinter file dialog used by
	// /api/path/select and /api/path/select-multi on non-container hosts.
	// Nil answers 500 with the honest gap message.
	NativePicker func(kind string, multiple bool) ([]string, error)
}

// Service owns the path picker / history / mappings routes.
type Service struct {
	deps     Deps
	pickLock sync.Mutex
}

// New builds the service.
func New(deps Deps) *Service {
	if deps.DataDir == "" {
		deps.DataDir = "data"
	}
	if deps.BrowseRoot == "" {
		deps.BrowseRoot = "/"
	}
	if deps.VideoExtensions == nil {
		deps.VideoExtensions = defaultVideoExtensions()
	}
	return &Service{deps: deps}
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

// Routes returns the 8 routes owned by this package with their frozen auth
// level.
func (s *Service) Routes() []routeSpec {
	return []routeSpec{
		{"GET", "/api/path/browse", "GET", "user", s.handleBrowse},
		{"GET", "/api/path/options", "GET", "user", s.handleOptions},
		{"POST", "/api/path/select", "POST", "user", s.handleSelect},
		{"POST", "/api/path/select-multi", "POST", "user", s.handleSelectMulti},
		{"GET", "/api/path-history", "GET", "user", s.handleGetHistory},
		{"PUT", "/api/path-history", "PUT", "user", s.handlePutHistory},
		{"GET", "/api/path-mappings", "GET", "admin", s.handleGetMappings},
		{"PUT", "/api/path-mappings", "PUT", "admin", s.handlePutMappings},
	}
}

// RegisterRoutes mounts the 8 routes on mux.
func (s *Service) RegisterRoutes(mux *http.ServeMux) {
	for _, spec := range s.Routes() {
		var handler http.Handler = spec.Handler
		if s.deps.Guard != nil {
			handler = s.deps.Guard(spec.GuardMethod, spec.Pattern, handler)
		}
		mux.Handle(spec.Method+" "+spec.Pattern, handler)
	}
}

// defaultVideoExtensions mirrors server.VIDEO_EXTENSIONS.
func defaultVideoExtensions() map[string]bool {
	out := map[string]bool{}
	for _, ext := range []string{".3gp", ".avi", ".f4v", ".flv", ".iso", ".m2ts", ".m4v", ".mkv",
		".mov", ".mp4", ".mpeg", ".rm", ".rmvb", ".ts", ".vob", ".webm", ".wmv", ".strm", ".mpg"} {
		out[ext] = true
	}
	return out
}

// isDocker mirrors server.IS_DOCKER.
func (s *Service) isDocker() bool {
	if s.deps.Docker != nil {
		return *s.deps.Docker
	}
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return true
	}
	return os.Getenv("JAVSP_WEB_DOCKER") == "1"
}

func (s *Service) username(r *http.Request) string {
	if s.deps.CurrentUser == nil {
		return ""
	}
	if user, ok := s.deps.CurrentUser(r); ok {
		return user.Username
	}
	return ""
}

// ---------- HTTP helpers ----------

func newOrdered() *pyjson.OrderedMap { return pyjson.NewOrderedMap() }

func writeJSON(w http.ResponseWriter, status int, payload any) {
	httpsrv.WriteJSON(w, status, payload)
}

func writeDetail(w http.ResponseWriter, status int, detail string) {
	httpsrv.WriteJSON(w, status, httpsrv.NewOrderedMap().Set("detail", detail))
}

func decodeBodyObject(r *http.Request) (*pyjson.OrderedMap, bool) {
	if r.Body == nil {
		return nil, false
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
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
	return object, true
}

// ---------- handlers ----------

func (s *Service) handleBrowse(w http.ResponseWriter, r *http.Request) {
	if !s.isDocker() {
		writeDetail(w, http.StatusBadRequest, "当前部署方式不需要浏览容器路径")
		return
	}
	requested := "/"
	if values, ok := r.URL.Query()["path"]; ok && len(values) > 0 {
		requested = values[0]
	}
	if len([]rune(requested)) > 2048 {
		writeDetail(w, http.StatusUnprocessableEntity, "请求参数无效：path")
		return
	}
	payload, browseFailure := BrowseDirectory(s.deps.BrowseRoot, requested, s.deps.VideoExtensions)
	if browseFailure != nil {
		writeDetail(w, http.StatusBadRequest, browseFailure.Message)
		return
	}
	writeJSON(w, http.StatusOK, payload)
}

func (s *Service) handleOptions(w http.ResponseWriter, r *http.Request) {
	payload, optionsErr := Options(s.deps.BrowseRoot, s.isDocker(), s.deps.VideoExtensions)
	if optionsErr != nil {
		writeDetail(w, http.StatusBadRequest, optionsErr.Message)
		return
	}
	writeJSON(w, http.StatusOK, payload)
}

// parseKind reads PathSelectBody.kind (file|directory, default file).
func parseKind(payload *pyjson.OrderedMap) (string, bool) {
	value, ok := payload.Get("kind")
	if !ok {
		return "file", true
	}
	text, isText := value.(string)
	if !isText || (text != "file" && text != "directory") {
		return "", false
	}
	return text, true
}

// selectNativePaths mirrors server._select_native_paths.
func (s *Service) selectNativePaths(kind string, multiple bool) ([]string, int, string) {
	if s.isDocker() {
		return nil, http.StatusBadRequest, "容器环境请使用网页内的路径浏览器"
	}
	if !s.pickLock.TryLock() {
		return nil, http.StatusConflict, "已有文件选择窗口打开，请先完成选择"
	}
	defer s.pickLock.Unlock()
	if s.deps.NativePicker == nil {
		// Honest gap: the Go service ships no native file dialog (the Python
		// build shells out to tkinter); the web path browser covers this flow.
		return nil, http.StatusInternalServerError, "无法打开系统选择窗口: 当前 Go 服务未提供系统文件选择窗口，请使用网页内路径浏览器"
	}
	selected, err := s.deps.NativePicker(kind, multiple)
	if err != nil {
		return nil, http.StatusInternalServerError, "无法打开系统选择窗口: " + err.Error()
	}
	paths := []string{}
	for _, item := range selected {
		if item != "" {
			paths = append(paths, item)
		}
	}
	if multiple && kind == "file" {
		return paths, http.StatusOK, ""
	}
	if len(paths) == 0 {
		return []string{}, http.StatusOK, ""
	}
	return paths[:1], http.StatusOK, ""
}

func (s *Service) handleSelect(w http.ResponseWriter, r *http.Request) {
	payload, ok := decodeBodyObject(r)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	kind, valid := parseKind(payload)
	if !valid {
		writeDetail(w, http.StatusUnprocessableEntity, "请求参数无效：kind")
		return
	}
	paths, status, message := s.selectNativePaths(kind, false)
	if status != http.StatusOK {
		writeDetail(w, status, message)
		return
	}
	var chosen any
	if len(paths) > 0 {
		chosen = paths[0]
	}
	writeJSON(w, http.StatusOK, newOrdered().Set("path", chosen))
}

func (s *Service) handleSelectMulti(w http.ResponseWriter, r *http.Request) {
	payload, ok := decodeBodyObject(r)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	kind, valid := parseKind(payload)
	if !valid {
		writeDetail(w, http.StatusUnprocessableEntity, "请求参数无效：kind")
		return
	}
	paths, status, message := s.selectNativePaths(kind, true)
	if status != http.StatusOK {
		writeDetail(w, status, message)
		return
	}
	list := make([]any, 0, len(paths))
	for _, path := range paths {
		list = append(list, path)
	}
	writeJSON(w, http.StatusOK, newOrdered().Set("paths", list))
}

func (s *Service) handleGetHistory(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, newOrdered().Set("histories", LoadHistory(s.deps.DataDir, s.username(r))))
}

func (s *Service) handlePutHistory(w http.ResponseWriter, r *http.Request) {
	payload, ok := decodeBodyObject(r)
	if !ok {
		writeDetail(w, http.StatusBadRequest, "请求内容必须是 JSON 对象")
		return
	}
	keyValue, _ := payload.Get("key")
	pathValue, _ := payload.Get("path")
	record, recordErr := RecordPath(s.deps.DataDir, s.username(r), stringValue(keyValue), stringValue(pathValue))
	if recordErr != nil {
		writeDetail(w, http.StatusBadRequest, recordErr.Message)
		return
	}
	result := newOrdered().Set("key", keyValue)
	for _, name := range record.Keys() {
		value, _ := record.Get(name)
		result.Set(name, value)
	}
	writeJSON(w, http.StatusOK, result)
}

// stringValue mirrors `str(value or "").strip()` input coercion for one JSON
// scalar (None becomes empty text).
func stringValue(value any) string {
	if value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	return scalarText(value)
}

func (s *Service) handleGetMappings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, newOrdered().Set("mappings", ListPathMappings(s.deps.DataDir)))
}

func (s *Service) handlePutMappings(w http.ResponseWriter, r *http.Request) {
	payload, ok := decodeBodyObject(r)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	entries := []any{}
	if raw, has := payload.Get("mappings"); has {
		list, isList := raw.([]any)
		if !isList {
			writeDetail(w, http.StatusUnprocessableEntity, "请求参数无效：mappings")
			return
		}
		if len(list) > 100 {
			writeDetail(w, http.StatusUnprocessableEntity, "请求参数无效：mappings")
			return
		}
		entries = list
	}
	mappings := make([]any, 0, len(entries))
	for _, item := range entries {
		entry, isObject := item.(*pyjson.OrderedMap)
		if !isObject || entry == nil {
			writeDetail(w, http.StatusUnprocessableEntity, "请求参数无效：mappings")
			return
		}
		pairs := map[string]string{}
		for _, field := range []string{"source_path", "target_path"} {
			value, has := entry.Get(field)
			text, isText := value.(string)
			if !has || !isText || len([]rune(text)) < 1 || len([]rune(text)) > 1024 {
				writeDetail(w, http.StatusUnprocessableEntity, "请求参数无效："+field)
				return
			}
			pairs[field] = strings.TrimSpace(text)
		}
		mappings = append(mappings, newOrdered().
			Set("id", randomHex(6)).
			Set("source_path", pairs["source_path"]).
			Set("target_path", pairs["target_path"]))
	}
	if err := SavePathMappings(s.deps.DataDir, mappings); err != nil {
		writeDetail(w, http.StatusInternalServerError, "路径映射保存失败："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, newOrdered().Set("mappings", mappings))
}
