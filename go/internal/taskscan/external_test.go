package taskscan

import (
	"context"
	"sync"
	"testing"

	"javsp-go/internal/tasks"
)

func TestExternalScanLookupSubmitReuseAndPersistence(t *testing.T) {
	env := newTestEnv(t)
	svc := env.svc
	ctx := context.Background()
	files := []string{"/media/drop/job-1/ABC-123.mp4", "/media/drop/job-1/ABC-124.mp4"}

	missing, err := svc.LookupExternalScan(ctx, "job-1", files)
	if err != nil {
		t.Fatal(err)
	}
	if missing.Outcome != ExternalScanMissing {
		t.Fatalf("expected missing, got %+v", missing)
	}
	if count, _ := countExternalTasks(env, "job-1"); count != 0 {
		t.Fatalf("lookup must not create tasks, got %d", count)
	}

	created, err := svc.SubmitExternalScan(ctx, "job-1", files, "default")
	if err != nil {
		t.Fatal(err)
	}
	if created.Outcome != ExternalScanCreated || created.TaskID == "" {
		t.Fatalf("unexpected created result: %+v", created)
	}
	found, err := env.store.FindByExternalRef(ctx, "job-1")
	if err != nil || len(found) != 1 {
		t.Fatalf("persisted tasks = %d err=%v", len(found), err)
	}
	record := found[0]
	if record.ID() != created.TaskID || record.String("task_type") != "scan" {
		t.Fatalf("unexpected persisted task: %+v", record)
	}
	if got := tasks.ToStrings(record["input_files"]); len(got) != 2 {
		t.Fatalf("persisted input_files = %v", got)
	}
	if !tasks.ToBool(record["skip_scraped"]) {
		t.Fatalf("external scan must persist skip_scraped=true")
	}
	if record.String("external_ref") != "job-1" {
		t.Fatalf("external_ref not persisted: %q", record.String("external_ref"))
	}

	// Same ref + same files in a different order reuses the persisted task.
	reused, err := svc.SubmitExternalScan(ctx, "job-1", []string{files[1], files[0]}, "default")
	if err != nil {
		t.Fatal(err)
	}
	if reused.Outcome != ExternalScanReused || reused.TaskID != created.TaskID {
		t.Fatalf("expected reuse of %s, got %+v", created.TaskID, reused)
	}
	if count, _ := countExternalTasks(env, "job-1"); count != 1 {
		t.Fatalf("expected 1 task after duplicate submit, got %d", count)
	}

	// Lookup never depends on active status: simulate a completed task.
	record["status"] = tasks.TaskSucceeded
	if err := env.store.Upsert(ctx, record); err != nil {
		t.Fatal(err)
	}
	doneLookup, err := svc.LookupExternalScan(ctx, "job-1", files)
	if err != nil {
		t.Fatal(err)
	}
	if doneLookup.Outcome != ExternalScanReused || doneLookup.TaskStatus != tasks.TaskSucceeded {
		t.Fatalf("completed task must still reconcile: %+v", doneLookup)
	}

	// Different file set -> conflict, never duplicate.
	conflict, err := svc.SubmitExternalScan(ctx, "job-1", files[:1], "default")
	if err != nil {
		t.Fatal(err)
	}
	if conflict.Outcome != ExternalScanConflict || conflict.TaskID != created.TaskID {
		t.Fatalf("expected conflict on subset, got %+v", conflict)
	}
	if count, _ := countExternalTasks(env, "job-1"); count != 1 {
		t.Fatalf("conflict must not create a task, got %d", count)
	}
}

func TestExternalScanConflictRecoveryAfterManualDelete(t *testing.T) {
	env := newTestEnv(t)
	svc := env.svc
	ctx := context.Background()
	full := []string{"/media/drop/job-2/A.mp4", "/media/drop/job-2/B.mp4"}
	// Simulate a partially accepted multi-file scan: only one file persisted.
	partial, err := svc.SubmitExternalScan(ctx, "job-2", full[:1], "default")
	if err != nil || partial.Outcome != ExternalScanCreated {
		t.Fatalf("seed partial: %+v err=%v", partial, err)
	}
	lookup, err := svc.LookupExternalScan(ctx, "job-2", full)
	if err != nil {
		t.Fatal(err)
	}
	if lookup.Outcome != ExternalScanConflict || lookup.TaskID != partial.TaskID || len(lookup.ExistingFiles) != 1 {
		t.Fatalf("expected conflict against partial task, got %+v", lookup)
	}
	submit, err := svc.SubmitExternalScan(ctx, "job-2", full, "default")
	if err != nil {
		t.Fatal(err)
	}
	if submit.Outcome != ExternalScanConflict {
		t.Fatalf("submit must not blindly duplicate partial task: %+v", submit)
	}
	if count, _ := countExternalTasks(env, "job-2"); count != 1 {
		t.Fatalf("expected still 1 task, got %d", count)
	}
	// Safe recovery after the conflicting task is removed.
	deleted, err := env.store.Delete(ctx, partial.TaskID)
	if err != nil || !deleted {
		t.Fatalf("delete conflicting task: %v err=%v", deleted, err)
	}
	recovered, err := svc.SubmitExternalScan(ctx, "job-2", full, "default")
	if err != nil {
		t.Fatal(err)
	}
	if recovered.Outcome != ExternalScanCreated || recovered.TaskID == partial.TaskID {
		t.Fatalf("expected new task after confirmed absence, got %+v", recovered)
	}
	if count, _ := countExternalTasks(env, "job-2"); count != 1 {
		t.Fatalf("expected 1 task after recovery, got %d", count)
	}
	found, _ := env.store.FindByExternalRef(ctx, "job-2")
	if len(found) != 1 || len(tasks.ToStrings(found[0]["input_files"])) != 2 {
		t.Fatalf("recovered task must contain the full file list: %+v", found)
	}
}

