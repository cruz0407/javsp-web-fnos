package artwork

import (
	"image/color"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPlaybackEndpointsWithMediaPlayback(t *testing.T) {
	f := newTestFixture(t)
	f.service.deps.Playback = &fakePlayback{
		links:    []any{map[string]any{"name": "Emby · 电影", "url": "http://emby.example/web/index.html#!/item?id=1"}},
		sessions: []any{map[string]any{"server_id": "emby", "session_id": "s1"}},
	}
	rec := f.request(t, "GET", "/api/tasks/task-1/playback", nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("playback status=%d body=%s", rec.Code, rec.Body.String())
	}
	links := asList(decodeJSONBody(t, rec)["links"])
	if len(links) != 1 || asMap(links[0])["name"] != "Emby · 电影" {
		t.Errorf("links = %v", links)
	}
	recS := f.request(t, "GET", "/api/tasks/task-1/playback/sessions", nil, "")
	if recS.Code != http.StatusOK || len(asList(decodeJSONBody(t, recS)["sessions"])) != 1 {
		t.Errorf("sessions = %d %s", recS.Code, recS.Body.String())
	}
	recSeek := f.request(t, "POST", "/api/tasks/task-1/playback/seek", []byte(`{"server_id":"emby","session_id":"s1","seconds":120}`), "application/json")
	if recSeek.Code != http.StatusOK {
		t.Fatalf("seek status=%d body=%s", recSeek.Code, recSeek.Body.String())
	}
	seekPayload := decodeJSONBody(t, recSeek)
	if seekPayload["ok"] != true || intOf(seekPayload["seconds"], -1) != 120 {
		t.Errorf("seek = %v", seekPayload)
	}
	f.service.deps.Playback = &fakePlayback{seekErr: errTest("媒体库影片匹配不唯一")}
	if rec := f.request(t, "POST", "/api/tasks/task-1/playback/seek", []byte(`{"server_id":"emby","session_id":"s1","seconds":1}`), "application/json"); rec.Code != http.StatusBadRequest || decodeJSONBody(t, rec)["detail"] != "媒体库跳转失败：媒体库影片匹配不唯一" {
		t.Errorf("seek error = %d %s", rec.Code, rec.Body.String())
	}
}

type errTest string

func (e errTest) Error() string { return string(e) }

func TestPlaybackFallbackWithoutMediaServers(t *testing.T) {
	f := newTestFixture(t)
	rec := f.request(t, "GET", "/api/tasks/task-1/playback", nil, "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("playback fallback status=%d body=%s", rec.Code, rec.Body.String())
	}
	detail := stringOf(decodeJSONBody(t, rec)["detail"])
	if !strings.HasPrefix(detail, "未在绑定媒体库中找到影片。") || !strings.Contains(detail, "飞牛影视数据库不存在") {
		t.Errorf("fallback detail = %q", detail)
	}
	recS := f.request(t, "GET", "/api/tasks/task-1/playback/sessions", nil, "")
	if recS.Code != http.StatusOK || len(asList(decodeJSONBody(t, recS)["sessions"])) != 0 {
		t.Errorf("sessions fallback = %d %s", recS.Code, recS.Body.String())
	}
	recSeek := f.request(t, "POST", "/api/tasks/task-1/playback/seek", []byte(`{"server_id":"emby","session_id":"s1","seconds":1}`), "application/json")
	if recSeek.Code != http.StatusBadRequest || decodeJSONBody(t, recSeek)["detail"] != "媒体库跳转失败：媒体库影片匹配不唯一" {
		t.Errorf("seek fallback = %d %s", recSeek.Code, recSeek.Body.String())
	}
	if rec := f.request(t, "POST", "/api/tasks/task-1/playback/seek", []byte(`{"session_id":"s1","seconds":1}`), "application/json"); rec.Code != http.StatusUnprocessableEntity || decodeJSONBody(t, rec)["detail"] != "请求参数无效：server_id" {
		t.Errorf("seek missing server = %d %s", rec.Code, rec.Body.String())
	}
	if rec := f.request(t, "POST", "/api/tasks/task-1/playback/seek", []byte(`{"server_id":"emby","session_id":"s1","seconds":9999999}`), "application/json"); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("seek out-of-range seconds = %d", rec.Code)
	}
	if rec := f.request(t, "GET", "/api/tasks/nope/playback", nil, ""); rec.Code != http.StatusNotFound || decodeJSONBody(t, rec)["detail"] != "任务不存在" {
		t.Errorf("missing playback task = %d %s", rec.Code, rec.Body.String())
	}
}

