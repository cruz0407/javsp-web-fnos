package fnos

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"javsp-go/internal/imaging"
)

const testNFO = `<?xml version="1.0" encoding="UTF-8"?>
<movie>
  <title>测试标题</title>
  <originaltitle>TEST TITLE</originaltitle>
  <uniqueid type="num" default="true">ABC-000</uniqueid>
  <plot>测试简介</plot>
  <runtime>120</runtime>
  <premiered>2026-01-02</premiered>
  <genre>剧情</genre>
  <actor><name>测试演员</name></actor>
</movie>
`

var itemColumns = []string{
	"guid", "type", "path", "title", "original_title", "sort_title", "overview",
	"runtime", "release_date", "adult", "status", "fetch_status", "nfo_path",
	"content_ratings", "update_time", "posters", "backdrops", "poster_width",
	"poster_height", "poster_type", "poster_height_width_try", "backdrop_width",
	"backdrop_height", "backdrop_height_width_try",
}

// fixture mirrors tests/test_fnos_incremental.py's Fixture setUp: a temp data
// dir, media dir, image dir and a synthetic trimmedia.db with TEXT columns.
type fixture struct {
	t        *testing.T
	root     string
	data     string
	media    string
	img      string
	dbPath   string
	cacheDir string
	settings BridgeSettings
}

