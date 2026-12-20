// Package taskscan ports the javsp_web slice that stayed 501 stubs after A5
// (item 189 phase B1):
//
//   - task_scans.submit_scan / run_scan and tasks.create_gap_plan / run_gap_plan
//     (POST /api/tasks, POST /api/tasks/plan)
//   - task_actions.retry_batch (POST /api/tasks/retry-batch)
//   - auto-scrape schedules CRUD + manual run + run delete and the real
//     auto-scrape scheduler tick (tasks created through A2 PrepareTasks)
//   - GET /api/download-auto-scrape-runs
//   - POST /api/scrape-status (scrape_status.inspect aggregation)
//   - updater.py / app_update.py (GET /api/update, POST check/apply,
//     PUT settings) plus the 60s updater tick
//
// The package only imports the exported A1/A2 surfaces (httpsrv response
// helpers, tasks store/prepare/inspector/scheduler) and never edits them. The
// coordinator mounts it with RegisterRoutes(mux, deps); the frozen-route auth
// level is applied through Deps.Guard (wire.App.guard).
package taskscan

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"javsp-go/internal/artwork"
	"javsp-go/internal/httpsrv"
	"javsp-go/internal/tasks"
)

// Deps carries the collaborators the coordinator wires plus optional seams.
type Deps struct {
	DataDir      string // javsp_web DATA_DIR (default: env JAVSP_WEB_DATA_DIR or "data")
	VendorDir    string // vendor/JavSP (preset config resolution)
	Version      string // javsp_web.__version__ (httpsrv.DefaultVersion)
	ReleaseLabel string // JAVSP_WEB_RELEASE_LABEL (updater current_version)

	Data    *tasks.DataStore  // nil -> tasks.NewDataStore(DataDir)
	Tasks   *tasks.TaskStore  // required for scan/gap/retry/scrape-status/update ticks
	Manager *tasks.Manager    // task queue (scan/gap/copy/preview/artwork_repair handlers + enqueue)
	Media   *tasks.MediaIndex // optional media_index.db (lazily opened when nil)

	// Artwork is the B3 artwork service the copy/preview/artwork_repair task
	// handlers reuse (local preview generation, NFO copy writes, cover/still
	// retry downloads, catalog copy). Nil -> New builds one on DataDir/Tasks so
	// the handlers share the preview cache/locks of that instance; the
	// coordinator passes wire's app.Artwork.
	Artwork *artwork.Service
	// PythonPath locates the interpreter for the copy task's movie_copy +
	// copy_translate sidecar bridge (default: env JAVSP_PYTHON or "python").
	PythonPath string
	// ManualScopes mirrors browser_manager.register_scope/close_scope for the
	// copy task's optional manual site verification. Optional; nil leaves the
	// EnvBuilder-provided scope open until the token expires.
	ManualScopes ManualScopeRegistry
	// OnFinish mirrors ManagerConfig.OnFinish (tasks._notify_fnos_after_scrape)
	// for handler-owned tasks; the manager only calls it on the Python worker
	// path, so handlers invoke the coordinator's hook themselves.
	OnFinish func(tasks.Task)

	// Guard wraps a handler with the frozen route auth level (wire.App.guard:
	// method+pattern lookup in httpsrv.Routes()). Nil registers open handlers,
	// which is only appropriate for package tests.
	Guard func(method, path string, next http.Handler) http.Handler

	// HTTPClient overrides the updater/app_update network client (tests).
	HTTPClient *http.Client
	// Upstream endpoints default to the production URLs; tests point them at
	// local httptest servers.
	DockerAuthURL     string // default https://auth.docker.io
	DockerRegistryURL string // default https://registry-1.docker.io
	GitHubAPIURL      string // default https://api.github.com/repos/APecme/JavSP-Web
	// BaseRoot mirrors app_supervisor.BASE_ROOT ("/app").
	BaseRoot string
	Now      func() time.Time
	Env      func(string) string
	// Sleep/Exit support the app_update restart delay (tests).
	Sleep func(time.Duration)
	Exit  func(int)

	// ReservedIDs mirrors task_actions._reserved_ids (running worker processes,
	// cancel markers, artwork_repair jobs). Optional; nil means none.
	ReservedIDs func() []string
	// ValidateConfig mirrors config_validation.validate_config_data (A1). Optional.
	ValidateConfig func(map[string]any) error
}

