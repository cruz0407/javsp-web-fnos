package videorepair

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"javsp-go/internal/mediatime"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// Deps are the deployment and index seams for the repair manager. The web
// layer supplies film lookup/refresh callbacks; the manager never accepts paths
// or commands from HTTP clients.
type Deps struct {
	MediaTimes *mediatime.Resolver
	DataDir    string
	Root       string // explicit trusted deployment root (JAVSP_REPAIR_ROOT)
	// DeployGate is the optional deployment switch parsed from
	// JAVSP_REPAIR_ENABLED: auto (unset, UI policy controls), enabled ("1")
	// or disabled ("0", kill switch). It never starts work by itself.
	DeployGate DeployGate
	// MediaDirs are trusted server-side media root candidates (configured
	// JAVSP_FNOS_MEDIA_DIRS / fnos media_dirs / an existing /video mount).
	// They are never accepted from web requests.
	MediaDirs []string
	// IndexedPaths returns trusted indexed local video paths, used only when
	// no configured media directory is available, to derive a common root.
	IndexedPaths func() []string
	Tools        ToolPaths
	ToolsStatus  *ToolsStatus // test override; nil => real CheckTools
	// CheckTools is an optional test seam for the runtime capability gate;
	// nil uses the Runner's real CheckTools.
	CheckTools func(ctx context.Context) ToolsStatus
	Clock      func() time.Time
	// ResolveFilm maps a film_id to its indexed local video path + aliases.
	ResolveFilm func(ctx context.Context, filmID string) (*FilmTarget, error)
	// RefreshTarget forces a fresh Analyze of the replaced path, updates all
	// aliases in the 322 SQLite cache and returns the persisted verdict.
	RefreshTarget func(ctx context.Context, filmID, targetPath string) (*RefreshResult, error)
	// ReconcilePreview re-binds an owned generated preview state to the
	// verified installed file identity after a successful in-place repair
	// (size/mtime changed, same path). Best effort; it never regenerates,
	// deletes or edits preview.jpg.
	ReconcilePreview func(ctx context.Context, filmID, targetPath string, size, mtimeNS int64) error
	// WaitForScan coordinates with the 322 single-flight scan (fair ordering).
	WaitForScan func(ctx context.Context) error
	// AcquireRepair obtains the shared scan/repair lease before a job claims
	// and returns its release func; held through refresh+cleanup decision.
	AcquireRepair func(ctx context.Context) (func(), error)
}

// FilmTarget is the indexed film -> local path binding.
type FilmTarget struct {
	FilmID  string
	FilmIDs []string
	Path    string
}

// RefreshResult is the safe persisted verdict after re-Analyze.
type RefreshResult struct {
	State       string
	MissingCtts bool
	Risk        bool
	FilmIDs     []string
	Size        int64
	MTimeNS     int64
}

// Manager owns the SQLite queue, worker, file transactions and recovery.
type Manager struct {
	deps       Deps
	runner     *Runner
	fs         *FileSystem
	store      *Store
	storeErr   error
	deployGate DeployGate
	root       string
	rootSource string
	clock      func() time.Time

	toolsMu        sync.RWMutex
	tools          ToolsStatus
	toolsNextCheck time.Time
	toolsCheckMu   sync.Mutex

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	wake   chan struct{}

	// Startup lifecycle (358). Start is non-blocking: the initial tool check
	// and recovery run in startupRecovery while recovering stays true (worker
	// does not claim) and recoveryDone is closed once it finishes or Start
	// returned early. Close cancels and waits via the context and wg.
	recoveryDone chan struct{}
	recoveryOnce sync.Once

	mu           sync.Mutex
	started      bool
	recovering   bool
	closed       bool
	busyJobID    string
	runCancel    context.CancelFunc
	progress     map[string]*JobProgress
	previews     map[string]*PreviewRecord
	recovery     []string
	verifyFail   int
	refreshRetry map[string]time.Time
	lastPolicy   Policy

	// cleanupHashSource is an optional test seam that overrides the whole-file
	// target digest in cleanupJob; production leaves it nil.
	cleanupHashSource func(context.Context, *LockedSource, *RateBucket, func(int64)) (string, int64, error)
	// recoveryHashSource is an optional test seam that overrides the whole-file
	// target digest in startup recovery; production leaves it nil.
	recoveryHashSource func(context.Context, *LockedSource, *RateBucket, func(int64)) (string, int64, error)
	// installedQuickCheck is an optional test seam replacing the ffprobe-based
	// QuickCheck for post-install / recovery verification; production leaves
	// it nil.
	installedQuickCheck func(ctx context.Context, plan *Plan, targetSrc *LockedSource) (*Checks, error)
}

// NewManager constructs the service, opens the store and prepares the
// platform filesystem, but does not start the worker until Start.
func NewManager(deps Deps) *Manager {
	if deps.MediaTimes == nil {
		deps.MediaTimes = mediatime.NewResolver(deps.DataDir)
	}
	if deps.Clock == nil {
		deps.Clock = time.Now
	}
	gate := normalizeDeployGate(deps.DeployGate)
	rootFS, root, rootSource := resolveRootFS(deps)
	m := &Manager{
		deps: deps, deployGate: gate, root: root, rootSource: rootSource,
		clock: deps.Clock, wake: make(chan struct{}, 1), recoveryDone: make(chan struct{}),
		progress: map[string]*JobProgress{}, previews: map[string]*PreviewRecord{},
		refreshRetry: map[string]time.Time{},
	}
	if deps.Tools.FFmpeg == "" && deps.Tools.FFprobe == "" && deps.Tools.Mkvmerge == "" {
		deps.Tools = ResolveToolPaths()
		m.deps.Tools = deps.Tools
	}
	m.runner = NewRunner(deps.Tools, NewPlatformLauncher())
	m.runner.SetPolicy(DefaultPolicy())
	m.fs = rootFS
	m.store, m.storeErr = OpenStore(deps.DataDir)
	if m.store != nil {
		if policy, err := m.store.Policy(); err == nil {
			m.lastPolicy = policy
			m.runner.SetPolicy(policy)
		}
	}
	m.ctx, m.cancel = context.WithCancel(context.Background())
	return m
}

// Start is non-blocking (358): the initial tool check and startup recovery run
// in a background goroutine so the HTTP server and /health can serve while a
// large backup/target digest is still running. Until that goroutine finishes
// Availability reports BUSY, the worker does not claim any job and Snapshot
// reports queue.recovering=true; Close cancels the goroutine and waits for it.
func (m *Manager) Start(ctx context.Context) {
	m.mu.Lock()
	if m.started {
		m.mu.Unlock()
		return
	}
	m.started = true
	m.mu.Unlock()
	if ctx == nil {
		ctx = context.Background()
	}
	if m.store == nil {
		m.setToolsStatus(ToolsStatus{Available: false, ReasonCode: CodeStoreUnavailable, Reason: "修复数据库不可用"})
		m.finishRecovery()
		return
	}
	if m.deployGate == DeployGateForceOff {
		// Explicit deployment kill switch (JAVSP_REPAIR_ENABLED=0): never spawn
		// tools or touch media. Still inspect unfinished commits so the admin
		// sees a warning.
		m.setToolsStatus(ToolsStatus{Available: false, ReasonCode: CodeDeploymentDisabled,
			Reason: "修复功能已被部署端强制禁用（JAVSP_REPAIR_ENABLED=0）"})
		m.inspectPendingWithoutWrites()
		m.finishRecovery()
		m.wg.Add(1)
		go m.workerLoop()
		return
	}
	m.mu.Lock()
	m.recovering = true
	m.mu.Unlock()
	if m.deps.ToolsStatus != nil {
		// Explicit status injection (deployment/tests) needs no probe.
		m.setToolsStatus(*m.deps.ToolsStatus)
	}
	m.wg.Add(1)
	go m.startupRecovery(ctx)
}

