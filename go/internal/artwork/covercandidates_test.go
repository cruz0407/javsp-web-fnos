package artwork

import (
	"image/color"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"javsp-go/internal/imaging"
)

func fixtureNoCover(t *testing.T) *testFixture {
	t.Helper()
	f := newTestFixture(t)
	_ = os.Remove(f.poster)
	task := f.repo.getRecord(f.taskID)
	output := asMap(task["image_output"])
	delete(output, "poster_file")
	progress := asMap(task["progress"])
	progressOutput := asMap(progress["output"])
	delete(progressOutput, "poster_file")
	f.repo.setRecord(f.taskID, task)
	return f
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool, message string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", message)
}

func TestCoverSearchCandidatesSelectFlow(t *testing.T) {
	f := fixtureNoCover(t)
	search := &fakeCoverSearch{results: []map[string]any{
		{"image_url": "https://img.example/good.jpg", "thumbnail_url": "https://img.example/good-thumb.jpg", "referer_url": "https://ref.example/page", "source": "dmm", "title": "ABC-123 cover"},
		{"image_url": "https://img.example/notimage.txt", "source": "dmm"},
		{"image_url": "https://img.example/second.jpg", "source": "jav321", "title": "second"},
		{"image_url": "https://img.example/good.jpg", "source": "dmm"},
	}}
	f.service.deps.Search = search
	fetcher := &fakeFetcher{responses: map[string]fakeFetchResponse{}}
	fetcher.set("https://img.example/good-thumb.jpg", jpegBytes(t, 400, 600, color.NRGBA{R: 200, G: 100, B: 20, A: 255}), "image/jpeg; charset=binary")
	fetcher.set("https://img.example/second.jpg", jpegBytes(t, 900, 600, color.NRGBA{R: 40, G: 140, B: 210, A: 255}), "image/png")
	fetcher.set("https://img.example/good.jpg", jpegBytes(t, 1280, 720, color.NRGBA{R: 200, G: 100, B: 20, A: 255}), "image/jpeg")
	f.service.deps.Fetcher = fetcher

	rec := f.request(t, "POST", "/api/tasks/task-1/cover/search", nil, "")
	if rec.Code != http.StatusAccepted || decodeJSONBody(t, rec)["ok"] != true {
		t.Fatalf("search status=%d body=%s", rec.Code, rec.Body.String())
	}
	waitFor(t, 2*time.Second, func() bool {
		return stringOf(f.repo.getRecord(f.taskID)["google_cover_search_status"]) == "succeeded"
	}, "cover search result")
	task := f.repo.getRecord(f.taskID)
	candidates := asList(task["google_cover_candidates"])
	if len(candidates) != 2 {
		t.Fatalf("candidates = %v", candidates)
	}
	first := asMap(candidates[0])
	second := asMap(candidates[1])
	if stringOf(first["id"]) != "image-1" || stringOf(first["image_url"]) != "https://img.example/good.jpg" || stringOf(first["source"]) != "dmm" || stringOf(first["title"]) != "ABC-123 cover" {
		t.Errorf("first candidate = %v", first)
	}
	if stringOf(second["id"]) != "image-2" || stringOf(second["thumbnail_url"]) != "https://img.example/second.jpg" {
		t.Errorf("second candidate = %v", second)
	}
	if task["google_cover_search_running"] != false || stringOf(task["google_cover_search_error"]) != "" {
		t.Errorf("task search flags = %v / %v", task["google_cover_search_running"], task["google_cover_search_error"])
	}

	// Candidates listing (and the google-candidates alias) returns status/error.
	recList := f.request(t, "GET", "/api/tasks/task-1/cover/google-candidates", nil, "")
	if recList.Code != http.StatusOK {
		t.Fatalf("candidates status=%d body=%s", recList.Code, recList.Body.String())
	}
	listPayload := decodeJSONBody(t, recList)
	if listPayload["status"] != "succeeded" || listPayload["error"] != "" || len(asList(listPayload["candidates"])) != 2 {
		t.Errorf("candidates payload = %v", listPayload)
	}

	// Thumbnail proxies the candidate content (content-type kept as image/*).
	recThumb := f.request(t, "GET", "/api/tasks/task-1/cover/candidates/image-1/thumbnail", nil, "")
	if recThumb.Code != http.StatusOK || recThumb.Header().Get("Content-Type") != "image/jpeg" || recThumb.Header().Get("Cache-Control") != "private, max-age=300" {
		t.Errorf("thumbnail status=%d headers=%v", recThumb.Code, recThumb.Header())
	}
	if recThumb.Body.Len() == 0 {
		t.Errorf("thumbnail body empty")
	}
	if rec := f.request(t, "GET", "/api/tasks/task-1/cover/candidates/nope/thumbnail", nil, ""); rec.Code != http.StatusNotFound || decodeJSONBody(t, rec)["detail"] != "候选封面不存在" {
		t.Errorf("missing candidate = %d %s", rec.Code, rec.Body.String())
	}
	task = f.repo.getRecord(f.taskID)
	task["google_cover_candidates"] = []any{map[string]any{"id": "image-err", "image_url": "https://img.example/broken.jpg", "thumbnail_url": "https://img.example/broken.jpg", "source": "dmm"}}
	f.repo.setRecord(f.taskID, task)
	if rec := f.request(t, "GET", "/api/tasks/task-1/cover/candidates/image-err/thumbnail", nil, ""); rec.Code != http.StatusBadGateway || decodeJSONBody(t, rec)["detail"] != "候选封面预览下载失败" {
		t.Errorf("failed thumbnail = %d %s", rec.Code, rec.Body.String())
	}

	// Select downloads the candidate to the poster destination and persists.
	task = f.repo.getRecord(f.taskID)
	task["google_cover_candidates"] = candidates
	f.repo.setRecord(f.taskID, task)
	recSel := f.request(t, "POST", "/api/tasks/task-1/cover/select", []byte(`{"candidate_id":"image-1"}`), "application/json")
	if recSel.Code != http.StatusOK || decodeJSONBody(t, recSel)["ok"] != true {
		t.Fatalf("select status=%d body=%s", recSel.Code, recSel.Body.String())
	}
	waitFor(t, 2*time.Second, func() bool {
		item := f.repo.getRecord(f.taskID)
		return stringOf(item["google_cover_search_status"]) == "selected" && item["google_cover_search_running"] == false
	}, "cover select result")
	selectedTask := f.repo.getRecord(f.taskID)
	posterOut := filepath.Join(f.saveDir, "poster.jpg")
	if stringOf(asMap(selectedTask["image_output"])["poster_file"]) != posterOut {
		t.Errorf("poster_file = %v", asMap(selectedTask["image_output"])["poster_file"])
	}
	if stringOf(selectedTask["google_cover_selected_id"]) != "image-1" || len(asList(selectedTask["google_cover_candidates"])) != 0 {
		t.Errorf("selected task = %v", selectedTask)
	}
	content, err := os.ReadFile(posterOut)
	if err != nil {
		t.Fatalf("poster not written: %v", err)
	}
	cfg, _, err := imaging.DecodeConfigBytes(content)
	if err != nil || cfg.Width != 1280 || cfg.Height != 720 {
		t.Errorf("selected poster dims = %dx%d err=%v", cfg.Width, cfg.Height, err)
	}
	if rec := f.request(t, "POST", "/api/tasks/task-1/cover/search", nil, ""); rec.Code != http.StatusBadRequest || decodeJSONBody(t, rec)["detail"] != "任务不存在、封面已存在，或爬虫封面搜索正在进行" {
		t.Errorf("search with existing cover = %d %s", rec.Code, rec.Body.String())
	}
	if rec := f.request(t, "POST", "/api/tasks/task-1/cover/select", []byte(`{"candidate_id":"image-1"}`), "application/json"); rec.Code != http.StatusBadRequest || decodeJSONBody(t, rec)["detail"] != "封面候选项无效或下载正在进行" {
		t.Errorf("select with existing cover = %d %s", rec.Code, rec.Body.String())
	}
}

