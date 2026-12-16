package httpsrv

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var sensitiveKeyRE = regexp.MustCompile(`(?i)pass(?:word|wd)?|secret|token|api[_-]?key|access[_-]?key|app[_-]?(?:id|key|secret)|cookies?|authori[sz]ation|credential|private[_-]?key|session|signature|uuid`)

// VendorConfigPath resolves the bundled JavSP default config.yml.
func (s *Server) VendorConfigPath() string {
	if s.Deps.VendorConfigPath != "" {
		return s.Deps.VendorConfigPath
	}
	dir := strings.TrimSpace(os.Getenv("JAVSP_VENDOR_DIR"))
	if dir == "" {
		dir = filepath.Join("vendor", "JavSP")
	}
	candidate := filepath.Join(dir, "config.yml")
	if _, err := os.Stat(candidate); err == nil {
		return candidate
	}
	// Go tests run with cwd=go/internal/httpsrv; look up the repo root too.
	for _, prefix := range []string{"..", "../..", "../../.."} {
		other := filepath.Join(prefix, "vendor", "JavSP", "config.yml")
		if _, err := os.Stat(other); err == nil {
			return other
		}
	}
	return candidate
}

func (s *Server) configPath() string {
	if dir := s.DataDir(); dir != "" {
		return filepath.Join(dir, "config.yml")
	}
	return ""
}

func (s *Server) readConfigContent() string {
	path := s.configPath()
	if path == "" {
		return ""
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(raw)
}

// baseConfig mirrors server._base_config -> config_validation.load_base_config:
// vendor defaults merged with the current local config.
func (s *Server) baseConfig() *OrderedMap {
	base := NewOrderedMap()
	if raw, err := os.ReadFile(s.VendorConfigPath()); err == nil {
		if parsed, yamlErr := ParseYAML(string(raw)); yamlErr == nil {
			if obj, ok := parsed.(*OrderedMap); ok && obj != nil {
				base = obj
			}
		}
	}
	if content := s.readConfigContent(); content != "" {
		if parsed, yamlErr := ParseYAML(content); yamlErr == nil {
			if obj, ok := parsed.(*OrderedMap); ok && obj != nil {
				base = MergeConfig(base, obj)
			}
		}
	}
	return base
}

func writeConfigContent(dir, content string) error {
	if dir == "" {
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "config.yml"), []byte(content), 0o644)
}

// GetConfigHandler implements GET /api/config.
func (s *Server) GetConfigHandler(w http.ResponseWriter, r *http.Request) *HTTPError {
	if _, authErr := s.RequireAdmin(r); authErr != nil {
		return authErr
	}
	content := s.readConfigContent()
	parsed, yamlErr := ParseYAML(content)
	if yamlErr != nil {
		parsed = NewOrderedMap().Set("_error", YAMLErrorMessage(yamlErr, ""))
	}
	if parsed == nil {
		parsed = NewOrderedMap()
	}
	if obj, ok := parsed.(*OrderedMap); ok {
		payload := NewOrderedMap().Set("content", content).Set("parsed", obj).Set("crawler_warnings", []any{})
		WriteJSON(w, http.StatusOK, payload)
		return nil
	}
	WriteJSON(w, http.StatusOK, NewOrderedMap().Set("content", content).Set("parsed", parsed))
	return nil
}

// UpdateConfigHandler implements PUT /api/config.
func (s *Server) UpdateConfigHandler(w http.ResponseWriter, r *http.Request) *HTTPError {
	if _, authErr := s.RequireAdmin(r); authErr != nil {
		return authErr
	}
	body, err := jsonBody(r)
	if err != nil {
		return ErrHTTP(http.StatusUnprocessableEntity, "请求内容格式无效")
	}
	content, _ := mustGet(body, "content").(string)
	if content == "" {
		return ErrHTTP(http.StatusUnprocessableEntity, "请求内容格式无效")
	}
	parsed, yamlErr := ParseYAML(content)
	if yamlErr != nil {
		return ErrHTTP(http.StatusBadRequest, YAMLErrorMessage(yamlErr, ""))
	}
	obj, ok := parsed.(*OrderedMap)
	if !ok || obj == nil {
		return ErrHTTP(http.StatusBadRequest, "配置文件最外层应按“配置项: 内容”填写，不能是列表或一段普通文字")
	}
	merged := MigrateTranslationEngines(MergeConfig(s.baseConfig(), obj))
	if err := ValidateConfigData(merged); err != nil {
		return ErrHTTP(http.StatusBadRequest, err.Error())
	}
	if err := writeConfigContent(s.DataDir(), content); err != nil {
		return ErrHTTP(http.StatusInternalServerError, "配置保存失败："+err.Error())
	}
	WriteJSON(w, http.StatusOK, NewOrderedMap().Set("ok", true))
	return nil
}

