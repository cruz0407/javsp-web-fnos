package videorepair

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

const clearTestNow = "2026-01-02T03:04:05Z"

func newClearTestManager(t *testing.T) (*Manager, string, string) {
	t.Helper()
	t.Setenv("JAVSP_REPAIR_TEST_SANDBOX", "1")
	dataDir := t.TempDir()
	root := filepath.Join(t.TempDir(), "media")
	filmDir := filepath.Join(root, "DEMO-701")
	if err := os.MkdirAll(filmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	media := filepath.Join(filmDir, "DEMO-701.mp4")
	if err := os.WriteFile(media, []byte("original-media-bytes-343"), 0o644); err != nil {
		t.Fatal(err)
	}
	tools := ToolsStatus{Available: false, ReasonCode: CodeToolUnavailable, Reason: "测试无工具"}
	m := NewManager(Deps{DataDir: dataDir, Root: root, DeployGate: DeployGateAuto, ToolsStatus: &tools})
	t.Cleanup(m.Close)
	return m, root, media
}

type clearSeedJob struct {
	id     string
	status string
	commit *CommitRecord
}

func seedClearBatch(t *testing.T, m *Manager, batchID string, seeds []clearSeedJob) {
	t.Helper()
	batch := &BatchRecord{
		ID: batchID, ActorID: "admin", RequestID: "req-" + batchID, PayloadHash: "hash",
		CreatedAt: clearTestNow, OrderMode: "selected", Schedule: "now",
	}
	jobs := make([]*JobRecord, 0, len(seeds))
	for i, seed := range seeds {
		jobs = append(jobs, &JobRecord{
			ID: seed.id, BatchID: batchID, Ordinal: i, FilmID: "film-" + seed.id,
			SourceKey: "src-" + seed.id, RootID: "root", RelativeName: "DEMO-701/" + seed.id + ".mp4",
			Status: "queued", Version: 1, CreatedAt: clearTestNow, UpdatedAt: clearTestNow,
		})
	}
	if err := m.store.CreateBatchAndJobs(batch, jobs); err != nil {
		t.Fatalf("seed batch %s: %v", batchID, err)
	}
	for _, seed := range seeds {
		fields := map[string]any{"status": seed.status}
		if seed.status != "queued" && seed.status != "paused" && seed.status != "running" {
			fields["finished_at"] = clearTestNow
		}
		if _, err := m.store.UpdateJob(seed.id, fields); err != nil {
			t.Fatalf("seed job status %s: %v", seed.id, err)
		}
		if seed.commit != nil {
			commit := *seed.commit
			commit.JobID = seed.id
			if commit.CreatedAt == "" {
				commit.CreatedAt = clearTestNow
			}
			if commit.OriginRelative == "" {
				commit.OriginRelative = "DEMO-701/" + seed.id + ".mp4"
			}
			if err := m.store.UpsertCommit(&commit); err != nil {
				t.Fatalf("seed commit %s: %v", seed.id, err)
			}
		}
	}
}

func fileDigest(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func jobMissing(t *testing.T, m *Manager, jobID string) {
	t.Helper()
	if _, err := m.store.GetJob(jobID); err == nil || CodeOf(err) != CodeNotFound {
		t.Fatalf("job %s should be cleared, err=%v", jobID, err)
	}
}

func jobKept(t *testing.T, m *Manager, jobID string) {
	t.Helper()
	if _, err := m.store.GetJob(jobID); err != nil {
		t.Fatalf("job %s must be kept: %v", jobID, err)
	}
}

func TestClearListRemovesTerminalRecordsAndKeepsBackups(t *testing.T) {
	manager, root, media := newClearTestManager(t)
	backupDir := filepath.Join(root, ".javsp-repair", "j_retained")
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		t.Fatal(err)
	}
	backupPath := filepath.Join(backupDir, "original.bak")
	if err := os.WriteFile(backupPath, []byte("protected-original-backup-343"), 0o600); err != nil {
		t.Fatal(err)
	}
	mediaBefore := fileDigest(t, media)
	backupBefore := fileDigest(t, backupPath)

	seedClearBatch(t, manager, "b_terminal", []clearSeedJob{
		{id: "j_failed", status: "failed"},
		{id: "j_success", status: "success", commit: &CommitRecord{Phase: "cleaned", BackupState: "deleted", BackupBytes: 2048}},
		{id: "j_cancelled", status: "cancelled"},
		{id: "j_skipped", status: "skipped"},
		{id: "j_interrupted", status: "interrupted", commit: &CommitRecord{Phase: "prepared", BackupState: "none"}},
	})
	seedClearBatch(t, manager, "b_active", []clearSeedJob{
		{id: "j_running", status: "running"},
		{id: "j_queued", status: "queued"},
		{id: "j_paused", status: "paused"},
	})
	seedClearBatch(t, manager, "b_backup", []clearSeedJob{
		{id: "j_retained", status: "success_retained", commit: &CommitRecord{Phase: "verified_installed", BackupState: "ready", BackupBytes: 4096}},
		{id: "j_cleanup_failed", status: "cleanup_failed", commit: &CommitRecord{Phase: "verified_installed", BackupState: "cleanup_failed", BackupBytes: 4096}},
		{id: "j_rolled", status: "rolled_back", commit: &CommitRecord{Phase: "rolled_back", BackupState: "ready", BackupBytes: 4096}},
		{id: "j_failed_backup", status: "failed", commit: &CommitRecord{Phase: "backup_ready", BackupState: "ready", BackupBytes: 4096}},
		{id: "j_awaiting", status: "awaiting_playback", commit: &CommitRecord{Phase: "verified_installed", BackupState: "ready", BackupBytes: 4096}},
		{id: "j_needs", status: "needs_attention", commit: &CommitRecord{Phase: "cleanup_unknown", BackupState: "cleanup_unknown"}},
		{id: "j_refresh", status: "refresh_pending", commit: &CommitRecord{Phase: "verified_installed", BackupState: "ready"}},
	})
	if err := manager.store.AddEvent("j_failed", "admin", "preflight", "failed", 0, 0); err != nil {
		t.Fatal(err)
	}
	if err := manager.store.AddEvent("j_failed", "admin", "verify", "failed", 0, 0); err != nil {
		t.Fatal(err)
	}
	if err := manager.store.AddEvent("j_running", "admin", "verify", "started", 0, 0); err != nil {
		t.Fatal(err)
	}

	req := ClearRequest{RequestID: "clear-343-0001", Confirm: true}
	out, err := manager.ClearList(context.Background(), "admin", req)
	if err != nil {
		t.Fatalf("ClearList: %v", err)
	}
	if out["cleared_jobs"] != 5 || out["cleared_batches"] != 1 || out["cleared_events"] != 2 {
		t.Fatalf("unexpected clear summary: %v", out)
	}
	// Remaining: 3 active (running/queued/paused) + 6 backup-referenced
	// (success_retained, cleanup_failed, rolled_back, failed+ready, awaiting, needs)
	// + refresh_pending (also backup-referenced) => kept_backup=7.
	if out["kept_active"] != 3 || out["kept_backup"] != 7 || out["kept_other"] != 0 || out["remaining_jobs"] != 10 {
		t.Fatalf("unexpected kept summary: %v", out)
	}
	for _, id := range []string{"j_failed", "j_success", "j_cancelled", "j_skipped", "j_interrupted"} {
		jobMissing(t, manager, id)
	}
	for _, id := range []string{"j_running", "j_queued", "j_paused", "j_retained", "j_cleanup_failed", "j_rolled", "j_failed_backup", "j_awaiting", "j_needs", "j_refresh"} {
		jobKept(t, manager, id)
	}
	if commit, _ := manager.store.GetCommit("j_success"); commit != nil {
		t.Fatalf("cleaned commit of cleared job must be removed: %+v", commit)
	}
	if events, _ := manager.store.ListEvents("j_failed", 10); len(events) != 0 {
		t.Fatalf("events of cleared job must be removed: %+v", events)
	}
	if events, _ := manager.store.ListEvents("j_running", 10); len(events) != 1 {
		t.Fatalf("events of kept job must stay: %+v", events)
	}
	if _, err := manager.store.GetBatch("b_terminal"); err == nil || CodeOf(err) != CodeNotFound {
		t.Fatalf("empty cleared batch must be removed, err=%v", err)
	}
	for _, batchID := range []string{"b_active", "b_backup"} {
		if _, err := manager.store.GetBatch(batchID); err != nil {
			t.Fatalf("batch %s must stay: %v", batchID, err)
		}
	}
	if commit, err := manager.store.GetCommit("j_retained"); err != nil || commit == nil || commit.BackupState != "ready" || commit.BackupBytes != 4096 {
		t.Fatalf("backup ledger must survive: %+v %v", commit, err)
	}
	if got := fileDigest(t, media); got != mediaBefore {
		t.Fatalf("media file changed: %s != %s", got, mediaBefore)
	}
	if got := fileDigest(t, backupPath); got != backupBefore {
		t.Fatalf("original.bak changed: %s != %s", got, backupBefore)
	}

	// Idempotent replay returns the same stored summary and touches nothing.
	replay, err := manager.ClearList(context.Background(), "admin", req)
	if err != nil || num(t, replay["cleared_jobs"]) != 5 || num(t, replay["cleared_batches"]) != 1 {
		t.Fatalf("idempotent replay: %v %v", replay, err)
	}
	// A second distinct click only removes newly terminal unprotected rows (none).
	second, err := manager.ClearList(context.Background(), "admin", ClearRequest{RequestID: "clear-343-0002", Confirm: true})
	if err != nil {
		t.Fatalf("second clear: %v", err)
	}
	if second["cleared_jobs"] != 0 || second["cleared_batches"] != 0 || second["remaining_jobs"] != 10 {
		t.Fatalf("second clear must be a no-op: %v", second)
	}
	// Rejected shapes never mutate the list.
	if _, err := manager.ClearList(context.Background(), "admin", ClearRequest{RequestID: "clear-343-0003", Confirm: false}); CodeOf(err) != CodeInvalidRequest {
		t.Fatalf("missing confirm must be rejected, err=%v", err)
	}
	if _, err := manager.ClearList(context.Background(), "admin", ClearRequest{RequestID: "bad id", Confirm: true}); CodeOf(err) != CodeInvalidRequest {
		t.Fatalf("bad request id must be rejected, err=%v", err)
	}
	if _, err := manager.ClearList(context.Background(), "admin", ClearRequest{RequestID: "clear-343-0004", Confirm: true}); err != nil {
		t.Fatalf("third clear: %v", err)
	}

	// Restart: remaining rows and the retained backup ledger survive reopening.
	dataDir := filepath.Dir(manager.store.DBPath())
	manager.Close()
	reopened, err := OpenStore(dataDir)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	defer reopened.Close()
	counts, err := reopened.JobStatusCounts()
	if err != nil {
		t.Fatal(err)
	}
	if counts["failed"] != 1 || counts["running"] != 1 || counts["success_retained"] != 1 || counts["success"] != 0 {
		t.Fatalf("post-restart counts wrong: %v", counts)
	}
	if batches, err := reopened.ListBatches(50); err != nil || len(batches) != 2 {
		t.Fatalf("post-restart batches: %v %v", batches, err)
	}
	if commit, err := reopened.GetCommit("j_retained"); err != nil || commit == nil || commit.BackupState != "ready" {
		t.Fatalf("post-restart backup ledger: %+v %v", commit, err)
	}
	if got := fileDigest(t, backupPath); got != backupBefore {
		t.Fatalf("original.bak changed after restart: %s", got)
	}
}

func TestClearListConcurrentWithWorkerTransitions(t *testing.T) {
	manager, _, _ := newClearTestManager(t)
	var seeds []clearSeedJob
	for i := 0; i < 30; i++ {
		seeds = append(seeds, clearSeedJob{id: "j_old_" + twoDigits(i), status: "failed"})
	}
	seedClearBatch(t, manager, "b_old", seeds)
	seedClearBatch(t, manager, "b_live", []clearSeedJob{{id: "j_live_running", status: "running"}})

	// Concurrent: clearrers race each other and a creator inserting fresh active
	// jobs; no active row may disappear and each deleted row is counted once.
	var wg sync.WaitGroup
	var mu sync.Mutex
	totalCleared := 0
	errs := []error{}
	wg.Add(2)
	go func() {
		defer wg.Done()
		for round := 0; round < 2; round++ {
			out, err := manager.ClearList(context.Background(), "admin", ClearRequest{RequestID: "clear-conc-" + twoDigits(round), Confirm: true})
			mu.Lock()
			if err != nil {
				errs = append(errs, err)
			} else {
				totalCleared += out["cleared_jobs"].(int)
			}
			mu.Unlock()
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 4; i++ {
			id := "j_new_" + twoDigits(i)
			batch := &BatchRecord{ID: "b_new_" + twoDigits(i), ActorID: "admin", RequestID: "req-new-" + twoDigits(i), PayloadHash: "h", CreatedAt: clearTestNow, OrderMode: "selected", Schedule: "now"}
			job := &JobRecord{ID: id, BatchID: batch.ID, Ordinal: 0, FilmID: "film-" + id, SourceKey: "src-" + id,
				RelativeName: "DEMO-701/" + id + ".mp4", Status: "queued", Version: 1, CreatedAt: clearTestNow, UpdatedAt: clearTestNow}
			if err := manager.store.CreateBatchAndJobs(batch, []*JobRecord{job}); err != nil {
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
			}
		}
	}()
	wg.Wait()
	if len(errs) > 0 {
		t.Fatalf("concurrent clear/insert errors: %v", errs)
	}
	if totalCleared != 30 {
		t.Fatalf("each terminal row must be cleared exactly once, got %d", totalCleared)
	}
	for i := 0; i < 30; i++ {
		jobMissing(t, manager, "j_old_"+twoDigits(i))
	}
	jobKept(t, manager, "j_live_running")
	for i := 0; i < 4; i++ {
		jobKept(t, manager, "j_new_"+twoDigits(i))
	}
	if batches, err := manager.store.ListBatches(50); err != nil || len(batches) != 5 {
		t.Fatalf("new active batches must remain: %v %v", batches, err)
	}
}

func TestClearListBackupFileAndCommitNotFoundSafety(t *testing.T) {
	manager, _, _ := newClearTestManager(t)
	// A failed job whose commit is already gone (crash window) is clearable;
	// any commit with retained backup keeps its job, and ClearList never
	// touches unrelated events or requests.
	seedClearBatch(t, manager, "b_mixed", []clearSeedJob{
		{id: "j_failed_plain", status: "failed"},
		{id: "j_failed_with_ready", status: "failed", commit: &CommitRecord{Phase: "backup_ready", BackupState: "ready"}},
		{id: "j_failed_with_deleted", status: "failed", commit: &CommitRecord{Phase: "cleaned", BackupState: "deleted"}},
	})
	if err := manager.store.AddEvent("", "admin", "batch", "queued", 3, 3); err != nil {
		t.Fatal(err)
	}
	out, err := manager.ClearList(context.Background(), "admin", ClearRequest{RequestID: "clear-mixed-01", Confirm: true})
	if err != nil {
		t.Fatal(err)
	}
	if out["cleared_jobs"] != 2 || out["kept_backup"] != 1 {
		t.Fatalf("mixed clear summary: %v", out)
	}
	jobMissing(t, manager, "j_failed_plain")
	jobMissing(t, manager, "j_failed_with_deleted")
	jobKept(t, manager, "j_failed_with_ready")
	events, err := manager.store.ListEvents("", 10)
	if err != nil || len(events) != 2 || events[0].Stage != "batch" || events[1].Stage != "clear" {
		t.Fatalf("batch + clear audit events must stay: %+v %v", events, err)
	}
	// Cleared commit row was removed, kept job's commit remains.
	if commit, _ := manager.store.GetCommit("j_failed_with_deleted"); commit != nil {
		t.Fatalf("deleted-backup commit of cleared job should be gone: %+v", commit)
	}
	if commit, _ := manager.store.GetCommit("j_failed_with_ready"); commit == nil {
		t.Fatalf("kept job commit disappeared")
	}
	if _, err := manager.ClearList(context.Background(), "admin", ClearRequest{RequestID: "clear-mixed-02", Confirm: true}); err != nil {
		t.Fatal(err)
	}
	jobKept(t, manager, "j_failed_with_ready")
}

func twoDigits(i int) string {
	if i < 10 {
		return "0" + string(rune('0'+i))
	}
	return string(rune('0'+i/10)) + string(rune('0'+i%10))
}

func num(t *testing.T, value any) int {
	t.Helper()
	switch typed := value.(type) {
	case int:
		return typed
	case float64:
		return int(typed)
	case int64:
		return int(typed)
	}
	t.Fatalf("unexpected numeric value %T %v", value, value)
	return 0
}
