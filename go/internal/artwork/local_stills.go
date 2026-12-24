package artwork

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"javsp-go/internal/imaging"
	"javsp-go/internal/readtrace"
)

// local_stills.py constants.
const (
	stillsDefaultCount  = 8
	stillsMaxCount      = 24
	stillsMinDuration   = 30.0
	stillsNamePrefix    = "fc2local-"
	stillsManifestName  = ".fc2-local-stills.json"
	stillsManifestVer   = 1
	stillsFrameAttempts = 4
	stillsBudgetSeconds = 240.0
	stillsFrameBatch    = 8
	stillsFilter        = "scale=w='min(1280,iw)':h=-2"
)

var stillsNameRe = regexp.MustCompile(`(?i)^fc2local-(\d{3,})\.(?:jpe?g|png|webp)$`)
var fc2CodeRe = regexp.MustCompile(`(?i)FC2[-_ ]*(?:PPV[-_ ]*)?(\d{5,9})`)

// LocalStillsError is a user-facing stills failure.
type LocalStillsError struct{ Message string }

func (e *LocalStillsError) Error() string { return e.Message }

// LocalStillsResult mirrors local_stills.LocalStillsResult.
type LocalStillsResult struct {
	Generated int
	Reused    bool
	Folder    string
	Total     int
	Skipped   int
	Message   string
}

func normalizeFC2(value any) string {
	match := fc2CodeRe.FindStringSubmatch(stringOf(value))
	if match == nil {
		return ""
	}
	return "FC2-" + match[1]
}

func isFC2(value any) bool { return normalizeFC2(value) != "" }

func taskFC2Code(task map[string]any) string {
	if task == nil {
		return ""
	}
	metadata := mapValue(mapValue(task, "progress"), "metadata")
	override := mapValue(task, "metadata_override")
	var values []any
	if metadata != nil {
		values = append(values, metadata["dvdid"])
	}
	if override != nil {
		values = append(values, override["dvdid"])
	}
	values = append(values, task["title"], task["name"], task["file_name"])
	if dir := stringOf(task["input_directory"]); dir != "" {
		values = append(values, filepath.Base(dir))
	}
	for _, r := range asList(task["input_files"]) {
		values = append(values, filepath.Base(stringOf(r)))
	}
	for _, value := range values {
		if code := normalizeFC2(value); code != "" {
			return code
		}
	}
	return ""
}

func stillsSettings(task map[string]any) (bool, int) {
	configPath := strings.TrimSpace(stringOf(task["config_path"]))
	if configPath == "" || !fileExists(configPath) {
		return false, stillsDefaultCount
	}
	data, err := readtrace.ReadFile(configPath)
	if err != nil {
		return false, stillsDefaultCount
	}
	var config map[string]any
	if err := yaml.Unmarshal(data, &config); err != nil || config == nil {
		return false, stillsDefaultCount
	}
	summarizer := asMap(config["summarizer"])
	if summarizer == nil {
		return false, stillsDefaultCount
	}
	section := asMap(summarizer["fc2_stills"])
	if section == nil {
		return false, stillsDefaultCount
	}
	enabled, _ := section["enabled"].(bool)
	count := intOf(section["count"], stillsDefaultCount)
	return enabled, clampInt(count, 1, stillsMaxCount)
}

func (s *Service) stillsBinary(name string) (string, error) {
	path, err := s.ffmpeg.deps.LookPath(name)
	if err != nil || path == "" {
		return "", &LocalStillsError{Message: "未找到 FFmpeg，请先安装 ffmpeg 后重试（Docker 镜像已内置）"}
	}
	return path, nil
}

func (s *Service) stillsProbe(ctx context.Context, video string) (float64, bool, error) {
	ffprobe, err := s.stillsBinary("ffprobe")
	if err != nil {
		return 0, false, err
	}
	text, err := s.ffmpeg.ProbeText(ctx, video, ffprobe, 20)
	if err != nil {
		return 0, false, &LocalStillsError{Message: err.Error()}
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		return 0, false, &LocalStillsError{Message: "无法读取视频信息：FFprobe 返回内容无效"}
	}
	hasVideo := false
	for _, item := range asList(payload["streams"]) {
		if stream := asMap(item); stream != nil && stringOf(stream["codec_type"]) == "video" {
			hasVideo = true
			break
		}
	}
	duration := 0.0
	if format := mapValue(payload, "format"); format != nil {
		duration = floatOf(format["duration"], 0)
	}
	return duration, hasVideo, nil
}

