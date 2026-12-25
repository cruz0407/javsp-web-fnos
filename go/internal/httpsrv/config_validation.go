package httpsrv

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// ValidationError mirrors the pydantic error dict subset that
// config_validation.format_validation_errors consumes.
type ValidationError struct {
	Type string
	Loc  []any
	Msg  string
	Ctx  map[string]any
}

// ValidationMessage mirrors config_validation._validation_message.
func ValidationMessage(err ValidationError) string {
	kind := err.Type
	location := err.Loc
	contains := func(name string) bool {
		for _, part := range location {
			if text, ok := part.(string); ok && text == name {
				return true
			}
		}
		return false
	}
	if strings.HasPrefix(kind, "url_") && contains("proxy_server") {
		return "请输入完整的网址，例如 http://127.0.0.1:7890 或 socks5://127.0.0.1:7890"
	}
	if kind == "string_pattern_mismatch" && contains("media_types") && len(location) > 0 && fmt.Sprint(location[len(location)-1]) == "id" {
		return "请以小写字母开头，只使用小写字母、数字和下划线，最多 40 个字符"
	}
	type bound struct {
		key      string
		template string
	}
	bounds := map[string]bound{
		"greater_than":       {"gt", "请输入大于 {} 的数字"},
		"greater_than_equal": {"ge", "请输入不小于 {} 的数字"},
		"less_than":          {"lt", "请输入小于 {} 的数字"},
		"less_than_equal":    {"le", "请输入不大于 {} 的数字"},
		"multiple_of":        {"multiple_of", "请输入 {} 的整数倍"},
		"string_too_short":   {"min_length", "至少填写 {} 个字符"},
		"string_too_long":    {"max_length", "最多填写 {} 个字符"},
		"too_short":          {"min_length", "至少填写 {} 项"},
		"too_long":           {"max_length", "最多填写 {} 项"},
	}
	if b, ok := bounds[kind]; ok {
		if limit, ok := err.Ctx[b.key]; ok && isNumberValue(limit) {
			return strings.Replace(b.template, "{}", formatNumberValue(limit), 1)
		}
	}
	durationLocation := contains("timeout") || contains("sleep_after_scraping") || contains("scrap_interval")
	if kind == "timedelta_type" || kind == "timedelta_parsing" || (kind == "value_error" && durationLocation) {
		return "请填写有效时长，例如 PT10S 表示 10 秒、PT1M 表示 1 分钟"
	}
	if kind == "value_error" {
		message := strings.TrimPrefix(err.Msg, "Value error, ")
		if mediaRuleMessages[message] {
			return message
		}
		if contains("media_types") {
			return "影片分类规则无效，请检查文件名识别规则和番号格式"
		}
	}
	if message, ok := typeMessages[kind]; ok {
		return message
	}
	return "填写内容不符合要求，请检查此项的格式和取值"
}

func isNumberValue(v any) bool {
	switch t := v.(type) {
	case int, int64, float64:
		return true
	case jsonNumber:
		_, err := strconv.ParseFloat(string(t), 64)
		return err == nil
	case bool:
		return false
	}
	return false
}

func formatNumberValue(v any) string {
	switch t := v.(type) {
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	case float64:
		return pythonFloatStr(t)
	case jsonNumber:
		return string(t)
	}
	return fmt.Sprint(v)
}

// FormatValidationErrors mirrors config_validation.format_validation_errors:
// readable Chinese messages without echoing submitted credential values.
func FormatValidationErrors(errors []ValidationError, extraLabels map[string]string) string {
	labels := make(map[string]string, len(fieldLabels)+len(extraLabels))
	for k, v := range fieldLabels {
		labels[k] = v
	}
	for k, v := range extraLabels {
		labels[k] = v
	}
	details := make([]string, 0, len(errors))
	for _, err := range errors {
		parts := make([]string, 0, len(err.Loc))
		for _, part := range err.Loc {
			switch t := part.(type) {
			case int:
				parts = append(parts, fmt.Sprintf("第 %d 项", t+1))
			case int64:
				parts = append(parts, fmt.Sprintf("第 %d 项", t+1))
			case jsonNumber:
				if n, err := strconv.Atoi(string(t)); err == nil {
					parts = append(parts, fmt.Sprintf("第 %d 项", n+1))
				} else {
					parts = append(parts, "自定义配置项")
				}
			case string:
				if label, ok := labels[t]; ok {
					parts = append(parts, label)
				} else {
					parts = append(parts, "自定义配置项")
				}
			default:
				parts = append(parts, "自定义配置项")
			}
		}
		location := strings.Join(parts, " / ")
		if location == "" {
			location = "配置"
		}
		details = append(details, location+"："+ValidationMessage(err))
	}
	return strings.Join(details, "; ")
}

