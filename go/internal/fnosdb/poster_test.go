package fnosdb

import (
	"database/sql"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"javsp-go/internal/fnos"
	"javsp-go/internal/httpsrv"
	"javsp-go/internal/imaging"
)

// posterFixture is the synthetic film folder + fnOS database + image root
// (tests/test_fnos_poster_force_refresh.py Fixture).
type posterFixture struct {
	*fixture
	folder    string
	video     string
	imgDir    string
	filmGUID  string
	dirGUID   string
	legacy    string
	taskID    string
	settings  fnos.BridgeSettings
	tasks     *fakeTasks
	prevData  string
	prevDirs  []string
	prevWebP  func(image.Image, imaging.EncodeWebPOptions) ([]byte, error)
	encodeErr error
}

func newPosterFixture(t *testing.T) *posterFixture {
	t.Helper()
	f := newFixture(t)
	p := &posterFixture{fixture: f, filmGUID: strings.Repeat("a", 32), dirGUID: strings.Repeat("b", 32), taskID: "task-1"}
	p.folder = filepath.Join(f.root, "media", "ABC-123")
	if err := os.MkdirAll(p.folder, 0o755); err != nil {
		t.Fatalf("mkdir folder: %v", err)
	}
	p.video = filepath.Join(p.folder, "ABC-123.mp4")
	if err := os.WriteFile(p.video, []byte("video-synthetic"), 0o644); err != nil {
		t.Fatalf("write video: %v", err)
	}
	nfo := `<?xml version="1.0" encoding="UTF-8"?>
<movie>
  <title>合成影片</title>
  <originaltitle>SYNTHETIC</originaltitle>
  <plot>合成简介</plot>
  <runtime>120</runtime>
  <premiered>2026-01-02</premiered>
  <genre>合成类型</genre>
</movie>
`
	if err := os.WriteFile(filepath.Join(p.folder, "movie.nfo"), []byte(nfo), 0o644); err != nil {
		t.Fatalf("write nfo: %v", err)
	}
	p.writeSource(t, color.RGBA{R: 200, G: 30, B: 30, A: 255})

	// fnOS database with the real item artwork columns.
	p.dbPath = filepath.Join(f.root, "trimmedia.db")
	p.imgDir = filepath.Join(f.root, "img")
	if err := os.MkdirAll(p.imgDir, 0o755); err != nil {
		t.Fatalf("mkdir img: %v", err)
	}
	db, err := sql.Open("sqlite", p.dbPath)
	if err != nil {
		t.Fatalf("open trim db: %v", err)
	}
	statements := []string{
		`CREATE TABLE item (guid TEXT, type TEXT, path TEXT, title TEXT, posters TEXT, poster_width TEXT,
			poster_height TEXT, poster_type TEXT, poster_height_width_try TEXT, update_time TEXT)`,
		`CREATE TABLE person (guid TEXT, name TEXT)`,
		`CREATE TABLE item_person (item_guid TEXT, person_guid TEXT)`,
		`CREATE TABLE item_tag (item_guid TEXT, tag TEXT, type TEXT, PRIMARY KEY (item_guid, tag, type))`,
	}
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("seed %q: %v", statement, err)
		}
	}
	_ = db.Close()

	p.legacy = fnos.PinRelative(p.filmGUID, "poster", 0)
	legacyFile := fnos.TargetPath(p.imgDir, p.legacy)
	if err := os.MkdirAll(filepath.Dir(legacyFile), 0o755); err != nil {
		t.Fatalf("mkdir legacy: %v", err)
	}
	if err := os.WriteFile(legacyFile, []byte("legacy-webp"), 0o644); err != nil {
		t.Fatalf("write legacy: %v", err)
	}
	p.rows([][4]string{
		{p.filmGUID, "Video", "/host/ABC-123/ABC-123.mp4", p.legacy},
		{p.dirGUID, "Directory", "/host/ABC-123", p.legacy},
	})

	settings := fnos.BridgeSettings{
		Enabled: true, MediaDirs: []string{filepath.Join(f.root, "media")},
		PathMap: map[string]string{p.folder: "/host/ABC-123"},
		TrimDB:  p.dbPath, TrimImgDir: p.imgDir, BackupDB: false,
		Cron: "5 2 * * *",
	}
	p.settings = settings
	f.setSettings(settings)

	p.tasks = &fakeTasks{items: map[string]map[string]any{
		p.taskID: {
			"id": p.taskID,
			"progress": map[string]any{
				"output":   map[string]any{"save_dir": p.folder},
				"metadata": map[string]any{"dvdid": "ABC-123", "title": "合成影片"},
			},
			"file_organizer":  map[string]any{"organized_files": []any{p.video}},
			"input_directory": p.folder,
		},
	}}
	f.tasks = p.tasks
	f.build()

	// A3 globals + test seams: no mounted cache dir, fake WebP encoder.
	p.prevData = fnos.DataDir
	fnos.SetDataDir(f.dataDir)
	p.prevDirs = fnos.DefaultCacheDirs
	fnos.DefaultCacheDirs = []string{filepath.Join(f.root, "no-cache")}
	t.Setenv(fnos.CacheEnv, "")
	p.prevWebP = imaging.EncodeWebP
	imaging.EncodeWebP = func(img image.Image, opts imaging.EncodeWebPOptions) ([]byte, error) {
		if p.encodeErr != nil {
			return nil, p.encodeErr
		}
		return []byte("RIFF-fake-webp"), nil
	}
	t.Cleanup(func() {
		fnos.SetDataDir(p.prevData)
		fnos.DefaultCacheDirs = p.prevDirs
		imaging.EncodeWebP = p.prevWebP
	})
	return p
}

