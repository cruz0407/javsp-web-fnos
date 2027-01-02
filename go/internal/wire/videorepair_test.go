package wire

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"javsp-go/internal/videorepair"
)

func repairDo(t *testing.T, client *testClient, method, path string, body any, headers map[string]string) (*http.Response, []byte) {
	t.Helper()
	var reader io.Reader
	switch typed := body.(type) {
	case nil:
	case []byte:
		reader = bytes.NewReader(typed)
	case string:
		reader = strings.NewReader(typed)
	default:
		raw, err := json.Marshal(typed)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, client.base+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if headers != nil {
		for k, v := range headers {
			if k == "Content-Type" && v == "" {
				req.Header.Del("Content-Type")
				continue
			}
			req.Header.Set(k, v)
		}
	}
	if client.cookie != nil {
		req.AddCookie(client.cookie)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	payload, _ := io.ReadAll(resp.Body)
	return resp, payload
}

func repairSameOriginHeaders(base string) map[string]string {
	return map[string]string{"Origin": base}
}

func decodeRepairBody(t *testing.T, payload []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(payload, &out); err != nil {
		t.Fatalf("decode repair response: %v body=%s", err, payload)
	}
	return out
}

// waitRepairRecovery polls the repair root until the non-blocking Start (358)
// finishes its background tools check and startup recovery.
func waitRepairRecovery(t *testing.T, admin *testClient) map[string]any {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		resp, payload := admin.do(t, "GET", "/api/library/video-repairs", nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET root while waiting recovery = %d %s", resp.StatusCode, payload)
		}
		root := decodeRepairBody(t, payload)
		queue, _ := root["queue"].(map[string]any)
		if queue != nil && queue["recovering"] == false {
			return root
		}
		if time.Now().After(deadline) {
			t.Fatalf("repair startup recovery did not finish: %v", root)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestVideoRepairAPIPermissionsCSRFAndClosedDefault(t *testing.T) {
	// Explicit deployment kill switch: JAVSP_REPAIR_ENABLED=0 -> forced off.
	t.Setenv("JAVSP_REPAIR_ENABLED", "0")
	t.Setenv("JAVSP_REPAIR_ROOT", "")
	app := newTestApp(t)
	if _, err := app.Server.Users.UpsertUser("repair-operator", "op-pass", "operator"); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	admin := login(t, server.URL)
	operator := loginRole(t, server.URL, "repair-operator", "op-pass")
	anon := &testClient{t: t, base: server.URL}

	// Anonymous and operator are denied before any work.
	for _, c := range []*testClient{anon, operator} {
		resp, payload := c.do(t, "GET", "/api/library/video-repairs", nil)
		if c == anon && resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("anon GET = %d %s", resp.StatusCode, payload)
		}
		if c == operator && resp.StatusCode != http.StatusForbidden {
			t.Fatalf("operator GET = %d %s", resp.StatusCode, payload)
		}
	}

	// Invalid JSON distinguishes a passed origin check (400) from a denial
	// without mutating state or requiring media tools.
	for _, endpoint := range []string{"preview", "batches", "actions", "settings", "clear"} {
		for _, tc := range []struct {
			name    string
			client  *testClient
			headers map[string]string
			want    int
		}{
			{"anonymous", anon, nil, http.StatusUnauthorized},
			{"operator", operator, nil, http.StatusForbidden},
			{"missing", admin, nil, http.StatusBadRequest},
			{"null", admin, map[string]string{"Origin": "null"}, http.StatusBadRequest},
			{"same-site", admin, map[string]string{"Origin": server.URL, "Sec-Fetch-Site": "same-site"}, http.StatusBadRequest},
			{"foreign", admin, map[string]string{"Origin": "https://evil.example", "X-Forwarded-Host": "evil.example", "Sec-Fetch-Site": "same-site"}, http.StatusForbidden},
			{"cross-site", admin, map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
			{"null-cross-site", admin, map[string]string{"Origin": "null", "Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		} {
			t.Run(endpoint+"/"+tc.name, func(t *testing.T) {
				resp, payload := repairDo(t, tc.client, "POST", "/api/library/video-repairs/"+endpoint, "{", tc.headers)
				if resp.StatusCode != tc.want {
					t.Fatalf("status=%d want %d body=%s", resp.StatusCode, tc.want, payload)
				}
			})
		}
	}

	// Admin GET root under explicit kill switch: available=false,
	// DEPLOYMENT_DISABLED, read-only, no-store headers and still returns
	// policy/batches/jobs/deployment fields.
	resp, payload := admin.do(t, "GET", "/api/library/video-repairs", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin GET root = %d %s", resp.StatusCode, payload)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("GET root Cache-Control = %q", got)
	}
	root := decodeRepairBody(t, payload)
	if root["available"] != false || root["reason_code"] != "DEPLOYMENT_DISABLED" {
		t.Fatalf("kill-switch feature root = %v %v", root["available"], root["reason_code"])
	}
	if dep, _ := root["deployment"].(map[string]any); dep == nil || dep["gate"] != "disabled" {
		t.Fatalf("deployment status missing/wrong: %v", root["deployment"])
	}
	policy, _ := root["policy"].(map[string]any)
	if policy["enabled"] != false || policy["priority"] != "low" || policy["hardware_encode"] != "off" {
		t.Fatalf("default policy = %v", policy)
	}
	for _, key := range []string{"resources", "hardware", "queue", "batches", "jobs"} {
		if _, ok := root[key]; !ok {
			t.Fatalf("GET root missing %s", key)
		}
	}
	// POST preview under kill switch -> 409 DEPLOYMENT_DISABLED with Origin.
	resp, payload = repairDo(t, admin, "POST", "/api/library/video-repairs/preview",
		map[string]any{"film_ids": []string{"f"}, "order": "selected"}, repairSameOriginHeaders(server.URL))
	if resp.StatusCode != http.StatusConflict || !strings.Contains(string(payload), "DEPLOYMENT_DISABLED") {
		t.Fatalf("preview under kill switch = %d %s", resp.StatusCode, payload)
	}

	// CSRF / content contract: missing Origin, null, cross-site, wrong content
	// type, unknown fields, multiple JSON values, oversized body, fetch metadata.
	validBody := map[string]any{"film_ids": []string{"f"}, "order": "selected"}
	cases := []struct {
		name    string
		body    any
		headers map[string]string
		status  int
	}{
		{"blank-origin", validBody, map[string]string{"Origin": "  "}, http.StatusConflict},
		{"null-origin", validBody, map[string]string{"Origin": "null"}, http.StatusConflict},
		{"cross-origin", validBody, map[string]string{"Origin": "http://evil.example"}, http.StatusForbidden},
		{"fetch-cross-site", validBody, map[string]string{"Origin": server.URL, "Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"wrong-content-type", validBody, map[string]string{"Origin": server.URL, "Content-Type": "text/plain"}, http.StatusUnsupportedMediaType},
		{"missing-content-type", validBody, map[string]string{"Origin": server.URL, "Content-Type": ""}, http.StatusUnsupportedMediaType},
		{"unknown-field", map[string]any{"film_ids": []string{"f"}, "evil": 1}, map[string]string{"Origin": server.URL}, http.StatusBadRequest},
		{"multiple-json", `{"film_ids":["f"]}{"film_ids":["g"]}`, map[string]string{"Origin": server.URL}, http.StatusBadRequest},
		{"oversized", strings.Repeat(" ", 17<<10), map[string]string{"Origin": server.URL}, http.StatusRequestEntityTooLarge},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			resp, payload := repairDo(t, admin, "POST", "/api/library/video-repairs/preview", c.body, c.headers)
			if resp.StatusCode != c.status {
				t.Fatalf("%s: status=%d want %d body=%s", c.name, resp.StatusCode, c.status, payload)
			}
			if got := resp.Header.Get("Cache-Control"); got != "no-store" {
				t.Fatalf("%s: Cache-Control=%q", c.name, got)
			}
			var errBody map[string]any
			if err := json.Unmarshal(payload, &errBody); err != nil {
				t.Fatalf("%s: error body not JSON: %s", c.name, payload)
			}
			if _, ok := errBody["code"]; !ok {
				t.Fatalf("%s: error body missing code: %s", c.name, payload)
			}
		})
	}

	// Settings: admin can enable the feature in the DB while deployment env is
	// still closed; idempotent replay; version conflict; hardware encode closed.
	origin := repairSameOriginHeaders(server.URL)
	settingsReq := map[string]any{
		"request_id": "req-settings-0001", "version": policy["version"], "enabled": true,
		"auto_delete_verified_backup": true, "require_playback": false,
	}
	resp, payload = repairDo(t, admin, "POST", "/api/library/video-repairs/settings", settingsReq, origin)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("settings enable = %d %s", resp.StatusCode, payload)
	}
	// Replay with the same request id and payload returns the same result.
	resp, payload = repairDo(t, admin, "POST", "/api/library/video-repairs/settings", settingsReq, origin)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("settings replay = %d %s", resp.StatusCode, payload)
	}
	// Same request id, different payload -> 409.
	changed := map[string]any{
		"request_id": "req-settings-0001", "version": policy["version"], "enabled": false,
	}
	resp, payload = repairDo(t, admin, "POST", "/api/library/video-repairs/settings", changed, origin)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("settings idempotency conflict = %d %s", resp.StatusCode, payload)
	}
	// Stale version -> 409.
	resp, payload = repairDo(t, admin, "POST", "/api/library/video-repairs/settings", map[string]any{
		"request_id": "req-settings-0002", "version": policy["version"], "enabled": false,
	}, origin)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("stale policy version = %d %s", resp.StatusCode, payload)
	}
	// Hardware encode conversion stays closed pending independent acceptance.
	resp, payload = repairDo(t, admin, "POST", "/api/library/video-repairs/settings", map[string]any{
		"request_id": "req-settings-0003", "version": policy["version"].(float64) + 1,
		"hardware_encode": "vaapi_hevc", "confirm_hardware_encode": true,
	}, origin)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("hardware encode must be rejected: %d %s", resp.StatusCode, payload)
	}
	// Unknown job id -> 404.
	resp, payload = admin.do(t, "GET", "/api/library/video-repairs/job?id=j_missing", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown job = %d %s", resp.StatusCode, payload)
	}
	// Existing 319 read API still works (compat preserved).
	resp, payload = admin.do(t, "GET", "/api/library/video-compatibility", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("319 compatibility endpoint broken: %d %s", resp.StatusCode, payload)
	}
}

func TestVideoRepairAPIReportsRuntimeToolRecoveryAfterRecheck(t *testing.T) {
	t.Setenv("JAVSP_REPAIR_ENABLED", "")
	t.Setenv("JAVSP_REPAIR_ROOT", "")
	t.Setenv("JAVSP_REPAIR_TEST_SANDBOX", "1")
	mediaDir := t.TempDir()
	app := newTestApp(t)

	type repairToolsTestClock struct {
		mu  sync.Mutex
		now time.Time
	}
	clock := &repairToolsTestClock{now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	now := func() time.Time {
		clock.mu.Lock()
		defer clock.mu.Unlock()
		return clock.now
	}
	advance := func(d time.Duration) {
		clock.mu.Lock()
		clock.now = clock.now.Add(d)
		clock.mu.Unlock()
	}
	var calls atomic.Int64
	manager := videorepair.NewManager(videorepair.Deps{
		DataDir: t.TempDir(), Root: mediaDir, DeployGate: videorepair.DeployGateAuto,
		MediaDirs: []string{mediaDir}, Clock: now,
		CheckTools: func(ctx context.Context) videorepair.ToolsStatus {
			if calls.Add(1) == 1 {
				return videorepair.ToolsStatus{Available: false, ReasonCode: videorepair.CodeToolUnavailable,
					Reason: "修复工具检查超时：ffmpeg", ReasonKind: videorepair.ToolFailureTimeout, FailedTool: "ffmpeg"}
			}
			return videorepair.ToolsStatus{Available: true, Versions: videorepair.ToolVersions{
				FFmpeg: "ffmpeg version 8.0", FFprobe: "ffprobe version 8.0", Mkvmerge: "mkvmerge v104.0",
			}}
		},
	})
	manager.Start(context.Background())
	t.Cleanup(manager.Close)
	app.VideoRepair = manager
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	admin := login(t, server.URL)
	// 358: Start is non-blocking; wait for the background startup check/recovery.
	waitRepairRecovery(t, admin)

	resp, payload := admin.do(t, "GET", "/api/library/video-repairs", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET root = %d %s", resp.StatusCode, payload)
	}
	root := decodeRepairBody(t, payload)
	if root["available"] != false || root["reason_code"] != "TOOLS_UNAVAILABLE" ||
		root["reason_kind"] != "timeout" || root["failed_tool"] != "ffmpeg" {
		t.Fatalf("startup failure payload = %v", root)
	}
	if strings.Contains(string(payload), mediaDir) {
		t.Fatalf("repair API leaked media root path: %s", payload)
	}
	// Inside the failure backoff no extra probe is spawned.
	advance(2 * time.Second)
	resp, payload = admin.do(t, "GET", "/api/library/video-repairs", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET root inside backoff = %d %s", resp.StatusCode, payload)
	}
	if root = decodeRepairBody(t, payload); root["available"] != false || calls.Load() != 1 {
		t.Fatalf("inside backoff root=%v calls=%d", root["available"], calls.Load())
	}
	// Once backoff elapses, refreshing the center re-probes and shows recovery
	// without restarting the container.
	advance(time.Second)
	resp, payload = admin.do(t, "GET", "/api/library/video-repairs", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET root after recheck = %d %s", resp.StatusCode, payload)
	}
	root = decodeRepairBody(t, payload)
	if root["available"] != true || root["reason_code"] != "" || root["reason_kind"] != "" || root["failed_tool"] != "" {
		t.Fatalf("recovered payload = %v", root)
	}
	if calls.Load() != 2 {
		t.Fatalf("CheckTools calls = %d, want 2", calls.Load())
	}
}

func TestVideoRepairDefaultNoEnvUsesAdminPolicyAndAutoRoot(t *testing.T) {
	// 327: no JAVSP_REPAIR_ENABLED / JAVSP_REPAIR_ROOT in the deployment env.
	// The trusted media directory (JAVSP_FNOS_MEDIA_DIRS) is the auto root and
	// the admin UI policy controls the feature (default off, toggleable on).
	t.Setenv("JAVSP_REPAIR_ENABLED", "")
	t.Setenv("JAVSP_REPAIR_ROOT", "")
	t.Setenv("JAVSP_REPAIR_TEST_SANDBOX", "1")
	mediaDir := t.TempDir()
	t.Setenv("JAVSP_FNOS_MEDIA_DIRS", mediaDir)
	app := newTestApp(t)
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	admin := login(t, server.URL)
	waitRepairRecovery(t, admin)

	resp, payload := admin.do(t, "GET", "/api/library/video-repairs", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin GET root = %d %s", resp.StatusCode, payload)
	}
	root := decodeRepairBody(t, payload)
	if root["reason_code"] == "DEPLOYMENT_DISABLED" || root["reason_code"] == "DISABLED" {
		t.Fatalf("default env must not force DISABLED: %v", root)
	}
	if root["available"] != true {
		// Real tools may be absent on a dev host; the root/gate must still be
		// resolved so only a concrete tool/platform reason remains.
		if code := root["reason_code"]; code != "TOOLS_UNAVAILABLE" && code != "PLATFORM_UNSUPPORTED" {
			t.Fatalf("unexpected default availability = %v %s", code, root["reason"])
		}
	}
	dep, _ := root["deployment"].(map[string]any)
	if dep == nil || dep["gate"] != "auto" || dep["root_source"] != "media_dir" {
		t.Fatalf("deployment = %v", root["deployment"])
	}
	policy, _ := root["policy"].(map[string]any)
	if policy["enabled"] != false {
		t.Fatalf("policy must default off: %v", policy)
	}
	// Admin switches policy.enabled through the same UI settings endpoint.
	resp, payload = repairDo(t, admin, "POST", "/api/library/video-repairs/settings", map[string]any{
		"request_id": "req-settings-auto-1", "version": policy["version"], "enabled": true,
	}, repairSameOriginHeaders(server.URL))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("settings enable without env = %d %s", resp.StatusCode, payload)
	}
	settingsOut := decodeRepairBody(t, payload)
	if outPolicy, _ := settingsOut["policy"].(map[string]any); outPolicy["enabled"] != true {
		t.Fatalf("settings did not enable policy: %v", settingsOut)
	}
	// GET reflects the persisted enabled policy.
	resp, payload = admin.do(t, "GET", "/api/library/video-repairs", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin GET root after enable = %d %s", resp.StatusCode, payload)
	}
	after := decodeRepairBody(t, payload)
	if p, _ := after["policy"].(map[string]any); p["enabled"] != true {
		t.Fatalf("policy not persisted: %v", p)
	}
	// No repair root path is ever leaked.
	if strings.Contains(string(payload), mediaDir) {
		t.Fatalf("repair API leaked media root path: %s", payload)
	}
}

func newRepairIntegrationApp(t *testing.T, fixtureDir string) (*App, *httptest.Server, string, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "media")
	if err := os.MkdirAll(filepath.Join(root, "DEMO-701"), 0o755); err != nil {
		t.Fatal(err)
	}
	video := filepath.Join(root, "DEMO-701", "DEMO-701.mp4")
	if err := copyTestFile(filepath.Join(fixtureDir, "broken-high-2997.mp4"), video); err != nil {
		t.Fatal(err)
	}
	t.Setenv("JAVSP_REPAIR_TEST_SANDBOX", "1")
	// 327: no repair-specific env required; the trusted media dir is the auto
	// root and the admin UI policy enables the queue.
	t.Setenv("JAVSP_REPAIR_ENABLED", "")
	t.Setenv("JAVSP_REPAIR_ROOT", "")
	t.Setenv("JAVSP_FNOS_MEDIA_DIRS", root)
	dataDir := t.TempDir()
	app, err := New(Options{
		DataDir: dataDir, WebDir: t.TempDir(), VendorDir: t.TempDir(), NoVncDir: t.TempDir(),
		DisableScheduler: true, DisableManager: true,
	})
	if err != nil {
		t.Fatalf("wire.New: %v", err)
	}
	t.Cleanup(app.Close)
	if _, err := app.Tasks.CatalogDiscoveryMany(context.Background(), []map[string]any{{
		"id": "film-repair", "task_type": "scrape", "status": "succeeded",
		"title": "待修影片", "input_directory": video, "input_files": []any{video},
		"progress": map[string]any{"metadata": map[string]any{"title": "待修影片", "dvdid": "DEMO-701"}},
	}}); err != nil {
		t.Fatalf("seed catalog: %v", err)
	}
	if _, err := app.Server.Users.UpsertUser("repair-viewer", "viewer-pass", "operator"); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(app.Handler)
	return app, server, root, video
}

func copyTestFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o644)
}

func TestVideoRepairAPIIntegrationFlow(t *testing.T) {
	if os.Getenv("JAVSP_REPAIR_INTEGRATION") != "1" {
		t.Skip("set JAVSP_REPAIR_INTEGRATION=1 for the real-engine API flow")
	}
	fixtureDir := os.Getenv("JAVSP_REPAIR_FIXTURE_DIR")
	if fixtureDir == "" {
		t.Fatal("JAVSP_REPAIR_INTEGRATION=1 requires JAVSP_REPAIR_FIXTURE_DIR")
	}
	app, server, root, video := newRepairIntegrationApp(t, fixtureDir)
	defer server.Close()
	admin := login(t, server.URL)
	operator := loginRole(t, server.URL, "repair-viewer", "viewer-pass")
	origin := repairSameOriginHeaders(server.URL)

	// Wait for the initial compatibility scan to see the risky film.
	waitCompatScan(t, admin)

	resp, payload := admin.do(t, "GET", "/api/library/video-repairs", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("root = %d %s", resp.StatusCode, payload)
	}
	rootBody := decodeRepairBody(t, payload)
	if rootBody["available"] != true {
		t.Fatalf("repair engine should be available: %v", rootBody)
	}
	policy := rootBody["policy"].(map[string]any)
	if policy["enabled"] != false {
		t.Fatalf("policy must default disabled: %v", policy)
	}
	// Enabling the admin queue toggle.
	resp, payload = repairDo(t, admin, "POST", "/api/library/video-repairs/settings", map[string]any{
		"request_id": "req-settings-enable-1", "version": policy["version"], "enabled": true,
	}, origin)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("enable settings = %d %s", resp.StatusCode, payload)
	}
	settingsOut := decodeRepairBody(t, payload)
	policyVersion := settingsOut["policy"].(map[string]any)["version"].(float64)

	// Operator denied on every repair endpoint.
	for _, ep := range []struct{ method, path string }{
		{"GET", "/api/library/video-repairs"},
		{"POST", "/api/library/video-repairs/preview"},
		{"POST", "/api/library/video-repairs/batches"},
		{"POST", "/api/library/video-repairs/settings"},
	} {
		resp, payload := repairDo(t, operator, ep.method, ep.path, map[string]any{}, origin)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("operator %s %s = %d %s", ep.method, ep.path, resp.StatusCode, payload)
		}
	}
	// Operator still cannot read the repair API even via job detail.
	resp, payload = operator.do(t, "GET", "/api/library/video-repairs/job?id=j_x", nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("operator job detail = %d %s", resp.StatusCode, payload)
	}

	// Preview: repairable item with rate/size, no paths in the response.
	resp, payload = repairDo(t, admin, "POST", "/api/library/video-repairs/preview",
		map[string]any{"film_ids": []string{"film-repair"}, "order": "selected"}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("preview = %d %s", resp.StatusCode, payload)
	}
	if strings.Contains(string(payload), root) || strings.Contains(string(payload), "DEMO-701.mp4") {
		t.Fatalf("preview leaked a path: %s", payload)
	}
	preview := decodeRepairBody(t, payload)
	items := preview["items"].([]any)
	item := items[0].(map[string]any)
	if item["eligible"] != true || item["rate"] != "2997/100" {
		t.Fatalf("preview item = %v", item)
	}
	if preview["auto_delete_verified_backup"] != true || preview["require_playback"] != false {
		t.Fatalf("preview policy flags = %v", preview)
	}
	previewID := preview["preview_id"].(string)

	// Batch creation requires confirmations and matching confirm_auto_delete.
	baseBatch := map[string]any{
		"request_id": "req-batch-0001", "preview_id": previewID, "film_ids": []string{"film-repair"},
		"order": "selected", "schedule": "now", "confirm_backup": true, "confirm_stopped": true,
		"confirm_auto_delete": true, "policy_version": policyVersion,
	}
	missingConfirm := map[string]any{}
	for k, v := range baseBatch {
		missingConfirm[k] = v
	}
	missingConfirm["confirm_stopped"] = false
	resp, payload = repairDo(t, admin, "POST", "/api/library/video-repairs/batches", missingConfirm, origin)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("batch without confirm_stopped = %d %s", resp.StatusCode, payload)
	}
	wrongAuto := map[string]any{}
	for k, v := range baseBatch {
		wrongAuto[k] = v
	}
	wrongAuto["confirm_auto_delete"] = false
	resp, payload = repairDo(t, admin, "POST", "/api/library/video-repairs/batches", wrongAuto, origin)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("batch with mismatched confirm_auto_delete = %d %s", resp.StatusCode, payload)
	}
	resp, payload = repairDo(t, admin, "POST", "/api/library/video-repairs/batches", baseBatch, origin)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("batch create = %d %s", resp.StatusCode, payload)
	}
	batch := decodeRepairBody(t, payload)
	batchID := batch["batch_id"].(string)
	jobID := batch["jobs"].([]any)[0].(map[string]any)["id"].(string)
	// Idempotent replay returns the same batch/job.
	resp, payload = repairDo(t, admin, "POST", "/api/library/video-repairs/batches", baseBatch, origin)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("batch replay = %d %s", resp.StatusCode, payload)
	}
	replay := decodeRepairBody(t, payload)
	if replay["batch_id"] != batchID {
		t.Fatalf("idempotent replay created another batch: %v", replay)
	}

	// 357: quick verification plus the admin auto-delete policy runs the
	// existing intent+unlink cleanup once refresh succeeds.
	deadline := time.Now().Add(60 * time.Second)
	var jobDetail map[string]any
	for time.Now().Before(deadline) {
		resp, payload = admin.do(t, "GET", "/api/library/video-repairs/job?id="+jobID, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("job detail = %d %s", resp.StatusCode, payload)
		}
		if strings.Contains(string(payload), root) || strings.Contains(string(payload), "DEMO-701.mp4") {
			t.Fatalf("job detail leaked a path: %s", payload)
		}
		jobDetail = decodeRepairBody(t, payload)
		job := jobDetail["job"].(map[string]any)
		status := job["status"].(string)
		if status == "success" {
			break
		}
		for _, terminal := range []string{"failed", "skipped", "cancelled", "needs_attention", "cleanup_failed", "cleanup_unknown", "rolled_back", "success_retained"} {
			if status == terminal {
				t.Fatalf("job reached %s: %s", status, payload)
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	job := jobDetail["job"].(map[string]any)
	if job["status"] != "success" {
		t.Fatalf("job did not succeed: %v", job)
	}
	backup := jobDetail["backup"].(map[string]any)
	if backup["state"] != "deleted" {
		t.Fatalf("policy auto delete should clean the backup after quick verification: %v", backup)
	}
	checks := jobDetail["checks"].(map[string]any)
	if checks["passed"] != true || checks["quick"] != true || checks["decode_backend"] != nil {
		t.Fatalf("checks incomplete: %v", checks)
	}
	// GET root lists the batch and job; policy/hardware/resources present.
	resp, payload = admin.do(t, "GET", "/api/library/video-repairs?batch_id="+batchID, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("root after batch = %d %s", resp.StatusCode, payload)
	}
	listing := decodeRepairBody(t, payload)
	if len(listing["jobs"].([]any)) != 1 {
		t.Fatalf("batch jobs = %v", listing["jobs"])
	}
	hw, ok := listing["hardware"].(map[string]any)
	if !ok || hw["decode"] == nil {
		t.Fatalf("hardware capability missing: %v", listing["hardware"])
	}

	// Compatibility cache/list reflects the repaired file (risky count 0) and
	// the original file has valid ctts now.
	compat := waitCompatScan(t, admin)
	if compat.Summary.Risky != 0 {
		t.Fatalf("compatibility cache not updated after repair: %+v", compat.Summary)
	}
	if app.VideoRepair == nil {
		t.Fatal("manager missing")
	}
	newBytes, _ := os.ReadFile(video)
	if len(newBytes) == 0 {
		t.Fatal("repaired target empty")
	}
	// Old 319 API still returns 200 and operator still has no path.
	resp, payload = admin.do(t, "GET", "/api/library/video-compatibility", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("compat read = %d %s", resp.StatusCode, payload)
	}
	_ = videorepair.CurrentCheckVersion
}
