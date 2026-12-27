package httpsrv

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func vendorConfigPath(t *testing.T) string {
	t.Helper()
	path := filepath.Join("..", "..", "..", "vendor", "JavSP", "config.yml")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("vendor config not found at %s: %v", path, err)
	}
	return path
}

func loadVendorConfig(t *testing.T) *OrderedMap {
	t.Helper()
	raw, err := os.ReadFile(vendorConfigPath(t))
	if err != nil {
		t.Fatal(err)
	}
	parsed, yamlErr := ParseYAML(string(raw))
	if yamlErr != nil {
		t.Fatalf("vendor config parse failed: %v", yamlErr)
	}
	obj, ok := parsed.(*OrderedMap)
	if !ok {
		t.Fatalf("vendor config is not a mapping: %T", parsed)
	}
	return obj
}

func deepCopyOrdered(value any) any {
	switch t := value.(type) {
	case *OrderedMap:
		out := NewOrderedMap()
		for _, key := range t.Keys() {
			out.Set(key, deepCopyOrdered(mustGet(t, key)))
		}
		return out
	case []any:
		out := make([]any, 0, len(t))
		for _, item := range t {
			out = append(out, deepCopyOrdered(item))
		}
		return out
	default:
		return value
	}
}

func TestVendorConfigParsesAndValidates(t *testing.T) {
	config := loadVendorConfig(t)
	scanner := config.Map("scanner")
	if scanner == nil {
		t.Fatal("scanner missing")
	}
	if skip, _ := scanner.Get("skip_nfo_dir"); skip != true {
		t.Fatalf("YAML 1.1 yes should parse as true, got %#v", skip)
	}
	if manual, _ := scanner.Get("manual"); manual != true {
		t.Fatalf("manual yes should parse as bool, got %#v", manual)
	}
	mediaTypes := scanner.List("media_types")
	if len(mediaTypes) != 5 {
		t.Fatalf("media_types count %d", len(mediaTypes))
	}
	first := mediaTypes[0].(*OrderedMap)
	if first.String("id") != "fc2" || first.String("avid_format") != "FC2-{avid}" {
		t.Fatalf("first media type: %v", first.Keys())
	}
	inc := config.Map("summarizer").Map("censor_options_representation")
	_ = inc
	if got := config.Map("summarizer").List("censor_options_representation"); len(got) != 3 || got[0] != "无码" {
		t.Fatalf("censor options: %#v", got)
	}
	if got := config.Map("translator").List("translation_engines"); len(got) != 2 {
		t.Fatalf("translation engines: %#v", got)
	}
	// A valid config is accepted without mutation.
	config.Map("translator").Map("fields").Set("plot", false)
	before := DumpJSONValue(config)
	if err := ValidateConfigData(config); err != nil {
		t.Fatalf("valid vendor config rejected: %v", err)
	}
	if DumpJSONValue(config) != before {
		t.Fatal("ValidateConfigData mutated the input")
	}
}

