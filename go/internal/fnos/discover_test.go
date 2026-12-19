package fnos

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// ---------- unit: cursor + rotation ----------

func TestStateDiscoveryCursorRoundTrip(t *testing.T) {
	f := newFixture(t)
	state := NewState(f.data)
	// A missing state file reads as "" and must not be created by the read.
	if got := state.DiscoveryCursor(); got != "" {
		t.Fatalf("missing state cursor = %q, want \"\"", got)
	}
	if state.StateExists() {
		t.Fatal("reading the discovery cursor must not create the state file")
	}
	if err := state.SetDiscoveryCursor("/media/N2/movie.nfo"); err != nil {
		t.Fatal(err)
	}
	if got := state.DiscoveryCursor(); got != "/media/N2/movie.nfo" {
		t.Fatalf("cursor = %q, want /media/N2/movie.nfo", got)
	}
	// The meta key name is the Python-compatible one so either bridge resumes
	// the same backlog from a shared state file.
	value := ""
	if err := state.withConn(func(ctx context.Context, conn *sql.Conn) error {
		value = state.readMeta(ctx, conn, DiscoveryCursorMeta)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if value != "/media/N2/movie.nfo" {
		t.Fatalf("meta row = %q, want /media/N2/movie.nfo", value)
	}
	if DiscoveryCursorMeta != "discover_cursor" {
		t.Fatalf("DiscoveryCursorMeta = %q, want discover_cursor", DiscoveryCursorMeta)
	}
	if err := state.SetDiscoveryCursor(""); err != nil {
		t.Fatal(err)
	}
	if got := state.DiscoveryCursor(); got != "" {
		t.Fatalf("cleared cursor = %q, want \"\"", got)
	}
}

func TestRotateDiscoveryMirrorsPython(t *testing.T) {
	keys := []string{"a", "b", "c", "d", "e"}
	same := func(got, want []string) bool {
		if len(got) != len(want) {
			return false
		}
		for i := range got {
			if got[i] != want[i] {
				return false
			}
		}
		return true
	}
	cases := []struct {
		name       string
		keys       []string
		cursor     string
		limit      int
		want       []string
		wantCursor string
	}{
		{"limit<=0 returns all", keys, "", 0, keys, ""},
		{"backlog fits", keys, "", 5, keys, ""},
		{"no cursor first page", keys, "", 2, []string{"a", "b"}, "b"},
		{"after cursor", keys, "b", 2, []string{"c", "d"}, "d"},
		{"wraps once", keys, "d", 2, []string{"e", "a"}, "a"},
		{"cursor past end restarts", keys, "z", 2, []string{"a", "b"}, "b"},
		{"unsorted input", []string{"e", "a", "c"}, "", 2, []string{"a", "c"}, "c"},
	}
	for _, tc := range cases {
		selected, cursor := rotateDiscovery(tc.keys, tc.cursor, tc.limit)
		if !same(selected, tc.want) || cursor != tc.wantCursor {
			t.Errorf("%s: selected=%v cursor=%q, want %v / %q",
				tc.name, selected, cursor, tc.want, tc.wantCursor)
		}
	}
}

// ---------- incremental discovery ----------

// TestIncrementalDiscoversUnregisteredNFOAndCorrectsRawVideoRow covers the
// FPRE-131 shape: movie.nfo + single video on disk, state row deleted, fnOS row
// still a raw Video without artwork.
func TestIncrementalDiscoversUnregisteredNFOAndCorrectsRawVideoRow(t *testing.T) {
	f := newFixture(t)
	stubWebPEncoderIfUnavailable(t)
	folder, video, nfo := f.addMovie("FPRE-131", "", "FPRE-131")
	f.baseline()
	state := NewState(f.data)
	if stats, _ := state.Stats(); stats.Known != 1 {
		t.Fatalf("baseline known = %d, want 1", stats.Known)
	}
	if err := state.Forget(PathKey(nfo)); err != nil {
		t.Fatal(err)
	}
	if stats, _ := state.Stats(); stats.Known != 0 {
		t.Fatalf("known after forget = %d, want 0", stats.Known)
	}
	f.exec("UPDATE item SET type='Video', fetch_status='3', status='', posters=NULL, backdrops=NULL," +
		" title='原始 Video FPRE-131', overview='', nfo_path=NULL WHERE guid='guid-FPRE-131'")
	writePosterPNG(t, folder, "poster.png", [3]uint8{200, 30, 30}, 60, 90)
	writePosterPNG(t, folder, "fanart.png", [3]uint8{30, 200, 30}, 120, 60)
	logs := []string{}

	summary := RunOnce(f.settings, func(line string) { logs = append(logs, line) }, RunOptions{Mode: "manual"})

	if summary.Scope != "incremental" || summary.Discovered != 1 || summary.Found != 1 ||
		summary.Updated != 1 || summary.Skipped != 0 || summary.Failed != 0 {
		t.Fatalf("summary discovered/found/updated/skipped/failed = %d/%d/%d/%d/%d scope=%q",
			summary.Discovered, summary.Found, summary.Updated, summary.Skipped,
			summary.Failed, summary.Scope)
	}
	row := f.fetch("SELECT * FROM item WHERE guid='guid-FPRE-131'")[0]
	if pythonStr(row["type"]) != "Movie" || pythonStr(row["fetch_status"]) != "1" ||
		pythonStr(row["status"]) != "Released" || pythonStr(row["title"]) != "标题 FPRE-131" ||
		pythonStr(row["overview"]) != "测试简介" || pythonStr(row["nfo_path"]) != abspath(nfo) {
		t.Errorf("item row not corrected: %v", row)
	}
	posters := pythonStr(row["posters"])
	backdrops := pythonStr(row["backdrops"])
	if !strings.HasSuffix(posters, "/poster-guid-FPRE-131-v1.webp") {
		t.Errorf("posters = %q, want versioned poster-guid-FPRE-131-v1.webp", posters)
	}
	if !strings.HasSuffix(backdrops, "/fanart-guid-FPRE-131-v1.webp") {
		t.Errorf("backdrops = %q, want versioned fanart-guid-FPRE-131-v1.webp", backdrops)
	}
	// A vertical poster source stays vertical after the WebP write.
	if pythonStr(row["poster_width"]) != "60" || pythonStr(row["poster_height"]) != "90" {
		t.Errorf("poster dims = %sx%s, want 60x90 (vertical)",
			pythonStr(row["poster_width"]), pythonStr(row["poster_height"]))
	}
	files := imageFiles(f.img)
	posterFiles, fanartFiles := 0, 0
	for _, name := range files {
		if strings.Contains(filepath.Base(name), "poster-") {
			posterFiles++
		}
		if strings.Contains(filepath.Base(name), "fanart-") {
			fanartFiles++
		}
	}
	if len(files) != 2 || posterFiles != 1 || fanartFiles != 1 {
		t.Errorf("artwork files = %v, want one poster + one fanart webp", files)
	}
	entries, _ := state.Entries()
	if len(entries) != 1 || entries[0].NFOPath != abspath(nfo) ||
		entries[0].Status != "succeeded" || entries[0].VideoPath != abspath(video) {
		t.Fatalf("entries = %+v, want one succeeded entry for %s", entries, abspath(nfo))
	}
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "发现 1 条未登记的新 NFO（不在增量记录/待处理队列），本次处理 1 条") {
		t.Errorf("logs missing discovery line: %s", joined)
	}
	if len(summary.Results) != 1 || !strings.Contains(summary.Results[0].Detail, "新发现的未登记 NFO") {
		t.Errorf("results = %+v, want detail mentioning 新发现的未登记 NFO", summary.Results)
	}

	// Next incremental round: the entry is registered, nothing is rediscovered.
	again := RunOnce(f.settings, nil, RunOptions{Mode: "manual"})
	if again.Discovered != 0 || again.Found != 0 || again.Updated != 0 || again.Unchanged != 1 {
		t.Errorf("second run discovered/found/updated/unchanged = %d/%d/%d/%d, want 0/0/0/1",
			again.Discovered, again.Found, again.Updated, again.Unchanged)
	}
	after := f.fetch("SELECT * FROM item WHERE guid='guid-FPRE-131'")[0]
	for key, before := range row {
		if pythonStr(before) != pythonStr(after[key]) {
			t.Errorf("second run rewrote column %s: %v -> %v", key, before, after[key])
		}
	}
	if entries, _ := state.Entries(); len(entries) != 1 {
		t.Errorf("entries after second run = %d, want 1", len(entries))
	}
}

func TestIncrementalDiscoveryIsBoundedAndRotatesWithCursor(t *testing.T) {
	f := newFixture(t)
	stubWebPEncoderIfUnavailable(t)
	f.addMovie("A", "", "AAA-001")
	f.baseline()
	for _, name := range []string{"N1", "N2", "N3"} {
		f.addMovie(name, "", "N-"+name)
	}
	state := NewState(f.data)
	if stats, _ := state.Stats(); stats.Known != 1 {
		t.Fatalf("known before discovery = %d, want 1", stats.Known)
	}
	original := DiscoveryLimit
	DiscoveryLimit = 2
	t.Cleanup(func() { DiscoveryLimit = original })

	first := RunOnce(f.settings, nil, RunOptions{Mode: "manual"})
	if first.Scope != "incremental" || first.Discovered != 2 || first.Updated != 2 || len(first.Results) != 2 {
		t.Fatalf("first run = scope %q discovered %d updated %d results %d, want 2/2/2 results",
			first.Scope, first.Discovered, first.Updated, len(first.Results))
	}
	if state.DiscoveryCursor() == "" {
		t.Error("first run must keep a cursor for the remaining new entries")
	}
	if stats, _ := state.Stats(); stats.Known != 3 {
		t.Errorf("known after first run = %d, want 3", stats.Known)
	}

	second := RunOnce(f.settings, nil, RunOptions{Mode: "manual"})
	if second.Discovered != 1 || second.Updated != 1 {
		t.Errorf("second run discovered/updated = %d/%d, want 1/1", second.Discovered, second.Updated)
	}
	if got := state.DiscoveryCursor(); got != "" {
		t.Errorf("cursor after covering backlog = %q, want \"\"", got)
	}
	if stats, _ := state.Stats(); stats.Known != 4 {
		t.Errorf("known after second run = %d, want 4", stats.Known)
	}

	third := RunOnce(f.settings, nil, RunOptions{Mode: "manual"})
	if third.Discovered != 0 || third.Found != 0 || third.Updated != 0 {
		t.Errorf("third run discovered/found/updated = %d/%d/%d, want 0/0/0",
			third.Discovered, third.Found, third.Updated)
	}

	names := []string{}
	for _, result := range append(append([]RunResult{}, first.Results...), second.Results...) {
		names = append(names, result.Name)
	}
	sort.Strings(names)
	if strings.Join(names, ",") != "N1,N2,N3" {
		t.Errorf("processed names = %v, want [N1 N2 N3]", names)
	}
	folders := map[string]bool{}
	for _, row := range mustEntries(t, state) {
		folders[filepath.Base(filepath.Dir(row.NFOPath))] = true
	}
	if len(folders) != 4 || !folders["A"] || !folders["N1"] || !folders["N2"] || !folders["N3"] {
		t.Errorf("entry folders = %v, want A/N1/N2/N3", folders)
	}
	if f.title("guid-N3") != "标题 N3" {
		t.Errorf("guid-N3 title = %q, want 标题 N3", f.title("guid-N3"))
	}
}

func TestScrapeBatchDoesNotProcessUnregisteredNFO(t *testing.T) {
	f := newFixture(t)
	stubWebPEncoderIfUnavailable(t)
	_, _, nfoA := f.addMovie("A", "", "AAA-001")
	f.baseline()
	f.addMovie("B", "", "BBB-002")

	summary := RunOnce(f.settings, nil, RunOptions{Mode: "scrape-batch", Paths: []string{nfoA}})
	if summary.Scope != "batch" || summary.Discovered != 0 || summary.Found != 0 {
		t.Errorf("batch summary = scope %q discovered %d found %d, want batch/0/0",
			summary.Scope, summary.Discovered, summary.Found)
	}
	if f.title("guid-B") != "旧 B" {
		t.Errorf("batch touched unregistered film B: %q", f.title("guid-B"))
	}
	if stats, _ := NewState(f.data).Stats(); stats.Known != 1 {
		t.Errorf("known after batch = %d, want 1", stats.Known)
	}

	full := RunOnce(f.settings, nil, RunOptions{Mode: "full"})
	if full.Scope != "full" || full.Found != 2 || full.Updated != 2 {
		t.Errorf("full summary = scope %q found %d updated %d, want full/2/2",
			full.Scope, full.Found, full.Updated)
	}
	if f.title("guid-B") != "标题 B" {
		t.Errorf("guid-B title after full = %q, want 标题 B", f.title("guid-B"))
	}
}

func TestDiscoveredNFOWithoutFnosItemIsSkippedAndNotMarkedSucceeded(t *testing.T) {
	f := newFixture(t)
	stubWebPEncoderIfUnavailable(t)
	f.addMovie("A", "", "AAA-001")
	f.baseline()
	folder := filepath.Join(f.media, "GHOST")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	writeBytes(t, filepath.Join(folder, "GHOST.mp4"), []byte("video-ghost"))
	nfo := filepath.Join(folder, "movie.nfo")
	writeFile(t, nfo, strings.Replace(strings.Replace(testNFO, "测试标题", "无飞牛条目", 1), "ABC-000", "GHOST-001", 1))
	logs := []string{}

	summary := RunOnce(f.settings, func(line string) { logs = append(logs, line) }, RunOptions{Mode: "manual"})

	if summary.Discovered != 1 || summary.Found != 1 || summary.Updated != 0 ||
		summary.Skipped != 1 || summary.Failed != 0 {
		t.Fatalf("summary discovered/found/updated/skipped/failed = %d/%d/%d/%d/%d, want 1/1/0/1/0",
			summary.Discovered, summary.Found, summary.Updated, summary.Skipped, summary.Failed)
	}
	entries := mustEntries(t, NewState(f.data))
	skipped := []Entry{}
	for _, row := range entries {
		if row.NFOPath == abspath(nfo) {
			skipped = append(skipped, row)
		}
	}
	if len(skipped) != 1 || skipped[0].Status != "skipped" {
		t.Fatalf("entries = %+v, want one skipped row for %s", entries, abspath(nfo))
	}
	if len(summary.Results) != 1 ||
		!strings.Contains(summary.Results[0].Detail, "飞牛影视里还没有这个条目") ||
		!strings.Contains(summary.Results[0].Detail, "新发现的未登记 NFO") {
		t.Errorf("results = %+v", summary.Results)
	}
	if !strings.Contains(strings.Join(logs, "\n"), "[跳过] GHOST") {
		t.Errorf("logs missing [跳过] GHOST: %v", logs)
	}

	again := RunOnce(f.settings, nil, RunOptions{Mode: "manual"})
	if again.Discovered != 0 || again.Found != 0 || again.Updated != 0 {
		t.Errorf("second run discovered/found/updated = %d/%d/%d, want 0/0/0",
			again.Discovered, again.Found, again.Updated)
	}
}

func TestDiscoveredBrokenNFOMarksFailureAndRetriesFromPending(t *testing.T) {
	f := newFixture(t)
	stubWebPEncoderIfUnavailable(t)
	f.addMovie("A", "", "AAA-001")
	f.baseline()
	folder := filepath.Join(f.media, "BROKEN")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	writeBytes(t, filepath.Join(folder, "BROKEN.mp4"), []byte("video-broken"))
	nfo := filepath.Join(folder, "movie.nfo")
	writeFile(t, nfo, "<movie><title>坏")
	f.addItem("guid-broken", "Video", "/host/BROKEN/BROKEN.mp4", "旧 broken")

	state := NewState(f.data)
	failed := RunOnce(f.settings, nil, RunOptions{Mode: "manual"})
	if failed.Discovered != 1 || failed.Found != 1 || failed.Updated != 0 || failed.Failed != 1 {
		t.Fatalf("failed run discovered/found/updated/failed = %d/%d/%d/%d, want 1/1/0/1",
			failed.Discovered, failed.Found, failed.Updated, failed.Failed)
	}
	broken := []Entry{}
	for _, row := range mustEntries(t, state) {
		if row.NFOPath == abspath(nfo) {
			broken = append(broken, row)
		}
	}
	if len(broken) != 1 || broken[0].Status != "failed" {
		t.Fatalf("entries row = %+v, want one failed row", broken)
	}
	if count, _ := state.PendingCount(); count != 1 {
		t.Errorf("pending after failure = %d, want 1", count)
	}
	if stats, _ := state.Stats(); stats.Retry != 1 {
		t.Errorf("retry stats = %+v, want retry=1", stats)
	}

	writeFile(t, nfo, strings.Replace(strings.Replace(testNFO, "测试标题", "修好后", 1), "ABC-000", "BROKEN-001", 1))
	fixed := RunOnce(f.settings, nil, RunOptions{Mode: "manual"})
	if fixed.Discovered != 0 || fixed.Found != 1 || fixed.Updated != 1 || fixed.Failed != 0 {
		t.Errorf("fixed run discovered/found/updated/failed = %d/%d/%d/%d, want 0/1/1/0",
			fixed.Discovered, fixed.Found, fixed.Updated, fixed.Failed)
	}
	if got := f.title("guid-broken"); got != "修好后" {
		t.Errorf("guid-broken title = %q, want 修好后", got)
	}
	if count, _ := state.PendingCount(); count != 0 {
		t.Errorf("pending after retry = %d, want 0", count)
	}
}

func TestDryRunDiscoversUnregisteredNFOWithoutStateOrDBWrites(t *testing.T) {
	f := newFixture(t)
	stubWebPEncoderIfUnavailable(t)
	f.addMovie("A", "", "AAA-001")
	f.baseline()
	f.addMovie("B", "", "BBB-002")
	state := NewState(f.data)
	stateBefore := stateFileFingerprint(t, state.Path)

	dry := RunOnce(f.settings, nil, RunOptions{DryRun: true, Mode: "manual"})

	if !dry.DryRun || dry.Discovered != 1 || dry.Found != 1 || dry.Updated != 1 {
		t.Fatalf("dry-run summary = dry %v discovered %d found %d updated %d, want true/1/1/1",
			dry.DryRun, dry.Discovered, dry.Found, dry.Updated)
	}
	if stateFileFingerprint(t, state.Path) != stateBefore {
		t.Error("dry run wrote to the state database")
	}
	if got := state.DiscoveryCursor(); got != "" {
		t.Errorf("dry run wrote discovery cursor %q", got)
	}
	if f.title("guid-B") != "旧 B" {
		t.Errorf("dry run rewrote guid-B title: %q", f.title("guid-B"))
	}
	if entries := mustEntries(t, state); len(entries) != 1 {
		t.Errorf("entries after dry run = %d, want 1", len(entries))
	}
}

func mustEntries(t *testing.T, state *State) []Entry {
	t.Helper()
	entries, err := state.Entries()
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

// stateFileFingerprint hashes the state DB plus any WAL/SHM sidecars so a dry
// run can be proven to issue zero writes.
func stateFileFingerprint(t *testing.T, path string) string {
	t.Helper()
	parts := []string{}
	for _, candidate := range []string{path, path + "-wal", path + "-shm"} {
		data, err := os.ReadFile(candidate)
		if err != nil {
			parts = append(parts, candidate+":missing")
			continue
		}
		parts = append(parts, candidate+":"+sha256Of(data))
	}
	return strings.Join(parts, "|")
}
