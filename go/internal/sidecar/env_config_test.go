package sidecar

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPythonPathFrozenOrder(t *testing.T) {
	paths := TaskPaths{
		RootDir: filepath.Join("/repo"), DataDir: filepath.Join("/repo", "data"),
		VendorDir: filepath.Join("/repo", "vendor", "JavSP"), CrawlersDir: filepath.Join("/repo", "data", "crawlers"),
	}
	extra := filepath.Join("/extra")
	got := PythonPath(paths, extra)
	want := strings.Join([]string{paths.CrawlersDir, paths.VendorDir, paths.RootDir, extra}, string(os.PathListSeparator))
	if got != want {
		t.Fatalf("PYTHONPATH = %q, want %q", got, want)
	}
}

func TestInternalMediaPathExcludesTransactionEvidence(t *testing.T) {
	yes := []string{
		"/media/.javsp-txn-abc/movie.nfo",
		"/media/movie/.javsp-backup-123/cover.jpg",
		`D:\media\.javsp-txn-1\x.mkv`,
	}
	for _, path := range yes {
		if !InternalMediaPath(path) {
			t.Errorf("InternalMediaPath(%q) = false, want true", path)
		}
	}
	no := []string{"/media/movie/movie.nfo", "/media/javsp-txn-not-dot/x", ""}
	for _, path := range no {
		if InternalMediaPath(path) {
			t.Errorf("InternalMediaPath(%q) = true, want false", path)
		}
	}
}

func TestBuildEnvFrozenContract(t *testing.T) {
	paths := TaskPaths{
		RootDir: filepath.Join("/repo"), DataDir: filepath.Join("/repo", "data"),
		VendorDir: filepath.Join("/repo", "vendor", "JavSP"), CrawlersDir: filepath.Join("/repo", "data", "crawlers"),
	}
	env := BuildEnv(SpawnEnv{
		Paths: paths, DisabledBuiltIns: []string{"z", "a"},
		SourceChoices: map[string]string{"javlib": "custom"}, Backfill: map[string]any{"dvdid": "ABC-123"},
		SkipSources: []string{"avsox"}, SkipReasons: map[string]string{"avsox": "已熔断<test>"},
		SkipFile:  "/repo/data/channel-health-skip.json",
		ManualURL: "http://127.0.0.1:8090/api/manual-browser/internal/fetch", ManualToken: "tok",
		CookieCloudFile: "/repo/data/task-cookiecloud/t1.json", DiagnosticLog: "/repo/data/task-logs/t1.log",
		FlareSolverrURL: "http://flaresolverr:8191/v1", CFPassthrough: "1", FfmpegHWAccel: "auto",
		BaseEnv: []string{"PATH=/usr/bin", "JAVSP_PROGRESS=0"},
	})
	got := map[string]string{}
	for _, entry := range env {
		if i := strings.IndexByte(entry, '='); i > 0 {
			got[entry[:i]] = entry[i+1:]
		}
	}
	checks := map[string]string{
		"JAVSP_PROGRESS":                "1",
		"JAVSP_WEB_DATA_DIR":            filepath.Clean("/repo/data"),
		"JAVSP_WEB_CUSTOM_CRAWLERS_DIR": filepath.Clean("/repo/data/crawlers"),
		"JAVSP_WEB_DISABLED_BUILT_INS":  `["a","z"]`,
		"JAVSP_WEB_SOURCE_CHOICES":      `{"javlib":"custom"}`,
		"JAVSP_BACKFILL":                `{"dvdid":"ABC-123"}`,
		"JAVSP_WEB_SKIP_SOURCES":        `["avsox"]`,
		"JAVSP_WEB_SKIP_FILE":           "/repo/data/channel-health-skip.json",
		"JAVSP_MANUAL_BROWSER_TOKEN":    "tok",
		"JAVSP_MANUAL_BROWSER_URL":      "http://127.0.0.1:8090/api/manual-browser/internal/fetch",
		"JAVSP_COOKIECLOUD_FILE":        "/repo/data/task-cookiecloud/t1.json",
		"JAVSP_DIAGNOSTIC_LOG":          "/repo/data/task-logs/t1.log",
		"FLARESOLVERR_URL":              "http://flaresolverr:8191/v1",
		"JAVSP_CF_COOKIE_PASSTHROUGH":   "1",
		"JAVSP_FFMPEG_HWACCEL":          "auto",
	}
	for key, want := range checks {
		if got[key] != want {
			t.Errorf("%s = %q, want %q", key, got[key], want)
		}
	}
	if !strings.Contains(got["PYTHONPATH"], string(os.PathListSeparator)+filepath.Clean(paths.RootDir)) {
		t.Errorf("PYTHONPATH missing repo root: %q", got["PYTHONPATH"])
	}
	if !strings.Contains(got["JAVSP_WEB_SKIP_REASONS"], "已熔断<test>") {
		t.Errorf("skip reasons should preserve UTF-8 without HTML escaping: %q", got["JAVSP_WEB_SKIP_REASONS"])
	}
}

