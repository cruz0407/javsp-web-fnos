package sidecar

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// MergeConfig mirrors config_merge.merge_config: dictionaries merge key by key
// (preserving the base key order, appending new keys in override order); every
// other value replaces the previous one, including false, 0, nil and lists.
// Inputs are never modified.
func MergeConfig(base, override *OrderedMap) *OrderedMap {
	result := NewOrderedMap()
	if base != nil {
		for _, k := range base.Keys {
			result.Set(k, cloneValue(base.Values[k]))
		}
	}
	if override == nil {
		return result
	}
	for _, k := range override.Keys {
		value := override.Values[k]
		existing, _ := result.Get(k)
		existingMap, baseIsMap := existing.(*OrderedMap)
		overrideMap, overrideIsMap := value.(*OrderedMap)
		if baseIsMap && overrideIsMap {
			result.Set(k, MergeConfig(existingMap, overrideMap))
		} else {
			result.Set(k, cloneValue(value))
		}
	}
	return result
}

// MergeConfigMaps is the plain-map convenience form used by tests/JSON.
func MergeConfigMaps(base, override map[string]any) map[string]any {
	return MergeConfig(toOrdered(base).(*OrderedMap), toOrdered(override).(*OrderedMap)).ToMap()
}

// MigrateTranslationEngines preserves a legacy single engine as a one-item
// chain before base defaults apply.
func MigrateTranslationEngines(config any) any {
	m, ok := config.(*OrderedMap)
	if !ok {
		if plain, ok2 := config.(map[string]any); ok2 {
			m, _ = toOrdered(plain).(*OrderedMap)
		}
	}
	if m == nil {
		return config
	}
	translatorVal, _ := m.Get("translator")
	translator, ok := translatorVal.(*OrderedMap)
	if !ok {
		out := m.Clone()
		t := NewOrderedMap()
		t.Set("translation_engines", []any{})
		out.Set("translator", t)
		return out
	}
	if _, has := translator.Get("translation_engines"); has {
		return m
	}
	updated := translator.Clone()
	engines := []any{}
	if engineVal, ok := translator.Get("engine"); ok {
		if engine, ok := engineVal.(*OrderedMap); ok {
			if name, ok := engine.Get("name"); ok && name != nil && strings.TrimSpace(fmt.Sprint(name)) != "" {
				engines = append(engines, engine.Clone())
			}
		}
	}
	updated.Set("translation_engines", engines)
	out := m.Clone()
	out.Set("translator", updated)
	return out
}