// YAMLErrorMessage mirrors config_validation.yaml_error_message: parser
// coordinates only, never the exception's source excerpt.
func YAMLErrorMessage(err *YAMLError, section string) string {
	prefix := ""
	if section != "" {
		label, ok := fieldLabels[section]
		if !ok {
			label = "配置分组"
		}
		prefix = label + "的 "
	}
	location := ""
	if err != nil && err.HasMark {
		location = fmt.Sprintf("（第 %d 行，第 %d 列）", err.Line, err.Col)
	}
	return prefix + "YAML 格式错误" + location + "，请检查缩进、冒号、括号和特殊字符。"
}

// MigrateTranslationEngines mirrors config_validation.migrate_translation_engines.
func MigrateTranslationEngines(config *OrderedMap) *OrderedMap {
	if config == nil {
		return nil
	}
	translatorValue, hasTranslator := config.Get("translator")
	translator, isMap := translatorValue.(*OrderedMap)
	if !hasTranslator || !isMap || translator == nil {
		result := config.Clone()
		result.Set("translator", NewOrderedMap().Set("translation_engines", []any{}))
		return result
	}
	if translator.Has("translation_engines") {
		return config
	}
	result := config.Clone()
	updated := translator.Clone()
	engine := mustGet(translator, "engine")
	engineObj, engineIsMap := engine.(*OrderedMap)
	engines := []any{}
	if engineIsMap && engineObj != nil {
		if name, ok := engineObj.Get("name"); ok && Truthy(name) {
			engines = append(engines, engine)
		}
	}
	updated.Set("translation_engines", engines)
	result.Set("translator", updated)
	return result
}

// MergeConfig mirrors config_merge.merge_config.
func MergeConfig(base, override *OrderedMap) *OrderedMap {
	result := base.Clone()
	if override == nil {
		return result
	}
	for _, key := range override.Keys() {
		value := mustGet(override, key)
		existing, _ := result.Get(key)
		existingMap, existingIsMap := existing.(*OrderedMap)
		valueMap, valueIsMap := value.(*OrderedMap)
		if existingIsMap && valueIsMap && existingMap != nil && valueMap != nil {
			result.Set(key, MergeConfig(existingMap, valueMap))
		} else {
			result.Set(key, value)
		}
	}
	return result
}

var mediaIDPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)
var byteSizePattern = regexp.MustCompile(`^[0-9]+(?:\.[0-9]+)?\s*(?:B|KB|KiB|MB|MiB|GB|GiB|TB|TiB|PB|PiB|EB|EiB)$`)
var durationPattern = regexp.MustCompile(`^P(?:(?:[0-9]+(?:\.[0-9]+)?)Y)?(?:(?:[0-9]+(?:\.[0-9]+)?)M)?(?:(?:[0-9]+(?:\.[0-9]+)?)W)?(?:(?:[0-9]+(?:\.[0-9]+)?)D)?(?:T(?:(?:[0-9]+(?:\.[0-9]+)?)H)?(?:(?:[0-9]+(?:\.[0-9]+)?)M)?(?:(?:[0-9]+(?:\.[0-9]+)?)S)?)?$`)

func validDuration(text string) bool {
	if text == "" || !durationPattern.MatchString(text) || !strings.ContainsAny(text, "0123456789") {
		return false
	}
	if idx := strings.Index(text, "T"); idx >= 0 {
		rest := text[idx+1:]
		return rest != "" && rest[0] >= '0' && rest[0] <= '9'
	}
	return true
}