// startupRecovery runs the bounded tool check, then startup recovery (which
// may read large files on the strict fallback path), and only starts the
// queue worker after recovery has finished. The context is cancelled by Close.
func (m *Manager) startupRecovery(caller context.Context) {
	defer m.wg.Done()
	ctx, cancel := context.WithCancel(m.ctx)
	defer cancel()
	stop := context.AfterFunc(caller, cancel)
	defer stop()
	defer m.finishRecovery()
	if m.deps.ToolsStatus == nil {
		m.toolsCheckMu.Lock()
		checkCtx, checkCancel := context.WithTimeout(ctx, toolsStartCheckTimeout)
		status := m.runToolsCheck(checkCtx)
		checkCancel()
		if ctx.Err() == nil {
			m.setToolsStatus(status)
		}
		m.toolsCheckMu.Unlock()
	}
	if ctx.Err() != nil {
		return
	}
	m.recoverCommitted(ctx)
	if ctx.Err() != nil {
		return
	}
	m.mu.Lock()
	closed := m.closed
	m.mu.Unlock()
	if closed {
		return
	}
	m.wg.Add(1)
	go m.workerLoop()
}

func (m *Manager) finishRecovery() {
	m.mu.Lock()
	m.recovering = false
	m.mu.Unlock()
	m.recoveryOnce.Do(func() { close(m.recoveryDone) })
}

func (m *Manager) isRecovering() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.recovering
}

func (m *Manager) inspectPendingWithoutWrites() {
	if m.store == nil {
		return
	}
	pending, err := m.store.ListCommitsByPhases("prepared", "backup_ready", "replace_intent", "installed", "post_verified", "verified_installed", "cleanup_intent", "restore_intent")
	if err != nil || len(pending) == 0 {
		return
	}
	m.mu.Lock()
	m.recovery = append(m.recovery, fmt.Sprintf("修复功能已关闭或未启用，但检测到 %d 个未完成提交记录；已停止自动写入，请管理员开启或人工处理", len(pending)))
	m.mu.Unlock()
}

// Close stops claiming, cancels the current pre-commit work, waits for the
// worker, then closes the repair DB and runner (order matches plan §3.2).
func (m *Manager) Close() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	cancel := m.runCancel
	m.mu.Unlock()
	m.cancel()
	if cancel != nil {
		cancel()
	}
	m.wg.Wait()
	if m.store != nil {
		m.store.Close()
	}
	if m.runner != nil {
		m.runner.Close()
	}
}

func (m *Manager) wakeWorker() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

// ---------------------------------------------------------------------------
// Availability / policy / resources / hardware
// ---------------------------------------------------------------------------

// Runtime tool recheck policy. Startup still probes immediately; failures are
// retried at runtime after a short backoff (single-flight, bounded check), and
// healthy results are cached for a longer TTL so normal operation does not
// fork tools repeatedly.
const (
	toolsSuccessTTL          = 30 * time.Second
	toolsFailureBackoff      = 3 * time.Second
	toolsRuntimeCheckTimeout = 6 * time.Second
	toolsStartCheckTimeout   = 10 * time.Second
)

func (m *Manager) toolsRecheckEnabled() bool {
	if m.deps.ToolsStatus != nil && m.deps.CheckTools == nil {
		return false
	}
	return true
}

func (m *Manager) runToolsCheck(ctx context.Context) ToolsStatus {
	if m.deps.CheckTools != nil {
		return m.deps.CheckTools(ctx)
	}
	if m.runner == nil {
		return ToolsStatus{Available: false, ReasonCode: CodeToolUnavailable,
			Reason: "修复工具链未就绪", ReasonKind: ToolFailureStart}
	}
	return m.runner.CheckTools(ctx)
}

func (m *Manager) setToolsStatus(status ToolsStatus) {
	now := m.clock()
	next := now.Add(toolsFailureBackoff)
	if status.Available {
		next = now.Add(toolsSuccessTTL)
	}
	m.toolsMu.Lock()
	m.tools = status
	m.toolsNextCheck = next
	m.toolsMu.Unlock()
}

func (m *Manager) toolsSnapshot() ToolsStatus {
	m.toolsMu.RLock()
	defer m.toolsMu.RUnlock()
	return m.tools
}

// refreshToolsIfNeeded re-runs CheckTools at runtime after the failure
// backoff or success TTL has elapsed. Concurrent callers serialize on
// toolsCheckMu so only one probe runs; the others see the refreshed schedule.
func (m *Manager) refreshToolsIfNeeded() {
	if !m.toolsRecheckEnabled() || m.deployGate == DeployGateForceOff || m.store == nil || m.storeErr != nil {
		return
	}
	if m.ctx != nil && m.ctx.Err() != nil {
		return
	}
	m.toolsCheckMu.Lock()
	defer m.toolsCheckMu.Unlock()
	snapshot := m.toolsSnapshot()
	m.toolsMu.RLock()
	next := m.toolsNextCheck
	m.toolsMu.RUnlock()
	now := m.clock()
	if !next.IsZero() {
		if now.Before(next) {
			return
		}
	} else if snapshot.Available {
		// A directly injected healthy status without a schedule stays fresh.
		return
	}
	parent := m.ctx
	if parent == nil {
		parent = context.Background()
	}
	checkCtx, cancel := context.WithTimeout(parent, toolsRuntimeCheckTimeout)
	fresh := m.runToolsCheck(checkCtx)
	cancel()
	m.setToolsStatus(fresh)
}

// Availability explains whether new repair work is possible right now.
func (m *Manager) Availability() (bool, Code, string) {
	if m.deployGate == DeployGateForceOff {
		return false, CodeDeploymentDisabled, "修复功能已被部署端强制禁用（部署环境变量 JAVSP_REPAIR_ENABLED=0）；如需启用请移除该强制禁用设置"
	}
	if m.store == nil || m.storeErr != nil {
		return false, CodeStoreUnavailable, "修复数据库不可用，需人工恢复"
	}
	if m.isRecovering() {
		return false, CodeBusy, "启动恢复进行中，完成前不接收新任务"
	}
	m.refreshToolsIfNeeded()
	tools := m.toolsSnapshot()
	if !tools.Available {
		if tools.ReasonCode != "" {
			return false, tools.ReasonCode, tools.Reason
		}
		return false, CodeToolUnavailable, "修复工具链未就绪"
	}
	if m.fs == nil {
		return false, CodeRootUnavailable, "未找到可用的媒体根目录"
	}
	if ok, reason, _ := m.fs.Available(); !ok {
		code := m.fs.code
		if code == "" {
			code = rootUnavailableCode(m.fs)
		}
		if reason == "" {
			reason = "修复根目录或平台不可用"
		}
		return false, code, reason
	}
	return true, "", ""
}

// Deployment returns the non-sensitive deployment status for the admin UI:
// the env gate mode and the root source classification (never the path).
func (m *Manager) Deployment() map[string]any {
	return map[string]any{"gate": string(m.deployGate), "root_source": m.rootSource}
}

func CodeRootOrPlatform(kind string) Code {
	if kind == "unconfigured" {
		return CodeRootUnavailable
	}
	return CodePlatformUnsupported
}

// Policy returns the persisted admin policy.
func (m *Manager) Policy() (Policy, error) {
	if m.store == nil {
		return DefaultPolicy(), failf(CodeStoreUnavailable, "修复数据库不可用")
	}
	return m.store.Policy()
}

// Hardware returns the cached capability matrix.
func (m *Manager) Hardware() HWCaps {
	if m.runner == nil {
		return HWCaps{}
	}
	return m.runner.HardwareCaps(context.Background())
}

// Resources returns scheduler capabilities + observed state.
func (m *Manager) Resources() ResourceCapabilities {
	policy, _ := m.Policy()
	caps := m.runner.Capabilities()
	if caps.Summary == "" {
		caps = StubCapabilities(policy)
	}
	return caps
}

