package tasks

import (
	"reflect"
	"strings"
	"testing"
)

func workflowPlain(t *testing.T, item map[string]any) map[string]any {
	t.Helper()
	ordered := WorkflowFor(item)
	if ordered == nil {
		return nil
	}
	plain, _ := OrderedToPlain(ordered).(map[string]any)
	if plain == nil {
		t.Fatal("workflow is not an object")
	}
	return plain
}

func workflowNodesByID(t *testing.T, workflow map[string]any) map[string]map[string]any {
	t.Helper()
	nodes := anySlice(workflow["nodes"])
	out := make(map[string]map[string]any, len(nodes))
	for _, raw := range nodes {
		node := MapValue(raw)
		if node == nil || rawString(node, "id") == "" {
			t.Fatalf("invalid workflow node: %v", raw)
		}
		out[rawString(node, "id")] = node
	}
	return out
}

func workflowGroupIDs(workflow map[string]any) [][]string {
	groups := anySlice(workflow["groups"])
	out := make([][]string, 0, len(groups))
	for _, raw := range groups {
		group := MapValue(raw)
		if group == nil {
			continue
		}
		out = append(out, ToStrings(group["nodes"]))
	}
	return out
}

func scrapeItem(status string) map[string]any {
	return map[string]any{
		"id": "task-1", "task_type": "scrape", "status": status,
		"started_at": "2026-12-25T10:00:00+08:00", "finished_at": "",
		"preview_gap": true,
		"progress": map[string]any{
			"stages": map[string]any{
				"concurrent": map[string]any{"percent": 100, "done": 2, "total": 2},
				"summary":    map[string]any{"percent": 100, "done": 1, "total": 1},
				"images":     map[string]any{"percent": 0, "done": 0, "total": 0},
			},
			"crawlers": map[string]any{"javsp.web.javbus": "完成", "javsp.web.javdb": "完成"},
			"metadata": map[string]any{"dvdid": "ABC-123", "title": "测试影片"},
			"images": map[string]any{
				"cover_done": 0, "cover_status": "pending",
				"fanart_done": 0, "fanart_total": 0, "fanart_status": "pending",
				"failed": false, "errors": []any{},
			},
			"output": map[string]any{},
			"copy":   map[string]any{"status": "disabled"},
		},
		"preview_status": "missing", "frames_done": 0, "frames_total": 0,
		"preview_columns": 4, "preview_stage": "missing", "preview_error": "",
	}
}

func TestWorkflowScrapeRunningMapsParallelBranchesFromProgress(t *testing.T) {
	item := scrapeItem(TaskRunning)
	item["preview_status"] = "pending"
	item["progress"].(map[string]any)["images"] = map[string]any{
		"cover_status": "completed", "cover_done": 1,
		"fanart_done": 8, "fanart_total": 12, "fanart_status": "downloading",
		"failed": false, "errors": []any{},
	}
	item["progress"].(map[string]any)["stages"].(map[string]any)["images"] = map[string]any{"percent": 69, "done": 9, "total": 13}
	wf := workflowPlain(t, item)
	if wf["kind"] != "scrape" || anyInt(wf["version"]) != WorkflowVersion {
		t.Fatalf("workflow header: %v", wf)
	}
	nodes := workflowNodesByID(t, wf)
	if nodes["identify"]["state"] != WorkflowDone || nodes["metadata"]["state"] != WorkflowDone {
		t.Fatalf("identify/metadata = %v %v", nodes["identify"], nodes["metadata"])
	}
	if nodes["images"]["state"] != WorkflowRunning {
		t.Fatalf("images state = %v", nodes["images"]["state"])
	}
	progress := MapValue(nodes["images"]["progress"])
	if progress == nil || anyInt(progress["done"]) != 9 || anyInt(progress["total"]) != 13 || anyInt(progress["percent"]) != 69 {
		t.Fatalf("images progress = %v", nodes["images"]["progress"])
	}
	if !strings.Contains(nodes["images"]["detail"].(string), "封面已完成") || !strings.Contains(nodes["images"]["detail"].(string), "剧照 8/12") {
		t.Fatalf("images detail = %v", nodes["images"]["detail"])
	}
	if nodes["preview"]["state"] != WorkflowPending || nodes["preview"]["group"] != WorkflowGroupMedia {
		t.Fatalf("preview = %v", nodes["preview"])
	}
	if nodes["organize"]["state"] != WorkflowPending || nodes["complete"]["state"] != WorkflowPending {
		t.Fatalf("organize/complete = %v %v", nodes["organize"], nodes["complete"])
	}
	groups := workflowGroupIDs(wf)
	if len(groups) != 1 || len(groups[0]) != 2 || groups[0][0] != WorkflowNodeImages || groups[0][1] != WorkflowNodePreview {
		t.Fatalf("groups = %v", groups)
	}
	if wf["current"] != WorkflowNodeImages {
		t.Fatalf("current = %v", wf["current"])
	}
}