// PresetConvertHandler implements POST /api/presets/convert. YAML parsing and
// validation messages match the Python endpoint; credential redaction applies
// to non-admin callers.
func (s *Server) PresetConvertHandler(w http.ResponseWriter, r *http.Request) *HTTPError {
	user, authErr := s.CurrentUser(r)
	if authErr != nil {
		return authErr
	}
	body, err := jsonBody(r)
	if err != nil {
		return ErrHTTP(http.StatusUnprocessableEntity, "请求内容格式无效")
	}
	mode := mustGet(body, "mode")
	base := s.baseConfig()
	var overrides *OrderedMap
	contentValue, hasContent := body.Get("content")
	content, _ := contentValue.(string)
	if mode == "yaml" {
		if !hasContent || content == "" {
			return ErrHTTP(http.StatusBadRequest, "YAML 内容不能为空")
		}
		parsed, yamlErr := ParseYAML(content)
		if yamlErr != nil {
			return ErrHTTP(http.StatusBadRequest, YAMLErrorMessage(yamlErr, ""))
		}
		obj, ok := parsed.(*OrderedMap)
		if !ok || obj == nil {
			return ErrHTTP(http.StatusBadRequest, "配置文件最外层应按“配置项: 内容”填写，不能是列表或一段普通文字")
		}
		overrides = obj
	} else if mode == "form" {
		form, ok := mustGet(body, "form").(*OrderedMap)
		if !ok {
			return ErrHTTP(http.StatusUnprocessableEntity, "请求内容格式无效")
		}
		normalized, formErr := normalizeForm(form, base)
		if formErr != nil {
			return formErr
		}
		overrides = normalized
	} else {
		return ErrHTTP(http.StatusUnprocessableEntity, "请求参数无效：mode")
	}
	merged := MigrateTranslationEngines(MergeConfig(base, overrides))
	if err := ValidateConfigData(merged); err != nil {
		return ErrHTTP(http.StatusBadRequest, err.Error())
	}
	if mode == "yaml" {
		result := NewOrderedMap().Set("form", merged).Set("crawler_warnings", []any{})
		if user.Role == "admin" {
			WriteJSON(w, http.StatusOK, result)
		} else {
			result.Set("form", redactConfig(merged))
			WriteJSON(w, http.StatusOK, result)
		}
		return nil
	}
	if user.Role == "admin" {
		WriteJSON(w, http.StatusOK, NewOrderedMap().
			Set("content", DumpYAML(merged)).Set("crawler_warnings", []any{}))
	} else {
		WriteJSON(w, http.StatusOK, NewOrderedMap().
			Set("content", DumpYAML(redactConfig(merged))).Set("crawler_warnings", []any{}))
	}
	return nil
}

