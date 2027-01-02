package videorepair

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sort"
	"strings"
	"time"

	"javsp-go/internal/mediatime"
)

func (m *Manager) workerLoop() {
	defer m.wg.Done()
	ticker := time.NewTicker(400 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-m.ctx.Done():
			return
		case <-m.wake:
		case <-ticker.C:
		}
		m.tick(m.ctx)
	}
}

// tick claims the next unit of work conservatively: recovery statuses first,
// then the single execution slot when policy/window/tools allow.
func (m *Manager) tick(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	// Startup recovery must finish before the worker claims or writes anything.
	if m.isRecovering() {
		return
	}
	if available, _, _ := m.Availability(); !available {
		return
	}
	if m.store == nil {
		return
	}
	m.mu.Lock()
	busy := m.busyJobID
	closed := m.closed
	m.mu.Unlock()
	if closed || busy != "" {
		return
	}
	// Retry compatibility refresh for replaced files (never auto-deletes).
	m.retryRefreshJobs(ctx)
	m.mu.Lock()
	busy = m.busyJobID
	m.mu.Unlock()
	if busy != "" {
		return
	}
	// Restoring/cleaning actions (explicit admin) run through the same slot.
	if jobs, err := m.store.ListJobsByStatuses("restoring"); err == nil && len(jobs) > 0 {
		m.dispatchJob(ctx, jobs[0], "restore")
		return
	}
	if jobs, err := m.store.ListJobsByStatuses("cleaning"); err == nil && len(jobs) > 0 {
		m.dispatchJob(ctx, jobs[0], "cleanup")
		return
	}
	policy, err := m.store.Policy()
	if err != nil {
		return
	}
	if !policy.Enabled || policy.MaxActive == 0 {
		return
	}
	if policy.WindowEnabled && !policy.InWindow(m.clock()) {
		return
	}
	// Fair ordering: let a pending compatibility scan finish before the next
	// repair film claims the shared media lease.
	if m.deps.WaitForScan != nil {
		if err := m.deps.WaitForScan(ctx); err != nil {
			return
		}
	}
	now := m.clock().UTC().Format(time.RFC3339)
	job, err := m.store.ClaimNextJob(now)
	if err != nil || job == nil {
		job, err = m.store.ClaimNextWindowJob(now)
	}
	if err != nil || job == nil {
		return
	}
	m.dispatchJob(ctx, job, "run")
}

// dispatchJob acquires the shared media lease (waiting for any active scan)
// and starts the job; the lease is released when the job completes.
func (m *Manager) dispatchJob(parent context.Context, job *JobRecord, mode string) bool {
	var release func()
	if m.deps.AcquireRepair != nil {
		rel, err := m.deps.AcquireRepair(parent)
		if err != nil {
			return false
		}
		release = rel
	}
	return m.startJob(parent, job, mode, release)
}

func (m *Manager) startJob(parent context.Context, job *JobRecord, mode string, release func()) bool {
	return m.startJobTask(parent, job.ID, release, func(runCtx context.Context) {
		switch mode {
		case "restore":
			_, _ = m.restoreJob(runCtx, job, "admin")
		case "cleanup":
			_ = m.cleanupJob(runCtx, job)
		default:
			m.runJob(runCtx, job)
		}
	}, debug.FreeOSMemory)
}

func (m *Manager) startJobTask(parent context.Context, jobID string, release func(), run func(context.Context), reclaim func()) bool {
	runCtx, cancel := context.WithCancel(parent)
	m.mu.Lock()
	if m.closed || m.busyJobID != "" {
		m.mu.Unlock()
		cancel()
		if release != nil {
			release()
		}
		return false
	}
	m.busyJobID = jobID
	m.runCancel = cancel
	m.mu.Unlock()
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		defer func() {
			cancel()
			if release != nil {
				release()
			}
			m.mu.Lock()
			if m.busyJobID == jobID {
				m.busyJobID = ""
				m.runCancel = nil
			}
			m.mu.Unlock()
			m.clearProgress(jobID)
			// All job frames, tool waits and deferred file cleanups have finished.
			// Never force a GC inside a stage, under a lock, or on an API goroutine.
			reclaim()
			m.wakeWorker()
		}()
		run(runCtx)
	}()
	return true
}

func (m *Manager) event(jobID, actorID, stage, code string, done, total int64) {
	if m.store != nil {
		_ = m.store.AddEvent(jobID, actorID, stage, code, done, total)
	}
}

// recordAttrWarnings records best-effort metadata mismatches as a non-blocking,
// path-free event. Only fixed category tokens (mode/owner/xattr) are emitted.
func (m *Manager) recordAttrWarnings(jobID, stage string, work *WorkDir) {
	if m == nil || m.fs == nil {
		return
	}
	warnings := m.fs.AttrWarnings(work)
	if len(warnings) == 0 {
		return
	}
	sort.Strings(warnings)
	uniq := warnings[:0]
	for _, w := range warnings {
		if len(uniq) == 0 || uniq[len(uniq)-1] != w {
			uniq = append(uniq, w)
		}
	}
	m.event(jobID, "", stage, "attr_warning_"+strings.Join(uniq, "_"), 0, 0)
}

func (m *Manager) finishJob(jobID, status string, fields map[string]any) {
	if fields == nil {
		fields = map[string]any{}
	}
	fields["status"] = status
	if _, exists := fields["updated_at"]; !exists {
		fields["updated_at"] = m.clock().UTC().Format(time.RFC3339)
	}
	switch status {
	case "success", "success_retained", "failed", "skipped", "cancelled", "interrupted", "rolled_back", "cleanup_failed", "cleanup_unknown", "needs_attention":
		if _, exists := fields["finished_at"]; !exists {
			fields["finished_at"] = m.clock().UTC().Format(time.RFC3339)
		}
	}
	if _, err := m.store.UpdateJob(jobID, fields); err != nil {
		// Best effort; the store error will surface through availability.
		_ = err
	}
}

func (m *Manager) setStatusStage(jobID, status, stage string, done, total int64, pct int) {
	_, _ = m.store.UpdateJob(jobID, map[string]any{
		"status": status, "stage": stage, "stage_done": done, "stage_total": total,
	})
	m.setProgress(jobID, stage, done, total, pct, "")
}

func (m *Manager) reloadJob(jobID string) *JobRecord {
	if m.store == nil {
		return nil
	}
	job, err := m.store.GetJob(jobID)
	if err != nil {
		return nil
	}
	return job
}

func (m *Manager) checkStop(jobID string) (string, *JobRecord) {
	job := m.reloadJob(jobID)
	if job == nil {
		return "cancel", nil
	}
	if job.CancelRequested {
		return "cancel", job
	}
	if job.PauseRequested {
		return "pause", job
	}
	return "", job
}

func (m *Manager) cleanupWorkTemps(work *WorkDir) {
	if work == nil {
		return
	}
	for _, name := range []string{"raw.h264", "rebuilt.mkv", "candidate.part", "original.partial", "restore.part"} {
		_ = m.fs.RemoveWorkFile(work, name)
	}
}

func (m *Manager) releaseWork(work *WorkDir, keepBackup bool) {
	if work == nil {
		return
	}
	for _, name := range []string{"raw.h264", "rebuilt.mkv", "candidate.part", "original.partial", "restore.part"} {
		_ = m.fs.RemoveWorkFile(work, name)
	}
	if !keepBackup {
		_ = m.fs.RemoveWorkDir(work)
	}
	m.fs.CloseWorkDir(work)
}

func (m *Manager) batchSnapshot(job *JobRecord) Policy {
	if m.store == nil {
		return DefaultPolicy()
	}
	batch, err := m.store.GetBatch(job.BatchID)
	if err != nil || batch.PolicySnapshot == "" {
		return DefaultPolicy()
	}
	var p Policy
	if json.Unmarshal([]byte(batch.PolicySnapshot), &p) != nil {
		return DefaultPolicy()
	}
	return p
}

func repairBudgetBytes(size int64, reserveGiB int) int64 {
	reserve := int64(reserveGiB) << 30
	if reserve < 5<<30 {
		reserve = 5 << 30
	}
	return int64(float64(size)*4.2+0.999) + reserve
}

func (m *Manager) hashLockedSource(ctx context.Context, src *LockedSource, bucket *RateBucket, onBytes func(int64)) (string, int64, error) {
	reader := io.NewSectionReader(src.File, 0, src.Stat.Size)
	return copyReaderToFile(ctx, reader, func([]byte) error { return nil }, bucket, onBytes)
}

// hashRecoverySource is the target digest helper used by startup recovery; the
// recoveryHashSource test seam overrides it, production uses the locked fd.
func (m *Manager) hashRecoverySource(ctx context.Context, src *LockedSource, bucket *RateBucket, onBytes func(int64)) (string, int64, error) {
	if m.recoveryHashSource != nil {
		return m.recoveryHashSource(ctx, src, bucket, onBytes)
	}
	return m.hashLockedSource(ctx, src, bucket, onBytes)
}

