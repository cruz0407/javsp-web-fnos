package tasks

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"javsp-go/internal/contracts/pyjson"
)

// This file holds the ordered (Python dict insertion order) task-detail
// projections that GET /api/tasks/{task_id} renders: _progress_from_logs,
// _task_progress, _metadata_folder/_nfo_presence/_nfo_series,
// local_subtitles, manual_verification_task.describe and the artwork fallback
// check. The wire layer composes them with the filesystem artwork helpers.

func omap() *pyjson.OrderedMap { return pyjson.NewOrderedMap() }

func omGetMap(m *pyjson.OrderedMap, key string) *pyjson.OrderedMap {
	if m == nil {
		return nil
	}
	value, ok := m.Get(key)
	if !ok {
		return nil
	}
	nested, _ := value.(*pyjson.OrderedMap)
	return nested
}

func omGet(m *pyjson.OrderedMap, key string) any {
	if m == nil {
		return nil
	}
	value, _ := m.Get(key)
	return value
}

func omString(m *pyjson.OrderedMap, key string) string {
	if m == nil {
		return ""
	}
	return m.String(key)
}

func omInt(v any) int {
	if n, ok := v.(pyjson.Number); ok {
		if i, err := strconv.ParseInt(string(n), 10, 64); err == nil {
			return int(i)
		}
		if f, err := strconv.ParseFloat(string(n), 64); err == nil {
			return int(f)
		}
		return 0
	}
	if n, ok := v.(json.Number); ok {
		if i, err := n.Int64(); err == nil {
			return int(i)
		}
		if f, err := n.Float64(); err == nil {
			return int(f)
		}
		return 0
	}
	n, _ := ToInt(v)
	return n
}

func omTruthy(v any) bool { return pyTruthy(v) }

// pyTruthy mirrors Python bool(value) for the JSON-ish values these helpers see
// (pyjson.Truthy misses map[string]any / []string and treats non-empty maps as
// true even when empty).
func pyTruthy(v any) bool {
	switch typed := v.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return typed != ""
	case pyjson.Number:
		f, err := strconv.ParseFloat(string(typed), 64)
		if err != nil {
			return true
		}
		return f != 0
	case json.Number:
		f, err := typed.Float64()
		if err != nil {
			return true
		}
		return f != 0
	case int:
		return typed != 0
	case int64:
		return typed != 0
	case float64:
		return typed != 0
	case []any:
		return len(typed) > 0
	case []string:
		return len(typed) > 0
	case map[string]any:
		return len(typed) > 0
	case *pyjson.OrderedMap:
		return typed != nil && typed.Len() > 0
	default:
		return true
	}
}

// stageMap mirrors the {"percent","done","total"} dict literal.
func stageMap(percent, done, total int) *pyjson.OrderedMap {
	return omap().Set("percent", percent).Set("done", done).Set("total", total)
}

func stageMapDoneFirst(done, total, percent int) *pyjson.OrderedMap {
	return omap().Set("done", done).Set("total", total).Set("percent", percent)
}

// imageSourceGroupsOrdered mirrors _image_source_groups with ordered dicts.
func imageSourceGroupsOrdered(value any) []any {
	list, ok := value.([]any)
	if !ok {
		return nil
	}
	out := make([]any, 0)
	for _, entry := range list {
		group, ok := entry.(*pyjson.OrderedMap)
		if !ok {
			if plain, plainOK := entry.(map[string]any); plainOK {
				group = pyjson.NewOrderedMap()
				for _, key := range []string{"source", "urls"} {
					if v, exists := plain[key]; exists {
						group.Set(key, v)
					}
				}
			} else {
				continue
			}
		}
		urls := make([]any, 0)
		for _, raw := range StringSliceValue(omGet(group, "urls")) {
			if raw != "" {
				urls = append(urls, raw)
			}
		}
		if len(urls) == 0 {
			continue
		}
		out = append(out, omap().Set("source", rawString2(omGet(group, "source"))).Set("urls", urls))
	}
	return out
}