func TestWorkflowScrapeRunningPreviewShowsFramesAndCurrent(t *testing.T) {
	item := scrapeItem(TaskRunning)
	item["progress"].(map[string]any)["images"] = map[string]any{
		"cover_status": "completed", "cover_done": 1,
		"fanart_done": 3, "fanart_total": 3, "fanart_status": "completed",
		"failed": false, "errors": []any{},
	}
	item["progress"].(map[string]any)["output"] = map[string]any{"save_dir": "/media/ABC-123"}
	item["preview_status"] = "running"
	item["preview_stage"] = "extract"
	item["frames_done"] = 12
	item["frames_total"] = 40
	item["preview_columns"] = 4
	wf := workflowPlain(t, item)
	nodes := workflowNodesByID(t, wf)
	if nodes["images"]["state"] != WorkflowDone {
		t.Fatalf("images = %v", nodes["images"])
	}
	preview := nodes["preview"]
	if preview["state"] != WorkflowRunning {
		t.Fatalf("preview state = %v", preview["state"])
	}
	if anyInt(preview["frames_done"]) != 12 || anyInt(preview["frames_total"]) != 40 || anyInt(preview["columns"]) != 4 {
		t.Fatalf("preview frames = %v", preview)
	}
	if preview["detail"] != "抽帧中 12/40 帧" {
		t.Fatalf("preview detail = %v", preview["detail"])
	}
	if wf["current"] != WorkflowNodePreview {
		t.Fatalf("current = %v", wf["current"])
	}
	// Organize must wait for the parallel join even though output is recorded.
	if nodes["organize"]["state"] != WorkflowPending {
		t.Fatalf("organize should wait for preview join: %v", nodes["organize"])
	}
}

func TestWorkflowScrapeSucceededCompletesAllNodes(t *testing.T) {
	item := scrapeItem(TaskSucceeded)
	item["finished_at"] = "2026-12-25T10:01:00+08:00"
	item["progress"].(map[string]any)["images"] = map[string]any{
		"cover_status": "completed", "cover_done": 1,
		"fanart_done": 12, "fanart_total": 12, "fanart_status": "completed",
		"failed": false, "errors": []any{},
	}
	item["progress"].(map[string]any)["output"] = map[string]any{"save_dir": "/media/ABC-123"}
	item["file_organizer"] = map[string]any{"organized_files": []any{"/media/ABC-123/ABC-123.mp4"}}
	item["preview_status"] = "done"
	item["frames_done"] = 40
	item["frames_total"] = 40
	item["preview_stage"] = "done"
	wf := workflowPlain(t, item)
	nodes := workflowNodesByID(t, wf)
	for id, want := range map[string]string{
		"identify": WorkflowDone, "metadata": WorkflowDone, "images": WorkflowDone,
		"preview": WorkflowDone, "organize": WorkflowDone, "complete": WorkflowDone,
	} {
		if nodes[id]["state"] != want {
			t.Fatalf("%s state = %v want %s (%v)", id, nodes[id]["state"], want, nodes[id])
		}
	}
	if nodes["complete"]["finished_at"] != "2026-12-25T10:01:00+08:00" {
		t.Fatalf("complete finished_at = %v", nodes["complete"]["finished_at"])
	}
	if wf["current"] != WorkflowNodeComplete {
		t.Fatalf("current = %v", wf["current"])
	}
}

func TestWorkflowScrapeImageFailureIsActionableWithoutFailingTask(t *testing.T) {
	item := scrapeItem(TaskSucceeded)
	item["finished_at"] = "2026-12-25T10:01:00+08:00"
	item["image_retry_available"] = true
	item["progress"].(map[string]any)["images"] = map[string]any{
		"cover_status": "failed", "cover_done": 0,
		"fanart_done": 0, "fanart_total": 3, "fanart_status": "failed",
		"failed": true,
		"errors": []any{map[string]any{"kind": "cover", "current": nil, "error": "封面下载失败：远程服务器返回 502"}},
	}
	item["progress"].(map[string]any)["output"] = map[string]any{"save_dir": "/media/ABC-123"}
	item["preview_status"] = "done"
	wf := workflowPlain(t, item)
	nodes := workflowNodesByID(t, wf)
	images := nodes["images"]
	if images["state"] != WorkflowFailed {
		t.Fatalf("images state = %v", images["state"])
	}
	if images["retryable"] != true {
		t.Fatalf("images retryable = %v", images["retryable"])
	}
	if images["error"] != "封面：封面下载失败：远程服务器返回 502" {
		t.Fatalf("images error = %v", images["error"])
	}
	if nodes["organize"]["state"] != WorkflowDone || nodes["complete"]["state"] != WorkflowDone {
		t.Fatalf("task completion should stay truthful: %v %v", nodes["organize"], nodes["complete"])
	}
}

