package artwork

import (
	"context"
	"image/color"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRouteTableCoversAll46TaskRoutesPlusFfmpegAndLibrary(t *testing.T) {
	f := newTestFixture(t)
	routes := f.service.Routes()
	if len(routes) != 51 {
		t.Fatalf("route count = %d, want 51 (46 task + 3 ffmpeg + 2 library)", len(routes))
	}
	type expectation struct {
		method string
		auth   string
	}
	expected := map[string]expectation{
		"GET /api/tasks/{task_id}/cover/{index:int}":                         {"GET", "user"},
		"GET /api/tasks/{task_id}/fanart/{index:int}":                        {"GET", "user"},
		"GET /api/tasks/{task_id}/backdrop":                                  {"GET", "user"},
		"GET /api/tasks/{task_id}/cover/edit":                                {"GET", "op"},
		"GET /api/tasks/{task_id}/cover/edit/original":                       {"GET", "op"},
		"GET /api/tasks/{task_id}/cover/edit/prepared":                       {"GET", "op"},
		"POST /api/tasks/{task_id}/cover/edit/rotate":                        {"POST", "op"},
		"POST /api/tasks/{task_id}/cover/edit/crop":                          {"POST", "op"},
		"POST /api/tasks/{task_id}/cover/edit/reset":                         {"POST", "op"},
		"POST /api/tasks/{task_id}/cover/edit/save":                          {"POST", "op"},
		"POST /api/tasks/{task_id}/cover/edit/restore":                       {"POST", "op"},
		"GET /api/tasks/{task_id}/cover/edit/fanart":                         {"GET", "op"},
		"GET /api/tasks/{task_id}/cover/edit/fanart/candidates":              {"GET", "op"},
		"GET /api/tasks/{task_id}/cover/edit/fanart/original":                {"GET", "op"},
		"GET /api/tasks/{task_id}/cover/edit/fanart/selected":                {"GET", "op"},
		"POST /api/tasks/{task_id}/cover/edit/fanart/rotate":                 {"POST", "op"},
		"POST /api/tasks/{task_id}/cover/edit/fanart/crop":                   {"POST", "op"},
		"POST /api/tasks/{task_id}/cover/edit/fanart/select":                 {"POST", "op"},
		"POST /api/tasks/{task_id}/cover/edit/fanart/deselect":               {"POST", "op"},
		"POST /api/tasks/{task_id}/cover/edit/fanart/save":                   {"POST", "op"},
		"POST /api/tasks/{task_id}/cover/edit/fanart/restore":                {"POST", "op"},
		"GET /api/tasks/{task_id}/cover/candidates":                          {"GET", "user"},
		"GET /api/tasks/{task_id}/cover/google-candidates":                   {"GET", "user"},
		"GET /api/tasks/{task_id}/cover/candidates/{candidate_id}/thumbnail": {"GET", "user"},
		"POST /api/tasks/{task_id}/cover/search":                             {"POST", "user"},
		"POST /api/tasks/{task_id}/cover/google-search":                      {"POST", "user"},
		"POST /api/tasks/{task_id}/cover/select":                             {"POST", "user"},
		"POST /api/tasks/{task_id}/cover/google-select":                      {"POST", "user"},
		"POST /api/tasks/{task_id}/cover/upload":                             {"POST", "user"},
		"WEBSOCKET /api/tasks/{task_id}/cover/browser":                       {"WEBSOCKET", "ws"},
		"PUT /api/tasks/{task_id}/artwork/{kind}/{index}":                    {"PUT", "user"},
		"DELETE /api/tasks/{task_id}/artwork/{kind}/{index}":                 {"DELETE", "user"},
		"POST /api/tasks/{task_id}/images/retry":                             {"POST", "user"},
		"PATCH /api/tasks/{task_id}/metadata":                                {"PATCH", "user"},
		"PUT /api/tasks/{task_id}/copy":                                      {"PUT", "user"},
		"POST /api/tasks/{task_id}/copy/fetch":                               {"POST", "user"},
		"GET /api/tasks/{task_id}/preview":                                   {"GET", "user"},
		"POST /api/tasks/{task_id}/preview":                                  {"POST", "user"},
		"GET /api/tasks/{task_id}/preview/status":                            {"GET", "user"},
		"POST /api/tasks/{task_id}/restore":                                  {"POST", "user"},
		"POST /api/tasks/{task_id}/stills/generate":                          {"POST", "user"},
		"PUT /api/tasks/{task_id}/collection":                                {"PUT", "op"},
		"POST /api/tasks/{task_id}/collection/recompute":                     {"POST", "op"},
		"GET /api/tasks/{task_id}/playback":                                  {"GET", "user"},
		"GET /api/tasks/{task_id}/playback/sessions":                         {"GET", "user"},
		"POST /api/tasks/{task_id}/playback/seek":                            {"POST", "user"},
		"GET /api/ffmpeg/settings":                                           {"GET", "admin"},
		"PUT /api/ffmpeg/settings":                                           {"PUT", "admin"},
		"POST /api/ffmpeg/verify":                                            {"POST", "admin"},
		"POST /api/library/delete":                                           {"POST", "user"},
		"POST /api/library/repair":                                           {"POST", "user"},
	}
	if len(expected) != 51 {
		t.Fatalf("expected table = %d entries", len(expected))
	}
	seenDispatch := map[string]bool{}
	patterns := map[string]bool{}
	for _, route := range routes {
		method := route.GuardMethod
		if method == "" {
			method = route.Method
		}
		key := method + " " + route.FrozenPath
		want, ok := expected[key]
		if !ok {
			t.Errorf("unexpected route %s", key)
			continue
		}
		if want.method != method || want.auth != route.Auth {
			t.Errorf("route %s method/auth = %s/%s, want %s/%s", key, method, route.Auth, want.method, want.auth)
		}
		if seenDispatch[key] {
			t.Errorf("duplicate route %s", key)
		}
		seenDispatch[key] = true
		muxKey := route.Method + " " + route.Pattern
		if patterns[muxKey] {
			t.Errorf("duplicate mux pattern %s", muxKey)
		}
		patterns[muxKey] = true
		if route.Handler == nil {
			t.Errorf("nil handler for %s", key)
		}
	}
	for key := range expected {
		if !seenDispatch[key] {
			t.Errorf("missing route %s", key)
		}
	}

	// Guard receives the frozen method/path, including WEBSOCKET for cover/browser.
	type call struct{ method, path string }
	var calls []call
	deps := f.service.deps
	deps.Guard = func(method, path string, next http.Handler) http.Handler {
		calls = append(calls, call{method, path})
		return next
	}
	mux := http.NewServeMux()
	New(deps).RegisterRoutes(mux)
	if len(calls) != 51 {
		t.Fatalf("guard calls = %d, want 51", len(calls))
	}
	foundWS := false
	for _, c := range calls {
		if c.method == "WEBSOCKET" && c.path == "/api/tasks/{task_id}/cover/browser" {
			foundWS = true
		}
	}
	if !foundWS {
		t.Errorf("guard never saw WEBSOCKET cover/browser")
	}
}

func TestCoverEditFanartQueryShape(t *testing.T) {
	f := newTestFixture(t)
	rec := f.request(t, "GET", "/api/tasks/task-1/cover/edit?source=fanart", nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	info := decodeJSONBody(t, rec)
	if info["editable"] != true || info["source"] != "local" || info["edit_source"] != "fanart" || info["fanart_available"] != true {
		t.Errorf("fanart cover-edit info = %v", info)
	}
	if intOf(info["width"], 0) != 1280 || intOf(info["height"], 0) != 720 || intOf(info["original_width"], 0) != 1280 || intOf(info["original_height"], 0) != 720 {
		t.Errorf("fanart dims = %v", info)
	}
	if info["target_mode"] != "fixed_width" || intOf(info["target_value"], 0) != 378 || info["manual"] != false || info["backup"] != false || info["backup_missing"] != false {
		t.Errorf("fanart policy/flags = %v", info)
	}
	urls := asMap(info["urls"])
	if _, has := urls["edit"]; has {
		t.Errorf("unpadded source must not expose urls.edit")
	}
	if got := stringOf(urls["cover"]); got != "/api/tasks/task-1/backdrop?v=2026-01-01T00%3A00%3A00%2B08%3A00" {
		t.Errorf("urls.cover = %q", got)
	}
	if got := stringOf(urls["thumbnail"]); got != "/api/tasks/task-1/backdrop?v=2026-01-01T00%3A00%3A00%2B08%3A00&thumbnail=true" {
		t.Errorf("urls.thumbnail = %q", got)
	}

	// Missing fanart returns the editable=false block with fanart_available false.
	g := newTestFixture(t)
	_ = os.Remove(g.backdrop)
	_ = os.Remove(g.fanart)
	recG := g.request(t, "GET", "/api/tasks/task-1/cover/edit?source=fanart", nil, "")
	if recG.Code != http.StatusOK {
		t.Fatalf("missing fanart info status=%d", recG.Code)
	}
	missing := decodeJSONBody(t, recG)
	if missing["editable"] != false || missing["fanart_available"] != false || stringOf(missing["reason"]) != "当前没有可用的横版主图，请先完成刮削或补图。" {
		t.Errorf("missing fanart info = %v", missing)
	}
	if rec := f.request(t, "GET", "/api/tasks/task-1/cover/edit?source=bogus", nil, ""); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("bogus source status = %d", rec.Code)
	}
}

func TestImagesRetryGateAndWorker(t *testing.T) {
	f := newTestFixture(t)
	fetcher := &fakeFetcher{responses: map[string]fakeFetchResponse{}}
	fetcher.set("https://img.example/cover.jpg", jpegBytes(t, 1280, 720, color.NRGBA{R: 180, G: 40, B: 40, A: 255}), "image/jpeg")
	fetcher.set("https://img.example/still1.jpg", jpegBytes(t, 640, 360, color.NRGBA{R: 40, G: 180, B: 40, A: 255}), "image/jpeg")
	fetcher.set("https://img.example/still2.jpg", jpegBytes(t, 640, 360, color.NRGBA{R: 40, G: 40, B: 180, A: 255}), "image/jpeg")
	f.service.deps.Fetcher = fetcher

	rec := f.request(t, "POST", "/api/tasks/task-1/images/retry", nil, "")
	if rec.Code != http.StatusOK || decodeJSONBody(t, rec)["ok"] != true {
		t.Fatalf("retry status=%d body=%s", rec.Code, rec.Body.String())
	}
	waitFor(t, 3*time.Second, func() bool {
		item := f.repo.getRecord(f.taskID)
		return item["image_retry_running"] == false && stringOf(item["image_retry_finished_at"]) != ""
	}, "image retry worker")
	task := f.repo.getRecord(f.taskID)
	fanartSource := asMap(asMap(task["image_sources"])["fanart_source"])
	if fanartSource["source_complete"] != true || stringOf(fanartSource["kind"]) != "other" {
		t.Errorf("fanart_source = %v", fanartSource)
	}
	for _, name := range []string{"0.png", "1.png"} {
		if !fileExists(filepath.Join(f.saveDir, "extrafanart", name)) {
			t.Errorf("retried still %s missing", name)
		}
	}
	lines := stringList(task["log_tail"])
	if len(lines) == 0 || lines[len(lines)-1] != "补图重试完成" {
		t.Errorf("retry log = %v", lines)
	}
	if intOf(task["fanart_count"], -1) < 2 {
		t.Errorf("fanart_count = %v", task["fanart_count"])
	}
	if stringOf(task["artwork_version"]) == "" {
		t.Errorf("image retry must move artwork_version forward")
	}
	// The rebuilt poster is a valid image derived from the chosen fanart.
	if !validArtwork(f.poster) {
		t.Errorf("poster should be a valid artwork after retry")
	}

	// Gate failures: missing task, running task, missing image sources, in-flight.
	if rec := f.request(t, "POST", "/api/tasks/nope/images/retry", nil, ""); rec.Code != http.StatusBadRequest || decodeJSONBody(t, rec)["detail"] != "该任务没有可重新下载的失败图片，或图片重试正在进行" {
		t.Errorf("missing task retry = %d %s", rec.Code, rec.Body.String())
	}
	g := newTestFixture(t)
	item := g.repo.getRecord(g.taskID)
	item["status"] = "running"
	g.repo.setRecord(g.taskID, item)
	if rec := g.request(t, "POST", "/api/tasks/task-1/images/retry", nil, ""); rec.Code != http.StatusBadRequest {
		t.Errorf("running retry = %d %s", rec.Code, rec.Body.String())
	}
	h := newTestFixture(t)
	item = h.repo.getRecord(h.taskID)
	item["image_sources"] = map[string]any{}
	asMap(asMap(item["progress"])["output"])["fanart_file"] = ""
	asMap(item["image_output"])["fanart_file"] = ""
	h.repo.setRecord(h.taskID, item)
	if rec := h.request(t, "POST", "/api/tasks/task-1/images/retry", nil, ""); rec.Code != http.StatusBadRequest {
		t.Errorf("no sources retry = %d %s", rec.Code, rec.Body.String())
	}
	i := newTestFixture(t)
	item = i.repo.getRecord(i.taskID)
	item["image_retry_running"] = true
	i.repo.setRecord(i.taskID, item)
	if rec := i.request(t, "POST", "/api/tasks/task-1/images/retry", nil, ""); rec.Code != http.StatusBadRequest {
		t.Errorf("in-flight retry = %d %s", rec.Code, rec.Body.String())
	}
	_ = context.Background()
}
