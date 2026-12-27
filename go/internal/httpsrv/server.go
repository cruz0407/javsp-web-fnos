package httpsrv

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DefaultVersion mirrors javsp_web/__init__.py __version__ (frozen contract for
// /health and /api/public-info until the coordinator wires a build version).
const DefaultVersion = "1.1.43"

// Deps carries every collaborator the HTTP surface needs. Workstreams A2/A3/A4
// implement the interfaces; the coordinator wires them in main.go. Zero-value
// fields select safe defaults so auth/static/routing tests can run standalone.
type Deps struct {
	DataDir      string
	WebDir       string
	NoVncDir     string
	Version      string
	ReleaseLabel string

	Users                  UserStore
	Sessions               *SessionStore
	Limiter                *LoginLimiter
	TrustedProxies         map[string]bool // nil => parse JAVSP_WEB_TRUSTED_PROXIES; non-nil wins
	Clock                  func() time.Time
	AIEnabled              func() bool
	Deployment             string // "" => "docker" when /.dockerenv or JAVSP_WEB_DOCKER=1 else "exe"
	IsDocker               *bool
	AvatarCatalog          []AvatarEntry
	AvatarTransport        http.RoundTripper
	AvatarProxy            func() string
	AvatarContext          context.Context
	DisableAvatarDownloads bool
	VendorConfigPath       string
	CheckWebAssets         bool
	LibrarySources         LibrarySources
	TaskSource             TaskQuerySource
	Collection             CollectionStore
	// DetailDecorator appends the presentation fields Python's task() adds
	// after _film_detail's collection enrichment (local_preview.decorate).
	DetailDecorator func(item *OrderedMap)
	MediaRoots      func() []string
	// Stat reports whether a media path exists (the per-path availability
	// probe).
	Stat func(string) error
	// StatInfo optionally replaces os.Stat for the directory-level
	// availability cache (tests measure/inject it); nil => os.Stat.
	StatInfo        func(string) (os.FileInfo, error)
	DiscoverySource DiscoverySource
	ImageSearch     ImageSearchSource
}

// AvatarEntry is one avatar-catalog.json record.
type AvatarEntry struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	URL    string `json:"url,omitempty"`
	Source string `json:"source,omitempty"`
}

// Server owns the frozen session store, caches and route handlers. Both HTTP
// and HTTPS listeners share the same Server instance (and therefore sessions).
type Server struct {
	Deps            Deps
	Sessions        *SessionStore
	Limiter         *LoginLimiter
	Users           UserStore
	trustedProxies  map[string]bool
	lib             *LibraryService
	assetVersion    string
	assetVersionOne sync.Once
	avatars         map[string]AvatarEntry
	avatarsOne      sync.Once
	avatarListOnce  sync.Once
	avatarListItems []AvatarEntry
	avatarStamp     string
	avatarCache     avatarCache
	Collection      CollectionStore
}

// New constructs a Server, filling defaults for omitted dependencies.
func New(deps Deps) *Server {
	s := &Server{Deps: deps}
	s.avatarCache.init(deps)
	if deps.Sessions != nil {
		s.Sessions = deps.Sessions
	} else {
		s.Sessions = NewSessionStore()
	}
	if deps.Clock != nil {
		s.Sessions.Clock = deps.Clock
	}
	if deps.Limiter != nil {
		s.Limiter = deps.Limiter
	} else {
		s.Limiter = NewLoginLimiter()
	}
	if deps.TrustedProxies != nil {
		s.trustedProxies = deps.TrustedProxies
	} else {
		s.trustedProxies = parseTrustedProxies(os.Getenv("JAVSP_WEB_TRUSTED_PROXIES"))
	}
	if deps.Users != nil {
		s.Users = deps.Users
	} else if dataDir := s.DataDir(); dataDir != "" {
		store, err := NewFileUserStore(filepath.Join(dataDir, "users.json"))
		if err == nil {
			s.Users = store
		}
	}
	if s.Users == nil {
		// Seed admin/admin exactly like storage.ensure_seed_data keeps the
		// service usable when no data directory was configured (unit tests).
		store := NewMemoryUserStore()
		_, _ = store.UpsertUser("admin", "admin", "admin")
		s.Users = store
	}
	if deps.Collection != nil {
		s.Collection = deps.Collection
	} else {
		memory := NewMemoryCollection()
		if deps.Clock != nil {
			memory.Clock = deps.Clock
		}
		s.Collection = memory
	}
	s.lib = newLibraryService(s, deps.LibrarySources)
	return s
}

