package artwork

import (
	"image/color"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"javsp-go/internal/imaging"
)

func TestCoverEditInfoPreparedPreview(t *testing.T) {
	f := newTestFixture(t)
	// Short landscape poster triggers the 800x538 editing canvas.
	writeJPEGFile(t, f.poster, 800, 400, color.NRGBA{R: 120, G: 60, B: 200, A: 255})

	rec := f.request(t, "GET", "/api/tasks/task-1/cover/edit", nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("cover/edit status=%d body=%s", rec.Code, rec.Body.String())
	}
	info := decodeJSONBody(t, rec)
	if info["editable"] != true || info["source"] != "local" || info["source_label"] != "本地文件" {
		t.Errorf("info editable/source = %v/%v/%v", info["editable"], info["source"], info["source_label"])
	}
	if intOf(info["width"], 0) != 800 || intOf(info["height"], 0) != 538 {
		t.Errorf("canvas size = %vx%v, want 800x538", info["width"], info["height"])
	}
	if intOf(info["original_width"], 0) != 800 || intOf(info["original_height"], 0) != 400 {
		t.Errorf("original size = %vx%v, want 800x400", info["original_width"], info["original_height"])
	}
	if info["target_mode"] != "fixed_width" || intOf(info["target_value"], 0) != 378 {
		t.Errorf("poster policy = %v/%v", info["target_mode"], info["target_value"])
	}
	if info["manual"] != false || info["backup"] != false || info["fanart_available"] != true {
		t.Errorf("flags manual=%v backup=%v fanart=%v", info["manual"], info["backup"], info["fanart_available"])
	}
	urls := asMap(info["urls"])
	if _, ok := urls["edit"]; !ok {
		t.Errorf("padded canvas must expose urls.edit: %v", urls)
	}
	if got := stringOf(urls["cover"]); !strings.HasPrefix(got, "/api/tasks/task-1/cover/0?v=") {
		t.Errorf("urls.cover = %q", got)
	}

	// Prepared canvas is JPEG 800x538 with private, no-cache.
	recP := f.request(t, "GET", "/api/tasks/task-1/cover/edit/prepared", nil, "")
	if recP.Code != http.StatusOK || recP.Header().Get("Content-Type") != "image/jpeg" || recP.Header().Get("Cache-Control") != "private, no-cache" {
		t.Fatalf("prepared status=%d headers=%v", recP.Code, recP.Header())
	}
	cfg, _, err := imaging.DecodeConfigBytes(recP.Body.Bytes())
	if err != nil || cfg.Width != 800 || cfg.Height != 538 {
		t.Errorf("prepared size = %dx%d err=%v", cfg.Width, cfg.Height, err)
	}

	// Original returns the source bytes.
	original, _ := os.ReadFile(f.poster)
	recO := f.request(t, "GET", "/api/tasks/task-1/cover/edit/original", nil, "")
	if recO.Code != http.StatusOK || recO.Body.String() != string(original) || recO.Header().Get("Content-Type") != "image/jpeg" {
		t.Errorf("original mismatch status=%d type=%s", recO.Code, recO.Header().Get("Content-Type"))
	}

	// Rotate 90° preview swaps dimensions.
	body := []byte(`{"rotation":90,"crop":{"x":0,"y":0,"width":1,"height":1},"source":"poster"}`)
	recR := f.request(t, "POST", "/api/tasks/task-1/cover/edit/rotate", body, "application/json")
	if recR.Code != http.StatusOK {
		t.Fatalf("rotate status=%d body=%s", recR.Code, recR.Body.String())
	}
	preview := decodeJSONBody(t, recR)
	if intOf(preview["width"], 0) != 538 || intOf(preview["height"], 0) != 800 {
		t.Errorf("rotated preview dims = %vx%v, want 538x800", preview["width"], preview["height"])
	}
	if intOf(preview["rotation"], -1) != 90 || preview["source"] != "poster" {
		t.Errorf("rotation/source = %v/%v", preview["rotation"], preview["source"])
	}
	if got := stringOf(preview["preview"]); !strings.HasPrefix(got, "data:image/jpeg;base64,") {
		t.Errorf("preview data URI = %.40q", got)
	}
	crop := asMap(preview["crop"])
	if crop["width"] == nil || crop["height"] == nil {
		t.Errorf("preview echoes crop: %v", crop)
	}

	// Invalid rotation is the core Chinese error; out-of-range body fields are 422.
	recBad := f.request(t, "POST", "/api/tasks/task-1/cover/edit/rotate", []byte(`{"rotation":45,"source":"poster"}`), "application/json")
	if recBad.Code != http.StatusBadRequest || decodeJSONBody(t, recBad)["detail"] != "旋转角度必须为 90° 的整数倍" {
		t.Errorf("rotation 45 = %d %s", recBad.Code, recBad.Body.String())
	}
	recRange := f.request(t, "POST", "/api/tasks/task-1/cover/edit/crop", []byte(`{"rotation":0,"crop":{"x":0,"y":0,"width":0,"height":1}}`), "application/json")
	if recRange.Code != http.StatusUnprocessableEntity {
		t.Errorf("zero crop width status = %d", recRange.Code)
	}

	// reset?source=fanart edits the fanart through the poster canvas (no pad).
	recF := f.request(t, "POST", "/api/tasks/task-1/cover/edit/reset?source=fanart", nil, "")
	if recF.Code != http.StatusOK {
		t.Fatalf("reset fanart status=%d body=%s", recF.Code, recF.Body.String())
	}
	fanPreview := decodeJSONBody(t, recF)
	if fanPreview["source"] != "fanart" {
		t.Errorf("reset fanart source = %v", fanPreview["source"])
	}
	if intOf(fanPreview["width"], 0) != 378 || intOf(fanPreview["height"], 0) != 720 {
		t.Errorf("fanart default crop = %vx%v, want 378x720", fanPreview["width"], fanPreview["height"])
	}
}