func TestWorkflowScrapeFailedAtMetadataMarksMetadataFailed(t *testing.T) {
	item := scrapeItem(TaskFailed)
	item["error"] = "所有数据源均未取得影片信息"
	item["preview_gap"] = true
	delete(item["progress"].(map[string]any), "metadata")
	item["progress"].(map[string]any)["stages"] = map[string]any{
		"concurrent": map[string]any{"percent": 100, "done": 1, "total": 1},
		"summary":    map[string]any{"percent": 0, "done": 0, "total": 1},
		"images":     map[string]any{"percent": 0, "done": 0, "total": 0},
	}
	item["progress"].(map[string]any)["crawlers"] = map[string]any{"javsp.web.javbus": "失败"}
	wf := workflowPlain(t, item)
	nodes := workflowNodesByID(t, wf)
	if nodes["metadata"]["state"] != WorkflowFailed || nodes["metadata"]["retryable"] != true {
		t.Fatalf("metadata = %v", nodes["metadata"])
	}
	if nodes["metadata"]["error"] != "所有数据源均未取得影片信息" {
		t.Fatalf("metadata error = %v", nodes["metadata"]["error"])
	}
	if nodes["organize"]["state"] != WorkflowPending || nodes["complete"]["state"] != WorkflowPending {
		t.Fatalf("later nodes must stay pending: %v %v", nodes["organize"], nodes["complete"])
	}
	if nodes["preview"]["state"] != WorkflowSkipped {
		t.Fatalf("preview should be skipped: %v", nodes["preview"])
	}
	if wf["current"] != WorkflowNodeMetadata {
		t.Fatalf("current = %v", wf["current"])
	}
}

func TestWorkflowScrapeCancelledMarksActiveBranchCancelled(t *testing.T) {
	item := scrapeItem(TaskCancelled)
	item["preview_status"] = "pending"
	item["progress"].(map[string]any)["images"] = map[string]any{
		"cover_status": "downloading", "cover_done": 0,
		"fanart_done": 1, "fanart_total": 5, "fanart_status": "downloading",
		"failed": false, "errors": []any{},
	}
	item["progress"].(map[string]any)["stages"].(map[string]any)["images"] = map[string]any{"percent": 17, "done": 1, "total": 6}
	wf := workflowPlain(t, item)
	nodes := workflowNodesByID(t, wf)
	if nodes["images"]["state"] != WorkflowCancelled {
		t.Fatalf("images = %v", nodes["images"])
	}
	if nodes["preview"]["state"] != WorkflowSkipped {
		t.Fatalf("preview = %v", nodes["preview"])
	}
	if nodes["organize"]["state"] != WorkflowPending || nodes["complete"]["state"] != WorkflowPending {
		t.Fatalf("organize/complete = %v %v", nodes["organize"], nodes["complete"])
	}
	if wf["current"] != WorkflowNodeImages {
		t.Fatalf("current = %v", wf["current"])
	}
}

func TestWorkflowLegacyScrapeDegradesWithoutFakeFailure(t *testing.T) {
	item := map[string]any{
		"id": "old-task", "task_type": "scrape", "status": TaskSucceeded,
		"started_at": "2026-12-01T09:00:00+08:00", "finished_at": "2026-12-01T09:01:00+08:00",
		"progress":       map[string]any{},
		"preview_status": "missing",
	}
	wf := workflowPlain(t, item)
	if wf["kind"] != "legacy" {
		t.Fatalf("kind = %v", wf["kind"])
	}
	nodes := workflowNodesByID(t, wf)
	if len(nodes) != 3 {
		t.Fatalf("legacy nodes = %v", wf["nodes"])
	}
	for id, node := range nodes {
		if node["state"] != WorkflowDone {
			t.Fatalf("legacy %s state = %v", id, node["state"])
		}
	}
	if _, hasGroups := wf["groups"]; hasGroups {
		t.Fatalf("legacy graph must not invent parallel groups: %v", wf["groups"])
	}

	failed := map[string]any{
		"id": "old-failed", "task_type": "scrape", "status": TaskFailed,
		"error": "旧任务失败原因", "progress": map[string]any{},
		"preview_status": "missing",
	}
	failedWorkflow := workflowPlain(t, failed)
	failedNodes := workflowNodesByID(t, failedWorkflow)
	if failedNodes["process"]["state"] != WorkflowFailed || failedNodes["process"]["error"] != "旧任务失败原因" {
		t.Fatalf("legacy failed node = %v", failedNodes["process"])
	}
	if failedWorkflow["current"] != "process" {
		t.Fatalf("legacy current = %v", failedWorkflow["current"])
	}
}