func rawString2(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

// attemptEmptyStatuses mirrors copy_crawlers._EMPTY_STATUSES.
var attemptEmptyStatuses = map[string]bool{"not_found": true, "empty_plot": true, "wrong_code": true, "missing_plot": true}

func attemptResultOrdered(attempt *pyjson.OrderedMap) string {
	if attempt == nil {
		return "skipped"
	}
	if value := strings.TrimSpace(rawString2(omGet(attempt, "result"))); value != "" {
		return value
	}
	if status := rawString2(omGet(attempt, "status")); status != "" {
		return status
	}
	return "skipped"
}

func attemptBucketOrdered(value string) string {
	if value == "success" {
		return "success"
	}
	if attemptEmptyStatuses[value] || value == "skipped" || value == "" {
		return "empty"
	}
	return "failed"
}

// summarizeAttemptsOrdered mirrors copy_crawlers.summarize_attempts.
func summarizeAttemptsOrdered(attempts []any) *pyjson.OrderedMap {
	rows := make([]*pyjson.OrderedMap, 0, len(attempts))
	for _, raw := range attempts {
		if entry, ok := raw.(*pyjson.OrderedMap); ok {
			rows = append(rows, entry)
		}
	}
	var success, empty, failed []*pyjson.OrderedMap
	for _, row := range rows {
		switch attemptBucketOrdered(attemptResultOrdered(row)) {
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
		successSource = rawString2(omGet(success[len(success)-1], "source"))
	}
	emptySources := make([]any, 0, len(empty))
	for _, row := range empty {
		emptySources = append(emptySources, rawString2(omGet(row, "source")))
	}
	failedSources := make([]any, 0, len(failed))
	for _, row := range failed {
		failedSources = append(failedSources, rawString2(omGet(row, "source")))
	}
	suggestions := make([]any, 0)
	seen := map[string]bool{}
	for _, row := range rows {
		value := rawString2(omGet(row, "suggestion"))
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		suggestions = append(suggestions, value)
	}
	return omap().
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

// recordFanartResultOrdered mirrors tasks._record_fanart_result.
func recordFanartResultOrdered(images *pyjson.OrderedMap, event *pyjson.OrderedMap) {
	status := rawString2(omGet(event, "status"))
	current := omGet(event, "current")
	if !omTruthy(current) || (status != "downloading" && status != "completed" && status != "duplicate" && status != "failed") {
		return
	}
	results := omGetMap(images, "fanart_results")
	if results == nil {
		results = omap()
		images.Set("fanart_results", results)
	}
	result := omap().Set("status", status)
	if status == "failed" {
		text := rawString2(omGet(event, "error"))
		if text == "" {
			text = "图片下载失败"
		}
		result.Set("error", ReadableError(text))
	}
	results.Set(pyStr(current), result)
}

// rollbackFanartResultsOrdered mirrors tasks._rollback_fanart_results.
func rollbackFanartResultsOrdered(images *pyjson.OrderedMap) {
	results := omGetMap(images, "fanart_results")
	if results == nil {
		return
	}
	for _, key := range results.Keys() {
		value, _ := results.Get(key)
		if result, ok := value.(*pyjson.OrderedMap); ok && result.String("status") == "completed" {
			result.Set("status", "rolled_back")
		}
	}
}

// OrderedProgressFromLogs mirrors tasks._progress_from_logs with Python dict
// key order preserved (ordered event JSON, ordered crawler/metadata dicts).
func OrderedProgressFromLogs(lines []string) *pyjson.OrderedMap {
	crawlers := omap()
	crawlerDetails := omap()
	stages := omap().
		Set("concurrent", stageMap(0, 0, 0)).
		Set("summary", stageMap(0, 0, 0)).
		Set("images", stageMap(0, 0, 0))
	metadata := omap()
	images := omap().
		Set("cover_done", 0).
		Set("cover_status", "pending").
		Set("fanart_done", 0).
		Set("fanart_total", 0).
		Set("fanart_status", "pending").
		Set("fanart_failures", []any{}).
		Set("failed", false).
		Set("errors", []any{})
	imageSources := omap()
	output := omap()
	copyProgress := omap().
		Set("status", "disabled").
		Set("source", "").
		Set("source_url", "").
		Set("plot", "").
		Set("translated", false).
		Set("error", "").
		Set("source_version", omap()).
		Set("attempts", []any{}).
		Set("attempt_summary", nil)
	liveImages := false
	statusLabels := map[string]string{"success": "完成", "failed": "失败", "timeout": "失败", "not_found": "未找到", "duplicate": "重复", "skipped": "已跳过"}

	for _, line := range lines {
		marker := strings.Index(line, "JAVSP_PROGRESS ")
		if marker >= 0 {
			event := omap()
			if parsed, err := pyjson.ParseJSON([]byte(line[marker+len("JAVSP_PROGRESS "):])); err == nil {
				if obj, ok := parsed.(*pyjson.OrderedMap); ok {
					event = obj
				}
			}
			stage := rawString2(omGet(event, "stage"))
			switch stage {
			case "concurrent", "summary":
				done := omInt(omGet(event, "done"))
				total := omInt(omGet(event, "total"))
				percent := 0
				if total != 0 {
					percent = int(math.Round(float64(done) / float64(total) * 100))
				}
				stages.Set(stage, stageMap(percent, done, total))
			case "images":
				done := omInt(omGet(event, "done"))
				total := omInt(omGet(event, "total"))
				kind := rawString2(omGet(event, "kind"))
				status := rawString2(omGet(event, "status"))
				switch kind {
				case "cover":
					images.Set("cover_done", minInt(done, 1))
					if status != "" {
						images.Set("cover_status", status)
					}
				case "fanart":
					if done > anyInt(omGet(images, "fanart_done")) {
						images.Set("fanart_done", done)
					}
					if total > anyInt(omGet(images, "fanart_total")) {
						images.Set("fanart_total", total)
					}
					recordFanartResultOrdered(images, event)
					if status != "" {
						images.Set("fanart_status", status)
					}
					if status == "failed" && pyTruthy(omGet(event, "current")) {
						current := omInt(omGet(event, "current"))
						failures := anySlice(omGet(images, "fanart_failures"))
						found := false
						for _, entry := range failures {
							if omInt(entry) == current {
								found = true
								break
							}
						}
						if !found {
							images.Set("fanart_failures", append(failures, current))
						}
					}
				}
				if status == "failed" {
					images.Set("failed", true)
					errText := rawString2(omGet(event, "error"))
					if errText == "" {
						errText = "图片下载失败"
					}
					errorsList := anySlice(omGet(images, "errors"))
					entry := omap().Set("kind", omGet(event, "kind")).Set("current", omGet(event, "current")).Set("error", errText)
					images.Set("errors", append(errorsList, entry))
				}
				combinedDone := anyInt(omGet(images, "cover_done")) + anyInt(omGet(images, "fanart_done"))
				combinedTotal := 1 + anyInt(omGet(images, "fanart_total"))
				percent := 0
				if combinedTotal != 0 {
					percent = int(math.Round(float64(combinedDone) / float64(combinedTotal) * 100))
				}
				stages.Set("images", stageMap(percent, combinedDone, combinedTotal))
			case "image_retry":
				if rawString2(omGet(event, "status")) == "running" {
					images.Set("failed", false)
					images.Set("errors", []any{})
					images.Set("cover_status", "pending")
					images.Set("fanart_status", "pending")
					images.Set("fanart_done", 0)
					images.Set("fanart_results", omap())
					images.Set("fanart_failures", []any{})
				}
			case "crawler":
				if name := rawString2(omGet(event, "name")); name != "" {
					crawlerName := strings.TrimPrefix(name, "javsp.web.")
					if rawString2(omGet(event, "status")) == "retrying" {
						attempt := omGet(event, "attempt")
						if attempt == nil {
							attempt = 0
						}
						total := omGet(event, "total")
						if total == nil {
							total = "?"
						}
						crawlers.Set(crawlerName, fmt.Sprintf("重试 %s/%s", pyStr(attempt), pyStr(total)))
					} else {
						label := statusLabels[rawString2(omGet(event, "status"))]
						if label == "" {
							label = "抓取中"
						}
						crawlers.Set(crawlerName, label)
					}
					detail := omap()
					for _, key := range event.Keys() {
						if key != "status" && key != "dvdid" && key != "title" && key != "url" && key != "reason" && key != "attempt" && key != "total" {
							continue
						}
						value := omGet(event, key)
						if value == nil {
							continue
						}
						if text, ok := value.(string); ok && text == "" {
							continue
						}
						detail.Set(key, value)
					}
					crawlerDetails.Set(crawlerName, detail)
				}
			case "copy":
				for _, key := range []string{"status", "source", "source_url", "plot", "translated", "error", "source_version", "attempts", "attempt_summary"} {
					if value, ok := event.Get(key); ok {
						copyProgress.Set(key, value)
					}
				}
				if attempts, ok := omGet(copyProgress, "attempts").([]any); ok {
					copyProgress.Set("attempt_summary", summarizeAttemptsOrdered(attempts))
				}
			case "metadata":
				metadata = omap()
				for _, key := range event.Keys() {
					if key != "dvdid" && key != "title" && key != "actress" && key != "director" && key != "producer" && key != "publisher" && key != "publish_date" && key != "series" && key != "field_sources" && key != "plot" && key != "score" && key != "duration" && key != "genre" {
						continue
					}
					value := omGet(event, key)
					if value == nil {
						continue
					}
					if text, ok := value.(string); ok && text == "" {
						continue
					}
					if list, ok := value.([]any); ok && len(list) == 0 {
						continue
					}
					if key == "actress" {
						cleaned := CleanActorNames(value)
						if len(cleaned) == 0 {
							continue
						}
						metadata.Set(key, ActorNamesAny(cleaned))
						continue
					}
					metadata.Set(key, value)
				}
			case "image_sources":
				next := omap().
					Set("cover_urls", interfaceSlice(filterNonEmpty(StringSliceValue(omGet(event, "cover_urls"))))).
					Set("preview_pics", interfaceSlice(filterNonEmpty(StringSliceValue(omGet(event, "preview_pics")))))
				if groups := imageSourceGroupsOrdered(omGet(event, "preview_pic_groups")); len(groups) > 0 {
					next.Set("preview_pic_groups", groups)
				}
				if fanart, ok := omGet(event, "fanart_source").(*pyjson.OrderedMap); ok {
					next.Set("fanart_source", fanart.Clone())
				}
				imageSources = next
			case "output":
				// Python uses a set comprehension here (hash-seed dependent key
				// order); a stable order keeps the payload deterministic.
				output = omap().
					Set("save_dir", rawString2(omGet(event, "save_dir"))).
					Set("fanart_file", rawString2(omGet(event, "fanart_file"))).
					Set("poster_file", rawString2(omGet(event, "poster_file")))
				if pyTruthy(omGet(event, "live_images")) {
					liveImages = true
				}
			case "movie", "images_rollback":
				if stage == "images_rollback" || (liveImages && rawString2(omGet(event, "status")) == "failed") {
					images.Set("cover_done", 0)
					images.Set("cover_status", "failed")
					images.Set("fanart_done", 0)
					images.Set("fanart_status", "failed")
					images.Set("failed", true)
					rollbackFanartResultsOrdered(images)
					if imageStage := omGetMap(stages, "images"); imageStage != nil {
						imageStage.Set("done", 0)
						imageStage.Set("percent", 0)
					}
				}
				liveImages = false
			}
			continue
		}
		match := progressRe.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		percent, _ := ToInt(match[progressRe.SubexpIndex("percent")])
		done, total := 0, 0
		if counts := countsRe.FindStringSubmatch(line); counts != nil {
			done, _ = ToInt(counts[1])
			total, _ = ToInt(counts[2])
		}
		key := strings.TrimSpace(match[progressRe.SubexpIndex("key")])
		if strings.Contains(key, "并发") || strings.Contains(key, "Crawler") || strings.HasPrefix(key, "javsp.web.") {
			stages.Set("concurrent", stageMap(percent, done, total))
			if strings.HasPrefix(key, "javsp.web.") {
				name := strings.TrimPrefix(key, "javsp.web.")
				switch {
				case strings.Contains(line, "完成"):
					crawlers.Set(name, "完成")
				case strings.Contains(line, "重试"):
					crawlers.Set(name, "重试中")
				default:
					crawlers.Set(name, "抓取中")
				}
			}
		} else if strings.Contains(key, "汇总") || strings.Contains(key, "整理") {
			stages.Set("summary", stageMap(percent, done, total))
		} else if strings.Contains(key, "下载") || strings.Contains(key, "Downloading") || hasImageSuffix(key) {
			stages.Set("images", stageMap(percent, done, total))
		}
	}
	if failures := anySlice(omGet(images, "fanart_failures")); len(failures) > 0 {
		fanartDone := anyInt(omGet(images, "fanart_done"))
		fanartTotal := anyInt(omGet(images, "fanart_total"))
		if fanartTotal-len(failures) < fanartDone {
			fanartDone = maxInt(0, fanartTotal-len(failures))
			images.Set("fanart_done", fanartDone)
		}
		done := anyInt(omGet(images, "cover_done")) + fanartDone
		total := 1 + fanartTotal
		percent := 0
		if total > 0 {
			percent = int(math.Round(float64(done) / float64(total) * 100))
		}
		stages.Set("images", stageMapDoneFirst(done, total, percent))
	}
	return omap().
		Set("stages", stages).
		Set("crawlers", crawlers).
		Set("crawler_details", crawlerDetails).
		Set("metadata", metadata).
		Set("images", images).
		Set("image_sources", imageSources).
		Set("output", output).
		Set("copy", copyProgress)
}

// ResolveImageOutput mirrors tasks._resolved_image_output (repairs stale image
// extensions using only exact sibling paths).
func ResolveImageOutput(task map[string]any, output *pyjson.OrderedMap) *pyjson.OrderedMap {
	out := omap()
	if output != nil {
		for _, key := range output.Keys() {
			out.Set(key, omGet(output, key))
		}
	}
	var generated []string
	if organizer := MapValue(task["file_organizer"]); organizer != nil {
		generated = ToStrings(organizer["generated_files"])
	}
	imageExt := map[string]bool{".jpg": true, ".jpeg": true, ".png": true, ".webp": true}
	for _, key := range []string{"fanart_file", "poster_file"} {
		value := strings.TrimSpace(rawString2(omGet(out, key)))
		if value == "" {
			continue
		}
		if info, err := os.Stat(value); err == nil && !info.IsDir() {
			continue
		}
		origDir := filepath.Dir(value)
		origBase := filepath.Base(value)
		origStem := origBase
		if idx := strings.LastIndex(origBase, "."); idx > 0 {
			origStem = origBase[:idx]
		}
		candidates := make([]string, 0)
		for _, entry := range generated {
			if entry == "" {
				continue
			}
			base := filepath.Base(entry)
			stem := base
			if idx := strings.LastIndex(base, "."); idx > 0 {
				stem = base[:idx]
			}
			if filepath.Dir(entry) == origDir && stem == origStem && imageExt[strings.ToLower(filepath.Ext(entry))] {
				candidates = append(candidates, entry)
			}
		}
		for _, ext := range []string{".jpeg", ".jpg", ".png", ".webp"} {
			candidates = append(candidates, strings.TrimSuffix(value, filepath.Ext(value))+ext)
		}
		seen := map[string]bool{}
		for _, candidate := range candidates {
			if seen[candidate] {
				continue
			}
			seen[candidate] = true
			if candidate != value {
				if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
					out.Set(key, candidate)
					break
				}
			}
		}
	}
	return out
}

// OrderedTaskProgress mirrors tasks._task_progress with ordered maps.
func OrderedTaskProgress(task Task, lines []string) *pyjson.OrderedMap {
	progress := OrderedProgressFromLogs(lines)
	images := omGetMap(progress, "images")
	if attempt, ok := task["fanart_attempt"].(map[string]any); ok {
		images.Set("fanart_total", attempt["total"])
		images.Set("fanart_done", attempt["done"])
		results := MapValue(attempt["fanart_results"])
		if results == nil {
			results = map[string]any{}
		}
		images.Set("fanart_results", orderedValueTree(results))
		failures := make([]any, 0)
		failureIDs := make([]any, 0)
		for _, current := range sortedMapKeys(results) {
			result := MapValue(results[current])
			if result != nil && rawString(result, "status") == "failed" {
				id := anyIntFromKey(current)
				failureIDs = append(failureIDs, id)
				failures = append(failures, omap().Set("kind", "fanart").Set("current", id).Set("error", rawString(result, "error")))
			}
		}
		images.Set("fanart_failures", failureIDs)
		filtered := make([]any, 0)
		for _, raw := range anySlice(omGet(images, "errors")) {
			entry := MapValue(raw)
			if entry != nil && rawString(entry, "kind") == "fanart" {
				continue
			}
			filtered = append(filtered, raw)
		}
		images.Set("errors", append(filtered, failures...))
		images.Set("failed", pyTruthy(omGet(images, "failed")) || len(failures) > 0)
	}
	if subtitle, ok := task["subtitle_progress"]; ok && subtitle != nil {
		progress.Set("subtitles", orderedValueTree(subtitle))
	} else {
		messages := make([]any, 0)
		for _, line := range lines {
			for _, prefix := range []string{"字幕已下载", "字幕跳过", "字幕下载失败", "飞牛已接受媒体库刷新", "飞牛字幕", "刮削后字幕处理失败"} {
				if strings.HasPrefix(line, prefix) {
					messages = append(messages, line)
					break
				}
			}
		}
		if len(messages) > 0 {
			progress.Set("subtitles", omap().Set("status", "finished").Set("messages", messages))
		}
	}
	if sources := MapValue(task["image_sources"]); sources != nil {
		coverURLs := ToStrings(sources["cover_urls"])
		previewPics := ToStrings(sources["preview_pics"])
		_, hasFanartSource := sources["fanart_source"].(map[string]any)
		if len(coverURLs) > 0 || len(previewPics) > 0 || hasFanartSource {
			next := omap().
				Set("cover_urls", interfaceSlice(coverURLs)).
				Set("preview_pics", interfaceSlice(previewPics))
			if groups := imageSourceGroupsOrdered(sources["preview_pic_groups"]); len(groups) > 0 {
				next.Set("preview_pic_groups", groups)
			}
			if fanart, ok := sources["fanart_source"].(map[string]any); ok {
				next.Set("fanart_source", orderedValueTree(fanart))
			}
			progress.Set("image_sources", next)
		}
	}
	if output := MapValue(task["image_output"]); output != nil && rawString(output, "fanart_file") != "" {
		progress.Set("output", omap().
			Set("save_dir", rawString(output, "save_dir")).
			Set("fanart_file", rawString(output, "fanart_file")).
			Set("poster_file", rawString(output, "poster_file")))
	}
	progress.Set("output", ResolveImageOutput(task, omGetMap(progress, "output")))
	if override := MapValue(task["metadata_override"]); override != nil {
		metadata := omGetMap(progress, "metadata")
		if metadata == nil {
			metadata = omap()
			progress.Set("metadata", metadata)
		}
		for _, key := range []string{"dvdid", "title", "actress", "director", "producer", "publisher", "publish_date", "plot"} {
			if value, ok := override[key]; ok {
				if key == "actress" {
					metadata.Set(key, ActorNamesAny(CleanActorNames(value)))
				} else {
					metadata.Set(key, orderedValueTree(value))
				}
			}
		}
	}
	return progress
}

func anyIntFromKey(key string) int {
	if n, err := parseLooseInt(key); err == nil {
		return n
	}
	return 0
}

func parseLooseInt(text string) (int, error) {
	trimmed := strings.TrimSpace(text)
	var f float64
	if _, err := fmt.Sscanf(trimmed, "%g", &f); err != nil {
		return 0, err
	}
	return int(f), nil
}

func sortedMapKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		// Integer-like attempt keys sort numerically like Python's insertion
		// order for sequential fanart indices; otherwise lexicographic.
		fi, ei := parseLooseInt(keys[i])
		fj, ej := parseLooseInt(keys[j])
		if ei == nil && ej == nil {
			if fi != fj {
				return fi < fj
			}
		}
		return keys[i] < keys[j]
	})
	return keys
}