func TestCoverEditSaveRestoreMarkerBackupAndRecords(t *testing.T) {
	f := newTestFixture(t)
	originalBytes, _ := os.ReadFile(f.poster)

	body := []byte(`{"rotation":0,"crop":{"x":0,"y":0,"width":1,"height":1},"source":"poster"}`)
	rec := f.request(t, "POST", "/api/tasks/task-1/cover/edit/save", body, "application/json")
	if rec.Code != http.StatusOK {
		t.Fatalf("save status=%d body=%s", rec.Code, rec.Body.String())
	}
	result := decodeJSONBody(t, rec)
	if result["ok"] != true || result["manual"] != true || result["backup"] != true || result["source"] != "poster" {
		t.Errorf("save result = %v", result)
	}
	if intOf(result["width"], 0) != 800 || intOf(result["height"], 0) != 538 {
		t.Errorf("saved size = %vx%v", result["width"], result["height"])
	}
	if _, ok := asMap(result["manual_cover"])["enabled"]; !ok {
		t.Errorf("manual_cover missing: %v", result["manual_cover"])
	}

	marker := readJSONMap(filepath.Join(f.saveDir, coverManualMarker))
	if len(marker) == 0 {
		t.Fatalf(".javsp-manual-cover.json missing")
	}
	if stringOf(marker["backup"]) != "poster.original.jpg" || stringOf(marker["poster"]) != "poster.jpg" || stringOf(marker["source"]) != "web" {
		t.Errorf("marker = %v", marker)
	}
	if intOf(marker["width"], 0) != 800 || intOf(marker["height"], 0) != 538 || intOf(marker["original_width"], 0) != 800 {
		t.Errorf("marker dims = %v", marker)
	}
	backupBytes, err := os.ReadFile(filepath.Join(f.saveDir, "poster.original.jpg"))
	if err != nil || string(backupBytes) != string(originalBytes) {
		t.Errorf("backup file differs from original: err=%v", err)
	}
	savedTask := f.repo.getRecord(f.taskID)
	output := asMap(savedTask["image_output"])
	if stringOf(output["poster_file"]) != f.poster {
		t.Errorf("image_output.poster_file = %v", output["poster_file"])
	}
	override := asMap(savedTask["artwork_override"])
	if list := asList(override["cover"]); len(list) != 1 || stringOf(list[0]) != f.poster {
		t.Errorf("artwork_override.cover = %v", override["cover"])
	}
	if intOf(savedTask["cover_count"], 0) != 1 || savedTask["manual_cover"] == nil {
		t.Errorf("saved record cover_count/manual_cover = %v/%v", savedTask["cover_count"], savedTask["manual_cover"])
	}

	// Restore removes the marker/backup and clears manual_cover.
	recRestore := f.request(t, "POST", "/api/tasks/task-1/cover/edit/restore", nil, "")
	if recRestore.Code != http.StatusOK {
		t.Fatalf("restore status=%d body=%s", recRestore.Code, recRestore.Body.String())
	}
	restored := decodeJSONBody(t, recRestore)
	if restored["ok"] != true || restored["restored"] != true || restored["manual"] != false || restored["backup"] != false {
		t.Errorf("restore result = %v", restored)
	}
	if fileExists(filepath.Join(f.saveDir, coverManualMarker)) || fileExists(filepath.Join(f.saveDir, "poster.original.jpg")) {
		t.Errorf("restore must remove the marker and backup")
	}
	restoredTask := f.repo.getRecord(f.taskID)
	if _, has := restoredTask["manual_cover"]; has {
		t.Errorf("restore must drop manual_cover from the record")
	}
	recAgain := f.request(t, "POST", "/api/tasks/task-1/cover/edit/restore", nil, "")
	if recAgain.Code != http.StatusConflict || !strings.Contains(stringOf(decodeJSONBody(t, recAgain)["detail"]), "没有找到原图备份") {
		t.Errorf("second restore = %d %s", recAgain.Code, recAgain.Body.String())
	}
}