// TestConfigValidationMessages locks the Chinese message contract from
// tests/test_config_validation_messages.py.
func TestConfigValidationMessages(t *testing.T) {
	mutate := func(fn func(*OrderedMap)) error {
		config := deepCopyOrdered(loadVendorConfig(t)).(*OrderedMap)
		fn(config)
		return ValidateConfigData(config)
	}
	expect := func(name string, err error, fragments ...string) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s: expected validation error", name)
		}
		message := err.Error()
		for _, forbidden := range []string{"Input should", "private-test-secret"} {
			if strings.Contains(message, forbidden) {
				t.Fatalf("%s: message leaked %q: %s", name, forbidden, message)
			}
		}
		for _, fragment := range fragments {
			if !strings.Contains(message, fragment) {
				t.Fatalf("%s: message %q missing %q", name, message, fragment)
			}
		}
	}
	expect("media_types and bool", mutate(func(c *OrderedMap) {
		c.Map("scanner").Set("media_types", "private-test-secret")
		c.Map("translator").Map("fields").Set("plot", "private-test-secret")
	}), "扫描器 / 影片分类：请填写列表", "翻译器 / 翻译字段 / 剧情简介：请选择是或否")

	expect("numeric type and bounds", mutate(func(c *OrderedMap) {
		c.Map("network").Set("retry", -1)
		c.Map("summarizer").Map("path").Set("length_maximum", 0)
		c.Map("summarizer").Map("path").Set("max_actress_count", "private-test-secret")
	}), "重试次数：请输入不小于 0 的数字", "最大文件路径长度：请输入大于 0 的数字", "最多包含的演员人数：请输入整数")

	expect("field lengths ids choices", mutate(func(c *OrderedMap) {
		c.Map("scanner").Set("media_types", []any{NewOrderedMap().
			Set("id", "private-test-secret").
			Set("name", strings.Repeat("private-test-secret", 8)).
			Set("detector", "private-test-secret").
			Set("identifier_kind", "private-test-secret")})
		c.Map("translator").Set("engine", NewOrderedMap().Set("name", "private-test-secret"))
	}), "影片分类 / 第 1 项 / 分类 ID：请以小写字母开头", "名称：最多填写 80 个字符",
		"识别方式：请选择支持的选项", "编号类型：请选择支持的选项", "引擎配置：不支持此引擎")

	expect("credentials urls dynamic keys", mutate(func(c *OrderedMap) {
		c.Map("translator").Set("engine", NewOrderedMap().
			Set("name", "openai").
			Set("api_key", []any{"private-test-secret"}).
			Set("url", "private-test-secret").
			Set("model", "example-model"))
		c.Map("network").Set("proxy_free", NewOrderedMap().Set("private-test-secret", "private-test-secret"))
		c.Map("network").Set("proxy_server", "private-test-secret")
	}), "API 密钥：请输入文本", "接口地址：请输入完整的网址", "代理服务器：请输入完整的网址，例如 http://127.0.0.1:7890",
		"免代理站点 / 自定义配置项")

	expect("size duration required", mutate(func(c *OrderedMap) {
		c.Map("scanner").Set("minimum_size", "private-test-secret")
		c.Map("network").Set("timeout", "private-test-secret")
		c.Map("translator").Map("fields").Delete("title")
	}), "最小文件大小：请填写文件大小，例如 232MiB 或 1GB",
		"请求超时：请填写有效时长，例如 PT10S 表示 10 秒", "翻译字段 / 标题：此项不能为空")

	expect("empty media types", mutate(func(c *OrderedMap) {
		c.Map("scanner").Set("media_types", []any{})
	}), "必须且只能保留一个兜底影片分类")

	expect("missing avid capture", mutate(func(c *OrderedMap) {
		c.Map("scanner").Set("media_types", []any{NewOrderedMap().
			Set("id", "custom").Set("name", "自定义").Set("detector", "regex").
			Set("pattern", "private-test-secret").Set("avid_format", "{avid}")})
	}), "影片分类识别规则必须包含命名捕获组 (?P<avid>...)")

	expect("invalid regex", mutate(func(c *OrderedMap) {
		c.Map("scanner").Set("media_types", []any{NewOrderedMap().
			Set("id", "custom").Set("name", "自定义").Set("detector", "regex").
			Set("pattern", "(?P<avid>private-test-secret[").Set("avid_format", "{avid}")})
	}), "影片分类规则无效，请检查文件名识别规则和番号格式")
}

func TestYAMLErrorMessageMatchesPython(t *testing.T) {
	if got := YAMLErrorMessage(&YAMLError{HasMark: false}, ""); got != "YAML 格式错误，请检查缩进、冒号、括号和特殊字符。" {
		t.Fatalf("no-mark message: %q", got)
	}
	invalid := "translator:\n  fields: [private-test-secret,,]\n"
	_, err := ParseYAML(invalid)
	if err == nil || !err.HasMark {
		t.Fatalf("expected parse error, got %v", err)
	}
	if err.Line != 2 || err.Col != 32 {
		t.Fatalf("error coordinates: line=%d col=%d (want 2,32)", err.Line, err.Col)
	}
	message := YAMLErrorMessage(err, "")
	if !strings.Contains(message, "第 2 行，第 32 列") || !strings.Contains(message, "请检查缩进、冒号、括号和特殊字符") {
		t.Fatalf("yaml message: %s", message)
	}
	if strings.Contains(message, "private-test-secret") || strings.Contains(message, "Input should") {
		t.Fatalf("yaml message leaked source: %s", message)
	}
	if got := YAMLErrorMessage(err, "translator"); !strings.HasPrefix(got, "翻译器的 YAML 格式错误") {
		t.Fatalf("section label: %s", got)
	}
	if got := YAMLErrorMessage(err, "private-test-secret"); !strings.HasPrefix(got, "配置分组的 YAML 格式错误") {
		t.Fatalf("unknown section label: %s", got)
	}
}