func TestParseYAMLAnchorsAliasesMergeAndOrder(t *testing.T) {
	source := `
# comment
defaults: &defaults
  timeout: 30
  retry: 2
scanner:
  <<: *defaults
  input_directory: /media
  input_files: [a.mkv, "b c.mkv"]
  manual: false
crawler:
  selection:
    normal: [javlib, javdb]
  flags:
    - name: one
      enabled: true
`
	value, err := ParseYAML(source)
	if err != nil {
		t.Fatalf("ParseYAML error: %v", err)
	}
	root, ok := value.(*OrderedMap)
	if !ok {
		t.Fatalf("root type = %T", value)
	}
	if strings.Join(root.Keys, ",") != "defaults,scanner,crawler" {
		t.Fatalf("root keys order = %v", root.Keys)
	}
	scannerVal, _ := root.Get("scanner")
	scanner := scannerVal.(*OrderedMap)
	if strings.Join(scanner.Keys, ",") != "timeout,retry,input_directory,input_files,manual" {
		t.Fatalf("merged keys order = %v", scanner.Keys)
	}
	if timeout, _ := scanner.Get("timeout"); timeout != 30 {
		t.Fatalf("merged timeout = %#v", timeout)
	}
	filesVal, _ := scanner.Get("input_files")
	files := filesVal.([]any)
	if len(files) != 2 || files[1] != "b c.mkv" {
		t.Fatalf("flow list = %#v", files)
	}
	if manual, _ := scanner.Get("manual"); manual != false {
		t.Fatalf("manual = %#v", manual)
	}
	// Round trip through emitter preserves order.
	emitted := FormatConfigYAML(root)
	reparsed, err := ParseConfigYAML(emitted)
	if err != nil {
		t.Fatalf("reparse error: %v\n%s", err, emitted)
	}
	if strings.Join(reparsed.Keys, ",") != "defaults,scanner,crawler" {
		t.Fatalf("round trip keys = %v\n%s", reparsed.Keys, emitted)
	}
	if !strings.Contains(emitted, "defaults:") || !strings.Contains(emitted, "crawler:") {
		t.Fatalf("emitted YAML missing sections:\n%s", emitted)
	}
}

func TestYAMLParseErrorCoordinatesMessage(t *testing.T) {
	_, err := ParseYAML("scanner:\n\tinput_directory: /x\n")
	if err == nil {
		t.Fatal("expected tab indentation error")
	}
	msg := YAMLErrorMessage(err, "scanner")
	if !strings.Contains(msg, "扫描器的 YAML 格式错误") || !strings.Contains(msg, "第 2 行") || !strings.Contains(msg, "列") {
		t.Fatalf("unexpected message: %q", msg)
	}
	if strings.Contains(msg, "input_directory") {
		t.Fatalf("message must not echo source excerpt: %q", msg)
	}
}