// UpdateSettings applies POST /settings with optimistic version + idempotency.
func (m *Manager) UpdateSettings(ctx context.Context, actorID string, req SettingsRequest) (map[string]any, error) {
	if m.store == nil {
		return nil, failf(CodeStoreUnavailable, "修复数据库不可用")
	}
	if err := validateRequestID(req.RequestID); err != nil {
		return nil, err
	}
	payloadHash := hashJSON(req)
	if stored, err := m.store.FindRequest(actorID, req.RequestID); err != nil {
		return nil, err
	} else if stored != nil {
		if stored.Kind != "settings" || stored.PayloadHash != payloadHash {
			return nil, failf(CodeConflict, "相同请求 ID 的内容不一致")
		}
		var out map[string]any
		_ = json.Unmarshal(stored.Response, &out)
		return out, nil
	}
	current, err := m.store.Policy()
	if err != nil {
		return nil, err
	}
	if req.Version != current.Version {
		return nil, failf(CodeConflict, "策略版本已变化，请刷新后重试")
	}
	if req.HardwareEncode != nil && *req.HardwareEncode != "off" {
		return nil, failf(CodeInvalidRequest, "硬件编码转换为可选有损模式，需单独确认与独立验收，本版本请保持 off")
	}
	next := current.Apply(req)
	if err := next.Validate(); err != nil {
		return nil, err
	}
	if err := m.store.UpdatePolicyCAS(current.Version, next, actorID); err != nil {
		return nil, err
	}
	m.runner.SetPolicy(next)
	m.runner.RefreshHardware(ctx)
	if m.store != nil {
		_ = m.store.AddEvent("", actorID, "settings", "updated", 0, 0)
	}
	out := map[string]any{
		"policy":    next,
		"resources": m.Resources(),
		"hardware":  m.Hardware(),
	}
	if err := m.store.SaveRequest(actorID, req.RequestID, "settings", payloadHash, out); err != nil {
		return nil, err
	}
	m.wakeWorker()
	return out, nil
}

func validateRequestID(value string) error {
	value = strings.TrimSpace(value)
	if len(value) < 8 || len(value) > 80 {
		return failf(CodeInvalidRequest, "请求 ID 必须是客户端随机 UUID")
	}
	for _, r := range value {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			continue
		}
		return failf(CodeInvalidRequest, "请求 ID 格式无效")
	}
	return nil
}

func hashJSON(value any) string {
	raw, _ := json.Marshal(value)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// ---------------------------------------------------------------------------
// Preview
// ---------------------------------------------------------------------------

// PreviewItem is the safe per-film preflight summary.
type PreviewItem struct {
	FilmID    string `json:"film_id"`
	Eligible  bool   `json:"eligible"`
	Code      string `json:"code,omitempty"`
	Detail    string `json:"detail,omitempty"`
	Rate      string `json:"rate,omitempty"`
	SizeBytes int64  `json:"size_bytes"`
}

type previewEntry struct {
	FilmID      string
	Relative    string
	RootID      string
	SourceKey   string
	Stat        SourceStat
	FPSNum      int64
	FPSDen      int64
	SizeBytes   int64
	RateText    string
	Eligible    bool
	OriginalIdx int
	Code        string
	Detail      string
}

// PreviewRecord is an in-memory 5-minute preview bound to the admin, selection,
// order, policy and file identities (restart invalidates it).
type PreviewRecord struct {
	ID              string
	ActorID         string
	FilmIDs         []string
	Order           string
	PolicyVersion   int64
	AutoDelete      bool
	RequirePlayback bool
	Items           []PreviewItem
	Entries         []previewEntry
	RequiredBytes   int64
	AvailableBytes  int64
	RetainedBytes   int64
	IdentityHash    string
	ExpiresAt       time.Time
}

// PreviewRequest is POST /preview.
type PreviewRequest struct {
	FilmIDs []string `json:"film_ids"`
	Order   string   `json:"order"`
}

// Preview validates selected film ids using bounded local reads only (no
// full-film decode, no writes) and caches the result for 5 minutes.
func (m *Manager) Preview(ctx context.Context, actorID string, req PreviewRequest) (map[string]any, error) {
	if m.store == nil {
		return nil, failf(CodeStoreUnavailable, "修复数据库不可用")
	}
	if available, code, reason := m.Availability(); !available {
		return nil, failf(code, "%s", reason)
	}
	if len(req.FilmIDs) == 0 || len(req.FilmIDs) > 20 {
		return nil, failf(CodeInvalidRequest, "每次选择 1–20 个影片")
	}
	order := req.Order
	if order == "" {
		order = "selected"
	}
	switch order {
	case "selected", "small_first", "rate_group":
	default:
		return nil, failf(CodeInvalidRequest, "排序方式不受支持")
	}
	seen := map[string]bool{}
	ids := make([]string, 0, len(req.FilmIDs))
	for _, id := range req.FilmIDs {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil, failf(CodeInvalidRequest, "没有有效影片 ID")
	}
	policy, err := m.store.Policy()
	if err != nil {
		return nil, err
	}
	entries := make([]previewEntry, 0, len(ids))
	for idx, filmID := range ids {
		entry := previewEntry{FilmID: filmID, OriginalIdx: idx}
		target, rerr := m.resolveFilmTarget(ctx, filmID)
		if rerr == nil {
			rel, relErr := m.relativeUnderRoot(target.Path)
			if relErr != nil {
				rerr = relErr
			} else {
				entry.Relative = rel
				entry.RootID = m.fs.RootID()
				entry.Stat = statFromInfoMust(target.Path)
				entry.SourceKey = sourceKeyForPath(target.Path, entry.Stat)
				src, oerr := NewSourceFromPath(target.Path, extFromPath(target.Path))
				if oerr != nil {
					rerr = oerr
				} else {
					plan, perr := m.runner.Probe(ctx, src)
					src.Close()
					if plan != nil {
						entry.RateText = plan.RateText
						entry.FPSNum = plan.Rate.Num
						entry.FPSDen = plan.Rate.Den
						entry.SizeBytes = plan.SizeBytes
					}
					if perr != nil {
						rerr = perr
					} else {
						entry.Eligible = true
					}
				}
			}
		}
		if rerr != nil {
			entry.Eligible = false
			entry.Code = string(CodeOf(rerr))
			entry.Detail = DetailOf(rerr)
			if entry.RateText == "" && entry.Code != "" {
				entry.RateText = ""
			}
		}
		entries = append(entries, entry)
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if !entries[i].Eligible || !entries[j].Eligible {
			if entries[i].Eligible != entries[j].Eligible {
				return entries[i].Eligible
			}
			return entries[i].OriginalIdx < entries[j].OriginalIdx
		}
		if order == "small_first" {
			if entries[i].SizeBytes != entries[j].SizeBytes {
				return entries[i].SizeBytes < entries[j].SizeBytes
			}
		} else if order == "rate_group" {
			if entries[i].RateText != entries[j].RateText {
				return entries[i].RateText < entries[j].RateText
			}
			if entries[i].SizeBytes != entries[j].SizeBytes {
				return entries[i].SizeBytes < entries[j].SizeBytes
			}
		}
		return entries[i].OriginalIdx < entries[j].OriginalIdx
	})
	items := make([]PreviewItem, 0, len(entries))
	for _, entry := range entries {
		item := PreviewItem{FilmID: entry.FilmID, Eligible: entry.Eligible, SizeBytes: entry.SizeBytes}
		if entry.Eligible {
			item.Rate = entry.RateText
		} else {
			item.Code = entry.Code
			item.Detail = entry.Detail
		}
		items = append(items, item)
	}
	var peak, cumulative int64
	for _, entry := range entries {
		if !entry.Eligible {
			continue
		}
		budget := repairBudgetBytes(entry.SizeBytes, policy.ReserveGiB)
		// A quick check alone never authorizes deleting the original backup.
		peak = max(peak, cumulative+budget)
		cumulative += entry.SizeBytes
	}
	available, _, ferr := m.fs.FreeSpace()
	if ferr != nil {
		available = 0
	}
	retained := m.retainedBackupBytes()
	preview := &PreviewRecord{
		ID: newID("p"), ActorID: actorID, FilmIDs: ids, Order: order,
		PolicyVersion: policy.Version, AutoDelete: policy.AutoDeleteVerifiedBackup,
		RequirePlayback: policy.RequirePlayback, Items: items, Entries: entries,
		RequiredBytes: peak, AvailableBytes: available, RetainedBytes: retained,
		ExpiresAt: m.clock().Add(5 * time.Minute),
	}
	preview.IdentityHash = previewIdentityHash(entries)
	m.mu.Lock()
	m.prunePreviewsLocked()
	m.previews[preview.ID] = preview
	m.mu.Unlock()
	return map[string]any{
		"preview_id": preview.ID, "expires_at": preview.ExpiresAt.Format(time.RFC3339), "items": items,
		"required_bytes": peak, "available_bytes": available, "retained_bytes": retained,
		"auto_delete_verified_backup": policy.AutoDeleteVerifiedBackup,
		"require_playback":            policy.RequirePlayback,
		"policy_version":              policy.Version,
	}, nil
}