func (p *posterFixture) writeSource(t *testing.T, c color.Color) string {
	t.Helper()
	path := filepath.Join(p.folder, "poster.jpg")
	img := image.NewRGBA(image.Rect(0, 0, 60, 90))
	for y := 0; y < 90; y++ {
		for x := 0; x < 60; x++ {
			img.Set(x, y, c)
		}
	}
	file, err := os.Create(path)
	if err != nil {
		t.Fatalf("create poster: %v", err)
	}
	if err := jpeg.Encode(file, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatalf("encode poster: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close poster: %v", err)
	}
	return path
}

func (p *posterFixture) rows(values [][4]string) {
	p.t.Helper()
	db, err := sql.Open("sqlite", p.dbPath)
	if err != nil {
		p.t.Fatalf("open: %v", err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec("DELETE FROM item"); err != nil {
		p.t.Fatalf("clear item: %v", err)
	}
	for _, row := range values {
		if _, err := db.Exec("INSERT INTO item (guid,type,path,title,posters) VALUES (?,?,?,?,?)",
			row[0], row[1], row[2], "合成影片", row[3]); err != nil {
			p.t.Fatalf("insert row: %v", err)
		}
	}
}

func (p *posterFixture) poster(guid string) string {
	p.t.Helper()
	db, err := sql.Open("sqlite", p.dbPath)
	if err != nil {
		p.t.Fatalf("open: %v", err)
	}
	defer func() { _ = db.Close() }()
	var value sql.NullString
	if err := db.QueryRow("SELECT posters FROM item WHERE guid=?", guid).Scan(&value); err != nil {
		p.t.Fatalf("read posters: %v", err)
	}
	return value.String
}

func (p *posterFixture) target(relative string) string {
	return fnos.TargetPath(p.imgDir, relative)
}

func TestPosterStatusAndRefreshFlow(t *testing.T) {
	p := newPosterFixture(t)
	p.setRole("operator")
	response, payload, text := p.get("/api/fnos-bridge/poster/status?task_id=" + p.taskID)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status: %d %s", response.StatusCode, text)
	}
	if payload["task_id"] != p.taskID || payload["film"] != "合成影片" {
		t.Errorf("payload = %v", payload)
	}
	if payload["guid"] != p.filmGUID || payload["folder"] != p.folder {
		t.Errorf("payload guid/folder = %v %v", payload["guid"], payload["folder"])
	}
	if payload["source"] != "poster.jpg" || payload["manual"] != false {
		t.Errorf("source/manual = %v %v", payload["source"], payload["manual"])
	}
	poster := payload["poster"].(map[string]any)
	if poster["rel"] != p.legacy || numberText(poster["version"]) != "0" {
		t.Errorf("poster = %v", poster)
	}
	pin := payload["pin"].(map[string]any)
	if pin["rel"] != "" || pin["file_exists"] != false {
		t.Errorf("pin = %v", pin)
	}
	if payload["reverted"] != false || payload["can_refresh"] != true {
		t.Errorf("reverted/can_refresh = %v %v", payload["reverted"], payload["can_refresh"])
	}
	cache := payload["cache"].(map[string]any)
	if cache["mounted"] != false || numberText(cache["invalidated"]) != "0" || cache["supported"] != false {
		t.Errorf("cache = %v", cache)
	}
	if note := cache["note"].(string); !strings.Contains(note, "未挂载飞牛缩略图缓存目录") {
		t.Errorf("cache note = %q", note)
	}

	// Force refresh: new versioned URL, references rewritten, pin recorded.
	response, refreshed, text := p.do(http.MethodPost, "/api/fnos-bridge/poster/refresh", map[string]any{"task_id": p.taskID})
	if response.StatusCode != http.StatusOK {
		t.Fatalf("refresh: %d %s", response.StatusCode, text)
	}
	poster = refreshed["poster"].(map[string]any)
	if poster["url_changed"] != true || numberText(poster["version"]) != "1" {
		t.Errorf("refreshed poster = %v", poster)
	}
	relative := poster["rel"].(string)
	if relative == p.legacy {
		t.Fatalf("relative did not change: %s", relative)
	}
	if got := p.poster(p.filmGUID); got != relative {
		t.Errorf("film row posters = %q", got)
	}
	if got := p.poster(p.dirGUID); got != relative {
		t.Errorf("dir row posters = %q", got)
	}
	if _, err := os.Stat(p.target(relative)); err != nil {
		t.Errorf("new version file missing: %v", err)
	}
	if refreshed["mechanism"] != "versioned_path" {
		t.Errorf("mechanism = %v", refreshed["mechanism"])
	}
	if refreshed["old_file_removed"] != true {
		t.Errorf("old_file_removed = %v", refreshed["old_file_removed"])
	}
	boundary := asStrings(refreshed["boundary"])
	joined := strings.Join(boundary, "|")
	if !strings.Contains(joined, "未挂载飞牛缩略图缓存目录") {
		t.Errorf("boundary = %v", boundary)
	}

	// Status now reports the pin and version 1 with reverted=false.
	response, status, text := p.get("/api/fnos-bridge/poster/status?task_id=" + p.taskID)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status after refresh: %d %s", response.StatusCode, text)
	}
	poster = status["poster"].(map[string]any)
	if poster["rel"] != relative || numberText(poster["version"]) != "1" {
		t.Errorf("poster after refresh = %v", poster)
	}
	pin = status["pin"].(map[string]any)
	if pin["rel"] != relative || pin["file_exists"] != true || numberText(pin["version"]) != "1" {
		t.Errorf("pin after refresh = %v", pin)
	}
	if status["reverted"] != false {
		t.Errorf("reverted after refresh = %v", status["reverted"])
	}
}