// orderedValueTree converts Go maps/slices into pyjson ordered values (maps
// sorted by key for determinism).
func orderedValueTree(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		out := omap()
		for _, key := range sortedMapKeys(typed) {
			out.Set(key, orderedValueTree(typed[key]))
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, entry := range typed {
			out[i] = orderedValueTree(entry)
		}
		return out
	case []string:
		return interfaceSlice(typed)
	default:
		return value
	}
}

// MetadataFolder mirrors tasks._metadata_folder.
func MetadataFolder(task Task) string {
	output := MapValue(task["image_output"])
	saveDir := strings.TrimSpace(rawString(output, "save_dir"))
	if saveDir == "" {
		progressOutput := MapValue(MapValue(task["progress"])["output"])
		saveDir = strings.TrimSpace(rawString(progressOutput, "save_dir"))
	}
	if saveDir != "" {
		return saveDir
	}
	target := rawString(task, "input_directory")
	if info, err := os.Stat(target); err == nil && info.IsDir() {
		return target
	}
	return filepath.Dir(target)
}

// NFOPresence mirrors tasks._nfo_presence.
func NFOPresence(task Task) (string, string) {
	progressOutput := MapValue(MapValue(task["progress"])["output"])
	output := MapValue(task["image_output"])
	if rawString(output, "save_dir") == "" && rawString(progressOutput, "save_dir") == "" && rawString(task, "input_directory") == "" {
		return "unknown", ""
	}
	folder := MetadataFolder(task)
	info, err := os.Stat(folder)
	if err != nil || !info.IsDir() {
		return "unknown", ""
	}
	dirEntries, err := os.ReadDir(folder)
	if err != nil {
		return "unknown", ""
	}
	var entries []string
	for _, entry := range dirEntries {
		if strings.EqualFold(filepath.Ext(entry.Name()), ".nfo") && !entry.IsDir() {
			entries = append(entries, filepath.Join(folder, entry.Name()))
		}
	}
	if len(entries) == 0 {
		return "missing", ""
	}
	organizer := MapValue(task["file_organizer"])
	videos := ToStrings(organizer["organized_files"])
	if len(videos) == 0 {
		videos = ToStrings(task["input_files"])
	}
	if len(videos) == 0 {
		videos = []string{rawString(task, "input_directory")}
	}
	stem := ""
	for _, video := range videos {
		if strings.TrimSpace(video) == "" {
			continue
		}
		base := filepath.Base(video)
		if idx := strings.LastIndex(base, "."); idx > 0 {
			base = base[:idx]
		}
		stem = Casefold(base)
		break
	}
	sort.SliceStable(entries, func(i, j int) bool {
		return Casefold(filepath.Base(entries[i])) < Casefold(filepath.Base(entries[j]))
	})
	chosen := ""
	for _, entry := range entries {
		base := filepath.Base(entry)
		if idx := strings.LastIndex(base, "."); idx > 0 {
			base = base[:idx]
		}
		if Casefold(base) == stem {
			chosen = entry
			break
		}
	}
	if chosen == "" {
		for _, entry := range entries {
			if Casefold(filepath.Base(entry)) == "movie.nfo" {
				chosen = entry
				break
			}
		}
	}
	if chosen == "" && len(entries) == 1 {
		chosen = entries[0]
	}
	if chosen == "" {
		return "unknown", ""
	}
	return "present", chosen
}

