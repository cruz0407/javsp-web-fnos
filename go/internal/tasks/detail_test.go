package tasks

import (
	"encoding/json"
	"testing"

	"javsp-go/internal/contracts/pyjson"
)

// Python golden: javsp_web.tasks._task_progress(task, lines) serialised with
// sort_keys=True for this synthetic task/log set.
const orderedTaskProgressGolden = "{\"copy\":{\"attempt_summary\":{\"empty\":0,\"empty_sources\":[],\"failed\":1,\"failed_sources\":[\"dmm\"],\"kind\":\"request_failed\",\"success\":0,\"success_source\":\"\",\"suggestions\":[\"检查代理\"],\"total\":1},\"attempts\":[{\"source\":\"dmm\",\"status\":\"blocked\",\"suggestion\":\"检查代理\"}],\"error\":\"\",\"plot\":\"\",\"source\":\"\",\"source_url\":\"\",\"source_version\":{},\"status\":\"failed\",\"translated\":false},\"crawler_details\":{\"javbus\":{\"dvdid\":\"ABC-123\",\"status\":\"success\",\"url\":\"https://example.com/a\"}},\"crawlers\":{\"javbus\":\"完成\"},\"image_sources\":{},\"images\":{\"cover_done\":1,\"cover_status\":\"completed\",\"errors\":[{\"current\":2,\"error\":\"timed out\",\"kind\":\"fanart\"}],\"failed\":true,\"fanart_done\":1,\"fanart_failures\":[2],\"fanart_results\":{\"2\":{\"error\":\"连接或读取超时，请检查网络后重试\",\"status\":\"failed\"}},\"fanart_status\":\"failed\",\"fanart_total\":2},\"metadata\":{\"actress\":[\"A\"],\"duration\":120,\"dvdid\":\"ABC-123\",\"genre\":[\"Drama\"],\"title\":\"Override Title\"},\"output\":{\"fanart_file\":\"/tmp/media/ABC-123/fanart.jpg\",\"poster_file\":\"/tmp/media/ABC-123/poster.png\",\"save_dir\":\"/tmp/media/ABC-123\"},\"stages\":{\"concurrent\":{\"done\":0,\"percent\":0,\"total\":0},\"images\":{\"done\":2,\"percent\":67,\"total\":3},\"summary\":{\"done\":0,\"percent\":0,\"total\":0}},\"subtitles\":{\"messages\":[\"字幕已下载\"],\"status\":\"finished\"}}"

func TestOrderedTaskProgressPythonGolden(t *testing.T) {
	lines := []string{
		"JAVSP_PROGRESS {\"stage\": \"metadata\", \"dvdid\": \"ABC-123\", \"title\": \"Title\", \"duration\": 120, \"genre\": [\"Drama\"], \"actress\": [\"A\"]}",
		"JAVSP_PROGRESS {\"stage\": \"output\", \"save_dir\": \"/tmp/media/ABC-123\", \"poster_file\": \"/tmp/media/ABC-123/poster.png\", \"fanart_file\": \"/tmp/media/ABC-123/fanart.jpg\"}",
		"JAVSP_PROGRESS {\"stage\": \"crawler\", \"name\": \"javsp.web.javbus\", \"status\": \"success\", \"dvdid\": \"ABC-123\", \"url\": \"https://example.com/a\"}",
		"JAVSP_PROGRESS {\"stage\": \"images\", \"kind\": \"cover\", \"done\": 1, \"total\": 1, \"status\": \"completed\"}",
		"JAVSP_PROGRESS {\"stage\": \"images\", \"kind\": \"fanart\", \"done\": 1, \"total\": 2, \"status\": \"failed\", \"current\": 2, \"error\": \"timed out\"}",
		"JAVSP_PROGRESS {\"stage\": \"copy\", \"status\": \"failed\", \"attempts\": [{\"source\": \"dmm\", \"status\": \"blocked\", \"suggestion\": \"检查代理\"}]}",
	}
	task := Task{
		"id": "T-1",
		"image_output": map[string]any{
			"save_dir":    "/tmp/media/ABC-123",
			"poster_file": "/tmp/media/ABC-123/poster.png",
			"fanart_file": "/tmp/media/ABC-123/fanart.jpg",
		},
		"metadata_override": map[string]any{"title": "Override Title", "dvdid": "ABC-123", "series": "S"},
		"subtitle_progress": map[string]any{"status": "finished", "messages": []any{"字幕已下载"}},
	}
	progress := OrderedTaskProgress(task, lines)
	wantKeys := []string{"stages", "crawlers", "crawler_details", "metadata", "images", "image_sources", "output", "copy", "subtitles"}
	if len(progress.Keys()) != len(wantKeys) {
		t.Fatalf("progress keys = %v want %v", progress.Keys(), wantKeys)
	}
	for i, key := range wantKeys {
		if progress.Keys()[i] != key {
			t.Fatalf("progress keys = %v want %v", progress.Keys(), wantKeys)
		}
	}
	if got := canonicalJSON(t, progress); got != orderedTaskProgressGolden {
		t.Fatalf("ordered progress mismatch\n got: %s\nwant: %s", got, orderedTaskProgressGolden)
	}
}

// canonicalJSON round-trips through encoding/json + map[string]any so Go's
// sorted map keys reproduce Python json.dumps(sort_keys=True).
func canonicalJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := pyjson.Encode(value)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	var decoded any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	out, err := json.Marshal(decoded)
	if err != nil {
		t.Fatalf("remarshal: %v", err)
	}
	return string(out)
}
