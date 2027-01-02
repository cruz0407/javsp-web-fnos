package videorepair

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"javsp-go/internal/videocompat"
)

// waitStartupRecovery waits for the non-blocking Start (358) to finish its
// background tools check and startup recovery. Production never blocks on it.
func waitStartupRecovery(t *testing.T, m *Manager) {
	t.Helper()
	select {
	case <-m.recoveryDone:
	case <-time.After(10 * time.Second):
		t.Fatal("startup recovery did not finish")
	}
}

type managerHarness struct {
	manager      *Manager
	dataDir      string
	root         string
	filmPath     string
	filmIDs      []string
	refreshCalls int
	refreshFail  bool
}

func newManagerHarness(t *testing.T, runner *Runner, fixtureDir, filename string) *managerHarness {
	t.Helper()
	t.Setenv("JAVSP_REPAIR_TEST_SANDBOX", "1")
	dataDir := t.TempDir()
	root := filepath.Join(t.TempDir(), "media")
	filmDir := filepath.Join(root, "DEMO-701")
	if err := os.MkdirAll(filmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(filmDir, "DEMO-701.mp4")
	if err := copyFileSimple(filepath.Join(fixtureDir, filename), dest); err != nil {
		t.Fatal(err)
	}
	h := &managerHarness{dataDir: dataDir, root: root, filmPath: dest, filmIDs: []string{"film-1", "alias-1"}}
	toolsStatus := ToolsStatus{Available: true, Versions: runner.CachedVersions()}
	deps := Deps{
		DataDir: dataDir, Root: root, DeployGate: DeployGateAuto,
		Tools:       runner.Paths,
		ToolsStatus: &toolsStatus,
		ResolveFilm: func(ctx context.Context, filmID string) (*FilmTarget, error) {
			if filmID != "film-1" && filmID != "alias-1" {
				return nil, failf(CodeNotFound, "影片不存在")
			}
			if _, err := os.Stat(h.filmPath); err != nil {
				return nil, failf(CodeSourceChanged, "源文件不存在")
			}
			return &FilmTarget{FilmID: "film-1", FilmIDs: h.filmIDs, Path: h.filmPath}, nil
		},
		RefreshTarget: func(ctx context.Context, filmID, targetPath string) (*RefreshResult, error) {
			h.refreshCalls++
			if h.refreshFail {
				return nil, failf(CodeStoreUnavailable, "缓存暂时不可用")
			}
			res := videocompat.Analyze(targetPath)
			info, err := os.Stat(targetPath)
			if err != nil {
				return nil, err
			}
			return &RefreshResult{State: res.State, MissingCtts: res.MissingCtts, Risk: res.Risk,
				FilmIDs: h.filmIDs, Size: info.Size(), MTimeNS: info.ModTime().UnixNano()}, nil
		},
	}
	h.manager = NewManager(deps)
	h.manager.Start(context.Background())
	waitStartupRecovery(t, h.manager)
	t.Cleanup(h.manager.Close)
	return h
}

func (h *managerHarness) policy(t *testing.T) Policy {
	t.Helper()
	p, err := h.manager.Policy()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func (h *managerHarness) enable(t *testing.T, autoDelete bool) {
	t.Helper()
	p := h.policy(t)
	req := SettingsRequest{RequestID: "settings-" + newID("r"), Version: p.Version}
	en := true
	req.Enabled = &en
	req.AutoDeleteVerifiedBackup = &autoDelete
	req.RequirePlayback = boolP(false)
	if _, err := h.manager.UpdateSettings(context.Background(), "admin", req); err != nil {
		t.Fatalf("enable policy: %v", err)
	}
}

func boolP(v bool) *bool { return &v }

func (h *managerHarness) createBatch(t *testing.T, autoDelete bool) (string, []map[string]any) {
	t.Helper()
	ctx := context.Background()
	prev, err := h.manager.Preview(ctx, "admin", PreviewRequest{FilmIDs: []string{"film-1"}, Order: "selected"})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if prev["auto_delete_verified_backup"] != autoDelete {
		t.Fatalf("preview auto delete mismatch: %v", prev["auto_delete_verified_backup"])
	}
	items := prev["items"].([]PreviewItem)
	if len(items) != 1 || !items[0].Eligible {
		t.Fatalf("preview item not eligible: %+v", items)
	}
	req := CreateBatchRequest{
		RequestID: "batch-" + newID("r"), PreviewID: prev["preview_id"].(string), FilmIDs: []string{"film-1"},
		Order: "selected", Schedule: "now", ConfirmBackup: true, ConfirmStopped: true,
		ConfirmAutoDelete: autoDelete, PolicyVersion: prev["policy_version"].(int64),
	}
	out, err := h.manager.CreateBatch(ctx, "admin", req)
	if err != nil {
		t.Fatalf("create batch: %v", err)
	}
	if _, err := h.manager.CreateBatch(ctx, "admin", req); err != nil {
		t.Fatalf("idempotent replay failed: %v", err)
	}
	jobsRaw := out["jobs"].([]map[string]any)
	return out["batch_id"].(string), jobsRaw
}

func (h *managerHarness) waitStatus(t *testing.T, jobID string, want ...string) *JobRecord {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		job, err := h.manager.store.GetJob(jobID)
		if err == nil {
			for _, w := range want {
				if job.Status == w {
					return job
				}
			}
			switch job.Status {
			case "failed", "skipped", "cancelled", "rolled_back", "needs_attention", "cleanup_failed", "cleanup_unknown":
				// stop early if a terminal status was not the wanted one
				foundWant := false
				for _, w := range want {
					if job.Status == w {
						foundWant = true
					}
				}
				if !foundWant {
					events, _ := h.manager.store.ListEvents(jobID, 50)
					commit, _ := h.manager.store.GetCommit(jobID)
					t.Fatalf("job %s reached terminal %s (code=%s detail=%s), want %v; events=%+v commit=%+v", jobID, job.Status, job.ErrorCode, job.ErrorDetail, want, events, commit)
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	job, _ := h.manager.store.GetJob(jobID)
	t.Fatalf("timeout waiting for %v; last=%+v", want, job)
	return nil
}

func TestManagerQuickCheckAutoDeletesBackupWhenPolicyAllows(t *testing.T) {
	runner, _, dir := requireIntegration(t)
	h := newManagerHarness(t, runner, dir, "broken-high-2997.mp4")
	originalBytes, _ := os.ReadFile(h.filmPath)
	h.enable(t, true)
	_, jobs := h.createBatch(t, true)
	jobID := jobs[0]["id"].(string)
	// 357: quick evidence + policy auto delete + require_playback=false runs
	// the existing intent+unlink cleanup path after refresh succeeds.
	job := h.waitStatus(t, jobID, "success")
	if job.ErrorCode != "" {
		t.Fatalf("unexpected error: %+v", job)
	}
	commit, _ := h.manager.store.GetCommit(jobID)
	if commit.BackupState != "deleted" || commit.DeletedAt == "" || commit.Phase != "cleaned" || commit.CleanupCode != "deleted" {
		t.Fatalf("quick proof + policy should clean the backup: %+v", commit)
	}
	if commit.PostCheckedAt == "" || commit.CheckVersion != CurrentCheckVersion {
		t.Fatalf("post verification evidence missing: %+v", commit)
	}
	// Target is repaired (319 no longer risky), different bytes from original.
	if videoCompatResult(t, h.filmPath).Risk {
		t.Fatal("repaired target is still risky")
	}
	newBytes, _ := os.ReadFile(h.filmPath)
	if string(newBytes) == string(originalBytes) {
		t.Fatal("target was not replaced")
	}
	var proof Checks
	if json.Unmarshal([]byte(commit.ChecksJSON), &proof) != nil || !proof.Quick || !proof.Passed || proof.DecodedFrames != 0 {
		t.Fatal("expected quick proof only")
	}
	if _, err := os.Lstat(filepath.Join(filepath.Dir(h.filmPath), repairDirName, jobID, "original.bak")); !os.IsNotExist(err) {
		t.Fatalf("original backup should be deleted after cleanup: %v", err)
	}
	if h.refreshCalls == 0 {
		t.Fatal("compatibility refresh was not called")
	}
}

func videoCompatResult(t *testing.T, path string) videocompat.Result {
	t.Helper()
	res := videocompat.Analyze(path)
	if res.State != "ok" {
		t.Fatalf("319 analysis state=%s reason=%s", res.State, res.Reason)
	}
	return res
}

func TestManagerRetainedBackupCleanupAndRestore(t *testing.T) {
	runner, _, dir := requireIntegration(t)
	h := newManagerHarness(t, runner, dir, "broken-high-2997.mp4")
	originalBytes, _ := os.ReadFile(h.filmPath)
	h.enable(t, false)
	_, jobs := h.createBatch(t, false)
	jobID := jobs[0]["id"].(string)
	job := h.waitStatus(t, jobID, "success_retained")
	commit, _ := h.manager.store.GetCommit(jobID)
	if commit.BackupState != "ready" || commit.BackupBytes <= 0 {
		t.Fatalf("backup should be retained: %+v", commit)
	}
	workDir := filepath.Join(filepath.Dir(h.filmPath), repairDirName, jobID, "original.bak")
	if _, err := os.Lstat(workDir); err != nil {
		t.Fatalf("backup file missing: %v", err)
	}
	// Manual cleanup re-runs the full official audit then deletes the backup.
	job = h.waitStatus(t, jobID, "success_retained")
	out, err := h.manager.Action(context.Background(), "admin", ActionRequest{
		RequestID: "act-" + newID("r"), Scope: "job", ID: jobID, Action: "cleanup", Version: job.Version, Confirm: true,
	})
	if err != nil {
		t.Fatalf("cleanup action: %v", err)
	}
	_ = out
	finalJob := h.waitStatus(t, jobID, "success")
	if finalJob.ID != jobID {
		t.Fatal("job id mismatch")
	}
	commit, _ = h.manager.store.GetCommit(jobID)
	if commit.BackupState != "deleted" || commit.CleanupCode != "deleted" {
		t.Fatalf("manual cleanup did not delete backup: %+v", commit)
	}
	if _, err := os.Lstat(workDir); !os.IsNotExist(err) {
		t.Fatal("backup should be gone after manual cleanup")
	}

	// Second scenario: retain then restore -> original bytes and hash restored.
	h2 := newManagerHarness(t, runner, dir, "broken-main-30000.mp4")
	orig2, _ := os.ReadFile(h2.filmPath)
	h2.enable(t, false)
	_, jobs2 := h2.createBatch(t, false)
	jobID2 := jobs2[0]["id"].(string)
	job2 := h2.waitStatus(t, jobID2, "success_retained")
	if _, err := h2.manager.Action(context.Background(), "admin", ActionRequest{
		RequestID: "act-" + newID("r"), Scope: "job", ID: jobID2, Action: "restore", Version: job2.Version, Confirm: true,
	}); err != nil {
		t.Fatalf("restore action: %v", err)
	}
	restored := h2.waitStatus(t, jobID2, "rolled_back")
	if restored.ErrorCode != "RESTORED" {
		t.Fatalf("unexpected restored code: %+v", restored)
	}
	after, _ := os.ReadFile(h2.filmPath)
	if string(after) != string(orig2) {
		t.Fatal("restore did not bring back original bytes")
	}
	commit2, _ := h2.manager.store.GetCommit(jobID2)
	if commit2.BackupState != "ready" {
		t.Fatalf("restore should keep backup: %+v", commit2)
	}
	if videoCompatResult(t, h2.filmPath).Risk == false {
		t.Fatal("restored broken file should be risky again (cache refreshed)")
	}
	_ = originalBytes
}

func TestManagerRollbackAfterPostVerifyFailure(t *testing.T) {
	runner, _, dir := requireIntegration(t)
	h := newManagerHarness(t, runner, dir, "broken-high-2997.mp4")
	originalBytes, _ := os.ReadFile(h.filmPath)
	origSum := sha256.Sum256(originalBytes)
	origSHA := hex.EncodeToString(origSum[:])
	h.enable(t, false)
	_, jobs := h.createBatch(t, false)
	jobID := jobs[0]["id"].(string)
	h.waitStatus(t, jobID, "success_retained")
	commit, _ := h.manager.store.GetCommit(jobID)
	var originalMeta, backupMeta, outputMeta FileMeta
	_ = json.Unmarshal([]byte(commit.OriginalMeta), &originalMeta)
	_ = json.Unmarshal([]byte(commit.BackupMeta), &backupMeta)
	_ = json.Unmarshal([]byte(commit.OutputMeta), &outputMeta)
	job, _ := h.manager.store.GetJob(jobID)
	src, err := h.manager.fs.Resolve(job.RelativeName, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer h.manager.fs.Release(src)
	work, err := h.manager.openWorkForJob(job)
	if err != nil {
		t.Fatal(err)
	}
	defer h.manager.fs.CloseWorkDir(work)
	h.manager.rollbackAfterFailure(context.Background(), job, work, src, commit.OutputSHA256, originalMeta, backupMeta, origSHA, outputMeta, "模拟后验失败")
	after, _ := os.ReadFile(h.filmPath)
	sum := sha256.Sum256(after)
	if hex.EncodeToString(sum[:]) != origSHA {
		t.Fatal("rollback did not restore original bytes")
	}
	commit, _ = h.manager.store.GetCommit(jobID)
	if commit.Phase != "rolled_back" || commit.BackupState != "ready" {
		t.Fatalf("rollback commit unexpected: %+v", commit)
	}
	jobAfter, _ := h.manager.store.GetJob(jobID)
	if jobAfter.Status != "rolled_back" {
		t.Fatalf("job status after rollback: %s", jobAfter.Status)
	}
}

func TestManagerRefreshFailureKeepsBackup(t *testing.T) {
	runner, _, dir := requireIntegration(t)
	h := newManagerHarness(t, runner, dir, "broken-high-2997.mp4")
	h.refreshFail = true
	h.enable(t, true)
	_, jobs := h.createBatch(t, true)
	jobID := jobs[0]["id"].(string)
	h.waitStatus(t, jobID, "refresh_pending")
	commit, _ := h.manager.store.GetCommit(jobID)
	if commit.BackupState != "ready" {
		t.Fatalf("refresh failure must keep backup: %+v", commit)
	}
	if _, err := os.Lstat(filepath.Join(filepath.Dir(h.filmPath), repairDirName, jobID, "original.bak")); err != nil {
		t.Fatal("backup missing after refresh failure")
	}
	// Once the cache recovers, the retry completes and the policy cleans up.
	h.refreshFail = false
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		job, _ := h.manager.store.GetJob(jobID)
		if job != nil && job.Status == "success" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	job, _ := h.manager.store.GetJob(jobID)
	if job.Status != "success" {
		t.Fatalf("refresh retry did not complete: %+v", job)
	}
	commit, _ = h.manager.store.GetCommit(jobID)
	if commit.BackupState != "deleted" {
		t.Fatalf("refresh retry should clean the backup per policy: %+v", commit)
	}
	if _, err := os.Lstat(filepath.Join(filepath.Dir(h.filmPath), repairDirName, jobID, "original.bak")); !os.IsNotExist(err) {
		t.Fatalf("backup should be gone after policy cleanup: %v", err)
	}
}

func TestManagerRecoveryReconcilesIntents(t *testing.T) {
	runner, _, dir := requireIntegration(t)
	// Scenario A: cleanup_intent with backup still present -> freeze, keep backup.
	h := newManagerHarness(t, runner, dir, "broken-high-2997.mp4")
	// Stop the worker from claiming: policy disabled (feature env still on).
	policy := h.policy(t)
	if policy.Enabled {
		t.Fatal("default policy must be disabled")
	}
	targetBytes, _ := os.ReadFile(h.filmPath)
	sum := sha256.Sum256(targetBytes)
	sha := hex.EncodeToString(sum[:])
	jobID := newID("j")
	batchID := newID("b")
	now := time.Now().UTC().Format(time.RFC3339)
	batch := &BatchRecord{ID: batchID, ActorID: "admin", RequestID: "req-" + batchID, PayloadHash: "p", CreatedAt: now, OrderMode: "selected", Schedule: "now"}
	statRaw := mustJSON(statFromInfoMust(h.filmPath))
	job := &JobRecord{ID: jobID, BatchID: batchID, FilmID: "film-1", SourceKey: "k", RelativeName: "DEMO-701/DEMO-701.mp4", SrcStat: statRaw, Status: "running", Version: 1, CreatedAt: now, UpdatedAt: now}
	if err := h.manager.store.CreateBatchAndJobs(batch, []*JobRecord{job}); err != nil {
		t.Fatal(err)
	}
	src, err := h.manager.fs.Resolve(job.RelativeName, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer h.manager.fs.Release(src)
	work, err := h.manager.fs.CreateWorkDir(src, jobID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.manager.fs.CopyFromSource(src, work, "original.partial", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := h.manager.fs.RenameWithinWork(work, "original.partial", "original.bak", true); err != nil {
		t.Fatal(err)
	}
	backupMeta, _ := h.manager.fs.StatWorkFile(work, "original.bak")
	commit := &CommitRecord{
		JobID: jobID, Phase: "cleanup_intent", OriginalSHA256: sha, OutputSHA256: sha,
		BackupState: "cleanup_intent", BackupBytes: backupMeta.Size, CreatedAt: now,
		PostCheckedAt: now, CheckVersion: CurrentCheckVersion, CleanupIntentAt: now,
		WorkJobID: jobID, OriginRelative: job.RelativeName, BackupMeta: mustJSON(backupMeta),
	}
	if err := h.manager.store.UpsertCommit(commit); err != nil {
		t.Fatal(err)
	}
	h.manager.fs.CloseWorkDir(work)
	// Run recovery (feature settings disabled but recovery on Start already ran;
	// call the internal reconcile explicitly to exercise idempotent rules).
	h.manager.recoverCommitted(context.Background())
	jobAfter, _ := h.manager.store.GetJob(jobID)
	if jobAfter.Status != "success_retained" {
		t.Fatalf("cleanup_intent with existing backup must freeze as success_retained, got %+v", jobAfter)
	}
	commitAfter, _ := h.manager.store.GetCommit(jobID)
	if commitAfter.BackupState != "ready" || commitAfter.CleanupCode != "cleanup_interrupted" {
		t.Fatalf("unexpected commit after recovery: %+v", commitAfter)
	}
	backupPath := filepath.Join(filepath.Dir(h.filmPath), repairDirName, jobID, "original.bak")
	if _, err := os.Lstat(backupPath); err != nil {
		t.Fatal("backup must still exist after frozen cleanup recovery")
	}
	// Repeated recovery is idempotent.
	h.manager.recoverCommitted(context.Background())
	commitAgain, _ := h.manager.store.GetCommit(jobID)
	if commitAgain.BackupState != "ready" {
		t.Fatalf("recovery must be idempotent: %+v", commitAgain)
	}

	// Scenario B: cleanup_intent with backup missing and full evidence +
	// target matching output digest -> deleted_reconciled.
	h2 := newManagerHarness(t, runner, dir, "broken-high-2997.mp4")
	targetBytes2, _ := os.ReadFile(h2.filmPath)
	sum2 := sha256.Sum256(targetBytes2)
	sha2 := hex.EncodeToString(sum2[:])
	jobID2 := newID("j")
	batchID2 := newID("b")
	now2 := time.Now().UTC().Format(time.RFC3339)
	batch2 := &BatchRecord{ID: batchID2, ActorID: "admin", RequestID: "req-" + batchID2, PayloadHash: "p", CreatedAt: now2, OrderMode: "selected", Schedule: "now"}
	job2 := &JobRecord{ID: jobID2, BatchID: batchID2, FilmID: "film-1", SourceKey: "k2", RelativeName: "DEMO-701/DEMO-701.mp4", Status: "running", Version: 1, CreatedAt: now2, UpdatedAt: now2}
	if err := h2.manager.store.CreateBatchAndJobs(batch2, []*JobRecord{job2}); err != nil {
		t.Fatal(err)
	}
	commit2 := &CommitRecord{
		JobID: jobID2, Phase: "cleanup_intent", OriginalSHA256: "orig", OutputSHA256: sha2,
		BackupState: "cleanup_intent", CreatedAt: now2, PostCheckedAt: now2, CheckVersion: CurrentCheckVersion,
		CleanupIntentAt: now2, WorkJobID: jobID2, OriginRelative: job2.RelativeName,
	}
	if err := h2.manager.store.UpsertCommit(commit2); err != nil {
		t.Fatal(err)
	}
	h2.manager.recoverCommitted(context.Background())
	job2After, _ := h2.manager.store.GetJob(jobID2)
	if job2After.Status != "success" {
		t.Fatalf("expected reconciled success, got %+v", job2After)
	}
	commit2After, _ := h2.manager.store.GetCommit(jobID2)
	if commit2After.BackupState != "deleted" || commit2After.CleanupCode != "deleted_reconciled" {
		t.Fatalf("expected deleted_reconciled, got %+v", commit2After)
	}

	// Scenario C: replace reached output, backup intact, phase downgraded to
	// replace_intent -> recovery re-verifies (no auto delete) and retains.
	h3 := newManagerHarness(t, runner, dir, "broken-high-2997.mp4")
	h3.enable(t, false)
	_, jobs3 := h3.createBatch(t, false)
	jobID3 := jobs3[0]["id"].(string)
	h3.waitStatus(t, jobID3, "success_retained")
	if err := h3.manager.store.UpdateCommit(jobID3, map[string]any{"phase": "replace_intent", "postchecked_at": ""}); err != nil {
		t.Fatal(err)
	}
	if _, err := h3.manager.store.UpdateJob(jobID3, map[string]any{"status": "running", "finished_at": ""}); err != nil {
		t.Fatal(err)
	}
	h3.manager.recoverCommitted(context.Background())
	job3After, _ := h3.manager.store.GetJob(jobID3)
	if job3After.Status != "success_retained" {
		t.Fatalf("replace recovery should re-verify and retain backup: %+v", job3After)
	}
	commit3, _ := h3.manager.store.GetCommit(jobID3)
	if commit3.BackupState != "ready" || commit3.Phase != "verified_installed" {
		t.Fatalf("unexpected recovery commit: %+v", commit3)
	}
	if _, err := os.Lstat(filepath.Join(filepath.Dir(h3.filmPath), repairDirName, jobID3, "original.bak")); err != nil {
		t.Fatal("recovery must not auto-delete backup")
	}
}

func TestStoreCorruptionFailsClosed(t *testing.T) {
	t.Setenv("JAVSP_REPAIR_TEST_SANDBOX", "1")
	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, repairDBFileName)
	if err := os.WriteFile(dbPath, []byte("this is not a sqlite database at all, corrupt bytes!!!"), 0o600); err != nil {
		t.Fatal(err)
	}
	if st, err := OpenStore(dataDir); err == nil {
		st.Close()
		t.Fatal("corrupt store must fail closed, not rebuild")
	}
	if _, err := os.Stat(dbPath + ".corrupt"); err == nil {
		t.Fatal("repair store must never quarantine/rebuild automatically")
	}
	m := NewManager(Deps{DataDir: dataDir, Root: t.TempDir(), DeployGate: DeployGateAuto})
	defer m.Close()
	if available, code, _ := m.Availability(); available || code != CodeStoreUnavailable {
		t.Fatalf("corrupt store must report STORE_UNAVAILABLE, got %v %s", available, code)
	}
}

func TestManagerQueueGatesWithoutTools(t *testing.T) {
	t.Setenv("JAVSP_REPAIR_TEST_SANDBOX", "1")
	dataDir := t.TempDir()
	root := t.TempDir()
	tools := ToolsStatus{Available: true}
	m := NewManager(Deps{
		DataDir: dataDir, Root: root, DeployGate: DeployGateAuto, ToolsStatus: &tools,
		ResolveFilm: func(ctx context.Context, filmID string) (*FilmTarget, error) {
			return nil, failf(CodeNotFound, "none")
		},
	})
	m.Start(context.Background())
	waitStartupRecovery(t, m)
	defer m.Close()
	// 327: with no deployment env the feature is no longer forced closed; the
	// admin policy (default off) controls whether the queue is enabled.
	if available, code, reason := m.Availability(); !available || code != "" {
		t.Fatalf("default gate must be available via admin policy, got %v %s %s", available, code, reason)
	}
	p, err := m.Policy()
	if err != nil {
		t.Fatal(err)
	}
	if p.Enabled || p.CPUPercent != 0 || p.IOMiBS != 0 || p.HardwareEncode != "off" {
		t.Fatalf("default policy mismatch: %+v", p)
	}
	if _, err := m.UpdateSettings(context.Background(), "admin", SettingsRequest{RequestID: "settings-1234", Version: p.Version, Enabled: boolP(true)}); err != nil {
		t.Fatalf("settings update failed: %v", err)
	}
	if p2, err := m.Policy(); err != nil || !p2.Enabled {
		t.Fatalf("policy enable did not persist: %+v %v", p2, err)
	}
	// Replay with same content returns stored result; different content conflicts.
	req := SettingsRequest{RequestID: "settings-1234", Version: p.Version, Enabled: boolP(true)}
	if _, err := m.UpdateSettings(context.Background(), "admin", req); err != nil {
		t.Fatalf("idempotent settings replay failed: %v", err)
	}
	diff := SettingsRequest{RequestID: "settings-1234", Version: p.Version, Enabled: boolP(false)}
	if _, err := m.UpdateSettings(context.Background(), "admin", diff); err == nil || CodeOf(err) != CodeConflict {
		t.Fatalf("same request id with different payload must conflict, got %v", err)
	}
	// Hardware encode conversion remains closed.
	encode := "vaapi_hevc"
	confirm := true
	if _, err := m.UpdateSettings(context.Background(), "admin", SettingsRequest{
		RequestID: "settings-enc-1", Version: m.mustPolicyVersion(t), HardwareEncode: &encode, ConfirmHardwareEncode: &confirm,
	}); err == nil || CodeOf(err) != CodeInvalidRequest {
		t.Fatalf("hardware encode must be rejected, got %v", err)
	}
}

func (m *Manager) mustPolicyVersion(t *testing.T) int64 {
	t.Helper()
	p, err := m.Policy()
	if err != nil {
		t.Fatal(err)
	}
	return p.Version
}

func TestActiveJobUniqueConstraint(t *testing.T) {
	p := DefaultPolicy()
	if p.MaxActive != 1 {
		t.Fatal("default single concurrency")
	}
	t.Setenv("JAVSP_REPAIR_TEST_SANDBOX", "1")
	dataDir := t.TempDir()
	store, err := OpenStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now().UTC().Format(time.RFC3339)
	b1 := &BatchRecord{ID: "b_1", ActorID: "a", RequestID: "r1", PayloadHash: "h", CreatedAt: now, OrderMode: "selected", Schedule: "now"}
	j1 := &JobRecord{ID: "j_1", BatchID: "b_1", Ordinal: 0, FilmID: "f", SourceKey: "s", RelativeName: "a.mp4", Status: "queued", Version: 1, CreatedAt: now, UpdatedAt: now}
	if err := store.CreateBatchAndJobs(b1, []*JobRecord{j1}); err != nil {
		t.Fatal(err)
	}
	b2 := &BatchRecord{ID: "b_2", ActorID: "a", RequestID: "r2", PayloadHash: "h", CreatedAt: now, OrderMode: "selected", Schedule: "now"}
	j2 := &JobRecord{ID: "j_2", BatchID: "b_2", Ordinal: 0, FilmID: "f", SourceKey: "s2", RelativeName: "a.mp4", Status: "queued", Version: 1, CreatedAt: now, UpdatedAt: now}
	if err := store.CreateBatchAndJobs(b2, []*JobRecord{j2}); err == nil || CodeOf(err) != CodeActiveJob {
		t.Fatalf("duplicate active relative path must be ACTIVE_JOB, got %v", err)
	}
	// Same actor+request_id replay is idempotent and cannot insert twice.
	b3 := &BatchRecord{ID: "b_3", ActorID: "a", RequestID: "r1", PayloadHash: "h", CreatedAt: now, OrderMode: "selected", Schedule: "now"}
	if err := store.CreateBatchAndJobs(b3, nil); err == nil {
		t.Fatal("duplicate actor+request id must be rejected")
	}
}

func TestActionPermissionsAndVersions(t *testing.T) {
	runner, _, dir := requireIntegration(t)
	h := newManagerHarness(t, runner, dir, "broken-high-2997.mp4")
	h.enable(t, false)
	// Queue paused by max_active=0; create batch; cancel queued job; replay action.
	p := h.policy(t)
	zero := 0
	if _, err := h.manager.UpdateSettings(context.Background(), "admin", SettingsRequest{RequestID: "settings-pause-1", Version: p.Version, MaxActive: &zero}); err != nil {
		t.Fatal(err)
	}
	_, jobs := h.createBatch(t, false)
	jobID := jobs[0]["id"].(string)
	job, _ := h.manager.store.GetJob(jobID)
	act := ActionRequest{RequestID: "action-cancel-1", Scope: "job", ID: jobID, Action: "cancel", Version: job.Version}
	out, err := h.manager.Action(context.Background(), "admin", act)
	if err != nil {
		t.Fatalf("cancel queued job: %v", err)
	}
	if out["ok"] != true {
		t.Fatalf("unexpected response: %v", out)
	}
	// Replay same request returns stored result; different payload conflicts.
	if _, err := h.manager.Action(context.Background(), "admin", act); err != nil {
		t.Fatalf("idempotent replay: %v", err)
	}
	bad := act
	bad.Action = "pause"
	if _, err := h.manager.Action(context.Background(), "admin", bad); err == nil || CodeOf(err) != CodeConflict {
		t.Fatalf("different payload same request id must conflict, got %v", err)
	}
	// Stale version conflicts.
	jobNow, _ := h.manager.store.GetJob(jobID)
	if _, err := h.manager.Action(context.Background(), "admin", ActionRequest{
		RequestID: "action-stale-1", Scope: "job", ID: jobID, Action: "retry", Version: jobNow.Version - 1,
	}); err == nil || CodeOf(err) != CodeConflict {
		t.Fatalf("stale version must conflict, got %v", err)
	}
	// Retry works for cancelled jobs and creates a new job id.
	newOut, err := h.manager.Action(context.Background(), "admin", ActionRequest{
		RequestID: "action-retry-1", Scope: "job", ID: jobID, Action: "retry", Version: jobNow.Version,
	})
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	if newOut["job_id"] == jobID {
		t.Fatal("retry must create a new job id")
	}
	// Cleanup requires confirm.
	if _, err := h.manager.Action(context.Background(), "admin", ActionRequest{
		RequestID: "action-cleanup-1", Scope: "job", ID: jobID, Action: "cleanup", Version: jobNow.Version, Confirm: false,
	}); err == nil {
		t.Fatal("cleanup without confirm must be rejected")
	}
}

func TestManagerPreviewCacheExpiresAndBinding(t *testing.T) {
	runner, _, dir := requireIntegration(t)
	h := newManagerHarness(t, runner, dir, "broken-high-2997.mp4")
	h.enable(t, false)
	ctx := context.Background()
	prev, err := h.manager.Preview(ctx, "admin", PreviewRequest{FilmIDs: []string{"film-1"}, Order: "selected"})
	if err != nil {
		t.Fatal(err)
	}
	previewID := prev["preview_id"].(string)
	// Expire the cached preview and ensure batch creation rejects it.
	h.manager.mu.Lock()
	h.manager.previews[previewID].ExpiresAt = time.Now().Add(-time.Second)
	h.manager.mu.Unlock()
	_, err = h.manager.CreateBatch(ctx, "admin", CreateBatchRequest{
		RequestID: "batch-expired-1", PreviewID: previewID, FilmIDs: []string{"film-1"}, Order: "selected",
		Schedule: "now", ConfirmBackup: true, ConfirmStopped: true, ConfirmAutoDelete: false,
		PolicyVersion: prev["policy_version"].(int64),
	})
	if err == nil || CodeOf(err) != CodeStalePreview {
		t.Fatalf("expired preview must be STALE_PREVIEW, got %v", err)
	}
	// Preview for an unknown film returns an ineligible item with a reason.
	prev2, err := h.manager.Preview(ctx, "admin", PreviewRequest{FilmIDs: []string{"missing"}, Order: "selected"})
	if err != nil {
		t.Fatal(err)
	}
	items := prev2["items"].([]PreviewItem)
	if len(items) != 1 || items[0].Eligible || items[0].Code == "" {
		t.Fatalf("unknown film must be ineligible with reason: %+v", items)
	}
	_ = strings.TrimSpace
}
