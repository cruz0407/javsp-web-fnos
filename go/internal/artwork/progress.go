package artwork

import (
	"encoding/json"
	"strings"
)

// legacyProgress parses JAVSP_PROGRESS NDJSON events from log_tail, providing
// the output/image_sources/metadata fields tasks._task_progress reconstructs
// for records that predate image_output.
func legacyProgress(task map[string]any) map[string]any {
	result := map[string]any{
		"output":        map[string]any{},
		"image_sources": map[string]any{},
		"metadata":      map[string]any{},
		"images":        map[string]any{},
	}
	if task == nil {
		return result
	}
	output := map[string]any{}
	metadata := map[string]any{}
	imageSources := map[string]any{}
	for _, line := range stringList(task["log_tail"]) {
		idx := strings.Index(line, "JAVSP_PROGRESS ")
		if idx < 0 {
			continue
		}
		payload := strings.TrimSpace(line[idx+len("JAVSP_PROGRESS "):])
		var event map[string]any
		if err := json.Unmarshal([]byte(payload), &event); err != nil {
			continue
		}
		switch stringOf(event["stage"]) {
		case "output":
			output = map[string]any{
				"save_dir":    stringOrEmpty(event["save_dir"]),
				"fanart_file": stringOrEmpty(event["fanart_file"]),
				"poster_file": stringOrEmpty(event["poster_file"]),
			}
		case "metadata":
			for _, key := range []string{"dvdid", "title", "actress", "director", "producer", "publisher", "publish_date", "series", "plot", "score", "duration", "genre"} {
				if value, ok := event[key]; ok && pythonTruthy(value) {
					metadata[key] = value
				}
			}
		case "image_sources":
			imageSources = map[string]any{
				"cover_urls":   event["cover_urls"],
				"preview_pics": event["preview_pics"],
			}
			if source, ok := event["fanart_source"]; ok && asMap(source) != nil {
				imageSources["fanart_source"] = source
			}
		}
	}
	result["output"] = output
	result["metadata"] = metadata
	result["image_sources"] = imageSources
	return result
}

func stringOrEmpty(value any) string {
	if !pythonTruthy(value) {
		return ""
	}
	return stringOf(value)
}
