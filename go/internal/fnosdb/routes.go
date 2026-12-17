package fnosdb

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/fnos"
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

// Deps carries the collaborators plus optional seams. Only DataDir/Settings
// (or Manager) are required; everything else degrades the way the Python code
// does without that subsystem.
type Deps struct {
	// DataDir is javsp_web DATA_DIR (default: env JAVSP_WEB_DATA_DIR or "data").
	DataDir string

	// Manager is A3's bridge manager (settings cache + log ring). Settings and
	// Log fall back to it when nil.
	Manager *fnos.BridgeManager
	// Settings overrides the settings source (tests/wiring).
	Settings func() fnos.BridgeSettings
	// Log overrides the log sink (defaults to Manager.Log).
	Log func(string)
	// Syncing mirrors BridgeManager._syncing: a manual database edit is refused
	// with 409 "正在同步中，请等待同步完成后保存。" while a sync batch runs.
	// The coordinator wires it to the in-process fnOS run state.
	Syncing func() bool

	// Guard applies the frozen auth level. Nil registers bare handlers, which
	// is only appropriate for package tests.
	Guard GuardFunc

	// Tasks resolves a film for the poster routes (A2 *tasks.TaskStore).
	Tasks TaskRepository

	// CurrentUser provides the operator username for the audit log lines
	// (wire passes httpsrv.Server.CurrentUser). Nil falls back to the empty
	// username, matching a session without a username field.
	CurrentUser func(r *http.Request) (User, bool)

	// Backup overrides the trimmedia backup (test seam for simulating a
	// failing backup target). Nil performs the real VACUUM INTO snapshot.
	Backup func(path string) (string, error)

	// SubtitlesHook is the fnOS subtitle-registration seam
	// (fnos.RefreshSubtitles in A3's runner). subtitles.py is not ported in
	// phase A, so the coordinator leaves this nil: RunOnce then skips the
	// subtitle phase and no fnosdb route depends on it (honest gap). Wiring a
	// future subtitles package here activates the A3 hook without touching this
	// package.
	SubtitlesHook func(videos []string) (message string, count int)
}

// Service owns the database editor and poster routes.
type Service struct {
	deps Deps
	mu   sync.Mutex
}

// New builds the service and binds the optional subtitle hook.
func New(deps Deps) *Service {
	if deps.DataDir == "" {
		deps.DataDir = "data"
	}
	if deps.SubtitlesHook != nil && fnos.RefreshSubtitles == nil {
		fnos.RefreshSubtitles = deps.SubtitlesHook
	}
	return &Service{deps: deps}
}

// RegisterRoutes is the package-level entry point named by PARTITION.md.
func RegisterRoutes(mux *http.ServeMux, deps Deps) {
	New(deps).RegisterRoutes(mux)
}

// Routes lists the 8 routes owned by this package with their frozen auth level.
func (s *Service) Routes() []struct {
	Method, Pattern, GuardMethod, Auth string
	Handler                            http.HandlerFunc
} {
	type route = struct {
		Method, Pattern, GuardMethod, Auth string
		Handler                            http.HandlerFunc
	}
	return []route{
		{"GET", "/api/fnos-bridge/database/tables", "GET", "admin", s.handleTables},
		{"GET", "/api/fnos-bridge/database/rows", "GET", "admin", s.handleRows},
		{"GET", "/api/fnos-bridge/database/record", "GET", "admin", s.handleRecord},
		{"PATCH", "/api/fnos-bridge/database/record", "PATCH", "admin", s.handleSave},
		{"DELETE", "/api/fnos-bridge/database/record", "DELETE", "admin", s.handleDelete},
		{"GET", "/api/fnos-bridge/database/delete-preview", "GET", "admin", s.handleDeletePreview},
		{"GET", "/api/fnos-bridge/poster/status", "GET", "user", s.handlePosterStatus},
		{"POST", "/api/fnos-bridge/poster/refresh", "POST", "op", s.handlePosterRefresh},
	}
}