func TestCoverSearchGateWhenMissingDvdidAndNoSearcher(t *testing.T) {
	f := fixtureNoCover(t)
	// No searcher configured: the background job reports the Python failure status.
	rec := f.request(t, "POST", "/api/tasks/task-1/cover/search", nil, "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("search status=%d body=%s", rec.Code, rec.Body.String())
	}
	waitFor(t, 2*time.Second, func() bool {
		return stringOf(f.repo.getRecord(f.taskID)["google_cover_search_status"]) == "failed"
	}, "failed search")
	task := f.repo.getRecord(f.taskID)
	if stringOf(task["google_cover_search_error"]) != "已配置爬虫未返回可下载封面，请查看任务日志" {
		t.Errorf("search error = %v", task["google_cover_search_error"])
	}
	if task["google_cover_search_running"] != false {
		t.Errorf("running flag must be cleared")
	}
	lines := stringList(task["log_tail"])
	if len(lines) == 0 || !regexpMatch(lines[len(lines)-1], "爬虫搜索封面失败：") {
		t.Errorf("log = %v", lines)
	}

	// Missing number: query extraction fails before calling the searcher.
	g := fixtureNoCover(t)
	task = g.repo.getRecord(g.taskID)
	task["progress"] = map[string]any{"metadata": map[string]any{}}
	task["input_directory"] = g.saveDir
	task["file_name"] = "unrelated.mp4"
	task["name"] = "unrelated.mp4"
	g.repo.setRecord(g.taskID, task)
	rec2 := g.request(t, "POST", "/api/tasks/task-1/cover/google-search", nil, "")
	if rec2.Code != http.StatusAccepted {
		t.Fatalf("search2 status=%d", rec2.Code)
	}
	waitFor(t, 2*time.Second, func() bool {
		return stringOf(g.repo.getRecord(g.taskID)["google_cover_search_status"]) == "failed"
	}, "failed search without dvdid")
	lines = stringList(g.repo.getRecord(g.taskID)["log_tail"])
	if len(lines) == 0 || !regexpMatch(lines[len(lines)-1], "未能从任务中识别影片番号") {
		t.Errorf("logs = %v", lines)
	}
}

