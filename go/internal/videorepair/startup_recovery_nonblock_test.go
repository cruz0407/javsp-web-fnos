package videorepair

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// 358: startup recovery runs off the HTTP/health path, shows a recovering
// state, only lets the worker claim after recovery finishes, and uses a
// metadata fast path for an already-installed needs_attention commit so the
// whole target + backup are not read again.

func (f *installedFixture) updateCommitMeta(t *testing.T, key string, meta FileMeta) {
	t.Helper()
	if err := f.m.store.UpdateCommit(f.jobID, map[string]any{key: mustJSON(meta)}); err != nil {
		t.Fatalf("update %s: %v", key, err)
	}
}

func TestRecoveryFastPathSkipsWholeFileDigests(t *testing.T) {
	f := newInstalledFixture(t, true, false)
	f.seed("needs_attention", "installed", string(CodeSourceChanged), "已替换，复验未完成，原片备份仍在")
	// Any whole-file digest read would make recovery fail: the fast path must
	// succeed from the verified metadata + recorded digests + QuickCheck alone.
	f.m.recoveryHashSource = func(context.Context, *LockedSource, *RateBucket, func(int64)) (string, int64, error) {
		f.targetHashes++
		return "", 0, failf(CodeRecoveryRequired, "测试注入：快路径不应读取目标整片")
	}
	origHash := f.m.fs.ops.hashWorkFile
	f.m.fs.ops.hashWorkFile = func(ctx context.Context, work *WorkDir, name string, bucket *RateBucket, onBytes func(int64)) (string, int64, error) {
		f.backupHashes++
		return "", 0, failf(CodeBackupFailed, "测试注入：快路径不应读取备份整片")
	}
	_ = origHash
	before := append([]byte(nil), f.outputBytes...)

	f.m.recoverCommitted(context.Background())

	got := f.job()
	if got.Status != "success" || got.ErrorCode != "" {
		t.Fatalf("fast path should reconcile to success: %+v", got)
	}
	if f.targetHashes != 0 || f.backupHashes != 0 {
		t.Fatalf("fast path must not read whole files: target=%d backup=%d", f.targetHashes, f.backupHashes)
	}
	saved := f.commit()
	if saved.Phase != "cleaned" || saved.BackupState != "deleted" {
		t.Fatalf("fast path should clean per 357 policy: %+v", saved)
	}
	if _, err := os.Lstat(f.backupPath()); !os.IsNotExist(err) {
		t.Fatalf("backup should be deleted per policy: %v", err)
	}
	if after, err := os.ReadFile(f.target); err != nil || !bytes.Equal(after, before) {
		t.Fatalf("installed target must not be rewritten: %v", err)
	}
	if f.quickCalls != 1 || f.refreshCalls != 1 || f.deleteCalls != 1 || len(f.previewCalls) != 1 {
		t.Fatalf("unexpected work quick=%d refresh=%d delete=%d preview=%d",
			f.quickCalls, f.refreshCalls, f.deleteCalls, len(f.previewCalls))
	}
	evs := f.events()
	if !hasEvent(evs, "post_verify", "recovery_fast_path") || !hasEvent(evs, "post_verify", "reconciled") ||
		!hasEvent(evs, "cleanup", "deleted") {
		t.Fatalf("missing fast-path/reconcile/cleanup events: %+v", evs)
	}
}

