package dlmgr

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"javsp-go/internal/httpsrv"
	"javsp-go/internal/taskscan"
)

const pendingScrapeMessage = "尚未提交刮削：文件仍在写入稳定窗或存在 .aria2 残留，条件满足后会自动提交，也可稍后重试"

// validateScrapeFiles enforces the local safety gate before a single precise
// scan is created. pending=true means the file is still inside the write
// stability window and the caller should retry on a later poll.
func validateScrapeFiles(job *Job, cfg Config, now time.Time) (files []string, pending bool, err error) {
	if job.Status != statusLocalDone {
		return nil, false, fmt.Errorf("作业尚未本地完成")
	}
	if len(job.Files) == 0 {
		return nil, false, fmt.Errorf("完成文件清单为空")
	}
	allowedRoots := cfg.effectiveAllowedRoots()
	if len(allowedRoots) == 0 {
		return nil, false, fmt.Errorf("未配置本地允许根目录")
	}
	realRoots := make([]string, 0, len(allowedRoots))
	for _, root := range allowedRoots {
		if resolved, resolveErr := filepath.EvalSymlinks(root); resolveErr == nil {
			realRoots = append(realRoots, filepath.Clean(resolved))
		} else {
			realRoots = append(realRoots, filepath.Clean(root))
		}
	}
	stability := time.Duration(cfg.StabilitySeconds) * time.Second
	seen := map[string]bool{}
	for _, file := range job.Files {
		if file.State != "verified" {
			return nil, false, fmt.Errorf("文件未通过落盘校验: %s", file.FileName)
		}
		servicePath := strings.TrimSpace(file.Path)
		if servicePath == "" {
			return nil, false, fmt.Errorf("完成清单缺少文件路径: %s", file.FileName)
		}
		if err := checkPathSegments(servicePath); err != nil {
			return nil, false, err
		}
		mapped, ok := mapServicePath(servicePath, cfg.linkedRootMap())
		if !ok {
			return nil, false, fmt.Errorf("路径不在根目录映射内: %s", servicePath)
		}
		if err := checkPathSegments(mapped); err != nil {
			return nil, false, err
		}
		lexicalRoot := ""
		for _, root := range allowedRoots {
			if withinPath(mapped, root) {
				lexicalRoot = filepath.Clean(root)
				break
			}
		}
		if lexicalRoot == "" {
			return nil, false, fmt.Errorf("路径不在允许的本地根目录内: %s", mapped)
		}
		info, statErr := os.Lstat(mapped)
		if statErr != nil {
			return nil, false, fmt.Errorf("文件不存在或不可见: %s", file.FileName)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, false, fmt.Errorf("拒绝符号链接文件: %s", file.FileName)
		}
		if !info.Mode().IsRegular() {
			return nil, false, fmt.Errorf("不是常规文件: %s", file.FileName)
		}
		if info.Size() <= 0 {
			return nil, false, fmt.Errorf("文件为空: %s", file.FileName)
		}
		if file.Size > 0 && info.Size() != file.Size {
			return nil, false, fmt.Errorf("文件大小与完成清单不一致: %s", file.FileName)
		}
		if _, ariaErr := os.Lstat(mapped + ".aria2"); ariaErr == nil {
			pending = true
			continue
		}
		resolved, resolveErr := filepath.EvalSymlinks(mapped)
		if resolveErr != nil {
			return nil, false, fmt.Errorf("无法解析文件真实路径: %s", file.FileName)
		}
		realFile := filepath.Clean(resolved)
		inside := false
		for _, realRoot := range realRoots {
			if withinPath(realFile, realRoot) {
				inside = true
				break
			}
		}
		if !inside {
			return nil, false, fmt.Errorf("路径越界（符号链接逃逸）: %s", file.FileName)
		}
		if now.Sub(info.ModTime()) < stability {
			pending = true
			continue
		}
		if !seen[realFile] {
			seen[realFile] = true
			files = append(files, realFile)
		}
	}
	if pending {
		return files, true, nil
	}
	if len(files) == 0 {
		return nil, false, fmt.Errorf("没有可刮削的文件")
	}
	if len(files) > 1000 {
		return nil, false, fmt.Errorf("文件清单超过 1000 个")
	}
	return files, false, nil
}