func createTrimDB(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cols := ""
	for i, name := range itemColumns {
		if i > 0 {
			cols += ", "
		}
		cols += name + " TEXT"
	}
	statements := []string{
		"CREATE TABLE item (" + cols + ")",
		"CREATE TABLE person (guid TEXT, lan TEXT, name TEXT, original_name TEXT, know_for_department TEXT, gender TEXT, profile_path TEXT, create_time TEXT, update_time TEXT)",
		`CREATE TABLE item_person (item_guid TEXT, person_guid TEXT, role TEXT, job TEXT, "order" TEXT, department TEXT)`,
		"CREATE TABLE item_tag (item_guid TEXT, tag TEXT, type TEXT, PRIMARY KEY (item_guid, tag, type))",
	}
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	root := t.TempDir()
	f := &fixture{
		t: t, root: root,
		data:     filepath.Join(root, "data"),
		media:    filepath.Join(root, "media"),
		img:      filepath.Join(root, "img"),
		dbPath:   filepath.Join(root, "trimmedia.db"),
		cacheDir: filepath.Join(root, "cache"),
	}
	for _, dir := range []string{f.data, f.media, f.img, f.cacheDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	createTrimDB(t, f.dbPath)
	oldData, oldVendor := DataDir, VendorDir
	oldCacheDirs := DefaultCacheDirs
	DataDir = f.data
	VendorDir = filepath.Join(root, "vendor")
	DefaultCacheDirs = []string{filepath.Join(root, "no-default-cache")}
	resetActorAliases()
	t.Setenv(CacheEnv, f.cacheDir)
	t.Cleanup(func() {
		DataDir, VendorDir = oldData, oldVendor
		DefaultCacheDirs = oldCacheDirs
		resetActorAliases()
	})
	f.settings = BridgeSettings{
		Enabled:             true,
		AutoSyncAfterScrape: true,
		PlotBackfillEnabled: false,
		MediaDirs:           []string{f.media},
		PathMap:             map[string]string{f.media: "/host"},
		TrimDB:              f.dbPath,
		TrimImgDir:          f.img,
		Cron:                "5 2 * * *",
		ScheduleMode:        "incremental",
		Overwrite:           true,
		BackupDB:            false,
		DownloadActorImages: false,
		SyncArtwork:         true,
		SyncSubtitles:       false,
		HTTPTimeout:         25,
		MaxImgBytes:         8 * 1024 * 1024,
		MediaExts:           append([]string(nil), DefaultMediaExts...),
	}
	return f
}

func (f *fixture) addItem(guid, kind, itemPath, title string) {
	f.t.Helper()
	db, err := sql.Open("sqlite", f.dbPath)
	if err != nil {
		f.t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("INSERT INTO item (guid,type,path,title) VALUES (?,?,?,?)", guid, kind, itemPath, title); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) addMovie(name, subtitle, code string) (folder, video, nfo string) {
	f.t.Helper()
	folder = filepath.Join(f.media, name)
	if err := os.MkdirAll(folder, 0o755); err != nil {
		f.t.Fatal(err)
	}
	video = filepath.Join(folder, name+".mp4")
	if err := os.WriteFile(video, []byte("video-"+name), 0o644); err != nil {
		f.t.Fatal(err)
	}
	if code == "" {
		code = "TEST-000"
	}
	nfo = filepath.Join(folder, "movie.nfo")
	content := strings.ReplaceAll(testNFO, "测试标题", "标题 "+name)
	content = strings.ReplaceAll(content, "ABC-000", code)
	if err := os.WriteFile(nfo, []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
	if subtitle != "" {
		if err := os.WriteFile(filepath.Join(folder, name+".srt"), []byte(subtitle), 0o644); err != nil {
			f.t.Fatal(err)
		}
	}
	f.addItem("guid-"+name, "Video", "/host/"+name+"/"+name+".mp4", "旧 "+name)
	f.t.Cleanup(func() {})
	return folder, video, nfo
}

func sha256Of(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func rgb(r, g, b uint8) color.NRGBA {
	return color.NRGBA{R: r, G: g, B: b, A: 255}
}

func (f *fixture) rawDB() *sql.DB {
	db, err := sql.Open("sqlite", f.dbPath)
	if err != nil {
		f.t.Fatal(err)
	}
	return db
}

func (f *fixture) fetch(query string, args ...any) []map[string]any {
	f.t.Helper()
	db := f.rawDB()
	defer db.Close()
	rows, err := db.Query(query, args...)
	if err != nil {
		f.t.Fatalf("query %q: %v", query, err)
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		f.t.Fatal(err)
	}
	out := []map[string]any{}
	for rows.Next() {
		values := make([]any, len(columns))
		pointers := make([]any, len(columns))
		for i := range values {
			pointers[i] = &values[i]
		}
		if err := rows.Scan(pointers...); err != nil {
			f.t.Fatal(err)
		}
		row := map[string]any{}
		for i, name := range columns {
			row[name] = values[i]
		}
		out = append(out, row)
	}
	return out
}

func (f *fixture) exec(query string, args ...any) {
	f.t.Helper()
	db := f.rawDB()
	defer db.Close()
	if _, err := db.Exec(query, args...); err != nil {
		f.t.Fatalf("exec %q: %v", query, err)
	}
}

func (f *fixture) title(guid string) string {
	rows := f.fetch("SELECT title FROM item WHERE guid=?", guid)
	if len(rows) == 0 {
		return ""
	}
	return pythonStr(rows[0]["title"])
}

func (f *fixture) overview(guid string) string {
	rows := f.fetch("SELECT overview FROM item WHERE guid=?", guid)
	if len(rows) == 0 {
		return ""
	}
	if rows[0]["overview"] == nil {
		return ""
	}
	return pythonStr(rows[0]["overview"])
}

func (f *fixture) count(query string, args ...any) int {
	rows := f.fetch(query, args...)
	if len(rows) == 0 {
		return 0
	}
	for _, v := range rows[0] {
		if n, ok := asNumber(v); ok {
			return int(n)
		}
	}
	return 0
}

func (f *fixture) baseline() *Summary {
	f.t.Helper()
	return RunOnce(f.settings, nil, RunOptions{Mode: "full"})
}

// stubWebPEncoderIfUnavailable replaces the cgo libwebp encoder with a
// deterministic PNG payload when this environment has no cgo/libwebp. The
// written file is only consumed through content sniffing (image.Decode) by the
// audit, so the artwork/version/rollback flows stay testable on every OS; the
// byte-level WebP digest contract itself is asserted in imaging.TestWebPGoldenDigest.
func stubWebPEncoderIfUnavailable(t *testing.T) {
	t.Helper()
	if imaging.WebPAvailable() {
		return
	}
	original := imaging.EncodeWebP
	imaging.EncodeWebP = func(img image.Image, opts imaging.EncodeWebPOptions) ([]byte, error) {
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			return nil, err
		}
		return buf.Bytes(), nil
	}
	t.Cleanup(func() { imaging.EncodeWebP = original })
}

// stubFailingWebPEncoder forces every WebP encode to fail.
func stubFailingWebPEncoder(t *testing.T) {
	t.Helper()
	original := imaging.EncodeWebP
	imaging.EncodeWebP = func(img image.Image, opts imaging.EncodeWebPOptions) ([]byte, error) {
		return nil, errors.New("webp encoder unavailable")
	}
	t.Cleanup(func() { imaging.EncodeWebP = original })
}

// writePicture writes a synthetic poster with shapes so compression/MAE
// differs slightly (mirrors tests/test_fnos_thumb_audit.py make_picture).
func writePicture(t *testing.T, path string, base image.Image) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, base); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func makeTestPicture(t *testing.T, colorRGB [3]uint8, width, height int) *image.NRGBA {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	c := rgb(colorRGB[0], colorRGB[1], colorRGB[2])
	accent := rgb(240, 240, 240)
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.SetNRGBA(x, y, c)
		}
	}
	for y := 0; y < height/3; y++ {
		for x := 0; x < width/2; x++ {
			img.SetNRGBA(x, y, accent)
		}
	}
	for y := height - 1; y >= 0; y-- {
		for x := 0; x < width; x++ {
			if y == height-1-(x*height)/width || (y+1 == height-1-(x*height)/width) || (y-1 == height-1-(x*height)/width) {
				img.SetNRGBA(x, y, accent)
			}
		}
	}
	return img
}