func regexpMatch(value, substr string) bool {
	return len(substr) == 0 || (len(value) >= len(substr) && (func() bool {
		for i := 0; i+len(substr) <= len(value); i++ {
			if value[i:i+len(substr)] == substr {
				return true
			}
		}
		return false
	})())
}

func TestCoverUploadAndT66yThumbnailPoster(t *testing.T) {
	f := fixtureNoCover(t)
	content := jpegBytes(t, 800, 600, color.NRGBA{R: 30, G: 60, B: 200, A: 255})
	body, contentType := multipartBody(t, "file", "cover.jpg", content)
	rec := f.request(t, "POST", "/api/tasks/task-1/cover/upload", body, contentType)
	if rec.Code != http.StatusOK || decodeJSONBody(t, rec)["ok"] != true {
		t.Fatalf("upload status=%d body=%s", rec.Code, rec.Body.String())
	}
	posterOut := filepath.Join(f.saveDir, "poster.jpg")
	if !fileExists(posterOut) {
		t.Fatalf("uploaded poster not written at %s", posterOut)
	}
	task := f.repo.getRecord(f.taskID)
	if stringOf(task["google_cover_search_status"]) != "selected" || len(asList(task["google_cover_candidates"])) != 0 {
		t.Errorf("upload task = %v", task)
	}
	if got := stringOf(asMap(task["image_output"])["poster_file"]); got != posterOut {
		t.Errorf("poster_file = %q", got)
	}
	lines := stringList(task["log_tail"])
	if len(lines) == 0 || !regexpMatch(lines[len(lines)-1], "本机浏览器选择的封面已保存："+posterOut) {
		t.Errorf("upload log = %v", lines)
	}
	if rec2 := f.request(t, "POST", "/api/tasks/task-1/cover/upload", body, contentType); rec2.Code != http.StatusBadRequest || decodeJSONBody(t, rec2)["detail"] != "封面文件无效、过大，或该任务已有封面" {
		t.Errorf("second upload = %d %s", rec2.Code, rec2.Body.String())
	}

	// t66y thumbnails are cropped/re-encoded into the 378x538 poster.
	g := fixtureNoCover(t)
	fetcher := &fakeFetcher{responses: map[string]fakeFetchResponse{}}
	fetcher.set("https://img.example/t66y.jpg", jpegBytes(t, 800, 300, color.NRGBA{R: 150, G: 100, B: 50, A: 255}), "image/jpeg")
	g.service.deps.Fetcher = fetcher
	task = g.repo.getRecord(g.taskID)
	task["google_cover_candidates"] = []any{map[string]any{"id": "image-t", "image_url": "https://img.example/t66y.jpg", "thumbnail_url": "https://img.example/t66y.jpg", "source": "t66y"}}
	g.repo.setRecord(g.taskID, task)
	recT := g.request(t, "GET", "/api/tasks/task-1/cover/candidates/image-t/thumbnail", nil, "")
	if recT.Code != http.StatusOK {
		t.Fatalf("t66y thumbnail status=%d body=%s", recT.Code, recT.Body.String())
	}
	cfg, _, err := imaging.DecodeConfigBytes(recT.Body.Bytes())
	if err != nil || cfg.Width != 378 || cfg.Height != 538 {
		t.Errorf("t66y preview dims = %dx%d err=%v", cfg.Width, cfg.Height, err)
	}
}

