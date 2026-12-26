package taskscan

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"javsp-go/internal/tasks"
)

func taskConfigEntries(t *testing.T, dataDir string) []os.DirEntry {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(dataDir, tasks.DirTaskConfig))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

func TestScanCancelDuringFilterDoesNotCommitOrEnqueueChildren(t *testing.T) {
	env := newTestEnv(t)
	movieDir, _ := makeMovieDir(t, env.root, "movies", "SYNTH-999")
	ctx := context.Background()
	rec := env.do(http.MethodPost, "/api/tasks", map[string]any{"input_directory": movieDir})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("submit = %d %s", rec.Code, rec.Body.String())
	}
	scanID := decodeJSONMap(t, rec)["tasks"].([]any)[0].(map[string]any)["id"].(string)
	scanTask := env.takePending()
	fired := false
	env.svc.deps.ReservedIDs = func() []string {
		if fired {
			return nil
		}
		fired = true
		ok, err := env.manager.Cancel(ctx, scanID)
		if !ok || err != nil {
			t.Fatalf("cancel ok=%v err=%v", ok, err)
		}
		if status := env.record(scanID).Status(); status != tasks.TaskCancelled {
			t.Fatalf("cancel status=%s", status)
		}
		return []string{scanID}
	}
	if err := env.manager.RunTask(ctx, scanTask); err != nil {
		t.Fatalf("runScan: %v", err)
	}
	if !fired {
		t.Fatal("cancel was not injected during filterActiveChildren")
	}
	if got := env.record(scanID).Status(); got != tasks.TaskCancelled {
		t.Fatalf("parent status=%s want cancelled", got)
	}
	if ids := env.taskIDs(); len(ids) != 1 {
		t.Fatalf("cancelled scan created children: %v", ids)
	}
	if env.manager.PendingCount() != 0 {
		t.Fatalf("cancelled scan enqueued children: pending=%d", env.manager.PendingCount())
	}
	if entries := taskConfigEntries(t, env.dataDir); len(entries) != 0 {
		t.Fatalf("prepared configs not discarded: %v", entries)
	}
}

func TestGapCancelDuringFilterDoesNotCommitOrEnqueueChildren(t *testing.T) {
	env := newTestEnv(t)
	env.seedPresets()
	movieDir, _ := makeMovieDir(t, env.root, "movies", "SYNTH-999")
	ctx := context.Background()
	plan, err := env.svc.createGapPlan(ctx, movieDir, "default", nil)
	if err != nil {
		t.Fatal(err)
	}
	planTask := env.takePending()
	fired := false
	env.svc.deps.ReservedIDs = func() []string {
		if fired {
			return nil
		}
		fired = true
		ok, err := env.manager.Cancel(ctx, plan.ID())
		if !ok || err != nil {
			t.Fatalf("cancel ok=%v err=%v", ok, err)
		}
		return []string{plan.ID()}
	}
	if err := env.manager.RunTask(ctx, planTask); err != nil {
		t.Fatalf("runGapPlan: %v", err)
	}
	if !fired {
		t.Fatal("cancel was not injected during filterActiveChildren")
	}
	if got := env.record(plan.ID()).Status(); got != tasks.TaskCancelled {
		t.Fatalf("plan status=%s want cancelled", got)
	}
	if ids := env.taskIDs(); len(ids) != 1 {
		t.Fatalf("cancelled gap created children: %v", ids)
	}
	if env.manager.PendingCount() != 0 {
		t.Fatalf("cancelled gap enqueued children: pending=%d", env.manager.PendingCount())
	}
	if entries := taskConfigEntries(t, env.dataDir); len(entries) != 0 {
		t.Fatalf("prepared configs not discarded: %v", entries)
	}
}

