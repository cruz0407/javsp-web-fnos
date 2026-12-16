package artwork

import (
	"crypto/sha256"
	"encoding/hex"
	"image/color"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
)

func TestFanartEditInfoPreviewSaveRestore(t *testing.T) {
	f := newTestFixture(t)

	rec := f.request(t, "GET", "/api/tasks/task-1/cover/edit/fanart", nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("fanart info status=%d body=%s", rec.Code, rec.Body.String())
	}
	info := decodeJSONBody(t, rec)
	if info["editable"] != true || info["source"] != "local" || info["source_label"] != "本地文件" {
		t.Errorf("info = %v", info)
	}
	if intOf(info["width"], 0) != 1280 || intOf(info["height"], 0) != 720 {
		t.Errorf("dims = %vx%v", info["width"], info["height"])
	}
	if math.Abs(floatOf(info["ratio"], 0)-1280.0/720.0) > 0.001 {
		t.Errorf("ratio = %v", info["ratio"])
	}
	if math.Abs(floatOf(info["suggested_ratio"], 0)-16.0/9.0) > 0.001 {
		t.Errorf("suggested_ratio = %v, want 16/9", info["suggested_ratio"])
	}
	if info["warning"] != "" || info["nonstandard"] != false || info["manual"] != false || info["backup"] != false {
		t.Errorf("flags = %v", info)
	}

	// Preview with default 3:2 crop yields 1080x720.
	recP := f.request(t, "POST", "/api/tasks/task-1/cover/edit/fanart/crop", []byte(`{"rotation":0,"ratio":1.5}`), "application/json")
	if recP.Code != http.StatusOK {
		t.Fatalf("fanart crop status=%d body=%s", recP.Code, recP.Body.String())
	}
	prev := decodeJSONBody(t, recP)
	if intOf(prev["width"], 0) != 1080 || intOf(prev["height"], 0) != 720 {
		t.Errorf("1.5 crop dims = %vx%v, want 1080x720", prev["width"], prev["height"])
	}
	if floatOf(prev["ratio"], 0) != 1.5 || prev["warning"] != "" {
		t.Errorf("preview ratio/warning = %v/%v", prev["ratio"], prev["warning"])
	}
	// 16:9 keeps the full 1280x720 source.
	recW := f.request(t, "POST", "/api/tasks/task-1/cover/edit/fanart/rotate", []byte(`{"rotation":0,"ratio":1.7777777777777777}`), "application/json")
	if recW.Code != http.StatusOK {
		t.Fatalf("fanart 16:9 status=%d body=%s", recW.Code, recW.Body.String())
	}
	wide := decodeJSONBody(t, recW)
	if intOf(wide["width"], 0) != 1280 || intOf(wide["height"], 0) != 720 {
		t.Errorf("16:9 crop dims = %vx%v", wide["width"], wide["height"])
	}

	// Out-of-range body ratio is 422; the core validator keeps the Chinese details.
	if recBad := f.request(t, "POST", "/api/tasks/task-1/cover/edit/fanart/crop", []byte(`{"rotation":0,"ratio":2.5}`), "application/json"); recBad.Code != http.StatusUnprocessableEntity {
		t.Errorf("ratio 2.5 status = %d", recBad.Code)
	}
	if _, err := validateFanartRatio(1.3); err == nil || err.Error() != "横版比例只支持 3:2 或 16:9" {
		t.Errorf("validateFanartRatio(1.3) err = %v", err)
	}
	if _, err := validateFanartRatio(3.0); err == nil || err.Error() != "横版比例需在 1.2 到 2.2 之间" {
		t.Errorf("validateFanartRatio(3.0) err = %v", err)
	}

	// Save writes the manual marker, backup, record fields, and manual source.
	originalBytes, _ := os.ReadFile(f.backdrop)
	recSave := f.request(t, "POST", "/api/tasks/task-1/cover/edit/fanart/save", []byte(`{"rotation":0,"ratio":1.7777777777777777}`), "application/json")
	if recSave.Code != http.StatusOK {
		t.Fatalf("fanart save status=%d body=%s", recSave.Code, recSave.Body.String())
	}
	saved := decodeJSONBody(t, recSave)
	if saved["ok"] != true || saved["manual"] != true || saved["backup"] != true {
		t.Errorf("saved info = %v", saved)
	}
	marker := readJSONMap(filepath.Join(f.saveDir, fanartManualMarker))
	if len(marker) == 0 || stringOf(marker["backup"]) != "fanart.original.jpg" || stringOf(marker["fanart"]) != "fanart.jpg" ||
		stringOf(marker["original_fanart"]) != "fanart.jpg" || marker["created_output"] != false || stringOf(marker["source"]) != "web" {
		t.Errorf("marker = %v", marker)
	}
	if intOf(marker["width"], 0) != 1280 || intOf(marker["height"], 0) != 720 {
		t.Errorf("marker dims = %v", marker)
	}
	backupBytes, err := os.ReadFile(filepath.Join(f.saveDir, "fanart.original.jpg"))
	if err != nil || string(backupBytes) != string(originalBytes) {
		t.Errorf("fanart backup mismatch err=%v", err)
	}
	task := f.repo.getRecord(f.taskID)
	sources := asMap(task["image_sources"])
	fanartSource := asMap(sources["fanart_source"])
	if fanartSource["kind"] != "manual" || fanartSource["manual"] != true {
		t.Errorf("manual fanart source = %v", fanartSource)
	}
	if asMap(task["fanart_source"])["kind"] != "manual" || task["manual_fanart"] == nil {
		t.Errorf("task fanart_source/manual_fanart = %v/%v", task["fanart_source"], task["manual_fanart"])
	}
	if asMap(task["image_output"])["fanart_file"] != f.backdrop {
		t.Errorf("image_output.fanart_file = %v", asMap(task["image_output"])["fanart_file"])
	}

	// Original returns the backup bytes while the manual edit is active.
	recOrig := f.request(t, "GET", "/api/tasks/task-1/cover/edit/fanart/original", nil, "")
	if recOrig.Code != http.StatusOK || recOrig.Body.String() != string(originalBytes) {
		t.Errorf("fanart original should serve backup, status=%d", recOrig.Code)
	}

	// Restore drops the marker/backup, manual marker and fanart_source.
	recRestore := f.request(t, "POST", "/api/tasks/task-1/cover/edit/fanart/restore", nil, "")
	if recRestore.Code != http.StatusOK {
		t.Fatalf("fanart restore status=%d body=%s", recRestore.Code, recRestore.Body.String())
	}
	restored := decodeJSONBody(t, recRestore)
	if restored["ok"] != true || restored["restored"] != true || restored["manual"] != false || restored["backup"] != false {
		t.Errorf("restore info = %v", restored)
	}
	if fileExists(filepath.Join(f.saveDir, fanartManualMarker)) || fileExists(filepath.Join(f.saveDir, "fanart.original.jpg")) {
		t.Errorf("restore must remove marker and backup")
	}
	restoredTask := f.repo.getRecord(f.taskID)
	if restoredTask["manual_fanart"] != nil {
		t.Errorf("restore must drop manual_fanart: %v", restoredTask["manual_fanart"])
	}
	if _, has := asMap(restoredTask["image_sources"])["fanart_source"]; has {
		t.Errorf("restore with empty previous_source must drop fanart_source")
	}
	recAgain := f.request(t, "POST", "/api/tasks/task-1/cover/edit/fanart/restore", nil, "")
	if recAgain.Code != http.StatusConflict {
		t.Errorf("second fanart restore = %d %s", recAgain.Code, recAgain.Body.String())
	}
}