func TestWorkflowSkipsScanGapAndMediaRows(t *testing.T) {
	for _, taskType := range []string{"scan", "gap", "media"} {
		item := map[string]any{"id": "x", "task_type": taskType, "status": TaskRunning}
		if got := WorkflowFor(item); got != nil {
			t.Fatalf("%s row must not carry a film workflow: %v", taskType, got)
		}
	}
}

func TestWorkflowCopyTaskRunsPreviewInParallel(t *testing.T) {
	item := map[string]any{
		"id": "copy-1", "task_type": "copy", "status": TaskRunning,
		"started_at": "2026-12-25T10:00:00+08:00", "preview_gap": true,
		"progress": map[string]any{
			"copy": map[string]any{"status": "running", "attempts": []any{}},
		},
		"preview_status": "running", "preview_stage": "extract",
		"frames_done": 4, "frames_total": 40, "preview_columns": 4,
	}
	wf := workflowPlain(t, item)
	if wf["kind"] != "copy" {
		t.Fatalf("kind = %v", wf["kind"])
	}
	nodes := workflowNodesByID(t, wf)
	if nodes["identify"]["state"] != WorkflowDone {
		t.Fatalf("identify = %v", nodes["identify"])
	}
	if nodes["copy"]["state"] != WorkflowRunning || nodes["copy"]["group"] != WorkflowGroupMedia {
		t.Fatalf("copy branch = %v", nodes["copy"])
	}
	if nodes["preview"]["state"] != WorkflowRunning || nodes["preview"]["group"] != WorkflowGroupMedia {
		t.Fatalf("preview branch = %v", nodes["preview"])
	}
	groups := workflowGroupIDs(wf)
	if len(groups) != 1 || len(groups[0]) != 2 || groups[0][0] != WorkflowNodeCopy || groups[0][1] != WorkflowNodePreview {
		t.Fatalf("groups = %v", groups)
	}
	if nodes["complete"]["state"] != WorkflowPending || wf["current"] != WorkflowNodeCopy {
		t.Fatalf("complete/current = %v %v", nodes["complete"], wf["current"])
	}

	item["status"] = TaskSucceeded
	item["progress"].(map[string]any)["copy"] = map[string]any{"status": "success", "source": "dmm"}
	item["preview_status"] = "done"
	item["preview_stage"] = "done"
	done := workflowPlain(t, item)
	doneNodes := workflowNodesByID(t, done)
	if doneNodes["copy"]["state"] != WorkflowDone || doneNodes["preview"]["state"] != WorkflowDone || doneNodes["complete"]["state"] != WorkflowDone {
		t.Fatalf("succeeded copy nodes = %v", doneNodes)
	}
	if done["current"] != WorkflowNodeComplete {
		t.Fatalf("succeeded current = %v", done["current"])
	}
}

func TestWorkflowOldCopyTaskOmitsUnrecordedPreviewBranch(t *testing.T) {
	item := map[string]any{
		"id": "old-copy", "task_type": "copy", "status": TaskSucceeded,
		"progress": map[string]any{
			"copy": map[string]any{"status": "success"},
		},
		"preview_status": "missing",
	}
	wf := workflowPlain(t, item)
	nodes := workflowNodesByID(t, wf)
	if _, exists := nodes["preview"]; exists {
		t.Fatalf("legacy copy task must not invent a preview branch: %v", wf["nodes"])
	}
	if _, hasGroups := wf["groups"]; hasGroups {
		t.Fatalf("legacy copy task must not show a parallel group: %v", wf["groups"])
	}
	if nodes["copy"]["state"] != WorkflowDone || nodes["complete"]["state"] != WorkflowDone {
		t.Fatalf("legacy copy nodes = %v", nodes)
	}
}

