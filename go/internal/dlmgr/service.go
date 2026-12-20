package dlmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"javsp-go/internal/httpsrv"
	"javsp-go/internal/tasks"
	"javsp-go/internal/taskscan"
)

// Deps carries the coordinator-wired collaborators.
type Deps struct {
	DataDir string
	Data    *tasks.DataStore

	// RequireAdmin applies the existing admin session check. Nil allows all
	// requests (package tests only).
	RequireAdmin func(r *http.Request) *httpsrv.HTTPError

	// LookupScan reconciles a stable external ref against the persistent task
	// store without creating anything.
	LookupScan func(ctx context.Context, externalRef string, files []string) (taskscan.ExternalScanResult, error)
	// SubmitScan reconciles then (only if confirmed absent) persists one
	// precise scan task carrying the stable external ref through taskscan.
	SubmitScan func(ctx context.Context, externalRef string, files []string, presetID string) (taskscan.ExternalScanResult, error)

	HTTPClient *http.Client
	Now        func() time.Time
}

// Service owns the download manager configuration, jobs, poller and routes.
type Service struct {
	deps     Deps
	dataDir  string
	cfgPath  string
	jobsPath string

	mu       sync.Mutex
	scrapeMu sync.Mutex
	pollMu   sync.Mutex

	cfg     Config
	jobs    map[string]*Job
	client  *serviceClient
	started bool
}

// New loads the persisted configuration and jobs. It never contacts the
// external service until a route or the poller runs.
func New(deps Deps) *Service {
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.DataDir == "" && deps.Data != nil {
		deps.DataDir = deps.Data.Dir
	}
	if deps.DataDir == "" {
		if env := strings.TrimSpace(os.Getenv("JAVSP_WEB_DATA_DIR")); env != "" {
			deps.DataDir = env
		} else {
			deps.DataDir = "data"
		}
	}
	_ = os.MkdirAll(deps.DataDir, 0o755)
	s := &Service{
		deps:     deps,
		dataDir:  deps.DataDir,
		cfgPath:  filepath.Join(deps.DataDir, configFileName),
		jobsPath: filepath.Join(deps.DataDir, jobsFileName),
		jobs:     map[string]*Job{},
	}
	s.mu.Lock()
	s.loadConfigLocked()
	s.loadJobsLocked()
	s.client = newServiceClient(s.cfg, deps.HTTPClient)
	s.mu.Unlock()
	return s
}

func (s *Service) loadConfigLocked() {
	cfg := defaultConfig()
	raw, err := os.ReadFile(s.cfgPath)
	if err == nil && len(raw) > 0 {
		var loaded Config
		if json.Unmarshal(raw, &loaded) == nil {
			cfg = loaded
		}
	}
	normalizeConfig(&cfg)
	s.cfg = cfg
}

func normalizeConfig(c *Config) {
	c.ServiceURL = strings.TrimRight(strings.TrimSpace(c.ServiceURL), "/")
	c.Token = strings.TrimSpace(c.Token)
	if strings.TrimSpace(c.PresetID) == "" {
		c.PresetID = "default"
	}
	if c.PollIntervalSeconds < 2 {
		c.PollIntervalSeconds = 10
	}
	if c.PollIntervalSeconds > 3600 {
		c.PollIntervalSeconds = 3600
	}
	if c.StabilitySeconds < 0 {
		c.StabilitySeconds = 0
	}
	if c.StabilitySeconds > 3600 {
		c.StabilitySeconds = 3600
	}
	roots := make([]PathMapping, 0, len(c.RootMap))
	for _, mapping := range c.RootMap {
		servicePath := cleanServicePath(mapping.ServicePath)
		localPath := cleanLocalPath(mapping.LocalPath)
		if servicePath == "" && localPath == "" {
			continue
		}
		roots = append(roots, PathMapping{ServicePath: servicePath, LocalPath: localPath})
	}
	c.RootMap = roots
	allowed := make([]string, 0, len(c.AllowedRoots))
	for _, root := range c.AllowedRoots {
		if cleaned := cleanLocalPath(root); cleaned != "" {
			allowed = append(allowed, cleaned)
		}
	}
	c.AllowedRoots = allowed
	c.ServiceTargetDir = cleanServicePath(c.ServiceTargetDir)
	if c.ServiceTargetDir == "" && len(c.RootMap) > 0 {
		c.ServiceTargetDir = c.RootMap[0].ServicePath
	}
}

