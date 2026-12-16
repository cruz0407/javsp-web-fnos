package crawlerconfig

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"

	"javsp-go/internal/sidecar"
	"javsp-go/internal/tasks"
)

// GuardFunc wraps a handler with the frozen route auth level (wire's guard
// looks the method+path up in httpsrv.Routes()). The coordinator supplies it.
type GuardFunc func(method, path string, next http.Handler) http.Handler

// Deps are the collaborators of the crawler configuration surface. Only the
// directory/guard fields are required; the rest degrade exactly like the
// Python code without that subsystem.
type Deps struct {
	DataDir   string
	VendorDir string
	// Guard applies the frozen auth level for the given method+path. When nil
	// every route answers 503 so an unwired app can never expose crawler files
	// without authentication.
	Guard GuardFunc
	// Data is the shared A2 single-writer store (default: NewDataStore(DataDir)).
	Data *tasks.DataStore
	// Store overrides the crawler-settings store (tests).
	Store *Store
	// ResetBreaker resets one source's circuit breaker after a version switch
	// (sidecar.HealthService.ResetSource). Optional.
	ResetBreaker func(name string)

	// Single-source test (POST /api/crawler-config/test) collaborators.
	PythonPath  string
	Scopes      *sidecar.ScopeManager
	CookieStore *sidecar.CookieCloudStore
	CookieSync  *sidecar.CookieCloudSync
	TaskStore   *tasks.TaskStore
	// TestRunner replaces the Python subprocess runner (tests/integration).
	TestRunner func(ctx context.Context, req CrawlerTestRequest, config map[string]any) (CrawlerTestResult, error)
}

// Service owns the crawler configuration handlers.
type Service struct {
	Deps
	store *Store
}

// New builds the crawler configuration service.
func New(deps Deps) *Service {
	service := &Service{Deps: deps}
	if deps.Store != nil {
		service.store = deps.Store
	} else {
		service.store = NewStore(deps.DataDir, deps.Data)
	}
	return service
}

// context loads the decision context (built-ins, custom files, disabled set,
// same-name decisions) and runs ensure_same_name_decisions.
func (s *Service) context() Context {
	return s.store.LoadContext(s.VendorDir, s.ResetBreaker)
}

// RegisterRoutes mounts every crawler configuration route on mux with the
// frozen auth levels applied through Deps.Guard.
func (s *Service) RegisterRoutes(mux *http.ServeMux) {
	guard := s.Guard
	if guard == nil {
		guard = unwiredGuard
	}
	register := func(method, path string, handler http.Handler) {
		mux.Handle(method+" "+path, guard(method, path, handler))
	}
	register("GET", "/api/crawler-config", http.HandlerFunc(s.crawlerConfigHandler))
	register("GET", "/api/crawlers", http.HandlerFunc(s.crawlerConfigHandler))
	register("GET", "/api/crawler-config/names", http.HandlerFunc(s.crawlerConfigHandler))
	register("GET", "/api/copy-crawlers", http.HandlerFunc(s.copyCrawlersHandler))
	register("GET", "/api/crawler-config/{name}", http.HandlerFunc(s.crawlerSourceHandler))
	register("PUT", "/api/crawler-config/{name}/version", http.HandlerFunc(s.switchCrawlerVersionHandler))
	register("PUT", "/api/crawler-config/custom", http.HandlerFunc(s.saveCustomCrawlerHandler))
	register("DELETE", "/api/crawler-config/custom/{name}", http.HandlerFunc(s.deleteCustomCrawlerHandler))
	register("DELETE", "/api/crawler-config/built-in/{name}", http.HandlerFunc(s.disableBuiltInCrawlerHandler))
	register("POST", "/api/crawler-config/built-in/{name}/restore", http.HandlerFunc(s.restoreBuiltInCrawlerHandler))
	register("POST", "/api/crawler-config/test", http.HandlerFunc(s.testCrawlerHandler))
}

// RegisterRoutes is the package-level entry point named by PARTITION.md.
func RegisterRoutes(mux *http.ServeMux, deps Deps) {
	New(deps).RegisterRoutes(mux)
}

