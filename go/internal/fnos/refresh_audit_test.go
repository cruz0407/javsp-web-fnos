package fnos

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"javsp-go/internal/imaging"
)

const (
	filmGUID   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	dirGUID    = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	sharedGUID = "dddddddddddddddddddddddddddddddd"
	otherGUID  = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
)

type auditFixture struct {
	*fixture
	folder string
	source string
}

func newAuditFixture(t *testing.T) *auditFixture {
	t.Helper()
	f := newFixture(t)
	stubWebPEncoderIfUnavailable(t)
	folder := filepath.Join(f.media, "ABC-123")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	writeBytes(t, filepath.Join(folder, "ABC-123.mp4"), []byte("video-synthetic"))
	writeFile(t, filepath.Join(folder, "movie.nfo"), testNFO)
	f.addItem(filmGUID, "Video", "/host/ABC-123/ABC-123.mp4", "合成影片")
	f.addItem(dirGUID, "Directory", "/host/ABC-123", "合成影片")
	source := filepath.Join(folder, "poster.png")
	writePicture(t, source, makeTestPicture(t, [3]uint8{200, 30, 30}, 400, 600))
	return &auditFixture{fixture: f, folder: folder, source: source}
}

func (a *auditFixture) poster(guid string) string {
	rows := a.fetch("SELECT posters FROM item WHERE guid=?", guid)
	if len(rows) == 0 || rows[0]["posters"] == nil {
		return ""
	}
	return pythonStr(rows[0]["posters"])
}

func (a *auditFixture) target(relative string) string { return TargetPath(a.img, relative) }