func stillsTaskOutputDir(task map[string]any) string {
	if output := mapValue(task, "image_output"); output != nil {
		if folder := trimmed(output["save_dir"]); folder != "" && isDir(folder) {
			return folder
		}
	}
	if progress := mapValue(task, "progress"); progress != nil {
		if output := mapValue(progress, "output"); output != nil {
			if folder := trimmed(output["save_dir"]); folder != "" && isDir(folder) {
				return folder
			}
		}
	}
	return ""
}

func stillsResolveVideo(task map[string]any) string {
	var candidates []string
	if organizer := mapValue(task, "file_organizer"); organizer != nil {
		candidates = append(candidates, stringList(organizer["organized_files"])...)
	}
	candidates = append(candidates, stringList(task["input_files"])...)
	if input := trimmed(task["input_directory"]); input != "" {
		candidates = append(candidates, input)
	}
	for _, candidate := range candidates {
		if candidate != "" && fileExists(candidate) && videoExtensions[suffixOf(candidate)] {
			return candidate
		}
	}
	return ""
}

func stillsFolder(task map[string]any) (string, error) {
	folder := stillsTaskOutputDir(task)
	if folder == "" {
		if video := stillsResolveVideo(task); video != "" {
			folder = filepath.Dir(video)
		}
	}
	if folder == "" {
		return "", &LocalStillsError{Message: "未找到本地影片目录，无法保存剧照"}
	}
	return filepath.Join(folder, "extrafanart"), nil
}

func stillsImageFiles(folder string) []string {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return nil
	}
	var names []string
	for _, entry := range entries {
		if entry.IsDir() || !imageExtensions[suffixOf(entry.Name())] {
			continue
		}
		names = append(names, entry.Name())
	}
	sort.SliceStable(names, func(i, j int) bool {
		ni := strings.ToLower(names[i])
		nj := strings.ToLower(names[j])
		if ni != nj {
			return ni < nj
		}
		return names[i] < names[j]
	})
	out := make([]string, len(names))
	for i, name := range names {
		out[i] = filepath.Join(folder, name)
	}
	return out
}

func stillsManagedFiles(folder string) []string {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return nil
	}
	var out []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if stillsNameRe.MatchString(name) || name == stillsManifestName+".tmp" {
			out = append(out, filepath.Join(folder, name))
		}
	}
	return out
}

func (s *Service) stillsReadManifest(folder string) map[string]any {
	return readJSONMap(filepath.Join(folder, stillsManifestName))
}

func (s *Service) stillsManifestCurrent(folder, video string, count int) bool {
	manifest := s.stillsReadManifest(folder)
	if manifest == nil {
		return false
	}
	if intOf(manifest["version"], 0) != stillsManifestVer || intOf(manifest["count"], 0) != count {
		return false
	}
	source, err := previewSourceRecord(video)
	if err != nil {
		return false
	}
	if !samePreviewSource(source, asMap(manifest["source"])) {
		return false
	}
	names := stringList(manifest["files"])
	if len(names) < 1 || len(names) > count {
		return false
	}
	for _, name := range names {
		if !stillsNameRe.MatchString(name) || !fileExists(filepath.Join(folder, name)) {
			return false
		}
	}
	return true
}

func stillsExistingForDuplicates(folder string) []string {
	managed := map[string]bool{}
	for _, path := range stillsManagedFiles(folder) {
		managed[filepath.Base(path)] = true
	}
	var out []string
	for _, path := range stillsImageFiles(folder) {
		if !managed[filepath.Base(path)] {
			out = append(out, path)
		}
	}
	return out
}

func stillsPickPoints(start, end float64, index, total int, rng *rand.Rand) []float64 {
	width := (end - start) / float64(maxIntVal(1, total))
	left := start + float64(index)*width
	right := left + width
	inset := math.Min(width*0.15, 1.0)
	low, high := left+inset, right-inset
	if high <= low {
		low, high = left, right
	}
	points := make([]float64, stillsFrameAttempts)
	for i := range points {
		if high <= low {
			points[i] = low
		} else {
			points[i] = low + rng.Float64()*(high-low)
		}
	}
	return points
}

