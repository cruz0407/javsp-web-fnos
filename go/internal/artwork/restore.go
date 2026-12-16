package artwork

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"

	"javsp-go/internal/httpsrv"
)

type restorePlanData struct {
	mode          string
	originalFiles []string
	organized     []string
	generated     []string
}

func sameStringList(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

func sameFile(original, organized string) bool {
	oi, err := os.Stat(original)
	if err != nil {
		return false
	}
	zi, err := os.Stat(organized)
	if err != nil {
		return false
	}
	return os.SameFile(oi, zi)
}

// restorePlan mirrors tasks._restore_plan.
func restorePlan(task map[string]any) *restorePlanData {
	organizer := mapValue(task, "file_organizer")
	if organizer == nil {
		return nil
	}
	if pythonTruthy(organizer["preexisting_output"]) || pythonTruthy(organizer["replaced_existing"]) {
		return nil
	}
	originalFiles := stringList(organizer["original_files"])
	organizedFiles := stringList(organizer["organized_files"])
	generatedFiles := stringList(organizer["generated_files"])
	if sameStringList(originalFiles, organizedFiles) {
		return nil
	}
	if len(originalFiles) == 0 || len(originalFiles) != len(organizedFiles) {
		return nil
	}
	for _, path := range organizedFiles {
		if !fileExists(path) {
			return nil
		}
	}
	allMissing := true
	for _, path := range originalFiles {
		if fileExists(path) {
			allMissing = false
			break
		}
	}
	if allMissing {
		return &restorePlanData{mode: "move", originalFiles: originalFiles, organized: organizedFiles, generated: generatedFiles}
	}
	allSame := true
	for i := range originalFiles {
		if !fileExists(originalFiles[i]) || !sameFile(originalFiles[i], organizedFiles[i]) {
			allSame = false
			break
		}
	}
	if allSame {
		return &restorePlanData{mode: "hardlink", originalFiles: originalFiles, organized: organizedFiles, generated: generatedFiles}
	}
	return nil
}

func moveFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Remove(src)
}

// restoreTaskFiles mirrors tasks.restore_task_files.
func (s *Service) restoreTaskFiles(ctx context.Context, taskID string) bool {
	s.taskMu.Lock()
	defer s.taskMu.Unlock()
	task, err := s.getTaskRecord(ctx, taskID, true)
	if err != nil || task == nil {
		return false
	}
	status := stringOf(task["status"])
	if status == "queued" || status == "running" || pythonTruthy(task["image_retry_running"]) {
		return false
	}
	plan := restorePlan(task)
	if plan == nil {
		return false
	}
	type movedPair struct{ original, organized string }
	var moved []movedPair
	rollback := func() {
		for i := len(moved) - 1; i >= 0; i-- {
			pair := moved[i]
			if fileExists(pair.original) && !fileExists(pair.organized) {
				_ = moveFile(pair.original, pair.organized)
			}
		}
	}
	if plan.mode == "move" {
		for i, organized := range plan.organized {
			original := plan.originalFiles[i]
			if err := moveFile(organized, original); err != nil {
				rollback()
				return false
			}
			moved = append(moved, movedPair{original: original, organized: organized})
		}
	} else {
		for _, organized := range plan.organized {
			if err := os.Remove(organized); err != nil {
				rollback()
				return false
			}
		}
	}
	outputRoot := ""
	if output := mapValue(task, "image_output"); output != nil {
		outputRoot = trimmed(output["save_dir"])
	}
	var removable []string
	for _, path := range plan.generated {
		if fileExists(path) {
			removable = append(removable, path)
		}
	}
	if outputRoot != "" && isDir(outputRoot) {
		for _, path := range s.fanartPaths("", map[string]any{"save_dir": outputRoot}, true) {
			if !isPlaceholder(path) {
				removable = append(removable, path)
			}
		}
	}
	seen := map[string]bool{}
	for _, path := range removable {
		if seen[path] {
			continue
		}
		seen[path] = true
		_ = os.Remove(path)
	}
	if fanartDir := filepath.Join(outputRoot, "extrafanart"); outputRoot != "" && isDir(fanartDir) {
		if entries, err := os.ReadDir(fanartDir); err == nil && len(entries) == 0 {
			_ = os.Remove(fanartDir)
		}
	}
	if outputRoot != "" && isDir(outputRoot) {
		if entries, err := os.ReadDir(outputRoot); err == nil && len(entries) == 0 {
			_ = os.Remove(outputRoot)
		}
	}
	task["restored_at"] = nowISO()
	appendTaskLog(task, "已还原原始影片文件并移除本次刮削生成文件")
	if err := s.persistTask(ctx, task); err != nil {
		return false
	}
	_ = httpsrv.NewOrderedMap
	return true
}

func (s *Service) restoreHandlerResult(ctx context.Context, taskID string) (*httpsrv.OrderedMap, error) {
	if !s.restoreTaskFiles(ctx, taskID) {
		return nil, fail(400, "无法还原：原文件已存在、整理后文件不存在，或任务没有完整的整理记录")
	}
	return httpsrv.NewOrderedMap().Set("ok", true), nil
}

var _ = strings.TrimSpace
