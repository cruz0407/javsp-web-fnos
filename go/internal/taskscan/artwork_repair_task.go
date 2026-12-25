package taskscan

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"javsp-go/internal/artwork"
	"javsp-go/internal/tasks"
)

// errArtworkInterrupted mirrors artwork_repair's InterruptedError: the task was
// cancelled (or deleted) while the repair ran.
var errArtworkInterrupted = errors.New("补图已停止")

// runArtworkRepairTask mirrors artwork_repair.run: fill only the missing
// poster/fanart/stills without touching the video, the NFO or any metadata.
// Registered as the "artwork_repair" Manager handler.
func (s *Service) runArtworkRepairTask(ctx context.Context, m *tasks.Manager, task tasks.Task) error {
	taskID := task.ID()
	logs := tasks.ToStrings(task["log_tail"])
	s.artworkJobStart(taskID)
	defer s.artworkJobDone(taskID)

	// Python's finally block: cancel markers win, a deleted task is not
	// re-inserted, and a succeeded repair notifies the fnOS bridge. The join
	// and final persist check the store so a cancel/delete during the preview
	// step always produces cancelled/deleted rather than succeeded (H-2).
	var previewStep *taskPreviewStep
	finish := func() error {
		logs = s.joinTaskPreviewStep(task, previewStep, logs)
		task["finished_at"] = tasks.NowISO()
		if err := s.finishHandlerTask(ctx, m, task, logs); err != nil {
			return err
		}
		if task.Status() == tasks.TaskSucceeded {
			s.notifyFnos(task)
		}
		return nil
	}

	if s.handlerCancelled(ctx, taskID) {
		task["status"] = tasks.TaskCancelled
		task["error"] = nil
		return finish()
	}
	task["status"] = tasks.TaskRunning
	task["started_at"] = tasks.NowISO()
	if err := s.persistHandlerTask(ctx, task); err != nil {
		return err
	}
	// 257: start this task's internal preview step once it is running. When the
	// repair also continues into the copy flow, runCopyTask owns that single
	// preview step; this handler must not start a second one for the same id.
	if task.Bool("preview_gap") && !task.Bool("copy_gap") {
		previewStep = s.startTaskPreviewStep(task)
	}

	paths := taskInputFiles(task)
	if len(paths) == 0 {
		paths = []string{task.String("input_directory")}
	}
	warnings, err := s.repairTaskArtwork(ctx, taskID, paths, tasks.MapValue(task["incremental_config"]))
	status, logs, handled := repairOutcome(logs, warnings, err, s.handlerCancelled(ctx, taskID))
	task["status"] = status
	if status == tasks.TaskFailed {
		task["error"] = err.Error()
	} else {
		task["error"] = nil
	}
	if status == tasks.TaskSucceeded {
		s.touchLinkedArtwork(ctx, task)
	}
	if handled {
		return finish()
	}
	if err := finish(); err != nil {
		return err
	}
	// tasks._run_task: a repair child that also needs the plot continues into
	// the copy flow in the same task (copy_gap); the preview was already run as
	// this task's internal step inside finish().
	if task.Bool("copy_gap") && task.Status() == tasks.TaskSucceeded {
		return s.runCopyTask(ctx, m, task)
	}
	return nil
}

// repairOutcome mirrors the try/except branches of artwork_repair.run:
// interrupted/cancelled -> cancelled, other errors -> failed, otherwise
// succeeded with the warning lines and the frozen completion sentence.
// handled=true means the handler finishes here (cancel or failure).
func repairOutcome(logs, warnings []string, err error, cancelled bool) (status string, out []string, handled bool) {
	if err != nil {
		if cancelled || errors.Is(err, errArtworkInterrupted) {
			return tasks.TaskCancelled, logs, true
		}
		return tasks.TaskFailed, append(logs, err.Error()), true
	}
	if cancelled {
		return tasks.TaskCancelled, logs, true
	}
	logs = append(logs, warnings...)
	if len(warnings) > 0 {
		logs = append(logs, "补图完成，已保留可用图片")
	} else {
		logs = append(logs, "只补齐缺失图片完成，视频与 NFO 保持原样")
	}
	return tasks.TaskSucceeded, logs, false
}

// repairSnapshot is the pre-repair (size, mtime_ns) of the input videos plus
// the NFO digest, so a change mid-flight stops the repair.
type repairSnapshot struct {
	nfo    string
	digest string
	files  []repairFile
}

// repairFile is one video's frozen (size, mtime_ns) pair.
type repairFile struct {
	path  string
	size  int64
	mtime int64
}

