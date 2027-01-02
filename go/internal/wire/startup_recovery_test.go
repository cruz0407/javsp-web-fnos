package wire

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"javsp-go/internal/videorepair"
)

// 358: repair startup (tool check + recovery) must never delay /health, and
// the repair API must report the recovering state instead of panicking or
// accepting work while recovery is still running.
func TestRepairStartupDoesNotBlockHealth(t *testing.T) {
	t.Setenv("JAVSP_REPAIR_ENABLED", "")
	t.Setenv("JAVSP_REPAIR_ROOT", "")
	t.Setenv("JAVSP_REPAIR_TEST_SANDBOX", "1")
	mediaDir := t.TempDir()
	app := newTestApp(t)

	release := make(chan struct{})
	var calls atomic.Int64
	manager := videorepair.NewManager(videorepair.Deps{
		DataDir: t.TempDir(), Root: mediaDir, DeployGate: videorepair.DeployGateAuto,
		MediaDirs: []string{mediaDir},
		CheckTools: func(ctx context.Context) videorepair.ToolsStatus {
			calls.Add(1)
			select {
			case <-release:
			case <-ctx.Done():
				return videorepair.ToolsStatus{Available: false, ReasonCode: videorepair.CodeToolUnavailable, Reason: "cancelled"}
			}
			return videorepair.ToolsStatus{Available: true}
		},
	})
	start := time.Now()
	manager.Start(context.Background())
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Manager.Start blocked for %v", elapsed)
	}
	t.Cleanup(manager.Close)
	app.VideoRepair = manager
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	admin := login(t, server.URL)

	// A blocked initial tool check runs in the background: /health still answers.
	healthStart := time.Now()
	healthResp, err := http.Get(server.URL + "/health")
	if err != nil {
		t.Fatalf("GET /health: %v", err)
	}
	_ = healthResp.Body.Close()
	if healthResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /health = %d while repair recovery is blocked", healthResp.StatusCode)
	}
	if elapsed := time.Since(healthStart); elapsed > time.Second {
		t.Fatalf("/health blocked for %v while repair recovery was running", elapsed)
	}

	// API reads show the recovering state; a mutating request is rejected with
	// a retryable BUSY instead of racing recovery or panicking.
	resp, payload := admin.do(t, "GET", "/api/library/video-repairs", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET root during recovery = %d %s", resp.StatusCode, payload)
	}
	root := decodeRepairBody(t, payload)
	if root["available"] != false || root["reason_code"] != string(videorepair.CodeBusy) {
		t.Fatalf("root during recovery = %v", root)
	}
	queue, _ := root["queue"].(map[string]any)
	if queue == nil || queue["recovering"] != true || queue["wait_reason"] != "启动恢复进行中，完成前不领取新任务" {
		t.Fatalf("queue during recovery = %v", root["queue"])
	}
	resp, payload = repairDo(t, admin, "POST", "/api/library/video-repairs/preview",
		map[string]any{"film_ids": []string{"film-1"}}, repairSameOriginHeaders(server.URL))
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("preview during recovery = %d %s", resp.StatusCode, payload)
	}
	body := decodeRepairBody(t, payload)
	if body["code"] != string(videorepair.CodeBusy) || body["retryable"] != true {
		t.Fatalf("preview during recovery payload = %v", body)
	}
	if calls.Load() != 1 {
		t.Fatalf("background tool check calls = %d, want 1", calls.Load())
	}

	close(release)
	root = waitRepairRecovery(t, admin)
	if root["available"] != true {
		t.Fatalf("after recovery root must be available: %v", root)
	}
	if calls.Load() != 1 {
		t.Fatalf("tool check calls after recovery = %d, want 1", calls.Load())
	}
}
