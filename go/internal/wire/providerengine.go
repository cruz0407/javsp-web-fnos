package wire

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"javsp-go/internal/crawler/sites"
	"javsp-go/internal/provider"
	"javsp-go/internal/tasks"
)

// ProviderEngine is the JAVSP_PROVIDER_ENGINE gray-release switch (plan
// §2/§5.6): python (default, unchanged Python sidecar), go (Go provider
// runner sidecar) or shadow (Python adopted + silent Go comparison with
// diagnostics in data/task-logs/).
type ProviderEngine string

const (
	ProviderEnginePython ProviderEngine = "python"
	ProviderEngineGo     ProviderEngine = "go"
	ProviderEngineShadow ProviderEngine = "shadow"
)

// EnvProviderEngine is the frozen env name of the gray-release switch.
const EnvProviderEngine = "JAVSP_PROVIDER_ENGINE"

// ParseProviderEngine validates the switch value; empty defaults to python
// (safe rollback default, plan §0.4). Unknown values fail fast instead of
// silently running the wrong engine.
func ParseProviderEngine(value string) (ProviderEngine, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "python":
		return ProviderEnginePython, nil
	case "go":
		return ProviderEngineGo, nil
	case "shadow":
		return ProviderEngineShadow, nil
	default:
		return "", fmt.Errorf("%s 取值无效: %q（可选 python|go|shadow）", EnvProviderEngine, value)
	}
}

// resolveProviderEngine picks the explicit option over the env default.
func resolveProviderEngine(opts Options) (ProviderEngine, error) {
	if strings.TrimSpace(opts.ProviderEngine) != "" {
		return ParseProviderEngine(opts.ProviderEngine)
	}
	return ParseProviderEngine(os.Getenv(EnvProviderEngine))
}

// buildProviders registers the P1 + P2 Go providers (sites.RegisterAll, 16
// sites) on a fresh registry. The registry is shared by the engine sidecars
// and any future in-process provider use; registration stays explicit.
func buildProviders() (*provider.Registry, error) {
	registry, err := sites.NewRegistry()
	if err != nil {
		return nil, fmt.Errorf("注册 Go providers: %w", err)
	}
	return registry, nil
}

// providerCommand is the tasks.ManagerConfig.CommandBuilder seam used when
// the engine is go/shadow: the Manager keeps supervising one subprocess, but
// the command becomes this executable's provider-run sidecar instead of
// `python -m javsp`. config_path semantics match the default command.
func (a *App) providerCommand(task tasks.Task) (string, []string, error) {
	configPath := task.String("config_path")
	if configPath == "" {
		return "", nil, errors.New("任务缺少 config_path")
	}
	exe := strings.TrimSpace(a.Options.ProviderExecutable)
	if exe == "" {
		resolved, err := os.Executable()
		if err != nil {
			return "", nil, fmt.Errorf("无法定位 javsp-go 可执行文件: %w", err)
		}
		exe = resolved
	}
	args := []string{
		"provider-run",
		"--engine", string(a.ProviderEngine),
		"--config", configPath,
		"--task-id", task.ID(),
		"--data-dir", a.Options.DataDir,
		"--vendor-dir", a.Options.VendorDir,
		"--python", a.sidecarPythonPath(),
	}
	return exe, args, nil
}

// sidecarPythonPath mirrors tasks.NewManager's interpreter default so the
// shadow wrapper spawns the same Python the Manager would have used.
func (a *App) sidecarPythonPath() string {
	if value := strings.TrimSpace(a.Options.PythonPath); value != "" {
		return value
	}
	if value := strings.TrimSpace(os.Getenv("JAVSP_PYTHON")); value != "" {
		return value
	}
	return "python"
}