// checkPathSegments rejects traversal and JavSP/Guangyapan internal directories.
func checkPathSegments(value string) error {
	normalized := strings.ReplaceAll(value, "\\", "/")
	for _, segment := range strings.Split(normalized, "/") {
		if segment == ".." {
			return fmt.Errorf("路径不允许包含 ..")
		}
		if segment == incompleteDirName {
			return fmt.Errorf("拒绝半成品隔离目录内的路径")
		}
		if strings.HasPrefix(segment, ".javsp-txn-") || strings.HasPrefix(segment, ".javsp-backup-") {
			return fmt.Errorf("拒绝 JavSP 内部事务目录")
		}
	}
	return nil
}

// maybeAutoScrape reconciles due scrape state after a job update. Recovery of a
// persisted "submitting" marker always runs (even with auto_scrape off) because
// it continues an already-started submission; it never starts a new scan for a
// disabled/auto-off config.
func (s *Service) maybeAutoScrape(ctx context.Context, id string) {
	s.mu.Lock()
	job := s.jobs[id]
	if job == nil {
		s.mu.Unlock()
		return
	}
	if !s.jobOwnedLocked(job) {
		s.mu.Unlock()
		return
	}
	status := job.Scrape.Status
	connected := s.cfg.connected()
	enabled := s.cfg.Enabled && connected
	auto := enabled && s.cfg.AutoScrape && s.deps.SubmitScan != nil
	due := false
	if status == scrapeSubmitting {
		due = connected
	}
	if job.Status == statusLocalDone && !job.Legacy && (status == scrapeNone || status == scrapeNeedsReview) && (auto || (enabled && job.Scrape.ManualPending)) {
		due = true
	}
	if enabled && (job.Status == statusCancelled || job.Status == statusFailed) && status == scrapeNeedsReview {
		due = true
	}
	s.mu.Unlock()
	if due {
		_, _ = s.reconcileScrape(ctx, id, false)
	}
}

// ScrapeJob runs the scrape reconciliation manually (UI recovery entry). It is
// idempotent: it adopts an existing persistent task, refuses ambiguous matches
// as needs_review, and only submits when the persistent store confirms absence.
func (s *Service) ScrapeJob(ctx context.Context, id string) (PublicJob, *httpsrv.HTTPError) {
	return s.reconcileScrape(ctx, id, true)
}

func (s *Service) lookupScan(ctx context.Context, externalRef string, files []string) (taskscan.ExternalScanResult, error) {
	if s.deps.LookupScan == nil {
		return taskscan.ExternalScanResult{}, errors.New("扫描核对服务未初始化")
	}
	return s.deps.LookupScan(ctx, externalRef, files)
}

func (s *Service) submitScan(ctx context.Context, externalRef string, files []string, presetID string) (taskscan.ExternalScanResult, error) {
	if s.deps.SubmitScan == nil {
		return taskscan.ExternalScanResult{}, errors.New("扫描服务未初始化")
	}
	scanCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return s.deps.SubmitScan(scanCtx, externalRef, files, presetID)
}

func (s *Service) snapshotJob(id string) (PublicJob, *httpsrv.HTTPError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	job := s.jobs[id]
	if job == nil {
		return PublicJob{}, httpsrv.ErrHTTP(http.StatusNotFound, "下载作业不存在")
	}
	return s.publicLocked(job), nil
}

