package artwork

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFFmpegNormalizeModeAliases(t *testing.T) {
	ff := NewFFmpeg(FFmpegDeps{Env: func(string) string { return "" }})
	cases := map[any]string{
		"":         "auto",
		nil:        "auto",
		"auto":     "auto",
		"none":     "none",
		"off":      "none",
		"FALSE":    "none",
		"0":        "none",
		"disable":  "none",
		"disabled": "none",
		"soft":     "none",
		"software": "none",
		"VAAPI":    "vaapi",
		"qsv":      "qsv",
		"cuda":     "cuda",
		"d3d11va":  "d3d11va",
	}
	for input, want := range cases {
		got, err := ff.NormalizeMode(input)
		if err != nil || got != want {
			t.Errorf("NormalizeMode(%v) = %q, %v; want %q", input, got, err, want)
		}
	}
	if _, err := ff.NormalizeMode("bogus"); err == nil || err.Error() != "不支持的硬件解码策略：bogus（可选 auto|none|vaapi|qsv|cuda|d3d11va）" {
		t.Errorf("NormalizeMode(bogus) err = %v", err)
	}
}

func TestFFmpegStatusCachesProbesFor30Seconds(t *testing.T) {
	runner := newFakeFFmpegRunner()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ff := NewFFmpeg(FFmpegDeps{
		LookPath: fakeFFmpegLookPath,
		Run:      runner.Run,
		Platform: "linux",
		OSName:   "linux",
		Glob:     func(string) []string { return nil },
		Access:   func(string) bool { return false },
		Env:      func(string) string { return "" },
		Now:      func() time.Time { return now },
	})
	status := ff.Status()
	if status.String("mode") != "auto" || status.String("source") != "default" || status.String("env_mode") != "" {
		t.Errorf("status mode/source/env = %v/%v/%v", status.String("mode"), status.String("source"), status.String("env_mode"))
	}
	if len(asList(mustGet(status, "modes"))) != 6 {
		t.Errorf("modes = %v", mustGet(status, "modes"))
	}
	effective := asMap(mustGet(status, "effective"))
	if effective["requested"] != "auto" || effective["name"] != "none" || effective["hardware"] != false {
		t.Errorf("effective = %v", effective)
	}
	reason := stringOf(effective["reason"])
	if !strings.Contains(reason, "未发现 /dev/dri/renderD* 设备（Docker 需要 --device /dev/dri）") || !strings.Contains(reason, "已回退软件解码") {
		t.Errorf("effective reason = %q", reason)
	}
	if strings.Count(reason, "未发现 /dev/dri/renderD*") != 1 {
		t.Errorf("failure reasons should be deduped: %q", reason)
	}
	backends := asList(mustGet(status, "backends"))
	if len(backends) != 4 {
		t.Fatalf("backends = %v", backends)
	}
	vaapi := asMap(backends[0])
	if vaapi["name"] != "vaapi" || vaapi["listed"] != true || vaapi["ready"] != false || !strings.Contains(stringOf(vaapi["reason"]), "/dev/dri") {
		t.Errorf("vaapi backend = %v", vaapi)
	}
	d3d := asMap(backends[3])
	if d3d["name"] != "d3d11va" || d3d["listed"] != true || stringOf(d3d["reason"]) != "d3d11va 仅 Windows 可用" {
		t.Errorf("d3d11va backend = %v", d3d)
	}
	if status.String("platform") != "linux" || status.String("ffmpeg") != "ffmpeg" || status.String("ffmpeg_version") != "6.1" {
		t.Errorf("platform/ffmpeg/version = %q/%q/%q", status.String("platform"), status.String("ffmpeg"), status.String("ffmpeg_version"))
	}

	hwaccelCalls := func() int {
		count := 0
		for _, call := range runner.callsSnapshot() {
			if strings.Contains(call, "-hwaccels") {
				count++
			}
		}
		return count
	}
	first := hwaccelCalls()
	if first != 1 {
		t.Fatalf("hwaccels probe calls = %d, want 1", first)
	}
	// Cached within the 30s TTL.
	now = now.Add(29 * time.Second)
	ff.Status()
	if got := hwaccelCalls(); got != first {
		t.Errorf("probe cache expired after 29s: calls=%d", got)
	}
	now = now.Add(2 * time.Second)
	ff.Status()
	if got := hwaccelCalls(); got != first+1 {
		t.Errorf("probe cache should refresh after 30s: calls=%d, want %d", got, first+1)
	}

	// SetMode invalidates caches and reports source=setting.
	mode := "vaapi"
	if err := ff.SetMode(&mode); err != nil {
		t.Fatal(err)
	}
	status = ff.Status()
	if status.String("mode") != "vaapi" || status.String("source") != "setting" {
		t.Errorf("after SetMode mode/source = %q/%q", status.String("mode"), status.String("source"))
	}
	effective = asMap(mustGet(status, "effective"))
	if effective["requested"] != "vaapi" || effective["name"] != "none" || !strings.Contains(stringOf(effective["reason"]), "/dev/dri") || !strings.Contains(stringOf(effective["reason"]), "已回退软件解码") {
		t.Errorf("vaapi effective = %v", effective)
	}
	if got := hwaccelCalls(); got != first+2 {
		t.Errorf("SetMode must clear probe cache: calls=%d, want %d", got, first+2)
	}
	// nil override restores env/default.
	if err := ff.SetMode(nil); err != nil {
		t.Fatal(err)
	}
	if ff.CurrentMode() != "auto" {
		t.Errorf("CurrentMode after nil = %q", ff.CurrentMode())
	}
}