func sourceKeyForPath(path string, stat SourceStat) string {
	if stat.Ino != 0 || stat.Dev != 0 {
		return fmt.Sprintf("dev:%d:ino:%d", stat.Dev, stat.Ino)
	}
	sum := sha256.Sum256([]byte(path))
	return "path:" + hex.EncodeToString(sum[:8])
}

func previewIdentityHash(entries []previewEntry) string {
	h := sha256.New()
	for _, e := range entries {
		fmt.Fprintf(h, "%s|%s|%d|%d|%d|%d|%v\n", e.FilmID, e.Relative, e.Stat.Dev, e.Stat.Ino, e.Stat.Size, e.Stat.MTimeNS, e.Eligible)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (m *Manager) prunePreviewsLocked() {
	now := m.clock()
	for id, p := range m.previews {
		if now.After(p.ExpiresAt) {
			delete(m.previews, id)
		}
	}
	if len(m.previews) > 64 {
		for id := range m.previews {
			delete(m.previews, id)
			if len(m.previews) <= 48 {
				break
			}
		}
	}
}

func (m *Manager) retainedBackupBytes() int64 {
	if m.store == nil {
		return 0
	}
	rows, err := m.store.CommitRowsWithBackup()
	if err != nil {
		return 0
	}
	var total int64
	for _, row := range rows {
		if row.BackupState == "ready" || row.BackupState == "cleanup_failed" || row.BackupState == "cleanup_intent" {
			total += row.BackupBytes
		}
	}
	return total
}

func (m *Manager) resolveFilmTarget(ctx context.Context, filmID string) (*FilmTarget, error) {
	if m.deps.ResolveFilm == nil {
		return nil, failf(CodeStoreUnavailable, "未配置影片库索引查询")
	}
	target, err := m.deps.ResolveFilm(ctx, filmID)
	if err != nil {
		return nil, err
	}
	if target == nil || strings.TrimSpace(target.Path) == "" {
		return nil, failf(CodeNotFound, "未找到该影片的本地视频")
	}
	if strings.TrimSpace(m.root) == "" {
		return nil, failf(CodeRootUnavailable, "未设置修复根目录")
	}
	if _, err := m.relativeUnderRoot(target.Path); err != nil {
		return nil, err
	}
	return target, nil
}

func (m *Manager) relativeUnderRoot(targetPath string) (string, error) {
	root := filepath.Clean(m.root)
	cleanTarget := filepath.Clean(targetPath)
	rel, err := filepath.Rel(root, cleanTarget)
	if err != nil || rel == "." || rel == "" {
		return "", failf(CodeConflict, "目标不在授权修复根目录内")
	}
	if strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return "", failf(CodeConflict, "目标不在授权修复根目录内")
	}
	rel = filepath.ToSlash(rel)
	return validateRelativeMediaPath(rel)
}

func extFromPath(path string) string {
	return strings.ToLower(filepath.Ext(path))
}

func statFromInfoMust(path string) SourceStat {
	info, err := os.Stat(path)
	if err != nil {
		return SourceStat{}
	}
	return statFromInfo(info)
}

// ---------------------------------------------------------------------------
// Batch creation
// ---------------------------------------------------------------------------

// CreateBatchRequest is POST /batches.
type CreateBatchRequest struct {
	RequestID         string   `json:"request_id"`
	PreviewID         string   `json:"preview_id"`
	FilmIDs           []string `json:"film_ids"`
	Order             string   `json:"order"`
	Schedule          string   `json:"schedule"`
	ConfirmBackup     bool     `json:"confirm_backup"`
	ConfirmStopped    bool     `json:"confirm_stopped"`
	ConfirmAutoDelete bool     `json:"confirm_auto_delete"`
	PolicyVersion     int64    `json:"policy_version"`
}

// CreateBatch validates the preview binding, confirmations and policy state,
// then inserts the batch + jobs atomically with idempotency.
func (m *Manager) CreateBatch(ctx context.Context, actorID string, req CreateBatchRequest) (map[string]any, error) {
	if m.store == nil {
		return nil, failf(CodeStoreUnavailable, "修复数据库不可用")
	}
	if err := validateRequestID(req.RequestID); err != nil {
		return nil, err
	}
	payloadHash := hashJSON(req)
	if stored, err := m.store.FindRequest(actorID, req.RequestID); err != nil {
		return nil, err
	} else if stored != nil {
		if stored.Kind != "batch" || stored.PayloadHash != payloadHash {
			return nil, failf(CodeConflict, "相同请求 ID 的内容不一致")
		}
		var out map[string]any
		_ = json.Unmarshal(stored.Response, &out)
		return out, nil
	}
	if available, code, reason := m.Availability(); !available {
		return nil, failf(code, "%s", reason)
	}
	policy, err := m.store.Policy()
	if err != nil {
		return nil, err
	}
	if !policy.Enabled {
		return nil, failf(CodeConflict, "修复队列未启用，请管理员先在转换与修复中心开启")
	}
	order := req.Order
	if order == "" {
		order = "selected"
	}
	schedule := req.Schedule
	if schedule == "" {
		schedule = "now"
	}
	if schedule != "now" && schedule != "window" {
		return nil, failf(CodeInvalidRequest, "调度方式只能为 now 或 window")
	}
	if schedule == "window" && !policy.WindowEnabled {
		return nil, failf(CodeInvalidRequest, "未启用低峰窗口，不能按窗口调度")
	}
	if !req.ConfirmBackup || !req.ConfirmStopped {
		return nil, failf(CodeInvalidRequest, "必须确认备份策略与已停止播放/整理")
	}
	if req.PolicyVersion != 0 && req.PolicyVersion != policy.Version {
		return nil, failf(CodeConflict, "策略已变化，请重新预检")
	}
	m.mu.Lock()
	m.prunePreviewsLocked()
	preview := m.previews[req.PreviewID]
	m.mu.Unlock()
	if preview == nil || preview.ActorID != actorID {
		return nil, failf(CodeStalePreview, "预检已过期或不存在，请重新预检")
	}
	if m.clock().After(preview.ExpiresAt) {
		return nil, failf(CodeStalePreview, "预检已过期，请重新预检")
	}
	if preview.PolicyVersion != policy.Version || preview.Order != order || len(preview.FilmIDs) != len(req.FilmIDs) {
		return nil, failf(CodeStalePreview, "选择、排序或策略已变化，请重新预检")
	}
	for i := range preview.FilmIDs {
		if preview.FilmIDs[i] != req.FilmIDs[i] {
			return nil, failf(CodeStalePreview, "选择已变化，请重新预检")
		}
	}
	if req.ConfirmAutoDelete != preview.AutoDelete {
		return nil, failf(CodeInvalidRequest, "自动删除确认必须与预检策略一致")
	}
	for i := range preview.Entries {
		if !preview.Entries[i].Eligible {
			return nil, failf(CodeStalePreview, "所选集合包含不可修复项，请重新预检")
		}
	}
	// Re-bind file identities before creating the batch.
	for _, entry := range preview.Entries {
		target, rerr := m.resolveFilmTarget(ctx, entry.FilmID)
		if rerr != nil {
			return nil, failf(CodeStalePreview, "影片索引已变化，请重新预检")
		}
		rel, relErr := m.relativeUnderRoot(target.Path)
		if relErr != nil || rel != entry.Relative {
			return nil, failf(CodeStalePreview, "目标文件路径已变化，请重新预检")
		}
		stat := statFromInfoMust(target.Path)
		if stat.Size != entry.Stat.Size || stat.MTimeNS != entry.Stat.MTimeNS || stat.Dev != entry.Stat.Dev || stat.Ino != entry.Stat.Ino {
			return nil, failf(CodeStalePreview, "源文件已变化，请重新预检")
		}
	}
	now := m.clock().UTC().Format(time.RFC3339)
	batchID := newID("b")
	snapshotPolicy := policy
	snapshotPolicy.AutoDeleteVerifiedBackup = preview.AutoDelete && req.ConfirmAutoDelete
	snapshotPolicy.RequirePlayback = preview.RequirePlayback
	snapshotRaw, _ := json.Marshal(snapshotPolicy)
	batch := &BatchRecord{
		ID: batchID, ActorID: actorID, RequestID: req.RequestID, PayloadHash: payloadHash,
		CreatedAt: now, OrderMode: order, Schedule: schedule, PolicySnapshot: string(snapshotRaw),
	}
	jobs := make([]*JobRecord, 0, len(preview.Entries))
	for i, entry := range preview.Entries {
		statRaw, _ := json.Marshal(entry.Stat)
		jobs = append(jobs, &JobRecord{
			ID: newID("j"), BatchID: batchID, Ordinal: i, FilmID: entry.FilmID,
			SourceKey: entry.SourceKey, RootID: entry.RootID, RelativeName: entry.Relative,
			SrcStat: string(statRaw), FPSNum: entry.FPSNum, FPSDen: entry.FPSDen,
			Status: "queued", Attempt: 1, Version: 1, CreatedAt: now, UpdatedAt: now,
			Schedule: schedule, SeedActorID: actorID,
		})
	}
	if err := m.store.CreateBatchAndJobs(batch, jobs); err != nil {
		if CodeOf(err) == CodeActiveJob {
			if existing, ferr := m.store.FindBatchByRequest(actorID, req.RequestID); ferr == nil && existing != nil {
				if existingJons, _, jerr := m.store.ListJobs(existing.ID, "", "", 100); jerr == nil {
					items := make([]map[string]any, 0, len(existingJons))
					for _, j := range existingJons {
						items = append(items, map[string]any{"id": j.ID, "film_id": j.FilmID, "status": j.Status, "code": j.ErrorCode})
					}
					out := map[string]any{"batch_id": existing.ID, "jobs": items}
					_ = m.store.SaveRequest(actorID, req.RequestID, "batch", payloadHash, out)
					return out, nil
				}
			}
		}
		return nil, err
	}
	items := make([]map[string]any, 0, len(jobs))
	for _, j := range jobs {
		items = append(items, map[string]any{"id": j.ID, "film_id": j.FilmID, "status": j.Status, "code": ""})
	}
	out := map[string]any{"batch_id": batchID, "jobs": items}
	_ = m.store.AddEvent("", actorID, "batch", "queued", int64(len(jobs)), int64(len(jobs)))
	if err := m.store.SaveRequest(actorID, req.RequestID, "batch", payloadHash, out); err != nil {
		return nil, err
	}
	m.wakeWorker()
	return out, nil
}

// ---------------------------------------------------------------------------
// Views (GET root / job)
// ---------------------------------------------------------------------------

// JobProgress is the in-memory progress snapshot for one running job.
type JobProgress struct {
	Stage      string
	Done       int64
	Total      int64
	Percent    int
	OverallPct int
	SpeedValue float64
	SpeedUnit  string
	ETA        *int64
	WaitReason string
	UpdatedAt  time.Time
	LastDBPct  int
	LastDBAt   time.Time
}

// JobView is the API projection of a job (no paths/tags/raw output).
type JobView struct {
	ID               string     `json:"id"`
	BatchID          string     `json:"batch_id"`
	FilmID           string     `json:"film_id"`
	Version          int64      `json:"version"`
	Status           string     `json:"status"`
	Stage            string     `json:"stage"`
	StageDone        int64      `json:"stage_done"`
	StageTotal       int64      `json:"stage_total"`
	StagePct         int        `json:"stage_pct"`
	OverallPct       int        `json:"overall_pct"`
	Rate             string     `json:"rate,omitempty"`
	Speed            *SpeedView `json:"speed"`
	ETASeconds       *int64     `json:"eta_seconds"`
	Attempt          int        `json:"attempt"`
	RetryOf          string     `json:"retry_of,omitempty"`
	Code             string     `json:"code"`
	Detail           string     `json:"detail,omitempty"`
	BackupState      string     `json:"backup_state"`
	BackupBytes      int64      `json:"backup_bytes,omitempty"`
	AllowedActions   []string   `json:"allowed_actions"`
	AwaitingPlayback bool       `json:"awaiting_playback,omitempty"`
	CreatedAt        string     `json:"created_at,omitempty"`
	StartedAt        string     `json:"started_at,omitempty"`
	UpdatedAt        string     `json:"updated_at,omitempty"`
	FinishedAt       string     `json:"finished_at,omitempty"`
}

// SpeedView is the EWMA speed display.
type SpeedView struct {
	Value float64 `json:"value"`
	Unit  string  `json:"unit"`
}

// JobDetail is GET /job.
type JobDetail struct {
	Job            JobView        `json:"job"`
	Events         []EventRecord  `json:"events"`
	Checks         map[string]any `json:"checks"`
	Backup         map[string]any `json:"backup"`
	AllowedActions []string       `json:"allowed_actions"`
	Hardware       HWCaps         `json:"hardware,omitempty"`
}

var stageWeights = []struct {
	Stage string
	Start int
	End   int
}{
	{"preflight", 0, 3}, {"extract", 3, 19}, {"rebuild", 19, 39}, {"remux", 39, 65},
	{"verify", 65, 67}, {"output_digest", 67, 75}, {"backing_up", 75, 85}, {"backup_digest", 85, 93}, {"replacing", 93, 95},
	{"post_verify", 95, 97}, {"refresh", 97, 99}, {"cleaning", 99, 100},
}

func stageOverall(stage string, pct int) int {
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	for _, w := range stageWeights {
		if w.Stage == stage {
			return w.Start + (w.End-w.Start)*pct/100
		}
	}
	return 0
}

// stageFromInternal maps Build/Verify stage names to overall weight stages.
func overallForInternal(internal string, pct int) int {
	switch internal {
	case "preflight":
		return stageOverall("preflight", pct)
	case "extract", "rebuild", "remux":
		return stageOverall(internal, pct)
	case "verify", "verify_source", "verify_candidate":
		return stageOverall("verify", pct)
	case "output_digest", "backing_up", "backup_digest":
		return stageOverall(internal, pct)
	case "replacing":
		return stageOverall("replacing", pct)
	case "post_verify", "post_verifying":
		return stageOverall("post_verify", pct)
	case "refresh":
		return stageOverall("refresh", pct)
	case "cleaning":
		return stageOverall("cleaning", pct)
	}
	return 0
}

func (m *Manager) setProgress(jobID, stage string, done, total int64, pct int, unit string) {
	if pct < 0 && total > 0 {
		pct = int(done * 100 / total)
	}
	if pct > 100 {
		pct = 100
	}
	m.mu.Lock()
	p := m.progress[jobID]
	if p == nil {
		p = &JobProgress{}
		m.progress[jobID] = p
	}
	now := m.clock()
	if p.Stage != stage {
		p.Stage = stage
		p.LastDBAt = time.Time{}
	}
	p.Done = done
	p.Total = total
	p.Percent = pct
	p.OverallPct = overallForInternal(stage, pct)
	if p.OverallPct > 99 && p.Stage != "cleaning" {
		p.OverallPct = 99
	}
	p.UpdatedAt = now
	shouldCheckpoint := p.LastDBAt.IsZero() || now.Sub(p.LastDBAt) >= 5*time.Second || absInt(p.Percent-p.LastDBPct) >= 2
	if shouldCheckpoint {
		p.LastDBAt = now
		p.LastDBPct = pct
	}
	m.mu.Unlock()
	if shouldCheckpoint && m.store != nil {
		_, _ = m.store.UpdateJob(jobID, map[string]any{
			"stage": stage, "stage_done": done, "stage_total": total,
		})
	}
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func (m *Manager) clearProgress(jobID string) {
	m.mu.Lock()
	delete(m.progress, jobID)
	m.mu.Unlock()
}

func backupStateOf(commit *CommitRecord) string {
	if commit == nil {
		return "none"
	}
	if commit.BackupState == "" {
		return "none"
	}
	return commit.BackupState
}

func allowedActions(job *JobRecord, commit *CommitRecord, policy Policy) []string {
	actions := []string{}
	switch job.Status {
	case "queued":
		actions = append(actions, "pause", "cancel")
	case "paused":
		actions = append(actions, "resume", "cancel")
	case "running", "verifying", "backing_up":
		actions = append(actions, "cancel")
		if job.Status != "backing_up" {
			actions = append(actions, "pause")
		}
	case "failed", "interrupted", "rolled_back", "cancelled":
		actions = append(actions, "retry")
		if commit != nil && commit.BackupState == "ready" {
			actions = append(actions, "cleanup")
		}
	case "awaiting_playback":
		actions = append(actions, "confirm_playback", "restore")
	case "success_retained":
		actions = append(actions, "restore")
		if commit != nil && commit.BackupState == "ready" {
			actions = append(actions, "cleanup")
		}
	case "cleanup_failed":
		actions = append(actions, "cleanup", "restore")
	case "success":
		// backup already deleted; no restore/cleanup.
	case "needs_attention":
		if commit != nil && (commit.BackupState == "ready" || commit.BackupState == "cleanup_unknown") {
			actions = append(actions, "restore")
		}
	}
	if job.Status == "refresh_pending" {
		actions = append(actions, "retry_refresh")
	}
	return actions
}

func (m *Manager) jobView(job *JobRecord) JobView {
	policy, _ := m.Policy()
	commit, _ := m.store.GetCommit(job.ID)
	m.mu.Lock()
	prog := m.progress[job.ID]
	var snap JobProgress
	if prog != nil {
		snap = *prog
	}
	m.mu.Unlock()
	view := JobView{
		ID: job.ID, BatchID: job.BatchID, FilmID: job.FilmID, Version: job.Version,
		Status: job.Status, Stage: job.Stage, StageDone: job.StageDone, StageTotal: job.StageTotal,
		Attempt: job.Attempt, RetryOf: job.RetryOf, Code: job.ErrorCode, Detail: job.ErrorDetail,
		BackupState: backupStateOf(commit), AllowedActions: allowedActions(job, commit, policy),
		AwaitingPlayback: job.AwaitingPlayback,
		CreatedAt:        job.CreatedAt, StartedAt: job.StartedAt, UpdatedAt: job.UpdatedAt, FinishedAt: job.FinishedAt,
	}
	if job.FPSNum > 0 && job.FPSDen > 0 {
		view.Rate = fmt.Sprintf("%d/%d", job.FPSNum, job.FPSDen)
	} else if planRate, ok := rateFromPlanJSON(job.PlanJSON); ok {
		view.Rate = planRate
	}
	if commit != nil {
		view.BackupBytes = commit.BackupBytes
	}
	if snap.Stage != "" {
		view.Stage = snap.Stage
		view.StageDone = snap.Done
		view.StageTotal = snap.Total
		view.StagePct = snap.Percent
		view.OverallPct = snap.OverallPct
		if snap.SpeedUnit != "" {
			view.Speed = &SpeedView{Value: snap.SpeedValue, Unit: snap.SpeedUnit}
		}
		view.ETASeconds = snap.ETA
	} else if job.Stage != "" {
		pct := 0
		if job.StageTotal > 0 {
			pct = int(job.StageDone * 100 / job.StageTotal)
		}
		view.StagePct = pct
		view.OverallPct = overallForInternal(job.Stage, pct)
	}
	if job.Status == "success" || job.Status == "success_retained" || job.Status == "rolled_back" || job.Status == "cleanup_failed" {
		view.OverallPct = 100
	}
	if view.OverallPct > 99 && job.Status != "success" && job.Status != "success_retained" && job.Status != "rolled_back" && job.Status != "cleanup_failed" {
		view.OverallPct = 99
	}
	if view.AllowedActions == nil {
		view.AllowedActions = []string{}
	}
	return view
}

func rateFromPlanJSON(raw string) (string, bool) {
	if raw == "" {
		return "", false
	}
	var plan Plan
	if json.Unmarshal([]byte(raw), &plan) == nil && plan.RateText != "" {
		return plan.RateText, true
	}
	return "", false
}

// Snapshot returns the GET root payload: DB/memory only, never re-probes media.
func (m *Manager) Snapshot(ctx context.Context, actorID, batchID, status, cursor string, limit int) (map[string]any, error) {
	if m.store == nil {
		return nil, failf(CodeStoreUnavailable, "修复数据库不可用")
	}
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	// Sample recovering before Availability: the flag only transitions
	// true -> false, so a request that observes recovering=false also gets an
	// Availability verdict computed after recovery finished.
	m.mu.Lock()
	recovering := m.recovering
	m.mu.Unlock()
	available, code, reason := m.Availability()
	tools := m.toolsSnapshot()
	policy, _ := m.store.Policy()
	batchList, err := m.store.ListBatches(50)
	if err != nil {
		return nil, err
	}
	batchViews := make([]map[string]any, 0, len(batchList))
	for _, b := range batchList {
		counts, _ := m.store.JobStatusCountsByBatch(b.ID)
		batchViews = append(batchViews, map[string]any{
			"id": b.ID, "created_at": b.CreatedAt, "order_mode": b.OrderMode, "schedule": b.Schedule,
			"paused": b.Paused, "cancel_requested": b.CancelRequested, "version": b.Version,
			"counts": counts, "summary": batchSummary(counts),
		})
	}
	jobs, next, err := m.store.ListJobs(batchID, status, cursor, limit)
	if err != nil {
		return nil, err
	}
	jobViews := make([]JobView, 0, len(jobs))
	for _, j := range jobs {
		jobViews = append(jobViews, m.jobView(j))
	}
	queueCounts, _ := m.store.JobStatusCounts()
	active, _ := m.store.CountActiveJobs()
	m.mu.Lock()
	busy := m.busyJobID
	recovery := append([]string(nil), m.recovery...)
	m.mu.Unlock()
	waitReason := ""
	if recovering {
		waitReason = "启动恢复进行中，完成前不领取新任务"
	} else if !available {
		waitReason = reason
	} else if !policy.Enabled {
		waitReason = "修复队列未开启（等待管理员开启）"
	} else if policy.MaxActive == 0 {
		waitReason = "队列已暂停"
	} else if policy.WindowEnabled && !policy.InWindow(m.clock()) {
		waitReason = "不在低峰窗口内：" + policy.WindowDescription()
	} else if busy != "" {
		waitReason = "正在处理队列中的任务"
	} else if queueCounts["queued"] == 0 {
		waitReason = "队列空闲"
	}
	freeBytes, _, _ := m.fs.FreeSpace()
	retainedBytes := m.retainedBackupBytes()
	queue := map[string]any{
		"active": active, "busy_job_id": busy, "counts": queueCounts,
		"wait_reason": waitReason, "window": policy.WindowDescription(),
		"enabled": policy.Enabled, "recovering": recovering, "recovery_notices": recovery,
		"free_bytes": freeBytes, "retained_bytes": retainedBytes,
	}
	return map[string]any{
		"available": available, "reason_code": string(code), "reason": reason,
		"reason_kind": string(tools.ReasonKind), "failed_tool": tools.FailedTool,
		"deployment": m.Deployment(),
		"policy":     policy, "resources": m.Resources(), "hardware": m.Hardware(),
		"queue": queue, "batches": batchViews, "jobs": jobViews, "next_cursor": next,
	}, nil
}

func batchSummary(counts map[string]int) string {
	active := 0
	for _, st := range []string{"queued", "running", "verifying", "backing_up", "replacing", "post_verifying", "refreshing", "cleaning", "restoring", "awaiting_playback"} {
		active += counts[st]
	}
	if active > 0 {
		return "active"
	}
	if counts["failed"] > 0 || counts["cleanup_failed"] > 0 || counts["cleanup_unknown"] > 0 || counts["needs_attention"] > 0 {
		if counts["success"]+counts["success_retained"] > 0 {
			return "partial"
		}
		return "failed"
	}
	if counts["cancelled"] > 0 && counts["success"]+counts["success_retained"] == 0 {
		return "cancelled"
	}
	if counts["success"]+counts["success_retained"] > 0 {
		if counts["skipped"] > 0 || counts["failed"] > 0 {
			return "partial"
		}
		return "completed"
	}
	return "pending"
}

// JobDetail returns GET /job for one job.
func (m *Manager) JobDetail(jobID string) (*JobDetail, error) {
	if m.store == nil {
		return nil, failf(CodeStoreUnavailable, "修复数据库不可用")
	}
	job, err := m.store.GetJob(jobID)
	if err != nil {
		return nil, err
	}
	events, _ := m.store.ListEvents(jobID, 50)
	commit, _ := m.store.GetCommit(jobID)
	view := m.jobView(job)
	checks := map[string]any{}
	rawChecks := job.ChecksJSON
	if rawChecks == "" && commit != nil {
		rawChecks = commit.ChecksJSON
	}
	if rawChecks != "" {
		_ = json.Unmarshal([]byte(rawChecks), &checks)
	}
	backup := map[string]any{"state": "none", "bytes": 0, "retained": false, "restorable": false, "can_cleanup": false}
	if commit != nil {
		backup = map[string]any{
			"state": commit.BackupState, "bytes": commit.BackupBytes,
			"created_at": commit.CreatedAt, "deleted_at": commit.DeletedAt,
			"cleanup_code": commit.CleanupCode, "phase": commit.Phase,
			"postchecked_at": commit.PostCheckedAt,
			"retained":       commit.BackupState != "deleted" && commit.BackupState != "none",
			"restorable":     commit.BackupState == "ready" && (job.Status == "success_retained" || job.Status == "cleanup_failed" || job.Status == "needs_attention" || job.Status == "awaiting_playback" || job.Status == "failed"),
			"can_cleanup":    commit.BackupState == "ready" && slices.Contains(view.AllowedActions, "cleanup"),
		}
	}
	policy, _ := m.Policy()
	_ = policy
	return &JobDetail{
		Job: view, Events: events, Checks: checks, Backup: backup,
		AllowedActions: view.AllowedActions, Hardware: m.Hardware(),
	}, nil
}

// ---------------------------------------------------------------------------
// Clear list records (343)
// ---------------------------------------------------------------------------

// ClearRequest is POST /clear. It only removes terminal list rows that are not
// referenced by retained/recoverable backups; no paths or ids are accepted.
type ClearRequest struct {
	RequestID string `json:"request_id"`
	Confirm   bool   `json:"confirm"`
}

// ClearList removes finished list records (terminal jobs, their events, cleaned
// commits and now-empty batches) while keeping active/queued/unresolved jobs and
// every backup/recovery ledger. It never touches media files, original.bak or
// backup directories, and works even when repair tools/root are unavailable as
// long as the repair database itself is healthy.
func (m *Manager) ClearList(ctx context.Context, actorID string, req ClearRequest) (map[string]any, error) {
	if m.store == nil {
		return nil, failf(CodeStoreUnavailable, "修复数据库不可用")
	}
	if err := validateRequestID(req.RequestID); err != nil {
		return nil, err
	}
	if !req.Confirm {
		return nil, failf(CodeInvalidRequest, "清除列表需要二次确认")
	}
	payloadHash := hashJSON(req)
	if stored, err := m.store.FindRequest(actorID, req.RequestID); err != nil {
		return nil, err
	} else if stored != nil {
		if stored.Kind != "clear" || stored.PayloadHash != payloadHash {
			return nil, failf(CodeConflict, "相同请求 ID 的内容不一致")
		}
		var replay struct {
			OK bool `json:"ok"`
			ClearOutcome
		}
		_ = json.Unmarshal(stored.Response, &replay)
		return clearResponseMap(replay.ClearOutcome), nil
	}
	if !m.deps.MediaTimes.Settled() {
		return nil, failf(CodeStoreUnavailable, "媒体时间交接未完成，保留修复记录")
	}
	outcome, err := m.store.ClearTerminalRecords()
	if err != nil {
		return nil, err
	}
	out := clearResponseMap(outcome)
	_ = m.store.AddEvent("", actorID, "clear", "cleared", int64(outcome.ClearedJobs), int64(outcome.ClearedBatches))
	if err := m.store.SaveRequest(actorID, req.RequestID, "clear", payloadHash, out); err != nil {
		return nil, err
	}
	return out, nil
}

func clearResponseMap(outcome ClearOutcome) map[string]any {
	return map[string]any{
		"ok":           true,
		"cleared_jobs": outcome.ClearedJobs, "cleared_batches": outcome.ClearedBatches,
		"cleared_events": outcome.ClearedEvents,
		"kept_active":    outcome.KeptActive, "kept_backup": outcome.KeptBackup,
		"kept_other": outcome.KeptOther, "remaining_jobs": outcome.RemainingJobs,
	}
}

// ---------------------------------------------------------------------------
// Actions (pause/resume/cancel/retry/restore/cleanup/confirm_playback)
// ---------------------------------------------------------------------------

// ActionRequest is POST /actions.
type ActionRequest struct {
	RequestID string `json:"request_id"`
	Scope     string `json:"scope"`
	ID        string `json:"id"`
	Action    string `json:"action"`
	Version   int64  `json:"version"`
	Confirm   bool   `json:"confirm"`
}

func (m *Manager) Action(ctx context.Context, actorID string, req ActionRequest) (map[string]any, error) {
	if m.store == nil {
		return nil, failf(CodeStoreUnavailable, "修复数据库不可用")
	}
	if err := validateRequestID(req.RequestID); err != nil {
		return nil, err
	}
	payloadHash := hashJSON(req)
	if stored, err := m.store.FindRequest(actorID, req.RequestID); err != nil {
		return nil, err
	} else if stored != nil {
		if stored.Kind != "action" || stored.PayloadHash != payloadHash {
			return nil, failf(CodeConflict, "相同请求 ID 的内容不一致")
		}
		var out map[string]any
		_ = json.Unmarshal(stored.Response, &out)
		return out, nil
	}
	if available, code, reason := m.Availability(); !available {
		return nil, failf(code, "%s", reason)
	}
	var out map[string]any
	var err error
	switch req.Scope {
	case "queue":
		out, err = m.actionQueue(actorID, req)
	case "batch":
		out, err = m.actionBatch(actorID, req)
	case "job":
		out, err = m.actionJob(ctx, actorID, req)
	default:
		return nil, failf(CodeInvalidRequest, "操作范围不受支持")
	}
	if err != nil {
		return nil, err
	}
	_ = m.store.SaveRequest(actorID, req.RequestID, "action", payloadHash, out)
	return out, nil
}

func (m *Manager) actionQueue(actorID string, req ActionRequest) (map[string]any, error) {
	if req.Action != "pause" && req.Action != "resume" {
		return nil, failf(CodeInvalidRequest, "队列只支持暂停/恢复")
	}
	current, err := m.store.Policy()
	if err != nil {
		return nil, err
	}
	if req.Version != 0 && req.Version != current.Version {
		return nil, failf(CodeConflict, "策略版本已变化")
	}
	next := current
	next.Version = current.Version + 1
	if req.Action == "pause" {
		next.MaxActive = 0
	} else {
		next.MaxActive = 1
	}
	if err := m.store.UpdatePolicyCAS(current.Version, next, actorID); err != nil {
		return nil, err
	}
	m.runner.SetPolicy(next)
	m.wakeWorker()
	return map[string]any{"ok": true, "policy": next, "resources": m.Resources()}, nil
}

func (m *Manager) actionBatch(actorID string, req ActionRequest) (map[string]any, error) {
	batch, err := m.store.GetBatch(req.ID)
	if err != nil {
		return nil, err
	}
	if req.Version != 0 && req.Version != batch.Version {
		return nil, failf(CodeConflict, "批次状态已变化，请刷新后重试")
	}
	now := m.clock().UTC().Format(time.RFC3339)
	switch req.Action {
	case "pause", "resume":
		paused := req.Action == "pause"
		if err := m.store.UpdateBatch(batch.ID, &paused, nil); err != nil {
			return nil, err
		}
		m.wakeWorker()
		return map[string]any{"ok": true, "batch_id": batch.ID, "paused": paused}, nil
	case "cancel":
		cancel := true
		if err := m.store.UpdateBatch(batch.ID, nil, &cancel); err != nil {
			return nil, err
		}
		jobs, _, _ := m.store.ListJobs(batch.ID, "", "", 100)
		cancelled := 0
		for _, j := range jobs {
			switch j.Status {
			case "queued", "paused":
				if updated, uerr := m.store.UpdateJobCAS(j.ID, j.Version, map[string]any{
					"status": "cancelled", "cancel_requested": 1, "error_code": "CANCELLED", "error_detail": "批次已取消", "finished_at": now,
				}); uerr == nil {
					cancelled++
					_ = m.store.AddEvent(updated.ID, actorID, "cancel", "batch_cancelled", 0, 0)
				}
			case "running", "verifying", "backing_up":
				_, _ = m.store.UpdateJob(j.ID, map[string]any{"cancel_requested": 1})
				m.cancelRunIf(j.ID)
			}
		}
		return map[string]any{"ok": true, "batch_id": batch.ID, "cancelled": cancelled}, nil
	}
	return nil, failf(CodeInvalidRequest, "批次操作不受支持")
}

func (m *Manager) cancelRunIf(jobID string) {
	m.mu.Lock()
	if m.busyJobID == jobID && m.runCancel != nil {
		m.runCancel()
	}
	m.mu.Unlock()
}

func (m *Manager) actionJob(ctx context.Context, actorID string, req ActionRequest) (map[string]any, error) {
	job, err := m.store.GetJob(req.ID)
	if err != nil {
		return nil, err
	}
	if req.Version != job.Version {
		return nil, failf(CodeConflict, "任务状态已变化，请刷新后重试")
	}
	policy, _ := m.store.Policy()
	commit, _ := m.store.GetCommit(job.ID)
	allowed := allowedActions(job, commit, policy)
	permitted := false
	for _, a := range allowed {
		if a == req.Action {
			permitted = true
			break
		}
	}
	if !permitted {
		return nil, failf(CodeConflict, "当前任务状态不允许该操作")
	}
	now := m.clock().UTC().Format(time.RFC3339)
	switch req.Action {
	case "pause":
		if job.Status == "queued" {
			updated, uerr := m.store.UpdateJobCAS(job.ID, job.Version, map[string]any{"status": "paused", "pause_requested": 1})
			if uerr != nil {
				return nil, uerr
			}
			_ = m.store.AddEvent(updated.ID, actorID, "pause", "paused", 0, 0)
			return map[string]any{"ok": true, "job": m.jobView(updated)}, nil
		}
		updated, uerr := m.store.UpdateJobCAS(job.ID, job.Version, map[string]any{"pause_requested": 1})
		if uerr != nil {
			return nil, uerr
		}
		return map[string]any{"ok": true, "job": m.jobView(updated), "note": "当前片完成当前阶段后暂停并释放"}, nil
	case "resume":
		updated, uerr := m.store.UpdateJobCAS(job.ID, job.Version, map[string]any{"status": "queued", "pause_requested": 0})
		if uerr != nil {
			return nil, uerr
		}
		m.wakeWorker()
		return map[string]any{"ok": true, "job": m.jobView(updated)}, nil
	case "cancel":
		if job.Status == "queued" || job.Status == "paused" {
			updated, uerr := m.store.UpdateJobCAS(job.ID, job.Version, map[string]any{
				"status": "cancelled", "cancel_requested": 1, "error_code": "CANCELLED", "error_detail": "已取消", "finished_at": now,
			})
			if uerr != nil {
				return nil, uerr
			}
			_ = m.store.AddEvent(updated.ID, actorID, "cancel", "cancelled", 0, 0)
			return map[string]any{"ok": true, "job": m.jobView(updated)}, nil
		}
		updated, uerr := m.store.UpdateJobCAS(job.ID, job.Version, map[string]any{"cancel_requested": 1})
		if uerr != nil {
			return nil, uerr
		}
		m.cancelRunIf(job.ID)
		return map[string]any{"ok": true, "job": m.jobView(updated), "note": "已请求取消；提交临界区会等待结果"}, nil
	case "retry":
		newJobID := newID("j")
		statRaw := job.SrcStat
		newJob := &JobRecord{
			ID: newJobID, BatchID: job.BatchID, Ordinal: job.Ordinal + 10000, FilmID: job.FilmID,
			SourceKey: job.SourceKey, RootID: job.RootID, RelativeName: job.RelativeName, SrcStat: statRaw,
			FPSNum: job.FPSNum, FPSDen: job.FPSDen, Status: "queued", Attempt: job.Attempt + 1,
			RetryOf: job.ID, Version: 1, CreatedAt: now, UpdatedAt: now, Schedule: job.Schedule, SeedActorID: actorID,
		}
		tx, terr := m.store.db.Begin()
		if terr != nil {
			return nil, failf(CodeStoreUnavailable, "无法创建重试任务")
		}
		defer func() { _ = tx.Rollback() }()
		_, ierr := tx.Exec(`INSERT INTO jobs(`+jobColumns+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			newJob.ID, newJob.BatchID, newJob.Ordinal, newJob.FilmID, newJob.SourceKey, newJob.RootID, newJob.RelativeName,
			newJob.SrcStat, newJob.FPSNum, newJob.FPSDen, newJob.Status, newJob.Stage, newJob.StageDone, newJob.StageTotal,
			newJob.Attempt, newJob.RetryOf, 0, "", "", newJob.Version, "", "", newJob.CreatedAt, "", newJob.UpdatedAt, "", 0, newJob.Schedule, actorID, 0)
		if ierr != nil {
			if strings.Contains(strings.ToLower(ierr.Error()), "unique") {
				return nil, failf(CodeActiveJob, "该视频已有进行中的修复任务")
			}
			return nil, failf(CodeStoreUnavailable, "创建重试任务失败")
		}
		if err := tx.Commit(); err != nil {
			return nil, failf(CodeStoreUnavailable, "创建重试任务失败")
		}
		m.wakeWorker()
		return map[string]any{"ok": true, "job_id": newJobID, "retry_of": job.ID}, nil
	case "confirm_playback":
		if !req.Confirm {
			return nil, failf(CodeInvalidRequest, "实播确认需要二次确认")
		}
		updated, uerr := m.store.UpdateJobCAS(job.ID, job.Version, map[string]any{
			"awaiting_playback": 0, "status": "queued", "error_code": "", "error_detail": "",
		})
		if uerr != nil {
			return nil, uerr
		}
		_ = m.store.AddEvent(updated.ID, actorID, "confirm_playback", "confirmed", 0, 0)
		m.wakeWorker()
		return map[string]any{"ok": true, "job": m.jobView(updated)}, nil
	case "restore", "cleanup":
		if !req.Confirm {
			return nil, failf(CodeInvalidRequest, "恢复/清理需要二次确认")
		}
		nextStatus := "restoring"
		if req.Action == "cleanup" {
			nextStatus = "cleaning"
		}
		fields := map[string]any{"status": nextStatus}
		if req.Action == "restore" {
			fields["error_detail"] = ""
		} else {
			// 354: cleaning is not measured; switch the stage with the status so
			// the row never keeps the previous stage percentage (e.g. 原子替换 0%).
			fields["stage"] = "cleaning"
			fields["stage_done"] = 0
			fields["stage_total"] = 0
		}
		updated, uerr := m.store.UpdateJobCAS(job.ID, job.Version, fields)
		if uerr != nil {
			return nil, uerr
		}
		_ = m.store.AddEvent(updated.ID, actorID, req.Action, "requested", 0, 0)
		m.wakeWorker()
		return map[string]any{"ok": true, "job": m.jobView(updated)}, nil
	}
	return nil, failf(CodeInvalidRequest, "任务操作不受支持")
}

// restoreAfterRollback is a helper kept for tests.
func restoreAfterRollback(ctx context.Context, m *Manager, job *JobRecord) error {
	_, err := m.restoreJob(ctx, job, "system")
	return err
}

var _ = errors.Is
