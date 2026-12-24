package artwork

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"javsp-go/internal/httpsrv"
	"javsp-go/internal/imaging"
)

// retry.go implements POST /api/tasks/{id}/images/retry and the local
// artwork-repair download path (tasks._retry_task_images).

const (
	retryMaxImageBytes     = 32 * 1024 * 1024
	retryMaxProbes         = 8
	retryFanartPlaceholder = 16 * 1024 * 1024
)

var placeholderURLRe = regexp.MustCompile(`(?i)(?:^|/)(?:now[_-]?printing|no[_-]?image|image[_-]not[_-]found)(?:[./_-]|$)`)

// taskProgress mirrors tasks._task_progress (artwork-relevant fields only).
func taskProgress(task map[string]any) map[string]any {
	progress := legacyProgress(task)
	if sources := mapValue(task, "image_sources"); sources != nil {
		if len(stringList(sources["cover_urls"])) > 0 || len(stringList(sources["preview_pics"])) > 0 || mapValue(sources, "fanart_source") != nil {
			merged := map[string]any{
				"cover_urls":   stringList(sources["cover_urls"]),
				"preview_pics": stringList(sources["preview_pics"]),
			}
			if groups := asList(sources["preview_pic_groups"]); len(groups) > 0 {
				merged["preview_pic_groups"] = groups
			}
			if source := mapValue(sources, "fanart_source"); source != nil {
				merged["fanart_source"] = deepCopyMap(source)
			}
			progress["image_sources"] = merged
		}
	}
	if output := mapValue(task, "image_output"); output != nil && trimmed(output["fanart_file"]) != "" {
		progress["output"] = map[string]any{
			"save_dir":    stringOf(output["save_dir"]),
			"fanart_file": stringOf(output["fanart_file"]),
			"poster_file": stringOf(output["poster_file"]),
		}
	}
	progress["output"] = resolvedImageOutput(task, asMap(progress["output"]))
	if override := mapValue(task, "metadata_override"); override != nil {
		metadata := asMap(progress["metadata"])
		if metadata == nil {
			metadata = map[string]any{}
			progress["metadata"] = metadata
		}
		for _, key := range editableMetadataKeys {
			if value, ok := override[key]; ok {
				metadata[key] = value
			}
		}
	}
	return progress
}

func sourceGroupsFromProgress(sources map[string]any) [][]string {
	var groups [][]string
	for _, item := range asList(sources["preview_pic_groups"]) {
		group := asMap(item)
		if group == nil {
			continue
		}
		var urls []string
		for _, value := range asList(group["urls"]) {
			if text := stringOf(value); text != "" {
				urls = append(urls, text)
			}
		}
		if len(urls) > 0 {
			groups = append(groups, urls)
		}
	}
	return groups
}

func isPlaceholderURL(raw string) bool {
	parts, err := urlParts(raw)
	if err != nil {
		return false
	}
	return placeholderURLRe.MatchString(strings.ToLower(parts.path))
}

func (s *Service) downloadRetryImage(ctx context.Context, rawURL, destination string, seen *stillDuplicates) (bool, error) {
	if !strings.HasPrefix(rawURL, "http://") && !strings.HasPrefix(rawURL, "https://") {
		return false, fmt.Errorf("图片地址无效")
	}
	if isPlaceholderURL(rawURL) {
		return false, fmt.Errorf("图片源返回占位图（NOW PRINTING / 无图片），未保存")
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
		return false, err
	}
	content, contentType, err := s.fetchPublicImage(ctx, rawURL, "")
	if err != nil {
		return false, err
	}
	kind := strings.ToLower(strings.TrimSpace(strings.SplitN(contentType, ";", 2)[0]))
	if kind != "" && kind != "application/octet-stream" && !strings.HasPrefix(kind, "image/") {
		return false, fmt.Errorf("图片地址返回了非图片内容")
	}
	if len(content) > retryMaxImageBytes {
		return false, fmt.Errorf("图片文件超过 32 MiB")
	}
	temporary := destination + ".part"
	if err := os.WriteFile(temporary, content, 0o644); err != nil {
		return false, err
	}
	cleanup := func() { _ = os.Remove(temporary) }
	if !validImage(temporary, 8) {
		cleanup()
		return false, fmt.Errorf("图片无效或尺寸过小")
	}
	if seen != nil {
		distinct, err := seen.Add(temporary)
		if err != nil || !distinct {
			cleanup()
			return false, nil
		}
	}
	if err := os.Rename(temporary, destination); err != nil {
		cleanup()
		return false, err
	}
	return true, nil
}

