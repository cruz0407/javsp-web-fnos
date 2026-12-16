package sidecar

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// PythonProbe is the result of the one-shot interpreter capability probe
// (inventory §18.3, modelled on sakura_runtime._PROBE).
type PythonProbe struct {
	Executable     string   `json:"executable"`
	Implementation string   `json:"implementation"`
	Version        string   `json:"version"`
	VersionInfo    []int    `json:"version_info"`
	Machine        string   `json:"machine"`
	Modules        []string `json:"modules"`
	Missing        []string `json:"missing"`
}

var defaultProbeModules = []string{
	"requests", "lxml", "yaml", "pydantic", "confz", "pendulum", "PIL",
	"selenium", "undetected_chromedriver", "cloudscraper", "Crypto", "tldextract",
}

const pythonProbeScript = `
import json, platform, sys, importlib.util
mods = %s
present, missing = [], []
for name in mods:
    try:
        ok = importlib.util.find_spec(name) is not None
    except Exception:
        ok = False
    (present if ok else missing).append(name)
print("JAVSP_PROBE " + json.dumps({
    "executable": sys.executable,
    "implementation": platform.python_implementation(),
    "version": platform.python_version(),
    "version_info": list(sys.version_info[:3]),
    "machine": platform.machine(),
    "modules": present,
    "missing": missing,
}))
`

// ProbeInterpreter locates a usable Python interpreter and reports version and
// installed modules. Candidates are tried in order: explicit override,
// JAVSP_PYTHON, python3, python.
func ProbeInterpreter(ctx context.Context, override string, timeout time.Duration) (*PythonProbe, error) {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	mods, _ := json.Marshal(defaultProbeModules)
	script := fmt.Sprintf(pythonProbeScript, string(mods))
	candidates := []string{}
	if override != "" {
		candidates = append(candidates, override)
	}
	if env := os.Getenv("JAVSP_PYTHON"); env != "" {
		candidates = append(candidates, env)
	}
	candidates = append(candidates, "python3", "python")
	var lastErr error
	for _, candidate := range candidates {
		runCtx, cancel := context.WithTimeout(ctx, timeout)
		cmd := exec.CommandContext(runCtx, candidate, "-c", script)
		prepareCommand(cmd)
		out, err := cmd.Output()
		cancel()
		if err != nil {
			lastErr = err
			continue
		}
		for _, line := range strings.Split(string(out), "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "JAVSP_PROBE ") {
				continue
			}
			var probe PythonProbe
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "JAVSP_PROBE ")), &probe); err != nil {
				lastErr = err
				continue
			}
			return &probe, nil
		}
		lastErr = errors.New("探活脚本未返回 JAVSP_PROBE 结果")
	}
	if lastErr == nil {
		lastErr = errors.New("未找到 Python 解释器")
	}
	return nil, lastErr
}

// ClampWorkers mirrors JAVSP_WEB_TASK_WORKERS: default 4, clamped to 1..32.
func ClampWorkers(n int) int {
	if n == 0 {
		n = 4
	}
	if n < 1 {
		return 1
	}
	if n > 32 {
		return 32
	}
	return n
}

// ClampTaskConcurrency mirrors _preset_task_concurrency (1..32, default 1).
func ClampTaskConcurrency(n int) int {
	if n < 1 {
		return 1
	}
	if n > 32 {
		return 32
	}
	return n
}

// ParseWorkerEnv reads JAVSP_WEB_TASK_WORKERS with the Python fallback.
func ParseWorkerEnv(value string) int {
	value = strings.TrimSpace(value)
	if value == "" {
		return 4
	}
	n, err := strconv.Atoi(value)
	if err != nil {
		return 4
	}
	return ClampWorkers(n)
}

// Gate is the task concurrency gate: a global worker semaphore (4 by default)
// plus per-batch limiter (task_concurrency). Acquire blocks until both slots
// are held or the context is cancelled; Release frees them in reverse order.
type Gate struct {
	global  chan struct{}
	mu      sync.Mutex
	batches map[string]chan struct{}
	limits  map[string]int
}

func NewGate(workers int) *Gate {
	return &Gate{
		global:  make(chan struct{}, ClampWorkers(workers)),
		batches: map[string]chan struct{}{},
		limits:  map[string]int{},
	}
}

func (g *Gate) batchSemaphore(batchID string, limit int) chan struct{} {
	limit = ClampTaskConcurrency(limit)
	g.mu.Lock()
	defer g.mu.Unlock()
	if sem, ok := g.batches[batchID]; ok && g.limits[batchID] == limit {
		return sem
	}
	sem := make(chan struct{}, limit)
	g.batches[batchID] = sem
	g.limits[batchID] = limit
	return sem
}

// Acquire reserves one global worker slot and one per-batch slot.
func (g *Gate) Acquire(ctx context.Context, batchID string, batchLimit int) error {
	if batchID == "" {
		batchID = "default"
	}
	batch := g.batchSemaphore(batchID, batchLimit)
	// Take the global slot first so queued batches do not pin per-batch tokens.
	select {
	case g.global <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case batch <- struct{}{}:
		return nil
	case <-ctx.Done():
		<-g.global
		return ctx.Err()
	}
}

// Release returns the per-batch and global slots.
func (g *Gate) Release(batchID string, batchLimit int) {
	if batchID == "" {
		batchID = "default"
	}
	g.mu.Lock()
	sem := g.batches[batchID]
	g.mu.Unlock()
	if sem != nil {
		select {
		case <-sem:
		default:
		}
	}
	select {
	case <-g.global:
	default:
	}
}

// InFlight reports currently held global slots (for status/tests).
func (g *Gate) InFlight() int { return len(g.global) }

// Capacity reports the global worker capacity.
func (g *Gate) Capacity() int { return cap(g.global) }
