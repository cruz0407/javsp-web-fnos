// Package profile ports the per-account profile and community-session surface
// from javsp_web/server.py + storage.user_profile (item 189 B4b):
//
//   - GET /api/profile
//   - PUT /api/profile
//   - PUT /api/profile/community
//   - DELETE /api/profile/community
//
// The package owns only its four routes and operates on the shared
// data/users.json account file; it never modifies the httpsrv or wire packages.
// The coordinator mounts it through RegisterRoutes(mux, Deps{...}) and passes
// the existing frozen-route guard plus a CurrentUser resolver.
package profile

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/httpsrv"
	"javsp-go/internal/sidecar"
)

// GuardFunc wraps a route handler with the frozen route-table auth check
// (wire.App.guard has exactly this signature).
type GuardFunc func(method, path string, next http.Handler) http.Handler

// CurrentUserFunc resolves the authenticated username for a request. The
// coordinator passes an adapter around httpsrv.Server.CurrentUser (or
// RequireOperator); nil falls back to "admin" for standalone package tests.
type CurrentUserFunc func(r *http.Request) (string, error)

// Deps carries the collaborators profile needs. Zero values are safe.
type Deps struct {
	DataDir string // javsp_web DATA_DIR (users.json lives here)
	WebDir  string // web root containing assets/avatar-catalog.json

	// Guard wraps each handler with the frozen auth level. Nil registers bare
	// handlers (package tests only).
	Guard GuardFunc

	// CurrentUser resolves the logged-in account name. Nil falls back to
	// "admin" (the seeded account) so the package is usable in isolation.
	CurrentUser CurrentUserFunc

	// AvatarCatalogPath overrides WebDir/assets/avatar-catalog.json.
	AvatarCatalogPath string
	// AvatarIDs overrides the catalog with a fixed id set (tests / wiring).
	AvatarIDs []string
}

// RouteSpec describes one route owned by this package.
type RouteSpec struct {
	Method     string
	Pattern    string
	FrozenPath string
	Auth       string
	Handler    http.HandlerFunc
}

// Service implements the profile routes.
type Service struct {
	deps Deps

	mu         sync.Mutex
	avatarOnce sync.Once
	avatars    map[string]bool
}

// New builds the profile service.
func New(deps Deps) *Service {
	if strings.TrimSpace(deps.DataDir) == "" {
		deps.DataDir = "data"
	}
	return &Service{deps: deps}
}

// RegisterRoutes is the package-level wiring entry point.
func RegisterRoutes(mux *http.ServeMux, deps Deps) *Service {
	service := New(deps)
	service.RegisterRoutes(mux)
	return service
}

// RegisterRoutes mounts the four profile routes on mux.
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

// Routes returns the four routes in frozen route-table order.
func (s *Service) Routes() []RouteSpec {
	r := func(method, path, auth string, fn http.HandlerFunc) RouteSpec {
		return RouteSpec{Method: method, Pattern: path, FrozenPath: path, Auth: auth, Handler: fn}
	}
	return []RouteSpec{
		r(http.MethodGet, "/api/profile", "user", s.handleGetProfile),
		r(http.MethodPut, "/api/profile", "user", s.handleSaveProfile),
		r(http.MethodDelete, "/api/profile/community", "user", s.handleClearCommunity),
		r(http.MethodPut, "/api/profile/community", "user", s.handleSaveCommunity),
	}
}

func writeDetail(w http.ResponseWriter, status int, detail string) {
	httpsrv.WriteJSON(w, status, httpsrv.NewOrderedMap().Set("detail", detail))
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

func (s *Service) usersPath() string { return filepath.Join(s.deps.DataDir, "users.json") }

// avatarDirectory loads the avatar id set from the catalog once.
func (s *Service) avatarDirectory() map[string]bool {
	s.avatarOnce.Do(func() {
		s.avatars = map[string]bool{}
		if len(s.deps.AvatarIDs) > 0 {
			for _, id := range s.deps.AvatarIDs {
				if id != "" {
					s.avatars[id] = true
				}
			}
			return
		}
		path := s.deps.AvatarCatalogPath
		if path == "" && s.deps.WebDir != "" {
			path = filepath.Join(s.deps.WebDir, "assets", "avatar-catalog.json")
		}
		if path == "" {
			return
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return
		}
		var entries []struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(raw, &entries) != nil {
			return
		}
		for _, entry := range entries {
			if entry.ID != "" {
				s.avatars[entry.ID] = true
			}
		}
	})
	return s.avatars
}

// randomHex returns n random bytes as lowercase hex (secrets.token_hex(n)).
func randomHex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		panic(err)
	}
	return hex.EncodeToString(buf)
}

// randomTokenURLSafe mirrors secrets.token_urlsafe(32) (43 chars, no padding).
func randomTokenURLSafe() string {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(buf)
}