func TestScanCommitFailureRollsBackAndRecoversParent(t *testing.T) {
	env := newTestEnv(t)
	movieDir, _ := makeMovieDir(t, env.root, "movies", "SYNTH-999")
	ctx := context.Background()
	rec := env.do(http.MethodPost, "/api/tasks", map[string]any{"input_directory": movieDir})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("submit = %d %s", rec.Code, rec.Body.String())
	}
	scanID := decodeJSONMap(t, rec)["tasks"].([]any)[0].(map[string]any)["id"].(string)
	scanTask := env.takePending()
	if _, err := env.store.DB().Exec(`CREATE TRIGGER stop_child BEFORE INSERT ON tasks WHEN NEW.status='queued' BEGIN SELECT RAISE(ABORT,'stop_child'); END`); err != nil {
		t.Fatal(err)
	}
	if err := env.manager.RunTask(ctx, scanTask); err == nil {
		t.Fatal("commit failure must be reported")
	}
	record := env.record(scanID)
	if record.Status() != tasks.TaskRunning {
		t.Fatalf("parent after failed commit status=%s error=%q", record.Status(), record.String("error"))
	}
	if created := tasks.MapValue(record["scan"])["created_tasks"]; created != nil {
		if n, ok := tasks.ToInt(created); !ok || n != 0 {
			t.Fatalf("unexpected created_tasks=%v", created)
		}
	}
	if ids := env.taskIDs(); len(ids) != 1 {
		t.Fatalf("children persisted despite rollback: %v", ids)
	}
	recoverable, err := env.store.Recoverable(ctx)
	if err != nil || len(recoverable) != 1 || recoverable[0].ID() != scanID {
		t.Fatalf("recoverable=%v err=%v", recoverable, err)
	}
	if entries := taskConfigEntries(t, env.dataDir); len(entries) != 0 {
		t.Fatalf("prepared configs not discarded after failure: %v", entries)
	}
	if _, err := env.store.DB().Exec(`DROP TRIGGER stop_child`); err != nil {
		t.Fatal(err)
	}
	restarted, err := tasks.NewManager(tasks.ManagerConfig{
		Store: env.store, DataDir: env.dataDir, VendorDir: env.vendorDir,
		Workers: 1, DisableWorkerStart: true, PythonPath: "python",
	})
	if err != nil {
		t.Fatal(err)
	}
	changed, err := restarted.RecoverInterruptedTasks(ctx)
	if err != nil || changed != 1 {
		t.Fatalf("recover changed=%d err=%v", changed, err)
	}
	if restarted.PendingCount() != 1 {
		t.Fatalf("recovered scan not queued: pending=%d", restarted.PendingCount())
	}
	retry, _, ok := restarted.TakePending()
	if !ok || retry.ID() != scanID {
		t.Fatalf("recovered task=%v ok=%v", retry, ok)
	}
	if err := env.manager.RunTask(ctx, retry); err != nil {
		t.Fatalf("retry scan: %v", err)
	}
	record = env.record(scanID)
	if record.Status() != tasks.TaskSucceeded {
		t.Fatalf("retried scan status=%s error=%q", record.Status(), record.String("error"))
	}
	if ids := env.taskIDs(); len(ids) != 2 {
		t.Fatalf("retried scan children=%v", ids)
	}
	if env.manager.PendingCount() != 1 {
		t.Fatalf("retried scan pending=%d", env.manager.PendingCount())
	}
}

func TestGapCommitFailureRollsBackAndKeepsParentRecoverable(t *testing.T) {
	env := newTestEnv(t)
	env.seedPresets()
	movieDir, _ := makeMovieDir(t, env.root, "movies", "SYNTH-999")
	ctx := context.Background()
	plan, err := env.svc.createGapPlan(ctx, movieDir, "default", nil)
	if err != nil {
		t.Fatal(err)
	}
	planTask := env.takePending()
	if _, err := env.store.DB().Exec(`CREATE TRIGGER stop_child BEFORE INSERT ON tasks WHEN NEW.status='queued' BEGIN SELECT RAISE(ABORT,'stop_child'); END`); err != nil {
		t.Fatal(err)
	}
	if err := env.manager.RunTask(ctx, planTask); err == nil {
		t.Fatal("gap commit failure must be reported")
	}
	if got := env.record(plan.ID()).Status(); got != tasks.TaskRunning {
		t.Fatalf("gap parent after failed commit status=%s", got)
	}
	if ids := env.taskIDs(); len(ids) != 1 {
		t.Fatalf("gap children persisted despite rollback: %v", ids)
	}
	recoverable, err := env.store.Recoverable(ctx)
	if err != nil || len(recoverable) != 1 || recoverable[0].ID() != plan.ID() {
		t.Fatalf("recoverable=%v err=%v", recoverable, err)
	}
	if entries := taskConfigEntries(t, env.dataDir); len(entries) != 0 {
		t.Fatalf("prepared configs not discarded after gap failure: %v", entries)
	}
}