// runJob executes the full guarded pipeline for one claimed job.
func (m *Manager) runJob(ctx context.Context, job *JobRecord) {
	jobID := job.ID
	// A resumable confirm_playback/finalize job already has an installed
	// candidate and a verified commit; skip conversion and finish.
	if commit, _ := m.store.GetCommit(jobID); commit != nil {
		switch commit.Phase {
		case "verified_installed", "post_verified":
			m.finalizeInstalled(ctx, job)
			return
		case "replace_intent", "installed":
			// A retry/claim must never rewrite an in-flight commit.
			m.finishJob(jobID, "needs_attention", map[string]any{
				"error_code": string(CodeRecoveryRequired), "error_detail": "存在未决提交，禁止重新转换",
			})
			return
		}
	}
	m.setStatusStage(jobID, "running", "preflight", 0, 0, 0)
	m.event(jobID, "", "preflight", "started", 0, 0)

	target, err := m.resolveFilmTarget(ctx, job.FilmID)
	if err != nil {
		m.failJob(jobID, CodeOf(err), DetailOf(err), "failed")
		return
	}
	rel, err := m.relativeUnderRoot(target.Path)
	if err != nil || rel != job.RelativeName {
		m.failJob(jobID, CodeSourceChanged, "源文件路径或索引映射已变化", "failed")
		return
	}
	var expect *SourceStat
	if job.SrcStat != "" {
		var st SourceStat
		if json.Unmarshal([]byte(job.SrcStat), &st) == nil && (st.Size != 0 || st.Ino != 0) {
			expect = &st
		}
	}
	src, err := m.fs.Resolve(rel, expect)
	if err != nil {
		m.failJob(jobID, CodeOf(err), DetailOf(err), "failed")
		return
	}
	srcReleased := false
	releaseSrc := func() {
		if !srcReleased && src != nil {
			m.fs.Release(src)
			srcReleased = true
		}
	}
	defer releaseSrc()

	var work *WorkDir
	keepBackup := false
	defer func() {
		if work != nil {
			m.releaseWork(work, keepBackup)
		}
	}()

	policy, _ := m.store.Policy()
	m.runner.SetPolicy(policy)
	plan, perr := m.runner.Probe(ctx, src.asSource())
	if perr != nil {
		code := CodeOf(perr)
		if isSkipCode(code) {
			m.finishJob(jobID, "skipped", map[string]any{
				"error_code": string(code), "error_detail": DetailOf(perr), "stage": "preflight",
			})
			m.event(jobID, "", "preflight", string(code), 0, 0)
			return
		}
		m.failJob(jobID, code, DetailOf(perr), "failed")
		return
	}
	planRaw, _ := json.Marshal(plan)
	_, _ = m.store.UpdateJob(jobID, map[string]any{
		"plan_json": string(planRaw), "fps_num": plan.Rate.Num, "fps_den": plan.Rate.Den,
	})
	m.setProgress(jobID, "preflight", 100, 100, 100, "percent")

	if stop, _ := m.checkStop(jobID); stop != "" {
		m.stopBeforeCommit(jobID, stop, nil, nil)
		return
	}
	// Size support check uses the same ceiling as Probe; space preflight is
	// ceil(4.2*S)+max(5GiB,reserve) and reports LOW_SPACE (not TOO_LARGE).
	if !sourceSizeSupported(plan.SizeBytes) {
		m.failJob(jobID, CodeTooLarge, fmt.Sprintf("源文件超过 %d GiB 支持上限", mp4MaxSourceSize>>30), "skipped")
		return
	}
	budget := repairBudgetBytes(plan.SizeBytes, policy.ReserveGiB)
	avail, _, ferr := m.fs.FreeSpace()
	if ferr != nil || avail < budget {
		m.pauseBatch(job.BatchID, "空间不足，已暂停批次剩余任务")
		m.failJob(jobID, CodeLowSpace, "可用空间不足以安全完成修复与备份", "failed")
		return
	}

	work, err = m.fs.CreateWorkDir(src, jobID)
	if err != nil {
		m.failJob(jobID, CodeOf(err), DetailOf(err), "failed")
		return
	}
	bucket := NewRateBucket(policy.IOMiBS, m.clock)
	var stageStart = m.clock()
	var lastStage string
	progressCb := func(p Progress) {
		pct := p.Percent
		if p.Total == 0 && p.Unit == "frame" && plan.FrameCount > 0 {
			p.Total = plan.FrameCount
			pct = int(p.Done * 100 / p.Total)
		}
		if pct > 100 {
			pct = 100
		}
		if lastStage != p.Stage {
			lastStage = p.Stage
			stageStart = m.clock()
		}
		m.mu.Lock()
		prog := m.progress[jobID]
		if prog == nil {
			prog = &JobProgress{}
			m.progress[jobID] = prog
		}
		elapsed := m.clock().Sub(stageStart).Seconds()
		if elapsed > 0.3 && p.Done > 0 {
			speed := float64(p.Done) / elapsed
			prog.SpeedValue = speed
			if p.Unit == "percent" {
				prog.SpeedValue = 0
			}
			prog.SpeedUnit = p.Unit
			if p.Total > p.Done && speed > 0 && p.Unit != "percent" {
				eta := int64(float64(p.Total-p.Done) / speed)
				prog.ETA = &eta
			} else {
				prog.ETA = nil
			}
		}
		m.mu.Unlock()
		m.setProgress(jobID, p.Stage, p.Done, p.Total, pct, p.Unit)
	}
	candidate, err := m.runner.build(ctx, plan, src.asSource(), work.Path, progressCb, func(name string) {
		_ = m.fs.RemoveWorkFile(work, name)
	})
	if err != nil {
		if ctx.Err() != nil {
			m.stopBeforeCommit(jobID, "cancel", work, nil)
			return
		}
		m.failJob(jobID, CodeOf(err), DetailOf(err), "failed")
		return
	}
	if stop, _ := m.checkStop(jobID); stop != "" {
		m.stopBeforeCommit(jobID, stop, work, nil)
		return
	}

	// No full decode or payload scan on the repair path.
	m.setStatusStage(jobID, "verifying", "verify", 0, 1, 0)
	m.event(jobID, "", "verify", "started", 0, 1)
	checks, verr := m.runner.QuickCheck(ctx, plan, candidate, nil)
	checksRaw, _ := json.Marshal(checks)
	_, _ = m.store.UpdateJob(jobID, map[string]any{"checks_json": string(checksRaw)})
	if verr != nil {
		if ctx.Err() != nil || m.reloadJob(jobID) != nil && m.reloadJob(jobID).CancelRequested {
			m.stopBeforeCommit(jobID, "cancel", work, nil)
			return
		}
		m.failJob(jobID, CodeOf(verr), DetailOf(verr), "failed")
		m.noteVerifyFailure(job)
		return
	}
	m.setProgress(jobID, "verify", 1, 1, 100, "step")
	m.event(jobID, "", "verify", "passed", 1, 1)
	m.resetVerifyFailures()
	if stop, _ := m.checkStop(jobID); stop != "" {
		m.stopBeforeCommit(jobID, stop, work, nil)
		return
	}

	// Candidate + source digests (bound to this attempt/check version).
	if err := m.fs.VerifyParent(src); err != nil {
		m.failJob(jobID, CodeOf(err), DetailOf(err), "failed")
		return
	}
	sourceSize := src.Stat.Size
	m.setStatusStage(jobID, "backing_up", "output_digest", 0, candidate.Size, 0)
	candidateMeta, statErr := m.fs.StatWorkFile(work, "candidate.part")
	if statErr != nil || candidateMeta.Size != candidate.Size {
		m.failJob(jobID, CodeSourceChanged, "候选文件已变化", "failed")
		return
	}
	outputSHA, outputSize, oerr := m.fs.HashWorkFile(ctx, work, "candidate.part", bucket, func(done int64) { m.setProgress(jobID, "output_digest", done, candidate.Size, -1, "bytes") })
	if oerr != nil || outputSize != candidate.Size {
		m.failJob(jobID, CodeBackupFailed, "候选文件摘要读取失败", "failed")
		return
	}
	if ctx.Err() != nil {
		m.stopBeforeCommit(jobID, "cancel", work, nil)
		return
	}
	// Capture the source's pre-repair birth time once so both the prepared and
	// backup-ready commit rows keep it (a consecutive repair carries the
	// already-recorded original btime forward when the preserved mtime matches).
	// The same original time is persisted to the stable, non-clearable media
	// creation-time store before any replacement, so clearing the repair/task
	// lists or auto-deleting the backup cannot move the film's library position.
	originalBTimeNS, durableErr := m.captureOriginalCreationTime(job, target, src)
	if durableErr != nil {
		m.failJob(jobID, CodeStoreUnavailable, "原始创建时间记录失败，原片未替换", "failed")
		return
	}
	snapshot := m.batchSnapshot(job)
	snapshotRaw, _ := json.Marshal(snapshot)
	commit := &CommitRecord{
		// Before a digest exists only a disposable partial may be present.
		JobID: jobID, Phase: "prepared", OriginalMeta: originalMetaJSON(metaFromSourceStat(src.Stat, ""), originalBTimeNS), OutputSHA256: outputSHA,
		BackupState: "none", CreatedAt: m.clock().UTC().Format(time.RFC3339),
		PolicySnapshot: string(snapshotRaw), CheckVersion: CurrentCheckVersion,
		ChecksJSON: string(checksRaw), PlanJSON: string(planRaw), WorkJobID: jobID,
		OriginRelative: job.RelativeName, OriginRootID: m.fs.RootID(),
	}
	if err := m.store.UpsertCommit(commit); err != nil {
		m.failJob(jobID, CodeOf(err), DetailOf(err), "failed")
		return
	}

	// Backup step: independent same-volumes copy, verify hash, rename.
	m.setStatusStage(jobID, "backing_up", "backing_up", 0, sourceSize, 0)
	m.event(jobID, "", "backing_up", "started", 0, sourceSize)
	// Both the copy and clone paths hash the locked source during this step.
	sourceSHA, backupSize, cerr := m.fs.CopyFromSource(src, work, "original.partial", bucket, func(done int64) {
		m.setProgress(jobID, "backing_up", done, sourceSize, -1, "bytes")
	})
	if cerr != nil {
		_ = m.fs.RemoveWorkFile(work, "original.partial")
		m.failJob(jobID, CodeBackupFailed, DetailOf(cerr), "failed")
		return
	}
	if sourceSHA == "" || backupSize != sourceSize || m.fs.VerifyParent(src) != nil {
		m.failJob(jobID, CodeSourceChanged, "备份期间原片已变化", "failed")
		return
	}
	method := "copied"
	if work.reflink {
		method = "reflink"
	}
	m.event(jobID, "", "backing_up", method, backupSize, sourceSize)
	m.setStatusStage(jobID, "backing_up", "backup_digest", 0, sourceSize, 0)
	partial, perr := m.fs.StatWorkFile(work, "original.partial")
	if perr != nil || !privateBackup(partial, src.Stat) {
		m.failJob(jobID, CodeBackupFailed, "备份身份或权限异常", "failed")
		return
	}
	rereadSHA, rereadSize, rerr := m.fs.HashWorkFile(ctx, work, "original.partial", bucket, func(done int64) { m.setProgress(jobID, "backup_digest", done, sourceSize, -1, "bytes") })
	if rerr != nil || rereadSHA != sourceSHA || rereadSize != sourceSize {
		_ = m.fs.RemoveWorkFile(work, "original.partial")
		m.failJob(jobID, CodeBackupFailed, "备份复读校验失败", "failed")
		return
	}
	if after, err := m.fs.StatWorkFile(work, "original.partial"); err != nil || after != partial {
		m.failJob(jobID, CodeConflict, "备份复读期间身份已变化", "failed")
		return
	}
	// Persist the source digest before publishing the independently verified backup.
	originalMeta := metaFromSourceStat(src.Stat, sourceSHA)
	if err := m.store.UpdateCommit(jobID, map[string]any{"original_sha256": sourceSHA, "original_meta": originalMetaJSON(originalMeta, originalBTimeNS)}); err != nil {
		m.failJob(jobID, CodeStoreUnavailable, "备份摘要记账失败，原片未替换", "failed")
		return
	}
	if err := m.fs.FsyncWorkDir(work); err != nil {
		m.failJob(jobID, CodeBackupFailed, "备份目录刷盘失败", "failed")
		return
	}
	if err := m.fs.RenameWithinWork(work, "original.partial", "original.bak", true); err != nil {
		m.failJob(jobID, CodeBackupFailed, DetailOf(err), "failed")
		return
	}
	if err := m.fs.SyncDirs(src, work); err != nil {
		m.failJob(jobID, CodeBackupFailed, "备份目录同步失败", "failed")
		return
	}
	keepBackup = true
	backupMeta, berr := m.fs.StatWorkFile(work, "original.bak")
	if berr != nil || !privateBackup(backupMeta, src.Stat) || !sameReplacedIdentity(backupMeta, partial) {
		m.failJob(jobID, CodeConflict, "备份发布后身份异常，原片未替换", "needs_attention")
		return
	}
	backupMeta.SHA256 = sourceSHA
	backupMetaRaw, _ := json.Marshal(backupMeta)
	if err := m.store.UpdateCommit(jobID, map[string]any{
		"phase": "backup_ready", "backup_state": "ready", "backup_bytes": backupSize,
		"backup_stat": string(backupMetaRaw), "backup_meta": string(backupMetaRaw),
	}); err != nil {
		m.failJob(jobID, CodeStoreUnavailable, "备份记录失败，原片未替换，备份保留", "needs_attention")
		return
	}
	m.event(jobID, "", "backing_up", "backup_ready", backupSize, sourceSize)

	// A published backup must go through confirmed cleanup, not an untracked unlink.
	if cur := m.reloadJob(jobID); cur != nil && cur.CancelRequested {
		m.stopBeforeCommit(jobID, "cancel", work, &keepBackup)
		return
	}

	// Prepare candidate attributes and atomically replace the target.
	m.setStatusStage(jobID, "replacing", "replacing", 0, 1, 50)
	if current, err := m.fs.StatWorkFile(work, "candidate.part"); err != nil || current != candidateMeta {
		m.failJob(jobID, CodeConflict, "候选摘要计算后文件已变化", "failed")
		return
	}
	if err := m.fs.PrepareCandidate(work, src, "candidate.part"); err != nil {
		m.failJob(jobID, CodeOf(err), DetailOf(err), "failed")
		return
	}
	m.recordAttrWarnings(jobID, "replacing", work)
	outputMeta, _ := m.fs.StatWorkFile(work, "candidate.part")
	outputMeta.SHA256 = outputSHA
	outputMetaRaw, _ := json.Marshal(outputMeta)
	// Re-confirm index identity and source metadata before the intent write.
	if live, lerr := m.resolveFilmTarget(ctx, job.FilmID); lerr != nil {
		m.failJob(jobID, CodeSourceChanged, "索引目标已变化", "failed")
		return
	} else if lrel, _ := m.relativeUnderRoot(live.Path); lrel != job.RelativeName {
		m.failJob(jobID, CodeSourceChanged, "索引目标路径已变化", "failed")
		return
	}
	if err := m.fs.VerifyParent(src); err != nil {
		m.failJob(jobID, CodeOf(err), DetailOf(err), "failed")
		return
	}
	currentBackup, err := m.fs.StatWorkFile(work, "original.bak")
	currentBackup.SHA256 = sourceSHA
	if err != nil || currentBackup != backupMeta {
		m.failJob(jobID, CodeConflict, "备份身份已变化，原片未替换", "needs_attention")
		return
	}
	// Backup verified and still retained: drop any residual clean page cache
	// before the atomic switch. Advisory only; never unlinks or alters gates.
	m.fs.ReleaseWorkPages(work, "original.bak")
	if err := m.store.UpdateCommit(jobID, map[string]any{
		"phase": "replace_intent", "output_stat": string(outputMetaRaw), "output_meta": string(outputMetaRaw),
	}); err != nil {
		m.failJob(jobID, CodeOf(err), DetailOf(err), "failed")
		return
	}
	if err := m.fs.AtomicReplace(work, src, "candidate.part"); err != nil {
		// Determine whether the rename happened despite the error.
		installed := false
		if st, serr := m.fs.StatTarget(src); serr == nil && st.Size == outputSize {
			if sha, _, herr := m.hashLockedSource(ctx, src, bucket, nil); herr == nil && sha == outputSHA {
				installed = true
			}
		}
		if installed {
			_ = m.store.UpdateCommit(jobID, map[string]any{"phase": "installed"})
			m.finishJob(jobID, "needs_attention", map[string]any{
				"error_code": string(CodeRecoveryRequired), "error_detail": "替换后同步异常，需人工复核（备份保留）",
			})
			keepBackup = true
			return
		}
		_ = m.store.UpdateCommit(jobID, map[string]any{"phase": "backup_ready"})
		m.failJob(jobID, CodeOf(err), DetailOf(err), "failed")
		return
	}
	_ = m.store.UpdateCommit(jobID, map[string]any{"phase": "installed"})
	m.event(jobID, "", "replacing", "installed", 1, 1)
	// Commit critical section begins: no pause/cancel from here; release the
	// old source fd/lock and re-resolve the official path from the trusted root.
	releaseSrc()
	safeCtx := context.WithoutCancel(ctx)
	m.postReplace(safeCtx, job, commit, work, plan, outputMeta, backupMeta, originalMeta, outputSHA, sourceSHA, &keepBackup)
}

func (m *Manager) noteVerifyFailure(job *JobRecord) {
	m.mu.Lock()
	m.verifyFail++
	count := m.verifyFail
	m.mu.Unlock()
	if count >= 2 {
		m.pauseBatch(job.BatchID, "连续两片验证失败，已暂停批次")
		m.mu.Lock()
		m.verifyFail = 0
		m.mu.Unlock()
	}
}

func (m *Manager) resetVerifyFailures() {
	m.mu.Lock()
	m.verifyFail = 0
	m.mu.Unlock()
}

func (m *Manager) pauseBatch(batchID, detail string) {
	if m.store == nil || batchID == "" {
		return
	}
	paused := true
	_ = m.store.UpdateBatch(batchID, &paused, nil)
	m.event("", "", "batch", "paused", 0, 0)
	_ = detail
}

func (m *Manager) failJob(jobID string, code Code, detail, status string) {
	if status == "" {
		status = "failed"
	}
	if detail == "" {
		detail = "处理失败"
	}
	m.finishJob(jobID, status, map[string]any{
		"error_code": string(code), "error_detail": detail,
	})
	m.event(jobID, "", "job", string(code)+":"+status, 0, 0)
}