func rebuildRetryPoster(fanartFile, posterFile string) error {
	data, err := os.ReadFile(fanartFile)
	if err != nil {
		return err
	}
	img, err := imaging.DecodeBytes(data)
	if err != nil {
		return err
	}
	oriented := imaging.ToRGB(imaging.AutoOrient(img, data))
	poster := cropPoster(oriented)
	if err := os.MkdirAll(filepath.Dir(posterFile), 0o755); err != nil {
		return err
	}
	if strings.ToLower(filepath.Ext(posterFile)) == ".png" {
		f, err := os.Create(posterFile)
		if err != nil {
			return err
		}
		encodeErr := png.Encode(f, poster)
		closeErr := f.Close()
		if encodeErr != nil {
			return encodeErr
		}
		return closeErr
	}
	f, err := os.Create(posterFile)
	if err != nil {
		return err
	}
	encodeErr := jpeg.Encode(f, poster, &jpeg.Options{Quality: 75})
	closeErr := f.Close()
	if encodeErr != nil {
		return encodeErr
	}
	return closeErr
}

type retryCoverChoice struct {
	url  string
	path string
}

func (s *Service) pickRetryCover(ctx context.Context, urls []string, destination string) (*retryCoverChoice, error) {
	var ordered []string
	seen := map[string]bool{}
	for _, raw := range urls {
		if raw == "" || seen[raw] {
			continue
		}
		seen[raw] = true
		ordered = append(ordered, raw)
	}
	if len(ordered) == 0 {
		return nil, nil
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
		return nil, err
	}
	temp, err := os.MkdirTemp(filepath.Dir(destination), ".javsp-retry-fanart-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(temp)
	type measured struct {
		url      string
		path     string
		order    int
		accepted bool
	}
	var values []measured
	limit := len(ordered)
	if limit > retryMaxProbes {
		limit = retryMaxProbes
	}
	for index := 0; index < limit; index++ {
		target := filepath.Join(temp, fmt.Sprintf("candidate-%d.jpg", index))
		if _, err := s.downloadRetryImage(ctx, ordered[index], target, nil); err != nil {
			continue
		}
		probe, err := fanartProbe(ordered[index], target, index)
		if err != nil {
			continue
		}
		accepted := false
		if value, ok := probe.Get("accepted"); ok {
			accepted = pythonTruthy(value)
		}
		values = append(values, measured{url: ordered[index], path: target, order: index, accepted: accepted})
	}
	if len(values) == 0 {
		return nil, nil
	}
	best := values[0]
	for _, value := range values[1:] {
		if value.accepted && !best.accepted {
			best = value
			break
		}
	}
	part := destination + ".part"
	data, err := os.ReadFile(best.path)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(part, data, 0o644); err != nil {
		return nil, err
	}
	if !validImage(part, 1) {
		_ = os.Remove(part)
		return nil, fmt.Errorf("图片无效")
	}
	if err := os.Rename(part, destination); err != nil {
		_ = os.Remove(part)
		return nil, err
	}
	return &retryCoverChoice{url: best.url, path: destination}, nil
}

func fanartDescribe(url, path string) map[string]any {
	probe, err := fanartProbe(url, path, 0)
	if err != nil {
		return map[string]any{}
	}
	out := asMap(probe)
	delete(out, "score")
	delete(out, "order")
	data, _ := os.ReadFile(path)
	out["sha12"] = sha256Hex12(data)
	out["manual"] = false
	return out
}

func sha256Hex12(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:6])
}

func manualPosterPreserved(folder, poster string) bool {
	return fileExists(filepath.Join(folder, coverManualMarker)) && validArtwork(poster)
}

func manualFanartProtected(folder string) bool {
	return fileExists(filepath.Join(folder, fanartManualMarker))
}