// RegisterRoutes mounts the 8 fnos database/poster routes on mux.
func (s *Service) RegisterRoutes(mux *http.ServeMux) {
	for _, spec := range s.Routes() {
		var handler http.Handler = spec.Handler
		if s.deps.Guard != nil {
			handler = s.deps.Guard(spec.GuardMethod, spec.Pattern, handler)
		}
		mux.Handle(spec.Method+" "+spec.Pattern, handler)
	}
}

func (s *Service) settings() fnos.BridgeSettings {
	if s.deps.Settings != nil {
		return s.deps.Settings()
	}
	if s.deps.Manager != nil {
		return s.deps.Manager.Settings()
	}
	return fnos.LoadSettings()
}

func (s *Service) log(message string) {
	if s.deps.Log != nil {
		s.deps.Log(message)
		return
	}
	if s.deps.Manager != nil {
		s.deps.Manager.Log(message)
	}
}

func (s *Service) syncing() bool {
	return s.deps.Syncing != nil && s.deps.Syncing()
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

func (s *Service) backup(path string) (string, error) {
	if s.deps.Backup != nil {
		return s.deps.Backup(path)
	}
	return backupDatabase(s.deps.DataDir, path)
}

// editDatabase mirrors manager.edit_database: serialize manual edits with sync
// starts, refuse while syncing, and log accepted edits.
func (s *Service) editDatabase(operation func(path string) (any, *DatabaseError)) (any, *DatabaseError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.syncing() {
		return nil, dbError("正在同步中，请等待同步完成后保存。", 409)
	}
	result, dbErr := operation(s.settings().TrimDB)
	if dbErr != nil {
		return nil, dbErr
	}
	if changed, ok := changedList(result); ok && len(changed) > 0 {
		s.log("[INFO] 数据库手动编辑已保存：" + strings.Join(changed, ", "))
	}
	return result, nil
}

func changedList(result any) ([]string, bool) {
	value, ok := result.(*pyjson.OrderedMap)
	if !ok || value == nil {
		return nil, false
	}
	raw, ok := value.Get("changed")
	if !ok {
		return nil, false
	}
	list, ok := raw.([]any)
	if !ok || len(list) == 0 {
		return nil, false
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		out = append(out, asText(item))
	}
	return out, true
}

// ---------- HTTP helpers ----------

func writeJSON(w http.ResponseWriter, status int, payload any) {
	httpsrv.WriteJSON(w, status, payload)
}

func writeDetail(w http.ResponseWriter, status int, detail string) {
	httpsrv.WriteJSON(w, status, httpsrv.NewOrderedMap().Set("detail", detail))
}

func writeDatabaseError(w http.ResponseWriter, err *DatabaseError) {
	if err == nil {
		return
	}
	writeDetail(w, err.Status, err.Message)
}

func writeRefreshError(w http.ResponseWriter, err error) {
	var refreshErr *fnos.RefreshError
	if errors.As(err, &refreshErr) {
		writeDetail(w, refreshErr.Status, refreshErr.Message)
		return
	}
	writeDetail(w, http.StatusServiceUnavailable, "飞牛封面强刷失败："+err.Error())
}

// queryString reads one query parameter with FastAPI-like max_length checks.
func queryString(r *http.Request, name string, required bool, maxLength int) (string, bool, string) {
	values, ok := r.URL.Query()[name]
	if !ok || len(values) == 0 {
		if required {
			return "", false, "请求参数无效：" + name
		}
		return "", true, ""
	}
	value := values[0]
	if maxLength > 0 && len([]rune(value)) > maxLength {
		return "", false, "请求参数无效：" + name
	}
	return value, true, ""
}

// queryInt reads one integer query parameter with ge/le bounds (422 on any
// violation, like FastAPI's Query validation).
func queryInt(r *http.Request, name string, def, low, high int) (int, bool, string) {
	values, ok := r.URL.Query()[name]
	if !ok || len(values) == 0 {
		return def, true, ""
	}
	raw := strings.TrimSpace(values[0])
	parsed, err := strconv.Atoi(raw)
	if err != nil {
		return 0, false, "请求参数无效：" + name
	}
	if parsed < low || parsed > high {
		return 0, false, "请求参数无效：" + name
	}
	return parsed, true, ""
}

// decodeBodyObject decodes a JSON object body (422 for a missing/invalid or
// non-object body, matching FastAPI's Body(...) validation edge).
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

// objectKeys returns the payload's key set.
func objectKeys(object *pyjson.OrderedMap) map[string]bool {
	out := map[string]bool{}
	for _, key := range object.Keys() {
		out[key] = true
	}
	return out
}

// ---------- handlers ----------

func (s *Service) handleTables(w http.ResponseWriter, r *http.Request) {
	payload, dbErr := ListTables(s.deps.DataDir, s.settings().TrimDB)
	if dbErr != nil {
		writeDatabaseError(w, dbErr)
		return
	}
	writeJSON(w, http.StatusOK, payload)
}

func (s *Service) handleRows(w http.ResponseWriter, r *http.Request) {
	table, ok, message := queryString(r, "table", true, 200)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, message)
		return
	}
	q, ok, message := queryString(r, "q", false, 500)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, message)
		return
	}
	limit, ok, message := queryInt(r, "limit", 25, 1, 100)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, message)
		return
	}
	offset, ok, message := queryInt(r, "offset", 0, 0, 10000000)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, message)
		return
	}
	sort, ok, message := queryString(r, "sort", false, 200)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, message)
		return
	}
	// direction has no max_length; a missing parameter defaults to "asc" while
	// an explicit empty value reaches browse's validation (Python parity).
	direction := "asc"
	if values, present := r.URL.Query()["direction"]; present && len(values) > 0 {
		direction = values[0]
	}
	payload, dbErr := browse(s.settings().TrimDB, table, q, limit, offset, sort, direction)
	if dbErr != nil {
		writeDatabaseError(w, dbErr)
		return
	}
	writeJSON(w, http.StatusOK, payload)
}