func isSkipCode(code Code) bool {
	switch code {
	case CodeNotRisk, CodeUnsupportedTracks, CodeUnsupportedVideo, CodeUnsupportedAudio,
		CodeUnsupportedMeta, CodeUnsupportedContain, CodeFragmented, CodeCorrupt,
		CodeEditUnsafe, CodeRateUncertain, CodeTooLarge:
		return true
	}
	return false
}

// stopBeforeCommit handles pause/cancel before the replace intent: the
// original file is untouched. Backups (if any) are kept for safety.
func (m *Manager) stopBeforeCommit(jobID, stop string, work *WorkDir, keepBackup *bool) {
	now := m.clock().UTC().Format(time.RFC3339)
	if stop == "pause" {
		if _, err := m.store.UpdateJob(jobID, map[string]any{
			"status": "paused", "pause_requested": 0, "error_code": "", "error_detail": "",
		}); err == nil {
			m.event(jobID, "", "pause", "paused", 0, 0)
		}
		if keepBackup != nil {
			*keepBackup = false
		}
		return
	}
	detail := "已取消（原件未动）"
	if keepBackup != nil && *keepBackup {
		detail = "已取消（原件未动，原片备份保留）"
	}
	m.finishJob(jobID, "cancelled", map[string]any{
		"cancel_requested": 1, "error_code": "CANCELLED", "error_detail": detail, "finished_at": now,
	})
	m.event(jobID, "", "cancel", "cancelled", 0, 0)
}

// postReplace runs the 325 §5.1 post-install verification on the official
// path, refresh, optional playback gate and §5.2 cleanup decision.
func (m *Manager) postReplace(ctx context.Context, job *JobRecord, commit *CommitRecord, work *WorkDir, plan *Plan, outputMeta, backupMeta, originalMeta FileMeta, outputSHA, sourceSHA string, keepBackup *bool) {
	jobID := job.ID
	m.setStatusStage(jobID, "post_verifying", "post_verify", 0, 1, 0)
	m.event(jobID, "", "post_verify", "started", 0, 1)

	// Re-open the installed inode from the trusted root.
	targetSrc, err := m.resolveOfficialTarget(ctx, job)
	if err != nil {
		m.finishJob(jobID, "needs_attention", map[string]any{
			"error_code": string(CodeRecoveryRequired), "error_detail": "已替换，复验未完成，原片备份仍在",
		})
		*keepBackup = true
		return
	}
	defer m.fs.Release(targetSrc)
	targetMeta, err := m.fs.StatTarget(targetSrc)
	if err != nil || !sameInstalledTargetMeta(targetMeta, outputMeta, originalMeta) {
		m.finishJob(jobID, "needs_attention", map[string]any{
			"error_code": string(CodeSourceChanged), "error_detail": "正式路径身份与已安装候选不一致，原片备份仍在",
		})
		m.event(jobID, "", "post_verify", "identity_mismatch", 0, 0)
		*keepBackup = true
		return
	}
	// Attribute/ACL preservation is best effort: a remaining mismatch after
	// install (including a vendor ACL/mode projection re-applying the source
	// mode) is only a safe non-blocking warning, never a replacement gate.
	if !maps.EqualFunc(targetSrc.xattrs, work.preparedAttrs, bytes.Equal) || targetMeta.Mode != outputMeta.Mode {
		m.event(jobID, "", "post_verify", "attr_best_effort_warning", 0, 0)
	}
	checksPost, verr := m.quickCheckInstalled(ctx, plan, targetSrc)
	if verr == nil {
		// QuickCheck is read-only, but a read can still refresh ctime/atime on
		// NAS filesystems (fnOS trim ACL / vendor hooks). Re-bind the official
		// path to the installed output on every stable identity field plus a
		// fresh xattr readback instead of failing on a ctime-only move.
		verr = m.verifyInstalledAfterRead(targetSrc, outputMeta, targetMeta, originalMeta)
	}
	if verr != nil {
		code := CodeOf(verr)
		if isExplicitOutputError(code) {
			m.rollbackAfterFailure(ctx, job, work, targetSrc, outputSHA, originalMeta, backupMeta, sourceSHA, outputMeta, "正式路径复验失败已回滚")
			*keepBackup = true
			return
		}
		postRaw, _ := json.Marshal(checksPost)
		_ = m.store.UpdateCommit(jobID, map[string]any{"checks_json": string(postRaw)})
		m.finishJob(jobID, "needs_attention", map[string]any{
			"error_code": string(code), "error_detail": "已替换，复验未完成，原片备份仍在",
		})
		m.event(jobID, "", "post_verify", string(code), 0, 0)
		*keepBackup = true
		return
	}
	postRaw, _ := json.Marshal(checksPost)
	now := m.clock().UTC().Format(time.RFC3339)
	if err := m.store.UpdateCommit(jobID, map[string]any{
		"phase": "verified_installed", "checks_json": string(postRaw), "postchecked_at": now,
		"check_version": CurrentCheckVersion,
	}); err != nil {
		m.finishJob(jobID, "needs_attention", map[string]any{
			"error_code": string(CodeStoreUnavailable), "error_detail": "复验通过但记录落库失败，原片备份仍在",
		})
		*keepBackup = true
		return
	}
	_, _ = m.store.UpdateJob(jobID, map[string]any{"checks_json": string(postRaw)})
	m.setProgress(jobID, "post_verify", 1, 1, 100, "step")
	m.event(jobID, "", "post_verify", "passed", 1, 1)

	// Refresh the 322 compatibility cache and read back the same identity.
	if refreshOK, detail := m.refreshCompatibility(ctx, job, targetSrc, targetMeta); !refreshOK {
		m.finishJob(jobID, "refresh_pending", map[string]any{
			"error_code": string(CodeRefreshPending), "error_detail": detail,
		})
		m.scheduleRefreshRetry(jobID)
		*keepBackup = true
		return
	}
	_ = m.store.UpdateCommit(jobID, map[string]any{"refreshed_at": m.clock().UTC().Format(time.RFC3339)})
	// 356: an owned generated preview.jpg stays valid after an in-place repair;
	// re-bind its state record to the verified target (best effort only).
	m.reconcilePreviewSource(job, targetSrc, targetMeta)

	// Optional explicit playback confirmation gate (325 require_playback).
	snapshot := m.batchSnapshot(job)
	if snapshot.RequirePlayback && !job.AwaitingPlayback {
		updated, uerr := m.store.UpdateJob(jobID, map[string]any{
			"status": "awaiting_playback", "awaiting_playback": 1,
			"error_code": "AWAITING_PLAYBACK", "error_detail": "已替换并校验，等待管理员确认飞牛实际直放",
		})
		if uerr == nil {
			m.event(updated.ID, "", "playback", "awaiting", 0, 0)
		}
		*keepBackup = true
		return
	}
	m.cleanupDecision(ctx, job, work, targetSrc, targetMeta, outputMeta, backupMeta, plan, *keepBackup, keepBackup)
}

func isExplicitOutputError(code Code) bool {
	switch code {
	case CodeDecodeError, CodePayloadChanged, CodePTSInvalid, CodeAVDrift, CodeSizeDrift, CodeNotRisk, CodeCorrupt, CodeUnsupportedTracks, CodeUnsupportedContain, CodeFragmented, CodeEditUnsafe:
		return true
	}
	return false
}

func sameReplacedIdentity(actual, expected FileMeta) bool {
	if expected.Dev != 0 || expected.Ino != 0 || actual.Dev != 0 || actual.Ino != 0 {
		if actual.Dev != expected.Dev || actual.Ino != expected.Ino {
			return false
		}
	}
	if actual.Size != expected.Size {
		return false
	}
	return actual.MTimeNS == expected.MTimeNS
}

// quickCheckInstalled runs the read-only post-install structure check against
// the locked installed fd. installedQuickCheck is an optional test seam;
// production uses the real ffprobe-backed QuickCheck.
func (m *Manager) quickCheckInstalled(ctx context.Context, plan *Plan, targetSrc *LockedSource) (*Checks, error) {
	if m.installedQuickCheck != nil {
		return m.installedQuickCheck(ctx, plan, targetSrc)
	}
	return m.runner.QuickCheck(ctx, plan, &Candidate{Path: targetSrc.Path, Size: targetSrc.Stat.Size}, targetSrc.File)
}

// verifyInstalledAfterRead re-proves that the official path still resolves to
// the installed output after a read-only QuickCheck. VerifyInstalledParent keeps
// dev/ino/size/mtime/mode/uid/gid/nlink and the extended attributes strict
// while tolerating read-induced ctime/atime refreshes; the fresh stat is then
// compared with both installed snapshots (mode stays best-effort per 360).
func (m *Manager) verifyInstalledAfterRead(targetSrc *LockedSource, outputMeta, targetMeta, originalMeta FileMeta) error {
	if err := m.fs.VerifyInstalledParent(targetSrc); err != nil {
		return err
	}
	now, err := m.fs.StatTarget(targetSrc)
	if err != nil {
		return err
	}
	if !sameInstalledTargetMeta(now, outputMeta, originalMeta) || !sameInstalledTargetMeta(now, targetMeta, originalMeta) {
		return failf(CodeSourceChanged, "正式路径身份与已安装候选不一致")
	}
	return nil
}

// reconcilePreviewSource notifies the artwork layer that a verified in-place
// replacement finished, so an owned generated preview state can be re-bound to
// the new file identity without regenerating preview.jpg. Best effort only.
func (m *Manager) reconcilePreviewSource(job *JobRecord, targetSrc *LockedSource, targetMeta FileMeta) {
	if m.deps.ReconcilePreview == nil || job == nil || targetSrc == nil {
		return
	}
	_ = m.deps.ReconcilePreview(context.Background(), job.FilmID, targetSrc.Path, targetMeta.Size, targetMeta.MTimeNS)
}

func (m *Manager) resolveOfficialTarget(ctx context.Context, job *JobRecord) (*LockedSource, error) {
	rel := job.RelativeName
	if rel == "" {
		return nil, failf(CodeSourceChanged, "缺少目标相对位置")
	}
	return m.fs.Resolve(rel, nil)
}

// verifyOfficialTarget runs the full §4.3 output-side audit from the official
// path using the protected backup as the source baseline (bound to original
// digest).
func (m *Manager) verifyOfficialTarget(ctx context.Context, plan *Plan, work *WorkDir, targetPath string, targetSize int64) (*Checks, error) {
	if plan == nil {
		return &Checks{CheckVersion: CurrentCheckVersion}, failf(CodeRecoveryRequired, "缺少源侧基准")
	}
	backupPath := filepath.Join(work.Path, "original.bak")
	backupFile, err := os.Open(backupPath)
	if err != nil {
		return &Checks{CheckVersion: CurrentCheckVersion}, failf(CodeBackupFailed, "无法读取受保护备份作为基准")
	}
	info, serr := backupFile.Stat()
	if serr != nil || !info.Mode().IsRegular() {
		_ = backupFile.Close()
		return &Checks{CheckVersion: CurrentCheckVersion}, failf(CodeBackupFailed, "受保护备份不可读")
	}
	backupSrc := &Source{
		File: backupFile, Path: backupPath, Ext: ".mp4", Size: info.Size(),
		Stat: statFromInfo(info),
	}
	checks, verr := m.runner.Verify(ctx, plan, backupSrc, &Candidate{Path: targetPath, Size: targetSize})
	_ = backupFile.Close()
	return checks, verr
}

func (m *Manager) refreshCompatibility(ctx context.Context, job *JobRecord, targetSrc *LockedSource, targetMeta FileMeta) (bool, string) {
	if m.deps.RefreshTarget == nil {
		return false, "兼容性缓存刷新接口未配置"
	}
	res, err := m.deps.RefreshTarget(ctx, job.FilmID, targetSrc.Path)
	if err != nil {
		return false, "兼容性缓存刷新失败，稍后重试"
	}
	if res == nil || res.State != "ok" || res.MissingCtts || res.Risk {
		return false, "兼容性缓存回读仍显示风险，稍后重试"
	}
	if res.Size != targetMeta.Size || (res.MTimeNS != 0 && res.MTimeNS != targetMeta.MTimeNS) {
		return false, "兼容性缓存文件身份与已安装目标不一致，稍后重试"
	}
	// Alias check: the refreshed target must still belong to the film's IDs.
	found := false
	for _, id := range res.FilmIDs {
		if id == job.FilmID {
			found = true
			break
		}
	}
	if !found && len(res.FilmIDs) > 0 {
		return false, "刷新后的别名未包含原影片 ID"
	}
	return true, ""
}

func (m *Manager) scheduleRefreshRetry(jobID string) {
	m.mu.Lock()
	m.refreshRetry[jobID] = m.clock().Add(15 * time.Second)
	m.mu.Unlock()
}

// retryRefreshJobs is called from tick to complete refresh_pending jobs.
func (m *Manager) retryRefreshJobs(ctx context.Context) {
	jobs, err := m.store.ListJobsByStatuses("refresh_pending")
	if err != nil || len(jobs) == 0 {
		return
	}
	m.mu.Lock()
	busy := m.busyJobID
	m.mu.Unlock()
	if busy != "" {
		return
	}
	for _, job := range jobs {
		m.mu.Lock()
		at := m.refreshRetry[job.ID]
		m.mu.Unlock()
		if !at.IsZero() && m.clock().Before(at) {
			continue
		}
		m.dispatchJob(ctx, job, "run")
		return
	}
}