func parseTrustedProxies(raw string) map[string]bool {
	out := map[string]bool{}
	for _, part := range strings.Split(raw, ",") {
		value := strings.TrimSpace(part)
		if value == "" {
			continue
		}
		if ip, err := CanonicalIP(value); err == nil {
			out[ip] = true
		}
	}
	return out
}

// DataDir resolves the data directory (explicit Deps wins, then env, then data).
func (s *Server) DataDir() string {
	if s.Deps.DataDir != "" {
		return s.Deps.DataDir
	}
	if value := strings.TrimSpace(os.Getenv("JAVSP_WEB_DATA_DIR")); value != "" {
		return value
	}
	return ""
}

// WebDir resolves javsp_web/web.
func (s *Server) WebDir() string {
	if s.Deps.WebDir != "" {
		return s.Deps.WebDir
	}
	if value := strings.TrimSpace(os.Getenv("JAVSP_WEB_DIR")); value != "" {
		return value
	}
	return filepath.Join("javsp_web", "web")
}

// NoVncDir resolves the noVNC static directory.
func (s *Server) NoVncDir() string {
	if s.Deps.NoVncDir != "" {
		return s.Deps.NoVncDir
	}
	if value := strings.TrimSpace(os.Getenv("JAVSP_NOVNC_DIR")); value != "" {
		return value
	}
	return "/usr/share/novnc"
}

func (s *Server) version() string {
	if s.Deps.Version != "" {
		return s.Deps.Version
	}
	return DefaultVersion
}

func (s *Server) releaseLabel() string {
	if s.Deps.ReleaseLabel != "" {
		return strings.TrimSpace(s.Deps.ReleaseLabel)
	}
	return strings.TrimSpace(os.Getenv("JAVSP_WEB_RELEASE_LABEL"))
}

// displayVersion mirrors server._display_version.
func (s *Server) displayVersion() string {
	value := s.releaseLabel()
	if value == "" {
		value = s.version()
	}
	return stripLeadingVs(value)
}

func (s *Server) nowTime() time.Time {
	if s.Deps.Clock != nil {
		return s.Deps.Clock()
	}
	return time.Now()
}

func (s *Server) isDocker() bool {
	if s.Deps.IsDocker != nil {
		return *s.Deps.IsDocker
	}
	if os.Getenv("JAVSP_WEB_DOCKER") == "1" {
		return true
	}
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return true
	}
	return false
}

// HandlerFunc returns an HTTPError to be written as FastAPI's {"detail":...}.
type HandlerFunc func(w http.ResponseWriter, r *http.Request) *HTTPError

// WarmOverview pre-builds the overview/collection caches (LibraryService.
// WarmOverview). The wire startup calls it in a background goroutine once the
// listener is bound, so the first overview after a restart does not pay the
// cold catalog/availability build on the request path.
func (s *Server) WarmOverview() {
	if s == nil || s.lib == nil {
		return
	}
	s.lib.WarmOverview(s.libraryLibraries())
}

// Handler returns the complete middleware-wrapped HTTP handler (asset cache
// headers, GZip, panic recovery) used by both listeners.
func (s *Server) Handler() http.Handler {
	return s.withMiddleware(s.RawHandler())
}

// RawHandler returns the route mux without the middleware chain. The wire
// outer mux mounts this as its "/" fallback and applies the chain once around
// every route (its own wired routes included), so GZip/cache headers cover the
// whole surface without double-buffering the fallback (D13).
func (s *Server) RawHandler() http.Handler {
	mux := http.NewServeMux()
	s.registerMux(mux, false)
	return mux
}