func (s *Service) handleRecord(w http.ResponseWriter, r *http.Request) {
	table, ok, message := queryString(r, "table", true, 200)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, message)
		return
	}
	key, ok, message := queryString(r, "key", true, 500)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, message)
		return
	}
	payload, dbErr := Record(s.settings().TrimDB, table, key)
	if dbErr != nil {
		writeDatabaseError(w, dbErr)
		return
	}
	writeJSON(w, http.StatusOK, payload)
}

func (s *Service) handleSave(w http.ResponseWriter, r *http.Request) {
	payload, ok := decodeBodyObject(r)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	keys := objectKeys(payload)
	expected := map[string]bool{"table": true, "key": true, "revision": true, "changes": true}
	valid := len(keys) == len(expected)
	for key := range expected {
		if !keys[key] {
			valid = false
		}
	}
	texts := map[string]string{}
	for _, field := range []string{"table", "key", "revision"} {
		if !valid {
			break
		}
		value, _ := payload.Get(field)
		text, isText := value.(string)
		if !isText || len([]rune(text)) > 500 {
			valid = false
			break
		}
		texts[field] = text
	}
	if !valid {
		writeDetail(w, http.StatusBadRequest, "编辑请求格式不正确。")
		return
	}
	changesValue, _ := payload.Get("changes")
	changes, isObject := changesValue.(*pyjson.OrderedMap)
	if !isObject {
		changes = nil
	}
	result, dbErr := s.editDatabase(func(path string) (any, *DatabaseError) {
		return Update(s.deps.DataDir, path, texts["table"], texts["key"], texts["revision"], changes, s.backup)
	})
	if dbErr != nil {
		writeDatabaseError(w, dbErr)
		return
	}
	if changed, ok := changedList(result); ok && len(changed) > 0 {
		backup := ""
		if object, isObject := result.(*pyjson.OrderedMap); isObject {
			if value, has := object.Get("backup"); has {
				backup = asText(value)
			}
		}
		s.log("[INFO] 编辑 " + texts["table"] + " · 记录 " + texts["key"] + " · 操作者 " + s.username(r) +
			" · " + strings.Join(changed, ", ") + " · 备份 " + backup)
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Service) handleDeletePreview(w http.ResponseWriter, r *http.Request) {
	table, ok, message := queryString(r, "table", true, 200)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, message)
		return
	}
	key, ok, message := queryString(r, "key", true, 500)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, message)
		return
	}
	payload, dbErr := DeletePreview(s.settings().TrimDB, table, key)
	if dbErr != nil {
		writeDatabaseError(w, dbErr)
		return
	}
	writeJSON(w, http.StatusOK, payload)
}