var crawlerIDs = map[string]bool{
	"airav": true, "avsox": true, "avwiki": true, "dl_getchu": true, "fanza": true,
	"fc2": true, "fc2fan": true, "fc2ppvdb": true, "gyutto": true, "jav321": true,
	"javbus": true, "javdb": true, "javlib": true, "javmenu": true, "mgstage": true,
	"missav": true, "njav": true, "prestige": true, "arzon": true, "arzon_iv": true,
}

var translateEngineNames = map[string]bool{
	"baidu": true, "bing": true, "claude": true, "openai": true, "google": true, "mymemory": true,
}

func validURL(value string) bool {
	if strings.TrimSpace(value) != value || strings.ContainsAny(value, " \t\n") {
		return false
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme == "" {
		return false
	}
	if strings.Contains(value, "://") {
		return parsed.Host != ""
	}
	return false
}

type configErrorCollector struct {
	errors []ValidationError
}

func (c *configErrorCollector) add(kind string, loc []any, msg string, ctx map[string]any) {
	c.errors = append(c.errors, ValidationError{Type: kind, Loc: loc, Msg: msg, Ctx: ctx})
}

func loc(parts ...any) []any { return parts }

func (c *configErrorCollector) stringField(parent *OrderedMap, key string, path []any, minLen, maxLen int, required bool) {
	value, present := parent.Get(key)
	if !present {
		if required {
			c.add("missing", append(path, key), "", nil)
		}
		return
	}
	text, ok := value.(string)
	if !ok {
		c.add("string_type", append(path, key), "", nil)
		return
	}
	if minLen > 0 && len([]rune(text)) < minLen {
		c.add("string_too_short", append(path, key), "", map[string]any{"min_length": minLen})
	}
	if maxLen > 0 && len([]rune(text)) > maxLen {
		c.add("string_too_long", append(path, key), "", map[string]any{"max_length": maxLen})
	}
}

func (c *configErrorCollector) boolField(parent *OrderedMap, key string, path []any, required bool) {
	value, present := parent.Get(key)
	if !present {
		if required {
			c.add("missing", append(path, key), "", nil)
		}
		return
	}
	if _, ok := value.(bool); !ok {
		c.add("bool_type", append(path, key), "", nil)
	}
}

func (c *configErrorCollector) intField(parent *OrderedMap, key string, path []any, min, max *int, ctxKey string) {
	value, present := parent.Get(key)
	if !present {
		return
	}
	if _, isBool := value.(bool); isBool {
		c.add("int_type", append(path, key), "", nil)
		return
	}
	var number int
	switch t := value.(type) {
	case int:
		number = t
	case int64:
		number = int(t)
	case float64:
		if t != float64(int(t)) {
			c.add("int_from_float", append(path, key), "", nil)
			return
		}
		number = int(t)
	default:
		c.add("int_type", append(path, key), "", nil)
		return
	}
	if min != nil && number < *min {
		c.add("greater_than_equal", append(path, key), "", map[string]any{ctxKey: *min})
	}
	if max != nil && number > *max {
		c.add("less_than_equal", append(path, key), "", map[string]any{ctxKey: *max})
	}
}

func (c *configErrorCollector) listField(parent *OrderedMap, key string, path []any, required bool) []any {
	value, present := parent.Get(key)
	if !present {
		if required {
			c.add("missing", append(path, key), "", nil)
		}
		return nil
	}
	list, ok := value.([]any)
	if !ok {
		c.add("list_type", append(path, key), "", nil)
		return nil
	}
	return list
}

func (c *configErrorCollector) dictField(parent *OrderedMap, key string, path []any, required bool) *OrderedMap {
	value, present := parent.Get(key)
	if !present {
		if required {
			c.add("missing", append(path, key), "", nil)
		}
		return nil
	}
	obj, ok := value.(*OrderedMap)
	if !ok {
		c.add("dict_type", append(path, key), "", nil)
		return nil
	}
	return obj
}

func validateMediaTypes(c *configErrorCollector, scanner *OrderedMap) {
	list := c.listField(scanner, "media_types", loc("scanner"), false)
	if list == nil {
		return
	}
	fallbackCount := 0
	ids := map[string]bool{}
	duplicate := false
	for index, raw := range list {
		itemPath := loc("scanner", "media_types", index)
		item, ok := raw.(*OrderedMap)
		if !ok {
			c.add("model_type", itemPath, "", nil)
			continue
		}
		idValue, _ := item.Get("id")
		id, _ := idValue.(string)
		if _, present := item.Get("id"); !present {
			c.add("missing", append(itemPath, "id"), "", nil)
		} else if _, ok := idValue.(string); !ok {
			c.add("string_type", append(itemPath, "id"), "", nil)
		} else if !mediaIDPattern.MatchString(id) {
			c.add("string_pattern_mismatch", append(itemPath, "id"), "", map[string]any{"pattern": "^[a-z][a-z0-9_]{0,39}$"})
		}
		if id != "" {
			if ids[id] {
				duplicate = true
			}
			ids[id] = true
		}
		c.stringField(item, "name", itemPath, 1, 80, true)
		detector := "regex"
		if value, present := item.Get("detector"); present && value != nil {
			if text, ok := value.(string); !ok {
				c.add("literal_error", append(itemPath, "detector"), "", nil)
			} else if text != "regex" && text != "cid" && text != "fallback" {
				c.add("literal_error", append(itemPath, "detector"), "", nil)
			} else {
				detector = text
			}
		} else if value, ok := item.Get("fallback"); ok && Truthy(value) {
			detector = "fallback"
		} else if id == "cid" && fmt.Sprint(mustGet(item, "identifier_kind")) == "cid" && !Truthy(mustGet(item, "pattern")) {
			detector = "cid"
		}
		identifierKind := "dvdid"
		if value, present := item.Get("identifier_kind"); present && value != nil {
			if text, ok := value.(string); !ok {
				c.add("literal_error", append(itemPath, "identifier_kind"), "", nil)
			} else if text != "dvdid" && text != "cid" {
				c.add("literal_error", append(itemPath, "identifier_kind"), "", nil)
			} else {
				identifierKind = text
			}
		}
		if value, present := item.Get("pattern"); present && value != nil {
			if _, ok := value.(string); !ok {
				c.add("string_type", append(itemPath, "pattern"), "", nil)
			}
		}
		if value, present := item.Get("avid_format"); present && value != nil {
			if _, ok := value.(string); !ok {
				c.add("string_type", append(itemPath, "avid_format"), "", nil)
			}
		}
		c.boolField(item, "fallback", itemPath, false)
		// model_validator(after) validate_pattern
		if detector == "fallback" {
			fallbackCount++
		} else {
			if fallback, ok := item.Get("fallback"); ok {
				if flag, isBool := fallback.(bool); isBool && flag {
					c.add("value_error", itemPath, "Value error, 兜底分类必须使用 fallback 识别方式", nil)
					continue
				}
			}
			if detector == "cid" {
				if identifierKind != "cid" {
					c.add("value_error", itemPath, "Value error, CID 识别方式只能用于 CID 编号", nil)
				}
				continue
			}
			pattern, _ := mustGet(item, "pattern").(string)
			avidFormat, _ := mustGet(item, "avid_format").(string)
			if avidFormat == "" {
				avidFormat = "{avid}"
			}
			if pattern == "" {
				c.add("value_error", itemPath, "Value error, 正则识别方式必须配置文件名识别规则", nil)
				continue
			}
			if !strings.Contains(pattern, "(?P<avid>") {
				c.add("value_error", itemPath, "Value error, 影片分类识别规则必须包含命名捕获组 (?P<avid>...)", nil)
				continue
			}
			if !strings.Contains(avidFormat, "{avid}") {
				c.add("value_error", itemPath, "Value error, 影片分类的番号格式必须包含 {avid}", nil)
				continue
			}
			if _, err := regexp.Compile(pattern); err != nil {
				c.add("value_error", itemPath, "Value error, 影片分类识别规则无效: "+err.Error(), nil)
			}
		}
	}
	if duplicate {
		c.add("value_error", loc("scanner"), "Value error, 影片分类 ID 不能重复", nil)
	}
	if fallbackCount != 1 {
		c.add("value_error", loc("scanner"), "Value error, 必须且只能保留一个兜底影片分类", nil)
	}
}

func validateTranslateEngine(c *configErrorCollector, value any, path []any) {
	if value == nil {
		return
	}
	obj, ok := value.(*OrderedMap)
	if !ok {
		c.add("union_tag_invalid", path, "", nil)
		return
	}
	nameValue, hasName := obj.Get("name")
	name, _ := nameValue.(string)
	if !hasName || name == "" {
		c.add("union_tag_not_found", path, "", nil)
		return
	}
	if !translateEngineNames[name] {
		c.add("union_tag_invalid", path, "", nil)
		return
	}
	switch name {
	case "openai":
		c.stringField(obj, "url", path, 0, 0, true)
		if text, ok := mustGet(obj, "url").(string); ok && !validURL(text) {
			c.add("url_parsing", append(path, "url"), "", nil)
		}
		c.stringField(obj, "api_key", path, 0, 0, true)
		c.stringField(obj, "model", path, 0, 0, true)
	case "bing", "claude":
		c.stringField(obj, "api_key", path, 0, 0, true)
	case "baidu":
		c.stringField(obj, "app_id", path, 0, 0, true)
		c.stringField(obj, "api_key", path, 0, 0, true)
	}
}

func validateConfigCollect(data *OrderedMap) []ValidationError {
	c := &configErrorCollector{}
	scanner := c.dictField(data, "scanner", loc(), true)
	if scanner != nil {
		validateMediaTypes(c, scanner)
		c.listField(scanner, "ignored_id_pattern", loc("scanner"), true)
		c.listField(scanner, "filename_extensions", loc("scanner"), true)
		c.listField(scanner, "ignored_folder_name_pattern", loc("scanner"), true)
		c.boolField(scanner, "skip_nfo_dir", loc("scanner"), true)
		c.boolField(scanner, "manual", loc("scanner"), true)
		if value, present := scanner.Get("minimum_size"); present && value != nil {
			ok := false
			switch t := value.(type) {
			case string:
				ok = byteSizePattern.MatchString(t)
			case int, int64, float64:
				ok = true
			}
			if !ok {
				c.add("byte_size", loc("scanner", "minimum_size"), "", nil)
			}
		}
	}
	network := c.dictField(data, "network", loc(), true)
	if network != nil {
		if _, present := network.Get("retry"); present {
			value := mustGet(network, "retry")
			if _, isBool := value.(bool); isBool {
				c.add("int_type", loc("network", "retry"), "", nil)
			} else if number, ok := toFloat(value); !ok {
				c.add("int_type", loc("network", "retry"), "", nil)
			} else if number < 0 {
				c.add("greater_than_equal", loc("network", "retry"), "", map[string]any{"ge": 0})
			}
		}
		if value, present := network.Get("timeout"); present && value != nil {
			text, isString := value.(string)
			if !isString || !validDuration(text) {
				c.add("timedelta_parsing", loc("network", "timeout"), "", nil)
			}
		}
		if value, present := network.Get("proxy_server"); present && value != nil {
			text, isString := value.(string)
			if !isString || !validURL(text) {
				c.add("url_parsing", loc("network", "proxy_server"), "", nil)
			}
		}
		if value, present := network.Get("proxy_free"); present {
			obj, ok := value.(*OrderedMap)
			if !ok {
				c.add("dict_type", loc("network", "proxy_free"), "", nil)
			} else {
				for _, key := range obj.Keys() {
					if !crawlerIDs[key] {
						c.add("literal_error", loc("network", "proxy_free", key), "", nil)
					}
					entry := mustGet(obj, key)
					if text, ok := entry.(string); !ok || !validURL(text) {
						c.add("url_parsing", loc("network", "proxy_free", key), "", nil)
					}
				}
			}
		}
		c.intField(network, "flaresolverr_timeout", loc("network"), maxInt(5), maxInt(60), "ge")
		c.intField(network, "manual_browser_timeout", loc("network"), maxInt(30), maxInt(300), "ge")
	}
	if crawler := c.dictField(data, "crawler", loc(), true); crawler != nil {
		c.dictField(crawler, "selection", loc("crawler"), true)
		c.listField(crawler, "required_keys", loc("crawler"), true)
		c.boolField(crawler, "hardworking", loc("crawler"), true)
		c.boolField(crawler, "respect_site_avid", loc("crawler"), true)
		c.boolField(crawler, "normalize_actress_name", loc("crawler"), true)
	}
	if summarizer := c.dictField(data, "summarizer", loc(), true); summarizer != nil {
		if pathObj := c.dictField(summarizer, "path", loc("summarizer"), true); pathObj != nil {
			if value, present := pathObj.Get("length_maximum"); present {
				if _, isBool := value.(bool); isBool {
					c.add("int_type", loc("summarizer", "path", "length_maximum"), "", nil)
				} else if number, ok := toFloat(value); !ok {
					c.add("int_type", loc("summarizer", "path", "length_maximum"), "", nil)
				} else if number <= 0 {
					c.add("greater_than", loc("summarizer", "path", "length_maximum"), "", map[string]any{"gt": 0})
				}
			}
			if value, present := pathObj.Get("max_actress_count"); present {
				if _, isBool := value.(bool); isBool {
					c.add("int_type", loc("summarizer", "path", "max_actress_count"), "", nil)
				} else if _, ok := toFloat(value); !ok {
					c.add("int_type", loc("summarizer", "path", "max_actress_count"), "", nil)
				}
			}
			c.boolField(pathObj, "length_by_byte", loc("summarizer", "path"), true)
			c.boolField(pathObj, "hard_link", loc("summarizer", "path"), true)
		}
	}
	translator := c.dictField(data, "translator", loc(), true)
	if translator != nil {
		aiEnabled := false
		if value, ok := translator.Get("ai_enabled"); ok {
			if flag, isBool := value.(bool); isBool {
				aiEnabled = flag
			} else {
				c.add("bool_type", loc("translator", "ai_enabled"), "", nil)
			}
		}
		if fields := c.dictField(translator, "fields", loc("translator"), true); fields != nil {
			c.boolField(fields, "title", loc("translator", "fields"), true)
			c.boolField(fields, "plot", loc("translator", "fields"), true)
		}
		if !aiEnabled {
			if engine, present := translator.Get("engine"); present && engine != nil {
				validateTranslateEngine(c, engine, loc("translator", "engine"))
			}
			if value, present := translator.Get("translation_engines"); present {
				list, ok := value.([]any)
				if !ok {
					c.add("list_type", loc("translator", "translation_engines"), "", nil)
				} else {
					for index, item := range list {
						validateTranslateEngine(c, item, loc("translator", "translation_engines", index))
					}
				}
			}
		}
	}
	if other := c.dictField(data, "other", loc(), true); other != nil {
		c.boolField(other, "interactive", loc("other"), true)
		c.boolField(other, "check_update", loc("other"), true)
		c.boolField(other, "auto_update", loc("other"), true)
	}
	// copywriting: vendor/JavSP/javsp/config.py:443 rejects translating the plot
	// before the DMM/FANZA Japanese plot fetch is enabled. The message travels as
	// a root-level value_error so FormatValidationErrors renders the same
	// "配置校验失败: 配置：…" text the presets package used to add by hand.
	if value, present := data.Get("copywriting"); present && value != nil {
		if copywriting, ok := value.(*OrderedMap); ok && copywriting != nil {
			translate, _ := copywriting.Get("translate")
			fetch, _ := copywriting.Get("fetch")
			if Truthy(translate) && !Truthy(fetch) {
				c.add("value_error", loc(), "Value error, 翻译影片简介前请先启用抓取 DMM/FANZA 日文简介", nil)
			}
		}
	}
	return c.errors
}

// ValidateConfigData mirrors config_validation.validate_config_data: validates
// a merged config with a Go port of the pydantic model subset and returns the
// same Chinese "配置校验失败: ..." error without echoing secret values.
func ValidateConfigData(data *OrderedMap) error {
	if data == nil {
		return errors.New("配置文件最外层应按“配置项: 内容”填写，不能填写列表或单个值")
	}
	parsed := MigrateTranslationEngines(data)
	errs := validateConfigCollect(parsed)
	if len(errs) > 0 {
		return errors.New("配置校验失败: " + FormatValidationErrors(errs, nil))
	}
	return nil
}

// sortKeysDeep returns a stable sorted representation used by config helpers
// (diagnostics/tests).
func sortKeysDeep(obj *OrderedMap) []string {
	keys := append([]string{}, obj.Keys()...)
	sort.Strings(keys)
	return keys
}