// repairTaskArtwork mirrors artwork_repair.repair: classify the group, then
// fill each missing artwork file through the existing retry writers with the
// NFO/video change and cancellation guards. The returned warnings are the
// per-file failures Python appends to the task log.
func (s *Service) repairTaskArtwork(ctx context.Context, taskID string, paths []string, config map[string]any) ([]string, error) {
	inspector := s.artworkInspector(config)
	plan, err := inspector.ClassifyGroup(ctx, paths, false, false)
	if err != nil {
		return nil, err
	}
	state := tasks.DecisionState(plan)
	if state == "complete" {
		return nil, nil
	}
	if state != "repair" {
		return nil, errors.New(tasks.DecisionReason(plan))
	}
	member := repairMember(plan)
	if member == nil {
		return nil, errors.New(tasks.DecisionReason(plan))
	}
	artworkMap := tasks.MapValue(member["artwork"])
	if artworkMap == nil {
		artworkMap = map[string]any{}
	}
	folder := resolveTaskPath(filepath.Dir(paths[0]))
	snapshot, err := snapshotRepair(paths, member)
	if err != nil {
		return nil, err
	}
	check := func() error { return s.artworkCheck(ctx, taskID, snapshot) }

	warnings := make([]string, 0)
	var written []string
	defer func() {
		if len(written) > 0 {
			s.artwork.ReleaseTaskFiles(taskID, "artwork_repair", written, []string{folder})
		}
	}()
	writeMissing := func(target string, writer func(temp string) error) error {
		safe, safeErr := safeArtworkTarget(folder, target)
		if safeErr != nil {
			return safeErr
		}
		if err := check(); err != nil {
			return err
		}
		if tasks.ValidateImage(safe) {
			return nil
		}
		if err := os.MkdirAll(filepath.Dir(safe), 0o755); err != nil {
			return err
		}
		temporary := filepath.Join(filepath.Dir(safe), ".incremental-"+randomHex(32)+filepath.Ext(safe))
		defer func() { _ = os.Remove(temporary) }()
		if err := writer(temporary); err != nil {
			if errors.Is(err, errArtworkInterrupted) {
				return err
			}
			warnings = append(warnings, filepath.Base(safe)+"："+err.Error())
			return nil
		}
		if !tasks.ValidateImage(temporary) {
			warnings = append(warnings, filepath.Base(safe)+"：下载或生成的图片无效")
			return nil
		}
		if err := check(); err != nil {
			return err
		}
		if !tasks.ValidateImage(safe) {
			if err := os.Rename(temporary, safe); err != nil {
				return err
			}
			written = append(written, safe)
		}
		return nil
	}

	fanart := plainPath(artworkMap["fanart_file"])
	poster := plainPath(artworkMap["poster_file"])
	fanartTarget, err := safeArtworkTarget(folder, fanart)
	if err != nil {
		return nil, err
	}
	posterTarget, err := safeArtworkTarget(folder, poster)
	if err != nil {
		return nil, err
	}
	missing := repairMissingSet(plan)

	if missing[fanart] {
		coverWriter := func(temp string) error {
			if err := check(); err != nil {
				return err
			}
			urls := tasks.ToStrings(artworkMap["cover_urls"])
			if s.artwork.PickTaskCover(ctx, urls, temp) {
				return nil
			}
			return errors.New("封面补齐失败：没有可用的横版主图来源")
		}
		if err := writeMissing(fanart, coverWriter); err != nil {
			return warnings, err
		}
	}
	if missing[poster] && tasks.ValidateImage(fanartTarget) {
		if err := writeMissing(poster, func(temp string) error {
			return artwork.RebuildTaskPoster(fanartTarget, temp)
		}); err != nil {
			return warnings, err
		}
	}
	for index, raw := range tasks.ToStrings(artworkMap["preview_pics"]) {
		target := filepath.Join(folder, "extrafanart", fmt.Sprintf("%d.png", index))
		if !missing[target] {
			continue
		}
		url := raw
		if err := writeMissing(target, func(temp string) error {
			_, downloadErr := s.artwork.DownloadTaskImage(ctx, url, temp)
			return downloadErr
		}); err != nil {
			return warnings, err
		}
	}
	if err := check(); err != nil {
		return warnings, err
	}
	if len(warnings) > 0 {
		hasStill := false
		for _, candidate := range artworkFiles(filepath.Join(folder, "extrafanart")) {
			if tasks.ValidateImage(candidate) {
				hasStill = true
				break
			}
		}
		if !(tasks.ValidateImage(posterTarget) || tasks.ValidateImage(fanartTarget) || hasStill) {
			return warnings, errors.New("未获取到有效封面或剧照：" + strings.Join(tailLines(warnings, 3), "；"))
		}
		return warnings, nil
	}
	final, err := s.artworkInspector(config).ClassifyGroup(ctx, paths, false, false)
	if err != nil {
		return warnings, err
	}
	// A final "preview" state means every required artwork image is now
	// present and the only remaining gap is preview.jpg, which is generated by
	// this task's internal preview step (H-1: in shared/read-only folders the
	// preview intentionally goes to the task cache and never appears as a
	// folder preview.jpg). Treat it as a completed repair.
	finalState := tasks.DecisionState(final)
	if finalState != "complete" && finalState != "preview" {
		return warnings, errors.New("补图后仍需检查：" + tasks.DecisionReason(final))
	}
	return warnings, nil
}

