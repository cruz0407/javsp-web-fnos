package verif

import (
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/discovery"
	"javsp-go/internal/httpsrv"
	"javsp-go/internal/sidecar"
	"javsp-go/internal/tasks"
)

// data/ file names owned by this package.
const (
	fileJavRankingSchedule = "javranking-schedule.json"
	fileJavRankingMonths   = "javranking-months.json"
)

// maxBodyBytes matches the frozen JSON request reader limit (32 MiB).
const maxBodyBytes = 32 << 20

// GuardFunc wraps a handler with the frozen route auth level (wire's guard
// looks the method+path up in httpsrv.Routes()). The coordinator supplies it.
type GuardFunc func(method, path string, next http.Handler) http.Handler

// Deps are the collaborators of the verification center, javranking schedule
// and retired Sakura surface. Only DataDir + Guard are required; optional
// pieces degrade like the Python code without that subsystem.
type Deps struct {
	DataDir string
	// Guard applies the frozen auth level for the given method+path. When nil
	// every route answers 503 so an unwired app never opens the verification
	// browser or writes schedules without authentication.
	Guard GuardFunc
	// Data is the shared A2 single-writer store (default: NewDataStore(DataDir)).
	Data *tasks.DataStore

	// Manual browser session owner (A4 sidecar). Backend may be nil when the
	// Python bridge is not configured: verification starts then fail with the
	// frozen Chinese message instead of pretending a browser exists.
	Scopes  *sidecar.ScopeManager
	Backend sidecar.BrowserBackend
	// CookieCloud snapshot used to pair cf_clearance/__cf_bm with login
	// cookies for the browser session.
	CookieStore *sidecar.CookieCloudStore
	CookieSync  *sidecar.CookieCloudSync
	Cookies     discovery.CookieCloudProvider

	// Rankings is the A4 ranking cache (also the verification importer).
	Rankings *discovery.RankingCache
	// Registry overrides the built registry (tests).
	Registry *discovery.VerificationRegistry

	// JavRanking chart refresh hook. Default: Rankings.Get(source, period, true).
	RefreshChart func(source, period string) (map[string]any, error)
	// MonthlyIndexFetch fetches https://javranking.cc/zh-hans/rankings/index.md
	// for the DMM monthly board list (nil keeps the monthly board disabled).
	MonthlyIndexFetch func(url string) (string, error)
	// JavRanking overrides the built sync (tests).
	JavRanking *JavRankingSync
	// Now/Clock override the javranking clock (tests).
	Now   func() time.Time
	Clock func() float64
}

// Service owns the verification center, javranking schedule and Sakura routes.
type Service struct {
	Deps
	Registry   *discovery.VerificationRegistry
	Adapter    *BrowserAdapter
	JavRanking *JavRankingSync
	Monthly    *MonthlyCatalog
	DataStore  *tasks.DataStore
}

// New builds the service: browser adapter over the A4 scope manager, the
// verification registry (with the ranking cache as importer) and the javranking
// sync state.
func New(deps Deps) *Service {
	service := &Service{Deps: deps}
	service.DataStore = deps.Data
	if service.DataStore == nil {
		service.DataStore = tasks.NewDataStore(deps.DataDir)
	}
	cookies := deps.Cookies
	if cookies == nil && deps.CookieStore != nil && deps.CookieSync != nil {
		cookies = &CookieProvider{Store: deps.CookieStore, Sync: deps.CookieSync}
	}
	service.Adapter = NewBrowserAdapter(deps.Scopes, deps.Backend, cookies)
	registry := deps.Registry
	if registry == nil {
		registry = discovery.NewVerificationRegistry(service.Adapter)
	}
	if registry.Importer == nil && deps.Rankings != nil {
		registry.Importer = deps.Rankings
	}
	service.Registry = registry

	refresh := deps.RefreshChart
	if refresh == nil && deps.Rankings != nil {
		rankings := deps.Rankings
		refresh = func(source, period string) (map[string]any, error) {
			resolved := period
			return rankings.Get(source, &resolved, true)
		}
	}
	clock := deps.Clock
	if clock == nil {
		clock = defaultClock
	}
	monthlyPath := ""
	if deps.DataDir != "" {
		monthlyPath = filepath.Join(deps.DataDir, fileJavRankingMonths)
	}
	if deps.MonthlyIndexFetch != nil {
		service.Monthly = NewMonthlyCatalog(monthlyPath, deps.MonthlyIndexFetch, clock, service.DataStore)
	}
	schedulePath := ""
	if deps.DataDir != "" {
		schedulePath = filepath.Join(deps.DataDir, fileJavRankingSchedule)
	}
	sync := deps.JavRanking
	if sync == nil {
		sync = NewJavRankingSync(schedulePath, refresh, service.Monthly, service.DataStore)
		if deps.Now != nil {
			sync.Clock = deps.Now
		}
	}
	service.JavRanking = sync
	return service
}