// unwiredGuard denies every request: an app that did not wire the auth guard
// must never serve crawler sources (they contain user code and fingerprints).
func unwiredGuard(method, path string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeDetail(w, http.StatusServiceUnavailable, "爬虫管理路由尚未完成鉴权装配")
	})
}

// compileProblem checks Python syntax like server.save_custom_crawler's
// compile(): exact CPython message + line when an interpreter is configured,
// otherwise the mini-lexer subset.
func (s *Service) compileProblem(name, source string) (message string, line int, bad bool) {
	if strings.TrimSpace(s.PythonPath) != "" {
		if msg, at, ok := pythonCompileError(s.PythonPath, name, source); ok {
			return msg, at, true
		} else if msg == "" {
			return "", 0, false
		}
	}
	message, line = pythonSyntaxProblem(source)
	if message == "" {
		return "", 0, false
	}
	return message, line, true
}

var pythonSyntaxErrRE = regexp.MustCompile(`SyntaxError: (.+?) \(([^()]*), line (\d+)\)`)

// pythonCompileError runs CPython compile() in the configured interpreter and
// extracts the SyntaxError message/line. A nil message with ok=false means the
// interpreter could not be used and the caller falls back to the mini-lexer.
func pythonCompileError(pythonPath, name, source string) (message string, line int, bad bool) {
	cmd := exec.Command(pythonPath, "-c",
		"import sys; compile(sys.stdin.read(), sys.argv[1], 'exec')", name+".py")
	cmd.Stdin = strings.NewReader(source)
	output, err := cmd.CombinedOutput()
	if err == nil {
		return "", 0, false
	}
	match := pythonSyntaxErrRE.FindStringSubmatch(string(output))
	if match == nil {
		// IndentationError and other compile errors keep their own label.
		other := regexp.MustCompile(`(SyntaxError|IndentationError|TabError): (.+?) \(([^()]*), line (\d+)\)`).FindStringSubmatch(string(output))
		if other == nil {
			return "", 0, false
		}
		lineNumber, convErr := strconv.Atoi(other[4])
		if convErr != nil {
			lineNumber = 1
		}
		return other[2], lineNumber, true
	}
	lineNumber, convErr := strconv.Atoi(match[3])
	if convErr != nil {
		lineNumber = 1
	}
	return match[1], lineNumber, true
}

// loadTestPreset loads a preset snapshot for the single-source test. It
// mirrors storage.get_preset's exact-id lookup (missing -> exists=false), then
// tasks.LoadPresetConfigData builds the merged + crawler-filtered config.
func (s *Service) loadTestPreset(presetID string) (*tasks.PresetSnapshot, bool, error) {
	if strings.TrimSpace(presetID) == "" {
		presetID = "default"
	}
	store := s.cfgData()
	raw, err := store.ReadJSON(tasks.FilePresets)
	if err != nil && os.IsNotExist(err) {
		// storage.get_preset calls ensure_seed_data first: seed data/config.yml
		// + data/presets.json from vendor defaults, then look the id up.
		if _, seedErr := tasks.LoadPresetConfigData(s.DataDir, s.VendorDir, "default"); seedErr != nil {
			return nil, false, seedErr
		}
		raw, err = store.ReadJSON(tasks.FilePresets)
	}
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	list, _ := raw.([]any)
	found := false
	for _, entry := range list {
		item, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		if id, _ := item["id"].(string); id == presetID {
			found = true
			break
		}
	}
	if !found {
		return nil, false, nil
	}
	snapshot, err := tasks.LoadPresetConfigData(s.DataDir, s.VendorDir, presetID)
	if err != nil {
		return nil, false, err
	}
	return snapshot, true, nil
}

func (s *Service) cfgData() *tasks.DataStore {
	if s.Deps.Data != nil {
		return s.Deps.Data
	}
	return tasks.NewDataStore(s.DataDir)
}

func (s *Service) crawlerTestEnv() CrawlerTestEnv {
	return CrawlerTestEnv{
		PythonPath: s.PythonPath, VendorDir: s.VendorDir, DataDir: s.DataDir,
		Scopes: s.Scopes, CookieStore: s.CookieStore, CookieSync: s.CookieSync,
		TaskStore: s.TaskStore, Store: s.store,
	}
}
