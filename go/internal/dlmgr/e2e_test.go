package dlmgr

import (
	"context"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"javsp-go/internal/tasks"
	"javsp-go/internal/taskscan"
)

// TestCrossServiceE2E runs JavSP's download manager against a real Guangyapan
// integration HTTP server (started by tests/e2e_dlmgr_guangyapan.py) and the
// real taskscan/TaskStore scan creation (tasks.db), not a mock callback.
func TestCrossServiceE2E(t *testing.T) {
	serviceURL := strings.TrimSpace(os.Getenv("DLMGR_E2E_URL"))
	if serviceURL == "" {
		t.Skip("set DLMGR_E2E_URL to run the cross-service E2E")
	}
	token := os.Getenv("DLMGR_E2E_TOKEN")
	localRoot := os.Getenv("DLMGR_E2E_LOCAL_ROOT")
	serviceRoot := os.Getenv("DLMGR_E2E_SERVICE_ROOT")
	magnet := os.Getenv("DLMGR_E2E_MAGNET")
	expectedFiles, _ := strconv.Atoi(os.Getenv("DLMGR_E2E_EXPECT_FILES"))
	if expectedFiles == 0 {
		expectedFiles = 1
	}
	scanOut := os.Getenv("DLMGR_E2E_SCAN_OUT")
	dataDir := t.TempDir()
	store, err := tasks.OpenTaskStore(dataDir)
	if err != nil {
		t.Fatalf("open task store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	scanner := taskscan.New(taskscan.Deps{DataDir: dataDir, Tasks: store})
	svc := New(Deps{
		DataDir:    dataDir,
		LookupScan: scanner.LookupExternalScan,
		SubmitScan: scanner.SubmitExternalScan,
	})
	enabled := true
	preset := "default"
	stability := 0
	interval := 2
	target := serviceRoot + "/magnet"
	_, httpErr := svc.UpdateSettings(SettingsUpdate{
		Enabled:             &enabled,
		ServiceURL:          &serviceURL,
		Token:               &token,
		RootMap:             &[]PathMapping{{ServicePath: serviceRoot, LocalPath: localRoot}},
		ServiceTargetDir:    &target,
		AutoScrape:          &enabled,
		PresetID:            &preset,
		StabilitySeconds:    &stability,
		PollIntervalSeconds: &interval,
	})
	if httpErr != nil {
		t.Fatalf("UpdateSettings: %v", httpErr.Detail)
	}
	job, deduplicated, createErr := svc.CreateJob(context.Background(), CreateRequest{Magnet: magnet})
	if createErr != nil {
		t.Fatalf("CreateJob: %v", createErr.Detail)
	}
	if deduplicated {
		t.Fatal("first submission must not be deduplicated")
	}
	again, dedupAgain, againErr := svc.CreateJob(context.Background(), CreateRequest{Magnet: magnet})
	if againErr != nil {
		t.Fatalf("duplicate CreateJob: %v", againErr.Detail)
	}
	if !dedupAgain || again.ID != job.ID {
		t.Fatalf("duplicate submission not deduplicated: %+v vs %+v", again, job)
	}

	ctx := context.Background()
	deadline := time.Now().Add(25 * time.Second)
	var current PublicJob
	for {
		svc.PollOnce(ctx)
		current, _ = svc.GetJob(job.ID)
		if current.Status == statusLocalDone && current.Scrape.Status == scrapeSubmitted {
			break
		}
		if current.Status == statusFailed {
			t.Fatalf("job failed: %s (poll_error=%s)", current.Error, current.PollError)
		}
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for local_done+scrape: status=%s scrape=%s poll_error=%s", current.Status, current.Scrape.Status, current.PollError)
		}
		time.Sleep(150 * time.Millisecond)
	}
	// Extra polls and manual reconcile must not create another persisted task.
	svc.PollOnce(ctx)
	svc.PollOnce(ctx)
	if _, err := svc.ScrapeJob(ctx, job.ID); err != nil {
		t.Fatalf("manual reconcile: %v", err.Detail)
	}
	persisted, err := store.FindByExternalRef(ctx, job.ID)
	if err != nil {
		t.Fatalf("find persisted scans: %v", err)
	}
	if len(persisted) != 1 {
		t.Fatalf("expected exactly 1 persisted scan task, got %d", len(persisted))
	}
	scanTask := persisted[0]
	if scanTask.ID() != current.Scrape.TaskID {
		t.Fatalf("scrape task id %s != persisted %s", current.Scrape.TaskID, scanTask.ID())
	}
	if len(current.Files) != expectedFiles {
		t.Fatalf("expected %d files, got %d", expectedFiles, len(current.Files))
	}
	scanFiles := tasks.ToStrings(scanTask["input_files"])
	if len(scanFiles) != expectedFiles {
		t.Fatalf("persisted scan files mismatch: %v", scanFiles)
	}
	for _, file := range current.Files {
		if file.State != "verified" || file.LocalPath == "" {
			t.Fatalf("file not verified: %+v", file)
		}
		if info, statErr := os.Stat(file.LocalPath); statErr != nil || info.Size() == 0 {
			t.Fatalf("verified local file missing: %s (%v)", file.LocalPath, statErr)
		}
	}
	if scanOut != "" {
		payload, _ := json.Marshal(map[string]any{"files": scanFiles, "preset": scanTask.String("preset_id"), "task_id": scanTask.ID()})
		if writeErr := os.WriteFile(scanOut, append(payload, '\n'), 0o644); writeErr != nil {
			t.Fatalf("write scan log: %v", writeErr)
		}
	}
	if current.Scrape.Reused {
		t.Fatalf("first reconciliation should have created the task, got reused: %+v", current.Scrape)
	}
}
