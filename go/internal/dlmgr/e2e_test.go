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

// TestCrossServiceE2E runs JavSP's download manager against an isolated fake
// Guangyapan pairing + integration HTTP server (started by
// tests/e2e_dlmgr_guangyapan.py) and the real taskscan/TaskStore scan creation
// (tasks.db), not a mock callback. No real Guangyapan/cloud/NAS is involved.
func TestCrossServiceE2E(t *testing.T) {
	serviceURL := strings.TrimSpace(os.Getenv("DLMGR_E2E_URL"))
	if serviceURL == "" {
		t.Skip("set DLMGR_E2E_URL to run the cross-service E2E")
	}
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
		LinkedDirResolver: func() (LinkedDir, error) {
			return LinkedDir{LocalPath: localRoot, ServicePath: serviceRoot}, nil
		},
		Getenv: func(string) string { return "" },
	})

	ctx := context.Background()
	started, httpErr := svc.StartPair(ctx, serviceURL)
	if httpErr != nil {
		t.Fatalf("StartPair: %v", httpErr.Detail)
	}
	if started.Status != "pending" || started.LinkedDir == nil || started.LinkedDir.ServicePath != cleanServicePath(serviceRoot) {
		t.Fatalf("unexpected pair start: %+v", started)
	}
	deadline := time.Now().Add(10 * time.Second)
	var connected PairSnapshot
	for {
		snapshot, pollErr := svc.PollPair(ctx)
		if pollErr != nil {
			t.Fatalf("PollPair: %v", pollErr.Detail)
		}
		if snapshot.Connected {
			connected = snapshot
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for fake Guangyapan approval: %+v", snapshot)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if connected.ClientID == "" || connected.LinkedDir == nil || connected.LinkedDir.ServicePath != cleanServicePath(serviceRoot) {
		t.Fatalf("unexpected connected snapshot: %+v", connected)
	}
	// Public settings never expose the pairing credential.
	settingsRaw, _ := json.Marshal(svc.Settings())
	if strings.Contains(string(settingsRaw), "E2E-CREDENTIAL") {
		t.Fatalf("credential leaked in settings: %s", settingsRaw)
	}

	enabled := true
	preset := "default"
	stability := 0
	interval := 2
	_, httpErr = svc.UpdateSettings(SettingsUpdate{
		Enabled:             &enabled,
		AutoScrape:          &enabled,
		PresetID:            &preset,
		StabilitySeconds:    &stability,
		PollIntervalSeconds: &interval,
	})
	if httpErr != nil {
		t.Fatalf("UpdateSettings: %v", httpErr.Detail)
	}
	job, deduplicated, createErr := svc.CreateJob(ctx, CreateRequest{Magnet: magnet})
	if createErr != nil {
		t.Fatalf("CreateJob: %v", createErr.Detail)
	}
	if deduplicated {
		t.Fatal("first submission must not be deduplicated")
	}
	if job.TargetDir != cleanServicePath(serviceRoot) {
		t.Fatalf("job target_dir = %q, want approved linked dir %q", job.TargetDir, cleanServicePath(serviceRoot))
	}
	again, dedupAgain, againErr := svc.CreateJob(ctx, CreateRequest{Magnet: magnet})
	if againErr != nil {
		t.Fatalf("duplicate CreateJob: %v", againErr.Detail)
	}
	if !dedupAgain || again.ID != job.ID {
		t.Fatalf("duplicate submission not deduplicated: %+v vs %+v", again, job)
	}

	deadline = time.Now().Add(25 * time.Second)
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

	// Disconnect revokes the client on the fake service and clears local creds.
	disconnected, httpErr := svc.Disconnect(ctx)
	if httpErr != nil {
		t.Fatalf("Disconnect: %v", httpErr.Detail)
	}
	if disconnected.Status != "disconnected" || disconnected.Connected {
		t.Fatalf("unexpected disconnect snapshot: %+v", disconnected)
	}
}