func (s *Service) stillsWriteManifest(folder, video string, count int, files []string) error {
	source, err := previewSourceRecord(video)
	if err != nil {
		return err
	}
	fileList := make([]any, len(files))
	for i, name := range files {
		fileList[i] = name
	}
	payload := map[string]any{
		"version": stillsManifestVer, "source": source, "count": count,
		"files": fileList, "created_at": time.Now().In(localLocation()).Format("2006-01-02T15:04:05-0700"),
	}
	temporary := filepath.Join(folder, stillsManifestName+".tmp")
	text, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(temporary, text, 0o644); err != nil {
		return err
	}
	return os.Rename(temporary, filepath.Join(folder, stillsManifestName))
}

func stillsInstall(folder string, accepted []string, video string, count int, backup string) ([]string, error) {
	managed := stillsManagedFiles(folder)
	type savedPair struct{ original, saved string }
	var saved []savedPair
	var installed []string
	if err := os.MkdirAll(backup, 0o755); err != nil {
		return nil, err
	}
	rollback := func() {
		for _, target := range installed {
			_ = os.Remove(target)
		}
		for _, pair := range saved {
			_ = os.Rename(pair.saved, pair.original)
		}
	}
	for index, path := range managed {
		target := filepath.Join(backup, fmt.Sprintf("%03d-%s", index, filepath.Base(path)))
		if err := os.Rename(path, target); err != nil {
			rollback()
			return nil, err
		}
		saved = append(saved, savedPair{original: path, saved: target})
	}
	names := make([]string, 0, len(accepted))
	for index, source := range accepted {
		name := fmt.Sprintf("%s%03d.jpg", stillsNamePrefix, index+1)
		target := filepath.Join(folder, name)
		if err := os.Rename(source, target); err != nil {
			rollback()
			return nil, err
		}
		installed = append(installed, target)
		names = append(names, name)
	}
	if err := (&Service{}).stillsWriteManifestStatic(folder, video, count, names); err != nil {
		rollback()
		return nil, err
	}
	return names, nil
}

// stillsWriteManifestStatic writes the manifest without needing service state.
func (s *Service) stillsWriteManifestStatic(folder, video string, count int, files []string) error {
	source, err := previewSourceRecord(video)
	if err != nil {
		return err
	}
	fileList := make([]any, len(files))
	for i, name := range files {
		fileList[i] = name
	}
	payload := map[string]any{
		"version": stillsManifestVer, "source": source, "count": count,
		"files": fileList, "created_at": time.Now().In(localLocation()).Format("2006-01-02T15:04:05-0700"),
	}
	temporary := filepath.Join(folder, stillsManifestName+".tmp")
	text, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(temporary, text, 0o644); err != nil {
		return err
	}
	return os.Rename(temporary, filepath.Join(folder, stillsManifestName))
}

func (s *Service) stillsGalleryLock(key string) *sync.Mutex {
	s.stillsMu.Lock()
	defer s.stillsMu.Unlock()
	lock := s.stillsLocks[key]
	if lock == nil {
		lock = &sync.Mutex{}
		s.stillsLocks[key] = lock
	}
	return lock
}

func stillsGalleryKey(task map[string]any) string {
	folder, err := stillsFolder(task)
	if err != nil {
		return "no-gallery:" + stringOf(task["id"])
	}
	return folder
}

func stillsAcceptFrame(path string, seen *stillDuplicates, accepted *[]string) bool {
	if imaging.BlackFrame(path) {
		_ = os.Remove(path)
		return false
	}
	distinct, err := seen.Add(path)
	if err != nil {
		distinct = false
	}
	if !distinct {
		_ = os.Remove(path)
		return false
	}
	*accepted = append(*accepted, path)
	return true
}

// generateStills mirrors local_stills.generate.
func (s *Service) generateStills(task map[string]any, count int, logf func(string), rng *rand.Rand, budget float64) (LocalStillsResult, error) {
	if logf == nil {
		logf = func(string) {}
	}
	if budget <= 0 {
		budget = stillsBudgetSeconds
	}
	key := stillsGalleryKey(task)
	lock := s.stillsGalleryLock(key)
	lock.Lock()
	defer lock.Unlock()
	s.stillsSlots <- struct{}{}
	defer func() { <-s.stillsSlots }()
	return s.generateStillsLocked(task, count, logf, rng, budget)
}