// applyScrapeResult records the reconciliation outcome on the persisted job.
func (s *Service) applyScrapeResult(id, externalRef string, requested []string, result taskscan.ExternalScanResult, scanErr error) (PublicJob, *httpsrv.HTTPError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	job := s.jobs[id]
	if job == nil {
		return PublicJob{}, httpsrv.ErrHTTP(http.StatusNotFound, "下载作业不存在")
	}
	job.Scrape.ExternalRef = externalRef
	job.Scrape.ManualPending = false
	if job.Scrape.Files == nil || len(job.Scrape.Files) == 0 {
		job.Scrape.Files = append([]string{}, requested...)
	}
	job.UpdatedAt = nowUnix(s.deps.Now)
	switch {
	case scanErr != nil:
		// Outcome is uncertain: never blindly duplicate or silently drop. The
		// persisted external ref + manual reconcile entry resolve it safely.
		job.Scrape.Status = scrapeNeedsReview
		job.Scrape.Error = "提交结果不确定，需核对后恢复: " + scanErr.Error()
	case result.Outcome == taskscan.ExternalScanCreated, result.Outcome == taskscan.ExternalScanReused:
		job.Scrape.Status = scrapeSubmitted
		job.Scrape.TaskID = result.TaskID
		job.Scrape.Reused = result.Outcome == taskscan.ExternalScanReused
		job.Scrape.Error = ""
		if job.Scrape.SubmittedAt == 0 {
			job.Scrape.SubmittedAt = nowUnix(s.deps.Now)
		}
		if len(result.ExistingFiles) > 0 {
			job.Scrape.Files = append([]string{}, result.ExistingFiles...)
		}
	case result.Outcome == taskscan.ExternalScanConflict:
		job.Scrape.Status = scrapeNeedsReview
		job.Scrape.TaskID = result.TaskID
		job.Scrape.Reused = false
		job.Scrape.Error = result.Reason
	default:
		job.Scrape.Status = scrapeNeedsReview
		job.Scrape.Error = "未能确认持久任务状态，需核对后恢复"
	}
	if err := s.saveJobsErrLocked(); err != nil {
		public := s.publicLocked(job)
		return public, httpsrv.ErrHTTP(http.StatusServiceUnavailable, "刮削状态保存失败，已保留本地提交标记，稍后会自动核对恢复")
	}
	return s.publicLocked(job), nil
}