func TestCoverEditPNGToJPGCreatedOutputAndRestoreDeletesIt(t *testing.T) {
	f := newTestFixture(t)
	_ = os.Remove(f.poster)
	pngPoster := filepath.Join(f.saveDir, "poster.png")
	writePNGFile(t, pngPoster, 800, 538, color.NRGBA{R: 10, G: 180, B: 90, A: 255})
	task := f.repo.getRecord(f.taskID)
	asMap(task["image_output"])["poster_file"] = pngPoster
	f.repo.setRecord(f.taskID, task)

	body := []byte(`{"rotation":0,"crop":{"x":0,"y":0,"width":1,"height":1},"source":"poster"}`)
	rec := f.request(t, "POST", "/api/tasks/task-1/cover/edit/save", body, "application/json")
	if rec.Code != http.StatusOK {
		t.Fatalf("save status=%d body=%s", rec.Code, rec.Body.String())
	}
	jpgOut := filepath.Join(f.saveDir, "poster.jpg")
	if !fileExists(jpgOut) {
		t.Fatalf("PNG poster save must create poster.jpg")
	}
	marker := readJSONMap(filepath.Join(f.saveDir, coverManualMarker))
	if marker["created_output"] != true || stringOf(marker["original_poster"]) != "poster.png" || stringOf(marker["poster"]) != "poster.jpg" {
		t.Errorf("marker = %v", marker)
	}
	if !fileExists(filepath.Join(f.saveDir, "poster.original.png")) {
		t.Errorf("backup keeps the PNG suffix")
	}
	recRestore := f.request(t, "POST", "/api/tasks/task-1/cover/edit/restore", nil, "")
	if recRestore.Code != http.StatusOK {
		t.Fatalf("restore status=%d body=%s", recRestore.Code, recRestore.Body.String())
	}
	if fileExists(jpgOut) {
		t.Errorf("restore must delete the generated poster.jpg")
	}
	if !fileExists(pngPoster) {
		t.Errorf("restore must write the original poster.png back")
	}
}

func TestCoverEditErrorsWhenRunningOrNoPoster(t *testing.T) {
	f := newTestFixture(t)
	task := f.repo.getRecord(f.taskID)
	task["status"] = "running"
	f.repo.setRecord(f.taskID, task)
	rec := f.request(t, "GET", "/api/tasks/task-1/cover/edit", nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d", rec.Code)
	}
	info := decodeJSONBody(t, rec)
	if info["editable"] != false || info["reason"] != "任务仍在处理中，完成后再调整封面。" {
		t.Errorf("running info = %v", info)
	}
	recSave := f.request(t, "POST", "/api/tasks/task-1/cover/edit/save", []byte(`{"rotation":0}`), "application/json")
	if recSave.Code != http.StatusBadRequest || decodeJSONBody(t, recSave)["detail"] != "任务仍在处理中，完成后再调整封面。" {
		t.Errorf("running save = %d %s", recSave.Code, recSave.Body.String())
	}

	// Missing task -> 404 影片不存在 for edit info.
	rec404 := f.request(t, "GET", "/api/tasks/nope/cover/edit", nil, "")
	if rec404.Code != http.StatusNotFound || decodeJSONBody(t, rec404)["detail"] != "影片不存在" {
		t.Errorf("missing task = %d %s", rec404.Code, rec404.Body.String())
	}
}