// Service owns the B1 routes, task handlers and periodic ticks. Create it with
// RegisterRoutes (or New) and keep it for the app lifetime.
type Service struct {
	deps    Deps
	data    *tasks.DataStore
	store   *tasks.TaskStore
	manager *tasks.Manager
	now     func() time.Time
	env     func(string) string
	client  *http.Client
	base    string
	authURL string
	regURL  string
	ghURL   string
	sleep   func(time.Duration)
	exit    func(int)

	// queueMu mirrors tasks._queue_condition for scan/gap/retry submission.
	queueMu sync.Mutex
	// updateMu / checkMu mirror updater._lock / _check_lock.
	updateMu sync.Mutex
	checkMu  sync.Mutex

	mediaOnce sync.Once
	media     *tasks.MediaIndex

	artwork   *artwork.Service
	pythonBin string
	// copySidecar runs the copy task's Python sidecar (tests replace it).
	copySidecar copySidecarRunner
	// actorSidecar runs the actor_backfill task's Python sidecar (tests replace it).
	actorSidecar actorSidecarRunner

	// artworkJobs mirrors artwork_repair.running_jobs (task ids whose repair
	// handler is live in this process); merged into reservedIDs.
	artworkMu   sync.Mutex
	artworkJobs map[string]bool

	autoScrape *tasks.AutoScrapeScheduler
}

// errScanCancelled signals tasks._cancelled_tasks/_deleted_tasks (ScanCancelled).
var errScanCancelled = errors.New("scan cancelled")

