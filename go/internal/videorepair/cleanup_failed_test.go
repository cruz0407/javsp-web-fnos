package videorepair

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAllowedActionsCleanupForRetainedBackupStatuses(t *testing.T) {
	for _, status := range []string{"failed", "interrupted", "cancelled", "rolled_back"} {
		job := &JobRecord{Status: status}
		for _, state := range []string{"", "none", "ready", "deleted", "cleanup_intent", "cleanup_failed", "cleanup_unknown"} {
			var commit *CommitRecord
			if state != "" {
				commit = &CommitRecord{BackupState: state}
			}
			actions := allowedActions(job, commit, DefaultPolicy())
			if !slices.Contains(actions, "retry") || slices.Contains(actions, "cleanup") != (state == "ready") {
				t.Errorf("%s/%s: unexpected actions %v", status, state, actions)
			}
		}
	}
	for _, status := range []string{"needs_attention", "awaiting_playback", "cleaning", "running"} {
		if slices.Contains(allowedActions(&JobRecord{Status: status}, &CommitRecord{BackupState: "ready"}, DefaultPolicy()), "cleanup") {
			t.Errorf("%s must not gain cleanup", status)
		}
	}
}

const cleanupJobID = "j_351"

func seedReadyBackup(t *testing.T, status, code string) (*Manager, string, string) {
	t.Helper()
	m, root, media := newClearTestManager(t)
	m.deps.ToolsStatus = &ToolsStatus{Available: true}
	rel := "DEMO-701/" + cleanupJobID + ".mp4"
	target := filepath.Join(root, rel)
	if err := os.Rename(media, target); err != nil {
		t.Fatal(err)
	}
	src, err := m.fs.Resolve(rel, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.fs.Release(src)
	work, err := m.fs.CreateWorkDir(src, cleanupJobID)
	if err != nil {
		t.Fatal(err)
	}
	defer m.fs.CloseWorkDir(work)
	sha, size, err := m.fs.CopyFromSource(src, work, "original.partial", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.fs.RenameWithinWork(work, "original.partial", "original.bak", true); err != nil {
		t.Fatal(err)
	}
	meta, err := m.fs.StatWorkFile(work, "original.bak")
	if err != nil {
		t.Fatal(err)
	}
	phase := "backup_ready"
	if status == "rolled_back" {
		phase = "rolled_back"
	}
	seedClearBatch(t, m, "b_351", []clearSeedJob{{id: cleanupJobID, status: status, commit: &CommitRecord{
		Phase: phase, OriginalSHA256: sha, OriginalMeta: mustJSON(metaFromSourceStat(src.Stat, sha)),
		BackupState: "ready", BackupBytes: size, BackupMeta: mustJSON(meta), BackupStat: mustJSON(meta),
		PlanJSON: "{}", WorkJobID: cleanupJobID, CheckVersion: CurrentCheckVersion,
	}}})
	if _, err := m.store.UpdateJob(cleanupJobID, map[string]any{"error_code": code, "error_detail": "测试原始原因"}); err != nil {
		t.Fatal(err)
	}
	return m, target, filepath.Join(work.Path, "original.bak")
}

func TestCleanupActionDeletesRetainedBackupOfUnreplacedJob(t *testing.T) {
	for _, tc := range []struct{ status, code string }{
		{"failed", "CONFLICT"}, {"interrupted", "INTERRUPTED"}, {"cancelled", "CANCELLED"}, {"rolled_back", "RESTORED"},
	} {
		t.Run(tc.status, func(t *testing.T) {
			m, target, backup := seedReadyBackup(t, tc.status, tc.code)
			ctx := context.Background()
			m.Start(ctx)
			waitStartupRecovery(t, m)
			before := fileDigest(t, target)
			detail, err := m.JobDetail(cleanupJobID)
			if err != nil || !slices.Contains(detail.AllowedActions, "cleanup") || detail.Backup["can_cleanup"] != true || m.retainedBackupBytes() == 0 {
				t.Fatalf("missing cleanup or ledger: %+v, %v", detail, err)
			}
			req := ActionRequest{RequestID: newID("r"), Scope: "job", ID: cleanupJobID, Action: "cleanup", Version: detail.Job.Version}
			if _, err := m.Action(ctx, "admin", req); CodeOf(err) != CodeInvalidRequest || fileDigest(t, backup) != before {
				t.Fatalf("unconfirmed cleanup: %v", err)
			}
			req.RequestID, req.Confirm = newID("r"), true
			if _, err := m.Action(ctx, "admin", req); err != nil {
				t.Fatal(err)
			}
			job := (&managerHarness{manager: m}).waitStatus(t, cleanupJobID, tc.status)
			if job.ErrorCode != tc.code || !strings.Contains(job.ErrorDetail, "临时原片备份已清理") || fileDigest(t, target) != before {
				t.Fatalf("cleanup changed original or outcome: %+v", job)
			}
			if _, err := os.Stat(backup); !os.IsNotExist(err) {
				t.Fatalf("backup still present: %v", err)
			}
			commit, err := m.store.GetCommit(cleanupJobID)
			if err != nil || commit.Phase != "cleaned" || commit.BackupState != "deleted" || commit.DeletedAt == "" || commit.CleanupIntentAt == "" || commit.OriginalSHA256 != before {
				t.Fatalf("invalid cleanup ledger: %+v, %v", commit, err)
			}
			detail, err = m.JobDetail(cleanupJobID)
			if err != nil || detail.Backup["can_cleanup"] != false || !slices.Equal(detail.AllowedActions, []string{"retry"}) || m.retainedBackupBytes() != 0 {
				t.Fatalf("stale cleanup or ledger: %+v, %v", detail, err)
			}
			if tc.status != "rolled_back" {
				out, err := m.ClearList(ctx, "admin", ClearRequest{RequestID: newID("r"), Confirm: true})
				if err != nil || out["cleared_jobs"] != 1 {
					t.Fatalf("cleaned terminal job should be clearable: %v, %v", out, err)
				}
			}
		})
	}
}

func TestCleanupRefusesChangedFiles(t *testing.T) {
	for _, changed := range []string{"target digest", "target identity", "backup digest", "during verification", "uncertain unlink"} {
		t.Run(changed, func(t *testing.T) {
			m, target, backup := seedReadyBackup(t, "failed", "CONFLICT")
			want := "needs_attention"
			switch changed {
			case "target identity":
				when := time.Now().Add(-time.Hour)
				if err := os.Chtimes(target, when, when); err != nil {
					t.Fatal(err)
				}
			case "during verification":
				m.fs.ops.verifyParent = func(*LockedSource) error { return failf(CodeSourceChanged, "changed") }
			case "uncertain unlink":
				want = "cleanup_unknown"
				m.fs.ops.deleteBackup = func(*WorkDir, FileMeta, FileMeta) error { return failf(CodeCleanupUnknown, "unknown") }
			default:
				path := target
				if changed == "backup digest" {
					path, want = backup, "cleanup_failed"
				}
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				data[0] ^= 1
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			before, saved := fileDigest(t, target), fileDigest(t, backup)
			job, err := m.store.GetJob(cleanupJobID)
			if err != nil {
				t.Fatal(err)
			}
			if err := m.cleanupJob(context.Background(), job); err == nil {
				t.Fatal("expected cleanup to fail")
			}
			(&managerHarness{manager: m}).waitStatus(t, cleanupJobID, want)
			commit, err := m.store.GetCommit(cleanupJobID)
			if err != nil || commit.BackupState == "deleted" || commit.DeletedAt != "" || fileDigest(t, target) != before || fileDigest(t, backup) != saved {
				t.Fatalf("refused cleanup changed files or ledger: %+v, %v", commit, err)
			}
		})
	}
}
