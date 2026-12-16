package sidecar

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newTestConfigStore(t *testing.T) (*ConfigStore, string) {
	t.Helper()
	root := t.TempDir()
	vendor := filepath.Join(root, "vendor", "JavSP")
	if err := os.MkdirAll(vendor, 0o755); err != nil {
		t.Fatal(err)
	}
	defaults := "scanner:\n  input_directory: null\n  manual: false\nnetwork:\n  retry: 3\n  timeout: PT10S\n"
	if err := os.WriteFile(filepath.Join(vendor, "config.yml"), []byte(defaults), 0o644); err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(root, "data")
	store := NewConfigStore(data, vendor)
	return store, data
}

func TestConfigStoreSeedGetUpdate(t *testing.T) {
	store, data := newTestConfigStore(t)
	if err := store.SeedData(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(data, "config.yml")); err != nil {
		t.Fatalf("config.yml not seeded: %v", err)
	}
	presets, err := os.ReadFile(filepath.Join(data, "presets.json"))
	if err != nil || !strings.Contains(string(presets), `"id": "default"`) {
		t.Fatalf("presets.json = %s (%v)", presets, err)
	}
	payload, err := store.GetConfig()
	if err != nil {
		t.Fatal(err)
	}
	parsed, ok := payload["parsed"].(map[string]any)
	if !ok || parsed["scanner"] == nil {
		t.Fatalf("parsed = %#v", payload["parsed"])
	}
	// Update config validates merged result against vendor defaults.
	content := "scanner:\n  input_directory: /media\n  manual: true\ncustom:\n  key: 1\n"
	var seen *OrderedMap
	store.Validate = func(merged *OrderedMap) error {
		seen = merged
		return nil
	}
	if err := store.UpdateConfig(content); err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}
	if seen == nil {
		t.Fatal("validator not called")
	}
	networkVal, _ := seen.Get("network")
	if networkVal == nil {
		t.Fatal("base defaults must be merged before validation")
	}
	raw, _ := os.ReadFile(filepath.Join(data, "config.yml"))
	if string(raw) != content {
		t.Fatalf("submitted content must be written verbatim, got %q", raw)
	}
	// Validate hook errors propagate as-is (400 detail contract).
	store.Validate = func(*OrderedMap) error {
		return errorString("配置校验失败: 扫描器 / 扫描目录：此项不能为空")
	}
	if err := store.UpdateConfig(content); err == nil || !strings.Contains(err.Error(), "扫描器 / 扫描目录：此项不能为空") {
		t.Fatalf("validate error = %v", err)
	}
}

type errorString string

func (e errorString) Error() string { return string(e) }

func TestConfigStoreYAMLErrorContract(t *testing.T) {
	store, _ := newTestConfigStore(t)
	if err := store.SeedData(); err != nil {
		t.Fatal(err)
	}
	err := store.UpdateConfig("scanner:\n  input_directory: [unclosed\n")
	if err == nil || !strings.Contains(err.Error(), "YAML 格式错误") {
		t.Fatalf("yaml error = %v", err)
	}
	err = store.UpdateConfig("- a\n- b\n")
	if err == nil || err.Error() != "配置文件最外层应按“配置项: 内容”填写，不能是列表或一段普通文字" {
		t.Fatalf("non-mapping error = %v", err)
	}
	if err := store.ValidateConfigData([]any{1, 2}); err == nil || err.Error() != "配置文件最外层应按“配置项: 内容”填写，不能填写列表或单个值" {
		t.Fatalf("validate data error = %v", err)
	}
}

func TestConfigHandlers(t *testing.T) {
	store, _ := newTestConfigStore(t)
	h := &ConfigHandlers{Store: store}
	rec := httptest.NewRecorder()
	h.GetHandler()(rec, httptest.NewRequest(http.MethodGet, "/api/config", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"content"`) {
		t.Fatalf("get config = %d %s", rec.Code, rec.Body.String())
	}
	body, _ := json.Marshal(map[string]any{"content": "scanner:\n  input_directory: /media\n"})
	req := httptest.NewRequest(http.MethodPut, "/api/config", strings.NewReader(string(body)))
	rec = httptest.NewRecorder()
	h.PutHandler()(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("put config = %d %s", rec.Code, rec.Body.String())
	}
	badBody, _ := json.Marshal(map[string]any{"content": "scanner: [broken\n"})
	req = httptest.NewRequest(http.MethodPut, "/api/config", strings.NewReader(string(badBody)))
	rec = httptest.NewRecorder()
	h.PutHandler()(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "YAML 格式错误") {
		t.Fatalf("bad put = %d %s", rec.Code, rec.Body.String())
	}
}

func TestCookieCloudStoreSettingsPasswordHandling(t *testing.T) {
	dir := t.TempDir()
	store := NewCookieCloudStore(dir)
	def := store.Settings(false)
	if def.CryptoType != "auto" || def.SyncIntervalMinutes != 30 {
		t.Fatalf("defaults = %+v", def)
	}
	saved := CookieCloudSettings{Enabled: true, ServerURL: "http://cc", UUID: "u1", Password: "pw", CryptoType: "aes-128-cbc-fixed", SyncIntervalMinutes: 60}
	if err := store.Save(saved); err != nil {
		t.Fatal(err)
	}
	public := store.Settings(false)
	if public.Password != "" || public.UUID != "u1" || public.SyncIntervalMinutes != 60 {
		t.Fatalf("public settings = %+v", public)
	}
	full := store.Settings(true)
	if full.Password != "pw" {
		t.Fatalf("full settings = %+v", full)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "cookiecloud.json"))
	if err != nil || !strings.Contains(string(raw), `"password": "pw"`) {
		t.Fatalf("file = %s (%v)", raw, err)
	}
	if err := ValidateServerURL("ftp://x"); err == nil || !strings.Contains(err.Error(), "必须以 http:// 或 https:// 开头") {
		t.Fatalf("server url validation = %v", err)
	}
}
