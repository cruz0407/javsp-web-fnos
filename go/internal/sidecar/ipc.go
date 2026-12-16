package sidecar

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/transform"

	"javsp-go/internal/contracts"
)

type execCmd = exec.Cmd

const (
	// MaxLogLines mirrors tasks._MAX_LOG_LINES.
	MaxLogLines = 5000
	// MaxDisplayLogLines mirrors tasks._MAX_DISPLAY_LOG_LINES.
	MaxDisplayLogLines = 1500
	// PersistInterval mirrors the 0.5s throttled task persistence.
	PersistInterval = 500 * time.Millisecond
	// ProgressMarker is the frozen stdout event prefix.
	ProgressMarker = "JAVSP_PROGRESS "
)

var (
	progressRE        = regexp.MustCompile(`^([^:]{1,120}):\s+(\d{1,3})%.*?(?:(\d+)\s*/\s*(\d+))?`)
	tqdmRE            = regexp.MustCompile(`\d{1,3}%\|.*(?:\||$)|\b\d+(?:\.\d+)?(?:[KMGT]?i?B|B)\s*\[\d{2}:\d{2}`)
	crawlerTqdmRE     = regexp.MustCompile(`^javsp\.web\.[^:]+:\s*.*?\s*:\s*\d{1,3}%\|`)
	imageTransferRE   = regexp.MustCompile(`(?i)^(?:Downloading extrafanart \d+ from url:|[^\s:]+\.(?:jpg|jpeg|png|webp):\s*\d+(?:\.\d+)?[KMGT]?i?B)`)
	nativeProgressRE  = regexp.MustCompile(`^已下载剧照\s+\d+/\d+:`)
	noResultMarker    = "个抓取器均未获取到影片信息"
	failureLinePrefix = "影片刮削失败:"
)

// DecodeOutput mirrors tasks._decode_output: strict UTF-8 first, then GB18030,
// then CP932/Shift_JIS, and finally UTF-8 with invalid bytes replaced by
// U+FFFD. The legacy fallbacks use golang.org/x/text decoders.
func DecodeOutput(raw []byte) string {
	if utf8.Valid(raw) {
		return string(raw)
	}
	if decoded, ok := decodeStrict(simplifiedchinese.GB18030.NewDecoder(), raw); ok {
		return decoded
	}
	if decoded, ok := decodeStrict(japanese.ShiftJIS.NewDecoder(), raw); ok {
		return decoded
	}
	return strings.ToValidUTF8(string(raw), "\uFFFD")
}

func decodeStrict(t transform.Transformer, raw []byte) (string, bool) {
	out, _, err := transform.Bytes(t, raw)
	if err != nil {
		return "", false
	}
	decoded := string(out)
	if strings.ContainsRune(decoded, utf8.RuneError) {
		// x/text decoders substitute U+FFFD instead of failing on some invalid
		// sequences; Python's strict decoders raise, so reject and try the next
		// encoding (final fallback still performs replacement).
		return "", false
	}
	return decoded, true
}

// StreamLine extracts the visible line from one raw stdout chunk the way
// tasks._run_task does: split on '\r', pick the last non-blank segment and
// rstrip newlines. Empty result means the chunk only contained redraws.
func StreamLine(raw []byte) string {
	decoded := DecodeOutput(raw)
	decoded = strings.TrimRight(decoded, "\r\n")
	segments := strings.Split(decoded, "\r")
	line := ""
	for i := len(segments) - 1; i >= 0; i-- {
		if strings.TrimSpace(segments[i]) != "" {
			line = segments[i]
			break
		}
	}
	return strings.TrimRight(line, "\r\n")
}

// CleanLogLines mirrors tasks._clean_log_lines.
func CleanLogLines(lines []string) []string {
	cleaned := make([]string, 0, len(lines))
	progressIndexes := map[string]int{}
	for _, raw := range lines {
		parts := strings.FieldsFunc(raw, func(r rune) bool { return r == '\r' || r == '\n' })
		// Strings.Split used by Python retains empty trailing entries; FieldsFunc
		// dropping empties is equivalent after the blank filter below.
		for _, part := range parts {
			line := strings.TrimSpace(part)
			if line == "" {
				continue
			}
			if crawlerTqdmRE.MatchString(line) {
				continue
			}
			if imageTransferRE.MatchString(line) || tqdmRE.MatchString(line) {
				continue
			}
			if len(cleaned) > 0 && cleaned[len(cleaned)-1] == line {
				continue
			}
			if m := progressRE.FindStringSubmatch(line); m != nil {
				key := strings.TrimSpace(m[1])
				if idx, ok := progressIndexes[key]; ok {
					cleaned[idx] = line
					continue
				}
				progressIndexes[key] = len(cleaned)
			}
			cleaned = append(cleaned, line)
		}
	}
	return cleaned
}

// ParseProgressEvent decodes a stdout line through the frozen contracts parser.
// Python tolerates the marker appearing mid-line, so a substring match is fed
// through contracts.ParseIPCLine as well.
func ParseProgressEvent(line string) (contracts.IPCEvent, bool) {
	if ev, ok := contracts.ParseIPCLine(line); ok {
		return ev, true
	}
	if idx := strings.Index(line, ProgressMarker); idx > 0 {
		return contracts.ParseIPCLine(line[idx:])
	}
	return contracts.IPCEvent{}, false
}

