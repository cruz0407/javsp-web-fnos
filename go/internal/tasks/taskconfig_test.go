package tasks

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const vendorConfigFixture = `scanner:
  input_directory: null
  manual: yes
  skip_nfo_dir: yes
  minimum_size: 10B
  only_match_media_types: no
  strm_ignore_minimum_size: false
network:
  retry: 3
  timeout: PT10S
crawler:
  selection:
    normal: [javlib, jabusfix]
  required_keys: [cover, title]
translator:
  ai_enabled: false
  engine: null
  translation_engines:
    - name: google
    - name: mymemory
copywriting:
  fetch: false
  copy_crawlers: [dmm, jav321]
  translate: false
`

func setupTaskConfigDirs(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	vendorDir := filepath.Join(root, "vendor", "JavSP")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(vendorDir, "javsp", "web"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeMovieText(t, filepath.Join(vendorDir, FileConfig), vendorConfigFixture)
	return dataDir, vendorDir
}

func TestMergeConfigAndMigrateTranslationEngines(t *testing.T) {
	base := map[string]any{
		"scanner": map[string]any{"manual": true, "minimum_size": "10B"},
		"copywriting": map[string]any{
			"fetch": false, "translate": false, "copy_crawlers": []any{"dmm", "jav321"},
		},
		"network": map[string]any{"retry": 3},
		"list":    []any{1, 2},
	}
	override := map[string]any{
		"scanner":     map[string]any{"minimum_size": "20B"},
		"copywriting": map[string]any{"fetch": true},
		"network":     "replaced",
		"list":        []any{9},
		"extra":       map[string]any{"new": true},
	}
	merged := MergeConfig(base, override)
	scanner := merged["scanner"].(map[string]any)
	if scanner["manual"] != true || scanner["minimum_size"] != "20B" {
		t.Fatalf("scanner merge=%v", scanner)
	}
	copywriting := merged["copywriting"].(map[string]any)
	if copywriting["fetch"] != true || copywriting["translate"] != false {
		t.Fatalf("copywriting merge=%v", copywriting)
	}
	if got := ToStrings(copywriting["copy_crawlers"]); !reflect.DeepEqual(got, []string{"dmm", "jav321"}) {
		t.Fatalf("copy_crawlers=%v", copywriting["copy_crawlers"])
	}
	if merged["network"] != "replaced" || !reflect.DeepEqual(merged["list"], []any{9}) {
		t.Fatalf("non-dict override=%v", merged)
	}
	if merged["extra"].(map[string]any)["new"] != true {
		t.Fatalf("extra merge=%v", merged["extra"])
	}
	// Inputs must not be mutated.
	if base["scanner"].(map[string]any)["minimum_size"] != "10B" || base["copywriting"].(map[string]any)["fetch"] != false {
		t.Fatalf("base mutated: %v", base)
	}
	if _, exists := base["extra"]; exists {
		t.Fatalf("base gained override key: %v", base)
	}

	// Migration: missing translator -> empty engine list.
	migrated := MigrateTranslationEngines(map[string]any{"network": map[string]any{"retry": 1}})
	translator := migrated["translator"].(map[string]any)
	if engines, ok := translator["translation_engines"].([]any); !ok || len(engines) != 0 {
		t.Fatalf("missing translator migrated=%v", migrated)
	}
	// Legacy single engine -> one-item chain.
	legacy := MigrateTranslationEngines(map[string]any{"translator": map[string]any{"engine": map[string]any{"name": "google"}}})
	engines := legacy["translator"].(map[string]any)["translation_engines"].([]any)
	if len(engines) != 1 || rawString(engines[0].(map[string]any), "name") != "google" {
		t.Fatalf("legacy engines=%v", engines)
	}
	// Empty engine dict -> empty chain.
	legacyEmpty := MigrateTranslationEngines(map[string]any{"translator": map[string]any{"engine": map[string]any{}}})
	if list := legacyEmpty["translator"].(map[string]any)["translation_engines"].([]any); len(list) != 0 {
		t.Fatalf("empty engine chain=%v", legacyEmpty)
	}
	// Existing translation_engines is left untouched.
	original := map[string]any{"translator": map[string]any{"translation_engines": []any{map[string]any{"name": "bing"}}}}
	same := MigrateTranslationEngines(original)
	if !reflect.DeepEqual(same["translator"], original["translator"]) {
		t.Fatalf("existing chain changed: %v", same)
	}
}

func TestYAML11BooleansAndPresetConfigDeepMerge(t *testing.T) {
	parsed, err := ParseYAMLConfig("a: yes\nb: no\nc: on\nd: off\ne: 'yes'\nf: \"no\"\ng: y\nh: ~\n")
	if err != nil {
		t.Fatal(err)
	}
	m := parsed.(map[string]any)
	if m["a"] != true || m["b"] != false || m["c"] != true || m["d"] != false {
		t.Fatalf("YAML 1.1 bools wrong: %v", m)
	}
	if m["e"] != "yes" || m["f"] != "no" || m["g"] != "y" {
		t.Fatalf("quoted/short scalars wrong: %v", m)
	}
	if m["h"] != nil {
		t.Fatalf("null wrong: %v", m["h"])
	}

	dataDir, vendorDir := setupTaskConfigDirs(t)
	// Local config overrides vendor network retry.
	writeMovieText(t, filepath.Join(dataDir, FileConfig), "network:\n  retry: 5\n")
	presets := []any{
		map[string]any{"id": "default", "name": "默认配置", "mode": "form", "form": map[string]any{}},
		map[string]any{"id": "old", "name": "旧预设", "mode": "form", "form": map[string]any{}},
		map[string]any{
			"id": "new", "name": "新预设", "mode": "form", "task_concurrency": 3,
			"form": map[string]any{
				"copywriting": map[string]any{"fetch": true, "translate": true},
				"translator": map[string]any{"translation_engines": []any{
					map[string]any{"name": "mymemory"}, map[string]any{"name": "google"},
				}},
			},
		},
		map[string]any{"id": "yaml-old", "name": "旧 YAML", "mode": "yaml", "content": "network:\n  retry: 4\n"},
		map[string]any{
			"id": "ordered", "name": "顺序", "mode": "form",
			"form": map[string]any{"copywriting": map[string]any{"fetch": true, "copy_crawlers": []any{"airavfix", "dmm", "jav321"}}},
		},
	}
	store := NewDataStore(dataDir)
	if err := store.WriteJSON(FilePresets, presets); err != nil {
		t.Fatal(err)
	}

	old, err := LoadPresetConfigData(dataDir, vendorDir, "old")
	if err != nil {
		t.Fatal(err)
	}
	if rawString(old.Preset, "name") != "旧预设" || old.PresetName("old") != "旧预设" {
		t.Fatalf("old preset=%v", old.Preset)
	}
	copywriting := MapValue(old.Config["copywriting"])
	if copywriting["fetch"] != false || copywriting["translate"] != false ||
		!reflect.DeepEqual(ToStrings(copywriting["copy_crawlers"]), []string{"dmm", "jav321"}) {
		t.Fatalf("old copywriting defaults=%v", copywriting)
	}
	if network := MapValue(old.Config["network"]); anyInt(network["retry"]) != 5 {
		t.Fatalf("local config override not merged: %v", network)
	}
	scanner := MapValue(old.Config["scanner"])
	if scanner["manual"] != true || scanner["skip_nfo_dir"] != true || scanner["only_match_media_types"] != false {
		t.Fatalf("vendor YAML 1.1 bools not merged: %v", scanner)
	}

	newPreset, err := LoadPresetConfigData(dataDir, vendorDir, "new")
	if err != nil {
		t.Fatal(err)
	}
	copywriting = MapValue(newPreset.Config["copywriting"])
	if copywriting["fetch"] != true || copywriting["translate"] != true ||
		!reflect.DeepEqual(ToStrings(copywriting["copy_crawlers"]), []string{"dmm", "jav321"}) {
		t.Fatalf("new copywriting merge=%v", copywriting)
	}
	if newPreset.TaskConcurrency() != 3 {
		t.Fatalf("task_concurrency=%d want 3", newPreset.TaskConcurrency())
	}
	engines := newPreset.Config["translator"].(map[string]any)["translation_engines"].([]any)
	if len(engines) != 2 || rawString(engines[0].(map[string]any), "name") != "mymemory" ||
		rawString(engines[1].(map[string]any), "name") != "google" {
		t.Fatalf("translator engines=%v", engines)
	}

	yamlOld, err := LoadPresetConfigData(dataDir, vendorDir, "yaml-old")
	if err != nil {
		t.Fatal(err)
	}
	if anyInt(MapValue(yamlOld.Config["network"])["retry"]) != 4 {
		t.Fatalf("yaml preset network=%v", yamlOld.Config["network"])
	}
	if cw := MapValue(yamlOld.Config["copywriting"]); cw["fetch"] != false || len(ToStrings(cw["copy_crawlers"])) != 2 {
		t.Fatalf("yaml preset copywriting defaults=%v", cw)
	}

	ordered, err := LoadPresetConfigData(dataDir, vendorDir, "ordered")
	if err != nil {
		t.Fatal(err)
	}
	if got := ToStrings(MapValue(ordered.Config["copywriting"])["copy_crawlers"]); !reflect.DeepEqual(got, []string{"airavfix", "dmm", "jav321"}) {
		t.Fatalf("copy crawler order=%v", got)
	}

	// Validation hook errors propagate.
	_, err = LoadPresetConfigDataWithOptions(PresetConfigOptions{
		DataDir: dataDir, VendorDir: vendorDir,
		Validate: func(map[string]any) error { return &ValueError{Message: "配置校验失败: boom"} },
	}, "new")
	if err == nil || err.Error() != "配置校验失败: boom" {
		t.Fatalf("validate hook err=%v", err)
	}
	// Invalid preset YAML reports the Chinese prefix.
	if err := store.WriteJSON(FilePresets, []any{map[string]any{"id": "bad", "name": "bad", "mode": "yaml", "content": "a: [unclosed"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadPresetConfigData(dataDir, vendorDir, "bad"); err == nil || !strings.Contains(err.Error(), "预设 YAML 格式错误:") {
		t.Fatalf("bad yaml preset err=%v", err)
	}
}

func TestSeedConfigAndPresetsWhenMissing(t *testing.T) {
	dataDir, vendorDir := setupTaskConfigDirs(t)
	snapshot, err := LoadPresetConfigData(dataDir, vendorDir, "default")
	if err != nil {
		t.Fatal(err)
	}
	if rawString(snapshot.Preset, "id") != "default" || rawString(snapshot.Preset, "name") != "默认配置" {
		t.Fatalf("seeded preset=%v", snapshot.Preset)
	}
	if _, err := os.Stat(filepath.Join(dataDir, FileConfig)); err != nil {
		t.Fatalf("seeded config.yml missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, FilePresets)); err != nil {
		t.Fatalf("seeded presets.json missing: %v", err)
	}
	if copywriting := MapValue(snapshot.Config["copywriting"]); copywriting["fetch"] != false {
		t.Fatalf("seeded config copywriting=%v", copywriting)
	}
}

func TestBuildTaskConfigAndCreateTask(t *testing.T) {
	dataDir, vendorDir := setupTaskConfigDirs(t)
	presets := []any{
		map[string]any{
			"id": "new", "name": "新预设", "mode": "form", "task_concurrency": 3,
			"form": map[string]any{
				"copywriting": map[string]any{"fetch": true, "translate": true},
				"translator": map[string]any{"translation_engines": []any{
					map[string]any{"name": "mymemory"}, map[string]any{"name": "google"},
				}},
			},
		},
	}
	store := NewDataStore(dataDir)
	if err := store.WriteJSON(FilePresets, presets); err != nil {
		t.Fatal(err)
	}
	snapshot, err := LoadPresetConfigData(dataDir, vendorDir, "new")
	if err != nil {
		t.Fatal(err)
	}
	// Snapshot must not be mutated by _build_task_config.
	beforeManual := MapValue(snapshot.Config["scanner"])["manual"]

	configPath, presetName, err := BuildTaskConfig(dataDir, vendorDir, "task-one", "/input/dir", "new", []string{"/a.mp4", "/b.mp4"}, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if presetName != "新预设" {
		t.Fatalf("presetName=%q", presetName)
	}
	wantPath := filepath.Join(AbsPath(dataDir), DirTaskConfig, "task-one.yml")
	if filepath.Clean(configPath) != filepath.Clean(wantPath) {
		t.Fatalf("config path=%q want %q", configPath, wantPath)
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseYAMLConfig(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	written := parsed.(map[string]any)
	scanner := written["scanner"].(map[string]any)
	if scanner["input_directory"] != "/input/dir" || scanner["manual"] != false || scanner["skip_nfo_dir"] != false {
		t.Fatalf("scanner=%v", scanner)
	}
	if got := ToStrings(scanner["input_files"]); !reflect.DeepEqual(got, []string{"/a.mp4", "/b.mp4"}) {
		t.Fatalf("scanner input_files=%v", scanner["input_files"])
	}
	copywriting := written["copywriting"].(map[string]any)
	if copywriting["fetch"] != true || copywriting["translate"] != true ||
		!reflect.DeepEqual(ToStrings(copywriting["copy_crawlers"]), []string{"dmm", "jav321"}) {
		t.Fatalf("written copywriting=%v", copywriting)
	}
	engines := written["translator"].(map[string]any)["translation_engines"].([]any)
	if len(engines) != 2 || rawString(engines[0].(map[string]any), "name") != "mymemory" {
		t.Fatalf("written translator=%v", written["translator"])
	}
	if MapValue(snapshot.Config["scanner"])["manual"] != beforeManual {
		t.Fatalf("snapshot mutated: %v", snapshot.Config["scanner"])
	}
	// nil input_files stays null in YAML.
	nilPath, _, err := BuildTaskConfig(dataDir, vendorDir, "task-nil", "/input/dir2", "new", nil, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	rawNil, _ := os.ReadFile(nilPath)
	parsedNil, _ := ParseYAMLConfig(string(rawNil))
	if scannerNil := parsedNil.(map[string]any)["scanner"].(map[string]any); scannerNil["input_files"] != nil {
		t.Fatalf("nil input_files=%v", scannerNil["input_files"])
	}

	// CreateTask: directory input with preset defaults.
	sourceDir := t.TempDir()
	task, err := CreateTask(sourceDir, CreateTaskOptions{DataDir: dataDir, VendorDir: vendorDir, PresetID: "new"})
	if err != nil {
		t.Fatal(err)
	}
	if task.ID() == "" || len(task.ID()) != 12 {
		t.Fatalf("task id=%q", task.ID())
	}
	if task.Status() != TaskQueued || task.String("preset_id") != "new" || task.String("preset_name") != "新预设" {
		t.Fatalf("task=%v", task)
	}
	if tc, _ := task.Int("task_concurrency"); tc != 3 {
		t.Fatalf("task_concurrency=%v", task["task_concurrency"])
	}
	if task.String("batch_id") != task.ID() || task.String("source") != "manual" || task["schedule_id"] != nil {
		t.Fatalf("task fields=%v", task)
	}
	if task.Bool("copywriting_translate") != true || !task.Bool("copywriting_enabled") {
		t.Fatalf("copywriting flags=%v", task)
	}
	if !reflect.DeepEqual(ToStrings(task["copy_crawlers"]), []string{"dmm", "jav321"}) {
		t.Fatalf("task copy_crawlers=%v", task["copy_crawlers"])
	}
	if logs := ToStrings(task["log_tail"]); len(logs) != 1 || !strings.HasPrefix(logs[0], "任务已排队: ") {
		t.Fatalf("task logs=%v", task["log_tail"])
	}
	createdConfig, err := os.ReadFile(task.String("config_path"))
	if err != nil {
		t.Fatal(err)
	}
	parsedCreated, err := ParseYAMLConfig(string(createdConfig))
	if err != nil {
		t.Fatal(err)
	}
	createdScanner := parsedCreated.(map[string]any)["scanner"].(map[string]any)
	if createdScanner["input_directory"] != AbsPath(sourceDir) || createdScanner["input_files"] != nil ||
		createdScanner["manual"] != false || createdScanner["skip_nfo_dir"] != false {
		t.Fatalf("created scanner=%v", createdScanner)
	}

	// CreateTask: file input enforces minimum_size and manifest.
	smallDir := t.TempDir()
	small := filepath.Join(smallDir, "ABC-123.mp4")
	writeMovieText(t, small, "12345")
	if _, err := CreateTask(small, CreateTaskOptions{DataDir: dataDir, VendorDir: vendorDir, PresetID: "new"}); err == nil ||
		!strings.Contains(err.Error(), "影片文件小于预设的最小匹配文件大小，未创建任务（至少 10 字节）") {
		t.Fatalf("small file err=%v", err)
	}
	large := filepath.Join(smallDir, "DEF-456.mp4")
	writeMovieText(t, large, strings.Repeat("x", 20))
	fileTask, err := CreateTask(large, CreateTaskOptions{
		DataDir: dataDir, VendorDir: vendorDir, PresetID: "new", Source: "schedule", ScheduleID: "sched-1",
		InputFiles: []string{large},
	})
	if err != nil {
		t.Fatal(err)
	}
	if size, _ := fileTask.Int("size_bytes"); size != 20 {
		t.Fatalf("size_bytes=%v", fileTask["size_bytes"])
	}
	if fileTask.String("source") != "schedule" || fileTask.String("schedule_id") != "sched-1" {
		t.Fatalf("source fields=%v", fileTask)
	}
	if !reflect.DeepEqual(ToStrings(fileTask["input_files"]), []string{AbsPath(large)}) {
		t.Fatalf("input_files=%v", fileTask["input_files"])
	}
	if _, err := CreateTask(filepath.Join(smallDir, "missing.mp4"), CreateTaskOptions{DataDir: dataDir, VendorDir: vendorDir, PresetID: "new"}); err == nil ||
		err.Error() != "输入路径不存在" {
		t.Fatalf("missing path err=%v", err)
	}
	if _, err := CreateTask(large, CreateTaskOptions{DataDir: dataDir, VendorDir: vendorDir, PresetID: "new", InputFiles: []string{filepath.Join(smallDir, "nope.mp4")}}); err == nil ||
		err.Error() != "分 P 文件不存在，请重新扫描目录" {
		t.Fatalf("missing part err=%v", err)
	}

	// DiscardPrepared removes only task-config files in the task-config folder.
	DiscardPrepared([]Task{task, fileTask}, dataDir)
	if _, err := os.Stat(task.String("config_path")); !os.IsNotExist(err) {
		t.Fatalf("discard left config: %v", err)
	}
	if _, err := os.Stat(fileTask.String("config_path")); !os.IsNotExist(err) {
		t.Fatalf("discard left fileTask config: %v", err)
	}
	if entries, _ := os.ReadDir(filepath.Join(AbsPath(dataDir), DirTaskConfig)); len(entries) != 2 {
		t.Fatalf("unexpected leftover config entries: %v", entries)
	}
	if err := CleanTaskConfigs(dataDir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(AbsPath(dataDir), DirTaskConfig)); !os.IsNotExist(err) {
		t.Fatalf("CleanTaskConfigs left dir: %v", err)
	}
}

func TestEffectiveCrawlerSelectionMigration(t *testing.T) {
	dataDir, vendorDir := setupTaskConfigDirs(t)
	webDir := filepath.Join(vendorDir, "javsp", "web")
	customDir := filepath.Join(dataDir, DirCrawlers)
	if err := os.MkdirAll(customDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"javlib.py", "javbus.py", "javdb.py", "jav321.py", "airav.py", "base.py"} {
		writeMovieText(t, filepath.Join(webDir, name), "def parse_data(movie): pass\n")
	}
	for _, name := range []string{"jav321fix.py", "jabusfix.py", "airavfix.py", "javdbfix.py"} {
		writeMovieText(t, filepath.Join(customDir, name), "def parse_data(movie): pass\n")
	}
	store := NewDataStore(dataDir)
	if err := store.WriteJSON(FilePresets, []any{map[string]any{
		"id": "legacy", "name": "Legacy", "mode": "yaml",
		"content": "crawler:\n  selection:\n    normal: [jav321, javlib, javbus, jabusfix, airav, javdb, javlib]\n",
	}}); err != nil {
		t.Fatal(err)
	}
	snapshot, err := LoadPresetConfigData(dataDir, vendorDir, "legacy")
	if err != nil {
		t.Fatal(err)
	}
	normal := ToStrings(MapValue(MapValue(snapshot.Config["crawler"])["selection"])["normal"])
	want := []string{"jav321fix", "javlib", "jabusfix", "airavfix", "javdbfix"}
	if !reflect.DeepEqual(normal, want) {
		t.Fatalf("migrated selection=%v want %v (warnings=%v)", normal, want, snapshot.Warnings)
	}

	// Retired replacement unavailable -> warning and skip.
	if err := store.WriteJSON(FilePresets, []any{map[string]any{
		"id": "warn", "name": "Warn", "mode": "yaml",
		"content": "crawler:\n  selection:\n    normal: [javdb]\n",
	}}); err != nil {
		t.Fatal(err)
	}
	// Remove replacement custom + built-in possibilities for javdbfix.
	writeMovieText(t, filepath.Join(customDir, "javdbfix.py"), "")
	if err := os.Remove(filepath.Join(customDir, "javdbfix.py")); err != nil {
		t.Fatal(err)
	}
	// Re-add an unrelated custom so the crawler tables remain non-empty.
	warned, err := LoadPresetConfigData(dataDir, vendorDir, "warn")
	if err != nil {
		t.Fatal(err)
	}
	normal = ToStrings(MapValue(MapValue(warned.Config["crawler"])["selection"])["normal"])
	if len(normal) != 0 {
		t.Fatalf("unavailable replacement kept: %v", normal)
	}
	foundWarning := false
	for _, warning := range warned.Warnings {
		if warning == "爬虫 javdb 已退役，替代来源 javdbfix 不可用，已跳过。" {
			foundWarning = true
		}
	}
	if !foundWarning {
		t.Fatalf("warnings=%v", warned.Warnings)
	}

	// Disabled built-ins are filtered.
	writeMovieText(t, filepath.Join(customDir, "jav321fix.py"), "def parse_data(movie): pass\n")
	if err := store.WriteJSON(FileCrawlerSettings, map[string]any{"disabled_built_ins": []any{"javlib"}}); err != nil {
		t.Fatal(err)
	}
	if err := store.WriteJSON(FilePresets, []any{map[string]any{
		"id": "disabled", "name": "Disabled", "mode": "yaml",
		"content": "crawler:\n  selection:\n    normal: [javlib, jav321fix]\n",
	}}); err != nil {
		t.Fatal(err)
	}
	disabled, err := LoadPresetConfigData(dataDir, vendorDir, "disabled")
	if err != nil {
		t.Fatal(err)
	}
	normal = ToStrings(MapValue(MapValue(disabled.Config["crawler"])["selection"])["normal"])
	if !reflect.DeepEqual(normal, []string{"jav321fix"}) {
		t.Fatalf("disabled selection=%v", normal)
	}
}

// Keep context import used for future preset options/tests.
var _ = context.Background

func TestPrepareTasksLoadsPresetAndWritesTaskConfig(t *testing.T) {
	ctx := context.Background()
	dataDir, vendorDir := setupTaskConfigDirs(t)
	store := NewDataStore(dataDir)
	if err := store.WriteJSON(FilePresets, []any{map[string]any{
		"id": "new", "name": "新预设", "mode": "form", "task_concurrency": 3,
		"form": map[string]any{
			"copywriting": map[string]any{"fetch": true, "translate": true},
			"translator": map[string]any{"translation_engines": []any{
				map[string]any{"name": "mymemory"}, map[string]any{"name": "google"},
			}},
		},
	}}); err != nil {
		t.Fatal(err)
	}
	media, err := OpenMediaIndex(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer media.Close()
	tasksStore, err := OpenTaskStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer tasksStore.Close()
	media.Tasks = tasksStore
	root := t.TempDir()
	video := makePrepareMovie(t, root, "ABC-123", "", false)
	result, err := PrepareTasks(ctx, PrepareOptions{
		InputDirectory: root, PresetID: "new", DataDir: dataDir, VendorDir: vendorDir,
		Media: media, Tasks: tasksStore,
	})
	if err != nil {
		t.Fatalf("PrepareTasks: %v", err)
	}
	if len(result.Prepared) != 1 {
		t.Fatalf("prepared=%d", len(result.Prepared))
	}
	task := result.Prepared[0]
	if tc, _ := task.Int("task_concurrency"); tc != 3 {
		t.Fatalf("task_concurrency=%v", task["task_concurrency"])
	}
	if task.String("preset_name") != "新预设" || task.String("config_path") == "" {
		t.Fatalf("task preset fields=%v", task)
	}
	raw, err := os.ReadFile(task.String("config_path"))
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseYAMLConfig(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	written := parsed.(map[string]any)
	scanner := written["scanner"].(map[string]any)
	if scanner["manual"] != false || scanner["skip_nfo_dir"] != false || scanner["input_directory"] != video {
		t.Fatalf("scanner=%v", scanner)
	}
	if got := ToStrings(scanner["input_files"]); !reflect.DeepEqual(got, []string{video}) {
		t.Fatalf("scanner.input_files=%v", scanner["input_files"])
	}
	copywriting := written["copywriting"].(map[string]any)
	if copywriting["fetch"] != true || copywriting["translate"] != true {
		t.Fatalf("copywriting=%v", copywriting)
	}
}