type nfoDetailNode struct {
	Name     xml.Name
	Attr     []xml.Attr
	Children []*nfoDetailNode
	Text     string
}

// nfoDetailRoot returns the matching movie NFO root for detail enrichment.
func nfoDetailRoot(task Task) *nfoDetailNode {
	organizer := MapValue(task["file_organizer"])
	var path string
	for _, value := range ToStrings(organizer["generated_files"]) {
		if strings.EqualFold(filepath.Ext(value), ".nfo") {
			path = value
			break
		}
	}
	if path == "" {
		folder := MetadataFolder(task)
		dirEntries, err := os.ReadDir(folder)
		if err != nil {
			return nil
		}
		var nfos []string
		for _, entry := range dirEntries {
			if !entry.IsDir() && strings.EqualFold(filepath.Ext(entry.Name()), ".nfo") {
				nfos = append(nfos, filepath.Join(folder, entry.Name()))
			}
		}
		if len(nfos) != 1 {
			return nil
		}
		path = nfos[0]
	}
	info, err := os.Stat(path)
	if err != nil || info.Size() > 2*1024*1024 {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	root := parseDetailNFO(raw)
	if root == nil {
		return nil
	}
	if root.Name.Local != "movie" {
		var child *nfoDetailNode
		for _, entry := range root.Children {
			if entry.Name.Local == "movie" {
				child = entry
				break
			}
		}
		if child == nil {
			return nil
		}
		root = child
	}
	metadata := MapValue(MapValue(task["progress"])["metadata"])
	dvdid := Casefold(strings.TrimSpace(rawString(metadata, "dvdid")))
	identifiers := map[string]bool{}
	for _, child := range root.Children {
		if child.Name.Local != "uniqueid" {
			continue
		}
		kind := ""
		for _, attr := range child.Attr {
			if attr.Name.Local == "type" {
				kind = Casefold(attr.Value)
			}
		}
		if kind != "num" && kind != "cid" {
			continue
		}
		identifiers[Casefold(strings.TrimSpace(child.Text))] = true
	}
	if dvdid != "" && len(identifiers) > 0 && !identifiers[dvdid] {
		return nil
	}
	return root
}

// NFOSeries mirrors tasks._nfo_series (detail series fallback without guessing).
func NFOSeries(task Task) string {
	root := nfoDetailRoot(task)
	if root == nil {
		return ""
	}
	for _, child := range root.Children {
		if child.Name.Local == "set" {
			for _, sub := range child.Children {
				if sub.Name.Local == "name" {
					return strings.TrimSpace(sub.Text)
				}
			}
			if strings.TrimSpace(child.Text) != "" {
				return strings.TrimSpace(child.Text)
			}
			break
		}
	}
	return ""
}

// NFOActors mirrors tasks._nfo_actors (legacy detail actor fallback).
func NFOActors(task Task) []string {
	root := nfoDetailRoot(task)
	if root == nil {
		return nil
	}
	var actors []string
	for _, child := range root.Children {
		if child.Name.Local != "actor" {
			continue
		}
		name := ""
		for _, sub := range child.Children {
			if sub.Name.Local == "name" {
				name = strings.TrimSpace(sub.Text)
				break
			}
		}
		if name == "" {
			name = strings.TrimSpace(child.Text)
		}
		if name != "" {
			actors = append(actors, name)
		}
	}
	return actors
}

// NFOActorsFor reads the NFO at nfoPath and returns its actor names plus
// whether the file's own identity matches expectedCode (#215 actor backfill).
// matched=false (missing, oversized, unparsable, no uniqueid or a conflicting
// uniqueid) means the caller must not write: the file may belong to another
// film or have been edited concurrently.
func NFOActorsFor(nfoPath, expectedCode string) ([]string, bool) {
	expected := strings.TrimSpace(expectedCode)
	nfoPath = strings.TrimSpace(nfoPath)
	if expected == "" || nfoPath == "" {
		return nil, false
	}
	info, err := os.Stat(nfoPath)
	if err != nil || info.Size() > 2*1024*1024 {
		return nil, false
	}
	raw, err := os.ReadFile(nfoPath)
	if err != nil {
		return nil, false
	}
	root := parseDetailNFO(raw)
	if root == nil {
		return nil, false
	}
	if root.Name.Local != "movie" {
		var child *nfoDetailNode
		for _, entry := range root.Children {
			if entry.Name.Local == "movie" {
				child = entry
				break
			}
		}
		if child == nil {
			return nil, false
		}
		root = child
	}
	identifiers := make([]string, 0, 2)
	for _, child := range root.Children {
		if child.Name.Local == "num" {
			if value := strings.TrimSpace(child.Text); value != "" {
				identifiers = append(identifiers, value)
			}
			continue
		}
		if child.Name.Local != "uniqueid" {
			continue
		}
		kind := ""
		for _, attr := range child.Attr {
			if attr.Name.Local == "type" {
				kind = Casefold(attr.Value)
			}
		}
		if kind != "num" && kind != "cid" {
			continue
		}
		if value := strings.TrimSpace(child.Text); value != "" {
			identifiers = append(identifiers, value)
		}
	}
	if len(identifiers) == 0 {
		return nil, false
	}
	expectedFolded := Casefold(expected)
	expectedIdentity := Identity(expected)
	matched := false
	for _, value := range identifiers {
		if Casefold(value) == expectedFolded {
			matched = true
			break
		}
		if expectedIdentity != "" && Identity(value) == expectedIdentity {
			matched = true
			break
		}
	}
	if !matched {
		return nil, false
	}
	var actors []string
	for _, child := range root.Children {
		if child.Name.Local != "actor" {
			continue
		}
		name := ""
		for _, sub := range child.Children {
			if sub.Name.Local == "name" {
				name = strings.TrimSpace(sub.Text)
				break
			}
		}
		if name == "" {
			name = strings.TrimSpace(child.Text)
		}
		if name != "" {
			actors = append(actors, name)
		}
	}
	return actors, true
}

func parseDetailNFO(raw []byte) *nfoDetailNode {
	dec := xml.NewDecoder(bytes.NewReader(raw))
	var root *nfoDetailNode
	var stack []*nfoDetailNode
	for {
		token, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil
		}
		switch typed := token.(type) {
		case xml.StartElement:
			node := &nfoDetailNode{Name: typed.Name, Attr: append([]xml.Attr(nil), typed.Attr...)}
			if len(stack) == 0 {
				root = node
			} else {
				parent := stack[len(stack)-1]
				parent.Children = append(parent.Children, node)
			}
			stack = append(stack, node)
		case xml.EndElement:
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		case xml.CharData:
			if len(stack) > 0 {
				cur := stack[len(stack)-1]
				if len(cur.Children) == 0 {
					cur.Text += string(typed)
				}
			}
		}
	}
	return root
}