func validateConfig(c Config) error {
	if !c.Enabled {
		return nil
	}
	parsed, err := url.Parse(c.ServiceURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return errors.New("光鸭服务地址必须是 http(s) URL")
	}
	if strings.TrimSpace(c.Token) == "" {
		return errors.New("请填写光鸭联动令牌")
	}
	if len(c.RootMap) == 0 {
		return errors.New("请至少配置一条根目录映射")
	}
	for _, mapping := range c.RootMap {
		serviceAbs := strings.HasPrefix(mapping.ServicePath, "/") ||
			(len(mapping.ServicePath) >= 2 && mapping.ServicePath[1] == ':')
		if mapping.ServicePath == "" || !serviceAbs {
			return errors.New("服务端根目录必须是绝对路径")
		}
		if mapping.LocalPath == "" || !filepath.IsAbs(mapping.LocalPath) {
			return errors.New("JavSP 本地根目录必须是绝对路径")
		}
	}
	if c.ServiceTargetDir == "" {
		return errors.New("请配置服务端目标目录")
	}
	within := false
	for _, mapping := range c.RootMap {
		if withinServiceRoot(c.ServiceTargetDir, mapping.ServicePath) {
			within = true
			break
		}
	}
	if !within {
		return errors.New("服务端目标目录必须位于映射的服务根目录内")
	}
	for _, root := range c.AllowedRoots {
		if !filepath.IsAbs(root) {
			return errors.New("允许根目录必须是绝对路径")
		}
	}
	return nil
}

func (s *Service) saveConfigLocked() error {
	if err := validateConfig(s.cfg); err != nil {
		return err
	}
	if err := atomicWriteJSON(s.cfgPath, s.cfg, 0o600); err != nil {
		return err
	}
	s.client = newServiceClient(s.cfg, s.deps.HTTPClient)
	return nil
}

func (s *Service) loadJobsLocked() {
	s.jobs = map[string]*Job{}
	raw, err := os.ReadFile(s.jobsPath)
	if err != nil || len(raw) == 0 {
		return
	}
	var file jobsFile
	if json.Unmarshal(raw, &file) != nil {
		return
	}
	for i := range file.Jobs {
		job := file.Jobs[i]
		if strings.TrimSpace(job.ID) == "" {
			continue
		}
		if job.Scrape.Status == "" {
			job.Scrape.Status = scrapeNone
		}
		// "submitting" is intentionally kept: reconciliation against tasks.db
		// (stable external_ref + exact file set) decides adopt/补交/待核对.
		if job.Scrape.ExternalRef == "" && job.Scrape.Status == scrapeSubmitting {
			job.Scrape.ExternalRef = job.ID
		}
		s.jobs[job.ID] = &job
	}
}

func (s *Service) saveJobsLocked() {
	list := make([]Job, 0, len(s.jobs))
	for _, job := range s.jobs {
		list = append(list, *job)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].CreatedAt == list[j].CreatedAt {
			return list[i].ID < list[j].ID
		}
		return list[i].CreatedAt < list[j].CreatedAt
	})
	_ = atomicWriteJSON(s.jobsPath, jobsFile{Version: 1, Jobs: list}, 0o600)
}

// SettingsUpdate is the PUT /api/download-manager/settings patch body.
type SettingsUpdate struct {
	Enabled             *bool          `json:"enabled"`
	ServiceURL          *string        `json:"service_url"`
	Token               *string        `json:"token"`
	RootMap             *[]PathMapping `json:"root_map"`
	AllowedRoots        *[]string      `json:"allowed_roots"`
	ServiceTargetDir    *string        `json:"service_target_dir"`
	AutoScrape          *bool          `json:"auto_scrape"`
	PresetID            *string        `json:"preset_id"`
	PollIntervalSeconds *int           `json:"poll_interval_seconds"`
	StabilitySeconds    *int           `json:"stability_seconds"`
}