func TestFanartCandidatesSelectDeselectWithFetcher(t *testing.T) {
	f := newTestFixture(t)
	fetcher := &fakeFetcher{responses: map[string]fakeFetchResponse{}}
	fetcher.set("https://img.example/cover.jpg", jpegBytes(t, 1280, 720, color.NRGBA{R: 30, G: 160, B: 90, A: 255}), "image/jpeg")
	fetcher.set("https://img.example/wide.jpg", jpegBytes(t, 500, 400, color.NRGBA{R: 90, G: 90, B: 200, A: 255}), "image/jpeg")
	f.service.deps.Fetcher = fetcher
	task := f.repo.getRecord(f.taskID)
	task["image_sources"] = map[string]any{
		"cover_urls":    []any{"https://img.example/cover.jpg", "https://img.example/broken.jpg"},
		"fanart_source": map[string]any{"url": "https://img.example/wide.jpg"},
	}
	f.repo.setRecord(f.taskID, task)

	rec := f.request(t, "GET", "/api/tasks/task-1/cover/edit/fanart/candidates", nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("candidates status=%d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeJSONBody(t, rec)
	items := asList(payload["items"])
	if len(items) != 3 {
		t.Fatalf("items = %d, want 3: %s", len(items), rec.Body.String())
	}
	first := asMap(items[0])
	second := asMap(items[1])
	third := asMap(items[2])
	tokenRe := regexp.MustCompile(`^[0-9a-f]{12}$`)
	if !tokenRe.MatchString(stringOf(first["token"])) {
		t.Errorf("token shape = %v", first["token"])
	}
	if first["standard"] != true || first["recommended"] != true || intOf(first["width"], 0) != 1280 {
		t.Errorf("best item = %v", first)
	}
	if second["standard"] != false || second["insufficient"] != true || second["recommended"] != false {
		t.Errorf("second item = %v", second)
	}
	if intOf(third["score"], 0) != -1000 || third["recommended"] != false || !regexp.MustCompile(`unexpected fetch`).MatchString(stringOf(third["reason"])) {
		t.Errorf("failed item = %v", third)
	}
	// Candidate files are cached under data/fanart-edit/<sha256(film_id)[:32]>.
	sum := sha256.Sum256([]byte(f.taskID))
	cacheFolder := filepath.Join(f.dataDir, "fanart-edit", hex.EncodeToString(sum[:])[:32])
	if !fileExists(filepath.Join(cacheFolder, "candidate-"+stringOf(first["token"])+".img")) {
		entries, _ := os.ReadDir(filepath.Join(f.dataDir, "fanart-edit"))
		t.Errorf("candidate file missing; fanart-edit entries=%v", entries)
	}

	// Select caches selected.img/selected.json and updates urls + selected block.
	token := stringOf(first["token"])
	recSel := f.request(t, "POST", "/api/tasks/task-1/cover/edit/fanart/select", []byte(`{"token":"`+token+`"}`), "application/json")
	if recSel.Code != http.StatusOK {
		t.Fatalf("select status=%d body=%s", recSel.Code, recSel.Body.String())
	}
	selectedInfo := decodeJSONBody(t, recSel)
	selected := asMap(selectedInfo["selected"])
	if stringOf(selected["token"]) != token || intOf(selected["width"], 0) != 1280 || intOf(selected["height"], 0) != 720 {
		t.Errorf("selected = %v", selected)
	}
	urls := asMap(selectedInfo["urls"])
	if got := stringOf(urls["cover"]); got != "/api/tasks/task-1/cover/edit/fanart/selected?v="+token {
		t.Errorf("selected cover url = %q", got)
	}
	if !fileExists(filepath.Join(cacheFolder, "selected.img")) || !fileExists(filepath.Join(cacheFolder, "selected.json")) {
		t.Errorf("selected cache files missing")
	}
	recBytes := f.request(t, "GET", "/api/tasks/task-1/cover/edit/fanart/selected", nil, "")
	if recBytes.Code != http.StatusOK || recBytes.Header().Get("Content-Type") != "image/jpeg" || recBytes.Body.Len() == 0 {
		t.Errorf("selected bytes status=%d type=%s", recBytes.Code, recBytes.Header().Get("Content-Type"))
	}
	// Invalid token shape is 400 from the core helper.
	recBad := f.request(t, "POST", "/api/tasks/task-1/cover/edit/fanart/select", []byte(`{"token":"zzz"}`), "application/json")
	if recBad.Code != http.StatusBadRequest || decodeJSONBody(t, recBad)["detail"] != "候选横版图编号无效" {
		t.Errorf("bad token = %d %s", recBad.Code, recBad.Body.String())
	}
	recEmpty := f.request(t, "POST", "/api/tasks/task-1/cover/edit/fanart/select", []byte(`{}`), "application/json")
	if recEmpty.Code != http.StatusBadRequest || decodeJSONBody(t, recEmpty)["detail"] != "请选择候选横版图" {
		t.Errorf("empty token = %d %s", recEmpty.Code, recEmpty.Body.String())
	}

	recDesel := f.request(t, "POST", "/api/tasks/task-1/cover/edit/fanart/deselect", nil, "")
	if recDesel.Code != http.StatusOK {
		t.Fatalf("deselect status=%d", recDesel.Code)
	}
	if asMap(decodeJSONBody(t, recDesel)["selected"]) != nil {
		t.Errorf("deselect should clear selected")
	}
	if fileExists(filepath.Join(cacheFolder, "selected.img")) {
		t.Errorf("deselect must remove selected.img")
	}
	recMissing := f.request(t, "GET", "/api/tasks/task-1/cover/edit/fanart/selected", nil, "")
	if recMissing.Code != http.StatusNotFound || decodeJSONBody(t, recMissing)["detail"] != "没有选择候选横版图" {
		t.Errorf("missing selected = %d %s", recMissing.Code, recMissing.Body.String())
	}
}

func TestFanartGeometryAndWarning(t *testing.T) {
	shape := fanartGeometry(1280, 720)
	if !shape.Accepted || !shape.Preferred || shape.Nonstandard || shape.Insufficient {
		t.Errorf("1280x720 shape = %+v", shape)
	}
	shape = fanartGeometry(500, 700)
	if shape.Accepted || !shape.Nonstandard || !shape.Insufficient || shape.Ratio >= 1 {
		t.Errorf("portrait shape = %+v", shape)
	}
	if got := fanartWarning(500, 700, 500.0/700.0); got != "源图尺寸不足（500×700）；比例 0.71 不是横版；已保留实际尺寸与比例，不会放大、拉伸或静默裁剪。" {
		t.Errorf("warning = %q", got)
	}
	if got := fanartWarning(1280, 720, 1280.0/720.0); got != "" {
		t.Errorf("standard warning = %q", got)
	}
	if kind := sourceKindURL("https://pics.dmm.co.jp/digital/video/abc/abcpl.jpg"); kind != "dmm_package" {
		t.Errorf("dmm package kind = %q", kind)
	}
	if kind := sourceKindURL("https://pics.dmm.co.jp/digital/video/abc/abc.jpg"); kind != "dmm" {
		t.Errorf("dmm kind = %q", kind)
	}
	if got := strconv.FormatFloat(round4(1.7777777777777777), 'f', -1, 64); got != "1.7778" {
		t.Errorf("round4 = %s", got)
	}
}