func TestMergeConfigSemantics(t *testing.T) {
	base, _ := ParseConfigYAML("scanner:\n  manual: true\n  nested:\n    a: 1\n    b: 2\nnetwork:\n  retry: 3\n")
	override, _ := ParseConfigYAML("scanner:\n  manual: false\n  nested:\n    b: 0\n  input_files: []\nnetwork: null\n")
	merged := MergeConfig(base, override)
	scanner, _ := merged.Get("scanner")
	sm := scanner.(*OrderedMap)
	if v, _ := sm.Get("manual"); v != false {
		t.Errorf("false must override true: %#v", v)
	}
	nestedVal, _ := sm.Get("nested")
	nested := nestedVal.(*OrderedMap)
	if v, _ := nested.Get("a"); v != 1 {
		t.Errorf("nested merge lost a: %#v", v)
	}
	if v, _ := nested.Get("b"); v != 0 {
		t.Errorf("falsey 0 must override: %#v", v)
	}
	if v, _ := sm.Get("input_files"); len(v.([]any)) != 0 {
		t.Errorf("empty list must replace: %#v", v)
	}
	if v, _ := merged.Get("network"); v != nil {
		t.Errorf("nil must override mapping: %#v", v)
	}
	// Inputs untouched.
	orig, _ := base.Get("scanner")
	if v, _ := orig.(*OrderedMap).Get("manual"); v != true {
		t.Errorf("base mutated")
	}
}

func TestMigrateTranslationEngines(t *testing.T) {
	input, _ := ParseConfigYAML("translator:\n  engine:\n    name: openai\n    api_key: x\n")
	out := MigrateTranslationEngines(input).(*OrderedMap)
	tr, _ := out.Get("translator")
	engines, _ := tr.(*OrderedMap).Get("translation_engines")
	list := engines.([]any)
	if len(list) != 1 {
		t.Fatalf("engines = %#v", engines)
	}
	noTranslator, _ := ParseConfigYAML("crawler: {}\n")
	out2 := MigrateTranslationEngines(noTranslator).(*OrderedMap)
	tr2, _ := out2.Get("translator")
	if v, ok := tr2.(*OrderedMap).Get("translation_engines"); !ok || len(v.([]any)) != 0 {
		t.Fatalf("legacy preset without translator should become disabled: %#v", tr2)
	}
}

func TestValidationMessageContract(t *testing.T) {
	cases := []struct {
		err  ValidationError
		want string
	}{
		{ValidationError{Type: "missing", Loc: []any{"scanner", "input_directory"}}, "此项不能为空"},
		{ValidationError{Type: "int_parsing", Loc: []any{"network", "retry"}}, "请输入整数"},
		{ValidationError{Type: "bool_type", Loc: []any{"crawler", "hardworking"}}, "请选择是或否；配置文件中填写 true 或 false"},
		{ValidationError{Type: "url_parsing", Loc: []any{"network", "proxy_server"}}, "请输入完整的网址，例如 http://127.0.0.1:7890 或 socks5://127.0.0.1:7890"},
		{ValidationError{Type: "greater_than", Loc: []any{"network", "retry"}, Ctx: map[string]any{"gt": 0}}, "请输入大于 0 的数字"},
		{ValidationError{Type: "string_too_long", Loc: []any{"x"}, Ctx: map[string]any{"max_length": 40}}, "最多填写 40 个字符"},
		{ValidationError{Type: "value_error", Loc: []any{"crawler", "media_types"}, Msg: "Value error, 必须且只能保留一个兜底影片分类"}, "必须且只能保留一个兜底影片分类"},
		{ValidationError{Type: "value_error", Loc: []any{"crawler", "media_types"}, Msg: "Value error, secret value"}, "影片分类规则无效，请检查文件名识别规则和番号格式"},
		{ValidationError{Type: "value_error", Loc: []any{"scanner", "timeout"}}, "请填写有效时长，例如 PT10S 表示 10 秒、PT1M 表示 1 分钟"},
		{ValidationError{Type: "union_tag_invalid", Loc: []any{"translator", "engine"}}, "不支持此引擎，请选择列表中的引擎"},
		{ValidationError{Type: "unknown_type", Loc: []any{"x"}}, "填写内容不符合要求，请检查此项的格式和取值"},
	}
	for _, tc := range cases {
		if got := ValidationMessage(tc.err); got != tc.want {
			t.Errorf("ValidationMessage(%s) = %q, want %q", tc.err.Type, got, tc.want)
		}
	}
	text := FormatValidationErrors([]ValidationError{
		{Type: "missing", Loc: []any{"scanner", "input_directory"}},
		{Type: "string_too_long", Loc: []any{"custom_field"}, Ctx: map[string]any{"max_length": 3}},
	}, nil)
	want := "扫描器 / 扫描目录：此项不能为空; 自定义配置项：最多填写 3 个字符"
	if text != want {
		t.Fatalf("FormatValidationErrors = %q, want %q", text, want)
	}
}

