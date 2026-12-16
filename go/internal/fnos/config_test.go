package fnos

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
)

func TestToHostPathLongestWholePrefix(t *testing.T) {
	pathMap := map[string]string{
		"/video":     "/host/video",
		"/video/sub": "/host/sub",
	}
	cases := []struct {
		path string
		want string
	}{
		{"/video/sub/ABC-123/ABC-123.mp4", "/host/sub/ABC-123/ABC-123.mp4"},
		{"/video/other/ABC.mp4", "/host/video/other/ABC.mp4"},
		{"/video", "/host/video"},
		{"/video/sub", "/host/sub"},
		{"/videos/a.mp4", "/videos/a.mp4"}, // prefix must be a whole path segment
		{"/Video/AbC.mp4", "/Video/AbC.mp4"},
		{`/video\win\path.mp4`, "/host/video/win/path.mp4"},
	}
	for _, c := range cases {
		if got := ToHostPath(c.path, pathMap); got != c.want {
			t.Errorf("ToHostPath(%q) = %q, want %q", c.path, got, c.want)
		}
	}
	// Case of fnOS paths is preserved (only the configured prefix is replaced).
	mapping := map[string]string{"/video": "/vol1/1000/飞牛影视"}
	if got := ToHostPath("/video/MyFilm/MovieName.mkv", mapping); got != "/vol1/1000/飞牛影视/MyFilm/MovieName.mkv" {
		t.Errorf("case preservation failed: %q", got)
	}
}

func TestSettingsDefaultsAndEnvOverride(t *testing.T) {
	t.Setenv("JAVSP_FNOS_MEDIA_DIRS", "/video:/downloads")
	t.Setenv("JAVSP_FNOS_PATH_MAP", "/video=/host/a,/downloads=/host/b")
	t.Setenv("JAVSP_FNOS_SCHEDULE_MODE", " FULL ")
	settings := DefaultSettings()
	if !reflect.DeepEqual(settings.MediaDirs, []string{"/video", "/downloads"}) {
		t.Errorf("media dirs = %v", settings.MediaDirs)
	}
	if settings.PathMap["/video"] != "/host/a" || settings.PathMap["/downloads"] != "/host/b" {
		t.Errorf("path map = %v", settings.PathMap)
	}
	if settings.ScheduleMode != "full" {
		t.Errorf("schedule mode = %q", settings.ScheduleMode)
	}
	if settings.Cron != "5 2 * * *" || settings.HTTPTimeout != 25 || settings.MaxImgBytes != 8*1024*1024 {
		t.Errorf("defaults drifted: %+v", settings)
	}
	if len(settings.MediaExts) != len(DefaultMediaExts) || settings.MediaExts[0] != ".3gp" {
		t.Errorf("media exts = %v", settings.MediaExts)
	}
}

func TestSettingsValidateMessages(t *testing.T) {
	valid := DefaultSettings()
	valid.MediaDirs = []string{"/video"}
	valid.PathMap = map[string]string{}
	valid.TrimDB = "/trim/db/trimmedia.db"
	valid.TrimImgDir = "/trim/img"
	valid.Cron = "*/30 * * * *"
	valid.ScheduleMode = "incremental"
	valid.HTTPTimeout = 25
	valid.MaxImgBytes = 8 * 1024 * 1024
	valid.Proxy = ""
	if problems := valid.Validate(); len(problems) != 0 {
		t.Fatalf("valid settings reported problems: %v", problems)
	}
	bad := valid
	bad.MediaDirs = nil
	bad.Cron = "not-a-cron"
	bad.ScheduleMode = "everything"
	bad.TrimDB = ""
	bad.TrimImgDir = ""
	bad.HTTPTimeout = 0
	bad.MaxImgBytes = 1024
	bad.Proxy = "192.168.1.2:7890"
	problems := bad.Validate()
	want := []string{
		"媒体目录不能为空",
		"cron 表达式无效（需要 5 段，例如 5 2 * * *）",
		"定时同步范围只能是增量或全库",
		"飞牛影视数据库路径不能为空",
		"飞牛影视图片目录不能为空",
		"下载超时需在 1~600 秒之间",
		"单张图片大小上限太小（至少 64KB）",
		"代理地址需要带协议，例如 http://192.168.1.2:7890",
	}
	if !reflect.DeepEqual(problems, want) {
		t.Fatalf("problems = %v\nwant = %v", problems, want)
	}
}

