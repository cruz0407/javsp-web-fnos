package crawlone

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"javsp-go/internal/crawlkit"
	"javsp-go/internal/provider"
)

func TestExtractScanID(t *testing.T) {
	cases := []struct{ stem, want string }{
		{"ABC-001", "ABC-001"},
		{"ABC_001", "ABC-001"},
		{"ABP123", "ABP-123"},
		{"300MIUM-123", "300MIUM-123"},
		{"200GANA-456", "200GANA-456"},
		{"FC2-PPV-1234567", "FC2-1234567"},
		{"FC2PPV1234567", "FC2-1234567"},
		{"FC2-1234567", "FC2-1234567"},
		{"HHD800.COM@ABC-001", "ABC-001"},
		{"IPX-177-CD2", "IPX-177"},
		{"MOVIE", ""},
		{"", ""},
	}
	for _, tc := range cases {
		if got := extractScanID(tc.stem); got != tc.want {
			t.Errorf("extractScanID(%q) = %q, want %q", tc.stem, got, tc.want)
		}
	}
}

// writeScanConfig writes a minimal task config YAML for the scan subset.
func writeScanConfig(t *testing.T, dir, input string, extra string) string {
	t.Helper()
	content := fmt.Sprintf(`scanner:
  input_directory: %q
  filename_extensions:
    - .mp4
  minimum_size: 5
network:
  retry: 1
  timeout: PT5S
crawler:
  selection:
    normal:
      - fake
  required_keys:
    - title
%s`, input, extra)
	path := filepath.Join(dir, "task.yml")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestScanInputMoviesSubset(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, size int) string {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, bytes.Repeat([]byte("x"), size), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	write("ABC-001.mp4", 10)
	write("ABC-001-CD2.mp4", 10)
	write("TINY-001.mp4", 1) // below minimum_size
	write("XYZ-999.mkv", 10) // extension filtered
	write("UPLOADER@DEF-100.mp4", 10)
	write(".javsp-txn-abc/HID-001.mp4", 10) // transaction dir skipped
	write("NOID.mp4", 10)                  // unrecognized -> warning
	cfgPath := writeScanConfig(t, dir, dir, `  ignored_id_pattern:
    - "^UPLOADER@"
`)
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	view, err := crawlkit.LoadConfigView(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	movies, warnings, err := scanInputMovies(view)
	if err != nil {
		t.Fatalf("scanInputMovies: %v", err)
	}
	if len(movies) != 2 {
		t.Fatalf("movies = %+v, want ABC-001 (2 parts) + DEF-100", movies)
	}
	if movies[0].DVDID != "ABC-001" || len(movies[0].Files) != 2 {
		t.Fatalf("multipart grouping = %+v", movies[0])
	}
	if movies[1].DVDID != "DEF-100" {
		t.Fatalf("ignored_id_pattern strip = %+v", movies[1])
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "NOID.mp4") {
		t.Fatalf("warnings = %v", warnings)
	}
}

func TestCompareShadowFields(t *testing.T) {
	info := provider.NewMovieInfo("ABC-001")
	info.Title = provider.StrPtr("标题")
	info.Genre = []string{"B"}
	info.GenreNorm = []string{"A"}
	info.FieldSources = map[string][]string{"title": {"fake"}}

	python := map[string]any{
		"dvdid": "ABC-001", "title": "标题", "actress": []any{},
		"director": nil, "producer": nil, "publisher": nil, "publish_date": nil,
		"series": nil, "field_sources": map[string]any{"title": []any{"fake"}},
		"plot": nil, "score": nil, "duration": nil, "genre": []any{"A"},
	}
	if diffs := compareShadowFields(python, info); len(diffs) != 0 {
		t.Fatalf("identical fields produced diffs: %+v", diffs)
	}
	// genre_norm preference: python genre ["B"] must diff against norm ["A"].
	python["genre"] = []any{"B"}
	diffs := compareShadowFields(python, info)
	if len(diffs) != 1 || diffs[0].Field != "genre" {
		t.Fatalf("genre_norm preference diffs = %+v", diffs)
	}
	// title mismatch surfaces both sides.
	python["genre"] = []any{"A"}
	python["title"] = "别的标题"
	diffs = compareShadowFields(python, info)
	if len(diffs) != 1 || diffs[0].Field != "title" || diffs[0].Python != "别的标题" || diffs[0].Go != "标题" {
		t.Fatalf("title diffs = %+v", diffs)
	}
	// Go nil actress normalizes to [] (Python always emits `actress or []`).
	python["title"] = "标题"
	python["actress"] = []any{}
	if diffs := compareShadowFields(python, info); len(diffs) != 0 {
		t.Fatalf("actress empty-list normalization diffs = %+v", diffs)
	}
	// A null python actress is a real diff: Python never emits null there.
	python["actress"] = nil
	if diffs := compareShadowFields(python, info); len(diffs) != 1 || diffs[0].Field != "actress" {
		t.Fatalf("null actress must diff: %+v", diffs)
	}
}

// fakeRunRegistry builds a one-provider registry for the e2e flows.
func fakeRunRegistry(t *testing.T, title string, parseErr error) *provider.Registry {
	t.Helper()
	registry := provider.NewRegistry()
	if err := registry.RegisterProvider(&fakeProvider{name: "fake", err: parseErr, title: title}); err != nil {
		t.Fatal(err)
	}
	return registry
}

func runProviderArgs(t *testing.T, engine, cfgPath, taskID, dataDir, vendorDir string, opts ProviderOptions, stdout, stderr *bytes.Buffer) int {
	t.Helper()
	t.Setenv("JAVSP_PROGRESS", "1")
	return RunProviderWithOptions(context.Background(),
		[]string{"--engine", engine, "--config", cfgPath, "--task-id", taskID,
			"--data-dir", dataDir, "--vendor-dir", vendorDir},
		stdout, stderr, opts)
}

func TestProviderRunGoEngine(t *testing.T) {
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	vendorDir := filepath.Join(dir, "vendor")
	input := filepath.Join(dir, "ABC-001.mp4")
	if err := os.WriteFile(input, bytes.Repeat([]byte("x"), 16), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgPath := writeScanConfig(t, dir, input, "")
	var stdout, stderr bytes.Buffer
	code := runProviderArgs(t, "go", cfgPath, "t1", dataDir, vendorDir,
		ProviderOptions{Registry: fakeRunRegistry(t, "", nil)}, &stdout, &stderr)
	if code != ExitOK {
		t.Fatalf("exit = %d stderr=%s", code, stderr.String())
	}
	out := stdout.String()
	for _, want := range []string{
		`"stage":"scan"`, `"stage":"movie"`, `"stage":"metadata"`,
		`"title":"调试标题"`, `"stage":"task"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout missing %s:\n%s", want, out)
		}
	}
	// The crawl-only scope notice is honest about P4.
	if !strings.Contains(out, "仅覆盖抓取阶段") {
		t.Errorf("missing crawl-only scope notice:\n%s", out)
	}
	raw, err := os.ReadFile(filepath.Join(dataDir, "task-logs", "t1.go.json"))
	if err != nil {
		t.Fatalf("go diagnostics: %v", err)
	}
	var diag struct {
		TaskID string `json:"task_id"`
		Engine string `json:"engine"`
		Movies []struct {
			DVDID   string         `json:"dvdid"`
			Sources []string       `json:"sources"`
			Info    map[string]any `json:"info"`
			Error   string         `json:"error"`
		} `json:"movies"`
	}
	if err := json.Unmarshal(raw, &diag); err != nil {
		t.Fatal(err)
	}
	if diag.TaskID != "t1" || diag.Engine != "go" || len(diag.Movies) != 1 {
		t.Fatalf("diagnostics = %s", raw)
	}
	movie := diag.Movies[0]
	if movie.DVDID != "ABC-001" || movie.Error != "" || movie.Info["title"] != "调试标题" {
		t.Fatalf("movie entry = %+v", movie)
	}
	if len(movie.Sources) != 1 || movie.Sources[0] != "fake" {
		t.Fatalf("sources = %v", movie.Sources)
	}
}

func TestProviderRunGoEngineNoSources(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "ABC-001.mp4")
	if err := os.WriteFile(input, bytes.Repeat([]byte("x"), 16), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgPath := writeScanConfig(t, dir, input, "")
	var stdout, stderr bytes.Buffer
	code := runProviderArgs(t, "go", cfgPath, "t2", filepath.Join(dir, "data"), filepath.Join(dir, "vendor"),
		ProviderOptions{Registry: provider.NewRegistry()}, &stdout, &stderr)
	if code != ExitFailure {
		t.Fatalf("exit = %d, want failure (stderr=%s)", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "个抓取器均未获取到影片信息") {
		t.Fatalf("stderr = %s", stderr.String())
	}
}

// TestProviderRunDisabledBuiltIns proves the per-site disabled semantics flow
// through MigrateSelection into the Go round (fake disabled -> no sources).
func TestProviderRunDisabledBuiltIns(t *testing.T) {
	t.Setenv("JAVSP_WEB_DISABLED_BUILT_INS", `["fake"]`)
	dir := t.TempDir()
	input := filepath.Join(dir, "ABC-001.mp4")
	if err := os.WriteFile(input, bytes.Repeat([]byte("x"), 16), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgPath := writeScanConfig(t, dir, input, "")
	var stdout, stderr bytes.Buffer
	code := runProviderArgs(t, "go", cfgPath, "t3", filepath.Join(dir, "data"), filepath.Join(dir, "vendor"),
		ProviderOptions{Registry: fakeRunRegistry(t, "", nil)}, &stdout, &stderr)
	if code != ExitFailure || !strings.Contains(stderr.String(), "个抓取器均未获取到影片信息") {
		t.Fatalf("disabled provider must be dropped: exit=%d stderr=%s", code, stderr.String())
	}
}

// TestProviderRunSourceChoicesCustom proves SOURCE_CHOICES=custom keeps its
// meaning: custom .py sources are unavailable in the Go engine (plan §4), so
// the name is dropped instead of silently running the built-in.
func TestProviderRunSourceChoicesCustom(t *testing.T) {
	t.Setenv("JAVSP_WEB_SOURCE_CHOICES", `{"fake":"custom"}`)
	dir := t.TempDir()
	input := filepath.Join(dir, "ABC-001.mp4")
	if err := os.WriteFile(input, bytes.Repeat([]byte("x"), 16), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgPath := writeScanConfig(t, dir, input, "")
	var stdout, stderr bytes.Buffer
	code := runProviderArgs(t, "go", cfgPath, "t4", filepath.Join(dir, "data"), filepath.Join(dir, "vendor"),
		ProviderOptions{Registry: fakeRunRegistry(t, "", nil)}, &stdout, &stderr)
	if code != ExitFailure || !strings.Contains(stderr.String(), "个抓取器均未获取到影片信息") {
		t.Fatalf("custom choice must not run the built-in: exit=%d stderr=%s", code, stderr.String())
	}
}

// shadowPythonOutput replays a recorded Python event stream through the tap.
func shadowPythonOutput(lines []string, exitCode int) func(context.Context, string, io.Writer) (int, error) {
	return func(_ context.Context, _ string, output io.Writer) (int, error) {
		for _, line := range lines {
			if _, err := io.WriteString(output, line+"\n"); err != nil {
				return 1, err
			}
		}
		return exitCode, nil
	}
}

func TestProviderRunShadowMismatch(t *testing.T) {
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	input := filepath.Join(dir, "ABC-001.mp4")
	if err := os.WriteFile(input, bytes.Repeat([]byte("x"), 16), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgPath := writeScanConfig(t, dir, input, "")
	pythonLines := []string{
		`JAVSP_PROGRESS {"stage":"scan","status":"completed","total":1}`,
		`JAVSP_PROGRESS {"stage":"metadata","dvdid":"ABC-001"}`,
		`JAVSP_PROGRESS {"stage":"crawler","name":"javsp.web.fake","status":"success","dvdid":"ABC-001","title":"Python标题","url":null}`,
		`JAVSP_PROGRESS {"stage":"metadata","dvdid":"ABC-001","title":"Python标题","actress":[],"director":null,"producer":null,"publisher":null,"publish_date":null,"series":null,"field_sources":{},"plot":null,"score":null,"duration":null,"genre":null}`,
		`JAVSP_PROGRESS {"stage":"task","status":"completed","total":1}`,
	}
	var stdout, stderr bytes.Buffer
	code := runProviderArgs(t, "shadow", cfgPath, "t5", dataDir, filepath.Join(dir, "vendor"),
		ProviderOptions{
			Registry:    fakeRunRegistry(t, "", nil),
			PythonSpawn: shadowPythonOutput(pythonLines, 0),
		}, &stdout, &stderr)
	if code != ExitOK {
		t.Fatalf("shadow must adopt python exit 0, got %d (stderr=%s)", code, stderr.String())
	}
	out := stdout.String()
	// Python output forwarded verbatim.
	for _, line := range pythonLines {
		if !strings.Contains(out, line) {
			t.Errorf("python line not forwarded: %s", line)
		}
	}
	// The silent Go runner must not leak crawler events into the adopted stream.
	if strings.Contains(out, `"name":"javsp.web.fake","status":"running"`) {
		t.Errorf("Go runner events leaked into shadow stdout:\n%s", out)
	}
	if !strings.Contains(out, "影子对照完成") {
		t.Errorf("missing shadow summary notice:\n%s", out)
	}
	raw, err := os.ReadFile(filepath.Join(dataDir, "task-logs", "t5.shadow.json"))
	if err != nil {
		t.Fatalf("shadow diagnostics: %v", err)
	}
	var diag struct {
		Engine  string `json:"engine"`
		Adopted string `json:"adopted"`
		Movies  []struct {
			DVDID   string `json:"dvdid"`
			Match   bool   `json:"match"`
			GoError string `json:"go_error"`
			Diffs   []struct {
				Field string `json:"field"`
			} `json:"diffs"`
		} `json:"movies"`
		Summary map[string]int `json:"summary"`
	}
	if err := json.Unmarshal(raw, &diag); err != nil {
		t.Fatal(err)
	}
	if diag.Engine != "shadow" || diag.Adopted != "python" || len(diag.Movies) != 1 {
		t.Fatalf("diagnostics = %s", raw)
	}
	movie := diag.Movies[0]
	if movie.Match || movie.GoError != "" {
		t.Fatalf("expected mismatch without go error: %+v", movie)
	}
	fields := map[string]bool{}
	for _, diff := range movie.Diffs {
		fields[diff.Field] = true
	}
	if !fields["title"] || !fields["field_sources"] {
		t.Fatalf("diffs must cover title + field_sources: %+v", movie.Diffs)
	}
	if diag.Summary["mismatched"] != 1 || diag.Summary["matched"] != 0 {
		t.Fatalf("summary = %v", diag.Summary)
	}
}

// TestProviderRunShadowMatch runs the Go engine first, then replays its exact
// aggregate as the Python final metadata event: the comparison must be clean.
func TestProviderRunShadowMatch(t *testing.T) {
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	input := filepath.Join(dir, "ABC-001.mp4")
	if err := os.WriteFile(input, bytes.Repeat([]byte("x"), 16), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgPath := writeScanConfig(t, dir, input, "")
	registry := fakeRunRegistry(t, "", nil)
	var goOut, goErr bytes.Buffer
	if code := runProviderArgs(t, "go", cfgPath, "m1", dataDir, filepath.Join(dir, "vendor"),
		ProviderOptions{Registry: registry}, &goOut, &goErr); code != ExitOK {
		t.Fatalf("go engine exit=%d stderr=%s", code, goErr.String())
	}
	raw, err := os.ReadFile(filepath.Join(dataDir, "task-logs", "m1.go.json"))
	if err != nil {
		t.Fatal(err)
	}
	var goDiag struct {
		Movies []struct {
			Info map[string]any `json:"info"`
		} `json:"movies"`
	}
	if err := json.Unmarshal(raw, &goDiag); err != nil {
		t.Fatal(err)
	}
	info := goDiag.Movies[0].Info
	genre := info["genre_norm"]
	if genre == nil {
		genre = info["genre"]
	}
	// Python emits `actress or []` (never null) in the final metadata event.
	actress := info["actress"]
	if actress == nil {
		actress = []any{}
	}
	final := map[string]any{
		"stage": "metadata", "dvdid": info["dvdid"], "title": info["title"],
		"actress": actress, "director": info["director"], "producer": info["producer"],
		"publisher": info["publisher"], "publish_date": info["publish_date"], "series": info["serial"],
		"field_sources": info["field_sources"], "plot": info["plot"], "score": info["score"],
		"duration": info["duration"], "genre": genre,
	}
	finalJSON, _ := json.Marshal(final)
	pythonLines := []string{
		`JAVSP_PROGRESS {"stage":"metadata","dvdid":"ABC-001"}`,
		"JAVSP_PROGRESS " + string(finalJSON),
	}
	var stdout, stderr bytes.Buffer
	code := runProviderArgs(t, "shadow", cfgPath, "m2", dataDir, filepath.Join(dir, "vendor"),
		ProviderOptions{Registry: registry, PythonSpawn: shadowPythonOutput(pythonLines, 0)}, &stdout, &stderr)
	if code != ExitOK {
		t.Fatalf("shadow exit=%d stderr=%s", code, stderr.String())
	}
	shadowRaw, err := os.ReadFile(filepath.Join(dataDir, "task-logs", "m2.shadow.json"))
	if err != nil {
		t.Fatal(err)
	}
	var diag struct {
		Movies []struct {
			Match bool `json:"match"`
			Diffs []struct {
				Field string `json:"field"`
			} `json:"diffs"`
		} `json:"movies"`
		Summary map[string]int `json:"summary"`
	}
	if err := json.Unmarshal(shadowRaw, &diag); err != nil {
		t.Fatal(err)
	}
	if len(diag.Movies) != 1 || !diag.Movies[0].Match {
		t.Fatalf("identical aggregate must match: %s", shadowRaw)
	}
	if diag.Summary["matched"] != 1 {
		t.Fatalf("summary = %v", diag.Summary)
	}
}

// TestProviderRunShadowAdoptsPythonExitCode proves Go failures and Go results
// never change the adopted outcome (不采用 Go).
func TestProviderRunShadowAdoptsPythonExitCode(t *testing.T) {
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	input := filepath.Join(dir, "ABC-001.mp4")
	if err := os.WriteFile(input, bytes.Repeat([]byte("x"), 16), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgPath := writeScanConfig(t, dir, input, "")
	pythonLines := []string{
		`JAVSP_PROGRESS {"stage":"metadata","dvdid":"ABC-001"}`,
		`JAVSP_PROGRESS {"stage":"metadata","dvdid":"ABC-001","title":"Python标题","actress":[],"director":null,"producer":null,"publisher":null,"publish_date":null,"series":null,"field_sources":{},"plot":null,"score":null,"duration":null,"genre":null}`,
	}
	var stdout, stderr bytes.Buffer
	code := runProviderArgs(t, "shadow", cfgPath, "t6", dataDir, filepath.Join(dir, "vendor"),
		ProviderOptions{
			Registry:    fakeRunRegistry(t, "", provider.BlockedError("fake", "站点拒绝访问")),
			PythonSpawn: shadowPythonOutput(pythonLines, 3),
		}, &stdout, &stderr)
	if code != 3 {
		t.Fatalf("shadow must adopt python exit 3 even when Go fails, got %d", code)
	}
	raw, err := os.ReadFile(filepath.Join(dataDir, "task-logs", "t6.shadow.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"go_error"`) || !strings.Contains(string(raw), `"python_exit_code": 3`) {
		t.Fatalf("diagnostics must record the Go failure and python exit: %s", raw)
	}
}

func TestProviderRunUsage(t *testing.T) {
	var stdout, stderr bytes.Buffer
	for _, args := range [][]string{
		{},
		{"--engine", "python", "--config", "x.yml"},
		{"--engine", "go"},
		{"--engine", "bogus", "--config", "x.yml"},
	} {
		stdout.Reset()
		stderr.Reset()
		if code := RunProviderWithOptions(context.Background(), args, &stdout, &stderr, ProviderOptions{}); code != ExitUsage {
			t.Fatalf("args %v exit=%d, want usage", args, code)
		}
	}
}