func (s *Service) generateStillsLocked(task map[string]any, count int, logf func(string), rng *rand.Rand, budget float64) (result LocalStillsResult, retErr error) {
	taskID := stringOf(task["id"])
	startedAt := time.Now()
	s.LogOperation("stills_start", map[string]any{"task_id": taskID, "status": "running", "count": count})
	defer func() {
		status := "done"
		if retErr != nil {
			status = "failed"
		}
		s.LogOperation("stills_end", map[string]any{
			"task_id": taskID, "status": status, "count": result.Generated,
			"duration_ms": operationDurationMS(startedAt),
		})
	}()
	code := taskFC2Code(task)
	if code == "" {
		return LocalStillsResult{}, &LocalStillsError{Message: "仅 FC2 影片支持本地剧照"}
	}
	status := stringOf(task["status"])
	if status == "queued" || status == "running" {
		return LocalStillsResult{}, &LocalStillsError{Message: "任务仍在运行，请完成后再生成剧照"}
	}
	taskType := stringOf(task["task_type"])
	if taskType == "copy" || taskType == "scan" {
		return LocalStillsResult{}, &LocalStillsError{Message: "该任务类型不支持生成剧照"}
	}
	video := stillsResolveVideo(task)
	if video == "" {
		return LocalStillsResult{}, &LocalStillsError{Message: "未找到本地视频文件，请确认影片未移走且该任务可访问本地目录"}
	}
	if count < 1 || count > stillsMaxCount {
		return LocalStillsResult{}, &LocalStillsError{Message: fmt.Sprintf("剧照张数应在 1–%d 张之间", stillsMaxCount)}
	}
	folder, err := stillsFolder(task)
	if err != nil {
		return LocalStillsResult{}, err
	}
	if s.stillsManifestCurrent(folder, video, count) {
		files := stillsImageFiles(folder)
		managed := 0
		for _, path := range files {
			if stillsNameRe.MatchString(filepath.Base(path)) {
				managed++
			}
		}
		return LocalStillsResult{
			Generated: 0, Reused: true, Folder: folder, Total: len(files),
			Message: fmt.Sprintf("本地剧照已是最新，共 %d 张，未重复生成", managed),
		}, nil
	}
	// Unified targeted release for this task's video and its own temp/still
	// files: the deferred cleanup covers probe errors, zero frames, install
	// failure and timeout instead of only the success path.
	release := newTaskRelease(s, taskID, folder, filepath.Dir(video))
	release.add(video)
	var tempDir string
	finished := false
	defer func() {
		if !finished {
			release.add(dirFiles(tempDir)...)
			release.release("stills_failed_release")
		}
		if tempDir != "" {
			_ = os.RemoveAll(tempDir)
		}
	}()
	ctx := context.Background()
	duration, hasVideo, err := s.stillsProbe(ctx, video)
	if err != nil {
		return LocalStillsResult{}, err
	}
	if !hasVideo {
		return LocalStillsResult{}, &LocalStillsError{Message: "视频不含画面轨道，无法抽帧"}
	}
	if duration < stillsMinDuration {
		return LocalStillsResult{}, &LocalStillsError{Message: fmt.Sprintf("视频时长仅 %.0f 秒，短于 %.0f 秒，无法生成有效剧照", duration, stillsMinDuration)}
	}
	if err := os.MkdirAll(folder, 0o755); err != nil {
		return LocalStillsResult{}, &LocalStillsError{Message: "未找到本地影片目录，无法保存剧照"}
	}
	temp, err := os.MkdirTemp(folder, ".fc2local-")
	if err != nil {
		return LocalStillsResult{}, &LocalStillsError{Message: err.Error()}
	}
	tempDir = temp
	deadline := time.Now().Add(time.Duration(math.Max(10.0, budget) * float64(time.Second)))
	seen := newStillDuplicates()
	for _, path := range stillsExistingForDuplicates(folder) {
		_, _ = seen.Add(path)
	}
	if rng == nil {
		rng = rand.New(rand.NewSource(time.Now().UnixNano()))
	}
	margin := math.Max(2.0, math.Min(60.0, duration*0.05))
	start, end := margin, duration-margin
	var accepted []string
	skipped := 0
	points := make([][]float64, count)
	for index := 0; index < count; index++ {
		points[index] = stillsPickPoints(start, end, index, count, rng)
	}
	ffmpegPath, err := s.stillsBinary("ffmpeg")
	if err != nil {
		return LocalStillsResult{}, err
	}
	expired := false
	for first := 0; first < count; first += stillsFrameBatch {
		if time.Now().After(deadline) {
			logf("FC2 本地剧照：抽帧耗时超限，已保留已生成画面")
			break
		}
		last := first + stillsFrameBatch
		if last > count {
			last = count
		}
		remaining := math.Min(20.0, time.Until(deadline).Seconds())
		var batch []FrameSpec
		var indexes []int
		for index := first; index < last; index++ {
			batch = append(batch, FrameSpec{
				Timestamp: points[index][0],
				Target:    filepath.Join(temp, fmt.Sprintf("%03d-0.jpg", index+1)),
			})
			indexes = append(indexes, index)
		}
		var settled []bool
		if remaining > 1.0 {
			settled = s.ffmpeg.ExtractFrames(ctx, ffmpegPath, video, batch, stillsFilter, remaining, "3", nil)
		} else {
			settled = make([]bool, len(batch))
		}
		for i, done := range settled {
			index := indexes[i]
			if time.Now().After(deadline) {
				logf("FC2 本地剧照：抽帧耗时超限，已保留已生成画面")
				expired = true
				break
			}
			picked := false
			target := filepath.Join(temp, fmt.Sprintf("%03d-0.jpg", index+1))
			if done && stillsAcceptFrame(target, seen, &accepted) {
				picked = true
			} else {
				for attempt := 1; attempt < len(points[index]); attempt++ {
					if time.Now().After(deadline) {
						break
					}
					candidate := filepath.Join(temp, fmt.Sprintf("%03d-%d.jpg", index+1, attempt))
					remaining = math.Min(20.0, time.Until(deadline).Seconds())
					if !s.ffmpeg.ExtractFrame(ctx, ffmpegPath, video, points[index][attempt], candidate, stillsFilter, remaining, "3", nil) {
						continue
					}
					if stillsAcceptFrame(candidate, seen, &accepted) {
						picked = true
						break
					}
				}
			}
			if !picked {
				skipped++
				logf(fmt.Sprintf("FC2 本地剧照：第 %d 段未找到可用画面，已跳过", index+1))
			}
		}
		// Targeted release of only this task's video after every 8-frame
		// batch, including the last one, before the next batch or stills
		// install; idempotent and limited to this task's video.
		s.ReleaseTaskFiles(taskID, "stills_batch_release", []string{video}, []string{filepath.Dir(video)})
		if expired {
			break
		}
	}
	if len(accepted) == 0 {
		return LocalStillsResult{}, &LocalStillsError{Message: "未能从视频中提取有效画面（可能全黑、近似重复或无法解码）"}
	}
	backup := filepath.Join(temp, "backup")
	names, err := stillsInstallWithService(s, folder, accepted, video, count, backup)
	if err != nil {
		return LocalStillsResult{}, &LocalStillsError{Message: err.Error()}
	}
	total := len(stillsImageFiles(folder))
	generated := len(names)
	message := fmt.Sprintf("已生成 %d 张本地剧照，当前共 %d 张剧照", generated, total)
	if skipped > 0 {
		message += fmt.Sprintf("；%d 个时段因黑帧或近似重复未生成", skipped)
	}
	release.add(dirFiles(tempDir)...)
	for _, name := range names {
		release.add(filepath.Join(folder, name))
	}
	release.release("stills_extraction")
	finished = true
	return LocalStillsResult{Generated: generated, Reused: false, Folder: folder, Total: total, Skipped: skipped, Message: message}, nil
}

