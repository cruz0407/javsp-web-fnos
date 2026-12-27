package artwork

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFFmpegColdPolicy(t *testing.T) {
	for _, c := range []struct{ file, env, want string }{
		{"", "bad", "auto"}, {"", "cuda", "cuda"}, {`{"mode":"none"}`, "cuda", "none"}, {`{"mode":"auto"}`, "none", "auto"}, {`{"mode":"vaapi"}`, "none", "vaapi"}, {`{"schema":2,"mode":"none"}`, "cuda", "cuda"}, {`{`, "qsv", "qsv"},
	} {
		dir := t.TempDir()
		path := filepath.Join(dir, "ffmpeg-settings.json")
		if c.file != "" {
			if err := os.WriteFile(path, []byte(c.file), 0600); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv(ffmpegEnvName, c.env)
		for i := 0; i < 2; i++ {
			s := New(Deps{DataDir: dir})
			if got := s.ffmpeg.CurrentMode(); got != c.want {
				t.Fatalf("%+v: %s", c, got)
			}
		}
		if b, _ := os.ReadFile(path); string(b) != c.file {
			t.Fatal("unexpected write")
		}
	}
}
func TestFFmpegSaveFailure(t *testing.T) {
	f := newTestFixture(t)
	before := f.service.ffmpeg.CurrentMode()
	path := f.service.ffmpegSettingsFile()
	if err := os.MkdirAll(f.dataDir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{`{`, `{"schema":9,"mode":"none"}`, `{"mode":"bogus"}`} {
		if err := os.WriteFile(path, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		rec := f.request(t, "PUT", "/api/ffmpeg/settings", []byte(`{"mode":"cuda"}`), "application/json")
		if b, _ := os.ReadFile(path); rec.Code < 400 || string(b) != bad || f.service.ffmpeg.CurrentMode() != before {
			t.Fatal("unsafe save")
		}
	}
}