// finalizeInstalled resumes after confirm_playback: re-lock target, recheck
// identity/digest and refresh result, then proceed to cleanup decision.
func (m *Manager) finalizeInstalled(ctx context.Context, job *JobRecord) {
	commit, _ := m.store.GetCommit(job.ID)
	if commit == nil {
		m.finishJob(job.ID, "needs_attention", map[string]any{"error_code": string(CodeRecoveryRequired), "error_detail": "缺少提交记录"})
		return
	}
	var plan Plan
	if commit.PlanJSON == "" || json.Unmarshal([]byte(commit.PlanJSON), &plan) != nil {
		m.finishJob(job.ID, "needs_attention", map[string]any{"error_code": string(CodeRecoveryRequired), "error_detail": "缺少源侧基准，原片备份仍在"})
		return
	}
	var outputMeta, backupMeta, originalMeta FileMeta
	_ = json.Unmarshal([]byte(commit.OutputMeta), &outputMeta)
	_ = json.Unmarshal([]byte(commit.BackupMeta), &backupMeta)
	_ = json.Unmarshal([]byte(commit.OriginalMeta), &originalMeta)
	work, werr := m.openWorkForJob(job)
	if werr != nil {
		m.finishJob(job.ID, "needs_attention", map[string]any{
			"error_code": string(CodeRecoveryRequired), "error_detail": "无法打开任务工作目录（备份待核）",
		})
		return
	}
	keepBackup := true
	defer func() { m.releaseWork(work, keepBackup) }()
	targetSrc, err := m.resolveOfficialTarget(ctx, job)
	if err != nil {
		m.finishJob(job.ID, "needs_attention", map[string]any{"error_code": string(CodeSourceChanged), "error_detail": "正式文件无法重新打开，原片备份仍在"})
		return
	}
	defer m.fs.Release(targetSrc)
	targetMeta, err := m.fs.StatTarget(targetSrc)
	if err != nil || !sameInstalledTargetMeta(targetMeta, outputMeta, originalMeta) {
		m.finishJob(job.ID, "needs_attention", map[string]any{"error_code": string(CodeSourceChanged), "error_detail": "正式文件身份已变化，原片备份仍在"})
		return
	}
	if sha, _, herr := m.hashLockedSource(ctx, targetSrc, NewRateBucket(m.currentPolicy().IOMiBS, m.clock), nil); herr != nil || sha != commit.OutputSHA256 {
		m.finishJob(job.ID, "needs_attention", map[string]any{"error_code": string(CodePayloadChanged), "error_detail": "正式文件摘要与记录不一致，原片备份仍在"})
		return
	}
	if ok, detail := m.refreshCompatibility(ctx, job, targetSrc, targetMeta); !ok {
		m.finishJob(job.ID, "refresh_pending", map[string]any{"error_code": string(CodeRefreshPending), "error_detail": detail})
		m.scheduleRefreshRetry(job.ID)
		return
	}
	_ = m.store.UpdateCommit(job.ID, map[string]any{"refreshed_at": m.clock().UTC().Format(time.RFC3339)})
	m.reconcilePreviewSource(job, targetSrc, targetMeta)
	job.AwaitingPlayback = false
	m.cleanupDecision(ctx, job, work, targetSrc, targetMeta, outputMeta, backupMeta, &plan, true, &keepBackup)
}

func (m *Manager) openWorkForJob(job *JobRecord) (*WorkDir, error) {
	src, err := m.fs.Resolve(job.RelativeName, nil)
	if err != nil {
		return nil, err
	}
	workID := job.ID
	if commit, _ := m.store.GetCommit(job.ID); commit != nil && commit.WorkJobID != "" {
		workID = commit.WorkJobID
	}
	work, werr := m.fs.OpenWorkDir(src, workID)
	if werr != nil {
		m.fs.Release(src)
		return nil, werr
	}
	// WorkDir keeps the parent fd; release our resolve lock after opening.
	m.fs.Release(src)
	return work, nil
}

// cleanupDecision implements the 325 §5.2 auto-delete gate.
func (m *Manager) cleanupDecision(ctx context.Context, job *JobRecord, work *WorkDir, targetSrc *LockedSource, targetMeta, outputMeta, backupMeta FileMeta, plan *Plan, haveBackup bool, keepBackup *bool) {
	jobID := job.ID
	commit, _ := m.store.GetCommit(jobID)
	if commit == nil {
		m.finishJob(jobID, "needs_attention", map[string]any{"error_code": string(CodeRecoveryRequired), "error_detail": "缺少提交记录"})
		return
	}
	snapshot := m.batchSnapshot(job)
	current, _ := m.store.Policy()
	// 368: mode is a best-effort attribute (360); the recorded original source
	// mode is tolerated when a vendor ACL/mode projection re-applies it to the
	// installed official path. Everything else stays strict.
	var originalMeta FileMeta
	_ = json.Unmarshal([]byte(commit.OriginalMeta), &originalMeta)
	// Authorization: only tasks consented at submit time AND still allowed now.
	if !haveBackup || commit.BackupState != "ready" {
		m.finishJob(jobID, "success_retained", map[string]any{"error_code": "", "error_detail": ""})
		return
	}
	// 357: a quick structural proof is eligible for the existing
	// intent+unlink cleanup path as well, because target identity, the private
	// backup identity and the persisted ledger are all re-verified below
	// before the intent write; no full decode or second whole-file digest is
	// required. Any other/incomplete evidence retains the backup.
	var proof Checks
	if json.Unmarshal([]byte(commit.ChecksJSON), &proof) != nil || proof.CheckVersion != CurrentCheckVersion {
		m.finishJob(jobID, "success_retained", map[string]any{"error_code": "", "error_detail": "复验证据缺失，保留原片备份待核"})
		m.event(jobID, "", "cleanup", "retained", 0, 0)
		return
	}
	fullProof := !proof.Quick && proof.Passed && proof.VideoPayloadOK && proof.AudioPayloadOK && proof.DecodedFrames > 0
	quickProof := proof.Quick && proof.Passed && proof.StructureOK && proof.CandidateHasCtts &&
		proof.CttsHasNonzero && proof.AudioParamsOK && proof.CandidateSize > 0 && proof.CandidateSize == targetMeta.Size
	if !fullProof && !quickProof {
		m.finishJob(jobID, "success_retained", map[string]any{"error_code": "", "error_detail": "快速校验证据不完整或未通过；原片备份已保留"})
		m.event(jobID, "", "cleanup", "retained", 0, 0)
		return
	}
	if !snapshot.AutoDeleteVerifiedBackup || !current.AutoDeleteVerifiedBackup {
		detail := "检查通过，按策略保留原片备份"
		if snapshot.AutoDeleteVerifiedBackup && !current.AutoDeleteVerifiedBackup {
			detail = "管理员已关闭自动删除，原片备份保留"
		}
		m.finishJob(jobID, "success_retained", map[string]any{"error_code": "", "error_detail": detail})
		m.event(jobID, "", "cleanup", "retained", 0, 0)
		return
	}
	if commit.Phase != "verified_installed" || commit.PostCheckedAt == "" || commit.CheckVersion != CurrentCheckVersion ||
		!isSHA256Hex(commit.OutputSHA256) || !isSHA256Hex(commit.OriginalSHA256) {
		m.finishJob(jobID, "success_retained", map[string]any{"error_code": "", "error_detail": "复验证据不完整，保留原片备份待核"})
		return
	}
	// CanDelete: identity re-check before intent.
	if nowJob := m.reloadJob(jobID); nowJob == nil || nowJob.CancelRequested || nowJob.PauseRequested {
		m.finishJob(jobID, "success_retained", map[string]any{"error_code": "", "error_detail": "任务出现取消/暂停位，保留原片备份待核"})
		return
	}
	targetNow, terr := m.fs.StatTarget(targetSrc)
	if terr != nil || !sameInstalledTargetMeta(targetNow, outputMeta, originalMeta) || !sameInstalledTargetMeta(targetMeta, outputMeta, originalMeta) {
		m.finishJob(jobID, "success_retained", map[string]any{"error_code": "", "error_detail": "目标身份已变化，保留原片备份待核"})
		return
	}
	// Re-read the locked target's attributes/xattrs (and tolerate only a
	// read-induced ctime move) before authorizing the unlink intent.
	if err := m.fs.VerifyInstalledParent(targetSrc); err != nil {
		m.finishJob(jobID, "success_retained", map[string]any{"error_code": "", "error_detail": "目标身份已变化，保留原片备份待核"})
		return
	}
	backupNow, berr := m.fs.StatWorkFile(work, "original.bak")
	if berr != nil || !sameInstalledFileMeta(backupNow, backupMeta) || backupNow.CTimeNS != backupMeta.CTimeNS ||
		!privateInstalledBackup(backupNow, targetSrc.Stat) {
		m.finishJob(jobID, "success_retained", map[string]any{"error_code": "", "error_detail": "备份身份与验收记录不一致，保留待核"})
		return
	}
	if (backupNow.Dev != 0 || backupNow.Ino != 0 || targetNow.Dev != 0 || targetNow.Ino != 0) &&
		backupNow.Dev == targetNow.Dev && backupNow.Ino == targetNow.Ino {
		m.finishJob(jobID, "success_retained", map[string]any{"error_code": "", "error_detail": "备份与目标 inode 相同，保留待核"})
		return
	}
	// Short CAS intent write: if it fails we never unlink.
	now := m.clock().UTC().Format(time.RFC3339)
	if err := m.store.UpdateCommit(jobID, map[string]any{
		"phase": "cleanup_intent", "backup_state": "cleanup_intent", "cleanup_intent_at": now,
	}); err != nil {
		m.finishJob(jobID, "success_retained", map[string]any{"error_code": "", "error_detail": "删除意图落库失败，原片备份保留"})
		return
	}
	m.event(jobID, "", "cleanup", "intent", backupMeta.Size, backupMeta.Size)
	if err := m.fs.DeleteBackup(work, backupNow, targetNow); err != nil {
		code := CodeOf(err)
		if code == CodeCleanupUnknown {
			_ = m.store.UpdateCommit(jobID, map[string]any{
				"phase": "cleanup_unknown", "backup_state": "cleanup_unknown", "cleanup_code": "cleanup_unknown",
			})
			m.finishJob(jobID, "cleanup_unknown", map[string]any{
				"error_code": string(CodeCleanupUnknown), "error_detail": "删除结果待核，暂不可恢复",
			})
			m.pauseBatch(job.BatchID, "清理结果不明，已暂停批次")
			m.event(jobID, "", "cleanup", "unknown", 0, 0)
			return
		}
		_ = m.store.UpdateCommit(jobID, map[string]any{
			"phase": "verified_installed", "backup_state": "cleanup_failed", "cleanup_code": string(CodeCleanupFailed),
		})
		m.finishJob(jobID, "cleanup_failed", map[string]any{
			"error_code": string(CodeCleanupFailed), "error_detail": "修复通过，删除失败，原片备份仍在",
		})
		m.pauseBatch(job.BatchID, "删除失败，已暂停批次")
		m.event(jobID, "", "cleanup", "failed", 0, 0)
		return
	}
	// Unlink+fsync succeeded; record final audit. If the DB write fails we can
	// no longer guarantee the original remains -> cleanup_unknown.
	if err := m.store.UpdateCommit(jobID, map[string]any{
		"phase": "cleaned", "backup_state": "deleted", "deleted_at": now, "cleanup_code": "deleted",
	}); err != nil {
		_, _ = m.store.UpdateJob(jobID, map[string]any{
			"status": "cleanup_unknown", "error_code": string(CodeCleanupUnknown), "error_detail": "删除后记账失败，结果待核",
		})
		return
	}
	m.finishJob(jobID, "success", map[string]any{"error_code": "", "error_detail": ""})
	m.event(jobID, "", "cleanup", "deleted", backupMeta.Size, backupMeta.Size)
	if keepBackup != nil {
		*keepBackup = false
	}
	if avail, _, err := m.fs.FreeSpace(); err == nil {
		m.event(jobID, "", "cleanup", "free_bytes", avail, 0)
	}
}

// rollbackAfterFailure implements §5.4: only when the target is our installed
// output and the backup is intact; otherwise freeze for manual review.
func (m *Manager) rollbackAfterFailure(ctx context.Context, job *JobRecord, work *WorkDir, targetSrc *LockedSource, outputSHA string, originalMeta, backupMeta FileMeta, sourceSHA string, outputMeta FileMeta, detail string) {
	jobID := job.ID
	commit, _ := m.store.GetCommit(jobID)
	if commit == nil {
		m.finishJob(jobID, "needs_attention", map[string]any{"error_code": string(CodeRecoveryRequired), "error_detail": detail})
		return
	}
	// Only pay for an installed-file digest when actually about to roll back.
	if sha, _, err := m.hashLockedSource(ctx, targetSrc, NewRateBucket(m.currentPolicy().IOMiBS, m.clock), nil); err != nil || sha != outputSHA {
		m.finishJob(jobID, "needs_attention", map[string]any{"error_code": string(CodeSourceChanged), "error_detail": "目标摘要不符，回滚中止，原片备份保留"})
		return
	}
	now := m.clock().UTC().Format(time.RFC3339)
	if err := m.store.UpdateCommit(jobID, map[string]any{"phase": "restore_intent", "cleanup_intent_at": now}); err != nil {
		m.finishJob(jobID, "needs_attention", map[string]any{"error_code": string(CodeRecoveryRequired), "error_detail": detail + "；回滚意图落库失败，备份保留"})
		return
	}
	if err := m.fs.CopyBackupToRestore(work, sourceSHA, NewRateBucket(m.currentPolicy().IOMiBS, m.clock)); err != nil {
		m.finishJob(jobID, "needs_attention", map[string]any{"error_code": string(CodeRecoveryRequired), "error_detail": detail + "；回滚副本失败，备份保留"})
		return
	}
	origStat := SourceStat{UID: originalMeta.UID, GID: originalMeta.GID, Mode: originalMeta.Mode, MTimeNS: originalMeta.MTimeNS}
	tmpSrc := *targetSrc
	tmpSrc.Stat = origStat
	if err := m.fs.ApplySourceAttrs(work, &tmpSrc, "restore.part"); err != nil {
		m.finishJob(jobID, "needs_attention", map[string]any{"error_code": string(CodeRecoveryRequired), "error_detail": detail + "；回滚属性恢复失败，备份保留"})
		return
	}
	m.recordAttrWarnings(jobID, "rollback", work)
	if err := m.fs.AtomicReplace(work, targetSrc, "restore.part"); err != nil {
		m.finishJob(jobID, "needs_attention", map[string]any{"error_code": string(CodeRecoveryRequired), "error_detail": detail + "；回滚替换失败，备份保留"})
		return
	}
	// Re-open and verify the restored original digest.
	m.fs.Release(targetSrc)
	restored, rerr := m.resolveOfficialTarget(ctx, job)
	if rerr == nil {
		defer m.fs.Release(restored)
		sha, _, herr := m.hashLockedSource(ctx, restored, NewRateBucket(m.currentPolicy().IOMiBS, m.clock), nil)
		if herr != nil || sha != sourceSHA {
			rerr = failf(CodeRecoveryRequired, "回滚后摘要不符")
		}
		_ = m.fs.RemoveWorkFile(work, "restore.part")
	}
	if rerr != nil {
		m.finishJob(jobID, "needs_attention", map[string]any{"error_code": string(CodeRecoveryRequired), "error_detail": detail + "；回滚后核对失败，备份保留"})
		return
	}
	if m.deps.RefreshTarget != nil {
		_, _ = m.deps.RefreshTarget(ctx, job.FilmID, restored.Path)
	}
	_ = m.store.UpdateCommit(jobID, map[string]any{"phase": "rolled_back", "backup_state": "ready"})
	m.finishJob(jobID, "rolled_back", map[string]any{"error_code": string(CodeAVDrift), "error_detail": detail})
	m.event(jobID, "", "rollback", "rolled_back", 0, 0)
}