func TestWorkflowArtworkRepairShowsImagesAndPreviewParallel(t *testing.T) {
	item := map[string]any{
		"id": "repair-1", "task_type": "artwork_repair", "status": TaskRunning,
		"started_at": "2026-12-25T10:00:00+08:00", "preview_gap": true,
		"progress":       map[string]any{},
		"preview_status": "running", "preview_stage": "extract",
		"frames_done": 8, "frames_total": 40, "preview_columns": 4,
	}
	wf := workflowPlain(t, item)
	if wf["kind"] != "artwork_repair" {
		t.Fatalf("kind = %v", wf["kind"])
	}
	nodes := workflowNodesByID(t, wf)
	artwork := nodes["artwork"]
	preview := nodes["preview"]
	if artwork["state"] != WorkflowRunning || preview["state"] != WorkflowRunning {
		t.Fatalf("artwork/preview = %v %v", artwork, preview)
	}
	if artwork["group"] != WorkflowGroupMedia || preview["group"] != WorkflowGroupMedia {
		t.Fatalf("parallel groups missing: %v %v", artwork, preview)
	}
	groups := workflowGroupIDs(wf)
	if len(groups) != 1 || len(groups[0]) != 2 || groups[0][0] != WorkflowNodeArtwork || groups[0][1] != WorkflowNodePreview {
		t.Fatalf("groups = %v", groups)
	}
}

func TestWorkflowActorBackfillMapsOutcomeAndPreview(t *testing.T) {
	item := map[string]any{
		"id": "actor-1", "task_type": "actor_backfill", "status": TaskSucceeded,
		"preview_gap":    true,
		"actor_backfill": map[string]any{"status": "filled", "actress_count": 2, "records_updated": 1},
		"progress":       map[string]any{},
		"preview_status": "done", "frames_done": 40, "frames_total": 40,
	}
	wf := workflowPlain(t, item)
	nodes := workflowNodesByID(t, wf)
	if nodes["actor"]["state"] != WorkflowDone || !strings.Contains(nodes["actor"]["detail"].(string), "2 位演员") {
		t.Fatalf("actor = %v", nodes["actor"])
	}
	if nodes["preview"]["state"] != WorkflowDone || nodes["complete"]["state"] != WorkflowDone {
		t.Fatalf("preview/complete = %v %v", nodes["preview"], nodes["complete"])
	}

	skipped := map[string]any{
		"id": "actor-2", "task_type": "actor_backfill", "status": TaskSucceeded,
		"preview_gap":    false,
		"actor_backfill": map[string]any{"status": "skipped", "reason": "NFO 已有演员"},
		"progress":       map[string]any{},
		"preview_status": "missing",
	}
	skippedWorkflow := workflowPlain(t, skipped)
	skippedNodes := workflowNodesByID(t, skippedWorkflow)
	if skippedNodes["actor"]["state"] != WorkflowSkipped || skippedNodes["actor"]["detail"] != "NFO 已有演员" {
		t.Fatalf("skipped actor = %v", skippedNodes["actor"])
	}
	if skippedNodes["preview"]["state"] != WorkflowSkipped {
		t.Fatalf("preview_gap=false preview state = %v", skippedNodes["preview"]["state"])
	}
}

func TestWorkflowPreviewTaskMapsStateAndFailure(t *testing.T) {
	item := map[string]any{
		"id": "preview-1", "task_type": "preview", "status": TaskSucceeded,
		"progress":       map[string]any{},
		"preview_status": "done", "frames_done": 40, "frames_total": 40,
	}
	wf := workflowPlain(t, item)
	nodes := workflowNodesByID(t, wf)
	if nodes["preview"]["state"] != WorkflowDone || nodes["complete"]["state"] != WorkflowDone {
		t.Fatalf("preview task = %v", nodes)
	}

	failed := map[string]any{
		"id": "preview-2", "task_type": "preview", "status": TaskFailed,
		"error":          "无法读取视频信息：文件不可解码",
		"progress":       map[string]any{},
		"preview_status": "failed", "preview_error": "无法读取视频信息：文件不可解码",
	}
	failedWf := workflowPlain(t, failed)
	failedNodes := workflowNodesByID(t, failedWf)
	if failedNodes["preview"]["state"] != WorkflowFailed || failedNodes["preview"]["retryable"] != true {
		t.Fatalf("failed preview node = %v", failedNodes["preview"])
	}
	if failedNodes["preview"]["error"] != "无法读取视频信息：文件不可解码" {
		t.Fatalf("preview error = %v", failedNodes["preview"]["error"])
	}
	if failedWf["current"] != WorkflowNodePreview {
		t.Fatalf("current = %v", failedWf["current"])
	}
}

