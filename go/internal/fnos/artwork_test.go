package fnos

import (
	"errors"
	"image"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"javsp-go/internal/imaging"
)

func writePosterPNG(t *testing.T, folder string, name string, color [3]uint8, w, h int) string {
	t.Helper()
	path := filepath.Join(folder, name)
	writePicture(t, path, makeTestPicture(t, color, w, h))
	return path
}

func imageFiles(root string) []string {
	out := []string{}
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return nil
		}
		if strings.HasSuffix(strings.ToLower(entry.Name()), ".webp") {
			rel, _ := filepath.Rel(root, path)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	return out
}

func TestArtworkWrittenVersionedAndShared(t *testing.T) {
	f := newFixture(t)
	stubWebPEncoderIfUnavailable(t)
	folder, _, _ := f.addMovie("A", "", "AAA-001")
	f.addItem("dir-A", "Directory", "/host/A", "目录")
	writePosterPNG(t, folder, "poster.png", [3]uint8{200, 30, 30}, 60, 90)
	writePosterPNG(t, folder, "fanart.png", [3]uint8{30, 30, 200}, 120, 60)
	summary := f.baseline()
	if summary.Updated != 1 || summary.Failed != 0 {
		t.Fatalf("artwork run = %+v", summary)
	}
	files := imageFiles(f.img)
	if len(files) != 2 {
		t.Fatalf("artwork files = %v, want poster+fanart", files)
	}
	row := f.fetch("SELECT posters, backdrops, poster_width, poster_height, backdrop_width, backdrop_height FROM item WHERE guid='guid-A'")[0]
	posters := pythonStr(row["posters"])
	backdrops := pythonStr(row["backdrops"])
	if !strings.HasSuffix(posters, "/poster-guid-A-v1.webp") {
		t.Errorf("posters rel = %q, want versioned poster-guid-A-v1.webp", posters)
	}
	if !strings.HasSuffix(backdrops, "/fanart-guid-A-v1.webp") {
		t.Errorf("backdrops rel = %q, want versioned fanart-guid-A-v1.webp", backdrops)
	}
	// md5 shard folders: /<md5[0:2]>/<md5[2:4]>/poster-<guid>-v1.webp
	if want := PinRelative("guid-A", "poster", 1); posters != want {
		t.Errorf("posters = %q, want %q", posters, want)
	}
	if pythonStr(row["poster_width"]) != "60" || pythonStr(row["poster_height"]) != "90" ||
		pythonStr(row["backdrop_width"]) != "120" || pythonStr(row["backdrop_height"]) != "60" {
		t.Errorf("artwork dimensions = %v", row)
	}
	// The directory row shares the film's posters (migrated together).
	if got := pythonStr(f.fetch("SELECT posters FROM item WHERE guid='dir-A'")[0]["posters"]); got != posters {
		t.Errorf("directory posters = %q, want %q", got, posters)
	}
	// State stamp records source hash + target marker + version + refs.
	entries, _ := NewState(f.data).Entries()
	if len(entries) != 1 {
		t.Fatalf("entries = %d, want 1", len(entries))
	}
	stamp := storedArtwork(entries[0])
	posterStamp, _ := stamp["poster"].(map[string]any)
	if posterStamp == nil {
		t.Fatalf("poster stamp missing: %s", entries[0].Artwork)
	}
	if mapString(posterStamp, "rel") != posters || mapString(posterStamp, "ver") != "1" {
		t.Errorf("poster stamp = %v", posterStamp)
	}
	sourceHash := sha256Of(mustReadBytes(t, filepath.Join(folder, "poster.png")))
	if mapString(posterStamp, "hash") != sourceHash {
		t.Errorf("stamp hash = %q, want source sha256 %s", mapString(posterStamp, "hash"), sourceHash)
	}
	if !sameMarker(posterStamp["src"], mustMarker(t, filepath.Join(folder, "poster.png"))) {
		t.Errorf("stamp src marker = %v", posterStamp["src"])
	}
	if refs := toStringSlice(posterStamp["refs"]); len(refs) != 2 || !containsString(refs, "guid-A") || !containsString(refs, "dir-A") {
		t.Errorf("stamp refs = %v, want film+dir", refs)
	}
	// Pin registry records the version too.
	pin := PinEntryFor("guid-A", "poster")
	if mapString(pin, "rel") != posters || mapInt(pin, "version") != 1 || mapString(pin, "source_sha256") != sourceHash {
		t.Errorf("pin entry = %v", pin)
	}
}

