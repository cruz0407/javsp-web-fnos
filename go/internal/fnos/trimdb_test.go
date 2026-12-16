package fnos

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func openFixtureDB(t *testing.T, f *fixture, backup bool, hook func(string) error) *TrimDB {
	t.Helper()
	db, err := OpenTrimDB(TrimDBConfig{
		Path: f.dbPath, ImgRoot: f.img, Backup: backup, Overwrite: true,
		HTTPTimeout: 25, MaxImgBytes: 8 * 1024 * 1024, PathMap: f.settings.PathMap,
		BackupHook: hook,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func testMeta(nfoPath string) *Meta {
	return &Meta{
		Title: "测试标题", OriginalTitle: "TEST TITLE", Num: "ABC-000", Plot: "测试简介",
		Runtime: 120, Premiered: "2026-01-02", MPAA: "", Genres: []string{"剧情"},
		Actors: []Actor{{Name: "测试演员"}}, IsAdult: true, NFOPath: nfoPath,
	}
}

func TestOpenTrimDBMissingDatabaseError(t *testing.T) {
	f := newFixture(t)
	_, err := OpenTrimDB(TrimDBConfig{Path: filepath.Join(f.root, "missing.db"), ImgRoot: f.img, PathMap: map[string]string{}})
	if err == nil {
		t.Fatal("missing database must fail to open")
	}
	for _, needle := range []string{"数据库不存在", "/trim/db", "trim.media/database"} {
		if !strings.Contains(err.Error(), needle) {
			t.Errorf("error %q must mention %q", err.Error(), needle)
		}
	}
	if _, statErr := os.Stat(filepath.Join(f.root, "missing.db")); statErr == nil {
		t.Error("opening a missing database must never create the file")
	}
}

func TestSameValueStringComparison(t *testing.T) {
	if SameValue(nil, "x") {
		t.Error("nil existing never matches")
	}
	if !SameValue("120", int64(120)) {
		t.Error("TEXT '120' must equal integer 120 (string form comparison)")
	}
	if !SameValue(int64(120), float64(120)) {
		t.Error("two numbers compare numerically")
	}
	if SameValue("old", "new") {
		t.Error("different strings must not match")
	}
}

func TestUpdateItemDiffOverwriteAndDryRun(t *testing.T) {
	f := newFixture(t)
	f.addItem("guid-1", "Video", "/host/ABC-123/ABC-123.mp4", "ABC-123")
	db := openFixtureDB(t, f, false, nil)
	meta := testMeta("/host/nfo/movie.nfo")
	changed, err := db.UpdateItem("guid-1", meta)
	if err != nil {
		t.Fatal(err)
	}
	// Python update_item returns cursor.rowcount (rows affected), not the
	// number of columns: one item row was updated.
	if changed != 1 {
		t.Errorf("changed rows = %d, want 1", changed)
	}
	row := f.fetch("SELECT title, original_title, sort_title, overview, runtime, release_date, adult, status, fetch_status, type, nfo_path, update_time FROM item WHERE guid='guid-1'")[0]
	if pythonStr(row["title"]) != "测试标题" || pythonStr(row["overview"]) != "测试简介" ||
		pythonStr(row["sort_title"]) != "ABC-000" || pythonStr(row["release_date"]) != "2026-01-02" ||
		pythonStr(row["adult"]) != "1" || pythonStr(row["nfo_path"]) != "/host/nfo/movie.nfo" ||
		pythonStr(row["status"]) != "Released" || pythonStr(row["type"]) != "Movie" {
		t.Errorf("row = %v", row)
	}
	firstUpdate := pythonStr(row["update_time"])
	// Identical second write is a no-op and must not bump update_time.
	again, err := db.UpdateItem("guid-1", meta)
	if err != nil {
		t.Fatal(err)
	}
	if again != 0 {
		t.Errorf("second identical update changed %d columns, want 0", again)
	}
	row2 := f.fetch("SELECT update_time FROM item WHERE guid='guid-1'")[0]
	if pythonStr(row2["update_time"]) != firstUpdate {
		t.Error("unchanged write must not bump update_time (fnOS treats that as new content)")
	}
	// Overwrite=false must preserve an existing non-empty column.
	db.Overwrite = false
	meta2 := testMeta("/host/nfo/movie.nfo")
	meta2.Title = "新标题"
	if n, err := db.UpdateItem("guid-1", meta2); err != nil || n != 0 {
		t.Errorf("overwrite=false changed %d err=%v, want 0", n, err)
	}
	if f.title("guid-1") != "测试标题" {
		t.Error("overwrite=false must keep the existing title")
	}
	// Dry run reports what would change without writing.
	db.Overwrite = true
	db.DryRun = true
	meta3 := testMeta("/host/nfo/movie.nfo")
	meta3.Title = "试运行标题"
	n, err := db.UpdateItem("guid-1", meta3)
	if err != nil || n == 0 {
		t.Errorf("dry-run changed = %d err=%v", n, err)
	}
	if f.title("guid-1") != "测试标题" {
		t.Error("dry run must not write")
	}
}

func TestHasValueTruthinessMatchesPython(t *testing.T) {
	f := newFixture(t)
	f.addItem("guid-1", "Video", "/host/A/A.mp4", "标题")
	db := openFixtureDB(t, f, false, nil)
	// TEXT "0" is truthy in Python (bool("0") is True) while NULL/empty are false.
	f.exec("UPDATE item SET adult='0', overview='', content_ratings=NULL WHERE guid='guid-1'")
	if has, err := db.hasValue("guid-1", "adult"); err != nil || !has {
		t.Errorf("hasValue(TEXT '0') = %v err=%v, want true", has, err)
	}
	if has, _ := db.hasValue("guid-1", "overview"); has {
		t.Error("empty text must be false")
	}
	if has, _ := db.hasValue("guid-1", "content_ratings"); has {
		t.Error("NULL must be false")
	}
	// Overwrite=false must therefore keep the TEXT "0" column (it counts as set).
	db.Overwrite = false
	meta := testMeta("/nfo")
	meta.IsAdult = true
	if _, err := db.UpdateItem("guid-1", meta); err != nil {
		t.Fatal(err)
	}
	if row := f.fetch("SELECT adult FROM item WHERE guid='guid-1'")[0]; pythonStr(row["adult"]) != "0" {
		t.Errorf("overwrite=false rewrote truthy TEXT '0': %v", row["adult"])
	}
}

func TestUpdateItemSkipsMissingColumns(t *testing.T) {
	f := newFixture(t)
	// Schema without content_ratings / update_time / poster columns.
	db, err := sql.Open("sqlite", f.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("DROP TABLE item"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE item (guid TEXT, type TEXT, path TEXT, title TEXT, original_title TEXT, sort_title TEXT, overview TEXT, runtime TEXT, release_date TEXT, adult TEXT, status TEXT, fetch_status TEXT, nfo_path TEXT)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO item (guid,type,path,title) VALUES ('guid-1','Video','/p','old')"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	trim := openFixtureDB(t, f, false, nil)
	meta := testMeta("/nfo")
	meta.MPAA = "NC-17"
	n, err := trim.UpdateItem("guid-1", meta)
	if err != nil {
		t.Fatalf("update on reduced schema: %v", err)
	}
	if n == 0 {
		t.Error("expected columns to be updated")
	}
	if f.title("guid-1") != "测试标题" {
		t.Error("title not updated")
	}
	// A later update on a schema without update_time must not reference it.
	meta.Plot = "新简介"
	if _, err := trim.UpdateItem("guid-1", meta); err != nil {
		t.Errorf("update without update_time column: %v", err)
	}
}

func TestBackupBeforeFirstWriteIncludesWALSnapshot(t *testing.T) {
	f := newFixture(t)
	f.addItem("guid-1", "Video", "/host/ABC-123/ABC-123.mp4", "ABC-123")
	// Another connection enables WAL and commits a row that is still only in
	// the WAL when the bridge writes.
	writer, err := sql.Open("sqlite", f.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if _, err := writer.Exec("PRAGMA journal_mode=WAL"); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Exec("INSERT INTO item (guid,type,path,title) VALUES ('wal-row','Video','/other','WAL title')"); err != nil {
		t.Fatal(err)
	}
	db := openFixtureDB(t, f, true, nil)
	db.Overwrite = true
	if _, err := db.UpdateItem("guid-1", testMeta("/nfo")); err != nil {
		t.Fatal(err)
	}
	backups, err := filepath.Glob(filepath.Join(f.root, "trimmedia.db.nfo-bridge-*.bak"))
	if err != nil {
		t.Fatal(err)
	}
	if len(backups) != 1 {
		t.Fatalf("backups = %v, want exactly 1", backups)
	}
	name := filepath.Base(backups[0])
	pattern := regexp.MustCompile(`^trimmedia\.db\.nfo-bridge-\d{8}-\d{6}-[0-9a-f]{8}\.bak$`)
	if !pattern.MatchString(name) {
		t.Errorf("backup name %q does not match .nfo-bridge-<ts>-<hex8>.bak", name)
	}
	// The snapshot must include the committed WAL row (consistent snapshot).
	backupDB, err := sql.Open("sqlite", backups[0])
	if err != nil {
		t.Fatal(err)
	}
	defer backupDB.Close()
	var walTitle, oldTitle string
	if err := backupDB.QueryRow("SELECT title FROM item WHERE guid='wal-row'").Scan(&walTitle); err != nil {
		t.Fatalf("WAL row missing from backup: %v", err)
	}
	if walTitle != "WAL title" {
		t.Errorf("backup WAL title = %q", walTitle)
	}
	if err := backupDB.QueryRow("SELECT title FROM item WHERE guid='guid-1'").Scan(&oldTitle); err != nil {
		t.Fatal(err)
	}
	if oldTitle != "ABC-123" {
		t.Errorf("backup must be the pre-write snapshot, got title %q", oldTitle)
	}
	// Only once per instance/process: a second write creates no second backup.
	if _, err := db.UpdateItem("guid-1", testMeta("/nfo2")); err != nil {
		t.Fatal(err)
	}
	backups, _ = filepath.Glob(filepath.Join(f.root, "trimmedia.db.nfo-bridge-*.bak"))
	if len(backups) != 1 {
		t.Errorf("backups after second write = %d, want 1", len(backups))
	}
}

func TestBackupFailureAbortsWrite(t *testing.T) {
	f := newFixture(t)
	f.addItem("guid-1", "Video", "/host/ABC-123/ABC-123.mp4", "ABC-123")
	db := openFixtureDB(t, f, true, func(string) error { return errors.New("disk full") })
	_, err := db.UpdateItem("guid-1", testMeta("/nfo"))
	if err == nil {
		t.Fatal("backup failure must abort the write")
	}
	if !errors.Is(err, ErrBackupFailed) || !strings.Contains(err.Error(), "备份失败") {
		t.Fatalf("error = %v, want ErrBackupFailed with 备份失败", err)
	}
	if f.title("guid-1") != "ABC-123" {
		t.Errorf("write must not be saved when backup fails, title = %q", f.title("guid-1"))
	}
	if backups, _ := filepath.Glob(filepath.Join(f.root, "*.bak")); len(backups) != 0 {
		t.Errorf("failed backup left files: %v", backups)
	}
	// No-op runs (dry run) never create a backup.
	db.DryRun = true
	db.backupHook = nil
	if _, err := db.UpdateItem("guid-1", testMeta("/nfo")); err != nil {
		t.Fatal(err)
	}
	if backups, _ := filepath.Glob(filepath.Join(f.root, "*.bak")); len(backups) != 0 {
		t.Errorf("dry run created backups: %v", backups)
	}
}

// TestPerFilmSingleTransaction is parity #2: all writes for one film share one
// commit (deferred block), never one autocommit per statement, and any error
// rolls the whole film back.
func TestPerFilmSingleTransaction(t *testing.T) {
	f := newFixture(t)
	f.addItem("guid-1", "Video", "/host/ABC-123/ABC-123.mp4", "ABC-123")
	db := openFixtureDB(t, f, true, nil)
	meta := testMeta("/nfo")
	err := db.WithDeferred(func() error {
		if _, err := db.UpdateItem("guid-1", meta); err != nil {
			return err
		}
		personGUID, err := db.EnsurePerson("测试演员", "", nil, "guid-1")
		if err != nil {
			return err
		}
		if _, err := db.LinkPerson("guid-1", personGUID, 0); err != nil {
			return err
		}
		if _, err := db.SetTags("guid-1", meta.Genres, "Genre"); err != nil {
			return err
		}
		if _, err := db.LinkPerson("guid-1", personGUID, 1); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := db.CommitCount(); got != 1 {
		t.Errorf("commits for one film = %d, want exactly 1 (4+ writes, one transaction)", got)
	}
	if f.count("SELECT COUNT(*) FROM person") != 1 || f.count("SELECT COUNT(*) FROM item_person") != 1 ||
		f.count("SELECT COUNT(*) FROM item_tag") != 1 {
		t.Error("film writes missing after commit")
	}
	// A failure inside the deferred block rolls back every statement of that film.
	meta.Title = "回滚标题"
	err = db.WithDeferred(func() error {
		if _, err := db.UpdateItem("guid-1", meta); err != nil {
			return err
		}
		if _, err := db.SetTags("guid-1", []string{"新标签"}, "Genre"); err != nil {
			return err
		}
		return errors.New("boom")
	})
	if err == nil || err.Error() != "boom" {
		t.Fatalf("deferred error = %v", err)
	}
	if f.title("guid-1") != "测试标题" {
		t.Errorf("partial film transaction leaked: title = %q, want 测试标题 (rolled back)", f.title("guid-1"))
	}
	if f.count("SELECT COUNT(*) FROM item_tag WHERE tag='新标签'") != 0 {
		t.Error("tag from rolled-back transaction leaked")
	}
	// Unchanged after rollback; the next successful block commits once more.
	commitsBefore := db.CommitCount()
	if err := db.WithDeferred(func() error {
		_, err := db.SetTags("guid-1", []string{"新标签"}, "Genre")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if db.CommitCount() != commitsBefore+1 {
		t.Errorf("second deferred block commits = %d, want %d", db.CommitCount(), commitsBefore+1)
	}
}

func TestFindItemForVideoAndDirectoryFallback(t *testing.T) {
	f := newFixture(t)
	f.addItem("video-1", "Video", "/host/ABC-123/ABC-123.mp4", "视频")
	f.addItem("dir-1", "Directory", "/host/ABC-123", "目录")
	db := openFixtureDB(t, f, false, nil)
	item, err := db.FindItemForVideo("/host/ABC-123/ABC-123.mp4", true)
	if err != nil || item == nil || item.GUID != "video-1" {
		t.Fatalf("video match = %+v err=%v", item, err)
	}
	// Missing video file path -> same-directory Directory row when allowed.
	item, err = db.FindItemForVideo("/host/ABC-123/missing.mp4", true)
	if err != nil || item == nil || item.GUID != "dir-1" {
		t.Fatalf("directory fallback = %+v err=%v", item, err)
	}
	// Mixed folders pass allow_directory=false: no directory fallback.
	item, err = db.FindItemForVideo("/host/ABC-123/missing.mp4", false)
	if err != nil || item != nil {
		t.Fatalf("disallowed directory fallback = %+v err=%v", item, err)
	}
	any, err := db.FindItemAnyByDir("/host/ABC-123")
	if err != nil || any == nil || any.GUID != "dir-1" {
		t.Errorf("find_item_any_by_dir = %+v err=%v, want exact-path dir-1", any, err)
	}
}

func TestItemsForDirectoryEscapesWildcardsAndStaysShallow(t *testing.T) {
	f := newFixture(t)
	f.addItem("dir", "Directory", "/host/A_B%C", "目录")
	f.addItem("film", "Video", "/host/A_B%C/ABC-123.mp4", "影片")
	f.addItem("nested", "Video", "/host/A_B%C/sub/nested.mp4", "嵌套")
	f.addItem("other", "Video", "/host/AXB%C/ABC.mp4", "别人")
	f.addItem("other2", "Video", "/host/A_BXC/ABC.mp4", "别人2")
	db := openFixtureDB(t, f, false, nil)
	items, err := db.ItemsForDirectory("/host/A_B%C")
	if err != nil {
		t.Fatal(err)
	}
	guids := []string{}
	for _, item := range items {
		guids = append(guids, item.GUID)
	}
	if len(guids) != 2 || !containsString(guids, "dir") || !containsString(guids, "film") {
		t.Errorf("items_for_directory = %v, want dir+film only (wildcards escaped, nested excluded)", guids)
	}
}

func TestPruneActorAliasLinksConvergence(t *testing.T) {
	f := newFixture(t)
	f.addItem("guid-1", "Video", "/host/ABC-123/ABC-123.mp4", "旧")
	f.exec(`INSERT INTO person (guid,name) VALUES ('alias','桃乃木香奈'),('canonical','桃乃木かな'),('director','ZAMPA'),('namesake-1','同名演员'),('namesake-2','同名演员')`)
	f.exec(`INSERT INTO item_person VALUES
		('guid-1','alias','','Actor','0',''),
		('guid-1','canonical','','Actor','1',''),
		('guid-1','director','','Director','2',''),
		('guid-1','alias','','Writer','3',''),
		('guid-1','namesake-1','','Actor','4',''),
		('guid-1','namesake-2','','Actor','5',''),
		('guid-2','alias','','Actor','0',''),
		('guid-2','canonical','','Actor','1','')`)
	db := openFixtureDB(t, f, false, nil)
	if err := db.PruneActorAliasLinks("guid-1", "canonical", []string{"桃乃木かな", "桃乃木香奈"}); err != nil {
		t.Fatal(err)
	}
	rows := f.fetch(`SELECT item_guid, person_guid, job FROM item_person ORDER BY item_guid, CAST("order" AS INTEGER)`)
	got := []string{}
	for _, row := range rows {
		got = append(got, pythonStr(row["item_guid"])+"/"+pythonStr(row["person_guid"])+"/"+pythonStr(row["job"]))
	}
	want := []string{
		"guid-1/canonical/Actor",
		"guid-1/director/Director",
		"guid-1/alias/Writer",
		"guid-1/namesake-1/Actor",
		"guid-1/namesake-2/Actor",
		"guid-2/alias/Actor",
		"guid-2/canonical/Actor",
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("links after prune = %v\nwant %v", got, want)
	}
	// Re-running is a no-op (idempotent convergence).
	if err := db.PruneActorAliasLinks("guid-1", "canonical", []string{"桃乃木かな", "桃乃木香奈"}); err != nil {
		t.Fatal(err)
	}
	if f.count("SELECT COUNT(*) FROM item_person") != len(want) {
		t.Error("prune is not idempotent")
	}
}

func TestSetTagsAndOverviewIfEmpty(t *testing.T) {
	f := newFixture(t)
	f.addItem("guid-1", "Video", "/host/ABC-123/ABC-123.mp4", "旧")
	db := openFixtureDB(t, f, false, nil)
	db.DryRun = true
	added, err := db.SetTags("guid-1", []string{"剧情", "", "爱情"}, "Genre")
	if err != nil || added != 2 {
		t.Fatalf("dry-run tags = %d err=%v", added, err)
	}
	if f.count("SELECT COUNT(*) FROM item_tag") != 0 {
		t.Error("dry-run must not write tags")
	}
	db.DryRun = false
	if added, _ := db.SetTags("guid-1", []string{"剧情", "剧情", "爱情"}, "Genre"); added != 2 {
		t.Errorf("tags added = %d, want 2", added)
	}
	if added, _ := db.SetTags("guid-1", []string{"剧情"}, "Genre"); added != 0 {
		t.Errorf("re-adding existing tag = %d, want 0", added)
	}
	// overview only fills empty rows and never overwrites.
	ok, err := db.UpdateOverviewIfEmpty("guid-1", "新简介")
	if err != nil || !ok {
		t.Fatalf("overview if empty = %v err=%v", ok, err)
	}
	if f.overview("guid-1") != "新简介" {
		t.Errorf("overview = %q", f.overview("guid-1"))
	}
	ok, err = db.UpdateOverviewIfEmpty("guid-1", "人工简介")
	if err != nil || ok {
		t.Errorf("overview overwrite returned %v err=%v, want false", ok, err)
	}
	if f.overview("guid-1") != "新简介" {
		t.Error("existing overview must not be overwritten")
	}
	// Blank overview never writes.
	f.addItem("guid-2", "Video", "/host/B/B.mp4", "x")
	if ok, _ := db.UpdateOverviewIfEmpty("guid-2", "   "); ok {
		t.Error("blank overview must not be written")
	}
}

func TestUpdateArtworkColumnsAndDryRun(t *testing.T) {
	f := newFixture(t)
	f.addItem("guid-1", "Video", "/host/ABC-123/ABC-123.mp4", "旧")
	db := openFixtureDB(t, f, false, nil)
	db.DryRun = true
	n, err := db.UpdateArtwork("guid-1", &ArtworkInfo{Rel: "/ab/cd/poster-guid-1.webp", Width: 60, Height: 90}, nil)
	if err != nil || n == 0 {
		t.Fatalf("dry-run artwork = %d err=%v", n, err)
	}
	if row := f.fetch("SELECT posters FROM item WHERE guid='guid-1'")[0]; row["posters"] != nil {
		t.Errorf("dry-run must not write artwork columns, got %v", row["posters"])
	}
	db.DryRun = false
	n, err = db.UpdateArtwork("guid-1",
		&ArtworkInfo{Rel: "/ab/cd/poster-guid-1.webp", Width: 60, Height: 90},
		&ArtworkInfo{Rel: "/ab/cd/fanart-guid-1.webp", Width: 120, Height: 60})
	if err != nil || n != 1 {
		t.Fatalf("artwork update = %d err=%v", n, err)
	}
	row := f.fetch("SELECT posters, poster_width, poster_height, poster_type, poster_height_width_try, backdrops, backdrop_width, backdrop_height, update_time FROM item WHERE guid='guid-1'")[0]
	if pythonStr(row["posters"]) != "/ab/cd/poster-guid-1.webp" ||
		pythonStr(row["backdrops"]) != "/ab/cd/fanart-guid-1.webp" ||
		pythonStr(row["poster_width"]) != "60" || pythonStr(row["poster_height"]) != "90" ||
		pythonStr(row["poster_type"]) != "0" || pythonStr(row["backdrop_width"]) != "120" ||
		pythonStr(row["backdrop_height"]) != "60" {
		t.Errorf("artwork row = %v", row)
	}
}

func TestRegisterSubtitlesCreatesAndRepairsRows(t *testing.T) {
	f := newFixture(t)
	db, err := sql.Open("sqlite", f.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	statements := []string{
		"CREATE TABLE item_media (guid TEXT, path TEXT)",
		`CREATE TABLE media_stream (guid TEXT, media_guid TEXT, title TEXT, origin_filename TEXT,
			filepath TEXT, codec_name TEXT, codec_type TEXT, language TEXT, is_external INTEGER,
			status INTEGER, ext1 INTEGER, pix_fmt TEXT, create_time INTEGER, update_time INTEGER, source_id TEXT)`,
		"INSERT INTO item_media (guid,path) VALUES ('media-1','/host/ABC-123/ABC-123.mp4')",
	}
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	trim := openFixtureDB(t, f, false, nil)
	pairs := []SubtitlePair{
		{Video: "/host/ABC-123/ABC-123.mp4", Subtitle: "/host/ABC-123/ABC-123.srt"},
		{Video: "/host/ABC-123/ABC-123.mp4", Subtitle: "/host/ABC-123/ABC-123.ass"},
		{Video: "/host/unknown/missing.mp4", Subtitle: "/host/unknown/missing.srt"},
	}
	changes, err := trim.RegisterSubtitles(pairs)
	if err != nil {
		t.Fatal(err)
	}
	if changes != 2 {
		t.Errorf("subtitle changes = %d, want 2", changes)
	}
	rows := f.fetch("SELECT media_guid, title, filepath, codec_name, codec_type, language, is_external, status, ext1, pix_fmt FROM media_stream ORDER BY codec_name")
	if len(rows) != 2 {
		t.Fatalf("media_stream rows = %d, want 2", len(rows))
	}
	if pythonStr(rows[0]["codec_name"]) != "ass" || pythonStr(rows[0]["pix_fmt"]) != "ass" ||
		pythonStr(rows[1]["codec_name"]) != "subrip" || pythonStr(rows[1]["pix_fmt"]) != "srt" ||
		pythonStr(rows[0]["media_guid"]) != "media-1" || pythonStr(rows[0]["language"]) != "zh" ||
		pythonStr(rows[0]["is_external"]) != "1" || pythonStr(rows[0]["status"]) != "1" {
		t.Errorf("subtitle rows = %v", rows)
	}
	// Re-running with all columns filled is a no-op.
	if changes, err := trim.RegisterSubtitles(pairs[:2]); err != nil || changes != 0 {
		t.Errorf("second register = %d err=%v, want 0", changes, err)
	}
	// A row with a NULL column is repaired (coalesce only fills NULLs).
	f.exec("UPDATE media_stream SET language = NULL WHERE codec_name='ass'")
	if _, err := trim.RegisterSubtitles(pairs[:2]); err != nil {
		t.Fatal(err)
	}
	row := f.fetch("SELECT language, create_time FROM media_stream WHERE codec_name='ass'")[0]
	if pythonStr(row["language"]) != "zh" {
		t.Errorf("NULL language not repaired: %v", row)
	}
}