// LocalSubtitles mirrors subtitles.local_subtitles.
func LocalSubtitles(task Task) []string {
	organizer := MapValue(task["file_organizer"])
	files := ToStrings(organizer["organized_files"])
	if len(files) == 0 {
		files = ToStrings(task["input_files"])
	}
	if len(files) == 0 {
		files = []string{rawString(task, "input_directory")}
	}
	subtitles := map[string]bool{".srt": true, ".ass": true, ".ssa": true, ".vtt": true, ".sub": true, ".idx": true}
	names := map[string]bool{}
	for _, file := range files {
		if strings.TrimSpace(file) == "" {
			continue
		}
		base := filepath.Base(file)
		stem := base
		if idx := strings.LastIndex(base, "."); idx > 0 {
			stem = base[:idx]
		}
		folded := Casefold(stem)
		entries, err := os.ReadDir(filepath.Dir(file))
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			name := entry.Name()
			ext := strings.ToLower(filepath.Ext(name))
			if !subtitles[ext] {
				continue
			}
			entryStem := name
			if idx := strings.LastIndex(name, "."); idx > 0 {
				entryStem = name[:idx]
			}
			entryFolded := Casefold(entryStem)
			if entryFolded == folded || strings.HasPrefix(entryFolded, folded+".") {
				names[name] = true
			}
		}
	}
	out := make([]string, 0, len(names))
	for name := range names {
		out = append(out, name)
	}
	sort.SliceStable(out, func(i, j int) bool { return Casefold(out[i]) < Casefold(out[j]) })
	return out
}