func TestWorkflowScrapePreviewFailureKeepsTaskCompletionTruthful(t *testing.T) {
	item := scrapeItem(TaskSucceeded)
	item["finished_at"] = "2026-12-25T10:01:00+08:00"
	item["progress"].(map[string]any)["images"] = map[string]any{
		"cover_status": "completed", "cover_done": 1,
		"fanart_done": 12, "fanart_total": 12, "fanart_status": "completed",
		"failed": false, "errors": []any{},
	}
	item["progress"].(map[string]any)["output"] = map[string]any{"save_dir": "/media/ABC-123"}
	item["preview_status"] = "failed"
	item["preview_stage"] = "failed"
	item["preview_error"] = "视频不含画面轨道，无法生成预览图"
	wf := workflowPlain(t, item)
	nodes := workflowNodesByID(t, wf)
	preview := nodes["preview"]
	if preview["state"] != WorkflowFailed || preview["retryable"] != true {
		t.Fatalf("preview = %v", preview)
	}
	if preview["error"] != "视频不含画面轨道，无法生成预览图" {
		t.Fatalf("preview error = %v", preview["error"])
	}
	if nodes["organize"]["state"] != WorkflowDone || nodes["complete"]["state"] != WorkflowDone {
		t.Fatalf("task completion = %v %v", nodes["organize"], nodes["complete"])
	}
	if wf["current"] != WorkflowNodePreview {
		t.Fatalf("current = %v", wf["current"])
	}
}

func TestWorkflowPreviewFramesComingFromPreviewFields(t *testing.T) {
	item := scrapeItem(TaskRunning)
	item["preview_status"] = "running"
	item["preview_stage"] = "probe"
	item["frames_done"] = 3
	item["frames_total"] = 40
	item["preview_columns"] = 5
	node := workflowNodesByID(t, workflowPlain(t, item))["preview"]
	if node["detail"] != "正在探测视频信息" {
		t.Fatalf("probe detail = %v", node["detail"])
	}
	if anyInt(node["frames_done"]) != 3 || anyInt(node["frames_total"]) != 40 || anyInt(node["columns"]) != 5 {
		t.Fatalf("frames fields = %v", node)
	}
}

func TestWorkflowArtworkRepairCopyGapRepairFailureDoesNotBlameCopy(t *testing.T) {
	for _, copyStatus := range []string{"", "disabled"} {
		copyProgress := map[string]any{}
		if copyStatus != "" {
			copyProgress["status"] = copyStatus
		}
		item := map[string]any{
			"id": "repair-fail", "task_type": "artwork_repair", "status": TaskFailed,
			"error": "补图失败：封面写入失败", "copy_gap": true, "preview_gap": true,
			"progress":       map[string]any{"copy": copyProgress},
			"preview_status": "missing", "preview_stage": "missing",
		}
		wf := workflowPlain(t, item)
		nodes := workflowNodesByID(t, wf)
		artwork := nodes["artwork"]
		if artwork["state"] != WorkflowFailed || artwork["error"] != "补图失败：封面写入失败" {
			t.Fatalf("copy_status=%q artwork = %v", copyStatus, artwork)
		}
		copyNode := nodes["copy"]
		if copyNode["state"] != WorkflowSkipped && copyNode["state"] != WorkflowPending {
			t.Fatalf("copy_status=%q unexecuted copy state = %v", copyStatus, copyNode)
		}
		if copyNode["error"] != nil {
			t.Fatalf("copy_status=%q unexecuted copy copied repair error: %v", copyStatus, copyNode)
		}
		if detail, _ := copyNode["detail"].(string); !strings.Contains(detail, "未执行") {
			t.Fatalf("copy_status=%q copy detail = %q", copyStatus, detail)
		}
		preview := nodes["preview"]
		if preview["state"] != WorkflowSkipped || preview["error"] != nil {
			t.Fatalf("copy_status=%q unexecuted preview = %v", copyStatus, preview)
		}
		if detail, _ := preview["detail"].(string); strings.Contains(detail, "任务失败") {
			t.Fatalf("copy_status=%q preview detail still blames the task: %q", copyStatus, detail)
		}
		if wf["current"] != WorkflowNodeArtwork {
			t.Fatalf("copy_status=%q current = %v, want artwork", copyStatus, wf["current"])
		}
	}
}