func (s *Service) handleDelete(w http.ResponseWriter, r *http.Request) {
	payload, ok := decodeBodyObject(r)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	keys := objectKeys(payload)
	expected := map[string]bool{"table": true, "key": true, "revision": true}
	texts := map[string]string{}
	valid := len(keys) == len(expected)
	for key := range expected {
		if !keys[key] {
			valid = false
		}
	}
	for _, field := range []string{"table", "key", "revision"} {
		if !valid {
			break
		}
		value, _ := payload.Get(field)
		text, isText := value.(string)
		if !isText || len([]rune(text)) == 0 || len([]rune(text)) > 500 {
			valid = false
			break
		}
		texts[field] = text
	}
	if !valid {
		writeDetail(w, http.StatusBadRequest, "删除请求格式不正确。")
		return
	}
	result, dbErr := s.editDatabase(func(path string) (any, *DatabaseError) {
		return DeleteRecord(s.deps.DataDir, path, texts["table"], texts["key"], texts["revision"], s.backup)
	})
	if dbErr != nil {
		writeDatabaseError(w, dbErr)
		return
	}
	relatedDeleted := int64(0)
	backup := ""
	if object, isObject := result.(*pyjson.OrderedMap); isObject {
		if value, has := object.Get("related_deleted"); has {
			relatedDeleted = asInt(value)
		}
		if value, has := object.Get("backup"); has {
			backup = asText(value)
		}
	}
	s.log("[INFO] 删除数据库记录 " + texts["table"] + " · " + texts["key"] + " · 操作者 " + s.username(r) +
		" · 清理关联 " + strconv.FormatInt(relatedDeleted, 10) + " 条 · 备份 " + backup)
	writeJSON(w, http.StatusOK, result)
}

func (s *Service) resolveFilmFor(r *http.Request, taskID string) (map[string]any, *fnos.RefreshError) {
	return ResolveFilm(context.Background(), s.deps.Tasks, taskID)
}

func (s *Service) handlePosterStatus(w http.ResponseWriter, r *http.Request) {
	taskID, ok, message := queryString(r, "task_id", true, 300)
	if !ok || taskID == "" {
		if message == "" {
			message = "请求参数无效：task_id"
		}
		writeDetail(w, http.StatusUnprocessableEntity, message)
		return
	}
	task, filmErr := s.resolveFilmFor(r, taskID)
	if filmErr != nil {
		writeRefreshError(w, filmErr)
		return
	}
	payload, inspectErr := InspectPoster(taskID, task, s.settings())
	if inspectErr != nil {
		writeRefreshError(w, inspectErr)
		return
	}
	writeJSON(w, http.StatusOK, payload)
}

func (s *Service) handlePosterRefresh(w http.ResponseWriter, r *http.Request) {
	payload, ok := decodeBodyObject(r)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	raw, _ := payload.Get("task_id")
	taskID, isText := raw.(string)
	trimmed := strings.TrimSpace(taskID)
	if !isText || trimmed == "" || len([]rune(taskID)) > 300 {
		writeDetail(w, http.StatusBadRequest, "缺少有效的影片标识。")
		return
	}
	task, filmErr := s.resolveFilmFor(r, trimmed)
	if filmErr != nil {
		writeRefreshError(w, filmErr)
		return
	}
	result, err := RefreshPoster(trimmed, task, s.settings(), s.log)
	if err != nil {
		writeRefreshError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}
