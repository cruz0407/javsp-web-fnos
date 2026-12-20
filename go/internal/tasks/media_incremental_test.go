package tasks

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

func writeMovieImage(t *testing.T, p string) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 10, 10))
	for x := 0; x < 10; x++ {
		for y := 0; y < 10; y++ {
			img.Set(x, y, color.RGBA{R: 10, G: 20, B: 30, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeMovieText(t *testing.T, p, content string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func makeOld(t *testing.T, paths ...string) {
	t.Helper()
	stamp := time.Now().Add(-time.Hour)
	for _, p := range paths {
		if err := os.Chtimes(p, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
}

func makeMovieDir(t *testing.T) (string, string) {
	t.Helper()
	folder := filepath.Join(t.TempDir(), "movies")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	video := filepath.Join(folder, "ABC-123.mp4")
	if err := os.WriteFile(video, bytes.Repeat([]byte("x"), 300000), 0o644); err != nil {
		t.Fatal(err)
	}
	makeOld(t, video)
	return folder, video
}

const defaultNFO = `<movie><title>Title</title><uniqueid type="num">ABC-123</uniqueid><actor><name>Actor A</name></actor></movie>`

func writeMovieNFO(t *testing.T, folder, content string) string {
	t.Helper()
	p := filepath.Join(folder, "movie.nfo")
	writeMovieText(t, p, content)
	return p
}

func writeMovieImages(t *testing.T, folder string) {
	t.Helper()
	for _, name := range []string{"poster.jpg", "fanart.jpg", "preview.jpg"} {
		writeMovieImage(t, filepath.Join(folder, name))
	}
}

func newIncrementalEnv(t *testing.T) (*MediaIndex, *TaskStore, InspectorConfig) {
	t.Helper()
	dataDir := filepath.Join(t.TempDir(), "state")
	media, err := OpenMediaIndex(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = media.Close() })
	store, err := OpenTaskStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	media.Tasks = store
	return media, store, InspectorConfig{Media: media, Tasks: store}
}

func decideNew(media *MediaIndex, config map[string]any, video string) Decision {
	inspector := NewInspector(InspectorConfig{Media: media, Config: config})
	return inspector.Classify(context.Background(), video, true)
}

func TestIncrementalStatesAndReasons(t *testing.T) {
	ctx := context.Background()
	media, _, _ := newIncrementalEnv(t)
	folder, video := makeMovieDir(t)

	// 1. No NFO -> new.
	decision := decideNew(media, nil, video)
	if DecisionState(decision) != "new" || DecisionReason(decision) != "没有对应 NFO，准备获取影片资料" {
		t.Fatalf("new decision=%v", decision)
	}
	if DecisionLabel(decision) != "新影片" {
		t.Fatalf("label=%q", DecisionLabel(decision))
	}

	// 2. Broken/empty/conflicting/DTD NFOs -> review.
	for _, text := range []string{
		"<movie/>",
		"broken",
		`<movie><title>T</title><uniqueid type="num">XYZ-789</uniqueid></movie>`,
		`<!DOCTYPE movie><movie><title>T</title></movie>`,
	} {
		writeMovieNFO(t, folder, text)
		decision = decideNew(media, nil, video)
		if DecisionState(decision) != "review" {
			t.Errorf("NFO %q state=%s reason=%s", text, DecisionState(decision), DecisionReason(decision))
		}
	}

	// 3. Valid metadata but missing images and no trusted source -> review.
	writeMovieNFO(t, folder, defaultNFO)
	decision = decideNew(media, nil, video)
	if DecisionState(decision) != "review" {
		t.Fatalf("valid metadata no images state=%s", DecisionState(decision))
	}
	if len(ToStrings(decision["missing"])) != 2 {
		t.Fatalf("missing=%v", decision["missing"])
	}
	// 4. Complete with images.
	writeMovieImages(t, folder)
	makeOld(t, filepath.Join(folder, "movie.nfo"), filepath.Join(folder, "poster.jpg"), filepath.Join(folder, "fanart.jpg"), filepath.Join(folder, "preview.jpg"))
	decision = decideNew(media, nil, video)
	if DecisionState(decision) != "complete" || DecisionReason(decision) != "NFO 有效且对应影片，所需图片完整，跳过" {
		t.Fatalf("complete decision=%v", decision)
	}
	// 5. Missing preview -> preview state.
	if err := os.Remove(filepath.Join(folder, "preview.jpg")); err != nil {
		t.Fatal(err)
	}
	decision = decideNew(media, nil, video)
	if DecisionState(decision) != "preview" || !ToBool(decision["preview_missing"]) ||
		!strings.Contains(DecisionReason(decision), "使用本地 FFmpeg 生成预览（不联网）") {
		t.Fatalf("preview decision=%v", decision)
	}

	// 6. UTF-16 NFO parses and rejects entity declarations.
	writeMovieText(t, filepath.Join(folder, "movie.nfo"), defaultNFO)
	if err := os.WriteFile(filepath.Join(folder, "movie.nfo"), utf16LEBOM(defaultNFO), 0o644); err != nil {
		t.Fatal(err)
	}
	writeMovieImages(t, folder)
	makeOld(t, filepath.Join(folder, "movie.nfo"), filepath.Join(folder, "poster.jpg"), filepath.Join(folder, "fanart.jpg"), filepath.Join(folder, "preview.jpg"))
	decision = decideNew(media, nil, video)
	if DecisionState(decision) != "complete" {
		t.Fatalf("utf16 nfo state=%s reason=%s", DecisionState(decision), DecisionReason(decision))
	}
	entity := `<!DOCTYPE movie [<!ENTITY x "oops">]><movie><title>&x;</title></movie>`
	if err := os.WriteFile(filepath.Join(folder, "movie.nfo"), utf16LEBOM(entity), 0o644); err != nil {
		t.Fatal(err)
	}
	decision = decideNew(media, nil, video)
	if DecisionState(decision) != "review" {
		t.Fatalf("utf16 entity state=%s", DecisionState(decision))
	}
	_ = ctx
}

func utf16LEBOM(text string) []byte {
	u16 := utf16.Encode([]rune(text))
	out := make([]byte, 2+2*len(u16))
	out[0], out[1] = 0xFF, 0xFE
	for i, v := range u16 {
		binary.LittleEndian.PutUint16(out[2+2*i:], v)
	}
	return out
}

func TestIncrementalFileReplacementMoveAndTrustedSources(t *testing.T) {
	folder, video := makeMovieDir(t)
	writeMovieNFO(t, folder, defaultNFO)
	writeMovieImages(t, folder)
	makeOld(t, filepath.Join(folder, "movie.nfo"), filepath.Join(folder, "poster.jpg"), filepath.Join(folder, "fanart.jpg"), filepath.Join(folder, "preview.jpg"))
	media, _, _ := newIncrementalEnv(t)

	// Initial complete records the media index.
	if d := decideNew(media, nil, video); DecisionState(d) != "complete" {
		t.Fatalf("initial state=%s reason=%s", DecisionState(d), DecisionReason(d))
	}
	if row, err := media.Lookup(context.Background(), video); err != nil || row == nil {
		t.Fatalf("media index not recorded: row=%v err=%v", row, err)
	}
	// Same size/mtime content replacement -> review.
	content := bytes.Repeat([]byte("x"), 300000)
	content[150000] = 'y'
	if err := os.WriteFile(video, content, 0o644); err != nil {
		t.Fatal(err)
	}
	makeOld(t, video)
	if d := decideNew(media, nil, video); DecisionState(d) != "review" || !strings.Contains(DecisionReason(d), "视频与处理索引不同") {
		t.Fatalf("replacement state=%s reason=%s", DecisionState(d), DecisionReason(d))
	}
	// Restore original bytes, complete again, then rename: fingerprint hint
	// reuses same-folder artwork while identity is still checked.
	if err := os.WriteFile(video, bytes.Repeat([]byte("x"), 300000), 0o644); err != nil {
		t.Fatal(err)
	}
	makeOld(t, video)
	if d := decideNew(media, nil, video); DecisionState(d) != "complete" {
		t.Fatalf("restored state=%s reason=%s", DecisionState(d), DecisionReason(d))
	}
	renamed := filepath.Join(folder, "ABC-123-renamed.mp4")
	if err := os.Rename(video, renamed); err != nil {
		t.Fatal(err)
	}
	makeOld(t, renamed)
	if d := decideNew(media, nil, renamed); DecisionState(d) != "complete" {
		t.Fatalf("renamed state=%s reason=%s", DecisionState(d), DecisionReason(d))
	}
	writeMovieNFO(t, folder, `<movie><title>T</title><uniqueid type="num">XYZ-789</uniqueid></movie>`)
	if d := decideNew(media, nil, renamed); DecisionState(d) != "review" {
		t.Fatalf("renamed conflict state=%s", DecisionState(d))
	}

	// Trusted sources allow repair when only one image is missing.
	folder2 := filepath.Join(t.TempDir(), "movies2")
	if err := os.MkdirAll(folder2, 0o755); err != nil {
		t.Fatal(err)
	}
	video2 := filepath.Join(folder2, "ABC-123.mp4")
	if err := os.WriteFile(video2, bytes.Repeat([]byte("z"), 300000), 0o644); err != nil {
		t.Fatal(err)
	}
	makeOld(t, video2)
	writeMovieNFO(t, folder2, defaultNFO)
	writeMovieImages(t, folder2)
	makeOld(t, filepath.Join(folder2, "movie.nfo"), filepath.Join(folder2, "poster.jpg"), filepath.Join(folder2, "fanart.jpg"), filepath.Join(folder2, "preview.jpg"))
	if d := decideNew(media, nil, video2); DecisionState(d) != "complete" {
		t.Fatalf("video2 complete state=%s", DecisionState(d))
	}
	row, _ := media.Lookup(context.Background(), video2)
	row["artwork"] = map[string]any{
		"cover_urls": []any{"https://example.test/cover"}, "preview_pics": []any{},
		"fanart_file": filepath.Join(folder2, "fanart.jpg"), "poster_file": filepath.Join(folder2, "poster.jpg"),
		"save_dir": folder2,
	}
	if err := media.Save(context.Background(), row); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(folder2, "poster.jpg")); err != nil {
		t.Fatal(err)
	}
	d := decideNew(media, nil, video2)
	if DecisionState(d) != "repair" || len(ToStrings(d["missing"])) != 1 {
		t.Fatalf("repair decision=%v", d)
	}
	if kinds := ToStrings(d["missing_kinds"]); len(kinds) != 1 || kinds[0] != "poster" {
		t.Fatalf("missing_kinds=%v", kinds)
	}
}

func TestIncrementalMixedFolderAndNFOSelection(t *testing.T) {
	media, _, _ := newIncrementalEnv(t)
	// Generic nfo never claims another movie in a mixed folder.
	folder, video := makeMovieDir(t)
	writeMovieNFO(t, folder, defaultNFO)
	writeMovieImages(t, folder)
	makeOld(t, filepath.Join(folder, "movie.nfo"), filepath.Join(folder, "poster.jpg"), filepath.Join(folder, "fanart.jpg"), filepath.Join(folder, "preview.jpg"))
	if err := os.WriteFile(filepath.Join(folder, "XYZ-789.mp4"), []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	makeOld(t, filepath.Join(folder, "XYZ-789.mp4"))
	d := decideNew(media, nil, video)
	if DecisionState(d) != "review" || !strings.Contains(DecisionReason(d), "目录内 NFO 无法唯一对应此视频") {
		t.Fatalf("mixed generic nfo state=%s reason=%s", DecisionState(d), DecisionReason(d))
	}
	// Mixed folder cannot share generic artwork even with exact NFOs.
	folder2 := filepath.Join(t.TempDir(), "movies2")
	if err := os.MkdirAll(folder2, 0o755); err != nil {
		t.Fatal(err)
	}
	videoA := filepath.Join(folder2, "ABC-123.mp4")
	videoB := filepath.Join(folder2, "XYZ-789.mp4")
	for _, p := range []string{videoA, videoB} {
		if err := os.WriteFile(p, []byte("video"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	makeOld(t, videoA, videoB)
	writeMovieText(t, filepath.Join(folder2, "ABC-123.nfo"), `<movie><title>A</title></movie>`)
	writeMovieText(t, filepath.Join(folder2, "XYZ-789.nfo"), `<movie><title>B</title></movie>`)
	writeMovieImages(t, folder2)
	makeOld(t, filepath.Join(folder2, "ABC-123.nfo"), filepath.Join(folder2, "XYZ-789.nfo"), filepath.Join(folder2, "poster.jpg"), filepath.Join(folder2, "fanart.jpg"), filepath.Join(folder2, "preview.jpg"))
	if d := decideNew(media, nil, videoA); DecisionState(d) != "review" {
		t.Fatalf("mixed exact nfo state=%s reason=%s", DecisionState(d), DecisionReason(d))
	}
	// Unrelated same-name sidecar does not block a new video.
	folder3 := filepath.Join(t.TempDir(), "movies3")
	if err := os.MkdirAll(folder3, 0o755); err != nil {
		t.Fatal(err)
	}
	video3A := filepath.Join(folder3, "ABC-123.mp4")
	video3B := filepath.Join(folder3, "XYZ-789.mp4")
	for _, p := range []string{video3A, video3B} {
		if err := os.WriteFile(p, []byte("video"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	makeOld(t, video3A, video3B)
	writeMovieText(t, filepath.Join(folder3, "XYZ-789.nfo"), `<movie><title>Other</title></movie>`)
	makeOld(t, filepath.Join(folder3, "XYZ-789.nfo"))
	if d := decideNew(media, nil, video3A); DecisionState(d) != "new" {
		t.Fatalf("unrelated sidecar state=%s reason=%s", DecisionState(d), DecisionReason(d))
	}
	// Historical artwork target outside the folder -> review.
	folder4 := filepath.Join(t.TempDir(), "movies4")
	if err := os.MkdirAll(folder4, 0o755); err != nil {
		t.Fatal(err)
	}
	video4 := filepath.Join(folder4, "ABC-123.mp4")
	if err := os.WriteFile(video4, bytes.Repeat([]byte("x"), 300000), 0o644); err != nil {
		t.Fatal(err)
	}
	makeOld(t, video4)
	writeMovieNFO(t, folder4, defaultNFO)
	writeMovieImages(t, folder4)
	makeOld(t, filepath.Join(folder4, "movie.nfo"), filepath.Join(folder4, "poster.jpg"), filepath.Join(folder4, "fanart.jpg"), filepath.Join(folder4, "preview.jpg"))
	if d := decideNew(media, nil, video4); DecisionState(d) != "complete" {
		t.Fatalf("video4 state=%s", DecisionState(d))
	}
	row4, _ := media.Lookup(context.Background(), video4)
	outside := filepath.Join(t.TempDir(), "outside.jpg")
	writeMovieImage(t, outside)
	row4["artwork"] = map[string]any{
		"fanart_file": outside, "poster_file": filepath.Join(folder4, "poster.jpg"),
		"cover_urls": []any{"https://example.test/cover"},
	}
	if err := media.Save(context.Background(), row4); err != nil {
		t.Fatal(err)
	}
	if d := decideNew(media, nil, video4); DecisionState(d) != "review" || !strings.Contains(DecisionReason(d), "历史图片目标不在影片目录内") {
		t.Fatalf("outside target state=%s reason=%s", DecisionState(d), DecisionReason(d))
	}
}

func TestIncrementalAvailabilityStillsGallery(t *testing.T) {
	media, _, _ := newIncrementalEnv(t)
	folder, video := makeMovieDir(t)
	writeMovieNFO(t, folder, defaultNFO)
	writeMovieImages(t, folder)
	makeOld(t, filepath.Join(folder, "movie.nfo"), filepath.Join(folder, "poster.jpg"), filepath.Join(folder, "fanart.jpg"), filepath.Join(folder, "preview.jpg"))
	if err := os.Remove(filepath.Join(folder, "poster.jpg")); err != nil {
		t.Fatal(err)
	}
	gallery := filepath.Join(folder, "extrafanart")
	if err := os.MkdirAll(gallery, 0o755); err != nil {
		t.Fatal(err)
	}
	writeMovieImage(t, filepath.Join(gallery, "still.jpg"))
	inspector := NewInspector(InspectorConfig{Media: media})
	result, err := inspector.ClassifyGroup(context.Background(), []string{video}, true, true)
	if err != nil {
		t.Fatal(err)
	}
	availability := result["availability"].(map[string]any)
	want := map[string]any{"nfo": true, "title": true, "plot": false, "poster": false, "fanart": true, "stills": 1, "preview": true}
	for key, wantValue := range want {
		if availability[key] != wantValue {
			t.Errorf("availability[%s]=%v want %v (all=%v)", key, availability[key], wantValue, availability)
		}
	}

	// Valid gallery needs no numbered still repair.
	folder2 := filepath.Join(t.TempDir(), "movies2")
	if err := os.MkdirAll(folder2, 0o755); err != nil {
		t.Fatal(err)
	}
	video2 := filepath.Join(folder2, "ABC-123.mp4")
	if err := os.WriteFile(video2, bytes.Repeat([]byte("x"), 300000), 0o644); err != nil {
		t.Fatal(err)
	}
	makeOld(t, video2)
	writeMovieNFO(t, folder2, defaultNFO)
	writeMovieImages(t, folder2)
	makeOld(t, filepath.Join(folder2, "movie.nfo"), filepath.Join(folder2, "poster.jpg"), filepath.Join(folder2, "fanart.jpg"), filepath.Join(folder2, "preview.jpg"))
	if d := decideNew(media, nil, video2); DecisionState(d) != "complete" {
		t.Fatalf("video2 state=%s", DecisionState(d))
	}
	row, _ := media.Lookup(context.Background(), video2)
	row["artwork"] = map[string]any{
		"fanart_file":  filepath.Join(folder2, "fanart.jpg"),
		"poster_file":  filepath.Join(folder2, "poster.jpg"),
		"preview_pics": []any{"https://example.test/still"},
	}
	if err := media.Save(context.Background(), row); err != nil {
		t.Fatal(err)
	}
	gallery2 := filepath.Join(folder2, "extrafanart")
	if err := os.MkdirAll(gallery2, 0o755); err != nil {
		t.Fatal(err)
	}
	broken := filepath.Join(gallery2, "existing.jpg")
	writeMovieText(t, broken, "broken image")
	if d := decideNew(media, nil, video2); DecisionState(d) != "repair" {
		t.Fatalf("broken gallery state=%s reason=%s", DecisionState(d), DecisionReason(d))
	}
	writeMovieImage(t, broken)
	if d := decideNew(media, nil, video2); DecisionState(d) != "complete" {
		t.Fatalf("valid gallery state=%s reason=%s", DecisionState(d), DecisionReason(d))
	}

	// Disabled extra fanarts ignores gallery requirement.
	row, _ = media.Lookup(context.Background(), video2)
	if err := media.Save(context.Background(), row); err != nil {
		t.Fatal(err)
	}
	config := map[string]any{"summarizer": map[string]any{"extra_fanarts": map[string]any{"enabled": false}}}
	if err := os.Remove(broken); err != nil {
		t.Fatal(err)
	}
	if d := decideNew(media, config, video2); DecisionState(d) != "complete" {
		t.Fatalf("disabled extra fanarts state=%s reason=%s", DecisionState(d), DecisionReason(d))
	}
}

func TestIncrementalDeferActiveAndRecent(t *testing.T) {
	media, _, _ := newIncrementalEnv(t)
	folder, video := makeMovieDir(t)
	writeMovieNFO(t, folder, defaultNFO)
	writeMovieImages(t, folder)
	makeOld(t, filepath.Join(folder, "movie.nfo"), filepath.Join(folder, "poster.jpg"), filepath.Join(folder, "fanart.jpg"), filepath.Join(folder, "preview.jpg"))
	// Recent write defers.
	now := time.Now()
	if err := os.Chtimes(video, now, now); err != nil {
		t.Fatal(err)
	}
	d := decideNew(media, nil, video)
	if DecisionState(d) != "deferred" || !strings.Contains(DecisionReason(d), "视频在最近 15 秒内有写入") {
		t.Fatalf("recent state=%s reason=%s", DecisionState(d), DecisionReason(d))
	}
	makeOld(t, video)
	// Active job defers.
	inspector := NewInspector(InspectorConfig{Media: media, ActivePaths: map[string]bool{PathKey(video): true}})
	d = inspector.Classify(context.Background(), video, true)
	if DecisionState(d) != "deferred" || DecisionReason(d) != "影片正在排队、处理或补图，暂不重复操作" {
		t.Fatalf("active state=%s reason=%s", DecisionState(d), DecisionReason(d))
	}
	// Empty file defers before stability check.
	empty := filepath.Join(folder, "EMPTY-001.mp4")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	d = decideNew(media, nil, empty)
	if DecisionState(d) != "deferred" || DecisionReason(d) != "视频为空，可能仍在下载" {
		t.Fatalf("empty state=%s reason=%s", DecisionState(d), DecisionReason(d))
	}
}

func TestIncrementalScanCacheCatalogAndMultipart(t *testing.T) {
	ctx := context.Background()
	media, store, _ := newIncrementalEnv(t)
	folder, video := makeMovieDir(t)
	writeMovieNFO(t, folder, defaultNFO)
	writeMovieImages(t, folder)
	makeOld(t, filepath.Join(folder, "movie.nfo"), filepath.Join(folder, "poster.jpg"), filepath.Join(folder, "fanart.jpg"), filepath.Join(folder, "preview.jpg"))

	inspector := NewInspector(InspectorConfig{Media: media, Tasks: store, Config: nil})
	result, err := inspector.ClassifyGroup(ctx, []string{video}, true, true)
	if err != nil || DecisionState(result) != "complete" {
		t.Fatalf("classify_group=%v err=%v", result, err)
	}
	filmID := DiscoveryID(video)
	if detail, _ := store.CatalogDetail(ctx, filmID); detail == nil {
		t.Fatalf("catalog entry %s not indexed", filmID)
	}
	// Cache hit restores a deleted catalog entry.
	if _, err := store.DeleteCatalogEntries(ctx, []string{filmID}); err != nil {
		t.Fatal(err)
	}
	inspector2 := NewInspector(InspectorConfig{Media: media, Tasks: store})
	result2, err := inspector2.ClassifyGroup(ctx, []string{video}, true, true)
	if err != nil || DecisionState(result2) != "complete" {
		t.Fatalf("cached result=%v err=%v", result2, err)
	}
	if detail, _ := store.CatalogDetail(ctx, filmID); detail == nil {
		t.Fatal("cache hit did not restore catalog entry")
	}
	// NFO edit invalidates the directory signature -> review.
	writeMovieNFO(t, folder, `<movie><title>Conflict</title><uniqueid type="num">XYZ-789</uniqueid></movie>`)
	inspector3 := NewInspector(InspectorConfig{Media: media, Tasks: store})
	result3, err := inspector3.ClassifyGroup(ctx, []string{video}, true, true)
	if err != nil || DecisionState(result3) != "review" {
		t.Fatalf("edited NFO cached result=%v err=%v", result3, err)
	}

	// Multipart group has one decision and preserves all parts.
	folder2 := filepath.Join(t.TempDir(), "movies2")
	if err := os.MkdirAll(folder2, 0o755); err != nil {
		t.Fatal(err)
	}
	part1 := filepath.Join(folder2, "ABC-123-CD1.mp4")
	part2 := filepath.Join(folder2, "ABC-123-CD2.mp4")
	for _, p := range []string{part1, part2} {
		if err := os.WriteFile(p, bytes.Repeat([]byte("x"), 40), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	makeOld(t, part1, part2)
	writeMovieNFO(t, folder2, defaultNFO)
	writeMovieImages(t, folder2)
	makeOld(t, filepath.Join(folder2, "movie.nfo"), filepath.Join(folder2, "poster.jpg"), filepath.Join(folder2, "fanart.jpg"), filepath.Join(folder2, "preview.jpg"))
	inspector4 := NewInspector(InspectorConfig{Media: media, Tasks: store})
	multipart, err := inspector4.ClassifyGroup(ctx, []string{part1, part2}, false, true)
	if err != nil || DecisionState(multipart) != "complete" || len(ToStrings(multipart["files"])) != 2 {
		t.Fatalf("multipart=%v err=%v", multipart, err)
	}

	// Directory is enumerated once per inspection.
	folder3, video3 := makeMovieDir(t)
	writeMovieNFO(t, folder3, defaultNFO)
	writeMovieImages(t, folder3)
	makeOld(t, filepath.Join(folder3, "movie.nfo"), filepath.Join(folder3, "poster.jpg"), filepath.Join(folder3, "fanart.jpg"), filepath.Join(folder3, "preview.jpg"))
	inspector5 := NewInspector(InspectorConfig{Media: media})
	_ = inspector5.Classify(ctx, video3, true)
	_ = inspector5.Classify(ctx, video3, true)
	inspector5.mu.Lock()
	listingCount := len(inspector5.listings)
	inspector5.mu.Unlock()
	if listingCount != 1 {
		t.Fatalf("directory listings=%d want 1", listingCount)
	}
}

func TestGroupVideosMultipartAndAmbiguity(t *testing.T) {
	dir := t.TempDir()
	p1 := filepath.Join(dir, "ABC-123-CD1.mp4")
	p2 := filepath.Join(dir, "ABC-123-CD2.mp4")
	groups, ambiguous := GroupVideos([]string{p2, p1})
	if len(ambiguous) != 0 || len(groups) != 1 || len(groups[0]) != 2 {
		t.Fatalf("groups=%v ambiguous=%v", groups, ambiguous)
	}
	if filepath.Base(groups[0][0]) != "ABC-123-CD1.mp4" {
		t.Fatalf("part ordering wrong: %v", groups[0])
	}
	dup := filepath.Join(dir, "ABC-123-copy.mp4")
	other := filepath.Join(dir, "DEF-456.mp4")
	groups, ambiguous = GroupVideos([]string{p1, dup, other})
	if len(groups) != 1 || filepath.Base(groups[0][0]) != "DEF-456.mp4" {
		t.Fatalf("groups=%v", groups)
	}
	if len(ambiguous) != 1 || DecisionState(ambiguous[0]) != "review" ||
		!strings.Contains(DecisionReason(ambiguous[0]), "同番号文件的分 P 编号不明确或重复") {
		t.Fatalf("ambiguous=%v", ambiguous)
	}
}

func TestCopyPlotDecisionParity(t *testing.T) {
	media, _, _ := newIncrementalEnv(t)
	folder, video := makeMovieDir(t)
	writeMovieNFO(t, folder, defaultNFO)
	writeMovieImages(t, folder)
	makeOld(t, filepath.Join(folder, "movie.nfo"), filepath.Join(folder, "poster.jpg"), filepath.Join(folder, "fanart.jpg"), filepath.Join(folder, "preview.jpg"))
	decision := decideNew(media, nil, video)
	if DecisionState(decision) != "complete" {
		t.Fatalf("base state=%s", DecisionState(decision))
	}
	configOn := map[string]any{"copywriting": map[string]any{"fetch": true, "translate": false}}
	copied := CopyPlotDecision(decision, configOn, nil)
	if DecisionState(copied) != "copy" || DecisionLabel(copied) != "补简介" {
		t.Fatalf("copy decision=%v", copied)
	}
	if !strings.Contains(DecisionReason(copied), "NFO 缺少简介，按预设补抓简介（DMM/FANZA → Jav321（内置简介））") {
		t.Fatalf("copy reason=%q", DecisionReason(copied))
	}
	if gaps := ToStrings(copied["gaps"]); len(gaps) != 1 || gaps[0] != "简介" {
		t.Fatalf("copy gaps=%v", copied["gaps"])
	}
	if actions := ToStrings(copied["actions"]); len(actions) != 1 || actions[0] != "补抓简介（DMM/FANZA → Jav321（内置简介））" {
		t.Fatalf("copy actions=%v", copied["actions"])
	}
	configOff := map[string]any{"copywriting": map[string]any{"fetch": false, "translate": false}}
	skip := CopyPlotDecision(decision, configOff, nil)
	if DecisionState(skip) != "complete" || !strings.Contains(DecisionReason(skip), "预设未开启简介抓取") {
		t.Fatalf("off reason=%q state=%s", DecisionReason(skip), DecisionState(skip))
	}
	if actions := ToStrings(skip["actions"]); len(actions) != 1 || actions[0] != "跳过" {
		t.Fatalf("off actions=%v", skip["actions"])
	}
	configEmpty := map[string]any{"copywriting": map[string]any{"fetch": true, "copy_crawlers": []any{}}}
	empty := CopyPlotDecision(decision, configEmpty, nil)
	if DecisionState(empty) != "complete" || !strings.Contains(DecisionReason(empty), "文案爬虫列表为空") {
		t.Fatalf("empty copiers reason=%q", DecisionReason(empty))
	}
	manual := map[string]map[string]any{"ABC-123": {"plot": "人工简介"}}
	protected := CopyPlotDecision(decision, configOn, manual)
	if DecisionState(protected) != "complete" || !strings.Contains(DecisionReason(protected), "人工简介已保护") {
		t.Fatalf("manual reason=%q", DecisionReason(protected))
	}
	// NFO with plot -> complete with explicit reason append.
	writeMovieNFO(t, folder, strings.Replace(defaultNFO, "</movie>", "<plot>已有简介</plot></movie>", 1))
	makeOld(t, filepath.Join(folder, "movie.nfo"))
	decisionWithPlot := decideNew(media, nil, video)
	copiedPlot := CopyPlotDecision(decisionWithPlot, configOn, nil)
	if DecisionState(copiedPlot) != "complete" || !strings.Contains(DecisionReason(copiedPlot), "NFO 简介已存在") {
		t.Fatalf("plot decision=%v", copiedPlot)
	}
	if gaps := ToStrings(copiedPlot["gaps"]); len(gaps) != 0 {
		t.Fatalf("plot gaps=%v", gaps)
	}
	// Readonly missing plot -> review.
	readonly := Decision{}
	for k, v := range decision {
		readonly[k] = v
	}
	readonly["readonly"] = true
	readonly["nfo_plot"] = ""
	ro := CopyPlotDecision(readonly, configOn, nil)
	if DecisionState(ro) != "review" || DecisionLabel(ro) != "待检查" || !strings.Contains(DecisionReason(ro), "目录只读，无法写入") {
		t.Fatalf("readonly decision=%v", ro)
	}
	// Repair with missing plot -> copy_needed.
	repair := Decision{}
	for k, v := range decision {
		repair[k] = v
	}
	repair["state"] = "repair"
	repair["label"] = "待补全"
	repair["nfo_plot"] = ""
	repair["preview_missing"] = true
	repaired := CopyPlotDecision(repair, configOn, nil)
	if DecisionState(repaired) != "repair" || !ToBool(repaired["copy_needed"]) ||
		!strings.Contains(DecisionReason(repaired), "另需按预设补抓简介") {
		t.Fatalf("repair decision=%v", repaired)
	}
	actions := ToStrings(repaired["actions"])
	joined := strings.Join(actions, "|")
	if !strings.Contains(joined, "补齐缺失图片") || !strings.Contains(joined, "补抓简介") || !strings.Contains(joined, "本地生成预览（不联网）") {
		t.Fatalf("repair actions=%v", actions)
	}
	if gaps := ToStrings(repaired["gaps"]); !containsString(gaps, "简介") || !containsString(gaps, "预览") {
		t.Fatalf("repair gaps=%v", gaps)
	}
}

func TestReviewGuardWholeBatchPrecheck(t *testing.T) {
	media, _, _ := newIncrementalEnv(t)
	folder, video := makeMovieDir(t)
	writeMovieNFO(t, folder, `<movie><title>Conflict</title><num>XYZ-999</num></movie>`)
	makeOld(t, filepath.Join(folder, "movie.nfo"))
	inspector := NewInspector(InspectorConfig{Media: media})
	err := inspector.GuardGroups(context.Background(), [][]string{{video}})
	if err == nil {
		t.Fatal("expected review_guard veto")
	}
	want := "强制重刮已终止：1 组影片需要人工确认（待检查）。ABC-123.mp4：NFO 影片标识与视频文件名冲突。未创建子任务。"
	if err.Error() != want {
		t.Fatalf("guard error=\n%q\nwant\n%q", err.Error(), want)
	}
	if row, _ := media.Lookup(context.Background(), video); row != nil {
		t.Fatal("review_guard must not learn/write media index")
	}
	// A new file still creates a child after the guard.
	folder2 := filepath.Join(t.TempDir(), "movies2")
	if err := os.MkdirAll(folder2, 0o755); err != nil {
		t.Fatal(err)
	}
	fresh := filepath.Join(folder2, "DEF-456.mp4")
	if err := os.WriteFile(fresh, bytes.Repeat([]byte("x"), 100), 0o644); err != nil {
		t.Fatal(err)
	}
	makeOld(t, fresh)
	if err := inspector.GuardGroups(context.Background(), [][]string{{fresh}}); err != nil {
		t.Fatalf("new file should pass guard: %v", err)
	}
	// Deferred-only batch -> 暂缓处理 label.
	folder3 := filepath.Join(t.TempDir(), "movies3")
	if err := os.MkdirAll(folder3, 0o755); err != nil {
		t.Fatal(err)
	}
	recent := filepath.Join(folder3, "GHI-321.mp4")
	if err := os.WriteFile(recent, bytes.Repeat([]byte("x"), 100), 0o644); err != nil {
		t.Fatal(err)
	}
	err = inspector.GuardGroups(context.Background(), [][]string{{recent}})
	if err == nil || !strings.Contains(err.Error(), "（暂缓处理）") || !strings.Contains(err.Error(), "最近 15 秒内有写入") {
		t.Fatalf("deferred guard error=%v", err)
	}
	// More than eight blocked groups reports the extra count.
	blocked := make([][]string, 0, 10)
	for i := 0; i < 10; i++ {
		dir := filepath.Join(t.TempDir(), "m")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		vid := filepath.Join(dir, "ABC-123.mp4")
		if err := os.WriteFile(vid, bytes.Repeat([]byte("x"), 100), 0o644); err != nil {
			t.Fatal(err)
		}
		makeOld(t, vid)
		writeMovieNFO(t, dir, `<movie><title>Conflict</title><num>XYZ-999</num></movie>`)
		makeOld(t, filepath.Join(dir, "movie.nfo"))
		blocked = append(blocked, []string{vid})
	}
	err = inspector.GuardGroups(context.Background(), blocked)
	if err == nil || !strings.Contains(err.Error(), "另有 2 组") {
		t.Fatalf("multi guard error=%v", err)
	}
}

func TestMediaIndexSchemaCacheFingerprintValidations(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	media, err := OpenMediaIndex(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer media.Close()
	var journal string
	if err := media.DB().QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journal); err != nil || strings.ToLower(journal) != "wal" {
		t.Fatalf("journal=%q err=%v", journal, err)
	}
	rows, err := media.DB().QueryContext(ctx, "SELECT name FROM sqlite_master WHERE type='table' ORDER BY name")
	if err != nil {
		t.Fatal(err)
	}
	tables := []string{}
	for rows.Next() {
		var name string
		_ = rows.Scan(&name)
		tables = append(tables, name)
	}
	rows.Close()
	if strings.Join(tables, ",") != "files,media,scan_cache" {
		t.Fatalf("tables=%v", tables)
	}
	var indexCount int
	_ = media.DB().QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='index' AND name='media_candidates'").Scan(&indexCount)
	if indexCount != 1 {
		t.Fatalf("media_candidates index missing")
	}

	// scan_cache write/read.
	decision := map[string]any{"state": "complete", "reason": "cached"}
	if cached, err := media.ScanCache(ctx, `["a"]`, "sig1", decision); err != nil || cached != nil {
		t.Fatalf("scan_cache write=%v err=%v", cached, err)
	}
	cached, err := media.ScanCache(ctx, `["a"]`, "sig1", nil)
	if err != nil || cached == nil || cached["state"] != "complete" {
		t.Fatalf("scan_cache read=%v err=%v", cached, err)
	}
	if miss, _ := media.ScanCache(ctx, `["a"]`, "other", nil); miss != nil {
		t.Fatalf("scan_cache signature should miss: %v", miss)
	}

	// media save/lookup/records_for/candidates.
	video := filepath.Join(t.TempDir(), "ABC-168.mp4")
	record := map[string]any{"path": video, "size": int64(1234), "identity": "abc168", "fingerprint": "fp"}
	if err := media.Save(ctx, record); err != nil {
		t.Fatal(err)
	}
	loaded, err := media.Lookup(ctx, video)
	if err != nil || loaded == nil || rawString(loaded, "fingerprint") != "fp" {
		t.Fatalf("lookup=%v err=%v", loaded, err)
	}
	records, err := media.RecordsFor(ctx, []string{video})
	if err != nil || len(records) != 1 || records[rawString(record, "path")] == nil {
		t.Fatalf("records_for=%v err=%v", records, err)
	}
	candidates, err := media.Candidates(ctx, 1234, "abc168")
	if err != nil || len(candidates) != 1 {
		t.Fatalf("candidates=%v err=%v", candidates, err)
	}
	found, identities, err := media.CandidatesFor(ctx, []string{video})
	if err != nil || !identities["abc168"] || len(found[CandidateKey{Size: 1234, Identity: "abc168"}]) != 1 {
		t.Fatalf("candidates_for=%v %v err=%v", found, identities, err)
	}

	// validations round trip.
	imagePath := filepath.Join(t.TempDir(), "poster.jpg")
	writeMovieImage(t, imagePath)
	info, _ := os.Stat(imagePath)
	state := FileState{Size: info.Size(), MtimeNS: info.ModTime().UnixNano(), CtimeNS: fileCtimeNs(info), OK: true}
	if n, err := media.SaveValidations(ctx, map[string]FileState{PathKey(imagePath): state}); err != nil || n != 1 {
		t.Fatalf("save validations=%d err=%v", n, err)
	}
	validations, err := media.Validations(ctx, []string{imagePath})
	if err != nil || validations[PathKey(imagePath)] != state {
		t.Fatalf("validations=%v err=%v", validations, err)
	}

	// fingerprint parity with Python algorithm (precomputed digest from Python).
	fpFile := filepath.Join(t.TempDir(), "sample.bin")
	payload := make([]byte, 200000)
	for i := range payload {
		payload[i] = byte((i * 37) % 256)
	}
	if err := os.WriteFile(fpFile, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	fp, err := Fingerprint(fpFile)
	if err != nil {
		t.Fatal(err)
	}
	const wantDigest = "818b758dc0fd2521440e1cb0887286d11d293a3c781a5a9f6abe767099ccdc16"
	if fp != wantDigest {
		t.Fatalf("fingerprint=%s want %s", fp, wantDigest)
	}
}
