package taskscan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"javsp-go/internal/tasks"
)

// videoFilesFor mirrors scrape_status._video_files.
func videoFilesFor(target string) ([]string, string) {
	info, err := os.Stat(target)
	if err == nil && info.Mode().IsRegular() {
		if !tasks.VideoExtensions[strings.ToLower(filepath.Ext(target))] {
			return []string{}, "不是视频文件"
		}
		return []string{target}, ""
	}
	if err != nil || !info.IsDir() {
		return []string{}, "路径不存在"
	}
	files := make([]string, 0)
	walkErr := filepath.WalkDir(target, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if tasks.InternalMediaPath(p) {
			return nil
		}
		if !tasks.VideoExtensions[strings.ToLower(filepath.Ext(p))] {
			return nil
		}
		if info, statErr := d.Info(); statErr != nil || !info.Mode().IsRegular() {
			return nil
		}
		files = append(files, p)
		return nil
	})
	if walkErr != nil {
		return []string{}, "无法读取目录：" + walkErr.Error()
	}
	sort.SliceStable(files, func(i, j int) bool {
		return strings.ToLower(files[i]) < strings.ToLower(files[j])
	})
	return files, ""
}

func isRegularFile(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular()
}

// scrapeStatusInspect mirrors scrape_status.inspect.
func (s *Service) scrapeStatusInspect(ctx context.Context, path string, inputFiles []string, config map[string]any) (map[string]any, error) {
	target := tasks.AbsPath(path)
	var files []string
	errText := ""
	if inputFiles == nil {
		files, errText = videoFilesFor(target)
	} else {
		files = dedupeAbs(inputFiles)
		for _, p := range files {
			if tasks.InternalMediaPath(p) || !tasks.VideoExtensions[strings.ToLower(filepath.Ext(p))] || !isRegularFile(p) {
				return nil, errors.New("所选文件不存在或不是支持的视频文件，请重新选择。")
			}
		}
	}
	inspector := tasks.NewInspector(tasks.InspectorConfig{
		Config: config,
		Media:  s.mediaIndex(),
		Tasks:  s.store,
	})
	items := make([]any, 0, len(files))
	scraped := 0
	counts := map[string]int{}
	order := make([]string, 0)
	for _, video := range files {
		decision := inspector.Classify(ctx, video, true)
		if tasks.ToBool(decision["scraped"]) {
			scraped++
		}
		state := tasks.DecisionState(decision)
		if _, seen := counts[state]; !seen {
			order = append(order, state)
		}
		counts[state]++
		items = append(items, map[string]any(decision))
	}
	countsOut := map[string]any{}
	for _, state := range order {
		countsOut[state] = counts[state]
	}
	isDir := false
	if info, err := os.Stat(target); err == nil {
		isDir = info.IsDir()
	}
	return map[string]any{
		"path": target, "is_dir": isDir, "error": errText,
		"total": len(items), "scraped": scraped, "unscraped": len(items) - scraped,
		"items": items, "counts": countsOut, "algorithm": "smart-incremental-v1",
	}, nil
}

// presetConfigForPreset mirrors tasks._preset_config_data for scrape-status.
func (s *Service) presetConfigForPreset(presetID string) (map[string]any, error) {
	snapshot, err := tasks.LoadPresetConfigDataWithOptions(tasks.PresetConfigOptions{
		DataDir:   s.deps.DataDir,
		VendorDir: s.deps.VendorDir,
		Validate:  s.deps.ValidateConfig,
	}, presetID)
	if err != nil {
		return nil, err
	}
	return snapshot.Config, nil
}

// handleScrapeStatus mirrors scrape_status_api.scrape_status_check.
func (s *Service) handleScrapeStatus(w http.ResponseWriter, r *http.Request) {
	body, err := decodeBodyObject(r)
	if err != nil {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	path := strings.TrimSpace(rawValueString(body["path"]))
	if path == "" {
		writeDetail(w, http.StatusBadRequest, "请先选择要检查的路径")
		return
	}
	var selected []string
	hasSelected := false
	if raw, ok := body["input_files"]; ok && raw != nil {
		hasSelected = true
		list, isList := raw.([]any)
		if !isList || len(list) < 1 || len(list) > maxScrapeStatuses {
			writeDetail(w, http.StatusBadRequest, "所选文件清单无效。")
			return
		}
		selected = make([]string, 0, len(list))
		for _, item := range list {
			text, isStr := item.(string)
			if !isStr || strings.TrimSpace(text) == "" || strings.ContainsRune(text, 0) {
				writeDetail(w, http.StatusBadRequest, "所选文件清单无效。")
				return
			}
			selected = append(selected, text)
		}
	}
	ctx, cancel := readCtx()
	defer cancel()
	var config map[string]any
	if rawPreset, ok := body["preset_id"]; ok && rawPreset != nil && pyTruthy(rawPreset) {
		preset, isStr := rawPreset.(string)
		if !isStr || runeLen(preset) > 128 {
			writeDetail(w, http.StatusBadRequest, "检查失败：预设标识无效")
			return
		}
		loaded, presetErr := s.presetConfigForPreset(preset)
		if presetErr != nil {
			writeDetail(w, http.StatusBadRequest, "检查失败："+presetErr.Error())
			return
		}
		config = loaded
	}
	var inputFiles []string
	if hasSelected {
		inputFiles = selected
	}
	result, inspectErr := s.scrapeStatusInspect(ctx, path, inputFiles, config)
	if inspectErr != nil {
		writeDetail(w, http.StatusBadRequest, "检查失败："+inspectErr.Error())
		return
	}
	s.writeJSON(w, http.StatusOK, result)
}

// rawValueString mirrors `str(body.get("path") or "")` for JSON scalars.
func rawValueString(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return v
	case bool:
		if v {
			return "True"
		}
		return "False"
	case float64:
		if v == float64(int64(v)) {
			return strconv.FormatInt(int64(v), 10)
		}
		return strconv.FormatFloat(v, 'g', -1, 64)
	case int:
		return strconv.Itoa(v)
	case json.Number:
		return string(v)
	default:
		return fmt.Sprint(v)
	}
}
