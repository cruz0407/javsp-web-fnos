package tasks

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode/utf8"

	"javsp-go/internal/contracts"
)

// Mirrors the Python tasks.py log-cleaning regular expressions.
var (
	progressRe      = regexp.MustCompile(`^(?P<key>[^:]{1,120}):\s+(?P<percent>\d{1,3})%.*?(?:(?P<done>\d+)\s*/\s*(?P<total>\d+))?`)
	countsRe        = regexp.MustCompile(`(\d+)\s*/\s*(\d+)`)
	tqdmRe          = regexp.MustCompile(`\d{1,3}%\|.*(?:\||$)|\b\d+(?:\.\d+)?(?:[KMGT]?i?B|B)\s*\[\d{2}:\d{2}`)
	crawlerTqdmRe   = regexp.MustCompile(`^(?P<name>javsp\.web\.[^:]+):\s*(?P<message>.*?)\s*:\s*\d{1,3}%\|`)
	imageTransferRe = regexp.MustCompile(`(?i)^(?:Downloading extrafanart \d+ from url:|[^\s:]+\.(?:jpg|jpeg|png|webp):\s*\d+(?:\.\d+)?[KMGT]?i?B)`)
)

// DecodeOutput mirrors tasks._decode_output: UTF-8 first, otherwise a
// replacement-decoding pass. Python additionally tries gb18030/cp932; the Go
// scaffold uses UTF-8 with U+FFFD replacement (plan §7.2).
func DecodeOutput(raw []byte) string {
	raw = []byte(strings.TrimSuffix(string(raw), "\n"))
	if utf8.Valid(raw) {
		return string(raw)
	}
	return strings.ToValidUTF8(string(raw), "\uFFFD")
}

// FoldLine mirrors the per-line \r folding in _run_task:
// decode, split on '\r', use the last non-blank segment, strip trailing '\n'.
func FoldLine(raw []byte) string {
	decoded := DecodeOutput(raw)
	segments := strings.Split(decoded, "\r")
	for i := len(segments) - 1; i >= 0; i-- {
		part := segments[i]
		if strings.TrimSpace(part) != "" {
			return strings.TrimRight(part, "\n")
		}
	}
	return ""
}

// CleanLogLines mirrors tasks._clean_log_lines exactly:
// split embedded CR/LF, strip, drop terminal tqdm redraws, collapse adjacent
// duplicates, and replace earlier progress lines with the same key in place.
func CleanLogLines(lines []string) []string {
	cleaned := make([]string, 0, len(lines))
	progressIndexes := map[string]int{}
	for _, raw := range lines {
		normalized := strings.ReplaceAll(raw, "\r", "\n")
		parts := splitLines(normalized)
		for _, part := range parts {
			line := strings.TrimSpace(part)
			if line == "" {
				continue
			}
			if crawlerTqdmRe.MatchString(line) {
				continue
			} else if imageTransferRe.MatchString(line) || tqdmRe.MatchString(line) {
				continue
			}
			if len(cleaned) > 0 && cleaned[len(cleaned)-1] == line {
				continue
			}
			if match := progressRe.FindStringSubmatch(line); match != nil {
				key := strings.TrimSpace(match[progressRe.SubexpIndex("key")])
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

// splitLines approximates Python str.splitlines for embedded control chars.
func splitLines(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool {
		switch r {
		case '\n', '\r', '\v', '\f', '\x1c', '\x1d', '\x1e', '\u0085', '\u2028', '\u2029':
			return true
		}
		return false
	})
}

// AppendLogLine appends a live line with adjacent-duplicate collapse and the
// 5000-line ring bound.
func AppendLogLine(logs []string, line string) []string {
	if line == "" {
		return logs
	}
	if len(logs) > 0 && logs[len(logs)-1] == line {
		return logs
	}
	logs = append(logs, line)
	if len(logs) > MaxLogLines {
		logs = append([]string(nil), logs[len(logs)-MaxLogLines:]...)
	}
	return logs
}

// TailLogs returns the last max lines (negative/zero max returns all).
func TailLogs(lines []string, max int) []string {
	if max > 0 && len(lines) > max {
		return append([]string(nil), lines[len(lines)-max:]...)
	}
	return append([]string(nil), lines...)
}

// DisplayLogLines mirrors the display cap (1500 lines) after cleaning.
func DisplayLogLines(lines []string) []string {
	cleaned := CleanLogLines(lines)
	if len(cleaned) > MaxDisplayLogs {
		cleaned = cleaned[len(cleaned)-MaxDisplayLogs:]
	}
	return cleaned
}

// ParseProgressMarker finds a JAVSP_PROGRESS event anywhere in a line, using
// contracts.ParseIPCLine (plan §6 frozen IPC contract).
func ParseProgressMarker(line string) (contracts.IPCEvent, bool) {
	if ev, ok := contracts.ParseIPCLine(line); ok {
		return ev, true
	}
	if marker := strings.Index(line, "JAVSP_PROGRESS "); marker > 0 {
		return contracts.ParseIPCLine(line[marker:])
	}
	return contracts.IPCEvent{}, false
}

// ProcessFailureReason mirrors tasks._process_failure_reason.
func ProcessFailureReason(lines []string) string {
	for i := len(lines) - 1; i >= 0; i-- {
		raw := lines[i]
		if marker := strings.Index(raw, "JAVSP_PROGRESS "); marker >= 0 {
			if ev, ok := contracts.ParseIPCLine(raw[marker:]); ok {
				if ev.Stage == "movie" && eventString(ev, "status") == "failed" {
					if reason := strings.TrimSpace(eventString(ev, "error")); reason != "" {
						return reason
					}
				}
			}
		}
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "影片刮削失败:") {
			reason := strings.TrimSpace(strings.TrimPrefix(line, "影片刮削失败:"))
			if reason != "" {
				return reason
			}
		}
	}
	return ""
}

func eventString(ev contracts.IPCEvent, key string) string {
	if ev.Raw == nil {
		return ""
	}
	v, ok := ev.Raw[key]
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// jsonUnmarshalNumber decodes JSON keeping numbers as float64 like Python's
// json.loads does for most arithmetic paths (helpers accept both).
func jsonUnmarshalNumber(data []byte) (map[string]any, error) {
	out := map[string]any{}
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	return out, nil
}