// RegisterRoutes mounts the verification center, javranking schedule/refresh
// and retired Sakura routes with the frozen auth levels applied through
// Deps.Guard.
func (s *Service) RegisterRoutes(mux *http.ServeMux) {
	guard := s.Guard
	if guard == nil {
		guard = unwiredGuard
	}
	register := func(method, path string, handler http.Handler) {
		mux.Handle(method+" "+path, guard(method, path, handler))
	}
	// Verification center (admin only, like discovery_api's require_admin).
	register("POST", "/api/discovery/rankings/verification", http.HandlerFunc(s.startVerificationHandler))
	register("GET", "/api/discovery/rankings/verification/{verification_id}", http.HandlerFunc(s.verificationStatusHandler))
	register("DELETE", "/api/discovery/rankings/verification/{verification_id}", http.HandlerFunc(s.cancelVerificationHandler))

	// javranking schedule/refresh.
	register("GET", "/api/discovery/javranking/schedule", http.HandlerFunc(s.javRankingScheduleHandler))
	register("PUT", "/api/discovery/javranking/schedule", http.HandlerFunc(s.javRankingScheduleHandler))
	register("POST", "/api/discovery/javranking/refresh", http.HandlerFunc(s.javRankingRefreshHandler))

	// Sakura plugin host/market: retired (410 已下线), routes kept for auth.
	register("GET", "/api/sakura/market", http.HandlerFunc(s.sakuraOfflineHandler))
	register("POST", "/api/sakura/market/install/preflight", http.HandlerFunc(s.sakuraOfflineHandler))
	register("GET", "/api/sakura/plugins", http.HandlerFunc(s.sakuraOfflineHandler))
	register("POST", "/api/sakura/plugins/install/confirm", http.HandlerFunc(s.sakuraOfflineHandler))
	register("POST", "/api/sakura/plugins/install/preflight", http.HandlerFunc(s.sakuraOfflineHandler))
	register("GET", "/api/sakura/plugins/{plugin_id}", http.HandlerFunc(s.sakuraOfflineHandler))
	register("PUT", "/api/sakura/plugins/{plugin_id}", http.HandlerFunc(s.sakuraOfflineHandler))
}

// RegisterRoutes is the package-level entry point named by PARTITION.md.
func RegisterRoutes(mux *http.ServeMux, deps Deps) {
	New(deps).RegisterRoutes(mux)
}

// unwiredGuard denies every request: an app that did not wire the auth guard
// must never open the manual browser or expose verification state.
func unwiredGuard(method, path string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeDetail(w, http.StatusServiceUnavailable, "验证中心路由尚未完成鉴权装配")
	})
}

// javRankingScheduleHandler mirrors javranking_schedule (GET) and
// save_javranking_schedule (PUT).
func (s *Service) javRankingScheduleHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, s.JavRanking.Settings())
		return
	}
	body, err := decodeBodyMap(r)
	if err != nil {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	enabled, hasEnabled := boolValue(body["enabled"])
	if !hasEnabled {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	cron := JavRankingDefaultCron
	if raw, present := body["cron"]; present && raw != nil {
		text, isString := raw.(string)
		if !isString || utf8.RuneCountInString(text) > 120 {
			writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
			return
		}
		cron = text
	}
	settings, err := s.JavRanking.Configure(enabled, cron)
	if err != nil {
		writeDetail(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, settings)
}

// boolValue accepts JSON booleans and the pydantic lax forms (0/1/"true"...).
func boolValue(value any) (bool, bool) {
	switch v := value.(type) {
	case bool:
		return v, true
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "true", "1", "yes", "on":
			return true, true
		case "false", "0", "no", "off", "":
			return false, true
		}
	case int:
		return v != 0, true
	case float64:
		return v != 0, true
	case pyjson.Number:
		return strings.TrimSpace(string(v)) != "0", true
	}
	return false, false
}

// javRankingRefreshHandler mirrors refresh_javranking: 202 with
// {"refreshing": true, "started": bool}.
func (s *Service) javRankingRefreshHandler(w http.ResponseWriter, r *http.Request) {
	started := s.JavRanking.RefreshAll()
	payload := pyjson.NewOrderedMap().Set("refreshing", true).Set("started", started)
	writeJSON(w, http.StatusAccepted, payload)
}

// writeJSON serialises with the Python-compatible encoder.
func writeJSON(w http.ResponseWriter, status int, payload any) {
	httpsrv.WriteJSON(w, status, payload)
}

// writeDetail writes FastAPI's {"detail": "..."} error shape.
func writeDetail(w http.ResponseWriter, status int, detail string) {
	httpsrv.WriteHTTPError(w, httpsrv.ErrHTTP(status, detail))
}

// decodeBodyMap reads a JSON object body into a Go map (numbers stay literal).
func decodeBodyMap(r *http.Request) (map[string]any, error) {
	data, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBodyBytes {
		return nil, errors.New("body too large")
	}
	value, err := pyjson.ParseJSON(data)
	if err != nil {
		return nil, err
	}
	obj, ok := value.(*pyjson.OrderedMap)
	if !ok {
		return nil, errors.New("body is not a JSON object")
	}
	out := map[string]any{}
	for _, key := range obj.Keys() {
		item, _ := obj.Get(key)
		out[key] = orderedValue(item)
	}
	return out, nil
}

func orderedValue(value any) any {
	switch item := value.(type) {
	case *pyjson.OrderedMap:
		out := map[string]any{}
		for _, key := range item.Keys() {
			nested, _ := item.Get(key)
			out[key] = orderedValue(nested)
		}
		return out
	case []any:
		out := make([]any, len(item))
		for i, entry := range item {
			out[i] = orderedValue(entry)
		}
		return out
	case pyjson.Number:
		return string(item)
	default:
		return value
	}
}
