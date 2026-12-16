package fnos

import (
	"errors"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"javsp-go/internal/imaging"
)

// TestConsistencyTableRowByRow is the fnOS consistency table required by the
// task: every scenario asserts found/updated/skipped/failed/unchanged line by
// line against the Python bridge semantics, and the rendered markdown table is
// compared with testdata/consistency_table.md.
func TestConsistencyTableRowByRow(t *testing.T) {
	type row struct {
		scenario  string
		mode      string
		found     int
		updated   int
		skipped   int
		failed    int
		unchanged int
		errorHint string
	}
	rows := []row{}
	run := func(name string, summary *Summary, mode string) row {
		return row{scenario: name, mode: mode, found: summary.Found, updated: summary.Updated,
			skipped: summary.Skipped, failed: summary.Failed, unchanged: summary.Unchanged,
			errorHint: summary.Error}
	}

	// 1/2/3: baseline auto-upgrade, no-op incremental, single NFO change.
	f := newFixture(t)
	stubWebPEncoderIfUnavailable(t)
	_, _, nfoA := f.addMovie("A", "", "AAA-001")
	f.addMovie("B", "", "BBB-002")
	s1 := RunOnce(f.settings, nil, RunOptions{Mode: "manual"})
	rows = append(rows, run("首次增量无基线（2 片）", s1, "manual(自动全库)"))
	if !s1.AutoFull || s1.Scope != "full" {
		t.Errorf("first incremental must auto-upgrade to full: auto_full=%v scope=%q", s1.AutoFull, s1.Scope)
	}
	rows = append(rows, run("无变更增量", RunOnce(f.settings, nil, RunOptions{Mode: "manual"}), "manual/incremental"))
	writeFile(t, nfoA, strings.Replace(mustRead(t, nfoA), "标题 A", "改后的 A", 1))
	rows = append(rows, run("单片 NFO 变更", RunOnce(f.settings, nil, RunOptions{Mode: "manual"}), "manual/incremental"))

	// 4: fnOS row disappeared for an unchanged film -> repair then skip.
	f.exec("DELETE FROM item WHERE guid='guid-B'")
	rows = append(rows, run("飞牛条目缺失（跳过）", RunOnce(f.settings, nil, RunOptions{Mode: "manual"}), "manual/incremental"))

	// 5: full run with a mixed folder whose generic NFO is ambiguous.
	f2 := newFixture(t)
	f2.addMovie("A", "", "AAA-001")
	f2.addMovie("B", "", "BBB-002")
	mixed := filepath.Join(f2.media, "MIXED")
	if err := os.MkdirAll(mixed, 0o755); err != nil {
		t.Fatal(err)
	}
	writeBytes(t, filepath.Join(mixed, "X-1.mp4"), []byte("x"))
	writeBytes(t, filepath.Join(mixed, "Y-1.mp4"), []byte("y"))
	writeFile(t, filepath.Join(mixed, "movie.nfo"), testNFO)
	rows = append(rows, run("全库含歧义目录（3 个 NFO）", RunOnce(f2.settings, nil, RunOptions{Mode: "full"}), "full"))

	// 6: full run with a malformed NFO for an existing item.
	f3 := newFixture(t)
	f3.addMovie("A", "", "AAA-001")
	f3.addMovie("B", "", "BBB-002")
	badFolder := filepath.Join(f3.media, "BAD")
	if err := os.MkdirAll(badFolder, 0o755); err != nil {
		t.Fatal(err)
	}
	writeBytes(t, filepath.Join(badFolder, "BAD.mp4"), []byte("bad"))
	writeFile(t, filepath.Join(badFolder, "movie.nfo"), "<movie><title>unterminated")
	f3.addItem("guid-BAD", "Video", "/host/BAD/BAD.mp4", "旧 BAD")
	rows = append(rows, run("全库含损坏 NFO", RunOnce(f3.settings, nil, RunOptions{Mode: "full"}), "full"))

	// 7: NFO disappeared after the baseline -> failed and removed from the queue.
	f4 := newFixture(t)
	_, _, nfoGone := f4.addMovie("A", "", "AAA-001")
	f4.addMovie("B", "", "BBB-002")
	f4.baseline()
	if err := os.Remove(nfoGone); err != nil {
		t.Fatal(err)
	}
	s7 := RunOnce(f4.settings, nil, RunOptions{Mode: "manual"})
	rows = append(rows, run("NFO 消失（失败并移出队列）", s7, "manual/incremental"))
	if stats, _ := NewState(f4.data).Stats(); stats.Known != 1 {
		t.Errorf("NFO disappearance must forget the entry, known=%d", stats.Known)
	}

	// 8: artwork write failure is failed (retryable), never success.
	f5 := newFixture(t)
	stubWebPEncoderIfUnavailable(t)
	folder5, _, _ := f5.addMovie("A", "", "AAA-001")
	f5.addMovie("B", "", "BBB-002")
	f5.baseline()
	writePosterPNG(t, folder5, "poster.png", [3]uint8{250, 10, 10}, 60, 90)
	working := imaging.EncodeWebP
	imaging.EncodeWebP = func(_ image.Image, _ imaging.EncodeWebPOptions) ([]byte, error) {
		return nil, errors.New("webp encoder unavailable")
	}
	s8 := RunOnce(f5.settings, nil, RunOptions{Mode: "manual"})
	imaging.EncodeWebP = working
	rows = append(rows, run("封面写入失败（保留待重试）", s8, "manual/incremental"))
	if count, _ := NewState(f5.data).PendingCount(); count != 1 {
		t.Errorf("artwork failure pending = %d, want 1", count)
	}

	// 9: dry-run full walk reports without writes.
	f6 := newFixture(t)
	f6.addMovie("A", "", "AAA-001")
	f6.addMovie("B", "", "BBB-002")
	rows = append(rows, run("试运行全库", RunOnce(f6.settings, nil, RunOptions{Mode: "full", DryRun: true}), "full(dry-run)"))

	// 10: all media roots unreachable -> error, entries retained.
	f7 := newFixture(t)
	f7.addMovie("A", "", "AAA-001")
	f7.addMovie("B", "", "BBB-002")
	f7.baseline()
	offline := f7.media + "-offline"
	if err := os.Rename(f7.media, offline); err != nil {
		t.Fatal(err)
	}
	s10 := RunOnce(f7.settings, nil, RunOptions{Mode: "full"})
	if err := os.Rename(offline, f7.media); err != nil {
		t.Fatal(err)
	}
	rows = append(rows, run("挂载全断开（错误+保留）", s10, "full"))
	if !strings.Contains(s10.Error, "媒体目录不可达") {
		t.Errorf("mount-down error = %q", s10.Error)
	}
	if stats, _ := NewState(f7.data).Stats(); stats.Known != 2 || stats.BaselineEntries != 2 {
		t.Errorf("mount-down stats = %+v, want retained known=2 baseline=2", stats)
	}

	// 11: partial unmount -> warn + failed + retained rows.
	f8 := newFixture(t)
	f8.addMovie("A", "", "AAA-001")
	second := filepath.Join(f8.root, "media2")
	if err := os.MkdirAll(second, 0o755); err != nil {
		t.Fatal(err)
	}
	f8.settings.MediaDirs = []string{f8.media, second}
	f8.settings.PathMap = map[string]string{f8.media: "/host", second: "/host2"}
	folder8 := filepath.Join(second, "B")
	if err := os.MkdirAll(folder8, 0o755); err != nil {
		t.Fatal(err)
	}
	writeBytes(t, filepath.Join(folder8, "B.mp4"), []byte("b"))
	writeFile(t, filepath.Join(folder8, "B.nfo"), testNFO)
	f8.addItem("guid-B", "Video", "/host2/B/B.mp4", "旧 B")
	f8.baseline()
	secondOffline := second + "-offline"
	if err := os.Rename(second, secondOffline); err != nil {
		t.Fatal(err)
	}
	s11 := RunOnce(f8.settings, nil, RunOptions{Mode: "manual"})
	if err := os.Rename(secondOffline, second); err != nil {
		t.Fatal(err)
	}
	rows = append(rows, run("部分挂载断开（告警+失败+保留）", s11, "manual/incremental"))

	// 12: unchanged NFO with empty fnOS overview -> overview-only backfill.
	f9 := newFixture(t)
	f9.addMovie("A", "", "AAA-001")
	f9.addMovie("B", "", "BBB-002")
	f9.baseline()
	f9.exec("UPDATE item SET overview = NULL WHERE guid='guid-A'")
	f9.settings.PlotBackfillEnabled = true
	rows = append(rows, run("overview 只补简介", RunOnce(f9.settings, nil, RunOptions{Mode: "manual"}), "manual/incremental"))

	// 13: scrape-batch processes only the requested path.
	f10 := newFixture(t)
	stubWebPEncoderIfUnavailable(t)
	folderA, _, _ := f10.addMovie("A", "", "AAA-001")
	_, _, nfoB := f10.addMovie("B", "", "BBB-002")
	f10.baseline()
	writePosterPNG(t, folderA, "poster.png", [3]uint8{10, 220, 10}, 60, 90)
	writeFile(t, nfoB, strings.Replace(mustRead(t, nfoB), "标题 B", "B 改了", 1))
	rows = append(rows, run("刮削批次仅本批", RunOnce(f10.settings, nil, RunOptions{Mode: "scrape-batch", Paths: []string{folderA}}), "scrape-batch/batch"))

	// Expected rows (Python bridge semantics).
	expected := []row{
		{"首次增量无基线（2 片）", "manual(自动全库)", 2, 2, 0, 0, 0, ""},
		{"无变更增量", "manual/incremental", 0, 0, 0, 0, 2, ""},
		{"单片 NFO 变更", "manual/incremental", 1, 1, 0, 0, 1, ""},
		{"飞牛条目缺失（跳过）", "manual/incremental", 1, 0, 1, 0, 2, ""},
		{"全库含歧义目录（3 个 NFO）", "full", 3, 2, 1, 0, 0, ""},
		{"全库含损坏 NFO", "full", 3, 2, 0, 1, 0, ""},
		{"NFO 消失（失败并移出队列）", "manual/incremental", 0, 0, 0, 1, 1, ""},
		{"封面写入失败（保留待重试）", "manual/incremental", 1, 0, 0, 1, 1, ""},
		{"试运行全库", "full(dry-run)", 2, 2, 0, 0, 0, ""},
		{"挂载全断开（错误+保留）", "full", 0, 0, 0, 2, 0, "媒体目录不可达"},
		{"部分挂载断开（告警+失败+保留）", "manual/incremental", 0, 0, 0, 1, 1, ""},
		{"overview 只补简介", "manual/incremental", 1, 1, 0, 0, 2, ""},
		{"刮削批次仅本批", "scrape-batch/batch", 1, 1, 0, 0, 0, ""},
	}
	if len(rows) != len(expected) {
		t.Fatalf("row count = %d, want %d", len(rows), len(expected))
	}
	var table strings.Builder
	table.WriteString("# fnOS bridge consistency table (found/updated/skipped/failed/unchanged)\n\n")
	table.WriteString("| 场景 | mode/scope | found | updated | skipped | failed | unchanged | 备注 |\n")
	table.WriteString("|---|---|---:|---:|---:|---:|---:|---|\n")
	for i, got := range rows {
		want := expected[i]
		if got.found != want.found || got.updated != want.updated || got.skipped != want.skipped ||
			got.failed != want.failed || got.unchanged != want.unchanged {
			t.Errorf("row %q = found %d updated %d skipped %d failed %d unchanged %d\nwant    found %d updated %d skipped %d failed %d unchanged %d",
				got.scenario, got.found, got.updated, got.skipped, got.failed, got.unchanged,
				want.found, want.updated, want.skipped, want.failed, want.unchanged)
		}
		if want.errorHint != "" && !strings.Contains(got.errorHint, want.errorHint) {
			t.Errorf("row %q error = %q, want mention %q", got.scenario, got.errorHint, want.errorHint)
		}
		note := ""
		if want.errorHint != "" {
			note = "error 含「" + want.errorHint + "」"
		}
		fmt.Fprintf(&table, "| %s | %s | %d | %d | %d | %d | %d | %s |\n",
			want.scenario, want.mode, got.found, got.updated, got.skipped, got.failed, got.unchanged, note)
	}
	goldenPath := filepath.Join("testdata", "consistency_table.md")
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(goldenPath, []byte(table.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	golden, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatalf("missing golden %s (run with UPDATE_GOLDEN=1): %v", goldenPath, err)
	}
	if strings.TrimRight(string(golden), "\n") != strings.TrimRight(table.String(), "\n") {
		t.Errorf("consistency table drifted from golden:\ngot:\n%s\nwant:\n%s", table.String(), string(golden))
	}
}