// FieldLabels mirrors config_validation._FIELD_LABELS (Chinese field names).
var FieldLabels = map[string]string{
	"manual_browser_enabled":        "允许人工验证",
	"manual_browser_timeout":        "人工验证等待秒数",
	"flaresolverr_enabled":          "启用浏览器备用请求",
	"flaresolverr_url":              "FlareSolverr 服务地址",
	"flaresolverr_timeout":          "浏览器等待秒数",
	"flaresolverr_proxy":            "浏览器出口代理",
	"scanner":                       "扫描器",
	"network":                       "网络",
	"crawler":                       "爬虫",
	"summarizer":                    "整理",
	"translator":                    "翻译器",
	"other":                         "其他设置",
	"ignored_id_pattern":            "番号识别忽略规则",
	"input_directory":               "扫描目录",
	"input_files":                   "输入文件",
	"filename_extensions":           "视频文件扩展名",
	"ignored_folder_name_pattern":   "忽略目录规则",
	"minimum_size":                  "最小文件大小",
	"strm_ignore_minimum_size":      "STRM 忽略最小文件大小",
	"only_match_media_types":        "仅扫描匹配影片分类",
	"skip_nfo_dir":                  "跳过已有 NFO 的目录",
	"manual":                        "手动确认",
	"media_types":                   "影片分类",
	"id":                            "分类 ID",
	"name":                          "名称",
	"priority":                      "优先级",
	"detector":                      "识别方式",
	"identifier_kind":               "编号类型",
	"pattern":                       "文件名识别规则",
	"avid_format":                   "番号格式",
	"fallback":                      "兜底分类",
	"proxy_server":                  "代理服务器",
	"proxy_free":                    "免代理站点",
	"retry":                         "重试次数",
	"timeout":                       "请求超时",
	"ai_enabled":                    "启用 AI",
	"ai_fallback_only":              "仅刮削失败时使用 AI",
	"selection":                     "爬虫列表",
	"required_keys":                 "抓取成功必需字段",
	"hardworking":                   "深度抓取",
	"respect_site_avid":             "使用网站返回的番号",
	"fc2fan_local_path":             "FC2Fan 本地目录",
	"sleep_after_scraping":          "每部影片刮削后等待时间",
	"use_javdb_cover":               "JavDB 封面策略",
	"normalize_actress_name":        "统一演员艺名",
	"move_files":                    "移动文件到整理目录",
	"existing_file_policy":          "已有影片覆盖方式",
	"path":                          "文件路径",
	"output_folder_pattern":         "整理输出目录模板",
	"basename_pattern":              "文件名模板",
	"length_maximum":                "最大文件路径长度",
	"length_by_byte":                "按字节计算长度",
	"max_actress_count":             "最多包含的演员人数",
	"hard_link":                     "使用硬链接",
	"copywriting":                   "影片简介",
	"fetch":                         "抓取日文简介",
	"translate":                     "翻译简介为中文",
	"copy_crawlers":                 "文案爬虫",
	"title":                         "标题",
	"remove_trailing_actor_name":    "移除标题末尾演员名",
	"default":                       "缺失信息替代文本",
	"actress":                       "演员",
	"series":                        "系列",
	"director":                      "导演",
	"producer":                      "制作商",
	"publisher":                     "发行商",
	"nfo":                           "NFO 文件",
	"title_pattern":                 "标题模板",
	"custom_genres_fields":          "自定义分类字段",
	"custom_tags_fields":            "自定义标签字段",
	"censor_options_representation": "码状态显示文本",
	"cover":                         "封面",
	"fanart":                        "横版封面",
	"extra_fanarts":                 "剧照",
	"fc2_stills":                    "FC2 本地剧照",
	"enabled":                       "是否启用",
	"scrap_interval":                "请求间隔",
	"count":                         "张数",
	"highres":                       "优先下载高清封面",
	"google_search_fallback":        "Google 搜索封面兜底",
	"add_label":                     "添加水印标签",
	"crop":                          "封面裁剪",
	"on_id_pattern":                 "启用裁剪的番号规则",
	"sakura_fallback":               "AVMOO 封面与剧照回退",
	"engine":                        "引擎配置",
	"translation_engines":           "翻译引擎梯队",
	"fields":                        "翻译字段",
	"plot":                          "剧情简介",
	"app_id":                        "应用 ID",
	"api_key":                       "API 密钥",
	"url":                           "接口地址",
	"model":                         "模型名称",
	"interactive":                   "终端交互",
	"check_update":                  "检查更新",
	"auto_update":                   "自动下载更新",
	"openai":                        "OpenAI",
	"claude":                        "Claude",
	"google":                        "Google",
	"bing":                          "必应",
	"baidu":                         "百度",
	"slimeface":                     "Slimeface",
	"normal":                        "普通影片",
	"fc2":                           "FC2",
	"getchu":                        "Getchu",
	"gyutto":                        "Gyutto",
	"cid":                           "CID",
	"airav":                         "AirAV",
	"avsox":                         "Avsox",
	"avwiki":                        "AVWiki",
	"dl_getchu":                     "DL Getchu",
	"fanza":                         "FANZA",
	"fc2fan":                        "FC2Fan",
	"fc2ppvdb":                      "FC2PPVDB",
	"jav321":                        "Jav321",
	"javbus":                        "JavBus",
	"javdb":                         "JavDB",
	"javlib":                        "JavLibrary",
	"javmenu":                       "JavMenu",
	"mgstage":                       "MGStage",
	"njav":                          "NJav",
	"prestige":                      "Prestige",
	"arzon":                         "Arzon",
	"arzon_iv":                      "Arzon IV",
	"[key]":                         "配置项名称",
}

// TypeMessages mirrors config_validation._TYPE_MESSAGES.
var TypeMessages = map[string]string{
	"missing":               "此项不能为空",
	"extra_forbidden":       "此配置项不受支持，请检查名称",
	"list_type":             "请填写列表，例如 [第一项, 第二项]",
	"tuple_type":            "请填写列表",
	"set_type":              "请填写列表",
	"dict_type":             "请按“配置项: 内容”的形式填写此组设置",
	"model_type":            "请按“配置项: 内容”的形式填写此组设置",
	"model_attributes_type": "请按“配置项: 内容”的形式填写此组设置",
	"string_type":           "请输入文本",
	"string_unicode":        "文本编码无效，请使用 UTF-8 保存配置文件",
	"int_type":              "请输入整数",
	"int_parsing":           "请输入整数",
	"int_from_float":        "请输入整数，不能包含小数",
	"float_type":            "请输入数字",
	"float_parsing":         "请输入数字",
	"finite_number":         "请输入有限的数字",
	"bool_type":             "请选择是或否；配置文件中填写 true 或 false",
	"bool_parsing":          "请选择是或否；配置文件中填写 true 或 false",
	"literal_error":         "请选择支持的选项",
	"enum":                  "请选择支持的选项",
	"union_tag_invalid":     "不支持此引擎，请选择列表中的引擎",
	"union_tag_not_found":   "请先选择引擎，或填写引擎的 name 配置项",
	"url_parsing":           "请输入完整的网址，例如 https://example.com",
	"url_type":              "请输入完整的网址，例如 https://example.com",
	"url_scheme":            "网址协议不受支持，请检查地址开头",
	"byte_size":             "请填写文件大小，例如 232MiB 或 1GB",
	"byte_size_unit":        "文件大小单位无效，例如可填写 232MiB 或 1GB",
	"path_type":             "请填写文件或文件夹路径",
	"path_not_directory":    "请选择已有的文件夹",
	"path_not_file":         "请选择已有的文件",
}

