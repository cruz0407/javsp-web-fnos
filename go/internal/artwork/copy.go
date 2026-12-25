package artwork

import (
	"context"
	"strings"

	"javsp-go/internal/httpsrv"
)

// copy_crawlers.py labels.
var copyCrawlerLabels = map[string]string{
	"airav": "AirAV", "airavfix": "AirAV（修复版）", "avsox": "Avsox", "avwiki": "AVWiki",
	"dl_getchu": "DL Getchu", "fanza": "FANZA", "fc2": "FC2", "fc2fan": "FC2Fan",
	"fc2ppvdb": "FC2PPVDB", "gyutto": "Gyutto", "jabusfix": "JavBus（修复版）",
	"jav321": "Jav321", "jav321fix": "Jav321（修复版）", "javbus": "JavBus",
	"javdb": "JavDB", "javdbfix": "JavDB（修复版）", "javlib": "JavLibrary",
	"javlibfix": "JavLibrary（修复版）", "javmenu": "JavMenu", "mgstage": "MGStage",
	"missavfix": "MissAV（修复版）", "njav": "NJav", "prestige": "Prestige", "arzon": "Arzon", "arzon_iv": "Arzon IV",
	"dmm": "DMM/FANZA", "jav321_legacy": "Jav321（内置简介）",
}

func copySourceLabel(name string) string {
	if name == "jav321" {
		return "Jav321（内置简介）"
	}
	if label, ok := copyCrawlerLabels[name]; ok {
		return label
	}
	return name
}

var copyAttemptSuggestions = map[string]string{
	"not_found":           "换用其他来源或手动补简介",
	"empty_plot":          "换用其他来源或手动补简介",
	"missing_plot":        "换用其他来源或手动补简介",
	"wrong_code":          "核对番号与来源页面是否一致",
	"timeout":             "检查网络、代理或稍后重试",
	"network_error":       "检查网络、代理或稍后重试",
	"blocked":             "检查站点访问限制、代理出口或 CookieCloud 登录",
	"manual_verification": "在资料来源或任务中完成人工验证后重试",
	"unavailable":         "检查所选版本是否存在或已停用",
	"parse_error":         "站点页面可能改版，请查看运行日志",
	"http_error":          "稍后重试或换用其他来源",
	"failed":              "查看运行日志中的来源错误",
}

var copyEmptyStatuses = map[string]bool{"not_found": true, "empty_plot": true, "wrong_code": true, "missing_plot": true}

func attemptResult(attempt map[string]any) string {
	if attempt == nil {
		return "skipped"
	}
	if value := strings.TrimSpace(stringOf(attempt["result"])); value != "" {
		return value
	}
	if status := strings.TrimSpace(stringOf(attempt["status"])); status != "" {
		return status
	}
	return "skipped"
}

func attemptBucket(value string) string {
	if value == "success" {
		return "success"
	}
	if copyEmptyStatuses[value] || value == "skipped" || value == "" {
		return "empty"
	}
	return "failed"
}

// summarizeAttempts mirrors copy_crawlers.summarize_attempts.
func summarizeAttempts(attempts []map[string]any) *httpsrv.OrderedMap {
	var rows []map[string]any
	for _, item := range attempts {
		if item != nil {
			rows = append(rows, item)
		}
	}
	var success, empty, failed []map[string]any
	for _, row := range rows {
		switch attemptBucket(attemptResult(row)) {
		case "success":
			success = append(success, row)
		case "empty":
			empty = append(empty, row)
		default:
			failed = append(failed, row)
		}
	}
	kind := "all_empty"
	switch {
	case len(rows) == 0:
		kind = "no_sources"
	case len(success) > 0:
		kind = "success"
	case len(failed) > 0 && len(empty) > 0:
		kind = "mixed_failure"
	case len(failed) > 0:
		kind = "request_failed"
	}
	successSource := ""
	if len(success) > 0 {
		successSource = stringOf(success[len(success)-1]["source"])
	}
	emptySources := make([]any, 0, len(empty))
	for _, row := range empty {
		emptySources = append(emptySources, stringOf(row["source"]))
	}
	failedSources := make([]any, 0, len(failed))
	for _, row := range failed {
		failedSources = append(failedSources, stringOf(row["source"]))
	}
	suggestions := []any{}
	seen := map[string]bool{}
	for _, row := range rows {
		value := stringOf(row["suggestion"])
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		suggestions = append(suggestions, value)
	}
	return httpsrv.NewOrderedMap().
		Set("kind", kind).
		Set("total", len(rows)).
		Set("success", len(success)).
		Set("empty", len(empty)).
		Set("failed", len(failed)).
		Set("success_source", successSource).
		Set("empty_sources", emptySources).
		Set("failed_sources", failedSources).
		Set("suggestions", suggestions)
}

