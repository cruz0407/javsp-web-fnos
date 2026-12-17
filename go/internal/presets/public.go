package presets

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/crawlerconfig"
	"javsp-go/internal/httpsrv"
)

// sensitiveKeyRE mirrors server._SENSITIVE_CONFIG_KEY.
var sensitiveKeyRE = regexp.MustCompile(`(?i)pass(?:word|wd)?|secret|token|api[_-]?key|access[_-]?key|app[_-]?(?:id|key|secret)|cookies?|authori[sz]ation|credential|private[_-]?key|session|signature|uuid`)

// redactedValue mirrors server._REDACTED.
const redactedValue = "********"

// redactURL mirrors server._redact_url: userinfo and sensitive query
// parameters are masked, the rest of the URL is preserved.
func redactURL(value string) string {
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

// redactConfigValue mirrors server._redact_config.
func redactConfigValue(value any, key string, inherited bool) any {
	sensitive := inherited || (key != "" && sensitiveKeyRE.MatchString(key))
	switch typed := value.(type) {
	case *pyjson.OrderedMap:
		if typed == nil {
			return typed
		}
		out := pyjson.NewOrderedMap()
		for _, childKey := range typed.Keys() {
			item, _ := typed.Get(childKey)
			out.Set(childKey, redactConfigValue(item, childKey, sensitive))
		}
		return out
	case []any:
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
		return redactURL(text)
	}
	return value
}

// redactConfig mirrors server._redact_config(value) with the top-level key "".
func redactConfig(value any) any {
	return redactConfigValue(value, "", false)
}

// redactedYAML mirrors server._redacted_yaml: non-mapping or unparseable
// documents redact to an empty string.
func redactedYAML(content string) string {
	if strings.TrimSpace(content) == "" {
		return ""
	}
	value, yamlErr := parseYAML(content)
	if yamlErr != nil {
		return ""
	}
	object, ok := value.(*pyjson.OrderedMap)
	if !ok || object == nil {
		return ""
	}
	if object.Len() == 0 {
		return ""
	}
	return dumpYAML(redactConfig(object))
}

// pythonInt mirrors `int(value)` for the task_concurrency clamp.
func pythonInt(value any) (int64, bool) {
	switch v := value.(type) {
	case int:
		return int64(v), true
	case int64:
		return v, true
	case float64:
		return int64(v), true
	case bool:
		if v {
			return 1, true
		}
		return 0, true
	case pyjson.Number:
		if !strings.ContainsAny(string(v), ".eE") {
			var parsed int64
			if _, err := fmt.Sscan(string(v), &parsed); err == nil {
				return parsed, true
			}
		}
		return 0, false
	case string:
		text := strings.TrimSpace(v)
		var parsed int64
		if _, err := fmt.Sscan(text, &parsed); err == nil {
			return parsed, true
		}
		return 0, false
	default:
		return 0, false
	}
}

// publicPreset mirrors server._public_preset: the full preset payload with
// form_text/form_values, effective crawler selection and the copy-crawler
// description.
func (s *Service) publicPreset(preset *pyjson.OrderedMap) *pyjson.OrderedMap {
	result := pyjson.NewOrderedMap()
	for _, key := range preset.Keys() {
		value, _ := preset.Get(key)
		result.Set(key, value)
	}
	concurrency := int64(1)
	if value, has := result.Get("task_concurrency"); has {
		if parsed, ok := pythonInt(value); ok {
			concurrency = parsed
		}
	} else {
		concurrency = 1
	}
	if concurrency < 1 {
		concurrency = 1
	}
	if concurrency > 32 {
		concurrency = 32
	}
	result.Set("task_concurrency", concurrency)

	base := s.store.BaseConfig()
	var parsed *pyjson.OrderedMap
	if mode, _ := result.Get("mode"); mode == "form" {
		formValue, _ := result.Get("form")
		formMap, isMap := formValue.(*pyjson.OrderedMap)
		if !isMap || formMap == nil || !truthy(formMap) {
			formMap = pyjson.NewOrderedMap()
		}
		parsed = httpsrv.MigrateTranslationEngines(formMap)
		filtered, _, _ := s.effectiveCrawlerSelection(parsed)
		result.Set("form", filtered)
		formText := pyjson.NewOrderedMap()
		for _, section := range filtered.Keys() {
			value, _ := filtered.Get(section)
			formText.Set(section, dumpYAML(value))
		}
		result.Set("form_text", formText)
	} else if contentValue, hasContent := result.Get("content"); hasContent && truthy(contentValue) {
		content := pyStr(contentValue)
		var loaded *pyjson.OrderedMap
		if value, yamlErr := parseYAML(content); yamlErr == nil {
			if object, ok := value.(*pyjson.OrderedMap); ok && object != nil {
				loaded = object
			}
		}
		if loaded != nil {
			parsed = httpsrv.MigrateTranslationEngines(loaded)
			filtered, _, changed := s.effectiveCrawlerSelection(parsed)
			if changed {
				result.Set("content", dumpYAML(filtered))
			}
			formText := pyjson.NewOrderedMap()
			for _, section := range filtered.Keys() {
				value, _ := filtered.Get(section)
				if _, isMap := value.(*pyjson.OrderedMap); isMap {
					formText.Set(section, dumpYAML(value))
				}
			}
			result.Set("form_text", formText)
		} else {
			parsed = nil
		}
	}
	if parsed == nil {
		parsed = pyjson.NewOrderedMap()
	}
	formValues, warnings, _ := s.effectiveCrawlerSelection(mergeConfig(base, parsed))
	result.Set("form_values", formValues)
	warningList := make([]any, 0, len(warnings))
	for _, item := range warnings {
		warningList = append(warningList, item)
	}
	result.Set("crawler_warnings", warningList)

	var copyValue any
	if formValues != nil {
		if copywritingValue, has := formValues.Get("copywriting"); has {
			if copywriting, isMap := copywritingValue.(*pyjson.OrderedMap); isMap && copywriting != nil {
				if value, hasCopy := copywriting.Get("copy_crawlers"); hasCopy {
					copyValue = value
				}
			}
		}
	}
	ctx := s.crawlerContext()
	description := crawlerconfig.DescribeCopySources(copyValue, ctx.builtIns, ctx.custom, ctx.disabled, ctx.decisions)
	details := make([]any, 0, len(description.Details))
	for _, item := range description.Details {
		details = append(details, item)
	}
	result.Set("copy_crawler_details", details)
	result.Set("copy_crawler_all_unavailable", description.AllUnavailable)
	merged := append([]string{}, warnings...)
	merged = append(merged, description.Warnings...)
	finalWarnings := make([]any, 0, len(merged))
	for _, item := range dedupeStrings(merged) {
		finalWarnings = append(finalWarnings, item)
	}
	result.Set("crawler_warnings", finalWarnings)
	return result
}

// operatorPreset mirrors server._operator_preset: the allow-listed fields an
// operator needs, with every credential masked.
func (s *Service) operatorPreset(preset *pyjson.OrderedMap) *pyjson.OrderedMap {
	result := pyjson.NewOrderedMap()
	for _, key := range []string{"id", "name", "mode", "task_concurrency", "created_at", "updated_at"} {
		if value, has := preset.Get(key); has {
			result.Set(key, value)
		}
	}
	formValue, _ := preset.Get("form")
	if formValue == nil {
		formValue = pyjson.NewOrderedMap()
	}
	form := redactConfig(formValue)
	result.Set("form", form)
	formValuesValue, _ := preset.Get("form_values")
	if formValuesValue == nil {
		formValuesValue = pyjson.NewOrderedMap()
	}
	result.Set("form_values", redactConfig(formValuesValue))
	contentValue, _ := preset.Get("content")
	redactedContent := redactedYAML(pyStr(contentValue))
	result.Set("content", redactedContent)

	var source any = form
	if mode, _ := preset.Get("mode"); mode != "form" {
		if redactedContent != "" {
			if value, yamlErr := parseYAML(redactedContent); yamlErr == nil {
				source = value
			} else {
				source = nil
			}
		} else {
			source = nil
		}
	}
	formText := pyjson.NewOrderedMap()
	if sourceMap, isMap := source.(*pyjson.OrderedMap); isMap && sourceMap != nil {
		for _, section := range sourceMap.Keys() {
			value, _ := sourceMap.Get(section)
			if _, isSectionMap := value.(*pyjson.OrderedMap); isSectionMap {
				formText.Set(section, dumpYAML(value))
			}
		}
	}
	result.Set("form_text", formText)
	result.Set("redacted", true)
	if value, has := preset.Get("crawler_warnings"); has {
		result.Set("crawler_warnings", value)
	} else {
		result.Set("crawler_warnings", []any{})
	}
	if value, has := preset.Get("copy_crawler_details"); has {
		result.Set("copy_crawler_details", value)
	} else {
		result.Set("copy_crawler_details", []any{})
	}
	allUnavailable := false
	if value, has := preset.Get("copy_crawler_all_unavailable"); has {
		allUnavailable = truthy(value)
	}
	result.Set("copy_crawler_all_unavailable", allUnavailable)
	return result
}