func (m *Manager) currentPolicy() Policy {
	if m.store == nil {
		return DefaultPolicy()
	}
	p, err := m.store.Policy()
	if err != nil {
		return DefaultPolicy()
	}
	return p
}

// ---------------------------------------------------------------------------
// Manual restore / cleanup (same serial slot)
// ---------------------------------------------------------------------------

func (m *Manager) restoreJob(ctx context.Context, job *JobRecord, actorID string) (map[string]any, error) {
	jobID := job.ID
	commit, _ := m.store.GetCommit(jobID)
	if commit == nil || commit.BackupState != "ready" {
		m.finishJob(jobID, "needs_attention", map[string]any{"error_code": string(CodeRecoveryRequired), "error_detail": "没有可验证的原片备份，无法恢复"})
		return nil, failf(CodeConflict, "没有可验证的原片备份")
	}
	targetSrc, err := m.resolveOfficialTarget(ctx, job)
	if err != nil {
		m.finishJob(jobID, "needs_attention", map[string]any{"error_code": string(CodeSourceChanged), "error_detail": "无法打开目标文件，恢复中止"})
		return nil, err
	}
	defer m.fs.Release(targetSrc)
	var outputMeta, originalMeta, backupMeta FileMeta
	_ = json.Unmarshal([]byte(commit.OutputMeta), &outputMeta)
	_ = json.Unmarshal([]byte(commit.OriginalMeta), &originalMeta)
	_ = json.Unmarshal([]byte(commit.BackupMeta), &backupMeta)
	// Verify current target is still the installed output before restoring.
	targetNow, terr := m.fs.StatTarget(targetSrc)
	if terr != nil || (outputMeta.Size != 0 && !sameReplacedIdentity(targetNow, outputMeta)) {
		// Target might already be the original (e.g. awaiting/rolled back);
		// only allow if its digest already matches original.
		sha, _, herr := m.hashLockedSource(ctx, targetSrc, nil, nil)
		if herr != nil || sha != commit.OriginalSHA256 {
			m.finishJob(jobID, "needs_attention", map[string]any{"error_code": string(CodeSourceChanged), "error_detail": "目标文件已被外部更改，恢复需人工复核"})
			return nil, failf(CodeConflict, "目标文件已被外部更改")
		}
	}
	// targetSrc already holds the exclusive source flock; do not resolve it twice.
	workID := commit.WorkJobID
	if workID == "" {
		workID = job.ID
	}
	work, werr := m.fs.OpenWorkDir(targetSrc, workID)
	if werr != nil {
		m.finishJob(jobID, "needs_attention", map[string]any{"error_code": string(CodeRecoveryRequired), "error_detail": "无法打开备份目录"})
		return nil, werr
	}
	defer m.releaseWork(work, true)
	backupNow, berr := m.fs.StatWorkFile(work, "original.bak")
	if berr != nil || backupNow.Size != backupMeta.Size || backupNow.Ino != backupMeta.Ino {
		m.finishJob(jobID, "needs_attention", map[string]any{"error_code": string(CodeBackupFailed), "error_detail": "备份文件不可用或身份不符"})
		return nil, failf(CodeBackupFailed, "备份文件不可用或身份不符")
	}
	now := m.clock().UTC().Format(time.RFC3339)
	if err := m.store.UpdateCommit(jobID, map[string]any{"phase": "restore_intent", "cleanup_intent_at": now}); err != nil {
		m.finishJob(jobID, "needs_attention", map[string]any{"error_code": string(CodeStoreUnavailable), "error_detail": "恢复意图落库失败"})
		return nil, err
	}
	bucket := NewRateBucket(m.currentPolicy().IOMiBS, m.clock)
	if err := m.fs.CopyBackupToRestore(work, commit.OriginalSHA256, bucket); err != nil {
		m.finishJob(jobID, "needs_attention", map[string]any{"error_code": string(CodeBackupFailed), "error_detail": "恢复副本创建失败，备份保留"})
		return nil, err
	}
	origStat := SourceStat{UID: originalMeta.UID, GID: originalMeta.GID, Mode: originalMeta.Mode, MTimeNS: originalMeta.MTimeNS}
	tmpSrc := *targetSrc
	tmpSrc.Stat = origStat
	if err := m.fs.ApplySourceAttrs(work, &tmpSrc, "restore.part"); err != nil {
		m.finishJob(jobID, "needs_attention", map[string]any{"error_code": string(CodeBackupFailed), "error_detail": "恢复属性失败，备份保留"})
		return nil, err
	}
	m.recordAttrWarnings(jobID, "restore", work)
	if err := m.fs.AtomicReplace(work, targetSrc, "restore.part"); err != nil {
		m.finishJob(jobID, "needs_attention", map[string]any{"error_code": string(CodeRecoveryRequired), "error_detail": "恢复替换失败，备份保留"})
		return nil, err
	}
	m.fs.Release(targetSrc)
	restored, rerr := m.resolveOfficialTarget(ctx, job)
	if rerr != nil {
		m.finishJob(jobID, "needs_attention", map[string]any{"error_code": string(CodeRecoveryRequired), "error_detail": "恢复后无法重开目标"})
		return nil, rerr
	}
	sha, _, herr := m.hashLockedSource(ctx, restored, bucket, nil)
	if herr != nil || sha != commit.OriginalSHA256 {
		m.fs.Release(restored)
		m.finishJob(jobID, "needs_attention", map[string]any{"error_code": string(CodeRecoveryRequired), "error_detail": "恢复后摘要核对失败，备份保留"})
		return nil, failf(CodeRecoveryRequired, "恢复后摘要核对失败")
	}
	if m.deps.RefreshTarget != nil {
		_, _ = m.deps.RefreshTarget(ctx, job.FilmID, restored.Path)
	}
	m.fs.Release(restored)
	_ = m.store.UpdateCommit(jobID, map[string]any{"phase": "rolled_back", "backup_state": "ready", "cleanup_code": "restored"})
	m.finishJob(jobID, "rolled_back", map[string]any{"error_code": "RESTORED", "error_detail": "管理员恢复原片完成，备份保留"})
	m.event(jobID, actorID, "restore", "restored", backupNow.Size, backupNow.Size)
	keepBackup := true
	_ = keepBackup
	return map[string]any{"ok": true, "job_id": jobID, "status": "rolled_back"}, nil
}

// originalRepairBTimeNS returns the birth time persisted in
// commits.original_meta. A consecutive repair of a file whose preserved mtime
// still matches the previously recorded original mtime inherits that earlier
// original btime_ns, so the film keeps its original library position instead
// of the previous repair's new inode time.
// captureOriginalCreationTime resolves the film's pre-repair original birth
// time (durable store first, then the repair ledger inheritance, then the
// source's own btime) and persists it to media_creation_time.sqlite3 before the
// target inode is replaced. It returns the value recorded in original_meta
// (btime_ns stays 0 when the filesystem exposes no birth time; the durable
// store falls back to the pre-repair mtime so the original position survives).
func (m *Manager) captureOriginalCreationTime(job *JobRecord, target *FilmTarget, src *LockedSource) (int64, error) {
	if src == nil {
		return 0, nil
	}
	ids := make([]string, 0, 4)
	paths := make([]string, 0, 4)
	add := func(list []string, value string) []string {
		value = strings.TrimSpace(value)
		if value == "" {
			return list
		}
		for _, existing := range list {
			if existing == value {
				return list
			}
		}
		return append(list, value)
	}
	if job != nil {
		ids = add(ids, job.FilmID)
	}
	if target != nil {
		ids = add(ids, target.FilmID)
		for _, id := range target.FilmIDs {
			ids = add(ids, id)
		}
		paths = add(paths, target.Path)
	}
	paths = add(paths, src.Path)
	originalBTimeNS := m.originalRepairBTimeNS(job, src)
	if prior, ok := mediatime.LookupOriginalTime(m.deps.DataDir, ids, paths); ok && prior > 0 {
		originalBTimeNS = prior
	}
	durableNS := originalBTimeNS
	if durableNS <= 0 {
		durableNS = src.Stat.MTimeNS
	}
	if durableNS <= 0 {
		return originalBTimeNS, nil
	}
	if err := mediatime.RecordOriginalTime(m.deps.DataDir, ids, paths, durableNS); err != nil {
		return originalBTimeNS, err
	}
	return originalBTimeNS, nil
}

func (m *Manager) originalRepairBTimeNS(job *JobRecord, src *LockedSource) int64 {
	if src == nil {
		return 0
	}
	return m.inheritOriginalBTime(job, src.Stat.MTimeNS, sourceBTimeNS(src))
}

func (m *Manager) inheritOriginalBTime(job *JobRecord, srcMTimeNS, currentBTimeNS int64) int64 {
	if currentBTimeNS <= 0 || job == nil || job.FilmID == "" || m.store == nil {
		return currentBTimeNS
	}
	prev := m.store.PreviousOriginalMeta(job.FilmID, job.ID)
	if prev == "" {
		return currentBTimeNS
	}
	var prior struct {
		BTimeNS int64 `json:"btime_ns"`
		MTimeNS int64 `json:"mtime_ns"`
	}
	if json.Unmarshal([]byte(prev), &prior) != nil {
		return currentBTimeNS
	}
	if prior.BTimeNS > 0 && prior.MTimeNS > 0 && prior.MTimeNS == srcMTimeNS {
		return prior.BTimeNS
	}
	return currentBTimeNS
}

// sameMetaExact reports exact equality of every persisted identity and
// metadata field (never the digest).
func sameMetaExact(actual, expected FileMeta) bool {
	return actual.Dev == expected.Dev && actual.Ino == expected.Ino && actual.Size == expected.Size &&
		actual.MTimeNS == expected.MTimeNS && actual.CTimeNS == expected.CTimeNS && actual.Mode == expected.Mode &&
		actual.UID == expected.UID && actual.GID == expected.GID && actual.Nlink == expected.Nlink
}

