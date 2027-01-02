package videorepair

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 356/357: post-install verification tolerates read-induced ctime moves while
// every real change stays rejected, and installed needs_attention commits are
// reconciled read-only and cleaned per policy.

func TestSameInstalledFileMetaToleranceAndRejection(t *testing.T) {
	base := FileMeta{
		Dev: 7, Ino: 100, Size: 1 << 20, MTimeNS: 1_700_000_000_000_000_000, CTimeNS: 1_700_000_000_000_000_001,
		Mode: 0100644, UID: 1000, GID: 1000, Nlink: 1, SHA256: strings.Repeat("a", 64),
	}
	// A read-only access moves ctime/atime only.
	read := base
	read.CTimeNS += 5_000_000
	if !sameInstalledFileMeta(read, base) {
		t.Fatal("ctime-only move must be tolerated for an installed target")
	}
	// The strict helpers stay strict for pre-replace sources and backups.
	if sameMetaExact(read, base) {
		t.Fatal("sameMetaExact must keep ctime strict")
	}
	changes := map[string]func(*FileMeta){
		"dev":    func(m *FileMeta) { m.Dev++ },
		"ino":    func(m *FileMeta) { m.Ino++ },
		"size":   func(m *FileMeta) { m.Size++ },
		"mtime":  func(m *FileMeta) { m.MTimeNS++ },
		"mode":   func(m *FileMeta) { m.Mode = 0100600 },
		"uid":    func(m *FileMeta) { m.UID++ },
		"gid":    func(m *FileMeta) { m.GID++ },
		"nlink":  func(m *FileMeta) { m.Nlink++ },
		"digest": func(m *FileMeta) { m.SHA256 = strings.Repeat("b", 64) },
	}
	for name, mutate := range changes {
		changed := base
		mutate(&changed)
		if name == "digest" {
			continue // sameInstalledFileMeta never compares the digest
		}
		if sameInstalledFileMeta(changed, base) {
			t.Fatalf("installed verification must reject a %s change", name)
		}
	}
}

type installedPreviewCall struct {
	filmID string
	path   string
	size   int64
	mtime  int64
}

type installedFixture struct {
	t            *testing.T
	m            *Manager
	root         string
	rel          string
	target       string
	jobID        string
	batchID      string
	work         *WorkDir
	outputMeta   FileMeta
	backupMeta   FileMeta
	originalMeta FileMeta
	outputSHA    string
	sourceSHA    string
	outputBytes  []byte
	original     []byte
	plan         Plan

	refreshCalls int
	quickCalls   int
	backupHashes int
	targetHashes int
	deleteCalls  int
	previewCalls []installedPreviewCall
	refreshFail  bool
	quick        func(ctx context.Context, plan *Plan, src *LockedSource) (*Checks, error)
}

