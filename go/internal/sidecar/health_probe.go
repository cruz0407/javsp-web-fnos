package sidecar

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strings"
	"time"
)

// ProbeMarker is the frozen stdout marker of javsp_web.health_probe
// (inventory §5.8/§18.1, source_health.PROBE_MARKER).
const ProbeMarker = "JAVSP_HEALTH "

// HealthProbeConfig configures one diagnostic probe subprocess.
type HealthProbeConfig struct {
	Python     string
	Paths      TaskPaths
	ConfigPath string
	Source     string
	Timeout    float64 // per-request timeout seconds
	Budget     float64 // deadline seconds (budget); defaults to Timeout
	BaseEnv    []string
	// ExtraEnv adds the frozen task env inputs used by source_health._default_runner.
	DisabledBuiltIns []string
}

// HealthProbeCommand builds the argv mirroring source_health._default_runner:
// python -m javsp_web.health_probe -c <cfg> --source <s> --timeout <t> --deadline <b>.
func HealthProbeCommand(python, configPath, source string, timeout, budget float64) []string {
	if python == "" {
		python = "python3"
	}
	return []string{
		python, "-m", "javsp_web.health_probe",
		"-c", configPath, "--source", source,
		"--timeout", trimFloat(timeout), "--deadline", trimFloat(budget),
	}
}

func trimFloat(v float64) string {
	return fmt.Sprintf("%g", v)
}

// ParseHealthProbeOutput extracts the last JAVSP_HEALTH JSON object from
// probe stdout (reverse line scan, malformed lines skipped).
func ParseHealthProbeOutput(stdout string) (*ProbeResult, bool) {
	lines := strings.Split(stdout, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := lines[i]
		idx := strings.Index(line, ProbeMarker)
		if idx < 0 {
			continue
		}
		var result ProbeResult
		if err := json.Unmarshal([]byte(line[idx+len(ProbeMarker):]), &result); err != nil {
			continue
		}
		return &result, true
	}
	return nil, false
}

// ParseHealthProbeJSON decodes arbitrary probe result fields (unknown keys
// ignored) while keeping numeric timing fields.
func ParseHealthProbeJSON(payload string) (map[string]any, error) {
	var out map[string]any
	dec := json.NewDecoder(strings.NewReader(payload))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

// RunHealthProbe runs the Python probe subprocess with the frozen budget
// semantics: parent timeout = budget+15; budget exhaustion is inconclusive
// (parent_timeout), spawn failures are inconclusive (spawn), and a missing
// marker is inconclusive (child_exit) — none of these may trip the breaker.
func RunHealthProbe(ctx context.Context, cfg HealthProbeConfig) ProbeResult {
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 20
	}
	budget := cfg.Budget
	if budget <= 0 {
		budget = timeout
	}
	paths := cfg.Paths
	if paths.VendorDir == "" && paths.RootDir != "" {
		paths = DefaultTaskPaths(paths.RootDir)
	}
	disabled := append([]string(nil), cfg.DisabledBuiltIns...)
	sort.Strings(disabled)
	env := BuildEnv(SpawnEnv{
		Paths: paths, DisabledBuiltIns: disabled, BaseEnv: cfg.BaseEnv,
	})
	argv := HealthProbeCommand(cfg.Python, cfg.ConfigPath, cfg.Source, timeout, budget)
	started := time.Now()
	elapsed := func() int { return int(time.Since(started).Milliseconds()) }
	reqTimeoutMS := int(timeout * 1000)
	budgetMS := int(budget * 1000)
	parentTimeoutMS := int((budget + 15) * 1000)
	runCtx, cancel := context.WithTimeout(ctx, time.Duration((budget+15)*float64(time.Second)))
	defer cancel()
	cmd := exec.CommandContext(runCtx, argv[0], argv[1:]...)
	cmd.Dir = paths.VendorDir
	cmd.Env = env
	prepareCommand(cmd)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if runCtx.Err() == context.DeadlineExceeded || errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		ms := elapsed()
		return ProbeResult{
			Status: "inconclusive", Stage: "parent_timeout",
			Reason:    fmt.Sprintf("探活进程超过 %d 秒未返回，预算不足，未判定渠道状态", int(budget)),
			ElapsedMS: &ms, RequestTimeoutMS: reqTimeoutMS, BudgetMS: budgetMS, ParentTimeoutMS: parentTimeoutMS,
		}
	}
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			ms := elapsed()
			return ProbeResult{
				Status: "inconclusive", Stage: "spawn",
				Reason:    fmt.Sprintf("无法启动探活进程，未判定渠道状态: %v", err),
				ElapsedMS: &ms, BudgetMS: budgetMS, ParentTimeoutMS: parentTimeoutMS,
			}
		}
	}
	if result, ok := ParseHealthProbeOutput(stdout.String()); ok {
		if result.BudgetMS == 0 {
			result.BudgetMS = budgetMS
		}
		if result.ParentTimeoutMS == 0 {
			result.ParentTimeoutMS = parentTimeoutMS
		}
		if result.RequestTimeoutMS == 0 {
			result.RequestTimeoutMS = reqTimeoutMS
		}
		if result.ElapsedMS == nil {
			ms := elapsed()
			result.ElapsedMS = &ms
		}
		return *result
	}
	code := 0
	if cmd.ProcessState != nil {
		code = cmd.ProcessState.ExitCode()
	}
	reasonText := strings.TrimSpace(stderr.String())
	if reasonText == "" {
		reasonText = strings.TrimSpace(stdout.String())
	}
	lastLine := ""
	if parts := strings.Split(strings.ReplaceAll(reasonText, "\r\n", "\n"), "\n"); len(parts) > 0 {
		for i := len(parts) - 1; i >= 0; i-- {
			if line := strings.TrimSpace(parts[i]); line != "" {
				lastLine = line
				break
			}
		}
	}
	if lastLine == "" {
		lastLine = "无输出"
	}
	ms := elapsed()
	return ProbeResult{
		Status: "inconclusive", Stage: "child_exit",
		Reason:    fmt.Sprintf("探活进程异常退出（%d），未判定渠道状态: %s", code, lastLine),
		ElapsedMS: &ms, RequestTimeoutMS: reqTimeoutMS, BudgetMS: budgetMS, ParentTimeoutMS: parentTimeoutMS,
	}
}
