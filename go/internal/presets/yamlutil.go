package presets

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/httpsrv"
)

func statFile(path string) (os.FileInfo, error) { return os.Stat(path) }

func sscanInt(text string, out *int64) (int, error) {
	parsed, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64)
	if err != nil {
		return 0, err
	}
	*out = parsed
	return 1, nil
}

func sscanFloat(text string, out *float64) (int, error) {
	parsed, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
	if err != nil {
		return 0, err
	}
	*out = parsed
	return 1, nil
}

func readFile(path string) ([]byte, error) { return os.ReadFile(path) }

func joinPath(parts ...string) string { return filepath.Join(parts...) }

// parseYAML mirrors yaml.safe_load over the A1 parser. PyYAML writes block
// sequences at their parent key's indent (`key:\n- item`), which
// httpsrv.ParseYAML rejects as "unexpected indentation"; normalizeYAMLLists
// re-indents those runs first so preset YAML round-trips both ways.
func parseYAML(text string) (any, *httpsrv.YAMLError) {
	return httpsrv.ParseYAML(normalizeYAMLLists(text))
}

// normalizeYAMLLists re-indents PyYAML-style block sequences (dashes at the
// same indent as their parent key) by two spaces, including the item's
// continuation lines. Error line numbers are preserved; error columns on a
// re-indented line shift by the added indent.
func normalizeYAMLLists(text string) string {
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	inRun := false
	base := 0
	prevIndent := -1
	prevTrimmed := ""
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			out = append(out, line)
			continue
		}
		indent := leadingSpaces(line)
		isSeq := trimmed == "-" || strings.HasPrefix(trimmed, "- ")
		if inRun {
			if indent > base || (indent == base && isSeq) {
				out = append(out, strings.Repeat(" ", indent+2)+trimmed)
				prevIndent, prevTrimmed = indent, trimmed
				continue
			}
			inRun = false
		}
		if isSeq && prevIndent == indent && isMappingKey(prevTrimmed) {
			inRun = true
			base = indent
			out = append(out, strings.Repeat(" ", indent+2)+trimmed)
			prevIndent, prevTrimmed = indent, trimmed
			continue
		}
		out = append(out, line)
		prevIndent, prevTrimmed = indent, trimmed
	}
	return strings.Join(out, "\n")
}

func leadingSpaces(line string) int {
	count := 0
	for count < len(line) && line[count] == ' ' {
		count++
	}
	return count
}

// isMappingKey reports whether a trimmed line opens a mapping key whose value
// starts on the next line.
func isMappingKey(trimmed string) bool {
	if trimmed == "" || strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "#") {
		return false
	}
	if !strings.HasSuffix(trimmed, ":") {
		return false
	}
	// Guard against quoted keys with a colon inside.
	return strings.Count(trimmed, ":") >= 1
}

// parseConfigYAML mirrors `yaml.safe_load(text) or {}` for the config surface:
// a non-mapping document yields nil (Python then falls back to {}).
func parseConfigYAML(text string) *pyjson.OrderedMap {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	parsed, yamlErr := parseYAML(text)
	if yamlErr != nil || parsed == nil {
		return nil
	}
	object, ok := parsed.(*pyjson.OrderedMap)
	if !ok || object == nil {
		return nil
	}
	return object
}

// mergeConfig mirrors config_merge.merge_config (server._deep_merge).
func mergeConfig(base, override *pyjson.OrderedMap) *pyjson.OrderedMap {
	if base == nil {
		base = pyjson.NewOrderedMap()
	}
	if override == nil {
		return base.Clone()
	}
	return httpsrv.MergeConfig(base, override)
}

// dumpYAML mirrors `yaml.safe_dump(value or {}, allow_unicode=True,
// sort_keys=False)`. Documented deviation: httpsrv.DumpYAML indents sequence
// items two spaces under their key while PyYAML keeps them at the parent
// indent, so multi-line list sections differ in whitespace only.
func dumpYAML(value any) string {
	if !pyjson.Truthy(value) {
		return "{}\n"
	}
	return httpsrv.DumpYAML(value)
}

// pyStr mirrors Python str(value) for the JSON shapes the API carries.
func pyStr(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return v
	case bool:
		if v {
			return "True"
		}
		return "False"
	case int:
		return pyjson.DumpString(v)
	case int64:
		return pyjson.DumpString(v)
	case float64:
		return pyjson.FormatFloat(v)
	case json.Number:
		return string(v)
	case pyjson.Number:
		return string(v)
	default:
		return pyjson.DumpString(v)
	}
}

// truthy mirrors Python `bool(value)`.
func truthy(value any) bool { return pyjson.Truthy(value) }

// dedupeStrings mirrors list(dict.fromkeys(items)).
func dedupeStrings(items []string) []string {
	out := make([]string, 0, len(items))
	seen := map[string]bool{}
	for _, item := range items {
		if seen[item] {
			continue
		}
		seen[item] = true
		out = append(out, item)
	}
	return out
}

// numbersToNative converts the ordered JSON tree's Number literals into
// int64/float64 so downstream YAML dumping and validation see Python-typed
// numbers.
func numbersToNative(value any) any {
	switch v := value.(type) {
	case pyjson.Number:
		literal := string(v)
		if !strings.ContainsAny(literal, ".eE") {
			var parsed int64
			if _, err := sscanInt(literal, &parsed); err == nil {
				return parsed
			}
		}
		var parsed float64
		if _, err := sscanFloat(literal, &parsed); err == nil {
			return parsed
		}
		return literal
	case json.Number:
		return numbersToNative(pyjson.Number(v))
	case *pyjson.OrderedMap:
		if v == nil {
			return v
		}
		out := pyjson.NewOrderedMap()
		for _, key := range v.Keys() {
			item, _ := v.Get(key)
			out.Set(key, numbersToNative(item))
		}
		return out
	case []any:
		out := make([]any, 0, len(v))
		for _, item := range v {
			out = append(out, numbersToNative(item))
		}
		return out
	default:
		return value
	}
}