func TestArtworkPutDeleteAndOverrideList(t *testing.T) {
	f := newTestFixture(t)
	original, _ := os.ReadFile(f.poster)
	content := jpegBytes(t, 640, 480, color.NRGBA{R: 10, G: 110, B: 190, A: 255})
	body, contentType := multipartBody(t, "file", "new.jpg", content)

	rec := f.request(t, "PUT", "/api/tasks/task-1/artwork/cover/0", body, contentType)
	if rec.Code != http.StatusOK || decodeJSONBody(t, rec)["ok"] != true {
		t.Fatalf("artwork PUT status=%d body=%s", rec.Code, rec.Body.String())
	}
	replaced, _ := os.ReadFile(f.poster)
	if string(replaced) == string(original) {
		t.Errorf("poster bytes should change after replace")
	}
	cfg, _, err := imaging.DecodeConfigBytes(replaced)
	if err != nil || cfg.Width != 640 || cfg.Height != 480 {
		t.Errorf("replaced poster dims = %dx%d err=%v", cfg.Width, cfg.Height, err)
	}
	backups, _ := os.ReadDir(filepath.Join(f.saveDir, ".javsp-artwork-backup"))
	if len(backups) != 1 {
		t.Errorf("backup count = %d, want 1", len(backups))
	}
	task := f.repo.getRecord(f.taskID)
	override := asMap(task["artwork_override"])
	if list := asList(override["cover"]); len(list) != 1 || stringOf(list[0]) != f.poster {
		t.Errorf("artwork_override.cover = %v", override["cover"])
	}

	// Append a new fanart image with index=-1.
	appendBody, appendType := multipartBody(t, "file", "manual.jpg", jpegBytes(t, 500, 300, color.NRGBA{R: 220, G: 30, B: 30, A: 255}))
	recAdd := f.request(t, "PUT", "/api/tasks/task-1/artwork/fanart/-1", appendBody, appendType)
	if recAdd.Code != http.StatusOK {
		t.Fatalf("artwork append status=%d body=%s", recAdd.Code, recAdd.Body.String())
	}
	task = f.repo.getRecord(f.taskID)
	fanartList := asList(asMap(task["artwork_override"])["fanart"])
	if len(fanartList) != 2 {
		t.Fatalf("fanart override list = %v", fanartList)
	}
	added := stringOf(fanartList[1])
	if !fileExists(added) || !regexpMatch(filepath.Base(added), "manual-") || filepath.Dir(added) != filepath.Join(f.saveDir, "extrafanart") {
		t.Errorf("appended fanart = %q", added)
	}

	// Delete cover/0 moves it into the hidden backup folder and empties the list.
	recDel := f.request(t, "DELETE", "/api/tasks/task-1/artwork/cover/0", nil, "")
	if recDel.Code != http.StatusOK || decodeJSONBody(t, recDel)["ok"] != true {
		t.Fatalf("artwork DELETE status=%d body=%s", recDel.Code, recDel.Body.String())
	}
	if fileExists(f.poster) {
		t.Errorf("deleted poster still exists")
	}
	backups, _ = os.ReadDir(filepath.Join(f.saveDir, ".javsp-artwork-backup"))
	if len(backups) != 2 {
		t.Errorf("backup count after delete = %d, want 2", len(backups))
	}
	task = f.repo.getRecord(f.taskID)
	if list := asList(asMap(task["artwork_override"])["cover"]); len(list) != 0 {
		t.Errorf("cover override after delete = %v", list)
	}
	if intOf(task["cover_count"], -1) != 0 {
		t.Errorf("cover_count = %v", task["cover_count"])
	}

	// Invalid positions and missing multipart keep the Python errors.
	badBody, badType := multipartBody(t, "file", "new.jpg", content)
	if rec := f.request(t, "PUT", "/api/tasks/task-1/artwork/cover/9", badBody, badType); rec.Code != http.StatusBadRequest || decodeJSONBody(t, rec)["detail"] != "图片保存失败，请确认文件格式、影片状态及媒体库写入权限" {
		t.Errorf("invalid artwork index = %d %s", rec.Code, rec.Body.String())
	}
	if rec := f.request(t, "DELETE", "/api/tasks/task-1/artwork/cover/-1", nil, ""); rec.Code != http.StatusBadRequest || decodeJSONBody(t, rec)["detail"] != "图片删除失败，请刷新后重试并确认写入权限" {
		t.Errorf("invalid delete index = %d %s", rec.Code, rec.Body.String())
	}
	if rec := f.request(t, "PUT", "/api/tasks/task-1/artwork/cover/0", []byte("x"), "application/json"); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("missing multipart status = %d", rec.Code)
	}
}