func TestExternalScanConcurrentSubmitAndUniqueIndex(t *testing.T) {
	env := newTestEnv(t)
	svc := env.svc
	ctx := context.Background()
	files := []string{"/media/drop/job-3/A.mp4"}
	type submitOutcome struct {
		result ExternalScanResult
		err    error
	}
	outcomes := make(chan submitOutcome, 4)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			result, err := svc.SubmitExternalScan(ctx, "job-3", files, "default")
			outcomes <- submitOutcome{result: result, err: err}
		}()
	}
	wg.Wait()
	close(outcomes)
	created := 0
	results := make([]ExternalScanResult, 0, 4)
	for outcome := range outcomes {
		if outcome.err != nil {
			t.Fatalf("submit error: %v", outcome.err)
		}
		results = append(results, outcome.result)
		if outcome.result.Outcome == ExternalScanCreated {
			created++
		}
	}
	if created != 1 {
		t.Fatalf("expected exactly one created task, got %d: %+v", created, results)
	}
	if count, _ := countExternalTasks(env, "job-3"); count != 1 {
		t.Fatalf("expected 1 persisted task, got %d", count)
	}

	// The partial unique index also blocks a second ref insert from another
	// process (simulated with a direct store write).
	first := tasks.Task{
		"id": "race-1", "task_type": "scan", "status": tasks.TaskQueued,
		"created_at": tasks.NowISO(), "external_ref": "job-race",
		"input_files": []any{"/media/drop/job-race/A.mp4"},
	}
	second := tasks.Task{
		"id": "race-2", "task_type": "scan", "status": tasks.TaskQueued,
		"created_at": tasks.NowISO(), "external_ref": "job-race",
		"input_files": []any{"/media/drop/job-race/A.mp4"},
	}
	if err := env.store.Upsert(ctx, first); err != nil {
		t.Fatalf("first insert: %v", err)
	}
	if err := env.store.Upsert(ctx, second); err == nil {
		t.Fatal("unique external_ref index must reject a second task from another process")
	}
}

func countExternalTasks(env *testEnv, ref string) (int, error) {
	found, err := env.store.FindByExternalRef(context.Background(), ref)
	return len(found), err
}

func TestExternalRefIndexUpgradePreservesOldTasks(t *testing.T) {
	env := newTestEnv(t)
	svc := env.svc
	ctx := context.Background()
	files := []string{"/media/drop/job-old/A.mp4"}
	created, err := svc.SubmitExternalScan(ctx, "job-old", files, "default")
	if err != nil || created.Outcome != ExternalScanCreated {
		t.Fatalf("seed: %+v err=%v", created, err)
	}
	// Simulate a database created by an older build: no external_ref index.
	if _, err := env.store.DB().ExecContext(ctx, `DROP INDEX IF EXISTS tasks_external_ref`); err != nil {
		t.Fatalf("drop index: %v", err)
	}
	if _, err := env.store.DB().ExecContext(ctx,
		`INSERT INTO tasks(id, created_at, payload, summary, status, group_key) VALUES(?,?,?,?,?,?)`,
		"legacy-task", tasks.NowISO(), `{"id":"legacy-task","task_type":"scan","status":"queued","input_files":["/media/legacy.mp4"]}`,
		`{"task_type":"scan"}`, tasks.TaskQueued, "input:/media/legacy.mp4"); err != nil {
		t.Fatalf("seed legacy task: %v", err)
	}
	_ = env.store.Close()

	reopened, err := tasks.OpenTaskStore(env.dataDir)
	if err != nil {
		t.Fatalf("reopen old db: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	var indexName string
	if err := reopened.DB().QueryRowContext(ctx,
		`SELECT name FROM sqlite_master WHERE type='index' AND name='tasks_external_ref'`).Scan(&indexName); err != nil {
		t.Fatalf("external_ref index not recreated on old db upgrade: %v", err)
	}
	if _, err := reopened.Record(ctx, "legacy-task", false); err != nil {
		t.Fatalf("legacy task unreadable after upgrade: %v", err)
	}
	found, err := reopened.FindByExternalRef(ctx, "job-old")
	if err != nil || len(found) != 1 || found[0].ID() != created.TaskID {
		t.Fatalf("old external_ref task lost after upgrade: found=%v err=%v", found, err)
	}
	// The recreated unique index still rejects duplicate refs.
	duplicate := tasks.Task{
		"id": "dup-ref", "task_type": "scan", "status": tasks.TaskQueued,
		"created_at": tasks.NowISO(), "external_ref": "job-old",
		"input_files": []any{"/media/drop/job-old/A.mp4"},
	}
	if err := reopened.Upsert(ctx, duplicate); err == nil {
		t.Fatal("unique external_ref index missing after upgrade")
	}
}