func TestFFmpegDetectsUsableVAAPIAndVerifies(t *testing.T) {
	runner := newFakeFFmpegRunner()
	glob := func(pattern string) []string {
		if pattern == "/dev/dri/renderD*" {
			return []string{"/dev/dri/renderD128"}
		}
		return nil
	}
	ff := NewFFmpeg(FFmpegDeps{
		LookPath: fakeFFmpegLookPath,
		Run:      runner.Run,
		Platform: "linux",
		OSName:   "linux",
		Glob:     glob,
		Access:   func(path string) bool { return path == "/dev/dri/renderD128" },
		Env:      func(string) string { return "" },
	})
	status := ff.Status()
	effective := asMap(mustGet(status, "effective"))
	if effective["name"] != "vaapi" || effective["device"] != "/dev/dri/renderD128" || effective["hardware"] != true {
		t.Errorf("effective = %v", effective)
	}
	if stringOf(effective["reason"]) != "硬件解码可用" {
		t.Errorf("effective reason = %v", effective["reason"])
	}
	backends := asList(mustGet(status, "backends"))
	vaapi := asMap(backends[0])
	if vaapi["ready"] != true || vaapi["device"] != "/dev/dri/renderD128" {
		t.Errorf("vaapi backend = %v", vaapi)
	}
	foundProbe := false
	for _, call := range runner.callsSnapshot() {
		if strings.Contains(call, "-init_hw_device vaapi=javsp_probe:/dev/dri/renderD128") {
			foundProbe = true
		}
	}
	if !foundProbe {
		t.Errorf("expected vaapi init probe command")
	}

	mode := "vaapi"
	result := ff.Verify(&mode)
	if result.String("ok") == "" || !pythonTruthy(mustGet(result, "ok")) || result.String("mode") != "vaapi" || result.String("backend") != "vaapi" || result.String("device") != "/dev/dri/renderD128" {
		t.Errorf("verify success = %v", result)
	}
	if result.String("message") != "硬件解码验证通过：vaapi" || result.String("error") != "" || result.String("switched_to") != "" {
		t.Errorf("verify success message/error = %q/%q/%q", result.String("message"), result.String("error"), result.String("switched_to"))
	}
	if _, ok := result.Get("elapsed_ms"); !ok {
		t.Errorf("verify result missing elapsed_ms")
	}

	none := "none"
	noneResult := ff.Verify(&none)
	if pythonTruthy(mustGet(noneResult, "ok")) || noneResult.String("error") != "当前策略为关闭（软件解码），硬件解码未启用" || noneResult.String("message") != "软件解码始终可用；如需硬解请选择自动或指定后端" {
		t.Errorf("verify none = %v", noneResult)
	}
	bogus := "bogus"
	bogusResult := ff.Verify(&bogus)
	if pythonTruthy(mustGet(bogusResult, "ok")) || bogusResult.String("mode") != "bogus" || bogusResult.String("error") != "不支持的硬件解码策略：bogus（可选 auto|none|vaapi|qsv|cuda|d3d11va）" {
		t.Errorf("verify bogus = %v", bogusResult)
	}

	// A failed hardware decode reports the FFmpeg line and is user-facing.
	runner.verifyFail = true
	failed := ff.Verify(&mode)
	if pythonTruthy(mustGet(failed, "ok")) || failed.String("error") != "Function not implemented" || !strings.Contains(failed.String("message"), "硬件解码验证失败，预览/抽帧将回退软件解码：Function not implemented") {
		t.Errorf("verify failure = %v", failed)
	}
}