// retryTaskImages mirrors tasks.retry_task_images's gate and spawns the worker.
func (s *Service) retryTaskImages(ctx context.Context, taskID string) (bool, error) {
	s.taskMu.Lock()
	task, err := s.getTaskRecord(ctx, taskID, true)
	if err != nil || task == nil || stringOf(task["status"]) == "running" || pythonTruthy(task["image_retry_running"]) {
		s.taskMu.Unlock()
		return false, nil
	}
	progress := taskProgress(task)
	sources := mapValue(progress, "image_sources")
	output := mapValue(progress, "output")
	hasImageSource := len(stringList(sources["cover_urls"])) > 0 || len(stringList(sources["preview_pics"])) > 0
	if !(hasImageSource && trimmed(output["fanart_file"]) != "") {
		s.taskMu.Unlock()
		return false, nil
	}
	task["image_retry_running"] = true
	task["image_retry_started_at"] = nowISO()
	if err := s.persistTask(ctx, task); err != nil {
		s.taskMu.Unlock()
		return false, nil
	}
	snapshot := deepCopyMap(task)
	s.taskMu.Unlock()
	go s.runRetryImages(context.Background(), taskID, snapshot, progress)
	return true, nil
}

func (s *Service) runRetryImages(ctx context.Context, taskID string, task map[string]any, progress map[string]any) {
	var errorsList []string
	completed := false
	startedAt := time.Now()
	var releasePaths []string
	var releaseRoots []string
	s.LogOperation("image_retry_start", map[string]any{"task_id": taskID, "status": "running"})
	defer func() {
		task["image_retry_running"] = false
		task["image_retry_finished_at"] = nowISO()
		delete(task, "live_artwork")
		status := "failed"
		if completed {
			task["artwork_version"] = nowISO()
			appendTaskLog(task, "补图重试完成")
			status = "completed"
		} else if len(errorsList) > 0 {
			appendTaskLog(task, "补图重试失败："+strings.Join(tailStrings(errorsList, 3), "；"))
		}
		s.LogOperation("image_retry_end", map[string]any{
			"task_id": taskID, "status": status, "duration_ms": operationDurationMS(startedAt),
		})
		if len(releasePaths) > 0 && len(releaseRoots) > 0 {
			s.ReleaseTaskFiles(taskID, "image_retry", releasePaths, releaseRoots)
		}
		_ = s.persistTask(ctx, task)
		if completed {
			s.touchArtworkVersion(ctx, taskID, task)
		}
	}()
	sources := deepCopyMap(mapValue(progress, "image_sources"))
	if sources == nil {
		sources = map[string]any{}
	}
	output := deepCopyMap(mapValue(progress, "output"))
	if output == nil {
		output = map[string]any{}
	}
	coverURLs := stringList(sources["cover_urls"])
	previewPics := stringList(sources["preview_pics"])
	fanartFile := trimmed(output["fanart_file"])
	if fanartFile == "" {
		errorsList = append(errorsList, "剧照：缺少输出路径")
		return
	}
	posterFile := trimmed(output["poster_file"])
	if posterFile == "" {
		posterFile = filepath.Join(filepath.Dir(fanartFile), "poster"+filepath.Ext(fanartFile))
	}
	saveDir := trimmed(output["save_dir"])
	if saveDir == "" {
		saveDir = filepath.Dir(fanartFile)
	}
	fanartDir := filepath.Join(saveDir, "extrafanart")
	releasePaths = append(releasePaths, fanartFile, posterFile)
	releaseRoots = append(releaseRoots, saveDir, fanartDir, filepath.Dir(fanartFile), filepath.Dir(posterFile))
	existing := s.fanartPaths(taskInputDirectory(task), output, false)
	seen := newStillDuplicates()
	for _, still := range existing {
		if validArtwork(still) {
			_, _ = seen.Add(still)
		}
	}
	if len(coverURLs) > 0 {
		currentSource := mapValue(sources, "fanart_source")
		if currentSource == nil {
			currentSource = map[string]any{}
		}
		currentURL := stringOf(currentSource["url"])
		manualPoster := manualPosterPreserved(filepath.Dir(posterFile), posterFile)
		manualFanart := manualFanartProtected(filepath.Dir(fanartFile))
		primaryURL := ""
		if len(coverURLs) > 0 {
			primaryURL = coverURLs[0]
		}
		improveFanart := len(coverURLs) > 0 && !manualFanart && !pythonTruthy(currentSource["source_complete"]) &&
			primaryURL != "" && (currentURL == "" || currentURL != primaryURL)
		coverDownloaded := validArtwork(posterFile)
		if !coverDownloaded || improveFanart {
			if validArtwork(fanartFile) && !improveFanart {
				coverDownloaded = true
				if !manualPoster {
					if err := rebuildRetryPoster(fanartFile, posterFile); err != nil {
						errorsList = append(errorsList, "封面："+err.Error())
						coverDownloaded = false
					}
				}
			} else {
				chosen, err := s.pickRetryCover(ctx, coverURLs, fanartFile)
				if err == nil && chosen != nil {
					if !containsString(coverURLs, chosen.url) {
						coverURLs = append(coverURLs, chosen.url)
					}
					info := fanartDescribe(chosen.url, fanartFile)
					info["source_complete"] = true
					sources["fanart_source"] = info
					task["fanart_source"] = deepCopyMap(info)
					task["image_sources"] = sources
					if manualPoster {
						coverDownloaded = true
					} else if err := rebuildRetryPoster(fanartFile, posterFile); err != nil {
						errorsList = append(errorsList, "封面："+err.Error())
					} else {
						coverDownloaded = true
					}
				} else if err != nil {
					errorsList = append(errorsList, "封面："+err.Error())
				} else {
					errorsList = append(errorsList, "封面：未能下载有效横版主图")
				}
			}
		}
		if !coverDownloaded && len(errorsList) == 0 {
			errorsList = append(errorsList, "封面：未能下载有效封面")
		}
	}
	total := len(previewPics)
	existingIndexes := map[int]bool{}
	for index := 0; index < total; index++ {
		if validArtwork(filepath.Join(fanartDir, fmt.Sprintf("%d.png", index))) {
			existingIndexes[index] = true
		}
	}
	done := len(existingIndexes)
	type missingItem struct {
		index  int
		reason string
	}
	var missing []missingItem
	tried := map[string]bool{}
	for _, url := range previewPics {
		tried[url] = true
	}
	for index, rawURL := range previewPics {
		if existingIndexes[index] {
			continue
		}
		target := filepath.Join(fanartDir, fmt.Sprintf("%d.png", index))
		downloaded, err := s.downloadRetryImage(ctx, rawURL, target, seen)
		if err != nil {
			missing = append(missing, missingItem{index: index, reason: err.Error()})
		} else if downloaded {
			releasePaths = append(releasePaths, target)
			done++
		}
	}
	groups := sourceGroupsFromProgress(sources)
	for _, group := range groups {
		if len(missing) == 0 {
			break
		}
		for _, rawURL := range group {
			if len(missing) == 0 {
				break
			}
			if rawURL == "" || tried[rawURL] {
				continue
			}
			tried[rawURL] = true
			item := missing[0]
			target := filepath.Join(fanartDir, fmt.Sprintf("%d.png", item.index))
			downloaded, err := s.downloadRetryImage(ctx, rawURL, target, seen)
			if err != nil {
				missing[0] = missingItem{index: item.index, reason: err.Error()}
				continue
			}
			if downloaded {
				previewPics[item.index] = rawURL
				releasePaths = append(releasePaths, target)
				missing = missing[1:]
				done++
			}
		}
	}
	for _, item := range missing {
		if done == 0 && len(seen.digests) == 0 {
			errorsList = append(errorsList, "剧照："+item.reason)
		}
	}
	sources["cover_urls"] = coverURLs
	sources["preview_pics"] = previewPics
	task["image_sources"] = sources
	if len(errorsList) == 0 {
		completed = true
		if count, err := s.fanartCountForTask(ctx, taskID, task, output); err == nil {
			task["fanart_count"] = count
		}
	}
}

func (s *Service) fanartCountForTask(ctx context.Context, taskID string, task map[string]any, output map[string]any) (int, error) {
	return len(s.fanartPaths(taskInputDirectory(task), output, false)), nil
}

func tailStrings(values []string, n int) []string {
	if len(values) <= n {
		return values
	}
	return values[len(values)-n:]
}

func (s *Service) imagesRetryHandlerResult(ctx context.Context, taskID string) (*httpsrv.OrderedMap, error) {
	ok, err := s.retryTaskImages(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fail(400, "该任务没有可重新下载的失败图片，或图片重试正在进行")
	}
	return httpsrv.NewOrderedMap().Set("ok", true), nil
}