func TestConfigHTTPErrorContract(t *testing.T) {
	store := NewMemoryUserStore()
	_, _ = store.UpsertUser("admin", "pw", "admin")
	_, _ = store.UpsertUser("alice", "pw", "operator")
	dataDir := t.TempDir()
	srv := New(Deps{
		Users: store, DataDir: dataDir, WebDir: writeTestWeb(t),
		VendorConfigPath: vendorConfigPath(t), TrustedProxies: map[string]bool{},
	})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	client := &http.Client{}
	adminToken := newTestSession(ts.URL, store, "admin")
	userToken := newTestSession(ts.URL, store, "alice")
	adminCookie := map[string]string{"Cookie": HTTP_SESSION_COOKIE + "=" + adminToken}
	userCookie := map[string]string{"Cookie": HTTP_SESSION_COOKIE + "=" + userToken}
	invalidYAML := "translator:\n  fields: [private-test-secret,,]\n"

	// GET /api/config keeps the editor content but sanitizes the parse error.
	if err := os.WriteFile(filepath.Join(dataDir, "config.yml"), []byte(invalidYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	resp, body := doJSON(t, client, "GET", ts.URL+"/api/config", nil, adminCookie)
	if resp.StatusCode != 200 {
		t.Fatalf("get config: %d %s", resp.StatusCode, body)
	}
	parsed, _ := ParseJSON(body)
	obj := parsed.(*OrderedMap)
	if obj.String("content") != invalidYAML {
		t.Fatalf("content changed: %q", obj.String("content"))
	}
	parsedConfig := mustGet(obj, "parsed").(*OrderedMap)
	errorText := parsedConfig.String("_error")
	if !strings.Contains(errorText, "第 2 行") || strings.Contains(errorText, "private-test-secret") {
		t.Fatalf("sanitized _error: %q", errorText)
	}
	// Non-admin cannot read config.
	resp, body = doJSON(t, client, "GET", ts.URL+"/api/config", nil, userCookie)
	if resp.StatusCode != 403 || string(body) != `{"detail":"需要管理员权限"}` {
		t.Fatalf("config admin check: %d %s", resp.StatusCode, body)
	}

	// PUT /api/config reports YAML coordinates without the source excerpt.
	resp, body = doJSON(t, client, "PUT", ts.URL+"/api/config", map[string]string{"content": invalidYAML}, adminCookie)
	if resp.StatusCode != 400 {
		t.Fatalf("put config invalid: %d %s", resp.StatusCode, body)
	}
	detail := parseDetail(t, body)
	if !strings.Contains(detail, "第 2 行，第 32 列") || !strings.Contains(detail, "请检查缩进、冒号、括号和特殊字符") ||
		strings.Contains(detail, "private-test-secret") {
		t.Fatalf("put config detail: %s", detail)
	}
	// Non-mapping YAML is rejected with the readable Chinese hint.
	resp, body = doJSON(t, client, "PUT", ts.URL+"/api/config", map[string]string{"content": "- a\n- b\n"}, adminCookie)
	if resp.StatusCode != 400 || parseDetail(t, body) != "配置文件最外层应按“配置项: 内容”填写，不能是列表或一段普通文字" {
		t.Fatalf("put config non-map: %d %s", resp.StatusCode, body)
	}
	// A valid PUT writes the file and returns {"ok":true}.
	valid := "- a\n"
	_ = valid
	vendorRaw, _ := os.ReadFile(vendorConfigPath(t))
	resp, body = doJSON(t, client, "PUT", ts.URL+"/api/config", map[string]string{"content": string(vendorRaw)}, adminCookie)
	if resp.StatusCode != 200 || string(body) != `{"ok":true}` {
		t.Fatalf("put config valid: %d %s", resp.StatusCode, body)
	}
	written, _ := os.ReadFile(filepath.Join(dataDir, "config.yml"))
	if string(written) != string(vendorRaw) {
		t.Fatal("config file not written verbatim")
	}

	// Preset conversion: YAML content and per-section form errors carry labels.
	for _, req := range []struct {
		body map[string]any
		want []string
	}{
		{map[string]any{"mode": "yaml", "content": invalidYAML}, []string{"第 2 行，第 32 列"}},
		{map[string]any{"mode": "form", "form": map[string]any{"translator": invalidYAML}}, []string{"翻译器的 YAML", "第 2 行"}},
		{map[string]any{"mode": "form", "form": map[string]any{"private-test-secret": invalidYAML}}, []string{"配置分组的 YAML", "第 2 行"}},
	} {
		resp, body = doJSON(t, client, "POST", ts.URL+"/api/presets/convert", req.body, userCookie)
		if resp.StatusCode != 400 {
			t.Fatalf("convert %v: %d %s", req.body, resp.StatusCode, body)
		}
		detail := parseDetail(t, body)
		for _, want := range req.want {
			if !strings.Contains(detail, want) {
				t.Fatalf("convert detail %q missing %q", detail, want)
			}
		}
		if strings.Contains(detail, "private-test-secret") || strings.Contains(detail, "Input should") {
			t.Fatalf("convert detail leaked source: %s", detail)
		}
	}
	// Valid YAML preset conversion returns the merged form for an admin.
	resp, body = doJSON(t, client, "POST", ts.URL+"/api/presets/convert",
		map[string]any{"mode": "yaml", "content": string(vendorRaw)}, adminCookie)
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"crawler_warnings":[]`) {
		t.Fatalf("convert valid: %d %s", resp.StatusCode, truncate(string(body), 200))
	}
}

func TestPresetTimeoutConversion(t *testing.T) {
	store := NewMemoryUserStore()
	_, _ = store.UpsertUser("admin", "pw", "admin")
	srv := New(Deps{Users: store, DataDir: t.TempDir(), WebDir: writeTestWeb(t), VendorConfigPath: vendorConfigPath(t)})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	client := ts.Client()
	adminCookie := map[string]string{"Cookie": HTTP_SESSION_COOKIE + "=" + newTestSession(ts.URL, store, "admin")}
	// The editor posts JSON numbers, not native Go ints, when switching to YAML.
	for _, network := range []map[string]any{
		{"flaresolverr_timeout": 60, "manual_browser_timeout": 180},
		{"flaresolverr_timeout": "5", "manual_browser_timeout": "300"},
		{},
	} {
		resp, body := doJSON(t, client, "POST", ts.URL+"/api/presets/convert",
			map[string]any{"mode": "form", "form": map[string]any{"network": network}}, adminCookie)
		if resp.StatusCode != 200 {
			t.Fatalf("form to YAML: %d %s", resp.StatusCode, parseDetail(t, body))
		}
		result, _ := ParseJSON(body)
		resp, body = doJSON(t, client, "POST", ts.URL+"/api/presets/convert",
			map[string]any{"mode": "yaml", "content": result.(*OrderedMap).String("content")}, adminCookie)
		if resp.StatusCode != 200 {
			t.Fatalf("YAML to form: %d %s", resp.StatusCode, parseDetail(t, body))
		}
		result, _ = ParseJSON(body)
		form := mustGet(result.(*OrderedMap), "form").(*OrderedMap)
		got := mustGet(form, "network").(*OrderedMap)
		for key, want := range network {
			if formatNumberValue(mustGet(got, key)) != formatNumberValue(want) {
				t.Errorf("%s changed on conversion", key)
			}
		}
	}
	for _, bad := range []any{true, 4, 61, 5.5, "PT10S", "x"} {
		resp, body := doJSON(t, client, "POST", ts.URL+"/api/presets/convert",
			map[string]any{"mode": "form", "form": map[string]any{"network": map[string]any{"flaresolverr_timeout": bad}}}, adminCookie)
		if resp.StatusCode != 400 || !strings.Contains(parseDetail(t, body), "浏览器等待秒数") {
			t.Errorf("invalid timeout %v: %d", bad, resp.StatusCode)
		}
	}
}

func parseDetail(t *testing.T, body []byte) string {
	t.Helper()
	parsed, err := ParseJSON(body)
	if err != nil {
		t.Fatalf("invalid JSON %s: %v", body, err)
	}
	obj, ok := parsed.(*OrderedMap)
	if !ok {
		t.Fatalf("not an object: %s", body)
	}
	detail, _ := mustGet(obj, "detail").(string)
	return detail
}
