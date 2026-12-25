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
	// Getenv injects the environment lookup used for linked-directory
	// derivation (tests override it or LinkedDirResolver directly).
	Getenv func(string) string
	// LinkedDirResolver derives the single read-only linkage directory from
	// the existing fnOS scrape root + path map. Nil uses the env defaults.
	LinkedDirResolver func() (LinkedDir, error)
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
	pairMu   sync.Mutex

	cfg      Config
	jobs     map[string]*Job
	client   *serviceClient
	started  bool
	pending  *pendingPair
	lastPair *PairSnapshot
}

// pendingPair is the server-side temporary state of an unapproved pairing
// request. pollToken never leaves the process and is never persisted.
type pendingPair struct {
	serviceURL string
	requestID  string
	pollToken  string
	expiresAt  time.Time
	proposed   LinkedDir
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
	if deps.Getenv == nil {
		deps.Getenv = os.Getenv
	}
	if deps.LinkedDirResolver == nil {
		getenv := deps.Getenv
		deps.LinkedDirResolver = func() (LinkedDir, error) { return deriveLinkedDir(getenv) }
	}
	if deps.DataDir == "" {
		if env := strings.TrimSpace(deps.Getenv("JAVSP_WEB_DATA_DIR")); env != "" {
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
	migrated := s.loadConfigLocked()
	s.loadJobsLocked()
	if migrated {
		s.markLegacyJobsLocked()
	}
	s.client = newServiceClient(s.cfg, deps.HTTPClient)
	s.mu.Unlock()
	return s
}

// loadConfigLocked loads data/download-manager.json. Legacy manual-token and
// manual-directory fields are dropped and the sanitized config is rewritten
// atomically (0600); the old token never works again.
func (s *Service) loadConfigLocked() bool {
	cfg := defaultConfig()
	raw, err := os.ReadFile(s.cfgPath)
	migrated := false
	if err == nil && len(raw) > 0 {
		var keys map[string]json.RawMessage
		if json.Unmarshal(raw, &keys) == nil {
			for _, legacyKey := range []string{"token", "root_map", "allowed_roots", "service_target_dir"} {
				if _, ok := keys[legacyKey]; ok {
					migrated = true
					break
				}
			}
		}
		var loaded Config
		if json.Unmarshal(raw, &loaded) == nil {
			cfg = loaded
		}
	}
	normalizeConfig(&cfg)
	s.cfg = cfg
	if migrated {
		_ = atomicWriteJSON(s.cfgPath, s.cfg, 0o600)
	}
	return migrated
}

// markLegacyJobsLocked keeps historical jobs safe after the manual-token config
// is removed: nothing is deleted or fabricated, and unverifiable jobs surface
// as needs_review / poll_error until the operator reconnects and reviews them.
func (s *Service) markLegacyJobsLocked() {
	changed := false
	for _, job := range s.jobs {
		job.Legacy = true
		changed = true
		switch job.Status {
		case statusLocalDone:
			if job.Scrape.Status != scrapeSubmitted && job.Scrape.Status != scrapeSubmitting {
				job.Scrape.Status = scrapeNeedsReview
				if strings.TrimSpace(job.Scrape.ExternalRef) == "" {
					job.Scrape.ExternalRef = job.ID
				}
				job.Scrape.Error = "旧手工令牌配置已清除，历史作业已保留，请重新连接光鸭后核对"
				job.UpdatedAt = nowUnix(s.deps.Now)
			}
		case statusFailed, statusCancelled:
			// Terminal failures/cancellations stay terminal and keep their data.
		default:
			job.PollError = "旧手工令牌配置已清除，请重新连接光鸭后核对历史作业"
			job.UpdatedAt = nowUnix(s.deps.Now)
		}
	}
	if changed {
		s.saveJobsLocked()
	}
}

func normalizeConfig(c *Config) {
	c.ServiceURL = strings.TrimRight(strings.TrimSpace(c.ServiceURL), "/")
	c.ClientID = strings.TrimSpace(c.ClientID)
	c.ClientName = strings.TrimSpace(c.ClientName)
	c.Credential = strings.TrimSpace(c.Credential)
	if strings.TrimSpace(c.LinkedLocalDir) == "" {
		c.LinkedLocalDir = ""
	} else {
		c.LinkedLocalDir = cleanLocalPath(c.LinkedLocalDir)
	}
	if strings.TrimSpace(c.LinkedServiceDir) == "" {
		c.LinkedServiceDir = ""
	} else {
		c.LinkedServiceDir = cleanServicePath(c.LinkedServiceDir)
	}
	if c.Credential == "" || c.ClientID == "" || c.ServiceURL == "" {
		// Without a pairing-issued credential and service address no directory
		// or identity survives.
		c.ClientID = ""
		c.ClientName = ""
		c.Credential = ""
		c.LinkedLocalDir = ""
		c.LinkedServiceDir = ""
	}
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
}

func validateServiceURL(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", errors.New("请填写光鸭服务地址")
	}
	parsed, err := url.Parse(value)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "", errors.New("光鸭服务地址必须是 http(s) URL")
	}
	if parsed.User != nil {
		return "", errors.New("光鸭服务地址不能包含用户名或密码")
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", errors.New("光鸭服务地址不能包含查询参数或片段")
	}
	return strings.TrimRight(value, "/"), nil
}