// MediaRuleMessages mirrors config_validation._MEDIA_RULE_MESSAGES.
var MediaRuleMessages = map[string]bool{
	"兜底分类必须使用 fallback 识别方式":          true,
	"CID 识别方式只能用于 CID 编号":             true,
	"正则识别方式必须配置文件名识别规则":               true,
	"影片分类识别规则必须包含命名捕获组 (?P<avid>...)": true,
	"影片分类的番号格式必须包含 {avid}":            true,
	"影片分类 ID 不能重复":                    true,
	"必须且只能保留一个兜底影片分类":                 true,
	"翻译影片简介前请先启用抓取 DMM/FANZA 日文简介":    true,
}

// ValidationError describes one pydantic-like validation failure.
type ValidationError struct {
	Type string
	Loc  []any
	Ctx  map[string]any
	Msg  string
}

// ValidationMessage mirrors config_validation._validation_message.
func ValidationMessage(err ValidationError) string {
	kind := err.Type
	loc := err.Loc
	if strings.HasPrefix(kind, "url_") && locContains(loc, "proxy_server") {
		return "请输入完整的网址，例如 http://127.0.0.1:7890 或 socks5://127.0.0.1:7890"
	}
	if kind == "string_pattern_mismatch" && locContains(loc, "media_types") && len(loc) > 0 && fmt.Sprint(loc[len(loc)-1]) == "id" {
		return "请以小写字母开头，只使用小写字母、数字和下划线，最多 40 个字符"
	}
	bounds := map[string][2]string{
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
	if bound, ok := bounds[kind]; ok {
		if err.Ctx != nil {
			if limit, ok := err.Ctx[bound[0]]; ok {
				switch v := limit.(type) {
				case int:
					return strings.Replace(bound[1], "{}", strconv.Itoa(v), 1)
				case int64:
					return strings.Replace(bound[1], "{}", strconv.FormatInt(v, 10), 1)
				case float64:
					if v == math.Trunc(v) {
						return strings.Replace(bound[1], "{}", strconv.FormatInt(int64(v), 10), 1)
					}
					return strings.Replace(bound[1], "{}", strconv.FormatFloat(v, 'g', -1, 64), 1)
				}
			}
		}
	}
	if kind == "timedelta_type" || kind == "timedelta_parsing" ||
		(kind == "value_error" && (locContains(loc, "timeout") || locContains(loc, "sleep_after_scraping") || locContains(loc, "scrap_interval"))) {
		return "请填写有效时长，例如 PT10S 表示 10 秒、PT1M 表示 1 分钟"
	}
	if kind == "value_error" {
		msg := strings.TrimPrefix(err.Msg, "Value error, ")
		if MediaRuleMessages[msg] {
			return msg
		}
		if locContains(loc, "media_types") {
			return "影片分类规则无效，请检查文件名识别规则和番号格式"
		}
	}
	if msg, ok := TypeMessages[kind]; ok {
		return msg
	}
	return "填写内容不符合要求，请检查此项的格式和取值"
}

func locContains(loc []any, key string) bool {
	for _, part := range loc {
		if fmt.Sprint(part) == key {
			return true
		}
	}
	return false
}

// FormatValidationErrors mirrors format_validation_errors: it never includes
// submitted values (credentials must not leak into API responses or logs).
func FormatValidationErrors(errs []ValidationError, fieldLabels map[string]string) string {
	labels := make(map[string]string, len(FieldLabels)+len(fieldLabels))
	for k, v := range FieldLabels {
		labels[k] = v
	}
	for k, v := range fieldLabels {
		labels[k] = v
	}
	details := make([]string, 0, len(errs))
	for _, err := range errs {
		parts := make([]string, 0, len(err.Loc))
		for _, raw := range err.Loc {
			switch p := raw.(type) {
			case int:
				parts = append(parts, fmt.Sprintf("第 %d 项", p+1))
			case int64:
				parts = append(parts, fmt.Sprintf("第 %d 项", p+1))
			default:
				key := fmt.Sprint(p)
				if label, ok := labels[key]; ok {
					parts = append(parts, label)
				} else {
					parts = append(parts, "自定义配置项")
				}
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

// YAMLErrorMessage mirrors config_validation.yaml_error_message: uses parser
// coordinates only, never the exception source excerpt.
func YAMLErrorMessage(err error, section string) string {
	if err == nil {
		return ""
	}
	prefix := ""
	if section != "" {
		label, ok := FieldLabels[section]
		if !ok {
			label = "配置分组"
		}
		prefix = label + "的 "
	}
	location := ""
	var parseErr *YAMLParseError
	if errors.As(err, &parseErr) && parseErr.Line > 0 {
		location = fmt.Sprintf("（第 %d 行，第 %d 列）", parseErr.Line, parseErr.Col)
	}
	return prefix + "YAML 格式错误" + location + "，请检查缩进、冒号、括号和特殊字符。"
}

var byteSizeRE = regexp.MustCompile(`(?i)^\s*(\d+(?:\.\d+)?)\s*([kmgtpe]?i?b)?\s*$`)

var byteSizeUnits = map[string]float64{
	"": 1, "b": 1, "kb": 1000, "mb": 1000 * 1000, "gb": 1000 * 1000 * 1000,
	"tb": 1e12, "pb": 1e15, "kib": 1024, "mib": 1024 * 1024, "gib": 1024 * 1024 * 1024,
	"tib": 1024 * 1024 * 1024 * 1024, "pib": 1024 * 1024 * 1024 * 1024 * 1024,
}

// MinimumSizeBytes mirrors tasks._minimum_size_bytes.
func MinimumSizeBytes(value any) (int, error) {
	switch v := value.(type) {
	case int:
		if v < 0 {
			return 0, nil
		}
		return v, nil
	case int64:
		if v < 0 {
			return 0, nil
		}
		return int(v), nil
	case float64:
		if v < 0 {
			return 0, nil
		}
		return int(v), nil
	}
	m := byteSizeRE.FindStringSubmatch(fmt.Sprint(value))
	if m == nil {
		return 0, errors.New("预设中的最小匹配文件大小无效")
	}
	unit := strings.ToLower(m[2])
	mult, ok := byteSizeUnits[unit]
	if !ok {
		return 0, errors.New("预设中的最小匹配文件大小无效")
	}
	amount, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0, errors.New("预设中的最小匹配文件大小无效")
	}
	return int(amount * mult), nil
}

// BuildTaskConfig mirrors tasks._build_task_config scanner overrides.
func BuildTaskConfig(snapshot *OrderedMap, inputDirectory string, inputFiles []string) *OrderedMap {
	data := snapshot.Clone()
	scannerVal, _ := data.Get("scanner")
	scanner, ok := scannerVal.(*OrderedMap)
	if !ok {
		scanner = NewOrderedMap()
		data.Set("scanner", scanner)
	}
	scanner.Set("input_directory", inputDirectory)
	if inputFiles == nil {
		scanner.Set("input_files", nil)
	} else {
		files := make([]any, len(inputFiles))
		for i, f := range inputFiles {
			files[i] = f
		}
		scanner.Set("input_files", files)
	}
	scanner.Set("manual", false)
	scanner.Set("skip_nfo_dir", false)
	return data
}

// WriteTaskConfig writes data/task-config/<task_id>.yml atomically.
func WriteTaskConfig(dataDir, taskID string, config *OrderedMap) (string, error) {
	dir := filepath.Join(dataDir, "task-config")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, taskID+".yml")
	if err := WriteFileAtomic(path, []byte(formatYAML(config)), 0o644); err != nil {
		return "", err
	}
	return path, nil
}

// ParseConfigYAML parses a config.yml into an ordered map (nil -> empty map).
func ParseConfigYAML(content string) (*OrderedMap, error) {
	value, err := ParseYAML(content)
	if err != nil {
		return nil, err
	}
	if value == nil {
		return NewOrderedMap(), nil
	}
	ordered, ok := value.(*OrderedMap)
	if !ok {
		return nil, &YAMLParseError{Line: 1, Col: 1, Msg: "配置文件最外层应按“配置项: 内容”填写"}
	}
	return ordered, nil
}

// FormatConfigYAML serializes an ordered config preserving key order.
func FormatConfigYAML(config *OrderedMap) string {
	if config == nil {
		config = NewOrderedMap()
	}
	return formatYAML(config)
}