func TestFFmpegSettingsAndVerifyRoutes(t *testing.T) {
	f := newTestFixture(t)
	runner := newFakeFFmpegRunner()
	glob := func(pattern string) []string {
		if pattern == "/dev/dri/renderD*" {
			return []string{"/dev/dri/renderD128"}
		}
		return nil
	}
	ff := NewFFmpeg(FFmpegDeps{
		LookPath: fakeFFmpegLookPath,
		Run:      runner.Run,
		Platform: "linux",
		OSName:   "linux",
		Glob:     glob,
		Access:   func(path string) bool { return path == "/dev/dri/renderD128" },
		Env:      func(string) string { return "" },
	})
	docker := true
	f.service.ffmpeg = ff
	f.service.deps.FFmpeg = ff
	f.service.deps.IsDocker = &docker

	rec := f.request(t, "GET", "/api/ffmpeg/settings", nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("ffmpeg settings status=%d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeJSONBody(t, rec)
	if payload["docker"] != true || payload["mode"] != "auto" || payload["source"] != "default" {
		t.Errorf("settings payload = %v", payload)
	}
	if asMap(payload["effective"])["name"] != "vaapi" {
		t.Errorf("auto should pick vaapi here: %v", payload["effective"])
	}

	// PUT saves the normalized mode and pins it.
	recPut := f.request(t, "PUT", "/api/ffmpeg/settings", []byte(`{"mode":"VAAPI"}`), "application/json")
	if recPut.Code != http.StatusOK {
		t.Fatalf("ffmpeg PUT status=%d body=%s", recPut.Code, recPut.Body.String())
	}
	putPayload := decodeJSONBody(t, recPut)
	if putPayload["mode"] != "vaapi" || putPayload["source"] != "setting" || putPayload["docker"] != true {
		t.Errorf("put payload = %v", putPayload)
	}
	saved := readJSONMap(filepath.Join(f.dataDir, "ffmpeg-settings.json"))
	if stringOf(saved["mode"]) != "vaapi" || stringOf(saved["updated_at"]) == "" {
		t.Errorf("saved ffmpeg settings = %v", saved)
	}
	bad := f.request(t, "PUT", "/api/ffmpeg/settings", []byte(`{"mode":"bogus"}`), "application/json")
	if bad.Code != http.StatusBadRequest || decodeJSONBody(t, bad)["detail"] != "不支持的硬件解码策略：bogus（可选 auto|none|vaapi|qsv|cuda|d3d11va）" {
		t.Errorf("bad mode PUT = %d %s", bad.Code, bad.Body.String())
	}
	if rec := f.request(t, "PUT", "/api/ffmpeg/settings", []byte(`{}`), "application/json"); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("missing mode PUT = %d", rec.Code)
	}

	// Verify uses the saved mode; success leaves the file untouched.
	recVerify := f.request(t, "POST", "/api/ffmpeg/verify", []byte(`{}`), "application/json")
	if recVerify.Code != http.StatusOK {
		t.Fatalf("verify status=%d body=%s", recVerify.Code, recVerify.Body.String())
	}
	verifyPayload := decodeJSONBody(t, recVerify)
	if verifyPayload["ok"] != true || verifyPayload["mode"] != "vaapi" || verifyPayload["backend"] != "vaapi" || verifyPayload["switched_to"] != "" {
		t.Errorf("verify payload = %v", verifyPayload)
	}
	if stringOf(readJSONMap(filepath.Join(f.dataDir, "ffmpeg-settings.json"))["mode"]) != "vaapi" {
		t.Errorf("successful verify must not change saved mode")
	}

	// Verify mode=none reports unavailable but never switches the saved mode.
	recNone := f.request(t, "POST", "/api/ffmpeg/verify", []byte(`{"mode":"none"}`), "application/json")
	if recNone.Code != http.StatusOK || decodeJSONBody(t, recNone)["ok"] != false || decodeJSONBody(t, recNone)["switched_to"] != "" {
		t.Errorf("verify none payload = %d %v", recNone.Code, decodeJSONBody(t, recNone))
	}

	// A saved hardware mode that fails verification switches to none.
	runner.mu.Lock()
	runner.verifyFail = true
	runner.mu.Unlock()
	recFail := f.request(t, "POST", "/api/ffmpeg/verify", []byte(`{}`), "application/json")
	if recFail.Code != http.StatusOK {
		t.Fatalf("verify failure status=%d body=%s", recFail.Code, recFail.Body.String())
	}
	failPayload := decodeJSONBody(t, recFail)
	if failPayload["ok"] != false || failPayload["switched_to"] != "none" {
		t.Errorf("verify failure payload = %v", failPayload)
	}
	if !strings.Contains(stringOf(failPayload["message"]), "；已将策略切换为关闭（软件解码）") {
		t.Errorf("verify failure message = %v", failPayload["message"])
	}
	if stringOf(readJSONMap(filepath.Join(f.dataDir, "ffmpeg-settings.json"))["mode"]) != "none" {
		t.Errorf("failed verify must persist mode none")
	}
	if got := ff.CurrentMode(); got != "none" {
		t.Errorf("failed verify CurrentMode = %q", got)
	}

	// Unsupported verify body mode is 400 with the Python detail.
	if rec := f.request(t, "POST", "/api/ffmpeg/verify", []byte(`{"mode":"bogus"}`), "application/json"); rec.Code != http.StatusBadRequest || !strings.Contains(stringOf(decodeJSONBody(t, rec)["detail"]), "不支持的硬件解码策略：bogus") {
		t.Errorf("verify bogus mode = %d %s", rec.Code, rec.Body.String())
	}
	// Missing ffmpeg binary reports the friendly verify message.
	noFF := NewFFmpeg(FFmpegDeps{
		LookPath: func(name string) (string, error) { return "", errTest(name + " missing") },
		Env:      func(string) string { return "" },
		Platform: "linux",
		OSName:   "linux",
	})
	mode := "vaapi"
	noFFResult := noFF.Verify(&mode)
	if pythonTruthy(mustGet(noFFResult, "ok")) || noFFResult.String("error") != "未找到 ffmpeg，无法验证硬件解码" || !strings.Contains(noFFResult.String("message"), "将回退软件解码") {
		t.Errorf("no ffmpeg verify = %v", noFFResult)
	}
	_ = context.Background()
	_ = os.Stat
}
