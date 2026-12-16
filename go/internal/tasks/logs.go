package tasks

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/simplifiedchinese"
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

// decodeStrict decodes with an x/text encoding only when the result contains
// no replacement rune (x/text decoders substitute U+FFFD for malformed bytes,
// while Python decode() raises UnicodeDecodeError and falls through).
func decodeStrict(raw []byte, decode func([]byte) ([]byte, error)) (string, bool) {
	decoded, err := decode(raw)
	if err != nil {
		return "", false
	}
	text := string(decoded)
	if strings.ContainsRune(text, utf8.RuneError) {
		return "", false
	}
	return text, true
}

// decodeUTF8Replace mirrors bytes.decode("utf-8", errors="replace"): each
// invalid byte becomes one U+FFFD (Go's ToValidUTF8 collapses runs).
func decodeUTF8Replace(raw []byte) string {
	var b strings.Builder
	b.Grow(len(raw))
	for len(raw) > 0 {
		r, size := utf8.DecodeRune(raw)
		if r == utf8.RuneError && size == 1 {
			b.WriteRune(utf8.RuneError)
			raw = raw[1:]
			continue
		}
		b.Write(raw[:size])
		raw = raw[size:]
	}
	return b.String()
}

// decodeCP932Strict mirrors Python cp932 strict decoding: Windows-31J double
// bytes plus the single-byte mappings 0x80, 0xA0, 0xFD..0xFF that CP932 accepts
// (and which x/text's WHATWG ShiftJIS decoder replaces with U+FFFD).
func decodeCP932Strict(raw []byte) (string, bool) {
	var b strings.Builder
	b.Grow(len(raw))
	decodeSingle := func(seq []byte) (string, bool) {
		if utf8.Valid(seq) {
			return string(seq), true
		}
		decoded, err := japanese.ShiftJIS.NewDecoder().Bytes(seq)
		if err != nil {
			return "", false
		}
		text := string(decoded)
		if strings.ContainsRune(text, utf8.RuneError) {
			return "", false
		}
		return text, true
	}
	for i := 0; i < len(raw); {
		c := raw[i]
		switch {
		case c <= 0x7F:
			b.WriteByte(c)
			i++
		case c == 0x80:
			b.WriteRune(0x0080)
			i++
		case c == 0xA0:
			b.WriteRune(0xF8F0)
			i++
		case c >= 0xFD:
			b.WriteRune(0xF8F0 + rune(c-0xFC)) // FD->F8F1, FE->F8F2, FF->F8F3
			i++
		case c >= 0xA1 && c <= 0xDF:
			text, ok := decodeSingle(raw[i : i+1])
			if !ok {
				return "", false
			}
			b.WriteString(text)
			i++
		case (c >= 0x81 && c <= 0x9F) || (c >= 0xE0 && c <= 0xFC):
			if i+1 >= len(raw) {
				return "", false
			}
			text, ok := decodeSingle(raw[i : i+2])
			if !ok {
				return "", false
			}
			b.WriteString(text)
			i += 2
		default:
			return "", false
		}
	}
	return b.String(), true
}

// validateGB18030 checks strict GB18030 byte structure like Python's codec
// (ASCII; 2-byte lead 0x81..0xFE + trail 0x40..0xFE excluding 0x7F; or 4-byte
// lead + 0x30..0x39 + 0x81..0xFE + 0x30..0x39). x/text's WHATWG decoder accepts
// some byte sequences (e.g. 0xFF-leading) that Python rejects.
func validateGB18030(raw []byte) bool {
	for i := 0; i < len(raw); {
		c := raw[i]
		if c <= 0x7F {
			i++
			continue
		}
		if c < 0x81 || c > 0xFE || i+1 >= len(raw) {
			return false
		}
		b2 := raw[i+1]
		if (b2 >= 0x40 && b2 <= 0x7E) || (b2 >= 0x80 && b2 <= 0xFE) {
			i += 2
			continue
		}
		if b2 >= 0x30 && b2 <= 0x39 {
			if i+3 >= len(raw) {
				return false
			}
			b3, b4 := raw[i+2], raw[i+3]
			if b3 >= 0x81 && b3 <= 0xFE && b4 >= 0x30 && b4 <= 0x39 {
				i += 4
				continue
			}
			return false
		}
		return false
	}
	return true
}

// DecodeOutput mirrors tasks._decode_output: try strict UTF-8, then strict
// GB18030, then strict CP932 (Shift_JIS/Windows-31J), finally UTF-8 with
// per-byte U+FFFD replacement. Trailing newline handling is done by FoldLine.
func DecodeOutput(raw []byte) string {
	if utf8.Valid(raw) {
		return string(raw)
	}
	if validateGB18030(raw) {
		if text, ok := decodeStrict(raw, func(b []byte) ([]byte, error) {
			return simplifiedchinese.GB18030.NewDecoder().Bytes(b)
		}); ok {
			return text
		}
	}
	if text, ok := decodeCP932Strict(raw); ok {
		return text
	}
	return decodeUTF8Replace(raw)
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