func TestRecoveryFastPathRequiresCompleteMatchingMetadata(t *testing.T) {
	cases := []struct {
		name        string
		mutate      func(*testing.T, *installedFixture)
		wantStatus  string
		wantPhase   string
		wantBackup  bool
		wantRefresh int
		wantPreview int
		wantDelete  int
	}{
		{
			name: "output mtime mismatch falls back and rejects",
			mutate: func(t *testing.T, f *installedFixture) {
				meta := f.outputMeta
				meta.MTimeNS++
				f.updateCommitMeta(t, "output_meta", meta)
			},
			wantStatus: "needs_attention", wantPhase: "needs_attention", wantBackup: true,
		},
		{
			name: "output size mismatch falls back and rejects",
			mutate: func(t *testing.T, f *installedFixture) {
				meta := f.outputMeta
				meta.Size++
				f.updateCommitMeta(t, "output_meta", meta)
			},
			wantStatus: "needs_attention", wantPhase: "needs_attention", wantBackup: true,
		},
		{
			name: "output inode mismatch falls back and rejects",
			mutate: func(t *testing.T, f *installedFixture) {
				meta := f.outputMeta
				meta.Ino++
				f.updateCommitMeta(t, "output_meta", meta)
			},
			wantStatus: "needs_attention", wantPhase: "needs_attention", wantBackup: true,
		},
		{
			// 368: mode is a best-effort attribute, so a delta that equals the
			// recorded source mode is tolerated (vendor ACL projection). This case
			// makes the installed mode match neither snapshot: a real permission
			// change that must still fall back and reject.
			name: "output mode mismatch falls back and rejects",
			mutate: func(t *testing.T, f *installedFixture) {
				if err := os.Chmod(f.target, projectedSourceMode()); err != nil {
					t.Fatalf("chmod installed target: %v", err)
				}
				meta := f.originalMeta
				meta.Mode = f.outputMeta.Mode ^ 0o100
				f.updateCommitMeta(t, "original_meta", meta)
			},
			wantStatus: "needs_attention", wantPhase: "needs_attention", wantBackup: true,
		},
		{
			name: "backup ctime mismatch falls back and retains",
			mutate: func(t *testing.T, f *installedFixture) {
				meta := f.backupMeta
				meta.CTimeNS++
				f.updateCommitMeta(t, "backup_meta", meta)
			},
			// Strict fallback re-hashes the backup, tolerates the recorded
			// ctime-only move in installedEvidence, then cleanupDecision
			// refuses to delete a backup whose ctime moved.
			wantStatus: "success_retained", wantPhase: "verified_installed", wantBackup: true,
			wantRefresh: 1, wantPreview: 1,
		},
		{
			name: "backup mode mismatch falls back and rejects",
			mutate: func(t *testing.T, f *installedFixture) {
				meta := f.backupMeta
				meta.Mode ^= 0o777
				f.updateCommitMeta(t, "backup_meta", meta)
			},
			wantStatus: "needs_attention", wantPhase: "needs_attention", wantBackup: true,
		},
		{
			name: "backup inode mismatch falls back and rejects",
			mutate: func(t *testing.T, f *installedFixture) {
				meta := f.backupMeta
				meta.Ino++
				f.updateCommitMeta(t, "backup_meta", meta)
			},
			wantStatus: "needs_attention", wantPhase: "needs_attention", wantBackup: true,
		},
		{
			name: "backup size mismatch falls back and rejects",
			mutate: func(t *testing.T, f *installedFixture) {
				meta := f.backupMeta
				meta.Size++
				f.updateCommitMeta(t, "backup_meta", meta)
			},
			wantStatus: "needs_attention", wantPhase: "needs_attention", wantBackup: true,
		},
		{
			name: "backup digest copy mismatch falls back and rejects",
			mutate: func(t *testing.T, f *installedFixture) {
				meta := f.backupMeta
				meta.SHA256 = strings.Repeat("b", 64)
				f.updateCommitMeta(t, "backup_meta", meta)
			},
			wantStatus: "needs_attention", wantPhase: "needs_attention", wantBackup: true,
		},
		{
			name: "missing output meta falls back and rejects",
			mutate: func(t *testing.T, f *installedFixture) {
				if err := f.m.store.UpdateCommit(f.jobID, map[string]any{"output_meta": ""}); err != nil {
					t.Fatal(err)
				}
			},
			wantStatus: "needs_attention", wantPhase: "needs_attention", wantBackup: true,
		},
		{
			name: "missing output digest copy falls back to full hash proof",
			mutate: func(t *testing.T, f *installedFixture) {
				meta := f.outputMeta
				meta.SHA256 = ""
				f.updateCommitMeta(t, "output_meta", meta)
			},
			// The persisted output_sha256 is still valid; the strict fallback
			// re-hashes the target and proves the installed output.
			wantStatus: "success", wantPhase: "cleaned", wantBackup: false,
			wantRefresh: 1, wantPreview: 1, wantDelete: 1,
		},
		{
			name: "xattr acl identity mismatch falls back and retains",
			mutate: func(t *testing.T, f *installedFixture) {
				f.m.fs.ops.verifyInstalledParent = func(*LockedSource) error {
					return failf(CodeSourceChanged, "测试注入：目标扩展属性/ACL 已变化")
				}
			},
			// Fast path refuses the xattr/ACL mismatch, the strict path proves
			// content by hash + QuickCheck, then the cleanup identity gate
			// retains the backup.
			wantStatus: "success_retained", wantPhase: "verified_installed", wantBackup: true,
			wantRefresh: 1, wantPreview: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newInstalledFixture(t, true, false)
			f.seed("needs_attention", "installed", string(CodeSourceChanged), "已替换，复验未完成，原片备份仍在")
			tc.mutate(t, f)
			targetBefore, _ := os.ReadFile(f.target)

			f.m.recoverCommitted(context.Background())

			if f.targetHashes != 1 || f.backupHashes != 1 {
				t.Fatalf("fallback must use the strict whole-file digests exactly once: target=%d backup=%d",
					f.targetHashes, f.backupHashes)
			}
			got := f.job()
			if got.Status != tc.wantStatus {
				t.Fatalf("status = %s, want %s (%s: %s)", got.Status, tc.wantStatus, got.ErrorCode, got.ErrorDetail)
			}
			if saved := f.commit(); saved.Phase != tc.wantPhase {
				t.Fatalf("commit phase = %s, want %s (%+v)", saved.Phase, tc.wantPhase, saved)
			}
			_, statErr := os.Lstat(f.backupPath())
			if tc.wantBackup && statErr != nil {
				t.Fatalf("backup must remain: %v", statErr)
			}
			if !tc.wantBackup && !os.IsNotExist(statErr) {
				t.Fatalf("backup should be deleted: %v", statErr)
			}
			if f.refreshCalls != tc.wantRefresh || len(f.previewCalls) != tc.wantPreview || f.deleteCalls != tc.wantDelete {
				t.Fatalf("refresh=%d preview=%d delete=%d, want %d/%d/%d",
					f.refreshCalls, len(f.previewCalls), f.deleteCalls, tc.wantRefresh, tc.wantPreview, tc.wantDelete)
			}
			if after, err := os.ReadFile(f.target); err != nil || !bytes.Equal(after, targetBefore) {
				t.Fatalf("installed target must not be rewritten: %v", err)
			}
			if tc.wantStatus == "needs_attention" && (got.ErrorCode != string(CodeSourceChanged) ||
				got.ErrorDetail != "已替换，复验未完成，原片备份仍在") {
				t.Fatalf("rejected reconcile must keep the original audit: %+v", got)
			}
		})
	}
}

