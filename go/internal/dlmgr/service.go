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

	// ReadJobsFile/WriteJobsFile are test seams for the local job ledger. Nil
	// uses os.ReadFile/atomicWriteJSON.
	ReadJobsFile  func(path string) ([]byte, error)
	WriteJobsFile func(path string, data []byte, perm os.FileMode) error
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

	cfg       Config
	jobs      map[string]*Job
	jobsFault error
	client    *serviceClient
	started   bool
	pending   *pendingPair
	lastPair  *PairSnapshot
	jobGen    map[string]uint64
	inflight  map[string]string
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
		jobGen:   map[string]uint64{},
		inflight: map[string]string{},
	}
	s.mu.Lock()
	migrated := s.loadConfigLocked()
	_ = s.loadJobsLocked()
	if migrated && s.jobsFault == nil {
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
	c.ServiceIdentity = strings.TrimSpace(c.ServiceIdentity)
	if c.ServiceIdentity == "" && c.ServiceURL != "" {
		c.ServiceIdentity = normalizeServiceIdentity(c.ServiceURL)
	}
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

func normalizeServiceIdentity(value string) string {
	return strings.ToLower(strings.TrimRight(strings.TrimSpace(value), "/"))
}

// currentServiceIdentityLocked returns the stable identity of the paired
// service (service-issued id when present, otherwise the normalized URL).
func (s *Service) currentServiceIdentityLocked() string {
	if id := normalizeServiceIdentity(s.cfg.ServiceIdentity); id != "" {
		return id
	}
	if s.cfg.ServiceURL != "" {
		return normalizeServiceIdentity(s.cfg.ServiceURL)
	}
	return ""
}

func (s *Service) jobForeignLocked(job *Job) bool {
	current := s.currentServiceIdentityLocked()
	if current == "" || strings.TrimSpace(job.ServiceIdentity) == "" {
		return false
	}
	return normalizeServiceIdentity(job.ServiceIdentity) != current
}

func (s *Service) jobUnownedLocked(job *Job) bool {
	current := s.currentServiceIdentityLocked()
	return current != "" && strings.TrimSpace(job.ServiceIdentity) == ""
}

func (s *Service) jobOwnedLocked(job *Job) bool {
	return !s.jobForeignLocked(job) && !s.jobUnownedLocked(job)
}

func (s *Service) bumpJobGenLocked(id string) uint64 {
	if s.jobGen == nil {
		s.jobGen = map[string]uint64{}
	}
	s.jobGen[id]++
	return s.jobGen[id]
}

func (s *Service) currentJobGenLocked(id string) uint64 {
	if s.jobGen == nil {
		return 0
	}
	return s.jobGen[id]
}

func (s *Service) setInflightLocked(id, op string) {
	if s.inflight == nil {
		s.inflight = map[string]string{}
	}
	s.inflight[id] = op
}

func (s *Service) clearInflightLocked(id, op string) {
	if s.inflight != nil && s.inflight[id] == op {
		delete(s.inflight, id)
	}
}

func remoteJobID(job *Job) string {
	if job == nil {
		return ""
	}
	if strings.TrimSpace(job.RemoteID) != "" {
		return job.RemoteID
	}
	return job.ID
}

func (s *Service) compatibleExistingJobLocked(existing *Job, identity, key string) bool {
	if existing == nil {
		return false
	}
	if normalizeServiceIdentity(existing.ServiceIdentity) != normalizeServiceIdentity(identity) {
		return false
	}
	return existing.IdempotencyKey == "" || existing.IdempotencyKey == key
}

func (s *Service) inflightOpLocked(id string) string {
	if s.inflight == nil {
		return ""
	}
	return s.inflight[id]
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

func (s *Service) readJobsFile() ([]byte, error) {
	if s.deps.ReadJobsFile != nil {
		return s.deps.ReadJobsFile(s.jobsPath)
	}
	return os.ReadFile(s.jobsPath)
}

// loadJobsLocked loads the local job ledger. Only a genuinely missing file
// initializes an empty ledger; any read or decode error keeps the original
// file untouched and puts the service into a read-only fault state that is
// retried on later writes.
func (s *Service) loadJobsLocked() error {
	raw, err := s.readJobsFile()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			s.jobs = map[string]*Job{}
			s.jobsFault = nil
			return nil
		}
		s.jobsFault = err
		return err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		err := errors.New("下载任务账本文件为空")
		s.jobsFault = err
		return err
	}
	var file jobsFile
	if err := json.Unmarshal(raw, &file); err != nil {
		s.jobsFault = err
		return err
	}
	parsed := make(map[string]*Job, len(file.Jobs))
	for i := range file.Jobs {
		job := file.Jobs[i]
		if strings.TrimSpace(job.ID) == "" {
			continue
		}
		if job.ServiceIdentity == "" && s.cfg.ServiceIdentity != "" {
			// Backfill old records with the last known paired service identity;
			// later switches to another service will isolate them by mismatch.
			job.ServiceIdentity = s.cfg.ServiceIdentity
		}
		if job.Scrape.Status == "" {
			job.Scrape.Status = scrapeNone
		}
		// "submitting" is intentionally kept: reconciliation against tasks.db
		// (stable external_ref + exact file set) decides adopt/补交/待核对.
		if job.Scrape.ExternalRef == "" && job.Scrape.Status == scrapeSubmitting {
			job.Scrape.ExternalRef = job.ID
		}
		parsed[job.ID] = &job
	}
	s.jobs = parsed
	s.jobsFault = nil
	return nil
}