func actressValues(meta map[string]any) []string {
	if meta == nil {
		return nil
	}
	value := meta["actress"]
	if text, ok := value.(string); ok {
		if strings.TrimSpace(text) == "" {
			return nil
		}
		return []string{text}
	}
	var out []string
	for _, item := range asList(value) {
		text := stringOf(item)
		if strings.TrimSpace(text) != "" {
			out = append(out, text)
		}
	}
	return out
}

// copyFetchResult mirrors movie_copy_api.fetch_copy.
func (s *Service) copyFetchResult(ctx context.Context, taskID string, translate bool) (*httpsrv.OrderedMap, error) {
	item := s.getTaskForAPI(ctx, taskID)
	if item == nil {
		return nil, fail(404, "影片不存在")
	}
	meta := mapValue(mapValue(item, "progress"), "metadata")
	if meta == nil {
		meta = map[string]any{}
	}
	code := trimmed(meta["dvdid"])
	if code == "" {
		return nil, fail(400, "影片缺少番号，无法抓取 DMM 文案")
	}
	if s.deps.Copy == nil {
		return nil, fail(502, "未配置文案抓取服务（DMM/FANZA 需要爬虫侧）")
	}
	presetID := trimmedOr(item["preset_id"], "default")
	result, attempts, err := s.deps.Copy.FetchCopy(ctx, code, presetID)
	if err != nil {
		return nil, fail(502, err.Error())
	}
	if result == nil {
		result = map[string]any{}
	}
	result = deepCopyMap(result)
	original := mapValue(result, "original")
	plot := ""
	if original != nil {
		plot = stringOf(original["plot"])
	}
	source := stringOf(result["source"])
	options := httpsrv.NewOrderedMap().
		Set("code", stringOf(result["code"])).
		Set("source", source).
		Set("source_url", stringOf(result["source_url"])).
		Set("original", original).
		Set("source_label", copySourceLabel(source))
	if version, ok := result["source_version"]; ok && version != nil {
		options.Set("source_version", version)
	}
	attemptList := make([]any, 0, len(attempts))
	for _, item := range attempts {
		attemptList = append(attemptList, item)
	}
	options.Set("attempts", attemptList)
	options.Set("attempt_summary", summarizeAttempts(attempts))
	engines := []any{}
	if lister, ok := s.deps.Translate.(CopyEngineLister); ok {
		for _, name := range lister.Engines(ctx, item) {
			engines = append(engines, name)
		}
	}
	var translated any
	translationError := ""
	translationEngine := ""
	if translate {
		if s.deps.Translate == nil {
			if len(engines) == 0 {
				translationError = "当前预设未配置翻译引擎"
			}
		} else {
			value, errText, used := s.deps.Translate.Translate(ctx, code, actressValues(meta), plot)
			if value != nil {
				translated = value
			}
			translationError = errText
			translationEngine = used
		}
	}
	options.Set("translated", translated)
	options.Set("translation_error", translationError)
	options.Set("translation_engine", translationEngine)
	options.Set("translation_engines", engines)
	existing := httpsrv.NewOrderedMap().
		Set("plot", stringOf(meta["plot"])).
		Set("manual", pythonTruthy(mapValue(item, "metadata_override")["plot"]))
	options.Set("existing", existing)
	// Preserve any extra fields the fetcher supplied (e.g. plot, status, error).
	extraKeys := make([]string, 0, len(result))
	for key := range result {
		if !options.Has(key) {
			extraKeys = append(extraKeys, key)
		}
	}
	sortStrings(extraKeys)
	for _, key := range extraKeys {
		options.Set(key, result[key])
	}
	return options, nil
}

func sortStrings(values []string) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}
