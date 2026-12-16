// Package contracts holds the cross-workstream types and the frozen Go↔Python
// IPC protocol (plan §6). Workstreams code against these; do not edit another
// workstream's package. Integration/wiring lives in main.go (coordinator).
package contracts

import (
	"encoding/json"
	"strings"
)

// TaskState mirrors javsp_web task state machine (plan §7.2).
type TaskState string

const (
	// Python tasks.db / tasks.py use "queued" for the not-yet-running state
	// (task_store.py:277/340/934). Wire/DB value MUST be "queued"; TaskPending
	// kept as identifier for compatibility, TaskQueued is the canonical name.
	TaskPending   TaskState = "queued"
	TaskQueued    TaskState = "queued"
	TaskRunning   TaskState = "running"
	TaskSucceeded TaskState = "succeeded"
	TaskFailed    TaskState = "failed"
	TaskCancelled TaskState = "cancelled"
)

// IPCEvent is one JAVSP_PROGRESS NDJSON event from the Python scraper sidecar.
type IPCEvent struct {
	Stage   string         `json:"stage"`
	Payload map[string]any `json:"-"`
	Raw     map[string]any `json:"-"`
}

// ParseIPCLine decodes a stdout line. Returns (event,true) only for
// "JAVSP_PROGRESS {json}" lines; other lines are plain log (ok=false).
func ParseIPCLine(line string) (IPCEvent, bool) {
	const prefix = "JAVSP_PROGRESS "
	if !strings.HasPrefix(line, prefix) {
		return IPCEvent{}, false
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(strings.TrimPrefix(line, prefix)), &raw); err != nil {
		return IPCEvent{}, false
	}
	ev := IPCEvent{Raw: raw, Payload: raw}
	if s, ok := raw["stage"].(string); ok {
		ev.Stage = s
	}
	return ev, true
}

// SidecarEnv names frozen in plan §6 / inventory §5.2 (subset; extend in A4).
const (
	EnvDataDir          = "JAVSP_WEB_DATA_DIR"
	EnvProgress         = "JAVSP_PROGRESS"
	EnvCookieCloudFile  = "JAVSP_COOKIECLOUD_FILE"
	EnvManualBrowserURL = "JAVSP_MANUAL_BROWSER_URL"
	EnvManualBrowserTok = "JAVSP_MANUAL_BROWSER_TOKEN"
	EnvSkipFile         = "JAVSP_WEB_SKIP_FILE"
	EnvCustomCrawlers   = "JAVSP_WEB_CUSTOM_CRAWLERS_DIR"
	EnvDiagnosticLog    = "JAVSP_DIAGNOSTIC_LOG"
)