// manualVerificationHint mirrors manual_verification_task.SETTINGS_HINT.
const manualVerificationHint = "设置 → 预设 → 网络：开启“允许人工接管站点验证”，并设置 30–300 秒等待时间。"

// ManualVerification mirrors manual_verification_task.describe.
func ManualVerification(task map[string]any) *pyjson.OrderedMap {
	kind := rawString(task, "task_type")
	if kind == "" {
		kind = "scrape"
	}
	supported := true
	reason := ""
	switch kind {
	case "scrape", "copy", "actor_backfill", "crawler_test":
	case "preview":
		supported = false
		reason = "补预览只读取本地视频，不访问来源网站。"
	case "scan":
		supported = false
		reason = "扫描只读取本地目录；刮削子任务各自等待验证。"
	case "gap":
		supported = false
		reason = "智能补漏批次本身不联网；请打开需要验证的刮削子任务。"
	case "artwork_repair":
		supported = false
		reason = "补图任务不读取影片详情页，不需要人工验证。"
	default:
		supported = false
		reason = "此任务类型不访问来源网站，无法接管站点验证。"
	}
	enabled, timeout := manualVerificationOptions(task)
	hint := manualVerificationHint
	if enabled {
		hint = ""
	}
	return omap().
		Set("supported", supported).
		Set("reason", reason).
		Set("enabled", enabled).
		Set("timeout", timeout).
		Set("hint", hint)
}