// ensureJobsReadableLocked re-reads the ledger after a read fault; writes stay
// blocked until a successful reload replaces the empty in-memory view.
func (s *Service) ensureJobsReadableLocked() error {
	if s.jobsFault == nil {
		return nil
	}
	return s.loadJobsLocked()
}

func (s *Service) jobsLedgerErrorMessageLocked() string {
	if s.jobsFault == nil {
		return ""
	}
	return "本地下载任务账本读取失败，已进入只读保护；请检查数据目录中的任务账本文件后重试"
}

func (s *Service) saveJobsLocked() {
	_ = s.saveJobsErrLocked()
}

// saveJobsErrLocked persists the local job records atomically (0600) and
// reports failures so destructive operations can roll back instead of
// pretending they succeeded.
func (s *Service) saveJobsErrLocked() error {
	if err := s.ensureJobsReadableLocked(); err != nil {
		return err
	}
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
	data, err := tasks.DumpJSONPretty(jobsFile{Version: 1, Jobs: list})
	if err != nil {
		return err
	}
	if s.deps.WriteJobsFile != nil {
		return s.deps.WriteJobsFile(s.jobsPath, []byte(data), 0o600)
	}
	return tasks.AtomicWriteFile(s.jobsPath, []byte(data), 0o600)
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
	base.LedgerError = s.jobsLedgerErrorMessageLocked()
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
	if err := s.ensureJobsReadableLocked(); err != nil {
		s.mu.Unlock()
		return PublicJob{}, false, httpsrv.ErrHTTP(http.StatusServiceUnavailable, s.jobsLedgerErrorMessageLocked())
	}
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
	identity := s.currentServiceIdentityLocked()
	key := serviceIdempotencyKey(identity, btih, selection, targetDir, wrapFolderName)
	legacyKey := idempotencyKey(btih, selection, targetDir, wrapFolderName)
	for _, existing := range s.jobs {
		if !s.jobOwnedLocked(existing) {
			continue
		}
		if existing.IdempotencyKey != key && existing.IdempotencyKey != legacyKey {
			continue
		}
		if existing.Status == statusCreating {
			s.mu.Unlock()
			return PublicJob{}, false, httpsrv.ErrHTTP(http.StatusConflict, "该磁力任务正在确认提交状态，请稍后刷新任务列表")
		}
		public := s.publicLocked(existing)
		s.mu.Unlock()
		return public, true, nil
	}
	now := nowUnix(s.deps.Now)
	intentID := "pending-" + key[:24]
	intent := &Job{
		ID:              intentID,
		IdempotencyKey:  key,
		Name:            name,
		MagnetHash:      magnetHash(magnet),
		Magnet:          magnet,
		Status:          statusCreating,
		TargetDir:       targetDir,
		Selection:       selection,
		WrapFolderName:  wrapFolderName,
		Scrape:          ScrapeState{Status: scrapeNone},
		ServiceIdentity: identity,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	s.jobs[intentID] = intent
	s.bumpJobGenLocked(intentID)
	if err := s.saveJobsErrLocked(); err != nil {
		delete(s.jobs, intentID)
		s.mu.Unlock()
		return PublicJob{}, false, httpsrv.ErrHTTP(http.StatusServiceUnavailable, "保存下载任务提交意图失败，未提交光鸭，请检查数据目录后重试")
	}
	client := s.client
	s.mu.Unlock()

	body := buildCreateBody(magnet, selection, key, targetDir, name, wrapFolderName)
	svcJob, svcDedup, err := client.createJob(ctx, body)
	if err != nil {
		svcErr := asServiceError(err)
		definitive := svcErr.Status >= 400 && svcErr.Status < 500 && svcErr.Status != http.StatusRequestTimeout && svcErr.Status != http.StatusTooManyRequests
		s.mu.Lock()
		if definitive {
			if current := s.jobs[intentID]; current != nil && current.Status == statusCreating {
				delete(s.jobs, intentID)
				s.bumpJobGenLocked(intentID)
			}
			saveErr := s.saveJobsErrLocked()
			s.mu.Unlock()
			if saveErr != nil {
				return PublicJob{}, false, httpsrv.ErrHTTP(http.StatusServiceUnavailable, "光鸭提交失败且本地提交意图未能清除，请稍后刷新任务列表核对")
			}
			return PublicJob{}, false, serviceErrToHTTP(err)
		}
		if current := s.jobs[intentID]; current != nil && current.Status == statusCreating {
			current.PollError = "提交结果未确认，已保留同步待恢复记录"
			current.UpdatedAt = nowUnix(s.deps.Now)
			s.saveJobsLocked()
		}
		s.mu.Unlock()
		httpErr := serviceErrToHTTP(err)
		return PublicJob{}, false, httpsrv.ErrHTTP(httpErr.Status, httpErr.Detail+"；远端结果未确认，已保留同步待恢复记录（对账标识："+key+"）")
	}

	s.mu.Lock()
	job, saveErr := s.adoptCreatedJobLocked(intentID, key, name, identity, svcJob)
	if saveErr != nil {
		s.mu.Unlock()
		return PublicJob{}, false, httpsrv.ErrHTTP(http.StatusServiceUnavailable, "光鸭已受理作业（对账标识："+svcJob.JobID+"），但本地记录保存失败，状态：同步待恢复，请稍后刷新任务列表核对")
	}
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

func buildCreateBody(magnet string, selection Selection, key, targetDir, name, wrapFolderName string) map[string]any {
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
	return body
}

// adoptCreatedJobLocked moves a persisted create intent to the service job id.
// The final snapshot is persisted before success is reported; if the write
// fails the intent is restored in memory so a later reconciliation can adopt
// the same idempotent remote job.
func (s *Service) adoptCreatedJobLocked(intentID, key, name, identity string, svcJob ServiceJob) (*Job, error) {
	intent := s.jobs[intentID]
	now := nowUnix(s.deps.Now)
	localID := svcJob.JobID
	existing := s.jobs[localID]
	if existing != nil && !s.compatibleExistingJobLocked(existing, identity, key) {
		// A different paired service reused the same remote job id. Keep both
		// records isolated under a deterministic local id bound to this intent.
		localID = svcJob.JobID + "@" + key[:12]
		for existing = s.jobs[localID]; existing != nil && !s.compatibleExistingJobLocked(existing, identity, key); {
			localID += "x"
			existing = s.jobs[localID]
		}
	}
	var previous *Job
	if existing != nil {
		copied := *existing
		previous = &copied
	}
	job := existing
	wasNew := job == nil
	if job == nil {
		job = &Job{
			ID:              localID,
			RemoteID:        svcJob.JobID,
			IdempotencyKey:  key,
			Name:            name,
			Scrape:          ScrapeState{Status: scrapeNone},
			ServiceIdentity: identity,
			CreatedAt:       now,
		}
		s.jobs[job.ID] = job
	}
	if job.RemoteID == "" {
		job.RemoteID = svcJob.JobID
	}
	if job.IdempotencyKey == "" {
		job.IdempotencyKey = key
	}
	if job.Name == "" {
		job.Name = name
	}
	if job.ServiceIdentity == "" {
		job.ServiceIdentity = identity
	}
	if intent != nil {
		if job.MagnetHash == "" {
			job.MagnetHash = intent.MagnetHash
		}
		if job.CreatedAt == 0 {
			job.CreatedAt = intent.CreatedAt
		}
	}
	job.Magnet = ""
	job.Selection = Selection{}
	job.WrapFolderName = ""
	s.applyServiceJobLocked(job, svcJob)
	delete(s.jobs, intentID)
	if err := s.saveJobsErrLocked(); err != nil {
		if wasNew {
			delete(s.jobs, job.ID)
		} else if previous != nil {
			restored := *previous
			s.jobs[localID] = &restored
		}
		if intent != nil {
			s.jobs[intentID] = intent
		}
		return nil, err
	}
	return job, nil
}

// reconcileCreatingJob resolves a persisted create intent by re-submitting the
// exact same idempotency key (Guangyapan deduplicates) and adopting the remote
// job id. It never creates a second distinct job.
func (s *Service) reconcileCreatingJob(ctx context.Context, id string) (PublicJob, *httpsrv.HTTPError) {
	s.mu.Lock()
	job := s.jobs[id]
	if job == nil {
		s.mu.Unlock()
		return PublicJob{}, httpsrv.ErrHTTP(http.StatusNotFound, "下载作业不存在")
	}
	if job.Status != statusCreating {
		public := s.publicLocked(job)
		s.mu.Unlock()
		return public, nil
	}
	if err := s.ensureJobsReadableLocked(); err != nil {
		s.mu.Unlock()
		return PublicJob{}, httpsrv.ErrHTTP(http.StatusServiceUnavailable, s.jobsLedgerErrorMessageLocked())
	}
	cfg := s.cfg
	if !cfg.connected() {
		s.mu.Unlock()
		return PublicJob{}, httpsrv.ErrHTTP(http.StatusForbidden, "请先连接光鸭")
	}
	if !cfg.Enabled {
		s.mu.Unlock()
		return PublicJob{}, httpsrv.ErrHTTP(http.StatusForbidden, "下载管理已关闭")
	}
	if !s.jobOwnedLocked(job) {
		public := s.publicLocked(job)
		s.mu.Unlock()
		return public, httpsrv.ErrHTTP(http.StatusConflict, "该作业不属于当前光鸭服务，无法继续提交")
	}
	if s.inflightOpLocked(id) != "" {
		public := s.publicLocked(job)
		s.mu.Unlock()
		return public, nil
	}
	s.setInflightLocked(id, "create")
	client := s.client
	key := job.IdempotencyKey
	name := job.Name
	identity := s.currentServiceIdentityLocked()
	body := buildCreateBody(job.Magnet, job.Selection, key, job.TargetDir, name, job.WrapFolderName)
	s.mu.Unlock()

	svcJob, _, err := client.createJob(ctx, body)
	s.mu.Lock()
	s.clearInflightLocked(id, "create")
	current := s.jobs[id]
	if current == nil || current.Status != statusCreating {
		s.mu.Unlock()
		return PublicJob{}, httpsrv.ErrHTTP(http.StatusConflict, "作业记录已变更，无法确认提交结果，请刷新列表核对")
	}
	if err != nil {
		svcErr := asServiceError(err)
		current.PollError = "同步待恢复：" + svcErr.Message
		current.UpdatedAt = nowUnix(s.deps.Now)
		httpErr := serviceErrToHTTP(err)
		if status := httpErr.Status; status == http.StatusBadRequest || status == http.StatusForbidden {
			// A definitive rejection means the intent will never succeed.
			delete(s.jobs, id)
			s.bumpJobGenLocked(id)
			s.mu.Unlock()
			return PublicJob{}, httpErr
		}
		s.saveJobsLocked()
		public := s.publicLocked(current)
		s.mu.Unlock()
		return public, httpErr
	}
	adopted, saveErr := s.adoptCreatedJobLocked(id, key, name, identity, svcJob)
	if saveErr != nil {
		s.mu.Unlock()
		return PublicJob{}, httpsrv.ErrHTTP(http.StatusServiceUnavailable, "光鸭已受理作业（对账标识："+svcJob.JobID+"），但本地记录保存失败，状态：同步待恢复，请稍后刷新任务列表核对")
	}
	public := s.publicLocked(adopted)
	s.bumpJobGenLocked(adopted.ID)
	s.mu.Unlock()
	return public, nil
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
	if err := s.ensureJobsReadableLocked(); err != nil {
		s.mu.Unlock()
		return PublicJob{}, httpsrv.ErrHTTP(http.StatusServiceUnavailable, s.jobsLedgerErrorMessageLocked())
	}
	job := s.jobs[id]
	if job == nil {
		s.mu.Unlock()
		return PublicJob{}, httpsrv.ErrHTTP(http.StatusNotFound, "下载作业不存在")
	}
	if job.Status == statusCreating {
		s.mu.Unlock()
		return s.reconcileCreatingJob(ctx, id)
	}
	if !s.jobOwnedLocked(job) {
		s.mu.Unlock()
		return PublicJob{}, httpsrv.ErrHTTP(http.StatusConflict, "该作业不属于当前连接的光鸭服务，无法刷新；可清除归档后重新提交")
	}
	cfg := s.cfg
	client := s.client
	identity := s.currentServiceIdentityLocked()
	gen := s.currentJobGenLocked(id)
	active := job.Status != statusLocalDone && job.Status != statusFailed && job.Status != statusCancelled
	s.mu.Unlock()

	if active && !cfg.connected() {
		s.mu.Lock()
		if current := s.jobs[id]; current == job && s.currentJobGenLocked(id) == gen {
			current.PollError = "未连接光鸭，无法刷新作业"
			current.UpdatedAt = nowUnix(s.deps.Now)
			s.saveJobsLocked()
		} else {
			s.mu.Unlock()
			return PublicJob{}, httpsrv.ErrHTTP(http.StatusConflict, "作业记录已变更，请刷新任务列表")
		}
		s.mu.Unlock()
		return PublicJob{}, httpsrv.ErrHTTP(http.StatusForbidden, "请先连接光鸭")
	}
	remoteID := remoteJobID(job)
	if active && cfg.Enabled {
		svc, err := client.getJob(ctx, remoteID)
		if err != nil {
			s.mu.Lock()
			if current := s.jobs[id]; current == job && s.currentJobGenLocked(id) == gen && s.currentServiceIdentityLocked() == identity {
				current.PollError = asServiceError(err).Message
				s.saveJobsLocked()
			}
			s.mu.Unlock()
			return PublicJob{}, serviceErrToHTTP(err)
		}
		s.mu.Lock()
		applied := false
		if current := s.jobs[id]; current == job && s.currentJobGenLocked(id) == gen && s.currentServiceIdentityLocked() == identity && s.inflightOpLocked(id) == "" {
			s.applyServiceJobLocked(current, svc)
			current.PollError = ""
			saveErr := s.saveJobsErrLocked()
			if saveErr != nil {
				public := s.publicLocked(current)
				s.mu.Unlock()
				return public, httpsrv.ErrHTTP(http.StatusServiceUnavailable, "保存下载任务记录失败")
			}
			applied = true
		}
		s.mu.Unlock()
		if !applied {
			// A late GET must never roll back a newer cancel/retry/clear. Return
			// the current record (or a conflict if it disappeared).
			s.mu.Lock()
			current := s.jobs[id]
			if current == nil {
				s.mu.Unlock()
				return PublicJob{}, httpsrv.ErrHTTP(http.StatusConflict, "作业记录已清除或变更，请刷新任务列表核对")
			}
			public := s.publicLocked(current)
			s.mu.Unlock()
			return public, nil
		}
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

// RetryJob proxies a failed job retry to the download service. The job is
// marked in-flight before the remote call so record clearing skips it, and the
// response checks the record generation before applying anything.
func (s *Service) RetryJob(ctx context.Context, id string) (PublicJob, *httpsrv.HTTPError) {
	s.mu.Lock()
	if err := s.ensureJobsReadableLocked(); err != nil {
		s.mu.Unlock()
		return PublicJob{}, httpsrv.ErrHTTP(http.StatusServiceUnavailable, s.jobsLedgerErrorMessageLocked())
	}
	job := s.jobs[id]
	if job == nil {
		s.mu.Unlock()
		return PublicJob{}, httpsrv.ErrHTTP(http.StatusNotFound, "下载作业不存在")
	}
	cfg := s.cfg
	if !cfg.connected() {
		s.mu.Unlock()
		return PublicJob{}, httpsrv.ErrHTTP(http.StatusForbidden, "请先连接光鸭")
	}
	if !cfg.Enabled {
		s.mu.Unlock()
		return PublicJob{}, httpsrv.ErrHTTP(http.StatusForbidden, "下载管理已关闭")
	}
	if !s.jobOwnedLocked(job) {
		s.mu.Unlock()
		return PublicJob{}, httpsrv.ErrHTTP(http.StatusConflict, "该作业不属于当前连接的光鸭服务，无法重试；可清除归档后重新提交")
	}
	if job.Status == statusCreating {
		s.mu.Unlock()
		return PublicJob{}, httpsrv.ErrHTTP(http.StatusConflict, "该作业正在确认提交状态，请稍后刷新任务列表")
	}
	if op := s.inflightOpLocked(id); op != "" {
		s.mu.Unlock()
		return PublicJob{}, httpsrv.ErrHTTP(http.StatusConflict, "该作业正在处理中（"+op+"），请稍候再试")
	}
	identity := s.currentServiceIdentityLocked()
	gen := s.bumpJobGenLocked(id)
	s.setInflightLocked(id, "retry")
	client := s.client
	s.mu.Unlock()

	svc, err := client.retryJob(ctx, remoteJobID(job))
	if err != nil {
		s.mu.Lock()
		s.clearInflightLocked(id, "retry")
		s.mu.Unlock()
		return PublicJob{}, serviceErrToHTTP(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clearInflightLocked(id, "retry")
	current := s.jobs[id]
	if current != job || s.currentJobGenLocked(id) != gen || s.currentServiceIdentityLocked() != identity {
		return PublicJob{}, httpsrv.ErrHTTP(http.StatusConflict, "作业记录已变更或清除，无法确认重试结果，请刷新任务列表核对")
	}
	s.applyServiceJobLocked(current, svc)
	if current.Scrape.Status == scrapeFailed {
		current.Scrape = ScrapeState{Status: scrapeNone}
	}
	current.PollError = ""
	s.bumpJobGenLocked(id)
	if err := s.saveJobsErrLocked(); err != nil {
		public := s.publicLocked(current)
		return public, httpsrv.ErrHTTP(http.StatusServiceUnavailable, "保存下载任务记录失败")
	}
	return s.publicLocked(current), nil
}

// CancelJob proxies a cancel request to the download service.
func (s *Service) CancelJob(ctx context.Context, id string) (PublicJob, *httpsrv.HTTPError) {
	s.mu.Lock()
	if err := s.ensureJobsReadableLocked(); err != nil {
		s.mu.Unlock()
		return PublicJob{}, httpsrv.ErrHTTP(http.StatusServiceUnavailable, s.jobsLedgerErrorMessageLocked())
	}
	job := s.jobs[id]
	if job == nil {
		s.mu.Unlock()
		return PublicJob{}, httpsrv.ErrHTTP(http.StatusNotFound, "下载作业不存在")
	}
	cfg := s.cfg
	if !cfg.connected() {
		s.mu.Unlock()
		return PublicJob{}, httpsrv.ErrHTTP(http.StatusForbidden, "请先连接光鸭")
	}
	if !cfg.Enabled {
		s.mu.Unlock()
		return PublicJob{}, httpsrv.ErrHTTP(http.StatusForbidden, "下载管理已关闭")
	}
	if !s.jobOwnedLocked(job) {
		s.mu.Unlock()
		return PublicJob{}, httpsrv.ErrHTTP(http.StatusConflict, "该作业不属于当前连接的光鸭服务，无法取消；可清除归档后重新提交")
	}
	if job.Status == statusCreating {
		s.mu.Unlock()
		return PublicJob{}, httpsrv.ErrHTTP(http.StatusConflict, "该作业正在确认提交状态，请稍后刷新任务列表")
	}
	if op := s.inflightOpLocked(id); op != "" {
		s.mu.Unlock()
		return PublicJob{}, httpsrv.ErrHTTP(http.StatusConflict, "该作业正在处理中（"+op+"），请稍候再试")
	}
	identity := s.currentServiceIdentityLocked()
	gen := s.bumpJobGenLocked(id)
	s.setInflightLocked(id, "cancel")
	client := s.client
	s.mu.Unlock()

	svc, err := client.cancelJob(ctx, remoteJobID(job))
	if err != nil {
		s.mu.Lock()
		s.clearInflightLocked(id, "cancel")
		s.mu.Unlock()
		return PublicJob{}, serviceErrToHTTP(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clearInflightLocked(id, "cancel")
	current := s.jobs[id]
	if current != job || s.currentJobGenLocked(id) != gen || s.currentServiceIdentityLocked() != identity {
		return PublicJob{}, httpsrv.ErrHTTP(http.StatusConflict, "作业记录已变更或清除，无法确认取消结果，请刷新任务列表核对")
	}
	s.applyServiceJobLocked(current, svc)
	s.bumpJobGenLocked(id)
	if err := s.saveJobsErrLocked(); err != nil {
		public := s.publicLocked(current)
		return public, httpsrv.ErrHTTP(http.StatusServiceUnavailable, "保存下载任务记录失败")
	}
	return s.publicLocked(current), nil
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

// applyServiceResponseLocked applies a remote job snapshot only when the
// record instance, generation and service identity are unchanged and no
// retry/cancel is in flight. It returns false when a late response must be
// discarded.
func (s *Service) applyServiceResponseLocked(id string, job *Job, gen uint64, identity string, svc ServiceJob) bool {
	current := s.jobs[id]
	if current == nil || current != job || s.currentJobGenLocked(id) != gen || s.currentServiceIdentityLocked() != identity {
		return false
	}
	if s.inflightOpLocked(id) != "" {
		return false
	}
	s.applyServiceJobLocked(current, svc)
	current.PollError = ""
	s.saveJobsLocked()
	return true
}

func (s *Service) refreshActiveOnce(ctx context.Context) []string {
	s.mu.Lock()
	if s.jobsFault != nil {
		s.mu.Unlock()
		return nil
	}
	cfg := s.cfg
	client := s.client
	identity := s.currentServiceIdentityLocked()
	activeIDs := make([]string, 0)
	if cfg.Enabled && cfg.connected() {
		for id, job := range s.jobs {
			if job.Status == statusCreating || (job.Status != statusLocalDone && job.Status != statusFailed && job.Status != statusCancelled) {
				if !s.jobOwnedLocked(job) {
					continue
				}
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
		s.mu.Lock()
		job := s.jobs[id]
		if job == nil || !s.jobOwnedLocked(job) {
			s.mu.Unlock()
			continue
		}
		if job.Status == statusCreating {
			s.mu.Unlock()
			if _, httpErr := s.reconcileCreatingJob(ctx, id); httpErr == nil {
				updated = append(updated, id)
			}
			continue
		}
		if job.Status == statusLocalDone || job.Status == statusFailed || job.Status == statusCancelled || s.inflightOpLocked(id) != "" {
			s.mu.Unlock()
			continue
		}
		gen := s.currentJobGenLocked(id)
		remoteID := remoteJobID(job)
		s.mu.Unlock()
		svc, err := client.getJob(ctx, remoteID)
		if err != nil {
			s.mu.Lock()
			current := s.jobs[id]
			if current == job && s.currentJobGenLocked(id) == gen && s.currentServiceIdentityLocked() == identity && s.inflightOpLocked(id) == "" {
				current.PollError = asServiceError(err).Message
				current.UpdatedAt = nowUnix(s.deps.Now)
				s.saveJobsLocked()
			}
			s.mu.Unlock()
			continue
		}
		s.mu.Lock()
		if s.applyServiceResponseLocked(id, job, gen, identity, svc) {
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

// clearBlockReasonLocked protects active and recovery-sensitive records:
// terminal records without a pending scrape reconciliation may be removed, and
// records belonging to another (or an unowned) service may be explicitly
// archived so a service switch does not leave undeletable active rows.
func (s *Service) clearBlockReasonLocked(job *Job) string {
	switch job.Scrape.Status {
	case scrapeSubmitting:
		return "该作业的刮削提交结果尚未确认，不能清除；请先核对并恢复刮削状态"
	case scrapeNeedsReview:
		return "该作业的刮削待核对，不能清除；请先核对并恢复刮削状态"
	}
	switch job.Status {
	case statusLocalDone, statusFailed, statusCancelled:
		return ""
	}
	if s.jobForeignLocked(job) || s.jobUnownedLocked(job) {
		return ""
	}
	return "活动或未结束的下载作业不能清除（当前阶段：" + stageLabel(job.Status, job.Scrape) + "）"
}

// ClearJob removes exactly one terminal local job record.
func (s *Service) ClearJob(id string) (ClearResult, *httpsrv.HTTPError) {
	id = strings.TrimSpace(id)
	if id == "" {
		return ClearResult{}, httpsrv.ErrHTTP(http.StatusBadRequest, "缺少下载作业 ID")
	}
	s.mu.Lock()
	if err := s.ensureJobsReadableLocked(); err != nil {
		s.mu.Unlock()
		return ClearResult{}, httpsrv.ErrHTTP(http.StatusServiceUnavailable, s.jobsLedgerErrorMessageLocked())
	}
	job := s.jobs[id]
	if job == nil {
		s.mu.Unlock()
		return ClearResult{}, httpsrv.ErrHTTP(http.StatusNotFound, "下载作业不存在")
	}
	if op := s.inflightOpLocked(id); op != "" {
		s.mu.Unlock()
		return ClearResult{}, httpsrv.ErrHTTP(http.StatusConflict, "该作业正在处理中（"+op+"），暂时不能清除，请稍后再试")
	}
	if reason := s.clearBlockReasonLocked(job); reason != "" {
		s.mu.Unlock()
		return ClearResult{}, httpsrv.ErrHTTP(http.StatusConflict, reason)
	}
	delete(s.jobs, id)
	s.bumpJobGenLocked(id)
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
	if err := s.ensureJobsReadableLocked(); err != nil {
		s.mu.Unlock()
		return ClearResult{}, httpsrv.ErrHTTP(http.StatusServiceUnavailable, s.jobsLedgerErrorMessageLocked())
	}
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
		if op := s.inflightOpLocked(id); op != "" {
			skipped = append(skipped, ClearSkip{ID: id, Reason: "该作业正在处理中（" + op + "），暂时不能清除"})
			continue
		}
		if reason := s.clearBlockReasonLocked(job); reason != "" {
			skipped = append(skipped, ClearSkip{ID: id, Reason: reason})
			continue
		}
		removed[id] = job
		delete(s.jobs, id)
		s.bumpJobGenLocked(id)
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
	if s.jobsFault == nil && (!s.cfg.Enabled || !s.cfg.connected()) {
		s.mu.Unlock()
		return
	}
	if s.jobsFault != nil {
		s.mu.Unlock()
		return
	}
	var activeIDs []string
	var reconcileIDs []string
	auto := s.cfg.AutoScrape && s.deps.SubmitScan != nil
	for id, job := range s.jobs {
		if !s.jobOwnedLocked(job) {
			continue
		}
		if job.Status == statusCreating {
			activeIDs = append(activeIDs, id)
			continue
		}
		status := job.Scrape.Status
		switch job.Status {
		case statusLocalDone:
			if status == scrapeSubmitting {
				reconcileIDs = append(reconcileIDs, id)
			} else if !job.Legacy && (status == scrapeNone || status == scrapeNeedsReview) && (auto || job.Scrape.ManualPending) {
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
	sort.Strings(activeIDs)
	s.mu.Unlock()

	for _, id := range activeIDs {
		s.mu.Lock()
		job := s.jobs[id]
		if job == nil || !s.jobOwnedLocked(job) {
			s.mu.Unlock()
			continue
		}
		if job.Status == statusCreating {
			s.mu.Unlock()
			if _, httpErr := s.reconcileCreatingJob(ctx, id); httpErr == nil {
				s.mu.Lock()
				if current := s.jobs[id]; current != nil {
					status := current.Scrape.Status
					if current.Status == statusLocalDone && (status == scrapeSubmitting || (auto && !current.Legacy && (status == scrapeNone || status == scrapeNeedsReview))) {
						reconcileIDs = append(reconcileIDs, id)
					}
				}
				s.mu.Unlock()
			}
			continue
		}
		active := job.Status != statusLocalDone && job.Status != statusFailed && job.Status != statusCancelled
		if !active || s.inflightOpLocked(id) != "" {
			s.mu.Unlock()
			continue
		}
		client := s.client
		identity := s.currentServiceIdentityLocked()
		gen := s.currentJobGenLocked(id)
		remoteID := remoteJobID(job)
		s.mu.Unlock()
		svc, err := client.getJob(ctx, remoteID)
		if err != nil {
			s.mu.Lock()
			current := s.jobs[id]
			if current == job && s.currentJobGenLocked(id) == gen && s.currentServiceIdentityLocked() == identity && s.inflightOpLocked(id) == "" {
				current.PollError = asServiceError(err).Message
				current.UpdatedAt = nowUnix(s.deps.Now)
				s.saveJobsLocked()
			}
			s.mu.Unlock()
			continue
		}
		s.mu.Lock()
		if s.applyServiceResponseLocked(id, job, gen, identity, svc) {
			if current := s.jobs[id]; current != nil {
				status := current.Scrape.Status
				if current.Status == statusLocalDone {
					if status == scrapeSubmitting || (auto && !current.Legacy && (status == scrapeNone || status == scrapeNeedsReview)) {
						reconcileIDs = append(reconcileIDs, id)
					}
				} else if (current.Status == statusFailed || current.Status == statusCancelled) && (status == scrapeSubmitting || status == scrapeNeedsReview) {
					reconcileIDs = append(reconcileIDs, id)
				}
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
