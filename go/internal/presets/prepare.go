package presets

import (
	"fmt"
	"strings"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/httpsrv"
)

// apiError is a user-facing failure whose status becomes the HTTP status.
type apiError struct {
	Status  int
	Message string
}

func (e *apiError) Error() string { return e.Message }

func fail(status int, message string) *apiError {
	return &apiError{Status: status, Message: message}
}

// dropEmptyStrings mirrors server._drop_empty_strings.
func dropEmptyStrings(value any) any {
	switch v := value.(type) {
	case *pyjson.OrderedMap:
		if v == nil {
			return nil
		}
		out := pyjson.NewOrderedMap()
		for _, key := range v.Keys() {
			item, _ := v.Get(key)
			cleaned := dropEmptyStrings(item)
			if cleaned == nil {
				continue
			}
			out.Set(key, cleaned)
		}
		return out
	case []any:
		out := make([]any, 0, len(v))
		for _, item := range v {
			out = append(out, dropEmptyStrings(item))
		}
		return out
	case string:
		if strings.TrimSpace(v) == "" {
			return nil
		}
		return v
	default:
		return value
	}
}

// coerceLike mirrors server._coerce_like: strings are YAML-decoded when the
// template is not a string.
func coerceLike(value any, template any) any {
	switch v := value.(type) {
	case *pyjson.OrderedMap:
		templateMap, ok := template.(*pyjson.OrderedMap)
		if !ok || templateMap == nil {
			templateMap = pyjson.NewOrderedMap()
		}
		out := pyjson.NewOrderedMap()
		for _, key := range v.Keys() {
			item, _ := v.Get(key)
			child, _ := templateMap.Get(key)
			out.Set(key, coerceLike(item, child))
		}
		return out
	case string:
		if _, isText := template.(string); isText {
			return v
		}
		var parsed any
		trimmed := strings.TrimSpace(v)
		if trimmed != "" {
			value, yamlErr := parseYAML(v)
			if yamlErr != nil {
				parsed = v
			} else {
				parsed = value
			}
		}
		if parsed == nil && trimmed != "" && trimmed != "null" && trimmed != "~" {
			return v
		}
		return parsed
	default:
		return value
	}
}

// normalizeForm mirrors server._normalize_form.
func normalizeForm(form, base *pyjson.OrderedMap) (*pyjson.OrderedMap, *apiError) {
	normalized := pyjson.NewOrderedMap()
	for _, section := range form.Keys() {
		value, _ := form.Get(section)
		var sectionMap *pyjson.OrderedMap
		switch typed := value.(type) {
		case string:
			parsed, yamlErr := parseYAML(typed)
			if yamlErr != nil {
				return nil, fail(400, httpsrv.YAMLErrorMessage(yamlErr, section))
			}
			if parsed == nil {
				sectionMap = pyjson.NewOrderedMap()
			} else if object, ok := parsed.(*pyjson.OrderedMap); ok && object != nil {
				sectionMap = object
			} else {
				return nil, fail(400, fmt.Sprintf("分类 %s 应按“配置项: 内容”填写，不能是列表或一段普通文字", section))
			}
		case *pyjson.OrderedMap:
			sectionMap = typed
			if sectionMap == nil {
				sectionMap = pyjson.NewOrderedMap()
			}
		default:
			return nil, fail(400, fmt.Sprintf("分类 %s 必须是 YAML 文本或对象", section))
		}
		cleaned := dropEmptyStrings(sectionMap)
		cleanedMap, ok := cleaned.(*pyjson.OrderedMap)
		if !ok || cleanedMap == nil {
			cleanedMap = pyjson.NewOrderedMap()
		}
		var template any = pyjson.NewOrderedMap()
		if base != nil {
			if value, has := base.Get(section); has {
				template = value
			}
		}
		coerced := coerceLike(cleanedMap, template)
		if coercedMap, isMap := coerced.(*pyjson.OrderedMap); isMap && coercedMap != nil {
			normalized.Set(section, coercedMap)
		} else {
			normalized.Set(section, coerced)
		}
	}
	// Drop crawler selection categories that no longer exist in media_types.
	scannerValue, hasScanner := normalized.Get("scanner")
	scanner, scannerIsMap := scannerValue.(*pyjson.OrderedMap)
	crawlerValue, hasCrawler := normalized.Get("crawler")
	crawler, crawlerIsMap := crawlerValue.(*pyjson.OrderedMap)
	if hasScanner && scannerIsMap && scanner != nil && hasCrawler && crawlerIsMap && crawler != nil {
		mediaTypesValue, _ := scanner.Get("media_types")
		selectionValue, _ := crawler.Get("selection")
		mediaTypes, mediaIsList := mediaTypesValue.([]any)
		selection, selectionIsMap := selectionValue.(*pyjson.OrderedMap)
		if mediaIsList && selectionIsMap && selection != nil {
			categoryIDs := map[string]bool{}
			for _, item := range mediaTypes {
				entry, ok := item.(*pyjson.OrderedMap)
				if !ok || entry == nil {
					continue
				}
				idValue, _ := entry.Get("id")
				id := strings.ToLower(strings.TrimSpace(pyStr(idValue)))
				if id != "" {
					categoryIDs[id] = true
				}
			}
			filtered := pyjson.NewOrderedMap()
			for _, category := range selection.Keys() {
				if categoryIDs[strings.ToLower(strings.TrimSpace(category))] {
					value, _ := selection.Get(category)
					filtered.Set(category, value)
				}
			}
			crawler.Set("selection", filtered)
		}
	}
	return normalized, nil
}

