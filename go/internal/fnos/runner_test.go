package fnos

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunUpdatesItemAndLinksActor(t *testing.T) {
	f := newFixture(t)
	folder := filepath.Join(f.media, "ABC-123")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	writeBytes(t, filepath.Join(folder, "ABC-123.mp4"), repeatByte('v', 16))
	nfo := filepath.Join(folder, "movie.nfo")
	writeFile(t, nfo, testNFO)
	f.addItem("guid-1", "Video", "/host/ABC-123/ABC-123.mp4", "ABC-123")
	logs := []string{}
	summary := RunOnce(f.settings, func(line string) { logs = append(logs, line) }, RunOptions{Mode: "full"})
	if summary.Found != 1 || summary.Updated != 1 || summary.Failed != 0 {
		t.Fatalf("summary found/updated/failed = %d/%d/%d, want 1/1/0", summary.Found, summary.Updated, summary.Failed)
	}
	row := f.fetch("SELECT title, original_title, overview, runtime, nfo_path FROM item WHERE guid='guid-1'")[0]
	if pythonStr(row["title"]) != "测试标题" || pythonStr(row["overview"]) != "测试简介" ||
		pythonStr(row["nfo_path"]) != abspath(nfo) || pythonStr(row["runtime"]) != "120" {
		t.Errorf("row = %v", row)
	}
	present := f.fetch("SELECT name FROM person")
	if len(present) != 1 || pythonStr(present[0]["name"]) != "测试演员" {
		t.Errorf("persons = %v", present)
	}
	if f.count("SELECT COUNT(*) FROM item_person") != 1 {
		t.Error("expected one actor link")
	}
	if f.count("SELECT COUNT(*) FROM item_tag WHERE tag='剧情' AND type='Genre'") != 1 {
		t.Error("expected Genre tag")
	}
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "同步结束") {
		t.Errorf("logs missing 同步结束: %s", joined)
	}
	if summary.BatchID == "" || summary.BaselineCreated != true {
		t.Errorf("full run must create a batch + baseline: %+v", summary)
	}
	if summary.ThumbAudit == nil {
		t.Error("thumb audit must always be attached to the summary")
	}
}

func TestRunMissingDatabaseErrorNamesMount(t *testing.T) {
	f := newFixture(t)
	f.addMovie("A", "", "")
	f.settings.TrimDB = filepath.Join(f.root, "missing.db")
	summary := f.baseline()
	for _, needle := range []string{"数据库不存在", "/trim/db", "trim.media/database"} {
		if !strings.Contains(summary.Error, needle) {
			t.Errorf("summary error %q must mention %q", summary.Error, needle)
		}
	}
	if summary.Failed != summary.Found || summary.Found != 1 {
		t.Errorf("failed/found = %d/%d, want 1/1", summary.Failed, summary.Found)
	}
}