func TestPosterInspectIsReadOnly(t *testing.T) {
	p := newPosterFixture(t)
	p.setRole("operator")
	response, _, text := p.get("/api/fnos-bridge/poster/status?task_id=" + p.taskID)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status: %d %s", response.StatusCode, text)
	}
	if _, err := os.Stat(fnos.VersionsPath()); err == nil {
		t.Errorf("inspect created the pin registry: %s", fnos.VersionsPath())
	}
	if _, err := os.Stat(fnos.StatePath()); err == nil {
		t.Errorf("inspect created the sync state: %s", fnos.StatePath())
	}
	// The database row is untouched by a read-only view.
	if got := p.poster(p.filmGUID); got != p.legacy {
		t.Errorf("posters changed: %q", got)
	}
}

func TestPosterSecondRefreshAdvancesVersion(t *testing.T) {
	p := newPosterFixture(t)
	p.setRole("operator")
	_, first, text := p.do(http.MethodPost, "/api/fnos-bridge/poster/refresh", map[string]any{"task_id": p.taskID})
	if first["ok"] != true {
		t.Fatalf("first refresh: %s", text)
	}
	_, second, text := p.do(http.MethodPost, "/api/fnos-bridge/poster/refresh", map[string]any{"task_id": p.taskID})
	if second["ok"] != true {
		t.Fatalf("second refresh: %s", text)
	}
	firstPoster := first["poster"].(map[string]any)
	secondPoster := second["poster"].(map[string]any)
	if numberText(firstPoster["version"]) != "1" || numberText(secondPoster["version"]) != "2" {
		t.Errorf("versions = %v / %v", firstPoster["version"], secondPoster["version"])
	}
	if firstPoster["rel"] == secondPoster["rel"] {
		t.Errorf("second refresh reused the URL")
	}
	if got := p.poster(p.filmGUID); got != secondPoster["rel"] {
		t.Errorf("posters = %q", got)
	}
	if _, err := os.Stat(p.target(firstPoster["rel"].(string))); err == nil {
		t.Errorf("unreferenced old version was not cleaned up")
	}
}

