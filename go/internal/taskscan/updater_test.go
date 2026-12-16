package taskscan

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"javsp-go/internal/httpsrv"
	"javsp-go/internal/tasks"
)

func newOrderedAlias(target, commit string) *httpsrv.OrderedMap {
	return httpsrv.NewOrderedMap().Set("target", target).Set("commit", commit)
}

const (
	testDigest     = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	testConfigID   = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
	testCommit     = "abcdefabcdefabcdefabcdefabcdefabcdefabcd"
	testTreeSHA    = "tree-sha-1"
	testDockerfile = "FROM scratch\n"
	testReqTxt     = "requests==2.32.0\n"
)

// fakeUpstream implements the Docker registry + GitHub API endpoints the
// updater talks to, recording every call.
type fakeUpstream struct {
	mu       sync.Mutex
	server   *httptest.Server
	manifest map[string]any // single manifest body per tag
	list     map[string]any // manifest list body per tag (nil = single)
	env      map[string]string
	digest   string
	blobs    map[string]any
	fail     int // force HTTP status when non-zero
	requests []string
	zipData  []byte
	tree     []map[string]any
	commit   string
}

func newFakeUpstream(t *testing.T) *fakeUpstream {
	t.Helper()
	f := &fakeUpstream{
		manifest: map[string]any{},
		list:     map[string]any{},
		env:      map[string]string{},
		digest:   testDigest,
		blobs:    map[string]any{},
		commit:   testCommit,
	}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.requests = append(f.requests, r.URL.Path)
		status := f.fail
		f.mu.Unlock()
		if status != 0 {
			w.WriteHeader(status)
			return
		}
		path := r.URL.Path
		switch {
		case path == "/token":
			writeJSONTest(w, map[string]any{"token": "test-token"})
		case strings.HasPrefix(path, "/v2/apecme/javsp-web/manifests/"):
			tag := strings.TrimPrefix(path, "/v2/apecme/javsp-web/manifests/")
			f.mu.Lock()
			listBody, isList := f.list[tag]
			manifestBody := f.manifest[tag]
			digest := f.digest
			configID := testConfigID
			if body, ok := f.manifest[tag]; ok {
				if m, isMap := body.(map[string]any); isMap {
					if config, ok := m["config"].(map[string]any); ok {
						if id, ok := config["digest"].(string); ok {
							configID = id
						}
					}
				}
			}
			f.mu.Unlock()
			if isList {
				w.Header().Set("Docker-Content-Digest", "sha256:index-ignored")
				writeJSONTest(w, listBody)
				return
			}
			if manifestBody == nil {
				manifestBody = map[string]any{"config": map[string]any{"digest": configID}}
			}
			w.Header().Set("Docker-Content-Digest", digest)
			writeJSONTest(w, manifestBody)
		case strings.HasPrefix(path, "/v2/apecme/javsp-web/blobs/"):
			id := strings.TrimPrefix(path, "/v2/apecme/javsp-web/blobs/")
			f.mu.Lock()
			body := f.blobs[id]
			envCopy := map[string]string{}
			for k, v := range f.env {
				envCopy[k] = v
			}
			f.mu.Unlock()
			if body == nil {
				list := make([]any, 0, len(envCopy))
				for k, v := range envCopy {
					list = append(list, k+"="+v)
				}
				body = map[string]any{"config": map[string]any{"Env": list}}
			}
			writeJSONTest(w, body)
		case strings.HasPrefix(path, "/git/commits/"):
			commit := strings.TrimPrefix(path, "/git/commits/")
			f.mu.Lock()
			expected := f.commit
			f.mu.Unlock()
			sha := commit
			if commit == "0000000000000000000000000000000000000000" {
				sha = expected // mismatched sha response
			}
			writeJSONTest(w, map[string]any{"sha": sha, "tree": map[string]any{"sha": testTreeSHA}})
		case strings.HasPrefix(path, "/git/trees/"):
			f.mu.Lock()
			tree := append([]map[string]any(nil), f.tree...)
			f.mu.Unlock()
			writeJSONTest(w, map[string]any{"truncated": false, "tree": tree})
		case strings.HasPrefix(path, "/zipball/"):
			f.mu.Lock()
			data := f.zipData
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/zip")
			_, _ = w.Write(data)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.server.Close)
	return f
}