func validateConfig(c Config) error {
	if strings.TrimSpace(c.ServiceURL) != "" {
		if _, err := validateServiceURL(c.ServiceURL); err != nil {
			return err
		}
	}
	if c.connected() {
		if c.LinkedLocalDir == "" || !filepath.IsAbs(c.LinkedLocalDir) {
			return errors.New("联动本地目录必须是绝对路径")
		}
		if c.LinkedServiceDir == "" || !isAbsServiceDir(cleanServicePath(c.LinkedServiceDir)) {
			return errors.New("联动宿主机目录必须是绝对路径")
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
	_ = s.saveJobsErrLocked()
}

// saveJobsErrLocked persists the local job records atomically (0600) and
// reports failures so destructive operations can roll back instead of
// pretending they succeeded.
func (s *Service) saveJobsErrLocked() error {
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
	return atomicWriteJSON(s.jobsPath, jobsFile{Version: 1, Jobs: list}, 0o600)
}

// SettingsUpdate is the PUT /api/download-manager/settings patch body. Manual
// token and manual directory fields are intentionally gone: unknown legacy
// fields sent by old clients are ignored.
type SettingsUpdate struct {
	Enabled             *bool   `json:"enabled"`
	ServiceURL          *string `json:"service_url"`
	AutoScrape          *bool   `json:"auto_scrape"`
	PresetID            *string `json:"preset_id"`
	PollIntervalSeconds *int    `json:"poll_interval_seconds"`
	StabilitySeconds    *int    `json:"stability_seconds"`
}

// Settings returns the public configuration (never the credential).
func (s *Service) Settings() PublicSettings {
	s.mu.Lock()
	base := s.cfg.publicBase()
	s.mu.Unlock()
	return s.decoratePublic(base)
}

// UpdateSettings validates and persists a settings patch atomically.
func (s *Service) UpdateSettings(update SettingsUpdate) (PublicSettings, *httpsrv.HTTPError) {
	s.mu.Lock()
	next := s.cfg
	if update.Enabled != nil {
		next.Enabled = *update.Enabled
	}
	if update.ServiceURL != nil {
		cleaned := strings.TrimRight(strings.TrimSpace(*update.ServiceURL), "/")
		if s.cfg.connected() && cleaned != s.cfg.ServiceURL {
			s.mu.Unlock()
			return PublicSettings{}, httpsrv.ErrHTTP(http.StatusConflict, "已连接光鸭，请先断开连接再修改服务地址")
		}
		next.ServiceURL = *update.ServiceURL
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
		s.mu.Unlock()
		return PublicSettings{}, httpsrv.ErrHTTP(http.StatusBadRequest, err.Error())
	}
	previous := s.cfg
	s.cfg = next
	if err := s.saveConfigLocked(); err != nil {
		s.cfg = previous
		s.client = newServiceClient(previous, s.deps.HTTPClient)
		s.mu.Unlock()
		return PublicSettings{}, httpsrv.ErrHTTP(http.StatusInternalServerError, "保存下载管理配置失败")
	}
	base := s.cfg.publicBase()
	s.mu.Unlock()
	return s.decoratePublic(base), nil
}

// TestConnection probes GET /api/integration/health. When connected it checks
// the authenticated contract; without a connection it only validates that the
// address answers the integration endpoint (no manual token involved).
func (s *Service) TestConnection(ctx context.Context) (map[string]any, *httpsrv.HTTPError) {
	s.mu.Lock()
	client := s.client
	cfg := s.cfg
	s.mu.Unlock()
	if strings.TrimSpace(cfg.ServiceURL) == "" {
		return nil, httpsrv.ErrHTTP(http.StatusBadRequest, "请先填写光鸭服务地址")
	}
	if cfg.connected() {
		health, err := client.health(ctx)
		if err != nil {
			return nil, serviceErrToHTTP(err)
		}
		return map[string]any{"connected": true, "reachable": true, "health": health}, nil
	}
	probeClient := newServiceClient(Config{ServiceURL: cfg.ServiceURL}, s.deps.HTTPClient)
	status, health, err := probeClient.probe(ctx)
	if err != nil {
		return nil, httpsrv.ErrHTTP(http.StatusBadGateway, "无法连接光鸭服务，请检查服务地址")
	}
	switch {
	case status == http.StatusOK:
		return map[string]any{"connected": false, "reachable": true, "health": health}, nil
	case probeDisabled(status, health):
		// Guangyapan answered, but its integration switch is off. This is a
		// different problem from a wrong address, so give the actionable hint.
		return nil, httpsrv.ErrHTTP(http.StatusBadRequest, integrationDisabledMessage)
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return map[string]any{"connected": false, "reachable": true, "message": "光鸭服务地址可访问，尚未连接光鸭"}, nil
	case status == http.StatusNotFound:
		return nil, httpsrv.ErrHTTP(http.StatusBadRequest, "光鸭服务地址可访问，但未找到联动接口")
	default:
		return nil, httpsrv.ErrHTTP(http.StatusBadGateway, fmt.Sprintf("光鸭服务返回 %d，请检查服务地址", status))
	}
}

// ResolveMagnet validates the magnet, requires a connected+enabled Guangyapan
// and proxies the task-resolve call. It never persists anything locally.
func (s *Service) ResolveMagnet(ctx context.Context, rawMagnet string) (ResolveResult, *httpsrv.HTTPError) {
	magnet, _, err := parseMagnet(rawMagnet)
	if err != nil {
		return ResolveResult{}, httpsrv.ErrHTTP(http.StatusBadRequest, err.Error())
	}
	s.mu.Lock()
	cfg := s.cfg
	client := s.client
	s.mu.Unlock()
	if !cfg.connected() {
		return ResolveResult{}, httpsrv.ErrHTTP(http.StatusForbidden, "请先连接光鸭")
	}
	if !cfg.Enabled {
		return ResolveResult{}, httpsrv.ErrHTTP(http.StatusForbidden, "下载管理已关闭")
	}
	result, err := client.resolve(ctx, magnet)
	if err != nil {
		if isResolveUnsupported(err) {
			// 404 code=not_found from an older Guangyapan: the browser falls
			// back to the original direct-submit flow with a clear hint.
			return ResolveResult{}, httpsrv.ErrHTTP(http.StatusNotFound, "光鸭版本不支持任务解析，请升级光鸭后重试")
		}
		return ResolveResult{}, serviceErrToHTTP(err)
	}
	if result.Files == nil {
		result.Files = []ResolveFile{}
	}
	return result, nil
}

// CreateRequest is the POST /api/download-manager/jobs body. The target
// directory comes solely from the pairing-approved linked directory.
type CreateRequest struct {
	Magnet string `json:"magnet"`
	Name   string `json:"name"`
	// WrapFolderName is the explicit same-name folder derived from the single
	// selected file name (without its last extension). Old clients omit it and
	// fall back to the display name.
	WrapFolderName string    `json:"wrap_folder_name"`
	Selection      Selection `json:"selection"`
	WrapFolder     bool      `json:"wrap_folder"`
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
	if !cfg.connected() {
		s.mu.Unlock()
		return PublicJob{}, false, httpsrv.ErrHTTP(http.StatusForbidden, "请先连接光鸭")
	}
	if !cfg.Enabled {
		s.mu.Unlock()
		return PublicJob{}, false, httpsrv.ErrHTTP(http.StatusForbidden, "下载管理已关闭")
	}
	targetDir := cleanServicePath(cfg.LinkedServiceDir)
	if targetDir == "" {
		s.mu.Unlock()
		return PublicJob{}, false, httpsrv.ErrHTTP(http.StatusBadRequest, "联动目录未就绪，请重新连接光鸭")
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = magnetDisplayName(magnet)
	}
	if name == "" {
		name = "磁链任务"
	}
	// A same-name folder only makes sense when exactly one item lands in it:
	// a single-file/no-subfile resource (empty selection) or exactly one
	// checked file. Multi-file selections are rejected with a clear message.
	if req.WrapFolder && len(selection.FileIndexes)+len(selection.FileNames) > 1 {
		s.mu.Unlock()
		return PublicJob{}, false, httpsrv.ErrHTTP(http.StatusBadRequest, "同名文件夹仅支持单文件资源或恰好选择 1 个文件，请取消多选或关闭同名文件夹")
	}
	wrapFolderName := ""
	if req.WrapFolder {
		// 261 L-6 + 265: the display name may contain any title text, but the
		// same-name folder is a filesystem folder on the remote side, so it is
		// validated separately before any remote request. An explicit
		// wrap_folder_name (derived from the selected file name) wins; older
		// clients that only send name keep the historical fallback.
		folderCandidate := req.WrapFolderName
		if strings.TrimSpace(folderCandidate) == "" {
			folderCandidate = name
		}
		validated, folderErr := validateWrapFolderName(folderCandidate)
		if folderErr != nil {
			s.mu.Unlock()
			return PublicJob{}, false, httpsrv.ErrHTTP(http.StatusBadRequest, folderErr.Error())
		}
		wrapFolderName = validated
	}
	// Display name: keep the historical trim/fallback/200-char bound (rune-safe).
	name = truncateNameRunes(name)
	key := idempotencyKey(btih, selection, targetDir, wrapFolderName)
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
	if wrapFolderName != "" {
		body["wrap_folder_name"] = wrapFolderName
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

	if active && !cfg.connected() {
		s.mu.Lock()
		if current := s.jobs[id]; current != nil {
			current.PollError = "未连接光鸭，无法刷新作业"
			current.UpdatedAt = nowUnix(s.deps.Now)
			s.saveJobsLocked()
		}
		s.mu.Unlock()
		return PublicJob{}, httpsrv.ErrHTTP(http.StatusForbidden, "请先连接光鸭")
	}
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
	if !cfg.connected() {
		return PublicJob{}, httpsrv.ErrHTTP(http.StatusForbidden, "请先连接光鸭")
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
	if !cfg.connected() {
		return PublicJob{}, httpsrv.ErrHTTP(http.StatusForbidden, "请先连接光鸭")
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
	return s.jobsLockedList()
}

func (s *Service) jobsLockedList() []PublicJob {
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

// RefreshActiveJobs queries the download service once for every locally
// tracked non-terminal job (the list page's timely-sync path). Terminal jobs
// are never contacted. Per-job poll failures are recorded as transient
// PollError only; the local list is still returned.
func (s *Service) RefreshActiveJobs(ctx context.Context) []PublicJob {
	s.pollMu.Lock()
	updated := s.refreshActiveOnce(ctx)
	s.pollMu.Unlock()
	for _, id := range updated {
		s.maybeAutoScrape(ctx, id)
	}
	return s.Jobs()
}

func (s *Service) refreshActiveOnce(ctx context.Context) []string {
	s.mu.Lock()
	cfg := s.cfg
	client := s.client
	activeIDs := make([]string, 0)
	if cfg.Enabled && cfg.connected() {
		for id, job := range s.jobs {
			if job.Status != statusLocalDone && job.Status != statusFailed && job.Status != statusCancelled {
				activeIDs = append(activeIDs, id)
			}
		}
	}
	sort.Strings(activeIDs)
	s.mu.Unlock()
	if len(activeIDs) == 0 {
		return nil
	}
	updated := make([]string, 0, len(activeIDs))
	for _, id := range activeIDs {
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
			updated = append(updated, id)
		}
		s.mu.Unlock()
	}
	return updated
}

// ClearSkip describes one record that could not be cleared and why.
type ClearSkip struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

// ClearResult is the response of the local-record clear endpoints. It only
// reports JavSP's local job list: no file, remote Guangyapan job, scrape task
// or history evidence is touched.
type ClearResult struct {
	Cleared []string    `json:"cleared"`
	Skipped []ClearSkip `json:"skipped"`
	Jobs    []PublicJob `json:"jobs"`
}

// clearBlockReason protects active and recovery-sensitive records: only
// terminal local records without a pending scrape reconciliation may be
// removed.
func clearBlockReason(job *Job) string {
	switch job.Status {
	case statusLocalDone, statusFailed, statusCancelled:
	default:
		return "活动或未结束的下载作业不能清除（当前阶段：" + stageLabel(job.Status, job.Scrape) + "）"
	}
	switch job.Scrape.Status {
	case scrapeSubmitting:
		return "该作业的刮削提交结果尚未确认，不能清除；请先核对并恢复刮削状态"
	case scrapeNeedsReview:
		return "该作业的刮削待核对，不能清除；请先核对并恢复刮削状态"
	}
	return ""
}

// ClearJob removes exactly one terminal local job record.
func (s *Service) ClearJob(id string) (ClearResult, *httpsrv.HTTPError) {
	id = strings.TrimSpace(id)
	if id == "" {
		return ClearResult{}, httpsrv.ErrHTTP(http.StatusBadRequest, "缺少下载作业 ID")
	}
	s.mu.Lock()
	job := s.jobs[id]
	if job == nil {
		s.mu.Unlock()
		return ClearResult{}, httpsrv.ErrHTTP(http.StatusNotFound, "下载作业不存在")
	}
	if reason := clearBlockReason(job); reason != "" {
		s.mu.Unlock()
		return ClearResult{}, httpsrv.ErrHTTP(http.StatusConflict, reason)
	}
	delete(s.jobs, id)
	if err := s.saveJobsErrLocked(); err != nil {
		s.jobs[id] = job
		s.mu.Unlock()
		return ClearResult{}, httpsrv.ErrHTTP(http.StatusInternalServerError, "保存下载任务记录失败")
	}
	result := ClearResult{
		Cleared: []string{id},
		Skipped: []ClearSkip{},
		Jobs:    s.jobsLockedList(),
	}
	s.mu.Unlock()
	return result, nil
}

// ClearJobs removes terminal local job records. With explicit ids only those
// records are attempted; otherwise every clearable record is removed. Active
// and recovery-protected records are reported in Skipped and never removed.
func (s *Service) ClearJobs(ids []string) (ClearResult, *httpsrv.HTTPError) {
	if len(ids) > 1000 {
		return ClearResult{}, httpsrv.ErrHTTP(http.StatusBadRequest, "一次最多清除 1000 条记录")
	}
	s.mu.Lock()
	// A nil slice means "all clearable records"; an explicit empty list
	// ({"ids":[]}) clears nothing instead of unexpectedly clearing everything.
	explicit := ids != nil
	seen := map[string]bool{}
	targets := make([]string, 0)
	if explicit {
		for _, raw := range ids {
			id := strings.TrimSpace(raw)
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			targets = append(targets, id)
		}
		sort.Strings(targets)
	} else {
		for id := range s.jobs {
			targets = append(targets, id)
		}
		sort.Strings(targets)
	}
	cleared := make([]string, 0)
	skipped := make([]ClearSkip, 0)
	removed := map[string]*Job{}
	for _, id := range targets {
		job := s.jobs[id]
		if job == nil {
			if explicit {
				skipped = append(skipped, ClearSkip{ID: id, Reason: "本地任务记录不存在或已清除"})
			}
			continue
		}
		if reason := clearBlockReason(job); reason != "" {
			skipped = append(skipped, ClearSkip{ID: id, Reason: reason})
			continue
		}
		removed[id] = job
		delete(s.jobs, id)
		cleared = append(cleared, id)
	}
	if len(cleared) > 0 {
		if err := s.saveJobsErrLocked(); err != nil {
			for id, job := range removed {
				s.jobs[id] = job
			}
			s.mu.Unlock()
			return ClearResult{}, httpsrv.ErrHTTP(http.StatusInternalServerError, "保存下载任务记录失败")
		}
	}
	result := ClearResult{
		Cleared: cleared,
		Skipped: skipped,
		Jobs:    s.jobsLockedList(),
	}
	s.mu.Unlock()
	return result, nil
}

// PollOnce reconciles every locally tracked active job and runs pending
// automatic scrapes. Poll failures are recorded as transient PollError only.
func (s *Service) PollOnce(ctx context.Context) {
	s.pollMu.Lock()
	defer s.pollMu.Unlock()

	s.mu.Lock()
	if !s.cfg.Enabled || !s.cfg.connected() {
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
			} else if auto && !job.Legacy && (status == scrapeNone || status == scrapeNeedsReview) {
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
				if status == scrapeSubmitting || (auto && !current.Legacy && (status == scrapeNone || status == scrapeNeedsReview)) {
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
			if s.cfg.Enabled && s.cfg.connected() {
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
	enabled := s.cfg.Enabled && s.cfg.connected()
	s.mu.Unlock()
	if enabled {
		s.PollOnce(ctx)
	}
}

func serviceErrToHTTP(err error) *httpsrv.HTTPError {
	svcErr := asServiceError(err)
	if isIntegrationDisabled(svcErr.Status, svcErr.Code, svcErr.Message) {
		return httpsrv.ErrHTTP(http.StatusBadRequest, integrationDisabledMessage)
	}
	switch svcErr.Status {
	case 0:
		return httpsrv.ErrHTTP(http.StatusBadGateway, svcErr.Message)
	case http.StatusUnauthorized, http.StatusForbidden:
		if svcErr.Status == http.StatusForbidden {
			return httpsrv.ErrHTTP(http.StatusBadRequest, "光鸭服务拒绝请求: "+svcErr.Message)
		}
		return httpsrv.ErrHTTP(http.StatusBadGateway, "光鸭连接凭据无效或已失效，请重新连接光鸭")
	case http.StatusBadRequest, http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity:
		return httpsrv.ErrHTTP(http.StatusBadRequest, "光鸭服务: "+svcErr.Message)
	default:
		return httpsrv.ErrHTTP(http.StatusBadGateway, fmt.Sprintf("光鸭服务错误: %s", svcErr.Message))
	}
}