func TestArtworkSecondFullSyncIsZeroWrite(t *testing.T) {
	f := newFixture(t)
	stubWebPEncoderIfUnavailable(t)
	folder, _, _ := f.addMovie("A", "", "AAA-001")
	f.addItem("dir-A", "Directory", "/host/A", "目录")
	writePosterPNG(t, folder, "poster.png", [3]uint8{200, 30, 30}, 60, 90)
	f.baseline()
	beforeFiles := snapshotFiles(t, f.img)
	beforeRows := f.fetch("SELECT * FROM item ORDER BY guid")
	beforePeople := f.count("SELECT COUNT(*) FROM person")
	// Abort any business write to prove the second full sync writes nothing.
	for _, table := range []string{"item", "person", "item_person", "item_tag"} {
		for _, op := range []string{"INSERT", "UPDATE", "DELETE"} {
			f.exec("CREATE TRIGGER guard_" + table + "_" + op + " BEFORE " + op + " ON " + table +
				" BEGIN SELECT RAISE(ABORT, 'unexpected business write on " + table + "'); END")
		}
	}
	second := RunOnce(f.settings, nil, RunOptions{Mode: "full"})
	if second.Found != 1 || second.Updated != 1 || second.Failed != 0 {
		t.Fatalf("second full sync = found %d updated %d failed %d error %q",
			second.Found, second.Updated, second.Failed, second.Error)
	}
	if got := snapshotFiles(t, f.img); got != beforeFiles {
		t.Errorf("second full sync rewrote image files:\nbefore %s\nafter  %s", beforeFiles, got)
	}
	afterRows := f.fetch("SELECT * FROM item ORDER BY guid")
	for i := range beforeRows {
		for k, v := range beforeRows[i] {
			if pythonStr(v) != pythonStr(afterRows[i][k]) {
				t.Errorf("row %s column %s changed: %v -> %v", pythonStr(beforeRows[i]["guid"]), k, v, afterRows[i][k])
			}
		}
	}
	if beforePeople != f.count("SELECT COUNT(*) FROM person") {
		t.Error("person count changed")
	}
}

func TestArtworkChangeIncrementsVersionAndPrunesOld(t *testing.T) {
	f := newFixture(t)
	stubWebPEncoderIfUnavailable(t)
	folder, _, _ := f.addMovie("A", "", "AAA-001")
	writePosterPNG(t, folder, "poster.png", [3]uint8{200, 30, 30}, 60, 90)
	f.baseline()
	oldRel := pythonStr(f.fetch("SELECT posters FROM item WHERE guid='guid-A'")[0]["posters"])
	oldPath := TargetPath(f.img, oldRel)
	if !fileExists(oldPath) {
		t.Fatalf("old target missing: %s", oldPath)
	}
	// Replace the poster content; run full sync (verify_artwork=true recomputes
	// the content hash) -> new version file, old unreferenced version pruned.
	writePosterPNG(t, folder, "poster.png", [3]uint8{40, 40, 220}, 60, 90)
	summary := RunOnce(f.settings, nil, RunOptions{Mode: "full"})
	if summary.Updated != 1 || summary.Failed != 0 {
		t.Fatalf("changed poster run = %+v", summary)
	}
	newRel := pythonStr(f.fetch("SELECT posters FROM item WHERE guid='guid-A'")[0]["posters"])
	if newRel == oldRel || !strings.HasSuffix(newRel, "-v2.webp") {
		t.Errorf("new rel = %q, want a v2 version different from %q", newRel, oldRel)
	}
	if fileExists(oldPath) {
		t.Error("unreferenced old version file must be pruned after the new version is committed")
	}
	if !fileExists(TargetPath(f.img, newRel)) {
		t.Error("new version file missing")
	}
	if files := imageFiles(f.img); len(files) != 1 {
		t.Errorf("version files = %v, want exactly one live version", files)
	}
	// Incremental after a full sync with no change is a no-op.
	noop := RunOnce(f.settings, nil, RunOptions{Mode: "manual"})
	if noop.Found != 0 || noop.Updated != 0 || noop.Unchanged != 1 {
		t.Errorf("incremental no-op = %+v", noop)
	}
}