// CreatePresetHandler implements the YAML validation edge of POST /api/presets;
// persistence belongs to A2's data/ writer and remains a labelled stub.
func (s *Server) CreatePresetHandler(w http.ResponseWriter, r *http.Request) *HTTPError {
	if _, authErr := s.RequireAdmin(r); authErr != nil {
		return authErr
	}
	body, err := jsonBody(r)
	if err != nil {
		return ErrHTTP(http.StatusUnprocessableEntity, "请求内容格式无效")
	}
	mode := ""
	if value, ok := body.Get("mode"); ok {
		mode, _ = value.(string)
	}
	if mode == "yaml" {
		content, _ := mustGet(body, "content").(string)
		if content == "" {
			return ErrHTTP(http.StatusBadRequest, "YAML 预设不能为空")
		}
		parsed, yamlErr := ParseYAML(content)
		if yamlErr != nil {
			return ErrHTTP(http.StatusBadRequest, YAMLErrorMessage(yamlErr, ""))
		}
		if _, ok := parsed.(*OrderedMap); !ok {
			return ErrHTTP(http.StatusBadRequest, "配置文件最外层应按“配置项: 内容”填写，不能是列表或一段普通文字")
		}
		merged := MigrateTranslationEngines(MergeConfig(s.baseConfig(), parsed.(*OrderedMap)))
		if err := ValidateConfigData(merged); err != nil {
			return ErrHTTP(http.StatusBadRequest, err.Error())
		}
	}
	w.Header().Set("X-JavSP-Stub", "1")
	return ErrHTTP(http.StatusNotImplemented, "预设保存需由 A2 data/ 单写者提供；请协调者 wiring")
}

// normalizeForm mirrors server._normalize_form's YAML handling and validation
// messages (coercion/selection pruning is a documented coordinator gap).
func normalizeForm(form, base *OrderedMap) (*OrderedMap, *HTTPError) {
	normalized := NewOrderedMap()
	for _, section := range form.Keys() {
		value := mustGet(form, section)
		var sectionMap *OrderedMap
		switch t := value.(type) {
		case string:
			parsed, yamlErr := ParseYAML(t)
			if yamlErr != nil {
				return nil, ErrHTTP(http.StatusBadRequest, YAMLErrorMessage(yamlErr, section))
			}
			if parsed == nil {
				sectionMap = NewOrderedMap()
			} else if obj, ok := parsed.(*OrderedMap); ok {
				sectionMap = obj
			} else {
				return nil, ErrHTTP(http.StatusBadRequest,
					fmt.Sprintf("分类 %s 应按“配置项: 内容”填写，不能是列表或一段普通文字", section))
			}
		case *OrderedMap:
			sectionMap = t
		default:
			return nil, ErrHTTP(http.StatusBadRequest, fmt.Sprintf("分类 %s 必须是 YAML 文本或对象", section))
		}
		sectionMap = dropEmptyStrings(sectionMap).(*OrderedMap)
		normalized.Set(section, sectionMap)
	}
	return normalized, nil
}

func dropEmptyStrings(value any) any {
	switch t := value.(type) {
	case *OrderedMap:
		out := NewOrderedMap()
		for _, key := range t.Keys() {
			item := mustGet(t, key)
			if text, ok := item.(string); ok && strings.TrimSpace(text) == "" {
				continue
			}
			cleaned := dropEmptyStrings(item)
			if cleaned == nil {
				continue
			}
			out.Set(key, cleaned)
		}
		return out
	case []any:
		out := make([]any, 0, len(t))
		for _, item := range t {
			out = append(out, dropEmptyStrings(item))
		}
		return out
	case string:
		if strings.TrimSpace(t) == "" {
			return nil
		}
		return t
	default:
		return value
	}
}

func redactConfig(value any) *OrderedMap {
	obj, ok := value.(*OrderedMap)
	if !ok || obj == nil {
		return NewOrderedMap()
	}
	out := NewOrderedMap()
	for _, key := range obj.Keys() {
		item := mustGet(obj, key)
		if sensitiveKeyRE.MatchString(key) {
			switch item.(type) {
			case *OrderedMap, []any:
				out.Set(key, redactConfigValue(item))
			default:
				out.Set(key, "********")
			}
			continue
		}
		out.Set(key, redactConfigValue(item))
	}
	return out
}

func redactConfigValue(value any) any {
	switch t := value.(type) {
	case *OrderedMap:
		return redactConfig(t)
	case []any:
		out := make([]any, 0, len(t))
		for _, item := range t {
			out = append(out, redactConfigValue(item))
		}
		return out
	default:
		return value
	}
}

// DumpYAML renders a simple block-style YAML document for preset conversion.
func DumpYAML(value any) string {
	var b strings.Builder
	dumpYAMLValue(&b, value, 0)
	return b.String()
}

