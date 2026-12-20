package taskscan

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"javsp-go/internal/tasks"
)

// ExternalScanOutcome classifies an at-most-once reconciliation against the
// persistent task store (tasks.db).
type ExternalScanOutcome string

const (
	// ExternalScanMissing means no persisted task carries the external ref.
	ExternalScanMissing ExternalScanOutcome = "missing"
	// ExternalScanCreated means a new scan task was persisted for the ref.
	ExternalScanCreated ExternalScanOutcome = "created"
	// ExternalScanReused means an existing task with the same ref and the exact
	// same file list already exists (any status, including completed).
	ExternalScanReused ExternalScanOutcome = "reused"
	// ExternalScanConflict means the ref exists but cannot be adopted safely
	// (different file list, multiple tasks or non-scan task).
	ExternalScanConflict ExternalScanOutcome = "conflict"
)

// ExternalScanResult is the reconciliation result returned to the scheduler.
type ExternalScanResult struct {
	Outcome         ExternalScanOutcome
	TaskID          string
	TaskStatus      string
	ExistingTaskIDs []string
	ExistingFiles   []string
	Reason          string
}

func sortedFileSet(files []string) []string {
	out := dedupeAbs(files)
	sort.Strings(out)
	return out
}

func sameFileSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func classifyExternalScan(found []tasks.Task, expectedFiles []string) ExternalScanResult {
	expected := sortedFileSet(expectedFiles)
	if len(found) == 0 {
		return ExternalScanResult{Outcome: ExternalScanMissing, ExistingFiles: expected}
	}
	if len(found) > 1 {
		ids := make([]string, 0, len(found))
		for _, item := range found {
			ids = append(ids, item.ID())
		}
		firstFiles := sortedFileSet(found[0].Strings("input_files"))
		return ExternalScanResult{
			Outcome:         ExternalScanConflict,
			TaskID:          found[0].ID(),
			TaskStatus:      found[0].Status(),
			ExistingTaskIDs: ids,
			ExistingFiles:   firstFiles,
			Reason:          fmt.Sprintf("发现 %d 个同源扫描任务 (%s)，需人工核对", len(found), strings.Join(ids, ", ")),
		}
	}
	task := found[0]
	existing := sortedFileSet(task.Strings("input_files"))
	if task.String("task_type") != "scan" {
		return ExternalScanResult{
			Outcome:         ExternalScanConflict,
			TaskID:          task.ID(),
			TaskStatus:      task.Status(),
			ExistingTaskIDs: []string{task.ID()},
			ExistingFiles:   existing,
			Reason:          fmt.Sprintf("同源记录 %s 不是扫描任务", task.ID()),
		}
	}
	if sameFileSet(existing, expected) {
		return ExternalScanResult{
			Outcome:         ExternalScanReused,
			TaskID:          task.ID(),
			TaskStatus:      task.Status(),
			ExistingTaskIDs: []string{task.ID()},
			ExistingFiles:   existing,
		}
	}
	return ExternalScanResult{
		Outcome:         ExternalScanConflict,
		TaskID:          task.ID(),
		TaskStatus:      task.Status(),
		ExistingTaskIDs: []string{task.ID()},
		ExistingFiles:   existing,
		Reason: fmt.Sprintf("已有同源扫描任务 %s（状态 %s），但文件清单不一致：已有 %d 个，本次 %d 个，需人工核对",
			task.ID(), task.Status(), len(existing), len(expected)),
	}
}

// LookupExternalScan reconciles a persisted external_ref against tasks.db
// without creating anything. It searches every status, never just active tasks.
func (s *Service) LookupExternalScan(ctx context.Context, externalRef string, expectedFiles []string) (ExternalScanResult, error) {
	ref := strings.TrimSpace(externalRef)
	if ref == "" {
		return ExternalScanResult{}, errors.New("缺少外部任务标识")
	}
	if s.store == nil {
		return ExternalScanResult{}, errors.New("任务存储未初始化")
	}
	found, err := s.store.FindByExternalRef(ctx, ref)
	if err != nil {
		return ExternalScanResult{}, err
	}
	return classifyExternalScan(found, expectedFiles), nil
}

// SubmitExternalScan atomically reconciles then (only when confirmed absent)
// persists a precise file-list scan task carrying the stable external_ref.
// A crash before or after persistence is recovered by repeating this call:
// the persistent ref makes the operation at-most-once.
func (s *Service) SubmitExternalScan(ctx context.Context, externalRef string, inputFiles []string, presetID string) (ExternalScanResult, error) {
	ref := strings.TrimSpace(externalRef)
	if ref == "" {
		return ExternalScanResult{}, errors.New("缺少外部任务标识")
	}
	if s.store == nil {
		return ExternalScanResult{}, errors.New("任务存储未初始化")
	}
	for _, path := range inputFiles {
		if strings.TrimSpace(path) == "" || strings.ContainsRune(path, 0) {
			return ExternalScanResult{}, errors.New("请选择目录或视频文件")
		}
	}
	paths := dedupeAbs(inputFiles)
	if len(paths) == 0 {
		return ExternalScanResult{}, errors.New("请选择目录或视频文件")
	}
	s.queueMu.Lock()
	defer s.queueMu.Unlock()
	found, err := s.store.FindByExternalRef(ctx, ref)
	if err != nil {
		return ExternalScanResult{}, err
	}
	if len(found) > 0 {
		return classifyExternalScan(found, paths), nil
	}
	if strings.TrimSpace(presetID) == "" {
		presetID = "default"
	}
	taskID := randomHex(12)
	name := fmt.Sprintf("扫描：%d 个所选文件", len(paths))
	task := tasks.Task{
		"id": taskID, "task_type": "scan", "name": name, "file_name": name,
		"input_directory": paths[0], "input_files": toAnyStrings(paths),
		"preset_id": presetID, "preset_name": presetID, "source": "manual",
		"skip_scraped": true, "review_guard": true, "retry_of": nil,
		"external_ref": ref,
		"status":       tasks.TaskQueued, "created_at": tasks.NowISO(),
		"started_at": nil, "finished_at": nil,
		"batch_id": taskID, "task_concurrency": 1, "size_bytes": 0, "error": nil,
		"scan": map[string]any{
			"discovered_files": 0, "created_tasks": 0,
			"message": "等待后台扫描；挂载盘响应较慢时请勿重复提交",
		},
		"log_tail": []string{"已接收下载完成清单的精确扫描请求，等待后台处理"},
	}
	if err := s.persistTask(ctx, task); err != nil {
		// The partial unique index on external_ref turns a cross-process race
		// into a write error; re-read and reconcile instead of duplicating.
		if again, lookupErr := s.store.FindByExternalRef(ctx, ref); lookupErr == nil && len(again) > 0 {
			return classifyExternalScan(again, paths), nil
		}
		return ExternalScanResult{}, err
	}
	if s.manager != nil {
		s.manager.Enqueue(task)
	}
	return ExternalScanResult{
		Outcome:         ExternalScanCreated,
		TaskID:          taskID,
		TaskStatus:      tasks.TaskQueued,
		ExistingTaskIDs: []string{taskID},
		ExistingFiles:   paths,
	}, nil
}