func isSHA256Hex(value string) bool {
	if len(value) != 64 {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// cleanupBackupPrivate requires the backup to be a private 0600 single-link
// copy of the original on its own inode. On Linux (strict) every POSIX field
// must be present; the non-Linux test sandbox cannot observe dev/ino/ctime/
// ownership, so it can only check size and distinct inode.
func cleanupBackupPrivate(backupNow, target, original FileMeta, strict bool) bool {
	if backupNow.Size <= 0 || backupNow.Size != original.Size || backupNow.Size != target.Size {
		return false
	}
	if backupNow.Ino != 0 && backupNow.Dev == target.Dev && backupNow.Ino == target.Ino {
		return false
	}
	if !strict {
		return true
	}
	if backupNow.Dev != target.Dev || backupNow.Ino == 0 || backupNow.Ino == target.Ino {
		return false
	}
	if backupNow.Nlink != 1 || backupNow.Mode&0170000 != 0100000 || backupNow.Mode&07777 != 0600 {
		return false
	}
	return backupNow.UID == uint32(os.Geteuid())
}

// cleanupFastPathEligible proves that an unreplaced job's backup can be deleted
// from persisted metadata alone: the commit never left backup_ready, the
// current target still equals both the original snapshot and the plan source
// snapshot, and the backup still equals the verified backup snapshot as a
// private copy on its own inode. Any missing or mismatched field returns false
// so cleanupJob falls back to the full digest + verifyOfficialTarget path.
func cleanupFastPathEligible(commit *CommitRecord, plan Plan, targetMeta FileMeta, targetStat SourceStat, original, backupMeta, backupNow FileMeta, strict bool) bool {
	if commit == nil || commit.Phase != "backup_ready" || commit.BackupState != "ready" {
		return false
	}
	if !isSHA256Hex(commit.OriginalSHA256) || original.SHA256 != commit.OriginalSHA256 || backupMeta.SHA256 != commit.OriginalSHA256 {
		return false
	}
	if strict && (original.Dev == 0 || original.Ino == 0 || original.MTimeNS == 0 || original.CTimeNS == 0 || original.Nlink == 0 ||
		backupNow.MTimeNS == 0 || backupNow.CTimeNS == 0) {
		return false
	}
	if !sameMetaExact(original, metaFromSourceStat(targetStat, "")) || !sameMetaExact(original, targetMeta) {
		return false
	}
	if !sameMetaExact(original, metaFromSourceStat(plan.SourceStat, "")) {
		return false
	}
	if !sameMetaExact(backupMeta, backupNow) {
		return false
	}
	return cleanupBackupPrivate(backupNow, targetMeta, original, strict)
}

// cleanupJob handles explicit admin cleanup: it re-walks §5.1 evidence before
// allowing the same intent+unlink path.
func (m *Manager) cleanupJob(ctx context.Context, job *JobRecord) error {
	jobID := job.ID
	commit, _ := m.store.GetCommit(jobID)
	if commit == nil || commit.BackupState != "ready" {
		m.finishJob(jobID, "success_retained", map[string]any{"error_code": "", "error_detail": "备份已删除或无可用备份"})
		return failf(CodeConflict, "没有可清理的备份")
	}
	// Cleaning is a non-measured stage: publish it before any verification so
	// the UI never keeps showing the previous stage percentage.
	m.setStatusStage(jobID, "cleaning", "cleaning", 0, 0, 0)
	var plan Plan
	if commit.PlanJSON == "" || json.Unmarshal([]byte(commit.PlanJSON), &plan) != nil {
		m.finishJob(jobID, "needs_attention", map[string]any{"error_code": string(CodeRecoveryRequired), "error_detail": "缺少源侧基准，无法复核清理"})
		return failf(CodeRecoveryRequired, "缺少源侧基准")
	}
	var outputMeta, backupMeta, originalMeta FileMeta
	_ = json.Unmarshal([]byte(commit.OutputMeta), &outputMeta)
	_ = json.Unmarshal([]byte(commit.BackupMeta), &backupMeta)
	_ = json.Unmarshal([]byte(commit.OriginalMeta), &originalMeta)
	work, werr := m.openWorkForJob(job)
	if werr != nil {
		m.finishJob(jobID, "needs_attention", map[string]any{"error_code": string(CodeRecoveryRequired), "error_detail": "无法打开备份目录"})
		return werr
	}
	keepBackup := true
	defer func() { m.releaseWork(work, keepBackup) }()
	targetSrc, err := m.resolveOfficialTarget(ctx, job)
	if err != nil {
		m.finishJob(jobID, "needs_attention", map[string]any{"error_code": string(CodeSourceChanged), "error_detail": "无法打开目标文件，清理中止"})
		return err
	}
	defer m.fs.Release(targetSrc)
	targetMeta, terr := m.fs.StatTarget(targetSrc)
	if terr != nil {
		m.finishJob(jobID, "needs_attention", map[string]any{"error_code": string(CodeSourceChanged), "error_detail": "目标不存在，清理中止"})
		return failf(CodeConflict, "目标不存在")
	}
	// 354: an unreplaced job (commit never left backup_ready) whose current
	// target and backup metadata still exactly match the persisted snapshots
	// cannot have changed, so the two whole-file digests are redundant. Any
	// mismatch or missing field falls back to the full digest + official audit.
	strict := runtime.GOOS == "linux"
	var backupNow FileMeta
	backupChecked := false
	fastPath := false
	if commit.Phase == "backup_ready" {
		if st, berr := m.fs.StatWorkFile(work, "original.bak"); berr == nil {
			backupNow, backupChecked = st, true
			fastPath = cleanupFastPathEligible(commit, plan, targetMeta, targetSrc.Stat, originalMeta, backupMeta, backupNow, strict)
		}
	}
	bucket := NewRateBucket(m.currentPolicy().IOMiBS, m.clock)
	originalTarget := fastPath
	if !fastPath {
		hashSource := m.hashLockedSource
		if m.cleanupHashSource != nil {
			hashSource = m.cleanupHashSource
		}
		sha, _, herr := hashSource(ctx, targetSrc, bucket, nil)
		if herr != nil {
			m.finishJob(jobID, "needs_attention", map[string]any{"error_code": string(CodeRecoveryRequired), "error_detail": "无法读取目标摘要，清理中止"})
			return failf(CodeRecoveryRequired, "无法读取目标摘要")
		}
		originalTarget = sha == commit.OriginalSHA256
		if originalTarget && commit.Phase != "rolled_back" {
			if json.Unmarshal([]byte(commit.OriginalMeta), &originalMeta) != nil || !sameReplacedIdentity(targetMeta, originalMeta) {
				m.finishJob(jobID, "needs_attention", map[string]any{"error_code": string(CodeSourceChanged), "error_detail": "原片身份变化，备份保留"})
				return failf(CodeSourceChanged, "原片身份变化")
			}
		}
		if !originalTarget {
			if !sameReplacedIdentity(targetMeta, outputMeta) || sha != commit.OutputSHA256 {
				m.finishJob(jobID, "needs_attention", map[string]any{"error_code": string(CodePayloadChanged), "error_detail": "目标摘要或身份不符，清理中止"})
				return failf(CodePayloadChanged, "目标摘要或身份不符")
			}
			// Re-run §4.3 audit from the official path before manual cleanup.
			checks, verr := m.verifyOfficialTarget(ctx, &plan, work, targetSrc.Path, targetMeta.Size)
			if verr != nil || checks == nil || !checks.Passed {
				m.finishJob(jobID, "cleanup_failed", map[string]any{"error_code": string(CodeCleanupFailed), "error_detail": "复核未通过，保留原片备份"})
				return failf(CodeCleanupFailed, "复核未通过")
			}
			nowCheck := m.clock().UTC().Format(time.RFC3339)
			_ = m.store.UpdateCommit(jobID, map[string]any{"postchecked_at": nowCheck, "checks_json": mustJSON(checks), "phase": "verified_installed"})
		}
	}
	if !backupChecked {
		st, berr := m.fs.StatWorkFile(work, "original.bak")
		if berr != nil {
			m.finishJob(jobID, "cleanup_failed", map[string]any{"error_code": string(CodeCleanupFailed), "error_detail": "备份身份不符，保留待核"})
			return failf(CodeCleanupFailed, "备份身份不符")
		}
		backupNow = st
	}
	if backupNow.Dev != backupMeta.Dev || backupNow.Ino != backupMeta.Ino || backupNow.Size != backupMeta.Size {
		m.finishJob(jobID, "cleanup_failed", map[string]any{"error_code": string(CodeCleanupFailed), "error_detail": "备份身份不符，保留待核"})
		return failf(CodeCleanupFailed, "备份身份不符")
	}
	if originalTarget {
		if fastPath {
			if !cleanupBackupPrivate(backupNow, targetMeta, originalMeta, strict) || !privateBackup(backupNow, targetSrc.Stat) {
				m.finishJob(jobID, "cleanup_failed", map[string]any{"error_code": string(CodeCleanupFailed), "error_detail": "备份身份或权限异常，保留待核"})
				return failf(CodeCleanupFailed, "备份身份或权限异常")
			}
		} else if bsha, bsize, bherr := m.fs.HashWorkFile(ctx, work, "original.bak", bucket, nil); bherr != nil || bsha != commit.OriginalSHA256 || bsize != backupNow.Size || !privateBackup(backupNow, targetSrc.Stat) {
			m.finishJob(jobID, "cleanup_failed", map[string]any{"error_code": string(CodeCleanupFailed), "error_detail": "备份摘要核对失败，保留待核"})
			return failf(CodeCleanupFailed, "备份摘要核对失败")
		}
	}
	now := m.clock().UTC().Format(time.RFC3339)
	// Hashing or verifying a large backup can outlast an external rename.
	if err := m.fs.VerifyParent(targetSrc); err != nil {
		m.finishJob(jobID, "needs_attention", map[string]any{"error_code": string(CodeSourceChanged), "error_detail": "清理期间目标变化，备份保留"})
		return err
	}
	if err := m.store.UpdateCommit(jobID, map[string]any{"phase": "cleanup_intent", "backup_state": "cleanup_intent", "cleanup_intent_at": now}); err != nil {
		m.finishJob(jobID, "cleanup_failed", map[string]any{"error_code": string(CodeStoreUnavailable), "error_detail": "清理意图落库失败，备份保留"})
		return err
	}
	if err := m.fs.DeleteBackup(work, backupNow, targetMeta); err != nil {
		remaining, statErr := m.fs.StatWorkFile(work, "original.bak")
		if CodeOf(err) == CodeCleanupUnknown || statErr != nil || remaining != backupNow {
			_ = m.store.UpdateCommit(jobID, map[string]any{"phase": "cleanup_unknown", "backup_state": "cleanup_unknown", "cleanup_code": "cleanup_unknown"})
			m.finishJob(jobID, "cleanup_unknown", map[string]any{"error_code": string(CodeCleanupUnknown), "error_detail": "删除结果待核，暂不可恢复"})
			return err
		}
		_ = m.store.UpdateCommit(jobID, map[string]any{"phase": commit.Phase, "backup_state": "ready", "cleanup_code": string(CodeCleanupFailed)})
		m.finishJob(jobID, "cleanup_failed", map[string]any{"error_code": string(CodeCleanupFailed), "error_detail": "删除失败，原片备份仍在"})
		return err
	}
	if err := m.store.UpdateCommit(jobID, map[string]any{"phase": "cleaned", "backup_state": "deleted", "deleted_at": now, "cleanup_code": "deleted"}); err != nil {
		_, _ = m.store.UpdateJob(jobID, map[string]any{"status": "cleanup_unknown", "error_code": string(CodeCleanupUnknown), "error_detail": "删除后记账失败，结果待核"})
		return err
	}
	// Cleaning a failed attempt is not a successful repair or a rollback.
	switch {
	case !originalTarget:
		m.finishJob(jobID, "success", map[string]any{"error_code": "", "error_detail": ""})
	case commit.Phase == "rolled_back":
		m.finishJob(jobID, "rolled_back", map[string]any{"error_code": "RESTORED", "error_detail": "原片已恢复，临时原片备份已清理"})
	case job.ErrorCode == "CANCELLED":
		m.finishJob(jobID, "cancelled", map[string]any{"error_detail": "已取消（原件未动），临时原片备份已清理"})
	case job.ErrorCode == "INTERRUPTED":
		m.finishJob(jobID, "interrupted", map[string]any{"error_detail": "重启中断（原件未动），临时原片备份已清理，可重试"})
	default:
		m.finishJob(jobID, "failed", map[string]any{"error_detail": strings.TrimSpace(job.ErrorDetail + " 原片未替换，临时原片备份已清理")})
	}
	m.event(jobID, "", "cleanup", "deleted", backupNow.Size, backupNow.Size)
	keepBackup = false
	return nil
}

func mustJSON(value any) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}

// ---------------------------------------------------------------------------
// Startup recovery (idempotent; runs before claiming)
// ---------------------------------------------------------------------------

// installedReconcileEvidencePresent reports whether a collapsed
// needs_attention commit still carries complete installed evidence: a ready
// backup plus persisted output/original/backup identity snapshots bound to the
// recorded digests. It is a pure ledger check (no filesystem access) so old or
// unrelated needs_attention commits cost nothing at startup.
func installedReconcileEvidencePresent(commit *CommitRecord) bool {
	if commit == nil || commit.BackupState != "ready" {
		return false
	}
	if !isSHA256Hex(commit.OutputSHA256) || !isSHA256Hex(commit.OriginalSHA256) {
		return false
	}
	var outputMeta, originalMeta, backupMeta FileMeta
	if json.Unmarshal([]byte(commit.OutputMeta), &outputMeta) != nil || outputMeta.Size <= 0 {
		return false
	}
	if json.Unmarshal([]byte(commit.OriginalMeta), &originalMeta) != nil || originalMeta.Size <= 0 {
		return false
	}
	if json.Unmarshal([]byte(commit.BackupMeta), &backupMeta) != nil || backupMeta.Size <= 0 {
		return false
	}
	return outputMeta.SHA256 == commit.OutputSHA256 && originalMeta.SHA256 == commit.OriginalSHA256 &&
		backupMeta.SHA256 == commit.OriginalSHA256
}

// installedRecoveryFastPathEligible reports whether a needs_attention commit
// that already reached the installed path can be reconciled from persisted
// metadata and digests alone, without re-reading the whole target and backup
// (item 358: ~10 GB on a NAS). It never trusts a partial record: every
// identity, digest, mode, xattr/ACL and ctime field that can be checked cheaply
// must be complete and consistent, and any mismatch returns false so the
// caller falls back to the existing full digest + QuickCheck path.
//
// Target ctime is the one tolerated field (356): a read-only ffprobe/QuickCheck
// or the atomic rename itself can move ctime on NAS filesystems without any
// content or identity change. The retained backup is never read after publish,
// so its ctime must still match BackupMeta exactly.
//
// 368: a needs_attention commit whose phase was previously collapsed by a
// definitive reconcile rejection carries the same installed evidence, so it is
// eligible too; the checks below stay identical.
func (m *Manager) installedRecoveryFastPathEligible(commit *CommitRecord, targetSrc *LockedSource, backupNow FileMeta) bool {
	if commit == nil || targetSrc == nil || commit.BackupState != "ready" {
		return false
	}
	switch commit.Phase {
	case "installed", "post_verified", "verified_installed", "needs_attention":
	default:
		return false
	}
	if commit.Phase == "needs_attention" && !installedReconcileEvidencePresent(commit) {
		return false
	}
	if !isSHA256Hex(commit.OutputSHA256) || !isSHA256Hex(commit.OriginalSHA256) {
		return false
	}
	var outputMeta, originalMeta, backupMeta FileMeta
	if json.Unmarshal([]byte(commit.OutputMeta), &outputMeta) != nil || outputMeta.Size <= 0 {
		return false
	}
	if json.Unmarshal([]byte(commit.OriginalMeta), &originalMeta) != nil || originalMeta.Size <= 0 {
		return false
	}
	if json.Unmarshal([]byte(commit.BackupMeta), &backupMeta) != nil || backupMeta.Size <= 0 {
		return false
	}
	// The recorded digest copies must bind every persisted snapshot.
	if outputMeta.SHA256 != commit.OutputSHA256 || originalMeta.SHA256 != commit.OriginalSHA256 ||
		backupMeta.SHA256 != commit.OriginalSHA256 {
		return false
	}
	if backupNow.Size <= 0 || backupNow.Size != originalMeta.Size || backupMeta.Size != originalMeta.Size {
		return false
	}
	strict := runtime.GOOS == "linux"
	if strict {
		for _, meta := range []FileMeta{outputMeta, originalMeta, backupMeta} {
			if meta.Dev == 0 || meta.Ino == 0 || meta.Size <= 0 || meta.MTimeNS == 0 || meta.CTimeNS == 0 ||
				meta.Mode == 0 || meta.Nlink == 0 {
				return false
			}
		}
		if backupNow.Dev == 0 || backupNow.Ino == 0 || backupNow.MTimeNS == 0 || backupNow.CTimeNS == 0 {
			return false
		}
	}
	targetMeta, err := m.fs.StatTarget(targetSrc)
	if err != nil || !sameInstalledTargetMeta(targetMeta, outputMeta, originalMeta) {
		return false
	}
	// The directory entry and the extended attributes/ACL snapshot must still
	// bind to the locked installed inode; any xattr/ACL change falls back.
	if err := m.fs.VerifyInstalledParent(targetSrc); err != nil {
		return false
	}
	// The backup must equal its persisted snapshot exactly (ctime included) and
	// stay a private 0600 single-link copy on its own inode beside the target.
	if !sameMetaExact(backupMeta, backupNow) {
		return false
	}
	if !privateInstalledBackup(backupNow, targetSrc.Stat) {
		return false
	}
	if backupNow.Ino != 0 && backupNow.Dev == targetMeta.Dev && backupNow.Ino == targetMeta.Ino {
		return false
	}
	if originalMeta.Ino != 0 && backupNow.Ino == originalMeta.Ino {
		return false
	}
	return true
}

// recoverCommitted reconciles persisted intents with the filesystem. It never
// deletes a backup without a proven cleanup intent+evidence and never rewrites
// a target.
func (m *Manager) recoverCommitted(ctx context.Context) {
	if m.store == nil {
		return
	}
	now := m.clock().UTC().Format(time.RFC3339)
	notices := []string{}
	notice := func(format string, args ...any) {
		notices = append(notices, fmt.Sprintf(format, args...))
	}
	// 1) Commits with pending phases, cleanup_intent first (325 priority).
	// 368: a needs_attention commit whose phase was collapsed by an earlier
	// definitive reconcile rejection is re-examined only when its installed
	// evidence (digests + output/original/backup snapshots + ready backup) is
	// complete; every other needs_attention commit keeps the historical
	// early-return with zero filesystem work.
	phases := []string{"cleanup_intent", "restore_intent", "prepared", "backup_ready", "replace_intent", "installed", "post_verified", "verified_installed", "needs_attention"}
	seen := map[string]bool{}
	for _, phase := range phases {
		if ctx.Err() != nil {
			break
		}
		commits, err := m.store.ListCommitsByPhases(phase)
		if err != nil {
			notice("读取待恢复提交失败")
			continue
		}
		for _, commit := range commits {
			if ctx.Err() != nil {
				break
			}
			if seen[commit.JobID] {
				continue
			}
			if phase == "needs_attention" && !installedReconcileEvidencePresent(commit) {
				continue
			}
			seen[commit.JobID] = true
			m.recoverCommit(ctx, commit, notice, now)
		}
	}
	// 2) Active jobs without any commit row were interrupted before backup.
	// Skip writes entirely when cancellation arrived (shutdown): the next
	// startup will reconcile the same rows idempotently.
	if ctx.Err() == nil {
		activeJobs, _ := m.store.ListJobsByStatuses("running", "verifying", "backing_up", "replacing", "post_verifying", "refreshing", "cleaning")
		for _, job := range activeJobs {
			if ctx.Err() != nil {
				break
			}
			if _, err := m.store.GetCommit(job.ID); err == nil {
				if commit, _ := m.store.GetCommit(job.ID); commit != nil {
					continue
				}
			}
			_, _ = m.store.UpdateJob(job.ID, map[string]any{
				"status": "interrupted", "error_code": "INTERRUPTED", "error_detail": "进程重启中断，未进入提交，可重试", "finished_at": now,
			})
			notice("任务 %s 重启中断（未提交，原片未改动）", job.ID)
		}
	}
	m.mu.Lock()
	m.recovery = append(m.recovery, notices...)
	m.mu.Unlock()
}

func (m *Manager) recoverCommit(ctx context.Context, commit *CommitRecord, notice func(string, ...any), now string) {
	job, jerr := m.store.GetJob(commit.JobID)
	if jerr != nil || job == nil {
		notice("提交 %s 缺少任务记录，需人工复核", commit.JobID)
		return
	}
	// Terminal states with no pending cleanup intent need no media action.
	// 356: a needs_attention commit that already reached the installed path is
	// still reconciled read-only so a false post-verify rejection does not force
	// a manual restore + rebuild.
	// 368: the same applies to a commit whose phase was already collapsed to
	// needs_attention by an earlier definitive rejection (JUR-020); it is only
	// re-examined on complete installed evidence (see recoverCommitted) and only
	// through the cheap metadata fast path.
	installedPhase := commit.Phase == "installed" || commit.Phase == "post_verified" || commit.Phase == "verified_installed"
	reconsidered := commit.Phase == "needs_attention"
	reconcileInstalled := job.Status == "needs_attention" && (installedPhase || reconsidered)
	switch job.Status {
	case "success", "success_retained", "rolled_back", "cleanup_failed", "cleanup_unknown":
		if commit.Phase != "cleanup_intent" && commit.Phase != "restore_intent" {
			return
		}
	case "needs_attention":
		if !reconcileInstalled && commit.Phase != "cleanup_intent" && commit.Phase != "restore_intent" {
			return
		}
	case "skipped", "cancelled", "failed", "interrupted":
		if commit.Phase != "cleanup_intent" && commit.Phase != "restore_intent" {
			if commit.Phase == "prepared" || commit.Phase == "backup_ready" {
				return
			}
		}
	}
	rel := commit.OriginRelative
	if rel == "" {
		rel = job.RelativeName
	}
	if commit.OriginRootID != "" && commit.OriginRootID != m.fs.RootID() {
		notice("提交 %s 的根目录身份已变化，需人工复核", commit.JobID)
		_ = m.store.UpdateCommit(commit.JobID, map[string]any{"phase": "needs_attention"})
		_, _ = m.store.UpdateJob(commit.JobID, map[string]any{
			"status": "needs_attention", "error_code": string(CodeRecoveryRequired), "error_detail": "重启恢复：根目录身份变化，需人工处理",
		})
		return
	}
	workID := commit.WorkJobID
	if workID == "" {
		workID = job.ID
	}
	// Work directory path is derived from the parent directory; resolve target
	// (original or output) to reach it safely.
	targetSrc, err := m.fs.Resolve(rel, nil)
	if err != nil {
		// Target missing: only a proven cleanup intent with a missing backup and
		// matching output digest may reconcile as deleted; never infer success.
		if commit.Phase == "cleanup_intent" {
			if backupExistsAt(m.fs.RootPath(), rel, workID) {
				notice("清理意图中断：备份仍存在，已冻结自动删除（%s）", commit.JobID)
				_ = m.store.UpdateCommit(commit.JobID, map[string]any{"phase": "verified_installed", "backup_state": "ready", "cleanup_code": "cleanup_interrupted"})
				_, _ = m.store.UpdateJob(commit.JobID, map[string]any{
					"status": "success_retained", "error_code": "", "error_detail": "删除意图中断，备份保留，请人工复核",
				})
				return
			}
			_ = m.store.UpdateCommit(commit.JobID, map[string]any{"phase": "cleanup_unknown", "backup_state": "cleanup_unknown", "cleanup_code": "cleanup_unknown"})
			_, _ = m.store.UpdateJob(commit.JobID, map[string]any{
				"status": "cleanup_unknown", "error_code": string(CodeCleanupUnknown), "error_detail": "删除结果待核，暂不可恢复",
			})
			return
		}
		_ = m.store.UpdateCommit(commit.JobID, map[string]any{"phase": "needs_attention"})
		_, _ = m.store.UpdateJob(commit.JobID, map[string]any{
			"status": "needs_attention", "error_code": string(CodeSourceChanged), "error_detail": "重启恢复：目标文件缺失，需人工处理",
		})
		notice("提交 %s 目标缺失，需人工复核", commit.JobID)
		return
	}
	defer m.fs.Release(targetSrc)
	work, werr := m.fs.OpenWorkDir(targetSrc, workID)
	backupExists := false
	backupValid := false
	var backupNow, recoveredBackup, savedBackupMeta FileMeta
	if werr == nil {
		if meta, berr := m.fs.StatWorkFile(work, "original.bak"); berr == nil {
			backupExists = true
			backupNow = meta
			_ = json.Unmarshal([]byte(commit.BackupMeta), &savedBackupMeta)
		}
		defer m.fs.CloseWorkDir(work)
	}
	var targetSHA string
	recoveryFast := reconcileInstalled && work != nil && backupExists &&
		m.installedRecoveryFastPathEligible(commit, targetSrc, backupNow)
	if reconsidered && !recoveryFast {
		// 368: a previously collapsed needs_attention commit is only reconciled
		// on complete, cheap metadata evidence; never re-read a multi-GB target
		// or backup on every restart, and keep the existing audit untouched.
		m.event(commit.JobID, "", "post_verify", "reconcile_skipped", 0, 0)
		notice("任务 %s 已安装对账跳过：元数据证据不完整或已变化，保持 needs_attention", job.ID)
		return
	}
	if recoveryFast {
		// 358: every persisted identity/metadata field and digest matches, so the
		// recorded (and previously verified) output/original digests stand in for
		// re-reading the whole target and backup; the full read-only QuickCheck
		// below still re-proves the installed structure.
		targetSHA = commit.OutputSHA256
		backupValid = true
		recoveredBackup = backupNow
		recoveredBackup.SHA256 = commit.OriginalSHA256
		m.event(commit.JobID, "", "post_verify", "recovery_fast_path", 0, 0)
		notice("任务 %s 已安装对账：元数据身份与摘要一致，跳过整片摘要读取", job.ID)
	} else {
		if backupExists {
			sha, size, herr := m.fs.HashWorkFile(ctx, work, "original.bak", nil, nil)
			if ctx.Err() != nil {
				return
			}
			if herr == nil && sha == commit.OriginalSHA256 && (savedBackupMeta.Size == 0 || savedBackupMeta.Size == size) &&
				(savedBackupMeta.Ino == 0 || savedBackupMeta.Ino == backupNow.Ino) {
				backupValid = true
				recoveredBackup = backupNow
				recoveredBackup.SHA256 = sha
			}
		}
		bucket := NewRateBucket(m.currentPolicy().IOMiBS, m.clock)
		var herr error
		targetSHA, _, herr = m.hashRecoverySource(ctx, targetSrc, bucket, nil)
		if ctx.Err() != nil {
			return
		}
		if herr != nil {
			notice("提交 %s 目标无法计算摘要，需人工复核", commit.JobID)
			_ = m.store.UpdateCommit(commit.JobID, map[string]any{"phase": "needs_attention"})
			_, _ = m.store.UpdateJob(commit.JobID, map[string]any{"status": "needs_attention", "error_code": string(CodeRecoveryRequired), "error_detail": "重启恢复：无法读取目标摘要"})
			return
		}
	}

	switch commit.Phase {
	case "cleanup_intent":
		if backupExists {
			notice("清理意图中断：备份仍存在，未继续删除（%s）", commit.JobID)
			_ = m.store.UpdateCommit(commit.JobID, map[string]any{"phase": "verified_installed", "backup_state": "ready", "cleanup_code": "cleanup_interrupted"})
			_, _ = m.store.UpdateJob(commit.JobID, map[string]any{
				"status": "success_retained", "error_code": "", "error_detail": "删除意图中断，备份保留，请人工复核",
			})
			return
		}
		if targetSHA == commit.OutputSHA256 && commit.PostCheckedAt != "" && commit.CheckVersion == CurrentCheckVersion {
			_ = m.store.UpdateCommit(commit.JobID, map[string]any{
				"phase": "cleaned", "backup_state": "deleted", "deleted_at": now, "cleanup_code": "deleted_reconciled",
			})
			_, _ = m.store.UpdateJob(commit.JobID, map[string]any{"status": "success", "error_code": "", "error_detail": "", "finished_at": now})
			notice("清理意图已对账为已删除（%s）", commit.JobID)
			return
		}
		_ = m.store.UpdateCommit(commit.JobID, map[string]any{"phase": "cleanup_unknown", "backup_state": "cleanup_unknown", "cleanup_code": "cleanup_unknown"})
		_, _ = m.store.UpdateJob(commit.JobID, map[string]any{
			"status": "cleanup_unknown", "error_code": string(CodeCleanupUnknown), "error_detail": "删除结果待核，暂不可恢复",
		})
		return

	case "restore_intent":
		if targetSHA == commit.OriginalSHA256 && backupValid {
			_ = m.store.UpdateCommit(commit.JobID, map[string]any{"phase": "rolled_back", "backup_state": "ready"})
			_, _ = m.store.UpdateJob(commit.JobID, map[string]any{
				"status": "rolled_back", "error_code": "RESTORED", "error_detail": "重启恢复：回滚记录已补齐", "finished_at": now,
			})
			if m.deps.RefreshTarget != nil {
				_, _ = m.deps.RefreshTarget(ctx, job.FilmID, targetSrc.Path)
			}
			notice("回滚意图已对账（%s）", commit.JobID)
			return
		}
		_ = m.store.UpdateCommit(commit.JobID, map[string]any{"phase": "needs_attention"})
		_, _ = m.store.UpdateJob(commit.JobID, map[string]any{
			"status": "needs_attention", "error_code": string(CodeRecoveryRequired), "error_detail": "重启恢复：回滚未完成，需重新授权恢复",
		})
		return

	case "prepared", "backup_ready":
		if work != nil {
			m.cleanupWorkTemps(work)
		}
		unchanged := targetSHA == commit.OriginalSHA256
		if commit.Phase == "prepared" && commit.OriginalSHA256 == "" && !backupExists && work != nil {
			var original FileMeta
			unchanged = json.Unmarshal([]byte(commit.OriginalMeta), &original) == nil && original == metaFromSourceStat(targetSrc.Stat, "")
		}
		if unchanged && work != nil && ((!backupExists && commit.Phase == "prepared") || (backupValid && privateBackup(recoveredBackup, targetSrc.Stat))) {
			// Rename may have completed just before the backup_ready DB write.
			if backupExists {
				raw := mustJSON(recoveredBackup)
				if err := m.store.UpdateCommit(commit.JobID, map[string]any{"phase": "backup_ready", "backup_state": "ready", "backup_meta": raw, "backup_stat": raw, "backup_bytes": recoveredBackup.Size}); err != nil {
					m.finishJob(commit.JobID, "needs_attention", map[string]any{"error_code": string(CodeStoreUnavailable), "error_detail": "重启恢复：原片备份记录无法补齐，需人工复核"})
					return
				}
			}
			_, _ = m.store.UpdateJob(commit.JobID, map[string]any{
				"status": "interrupted", "error_code": "INTERRUPTED", "error_detail": "重启中断，原片未改动，可重试", "finished_at": now,
			})
			notice("任务 %s 重启中断：原片未改动", job.ID)
		} else {
			_ = m.store.UpdateCommit(commit.JobID, map[string]any{"phase": "needs_attention"})
			_, _ = m.store.UpdateJob(commit.JobID, map[string]any{
				"status": "needs_attention", "error_code": string(CodeRecoveryRequired), "error_detail": "重启恢复：目标已非原片，需人工复核",
			})
			notice("提交 %s 目标与预期不符，需人工复核", commit.JobID)
		}
		return

	case "needs_attention":
		// 368: only reached for a previously rejected installed commit that
		// still carries complete evidence and matched the metadata fast path.
		if reconcileInstalled {
			m.reconcileInstalledCommit(ctx, job, commit, targetSrc, work, targetSHA, backupNow, backupValid, notice, now)
		}
		return

	case "replace_intent", "installed", "post_verified", "verified_installed":
		if work != nil {
			m.cleanupWorkTemps(work)
		}
		if reconcileInstalled {
			m.reconcileInstalledCommit(ctx, job, commit, targetSrc, work, targetSHA, backupNow, backupValid, notice, now)
			return
		}
		if targetSHA == commit.OutputSHA256 && backupValid {
			// Re-prove the installed target read-only, then refresh; the cleanup
			// policy decides whether the quick evidence authorizes deleting the
			// retained original backup.
			checks, plan, targetMeta, _, eerr := m.installedEvidence(ctx, commit, targetSrc, work, targetSHA, backupNow, backupValid)
			if eerr == nil {
				m.finishRecoveredInstalled(ctx, job, commit, targetSrc, work, targetMeta, checks, plan, now)
				notice("任务 %s 重启恢复：正式文件复验通过", job.ID)
				return
			}
			_ = m.store.UpdateCommit(commit.JobID, map[string]any{"phase": "needs_attention"})
			_, _ = m.store.UpdateJob(commit.JobID, map[string]any{
				"status": "needs_attention", "error_code": string(CodeRecoveryRequired), "error_detail": "重启恢复：复验未完成，原片备份仍在",
			})
			return
		}
		if targetSHA == commit.OriginalSHA256 && backupValid {
			_ = m.store.UpdateCommit(commit.JobID, map[string]any{"phase": "backup_ready"})
			_, _ = m.store.UpdateJob(commit.JobID, map[string]any{
				"status": "interrupted", "error_code": "INTERRUPTED", "error_detail": "重启时尚未切换，原片未改动，可重试", "finished_at": now,
			})
			notice("任务 %s 重启时未切换，原片未改动", job.ID)
			return
		}
		_ = m.store.UpdateCommit(commit.JobID, map[string]any{"phase": "needs_attention"})
		_, _ = m.store.UpdateJob(commit.JobID, map[string]any{
			"status": "needs_attention", "error_code": string(CodeRecoveryRequired), "error_detail": "重启恢复：目标或备份不一致，需人工处理",
		})
		notice("提交 %s 目标或备份不一致，需人工复核", commit.JobID)
	}
}

// installedEvidence re-proves a commit whose target already reached the
// installed output, without rebuilding, replacing or deleting anything: the
// locked target must still hash to the recorded output, its stable identity
// fields must match OutputMeta (only ctime/atime may have moved on read), the
// private original backup must match BackupMeta and the recorded original
// digest, and the read-only QuickCheck must pass. retryable is true only when
// an environment/tool failure prevented the check from running, so a later
// startup may succeed.
func (m *Manager) installedEvidence(ctx context.Context, commit *CommitRecord, targetSrc *LockedSource, work *WorkDir, targetSHA string, backupNow FileMeta, backupValid bool) (*Checks, *Plan, FileMeta, bool, error) {
	if !isSHA256Hex(commit.OutputSHA256) || targetSHA != commit.OutputSHA256 {
		return nil, nil, FileMeta{}, false, failf(CodeSourceChanged, "目标摘要与已安装记录不一致")
	}
	var outputMeta, backupMeta, originalMeta FileMeta
	if json.Unmarshal([]byte(commit.OutputMeta), &outputMeta) != nil || outputMeta.Size <= 0 {
		return nil, nil, FileMeta{}, false, failf(CodeRecoveryRequired, "缺少已安装目标身份记录")
	}
	// The recorded source mode is only used as the 360 best-effort attribute
	// baseline for a vendor ACL/mode projection; a missing record disables the
	// tolerance and keeps the strict output-mode comparison.
	_ = json.Unmarshal([]byte(commit.OriginalMeta), &originalMeta)
	targetMeta, err := m.fs.StatTarget(targetSrc)
	if err != nil {
		return nil, nil, FileMeta{}, true, err
	}
	if !sameInstalledTargetMeta(targetMeta, outputMeta, originalMeta) {
		return nil, nil, FileMeta{}, false, failf(CodeSourceChanged, "正式文件身份已变化")
	}
	if json.Unmarshal([]byte(commit.BackupMeta), &backupMeta) != nil || backupMeta.Size <= 0 {
		return nil, nil, FileMeta{}, false, failf(CodeRecoveryRequired, "缺少原片备份身份记录")
	}
	if work == nil || !backupValid || !isSHA256Hex(commit.OriginalSHA256) ||
		(backupMeta.SHA256 != "" && backupMeta.SHA256 != commit.OriginalSHA256) ||
		!sameInstalledFileMeta(backupNow, backupMeta) || !privateInstalledBackup(backupNow, targetSrc.Stat) {
		return nil, nil, FileMeta{}, false, failf(CodeBackupFailed, "原片备份身份或摘要不一致")
	}
	if backupNow.Ino != 0 && backupNow.Dev == targetMeta.Dev && backupNow.Ino == targetMeta.Ino {
		return nil, nil, FileMeta{}, false, failf(CodeConflict, "备份与目标指向同一 inode")
	}
	var plan Plan
	if commit.PlanJSON == "" || json.Unmarshal([]byte(commit.PlanJSON), &plan) != nil {
		return nil, nil, FileMeta{}, false, failf(CodeRecoveryRequired, "缺少源侧基准")
	}
	checks, cerr := m.quickCheckInstalled(ctx, &plan, targetSrc)
	if cerr != nil {
		return checks, &plan, targetMeta, !isExplicitOutputError(CodeOf(cerr)), cerr
	}
	if checks == nil || !checks.Passed || checks.CheckVersion != CurrentCheckVersion || !checks.StructureOK ||
		!checks.CandidateHasCtts || !checks.CttsHasNonzero || !checks.AudioParamsOK || checks.CandidateSize != targetMeta.Size {
		return checks, &plan, targetMeta, false, failf(CodeCorrupt, "复验证据不完整")
	}
	return checks, &plan, targetMeta, false, nil
}

// finishRecoveredInstalled persists verified_installed evidence, refreshes the
// 322 cache and applies the 357 cleanup policy. It never rebuilds or replaces
// the installed output. When the policy allows, the existing cleanup_intent ->
// DeleteBackup -> cleaned path removes original.bak using the verified identity
// evidence; otherwise (policy off, require_playback, cancel, any failure) the
// backup is retained.
func (m *Manager) finishRecoveredInstalled(ctx context.Context, job *JobRecord, commit *CommitRecord, targetSrc *LockedSource, work *WorkDir, targetMeta FileMeta, checks *Checks, plan *Plan, now string) {
	jobID := commit.JobID
	var outputMeta, backupMeta FileMeta
	_ = json.Unmarshal([]byte(commit.OutputMeta), &outputMeta)
	_ = json.Unmarshal([]byte(commit.BackupMeta), &backupMeta)
	checksRaw := mustJSON(checks)
	if err := m.store.UpdateCommit(jobID, map[string]any{
		"phase": "verified_installed", "checks_json": checksRaw, "postchecked_at": now, "check_version": CurrentCheckVersion,
	}); err != nil {
		_, _ = m.store.UpdateJob(jobID, map[string]any{
			"status": "needs_attention", "error_code": string(CodeStoreUnavailable), "error_detail": "重启恢复：复验证据落库失败，原片备份仍在",
		})
		return
	}
	_, _ = m.store.UpdateJob(jobID, map[string]any{"checks_json": checksRaw})
	job.ChecksJSON = checksRaw
	if ok, detail := m.refreshCompatibility(ctx, job, targetSrc, targetMeta); !ok {
		_, _ = m.store.UpdateJob(jobID, map[string]any{
			"status": "refresh_pending", "error_code": string(CodeRefreshPending), "error_detail": detail,
		})
		m.scheduleRefreshRetry(jobID)
		return
	}
	_ = m.store.UpdateCommit(jobID, map[string]any{"refreshed_at": now})
	m.reconcilePreviewSource(job, targetSrc, targetMeta)
	if snapshot := m.batchSnapshot(job); snapshot.RequirePlayback {
		_, _ = m.store.UpdateJob(jobID, map[string]any{
			"status": "success_retained", "error_code": "", "error_detail": "重启恢复：复验通过，等待管理员确认播放，备份保留",
		})
		return
	}
	keepBackup := true
	m.cleanupDecision(ctx, job, work, targetSrc, targetMeta, outputMeta, backupMeta, plan, true, &keepBackup)
	if !keepBackup && work != nil {
		_ = m.fs.RemoveWorkDir(work)
	}
}

// reconcileInstalledCommit reconciles a needs_attention job whose commit
// already reached the installed path (for example a false SOURCE_CHANGED from
// post-install verification). It only promotes the job when the target digest,
// stable identity, private original backup and read-only QuickCheck all match
// the persisted ledger; then it follows the normal verified_installed +
// refresh + cleanup policy path (never a rebuild or a restore). Any mismatch
// keeps needs_attention and leaves the target and backup untouched.
func (m *Manager) reconcileInstalledCommit(ctx context.Context, job *JobRecord, commit *CommitRecord, targetSrc *LockedSource, work *WorkDir, targetSHA string, backupNow FileMeta, backupValid bool, notice func(string, ...any), now string) {
	jobID := commit.JobID
	if commit.BackupState != "ready" {
		m.event(jobID, "", "post_verify", "reconcile_skipped", 0, 0)
		notice("任务 %s 已安装对账跳过：备份状态非 ready，保持 needs_attention", jobID)
		return
	}
	checks, plan, targetMeta, retryable, err := m.installedEvidence(ctx, commit, targetSrc, work, targetSHA, backupNow, backupValid)
	if err != nil {
		if retryable {
			m.event(jobID, "", "post_verify", "reconcile_deferred", 0, 0)
			notice("任务 %s 已安装对账暂时无法完成（%s），保持 needs_attention，原片与备份未改动", jobID, string(CodeOf(err)))
			return
		}
		// Definitive evidence mismatch: stop retrying the full re-proof and
		// keep the original needs_attention audit fields untouched.
		_ = m.store.UpdateCommit(jobID, map[string]any{"phase": "needs_attention"})
		m.event(jobID, "", "post_verify", "reconcile_rejected", 0, 0)
		notice("任务 %s 已安装对账未通过（%s），保持 needs_attention，原片与备份未改动", jobID, string(CodeOf(err)))
		return
	}
	m.event(jobID, "", "post_verify", "reconciled", 0, 0)
	notice("任务 %s 已安装对账通过：正式文件复验通过（未重建、未替换）", jobID)
	// 368: a mode difference explained by the recorded source attribute
	// projection is a safe, non-blocking warning on the audit trail.
	var outputMeta FileMeta
	if json.Unmarshal([]byte(commit.OutputMeta), &outputMeta) == nil && outputMeta.Mode != 0 &&
		targetMeta.Mode != outputMeta.Mode {
		m.event(jobID, "", "post_verify", "attr_best_effort_warning", 0, 0)
	}
	m.finishRecoveredInstalled(ctx, job, commit, targetSrc, work, targetMeta, checks, plan, now)
}

// backupExistsAt checks the deterministic private work path for a leftover
// backup when the target file itself is missing (cleanup intent recovery).
func backupExistsAt(root, rel, workID string) bool {
	dir := filepath.Dir(filepath.FromSlash(rel))
	backup := filepath.Join(root, dir, repairDirName, workID, "original.bak")
	info, err := os.Lstat(backup)
	return err == nil && info.Mode().IsRegular()
}

var _ = errors.Is
var _ = strings.TrimSpace