// reconcileScrape is the single reconciliation path for automatic and manual
// scrape handling. Crash windows are resolved against tasks.db by the stable
// job id (external_ref) plus the exact file set, never by clearing flags.
func (s *Service) reconcileScrape(ctx context.Context, id string, manual bool) (PublicJob, *httpsrv.HTTPError) {
	s.scrapeMu.Lock()
	defer s.scrapeMu.Unlock()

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
		public := s.publicLocked(job)
		s.mu.Unlock()
		return public, httpsrv.ErrHTTP(http.StatusForbidden, "请先连接光鸭")
	}
	if !cfg.Enabled {
		public := s.publicLocked(job)
		s.mu.Unlock()
		return public, httpsrv.ErrHTTP(http.StatusForbidden, "下载管理已关闭")
	}
	if !s.jobOwnedLocked(job) {
		public := s.publicLocked(job)
		s.mu.Unlock()
		return public, httpsrv.ErrHTTP(http.StatusConflict, "该作业不属于当前连接的光鸭服务，无法刮削；可清除归档后重新提交")
	}
	status := job.Scrape.Status
	manualPending := job.Scrape.ManualPending
	if status == scrapeSubmitted {
		public := s.publicLocked(job)
		s.mu.Unlock()
		return public, nil
	}
	externalRef := strings.TrimSpace(job.Scrape.ExternalRef)
	if externalRef == "" {
		externalRef = job.ID
	}
	markerFiles := append([]string{}, job.Scrape.Files...)
	jobStatus := job.Status
	presetID := strings.TrimSpace(cfg.PresetID)
	if presetID == "" {
		presetID = "default"
	}
	s.mu.Unlock()

	// Cancelled or failed download jobs never get a new scan. Only an already
	// persisted marker is reconciled against the task store.
	if jobStatus == statusCancelled || jobStatus == statusFailed {
		if status != scrapeSubmitting && status != scrapeNeedsReview {
			public, _ := s.snapshotJob(id)
			if manual && jobStatus == statusCancelled {
				return public, httpsrv.ErrHTTP(http.StatusConflict, "作业已取消，不会提交刮削")
			}
			return public, nil
		}
		result, err := s.lookupScan(ctx, externalRef, markerFiles)
		if err != nil {
			s.mu.Lock()
			cur := s.jobs[id]
			if cur == nil {
				s.mu.Unlock()
				return PublicJob{}, httpsrv.ErrHTTP(http.StatusNotFound, "下载作业不存在")
			}
			cur.Scrape.Status = scrapeNeedsReview
			cur.Scrape.ExternalRef = externalRef
			cur.Scrape.Error = "无法核对持久任务: " + err.Error()
			cur.UpdatedAt = nowUnix(s.deps.Now)
			s.saveJobsLocked()
			public := s.publicLocked(cur)
			s.mu.Unlock()
			return public, nil
		}
		s.mu.Lock()
		cur := s.jobs[id]
		if cur == nil {
			s.mu.Unlock()
			return PublicJob{}, httpsrv.ErrHTTP(http.StatusNotFound, "下载作业不存在")
		}
		cur.Scrape.ExternalRef = externalRef
		cur.UpdatedAt = nowUnix(s.deps.Now)
		switch result.Outcome {
		case taskscan.ExternalScanReused:
			cur.Scrape.Status = scrapeSubmitted
			cur.Scrape.TaskID = result.TaskID
			cur.Scrape.Reused = true
			cur.Scrape.Error = ""
			if cur.Scrape.SubmittedAt == 0 {
				cur.Scrape.SubmittedAt = nowUnix(s.deps.Now)
			}
		case taskscan.ExternalScanConflict:
			cur.Scrape.Status = scrapeNeedsReview
			cur.Scrape.TaskID = result.TaskID
			cur.Scrape.Error = result.Reason
		default: // missing
			cur.Scrape.ManualPending = false
			if jobStatus == statusCancelled {
				cur.Scrape.Status = scrapeCancelled
				cur.Scrape.TaskID = ""
				cur.Scrape.Error = "作业已取消，未提交扫描"
			} else {
				// A failed download never submits a scan. Once tasks.db confirms
				// nothing was persisted (including after an earlier transient
				// lookup error), end the reconciliation instead of leaving an
				// unclearable needs_review record forever.
				cur.Scrape.Status = scrapeFailed
				cur.Scrape.TaskID = ""
				cur.Scrape.Error = "作业失败且未发现已提交的扫描任务"
			}
		}
		s.saveJobsLocked()
		public := s.publicLocked(cur)
		s.mu.Unlock()
		return public, nil
	}

	if jobStatus != statusLocalDone {
		// Active (or not yet locally complete) job: never submit; a marker can
		// only be reconciled after local_done.
		public, _ := s.snapshotJob(id)
		if manual {
			return public, httpsrv.ErrHTTP(http.StatusBadRequest, "作业尚未本地完成")
		}
		return public, nil
	}

	// Local completion path: start/recover submissions.
	var toSubmitFiles []string
	needLookup := status == scrapeSubmitting || status == scrapeNeedsReview
	if needLookup {
		result, err := s.lookupScan(ctx, externalRef, markerFiles)
		switch {
		case err != nil:
			s.mu.Lock()
			cur := s.jobs[id]
			if cur == nil {
				s.mu.Unlock()
				return PublicJob{}, httpsrv.ErrHTTP(http.StatusNotFound, "下载作业不存在")
			}
			cur.Scrape.ExternalRef = externalRef
			cur.Scrape.Error = "暂时无法核对持久任务: " + err.Error()
			cur.UpdatedAt = nowUnix(s.deps.Now)
			s.saveJobsLocked()
			public := s.publicLocked(cur)
			s.mu.Unlock()
			return public, nil
		case result.Outcome == taskscan.ExternalScanReused:
			public, httpErr := s.applyScrapeResult(id, externalRef, markerFiles, result, nil)
			return public, httpErr
		case result.Outcome == taskscan.ExternalScanConflict:
			public, httpErr := s.applyScrapeResult(id, externalRef, markerFiles, result, nil)
			return public, httpErr
		default:
			// Confirmed absent in tasks.db. For auto recovery of needs_review,
			// respect the auto_scrape switch; a submitting marker is always
			// recovered because it continues an already-started submission.
			if status == scrapeNeedsReview && !manual && !cfg.AutoScrape && !manualPending {
				return s.snapshotJobWithError(id, nil)
			}
			// Confirmed absent: re-run the safety gate before creating. A file
			// that became briefly unstable stays pending instead of failing or
			// being submitted.
			s.mu.Lock()
			cur := s.jobs[id]
			if cur == nil {
				s.mu.Unlock()
				return PublicJob{}, httpsrv.ErrHTTP(http.StatusNotFound, "下载作业不存在")
			}
			files, pending, verr := validateScrapeFiles(cur, cfg, s.deps.Now())
			if verr != nil {
				cur.Scrape.Status = scrapeFailed
				cur.Scrape.ManualPending = false
				cur.Scrape.Error = verr.Error()
				cur.Scrape.ExternalRef = externalRef
				cur.UpdatedAt = nowUnix(s.deps.Now)
				s.saveJobsLocked()
				public := s.publicLocked(cur)
				s.mu.Unlock()
				return public, httpsrv.ErrHTTP(http.StatusBadRequest, verr.Error())
			}
			if pending {
				cur.Scrape.ExternalRef = externalRef
				if manual {
					cur.Scrape.ManualPending = true
				}
				if cur.Scrape.ManualPending {
					cur.Scrape.Error = pendingScrapeMessage
				} else {
					cur.Scrape.Error = ""
				}
				cur.UpdatedAt = nowUnix(s.deps.Now)
				s.saveJobsLocked()
				public := s.publicLocked(cur)
				s.mu.Unlock()
				return public, nil
			}
			previousScrape := cur.Scrape
			cur.Scrape = ScrapeState{
				Status:      scrapeSubmitting,
				ExternalRef: externalRef,
				Files:       append([]string{}, files...),
				SubmittedAt: nowUnix(s.deps.Now),
			}
			cur.UpdatedAt = nowUnix(s.deps.Now)
			if err := s.saveJobsErrLocked(); err != nil {
				cur.Scrape = previousScrape
				cur.UpdatedAt = nowUnix(s.deps.Now)
				public := s.publicLocked(cur)
				s.mu.Unlock()
				return public, httpsrv.ErrHTTP(http.StatusServiceUnavailable, "保存刮削提交标记失败，未提交扫描任务，请稍后重试")
			}
			toSubmitFiles = files
			s.mu.Unlock()
		}
	} else {
		// No marker yet: only start if allowed (manual or auto_scrape toggle).
		if status == scrapeFailed && !manual {
			return s.snapshotJobWithError(id, nil)
		}
		if status == scrapeNone && !manual && !cfg.AutoScrape && !manualPending {
			return s.snapshotJobWithError(id, nil)
		}
		if status == scrapeCancelled {
			return s.snapshotJobWithError(id, nil)
		}
		s.mu.Lock()
		cur := s.jobs[id]
		if cur == nil {
			s.mu.Unlock()
			return PublicJob{}, httpsrv.ErrHTTP(http.StatusNotFound, "下载作业不存在")
		}
		files, pending, verr := validateScrapeFiles(cur, cfg, s.deps.Now())
		if verr != nil {
			cur.Scrape.Status = scrapeFailed
			cur.Scrape.ManualPending = false
			cur.Scrape.Error = verr.Error()
			cur.Scrape.ExternalRef = externalRef
			cur.UpdatedAt = nowUnix(s.deps.Now)
			s.saveJobsLocked()
			public := s.publicLocked(cur)
			s.mu.Unlock()
			return public, httpsrv.ErrHTTP(http.StatusBadRequest, verr.Error())
		}
		if pending {
			if manual {
				cur.Scrape.ManualPending = true
			}
			if cur.Scrape.ManualPending {
				cur.Scrape.Error = pendingScrapeMessage
			} else {
				cur.Scrape.Error = ""
			}
			cur.Scrape.ExternalRef = externalRef
			cur.UpdatedAt = nowUnix(s.deps.Now)
			s.saveJobsLocked()
			public := s.publicLocked(cur)
			s.mu.Unlock()
			return public, nil
		}
		previousScrape := cur.Scrape
		cur.Scrape = ScrapeState{
			Status:      scrapeSubmitting,
			ExternalRef: externalRef,
			Files:       append([]string{}, files...),
			SubmittedAt: nowUnix(s.deps.Now),
		}
		cur.UpdatedAt = nowUnix(s.deps.Now)
		if err := s.saveJobsErrLocked(); err != nil {
			cur.Scrape = previousScrape
			cur.UpdatedAt = nowUnix(s.deps.Now)
			public := s.publicLocked(cur)
			s.mu.Unlock()
			return public, httpsrv.ErrHTTP(http.StatusServiceUnavailable, "保存刮削提交标记失败，未提交扫描任务，请稍后重试")
		}
		toSubmitFiles = files
		s.mu.Unlock()
	}

	result, err := s.submitScan(ctx, externalRef, toSubmitFiles, presetID)
	return s.applyScrapeResult(id, externalRef, toSubmitFiles, result, err)
}

// snapshotJobWithError returns the job snapshot (helper keeps call sites tidy).
func (s *Service) snapshotJobWithError(id string, err *httpsrv.HTTPError) (PublicJob, *httpsrv.HTTPError) {
	public, httpErr := s.snapshotJob(id)
	if httpErr != nil {
		return public, httpErr
	}
	return public, err
}