func TestMinimumSizeBytes(t *testing.T) {
	cases := map[any]int{0: 0, 1024: 1024, "232MiB": 232 * 1024 * 1024, "1GB": 1000 * 1000 * 1000, "512": 512}
	for input, want := range cases {
		got, err := MinimumSizeBytes(input)
		if err != nil || got != want {
			t.Errorf("MinimumSizeBytes(%v) = %d, %v; want %d", input, got, err, want)
		}
	}
	if _, err := MinimumSizeBytes("abc"); err == nil {
		t.Error("expected invalid size error")
	}
}

func TestBuildTaskConfigOverridesScanner(t *testing.T) {
	snapshot, _ := ParseConfigYAML("scanner:\n  manual: true\n  skip_nfo_dir: true\n  input_directory: /old\nother:\n  x: 1\n")
	out := BuildTaskConfig(snapshot, "/new", []string{"/new/a.mkv"})
	scannerVal, _ := out.Get("scanner")
	scanner := scannerVal.(*OrderedMap)
	if v, _ := scanner.Get("manual"); v != false {
		t.Errorf("manual = %#v", v)
	}
	if v, _ := scanner.Get("skip_nfo_dir"); v != false {
		t.Errorf("skip_nfo_dir = %#v", v)
	}
	if v, _ := scanner.Get("input_directory"); v != "/new" {
		t.Errorf("input_directory = %#v", v)
	}
	if files, _ := scanner.Get("input_files"); len(files.([]any)) != 1 {
		t.Errorf("input_files = %#v", files)
	}
	// Original snapshot untouched.
	orig, _ := snapshot.Get("scanner")
	if v, _ := orig.(*OrderedMap).Get("manual"); v != true {
		t.Errorf("snapshot mutated")
	}
}

func TestWriteTaskConfigFile(t *testing.T) {
	dir := t.TempDir()
	cfg, _ := ParseConfigYAML("scanner:\n  input_directory: /x\n")
	path, err := WriteTaskConfig(dir, "abc123", cfg)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	reparsed, err := ParseConfigYAML(string(data))
	if err != nil {
		t.Fatalf("written yaml invalid: %v\n%s", err, data)
	}
	if scanner, _ := reparsed.Get("scanner"); scanner == nil {
		t.Fatal("missing scanner section")
	}
}

func TestBuildEnvNoBackfillOmittedAndJSONRoundTrip(t *testing.T) {
	paths := DefaultTaskPaths(t.TempDir())
	env := BuildEnv(SpawnEnv{Paths: paths, BaseEnv: []string{}})
	got := map[string]string{}
	for _, entry := range env {
		if i := strings.IndexByte(entry, '='); i > 0 {
			got[entry[:i]] = entry[i+1:]
		}
	}
	if _, ok := got["JAVSP_BACKFILL"]; ok {
		t.Fatal("JAVSP_BACKFILL must be omitted when nil")
	}
	var disabled []string
	if err := json.Unmarshal([]byte(got["JAVSP_WEB_DISABLED_BUILT_INS"]), &disabled); err != nil {
		t.Fatalf("disabled builtins not JSON: %v", err)
	}
}