// New resolves defaults and builds the service. It performs no I/O.
func New(deps Deps) *Service {
	d := deps
	if strings.TrimSpace(d.DataDir) == "" && d.Data != nil {
		d.DataDir = d.Data.Dir
	}
	d.DataDir = tasks.DataDirOrDefault(d.DataDir)
	d.VendorDir = tasks.VendorDirOrDefault(d.VendorDir)
	if strings.TrimSpace(d.Version) == "" {
		d.Version = httpsrv.DefaultVersion
	}
	if d.Data == nil {
		d.Data = tasks.NewDataStore(d.DataDir)
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Env == nil {
		d.Env = os.Getenv
	}
	if d.Sleep == nil {
		d.Sleep = time.Sleep
	}
	if d.Exit == nil {
		d.Exit = os.Exit
	}
	if d.HTTPClient == nil {
		d.HTTPClient = &http.Client{}
	}
	if strings.TrimSpace(d.BaseRoot) == "" {
		d.BaseRoot = "/app"
	}
	if strings.TrimSpace(d.DockerAuthURL) == "" {
		d.DockerAuthURL = "https://auth.docker.io"
	}
	if strings.TrimSpace(d.DockerRegistryURL) == "" {
		d.DockerRegistryURL = "https://registry-1.docker.io"
	}
	if strings.TrimSpace(d.GitHubAPIURL) == "" {
		d.GitHubAPIURL = appUpdateAPI
	}
	pythonBin := defaultPythonBin(d)
	s := &Service{
		deps: d, data: d.Data, store: d.Tasks, manager: d.Manager,
		now: d.Now, env: d.Env, client: d.HTTPClient, base: d.BaseRoot,
		sleep: d.Sleep, exit: d.Exit,
		authURL: strings.TrimRight(d.DockerAuthURL, "/"),
		regURL:  strings.TrimRight(d.DockerRegistryURL, "/"),
		ghURL:   strings.TrimRight(d.GitHubAPIURL, "/"),
		artwork: defaultArtworkService(d), pythonBin: pythonBin,
		artworkJobs: map[string]bool{},
	}
	s.copySidecar = s.execCopySidecar
	s.actorSidecar = s.execActorSidecar
	s.autoScrape = tasks.NewAutoScrapeScheduler(tasks.AutoScrapeDeps{
		Store:                 s.data,
		ActiveScheduleTaskIDs: s.activeScheduleTaskIDs,
		CreateTasks:           s.createTasks,
		Now:                   s.now,
	})
	return s
}

// defaultPythonBin mirrors the sidecar default interpreter selection.
func defaultPythonBin(d Deps) string {
	if value := strings.TrimSpace(d.PythonPath); value != "" {
		return value
	}
	if value := strings.TrimSpace(d.Env("JAVSP_PYTHON")); value != "" {
		return value
	}
	return "python"
}

// defaultArtworkService reuses the coordinator's artwork service (shared
// preview cache/locks and tasks.db catalog writer); without one a DataDir-only
// instance keeps the handlers working in package tests.
func defaultArtworkService(d Deps) *artwork.Service {
	if d.Artwork != nil {
		return d.Artwork
	}
	artworkDeps := artwork.Deps{DataDir: d.DataDir}
	if d.Tasks != nil {
		artworkDeps.Tasks = d.Tasks
	}
	return artwork.New(artworkDeps)
}

// Close releases the lazily opened media index (if any).
func (s *Service) Close() {
	if s.media != nil {
		_ = s.media.Close()
		s.media = nil
	}
}

// Data returns the data/ single-writer store the service uses.
func (s *Service) Data() *tasks.DataStore { return s.data }

// WarmScanCache is the post-startup warmup for the scan pipeline (198): it
// opens media_index.db (schema + WAL pragmas) and parses the default preset
// snapshot once in the background, so the first smart plan / scan request does
// not pay that first-hit cost on its scan path. It never blocks a request, runs
// at most once per process through mediaIndex's sync.Once, ignores failures and
// changes no decision: without it callers degrade exactly as before.
//
// Directory prefetch is deliberately not done here: the input directory is only
// known when a request arrives, and both smart plan (gap task) and scan already
// run in the background.
func (s *Service) WarmScanCache() {
	_ = s.mediaIndex()
	_, _ = tasks.LoadPresetConfigData(s.deps.DataDir, s.deps.VendorDir, "default")
}

// mediaIndex opens data/media_index.db lazily; failures degrade to a nil index
// (Inspector then reads the filesystem directly, decisions stay correct).
func (s *Service) mediaIndex() *tasks.MediaIndex {
	if s.deps.Media != nil {
		return s.deps.Media
	}
	s.mediaOnce.Do(func() {
		if opened, err := tasks.OpenMediaIndex(s.deps.DataDir); err == nil {
			s.media = opened
		}
	})
	return s.media
}

// guard applies the coordinator's frozen-route auth wrapper when provided.
func (s *Service) guard(method, path string, next http.Handler) http.Handler {
	if s.deps.Guard == nil {
		return next
	}
	return s.deps.Guard(method, path, next)
}

// ---------------------------------------------------------------------------
// HTTP helpers (same shapes as wire's: FastAPI detail errors + compact JSON)
// ---------------------------------------------------------------------------

func writeDetail(w http.ResponseWriter, status int, detail string) {
	httpsrv.WriteJSON(w, status, httpsrv.NewOrderedMap().Set("detail", detail))
}

func (s *Service) writeJSON(w http.ResponseWriter, status int, payload any) {
	httpsrv.WriteJSON(w, status, payload)
}

func decodeBodyMap(r *http.Request) (map[string]any, error) {
	if r.Body == nil {
		return map[string]any{}, nil
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return map[string]any{}, nil
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	if out == nil {
		out = map[string]any{}
	}
	return out, nil
}

// decodeBodyObject decodes a required JSON object body (invalid -> 422).
func decodeBodyObject(r *http.Request) (map[string]any, error) {
	if r.Body == nil {
		return nil, errors.New("missing body")
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil, errors.New("missing body")
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	if out == nil {
		return nil, errors.New("not an object")
	}
	return out, nil
}

// readCtx returns a bounded context for DB/queue work.
func readCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 90*time.Second)
}

// ---------------------------------------------------------------------------
// value helpers
// ---------------------------------------------------------------------------

func rawString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func pyTruthy(v any) bool {
	return httpsrv.Truthy(v)
}

func stringValueOrNil(value string) any {
	if value == "" {
		return nil
	}
	return value
}

// pyPathName mirrors `Path(p).name or p`.
func pyPathName(p string) string {
	base := filepath.Base(p)
	if base == "" || base == "." || base == string(filepath.Separator) || base == "/" {
		return p
	}
	if vol := filepath.VolumeName(p); vol != "" && (base == vol || base == vol+`\` || base == vol+"/") {
		return p
	}
	return base
}

func toAnyStrings(values []string) []any {
	out := make([]any, len(values))
	for i, v := range values {
		out[i] = v
	}
	return out
}

func toAnyIntMap(counts map[string]int) map[string]any {
	out := make(map[string]any, len(counts))
	for k, v := range counts {
		out[k] = v
	}
	return out
}

// cloneMap copies a JSON-ish map one level deep (values replaced by caller).
func cloneMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
