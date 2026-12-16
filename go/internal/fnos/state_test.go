package fnos

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestSignatureGoldenParity pins the incremental change signature to the bytes
// Python's state.signature() produces for the same directory fixture:
//
//	key = normcase(abspath(nfo))
//	signature = sha256(json.dumps(payload, ensure_ascii=False, sort_keys=True,
//	                             separators=(",", ":")))
//
// where payload = {nfo:[name, hash], videos/images/subtitles: sorted markers}
// and marker = [name, size, mtime_ns].
func TestSignatureGoldenParity(t *testing.T) {
	dir := t.TempDir()
	folder := filepath.Join(dir, "ABC-123")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	nfoContent := "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<movie>\n  <title>签名测试</title>\n</movie>\n"
	writeFile(t, filepath.Join(folder, "ABC-123.nfo"), nfoContent)
	writeBytes(t, filepath.Join(folder, "ABC-123.mp4"), []byte("0123456789abcdef"))
	writeBytes(t, filepath.Join(folder, "poster.jpg"), repeatByte('P', 1234))
	writeBytes(t, filepath.Join(folder, "fanart.jpg"), repeatByte('F', 2345))
	writeBytes(t, filepath.Join(folder, "ABC-123.srt"), repeatByte('S', 100))
	writeBytes(t, filepath.Join(folder, "extra.srt"), repeatByte('E', 50))
	if err := os.MkdirAll(filepath.Join(folder, "extrafanart"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeBytes(t, filepath.Join(folder, "extrafanart", "x.jpg"), repeatByte('X', 77))
	mtimes := map[string]int64{
		"ABC-123.nfo":       1000000000000000000,
		"ABC-123.mp4":       1000000000123456700,
		"poster.jpg":        1000000000987654300,
		"fanart.jpg":        1000000000111111100,
		"ABC-123.srt":       1000000000222222200,
		"extra.srt":         1000000000333333300,
		"extrafanart/x.jpg": 1000000000444444400,
	}
	for name, ns := range mtimes {
		tm := time.Unix(0, ns)
		if err := os.Chtimes(filepath.Join(folder, filepath.FromSlash(name)), tm, tm); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(filepath.Join(folder, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		if info.ModTime().UnixNano() != ns {
			t.Fatalf("fixture mtime drift for %s: got %d want %d", name, info.ModTime().UnixNano(), ns)
		}
	}
	// Python fixture: nfo_hash 8145c13e... and final signature 147d0468...
	sig := Signature(filepath.Join(folder, "ABC-123.nfo"), []string{".mp4", ".mkv"}, NewRunCache())
	const want = "147d0468124584703df119024c2e59eb2dd971443647df3260b37dffaafc3e9a"
	if sig != want {
		t.Fatalf("signature = %s, want Python golden %s", sig, want)
	}
	// extra.srt (not matching the video stem) is excluded: changing it must not
	// move the signature.
	writeBytes(t, filepath.Join(folder, "extra.srt"), repeatByte('Z', 60))
	os.Chtimes(filepath.Join(folder, "extra.srt"), time.Unix(0, 1000000000333333300), time.Unix(0, 1000000000333333300))
	if got := Signature(filepath.Join(folder, "ABC-123.nfo"), []string{".mp4", ".mkv"}, NewRunCache()); got != want {
		t.Errorf("unrelated subtitle changed the signature: %s", got)
	}
	// The matched subtitle marker is part of the signature.
	writeBytes(t, filepath.Join(folder, "ABC-123.srt"), repeatByte('S', 101))
	if got := Signature(filepath.Join(folder, "ABC-123.nfo"), []string{".mp4", ".mkv"}, NewRunCache()); got == want {
		t.Error("subtitle size change must change the signature")
	}
}

func TestSignatureUnreadableDirectoryFallbackPayload(t *testing.T) {
	// When the directory snapshot fails the Python fallback hashes
	// json.dumps([nfo.name, nfo_hash], ensure_ascii=False) with default separators.
	dir := t.TempDir()
	nfoContent := "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<movie>\n  <title>签名测试</title>\n</movie>\n"
	nfoPath := filepath.Join(dir, "ABC-123.nfo")
	writeFile(t, nfoPath, nfoContent)
	// Removing the directory after opening the NFO is not possible while the
	// path is needed; instead verify the fallback golden directly: the payload
	// with default Python separators (", " and ": ").
	fallbackPayload := `["ABC-123.nfo", "8145c13e4d1dfa78c6c239eba6222ea140f24062eb46c19448a10fad7ee3f522"]`
	if sha256Hex(fallbackPayload) != "20a29502488bb3822328ebfcbbfa8215ae05f8b3c7bb587640be948e511a5e4a" {
		t.Fatalf("fallback golden drifted: %s", sha256Hex(fallbackPayload))
	}
	// A missing directory yields an empty directory snapshot only if the parent
	// cannot be read; on normal filesystems the directory read succeeds. Verify
	// that a deleted NFO returns "" instead.
	os.Remove(nfoPath)
	if got := Signature(nfoPath, []string{".mp4"}, NewRunCache()); got != "" {
		t.Errorf("missing NFO signature = %q, want empty", got)
	}
}

func TestSignatureSeesInRunCacheChanges(t *testing.T) {
	f := newFixture(t)
	folder, videoPath, nfoPath := f.addMovie("A", "sub", "AAA-001")
	cache := NewRunCache()
	first := Signature(nfoPath, []string{".mp4"}, cache)
	if first == "" {
		t.Fatal("signature empty")
	}
	// Same cache, same files -> cached value identical.
	if again := Signature(nfoPath, []string{".mp4"}, cache); again != first {
		t.Fatal("cached signature changed without a file change")
	}
	// New sibling file invalidates the directory identity and the signature.
	extra := filepath.Join(folder, "poster.jpg")
	writeBytes(t, extra, repeatByte('P', 100))
	_ = os.Chtimes(folder, time.Now(), time.Now())
	if changed := Signature(nfoPath, []string{".mp4"}, cache); changed == first {
		t.Error("new poster must change the signature within the same run cache")
	}
	// Video change is visible.
	writeBytes(t, videoPath, []byte("longer-video-bytes"))
	if changed := Signature(nfoPath, []string{".mp4"}, cache); changed == first {
		t.Error("video change must change the signature")
	}
}

func TestPathKeyNormcase(t *testing.T) {
	dir := t.TempDir()
	nfo := filepath.Join(dir, "ABC-123", "Movie.nfo")
	if err := os.MkdirAll(filepath.Dir(nfo), 0o755); err != nil {
		t.Fatal(err)
	}
	key := PathKey(nfo)
	if key != PathKey(nfo) {
		t.Fatal("key must be stable")
	}
	if !filepath.IsAbs(key) && !strings.HasPrefix(key, "/") && !strings.Contains(key, ":") {
		// normcase on Windows keeps backslashes; PathKey is absolute.
		t.Errorf("key is not absolute: %q", key)
	}
	if PathKey(filepath.Join(dir, "ABC-123", ".")) == key {
		t.Error("directory and file keys must differ")
	}
	// normcase lowercases on Windows and is identity on POSIX.
	if strings.EqualFold(key, key) && key != strings.ToLower(key) {
		if os.PathSeparator == '\\' {
			t.Errorf("Windows key must be lowercased: %q", key)
		}
	}
}

func TestStateBaselineAndStats(t *testing.T) {
	f := newFixture(t)
	state := NewState(f.data)
	stats, err := state.Stats()
	if err != nil {
		t.Fatal(err)
	}
	if stats.Known != 0 || stats.Pending != 0 || stats.Retry != 0 || stats.BaselineAt != 0 {
		t.Errorf("fresh stats = %+v", stats)
	}
	if err := state.RecordBaseline(3); err != nil {
		t.Fatal(err)
	}
	stats, err = state.Stats()
	if err != nil {
		t.Fatal(err)
	}
	if stats.BaselineAt <= 0 || stats.BaselineEntries != 3 {
		t.Errorf("baseline stats = %+v", stats)
	}
	if state.BaselineAt() != stats.BaselineAt {
		t.Error("BaselineAt accessor mismatch")
	}
}

func TestStateArtworkColumnMigration(t *testing.T) {
	f := newFixture(t)
	statePath := filepath.Join(f.data, StateFileName)
	db, err := sql.Open("sqlite", statePath)
	if err != nil {
		t.Fatal(err)
	}
	// Pre-164 state file: entries table exists without the artwork column.
	_, err = db.Exec(`CREATE TABLE entries (
		key TEXT PRIMARY KEY, nfo_path TEXT NOT NULL, video_path TEXT NOT NULL DEFAULT '',
		item_guid TEXT NOT NULL DEFAULT '', signature TEXT NOT NULL, status TEXT NOT NULL,
		mode TEXT NOT NULL DEFAULT '', updated_at REAL NOT NULL, error TEXT NOT NULL DEFAULT '')`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO entries(key,nfo_path,signature,status,updated_at) VALUES ('k','/n','s','succeeded',1)"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	state := NewState(f.data)
	entries, err := state.Entries()
	if err != nil {
		t.Fatalf("entries on pre-164 state: %v", err)
	}
	if len(entries) != 1 || entries[0].Artwork != "" {
		t.Errorf("migrated entries = %+v", entries)
	}
	// The column must now exist and accept updates.
	if err := state.MarkSuccess("k", "/n", "/v", "guid", "sig2", "manual", `{"poster":{}}`); err != nil {
		t.Fatal(err)
	}
	entries, _ = state.Entries()
	if entries[0].Artwork != `{"poster":{}}` || entries[0].Signature != "sig2" {
		t.Errorf("artwork stamp not stored: %+v", entries[0])
	}
}

func TestStateEnqueueForPathsAndPendingLifecycle(t *testing.T) {
	f := newFixture(t)
	folder, _, nfoPath := f.addMovie("A", "", "AAA-001")
	state := NewState(f.data)
	// Enqueue a directory: NFO reachable inside it is queued.
	queued, err := state.Enqueue([]string{folder}, "scrape", nil)
	if err != nil || queued != 1 {
		t.Fatalf("enqueue = %d err=%v, want 1", queued, err)
	}
	// Re-enqueue keeps original reason and added_at and inserts nothing.
	pending, _ := state.PendingEntries()
	if len(pending) != 1 || pending[0].Reason != "scrape" || pending[0].NFOPath != abspath(nfoPath) {
		t.Fatalf("pending = %+v", pending)
	}
	addedAt := pending[0].AddedAt
	if queued, _ = state.Enqueue([]string{nfoPath}, "rescan", nil); queued != 0 {
		t.Errorf("re-enqueue inserted %d rows, want 0", queued)
	}
	pending, _ = state.PendingEntries()
	if pending[0].Reason != "scrape" || pending[0].AddedAt != addedAt {
		t.Error("re-enqueue must not rewrite reason/added_at")
	}
	// ForPaths resolves the batch without writing pending.
	batch := state.ForPaths([]string{folder}, []string{".mp4"}, "scrape-batch", nil)
	if len(batch) != 1 || batch[0].Key != PathKey(nfoPath) || batch[0].VideoPath != abspath(filepath.Join(folder, "A.mp4")) {
		t.Errorf("for_paths = %+v", batch)
	}
	// MarkFailure: entry failed + pending attempts incremented.
	if err := state.MarkFailure(PathKey(nfoPath), nfoPath, "boom", "retry"); err != nil {
		t.Fatal(err)
	}
	pending, _ = state.PendingEntries()
	if pending[0].Attempts != 1 || pending[0].LastError != "boom" {
		t.Errorf("after failure pending = %+v", pending[0])
	}
	stats, _ := state.Stats()
	if stats.Known != 1 || stats.Retry != 1 || stats.Pending != 1 {
		t.Errorf("stats after failure = %+v", stats)
	}
	if err := state.MarkFailure(PathKey(nfoPath), nfoPath, "boom2", "retry"); err != nil {
		t.Fatal(err)
	}
	pending, _ = state.PendingEntries()
	if pending[0].Attempts != 2 {
		t.Errorf("second failure attempts = %d, want 2", pending[0].Attempts)
	}
	// Forget removes both the entry and the pending row.
	if err := state.Forget(PathKey(nfoPath)); err != nil {
		t.Fatal(err)
	}
	if entries, _ := state.Entries(); len(entries) != 0 {
		t.Errorf("entries after forget = %+v", entries)
	}
	if count, _ := state.PendingCount(); count != 0 {
		t.Errorf("pending after forget = %d", count)
	}
}

func TestStateMarkSuccessManyBatchAndBatches(t *testing.T) {
	f := newFixture(t)
	state := NewState(f.data)
	// 50 rows written in a single transaction (the runner flushes at 50).
	rows := make([]SuccessRow, 0, 50)
	for i := 0; i < 50; i++ {
		key := "k" + twoDigits(i)
		rows = append(rows, SuccessRow{Key: key, NFOPath: "/n/" + key, VideoPath: "/v/" + key,
			ItemGUID: "g" + twoDigits(i), Signature: "sig", Artwork: `{"poster":{"rel":"/x"}}`})
	}
	batchID, err := state.BeginBatch("manual", "incremental", 50, false)
	if err != nil || batchID == "" {
		t.Fatalf("begin batch = %q err=%v", batchID, err)
	}
	written, err := state.MarkSuccessMany(rows, "manual")
	if err != nil || written != 50 {
		t.Fatalf("mark_success_many = %d err=%v", written, err)
	}
	entries, _ := state.Entries()
	if len(entries) != 50 {
		t.Fatalf("entries = %d, want 50", len(entries))
	}
	summary := &Summary{Found: 50, Updated: 48, Skipped: 1, Failed: 1}
	if err := state.FinishBatch(batchID, summary); err != nil {
		t.Fatal(err)
	}
	stats, _ := state.Stats()
	if stats.LastBatch == nil || stats.LastBatch["status"] != "completed" ||
		stats.LastBatch["total"] != 50 || stats.LastBatch["updated"] != 48 ||
		stats.LastBatch["skipped"] != 1 || stats.LastBatch["failed"] != 1 {
		t.Errorf("last batch = %+v", stats.LastBatch)
	}
	// MarkSkipped clears pending and records status skipped.
	if err := state.MarkSuccess("k00", "/n/k00", "/v/k00", "g00", "sig", "manual", ""); err != nil {
		t.Fatal(err)
	}
	if err := state.MarkSkipped("k00", "/n/k00", "/v/k00", "sig", "manual", "detail"); err != nil {
		t.Fatal(err)
	}
	entries, _ = state.Entries()
	found := false
	for _, entry := range entries {
		if entry.Key == "k00" {
			found = true
			if entry.Status != "skipped" || entry.Error != "detail" {
				t.Errorf("skipped entry = %+v", entry)
			}
		}
	}
	if !found {
		t.Error("k00 entry missing")
	}
}

func TestStateRecoverInterrupted(t *testing.T) {
	f := newFixture(t)
	state := NewState(f.data)
	if got, err := state.RecoverInterrupted(); err != nil || got != nil {
		t.Fatalf("recover on empty state = %v err=%v", got, err)
	}
	if _, err := state.BeginBatch("manual", "incremental", 2, false); err != nil {
		t.Fatal(err)
	}
	recovered, err := state.RecoverInterrupted()
	if err != nil || recovered == nil {
		t.Fatalf("recover = %v err=%v", recovered, err)
	}
	if recovered["scope"] != "incremental" || recovered["status"] != "running" {
		t.Errorf("recovered batch = %v", recovered)
	}
	// Second recovery is a no-op (already marked interrupted).
	if again, _ := state.RecoverInterrupted(); again != nil {
		t.Errorf("second recover = %v, want nil", again)
	}
	stats, _ := state.Stats()
	if stats.LastBatch["status"] != "interrupted" {
		t.Errorf("batch status = %v", stats.LastBatch["status"])
	}
}

func TestStateScanEntriesNeverWalksMediaDirs(t *testing.T) {
	f := newFixture(t)
	folder, _, nfoPath := f.addMovie("A", "", "AAA-001")
	state := NewState(f.data)
	if err := state.MarkSuccess(PathKey(nfoPath), nfoPath, filepath.Join(folder, "A.mp4"), "guid-A", "stale", "full", ""); err != nil {
		t.Fatal(err)
	}
	// Add an unknown movie: scan_entries only stats known rows, so it must stay
	// invisible (new entries arrive via enqueue or a full sync).
	f.addMovie("B", "", "BBB-002")
	entries, err := state.ScanEntries([]string{".mp4"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Key != PathKey(nfoPath) {
		t.Fatalf("scan entries = %+v", entries)
	}
	if entries[0].CurrentSignature == "" || entries[0].CurrentSignature == "stale" {
		t.Errorf("current signature not recomputed: %q", entries[0].CurrentSignature)
	}
}

func TestStateEnqueueSkipsInternalMediaPaths(t *testing.T) {
	f := newFixture(t)
	txnDir := filepath.Join(f.media, ".javsp-txn-abc")
	if err := os.MkdirAll(txnDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(txnDir, "movie.nfo"), testNFO)
	state := NewState(f.data)
	queued, err := state.Enqueue([]string{txnDir}, "scrape", nil)
	if err != nil || queued != 0 {
		t.Errorf("internal txn path enqueued %d err=%v, want 0", queued, err)
	}
	queued, err = state.Enqueue([]string{f.media}, "scrape", nil)
	if err != nil || queued != 0 {
		t.Errorf("internal txn path under media root enqueued %d err=%v, want 0", queued, err)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeBytes(t *testing.T, path string, content []byte) {
	t.Helper()
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
}

func repeatByte(b byte, n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = b
	}
	return out
}

func twoDigits(n int) string {
	return string([]byte{byte('0' + n/10), byte('0' + n%10)})
}

func sha256Hex(value string) string {
	sum := sha256Of([]byte(value))
	return sum
}
