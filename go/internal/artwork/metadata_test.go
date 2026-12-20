package artwork

import (
	"encoding/xml"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"javsp-go/internal/httpsrv"
)

const sampleNFO = `<?xml version="1.0" encoding="utf-8"?>
<movie>
  <title>旧标题</title>
  <plot>旧简介</plot>
  <uniqueid type="num" default="true">OLD-1</uniqueid>
  <actor>
    <name>旧演员</name>
  </actor>
  <tag>保留字段</tag>
  <set>
    <name>系列A</name>
  </set>
</movie>
`

type parsedNFO struct {
	XMLName   xml.Name `xml:"movie"`
	Title     string   `xml:"title"`
	Plot      string   `xml:"plot"`
	Publisher string   `xml:"publisher"`
	Tag       string   `xml:"tag"`
	UniqueIDs []struct {
		Type    string `xml:"type,attr"`
		Default string `xml:"default,attr"`
		Value   string `xml:",chardata"`
	} `xml:"uniqueid"`
	Actors []struct {
		Name string `xml:"name"`
	} `xml:"actor"`
	Set struct {
		Name string `xml:"name"`
	} `xml:"set"`
}

func readNFO(t *testing.T, path string) parsedNFO {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read NFO: %v", err)
	}
	var out parsedNFO
	if err := xml.Unmarshal(data, &out); err != nil {
		t.Fatalf("parse NFO: %v\n%s", err, data)
	}
	return out
}