func TestWorkflowArtworkRepairCopyGapRepairRunningWaitsForCopy(t *testing.T) {
	item := map[string]any{
		"id": "repair-running", "task_type": "artwork_repair", "status": TaskRunning,
		"copy_gap": true, "preview_gap": true,
		"progress":       map[string]any{"copy": map[string]any{"status": "disabled"}},
		"preview_status": "running", "preview_stage": "extract",
	}
	nodes := workflowNodesByID(t, workflowPlain(t, item))
	if nodes["artwork"]["state"] != WorkflowRunning {
		t.Fatalf("artwork = %v", nodes["artwork"])
	}
	if nodes["copy"]["state"] != WorkflowPending {
		t.Fatalf("copy before repair finished = %v, want pending", nodes["copy"])
	}
	if detail, _ := nodes["copy"]["detail"].(string); !strings.Contains(detail, "等待") {
		t.Fatalf("copy detail = %q", detail)
	}
	if nodes["preview"]["state"] != WorkflowRunning {
		t.Fatalf("preview = %v", nodes["preview"])
	}
}

func TestWorkflowArtworkRepairCopyGapCopyFailureKeepsOwnErrorAndPreviewState(t *testing.T) {
	item := map[string]any{
		"id": "repair-copy-fail", "task_type": "artwork_repair", "status": TaskFailed,
		"error": "补抓简介失败：上游不可用", "copy_gap": true, "preview_gap": true,
		"progress": map[string]any{"copy": map[string]any{
			"status": "failed", "error": "补抓简介失败：所有来源均无结果",
		}},
		"preview_status": "failed", "preview_stage": "failed",
		"preview_error": "无法读取视频信息：文件不可解码",
	}
	nodes := workflowNodesByID(t, workflowPlain(t, item))
	if nodes["artwork"]["state"] != WorkflowDone {
		t.Fatalf("artwork after copy stage started = %v, want done", nodes["artwork"])
	}
	copyNode := nodes["copy"]
	if copyNode["state"] != WorkflowFailed || copyNode["error"] != "补抓简介失败：所有来源均无结果" {
		t.Fatalf("copy = %v", copyNode)
	}
	preview := nodes["preview"]
	if preview["state"] != WorkflowFailed || preview["error"] != "无法读取视频信息：文件不可解码" {
		t.Fatalf("preview = %v, want its own failure", preview)
	}
}

func TestWorkflowArtworkRepairCopyGapSuccessAndCancel(t *testing.T) {
	success := map[string]any{
		"id": "repair-ok", "task_type": "artwork_repair", "status": TaskSucceeded,
		"copy_gap": true, "preview_gap": true,
		"progress": map[string]any{"copy": map[string]any{
			"status": "success", "source": "dmm",
		}},
		"preview_status": "done", "preview_stage": "done",
		"frames_done": 40, "frames_total": 40, "preview_columns": 4,
	}
	successNodes := workflowNodesByID(t, workflowPlain(t, success))
	if successNodes["artwork"]["state"] != WorkflowDone || successNodes["copy"]["state"] != WorkflowDone ||
		successNodes["preview"]["state"] != WorkflowDone || successNodes["complete"]["state"] != WorkflowDone {
		t.Fatalf("success nodes = %v", successNodes)
	}

	cancelled := map[string]any{
		"id": "repair-cancel", "task_type": "artwork_repair", "status": TaskCancelled,
		"copy_gap": true, "preview_gap": true,
		"progress":       map[string]any{"copy": map[string]any{"status": "disabled"}},
		"preview_status": "missing", "preview_stage": "missing",
	}
	cancelNodes := workflowNodesByID(t, workflowPlain(t, cancelled))
	if cancelNodes["artwork"]["state"] != WorkflowCancelled {
		t.Fatalf("cancelled artwork = %v", cancelNodes["artwork"])
	}
	cancelCopy := cancelNodes["copy"]
	if cancelCopy["state"] != WorkflowSkipped || cancelCopy["error"] != nil {
		t.Fatalf("cancelled unexecuted copy = %v", cancelCopy)
	}
	if detail, _ := cancelCopy["detail"].(string); !strings.Contains(detail, "未执行") {
		t.Fatalf("cancelled copy detail = %q", detail)
	}
	cancelPreview := cancelNodes["preview"]
	if cancelPreview["state"] != WorkflowSkipped || cancelPreview["error"] != nil {
		t.Fatalf("cancelled preview = %v", cancelPreview)
	}

	cancelDuringCopy := map[string]any{
		"id": "repair-cancel-copy", "task_type": "artwork_repair", "status": TaskCancelled,
		"copy_gap": true, "preview_gap": true,
		"progress":       map[string]any{"copy": map[string]any{"status": "running"}},
		"preview_status": "pending", "preview_stage": "queued",
	}
	copyCancelNodes := workflowNodesByID(t, workflowPlain(t, cancelDuringCopy))
	if copyCancelNodes["copy"]["state"] != WorkflowCancelled {
		t.Fatalf("copy cancelled while running = %v", copyCancelNodes["copy"])
	}
	if copyCancelNodes["preview"]["state"] != WorkflowSkipped {
		t.Fatalf("preview cancelled while pending = %v", copyCancelNodes["preview"])
	}
}