func anonymousName() string {
	return "匿名用户-" + strings.ToUpper(randomHex(3))
}

// parseUsers decodes users.json preserving object key order. Missing/empty
// files are seeded exactly like storage.ensure_seed_data (admin/admin).
func (s *Service) parseUsers() ([]any, error) {
	raw, err := os.ReadFile(s.usersPath())
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	var users []any
	if len(raw) > 0 {
		parsed, perr := pyjson.ParseJSON(raw)
		if perr == nil {
			if list, ok := parsed.([]any); ok {
				users = list
			}
		}
	}
	if len(users) == 0 {
		seed := httpsrv.NewOrderedMap().
			Set("username", "admin").
			Set("password", httpsrv.HashPassword("admin")).
			Set("role", "admin").
			Set("created_at", httpsrv.NowISO()).
			Set("user_id", randomHex(16)).
			Set("auth_version", randomHex(16))
		users = []any{seed}
		if err := s.writeUsers(users); err != nil {
			return nil, err
		}
	}
	return users, nil
}

func (s *Service) writeUsers(users []any) error {
	payload, err := pyjson.EncodePrettyString(users)
	if err != nil {
		return err
	}
	return sidecar.WriteFileAtomic(s.usersPath(), []byte(payload), 0o644)
}

func findUser(users []any, username string) *pyjson.OrderedMap {
	for _, entry := range users {
		u, ok := entry.(*pyjson.OrderedMap)
		if !ok {
			continue
		}
		if u.String("username") == username {
			return u
		}
	}
	return nil
}

func stringField(m *pyjson.OrderedMap, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m.Get(key)
	if !ok || v == nil {
		return ""
	}
	if text, ok := v.(string); ok {
		return text
	}
	return fmt.Sprint(v)
}

func boolField(m *pyjson.OrderedMap, key string) bool {
	if m == nil {
		return false
	}
	v, ok := m.Get(key)
	if !ok || v == nil {
		return false
	}
	if flag, ok := v.(bool); ok {
		return flag
	}
	return false
}

// userProfile mirrors storage.user_profile for one account.
func (s *Service) userProfile(username string, changes map[string]any, community map[string]any, clearCommunity bool) (*httpsrv.OrderedMap, int, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	users, err := s.parseUsers()
	if err != nil {
		return nil, http.StatusInternalServerError, "用户资料读取失败：" + err.Error()
	}
	user := findUser(users, username)
	if user == nil {
		return nil, http.StatusInternalServerError, "用户不存在"
	}
	changed := false
	if _, ok := user.Get("comment_token"); !ok {
		user.Set("comment_token", randomTokenURLSafe())
		changed = true
	}
	if _, ok := user.Get("display_name"); !ok {
		user.Set("display_name", anonymousName())
		changed = true
	}
	if _, ok := user.Get("avatar_id"); !ok {
		user.Set("avatar_id", "")
		changed = true
	}
	if changes != nil {
		for _, key := range []string{"display_name", "avatar_id"} {
			if value, ok := changes[key]; ok {
				user.Set(key, value)
				changed = true
			}
		}
	}
	if community != nil {
		for _, key := range []string{"comment_token", "display_name", "avatar_id", "comment_username"} {
			if value, ok := community[key]; ok {
				user.Set(key, value)
			}
		}
		user.Set("identity_ready", true)
		changed = true
	}
	if clearCommunity {
		// Forget the cached comment session; the user name stays as a login hint.
		user.Set("comment_token", randomTokenURLSafe())
		user.Set("identity_ready", false)
		user.Set("display_name", anonymousName())
		changed = true
	}
	if changed {
		if err := s.writeUsers(users); err != nil {
			return nil, http.StatusInternalServerError, "用户资料保存失败：" + err.Error()
		}
	}
	out := httpsrv.NewOrderedMap().
		Set("username", stringField(user, "username")).
		Set("display_name", stringField(user, "display_name")).
		Set("avatar_id", stringField(user, "avatar_id")).
		Set("comment_token", stringField(user, "comment_token")).
		Set("identity_ready", boolField(user, "identity_ready")).
		Set("comment_username", stringField(user, "comment_username"))
	return out, 0, ""
}