// ProcessFailureReason mirrors tasks._process_failure_reason.
func ProcessFailureReason(lines []string) string {
	for i := len(lines) - 1; i >= 0; i-- {
		raw := lines[i]
		if idx := strings.Index(raw, ProgressMarker); idx >= 0 {
			var event map[string]any
			if err := json.Unmarshal([]byte(raw[idx+len(ProgressMarker):]), &event); err == nil && event != nil {
				if stage, _ := event["stage"].(string); stage == "movie" {
					if status, _ := event["status"].(string); status == "failed" {
						if reason, ok := event["error"].(string); ok && strings.TrimSpace(reason) != "" {
							return strings.TrimSpace(reason)
						}
					}
				}
			}
		}
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, failureLinePrefix) {
			if idx := strings.Index(line, ":"); idx >= 0 {
				if reason := strings.TrimSpace(line[idx+1:]); reason != "" {
					return reason
				}
			}
		}
	}
	return ""
}

// TaskErrorForExit mirrors the failure mapping in tasks._run_task.
func TaskErrorForExit(lines []string, code int) string {
	for _, line := range lines {
		if strings.Contains(line, noResultMarker) {
			return "抓取器均未获取到影片信息"
		}
	}
	if reason := ProcessFailureReason(lines); reason != "" {
		return reason
	}
	return fmt.Sprintf("JavSP 执行失败（退出码: %d）", code)
}

// LogBuffer is the bounded per-task log ring (5000 lines, consecutive dedupe).
type LogBuffer struct {
	mu    sync.Mutex
	lines []string
	limit int
}

func NewLogBuffer(limit int) *LogBuffer {
	if limit <= 0 {
		limit = MaxLogLines
	}
	return &LogBuffer{limit: limit}
}

func (b *LogBuffer) Append(line string) bool {
	if line == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.lines) > 0 && b.lines[len(b.lines)-1] == line {
		return false
	}
	b.lines = append(b.lines, line)
	if len(b.lines) > b.limit {
		b.lines = append([]string(nil), b.lines[len(b.lines)-b.limit:]...)
	}
	return true
}

func (b *LogBuffer) Lines() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.lines...)
}

func (b *LogBuffer) Display() []string {
	cleaned := CleanLogLines(b.Lines())
	if len(cleaned) > MaxDisplayLogLines {
		cleaned = cleaned[len(cleaned)-MaxDisplayLogLines:]
	}
	return cleaned
}

// TaskRunResult is the terminal state of one scraper subprocess.
type TaskRunResult struct {
	ExitCode  int
	Cancelled bool
	StartErr  error
	Error     string
	Logs      []string
}

// TaskRunner supervises one Python scraper subprocess (shape A: one process
// per task, cwd=vendor/JavSP, stdout+stderr merged, stdin not redirected).
type TaskRunner struct {
	Python       string
	ConfigPath   string
	Paths        TaskPaths
	Env          []string
	PersistEvery time.Duration
	OnEvent      func(contracts.IPCEvent, string)
	OnPersist    func(logs []string)
	OnLine       func(line string)
}

func (r *TaskRunner) python() string {
	if r.Python != "" {
		return r.Python
	}
	return "python3"
}

// Run starts `python -m javsp -c <config.yml>` and streams stdout until exit.
// Cancellation propagates SIGTERM (process group on Unix) then Kill after the
// context is cancelled; the caller sees Cancelled=true and ExitCode=-1.
func (r *TaskRunner) Run(ctx context.Context) TaskRunResult {
	cmd := exec.CommandContext(ctx, r.python(), "-m", "javsp", "-c", r.ConfigPath)
	cmd.Dir = r.Paths.VendorDir
	cmd.Env = r.Env
	if cmd.Env == nil {
		cmd.Env = BuildEnv(SpawnEnv{Paths: r.Paths})
	}
	prepareCommand(cmd)
	pr, pw, err := os.Pipe()
	if err != nil {
		return TaskRunResult{ExitCode: -1, StartErr: err, Error: "启动失败: " + err.Error()}
	}
	cmd.Stdout = pw
	cmd.Stderr = pw
	if err := cmd.Start(); err != nil {
		_ = pr.Close()
		_ = pw.Close()
		return TaskRunResult{ExitCode: -1, StartErr: err, Error: "启动失败: " + err.Error()}
	}
	_ = pw.Close()
	logs := NewLogBuffer(MaxLogLines)
	interval := r.PersistEvery
	if interval <= 0 {
		interval = PersistInterval
	}
	lastPersist := time.Now()
	var readWG sync.WaitGroup
	readWG.Add(1)
	go func() {
		defer readWG.Done()
		reader := bufio.NewReaderSize(pr, 64*1024)
		for {
			raw, err := reader.ReadBytes('\n')
			if len(raw) > 0 {
				line := StreamLine(raw)
				if line != "" {
					if logs.Append(line) {
						if r.OnLine != nil {
							r.OnLine(line)
						}
						if ev, ok := ParseProgressEvent(line); ok && r.OnEvent != nil {
							r.OnEvent(ev, line)
						}
						if r.OnPersist != nil && time.Since(lastPersist) >= interval {
							lastPersist = time.Now()
							r.OnPersist(logs.Lines())
						}
					}
				}
			}
			if err != nil {
				if !errors.Is(err, io.EOF) {
					// Read errors after process exit are not task failures by
					// themselves; the exit status owns the final verdict.
				}
				return
			}
		}
	}()
	waitErr := cmd.Wait()
	_ = pr.Close()
	readWG.Wait()
	code := 0
	if cmd.ProcessState != nil {
		code = cmd.ProcessState.ExitCode()
	}
	if waitErr != nil && code == 0 {
		code = 1
	}
	result := TaskRunResult{ExitCode: code, Logs: logs.Lines()}
	if ctx.Err() != nil {
		result.Cancelled = true
		result.ExitCode = -1
		return result
	}
	if code != 0 {
		result.Error = TaskErrorForExit(result.Logs, code)
	}
	return result
}