// artworkInspector mirrors artwork_repair's `Inspector(config,
// include_active=False)`: the same classify_group implementation the scan/gap
// flow uses, reading media_index.db for the film's artwork record.
func (s *Service) artworkInspector(config map[string]any) *tasks.Inspector {
	return tasks.NewInspector(tasks.InspectorConfig{
		Config:        config,
		ExcludeActive: true,
		Media:         s.mediaIndex(),
		Tasks:         s.store,
	})
}

// repairMember returns the first member classified as "repair".
func repairMember(plan tasks.Decision) map[string]any {
	values, _ := plan["members"].([]any)
	for _, raw := range values {
		member := tasks.MapValue(raw)
		if member != nil && tasks.DecisionState(member) == "repair" {
			return member
		}
	}
	return nil
}

// repairMissingSet collects every member's missing path list.
func repairMissingSet(plan tasks.Decision) map[string]bool {
	missing := map[string]bool{}
	values, _ := plan["members"].([]any)
	for _, raw := range values {
		member := tasks.MapValue(raw)
		if member == nil {
			continue
		}
		for _, p := range tasks.ToStrings(member["missing"]) {
			missing[p] = true
		}
	}
	return missing
}

// snapshotRepair records the NFO digest and the video (size, mtime_ns) so the
// repair stops when either changes mid-flight.
func snapshotRepair(paths []string, member map[string]any) (repairSnapshot, error) {
	snapshot := repairSnapshot{nfo: plainPath(member["nfo"])}
	data, err := os.ReadFile(snapshot.nfo)
	if err != nil {
		return snapshot, err
	}
	sum := sha256.Sum256(data)
	snapshot.digest = hex.EncodeToString(sum[:])
	for _, p := range paths {
		info, statErr := os.Stat(p)
		if statErr != nil {
			return snapshot, statErr
		}
		snapshot.files = append(snapshot.files, repairFile{path: p, size: info.Size(), mtime: info.ModTime().UnixNano()})
	}
	return snapshot, nil
}

// artworkCheck mirrors the repair closure `check()`: cancel marker, unchanged
// NFO digest and unchanged video (size, mtime_ns).
func (s *Service) artworkCheck(ctx context.Context, taskID string, snapshot repairSnapshot) error {
	if s.handlerCancelled(ctx, taskID) {
		return errArtworkInterrupted
	}
	data, err := os.ReadFile(snapshot.nfo)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != snapshot.digest {
		return errors.New("NFO 在补图时已变化，停止操作")
	}
	for _, original := range snapshot.files {
		info, statErr := os.Stat(original.path)
		if statErr != nil {
			return statErr
		}
		if info.Size() != original.size || info.ModTime().UnixNano() != original.mtime {
			return errors.New("视频在补图时已变化，停止操作")
		}
	}
	return nil
}

// safeArtworkTarget mirrors artwork_repair's safe_target: the resolved target
// parent must be the film folder or its (non-symlinked) extrafanart folder.
func safeArtworkTarget(folder, path string) (string, error) {
	resolved := resolveTaskPath(path)
	parent := filepath.Dir(resolved)
	extra := filepath.Join(folder, "extrafanart")
	if parent != folder && parent != extra {
		return "", errors.New("图片目标超出影片目录，停止补图")
	}
	if parent == extra && resolveTaskPath(extra) != extra {
		return "", errors.New("图片目标超出影片目录，停止补图")
	}
	return path, nil
}

// resolveTaskPath mirrors pathlib.Path.resolve(strict=False): symlinks of the
// existing prefix are resolved, missing trailing components stay lexical.
func resolveTaskPath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = filepath.Clean(p)
	}
	if resolved, evalErr := filepath.EvalSymlinks(abs); evalErr == nil {
		return resolved
	}
	dir, base := filepath.Split(abs)
	if dir != "" && base != "" {
		if resolvedDir, evalErr := filepath.EvalSymlinks(filepath.Clean(dir)); evalErr == nil {
			return filepath.Join(resolvedDir, base)
		}
	}
	return filepath.Clean(abs)
}

// artworkFiles lists a folder's entries (empty when it does not exist).
func artworkFiles(folder string) []string {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		out = append(out, filepath.Join(folder, entry.Name()))
	}
	return out
}

// tailLines returns up to n trailing entries.
func tailLines(values []string, n int) []string {
	if n <= 0 || len(values) <= n {
		return values
	}
	return values[len(values)-n:]
}

// plainPath renders a task/artwork value as a path string.
func plainPath(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return ""
}
