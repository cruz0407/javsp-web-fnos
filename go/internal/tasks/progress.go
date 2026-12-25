package tasks

import (
	"fmt"
	"math"
	"path/filepath"
	"strings"

	"javsp-go/internal/contracts"
)

// ProgressFromLogs mirrors tasks._progress_from_logs.
func ProgressFromLogs(lines []string) map[string]any {
	crawlers := map[string]any{}
	crawlerDetails := map[string]any{}
	stages := map[string]any{
		"concurrent": map[string]any{"percent": 0, "done": 0, "total": 0},
		"summary":    map[string]any{"percent": 0, "done": 0, "total": 0},
		"images":     map[string]any{"percent": 0, "done": 0, "total": 0},
	}
	metadata := map[string]any{}
	images := map[string]any{
		"cover_done":      0,
		"cover_status":    "pending",
		"fanart_done":     0,
		"fanart_total":    0,
		"fanart_status":   "pending",
		"fanart_failures": []any{},
		"failed":          false,
		"errors":          []any{},
	}
	imageSources := map[string]any{}
	output := map[string]any{}
	copyProgress := map[string]any{
		"status": "disabled", "source": "", "source_url": "", "plot": "",
		"translated": false, "error": "", "source_version": map[string]any{},
		"attempts": []any{}, "attempt_summary": nil,
	}
	liveImages := false
	statusLabels := map[string]string{"success": "完成", "failed": "失败", "timeout": "失败", "not_found": "未找到", "duplicate": "重复", "skipped": "已跳过"}
	for _, line := range lines {
		if marker := strings.Index(line, "JAVSP_PROGRESS "); marker >= 0 {
			ev, ok := contracts.ParseIPCLine(line[marker:])
			event := ev.Raw
			if !ok || event == nil {
				event = map[string]any{}
			}
			stage := rawString(event, "stage")
			switch stage {
			case "concurrent", "summary":
				done, _ := ToInt(event["done"])
				total, _ := ToInt(event["total"])
				percent := 0
				if total != 0 {
					percent = int(math.Round(float64(done) / float64(total) * 100))
				}
				stages[stage] = map[string]any{"percent": percent, "done": done, "total": total}
			case "images":
				done, _ := ToInt(event["done"])
				total, _ := ToInt(event["total"])
				kind := rawString(event, "kind")
				if kind == "cover" {
					images["cover_done"] = minInt(done, 1)
					if status := rawString(event, "status"); status != "" {
						images["cover_status"] = status
					}
				} else if kind == "fanart" {
					images["fanart_done"] = maxInt(anyInt(images["fanart_done"]), done)
					images["fanart_total"] = maxInt(anyInt(images["fanart_total"]), total)
					recordFanartResult(images, event)
					if status := rawString(event, "status"); status != "" {
						images["fanart_status"] = status
					}
					if rawString(event, "status") == "failed" && event["current"] != nil {
						current, _ := ToInt(event["current"])
						failures := anySlice(images["fanart_failures"])
						found := false
						for _, item := range failures {
							if anyInt(item) == current {
								found = true
							}
						}
						if !found {
							images["fanart_failures"] = append(failures, current)
						}
					}
				}
				if rawString(event, "status") == "failed" {
					images["failed"] = true
					errText := rawString(event, "error")
					if errText == "" {
						errText = "图片下载失败"
					}
					images["errors"] = append(anySlice(images["errors"]), map[string]any{
						"kind": event["kind"], "current": event["current"], "error": errText,
					})
				}
				combinedDone := anyInt(images["cover_done"]) + anyInt(images["fanart_done"])
				combinedTotal := 1 + anyInt(images["fanart_total"])
				percent := 0
				if combinedTotal != 0 {
					percent = int(math.Round(float64(combinedDone) / float64(combinedTotal) * 100))
				}
				stages["images"] = map[string]any{"percent": percent, "done": combinedDone, "total": combinedTotal}
			case "image_retry":
				if rawString(event, "status") == "running" {
					images["failed"] = false
					images["errors"] = []any{}
					images["cover_status"] = "pending"
					images["fanart_status"] = "pending"
					images["fanart_done"] = 0
					images["fanart_results"] = map[string]any{}
					images["fanart_failures"] = []any{}
				}
			case "crawler":
				if name := rawString(event, "name"); name != "" {
					crawlerName := strings.TrimPrefix(name, "javsp.web.")
					if rawString(event, "status") == "retrying" {
						attempt := event["attempt"]
						if attempt == nil {
							attempt = 0
						}
						total := event["total"]
						if total == nil {
							total = "?"
						}
						crawlers[crawlerName] = fmt.Sprintf("重试 %v/%v", attempt, total)
					} else {
						label := statusLabels[rawString(event, "status")]
						if label == "" {
							label = "抓取中"
						}
						crawlers[crawlerName] = label
					}
					detail := map[string]any{}
					for _, key := range []string{"status", "dvdid", "title", "url", "reason", "attempt", "total"} {
						if v, ok := event[key]; ok && v != nil {
							if s, ok := v.(string); ok && s == "" {
								continue
							}
							detail[key] = v
						}
					}
					crawlerDetails[crawlerName] = detail
				}
			case "copy":
				for _, key := range []string{"status", "source", "source_url", "plot", "translated", "error", "source_version", "attempts", "attempt_summary"} {
					if v, ok := event[key]; ok {
						copyProgress[key] = v
					}
				}
			case "metadata":
				next := map[string]any{}
				for _, key := range []string{"dvdid", "title", "actress", "director", "producer", "publisher", "publish_date", "series", "field_sources", "plot", "score", "duration", "genre"} {
					v, ok := event[key]
					if !ok || v == nil {
						continue
					}
					if s, ok := v.(string); ok && s == "" {
						continue
					}
					if list, ok := v.([]any); ok && len(list) == 0 {
						continue
					}
					if key == "actress" {
						cleaned := CleanActorNames(v)
						if len(cleaned) == 0 {
							continue
						}
						next[key] = ActorNamesAny(cleaned)
						continue
					}
					next[key] = v
				}
				metadata = next
			case "image_sources":
				sources := map[string]any{
					"cover_urls":   interfaceSlice(StringSliceValue(event["cover_urls"])),
					"preview_pics": interfaceSlice(StringSliceValue(event["preview_pics"])),
				}
				if groups := imageSourceGroups(event["preview_pic_groups"]); len(groups) > 0 {
					sources["preview_pic_groups"] = groups
				}
				if fanart, ok := event["fanart_source"].(map[string]any); ok {
					sources["fanart_source"] = DeepCopyValue(fanart)
				}
				imageSources = sources
			case "output":
				out := map[string]any{}
				for _, key := range []string{"save_dir", "fanart_file", "poster_file"} {
					out[key] = rawString(event, key)
				}
				output = out
				if ToBool(event["live_images"]) {
					liveImages = true
				}
			case "movie", "images_rollback":
				if stage == "images_rollback" || (liveImages && rawString(event, "status") == "failed") {
					images["cover_done"] = 0
					images["cover_status"] = "failed"
					images["fanart_done"] = 0
					images["fanart_status"] = "failed"
					images["failed"] = true
					rollbackFanartResults(images)
					stageImages := stages["images"].(map[string]any)
					stageImages["done"] = 0
					stageImages["percent"] = 0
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
			stages["concurrent"] = map[string]any{"percent": percent, "done": done, "total": total}
			if strings.HasPrefix(key, "javsp.web.") {
				name := strings.TrimPrefix(key, "javsp.web.")
				switch {
				case strings.Contains(line, "完成"):
					crawlers[name] = "完成"
				case strings.Contains(line, "重试"):
					crawlers[name] = "重试中"
				default:
					crawlers[name] = "抓取中"
				}
			}
		} else if strings.Contains(key, "汇总") || strings.Contains(key, "整理") {
			stages["summary"] = map[string]any{"percent": percent, "done": done, "total": total}
		} else if strings.Contains(key, "下载") || strings.Contains(key, "Downloading") || hasImageSuffix(key) {
			stages["images"] = map[string]any{"percent": percent, "done": done, "total": total}
		}
	}
	if failures := anySlice(images["fanart_failures"]); len(failures) > 0 {
		fanartDone := anyInt(images["fanart_done"])
		fanartTotal := anyInt(images["fanart_total"])
		if fanartTotal-len(failures) < fanartDone {
			fanartDone = maxInt(0, fanartTotal-len(failures))
			images["fanart_done"] = fanartDone
		}
		done := anyInt(images["cover_done"]) + fanartDone
		total := 1 + fanartTotal
		percent := 0
		if total > 0 {
			percent = int(math.Round(float64(done) / float64(total) * 100))
		}
		stages["images"] = map[string]any{"done": done, "total": total, "percent": percent}
	}
	return map[string]any{
		"stages":          stages,
		"crawlers":        crawlers,
		"crawler_details": crawlerDetails,
		"metadata":        metadata,
		"images":          images,
		"image_sources":   imageSources,
		"output":          output,
		"copy":            copyProgress,
	}
}

func hasImageSuffix(key string) bool {
	lower := strings.ToLower(key)
	return strings.HasSuffix(lower, ".jpg") || strings.HasSuffix(lower, ".png") || strings.HasSuffix(lower, ".webp")
}

// TaskProgress mirrors tasks._task_progress.
func TaskProgress(task Task, lines []string) map[string]any {
	progress := ProgressFromLogs(lines)
	images := MapValue(progress["images"])
	if attempt, ok := task["fanart_attempt"].(map[string]any); ok {
		images["fanart_total"] = attempt["total"]
		images["fanart_done"] = attempt["done"]
		results := MapValue(attempt["fanart_results"])
		if results == nil {
			results = map[string]any{}
		}
		images["fanart_results"] = results
		failures := make([]any, 0)
		failureIDs := make([]any, 0)
		for current, raw := range results {
			result := MapValue(raw)
			if result != nil && rawString(result, "status") == "failed" {
				id, _ := ToInt(current)
				failureIDs = append(failureIDs, id)
				errText := rawString(result, "error")
				failures = append(failures, map[string]any{"kind": "fanart", "current": id, "error": errText})
			}
		}
		images["fanart_failures"] = failureIDs
		filtered := make([]any, 0)
		for _, raw := range anySlice(images["errors"]) {
			entry := MapValue(raw)
			if entry != nil && rawString(entry, "kind") == "fanart" {
				continue
			}
			filtered = append(filtered, raw)
		}
		images["errors"] = append(filtered, failures...)
		images["failed"] = ToBool(images["failed"]) || len(failures) > 0
	}
	if subtitle, ok := task["subtitle_progress"]; ok && subtitle != nil {
		progress["subtitles"] = subtitle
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
			progress["subtitles"] = map[string]any{"status": "finished", "messages": messages}
		}
	}
	if sources := MapValue(task["image_sources"]); sources != nil {
		coverURLs := ToStrings(sources["cover_urls"])
		previewPics := ToStrings(sources["preview_pics"])
		_, hasFanartSource := sources["fanart_source"].(map[string]any)
		if len(coverURLs) > 0 || len(previewPics) > 0 || hasFanartSource {
			next := map[string]any{
				"cover_urls":   interfaceSlice(coverURLs),
				"preview_pics": interfaceSlice(previewPics),
			}
			if groups := imageSourceGroups(sources["preview_pic_groups"]); len(groups) > 0 {
				next["preview_pic_groups"] = groups
			}
			if fanart, ok := sources["fanart_source"].(map[string]any); ok {
				next["fanart_source"] = DeepCopyValue(fanart)
			}
			progress["image_sources"] = next
		}
	}
	output := map[string]any{}
	if imageOutput := MapValue(task["image_output"]); imageOutput != nil && rawString(imageOutput, "fanart_file") != "" {
		for _, key := range []string{"save_dir", "fanart_file", "poster_file"} {
			output[key] = rawString(imageOutput, key)
		}
	} else if existing := MapValue(progress["output"]); existing != nil {
		for k, v := range existing {
			output[k] = v
		}
	}
	progress["output"] = output
	if override := MapValue(task["metadata_override"]); override != nil {
		metadata := MapValue(progress["metadata"])
		if metadata == nil {
			metadata = map[string]any{}
			progress["metadata"] = metadata
		}
		for _, key := range []string{"dvdid", "title", "actress", "director", "producer", "publisher", "publish_date", "plot"} {
			if value, ok := override[key]; ok {
				if key == "actress" {
					metadata[key] = ActorNamesAny(CleanActorNames(value))
				} else {
					metadata[key] = value
				}
			}
		}
	}
	return progress
}

// SummaryForStorage mirrors tasks.summary_for_storage + _task_list_summary for
// the persisted summary projection (the filesystem artwork scan is deferred to
// the read-path layer).
func SummaryForStorage(item Task) map[string]any {
	work := item.Clone()
	cleaned := CleanLogLines(work.Strings("log_tail"))
	cleaned = TailLogs(cleaned, MaxLogLines)
	progress := TaskProgress(work, cleaned)
	metadata := MapValue(progress["metadata"])
	title := ""
	if metadata != nil {
		title = rawString(metadata, "title")
	}
	storedTitle := strings.TrimSpace(work.String("title"))
	if strings.TrimSpace(title) == "" && work.String("task_type") == "copy" {
		// Copy tasks carry the film title from the NFO/gap plan; a failed fetch
		// has no metadata event, so the stored title must survive the summary.
		title = storedTitle
	}
	fileName := work.String("file_name")
	if fileName == "" {
		fileName = filepath.Base(work.String("input_directory"))
	}
	if work.Status() == TaskSucceeded && title != "" {
		work["name"] = title
	} else {
		work["name"] = fileName
	}
	work["file_name"] = fileName
	work["title"] = title
	imageSources := MapValue(progress["image_sources"])
	images := MapValue(progress["images"])
	fanartCount := 0
	if images != nil {
		fanartCount = anyInt(images["fanart_done"])
	}
	coverCount := 0
	work["cover_count"] = coverCount
	work["fanart_count"] = fanartCount
	work["image_retry_available"] = false
	organizer := MapValue(work["file_organizer"])
	restore := false
	if organizer != nil {
		original := ToStrings(organizer["original_files"])
		organized := ToStrings(organizer["organized_files"])
		restore = len(original) > 0 && len(organized) > 0 && !ToBool(organizer["preexisting_output"]) &&
			!ToBool(organizer["replaced_existing"]) && strings.Join(original, "\x00") != strings.Join(organized, "\x00")
	}
	work["restore_available"] = restore
	work["progress"] = progress

	keys := []string{
		"id", "name", "input_directory", "status", "created_at", "started_at", "finished_at",
		"return_code", "error", "batch_id", "task_concurrency", "source", "schedule_id",
		"preset_id", "preset_name", "file_name", "size_bytes", "title", "cover_count",
		"fanart_count", "image_retry_available", "image_retry_running", "google_cover_search_running",
		"restore_available", "image_retry_started_at", "updated_at", "artwork_version", "task_type", "scan",
		"gap_batch", "gap_plan", "incremental_outcome", "incremental_reason",
	}
	out := map[string]any{}
	for _, key := range keys {
		if value, ok := work[key]; ok {
			out[key] = value
		} else {
			out[key] = nil
		}
	}
	hasSources := coverCount > 0 || fanartCount > 0
	if imageSources != nil {
		if len(ToStrings(imageSources["cover_urls"])) > 0 || len(ToStrings(imageSources["preview_pics"])) > 0 {
			hasSources = true
		}
	}
	if override := MapValue(work["artwork_override"]); len(override) > 0 {
		hasSources = true
	}
	out["has_artwork_sources"] = hasSources
	subsetProgress := map[string]any{
		"stages":          valueOrEmptyMap(progress["stages"]),
		"crawlers":        valueOrEmptyMap(progress["crawlers"]),
		"crawler_details": valueOrEmptyMap(progress["crawler_details"]),
		"metadata":        valueOrEmptyMap(progress["metadata"]),
		"images":          valueOrEmptyMap(progress["images"]),
		"subtitles":       valueOrEmptyMap(progress["subtitles"]),
		"output":          map[string]any{"save_dir": rawString(MapValue(progress["output"]), "save_dir")},
	}
	out["progress"] = subsetProgress
	return out
}

func valueOrEmptyMap(v any) map[string]any {
	if m := MapValue(v); m != nil {
		return m
	}
	return map[string]any{}
}

func anyInt(v any) int {
	i, _ := ToInt(v)
	return i
}

func anySlice(v any) []any {
	if list, ok := v.([]any); ok {
		return list
	}
	return []any{}
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
