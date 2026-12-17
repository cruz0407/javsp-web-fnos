package javranking

import (
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/discovery"
	"javsp-go/internal/httpsrv"
)

// data/ file names owned by this package (same files discovery_api uses).
const (
	fileAwarded  = "javranking-awarded.json"
	fileMonths   = "javranking-months.json"
	fileSchedule = "javranking-schedule.json"
)

// maxBodyBytes matches the frozen JSON request reader limit (32 MiB).
const maxBodyBytes = 32 << 20

// GuardFunc wraps a handler with the frozen route auth level (wire's guard
// looks the method+path up in httpsrv.Routes()). The coordinator supplies it.
type GuardFunc func(method, path string, next http.Handler) http.Handler

// Deps are the collaborators of the javranking boards, monthly catalog,
// schedule and the retired Sakura plugin diagnostics route. Only Guard is
// required to mount routes; Rankings is required for the provider to serve
// /api/discovery/rankings?source=javranking_* reads.
type Deps struct {
	DataDir string
	// Guard applies the frozen auth level for the given method+path. When nil
	// every route answers 503 so an unwired app never writes schedules.
	Guard GuardFunc
	// Rankings is the A4 ranking cache. When non-nil New registers the
	// javranking provider on it through discovery.RankingCache.
	// RegisterProvider so javranking_* sources join Sources()/Get()/ChartURL().
	Rankings *discovery.RankingCache

	// Optional fetcher overrides (tests / custom transport). Defaults mirror
	// javranking.py: FetchMarkdown/FetchHTML over https://javranking.cc, and
	// MonthsFetch falls back to the markdown fetcher like discovery_api.
	FetchMarkdown func(url string) (string, error)
	FetchHTML     func(url string) (string, error)
	MonthsFetch   func(url string) (string, error)

	// Optional file path overrides; defaults live under DataDir.
	AwardedCachePath string
	MonthsPath       string
	SchedulePath     string

	// Optional overrides (tests / wiring).
	Now      func() time.Time
	Clock    func() float64
	Sleep    func(time.Duration)
	Provider *Provider
	Monthly  *MonthlyCatalog
	Sync     *JavRankingSync
}

// Service owns the javranking provider, monthly catalog, sync state and the
// retired plugin diagnostics route.
type Service struct {
	Deps
	Provider *Provider
	Monthly  *MonthlyCatalog
	Sync     *JavRankingSync

	attachMu sync.Mutex
	attached *discovery.RankingCache
}

// New builds the service: provider (registered on deps.Rankings when given),
// monthly catalog and javranking sync state.
func New(deps Deps) *Service {
	service := &Service{Deps: deps}
	fetchMD := deps.FetchMarkdown
	if fetchMD == nil {
		fetchMD = FetchMarkdown
	}
	fetchHTML := deps.FetchHTML
	if fetchHTML == nil {
		fetchHTML = FetchHTML
	}
	monthsFetch := deps.MonthsFetch
	if monthsFetch == nil {
		monthsFetch = fetchMD
	}
	pathOr := func(explicit, name string) string {
		if explicit != "" {
			return explicit
		}
		if deps.DataDir == "" {
			return ""
		}
		return filepath.Join(deps.DataDir, name)
	}
	provider := deps.Provider
	if provider == nil {
		provider = NewProvider(ProviderConfig{
			CachePath:   pathOr(deps.AwardedCachePath, fileAwarded),
			FetchMD:     fetchMD,
			FetchDetail: fetchHTML,
			FetchPage:   fetchHTML,
			MonthsPath:  pathOr(deps.MonthsPath, fileMonths),
			MonthsFetch: monthsFetch,
			Clock:       deps.Clock,
			Sleep:       deps.Sleep,
		})
	}
	if deps.Monthly != nil {
		provider.Catalog = deps.Monthly
	}
	service.Provider = provider
	service.Monthly = provider.Catalog
	sync := deps.Sync
	if sync == nil {
		sync = NewJavRankingSync(pathOr(deps.SchedulePath, fileSchedule), deps.Rankings, deps.Clock, service.Monthly)
		if deps.Now != nil {
			sync.Now = deps.Now
		}
	} else if sync.Now == nil && deps.Now != nil {
		sync.Now = deps.Now
	}
	service.Sync = sync
	if deps.Rankings != nil {
		service.AttachRankings(deps.Rankings)
	}
	return service
}

