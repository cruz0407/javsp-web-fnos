package browser

import (
	"os"
	"strings"
)

// EnvBrowserEngine is the engine switch. The default stays "python": the Go
// Manager is only selected by the coordinator's P3 wiring when the value is
// exactly "go"; any failure falls back to sidecar.HTTPBrowserBackend (the
// Python loopback bridge) with zero vendor changes.
const EnvBrowserEngine = "JAVSP_BROWSER_ENGINE"

// EngineFromEnv returns the configured browser engine ("python" default).
// This package never switches the engine by itself; wire/app.go (P3) reads
// this helper to choose between Manager and HTTPBrowserBackend.
func EngineFromEnv() string {
	value := strings.ToLower(strings.TrimSpace(os.Getenv(EnvBrowserEngine)))
	if value == "go" {
		return "go"
	}
	return "python"
}

// GoEngineEnabled reports whether the Go browser engine is selected.
func GoEngineEnabled() bool { return EngineFromEnv() == "go" }