func TestRecoveryFastPathOnlyForInstalledNeedsAttention(t *testing.T) {
	t.Run("cleanup_intent keeps strict digests", func(t *testing.T) {
		f := newInstalledFixture(t, true, false)
		f.seed("needs_attention", "cleanup_intent", string(CodeRecoveryRequired), "人工复核")
		f.m.recoverCommitted(context.Background())
		if f.targetHashes != 1 || f.backupHashes != 1 {
			t.Fatalf("cleanup_intent recovery must keep hashing: target=%d backup=%d", f.targetHashes, f.backupHashes)
		}
		if got := f.job(); got.Status != "success_retained" {
			t.Fatalf("interrupted cleanup intent must retain the backup: %+v", got)
		}
		if saved := f.commit(); saved.Phase != "verified_installed" || saved.CleanupCode != "cleanup_interrupted" {
			t.Fatalf("unexpected cleanup_intent ledger: %+v", saved)
		}
		if _, err := os.Lstat(f.backupPath()); err != nil {
			t.Fatalf("backup must remain: %v", err)
		}
		if f.deleteCalls != 0 {
			t.Fatal("interrupted cleanup intent must not delete")
		}
	})

	t.Run("non needs_attention installed keeps strict digests", func(t *testing.T) {
		f := newInstalledFixture(t, true, false)
		f.seed("post_verifying", "installed", "", "")
		f.m.recoverCommitted(context.Background())
		if f.targetHashes != 1 || f.backupHashes != 1 {
			t.Fatalf("non needs_attention recovery must keep hashing: target=%d backup=%d", f.targetHashes, f.backupHashes)
		}
		if got := f.job(); got.Status != "success" {
			t.Fatalf("installed post_verifying recovery should finish success: %+v", got)
		}
		if f.deleteCalls != 1 {
			t.Fatalf("policy should clean the verified backup: delete=%d", f.deleteCalls)
		}
	})
}

