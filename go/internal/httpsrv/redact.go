package httpsrv

import (
	"net/url"
	"regexp"
	"sort"
	"strings"
)

// sensitiveKeyRE mirrors server._SENSITIVE_CONFIG_KEY and presets.sensitiveKeyRE.
var sensitiveKeyRE = regexp.MustCompile(`(?i)pass(?:word|wd)?|secret|token|api[_-]?key|access[_-]?key|app[_-]?(?:id|key|secret)|cookies?|authori[sz]ation|credential|private[_-]?key|session|signature|uuid`)

// redactedValue mirrors server._REDACTED.
const redactedValue = "********"

// RedactURL mirrors server._redact_url: userinfo and sensitive query
// parameters are masked while the rest of the URL is preserved.
func RedactURL(value string) string {
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return value
	}
	host := parsed.Host
	if parsed.User != nil {
		host = redactedValue + "@" + host
	}
	query := parsed.RawQuery
	if query != "" {
		parts := strings.Split(query, "&")
		for index, pair := range parts {
			if !strings.Contains(pair, "=") {
				continue
			}
			key := pair[:strings.Index(pair, "=")]
			if sensitiveKeyRE.MatchString(key) {
				parts[index] = key + "=" + redactedValue
			}
		}
		query = strings.Join(parts, "&")
	}
	rebuilt := parsed.Scheme + "://" + host + parsed.EscapedPath()
	if query != "" {
		rebuilt += "?" + query
	}
	if parsed.Fragment != "" {
		rebuilt += "#" + parsed.Fragment
	}
	return rebuilt
}

// redactConfigValue mirrors server._redact_config: sensitive keys mask their
// nested values through inherited state, and every string is URL-redacted.
func redactConfigValue(value any, key string, inherited bool) any {
	sensitive := inherited || (key != "" && sensitiveKeyRE.MatchString(key))
	switch typed := value.(type) {
	case *OrderedMap:
		if typed == nil {
			return typed
		}
		out := NewOrderedMap()
		for _, childKey := range typed.Keys() {
			item, _ := typed.Get(childKey)
			out.Set(childKey, redactConfigValue(item, childKey, sensitive))
		}
		return out
	case map[string]any:
		keys := make([]string, 0, len(typed))
		for childKey := range typed {
			keys = append(keys, childKey)
		}
		sort.Strings(keys)
		out := NewOrderedMap()
		for _, childKey := range keys {
			out.Set(childKey, redactConfigValue(typed[childKey], childKey, sensitive))
		}
		return out
	case []any:
		out := make([]any, 0, len(typed))
		for _, item := range typed {
			out = append(out, redactConfigValue(item, key, sensitive))
		}
		return out
	case []string:
		out := make([]any, 0, len(typed))
		for _, item := range typed {
			out = append(out, redactConfigValue(item, key, sensitive))
		}
		return out
	}
	if sensitive && value != nil {
		if _, isBool := value.(bool); !isBool {
			if text, isText := value.(string); !isText || text != "" {
				return redactedValue
			}
		}
	}
	if text, isText := value.(string); isText {
		return RedactURL(text)
	}
	return value
}

// redactConfig mirrors server._redact_config(value) with the top-level key "".
func redactConfig(value any) *OrderedMap {
	redacted, _ := redactConfigValue(value, "", false).(*OrderedMap)
	if redacted == nil {
		return NewOrderedMap()
	}
	return redacted
}