// AttachRankings registers the provider on the A4 ranking cache through the
// exported RegisterProvider seam. Registering the same cache twice is a no-op.
func (s *Service) AttachRankings(cache *discovery.RankingCache) {
	if cache == nil || s.Provider == nil {
		return
	}
	s.attachMu.Lock()
	defer s.attachMu.Unlock()
	if s.attached == cache {
		return
	}
	s.attached = cache
	cache.RegisterProvider(s.Provider)
}

// RegisterRoutes mounts the javranking schedule/refresh routes and the
// retired GET /api/discovery/plugins route with the frozen auth levels
// applied through Deps.Guard.
//
// Wiring note: verif already mounts the three /api/discovery/javranking/*
// routes. registerPattern lets an existing identical pattern win instead of
// panicking, so calling this after verif.RegisterRoutes is safe (the provider
// is attached either way and /api/discovery/plugins joins the mux); call
// RegisterRetiredRoutes for an explicit provider-only mount.
func (s *Service) RegisterRoutes(mux *http.ServeMux) {
	s.RegisterRankingRoutes(mux)
	s.RegisterRetiredRoutes(mux)
}

// registerPattern mounts one method+path pattern. When an identical pattern is
// already registered (verif's javranking routes during wiring), Go's ServeMux
// panics before mutating its routing tree; the panic is recovered and the
// existing handler keeps ownership. Other panics (nil handler, bad pattern)
// are not possible with the constant patterns used here.
func registerPattern(mux *http.ServeMux, pattern string, handler http.Handler) (mounted bool) {
	defer func() {
		if recover() != nil {
			mounted = false
		}
	}()
	mux.Handle(pattern, handler)
	return true
}

// RegisterRankingRoutes mounts GET/PUT /api/discovery/javranking/schedule and
// POST /api/discovery/javranking/refresh (an already-registered pattern wins).
func (s *Service) RegisterRankingRoutes(mux *http.ServeMux) {
	guard := s.guardOrUnwired()
	registerPattern(mux, "GET /api/discovery/javranking/schedule", guard("GET", "/api/discovery/javranking/schedule", http.HandlerFunc(s.scheduleHandler)))
	registerPattern(mux, "PUT /api/discovery/javranking/schedule", guard("PUT", "/api/discovery/javranking/schedule", http.HandlerFunc(s.scheduleHandler)))
	registerPattern(mux, "POST /api/discovery/javranking/refresh", guard("POST", "/api/discovery/javranking/refresh", http.HandlerFunc(s.refreshHandler)))
}

// RegisterRetiredRoutes mounts the retired Sakura plugin diagnostics route
// (GET /api/discovery/plugins -> 410 Gone, same detail and header as the
// /api/sakura/* retirement in verif).
func (s *Service) RegisterRetiredRoutes(mux *http.ServeMux) {
	guard := s.guardOrUnwired()
	registerPattern(mux, "GET /api/discovery/plugins", guard("GET", "/api/discovery/plugins", http.HandlerFunc(retiredPluginsHandler)))
}

// RegisterRoutes is the package-level entry point named by PARTITION.md: it
// builds the service (registering the provider on deps.Rankings) and mounts
// every route in this package's scope.
func RegisterRoutes(mux *http.ServeMux, deps Deps) *Service {
	service := New(deps)
	service.RegisterRoutes(mux)
	return service
}

// RegisterRetiredRoutes mounts only the retired plugin diagnostics route with
// the supplied guard (minimal wiring alongside verif's javranking routes).
func RegisterRetiredRoutes(mux *http.ServeMux, guard GuardFunc) {
	if guard == nil {
		guard = unwiredGuard
	}
	registerPattern(mux, "GET /api/discovery/plugins", guard("GET", "/api/discovery/plugins", http.HandlerFunc(retiredPluginsHandler)))
}