// Settings returns the public configuration (never the token).
func (s *Service) Settings() PublicSettings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg.public()
}

// UpdateSettings validates and persists a settings patch atomically.
func (s *Service) UpdateSettings(update SettingsUpdate) (PublicSettings, *httpsrv.HTTPError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.cfg
	next.RootMap = append([]PathMapping{}, s.cfg.RootMap...)
	next.AllowedRoots = append([]string{}, s.cfg.AllowedRoots...)
	if update.Enabled != nil {
		next.Enabled = *update.Enabled
	}
	if update.ServiceURL != nil {
		next.ServiceURL = *update.ServiceURL
	}
	if update.Token != nil && strings.TrimSpace(*update.Token) != "" {
		next.Token = *update.Token
	}
	if update.RootMap != nil {
		next.RootMap = append([]PathMapping{}, (*update.RootMap)...)
	}
	if update.AllowedRoots != nil {
		next.AllowedRoots = append([]string{}, (*update.AllowedRoots)...)
	}
	if update.ServiceTargetDir != nil {
		next.ServiceTargetDir = *update.ServiceTargetDir
	}
	if update.AutoScrape != nil {
		next.AutoScrape = *update.AutoScrape
	}
	if update.PresetID != nil {
		next.PresetID = *update.PresetID
	}
	if update.PollIntervalSeconds != nil {
		next.PollIntervalSeconds = *update.PollIntervalSeconds
	}
	if update.StabilitySeconds != nil {
		next.StabilitySeconds = *update.StabilitySeconds
	}
	normalizeConfig(&next)
	if err := validateConfig(next); err != nil {
		return PublicSettings{}, httpsrv.ErrHTTP(http.StatusBadRequest, err.Error())
	}
	previous := s.cfg
	s.cfg = next
	if err := s.saveConfigLocked(); err != nil {
		s.cfg = previous
		s.client = newServiceClient(previous, s.deps.HTTPClient)
		return PublicSettings{}, httpsrv.ErrHTTP(http.StatusInternalServerError, "保存下载管理配置失败")
	}
	return s.cfg.public(), nil
}

// TestConnection probes GET /api/integration/health with the saved settings.
func (s *Service) TestConnection(ctx context.Context) (map[string]any, *httpsrv.HTTPError) {
	s.mu.Lock()
	client := s.client
	cfg := s.cfg
	s.mu.Unlock()
	if strings.TrimSpace(cfg.ServiceURL) == "" {
		return nil, httpsrv.ErrHTTP(http.StatusBadRequest, "请先填写光鸭服务地址")
	}
	health, err := client.health(ctx)
	if err != nil {
		return nil, serviceErrToHTTP(err)
	}
	return health, nil
}

// CreateRequest is the POST /api/download-manager/jobs body.
type CreateRequest struct {
	Magnet    string    `json:"magnet"`
	Name      string    `json:"name"`
	Selection Selection `json:"selection"`
	TargetDir string    `json:"target_dir"`
}