func dumpYAMLValue(b *strings.Builder, value any, indent int) {
	pad := strings.Repeat(" ", indent)
	switch t := value.(type) {
	case *OrderedMap:
		if t == nil || t.Len() == 0 {
			b.WriteString("{}\n")
			return
		}
		for _, key := range t.Keys() {
			item := mustGet(t, key)
			switch child := item.(type) {
			case *OrderedMap:
				if child.Len() == 0 {
					fmt.Fprintf(b, "%s%s: {}\n", pad, yamlKey(key))
				} else {
					fmt.Fprintf(b, "%s%s:\n", pad, yamlKey(key))
					dumpYAMLValue(b, child, indent+2)
				}
			case []any:
				if len(child) == 0 {
					fmt.Fprintf(b, "%s%s: []\n", pad, yamlKey(key))
				} else {
					fmt.Fprintf(b, "%s%s:\n", pad, yamlKey(key))
					dumpYAMLValue(b, child, indent+2)
				}
			default:
				fmt.Fprintf(b, "%s%s: %s\n", pad, yamlKey(key), yamlScalar(item))
			}
		}
	case []any:
		for _, item := range t {
			switch child := item.(type) {
			case *OrderedMap:
				if child.Len() == 0 {
					fmt.Fprintf(b, "%s- {}\n", pad)
					continue
				}
				keys := child.Keys()
				first := keys[0]
				firstValue := mustGet(child, first)
				if sub, ok := firstValue.(*OrderedMap); ok && sub.Len() > 0 {
					fmt.Fprintf(b, "%s- %s:\n", pad, yamlKey(first))
					dumpYAMLValue(b, sub, indent+4)
				} else if list, ok := firstValue.([]any); ok && len(list) > 0 {
					fmt.Fprintf(b, "%s- %s:\n", pad, yamlKey(first))
					dumpYAMLValue(b, list, indent+4)
				} else {
					fmt.Fprintf(b, "%s- %s: %s\n", pad, yamlKey(first), yamlScalar(firstValue))
				}
				for _, key := range keys[1:] {
					item := mustGet(child, key)
					if sub, ok := item.(*OrderedMap); ok && sub.Len() > 0 {
						fmt.Fprintf(b, "%s  %s:\n", pad, yamlKey(key))
						dumpYAMLValue(b, sub, indent+4)
					} else if list, ok := item.([]any); ok && len(list) > 0 {
						fmt.Fprintf(b, "%s  %s:\n", pad, yamlKey(key))
						dumpYAMLValue(b, list, indent+4)
					} else {
						fmt.Fprintf(b, "%s  %s: %s\n", pad, yamlKey(key), yamlScalar(item))
					}
				}
			default:
				fmt.Fprintf(b, "%s- %s\n", pad, yamlScalar(child))
			}
		}
	default:
		fmt.Fprintf(b, "%s%s\n", pad, yamlScalar(value))
	}
}

func yamlKey(key string) string {
	if key == "" || strings.ContainsAny(key, ":#{}[],&*?|-<>=!%@`\"' \t") {
		return "'" + strings.ReplaceAll(key, "'", "''") + "'"
	}
	return key
}

func yamlScalar(value any) string {
	switch t := value.(type) {
	case nil:
		return "null"
	case bool:
		if t {
			return "true"
		}
		return "false"
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	case float64:
		return pythonFloatStr(t)
	case string:
		if t == "" {
			return "''"
		}
		lower := strings.ToLower(t)
		needsQuote := strings.ContainsAny(t, ":#{}[],&*?|-<>=!%@`\"'\n\t") ||
			strings.TrimSpace(t) != t || lower == "true" || lower == "false" || lower == "null" ||
			lower == "yes" || lower == "no" || lower == "on" || lower == "off" || lower == "~" ||
			yamlIntRE.MatchString(t) || yamlFloatRE.MatchString(t)
		if needsQuote {
			escaped := strings.ReplaceAll(t, "'", "''")
			return "'" + escaped + "'"
		}
		return t
	default:
		return yamlScalar(fmt.Sprint(t))
	}
}

// SortedKeys returns the object's keys in lexical order (helpers/tests).
func SortedKeys(obj *OrderedMap) []string {
	out := append([]string{}, obj.Keys()...)
	sort.Strings(out)
	return out
}
