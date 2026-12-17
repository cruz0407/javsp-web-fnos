package wire

import (
	"strings"
	"testing"

	"javsp-go/internal/tasks"
)

func TestParseProviderEngine(t *testing.T) {
	cases := []struct {
		value   string
		want    ProviderEngine
		wantErr bool
	}{
		{"", ProviderEnginePython, false},
		{"python", ProviderEnginePython, false},
		{"  PYTHON ", ProviderEnginePython, false},
		{"go", ProviderEngineGo, false},
		{"GO", ProviderEngineGo, false},
		{"shadow", ProviderEngineShadow, false},
		{"Shadow", ProviderEngineShadow, false},
		{"bogus", "", true},
		{"python|go", "", true},
	}
	for _, tc := range cases {
		got, err := ParseProviderEngine(tc.value)
		if tc.wantErr {
			if err == nil {
				t.Errorf("ParseProviderEngine(%q) accepted, want error", tc.value)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("ParseProviderEngine(%q) = %q, %v; want %q", tc.value, got, err, tc.want)
		}
	}
}

// TestAppDefaultEnginePython verifies the safe default: python engine, the
// P1+P2 sites registry wired, and no sidecar command override.
func TestAppDefaultEnginePython(t *testing.T) {
	app := newTestApp(t)
	if app.ProviderEngine != ProviderEnginePython {
		t.Fatalf("ProviderEngine = %q, want python", app.ProviderEngine)
	}
	if app.Providers == nil {
		t.Fatal("Providers registry not wired")
	}
	if names := app.Providers.Names(); len(names) != 16 {
		t.Fatalf("Providers = %v, want the 16 P1+P2 sites", names)
	}
	for _, name := range []string{"jav321fix", "njav", "fanza", "fc2", "prestige"} {
		if !app.Providers.Has(name) {
			t.Errorf("missing provider %s", name)
		}
	}
}

func TestAppEngineFromEnvAndOption(t *testing.T) {
	t.Setenv(EnvProviderEngine, "shadow")
	app, err := New(Options{
		DataDir: t.TempDir(), WebDir: t.TempDir(), VendorDir: t.TempDir(), NoVncDir: t.TempDir(),
		DisableScheduler: true, DisableManager: true,
	})
	if err != nil {
		t.Fatalf("wire.New: %v", err)
	}
	defer app.Close()
	if app.ProviderEngine != ProviderEngineShadow {
		t.Fatalf("env engine = %q, want shadow", app.ProviderEngine)
	}

	// Explicit option beats the env.
	app2, err := New(Options{
		DataDir: t.TempDir(), WebDir: t.TempDir(), VendorDir: t.TempDir(), NoVncDir: t.TempDir(),
		DisableScheduler: true, DisableManager: true, ProviderEngine: "go",
	})
	if err != nil {
		t.Fatalf("wire.New: %v", err)
	}
	defer app2.Close()
	if app2.ProviderEngine != ProviderEngineGo {
		t.Fatalf("option engine = %q, want go", app2.ProviderEngine)
	}
}

func TestAppInvalidEngineFailsFast(t *testing.T) {
	t.Setenv(EnvProviderEngine, "turbo")
	_, err := New(Options{
		DataDir: t.TempDir(), WebDir: t.TempDir(), VendorDir: t.TempDir(), NoVncDir: t.TempDir(),
		DisableScheduler: true, DisableManager: true,
	})
	if err == nil || !strings.Contains(err.Error(), EnvProviderEngine) {
		t.Fatalf("invalid engine must fail fast with the env name, got %v", err)
	}
}

// TestProviderCommand verifies the self-exec sidecar command line the Manager
// spawns for go/shadow engines (config_path semantics match the default).
func TestProviderCommand(t *testing.T) {
	app := newTestApp(t)
	app.ProviderEngine = ProviderEngineShadow
	app.Options.ProviderExecutable = "javsp-go-under-test"
	app.Options.PythonPath = "python3"
	task := tasks.Task{"id": "abc123", "config_path": "data/task-config/abc123.yml"}
	exe, args, err := app.providerCommand(task)
	if err != nil {
		t.Fatalf("providerCommand: %v", err)
	}
	if exe != "javsp-go-under-test" {
		t.Fatalf("exe = %q", exe)
	}
	want := []string{
		"provider-run", "--engine", "shadow",
		"--config", "data/task-config/abc123.yml",
		"--task-id", "abc123",
		"--data-dir", app.Options.DataDir,
		"--vendor-dir", app.Options.VendorDir,
		"--python", "python3",
	}
	if strings.Join(args, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("args = %v, want %v", args, want)
	}
	if _, _, err := app.providerCommand(tasks.Task{"id": "x"}); err == nil {
		t.Fatal("missing config_path must fail like the default command")
	}
}

// TestSidecarEnvStampsProviderEngine verifies R10 rollback visibility: every
// scrape task records its engine and the sidecar inherits the switch.
func TestSidecarEnvStampsProviderEngine(t *testing.T) {
	app, err := New(Options{
		DataDir: t.TempDir(), WebDir: t.TempDir(), VendorDir: t.TempDir(), NoVncDir: t.TempDir(),
		DisableScheduler: true, DisableManager: true, ProviderEngine: "go",
	})
	if err != nil {
		t.Fatalf("wire.New: %v", err)
	}
	defer app.Close()
	task := tasks.Task{"id": "def456"}
	env, err := app.sidecarEnv(task)
	if err != nil {
		t.Fatalf("sidecarEnv: %v", err)
	}
	if task.String("provider_engine") != "go" {
		t.Fatalf("task provider_engine = %v", task["provider_engine"])
	}
	if env[EnvProviderEngine] != "go" {
		t.Fatalf("env %s = %q", EnvProviderEngine, env[EnvProviderEngine])
	}
}

// TestGoEngineManagerWired boots the real manager with the go engine to prove
// the CommandBuilder seam is accepted end to end (no task is enqueued).
func TestGoEngineManagerWired(t *testing.T) {
	app, err := New(Options{
		DataDir: t.TempDir(), WebDir: t.TempDir(), VendorDir: t.TempDir(), NoVncDir: t.TempDir(),
		DisableScheduler: true, ProviderEngine: "go", ProviderExecutable: "javsp-go-under-test",
	})
	if err != nil {
		t.Fatalf("wire.New: %v", err)
	}
	defer app.Close()
	if app.Manager == nil {
		t.Fatal("manager not built")
	}
}