func TestStartNonBlockingWhileRecoveryHashBlocked(t *testing.T) {
	f := newInstalledFixture(t, true, false)
	f.seed("needs_attention", "installed", string(CodeSourceChanged), "已替换，复验未完成，原片备份仍在")
	// Force the strict fallback so the backup digest runs in the background.
	bad := f.outputMeta
	bad.MTimeNS++
	f.updateCommitMeta(t, "output_meta", bad)
	// A queued job + enabled policy prove the worker only claims after recovery.
	seedClearBatch(t, f.m, "b_358_queue", []clearSeedJob{{id: "j_358q", status: "queued"}})
	p, err := f.m.store.Policy()
	if err != nil {
		t.Fatal(err)
	}
	p.Enabled = true
	if err := f.m.store.UpdatePolicyCAS(p.Version, p, "admin"); err != nil {
		t.Fatal(err)
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	var enteredOnce sync.Once
	origHash := f.m.fs.ops.hashWorkFile
	f.m.fs.ops.hashWorkFile = func(ctx context.Context, work *WorkDir, name string, bucket *RateBucket, onBytes func(int64)) (string, int64, error) {
		enteredOnce.Do(func() { close(entered) })
		select {
		case <-release:
		case <-ctx.Done():
			return "", 0, ctx.Err()
		}
		return origHash(ctx, work, name, bucket, onBytes)
	}

	start := time.Now()
	f.m.Start(context.Background())
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Start blocked for %v, want an immediate return", elapsed)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("background recovery digest did not start")
	}

	// Snapshot/API reads during recovery must not block and must show BUSY +
	// queue.recovering=true instead of claiming work.
	snapCh := make(chan struct{})
	var snap map[string]any
	var snapErr error
	go func() {
		snap, snapErr = f.m.Snapshot(context.Background(), "admin", "", "", "", 10)
		close(snapCh)
	}()
	select {
	case <-snapCh:
	case <-time.After(2 * time.Second):
		t.Fatal("Snapshot blocked while recovery hash was running")
	}
	if snapErr != nil {
		t.Fatalf("snapshot: %v", snapErr)
	}
	if snap["available"] != false || snap["reason_code"] != string(CodeBusy) {
		t.Fatalf("snapshot during recovery = available:%v code:%v reason:%v", snap["available"], snap["reason_code"], snap["reason"])
	}
	queue, ok := snap["queue"].(map[string]any)
	if !ok || queue["recovering"] != true || queue["wait_reason"] != "启动恢复进行中，完成前不领取新任务" {
		t.Fatalf("queue must report recovering: %v", snap["queue"])
	}
	if available, code, _ := f.m.Availability(); available || code != CodeBusy {
		t.Fatalf("Availability during recovery = %v %s, want BUSY", available, code)
	}
	detail, err := f.m.JobDetail(f.jobID)
	if err != nil {
		t.Fatalf("JobDetail during recovery: %v", err)
	}
	if detail.Job.Status != "needs_attention" {
		t.Fatalf("job must not be rewritten while recovery hash is blocked: %+v", detail.Job)
	}
	if prep, err := f.m.Preview(context.Background(), "admin", PreviewRequest{FilmIDs: []string{"film-1"}}); CodeOf(err) != CodeBusy {
		t.Fatalf("preview during recovery = %v (%v), want BUSY", err, prep)
	}
	// Give the ticker a chance to run: nothing may be claimed while recovering.
	time.Sleep(500 * time.Millisecond)
	if q, err := f.m.store.GetJob("j_358q"); err != nil || q.Status != "queued" {
		t.Fatalf("worker claimed before recovery finished: %+v, %v", q, err)
	}
	f.m.mu.Lock()
	busy, recovering := f.m.busyJobID, f.m.recovering
	f.m.mu.Unlock()
	if busy != "" || !recovering {
		t.Fatalf("worker/recovery state = busy:%q recovering:%v", busy, recovering)
	}

	close(release)
	waitStartupRecovery(t, f.m)
	if got := f.job(); got.Status != "needs_attention" {
		t.Fatalf("strict fallback must keep the mismatched job needs_attention: %+v", got)
	}
	if f.targetHashes != 1 || f.backupHashes != 1 {
		t.Fatalf("strict fallback work = target:%d backup:%d, want 1/1", f.targetHashes, f.backupHashes)
	}
	// Recovery is done, so the worker may now claim the queued job (which
	// fails quickly because this fixture has no ResolveFilm).
	deadline := time.Now().Add(10 * time.Second)
	for {
		q, qerr := f.m.store.GetJob("j_358q")
		if qerr == nil && q.Status == "failed" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("worker did not claim/run the queued job after recovery: %+v, %v", q, qerr)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestCloseCancelsBlockedStartupRecovery(t *testing.T) {
	f := newInstalledFixture(t, true, false)
	f.seed("needs_attention", "installed", string(CodeSourceChanged), "已替换，复验未完成，原片备份仍在")
	bad := f.outputMeta
	bad.MTimeNS++
	f.updateCommitMeta(t, "output_meta", bad)

	entered := make(chan struct{})
	canceled := make(chan struct{})
	var once sync.Once
	f.m.fs.ops.hashWorkFile = func(ctx context.Context, work *WorkDir, name string, bucket *RateBucket, onBytes func(int64)) (string, int64, error) {
		once.Do(func() { close(entered) })
		<-ctx.Done()
		close(canceled)
		return "", 0, ctx.Err()
	}
	f.m.Start(context.Background())
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("background recovery digest did not start")
	}

	closed := make(chan struct{})
	go func() {
		f.m.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not cancel/wait for the blocked startup recovery")
	}
	select {
	case <-canceled:
	default:
		t.Fatal("background recovery digest was not cancelled by Close")
	}
	select {
	case <-f.m.recoveryDone:
	default:
		t.Fatal("recoveryDone must be closed once recovery stops")
	}
	if f.m.isRecovering() {
		t.Fatal("recovering must be false after Close")
	}
	f.m.mu.Lock()
	busy := f.m.busyJobID
	f.m.mu.Unlock()
	if busy != "" {
		t.Fatalf("worker must not start after a cancelled recovery: busy=%q", busy)
	}
	// Cancellation must not rewrite the ledger: the same commit and job state
	// are visible to the next startup.
	dir := filepath.Dir(f.m.store.DBPath())
	reopened, err := OpenStore(dir)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	defer reopened.Close()
	job, err := reopened.GetJob(f.jobID)
	if err != nil || job.Status != "needs_attention" {
		t.Fatalf("job changed during cancelled recovery: %+v, %v", job, err)
	}
	commit, err := reopened.GetCommit(f.jobID)
	if err != nil || commit.Phase != "installed" || commit.BackupState != "ready" {
		t.Fatalf("commit changed during cancelled recovery: %+v, %v", commit, err)
	}
}

func TestCloseCancelsBlockedStartupToolsCheck(t *testing.T) {
	t.Setenv("JAVSP_REPAIR_TEST_SANDBOX", "1")
	root := filepath.Join(t.TempDir(), "media")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	m := NewManager(Deps{
		DataDir: t.TempDir(), Root: root, DeployGate: DeployGateAuto,
		CheckTools: func(ctx context.Context) ToolsStatus {
			close(entered)
			<-ctx.Done()
			return ToolsStatus{Available: false, ReasonCode: CodeToolUnavailable, Reason: "cancelled"}
		},
	})
	start := time.Now()
	m.Start(context.Background())
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Start blocked on the initial tool check for %v", elapsed)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("background tool check did not start")
	}
	if avail, code, _ := m.Availability(); avail || code != CodeBusy {
		t.Fatalf("Availability during tool check = %v %s, want BUSY", avail, code)
	}
	closed := make(chan struct{})
	go func() {
		m.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not cancel the blocked startup tool check")
	}
}