// WithMiddleware applies the frozen middleware chain to an external handler
// (the wire outer mux). WebSocket upgrades pass through untouched: Starlette's
// GZipMiddleware and @app.middleware("http") only wrap http scopes, and the
// buffering recorder would otherwise break the connection hijack.
func (s *Server) WithMiddleware(next http.Handler) http.Handler {
	return s.withMiddleware(next)
}

func (s *Server) withMiddleware(next http.Handler) http.Handler {
	chain := recoverMiddleware(assetCacheMiddleware(gzipMiddleware(next), s.AssetVersion))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			next.ServeHTTP(w, r)
			return
		}
		chain.ServeHTTP(w, r)
	})
}

// RegisterRoutes registers this package's routes on an external ServeMux (the
// coordinator's wired mux) with per-route middleware so GZip/cache headers keep
// working when other workstreams register sibling routes on the same mux.
func (s *Server) RegisterRoutes(mux *http.ServeMux) {
	s.registerMux(mux, true)
}

// RegisterRoutes is the package-level entry point named by PARTITION.md.
func RegisterRoutes(mux *http.ServeMux, deps Deps) {
	New(deps).RegisterRoutes(mux)
}

var intParamRE = regexp.MustCompile(`\{([A-Za-z_][A-Za-z0-9_]*):int\}`)
var typedParamRE = regexp.MustCompile(`\{([A-Za-z_][A-Za-z0-9_]*):[^}]+\}`)

// MuxPattern converts a frozen FastAPI path to a Go 1.22 ServeMux pattern.
func MuxPattern(route Route) string {
	method := route.Method
	if method == "WEBSOCKET" {
		method = "GET"
	}
	path := strings.ReplaceAll(route.Path, "{path:path}", "{path...}")
	path = intParamRE.ReplaceAllString(path, "{$1}")
	path = typedParamRE.ReplaceAllString(path, "{$1}")
	if path == "/" {
		// Exact root route; Go 1.22 "/" is a subtree pattern that would
		// conflict with the /{path...} SPA fallback.
		path = "/{$}"
	}
	return method + " " + path
}

func (s *Server) registerMux(mux *http.ServeMux, wrapEach bool) {
	handlers := s.handlers()
	for _, route := range allRoutes {
		route := route
		handler := handlers[route.Method+" "+route.Path]
		if handler == nil {
			handler = s.stubHandler(route)
		}
		base := s.wrapRoute(route, handler)
		pattern := MuxPattern(route)
		if strings.Contains(route.Path, ":int}") {
			intParams := intParamNames(route.Path)
			inner := base
			base = func(w http.ResponseWriter, r *http.Request) {
				for _, name := range intParams {
					value := r.PathValue(name)
					if value == "" || !allDigits(value) {
						WriteHTTPError(w, ErrHTTP(http.StatusNotFound, "页面不存在"))
						return
					}
				}
				inner(w, r)
			}
		}
		var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			base(w, r)
		})
		if wrapEach {
			h = s.withMiddleware(h)
		}
		mux.Handle(pattern, h)
	}
	// Static mounts are not part of the 231 API inventory but are part of the
	// frozen web surface (inventory §11.4).
	for _, item := range []struct {
		pattern string
		handler HandlerFunc
	}{
		{"GET /assets/{rest...}", s.ServeAssets},
		{"GET /google-browser/{rest...}", s.ServeNoVnc},
	} {
		base := s.wrapRoute(Route{Method: "GET", Path: item.pattern, Auth: AuthPublic}, item.handler)
		var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { base(w, r) })
		if wrapEach {
			h = s.withMiddleware(h)
		}
		mux.Handle(item.pattern, h)
	}
}

func intParamNames(path string) []string {
	matches := intParamRE.FindAllStringSubmatch(path, -1)
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		out = append(out, m[1])
	}
	return out
}

func (s *Server) stubHandler(route Route) HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) *HTTPError {
		w.Header().Set("X-JavSP-Stub", "1")
		return ErrHTTP(http.StatusNotImplemented,
			fmt.Sprintf("该接口尚未在 Go 版本实现：%s %s（阶段A stub，由 A2/A3/A4 补齐）", route.Method, route.Path))
	}
}