func TestPosterForeignPosterBlocksRefresh(t *testing.T) {
	p := newPosterFixture(t)
	p.setRole("operator")
	p.rows([][4]string{
		{p.filmGUID, "Video", "/host/ABC-123/ABC-123.mp4", "/zz/yy/poster-foreign.webp"},
		{p.dirGUID, "Directory", "/host/ABC-123", "/zz/yy/poster-foreign.webp"},
	})
	response, payload, text := p.do(http.MethodPost, "/api/fnos-bridge/poster/refresh", map[string]any{"task_id": p.taskID})
	if response.StatusCode != http.StatusConflict {
		t.Fatalf("foreign poster: %d %s", response.StatusCode, text)
	}
	if detail := payload["detail"].(string); !strings.Contains(detail, "外部/手动海报") {
		t.Errorf("detail = %q", detail)
	}
	if got := p.poster(p.filmGUID); got != "/zz/yy/poster-foreign.webp" {
		t.Errorf("posters = %q", got)
	}
}

func TestPosterMountedCacheIsReported(t *testing.T) {
	p := newPosterFixture(t)
	p.setRole("operator")
	cacheDir := filepath.Join(p.root, "trim-cache")
	if err := os.MkdirAll(filepath.Join(cacheDir, "ab", "cd"), 0o755); err != nil {
		t.Fatalf("mkdir cache: %v", err)
	}
	if err := os.WriteFile(filepath.Join(cacheDir, "ab", "cd", "poster-"+p.filmGUID+"-400.webp"), []byte("thumb"), 0o644); err != nil {
		t.Fatalf("write thumb: %v", err)
	}
	fnos.DefaultCacheDirs = []string{cacheDir}
	_, payload, text := p.get("/api/fnos-bridge/poster/status?task_id=" + p.taskID)
	if payload["task_id"] != p.taskID {
		t.Fatalf("status: %s", text)
	}
	cache := payload["cache"].(map[string]any)
	if cache["mounted"] != true {
		t.Errorf("cache mounted = %v", cache["mounted"])
	}
	if note := cache["note"].(string); !strings.Contains(note, "已挂载飞牛缓存目录") {
		t.Errorf("cache note = %q", note)
	}
	_, refreshed, text := p.do(http.MethodPost, "/api/fnos-bridge/poster/refresh", map[string]any{"task_id": p.taskID})
	if refreshed["ok"] != true {
		t.Fatalf("refresh: %s", text)
	}
	cache = refreshed["cache"].(map[string]any)
	if cache["supported"] != true || numberText(cache["invalidated"]) != "1" {
		t.Errorf("cache after refresh = %v (%s)", cache, text)
	}
	if _, err := os.Stat(filepath.Join(cacheDir, "ab", "cd", "poster-"+p.filmGUID+"-400.webp")); err == nil {
		t.Errorf("cache file was not purged")
	}
}

func TestPosterMissingDatabaseReturnsBoundary(t *testing.T) {
	p := newPosterFixture(t)
	p.setRole("operator")
	p.dbPath = filepath.Join(p.root, "missing.db")
	settings := p.settings
	settings.TrimDB = p.dbPath
	p.setSettings(settings)
	response, payload, _ := p.do(http.MethodPost, "/api/fnos-bridge/poster/refresh", map[string]any{"task_id": p.taskID})
	if response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("missing db = %d", response.StatusCode)
	}
	if detail := payload["detail"].(string); !strings.Contains(detail, "数据库不存在") {
		t.Errorf("detail = %q", detail)
	}
}

func TestPosterEncodeFailureLeavesDatabaseUntouched(t *testing.T) {
	p := newPosterFixture(t)
	p.setRole("operator")
	p.encodeErr = errors.New("boom")
	response, _, text := p.do(http.MethodPost, "/api/fnos-bridge/poster/refresh", map[string]any{"task_id": p.taskID})
	if response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("encode failure = %d %s", response.StatusCode, text)
	}
	if got := p.poster(p.filmGUID); got != p.legacy {
		t.Errorf("posters = %q", got)
	}
}