func stillsInstallWithService(s *Service, folder string, accepted []string, video string, count int, backup string) ([]string, error) {
	managed := stillsManagedFiles(folder)
	type savedPair struct{ original, saved string }
	var saved []savedPair
	var installed []string
	if err := os.MkdirAll(backup, 0o755); err != nil {
		return nil, err
	}
	rollback := func() {
		for _, target := range installed {
			_ = os.Remove(target)
		}
		for _, pair := range saved {
			_ = os.Rename(pair.saved, pair.original)
		}
	}
	for index, path := range managed {
		target := filepath.Join(backup, fmt.Sprintf("%03d-%s", index, filepath.Base(path)))
		if err := os.Rename(path, target); err != nil {
			rollback()
			return nil, err
		}
		saved = append(saved, savedPair{original: path, saved: target})
	}
	names := make([]string, 0, len(accepted))
	for index, source := range accepted {
		name := fmt.Sprintf("%s%03d.jpg", stillsNamePrefix, index+1)
		target := filepath.Join(folder, name)
		if err := os.Rename(source, target); err != nil {
			rollback()
			return nil, err
		}
		installed = append(installed, target)
		names = append(names, name)
	}
	if err := s.stillsWriteManifestStatic(folder, video, count, names); err != nil {
		rollback()
		return nil, err
	}
	return names, nil
}