func TestArtworkSameNameSameSizeSameMtimeRepairedByFullSync(t *testing.T) {
	f := newFixture(t)
	stubWebPEncoderIfUnavailable(t)
	folder, _, _ := f.addMovie("A", "", "AAA-001")
	posterPath := filepath.Join(folder, "poster.png")
	dark := makeTestPicture(t, [3]uint8{10, 10, 10}, 40, 60)
	bright := makeTestPicture(t, [3]uint8{240, 240, 240}, 40, 60)
	writePicture(t, posterPath, dark)
	// Pad to equal lengths by appending bytes (PNG decoders ignore trailing data).
	darkData := mustReadBytes(t, posterPath)
	writePicture(t, posterPath, bright)
	brightData := mustReadBytes(t, posterPath)
	length := len(darkData)
	if len(brightData) > length {
		length = len(brightData)
	}
	pad := func(data []byte) []byte { return append(append([]byte{}, data...), repeatByte(0, length-len(data))...) }
	if err := os.WriteFile(posterPath, pad(darkData), 0o644); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(posterPath)
	if err != nil {
		t.Fatal(err)
	}
	stamp := info.ModTime()
	f.baseline()
	// Same size, same mtime, different content: the signature does not change,
	// so only the artwork content hash can catch it (full scope verifies).
	if err := os.WriteFile(posterPath, pad(brightData), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(posterPath, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	afterInfo, _ := os.Stat(posterPath)
	if afterInfo.Size() != int64(length) || !afterInfo.ModTime().Equal(stamp) {
		t.Fatal("fixture failed to keep size+mtime identical")
	}
	summary := RunOnce(f.settings, nil, RunOptions{Mode: "full"})
	if summary.Updated != 1 || summary.Failed != 0 {
		t.Fatalf("same-stat poster change = %+v", summary)
	}
	rel := pythonStr(f.fetch("SELECT posters FROM item WHERE guid='guid-A'")[0]["posters"])
	target, err := imaging.DecodeFile(TargetPath(f.img, rel))
	if err != nil {
		t.Fatal(err)
	}
	c := target.At(1, 1)
	r, _, _, _ := c.RGBA()
	if r>>8 < 180 {
		t.Errorf("new poster pixel = %d, want bright (>180) - content hash must drive the rewrite", r>>8)
	}
}

func TestArtworkFailureNotMarkedSuccessAndRetries(t *testing.T) {
	f := newFixture(t)
	stubWebPEncoderIfUnavailable(t)
	folder, _, _ := f.addMovie("A", "", "AAA-001")
	f.baseline()
	writePosterPNG(t, folder, "poster.png", [3]uint8{250, 10, 10}, 60, 90)
	// Force the WebP encode to fail for this run.
	working := imaging.EncodeWebP
	imaging.EncodeWebP = func(_ image.Image, _ imaging.EncodeWebPOptions) ([]byte, error) {
		return nil, errors.New("webp encoder unavailable")
	}
	failed := RunOnce(f.settings, nil, RunOptions{Mode: "manual"})
	if failed.Failed != 1 || failed.Updated != 0 {
		t.Fatalf("failed artwork run = failed %d updated %d", failed.Failed, failed.Updated)
	}
	state := NewState(f.data)
	if count, _ := state.PendingCount(); count != 1 {
		t.Errorf("pending after failure = %d, want 1", count)
	}
	pending, _ := state.PendingEntries()
	if pending[0].Attempts != 1 {
		t.Errorf("attempts = %d, want 1", pending[0].Attempts)
	}
	entries, _ := state.Entries()
	if entries[0].Status != "failed" {
		t.Errorf("status = %q, want failed (transient failure must stay retryable)", entries[0].Status)
	}
	// Restore the working encoder: the retried run succeeds and clears pending.
	imaging.EncodeWebP = working
	retried := RunOnce(f.settings, nil, RunOptions{Mode: "manual"})
	if retried.Failed != 0 || retried.Updated != 1 {
		t.Fatalf("retry run = failed %d updated %d", retried.Failed, retried.Updated)
	}
	if count, _ := state.PendingCount(); count != 0 {
		t.Errorf("pending after retry = %d, want 0", count)
	}
	if files := imageFiles(f.img); len(files) != 1 {
		t.Errorf("artwork files after retry = %v", files)
	}
}

func TestRepairMissingTargetWithoutSignatureChange(t *testing.T) {
	f := newFixture(t)
	stubWebPEncoderIfUnavailable(t)
	folder, _, _ := f.addMovie("A", "", "AAA-001")
	writePosterPNG(t, folder, "poster.png", [3]uint8{200, 30, 30}, 60, 90)
	f.baseline()
	rel := pythonStr(f.fetch("SELECT posters FROM item WHERE guid='guid-A'")[0]["posters"])
	target := TargetPath(f.img, rel)
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	// The NFO signature itself is unaffected by the image dir.
	if sig := Signature(filepath.Join(folder, "movie.nfo"), f.settings.MediaExts, nil); sig == "" {
		t.Fatal("signature must stay valid")
	}
	summary := RunOnce(f.settings, nil, RunOptions{Mode: "manual"})
	if summary.Found != 1 || summary.Updated != 1 || summary.Failed != 0 {
		t.Fatalf("missing target repair = found %d updated %d failed %d", summary.Found, summary.Updated, summary.Failed)
	}
	if len(summary.Results) != 1 {
		t.Fatalf("results = %+v", summary.Results)
	}
	if !fileExists(target) {
		t.Error("missing target file was not rebuilt")
	}
	if got := pythonStr(f.fetch("SELECT posters FROM item WHERE guid='guid-A'")[0]["posters"]); got != rel {
		t.Errorf("posters = %q, want same rel %q (same version file)", got, rel)
	}
}

func TestRepairDriftedDirectoryReferenceWithoutCopy(t *testing.T) {
	f := newFixture(t)
	stubWebPEncoderIfUnavailable(t)
	folder, _, _ := f.addMovie("A", "", "AAA-001")
	f.addItem("dir-A", "Directory", "/host/A", "目录")
	writePosterPNG(t, folder, "poster.png", [3]uint8{200, 30, 30}, 60, 90)
	f.baseline()
	rel := pythonStr(f.fetch("SELECT posters FROM item WHERE guid='guid-A'")[0]["posters"])
	target := TargetPath(f.img, rel)
	before := snapshotFiles(t, f.img)
	f.exec("UPDATE item SET posters='' WHERE guid='dir-A'")
	summary := RunOnce(f.settings, nil, RunOptions{Mode: "manual"})
	if summary.Found != 1 || summary.Updated != 1 || summary.Failed != 0 {
		t.Fatalf("reference drift repair = found %d updated %d failed %d", summary.Found, summary.Updated, summary.Failed)
	}
	if got := pythonStr(f.fetch("SELECT posters FROM item WHERE guid='dir-A'")[0]["posters"]); got != rel {
		t.Errorf("dir posters = %q, want %q", got, rel)
	}
	if after := snapshotFiles(t, f.img); after != before {
		t.Error("existing artwork file must be reused, not re-encoded")
	}
	if _, err := os.Stat(target); err != nil {
		t.Error("target file disappeared")
	}
}

func TestRepairNewItemGUIDCreatesNewTarget(t *testing.T) {
	f := newFixture(t)
	stubWebPEncoderIfUnavailable(t)
	folder, _, _ := f.addMovie("A", "", "AAA-001")
	f.addItem("dir-A", "Directory", "/host/A", "目录")
	writePosterPNG(t, folder, "poster.png", [3]uint8{200, 30, 30}, 60, 90)
	f.baseline()
	oldRel := pythonStr(f.fetch("SELECT posters FROM item WHERE guid='guid-A'")[0]["posters"])
	f.exec("UPDATE item SET guid='guid-A2' WHERE guid='guid-A'")
	summary := RunOnce(f.settings, nil, RunOptions{Mode: "manual"})
	if summary.Found != 1 || summary.Updated != 1 || summary.Failed != 0 {
		t.Fatalf("new guid repair = found %d updated %d failed %d", summary.Found, summary.Updated, summary.Failed)
	}
	row := f.fetch("SELECT posters FROM item WHERE guid='guid-A2'")[0]
	newRel := pythonStr(row["posters"])
	if !strings.HasSuffix(newRel, "poster-guid-A2-v1.webp") || newRel == oldRel {
		t.Errorf("new guid posters = %q, want poster-guid-A2-v1.webp", newRel)
	}
	if got := pythonStr(f.fetch("SELECT posters FROM item WHERE guid='dir-A'")[0]["posters"]); got != newRel {
		t.Errorf("dir posters = %q, want %q", got, newRel)
	}
	if !fileExists(TargetPath(f.img, newRel)) {
		t.Error("new target file missing")
	}
}

func TestScrapeBatchSyncsOnlyRequestedPaths(t *testing.T) {
	f := newFixture(t)
	stubWebPEncoderIfUnavailable(t)
	folderA, _, _ := f.addMovie("A", "", "AAA-001")
	_, _, nfoB := f.addMovie("B", "", "BBB-002")
	f.baseline()
	writePosterPNG(t, folderA, "poster.png", [3]uint8{10, 220, 10}, 60, 90)
	// Both B's NFO and A's poster changed; a scrape-batch run for A must only
	// process A.
	writeFile(t, nfoB, strings.Replace(mustRead(t, nfoB), "标题 B", "B 改了", 1))
	manager := NewManager()
	manager.mu.Lock()
	cached := f.settings
	manager.settings = &cached
	manager.mu.Unlock()
	if !manager.NotifyScrapeCompleted([]string{folderA}) {
		t.Fatal("notify must arm auto sync")
	}
	if count, _ := NewState(f.data).PendingCount(); count != 1 {
		t.Fatalf("pending = %d, want 1", count)
	}
	summary := RunOnce(f.settings, nil, RunOptions{Mode: "scrape-batch", Paths: []string{folderA}})
	if summary.Scope != "batch" || summary.Updated != 1 || summary.Found != 1 {
		t.Fatalf("scrape-batch summary = scope %q updated %d found %d", summary.Scope, summary.Updated, summary.Found)
	}
	if count, _ := NewState(f.data).PendingCount(); count != 0 {
		t.Errorf("pending after batch = %d, want 0", count)
	}
	if f.title("guid-B") != "标题 B" {
		t.Error("scrape-batch processed film B which was not in the batch")
	}
	rels := imageFiles(f.img)
	poster := ""
	for _, rel := range rels {
		if strings.Contains(rel, "poster-guid-A") {
			poster = rel
		}
	}
	if poster == "" {
		t.Errorf("no poster written for A: %v", rels)
	}
	// A later manual run picks up B's changed NFO.
	next := RunOnce(f.settings, nil, RunOptions{Mode: "manual"})
	if next.Found != 1 || next.Updated != 1 || f.title("guid-B") != "B 改了" {
		t.Errorf("manual run after batch = %+v title B = %q", next, f.title("guid-B"))
	}
}

func mustMarker(t *testing.T, path string) []int64 {
	t.Helper()
	marker, ok := markerList(path)
	if !ok {
		t.Fatalf("no marker for %s", path)
	}
	return marker
}

func mustReadBytes(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// snapshotFiles captures name+size+mtime+sha for all files under root.
func snapshotFiles(t *testing.T, root string) string {
	t.Helper()
	parts := []string{}
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		parts = append(parts, filepath.ToSlash(rel)+"|"+
			pythonStr(info.Size())+"|"+pythonStr(float64(info.ModTime().UnixNano()))+"|"+
			sha256Of(mustReadBytes(t, path)))
		return nil
	})
	return strings.Join(parts, "\n")
}