func TestPosterAuthAndValidation(t *testing.T) {
	p := newPosterFixture(t)
	// Anonymous status -> 401.
	p.setRole("")
	response, _, _ := p.get("/api/fnos-bridge/poster/status?task_id=" + p.taskID)
	if response.StatusCode != http.StatusUnauthorized {
		t.Errorf("anonymous status = %d", response.StatusCode)
	}
	// Viewer can read status but cannot refresh.
	p.setRole("user")
	response, _, _ = p.get("/api/fnos-bridge/poster/status?task_id=" + p.taskID)
	if response.StatusCode != http.StatusOK {
		t.Errorf("viewer status = %d", response.StatusCode)
	}
	response, _, _ = p.do(http.MethodPost, "/api/fnos-bridge/poster/refresh", map[string]any{"task_id": p.taskID})
	if response.StatusCode != http.StatusForbidden {
		t.Errorf("viewer refresh = %d", response.StatusCode)
	}
	if got := p.poster(p.filmGUID); got != p.legacy {
		t.Errorf("posters changed by a forbidden refresh: %q", got)
	}
	// Missing task_id -> 400 (refresh) / 422 (status query).
	p.setRole("admin")
	response, payload, _ := p.do(http.MethodPost, "/api/fnos-bridge/poster/refresh", map[string]any{})
	if response.StatusCode != http.StatusBadRequest {
		t.Errorf("missing task_id = %d %v", response.StatusCode, payload)
	}
	response, _, _ = p.get("/api/fnos-bridge/poster/status")
	if response.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("status without task_id = %d", response.StatusCode)
	}
	// Unknown film -> 404; media-* id -> 404 (media catalogue not ported).
	response, payload, _ = p.do(http.MethodPost, "/api/fnos-bridge/poster/refresh", map[string]any{"task_id": "nope"})
	if response.StatusCode != http.StatusNotFound {
		t.Errorf("unknown film = %d %v", response.StatusCode, payload)
	}
	response, payload, _ = p.get("/api/fnos-bridge/poster/status?task_id=media-1")
	if response.StatusCode != http.StatusNotFound || payload["detail"] != "媒体库影片不存在或已取消绑定。" {
		t.Errorf("media film = %d %v", response.StatusCode, payload)
	}
}

func TestPosterResolvesThroughCatalogDetail(t *testing.T) {
	p := newPosterFixture(t)
	p.setRole("operator")
	task := p.tasks.items[p.taskID]
	p.tasks.catalog = map[string]map[string]any{"film-1": task}
	p.tasks.items = map[string]map[string]any{}
	response, payload, text := p.get("/api/fnos-bridge/poster/status?task_id=film-1")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("catalog detail fallback: %d %s", response.StatusCode, text)
	}
	if payload["task_id"] != "film-1" || payload["film"] != "合成影片" {
		t.Errorf("payload = %v", payload)
	}
}

func TestPosterMatchRequiresUniqueRow(t *testing.T) {
	p := newPosterFixture(t)
	p.setRole("operator")
	p.rows([][4]string{
		{p.filmGUID, "Video", "/host/ABC-123/ABC-123.mp4", p.legacy},
		{p.dirGUID, "Video", "/host/ABC-123/ABC-123.mp4", p.legacy},
	})
	response, payload, _ := p.get("/api/fnos-bridge/poster/status?task_id=" + p.taskID)
	if response.StatusCode != http.StatusConflict {
		t.Fatalf("ambiguous match = %d %v", response.StatusCode, payload)
	}
	if detail := payload["detail"].(string); !strings.Contains(detail, "无法确定要强刷哪一部") {
		t.Errorf("detail = %q", detail)
	}
}

func TestPosterNotInFnOSDatabase(t *testing.T) {
	p := newPosterFixture(t)
	p.setRole("operator")
	p.rows([][4]string{})
	response, payload, _ := p.get("/api/fnos-bridge/poster/status?task_id=" + p.taskID)
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("not found row = %d %v", response.StatusCode, payload)
	}
	if payload["detail"] != "未在飞牛影视中找到对应影片，请检查路径映射及扫描状态。" {
		t.Errorf("detail = %v", payload["detail"])
	}
}