func TestSettingsMergedParsesStringFields(t *testing.T) {
	settings := DefaultSettings()
	merged, err := settings.Merged(map[string]any{
		"media_dirs":    "/video:/downloads",
		"path_map":      "/video=/host/media",
		"schedule_mode": "FULL",
		"sync_artwork":  "no",
		"http_timeout":  float64(40),
		"max_img_bytes": float64(131072),
		"cron":          "0 3 * * *",
		"unknown_key":   "ignored",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(merged.MediaDirs, []string{"/video", "/downloads"}) {
		t.Errorf("media dirs = %v", merged.MediaDirs)
	}
	if merged.PathMap["/video"] != "/host/media" {
		t.Errorf("path map = %v", merged.PathMap)
	}
	if merged.ScheduleMode != "full" {
		t.Errorf("schedule mode = %q", merged.ScheduleMode)
	}
	if merged.SyncArtwork {
		t.Error("sync_artwork string 'no' must merge as false")
	}
	if merged.HTTPTimeout != 40 || merged.MaxImgBytes != 131072 {
		t.Errorf("numeric merge failed: %d %d", merged.HTTPTimeout, merged.MaxImgBytes)
	}
	if merged.Cron != "0 3 * * *" {
		t.Errorf("cron = %q", merged.Cron)
	}
	invalid, err := merged.Merged(map[string]any{"schedule_mode": "everything"})
	if err != nil {
		t.Fatal(err)
	}
	if problems := invalid.Validate(); len(problems) != 1 ||
		problems[0] != "定时同步范围只能是增量或全库" {
		t.Errorf("merged invalid schedule mode = %v", problems)
	}
}

func TestSettingsSaveLoadRoundtripAndPermissions(t *testing.T) {
	dir := t.TempDir()
	old := DataDir
	DataDir = dir
	t.Cleanup(func() { DataDir = old })
	settings := DefaultSettings()
	settings.Cron = "*/30 * * * *"
	settings.MediaDirs = []string{"/video", "/video2"}
	if err := SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(dir, SettingsFileName))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("settings file mode = %o, want 600", info.Mode().Perm())
		}
	}
	loaded := LoadSettings()
	if loaded.Cron != "*/30 * * * *" || !reflect.DeepEqual(loaded.MediaDirs, []string{"/video", "/video2"}) {
		t.Errorf("roundtrip mismatch: %+v", loaded)
	}
	// Malformed file falls back to environment defaults.
	if err := os.WriteFile(filepath.Join(dir, SettingsFileName), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	fallback := LoadSettings()
	if fallback.Cron == "*/30 * * * *" {
		t.Error("malformed settings file must fall back to defaults")
	}
}

func TestCronValidation(t *testing.T) {
	valid := []string{"5 2 * * *", "*/30 * * * *", "0 0 1 jan *", "0 9 * * mon-fri", "1,15,30 3-5 * * *", "0 0 * * 7"}
	for _, expr := range valid {
		if !CronValid(expr) {
			t.Errorf("CronValid(%q) = false, want true", expr)
		}
	}
	invalid := []string{"", "not-a-cron", "60 * * * *", "* * * *", "* * * * * *", "*/0 * * * *", "5 2 * * foo", "5 2 * * 8", "5-1 * * * *"}
	for _, expr := range invalid {
		if CronValid(expr) {
			t.Errorf("CronValid(%q) = true, want false", expr)
		}
	}
}

func TestSettingsManagerNotifyQueuesAndAutoSyncFlag(t *testing.T) {
	f := newFixture(t)
	f.settings.AutoSyncAfterScrape = false
	manager := NewManager()
	manager.mu.Lock()
	cached := f.settings
	manager.settings = &cached
	manager.mu.Unlock()
	folder, _, _ := f.addMovie("A", "", "")
	if manager.NotifyScrapeCompleted([]string{folder}) {
		t.Error("auto sync disabled must return false")
	}
	count, err := NewState(f.data).PendingCount()
	if err != nil || count != 1 {
		t.Fatalf("pending count = %d err=%v, want 1", count, err)
	}
	// The queued film is processed on the next manual incremental run even
	// though auto sync was disabled at scrape time.
	summary := f.baseline()
	if summary.Updated != 1 {
		t.Fatalf("baseline updated = %d, want 1", summary.Updated)
	}
	nfo := filepath.Join(folder, "movie.nfo")
	data, err := os.ReadFile(nfo)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nfo, []byte(replaceAllString(string(data), "标题 A", "关闭自动同步后")), 0o644); err != nil {
		t.Fatal(err)
	}
	next := RunOnce(f.settings, nil, RunOptions{Mode: "manual"})
	if next.Updated != 1 {
		t.Errorf("incremental updated = %d, want 1", next.Updated)
	}
}

func replaceAllString(s, old, new string) string {
	for i := 0; i+len(old) <= len(s); i++ {
		if s[i:i+len(old)] == old {
			return s[:i] + new + s[i+len(old):]
		}
	}
	return s
}