func TestWorkflowForDoesNotMutateInput(t *testing.T) {
	item := scrapeItem(TaskRunning)
	item["preview_status"] = "running"
	item["frames_done"] = 3
	item["frames_total"] = 40
	beforeProgress, _ := item["progress"].(map[string]any)
	beforeImages, _ := DeepCopyValue(beforeProgress["images"]).(map[string]any)
	_ = WorkflowFor(item)
	if !reflect.DeepEqual(item["progress"].(map[string]any)["images"], beforeImages) {
		t.Fatal("workflow projection mutated nested progress")
	}
	if _, exists := item["workflow"]; exists {
		t.Fatal("workflow projection must not write back into the input record")
	}
}

// TestWorkflowScrapeParallelPhaseNeverReportsImagesAsWholeTask covers 364: once
// the preview step runs in parallel from the start of the scrape, the workflow
// current stage must never fall back to "图片下载 · 已完成" while the task is
// still running. With the preview branch settled and output evidence recorded
// the organize node is running; without output evidence the completed parallel
// preview branch (not images) is the latest finished stage.
func TestWorkflowScrapeParallelPhaseNeverReportsImagesAsWholeTask(t *testing.T) {
	parallelItem := func() map[string]any {
		item := scrapeItem(TaskRunning)
		item["progress"].(map[string]any)["images"] = map[string]any{
			"cover_status": "completed", "cover_done": 1,
			"fanart_done": 3, "fanart_total": 3, "fanart_status": "completed",
			"failed": false, "errors": []any{},
		}
		item["preview_status"] = "done"
		item["preview_stage"] = "done"
		item["frames_done"] = 40
		item["frames_total"] = 40
		item["preview_columns"] = 4
		return item
	}

	// Preview finished while the scrape worker still runs, output recorded:
	// the workflow moves on to "整理输出", never back to images.
	item := parallelItem()
	item["progress"].(map[string]any)["output"] = map[string]any{"save_dir": "/media/ABC-123"}
	wf := workflowPlain(t, item)
	nodes := workflowNodesByID(t, wf)
	if nodes["images"]["state"] != WorkflowDone || nodes["preview"]["state"] != WorkflowDone {
		t.Fatalf("parallel branches = images %v preview %v", nodes["images"]["state"], nodes["preview"]["state"])
	}
	if nodes["organize"]["state"] != WorkflowRunning {
		t.Fatalf("organize state = %v, want running once both branches settled", nodes["organize"])
	}
	if wf["current"] != WorkflowNodeOrganize {
		t.Fatalf("current = %v, want organize", wf["current"])
	}

	// Preview finished but the output evidence has not arrived yet: the current
	// stage is the preview branch, not the already finished images download.
	item = parallelItem()
	wf = workflowPlain(t, item)
	nodes = workflowNodesByID(t, wf)
	if wf["current"] == WorkflowNodeImages {
		t.Fatalf("current = images (已完成) while the scrape is still running: %v", nodes["images"])
	}
	if wf["current"] != WorkflowNodePreview {
		t.Fatalf("current = %v, want preview", wf["current"])
	}

	// The real parallel phase (preview running while images are still busy):
	// the preview branch is the running stage, never images.
	item = parallelItem()
	item["preview_status"] = "running"
	item["preview_stage"] = "extract"
	item["frames_done"] = 12
	item["frames_total"] = 40
	item["progress"].(map[string]any)["images"] = map[string]any{
		"cover_status": "completed", "cover_done": 1,
		"fanart_done": 3, "fanart_total": 3, "fanart_status": "completed",
		"failed": false, "errors": []any{},
	}
	wf = workflowPlain(t, item)
	if wf["current"] != WorkflowNodePreview {
		t.Fatalf("current = %v, want preview while it is extracting", wf["current"])
	}
}