// CreateJob validates, deduplicates and submits a magnet job to the service.
func (s *Service) CreateJob(ctx context.Context, req CreateRequest) (PublicJob, bool, *httpsrv.HTTPError) {
	magnet, btih, err := parseMagnet(req.Magnet)
	if err != nil {
		return PublicJob{}, false, httpsrv.ErrHTTP(http.StatusBadRequest, err.Error())
	}
	selection, err := normalizeSelection(req.Selection)
	if err != nil {
		return PublicJob{}, false, httpsrv.ErrHTTP(http.StatusBadRequest, err.Error())
	}

	s.mu.Lock()
	cfg := s.cfg
	if !cfg.Enabled {
		s.mu.Unlock()
		return PublicJob{}, false, httpsrv.ErrHTTP(http.StatusForbidden, "下载管理已关闭")
	}
	targetDir := cleanServicePath(req.TargetDir)
	if strings.TrimSpace(req.TargetDir) == "" {
		targetDir = cfg.ServiceTargetDir
	}
	if targetDir == "" && len(cfg.RootMap) > 0 {
		targetDir = cfg.RootMap[0].ServicePath
	}
	if targetDir == "" {
		s.mu.Unlock()
		return PublicJob{}, false, httpsrv.ErrHTTP(http.StatusBadRequest, "未配置服务端目标目录")
	}
	within := false
	for _, mapping := range cfg.RootMap {
		if withinServiceRoot(targetDir, mapping.ServicePath) {
			within = true
			break
		}
	}
	if !within {
		s.mu.Unlock()
		return PublicJob{}, false, httpsrv.ErrHTTP(http.StatusBadRequest, "目标目录不在映射的服务根目录内")
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = magnetDisplayName(magnet)
	}
	if name == "" {
		name = "磁链任务"
	}
	if len(name) > 200 {
		name = name[:200]
	}
	key := idempotencyKey(btih, selection, targetDir)
	for _, existing := range s.jobs {
		if existing.IdempotencyKey == key {
			public := s.publicLocked(existing)
			s.mu.Unlock()
			return public, true, nil
		}
	}
	client := s.client
	s.mu.Unlock()

	body := map[string]any{
		"magnet":          magnet,
		"target_dir":      targetDir,
		"idempotency_key": key,
		"name":            name,
		"auto_download":   true,
	}
	if !selection.empty() {
		body["selection"] = selection
	}
	svcJob, svcDedup, err := client.createJob(ctx, body)
	if err != nil {
		return PublicJob{}, false, serviceErrToHTTP(err)
	}

	now := nowUnix(s.deps.Now)
	s.mu.Lock()
	job := s.jobs[svcJob.JobID]
	if job == nil {
		job = &Job{
			ID:             svcJob.JobID,
			IdempotencyKey: key,
			Name:           name,
			MagnetHash:     magnetHash(magnet),
			Scrape:         ScrapeState{Status: scrapeNone},
			CreatedAt:      now,
		}
		s.jobs[job.ID] = job
	}
	if job.Name == "" {
		job.Name = name
	}
	s.applyServiceJobLocked(job, svcJob)
	s.saveJobsLocked()
	public := s.publicLocked(job)
	jobID := job.ID
	autoScrape := s.cfg.AutoScrape && job.Status == statusLocalDone
	s.mu.Unlock()
	if autoScrape {
		s.maybeAutoScrape(ctx, jobID)
		s.mu.Lock()
		if current := s.jobs[jobID]; current != nil {
			public = s.publicLocked(current)
		}
		s.mu.Unlock()
	}
	return public, svcDedup, nil
}

func (s *Service) applyServiceJobLocked(job *Job, svc ServiceJob) {
	if svc.Status != "" {
		job.Status = normalizeStatus(svc.Status)
	}
	if svc.CloudTaskID != "" {
		job.CloudTaskID = svc.CloudTaskID
	}
	if svc.TargetDir != "" {
		job.TargetDir = svc.TargetDir
	}
	if svc.LandingDir != "" {
		job.LandingDir = svc.LandingDir
	}
	job.Attempts = svc.Attempts
	job.Error = svc.LastError
	job.CanRetry = svc.CanRetry
	job.Progress = svc.Progress
	if svc.Files != nil {
		job.Files = append([]ServiceFile{}, svc.Files...)
	}
	if job.Scrape.Status == "" {
		job.Scrape.Status = scrapeNone
	}
	job.UpdatedAt = nowUnix(s.deps.Now)
}

// RefreshJob polls the service once for one locally tracked job.
func (s *Service) RefreshJob(ctx context.Context, id string) (PublicJob, *httpsrv.HTTPError) {
	s.mu.Lock()
	job := s.jobs[id]
	if job == nil {
		s.mu.Unlock()
		return PublicJob{}, httpsrv.ErrHTTP(http.StatusNotFound, "下载作业不存在")
	}
	cfg := s.cfg
	client := s.client
	active := job.Status != statusLocalDone && job.Status != statusFailed && job.Status != statusCancelled
	s.mu.Unlock()

	if active && cfg.Enabled {
		svc, err := client.getJob(ctx, id)
		if err != nil {
			s.mu.Lock()
			if current := s.jobs[id]; current != nil {
				current.PollError = asServiceError(err).Message
				s.saveJobsLocked()
			}
			s.mu.Unlock()
			return PublicJob{}, serviceErrToHTTP(err)
		}
		s.mu.Lock()
		if current := s.jobs[id]; current != nil {
			s.applyServiceJobLocked(current, svc)
			current.PollError = ""
			s.saveJobsLocked()
		}
		s.mu.Unlock()
	}
	s.maybeAutoScrape(ctx, id)
	s.mu.Lock()
	defer s.mu.Unlock()
	current := s.jobs[id]
	if current == nil {
		return PublicJob{}, httpsrv.ErrHTTP(http.StatusNotFound, "下载作业不存在")
	}
	return s.publicLocked(current), nil
}