func newInstalledFixture(t *testing.T, autoDelete, requirePlayback bool) *installedFixture {
	t.Helper()
	t.Setenv("JAVSP_REPAIR_TEST_SANDBOX", "1")
	dataDir := t.TempDir()
	root := filepath.Join(t.TempDir(), "media")
	if err := os.MkdirAll(filepath.Join(root, "DEMO-701"), 0o755); err != nil {
		t.Fatal(err)
	}
	jobID := "j_356"
	rel := "DEMO-701/" + jobID + ".mp4"
	f := &installedFixture{t: t, root: root, rel: rel, target: filepath.Join(root, rel),
		jobID: jobID, batchID: "b_356"}
	tools := ToolsStatus{Available: true}
	deps := Deps{
		DataDir: dataDir, Root: root, DeployGate: DeployGateAuto, ToolsStatus: &tools,
		RefreshTarget: func(ctx context.Context, filmID, targetPath string) (*RefreshResult, error) {
			f.refreshCalls++
			if f.refreshFail {
				return nil, failf(CodeStoreUnavailable, "缓存暂时不可用")
			}
			info, err := os.Stat(targetPath)
			if err != nil {
				return nil, err
			}
			return &RefreshResult{State: "ok", FilmIDs: []string{filmID},
				Size: info.Size(), MTimeNS: info.ModTime().UnixNano()}, nil
		},
		ReconcilePreview: func(ctx context.Context, filmID, targetPath string, size, mtimeNS int64) error {
			f.previewCalls = append(f.previewCalls, installedPreviewCall{filmID, targetPath, size, mtimeNS})
			return nil
		},
	}
	m := NewManager(deps)
	t.Cleanup(m.Close)
	f.m = m
	p, err := m.store.Policy()
	if err != nil {
		t.Fatal(err)
	}
	p.AutoDeleteVerifiedBackup = autoDelete
	p.RequirePlayback = requirePlayback
	if err := m.store.UpdatePolicyCAS(p.Version, p, "admin"); err != nil {
		t.Fatal(err)
	}
	f.quick = func(ctx context.Context, plan *Plan, src *LockedSource) (*Checks, error) {
		f.quickCalls++
		return quickPassChecks(src.Stat.Size), nil
	}
	m.installedQuickCheck = func(ctx context.Context, plan *Plan, src *LockedSource) (*Checks, error) {
		return f.quick(ctx, plan, src)
	}
	origHash := m.fs.ops.hashWorkFile
	m.fs.ops.hashWorkFile = func(ctx context.Context, work *WorkDir, name string, bucket *RateBucket, onBytes func(int64)) (string, int64, error) {
		f.backupHashes++
		return origHash(ctx, work, name, bucket, onBytes)
	}
	origSourceHash := m.hashLockedSource
	m.recoveryHashSource = func(ctx context.Context, src *LockedSource, bucket *RateBucket, onBytes func(int64)) (string, int64, error) {
		f.targetHashes++
		return origSourceHash(ctx, src, bucket, onBytes)
	}
	origDelete := m.fs.ops.deleteBackup
	m.fs.ops.deleteBackup = func(work *WorkDir, backupMeta, targetMeta FileMeta) error {
		f.deleteCalls++
		return origDelete(work, backupMeta, targetMeta)
	}

	// Materialize an installed commit: private original backup + renamed
	// candidate as the official target, mirroring runJob's critical section.
	f.original = bytes.Repeat([]byte("original-356-bytes-"), 64)
	if err := os.WriteFile(f.target, f.original, 0o644); err != nil {
		t.Fatal(err)
	}
	src, err := m.fs.Resolve(rel, nil)
	if err != nil {
		t.Fatal(err)
	}
	work, err := m.fs.CreateWorkDir(src, jobID)
	if err != nil {
		t.Fatal(err)
	}
	f.work = work
	t.Cleanup(func() { m.fs.CloseWorkDir(work) })
	sourceSHA, _, err := m.fs.CopyFromSource(src, work, "original.partial", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.fs.RenameWithinWork(work, "original.partial", "original.bak", true); err != nil {
		t.Fatal(err)
	}
	f.sourceSHA = sourceSHA
	if f.backupMeta, err = m.fs.StatWorkFile(work, "original.bak"); err != nil {
		t.Fatal(err)
	}
	f.backupMeta.SHA256 = sourceSHA
	f.originalMeta = metaFromSourceStat(src.Stat, sourceSHA)
	f.outputBytes = bytes.Repeat([]byte("repaired-356-output-"), 80)
	if err := os.WriteFile(filepath.Join(work.Path, "candidate.part"), f.outputBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.fs.PrepareCandidate(work, src, "candidate.part"); err != nil {
		t.Fatal(err)
	}
	if f.outputMeta, err = m.fs.StatWorkFile(work, "candidate.part"); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(f.outputBytes)
	f.outputSHA = hex.EncodeToString(sum[:])
	f.outputMeta.SHA256 = f.outputSHA
	if err := m.fs.AtomicReplace(work, src, "candidate.part"); err != nil {
		t.Fatal(err)
	}
	m.fs.Release(src)
	f.plan = Plan{CheckVersion: CurrentCheckVersion, SizeBytes: int64(len(f.original)),
		FrameCount: 100, Rate: Rate{Num: 30000, Den: 1001}, RateText: "30000/1001"}
	return f
}

func quickPassChecks(size int64) *Checks {
	return &Checks{
		Quick: true, CheckVersion: CurrentCheckVersion, Passed: true, StructureOK: true,
		CandidateHasCtts: true, CttsHasNonzero: true, AudioParamsOK: true, CandidateSize: size,
	}
}

func (f *installedFixture) policySnapshot() Policy {
	p := DefaultPolicy()
	p.Enabled = true
	return p
}

func (f *installedFixture) seed(status, phase, code, detail string) *JobRecord {
	f.t.Helper()
	snapshot := f.policySnapshot()
	current, err := f.m.store.Policy()
	if err != nil {
		f.t.Fatal(err)
	}
	snapshot.AutoDeleteVerifiedBackup = current.AutoDeleteVerifiedBackup
	snapshot.RequirePlayback = current.RequirePlayback
	now := clearTestNow
	batch := &BatchRecord{ID: f.batchID, ActorID: "admin", RequestID: "req-" + f.batchID, PayloadHash: "hash",
		CreatedAt: now, OrderMode: "selected", Schedule: "now", PolicySnapshot: mustJSON(snapshot)}
	job := &JobRecord{ID: f.jobID, BatchID: f.batchID, FilmID: "film-1", SourceKey: "src-1",
		RootID: "root", RelativeName: f.rel, Status: "queued", Version: 1, CreatedAt: now, UpdatedAt: now}
	if err := f.m.store.CreateBatchAndJobs(batch, []*JobRecord{job}); err != nil {
		f.t.Fatal(err)
	}
	commit := &CommitRecord{
		JobID: f.jobID, Phase: phase, OriginalSHA256: f.sourceSHA, OutputSHA256: f.outputSHA,
		OriginalMeta: mustJSON(f.originalMeta), OutputMeta: mustJSON(f.outputMeta),
		BackupMeta: mustJSON(f.backupMeta), BackupStat: mustJSON(f.backupMeta),
		BackupState: "ready", BackupBytes: f.backupMeta.Size,
		PlanJSON: mustJSON(f.plan), WorkJobID: f.jobID, CheckVersion: CurrentCheckVersion,
		CreatedAt: now, OriginRelative: f.rel, OriginRootID: f.m.fs.RootID(),
	}
	if err := f.m.store.UpsertCommit(commit); err != nil {
		f.t.Fatal(err)
	}
	fields := map[string]any{"status": status, "error_code": code, "error_detail": detail}
	if status == "needs_attention" {
		fields["finished_at"] = now
	}
	if _, err := f.m.store.UpdateJob(f.jobID, fields); err != nil {
		f.t.Fatal(err)
	}
	j, err := f.m.store.GetJob(f.jobID)
	if err != nil {
		f.t.Fatal(err)
	}
	return j
}

func (f *installedFixture) backupPath() string {
	return filepath.Join(f.work.Path, "original.bak")
}

func (f *installedFixture) job() *JobRecord {
	f.t.Helper()
	j, err := f.m.store.GetJob(f.jobID)
	if err != nil {
		f.t.Fatal(err)
	}
	return j
}

func (f *installedFixture) commit() *CommitRecord {
	f.t.Helper()
	c, err := f.m.store.GetCommit(f.jobID)
	if err != nil {
		f.t.Fatal(err)
	}
	return c
}

func (f *installedFixture) events() []EventRecord {
	evs, _ := f.m.store.ListEvents(f.jobID, 100)
	return evs
}

func hasEvent(events []EventRecord, stage, code string) bool {
	for _, ev := range events {
		if ev.Stage == stage && ev.Code == code {
			return true
		}
	}
	return false
}

func TestPostReplaceToleratesReadCtimeAndAutoDeletesBackup(t *testing.T) {
	f := newInstalledFixture(t, true, false)
	job := f.seed("post_verifying", "installed", "", "")
	commit := f.commit()
	// The read-only QuickCheck may move ctime on the installed inode.
	f.quick = func(ctx context.Context, plan *Plan, src *LockedSource) (*Checks, error) {
		f.quickCalls++
		src.Stat.CTimeNS += 1_000_000
		return quickPassChecks(src.Stat.Size), nil
	}
	keepBackup := true
	f.m.postReplace(context.Background(), job, commit, f.work, &f.plan, f.outputMeta, f.backupMeta, f.originalMeta, f.outputSHA, f.sourceSHA, &keepBackup)

	after := f.job()
	if after.Status != "success" || after.ErrorCode != "" {
		t.Fatalf("quick check + policy should finish success, got %+v", after)
	}
	saved := f.commit()
	if saved.Phase != "cleaned" || saved.BackupState != "deleted" || saved.DeletedAt == "" || saved.CleanupCode != "deleted" {
		t.Fatalf("ledger not cleaned: %+v", saved)
	}
	if keepBackup {
		t.Fatal("runJob must be allowed to drop the work dir after cleanup")
	}
	if _, err := os.Lstat(f.backupPath()); !os.IsNotExist(err) {
		t.Fatalf("backup should be deleted by the policy path: %v", err)
	}
	if data, err := os.ReadFile(f.target); err != nil || !bytes.Equal(data, f.outputBytes) {
		t.Fatalf("installed target changed: %v", err)
	}
	if f.deleteCalls != 1 || f.quickCalls != 1 || f.refreshCalls != 1 {
		t.Fatalf("unexpected calls delete=%d quick=%d refresh=%d", f.deleteCalls, f.quickCalls, f.refreshCalls)
	}
	if len(f.previewCalls) != 1 || f.previewCalls[0].filmID != job.FilmID ||
		f.previewCalls[0].path != f.target || f.previewCalls[0].size != f.outputMeta.Size ||
		f.previewCalls[0].mtime != f.outputMeta.MTimeNS {
		t.Fatalf("preview reconcile not invoked with the verified target: %+v", f.previewCalls)
	}
	evs := f.events()
	if !hasEvent(evs, "post_verify", "passed") || !hasEvent(evs, "cleanup", "deleted") {
		t.Fatalf("missing post_verify/cleanup audit events: %+v", evs)
	}
}

func TestPostReplacePolicyOffPlaybackAndFailuresRetainBackup(t *testing.T) {
	t.Run("policy off retains", func(t *testing.T) {
		f := newInstalledFixture(t, false, false)
		job := f.seed("post_verifying", "installed", "", "")
		keep := true
		f.m.postReplace(context.Background(), job, f.commit(), f.work, &f.plan, f.outputMeta, f.backupMeta, f.originalMeta, f.outputSHA, f.sourceSHA, &keep)
		if got := f.job(); got.Status != "success_retained" {
			t.Fatalf("policy off must retain: %+v", got)
		}
		if f.deleteCalls != 0 {
			t.Fatal("policy off must not delete the backup")
		}
		if _, err := os.Lstat(f.backupPath()); err != nil {
			t.Fatal("backup must remain")
		}
		if len(f.previewCalls) != 1 {
			t.Fatal("owned preview should still be re-bound after a verified replace")
		}
	})

	t.Run("require playback retains and awaits", func(t *testing.T) {
		f := newInstalledFixture(t, true, true)
		job := f.seed("post_verifying", "installed", "", "")
		keep := true
		f.m.postReplace(context.Background(), job, f.commit(), f.work, &f.plan, f.outputMeta, f.backupMeta, f.originalMeta, f.outputSHA, f.sourceSHA, &keep)
		if got := f.job(); got.Status != "awaiting_playback" || !got.AwaitingPlayback {
			t.Fatalf("require_playback must await explicit confirmation: %+v", got)
		}
		if f.deleteCalls != 0 {
			t.Fatal("require_playback must not delete the backup")
		}
		if _, err := os.Lstat(f.backupPath()); err != nil {
			t.Fatal("backup must remain")
		}
	})

	t.Run("refresh failure retains", func(t *testing.T) {
		f := newInstalledFixture(t, true, false)
		f.refreshFail = true
		job := f.seed("post_verifying", "installed", "", "")
		keep := true
		f.m.postReplace(context.Background(), job, f.commit(), f.work, &f.plan, f.outputMeta, f.backupMeta, f.originalMeta, f.outputSHA, f.sourceSHA, &keep)
		if got := f.job(); got.Status != "refresh_pending" {
			t.Fatalf("refresh failure must keep backup and retry: %+v", got)
		}
		if f.deleteCalls != 0 || len(f.previewCalls) != 0 {
			t.Fatal("refresh failure must not delete the backup or re-bind preview")
		}
		if _, err := os.Lstat(f.backupPath()); err != nil {
			t.Fatal("backup must remain")
		}
	})

	t.Run("backup identity mismatch retains", func(t *testing.T) {
		f := newInstalledFixture(t, true, false)
		job := f.seed("post_verifying", "installed", "", "")
		// Tamper the retained backup after the commit snapshot: identity differs.
		if err := os.WriteFile(f.backupPath(), []byte("tampered-backup"), 0o600); err != nil {
			t.Fatal(err)
		}
		keep := true
		f.m.postReplace(context.Background(), job, f.commit(), f.work, &f.plan, f.outputMeta, f.backupMeta, f.originalMeta, f.outputSHA, f.sourceSHA, &keep)
		if got := f.job(); got.Status != "success_retained" || !strings.Contains(got.ErrorDetail, "备份身份") {
			t.Fatalf("tampered backup must be retained for review: %+v", got)
		}
		if f.deleteCalls != 0 {
			t.Fatal("must not delete a mismatched backup")
		}
		if _, err := os.Lstat(f.backupPath()); err != nil {
			t.Fatal("mismatched backup must remain on disk")
		}
	})

	t.Run("target changed after quick check is rejected, no rollback", func(t *testing.T) {
		f := newInstalledFixture(t, true, false)
		job := f.seed("post_verifying", "installed", "", "")
		f.quick = func(ctx context.Context, plan *Plan, src *LockedSource) (*Checks, error) {
			f.quickCalls++
			// A real post-check mutation of the installed path (mtime only).
			if err := os.Chtimes(f.target, time.Unix(1_700_000_000, 0), time.Unix(1_700_000_123, 0)); err != nil {
				return nil, err
			}
			return quickPassChecks(src.Stat.Size), nil
		}
		keep := true
		f.m.postReplace(context.Background(), job, f.commit(), f.work, &f.plan, f.outputMeta, f.backupMeta, f.originalMeta, f.outputSHA, f.sourceSHA, &keep)
		got := f.job()
		if got.Status != "needs_attention" || got.ErrorCode != string(CodeSourceChanged) ||
			got.ErrorDetail != "已替换，复验未完成，原片备份仍在" {
			t.Fatalf("real target change must stay needs_attention with fixed detail: %+v", got)
		}
		if f.deleteCalls != 0 {
			t.Fatal("must not delete the backup when the target changed")
		}
		if _, err := os.Lstat(f.backupPath()); err != nil {
			t.Fatal("backup must remain")
		}
		if data, _ := os.ReadFile(f.target); !bytes.Equal(data, f.outputBytes) {
			t.Fatal("target must not be rewritten")
		}
		if saved := f.commit(); saved.Phase != "installed" {
			t.Fatalf("commit must stay at installed until review: %+v", saved)
		}
	})

	t.Run("explicit output failure still rolls back", func(t *testing.T) {
		f := newInstalledFixture(t, true, false)
		job := f.seed("post_verifying", "installed", "", "")
		f.quick = func(ctx context.Context, plan *Plan, src *LockedSource) (*Checks, error) {
			f.quickCalls++
			return &Checks{CheckVersion: CurrentCheckVersion, Passed: false}, failf(CodeDecodeError, "解码失败")
		}
		keep := true
		f.m.postReplace(context.Background(), job, f.commit(), f.work, &f.plan, f.outputMeta, f.backupMeta, f.originalMeta, f.outputSHA, f.sourceSHA, &keep)
		if got := f.job(); got.Status != "rolled_back" {
			t.Fatalf("explicit output error must roll back: %+v", got)
		}
		if data, err := os.ReadFile(f.target); err != nil || !bytes.Equal(data, f.original) {
			t.Fatalf("rollback did not restore the original bytes: %v", err)
		}
		if saved := f.commit(); saved.Phase != "rolled_back" || saved.BackupState != "ready" {
			t.Fatalf("unexpected rollback ledger: %+v", saved)
		}
		if _, err := os.Lstat(f.backupPath()); err != nil {
			t.Fatal("rollback must keep the backup")
		}
	})
}

func TestCleanupDecisionQuickEvidenceGates(t *testing.T) {
	cases := []struct {
		name       string
		mutate     func(*Checks)
		unmarshal  bool
		wantStatus string
		wantDelete bool
	}{
		{"valid quick proof deletes", func(c *Checks) {}, true, "success", true},
		{"failed proof retains", func(c *Checks) { c.Passed = false }, true, "success_retained", false},
		{"missing structure retains", func(c *Checks) { c.StructureOK = false }, true, "success_retained", false},
		{"missing ctts proof retains", func(c *Checks) { c.CttsHasNonzero = false }, true, "success_retained", false},
		{"size mismatch retains", func(c *Checks) { c.CandidateSize++ }, true, "success_retained", false},
		{"legacy check version retains", func(c *Checks) { c.CheckVersion = CurrentCheckVersion - 1 }, true, "success_retained", false},
		{"unparsable proof retains", func(c *Checks) {}, false, "success_retained", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newInstalledFixture(t, true, false)
			job := f.seed("post_verifying", "verified_installed", "", "")
			checks := quickPassChecks(f.outputMeta.Size)
			tc.mutate(checks)
			raw := mustJSON(checks)
			if !tc.unmarshal {
				raw = "not-json"
			}
			if err := f.m.store.UpdateCommit(f.jobID, map[string]any{
				"checks_json": raw, "postchecked_at": clearTestNow, "check_version": CurrentCheckVersion,
			}); err != nil {
				t.Fatal(err)
			}
			src, err := f.m.fs.Resolve(f.rel, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer f.m.fs.Release(src)
			targetMeta, err := f.m.fs.StatTarget(src)
			if err != nil {
				t.Fatal(err)
			}
			keep := true
			f.m.cleanupDecision(context.Background(), job, f.work, src, targetMeta, f.outputMeta, f.backupMeta, &f.plan, true, &keep)
			if got := f.job(); got.Status != tc.wantStatus {
				t.Fatalf("status = %s, want %s (%s)", got.Status, tc.wantStatus, got.ErrorDetail)
			}
			if (f.deleteCalls == 1) != tc.wantDelete {
				t.Fatalf("delete calls = %d, want delete=%t", f.deleteCalls, tc.wantDelete)
			}
			_, statErr := os.Lstat(f.backupPath())
			if tc.wantDelete && !os.IsNotExist(statErr) {
				t.Fatalf("backup should be gone: %v", statErr)
			}
			if !tc.wantDelete && statErr != nil {
				t.Fatalf("backup must remain: %v", statErr)
			}
		})
	}
}

func TestRecoverNeedsAttentionInstalledReconcilesAndCleans(t *testing.T) {
	for _, phase := range []string{"installed", "post_verified", "verified_installed"} {
		t.Run(phase, func(t *testing.T) {
			f := newInstalledFixture(t, true, false)
			f.seed("needs_attention", phase, string(CodeSourceChanged), "已替换，复验未完成，原片备份仍在")
			f.m.recoverCommitted(context.Background())

			got := f.job()
			if got.Status != "success" || got.ErrorCode != "" {
				t.Fatalf("installed needs_attention must reconcile to success: %+v", got)
			}
			saved := f.commit()
			if saved.Phase != "cleaned" || saved.BackupState != "deleted" || saved.CleanupCode != "deleted" {
				t.Fatalf("ledger not cleaned: %+v", saved)
			}
			if _, err := os.Lstat(f.backupPath()); !os.IsNotExist(err) {
				t.Fatalf("backup should be deleted per policy: %v", err)
			}
			if data, err := os.ReadFile(f.target); err != nil || !bytes.Equal(data, f.outputBytes) {
				t.Fatalf("installed target must be untouched: %v", err)
			}
			if f.quickCalls != 1 || f.refreshCalls != 1 || f.deleteCalls != 1 || f.backupHashes != 0 || f.targetHashes != 0 {
				t.Fatalf("unexpected work: quick=%d refresh=%d delete=%d backupHashes=%d targetHashes=%d",
					f.quickCalls, f.refreshCalls, f.deleteCalls, f.backupHashes, f.targetHashes)
			}
			if len(f.previewCalls) != 1 || f.previewCalls[0].path != f.target {
				t.Fatalf("preview reconcile missing after reconcile: %+v", f.previewCalls)
			}
			evs := f.events()
			if !hasEvent(evs, "post_verify", "reconciled") || !hasEvent(evs, "cleanup", "deleted") {
				t.Fatalf("missing reconcile/cleanup audit events: %+v", evs)
			}
		})
	}
}

func TestRecoverNeedsAttentionInstalledPolicyRetainsOrDefers(t *testing.T) {
	t.Run("policy off retains backup", func(t *testing.T) {
		f := newInstalledFixture(t, false, false)
		f.seed("needs_attention", "installed", string(CodeSourceChanged), "已替换，复验未完成，原片备份仍在")
		f.m.recoverCommitted(context.Background())
		got := f.job()
		if got.Status != "success_retained" {
			t.Fatalf("policy off must reconcile to success_retained: %+v", got)
		}
		if saved := f.commit(); saved.Phase != "verified_installed" || saved.BackupState != "ready" {
			t.Fatalf("unexpected commit: %+v", saved)
		}
		if _, err := os.Lstat(f.backupPath()); err != nil {
			t.Fatal("backup must remain")
		}
		if f.deleteCalls != 0 || len(f.previewCalls) != 1 {
			t.Fatalf("unexpected delete=%d preview=%d", f.deleteCalls, len(f.previewCalls))
		}
	})

	t.Run("require playback retains backup", func(t *testing.T) {
		f := newInstalledFixture(t, true, true)
		f.seed("needs_attention", "installed", string(CodeSourceChanged), "已替换，复验未完成，原片备份仍在")
		f.m.recoverCommitted(context.Background())
		got := f.job()
		if got.Status != "success_retained" {
			t.Fatalf("require_playback must retain the backup: %+v", got)
		}
		if f.deleteCalls != 0 {
			t.Fatal("require_playback must not delete")
		}
		if _, err := os.Lstat(f.backupPath()); err != nil {
			t.Fatal("backup must remain")
		}
	})

	t.Run("refresh failure keeps backup and retries", func(t *testing.T) {
		f := newInstalledFixture(t, true, false)
		f.refreshFail = true
		f.seed("needs_attention", "installed", string(CodeSourceChanged), "已替换，复验未完成，原片备份仍在")
		f.m.recoverCommitted(context.Background())
		got := f.job()
		if got.Status != "refresh_pending" {
			t.Fatalf("refresh failure must defer with backup kept: %+v", got)
		}
		if _, err := os.Lstat(f.backupPath()); err != nil {
			t.Fatal("backup must remain")
		}
		if f.deleteCalls != 0 {
			t.Fatal("must not delete when refresh failed")
		}
	})

	t.Run("transient tool failure keeps retryable phase", func(t *testing.T) {
		f := newInstalledFixture(t, true, false)
		f.quick = func(ctx context.Context, plan *Plan, src *LockedSource) (*Checks, error) {
			f.quickCalls++
			return &Checks{CheckVersion: CurrentCheckVersion}, failf(CodeToolUnavailable, "工具不可用")
		}
		f.seed("needs_attention", "installed", string(CodeSourceChanged), "已替换，复验未完成，原片备份仍在")
		f.m.recoverCommitted(context.Background())
		got := f.job()
		if got.Status != "needs_attention" || got.ErrorCode != string(CodeSourceChanged) ||
			got.ErrorDetail != "已替换，复验未完成，原片备份仍在" {
			t.Fatalf("transient failure must keep the original audit: %+v", got)
		}
		if saved := f.commit(); saved.Phase != "installed" {
			t.Fatalf("transient failure must stay retryable at installed: %+v", saved)
		}
		if _, err := os.Lstat(f.backupPath()); err != nil {
			t.Fatal("backup must remain")
		}
		if f.deleteCalls != 0 || !hasEvent(f.events(), "post_verify", "reconcile_deferred") {
			t.Fatalf("missing deferred audit: %+v", f.events())
		}
		// Once tools recover, the next startup reconciles safely.
		f.quick = func(ctx context.Context, plan *Plan, src *LockedSource) (*Checks, error) {
			f.quickCalls++
			return quickPassChecks(src.Stat.Size), nil
		}
		f.m.recoverCommitted(context.Background())
		if got := f.job(); got.Status != "success" {
			t.Fatalf("recovered tools should reconcile: %+v", got)
		}
	})
}

func TestRecoverNeedsAttentionInstalledRejectsInsufficientEvidence(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*installedFixture)
		quick  func(*installedFixture) func(context.Context, *Plan, *LockedSource) (*Checks, error)
	}{
		{"backup missing", func(f *installedFixture) { _ = os.Remove(f.backupPath()) }, nil},
		{"backup digest mismatch", func(f *installedFixture) {
			_ = os.WriteFile(f.backupPath(), []byte("tampered-original"), 0o600)
		}, nil},
		{"target digest changed", func(f *installedFixture) {
			_ = os.WriteFile(f.target, bytes.Repeat([]byte("x"), len(f.outputBytes)), 0o644)
		}, nil},
		{"target mtime changed", func(f *installedFixture) {
			_ = os.Chtimes(f.target, time.Unix(1_700_000_000, 0), time.Unix(1_700_000_999, 0))
		}, nil},
		{"user restored original", func(f *installedFixture) {
			_ = os.WriteFile(f.target, f.original, 0o644)
		}, nil},
		{"quick check explicit failure", nil, func(f *installedFixture) func(context.Context, *Plan, *LockedSource) (*Checks, error) {
			return func(ctx context.Context, plan *Plan, src *LockedSource) (*Checks, error) {
				f.quickCalls++
				return &Checks{CheckVersion: CurrentCheckVersion}, failf(CodeDecodeError, "真实损坏")
			}
		}},
		{"quick check incomplete", nil, func(f *installedFixture) func(context.Context, *Plan, *LockedSource) (*Checks, error) {
			return func(ctx context.Context, plan *Plan, src *LockedSource) (*Checks, error) {
				f.quickCalls++
				c := quickPassChecks(src.Stat.Size)
				c.StructureOK = false
				return c, nil
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newInstalledFixture(t, true, false)
			f.seed("needs_attention", "installed", string(CodeSourceChanged), "已替换，复验未完成，原片备份仍在")
			if tc.mutate != nil {
				tc.mutate(f)
			}
			if tc.quick != nil {
				f.quick = tc.quick(f)
			}
			targetBefore, _ := os.ReadFile(f.target)
			backupBefore, backupErr := os.ReadFile(f.backupPath())
			f.m.recoverCommitted(context.Background())
			got := f.job()
			if got.Status != "needs_attention" || got.ErrorCode != string(CodeSourceChanged) ||
				got.ErrorDetail != "已替换，复验未完成，原片备份仍在" {
				t.Fatalf("insufficient evidence must keep the original needs_attention audit: %+v", got)
			}
			if f.deleteCalls != 0 {
				t.Fatal("must never delete with insufficient evidence")
			}
			if after, _ := os.ReadFile(f.target); !bytes.Equal(after, targetBefore) {
				t.Fatal("target must be untouched")
			}
			afterBackup, afterErr := os.ReadFile(f.backupPath())
			if (backupErr == nil) != (afterErr == nil) || !bytes.Equal(afterBackup, backupBefore) {
				t.Fatal("backup must be untouched")
			}
			if saved := f.commit(); saved.BackupState != "ready" {
				t.Fatalf("backup state must stay ready: %+v", saved)
			}
			if len(f.previewCalls) != 0 {
				t.Fatal("rejected reconcile must not re-bind preview")
			}
		})
	}
}

func TestRecoverNeedsAttentionOtherPhasesStillEarlyReturn(t *testing.T) {
	for _, phase := range []string{"backup_ready", "cleanup_unknown", "prepared"} {
		t.Run(phase, func(t *testing.T) {
			f := newInstalledFixture(t, true, false)
			f.seed("needs_attention", phase, string(CodeRecoveryRequired), "人工复核")
			f.m.recoverCommitted(context.Background())
			if f.quickCalls != 0 || f.refreshCalls != 0 || f.deleteCalls != 0 {
				t.Fatalf("non-installed needs_attention must not be reconciled: quick=%d refresh=%d delete=%d",
					f.quickCalls, f.refreshCalls, f.deleteCalls)
			}
			if got := f.job(); got.Status != "needs_attention" {
				t.Fatalf("status must stay needs_attention: %+v", got)
			}
			if _, err := os.Lstat(f.backupPath()); err != nil {
				t.Fatal("backup must remain")
			}
		})
	}
	// 368: a collapsed needs_attention commit is only re-examined when its
	// installed evidence is complete; without it (missing output identity
	// snapshot, non-ready backup, missing digest binding) recovery keeps the
	// historical early return and does no filesystem or digest work.
	for _, tc := range []struct {
		name   string
		mutate func(*testing.T, *installedFixture)
	}{
		{"missing output meta", func(t *testing.T, f *installedFixture) {
			if err := f.m.store.UpdateCommit(f.jobID, map[string]any{"output_meta": ""}); err != nil {
				t.Fatal(err)
			}
		}},
		{"backup not ready", func(t *testing.T, f *installedFixture) {
			if err := f.m.store.UpdateCommit(f.jobID, map[string]any{"backup_state": "unknown"}); err != nil {
				t.Fatal(err)
			}
		}},
		{"output digest copy unbound", func(t *testing.T, f *installedFixture) {
			meta := f.outputMeta
			meta.SHA256 = ""
			f.updateCommitMeta(t, "output_meta", meta)
		}},
	} {
		t.Run("needs_attention without evidence/"+tc.name, func(t *testing.T) {
			f := newInstalledFixture(t, true, false)
			f.seed("needs_attention", "needs_attention", string(CodeRecoveryRequired), "人工复核")
			tc.mutate(t, f)
			f.m.recoverCommitted(context.Background())
			if f.quickCalls != 0 || f.refreshCalls != 0 || f.deleteCalls != 0 || f.targetHashes != 0 || f.backupHashes != 0 {
				t.Fatalf("incomplete evidence must not be reconciled: quick=%d refresh=%d delete=%d target=%d backup=%d",
					f.quickCalls, f.refreshCalls, f.deleteCalls, f.targetHashes, f.backupHashes)
			}
			if got := f.job(); got.Status != "needs_attention" || got.ErrorDetail != "人工复核" {
				t.Fatalf("status and audit must stay untouched: %+v", got)
			}
			if _, err := os.Lstat(f.backupPath()); err != nil {
				t.Fatal("backup must remain")
			}
		})
	}
}