func TestMetadataPatchWritesOverrideNFOAndManualCopy(t *testing.T) {
	f := newTestFixture(t)
	nfoPath := filepath.Join(f.saveDir, "movie.nfo")
	touchFile(t, nfoPath, sampleNFO)

	body := []byte(`{"title":"新标题","plot":"新简介","actress":["演员甲","演员乙"],"dvdid":"NEW-123","publisher":"片商","apply_to_folder":true}`)
	rec := f.request(t, "PATCH", "/api/tasks/task-1/metadata", body, "application/json")
	if rec.Code != http.StatusOK {
		t.Fatalf("metadata status=%d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeJSONBody(t, rec)
	if payload["ok"] != true || stringOf(payload["nfo_path"]) != nfoPath {
		t.Errorf("payload ok/nfo_path = %v/%v", payload["ok"], payload["nfo_path"])
	}
	metadata := asMap(payload["metadata"])
	if metadata["title"] != "新标题" || metadata["plot"] != "新简介" || metadata["dvdid"] != "NEW-123" || metadata["publisher"] != "片商" {
		t.Errorf("metadata = %v", metadata)
	}
	actress := asList(metadata["actress"])
	if len(actress) != 2 || stringOf(actress[0]) != "演员甲" || stringOf(actress[1]) != "演员乙" {
		t.Errorf("actress = %v", actress)
	}
	nfo := readNFO(t, nfoPath)
	if nfo.Title != "新标题" || nfo.Plot != "新简介" || nfo.Publisher != "片商" || nfo.Tag != "保留字段" || nfo.Set.Name != "系列A" {
		t.Errorf("nfo = %+v", nfo)
	}
	if len(nfo.UniqueIDs) != 1 || nfo.UniqueIDs[0].Type != "num" || nfo.UniqueIDs[0].Value != "NEW-123" || nfo.UniqueIDs[0].Default != "true" {
		t.Errorf("uniqueid = %+v", nfo.UniqueIDs)
	}
	if len(nfo.Actors) != 2 || nfo.Actors[0].Name != "演员甲" || nfo.Actors[1].Name != "演员乙" {
		t.Errorf("actors = %+v", nfo.Actors)
	}
	task := f.repo.getRecord(f.taskID)
	override := asMap(task["metadata_override"])
	if override["title"] != "新标题" || override["plot"] != "新简介" || override["dvdid"] != "NEW-123" {
		t.Errorf("task override = %v", override)
	}
	lines := stringList(task["log_tail"])
	if len(lines) == 0 || lines[len(lines)-1] != "已手动更新影片资料并同步 NFO："+nfoPath {
		t.Errorf("log = %v", lines)
	}
	manual := readJSONMap(filepath.Join(f.dataDir, "manual-copy.json"))
	entry := asMap(manual["NEW-123"])
	if entry["title"] != "新标题" || entry["plot"] != "新简介" || stringOf(entry["updated_at"]) == "" {
		t.Errorf("manual-copy.json = %v", manual)
	}

	// A partial edit keeps the other saved override fields and does not write the NFO.
	rec2 := f.request(t, "PATCH", "/api/tasks/task-1/metadata", []byte(`{"plot":"再改简介"}`), "application/json")
	if rec2.Code != http.StatusOK {
		t.Fatalf("partial metadata status=%d body=%s", rec2.Code, rec2.Body.String())
	}
	payload2 := decodeJSONBody(t, rec2)
	if stringOf(payload2["nfo_path"]) != "" {
		t.Errorf("apply_to_folder=false must not write NFO, got %v", payload2["nfo_path"])
	}
	metadata2 := asMap(payload2["metadata"])
	if metadata2["title"] != "新标题" || metadata2["plot"] != "再改简介" || metadata2["dvdid"] != "NEW-123" {
		t.Errorf("partial metadata = %v", metadata2)
	}
	if got := readNFO(t, nfoPath).Plot; got != "新简介" {
		t.Errorf("NFO should still hold the previously written plot, got %q", got)
	}
	manual = readJSONMap(filepath.Join(f.dataDir, "manual-copy.json"))
	if asMap(manual["NEW-123"])["plot"] != "再改简介" || asMap(manual["NEW-123"])["title"] != "新标题" {
		t.Errorf("manual-copy after partial = %v", manual)
	}

	// Running tasks are rejected.
	task = f.repo.getRecord(f.taskID)
	task["status"] = "running"
	f.repo.setRecord(f.taskID, task)
	if rec := f.request(t, "PATCH", "/api/tasks/task-1/metadata", []byte(`{"title":"x"}`), "application/json"); rec.Code != http.StatusBadRequest || decodeJSONBody(t, rec)["detail"] != "任务不存在，或任务仍在运行中" {
		t.Errorf("running metadata = %d %s", rec.Code, rec.Body.String())
	}
	if rec := f.request(t, "PATCH", "/api/tasks/task-1/metadata", []byte(`{"title":"`+strings.Repeat("长", 1001)+`"}`), "application/json"); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("long title status = %d", rec.Code)
	}
}

func TestMetadataPartialEditPreservesNFOActorsAndFields(t *testing.T) {
	f := newTestFixture(t)
	nfoPath := filepath.Join(f.saveDir, "movie.nfo")
	touchFile(t, nfoPath, sampleNFO)

	rec := f.request(t, "PATCH", "/api/tasks/task-1/metadata", []byte(`{"title":"新标题","apply_to_folder":true}`), "application/json")
	if rec.Code != http.StatusOK {
		t.Fatalf("partial metadata status=%d body=%s", rec.Code, rec.Body.String())
	}
	nfo := readNFO(t, nfoPath)
	if nfo.Title != "新标题" || nfo.Plot != "旧简介" || nfo.Tag != "保留字段" || nfo.Set.Name != "系列A" {
		t.Errorf("partial edit NFO = %+v", nfo)
	}
	if len(nfo.Actors) != 1 || nfo.Actors[0].Name != "旧演员" {
		t.Errorf("partial edit actors = %+v", nfo.Actors)
	}
	if len(nfo.UniqueIDs) != 1 || nfo.UniqueIDs[0].Value != "OLD-1" {
		t.Errorf("partial edit uniqueid = %+v", nfo.UniqueIDs)
	}
}

func TestMetadataActorBackfillUpdatesNFOAndLibraryRecord(t *testing.T) {
	f := newTestFixture(t)
	nfoPath := filepath.Join(f.saveDir, "movie.nfo")
	touchFile(t, nfoPath, sampleNFO)

	rec := f.request(t, "PATCH", "/api/tasks/task-1/metadata", []byte(`{"actress":["演员甲","演员乙"],"apply_to_folder":true}`), "application/json")
	if rec.Code != http.StatusOK {
		t.Fatalf("actor backfill status=%d body=%s", rec.Code, rec.Body.String())
	}
	nfo := readNFO(t, nfoPath)
	if len(nfo.Actors) != 2 || nfo.Actors[0].Name != "演员甲" || nfo.Actors[1].Name != "演员乙" {
		t.Errorf("actor backfill actors = %+v", nfo.Actors)
	}
	if nfo.Title != "旧标题" || nfo.Plot != "旧简介" || nfo.Tag != "保留字段" {
		t.Errorf("actor backfill NFO changed other fields = %+v", nfo)
	}

	// A durable library record without a live task row can take the same safe
	// backfill and exposes the new actress in its stored progress metadata.
	g := newTestFixture(t)
	delete(g.repo.records, g.taskID)
	catalogNFO := filepath.Join(g.saveDir, "movie.nfo")
	touchFile(t, catalogNFO, sampleNFO)
	g.repo.setCatalog("library-1", map[string]any{
		"id": "library-1", "status": "succeeded", "task_type": "scrape",
		"input_directory": g.video, "title": "旧标题",
		"image_output": map[string]any{"save_dir": g.saveDir},
		"file_organizer": map[string]any{"generated_files": []any{catalogNFO}},
		"progress": map[string]any{
			"metadata": map[string]any{"dvdid": "OLD-1", "title": "旧标题", "plot": "旧简介"},
			"output":   map[string]any{"save_dir": g.saveDir},
		},
	})
	recLib := g.request(t, "PATCH", "/api/tasks/library-1/metadata", []byte(`{"actress":["演员甲"],"apply_to_folder":true}`), "application/json")
	if recLib.Code != http.StatusOK {
		t.Fatalf("library actor backfill status=%d body=%s", recLib.Code, recLib.Body.String())
	}
	libNFO := readNFO(t, catalogNFO)
	if len(libNFO.Actors) != 1 || libNFO.Actors[0].Name != "演员甲" {
		t.Errorf("library actor backfill actors = %+v", libNFO.Actors)
	}
	if libNFO.Title != "旧标题" || libNFO.Plot != "旧简介" {
		t.Errorf("library actor backfill changed other fields = %+v", libNFO)
	}
	updated := g.repo.getCatalog("library-1")
	progress := asMap(updated["progress"])
	metadata := asMap(progress["metadata"])
	actress := asList(metadata["actress"])
	if len(actress) != 1 || stringOf(actress[0]) != "演员甲" || metadata["title"] != "旧标题" {
		t.Errorf("library progress metadata = %v", metadata)
	}
}

func TestMetadataCreatesNFOWhenMissing(t *testing.T) {
	f := newTestFixture(t)
	nfoPath := filepath.Join(f.saveDir, "film.nfo")
	task := f.repo.getRecord(f.taskID)
	task["file_organizer"] = map[string]any{"generated_files": []any{nfoPath}}
	f.repo.setRecord(f.taskID, task)
	rec := f.request(t, "PATCH", "/api/tasks/task-1/metadata", []byte(`{"title":"新建","plot":"简介","dvdid":"NEW-9","apply_to_folder":true}`), "application/json")
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	nfo := readNFO(t, nfoPath)
	if nfo.Title != "新建" || nfo.Plot != "简介" || len(nfo.UniqueIDs) != 1 || nfo.UniqueIDs[0].Value != "NEW-9" {
		t.Errorf("created nfo = %+v", nfo)
	}
}

func TestCopySaveAndFetch(t *testing.T) {
	f := newTestFixture(t)
	rec := f.request(t, "PUT", "/api/tasks/task-1/copy", []byte(`{"plot":"复制简介","original_plot":"原始日文"}`), "application/json")
	if rec.Code != http.StatusOK {
		t.Fatalf("copy save status=%d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeJSONBody(t, rec)
	if payload["ok"] != true || payload["target"] != "task" || payload["film_id"] != "task-1" || payload["dvdid"] != "ABC-123" {
		t.Errorf("copy save = %v", payload)
	}
	meta := asMap(payload["metadata"])
	if meta["plot"] != "复制简介" || stringOf(payload["nfo_path"]) == "" || stringOf(payload["nfo_error"]) != "" {
		t.Errorf("copy metadata/nfo = %v / %v / %v", meta, payload["nfo_path"], payload["nfo_error"])
	}
	nfoPath := stringOf(payload["nfo_path"])
	nfo := readNFO(t, nfoPath)
	if nfo.Plot != "复制简介" || len(nfo.UniqueIDs) != 1 || nfo.UniqueIDs[0].Value != "ABC-123" {
		t.Errorf("copy nfo = %+v", nfo)
	}
	task := f.repo.getRecord(f.taskID)
	if asMap(task["metadata_override"])["plot"] != "复制简介" {
		t.Errorf("override = %v", task["metadata_override"])
	}
	lines := stringList(task["log_tail"])
	if len(lines) == 0 || !strings.HasPrefix(lines[len(lines)-1], "已保存影片简介，NFO："+nfoPath) {
		t.Errorf("logs = %v", lines)
	}
	if rec := f.request(t, "PUT", "/api/tasks/task-1/copy", []byte(`{"plot":"  "}`), "application/json"); rec.Code != http.StatusBadRequest || decodeJSONBody(t, rec)["detail"] != "请选择要保存的简介" {
		t.Errorf("empty plot = %d %s", rec.Code, rec.Body.String())
	}

	// Library-record copy path (no live task row) updates through CatalogDiscoveryMany.
	g := newTestFixture(t)
	delete(g.repo.records, g.taskID)
	g.repo.setCatalog("library-1", map[string]any{
		"id": "library-1", "status": "succeeded", "input_directory": g.video,
		"progress": map[string]any{
			"metadata": map[string]any{"dvdid": "LIB-1", "plot": "旧"},
			"output":   map[string]any{"save_dir": g.saveDir},
		},
		"image_output": map[string]any{"save_dir": g.saveDir},
	})
	g.repo.setItem("library-1", map[string]any{"id": "library-1", "status": "succeeded"})
	recLib := g.request(t, "PUT", "/api/tasks/library-1/copy", []byte(`{"plot":"库简介"}`), "application/json")
	if recLib.Code != http.StatusOK {
		t.Fatalf("library copy status=%d body=%s", recLib.Code, recLib.Body.String())
	}
	libPayload := decodeJSONBody(t, recLib)
	if libPayload["target"] != "library" || libPayload["dvdid"] != "LIB-1" || asMap(libPayload["metadata"])["plot"] != "库简介" {
		t.Errorf("library copy = %v", libPayload)
	}
	updated := g.repo.getCatalog("library-1")
	if asMap(updated["metadata_override"])["plot"] != "库简介" {
		t.Errorf("library override = %v", updated["metadata_override"])
	}

	// copy/fetch composes the crawler result + attempts summary + engines/existing.
	h := newTestFixture(t)
	h.service.deps.Copy = &fakeCopyFetcher{
		result: map[string]any{
			"code": "ABC-123", "source": "dmm", "source_url": "https://dmm.example/x",
			"original": map[string]any{"plot": "日文简介"},
		},
		attempts: []map[string]any{
			{"source": "dmm", "label": "DMM/FANZA", "status": "success", "result": "success", "reason": "", "suggestion": ""},
		},
	}
	h.service.deps.Translate = &fakeTranslator{translated: map[string]any{"plot": "中文简介"}, used: "dummy", engines: []string{"dummy", "other"}}
	recFetch := h.request(t, "POST", "/api/tasks/task-1/copy/fetch", []byte(`{"translate":false}`), "application/json")
	if recFetch.Code != http.StatusOK {
		t.Fatalf("copy fetch status=%d body=%s", recFetch.Code, recFetch.Body.String())
	}
	fetched := decodeJSONBody(t, recFetch)
	if fetched["code"] != "ABC-123" || fetched["source"] != "dmm" || fetched["source_url"] != "https://dmm.example/x" {
		t.Errorf("fetched = %v", fetched)
	}
	if asMap(fetched["original"])["plot"] != "日文简介" || fetched["source_label"] != "DMM/FANZA" {
		t.Errorf("fetched original/source_label = %v/%v", fetched["original"], fetched["source_label"])
	}
	if list := asList(fetched["attempts"]); len(list) != 1 {
		t.Errorf("attempts = %v", fetched["attempts"])
	}
	summary := asMap(fetched["attempt_summary"])
	if summary["kind"] != "success" || intOf(summary["total"], 0) != 1 || intOf(summary["success"], 0) != 1 || summary["success_source"] != "dmm" {
		t.Errorf("attempt_summary = %v", summary)
	}
	if fetched["translated"] != nil || fetched["translation_error"] != "" || fetched["translation_engine"] != "" {
		t.Errorf("translation defaults = %v/%v/%v", fetched["translated"], fetched["translation_error"], fetched["translation_engine"])
	}
	if engines := asList(fetched["translation_engines"]); len(engines) != 2 || stringOf(engines[0]) != "dummy" {
		t.Errorf("engines = %v", engines)
	}
	existing := asMap(fetched["existing"])
	if existing["plot"] != "" || existing["manual"] != false {
		t.Errorf("existing = %v", existing)
	}

	recTrans := h.request(t, "POST", "/api/tasks/task-1/copy/fetch", []byte(`{"translate":true}`), "application/json")
	if recTrans.Code != http.StatusOK {
		t.Fatalf("translate fetch status=%d", recTrans.Code)
	}
	translated := decodeJSONBody(t, recTrans)
	if asMap(translated["translated"])["plot"] != "中文简介" || translated["translation_engine"] != "dummy" {
		t.Errorf("translated = %v", translated)
	}

	// Missing dvdid and missing fetcher.
	missing := newTestFixture(t)
	item := missing.repo.getRecord(missing.taskID)
	asMap(asMap(item["progress"])["metadata"])["dvdid"] = ""
	missing.repo.setRecord(missing.taskID, item)
	if rec := missing.request(t, "POST", "/api/tasks/task-1/copy/fetch", []byte(`{}`), "application/json"); rec.Code != http.StatusBadRequest || decodeJSONBody(t, rec)["detail"] != "影片缺少番号，无法抓取 DMM 文案" {
		t.Errorf("missing dvdid = %d %s", rec.Code, rec.Body.String())
	}
	if rec := newTestFixture(t).request(t, "POST", "/api/tasks/task-1/copy/fetch", []byte(`{}`), "application/json"); rec.Code != http.StatusBadGateway {
		t.Errorf("missing copy fetcher status = %d", rec.Code)
	}
}

func TestCollectionWriteAndLibraryDeleteRepair(t *testing.T) {
	f := newTestFixture(t)
	f.service.deps.Collection = httpsrv.NewMemoryCollection()
	rec := f.request(t, "PUT", "/api/tasks/task-1/collection", []byte(`{"manual":"collection"}`), "application/json")
	if rec.Code != http.StatusOK {
		t.Fatalf("collection status=%d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeJSONBody(t, rec)
	if payload["ok"] != true || asMap(payload["collection"])["state"] != "collection" {
		t.Errorf("collection payload = %v", payload)
	}
	rec2 := f.request(t, "POST", "/api/tasks/task-1/collection/recompute", nil, "")
	if rec2.Code != http.StatusOK || decodeJSONBody(t, rec2)["ok"] != true {
		t.Errorf("recompute = %d %s", rec2.Code, rec2.Body.String())
	}
	if rec := f.request(t, "PUT", "/api/tasks/task-1/collection", []byte(`{"manual":"bad"}`), "application/json"); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("bad manual status = %d", rec.Code)
	}
	if rec := f.request(t, "PUT", "/api/tasks/nope/collection", []byte(`{"manual":null}`), "application/json"); rec.Code != http.StatusNotFound || decodeJSONBody(t, rec)["detail"] != "影片不存在" {
		t.Errorf("missing film collection = %d %s", rec.Code, rec.Body.String())
	}

	// Library delete with the Python removed count.
	f.repo.setItem("a", map[string]any{"id": "a"})
	f.repo.setItem("b", map[string]any{"id": "b"})
	recDel := f.request(t, "POST", "/api/library/delete", []byte(`["a","missing"]`), "application/json")
	if recDel.Code != http.StatusOK || intOf(decodeJSONBody(t, recDel)["removed"], -1) != 1 {
		t.Errorf("library delete = %d %s", recDel.Code, recDel.Body.String())
	}
	if rec := f.request(t, "POST", "/api/library/delete", []byte(`{"ids":["a"]}`), "application/json"); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("non-array library delete status = %d", rec.Code)
	}

	// Library repair collapses duplicate film records (indexed- duplicate loses).
	g := newTestFixture(t)
	duplicateSummary := func(id string, updatedAt string) map[string]any {
		return map[string]any{
			"id": id, "status": "succeeded", "input_directory": g.video, "updated_at": updatedAt,
			"_video_paths": []any{g.video},
			"progress": map[string]any{
				"metadata": map[string]any{"dvdid": "ABC-123"},
				"output":   map[string]any{"save_dir": g.saveDir},
			},
		}
	}
	g.repo.setItem("indexed-1", duplicateSummary("indexed-1", "2026-01-01T00:00:00+08:00"))
	g.repo.setItem("film-2", duplicateSummary("film-2", "2026-01-02T00:00:00+08:00"))
	g.repo.setItem("film-3", map[string]any{
		"id": "film-3", "status": "succeeded", "input_directory": filepath.Join(g.dir, "other", "XYZ-9.mp4"),
		"_video_paths": []any{filepath.Join(g.dir, "other", "XYZ-9.mp4")},
		"progress":     map[string]any{"metadata": map[string]any{"dvdid": "XYZ-9"}, "output": map[string]any{"save_dir": filepath.Join(g.dir, "other")}},
	})
	recRepair := g.request(t, "POST", "/api/library/repair", nil, "")
	if recRepair.Code != http.StatusOK || intOf(decodeJSONBody(t, recRepair)["removed"], -1) != 1 {
		t.Errorf("library repair = %d %s", recRepair.Code, recRepair.Body.String())
	}
	if _, ok := g.repo.items["indexed-1"]; ok {
		t.Errorf("indexed duplicate should be removed")
	}
	if _, ok := g.repo.items["film-2"]; !ok {
		t.Errorf("non-indexed film must remain")
	}
	if _, ok := g.repo.items["film-3"]; !ok {
		t.Errorf("distinct film must remain")
	}
}