func manualVerificationOptions(task map[string]any) (bool, int) {
	network := MapValue(task["network"])
	configPath := strings.TrimSpace(rawString(task, "config_path"))
	if configPath != "" {
		if info, err := os.Stat(configPath); err == nil && !info.IsDir() {
			_ = info
			if raw, readErr := os.ReadFile(configPath); readErr == nil {
				if parsed, parseErr := ParseYAMLConfig(string(raw)); parseErr == nil {
					if config, ok := parsed.(map[string]any); ok {
						network = MapValue(config["network"])
					} else {
						network = nil
					}
				}
			}
		}
	}
	if network == nil {
		network = map[string]any{}
	}
	enabled := false
	if flag, ok := network["manual_browser_enabled"].(bool); ok && flag {
		enabled = true
	}
	timeout := 180
	if raw, ok := network["manual_browser_timeout"]; ok {
		if seconds, valid := clampManualTimeout(raw); valid {
			timeout = seconds
		}
	}
	return enabled, timeout
}

func clampManualTimeout(value any) (int, bool) {
	seconds := 0
	switch typed := value.(type) {
	case int:
		seconds = typed
	case int64:
		seconds = int(typed)
	case float64:
		seconds = int(typed)
	case bool:
		if typed {
			seconds = 1
		}
	case string:
		if n, err := parseLooseInt(typed); err == nil {
			seconds = n
		} else {
			return 180, false
		}
	case nil:
		return 180, false
	default:
		return 180, false
	}
	if seconds < 30 {
		seconds = 30
	}
	if seconds > 300 {
		seconds = 300
	}
	return seconds, true
}

