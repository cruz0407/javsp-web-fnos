package artwork

import (
	"image/color"
	"os"
	"path/filepath"
	"testing"
)

// TestTaskPreviewGapMatchesLocalPreview covers the exported preview_gap used
// by the taskscan preview handler: missing, present and shared folders.
func TestTaskPreviewGapMatchesLocalPreview(t *testing.T) {
	f := newTestFixture(t)
	folder := f.saveDir
	video := f.video

	gap := f.service.TaskPreviewGap(video)
	if !gap.Missing || gap.Shared || gap.ReadOnly {
		t.Fatalf("missing gap=%+v", gap)
	}
	if gap.Path != filepath.Join(folder, "preview.jpg") || gap.Reason != "缺少 preview.jpg" {
		t.Fatalf("missing gap=%+v", gap)
	}

	writeJPEGFile(t, gap.Path, 320, 180, color.NRGBA{R: 20, G: 40, B: 60, A: 255})
	gap = f.service.TaskPreviewGap(video)
	if gap.Missing || gap.Reason != "" {
		t.Fatalf("present gap=%+v", gap)
	}

	// A second film in the same folder never shares one preview.jpg.
	other := filepath.Join(folder, "XYZ-999.mp4")
	if err := os.WriteFile(other, []byte("video-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	gap = f.service.TaskPreviewGap(video)
	if !gap.Missing || !gap.Shared {
		t.Fatalf("shared gap=%+v", gap)
	}
	if gap.Reason != "同目录多片，preview.jpg 不能共用，预览图按任务生成到本地缓存" {
		t.Fatalf("shared reason=%q", gap.Reason)
	}
}

// TestNFOTitleReadsMovieTitle covers artwork.NFOTitle (ET.parse findtext).
func TestNFOTitleReadsMovieTitle(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "movie.nfo")
	if err := os.WriteFile(path, []byte(`<movie><plot>p</plot><title>标题</title></movie>`), 0o644); err != nil {
		t.Fatal(err)
	}
	title, ok := NFOTitle(path)
	if !ok || title != "标题" {
		t.Fatalf("title=%q ok=%v", title, ok)
	}
	empty := filepath.Join(dir, "empty.nfo")
	if err := os.WriteFile(empty, []byte(`<movie><plot>p</plot></movie>`), 0o644); err != nil {
		t.Fatal(err)
	}
	if title, ok := NFOTitle(empty); !ok || title != "" {
		t.Fatalf("empty title=%q ok=%v", title, ok)
	}
	if _, ok := NFOTitle(filepath.Join(dir, "missing.nfo")); ok {
		t.Fatal("missing NFO must report ok=false")
	}
}

// TestManualCopyEntryReadsProtectionRecord covers manual_copy.get parity for
// the copy handler's protection check.
func TestManualCopyEntryReadsProtectionRecord(t *testing.T) {
	f := newTestFixture(t)
	if err := os.MkdirAll(f.dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	payload := `{"ABC-123":{"plot":"人工简介","updated_at":"2026-01-01T00:00:00+08:00"}}`
	if err := os.WriteFile(filepath.Join(f.dataDir, "manual-copy.json"), []byte(payload), 0o644); err != nil {
		t.Fatal(err)
	}
	entry := f.service.ManualCopyEntry("abc-123")
	if entry == nil || stringOf(entry["plot"]) != "人工简介" {
		t.Fatalf("manual entry=%v", entry)
	}
	if got := f.service.ManualCopyEntry("ZZZ-000"); got != nil {
		t.Fatalf("unknown code entry=%v", got)
	}
}

// TestCopyAttemptLabelsMatchRegistry covers the attempt/source labels the copy
// handler writes into its log lines.
func TestCopyAttemptLabelsMatchRegistry(t *testing.T) {
	cases := map[string]string{
		"not_found": "未收录", "empty_plot": "同片无简介", "wrong_code": "返回了其他番号",
		"missing_plot": "详情缺少简介", "timeout": "请求超时", "blocked": "站点拒绝访问",
		"unavailable": "服务暂不可用", "manual_verification": "需要人工验证",
		"network_error": "无法连接", "parse_error": "页面解析异常", "http_error": "请求失败",
		"invalid": "请求无法执行", "failed": "抓取失败", "skipped": "未命中", "success": "已采用",
		"": "已跳过", "unknown-status": "已跳过",
	}
	for status, want := range cases {
		if got := CopyAttemptStatusLabel(status); got != want {
			t.Errorf("CopyAttemptStatusLabel(%q)=%q want %q", status, got, want)
		}
	}
	if got := CopySourceLabel("jav321"); got != "Jav321（内置简介）" {
		t.Errorf("jav321 label=%q", got)
	}
	if got := CopySourceLabel("dmm"); got != "DMM/FANZA" {
		t.Errorf("dmm label=%q", got)
	}
	if got := CopySourceLabel("custom_x"); got != "custom_x" {
		t.Errorf("unknown label=%q", got)
	}
	summary := SummarizeCopyAttempts([]map[string]any{
		{"source": "dmm", "status": "skipped", "result": "not_found"},
		{"source": "jav321", "status": "success", "result": "success"},
	})
	if summary.String("kind") != "success" || summary.String("success_source") != "jav321" {
		t.Fatalf("summary=%v", summary)
	}
}