func TestRunActorAliasesAndConvergence(t *testing.T) {
	f := newFixture(t)
	// Vendor alias group: 桃乃木かな canonical, 桃乃木香奈 alias.
	if err := os.MkdirAll(filepath.Join(VendorDir, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(VendorDir, "data", "actress_alias.json"), `{"桃乃木かな": ["桃乃木香奈"]}`)
	resetActorAliases()
	folder := filepath.Join(f.media, "A")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	writeBytes(t, filepath.Join(folder, "A.mp4"), []byte("video-A"))
	nfoXML := strings.Replace(testNFO, "<actor><name>测试演员</name></actor>",
		"<actor><name>桃乃木香奈</name></actor><actor><name>桃乃木かな</name></actor><actor><name>测试演员</name></actor>", 1)
	nfo := filepath.Join(folder, "movie.nfo")
	writeFile(t, nfo, nfoXML)
	f.addItem("guid-A", "Video", "/host/A/A.mp4", "旧 A")
	for i := 0; i < 2; i++ {
		summary := RunOnce(f.settings, nil, RunOptions{Mode: "full"})
		if summary.Updated != 1 {
			t.Fatalf("run %d updated = %d, want 1", i, summary.Updated)
		}
		names := []string{}
		for _, row := range f.fetch(`SELECT person.name AS name FROM item_person JOIN person ON person.guid = item_person.person_guid ORDER BY CAST(item_person."order" AS INTEGER)`) {
			names = append(names, pythonStr(row["name"]))
		}
		if strings.Join(names, ",") != "桃乃木かな,测试演员" {
			t.Errorf("run %d actor order = %v, want [桃乃木かな 测试演员]", i, names)
		}
		if f.count("SELECT COUNT(*) FROM person") != 2 {
			t.Errorf("run %d person count = %d, want 2", i, f.count("SELECT COUNT(*) FROM person"))
		}
	}
	// Convergence: pre-existing alias link and other credits are preserved/cleaned
	// exactly like the Python model.
	f2 := newFixture(t)
	if err := os.MkdirAll(filepath.Join(VendorDir, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(VendorDir, "data", "actress_alias.json"), `{"桃乃木かな": ["桃乃木香奈"]}`)
	resetActorAliases()
	folder2 := filepath.Join(f2.media, "A")
	if err := os.MkdirAll(folder2, 0o755); err != nil {
		t.Fatal(err)
	}
	writeBytes(t, filepath.Join(folder2, "A.mp4"), []byte("video-A"))
	oldNFO := strings.Replace(testNFO, "<actor><name>测试演员</name></actor>",
		"<actor><name>桃乃木香奈</name></actor><actor><name>桃乃木かな</name></actor><actor><name>同名演员</name></actor><director>ZAMPA</director>", 1)
	writeFile(t, filepath.Join(folder2, "movie.nfo"), oldNFO)
	f2.addItem("guid-1", "Video", "/host/A/A.mp4", "旧")
	f2.exec(`INSERT INTO person (guid,name) VALUES ('alias','桃乃木香奈'),('canonical','桃乃木かな'),('director','ZAMPA'),('namesake-1','同名演员'),('namesake-2','同名演员')`)
	f2.exec(`INSERT INTO item_person VALUES
		('guid-1','alias','','Actor','0',''),
		('guid-1','canonical','','Actor','1',''),
		('guid-1','director','','Director','2',''),
		('guid-1','alias','','Writer','3',''),
		('guid-1','namesake-1','','Actor','4',''),
		('guid-1','namesake-2','','Actor','5',''),
		('guid-2','alias','','Actor','0',''),
		('guid-2','canonical','','Actor','1','')`)
	f2.settings.BackupDB = true
	if dry := RunOnce(f2.settings, nil, RunOptions{Mode: "full", DryRun: true}); dry.Updated != 1 {
		t.Fatalf("dry run updated = %d", dry.Updated)
	}
	if backups, _ := filepath.Glob(filepath.Join(f2.root, "*.bak")); len(backups) != 0 {
		t.Errorf("dry run created backup: %v", backups)
	}
	if f2.count("SELECT COUNT(*) FROM item_person") != 8 {
		t.Error("dry run modified item_person")
	}
	first := RunOnce(f2.settings, nil, RunOptions{Mode: "full"})
	if first.Updated != 1 || first.Failed != 0 {
		t.Fatalf("converge run = %+v", first)
	}
	backups, _ := filepath.Glob(filepath.Join(f2.root, "trimmedia.db.nfo-bridge-*.bak"))
	if len(backups) != 1 {
		t.Fatalf("backups = %v, want 1", backups)
	}
	// Second run must not repeat any item_person write: guard with abort triggers.
	for _, op := range []string{"INSERT", "UPDATE", "DELETE"} {
		f2.exec("CREATE TRIGGER no_repeat_" + op + " BEFORE " + op + " ON item_person BEGIN SELECT RAISE(ABORT, 'repeated cast write'); END")
	}
	second := RunOnce(f2.settings, nil, RunOptions{Mode: "full"})
	if second.Updated != 1 || second.Failed != 0 {
		t.Fatalf("second converge run = %+v (repeated cast write?)", second)
	}
	rows := f2.fetch(`SELECT item_guid, person_guid, job, person.name AS name FROM item_person JOIN person ON person.guid = person_guid ORDER BY item_guid, CAST("order" AS INTEGER)`)
	got := []string{}
	for _, row := range rows {
		got = append(got, pythonStr(row["item_guid"])+"/"+pythonStr(row["person_guid"])+"/"+pythonStr(row["job"])+"/"+pythonStr(row["name"]))
	}
	want := []string{
		"guid-1/canonical/Actor/桃乃木かな",
		"guid-1/director/Director/ZAMPA",
		"guid-1/alias/Writer/桃乃木香奈",
		"guid-1/namesake-1/Actor/同名演员",
		"guid-1/namesake-2/Actor/同名演员",
		"guid-2/alias/Actor/桃乃木香奈",
		"guid-2/canonical/Actor/桃乃木かな",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("item_person after converge =\n%v\nwant\n%v", got, want)
	}
	if f2.count("SELECT COUNT(*) FROM person") != 5 {
		t.Errorf("person count = %d, want 5", f2.count("SELECT COUNT(*) FROM person"))
	}
	// The backup captured the pre-convergence state (alias Actor + Writer links).
	backupDB, err := sql.Open("sqlite", backups[0])
	if err != nil {
		t.Fatal(err)
	}
	defer backupDB.Close()
	var actors, writers int
	if err := backupDB.QueryRow("SELECT COUNT(*) FROM item_person WHERE item_guid='guid-1' AND person_guid='alias' AND job='Actor'").Scan(&actors); err != nil {
		t.Fatal(err)
	}
	if err := backupDB.QueryRow("SELECT COUNT(*) FROM item_person WHERE item_guid='guid-1' AND person_guid='alias' AND job='Writer'").Scan(&writers); err != nil {
		t.Fatal(err)
	}
	if actors != 1 || writers != 1 {
		t.Errorf("backup links = actor %d writer %d, want 1/1", actors, writers)
	}
}

func TestRunSkipWhenItemMissingAndAmbiguous(t *testing.T) {
	f := newFixture(t)
	f.addMovie("A", "", "AAA-001")
	f.exec("DELETE FROM item")
	summary := f.baseline()
	if summary.Found != 1 || summary.Updated != 0 || summary.Skipped != 1 || summary.Failed != 0 {
		t.Errorf("missing item summary = found %d updated %d skipped %d failed %d",
			summary.Found, summary.Updated, summary.Skipped, summary.Failed)
	}
	// Ambiguous mixed folder with a generic NFO is skipped, never written.
	f2 := newFixture(t)
	folder, _, _ := f2.addMovie("A", "", "AAA-001")
	writeBytes(t, filepath.Join(folder, "XYZ-789.mp4"), []byte("other"))
	before := f2.title("guid-A")
	summary2 := f2.baseline()
	if summary2.Updated != 0 || summary2.Skipped != 1 {
		t.Errorf("ambiguous summary updated=%d skipped=%d, want 0/1", summary2.Updated, summary2.Skipped)
	}
	if f2.title("guid-A") != before {
		t.Error("ambiguous generic NFO must not update any movie")
	}
	if summary2.Results[0].Detail != AmbiguousReason {
		t.Errorf("ambiguous detail = %q", summary2.Results[0].Detail)
	}
}

func TestRunFlatFolderSidecarsAndMultipart(t *testing.T) {
	f := newFixture(t)
	folder := filepath.Join(f.media, "ABC-123")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	writeBytes(t, filepath.Join(folder, "ABC-123.mp4"), []byte("video"))
	writeBytes(t, filepath.Join(folder, "XYZ-789.mp4"), []byte("video"))
	writeFile(t, filepath.Join(folder, "ABC-123.nfo"), testNFO)
	writeFile(t, filepath.Join(folder, "XYZ-789.nfo"), strings.Replace(testNFO, "测试标题", "另一部影片", 1))
	f.addItem("guid-1", "Video", "/host/ABC-123/ABC-123.mp4", "ABC-123")
	f.addItem("guid-2", "Video", "/host/ABC-123/XYZ-789.mp4", "XYZ-789")
	summary := f.baseline()
	if summary.Updated != 2 || summary.Failed != 0 {
		t.Fatalf("flat folder summary = %+v", summary)
	}
	if f.title("guid-1") != "测试标题" || f.title("guid-2") != "另一部影片" {
		t.Errorf("titles = %q / %q", f.title("guid-1"), f.title("guid-2"))
	}
	// Shared directory item must never be overwritten by flat-folder films.
	f2 := newFixture(t)
	folder2 := filepath.Join(f2.media, "ABC-123")
	if err := os.MkdirAll(folder2, 0o755); err != nil {
		t.Fatal(err)
	}
	writeBytes(t, filepath.Join(folder2, "ABC-123.mp4"), []byte("video"))
	writeBytes(t, filepath.Join(folder2, "XYZ-789.mp4"), []byte("video"))
	writeFile(t, filepath.Join(folder2, "ABC-123.nfo"), testNFO)
	writeFile(t, filepath.Join(folder2, "XYZ-789.nfo"), testNFO)
	f2.addItem("shared", "Directory", "/host/ABC-123", "folder")
	summary2 := f2.baseline()
	if summary2.Updated != 0 || summary2.Skipped != 2 {
		t.Errorf("shared directory summary updated=%d skipped=%d, want 0/2", summary2.Updated, summary2.Skipped)
	}
	if row := f2.fetch("SELECT title, type FROM item WHERE guid='shared'")[0]; pythonStr(row["title"]) != "folder" || pythonStr(row["type"]) != "Directory" {
		t.Errorf("shared row mutated: %v", row)
	}
	// Multi-part movie with generic NFO still syncs through the directory row.
	f3 := newFixture(t)
	folder3 := filepath.Join(f3.media, "ABC-123")
	if err := os.MkdirAll(folder3, 0o755); err != nil {
		t.Fatal(err)
	}
	writeBytes(t, filepath.Join(folder3, "ABC-123-CD1.mp4"), []byte("video"))
	writeBytes(t, filepath.Join(folder3, "ABC-123-CD2.mp4"), []byte("video"))
	writeFile(t, filepath.Join(folder3, "movie.nfo"), testNFO)
	f3.addItem("multipart", "Directory", "/host/ABC-123", "old")
	summary3 := f3.baseline()
	if summary3.Updated != 1 || f3.title("multipart") != "测试标题" {
		t.Errorf("multipart summary=%+v title=%q", summary3, f3.title("multipart"))
	}
}

func TestRunDryRunWritesNothing(t *testing.T) {
	f := newFixture(t)
	f.addMovie("A", "", "AAA-001")
	f.settings.BackupDB = true
	summary := RunOnce(f.settings, nil, RunOptions{Mode: "full", DryRun: true})
	if !summary.DryRun || summary.Updated != 1 {
		t.Fatalf("dry run summary = %+v", summary)
	}
	if f.title("guid-A") != "旧 A" {
		t.Errorf("dry run changed title to %q", f.title("guid-A"))
	}
	if f.count("SELECT COUNT(*) FROM person") != 0 || f.count("SELECT COUNT(*) FROM item_person") != 0 {
		t.Error("dry run wrote actors")
	}
	if backups, _ := filepath.Glob(filepath.Join(f.root, "*.bak")); len(backups) != 0 {
		t.Errorf("dry run created backups: %v", backups)
	}
	state := NewState(f.data)
	if stats, _ := state.Stats(); stats.Known != 0 || stats.BaselineAt != 0 || stats.LastBatch != nil {
		t.Errorf("dry run wrote state: %+v", stats)
	}
}

func TestRunMountDisconnectedKeepsRecords(t *testing.T) {
	f := newFixture(t)
	f.addMovie("A", "", "AAA-001")
	f.baseline()
	state := NewState(f.data)
	if stats, _ := state.Stats(); stats.Known != 1 || stats.BaselineEntries != 1 {
		t.Fatalf("baseline stats = %+v", stats)
	}
	offline := f.media + "-offline"
	if err := os.Rename(f.media, offline); err != nil {
		t.Fatal(err)
	}
	logs := []string{}
	summary := RunOnce(f.settings, func(line string) { logs = append(logs, line) }, RunOptions{Mode: "manual"})
	if !strings.Contains(summary.Error, "媒体目录不可达") {
		t.Errorf("summary error = %q, want 媒体目录不可达", summary.Error)
	}
	if summary.Failed != 1 {
		t.Errorf("failed = %d, want 1", summary.Failed)
	}
	stats, _ := state.Stats()
	if stats.Known != 1 || stats.Pending != 0 {
		t.Errorf("mount loss must preserve entries/pending, stats = %+v", stats)
	}
	entries, _ := state.Entries()
	if len(entries) != 1 || entries[0].NFOPath != abspath(filepath.Join(f.media, "A", "movie.nfo")) {
		t.Errorf("entries = %+v", entries)
	}
	if !strings.Contains(strings.Join(logs, "\n"), "保留增量记录") {
		t.Errorf("logs missing 保留增量记录: %v", logs)
	}
	if err := os.Rename(offline, f.media); err != nil {
		t.Fatal(err)
	}
	restored := RunOnce(f.settings, nil, RunOptions{Mode: "manual"})
	if restored.Scope != "incremental" || restored.Found != 0 || restored.Unchanged != 1 || restored.Failed != 0 {
		t.Errorf("restored summary = scope %q found %d unchanged %d failed %d",
			restored.Scope, restored.Found, restored.Unchanged, restored.Failed)
	}
	// Full sync on a disconnected root must not wipe the baseline either.
	if err := os.Rename(f.media, offline); err != nil {
		t.Fatal(err)
	}
	full := RunOnce(f.settings, nil, RunOptions{Mode: "full"})
	if err := os.Rename(offline, f.media); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(full.Error, "媒体目录不可达") || full.Found != 0 {
		t.Errorf("full on disconnected root = %+v", full)
	}
	stats, _ = state.Stats()
	if stats.Known != 1 || stats.BaselineEntries != 1 {
		t.Errorf("full on disconnected root lost state: %+v", stats)
	}
}

func TestRunPartialUnmountWarnsAndKeepsRows(t *testing.T) {
	f := newFixture(t)
	f.addMovie("A", "", "AAA-001")
	second := filepath.Join(f.root, "media2")
	if err := os.MkdirAll(second, 0o755); err != nil {
		t.Fatal(err)
	}
	f.settings.MediaDirs = []string{f.media, second}
	f.settings.PathMap = map[string]string{f.media: "/host", second: "/host2"}
	folder := filepath.Join(second, "B")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	writeBytes(t, filepath.Join(folder, "B.mp4"), []byte("b"))
	writeFile(t, filepath.Join(folder, "B.nfo"), strings.Replace(strings.Replace(testNFO, "测试标题", "标题 B", 1), "ABC-000", "BBB-000", 1))
	f.addItem("guid-B", "Video", "/host2/B/B.mp4", "旧 B")
	f.baseline()
	state := NewState(f.data)
	if stats, _ := state.Stats(); stats.Known != 2 {
		t.Fatalf("known = %d, want 2", stats.Known)
	}
	aBefore := f.title("guid-A")
	offline := second + "-offline"
	if err := os.Rename(second, offline); err != nil {
		t.Fatal(err)
	}
	summary := RunOnce(f.settings, nil, RunOptions{Mode: "manual"})
	if err := os.Rename(offline, second); err != nil {
		t.Fatal(err)
	}
	if summary.Scope != "incremental" || summary.Updated != 0 || summary.Failed != 1 {
		t.Errorf("partial unmount summary = scope %q updated %d failed %d", summary.Scope, summary.Updated, summary.Failed)
	}
	if len(summary.Results) == 0 || !strings.Contains(summary.Results[0].Detail, "媒体目录不可达") {
		t.Errorf("partial unmount result = %+v", summary.Results)
	}
	if stats, _ := state.Stats(); stats.Known != 2 {
		t.Errorf("partial unmount lost rows: %+v", stats)
	}
	if f.title("guid-A") != aBefore {
		t.Error("reachable film was rewritten during partial unmount")
	}
	restored := RunOnce(f.settings, nil, RunOptions{Mode: "manual"})
	if restored.Found != 0 || restored.Unchanged != 2 || restored.Failed != 0 {
		t.Errorf("partial restore summary = found %d unchanged %d failed %d", restored.Found, restored.Unchanged, restored.Failed)
	}
}

func TestRunIncrementalNoOpAndSingleChange(t *testing.T) {
	f := newFixture(t)
	folderA, _, nfoA := f.addMovie("A", "", "AAA-001")
	f.addMovie("B", "", "BBB-002")
	first := f.baseline()
	if first.Found != 2 || first.Updated != 2 {
		t.Fatalf("baseline found/updated = %d/%d, want 2/2", first.Found, first.Updated)
	}
	// Incremental after full is a no-op: nothing changed, nothing walked.
	noop := RunOnce(f.settings, nil, RunOptions{Mode: "manual"})
	if noop.Scope != "incremental" || noop.Found != 0 || noop.Updated != 0 || noop.Unchanged != 2 {
		t.Errorf("no-op incremental = scope %q found %d updated %d unchanged %d",
			noop.Scope, noop.Found, noop.Updated, noop.Unchanged)
	}
	// Change only film A's NFO: only A is a candidate.
	writeFile(t, nfoA, strings.Replace(mustRead(t, nfoA), "标题 A", "改后的 A", 1))
	changed := RunOnce(f.settings, nil, RunOptions{Mode: "manual"})
	if changed.Found != 1 || changed.Updated != 1 || changed.Unchanged != 1 {
		t.Errorf("single change = found %d updated %d unchanged %d, want 1/1/1",
			changed.Found, changed.Updated, changed.Unchanged)
	}
	if f.title("guid-A") != "改后的 A" || f.title("guid-B") != "标题 B" {
		t.Errorf("titles = %q / %q", f.title("guid-A"), f.title("guid-B"))
	}
	// A subtitle change triggers the signature and re-syncs that film.
	writeFile(t, filepath.Join(folderA, "A.srt"), "subtitle")
	sub := RunOnce(f.settings, nil, RunOptions{Mode: "manual"})
	if sub.Found != 1 || sub.Updated != 1 {
		t.Errorf("subtitle change = found %d updated %d, want 1/1", sub.Found, sub.Updated)
	}
	// Baseline exists now: a failed entry is retried alone and the batch resumes.
	f2 := newFixture(t)
	f2.addMovie("A", "", "AAA-001")
	f2.addMovie("B", "", "BBB-002")
	f2.baseline()
	f2.exec("DELETE FROM item WHERE guid='guid-A'")
	if err := NewState(f2.data).MarkFailure(PathKey(filepath.Join(f2.media, "A", "movie.nfo")), filepath.Join(f2.media, "A", "movie.nfo"), "boom", "retry"); err != nil {
		t.Fatal(err)
	}
	retry := RunOnce(f2.settings, nil, RunOptions{Mode: "manual"})
	if retry.Found != 1 || retry.Skipped != 1 || retry.Failed != 0 {
		t.Errorf("retry summary = %+v", retry)
	}
}

func TestRunOverviewBackfill(t *testing.T) {
	f := newFixture(t)
	f.addMovie("A", "", "AAA-001")
	f.addMovie("B", "", "BBB-002")
	f.baseline()
	beforeNFO := mustRead(t, filepath.Join(f.media, "A", "movie.nfo"))
	bItem := f.fetch("SELECT * FROM item WHERE guid='guid-B'")[0]
	f.exec("UPDATE item SET overview = NULL WHERE guid='guid-A'")
	beforeItemA := f.fetch("SELECT * FROM item WHERE guid='guid-A'")[0]
	f.settings.PlotBackfillEnabled = true
	first := RunOnce(f.settings, nil, RunOptions{Mode: "manual"})
	if first.Scope != "incremental" || first.Found != 1 || first.PlotBackfillTotal != 1 ||
		first.PlotBackfillPlanned != 1 || first.PlotBackfilled != 1 || first.PlotBackfillFailed != 0 ||
		first.Failed != 0 || first.PendingAfter != 0 {
		t.Fatalf("overview backfill summary = %+v", first)
	}
	if f.overview("guid-A") != "测试简介" {
		t.Errorf("overview = %q, want 测试简介", f.overview("guid-A"))
	}
	if mustRead(t, filepath.Join(f.media, "A", "movie.nfo")) != beforeNFO {
		t.Error("overview backfill must not rewrite the NFO")
	}
	if len(first.Results) != 1 || !strings.Contains(first.Results[0].Detail, "已只补同步飞牛影视 overview") {
		t.Errorf("overview result detail = %+v", first.Results)
	}
	if len(first.PlotBackfillSamples) != 1 || first.PlotBackfillSamples[0] != "A" {
		t.Errorf("plot backfill samples = %v, want [A]", first.PlotBackfillSamples)
	}
	afterItemA := f.fetch("SELECT * FROM item WHERE guid='guid-A'")[0]
	changedCols := []string{}
	for key, before := range beforeItemA {
		if pythonStr(before) != pythonStr(afterItemA[key]) {
			changedCols = append(changedCols, key)
		}
	}
	if len(changedCols) != 1 || changedCols[0] != "overview" {
		t.Errorf("overview backfill changed columns %v, want only [overview]", changedCols)
	}
	if pythonStr(f.fetch("SELECT * FROM item WHERE guid='guid-B'")[0]["overview"]) != pythonStr(bItem["overview"]) {
		t.Error("overview backfill touched film B")
	}
	// Second run: overview exists -> no candidate.
	second := RunOnce(f.settings, nil, RunOptions{Mode: "manual"})
	if second.Found != 0 || second.PlotBackfillPlanned != 0 || second.Updated != 0 {
		t.Errorf("second overview run = %+v", second)
	}
	// Existing manual overview is never overwritten.
	f.exec("UPDATE item SET overview='人工简介' WHERE guid='guid-A'")
	keep := RunOnce(f.settings, nil, RunOptions{Mode: "manual"})
	if keep.Found != 0 || keep.Updated != 0 || f.overview("guid-A") != "人工简介" {
		t.Errorf("manual overview overwritten: %+v overview=%q", keep, f.overview("guid-A"))
	}
}

func TestRunOverviewFailureRetriesAndKeepsOthers(t *testing.T) {
	f := newFixture(t)
	f.addMovie("A", "", "AAA-001")
	f.addMovie("B", "", "BBB-002")
	f.baseline()
	f.exec("UPDATE item SET overview = NULL WHERE guid='guid-A'")
	f.settings.PlotBackfillEnabled = true
	// Make the overview-only UPDATE fail for film A via a trigger.
	f.exec(`CREATE TRIGGER block_a_overview BEFORE UPDATE OF overview ON item
		WHEN old.guid = 'guid-A' BEGIN SELECT RAISE(ABORT, 'db locked'); END`)
	first := RunOnce(f.settings, nil, RunOptions{Mode: "manual"})
	if first.Failed != 1 || first.PlotBackfillFailed != 1 || first.PlotBackfillSkipped != 0 {
		t.Errorf("failure summary = %+v", first)
	}
	pending, _ := NewState(f.data).PendingEntries()
	if len(pending) != 1 || pending[0].Attempts != 1 || pending[0].Reason != "overview" {
		t.Errorf("pending after overview failure = %+v", pending)
	}
	f.exec("DROP TRIGGER block_a_overview")
	second := RunOnce(f.settings, nil, RunOptions{Mode: "manual"})
	if second.PlotBackfilled != 1 || second.Failed != 0 {
		t.Errorf("retry summary = %+v", second)
	}
	if f.overview("guid-A") != "测试简介" {
		t.Errorf("overview after retry = %q", f.overview("guid-A"))
	}
	if count, _ := NewState(f.data).PendingCount(); count != 0 {
		t.Errorf("pending after retry = %d", count)
	}
}

// TestOverviewUpdateRechecksEmpty protects a concurrent manual plot: the
// overview UPDATE carries "overview IS NULL OR trim(overview)=”" so a value
// written between detection and the write is never overwritten and the film is
// reported as skipped (飞牛简介已存在，未覆盖).
func TestOverviewUpdateRechecksEmpty(t *testing.T) {
	f := newFixture(t)
	f.addMovie("A", "", "AAA-001")
	f.baseline()
	f.exec("UPDATE item SET overview = NULL WHERE guid='guid-A'")
	// A concurrent writer fills the overview after detection.
	f.exec("UPDATE item SET overview = '人工简介' WHERE guid='guid-A'")
	db := openFixtureDB(t, f, false, nil)
	written, err := db.UpdateOverviewIfEmpty("guid-A", "测试简介")
	if err != nil {
		t.Fatal(err)
	}
	if written {
		t.Error("update_overview_if_empty must not overwrite a concurrent manual plot")
	}
	if f.overview("guid-A") != "人工简介" {
		t.Errorf("overview = %q, want 人工简介", f.overview("guid-A"))
	}
	// With the overview still empty the same call writes and reports true.
	f.exec("UPDATE item SET overview = NULL WHERE guid='guid-A'")
	written, err = db.UpdateOverviewIfEmpty("guid-A", "测试简介")
	if err != nil || !written {
		t.Fatalf("empty overview update = %v err=%v, want true", written, err)
	}
	if f.overview("guid-A") != "测试简介" {
		t.Errorf("overview = %q, want 测试简介", f.overview("guid-A"))
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