func (s *Service) guardOrUnwired() GuardFunc {
	if s.Guard != nil {
		return s.Guard
	}
	return unwiredGuard
}

// unwiredGuard denies every request: an app that did not wire the auth guard
// must never write schedule state.
func unwiredGuard(method, path string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeDetail(w, http.StatusServiceUnavailable, "JavRanking 路由尚未完成鉴权装配")
	})
}

// retiredPluginsHandler answers GET /api/discovery/plugins: the Sakura plugin
// diagnostics host is retired, so it answers 410 Gone just like /api/sakura/*.
func retiredPluginsHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-JavSP-Retired", "sakura")
	writeDetail(w, http.StatusGone, RetiredDetail)
}

// scheduleHandler mirrors javranking_schedule (GET) and
// save_javranking_schedule (PUT).
func (s *Service) scheduleHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, s.Sync.Settings())
		return
	}
	body, err := decodeBodyMap(r)
	if err != nil {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	rawEnabled, present := body["enabled"]
	if !present {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	enabled, ok := lenientBool(rawEnabled)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	cron := DefaultCron
	if rawCron, present := body["cron"]; present {
		text, isString := rawCron.(string)
		if !isString || utf8.RuneCountInString(text) > 120 {
			writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
			return
		}
		cron = text
	}
	settings, err := s.Sync.Configure(enabled, cron)
	if err != nil {
		writeDetail(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, settings)
}

// refreshHandler mirrors refresh_javranking: 202 with
// {"refreshing": true, "started": bool}.
func (s *Service) refreshHandler(w http.ResponseWriter, r *http.Request) {
	started := s.Sync.RefreshAll()
	payload := pyjson.NewOrderedMap().Set("refreshing", true).Set("started", started)
	writeJSON(w, http.StatusAccepted, payload)
}

// lenientBool accepts JSON booleans and the pydantic lax forms (0/1 and the
// true/false strings); anything else is a 422 validation failure.
func lenientBool(value any) (bool, bool) {
	switch v := value.(type) {
	case bool:
		return v, true
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "1", "true", "t", "yes", "y", "on":
			return true, true
		case "0", "false", "f", "no", "n", "off":
			return false, true
		}
	case int:
		if v == 0 || v == 1 {
			return v == 1, true
		}
	case float64:
		if v == 0 || v == 1 {
			return v == 1, true
		}
	case pyjson.Number:
		text := strings.TrimSpace(string(v))
		if text == "0" || text == "0.0" {
			return false, true
		}
		if text == "1" || text == "1.0" {
			return true, true
		}
	}
	return false, false
}

// writeJSON serialises with the Python-compatible encoder.
func writeJSON(w http.ResponseWriter, status int, payload any) {
	httpsrv.WriteJSON(w, status, payload)
}

// writeDetail writes FastAPI's {"detail": "..."} error shape.
func writeDetail(w http.ResponseWriter, status int, detail string) {
	httpsrv.WriteHTTPError(w, httpsrv.ErrHTTP(status, detail))
}

// decodeBodyMap reads a JSON object body into a Go map (numbers stay pyjson
// literals so type validation can reject them where pydantic would).
func decodeBodyMap(r *http.Request) (map[string]any, error) {
	data, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBodyBytes {
		return nil, errBodyTooLarge
	}
	value, err := pyjson.ParseJSON(data)
	if err != nil {
		return nil, err
	}
	obj, ok := value.(*pyjson.OrderedMap)
	if !ok {
		return nil, errBodyNotObject
	}
	out := map[string]any{}
	for _, key := range obj.Keys() {
		item, _ := obj.Get(key)
		out[key] = orderedValue(item)
	}
	return out, nil
}

var (
	errBodyTooLarge  = bodyError("body too large")
	errBodyNotObject = bodyError("body is not a JSON object")
)

type bodyError string

func (e bodyError) Error() string { return string(e) }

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
		return item
	default:
		return value
	}
}
