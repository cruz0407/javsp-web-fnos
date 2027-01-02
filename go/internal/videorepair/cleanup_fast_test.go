package videorepair

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const fastCleanupJobID = "j_354"

// fastCleanupSeed builds a 1 MiB original, an independently copied backup and
// a realistic failed backup_ready commit (digests in OriginalMeta/BackupMeta
// and the plan source snapshot).
func fastCleanupSeed(t *testing.T) (*Manager, string, string) {
	t.Helper()
	m, root, media := newClearTestManager(t)
	m.tools = ToolsStatus{Available: true}
	payload := bytes.Repeat([]byte("354-fast-cleanup-"), (1<<20)/17+1)[:1<<20]
	if err := os.WriteFile(media, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	rel := "DEMO-701/" + fastCleanupJobID + ".mp4"
	target := filepath.Join(root, rel)
	if err := os.Rename(media, target); err != nil {
		t.Fatal(err)
	}
	src, err := m.fs.Resolve(rel, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.fs.Release(src)
	work, err := m.fs.CreateWorkDir(src, fastCleanupJobID)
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
	backupMeta, err := m.fs.StatWorkFile(work, "original.bak")
	if err != nil {
		t.Fatal(err)
	}
	backupMeta.SHA256 = sha
	originalMeta := metaFromSourceStat(src.Stat, sha)
	seedClearBatch(t, m, "b_354", []clearSeedJob{{id: fastCleanupJobID, status: "failed", commit: &CommitRecord{
		Phase: "backup_ready", OriginalSHA256: sha, OriginalMeta: mustJSON(originalMeta),
		BackupState: "ready", BackupBytes: size, BackupMeta: mustJSON(backupMeta), BackupStat: mustJSON(backupMeta),
		PlanJSON:  mustJSON(Plan{CheckVersion: CurrentCheckVersion, SourceStat: src.Stat}),
		WorkJobID: fastCleanupJobID, CheckVersion: CurrentCheckVersion,
	}}})
	if _, err := m.store.UpdateJob(fastCleanupJobID, map[string]any{"error_code": "CONFLICT", "error_detail": "测试原始原因"}); err != nil {
		t.Fatal(err)
	}
	return m, target, filepath.Join(work.Path, "original.bak")
}

// instrumentCleanupHashes counts full-file digest calls. With failReads the
// injected hashes fail so a fast-path test proves neither whole file was read.
func instrumentCleanupHashes(m *Manager, failReads bool) (*int, *int) {
	sourceReads, backupReads := 0, 0
	origSource := m.hashLockedSource
	m.cleanupHashSource = func(ctx context.Context, src *LockedSource, bucket *RateBucket, onBytes func(int64)) (string, int64, error) {
		sourceReads++
		if failReads {
			return "", 0, failf(CodeRecoveryRequired, "测试注入：快路径不应读取目标整片")
		}
		return origSource(ctx, src, bucket, onBytes)
	}
	origBackup := m.fs.ops.hashWorkFile
	m.fs.ops.hashWorkFile = func(ctx context.Context, work *WorkDir, name string, bucket *RateBucket, onBytes func(int64)) (string, int64, error) {
		backupReads++
		if failReads {
			return "", 0, failf(CodeBackupFailed, "测试注入：快路径不应读取备份整片")
		}
		return origBackup(ctx, work, name, bucket, onBytes)
	}
	return &sourceReads, &backupReads
}

func TestCleanupFastPathDeletesUnreplacedBackupWithoutHashing(t *testing.T) {
	m, target, backup := fastCleanupSeed(t)
	before := fileDigest(t, target)
	sourceReads, backupReads := instrumentCleanupHashes(m, true)
	intentPhase, intentState := "", ""
	origDelete := m.fs.ops.deleteBackup
	m.fs.ops.deleteBackup = func(work *WorkDir, backupMeta, targetMeta FileMeta) error {
		if commit, err := m.store.GetCommit(fastCleanupJobID); err == nil && commit != nil {
			intentPhase, intentState = commit.Phase, commit.BackupState
		}
		return origDelete(work, backupMeta, targetMeta)
	}
	ctx := context.Background()
	job, err := m.store.GetJob(fastCleanupJobID)
	if err != nil {
		t.Fatal(err)
	}
	req := ActionRequest{RequestID: newID("r"), Scope: "job", ID: fastCleanupJobID, Action: "cleanup", Version: job.Version, Confirm: true}
	if _, err := m.Action(ctx, "admin", req); err != nil {
		t.Fatal(err)
	}
	// The cleanup action publishes the non-measured cleaning stage immediately.
	cleaningJob, err := m.store.GetJob(fastCleanupJobID)
	if err != nil {
		t.Fatal(err)
	}
	if cleaningJob.Status != "cleaning" || cleaningJob.Stage != "cleaning" || cleaningJob.StageDone != 0 || cleaningJob.StageTotal != 0 {
		t.Fatalf("cleanup action must publish cleaning stage, got %+v", cleaningJob)
	}
	detail, err := m.JobDetail(fastCleanupJobID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Job.Stage != "cleaning" || detail.Job.StagePct != 0 || detail.Job.OverallPct != 99 {
		t.Fatalf("cleaning job view must not reuse the previous stage progress: %+v", detail.Job)
	}
	if err := m.cleanupJob(ctx, cleaningJob); err != nil {
		t.Fatal(err)
	}
	if *sourceReads != 0 || *backupReads != 0 {
		t.Fatalf("fast path must not read whole files, source=%d backup=%d", *sourceReads, *backupReads)
	}
	if intentPhase != "cleanup_intent" || intentState != "cleanup_intent" {
		t.Fatalf("delete must follow the cleanup_intent ledger write, got %q/%q", intentPhase, intentState)
	}
	if _, err := os.Stat(backup); !os.IsNotExist(err) {
		t.Fatalf("backup still present: %v", err)
	}
	if digest := fileDigest(t, target); digest != before {
		t.Fatalf("target content changed: %s != %s", digest, before)
	}
	commit, err := m.store.GetCommit(fastCleanupJobID)
	if err != nil || commit.Phase != "cleaned" || commit.BackupState != "deleted" || commit.DeletedAt == "" ||
		commit.CleanupIntentAt == "" || commit.CleanupCode != "deleted" || commit.OriginalSHA256 != before {
		t.Fatalf("invalid cleanup ledger: %+v, %v", commit, err)
	}
	final, err := m.store.GetJob(fastCleanupJobID)
	if err != nil || final.Status != "failed" || final.ErrorCode != "CONFLICT" || !strings.Contains(final.ErrorDetail, "临时原片备份已清理") {
		t.Fatalf("unexpected final job: %+v, %v", final, err)
	}
	events, _ := m.store.ListEvents(fastCleanupJobID, 50)
	found := false
	for _, ev := range events {
		if ev.Stage == "cleanup" && ev.Code == "deleted" {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing cleanup/deleted event: %+v", events)
	}
	if m.retainedBackupBytes() != 0 {
		t.Fatalf("retained backup ledger not cleared: %d", m.retainedBackupBytes())
	}
}

type fastCleanupFixture struct {
	commit     *CommitRecord
	plan       Plan
	targetMeta FileMeta
	targetStat SourceStat
	original   FileMeta
	backupMeta FileMeta
	backupNow  FileMeta
	strict     bool
}

func fastCleanupFixtureBase(uid uint32) fastCleanupFixture {
	digest := strings.Repeat("a", 64)
	original := FileMeta{
		Dev: 7, Ino: 100, Size: 1 << 20, MTimeNS: 1_700_000_000_000_000_000, CTimeNS: 1_700_000_000_000_000_001,
		Mode: 0100644, UID: uid, GID: 1000, Nlink: 1, SHA256: digest,
	}
	targetStat := SourceStat{
		Dev: original.Dev, Ino: original.Ino, Size: original.Size, MTimeNS: original.MTimeNS,
		CTimeNS: original.CTimeNS, Mode: original.Mode, UID: original.UID, GID: original.GID, Nlink: original.Nlink,
	}
	backupMeta := FileMeta{
		Dev: 7, Ino: 200, Size: original.Size, MTimeNS: 1_700_000_000_000_000_100, CTimeNS: 1_700_000_000_000_000_101,
		Mode: 0100600, UID: uid, GID: 1000, Nlink: 1, SHA256: digest,
	}
	backupNow := backupMeta
	backupNow.SHA256 = ""
	return fastCleanupFixture{
		commit:     &CommitRecord{Phase: "backup_ready", BackupState: "ready", OriginalSHA256: digest},
		plan:       Plan{CheckVersion: CurrentCheckVersion, SourceStat: targetStat},
		targetMeta: original, targetStat: targetStat, original: original,
		backupMeta: backupMeta, backupNow: backupNow, strict: true,
	}
}

func TestCleanupFastPathEligibleRules(t *testing.T) {
	uid := uint32(os.Geteuid())
	base := fastCleanupFixtureBase(uid)
	eligible := func(f fastCleanupFixture) bool {
		return cleanupFastPathEligible(f.commit, f.plan, f.targetMeta, f.targetStat, f.original, f.backupMeta, f.backupNow, f.strict)
	}
	if !eligible(base) {
		t.Fatal("baseline strict metadata must be fast-path eligible")
	}
	cases := []struct {
		name   string
		mutate func(*fastCleanupFixture)
	}{
		{"phase verified_installed", func(f *fastCleanupFixture) { f.commit.Phase = "verified_installed" }},
		{"phase rolled_back", func(f *fastCleanupFixture) { f.commit.Phase = "rolled_back" }},
		{"phase prepared", func(f *fastCleanupFixture) { f.commit.Phase = "prepared" }},
		{"phase needs_attention", func(f *fastCleanupFixture) { f.commit.Phase = "needs_attention" }},
		{"backup state cleanup_intent", func(f *fastCleanupFixture) { f.commit.BackupState = "cleanup_intent" }},
		{"backup state cleanup_unknown", func(f *fastCleanupFixture) { f.commit.BackupState = "cleanup_unknown" }},
		{"empty original sha", func(f *fastCleanupFixture) { f.commit.OriginalSHA256 = "" }},
		{"short original sha", func(f *fastCleanupFixture) { f.commit.OriginalSHA256 = "orig" }},
		{"original meta sha mismatch", func(f *fastCleanupFixture) { f.original.SHA256 = strings.Repeat("b", 64) }},
		{"backup meta sha mismatch", func(f *fastCleanupFixture) { f.backupMeta.SHA256 = strings.Repeat("b", 64) }},
		{"target meta dev", func(f *fastCleanupFixture) { f.targetMeta.Dev++ }},
		{"target meta ino", func(f *fastCleanupFixture) { f.targetMeta.Ino++ }},
		{"target meta size", func(f *fastCleanupFixture) { f.targetMeta.Size-- }},
		{"target meta mtime", func(f *fastCleanupFixture) { f.targetMeta.MTimeNS++ }},
		{"target meta ctime", func(f *fastCleanupFixture) { f.targetMeta.CTimeNS++ }},
		{"target meta mode", func(f *fastCleanupFixture) { f.targetMeta.Mode = 0100600 }},
		{"target meta uid", func(f *fastCleanupFixture) { f.targetMeta.UID++ }},
		{"target meta gid", func(f *fastCleanupFixture) { f.targetMeta.GID++ }},
		{"target meta nlink", func(f *fastCleanupFixture) { f.targetMeta.Nlink = 2 }},
		{"target stat dev", func(f *fastCleanupFixture) { f.targetStat.Dev++ }},
		{"target stat ino", func(f *fastCleanupFixture) { f.targetStat.Ino++ }},
		{"target stat size", func(f *fastCleanupFixture) { f.targetStat.Size-- }},
		{"target stat mtime", func(f *fastCleanupFixture) { f.targetStat.MTimeNS++ }},
		{"target stat ctime", func(f *fastCleanupFixture) { f.targetStat.CTimeNS++ }},
		{"target stat mode", func(f *fastCleanupFixture) { f.targetStat.Mode = 0100640 }},
		{"target stat uid", func(f *fastCleanupFixture) { f.targetStat.UID++ }},
		{"target stat gid", func(f *fastCleanupFixture) { f.targetStat.GID++ }},
		{"target stat nlink", func(f *fastCleanupFixture) { f.targetStat.Nlink = 2 }},
		{"plan source missing", func(f *fastCleanupFixture) { f.plan.SourceStat = SourceStat{} }},
		{"plan source size", func(f *fastCleanupFixture) { f.plan.SourceStat.Size-- }},
		{"plan source ino", func(f *fastCleanupFixture) { f.plan.SourceStat.Ino++ }},
		{"backup meta missing", func(f *fastCleanupFixture) { f.backupMeta = FileMeta{} }},
		{"backup meta dev", func(f *fastCleanupFixture) { f.backupMeta.Dev++ }},
		{"backup meta ino", func(f *fastCleanupFixture) { f.backupMeta.Ino++ }},
		{"backup meta size", func(f *fastCleanupFixture) { f.backupMeta.Size-- }},
		{"backup meta mtime", func(f *fastCleanupFixture) { f.backupMeta.MTimeNS++ }},
		{"backup meta ctime", func(f *fastCleanupFixture) { f.backupMeta.CTimeNS++ }},
		{"backup meta mode", func(f *fastCleanupFixture) { f.backupMeta.Mode = 0100644 }},
		{"backup meta uid", func(f *fastCleanupFixture) { f.backupMeta.UID++ }},
		{"backup meta gid", func(f *fastCleanupFixture) { f.backupMeta.GID++ }},
		{"backup meta nlink", func(f *fastCleanupFixture) { f.backupMeta.Nlink = 2 }},
		{"backup now size", func(f *fastCleanupFixture) { f.backupNow.Size-- }},
		{"backup now mtime", func(f *fastCleanupFixture) { f.backupNow.MTimeNS++ }},
		{"backup now ctime", func(f *fastCleanupFixture) { f.backupNow.CTimeNS++ }},
		{"backup now nlink", func(f *fastCleanupFixture) { f.backupNow.Nlink = 2 }},
		{"backup same inode as target", func(f *fastCleanupFixture) {
			f.backupMeta.Ino, f.backupNow.Ino = f.original.Ino, f.original.Ino
		}},
		{"backup non-0600", func(f *fastCleanupFixture) {
			f.backupMeta.Mode, f.backupNow.Mode = 0100644, 0100644
		}},
		{"backup nlink > 1", func(f *fastCleanupFixture) {
			f.backupMeta.Nlink, f.backupNow.Nlink = 2, 2
		}},
		{"backup not owned by euid", func(f *fastCleanupFixture) {
			f.backupMeta.UID, f.backupNow.UID = uid+1, uid+1
		}},
		{"backup hidden inode missing", func(f *fastCleanupFixture) {
			f.backupMeta.Ino, f.backupNow.Ino = 0, 0
		}},
		{"backup ctime missing", func(f *fastCleanupFixture) {
			f.backupMeta.CTimeNS, f.backupNow.CTimeNS = 0, 0
		}},
		{"original ino missing", func(f *fastCleanupFixture) {
			f.original.Ino, f.targetMeta.Ino, f.targetStat.Ino, f.plan.SourceStat.Ino = 0, 0, 0, 0
		}},
		{"original dev missing", func(f *fastCleanupFixture) {
			f.original.Dev, f.targetMeta.Dev, f.targetStat.Dev, f.backupMeta.Dev, f.backupNow.Dev, f.plan.SourceStat.Dev = 0, 0, 0, 0, 0, 0
		}},
		{"original ctime missing", func(f *fastCleanupFixture) {
			f.original.CTimeNS, f.targetMeta.CTimeNS, f.targetStat.CTimeNS, f.plan.SourceStat.CTimeNS = 0, 0, 0, 0
		}},
		{"original nlink missing", func(f *fastCleanupFixture) {
			f.original.Nlink, f.targetMeta.Nlink, f.targetStat.Nlink, f.plan.SourceStat.Nlink = 0, 0, 0, 0
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := fastCleanupFixtureBase(uid)
			tc.mutate(&f)
			if eligible(f) {
				t.Fatalf("%s must not be fast-path eligible", tc.name)
			}
		})
	}
	t.Run("same inode rejected even in sandbox", func(t *testing.T) {
		f := fastCleanupFixtureBase(uid)
		f.strict = false
		f.backupMeta.Ino, f.backupNow.Ino = f.original.Ino, f.original.Ino
		if eligible(f) {
			t.Fatal("backup sharing the target inode must never be fast-path eligible")
		}
	})
	t.Run("sandbox relaxes only POSIX presence", func(t *testing.T) {
		// Non-Linux sandboxes observe size/mtime/mode only.
		f := fastCleanupFixtureBase(uid)
		digest := strings.Repeat("a", 64)
		f.strict = false
		f.original = FileMeta{Size: 1 << 20, MTimeNS: 1000, Mode: 0666, SHA256: digest}
		f.targetMeta = f.original
		f.targetStat = SourceStat{Size: 1 << 20, MTimeNS: 1000, Mode: 0666}
		f.plan.SourceStat = f.targetStat
		f.backupMeta = FileMeta{Size: 1 << 20, MTimeNS: 2000, Mode: 0666, SHA256: digest}
		f.backupNow = f.backupMeta
		f.backupNow.SHA256 = ""
		if !eligible(f) {
			t.Fatal("sandbox metadata (size/mtime/mode only) should be eligible when strict=false")
		}
		f.strict = true
		if eligible(f) {
			t.Fatal("strict production mode must require POSIX identity fields")
		}
	})
}

func TestCleanupFastPathRefusesChangedFiles(t *testing.T) {
	appendByte := func(t *testing.T, path string) {
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte{0}); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name             string
		tamper           func(t *testing.T, target, backup string)
		want             string
		minSourceReads   int
		minBackupReads   int
		backupStillThere bool
	}{
		{"target mtime", func(t *testing.T, target, _ string) {
			when := time.Now().Add(-time.Hour)
			if err := os.Chtimes(target, when, when); err != nil {
				t.Fatal(err)
			}
		}, "needs_attention", 1, 0, true},
		{"target size", func(t *testing.T, target, _ string) {
			appendByte(t, target)
		}, "needs_attention", 1, 0, true},
		{"backup size", func(t *testing.T, _, backup string) {
			appendByte(t, backup)
		}, "cleanup_failed", 1, 0, true},
		{"backup content", func(t *testing.T, _, backup string) {
			data, err := os.ReadFile(backup)
			if err != nil {
				t.Fatal(err)
			}
			data[0] ^= 1
			if err := os.WriteFile(backup, data, 0o600); err != nil {
				t.Fatal(err)
			}
		}, "cleanup_failed", 1, 1, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, target, backup := fastCleanupSeed(t)
			sourceReads, backupReads := instrumentCleanupHashes(m, false)
			tc.tamper(t, target, backup)
			if *sourceReads != 0 || *backupReads != 0 {
				t.Fatalf("tamper must happen after instrumentation")
			}
			before := fileDigest(t, target)
			job, err := m.store.GetJob(fastCleanupJobID)
			if err != nil {
				t.Fatal(err)
			}
			if err := m.cleanupJob(context.Background(), job); err == nil {
				t.Fatal("expected cleanup to refuse or fall back")
			}
			(&managerHarness{manager: m}).waitStatus(t, fastCleanupJobID, tc.want)
			if *sourceReads < tc.minSourceReads || *backupReads < tc.minBackupReads {
				t.Fatalf("changed metadata must fall back to full digests, source=%d backup=%d", *sourceReads, *backupReads)
			}
			commit, err := m.store.GetCommit(fastCleanupJobID)
			if err != nil || commit.BackupState == "deleted" || commit.DeletedAt != "" {
				t.Fatalf("changed files must not be cleaned: %+v, %v", commit, err)
			}
			if fileDigest(t, target) != before {
				t.Fatal("cleanup changed the target")
			}
			_, statErr := os.Stat(backup)
			if tc.backupStillThere && statErr != nil {
				t.Fatalf("backup must be retained: %v", statErr)
			}
		})
	}
}

// Linux-only real-file tampering: POSIX inode/ctime/mode changes cannot be
// observed in the non-Linux sandbox (they are covered by the pure predicate
// test above).
func TestCleanupFastPathRefusesLinuxIdentityChange(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("POSIX inode/ctime/mode rules are Linux-only")
	}
	t.Run("target replaced by new inode", func(t *testing.T) {
		m, target, backup := fastCleanupSeed(t)
		before := fileDigest(t, target)
		sourceReads, _ := instrumentCleanupHashes(m, false)
		info, err := os.Stat(target)
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(target)
		if err != nil {
			t.Fatal(err)
		}
		tmp := target + ".tmp"
		if err := os.WriteFile(tmp, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(tmp, info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, target); err != nil {
			t.Fatal(err)
		}
		job, err := m.store.GetJob(fastCleanupJobID)
		if err != nil {
			t.Fatal(err)
		}
		if err := m.cleanupJob(context.Background(), job); err == nil {
			t.Fatal("expected cleanup to refuse a new inode")
		}
		(&managerHarness{manager: m}).waitStatus(t, fastCleanupJobID, "needs_attention")
		if *sourceReads == 0 {
			t.Fatal("new target inode must fall back to the full digest path")
		}
		if fileDigest(t, target) != before || fileDigest(t, backup) == "" {
			t.Fatal("changed target must keep both files intact")
		}
	})
	t.Run("backup mode changed from 0600", func(t *testing.T) {
		m, target, backup := fastCleanupSeed(t)
		before := fileDigest(t, target)
		sourceReads, backupReads := instrumentCleanupHashes(m, false)
		if err := os.Chmod(backup, 0o644); err != nil {
			t.Fatal(err)
		}
		job, err := m.store.GetJob(fastCleanupJobID)
		if err != nil {
			t.Fatal(err)
		}
		if err := m.cleanupJob(context.Background(), job); err == nil {
			t.Fatal("expected cleanup to refuse a non-private backup")
		}
		(&managerHarness{manager: m}).waitStatus(t, fastCleanupJobID, "cleanup_failed")
		if *sourceReads == 0 || *backupReads == 0 {
			t.Fatal("changed backup mode must fall back to the full digest path")
		}
		if fileDigest(t, target) != before {
			t.Fatal("cleanup changed the target")
		}
		if _, err := os.Stat(backup); err != nil {
			t.Fatalf("non-private backup must be retained: %v", err)
		}
	})
}

// A replaced job (phase verified_installed) must never use the metadata fast
// path: it still hashes the target and re-runs the official full audit.
func TestCleanupReplacedJobStillHashesAndVerifies(t *testing.T) {
	m, root, media := newClearTestManager(t)
	m.tools = ToolsStatus{Available: true}
	originalPayload := bytes.Repeat([]byte("354-original-"), (1<<20)/13+1)[:1<<20]
	outputPayload := bytes.Repeat([]byte("354-output!!-"), (1<<20)/12+1)[:1<<20]
	if err := os.WriteFile(media, originalPayload, 0o644); err != nil {
		t.Fatal(err)
	}
	rel := "DEMO-701/" + fastCleanupJobID + ".mp4"
	target := filepath.Join(root, rel)
	if err := os.Rename(media, target); err != nil {
		t.Fatal(err)
	}
	src, err := m.fs.Resolve(rel, nil)
	if err != nil {
		t.Fatal(err)
	}
	work, err := m.fs.CreateWorkDir(src, fastCleanupJobID)
	if err != nil {
		m.fs.Release(src)
		t.Fatal(err)
	}
	defer m.fs.CloseWorkDir(work)
	originalSHA, size, err := m.fs.CopyFromSource(src, work, "original.partial", nil, nil)
	if err != nil {
		m.fs.Release(src)
		t.Fatal(err)
	}
	if err := m.fs.RenameWithinWork(work, "original.partial", "original.bak", true); err != nil {
		m.fs.Release(src)
		t.Fatal(err)
	}
	backupMeta, err := m.fs.StatWorkFile(work, "original.bak")
	if err != nil {
		m.fs.Release(src)
		t.Fatal(err)
	}
	backupMeta.SHA256 = originalSHA
	originalMeta := metaFromSourceStat(src.Stat, originalSHA)
	planSource := src.Stat
	m.fs.Release(src)
	// Replace the official target with the installed output (new content).
	outputTmp := filepath.Join(root, "DEMO-701", "output.tmp")
	if err := os.WriteFile(outputTmp, outputPayload, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(outputTmp, target); err != nil {
		t.Fatal(err)
	}
	targetSrc, err := m.fs.Resolve(rel, nil)
	if err != nil {
		t.Fatal(err)
	}
	outputMeta, err := m.fs.StatTarget(targetSrc)
	m.fs.Release(targetSrc)
	if err != nil {
		t.Fatal(err)
	}
	outputSHA := fileDigest(t, target)
	seedClearBatch(t, m, "b_354", []clearSeedJob{{id: fastCleanupJobID, status: "success_retained", commit: &CommitRecord{
		Phase: "verified_installed", OriginalSHA256: originalSHA, OriginalMeta: mustJSON(originalMeta),
		OutputSHA256: outputSHA, OutputMeta: mustJSON(outputMeta),
		BackupState: "ready", BackupBytes: size, BackupMeta: mustJSON(backupMeta), BackupStat: mustJSON(backupMeta),
		PlanJSON:  mustJSON(Plan{CheckVersion: CurrentCheckVersion, SourceStat: planSource}),
		WorkJobID: fastCleanupJobID, CheckVersion: CurrentCheckVersion, PostCheckedAt: clearTestNow,
	}}})
	sourceReads, _ := instrumentCleanupHashes(m, false)
	job, err := m.store.GetJob(fastCleanupJobID)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.cleanupJob(context.Background(), job); err == nil {
		t.Fatal("replaced cleanup must still run the official audit gate")
	}
	(&managerHarness{manager: m}).waitStatus(t, fastCleanupJobID, "cleanup_failed")
	if *sourceReads == 0 {
		t.Fatal("replaced target must still be fully hashed before cleanup")
	}
	commit, err := m.store.GetCommit(fastCleanupJobID)
	if err != nil || commit.BackupState != "ready" || commit.DeletedAt != "" || commit.Phase != "verified_installed" {
		t.Fatalf("failed audit must keep the backup and ledger: %+v, %v", commit, err)
	}
	if _, err := os.Stat(filepath.Join(work.Path, "original.bak")); err != nil {
		t.Fatalf("backup must be retained: %v", err)
	}
	if fileDigest(t, target) != outputSHA {
		t.Fatal("cleanup changed the installed output")
	}
}