func TestPosterMissingLocalPoster(t *testing.T) {
	p := newPosterFixture(t)
	p.setRole("operator")
	if err := os.Remove(filepath.Join(p.folder, "poster.jpg")); err != nil {
		t.Fatalf("remove poster: %v", err)
	}
	// status still answers: the source column is optional there.
	response, payload, text := p.get("/api/fnos-bridge/poster/status?task_id=" + p.taskID)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status without source: %d %s", response.StatusCode, text)
	}
	if payload["source"] != "" {
		t.Errorf("source = %v", payload["source"])
	}
	response, payload, _ = p.do(http.MethodPost, "/api/fnos-bridge/poster/refresh", map[string]any{"task_id": p.taskID})
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("refresh without source = %d %v", response.StatusCode, payload)
	}
	if payload["detail"] != "影片目录里没有可用的 poster/cover 图片，无法强刷。" {
		t.Errorf("detail = %v", payload["detail"])
	}
}

func TestSubtitlesHookSeamRemainsUnwiredWithoutSubtitles(t *testing.T) {
	previous := fnos.RefreshSubtitles
	fnos.RefreshSubtitles = nil
	t.Cleanup(func() { fnos.RefreshSubtitles = previous })
	// Default: no hook injected, the A3 seam stays nil (subtitles not ported).
	New(Deps{DataDir: t.TempDir()})
	if fnos.RefreshSubtitles != nil {
		t.Fatalf("RefreshSubtitles must stay nil when no hook is supplied")
	}
	calls := 0
	New(Deps{DataDir: t.TempDir(), SubtitlesHook: func(videos []string) (string, int) {
		calls++
		return "飞牛字幕刷新：1 条", 1
	}})
	if fnos.RefreshSubtitles == nil {
		t.Fatalf("SubtitlesHook was not bound to fnos.RefreshSubtitles")
	}
	message, count := fnos.RefreshSubtitles([]string{"/media/ABC-123.mp4"})
	if calls != 1 || count != 1 || message != "飞牛字幕刷新：1 条" {
		t.Errorf("hook result = %q %d (calls %d)", message, count, calls)
	}
}

func TestPosterRoutesMatchTheFrozenRouteTable(t *testing.T) {
	table := map[string]httpsrv.RouteAuth{}
	for _, route := range httpsrv.Routes() {
		table[route.Method+" "+route.Path] = route.Auth
	}
	expected := []struct {
		method string
		path   string
		auth   httpsrv.RouteAuth
	}{
		{"GET", "/api/fnos-bridge/database/tables", httpsrv.AuthAdmin},
		{"GET", "/api/fnos-bridge/database/rows", httpsrv.AuthAdmin},
		{"GET", "/api/fnos-bridge/database/record", httpsrv.AuthAdmin},
		{"PATCH", "/api/fnos-bridge/database/record", httpsrv.AuthAdmin},
		{"DELETE", "/api/fnos-bridge/database/record", httpsrv.AuthAdmin},
		{"GET", "/api/fnos-bridge/database/delete-preview", httpsrv.AuthAdmin},
		{"GET", "/api/fnos-bridge/poster/status", httpsrv.AuthUser},
		{"POST", "/api/fnos-bridge/poster/refresh", httpsrv.AuthOperator},
	}
	f := newFixture(t)
	registered := map[string]string{}
	for _, route := range f.svc.Routes() {
		registered[route.GuardMethod+" "+route.Pattern] = route.Auth
	}
	for _, item := range expected {
		if _, ok := table[item.method+" "+item.path]; !ok {
			t.Fatalf("frozen table is missing %s %s", item.method, item.path)
		}
		if table[item.method+" "+item.path] != item.auth {
			t.Errorf("%s %s auth = %s, want %s", item.method, item.path,
				table[item.method+" "+item.path], item.auth)
		}
		want := map[httpsrv.RouteAuth]string{
			httpsrv.AuthUser: "user", httpsrv.AuthAdmin: "admin", httpsrv.AuthOperator: "op",
		}[item.auth]
		if registered[item.method+" "+item.path] != want {
			t.Errorf("%s %s registered auth = %q, want %q", item.method, item.path,
				registered[item.method+" "+item.path], want)
		}
	}
	if len(registered) != 8 {
		t.Errorf("registered routes = %d, want 8", len(registered))
	}
}