func (a *auditFixture) versionedPosterFiles() []string {
	files := []string{}
	_ = filepath.WalkDir(a.img, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return nil
		}
		if strings.Contains(entry.Name(), "poster-") && strings.HasSuffix(entry.Name(), ".webp") {
			rel, _ := filepath.Rel(a.img, path)
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	return files
}

func (a *auditFixture) writeDisplay(t *testing.T, img image.Image, name string, format string, quality int) string {
	t.Helper()
	path := filepath.Join(a.cacheDir, name)
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if format == "jpeg" {
		if err := jpeg.Encode(f, img, &jpeg.Options{Quality: quality}); err != nil {
			t.Fatal(err)
		}
	} else {
		if err := png.Encode(f, img); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func (a *auditFixture) displayFromSource(t *testing.T, format string, quality int, sizeW, sizeH int, crop *[4]int, suffix string) string {
	t.Helper()
	img, err := imaging.DecodeFile(a.source)
	if err != nil {
		t.Fatal(err)
	}
	current := imaging.ToRGB(img)
	if crop != nil {
		current = imaging.CropImage(current, imaging.CropBox{X0: crop[0], Y0: crop[1], X1: crop[2], Y1: crop[3]})
	}
	if current.Bounds().Dx() != sizeW || current.Bounds().Dy() != sizeH {
		current = imaging.Resize(current, sizeW, sizeH)
	}
	name := "thumb-" + filmGUID + "-" + suffix + ".webp"
	return a.writeDisplay(t, current, name, format, quality)
}

func TestAuditStaleDisplayRefreshedOnUnchangedSync(t *testing.T) {
	a := newAuditFixture(t)
	a.baseline()
	before := a.poster(filmGUID)
	if before == "" || a.poster(dirGUID) != before {
		t.Fatalf("baseline posters = %q / %q", before, a.poster(dirGUID))
	}
	beforeFile := a.target(before)
	if !fileExists(beforeFile) {
		t.Fatal("baseline target file missing")
	}
	stale := a.writeDisplay(t, makeTestPicture(t, [3]uint8{30, 200, 30}, 400, 600), "thumb-"+filmGUID+"-400.webp", "png", 0)
	logs := []string{}
	summary := RunOnce(a.settings, func(line string) { logs = append(logs, line) }, RunOptions{Mode: "manual"})
	if summary.Found != 0 {
		t.Errorf("metadata unchanged must still enter audit with found=0, got %d", summary.Found)
	}
	counts := summary.ThumbAudit
	if counts.Checked != 1 || counts.Detected != 1 || counts.Refreshed != 1 || counts.Failed != 0 || counts.Unverified != 0 {
		t.Fatalf("audit counts = checked %d detected %d refreshed %d failed %d unverified %d",
			counts.Checked, counts.Detected, counts.Refreshed, counts.Failed, counts.Unverified)
	}
	if summary.ThumbDetected != 1 || summary.ThumbRefreshed != 1 || summary.ThumbFailed != 0 || summary.ThumbUnverified != 0 {
		t.Errorf("summary thumb fields = %d/%d/%d/%d", summary.ThumbDetected, summary.ThumbRefreshed, summary.ThumbFailed, summary.ThumbUnverified)
	}
	after := a.poster(filmGUID)
	if after == before {
		t.Error("confirmed stale display must move to a new version path")
	}
	if a.poster(dirGUID) != after {
		t.Errorf("dir row must migrate together: %q vs %q", a.poster(dirGUID), after)
	}
	if fileExists(beforeFile) {
		t.Error("unreferenced old target file must be cleaned up")
	}
	if fileExists(stale) {
		t.Error("stale 400px display cache must be deleted only after a confirmed refresh")
	}
	if files := a.versionedPosterFiles(); len(files) != 1 {
		t.Errorf("versioned poster files = %v, want 1", files)
	}
	img, err := imaging.DecodeFile(a.target(after))
	if err != nil {
		t.Fatal(err)
	}
	r, g, _, _ := img.At(350, 100).RGBA()
	if !(r>>8 > (g>>8)+50) {
		t.Errorf("refreshed target pixel = r%d g%d, want the current red source poster", r>>8, g>>8)
	}
	if !strings.Contains(strings.Join(logs, "\n"), "展示图巡检") {
		t.Errorf("logs missing 展示图巡检: %v", logs)
	}
}

func TestAuditFreshCompressionAndCropZeroWrites(t *testing.T) {
	a := newAuditFixture(t)
	a.baseline()
	display := a.displayFromSourceKeepSize(t, "jpeg", 45, "400")
	crop := [4]int{0, 100, 400, 500}
	cropped := a.displayFromSource(t, "png", 0, 400, 400, &crop, "400crop")
	targetRel := a.poster(filmGUID)
	targetPath := a.target(targetRel)
	targetInfo, _ := os.Stat(targetPath)
	targetBytes := mustReadBytes(t, targetPath)
	displayBytes := mustReadBytes(t, display)
	croppedBytes := mustReadBytes(t, cropped)
	before := snapshotFiles(t, a.img)
	updateTime := pythonStr(a.fetch("SELECT update_time FROM item WHERE guid=?", filmGUID)[0]["update_time"])
	result := AuditRun(a.settings, nil, AuditOptions{Scope: "full"})
	if result.Detected != 0 || result.Refreshed != 0 || result.Failed != 0 || result.Unverified != 0 {
		t.Errorf("normal compression/crop must be fresh: detected %d refreshed %d failed %d unverified %d",
			result.Detected, result.Refreshed, result.Failed, result.Unverified)
	}
	if result.Fresh < 1 {
		t.Errorf("fresh = %d, want >= 1", result.Fresh)
	}
	if !bytes.Equal(mustReadBytes(t, display), displayBytes) || !bytes.Equal(mustReadBytes(t, cropped), croppedBytes) {
		t.Error("fresh audit must not rewrite display cache files")
	}
	afterInfo, _ := os.Stat(targetPath)
	if afterInfo.ModTime().UnixNano() != targetInfo.ModTime().UnixNano() || !bytes.Equal(mustReadBytes(t, targetPath), targetBytes) {
		t.Error("fresh audit must not touch the target WebP")
	}
	if snapshotFiles(t, a.img) != before {
		t.Error("fresh audit must not change any artwork file")
	}
	if pythonStr(a.fetch("SELECT update_time FROM item WHERE guid=?", filmGUID)[0]["update_time"]) != updateTime {
		t.Error("fresh audit must not bump update_time")
	}
	// Running again stays fresh with zero writes.
	again := AuditRun(a.settings, nil, AuditOptions{Scope: "full"})
	if again.Detected != 0 || again.Refreshed != 0 {
		t.Errorf("second audit = detected %d refreshed %d", again.Detected, again.Refreshed)
	}
}

func (a *auditFixture) displayFromSourceKeepSize(t *testing.T, format string, quality int, suffix string) string {
	t.Helper()
	img, err := imaging.DecodeFile(a.source)
	if err != nil {
		t.Fatal(err)
	}
	name := "thumb-" + filmGUID + "-" + suffix + ".webp"
	return a.writeDisplay(t, imaging.ToRGB(img), name, format, quality)
}

func TestAuditUnreadableAndUncertainAreUnverified(t *testing.T) {
	a := newAuditFixture(t)
	a.baseline()
	before := a.poster(filmGUID)
	// Corrupt display bytes -> unverified, no refresh, corrupt file retained.
	corrupt := filepath.Join(a.cacheDir, "thumb-"+filmGUID+"-400.webp")
	writeBytes(t, corrupt, []byte("not-an-image"))
	result := AuditRun(a.settings, nil, AuditOptions{Scope: "full"})
	if result.Detected != 0 || result.Refreshed != 0 || result.Failed != 0 || result.Unverified != 1 {
		t.Fatalf("corrupt display = detected %d refreshed %d failed %d unverified %d",
			result.Detected, result.Refreshed, result.Failed, result.Unverified)
	}
	item := result.Items[0]
	if item["status"] != "unverified" || !strings.Contains(pythonStr(item["reason"]), "无法检测") {
		t.Errorf("corrupt item = %v", item)
	}
	if a.poster(filmGUID) != before || !fileExists(corrupt) {
		t.Error("corrupt display must not refresh or be deleted")
	}
	// A 16% blend is between FRESH_MAE and STALE_MAE -> unverified ("不足以确证").
	os.Remove(corrupt)
	sourceImg, err := imaging.DecodeFile(a.source)
	if err != nil {
		t.Fatal(err)
	}
	src := imaging.ToRGB(sourceImg)
	old := imaging.Fill(src.Bounds().Dx(), src.Bounds().Dy(), color.NRGBA{R: 30, G: 200, B: 30, A: 255})
	blended := image.NewNRGBA(src.Bounds())
	for y := 0; y < src.Bounds().Dy(); y++ {
		for x := 0; x < src.Bounds().Dx(); x++ {
			a1 := src.NRGBAAt(x, y)
			b1 := old.NRGBAAt(x, y)
			blended.SetNRGBA(x, y, color.NRGBA{
				R: uint8(float64(a1.R)*0.84 + float64(b1.R)*0.16),
				G: uint8(float64(a1.G)*0.84 + float64(b1.G)*0.16),
				B: uint8(float64(a1.B)*0.84 + float64(b1.B)*0.16),
				A: 255,
			})
		}
	}
	blendPath := a.writeDisplay(t, blended, "thumb-"+filmGUID+"-400.webp", "png", 0)
	uncertain := AuditRun(a.settings, nil, AuditOptions{Scope: "full"})
	if uncertain.Detected != 0 || uncertain.Refreshed != 0 || uncertain.Unverified != 1 {
		t.Fatalf("blended display = detected %d refreshed %d unverified %d", uncertain.Detected, uncertain.Refreshed, uncertain.Unverified)
	}
	if reason := pythonStr(uncertain.Items[0]["reason"]); !strings.Contains(reason, "无法检测") || !strings.Contains(reason, "不足以确证") {
		t.Errorf("blended reason = %q", reason)
	}
	if a.poster(filmGUID) != before || !fileExists(blendPath) {
		t.Error("uncertain display must not refresh or be deleted")
	}
}

func TestAuditDatabaseUnavailableMarksUnverifiedWithoutAdvancingCursor(t *testing.T) {
	a := newAuditFixture(t)
	a.baseline()
	a.writeDisplay(t, makeTestPicture(t, [3]uint8{30, 200, 30}, 400, 600), "thumb-"+filmGUID+"-400.webp", "png", 0)
	// Seed a rotation cursor, then make the fnOS database unavailable.
	limit := 1
	if err := saveAuditState(&auditState{Version: 1, Cursor: "0000", Failures: map[string]*auditFailure{}}); err != nil {
		t.Fatal(err)
	}
	a.settings.TrimDB = filepath.Join(a.root, "gone.db")
	result := AuditRun(a.settings, nil, AuditOptions{Scope: "incremental", Limit: &limit})
	if result.Unverified == 0 || result.Items[0]["status"] != "unverified" || !strings.Contains(pythonStr(result.Items[0]["reason"]), "数据库不可用") {
		t.Errorf("db unavailable audit = %+v", result)
	}
	if state := loadAuditState(); state.Cursor != "0000" {
		t.Errorf("cursor advanced to %q even though the database was unavailable", state.Cursor)
	}
}

func TestAuditFingerprintShapeIsStablePerFingerprint(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "poster.png")
	writeBytes(t, source, []byte("s"))
	target := filepath.Join(dir, "target.webp")
	writeBytes(t, target, []byte("tt"))
	candidate := filepath.Join(dir, "cache.webp")
	writeBytes(t, candidate, []byte("ccc"))
	files := []cacheFile{{Path: candidate, Relative: "cache.webp"}}
	first := auditFingerprint(source, "/ab/cd/poster.webp", target, files)
	if len(first) != 64 {
		t.Fatalf("fingerprint = %q, want sha256 hex", first)
	}
	if second := auditFingerprint(source, "/ab/cd/poster.webp", target, files); second != first {
		t.Error("fingerprint must be deterministic")
	}
	writeBytes(t, candidate, []byte("changed!"))
	if third := auditFingerprint(source, "/ab/cd/poster.webp", target, files); third == first {
		t.Error("fingerprint must change when a display cache marker changes")
	}
}

func TestAuditUnmountedCacheMarksAllUnverified(t *testing.T) {
	a := newAuditFixture(t)
	a.baseline()
	missing := filepath.Join(a.root, "no-default-cache-2")
	DefaultCacheDirs = []string{missing}
	t.Setenv(CacheEnv, filepath.Join(a.root, "no-env-cache"))
	result := AuditRun(a.settings, nil, AuditOptions{Scope: "full"})
	if result.Unverified != 1 || result.Checked != 1 || result.Refreshed != 0 || result.Detected != 0 {
		t.Fatalf("unmounted audit = checked %d unverified %d detected %d refreshed %d",
			result.Checked, result.Unverified, result.Detected, result.Refreshed)
	}
	if !strings.Contains(pythonStr(result.Items[0]["reason"]), "无法检测") {
		t.Errorf("reason = %q", result.Items[0]["reason"])
	}
	if !strings.Contains(pythonStr(result.Cache["note"]), "未挂载") {
		t.Errorf("cache note = %q", result.Cache["note"])
	}
}

func TestAuditCurrentCacheMissingAfterRefresh(t *testing.T) {
	a := newAuditFixture(t)
	a.baseline()
	a.writeDisplay(t, makeTestPicture(t, [3]uint8{30, 200, 30}, 400, 600), "thumb-"+filmGUID+"-400.webp", "png", 0)
	first := RunOnce(a.settings, nil, RunOptions{Mode: "manual"})
	if first.ThumbAudit.Refreshed != 1 {
		t.Fatalf("first audit refreshed = %d, want 1", first.ThumbAudit.Refreshed)
	}
	current := a.poster(filmGUID)
	updateTime := pythonStr(a.fetch("SELECT update_time FROM item WHERE guid=?", filmGUID)[0]["update_time"])
	info, _ := os.Stat(a.target(current))
	second := RunOnce(a.settings, nil, RunOptions{Mode: "manual"})
	if second.ThumbAudit.Detected != 0 || second.ThumbAudit.Refreshed != 0 || second.ThumbAudit.Fresh != 0 {
		t.Errorf("second audit = detected %d refreshed %d fresh %d",
			second.ThumbAudit.Detected, second.ThumbAudit.Refreshed, second.ThumbAudit.Fresh)
	}
	if second.ThumbAudit.Unverified != 1 {
		t.Errorf("second audit unverified = %d, want 1 (current rel has no 400px cache)", second.ThumbAudit.Unverified)
	}
	if a.poster(filmGUID) != current {
		t.Error("poster changed on second audit")
	}
	if pythonStr(a.fetch("SELECT update_time FROM item WHERE guid=?", filmGUID)[0]["update_time"]) != updateTime {
		t.Error("update_time bumped on second audit")
	}
	afterInfo, _ := os.Stat(a.target(current))
	if afterInfo.ModTime().UnixNano() != info.ModTime().UnixNano() {
		t.Error("target file rewritten on second audit")
	}
	entries, _ := filepath.Glob(filepath.Join(a.cacheDir, "*"+filmGUID+"*"))
	if len(entries) != 0 {
		t.Errorf("cache files still present: %v", entries)
	}
}

func TestAuditSharedAndExternalReferencesProtected(t *testing.T) {
	a := newAuditFixture(t)
	marker := filepath.Join(a.folder, MANUAL_MARKER)
	writeFile(t, marker, `{"manual": true}`)
	sourceBytes := mustReadBytes(t, a.source)
	a.baseline()
	a.writeDisplay(t, makeTestPicture(t, [3]uint8{30, 200, 30}, 400, 600), "thumb-"+filmGUID+"-400.webp", "png", 0)
	current := a.poster(filmGUID)
	// A shared row referencing the same path must migrate with the film; an
	// external/manual poster row must stay untouched.
	a.addItem(sharedGUID, "Video", "/host/OTHER/other.mp4", "共享")
	a.exec("UPDATE item SET posters=? WHERE guid=?", current, sharedGUID)
	a.addItem(otherGUID, "Video", "/host/OTHER/foreign.mp4", "外部")
	a.exec("UPDATE item SET posters='/zz/yy/poster-foreign.webp' WHERE guid=?", otherGUID)
	foreign := filepath.Join(a.img, "zz", "yy", "poster-foreign.webp")
	if err := os.MkdirAll(filepath.Dir(foreign), 0o755); err != nil {
		t.Fatal(err)
	}
	writeBytes(t, foreign, []byte("foreign"))
	result := AuditRun(a.settings, nil, AuditOptions{Scope: "full"})
	if result.Refreshed != 1 {
		t.Fatalf("refreshed = %d, want 1\nitems=%v", result.Refreshed, result.Items)
	}
	if a.poster(sharedGUID) != a.poster(filmGUID) {
		t.Errorf("shared reference not migrated: %q vs %q", a.poster(sharedGUID), a.poster(filmGUID))
	}
	if a.poster(otherGUID) != "/zz/yy/poster-foreign.webp" || string(mustReadBytes(t, foreign)) != "foreign" {
		t.Error("external poster row/file must be untouched")
	}
	if mustRead(t, marker) != `{"manual": true}` || !bytes.Equal(mustReadBytes(t, a.source), sourceBytes) {
		t.Error("manual marker / source file must not be modified")
	}
	// An external poster on the film itself is protected: no refresh, no cache delete.
	a.exec("UPDATE item SET posters='/custom/manual-poster.webp' WHERE guid=?", filmGUID)
	externalDisplay := a.writeDisplay(t, makeTestPicture(t, [3]uint8{30, 200, 30}, 400, 600), "thumb-"+filmGUID+"-400.webp", "png", 0)
	protected := AuditRun(a.settings, nil, AuditOptions{Scope: "full"})
	if protected.Detected != 0 || protected.Refreshed != 0 || protected.Protected != 1 {
		t.Errorf("protected audit = detected %d refreshed %d protected %d",
			protected.Detected, protected.Refreshed, protected.Protected)
	}
	if !strings.Contains(pythonStr(protected.Items[0]["reason"]), "外部/手动海报") {
		t.Errorf("protected reason = %q", protected.Items[0]["reason"])
	}
	if a.poster(filmGUID) != "/custom/manual-poster.webp" || !fileExists(externalDisplay) {
		t.Error("external poster must not be refreshed or have cache deleted")
	}
}

func TestAuditRetryLimitStopsRepeatedFailures(t *testing.T) {
	a := newAuditFixture(t)
	a.baseline()
	before := a.poster(filmGUID)
	a.writeDisplay(t, makeTestPicture(t, [3]uint8{30, 200, 30}, 400, 600), "thumb-"+filmGUID+"-400.webp", "png", 0)
	working := imaging.EncodeWebP
	calls := 0
	imaging.EncodeWebP = func(_ image.Image, _ imaging.EncodeWebPOptions) ([]byte, error) {
		calls++
		return nil, errors.New("数据库繁忙")
	}
	results := []*AuditResult{}
	for i := 0; i < 4; i++ {
		results = append(results, AuditRun(a.settings, nil, AuditOptions{Scope: "full"}))
	}
	imaging.EncodeWebP = working
	if calls != MAX_REFRESH_ATTEMPTS {
		t.Errorf("refresh attempts = %d, want %d (retry cap)", calls, MAX_REFRESH_ATTEMPTS)
	}
	for index, result := range results {
		if result.Failed != 1 || result.Refreshed != 0 || result.Detected != 1 {
			t.Errorf("run %d = failed %d refreshed %d detected %d, want 1/0/1", index, result.Failed, result.Refreshed, result.Detected)
		}
	}
	if reason := pythonStr(results[len(results)-1].Items[0]["reason"]); !strings.Contains(reason, "上限") {
		t.Errorf("last reason = %q, want 重试上限", reason)
	}
	if a.poster(filmGUID) != before {
		t.Error("failed refreshes must not change the poster reference")
	}
	state := loadAuditState()
	if failure := state.Failures[filmGUID]; failure == nil || failure.Attempts != MAX_REFRESH_ATTEMPTS {
		t.Errorf("persisted failure = %+v, want attempts=%d", failure, MAX_REFRESH_ATTEMPTS)
	}
}

func TestAuditIncrementalRotationBounded(t *testing.T) {
	a := newAuditFixture(t)
	// Add four more films with 32-hex guids so the library has five.
	guids := []string{filmGUID}
	for index := 0; index < 4; index++ {
		name := "FILM-0" + itoaSingle(index)
		folder := filepath.Join(a.media, name)
		if err := os.MkdirAll(folder, 0o755); err != nil {
			t.Fatal(err)
		}
		writeBytes(t, filepath.Join(folder, name+".mp4"), []byte("video"))
		writeFile(t, filepath.Join(folder, "movie.nfo"), strings.Replace(testNFO, "测试标题", "标题 "+name, 1))
		guid := strings.Repeat(string(rune('1'+index)), 32)
		guids = append(guids, guid)
		a.addItem(guid, "Video", "/host/"+name+"/"+name+".mp4", "影片")
		writePicture(t, filepath.Join(folder, "poster.png"), makeTestPicture(t, [3]uint8{uint8(200 - index*20), 30, 50}, 40, 60))
	}
	a.baseline()
	// Mark the last guid (sorted) stale.
	sorted := append([]string(nil), guids...)
	for i := 1; i < len(sorted); i++ {
		for j := i; j > 0 && sorted[j] < sorted[j-1]; j-- {
			sorted[j], sorted[j-1] = sorted[j-1], sorted[j]
		}
	}
	targetGUID := sorted[len(sorted)-1]
	beforeTarget := a.poster(targetGUID)
	stale := a.writeDisplayWithGUID(t, targetGUID, makeTestPicture(t, [3]uint8{30, 200, 30}, 400, 600), "400")
	limit := 2
	runs := []*AuditResult{}
	for i := 0; i < 3; i++ {
		runs = append(runs, AuditRun(a.settings, nil, AuditOptions{Scope: "incremental", Limit: &limit}))
	}
	checked := map[string]bool{}
	for _, result := range runs {
		if result.Checked > 2 {
			t.Errorf("incremental audit checked %d films, want <= 2 (bounded)", result.Checked)
		}
		for _, item := range result.Items {
			checked[pythonStr(item["guid"])] = true
		}
	}
	if len(checked) != 5 {
		t.Errorf("rotation checked %d distinct films, want all 5", len(checked))
	}
	detected := []int{}
	refreshed := []int{}
	for _, result := range runs {
		detected = append(detected, result.Detected)
		refreshed = append(refreshed, result.Refreshed)
	}
	if detected[2] != 1 || refreshed[2] != 1 {
		t.Errorf("rotation detected=%v refreshed=%v, want the stale film on the last run", detected, refreshed)
	}
	if fileExists(stale) {
		t.Error("stale cache not deleted after refresh")
	}
	if a.poster(targetGUID) == beforeTarget {
		t.Error("stale film not refreshed")
	}
	// Same data again: zero refreshes over another rotation.
	again := 0
	for i := 0; i < 3; i++ {
		again += AuditRun(a.settings, nil, AuditOptions{Scope: "incremental", Limit: &limit}).Refreshed
	}
	if again != 0 {
		t.Errorf("second rotation refreshed %d, want 0", again)
	}
}

func (a *auditFixture) writeDisplayWithGUID(t *testing.T, guid string, img image.Image, suffix string) string {
	t.Helper()
	return a.writeDisplay(t, img, "thumb-"+guid+"-"+suffix+".webp", "png", 0)
}

func itoaSingle(n int) string { return string(rune('0' + n)) }

func TestRefreshPosterVersionedAndReadbackVerified(t *testing.T) {
	a := newAuditFixture(t)
	a.baseline()
	before := a.poster(filmGUID)
	beforeFile := a.target(before)
	if !fileExists(beforeFile) {
		t.Fatal("baseline target missing")
	}
	// Stale display cache entry belonging to the film.
	staleCache := filepath.Join(a.cacheDir, "poster-guidx-400.0.-1")
	writeBytes(t, staleCache, []byte("cache"))
	// use a cache filename that contains the guid so purgeCache finds it
	filmCache := filepath.Join(a.cacheDir, "poster-"+filmGUID+"-v1.webp.400.0.-1")
	writeBytes(t, filmCache, []byte("cache"))
	unrelated := filepath.Join(a.cacheDir, "other-file.bin")
	writeBytes(t, unrelated, []byte("keep"))

	result, err := RefreshPoster(a.settings, RefreshMatch{GUID: filmGUID, Path: "/host/ABC-123/ABC-123.mp4", Title: "合成影片"},
		"task-1", a.folder, a.source, false, nil)
	if err != nil {
		t.Fatalf("RefreshPoster error: %v", err)
	}
	posterInfo := result["poster"].(map[string]any)
	newRel := pythonStr(posterInfo["rel"])
	if newRel == before || mapInt(posterInfo, "version") != 2 {
		t.Errorf("new poster = %q version %d, want a v2 path", newRel, mapInt(posterInfo, "version"))
	}
	if !boolValue(posterInfo["url_changed"]) {
		t.Error("url_changed must be true")
	}
	if a.poster(filmGUID) != newRel || a.poster(dirGUID) != newRel {
		t.Errorf("references not updated: film %q dir %q", a.poster(filmGUID), a.poster(dirGUID))
	}
	if fileExists(beforeFile) {
		t.Error("old version file must be removed once unreferenced")
	}
	if !fileExists(a.target(newRel)) {
		t.Error("new version file missing")
	}
	if result["mechanism"] != "targeted_cache+versioned_path" {
		t.Errorf("mechanism = %v, want targeted_cache+versioned_path", result["mechanism"])
	}
	cache := result["cache"].(map[string]any)
	if mapInt(cache, "invalidated") != 1 {
		t.Errorf("cache invalidated = %d, want 1", mapInt(cache, "invalidated"))
	}
	if fileExists(filmCache) || !fileExists(unrelated) || !fileExists(staleCache) {
		t.Error("purge must delete only files whose names contain the guid/basename")
	}
	if mapInt(result, "sync_state_updated") != 1 {
		t.Errorf("sync_state_updated = %d, want 1", mapInt(result, "sync_state_updated"))
	}
	entries, _ := NewState(a.data).Entries()
	stamp := storedArtwork(entries[0])
	if mapString(mapAny(stamp["poster"]), "rel") != newRel {
		t.Errorf("entry stamp poster rel = %v, want %q", stamp["poster"], newRel)
	}
	pin := PinEntryFor(filmGUID, "poster")
	if mapString(pin, "rel") != newRel || mapInt(pin, "version") != 2 {
		t.Errorf("pin = %v", pin)
	}
	// A second force refresh bumps to v3 even with identical bytes (new URL).
	second, err := RefreshPoster(a.settings, RefreshMatch{GUID: filmGUID, Title: "合成影片"}, "task-2", a.folder, a.source, false, nil)
	if err != nil {
		t.Fatalf("second RefreshPoster error: %v", err)
	}
	secondRel := pythonStr(second["poster"].(map[string]any)["rel"])
	if secondRel == newRel || mapInt(second["poster"].(map[string]any), "version") != 3 {
		t.Errorf("second refresh poster = %q, want v3", secondRel)
	}
	if files := a.versionedPosterFiles(); len(files) != 1 {
		t.Errorf("version files = %v, want only the live version", files)
	}
}

func TestRefreshReadbackFailureRollsBackAndRemovesNewFile(t *testing.T) {
	a := newAuditFixture(t)
	a.baseline()
	before := a.poster(filmGUID)
	beforeBytes := mustReadBytes(t, a.target(before))
	filesBefore := a.versionedPosterFiles()
	// Simulate the read-back mismatch: the UPDATE is silently ignored, so the
	// number of rows pointing at the new path is 0 instead of len(updated).
	a.exec(`CREATE TRIGGER skip_poster BEFORE UPDATE OF posters ON item BEGIN SELECT RAISE(IGNORE); END`)
	_, err := RefreshPoster(a.settings, RefreshMatch{GUID: filmGUID, Title: "合成影片"}, "task-1", a.folder, a.source, false, nil)
	var typed *RefreshError
	if !errors.As(err, &typed) || typed.Status != 500 || !strings.Contains(typed.Message, "封面引用校验失败") {
		t.Fatalf("readback failure error = %v, want RefreshError 500 封面引用校验失败", err)
	}
	if a.poster(filmGUID) != before || !bytes.Equal(mustReadBytes(t, a.target(before)), beforeBytes) {
		t.Error("failed refresh must leave the old reference and file intact")
	}
	if files := a.versionedPosterFiles(); strings.Join(files, ",") != strings.Join(filesBefore, ",") {
		t.Errorf("failed refresh left a new version file behind: %v vs %v", files, filesBefore)
	}
	// Version registry untouched.
	if pin := PinEntryFor(filmGUID, "poster"); mapInt(pin, "version") != 1 {
		t.Errorf("pin version = %d after failed refresh, want 1", mapInt(pin, "version"))
	}
}

func TestRefreshProtectsExternalPoster(t *testing.T) {
	a := newAuditFixture(t)
	a.baseline()
	a.exec("UPDATE item SET posters='/custom/manual-poster.webp' WHERE guid=?", filmGUID)
	before := a.poster(filmGUID)
	_, err := RefreshPoster(a.settings, RefreshMatch{GUID: filmGUID, Title: "合成影片"}, "task-1", a.folder, a.source, true, nil)
	var typed *RefreshError
	if !errors.As(err, &typed) || typed.Status != 409 || !strings.Contains(typed.Message, "外部/手动海报") {
		t.Fatalf("external poster error = %v, want 409 外部/手动海报", err)
	}
	if a.poster(filmGUID) != before {
		t.Error("external poster reference was overwritten")
	}
	// Invalid guid rejected before any write.
	_, err = RefreshPoster(a.settings, RefreshMatch{GUID: "../bad"}, "task", a.folder, a.source, false, nil)
	if !errors.As(err, &typed) || typed.Status != 409 || !strings.Contains(typed.Message, "条目标识无效") {
		t.Errorf("invalid guid error = %v", err)
	}
}

func TestRefreshMissingDatabaseAndImageDirErrors(t *testing.T) {
	a := newAuditFixture(t)
	a.settings.TrimDB = filepath.Join(a.root, "nope.db")
	_, err := RefreshPoster(a.settings, RefreshMatch{GUID: filmGUID}, "t", a.folder, a.source, false, nil)
	var typed *RefreshError
	if !errors.As(err, &typed) || typed.Status != 503 || !strings.Contains(typed.Message, "数据库不存在") {
		t.Errorf("missing db error = %v", err)
	}
	a2 := newAuditFixture(t)
	a2.settings.TrimImgDir = ""
	_, err = RefreshPoster(a2.settings, RefreshMatch{GUID: filmGUID}, "t", a2.folder, a2.source, false, nil)
	if !errors.As(err, &typed) || typed.Status != 503 || !strings.Contains(typed.Message, "图片目录") {
		t.Errorf("missing img dir error = %v", err)
	}
}