func (s *Server) wrapRoute(route Route, handler HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch route.Auth {
		case AuthUser:
			if _, authErr := s.CurrentUser(r); authErr != nil {
				WriteHTTPError(w, authErr)
				return
			}
		case AuthAdmin:
			if _, authErr := s.RequireAdmin(r); authErr != nil {
				WriteHTTPError(w, authErr)
				return
			}
		case AuthOperator:
			if _, authErr := s.RequireOperator(r); authErr != nil {
				WriteHTTPError(w, authErr)
				return
			}
		case AuthInternal:
			host, _, err := net.SplitHostPort(r.RemoteAddr)
			if err != nil {
				host = r.RemoteAddr
			}
			if host != "127.0.0.1" && host != "::1" && host != "testclient" {
				WriteHTTPError(w, ErrHTTP(http.StatusForbidden, "人工验证内部接口仅供本机任务调用"))
				return
			}
		case AuthWS:
			// WebSocket handlers authenticate themselves (current_user_for +
			// origin_allowed); the route is a stub until A4 wires forwarding.
		}
		if err := handler(w, r); err != nil {
			WriteHTTPError(w, err)
		}
	}
}

// handlers returns the implemented route handlers keyed by "METHOD path".
func noErr(fn func(http.ResponseWriter, *http.Request)) HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) *HTTPError {
		fn(w, r)
		return nil
	}
}

func (s *Server) handlers() map[string]HandlerFunc {
	return map[string]HandlerFunc{
		"GET /health":                             s.HealthHandler,
		"GET /api/public-info":                    s.PublicInfoHandler,
		"GET /api/runtime":                        s.RuntimeHandler,
		"POST /api/auth/login":                    noErr(s.LoginHandler),
		"POST /api/auth/logout":                   noErr(s.LogoutHandler),
		"GET /api/auth/me":                        noErr(s.MeHandler),
		"GET /api/users":                          noErr(s.UsersListHandler),
		"POST /api/users":                         s.CreateUserHandler,
		"PUT /api/users/{username}":               s.UpdateUserHandler,
		"DELETE /api/users/{username}":            s.DeleteUserHandler,
		"GET /api/avatars/{avatar_id}":            s.AvatarImageHandler,
		"GET /login":                              s.LoginPageHandler,
		"GET /":                                   s.IndexPageHandler,
		"GET /next":                               s.NextPageHandler,
		"GET /index.html":                         s.LegacyIndexHandler,
		"GET /classic":                            s.ClassicPageHandler,
		"GET /favicon.ico":                        s.FaviconHandler,
		"GET /fnos-bridge":                        s.FnosBridgePageHandler,
		"GET /{path:path}":                        s.SpaFallbackHandler,
		"GET /api/tasks":                          s.TasksHandler,
		"GET /api/tasks/overview-groups":          s.TasksOverviewGroupsHandler,
		"GET /api/tasks/selection":                s.TaskSelectionHandler,
		"GET /api/tasks/{task_id}":                s.TaskDetailHandler,
		"GET /api/tasks/{task_id}/children":       s.TaskChildrenHandler,
		"GET /api/config":                         s.GetConfigHandler,
		"PUT /api/config":                         s.UpdateConfigHandler,
		"POST /api/presets/convert":               s.PresetConvertHandler,
		"POST /api/presets":                       s.CreatePresetHandler,
		"GET /api/library/collection/rules":       s.CollectionRulesHandler,
		"PUT /api/library/collection/rules":       s.UpdateCollectionRulesHandler,
		"POST /api/library/collection/recompute":  s.RecomputeLibraryCollectionHandler,
		"GET /api/discovery":                      s.DiscoveryHandler,
		"GET /api/discovery/sources":              s.DiscoverySourcesHandler,
		"GET /api/discovery/rankings":             s.DiscoveryRankingsHandler,
		"GET /api/discovery/rankings/first-page":  s.DiscoveryFirstPageHandler,
		"GET /api/image-search/status":            s.ImageSearchStatusHandler,
		"POST /api/image-search/query":            s.ImageSearchQueryHandler,
		"GET /api/image-search/images/{image_id}": s.ImageSearchImageHandler,
	}
}