// RetryJob proxies a failed job retry to the download service.
func (s *Service) RetryJob(ctx context.Context, id string) (PublicJob, *httpsrv.HTTPError) {
	s.mu.Lock()
	job := s.jobs[id]
	cfg := s.cfg
	client := s.client
	s.mu.Unlock()
	if job == nil {
		return PublicJob{}, httpsrv.ErrHTTP(http.StatusNotFound, "下载作业不存在")
	}
	if !cfg.Enabled {
		return PublicJob{}, httpsrv.ErrHTTP(http.StatusForbidden, "下载管理已关闭")
	}
	svc, err := client.retryJob(ctx, id)
	if err != nil {
		return PublicJob{}, serviceErrToHTTP(err)
	}
	s.mu.Lock()
	current := s.jobs[id]
	if current != nil {
		s.applyServiceJobLocked(current, svc)
		if current.Scrape.Status == scrapeFailed {
			current.Scrape = ScrapeState{Status: scrapeNone}
		}
		current.PollError = ""
		s.saveJobsLocked()
	}
	var public PublicJob
	if current != nil {
		public = s.publicLocked(current)
	}
	s.mu.Unlock()
	return public, nil
}

// CancelJob proxies a cancel request to the download service.
func (s *Service) CancelJob(ctx context.Context, id string) (PublicJob, *httpsrv.HTTPError) {
	s.mu.Lock()
	job := s.jobs[id]
	cfg := s.cfg
	client := s.client
	s.mu.Unlock()
	if job == nil {
		return PublicJob{}, httpsrv.ErrHTTP(http.StatusNotFound, "下载作业不存在")
	}
	if !cfg.Enabled {
		return PublicJob{}, httpsrv.ErrHTTP(http.StatusForbidden, "下载管理已关闭")
	}
	svc, err := client.cancelJob(ctx, id)
	if err != nil {
		return PublicJob{}, serviceErrToHTTP(err)
	}
	s.mu.Lock()
	current := s.jobs[id]
	if current != nil {
		s.applyServiceJobLocked(current, svc)
		s.saveJobsLocked()
	}
	var public PublicJob
	if current != nil {
		public = s.publicLocked(current)
	}
	s.mu.Unlock()
	return public, nil
}

// Jobs lists only jobs JavSP itself submitted, newest first.
func (s *Service) Jobs() []PublicJob {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := make([]PublicJob, 0, len(s.jobs))
	for _, job := range s.jobs {
		list = append(list, s.publicLocked(job))
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].UpdatedAt == list[j].UpdatedAt {
			return list[i].ID > list[j].ID
		}
		return list[i].UpdatedAt > list[j].UpdatedAt
	})
	return list
}

// GetJob returns one locally tracked job without contacting the service.
func (s *Service) GetJob(id string) (PublicJob, *httpsrv.HTTPError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	job := s.jobs[id]
	if job == nil {
		return PublicJob{}, httpsrv.ErrHTTP(http.StatusNotFound, "下载作业不存在")
	}
	return s.publicLocked(job), nil
}