func writeJSONTest(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

func (f *fakeUpstream) url() string { return f.server.URL }

func (f *fakeUpstream) requestCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

func (f *fakeUpstream) resetRequests() {
	f.mu.Lock()
	f.requests = nil
	f.mu.Unlock()
}

// buildTestZip builds a GitHub-style zipball with a single top folder.
func buildTestZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	for name, content := range files {
		entry, err := writer.Create("APecme-JavSP-Web-abc123/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func testAppFiles() map[string]string {
	return map[string]string{
		"Dockerfile":                  testDockerfile,
		"requirements.txt":            testReqTxt,
		"javsp_web/server.py":         "# server\n",
		"javsp_web/app_supervisor.py": "# supervisor\n",
		"vendor/JavSP/config.yml":     "scanner: {}\n",
		"README.md":                   "ignored\n",
	}
}

func testTree() []map[string]any {
	files := testAppFiles()
	tree := make([]map[string]any, 0, len(files))
	for name, content := range files {
		tree = append(tree, map[string]any{
			"path": name, "type": "blob", "sha": gitObjectID([]byte(content)),
		})
	}
	return tree
}

type updaterEnv struct {
	*testEnv
	upstream *fakeUpstream
	baseRoot string
	exitCode chan int
	envMap   map[string]string
}

func newUpdaterEnv(t *testing.T, appMode bool) *updaterEnv {
	t.Helper()
	upstream := newFakeUpstream(t)
	baseRoot := t.TempDir()
	if err := os.WriteFile(filepath.Join(baseRoot, "Dockerfile"), []byte(testDockerfile), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(baseRoot, "requirements.txt"), []byte(testReqTxt), 0o644); err != nil {
		t.Fatal(err)
	}
	envMap := map[string]string{}
	if appMode {
		envMap["JAVSP_WEB_APP_SUPERVISOR"] = "1"
	}
	exitCode := make(chan int, 4)
	env := newTestEnvWith(t, func(deps *Deps) {
		deps.BaseRoot = baseRoot
		deps.DockerAuthURL = upstream.url()
		deps.DockerRegistryURL = upstream.url()
		deps.GitHubAPIURL = upstream.url()
		deps.Env = func(key string) string { return envMap[key] }
		deps.Sleep = func(time.Duration) {}
		deps.Exit = func(code int) {
			select {
			case exitCode <- code:
			default:
			}
		}
	})
	return &updaterEnv{testEnv: env, upstream: upstream, baseRoot: baseRoot, exitCode: exitCode, envMap: envMap}
}

func expectedUnsupportedReason() string {
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return "当前镜像尚不支持网页安装更新；请先手动更新一次 Docker 镜像。"
	}
	return "当前安装方式只能检查更新。请下载新版程序并替换现有程序，保留 data 文件夹。"
}

func TestUpdateStatusDefaults(t *testing.T) {
	env := newUpdaterEnv(t, false)
	rec := env.do(http.MethodGet, "/api/update", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/update = %d %s", rec.Code, rec.Body.String())
	}
	body := decodeJSONMap(t, rec)
	if body["current"] != "1.1.43" || body["channel"] != "stable" {
		t.Fatalf("status version/channel=%v", body)
	}
	settings := body["settings"].(map[string]any)
	if settings["check_enabled"] != true || settings["auto_update"] != false ||
		settings["experience_program"] != false || settings["check_interval_hours"].(float64) != 24 ||
		settings["last_check_at"] != "" {
		t.Fatalf("default settings=%v", settings)
	}
	if result, ok := settings["last_result"].(map[string]any); !ok || len(result) != 0 {
		t.Fatalf("default last_result=%v", settings["last_result"])
	}
	if result, ok := body["result"].(map[string]any); !ok || len(result) != 0 {
		t.Fatalf("empty check result=%v", body["result"])
	}
	if job, ok := body["job"].(map[string]any); !ok || len(job) != 0 {
		t.Fatalf("empty job=%v", body["job"])
	}
	capability := body["capability"].(map[string]any)
	if capability["supported"] != false || capability["reason"] != expectedUnsupportedReason() {
		t.Fatalf("capability=%v", capability)
	}
}

func TestUpdateSettingsPersistAndChannelSwitch(t *testing.T) {
	env := newUpdaterEnv(t, false)
	rec := env.do(http.MethodPut, "/api/update/settings", map[string]any{
		"check_enabled": false, "auto_update": false, "experience_program": false, "check_interval_hours": 6,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT settings = %d %s", rec.Code, rec.Body.String())
	}
	body := decodeJSONMap(t, rec)
	settings := body["settings"].(map[string]any)
	if settings["check_enabled"] != false || settings["check_interval_hours"].(float64) != 6 {
		t.Fatalf("saved settings=%v", settings)
	}
	if _, hasActivation := body["activation"]; hasActivation {
		t.Fatalf("no channel switch expected: %v", body)
	}
	raw, err := os.ReadFile(filepath.Join(env.dataDir, tasks.FileUpdateSettings))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	wantOrder := []string{"check_enabled", "auto_update", "experience_program", "check_interval_hours", "last_check_at", "last_result"}
	last := -1
	for _, key := range wantOrder {
		idx := strings.Index(text, `"`+key+`"`)
		if idx <= last {
			t.Fatalf("update-settings.json key order broken at %s: %s", key, text)
		}
		last = idx
	}

	// auto_update forces check_enabled on and clamps the interval.
	rec = env.do(http.MethodPut, "/api/update/settings", map[string]any{
		"check_enabled": false, "auto_update": true, "experience_program": false, "check_interval_hours": 168,
	})
	body = decodeJSONMap(t, rec)
	settings = body["settings"].(map[string]any)
	if settings["check_enabled"] != true || settings["auto_update"] != true || settings["check_interval_hours"].(float64) != 168 {
		t.Fatalf("auto_update settings=%v", settings)
	}

	// Pydantic validation failures.
	for _, invalid := range []map[string]any{
		{"check_interval_hours": 0},
		{"check_interval_hours": 169},
		{"check_interval_hours": "abc"},
		{"check_interval_hours": 1.5},
		{"check_enabled": "maybe"},
	} {
		rec = env.do(http.MethodPut, "/api/update/settings", invalid)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("invalid %v = %d %s", invalid, rec.Code, rec.Body.String())
		}
	}

	// Switching the experience program triggers activation; without the app
	// supervisor capability this reports the reason instead of starting a job.
	rec = env.do(http.MethodPut, "/api/update/settings", map[string]any{
		"check_enabled": true, "auto_update": false, "experience_program": true, "check_interval_hours": 24,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("switch PUT = %d %s", rec.Code, rec.Body.String())
	}
	body = decodeJSONMap(t, rec)
	if body["channel"] != "bata" {
		t.Fatalf("channel after switch=%v", body["channel"])
	}
	if body["activation_error"] != expectedUnsupportedReason() {
		t.Fatalf("activation_error=%v want %q", body["activation_error"], expectedUnsupportedReason())
	}
	if settings := body["settings"].(map[string]any); settings["experience_program"] != true {
		t.Fatalf("experience_program=%v", settings["experience_program"])
	}
}

func TestUpdateCheckAvailableAndCache(t *testing.T) {
	env := newUpdaterEnv(t, false)
	env.upstream.env = map[string]string{
		"JAVSP_WEB_RELEASE_LABEL":  "v1.2.0",
		"JAVSP_WEB_RELEASE_COMMIT": testCommit,
	}
	rec := env.do(http.MethodPost, "/api/update/check", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("check = %d %s", rec.Code, rec.Body.String())
	}
	result := decodeJSONMap(t, rec)
	if result["channel"] != "stable" || result["current"] != "1.1.43" || result["error"] != "" {
		t.Fatalf("check result=%v", result)
	}
	if result["available"] != true || result["switching_channel"] != false {
		t.Fatalf("check availability=%v", result)
	}
	if result["target"] != "1.2.0" || result["image"] != "apecme/javsp-web@"+testDigest ||
		result["image_id"] != testConfigID || result["tag"] != "latest" || result["commit"] != testCommit {
		t.Fatalf("check target fields=%v", result)
	}
	if _, ok := result["checked_epoch"].(float64); !ok {
		t.Fatalf("checked_epoch=%v", result["checked_epoch"])
	}
	// check.json persisted with the same result.
	raw, err := os.ReadFile(filepath.Join(env.dataDir, "updates", "check.json"))
	if err != nil {
		t.Fatalf("check.json missing: %v", err)
	}
	if !strings.Contains(string(raw), `"target": "1.2.0"`) {
		t.Fatalf("check.json=%s", raw)
	}

	// Cached check (within 60s) does not hit the registry again.
	before := env.upstream.requestCount()
	cached, err := env.svc.checkUpdate(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if omString(cached, "target") != "1.2.0" {
		t.Fatalf("cached=%v", cached)
	}
	if env.upstream.requestCount() != before {
		t.Fatalf("cached check hit the network: %d -> %d", before, env.upstream.requestCount())
	}
	// Force bypasses the cache.
	if _, err := env.svc.checkUpdate(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if env.upstream.requestCount() == before {
		t.Fatal("forced check did not hit the network")
	}

	// Status exposes the cached result for the current channel + version.
	rec = env.do(http.MethodGet, "/api/update", nil)
	status := decodeJSONMap(t, rec)
	if statusResult := status["result"].(map[string]any); statusResult["target"] != "1.2.0" {
		t.Fatalf("status result=%v", statusResult)
	}
}

func TestUpdateCheckErrorsAndChannelSwitching(t *testing.T) {
	env := newUpdaterEnv(t, false)
	// Network failure -> generic Chinese message.
	env.upstream.fail = http.StatusInternalServerError
	result, err := env.svc.checkUpdate(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if omString(result, "error") != "无法连接更新源，请检查服务器网络后重试" || pyTruthy(mustGet(result, "available")) {
		t.Fatalf("network error result=%v", result)
	}

	// Stable channel receiving a bata label -> invalid stable identifier.
	env.upstream.fail = 0
	env.upstream.env = map[string]string{"JAVSP_WEB_RELEASE_LABEL": "bata.20261217000000"}
	result, _ = env.svc.checkUpdate(context.Background(), true)
	if omString(result, "error") != "正式版镜像的版本标识无效" {
		t.Fatalf("stable wrong label error=%v", omString(result, "error"))
	}

	// Bata channel receiving a plain semver -> incomplete bata release info.
	env.svc.saveUpdateSettings(map[string]any{"experience_program": true})
	env.upstream.env = map[string]string{"JAVSP_WEB_RELEASE_LABEL": "1.2.0"}
	result, _ = env.svc.checkUpdate(context.Background(), true)
	if omString(result, "error") != "体验版镜像的版本信息不完整，请稍后重试或手动更新镜像" {
		t.Fatalf("bata wrong label error=%v", omString(result, "error"))
	}

	// Bata channel switching from stable is always available.
	env.upstream.env = map[string]string{"JAVSP_WEB_RELEASE_LABEL": "bata.20261217000000"}
	result, _ = env.svc.checkUpdate(context.Background(), true)
	if omString(result, "error") != "" || !pyTruthy(mustGet(result, "switching_channel")) || !pyTruthy(mustGet(result, "available")) {
		t.Fatalf("bata switching result=%v", result)
	}
	if omString(result, "tag") != "bata" || omString(result, "target") != "bata.20261217000000" {
		t.Fatalf("bata target fields=%v", result)
	}

	// Missing version label.
	env.upstream.env = map[string]string{}
	result, _ = env.svc.checkUpdate(context.Background(), true)
	if omString(result, "error") != "更新镜像缺少版本标识，已停止自动安装" {
		t.Fatalf("missing label error=%v", omString(result, "error"))
	}
}

func TestRegistryTargetManifestListAndErrors(t *testing.T) {
	env := newUpdaterEnv(t, false)
	// Manifest list without a matching platform.
	env.upstream.list["latest"] = map[string]any{
		"manifests": []any{map[string]any{
			"digest":   testDigest,
			"platform": map[string]any{"os": "linux", "architecture": "not-" + runtime.GOARCH},
		}},
	}
	_, err := env.svc.registryTarget(context.Background(), "latest", "", "")
	if err == nil || err.Error() != "该版本尚未发布适合当前 CPU 架构的 Docker 镜像" {
		t.Fatalf("arch mismatch err=%v", err)
	}
	// Matching platform entry resolves to the platform manifest + config blob.
	env.upstream.list["latest"] = map[string]any{
		"manifests": []any{map[string]any{
			"digest":   testDigest,
			"platform": map[string]any{"os": "linux", "architecture": runtime.GOARCH},
		}},
	}
	env.upstream.manifest[testDigest] = map[string]any{"config": map[string]any{"digest": testConfigID}}
	env.upstream.env = map[string]string{"JAVSP_WEB_RELEASE_LABEL": "1.2.0", "JAVSP_WEB_RELEASE_COMMIT": testCommit}
	target, err := env.svc.registryTarget(context.Background(), "latest", "", "")
	if err != nil {
		t.Fatalf("manifest list target: %v", err)
	}
	if omString(target, "target") != "1.2.0" || omString(target, "image") != "apecme/javsp-web@"+testDigest {
		t.Fatalf("target=%v", target)
	}
	// Invalid digest header.
	delete(env.upstream.list, "latest")
	env.upstream.manifest["latest"] = map[string]any{"config": map[string]any{"digest": testConfigID}}
	env.upstream.digest = "sha256:short"
	_, err = env.svc.registryTarget(context.Background(), "latest", "", "")
	if err == nil || err.Error() != "更新源未返回有效镜像摘要" {
		t.Fatalf("bad digest err=%v", err)
	}
}

func TestUpdateApplyGuards(t *testing.T) {
	env := newUpdaterEnv(t, false)
	// Unsupported capability -> 409 with the capability reason.
	rec := env.do(http.MethodPost, "/api/update/apply", nil)
	if rec.Code != http.StatusConflict || detailField(t, rec) != expectedUnsupportedReason() {
		t.Fatalf("unsupported apply = %d %s", rec.Code, rec.Body.String())
	}
	// Busy job -> 409 before capability checks.
	if err := env.svc.writeUpdateState("job", map[string]any{"status": "downloading"}); err != nil {
		t.Fatal(err)
	}
	rec = env.do(http.MethodPost, "/api/update/apply", nil)
	if rec.Code != http.StatusConflict || detailField(t, rec) != "已有更新正在执行" {
		t.Fatalf("busy apply = %d %s", rec.Code, rec.Body.String())
	}
	// Active scrape tasks -> 409.
	if err := env.svc.writeUpdateState("job", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	env.putTask(tasks.Task{"id": "queued1", "status": "queued", "created_at": tasks.NowISO()})
	rec = env.do(http.MethodPost, "/api/update/apply", nil)
	if rec.Code != http.StatusConflict || detailField(t, rec) != "当前还有刮削、排队或图片任务，请等待任务结束后更新" {
		t.Fatalf("active-task apply = %d %s", rec.Code, rec.Body.String())
	}
	// Automatic apply respects the auto_update switch.
	if _, err := env.store.Delete(context.Background(), "queued1"); err != nil {
		t.Fatal(err)
	}
	_, err := env.svc.applyUpdate(context.Background(), true)
	if err == nil || err.Error() != "自动更新已关闭" {
		t.Fatalf("automatic apply err=%v", err)
	}
}

func TestUpdateApplyCurrentVersion(t *testing.T) {
	env := newUpdaterEnv(t, true)
	env.upstream.env = map[string]string{"JAVSP_WEB_RELEASE_LABEL": "1.1.43"}
	rec := env.do(http.MethodPost, "/api/update/apply", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("apply = %d %s", rec.Code, rec.Body.String())
	}
	body := decodeJSONMap(t, rec)
	if body["status"] != "current" || body["available"] != false || body["current"] != "1.1.43" {
		t.Fatalf("current apply=%v", body)
	}
	if _, exists := body["target"]; !exists {
		t.Fatalf("current apply must include the check info: %v", body)
	}
	if job := env.svc.updateJob(); job.Len() != 0 {
		t.Fatalf("no job expected: %v", job)
	}
}

func TestUpdateApplyStagesVerifiedAppUpdate(t *testing.T) {
	env := newUpdaterEnv(t, true)
	env.upstream.env = map[string]string{
		"JAVSP_WEB_RELEASE_LABEL":  "1.2.0",
		"JAVSP_WEB_RELEASE_COMMIT": testCommit,
	}
	env.upstream.zipData = buildTestZip(t, testAppFiles())
	env.upstream.tree = testTree()

	rec := env.do(http.MethodPost, "/api/update/apply", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("apply = %d %s", rec.Code, rec.Body.String())
	}
	record := decodeJSONMap(t, rec)
	if record["mode"] != "app" || record["status"] != "scheduled" || record["message"] != "应用更新已排队" {
		t.Fatalf("apply record=%v", record)
	}
	if record["image"] != "apecme/javsp-web@"+testDigest || record["target"] != "1.2.0" ||
		record["channel"] != "stable" || record["automatic"] != false {
		t.Fatalf("apply record target=%v", record)
	}
	if len(record["id"].(string)) != 32 {
		t.Fatalf("apply id=%v", record["id"])
	}

	// The background updater downloads, verifies, stages and then asks for a
	// restart (code 75).
	select {
	case code := <-env.exitCode:
		if code != appRestartCode {
			t.Fatalf("restart exit code=%d", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for the app update worker")
	}
	job := env.svc.updateJob()
	if omString(job, "status") != "restarting" || omString(job, "message") != "更新文件已就绪，正在重新启动服务" {
		t.Fatalf("final job=%v", job)
	}
	target := filepath.Join(env.dataDir, "updates", "apps", "1.2.0")
	serverFile, err := os.ReadFile(filepath.Join(target, "javsp_web", "server.py"))
	if err != nil || string(serverFile) != "# server\n" {
		t.Fatalf("staged server.py=%q err=%v", serverFile, err)
	}
	// Non-allowed files are skipped by the allowlist.
	if _, err := os.Stat(filepath.Join(target, "README.md")); err == nil {
		t.Fatal("README.md should not be extracted")
	}
	raw, err := os.ReadFile(filepath.Join(env.dataDir, "updates", "app-current.json"))
	if err != nil {
		t.Fatalf("app-current.json missing: %v", err)
	}
	var state map[string]any
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	if state["current"] != "1.2.0" || state["commit"] != testCommit || state["pending"] != true {
		t.Fatalf("app-current.json=%v", state)
	}
	if state["previous"] != nil || state["previous_commit"] != "" {
		t.Fatalf("previous fields=%v", state)
	}
	baseImage := state["base_image"].(map[string]any)
	if baseImage["label"] != "1.1.43" || baseImage["commit"] != "" || len(baseImage["files_sha256"].(string)) != 64 {
		t.Fatalf("base_image=%v", baseImage)
	}

	// GET /api/update now reports the restarting job and channel info.
	rec = env.do(http.MethodGet, "/api/update", nil)
	status := decodeJSONMap(t, rec)
	statusJob := status["job"].(map[string]any)
	if statusJob["status"] != "restarting" || statusJob["target"] != "1.2.0" {
		t.Fatalf("status job=%v", statusJob)
	}
	capability := status["capability"].(map[string]any)
	if capability["supported"] != true || capability["mode"] != "app" {
		t.Fatalf("capability=%v", capability)
	}

	// A second apply is rejected while the job is active.
	rec = env.do(http.MethodPost, "/api/update/apply", nil)
	if rec.Code != http.StatusConflict || detailField(t, rec) != "已有更新正在执行" {
		t.Fatalf("second apply = %d %s", rec.Code, rec.Body.String())
	}
}

func TestUpdateApplyAutomaticRetryPause(t *testing.T) {
	env := newUpdaterEnv(t, true)
	env.svc.saveUpdateSettings(map[string]any{"auto_update": true})
	env.upstream.env = map[string]string{"JAVSP_WEB_RELEASE_LABEL": "1.2.0"}
	image := "apecme/javsp-web@" + testDigest
	if err := env.svc.writeUpdateState("job", map[string]any{
		"status": "failed", "image": image, "message": "应用更新失败：boom",
	}); err != nil {
		t.Fatal(err)
	}
	_, err := env.svc.applyUpdate(context.Background(), true)
	if err == nil || err.Error() != "该镜像上次更新失败，已暂停自动重试；请检查后手动重试" {
		t.Fatalf("automatic retry err=%v", err)
	}
}

func TestStageAppUpdateValidationErrors(t *testing.T) {
	env := newUpdaterEnv(t, true)
	ctx := context.Background()

	// Invalid label/commit pair.
	info := func(target, commit string) *httpsrv.OrderedMap {
		return newOrderedAlias(target, commit)
	}
	if err := env.svc.stageAppUpdate(ctx, info("1.2", testCommit)); err == nil ||
		err.Error() != "目标镜像未提供有效的应用版本和提交标识；请手动更新镜像" {
		t.Fatalf("bad label err=%v", err)
	}
	if err := env.svc.stageAppUpdate(ctx, info("1.2.0", "short")); err == nil ||
		err.Error() != "目标镜像未提供有效的应用版本和提交标识；请手动更新镜像" {
		t.Fatalf("bad commit err=%v", err)
	}

	// Git commit sha mismatch.
	env.upstream.tree = testTree()
	env.upstream.zipData = buildTestZip(t, testAppFiles())
	if err := env.svc.stageAppUpdate(ctx, info("1.2.0", "0000000000000000000000000000000000000000")); err == nil ||
		err.Error() != "Git 提交标识不匹配" {
		t.Fatalf("sha mismatch err=%v", err)
	}

	// Extract verification: content mismatch.
	files := testAppFiles()
	env.upstream.tree = testTree()
	tampered := testAppFiles()
	tampered["javsp_web/server.py"] = "# tampered\n"
	env.upstream.zipData = buildTestZip(t, tampered)
	if err := env.svc.stageAppUpdate(ctx, info("1.2.0", testCommit)); err == nil ||
		err.Error() != "更新文件校验失败：javsp_web/server.py" {
		t.Fatalf("tampered err=%v", err)
	}
	_ = files

	// Missing required file.
	partial := testAppFiles()
	delete(partial, "vendor/JavSP/config.yml")
	env.upstream.tree = testTree()
	env.upstream.zipData = buildTestZip(t, partial)
	if err := env.svc.stageAppUpdate(ctx, info("1.2.0", testCommit)); err == nil ||
		err.Error() != "更新文件缺少必需内容" {
		t.Fatalf("missing required err=%v", err)
	}

	// Dockerfile changed in the archive vs the base image.
	changed := testAppFiles()
	changed["Dockerfile"] = "FROM other\n"
	treeWithChanged := []map[string]any{}
	for name, content := range changed {
		treeWithChanged = append(treeWithChanged, map[string]any{
			"path": name, "type": "blob", "sha": gitObjectID([]byte(content)),
		})
	}
	env.upstream.tree = treeWithChanged
	env.upstream.zipData = buildTestZip(t, changed)
	if err := env.svc.stageAppUpdate(ctx, info("1.2.0", testCommit)); err == nil ||
		err.Error() != "新版本修改了镜像或依赖；请手动更新 Docker 镜像" {
		t.Fatalf("changed Dockerfile err=%v", err)
	}

	// Unsafe archive path.
	env.upstream.tree = testTree()
	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	entry, _ := writer.Create("APecme-JavSP-Web-abc123/../evil.txt")
	_, _ = entry.Write([]byte("x"))
	_ = writer.Close()
	env.upstream.zipData = buf.Bytes()
	if err := env.svc.stageAppUpdate(ctx, info("1.2.0", testCommit)); err == nil ||
		err.Error() != "更新文件中存在不安全路径" {
		t.Fatalf("unsafe path err=%v", err)
	}

	// Symlink entry for an allowed path.
	env.upstream.zipData = buildTestZipWithSymlink(t)
	if err := env.svc.stageAppUpdate(ctx, info("1.2.0", testCommit)); err == nil ||
		err.Error() != "更新文件与 Git 提交不符" {
		t.Fatalf("symlink err=%v", err)
	}
}

// buildTestZipWithSymlink writes an allowed path as a symlink entry.
func buildTestZipWithSymlink(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	for name, content := range testAppFiles() {
		header := &zip.FileHeader{Name: "APecme-JavSP-Web-abc123/" + name, Method: zip.Deflate}
		if name == "javsp_web/server.py" {
			header.SetMode(os.ModeSymlink | 0o777)
		} else {
			header.SetMode(0o644)
		}
		entry, err := writer.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestStageAppUpdateExistingTargetValidates(t *testing.T) {
	env := newUpdaterEnv(t, true)
	ctx := context.Background()
	target := filepath.Join(env.dataDir, "updates", "apps", "1.2.0")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	// Existing but incomplete target -> "更新文件不完整" (no network call).
	before := env.upstream.requestCount()
	ordered := newOrderedAlias("1.2.0", testCommit)
	if err := env.svc.stageAppUpdate(ctx, ordered); err == nil || err.Error() != "更新文件不完整" {
		t.Fatalf("incomplete target err=%v", err)
	}
	if env.upstream.requestCount() != before {
		t.Fatal("existing target must not hit the network")
	}
	// Complete target skips staging entirely.
	if err := os.MkdirAll(filepath.Join(target, "javsp_web"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "javsp_web", "server.py"), []byte("# server\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"Dockerfile": testDockerfile, "requirements.txt": testReqTxt} {
		if err := os.WriteFile(filepath.Join(target, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := env.svc.stageAppUpdate(ctx, ordered); err != nil {
		t.Fatalf("existing target staging: %v", err)
	}
	if env.upstream.requestCount() != before {
		t.Fatal("existing complete target must not hit the network")
	}
}

func TestUpdaterTickChecksAndAutoApplies(t *testing.T) {
	env := newUpdaterEnv(t, true)
	env.upstream.env = map[string]string{
		"JAVSP_WEB_RELEASE_LABEL":  "1.2.0",
		"JAVSP_WEB_RELEASE_COMMIT": testCommit,
	}
	ctx := context.Background()

	// Disabled checks do nothing.
	env.svc.saveUpdateSettings(map[string]any{"check_enabled": false})
	if err := env.svc.UpdaterTick(ctx); err != nil {
		t.Fatal(err)
	}
	if env.upstream.requestCount() != 0 {
		t.Fatalf("disabled tick hit network: %d", env.upstream.requestCount())
	}

	// Enabled + no cached check -> due, result persisted.
	env.svc.saveUpdateSettings(map[string]any{"check_enabled": true, "auto_update": false})
	if err := env.svc.UpdaterTick(ctx); err != nil {
		t.Fatal(err)
	}
	check := env.svc.readUpdateState("check")
	if omString(check, "target") != "1.2.0" || !pyTruthy(mustGet(check, "available")) {
		t.Fatalf("tick check=%v", check)
	}
	afterFirst := env.upstream.requestCount()
	if afterFirst == 0 {
		t.Fatal("tick did not check")
	}
	// Second tick within the interval reuses the cached check.
	if err := env.svc.UpdaterTick(ctx); err != nil {
		t.Fatal(err)
	}
	if env.upstream.requestCount() != afterFirst {
		t.Fatalf("tick re-checked too early: %d -> %d", afterFirst, env.upstream.requestCount())
	}

	// Auto update with an active scrape task waits.
	env.svc.saveUpdateSettings(map[string]any{"check_enabled": true, "auto_update": true})
	env.putTask(tasks.Task{"id": "busy1", "status": "queued", "created_at": tasks.NowISO()})
	if err := env.svc.UpdaterTick(ctx); err != nil {
		t.Fatal(err)
	}
	if job := env.svc.updateJob(); job.Len() != 0 {
		t.Fatalf("auto update must wait for active tasks: %v", job)
	}

	// Without active tasks it schedules the update.
	if _, err := env.store.Delete(ctx, "busy1"); err != nil {
		t.Fatal(err)
	}
	env.upstream.zipData = buildTestZip(t, testAppFiles())
	env.upstream.tree = testTree()
	if err := env.svc.UpdaterTick(ctx); err != nil {
		t.Fatal(err)
	}
	job := env.svc.updateJob()
	if omString(job, "status") == "" {
		t.Fatalf("auto update did not schedule a job: %v", job)
	}
	if !pyTruthy(mustGet(job, "automatic")) {
		t.Fatalf("auto update job automatic flag=%v", mustGet(job, "automatic"))
	}
	select {
	case code := <-env.exitCode:
		if code != appRestartCode {
			t.Fatalf("restart exit code=%d", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for automatic app update")
	}
}

func TestUpdateErrorsEndpointShape(t *testing.T) {
	env := newUpdaterEnv(t, true)
	env.upstream.fail = http.StatusBadGateway
	rec := env.do(http.MethodPost, "/api/update/check", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("check = %d %s", rec.Code, rec.Body.String())
	}
	body := decodeJSONMap(t, rec)
	if body["error"] != "无法连接更新源，请检查服务器网络后重试" || body["available"] != false {
		t.Fatalf("error check=%v", body)
	}
	// apply with a check error -> 409 with the error detail.
	rec = env.do(http.MethodPost, "/api/update/apply", nil)
	if rec.Code != http.StatusConflict || detailField(t, rec) != "无法连接更新源，请检查服务器网络后重试" {
		t.Fatalf("apply with check error = %d %s", rec.Code, rec.Body.String())
	}
}

func TestUpdateSettingsRequestBodyMissing(t *testing.T) {
	env := newUpdaterEnv(t, false)
	rec := env.do(http.MethodPut, "/api/update/settings", "")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("empty settings body = %d %s", rec.Code, rec.Body.String())
	}
}
