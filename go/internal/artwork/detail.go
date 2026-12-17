package artwork

import (
	"path/filepath"

	"javsp-go/internal/httpsrv"
)

// This file exports the filesystem artwork projections that the task detail
// endpoint (tasks._decorate_task / tasks.get_task / local_preview.decorate)
// reuses from this package. It adds no behaviour: every helper delegates to the
// frozen internal implementation.

// FanartPaths mirrors tasks._fanart_paths.
func FanartPaths(inputPath string, output map[string]any, includePlaceholders bool) []string {
	return (&Service{}).fanartPaths(inputPath, output, includePlaceholders)
}

// CoverPaths mirrors tasks._cover_paths.
func CoverPaths(inputPath string, output map[string]any) []string {
	return coverPaths(inputPath, output)
}

// IsPlaceholder mirrors artwork_validation.is_placeholder.
func IsPlaceholder(path string) bool { return isPlaceholder(path) }

// UniqueStills mirrors tasks._unique_stills.
func UniqueStills(paths []string) []string { return uniqueStills(paths) }

// ValidImage mirrors incremental.valid_image.
func ValidImage(path string) bool { return validImage(path, 1) }

// DetailArtworkAvailability mirrors tasks._artwork_availability: the poster the
// cover endpoint can serve plus the image-retry availability flag.
func (s *Service) DetailArtworkAvailability(task map[string]any, output map[string]any) (int, bool) {
	overrides := asMap(task["artwork_override"])
	var paths []string
	coveredByOverride := false
	if overrides != nil {
		if cover, ok := overrides["cover"]; ok {
			coveredByOverride = true
			for _, raw := range asList(cover) {
				path := stringOf(raw)
				if fileExists(path) {
					paths = append(paths, path)
				}
			}
		}
	}
	if !coveredByOverride {
		paths = coverPaths(stringOf(task["input_directory"]), output)
	}
	fallback := filepath.Join(s.dataDir, "task-covers", stringOf(task["id"])+".jpg")
	fallbackInPaths := false
	for _, path := range paths {
		if filepath.Clean(path) == filepath.Clean(fallback) {
			fallbackInPaths = true
			break
		}
	}
	coverCount := 0
	if len(paths) > 0 {
		coverCount = 1
	}
	if !fallbackInPaths && fileExists(fallback) {
		coverCount++
	}
	sources := asMap(task["image_sources"])
	if !pythonTruthy(sources) {
		if progress := asMap(task["progress"]); progress != nil {
			sources = asMap(progress["image_sources"])
		}
	}
	if sources == nil {
		sources = map[string]any{}
	}
	expectedFanart := len(asList(sources["preview_pics"]))
	incomplete := (len(asList(sources["cover_urls"])) > 0 && coverCount == 0) ||
		expectedFanart > intOf(task["fanart_count"], 0)
	retryAvailable := incomplete && pythonTruthy(output["fanart_file"]) && !pythonTruthy(task["image_retry_running"])
	return coverCount, retryAvailable
}

// DetailLiveArtworkPaths mirrors tasks._live_artwork_paths.
func DetailLiveArtworkPaths(task map[string]any, kind string) []string {
	return liveArtworkPaths(task, kind)
}

// DetailLivePosterPaths mirrors tasks._live_poster_paths.
func DetailLivePosterPaths(task map[string]any) []string {
	return livePosterPaths(task)
}

// DetailPreviewFields mirrors local_preview.decorate's contract fields in the
// order Python updates the task dict.
func (s *Service) DetailPreviewFields(taskID string, item map[string]any) (fields *httpsrv.OrderedMap) {
	defer func() {
		if recover() != nil {
			fields = previewFieldsFromStatus(httpsrv.NewOrderedMap().
				Set("status", "missing").Set("frames_done", 0).Set("frames_total", 0).
				Set("columns", previewFrameColumns).Set("error", "").Set("stage", "missing"))
		}
	}()
	status := s.previewPublicStatus(taskID, item)
	if status == nil {
		status = httpsrv.NewOrderedMap().
			Set("status", "missing").Set("frames_done", 0).Set("frames_total", 0).
			Set("columns", previewFrameColumns).Set("error", "").Set("stage", "missing")
	}
	return previewFieldsFromStatus(status)
}

func previewFieldsFromStatus(status *httpsrv.OrderedMap) *httpsrv.OrderedMap {
	statusText, _ := status.Get("status")
	columnsValue, _ := status.Get("columns")
	columns := intOf(columnsValue, previewFrameColumns)
	if columns <= 0 {
		columns = previewFrameColumns
	}
	errorValue, _ := status.Get("error")
	stageValue, _ := status.Get("stage")
	return httpsrv.NewOrderedMap().
		Set("preview_status", stringOf(statusText)).
		Set("frames_done", intOf(detailGet(status, "frames_done"), 0)).
		Set("frames_total", intOf(detailGet(status, "frames_total"), 0)).
		Set("preview_columns", columns).
		Set("preview_error", stringOf(errorValue)).
		Set("preview_stage", stringOf(stageValue))
}

func detailGet(m *httpsrv.OrderedMap, key string) any {
	value, _ := m.Get(key)
	return value
}