// PollOnce reconciles every locally tracked active job and runs pending
// automatic scrapes. Poll failures are recorded as transient PollError only.
func (s *Service) PollOnce(ctx context.Context) {
	s.pollMu.Lock()
	defer s.pollMu.Unlock()

	s.mu.Lock()
	if !s.cfg.Enabled {
		s.mu.Unlock()
		return
	}
	var activeIDs []string
	var reconcileIDs []string
	auto := s.cfg.AutoScrape && s.deps.SubmitScan != nil
	for id, job := range s.jobs {
		status := job.Scrape.Status
		switch job.Status {
		case statusLocalDone:
			if status == scrapeSubmitting {
				reconcileIDs = append(reconcileIDs, id)
			} else if auto && (status == scrapeNone || status == scrapeNeedsReview) {
				reconcileIDs = append(reconcileIDs, id)
			}
		case statusFailed, statusCancelled:
			if status == scrapeSubmitting || status == scrapeNeedsReview {
				reconcileIDs = append(reconcileIDs, id)
			}
		default:
			activeIDs = append(activeIDs, id)
		}
	}
	s.mu.Unlock()

	for _, id := range activeIDs {
		s.mu.Lock()
		job := s.jobs[id]
		active := job != nil && job.Status != statusLocalDone && job.Status != statusFailed && job.Status != statusCancelled
		client := s.client
		s.mu.Unlock()
		if !active {
			continue
		}
		svc, err := client.getJob(ctx, id)
		if err != nil {
			s.mu.Lock()
			if current := s.jobs[id]; current != nil {
				current.PollError = asServiceError(err).Message
				current.UpdatedAt = nowUnix(s.deps.Now)
				s.saveJobsLocked()
			}
			s.mu.Unlock()
			continue
		}
		s.mu.Lock()
		if current := s.jobs[id]; current != nil {
			s.applyServiceJobLocked(current, svc)
			current.PollError = ""
			s.saveJobsLocked()
			status := current.Scrape.Status
			if current.Status == statusLocalDone {
				if status == scrapeSubmitting || (auto && (status == scrapeNone || status == scrapeNeedsReview)) {
					reconcileIDs = append(reconcileIDs, id)
				}
			} else if (current.Status == statusFailed || current.Status == statusCancelled) && (status == scrapeSubmitting || status == scrapeNeedsReview) {
				reconcileIDs = append(reconcileIDs, id)
			}
		}
		s.mu.Unlock()
	}

	seen := map[string]bool{}
	for _, id := range reconcileIDs {
		if seen[id] {
			continue
		}
		seen[id] = true
		_, _ = s.reconcileScrape(ctx, id, false)
	}
}

// Start launches the background poller (even while disabled: toggling the
// setting at runtime takes effect without restarting JavSP).
func (s *Service) Start(ctx context.Context) {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return
	}
	s.started = true
	s.mu.Unlock()
	go func() {
		s.pollWithCurrentConfig(ctx)
		for {
			s.mu.Lock()
			wait := 5 * time.Second
			if s.cfg.Enabled {
				wait = time.Duration(s.cfg.PollIntervalSeconds) * time.Second
				if wait < 2*time.Second {
					wait = 10 * time.Second
				}
			}
			s.mu.Unlock()
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			s.pollWithCurrentConfig(ctx)
		}
	}()
}

func (s *Service) pollWithCurrentConfig(ctx context.Context) {
	s.mu.Lock()
	enabled := s.cfg.Enabled
	s.mu.Unlock()
	if enabled {
		s.PollOnce(ctx)
	}
}

func serviceErrToHTTP(err error) *httpsrv.HTTPError {
	svcErr := asServiceError(err)
	switch svcErr.Status {
	case 0:
		return httpsrv.ErrHTTP(http.StatusBadGateway, svcErr.Message)
	case http.StatusUnauthorized, http.StatusForbidden:
		if svcErr.Status == http.StatusForbidden {
			return httpsrv.ErrHTTP(http.StatusBadRequest, "光鸭服务拒绝请求: "+svcErr.Message)
		}
		return httpsrv.ErrHTTP(http.StatusBadGateway, "光鸭服务鉴权失败，请检查联动令牌")
	case http.StatusBadRequest, http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity:
		return httpsrv.ErrHTTP(http.StatusBadRequest, "光鸭服务: "+svcErr.Message)
	default:
		return httpsrv.ErrHTTP(http.StatusBadGateway, fmt.Sprintf("光鸭服务错误: %s", svcErr.Message))
	}
}
