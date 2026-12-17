package tasks

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Item 189 B11 regression: the Go task queue must hand `python -m javsp` the
// same environment Python's task runner does. Two parity gaps made real scrape
// tasks fail in CI:
//
//   - JAVSP_WEB_DISABLED_BUILT_INS became JSON `null` when
//     data/crawler-settings.json was missing or lacked disabled_built_ins,
//     and javsp's `set(json.loads(os.environ[...]))` crashed with TypeError;
//   - PYTHONPATH had no repository root, so javsp's post-crawl
//     `from javsp_web import ...` raised ModuleNotFoundError.

func envValue(env []string, key string) (string, bool) {
	prefix := key + "="
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			return entry[len(prefix):], true
		}
	}
	return "", false
}

func newEnvTestManager(t *testing.T, dataDir, vendorDir string) *Manager {
	t.Helper()
	manager, err := NewManager(ManagerConfig{
		Store:              newMemStore(dataDir),
		DataDir:            dataDir,
		VendorDir:          vendorDir,
		DisableWorkerStart: true,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	return manager
}

// usablePython returns an interpreter that actually runs: Windows ships
// Store aliases (python3.exe) that exist on PATH but exit 9009.
func usablePython(t *testing.T) string {
	t.Helper()
	candidates := []string{}
	if configured := strings.TrimSpace(os.Getenv("JAVSP_TEST_PYTHON")); configured != "" {
		candidates = append(candidates, configured)
	}
	for _, name := range []string{"python3", "python"} {
		if resolved, err := exec.LookPath(name); err == nil {
			candidates = append(candidates, resolved)
		}
	}
	for _, candidate := range candidates {
		probe := exec.Command(candidate, "-c", "import sys; print(sys.version_info[0])")
		out, err := probe.CombinedOutput()
		if err == nil && strings.HasPrefix(strings.TrimSpace(string(out)), "3") {
			return candidate
		}
	}
	t.Skip("no working Python 3 interpreter on PATH; sidecar env regression skipped")
	return ""
}

func TestBuildEnvDisabledBuiltInsIsAlwaysJSONList(t *testing.T) {
	cases := []struct {
		name    string
		content string // "" = crawler-settings.json absent
		want    string
	}{
		{"missing file", "", "[]"},
		{"missing key", `{"same_name_choices": {}}`, "[]"},
		{"null value", `{"disabled_built_ins": null}`, "[]"},
		{"explicit empty", `{"disabled_built_ins": []}`, "[]"},
		{"sorted names", `{"disabled_built_ins": ["javbus", "fc2"]}`, `["fc2","javbus"]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dataDir := t.TempDir()
			if tc.content != "" {
				path := filepath.Join(dataDir, FileCrawlerSettings)
				if err := os.WriteFile(path, []byte(tc.content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			m := newEnvTestManager(t, dataDir, filepath.Join(t.TempDir(), "vendor", "JavSP"))
			env, err := m.buildEnv(Task{"id": "env-disabled"})
			if err != nil {
				t.Fatalf("buildEnv: %v", err)
			}
			got, ok := envValue(env, "JAVSP_WEB_DISABLED_BUILT_INS")
			if !ok {
				t.Fatal("JAVSP_WEB_DISABLED_BUILT_INS missing from the child env")
			}
			if strings.TrimSpace(got) == "null" {
				t.Fatalf("child env must never receive JSON null, got %q", got)
			}
			if got != tc.want {
				t.Fatalf("JAVSP_WEB_DISABLED_BUILT_INS = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestBuildEnvPythonPathIncludesRepositoryRoot(t *testing.T) {
	root := t.TempDir()
	vendor := filepath.Join(root, "vendor", "JavSP")
	// Bundled layout: <root>/javsp_web sits next to <root>/vendor/JavSP.
	if err := os.MkdirAll(filepath.Join(root, "javsp_web"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(vendor, 0o755); err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	m := newEnvTestManager(t, dataDir, vendor)
	t.Setenv("PYTHONPATH", "/inherited/entry")
	env, err := m.buildEnv(Task{"id": "env-path"})
	if err != nil {
		t.Fatalf("buildEnv: %v", err)
	}
	got, ok := envValue(env, "PYTHONPATH")
	if !ok {
		t.Fatal("PYTHONPATH missing from the child env")
	}
	entries := strings.Split(got, string(os.PathListSeparator))
	want := []string{
		filepath.Join(dataDir, DirCrawlers),
		AbsPath(vendor),
		filepath.Dir(AbsPath(vendor)),
		AbsPath(root),
		"/inherited/entry",
	}
	if len(entries) != len(want) {
		t.Fatalf("PYTHONPATH entries = %v, want %v", entries, want)
	}
	for i := range want {
		if entries[i] != want[i] {
			t.Fatalf("PYTHONPATH[%d] = %q, want %q (full: %v)", i, entries[i], want[i], entries)
		}
	}
	if SidecarRepoRoot(vendor) != AbsPath(root) {
		t.Fatalf("SidecarRepoRoot(%q) = %q, want %q", vendor, SidecarRepoRoot(vendor), AbsPath(root))
	}
}

func TestSidecarRepoRootFallsBackToDerivedParent(t *testing.T) {
	root := t.TempDir()
	vendor := filepath.Join(root, "vendor", "JavSP")
	if err := os.MkdirAll(vendor, 0o755); err != nil {
		t.Fatal(err)
	}
	if got, want := SidecarRepoRoot(vendor), AbsPath(root); got != want {
		t.Fatalf("SidecarRepoRoot(%q) = %q, want %q", vendor, got, want)
	}
}

// TestBuildEnvSidecarChildProcessStartsWithBuiltEnv runs a real Python child
// with the exact env/cwd the queue uses for `python -m javsp` and checks the
// two failure modes from the B11 CI runs are gone: JSON null no longer breaks
// javsp's set(json.loads(...)) and javsp_web is importable from cwd=vendor.
// Third-party imports are avoided (find_spec only inspects the path entries),
// so the test runs in the Go-only CI job too.
func TestBuildEnvSidecarChildProcessStartsWithBuiltEnv(t *testing.T) {
	python := usablePython(t)
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	vendor := filepath.Join(repoRoot, "vendor", "JavSP")
	if info, err := os.Stat(filepath.Join(repoRoot, "javsp_web")); err != nil || !info.IsDir() {
		t.Skipf("repository layout not found next to %s", repoRoot)
	}
	if info, err := os.Stat(vendor); err != nil || !info.IsDir() {
		t.Skipf("vendored JavSP not found at %s", vendor)
	}
	dataDir := t.TempDir() // no crawler-settings.json: the CI failing state
	m := newEnvTestManager(t, dataDir, vendor)
	env, err := m.buildEnv(Task{"id": "env-child"})
	if err != nil {
		t.Fatalf("buildEnv: %v", err)
	}
	script := strings.Join([]string{
		"import importlib.util, json, os, sys",
		"disabled = json.loads(os.environ['JAVSP_WEB_DISABLED_BUILT_INS'])",
		"assert isinstance(disabled, list), disabled",
		"set(disabled)",
		"missing = [name for name in ('javsp_web', 'javsp') if importlib.util.find_spec(name) is None]",
		"if missing:",
		"    print('NOT_FOUND ' + ','.join(missing), file=sys.stderr)",
		"    raise SystemExit(3)",
		"print('sidecar-env-ok')",
	}, "\n")
	cmd := exec.Command(python, "-c", script)
	cmd.Dir = vendor // queue.go runs the scraper with cwd = VendorDir
	cmd.Env = env
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("sidecar env child failed: %v\n%s", err, output)
	}
	if !strings.Contains(string(output), "sidecar-env-ok") {
		t.Fatalf("unexpected child output: %s", output)
	}
}