func TestRestoreFilesMoveAndHardlink(t *testing.T) {
	// Move mode: organized file moves back to the missing original path.
	f := newTestFixture(t)
	outDir := filepath.Join(f.dir, "out")
	origPath := filepath.Join(f.dir, "original", "film.mkv")
	organized := filepath.Join(outDir, "film.mkv")
	poster := filepath.Join(outDir, "poster.jpg")
	still := filepath.Join(outDir, "extrafanart", "1.jpg")
	touchFile(t, organized, "organized-bytes")
	writeJPEGFile(t, poster, 100, 150, color.NRGBA{R: 1, G: 2, B: 3, A: 255})
	writeJPEGFile(t, still, 100, 60, color.NRGBA{R: 4, G: 5, B: 6, A: 255})
	f.repo.setRecord(f.taskID, map[string]any{
		"id": f.taskID, "status": "succeeded", "input_directory": origPath,
		"image_output": map[string]any{"save_dir": outDir},
		"file_organizer": map[string]any{
			"original_files":  []any{origPath},
			"organized_files": []any{organized},
			"generated_files": []any{poster, still},
		},
	})
	rec := f.request(t, "POST", "/api/tasks/task-1/restore", nil, "")
	if rec.Code != http.StatusOK || decodeJSONBody(t, rec)["ok"] != true {
		t.Fatalf("restore status=%d body=%s", rec.Code, rec.Body.String())
	}
	content, err := os.ReadFile(origPath)
	if err != nil || string(content) != "organized-bytes" {
		t.Errorf("original after restore = %q err=%v", content, err)
	}
	if fileExists(organized) || fileExists(poster) || fileExists(still) || isDir(outDir) {
		t.Errorf("generated files/folder should be removed: organized=%v poster=%v still=%v dir=%v", fileExists(organized), fileExists(poster), fileExists(still), isDir(outDir))
	}
	task := f.repo.getRecord(f.taskID)
	if stringOf(task["restored_at"]) == "" {
		t.Errorf("restored_at missing")
	}
	lines := stringList(task["log_tail"])
	if len(lines) == 0 || lines[len(lines)-1] != "已还原原始影片文件并移除本次刮削生成文件" {
		t.Errorf("restore log = %v", lines)
	}

	// Hardlink mode: original and organized share the inode; restore unlinks
	// the organized copy only.
	g := newTestFixture(t)
	outDir2 := filepath.Join(g.dir, "out2")
	orig2 := filepath.Join(g.dir, "orig2", "film.mkv")
	organized2 := filepath.Join(outDir2, "film.mkv")
	touchFile(t, orig2, "same-bytes")
	if err := os.MkdirAll(outDir2, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(orig2, organized2); err != nil {
		t.Fatalf("hardlink: %v", err)
	}
	poster2 := filepath.Join(outDir2, "poster.jpg")
	writeJPEGFile(t, poster2, 100, 150, color.NRGBA{R: 9, G: 9, B: 9, A: 255})
	g.repo.setRecord(g.taskID, map[string]any{
		"id": g.taskID, "status": "succeeded", "input_directory": orig2,
		"image_output": map[string]any{"save_dir": outDir2},
		"file_organizer": map[string]any{
			"original_files":  []any{orig2},
			"organized_files": []any{organized2},
			"generated_files": []any{poster2},
		},
	})
	recHard := g.request(t, "POST", "/api/tasks/task-1/restore", nil, "")
	if recHard.Code != http.StatusOK {
		t.Fatalf("hardlink restore status=%d body=%s", recHard.Code, recHard.Body.String())
	}
	if !fileExists(orig2) || fileExists(organized2) || fileExists(poster2) {
		t.Errorf("hardlink restore original=%v organized=%v poster=%v", fileExists(orig2), fileExists(organized2), fileExists(poster2))
	}

	// Invalid plans and running records keep the Python error message.
	h := newTestFixture(t)
	h.repo.setRecord(h.taskID, map[string]any{
		"id": h.taskID, "status": "succeeded",
		"file_organizer": map[string]any{"preexisting_output": true},
	})
	if rec := h.request(t, "POST", "/api/tasks/task-1/restore", nil, ""); rec.Code != http.StatusBadRequest || decodeJSONBody(t, rec)["detail"] != "无法还原：原文件已存在、整理后文件不存在，或任务没有完整的整理记录" {
		t.Errorf("invalid restore plan = %d %s", rec.Code, rec.Body.String())
	}
	i := newTestFixture(t)
	task = i.repo.getRecord(i.taskID)
	task["status"] = "running"
	i.repo.setRecord(i.taskID, task)
	if rec := i.request(t, "POST", "/api/tasks/task-1/restore", nil, ""); rec.Code != http.StatusBadRequest {
		t.Errorf("running restore status = %d", rec.Code)
	}
}