func decodeBodyObject(r *http.Request) (map[string]any, error) {
	if r.Body == nil {
		return map[string]any{}, nil
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(string(data)) == "" {
		return map[string]any{}, nil
	}
	var body map[string]any
	if err := json.Unmarshal(data, &body); err != nil {
		return nil, err
	}
	if body == nil {
		body = map[string]any{}
	}
	return body, nil
}

func runeLen(text string) int { return len([]rune(text)) }

func containsControl(text string) bool {
	for _, r := range text {
		if r < 32 {
			return true
		}
	}
	return false
}

func (s *Service) handleGetProfile(w http.ResponseWriter, r *http.Request) {
	username, err := s.username(r)
	if err != nil {
		writeDetail(w, http.StatusUnauthorized, "未登录")
		return
	}
	result, status, detail := s.userProfile(username, nil, nil, false)
	if status != 0 {
		writeDetail(w, status, detail)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpsrv.WriteJSON(w, http.StatusOK, result)
}

// validateProfileBody mirrors ProfileBody plus server.save_profile's extra
// checks: display_name 1..32 chars, avatar_id <= 32 chars, trimmed non-empty
// with no control characters, avatar from the bundled catalog.
func (s *Service) validateProfileBody(body map[string]any) (name, avatarID, detail string, ok bool) {
	rawName, exists := body["display_name"]
	if !exists {
		return "", "", "请求参数无效：display_name", false
	}
	name, isStr := rawName.(string)
	if !isStr || runeLen(name) < 1 || runeLen(name) > 32 {
		return "", "", "请求参数无效：display_name", false
	}
	avatarID = ""
	if rawAvatar, exists := body["avatar_id"]; exists && rawAvatar != nil {
		value, isStr := rawAvatar.(string)
		if !isStr || runeLen(value) > 32 {
			return "", "", "请求参数无效：avatar_id", false
		}
		avatarID = value
	}
	name = strings.TrimSpace(name)
	if name == "" || containsControl(name) {
		return "", "", "请填写有效的用户名", false
	}
	if avatarID != "" && !s.avatarDirectory()[avatarID] {
		return "", "", "请从头像库选择头像", false
	}
	return name, avatarID, "", true
}

func (s *Service) handleSaveProfile(w http.ResponseWriter, r *http.Request) {
	username, err := s.username(r)
	if err != nil {
		writeDetail(w, http.StatusUnauthorized, "未登录")
		return
	}
	body, err := decodeBodyObject(r)
	if err != nil {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	name, avatarID, detail, ok := s.validateProfileBody(body)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, detail)
		return
	}
	result, status, detail := s.userProfile(username, map[string]any{
		"display_name": name, "avatar_id": avatarID,
	}, nil, false)
	if status != 0 {
		writeDetail(w, status, detail)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpsrv.WriteJSON(w, http.StatusOK, result)
}

var communityTokenPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{40,100}$`)

func (s *Service) handleSaveCommunity(w http.ResponseWriter, r *http.Request) {
	username, err := s.username(r)
	if err != nil {
		writeDetail(w, http.StatusUnauthorized, "未登录")
		return
	}
	body, err := decodeBodyObject(r)
	if err != nil {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	displayName, nameOK := body["display_name"].(string)
	if !nameOK || runeLen(displayName) < 1 || runeLen(displayName) > 32 {
		writeDetail(w, http.StatusUnprocessableEntity, "请求参数无效：display_name")
		return
	}
	avatarID := ""
	if raw, exists := body["avatar_id"]; exists && raw != nil {
		value, isStr := raw.(string)
		if !isStr || runeLen(value) > 32 {
			writeDetail(w, http.StatusUnprocessableEntity, "请求参数无效：avatar_id")
			return
		}
		avatarID = value
	}
	commentToken, tokenOK := body["comment_token"].(string)
	if !tokenOK || !communityTokenPattern.MatchString(commentToken) {
		writeDetail(w, http.StatusUnprocessableEntity, "请求参数无效：comment_token")
		return
	}
	commentUsername, userOK := body["comment_username"].(string)
	if !userOK || runeLen(commentUsername) < 1 || runeLen(commentUsername) > 24 {
		writeDetail(w, http.StatusUnprocessableEntity, "请求参数无效：comment_username")
		return
	}
	identityPattern := regexp.MustCompile("^" + regexp.QuoteMeta(commentUsername) + `#[A-Z0-9]{4}$`)
	if !identityPattern.MatchString(displayName) {
		writeDetail(w, http.StatusUnprocessableEntity, "评论身份无效")
		return
	}
	if avatarID != "" && !s.avatarDirectory()[avatarID] {
		writeDetail(w, http.StatusUnprocessableEntity, "请从头像库选择头像")
		return
	}
	result, status, detail := s.userProfile(username, nil, map[string]any{
		"comment_token":    commentToken,
		"display_name":     displayName,
		"avatar_id":        avatarID,
		"comment_username": commentUsername,
	}, false)
	if status != 0 {
		writeDetail(w, status, detail)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpsrv.WriteJSON(w, http.StatusOK, result)
}

func (s *Service) handleClearCommunity(w http.ResponseWriter, r *http.Request) {
	username, err := s.username(r)
	if err != nil {
		writeDetail(w, http.StatusUnauthorized, "未登录")
		return
	}
	result, status, detail := s.userProfile(username, nil, nil, true)
	if status != 0 {
		writeDetail(w, status, detail)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpsrv.WriteJSON(w, http.StatusOK, result)
}