// LibraryCacheStats exposes the overview cache counters for diagnostics.
func (s *Server) LibraryCacheStats() map[string]int { return s.lib.LibraryCacheStats() }

// ClearLibraryCaches drops the overview caches and bumps the generation.
func (s *Server) ClearLibraryCaches() { s.lib.ClearLibraryCaches() }

// ClearAvailabilityCache drops only the shared availability verdict cache so
// the next overview/overview-groups request re-checks the media tree (M-4).
func (s *Server) ClearAvailabilityCache() { s.lib.ClearAvailabilityCache() }

// HealthHandler implements GET /health.
func (s *Server) HealthHandler(w http.ResponseWriter, r *http.Request) *HTTPError {
	WriteJSON(w, http.StatusOK, NewOrderedMap().Set("status", "ok").Set("version", s.version()))
	return nil
}

// PublicInfoHandler implements GET /api/public-info.
func (s *Server) PublicInfoHandler(w http.ResponseWriter, r *http.Request) *HTTPError {
	WriteJSON(w, http.StatusOK, NewOrderedMap().Set("name", "JavSP WEB").Set("version", s.displayVersion()))
	return nil
}

// RuntimeHandler implements GET /api/runtime.
func (s *Server) RuntimeHandler(w http.ResponseWriter, r *http.Request) *HTTPError {
	if _, authErr := s.CurrentUser(r); authErr != nil {
		return authErr
	}
	docker := s.isDocker()
	deployment := s.Deps.Deployment
	if deployment == "" {
		if docker {
			deployment = "docker"
		} else {
			// Python: "docker" if IS_DOCKER else ("exe" if IS_FROZEN else
			// "python"). The Go binary is always a compiled executable, so it
			// maps to Python's frozen-app label "exe"; only running the Python
			// sources directly reports "python". Frontend reads `docker` only.
			deployment = "exe"
		}
	}
	aiEnabled := false
	if s.Deps.AIEnabled != nil {
		aiEnabled = s.Deps.AIEnabled()
	}
	payload := NewOrderedMap().
		Set("deployment", deployment).
		Set("docker", docker).
		Set("version", s.displayVersion()).
		Set("app_version", appVersion(s.displayVersion(), s.version())).
		Set("timezone", TimezoneName()).
		Set("ai_enabled", aiEnabled)
	WriteJSON(w, http.StatusOK, payload)
	return nil
}

// userBody is the pydantic UserBody shape used by POST/PUT /api/users.
type userBody struct {
	Username        string  `json:"username"`
	Password        *string `json:"password"`
	PasswordConfirm *string `json:"password_confirm"`
	Role            string  `json:"role"`
	OldUsername     *string `json:"old_username"`
	// Presence tracking mirrors pydantic defaults: role defaults to operator.
}

func decodeUserBody(r *http.Request) (*userBody, *HTTPError) {
	var body userBody
	if err := decodeJSONBody(r, &body); err != nil {
		return nil, ErrHTTP(http.StatusUnprocessableEntity, "请求内容格式无效")
	}
	if body.Username == "" || len(body.Username) > 64 {
		return nil, ErrHTTP(http.StatusUnprocessableEntity, "用户名长度必须为 1-64 个字符")
	}
	if body.Role == "" {
		body.Role = "operator"
	}
	if body.Password != nil && len(*body.Password) > 256 {
		return nil, ErrHTTP(http.StatusUnprocessableEntity, "密码长度不能超过 256 个字符")
	}
	return &body, nil
}

// validatePasswordChange mirrors server._validate_password_change.
func validatePasswordChange(body *userBody, required bool) *HTTPError {
	password := ""
	if body.Password != nil {
		password = *body.Password
	}
	confirm := ""
	if body.PasswordConfirm != nil {
		confirm = *body.PasswordConfirm
	}
	if required && password == "" {
		return ErrHTTP(http.StatusBadRequest, "新用户必须设置密码")
	}
	if password != "" && password != confirm {
		return ErrHTTP(http.StatusBadRequest, "两次输入的新密码不一致")
	}
	return nil
}