// preparePreset mirrors server._prepare_preset.
func (s *Service) preparePreset(mode, content string, form *pyjson.OrderedMap) (formOut *pyjson.OrderedMap, contentOut string, warnings []string, failure *apiError) {
	base := s.store.BaseConfig()
	var parsed *pyjson.OrderedMap
	if mode == "yaml" {
		if content == "" {
			return nil, "", nil, fail(400, "YAML 预设不能为空")
		}
		value, yamlErr := parseYAML(content)
		if yamlErr != nil {
			return nil, "", nil, fail(400, httpsrv.YAMLErrorMessage(yamlErr, ""))
		}
		object, ok := value.(*pyjson.OrderedMap)
		if !ok || object == nil {
			return nil, "", nil, fail(400, "配置文件最外层应按“配置项: 内容”填写，不能是列表或一段普通文字")
		}
		parsed = object
	} else {
		normalized, formErr := normalizeForm(form, base)
		if formErr != nil {
			return nil, "", nil, formErr
		}
		parsed = normalized
	}
	parsed = httpsrv.MigrateTranslationEngines(parsed)
	filtered, _, filteredChanged := s.effectiveCrawlerSelection(parsed)
	effective, warningList, _ := s.effectiveCrawlerSelection(mergeConfig(base, parsed))
	if err := validateMergedConfig(effective); err != nil {
		return nil, "", nil, fail(400, err.Error())
	}
	contentOut = content
	if mode == "yaml" && filteredChanged {
		contentOut = dumpYAML(filtered)
	}
	formOut = pyjson.NewOrderedMap()
	if mode == "form" {
		formOut = filtered
	}
	return formOut, contentOut, warningList, nil
}

// validateMergedConfig mirrors config_validation.validate_config_data over the
// A1 validator. httpsrv.ValidateConfigData does not implement the model-level
// copywriting rule yet, so this package adds it with the Python wording
// (javsp.config.Cfg.validate_copywriting via format_validation_errors).
func validateMergedConfig(effective *pyjson.OrderedMap) error {
	if err := httpsrv.ValidateConfigData(effective); err != nil {
		return err
	}
	if effective == nil {
		return nil
	}
	copywritingValue, has := effective.Get("copywriting")
	if !has {
		return nil
	}
	copywriting, isMap := copywritingValue.(*pyjson.OrderedMap)
	if !isMap || copywriting == nil {
		return nil
	}
	translate, _ := copywriting.Get("translate")
	fetch, _ := copywriting.Get("fetch")
	if truthy(translate) && !truthy(fetch) {
		return &validationError{Message: "配置校验失败: 配置：翻译影片简介前请先启用抓取 DMM/FANZA 日文简介"}
	}
	return nil
}

// validationError carries the already-prefixed configuration failure text.
type validationError struct{ Message string }

func (e *validationError) Error() string { return e.Message }