// TaskArtworkFallback mirrors tasks._task_artwork_fallback's availability
// answer: whether a cover source exists (sakura fallback with a dvdid) and
// whether stills are enabled in the task config snapshot.
func TaskArtworkFallback(task Task, progress *pyjson.OrderedMap) (bool, bool) {
	metadata := omGetMap(progress, "metadata")
	number := rawString2(omGet(metadata, "dvdid"))
	configPath := strings.TrimSpace(rawString(task, "config_path"))
	if configPath == "" {
		return false, true
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return false, true
	}
	parsed, err := ParseYAMLConfig(string(raw))
	if err != nil {
		return false, true
	}
	config, ok := parsed.(map[string]any)
	if !ok || config == nil {
		return false, true
	}
	settings := MapValue(config["summarizer"])
	stillsEnabled := true
	if settings != nil {
		if extra := MapValue(settings["extra_fanarts"]); extra != nil {
			if value, exists := extra["enabled"]; exists {
				stillsEnabled = pyTruthy(value)
			}
		}
	}
	coverFallback := true
	if settings != nil {
		if cover := MapValue(settings["cover"]); cover != nil {
			if value, exists := cover["sakura_fallback"]; exists {
				coverFallback = pyTruthy(value)
			}
		}
	}
	if number != "" && coverFallback {
		return true, stillsEnabled
	}
	return false, stillsEnabled
}

// videoExtensions mirrors tasks._VIDEO_EXTENSIONS.
var videoExtensions = map[string]bool{
	".3gp": true, ".avi": true, ".f4v": true, ".flv": true, ".iso": true, ".m2ts": true,
	".m4v": true, ".mkv": true, ".mov": true, ".mp4": true, ".mpeg": true, ".rm": true,
	".rmvb": true, ".ts": true, ".vob": true, ".webm": true, ".wmv": true, ".strm": true, ".mpg": true,
}

// TaskName mirrors tasks._task_name.
func TaskName(inputPath string) string {
	base := filepath.Base(inputPath)
	stem := base
	if idx := strings.LastIndex(base, "."); idx > 0 {
		stem = base[:idx]
	}
	if info, err := os.Stat(inputPath); err == nil {
		if info.Mode().IsRegular() {
			return stem
		}
		if info.IsDir() {
			matches := make([]string, 0)
			_ = filepath.WalkDir(inputPath, func(path string, d os.DirEntry, walkErr error) error {
				if walkErr != nil || d.IsDir() {
					return nil
				}
				if videoExtensions[strings.ToLower(filepath.Ext(path))] {
					matches = append(matches, path)
				}
				return nil
			})
			sort.SliceStable(matches, func(i, j int) bool {
				return strings.ToLower(matches[i]) < strings.ToLower(matches[j])
			})
			if len(matches) > 0 {
				videoBase := filepath.Base(matches[0])
				if idx := strings.LastIndex(videoBase, "."); idx > 0 {
					return videoBase[:idx]
				}
				return videoBase
			}
		}
	}
	if videoExtensions[strings.ToLower(filepath.Ext(inputPath))] {
		return stem
	}
	if base != "" && base != "." {
		return base
	}
	return inputPath
}

// FileSize mirrors tasks._file_size.
func FileSize(inputPath string) int {
	info, err := os.Stat(inputPath)
	if err != nil || info.IsDir() {
		return 0
	}
	return int(info.Size())
}

// OrderedToPlain converts an ordered JSON tree into plain Go maps/slices so the
// tasks helpers (which read map[string]any) can be reused on parsed payloads.
func OrderedToPlain(value any) any {
	switch typed := value.(type) {
	case *pyjson.OrderedMap:
		if typed == nil {
			return nil
		}
		out := make(map[string]any, typed.Len())
		for _, key := range typed.Keys() {
			item, _ := typed.Get(key)
			out[key] = OrderedToPlain(item)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = OrderedToPlain(item)
		}
		return out
	default:
		return value
	}
}