// CreateUserHandler implements POST /api/users.
func (s *Server) CreateUserHandler(w http.ResponseWriter, r *http.Request) *HTTPError {
	if _, authErr := s.RequireAdmin(r); authErr != nil {
		return authErr
	}
	body, bodyErr := decodeUserBody(r)
	if bodyErr != nil {
		return bodyErr
	}
	if _, exists := s.Users.FindUser(body.Username); exists {
		return ErrHTTP(http.StatusConflict, "用户名已存在")
	}
	if err := validatePasswordChange(body, true); err != nil {
		return err
	}
	password := ""
	if body.Password != nil {
		password = *body.Password
	}
	if _, err := s.Users.UpsertUser(body.Username, password, body.Role); err != nil {
		return ErrHTTP(http.StatusConflict, err.Error())
	}
	WriteJSON(w, http.StatusOK, NewOrderedMap().Set("ok", true))
	return nil
}

// UpdateUserHandler implements PUT /api/users/{username}.
func (s *Server) UpdateUserHandler(w http.ResponseWriter, r *http.Request) *HTTPError {
	if _, authErr := s.RequireAdmin(r); authErr != nil {
		return authErr
	}
	username := r.PathValue("username")
	if _, exists := s.Users.FindUser(username); !exists {
		return ErrHTTP(http.StatusNotFound, "用户不存在")
	}
	body, bodyErr := decodeUserBody(r)
	if bodyErr != nil {
		return bodyErr
	}
	if err := validatePasswordChange(body, false); err != nil {
		return err
	}
	if body.Username != username {
		if _, exists := s.Users.FindUser(body.Username); exists {
			return ErrHTTP(http.StatusConflict, "用户名已存在")
		}
	}
	password := ""
	if body.Password != nil {
		password = *body.Password
	}
	if renamer, ok := s.Users.(interface {
		RenameUser(oldUsername, username, password, role string) (*User, error)
	}); ok && body.Username != username {
		if _, err := renamer.RenameUser(username, body.Username, password, body.Role); err != nil {
			return ErrHTTP(http.StatusConflict, err.Error())
		}
	} else {
		// Generic UserStore has no rename; update the existing account in place.
		if body.Username != username {
			return ErrHTTP(http.StatusNotImplemented, "当前用户存储不支持重命名")
		}
		if _, err := s.Users.UpsertUser(body.Username, password, body.Role); err != nil {
			return ErrHTTP(http.StatusConflict, err.Error())
		}
	}
	WriteJSON(w, http.StatusOK, NewOrderedMap().Set("ok", true))
	return nil
}

// DeleteUserHandler implements DELETE /api/users/{username}.
func (s *Server) DeleteUserHandler(w http.ResponseWriter, r *http.Request) *HTTPError {
	current, authErr := s.RequireAdmin(r)
	if authErr != nil {
		return authErr
	}
	username := r.PathValue("username")
	if username == current.Username {
		return ErrHTTP(http.StatusBadRequest, "不能删除当前登录账号")
	}
	if !s.Users.DeleteUser(username) {
		return ErrHTTP(http.StatusBadRequest, "至少保留一个用户")
	}
	WriteJSON(w, http.StatusOK, NewOrderedMap().Set("ok", true))
	return nil
}

// jsonBody decodes an arbitrary JSON object body as an OrderedMap (payloads
// such as extension drafts or manual metadata keep key order for parity).
func jsonBody(r *http.Request) (*OrderedMap, error) {
	data, err := readRequestBody(r, 32<<20)
	if err != nil {
		return nil, err
	}
	v, err := ParseJSON(data)
	if err != nil {
		return nil, err
	}
	obj, ok := v.(*OrderedMap)
	if !ok {
		return nil, fmt.Errorf("body is not a JSON object")
	}
	return obj, nil
}

// jsonNumberInt reads an integer field that may arrive as a JSON number.
func jsonNumberInt(v any) (int, bool) {
	switch t := v.(type) {
	case jsonNumber:
		n, err := strconv.Atoi(string(t))
		return n, err == nil
	case int:
		return t, true
	case int64:
		return int(t), true
	case float64:
		return int(t), t == float64(int(t))
	default:
		return 0, false
	}
}
