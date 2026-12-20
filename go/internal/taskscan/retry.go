package taskscan

import (
	"context"
	"errors"
	"fmt"
	"os"

	"javsp-go/internal/httpsrv"
	"javsp-go/internal/tasks"
)

// skipIDReason mirrors {'id': ..., 'reason': ...} (no name key).
func skipIDReason(id, reason string) *httpsrv.OrderedMap {
	return httpsrv.NewOrderedMap().Set("id", id).Set("reason", reason)
}

// skipIDNameReason mirrors {'id': ..., 'name': ..., 'reason': ...}.
func skipIDNameReason(id string, name any, reason string) *httpsrv.OrderedMap {
	return httpsrv.NewOrderedMap().Set("id", id).Set("name", name).Set("reason", reason)
}

// reservedSet mirrors task_actions._reserved_ids membership.
type reservedSet map[string]bool

func newReservedSet(ids []string) reservedSet {
	set := reservedSet{}
	for _, id := range ids {
		set[id] = true
	}
	return set
}

func (r reservedSet) has(id string) bool { return r[id] }

// presetExists mirrors storage.get_preset truthiness.
func (s *Service) presetExists(presetID string) bool {
	find := func() (bool, error) {
		value, err := s.data.ReadJSON(tasks.FilePresets)
		if err != nil {
			return false, err
		}
		list, _ := value.([]any)
		for _, entry := range list {
			if m := tasks.MapValue(entry); m != nil && rawString(m, "id") == presetID {
				return true, nil
			}
		}
		return false, nil
	}
	found, err := find()
	if err == nil {
		return found
	}
	if !errors.Is(err, os.ErrNotExist) {
		return false
	}
	// Seed data/presets.json from vendor config like storage.ensure_seed_data.
	if _, seedErr := tasks.LoadPresetConfigData(s.deps.DataDir, s.deps.VendorDir, "default"); seedErr != nil {
		return false
	}
	found, _ = find()
	return found
}

// originalName mirrors `original.get('file_name') or original.get('name')`.
func originalName(task tasks.Task) string {
	return firstNonEmpty(task.String("file_name"), task.String("name"))
}

type batchChild struct {
	ID     string
	Status string
}

// batchChildren mirrors the retry_batch child query (payload batch_id).
func (s *Service) batchChildren(ctx context.Context, batchID, excludeID string) ([]batchChild, error) {
	if s.store == nil {
		return nil, errors.New("任务存储未初始化")
	}
	rows, err := s.store.DB().QueryContext(ctx,
		"SELECT id,status FROM tasks WHERE json_extract(payload,'$.batch_id')=? AND id!=? LIMIT 51",
		batchID, excludeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]batchChild, 0)
	for rows.Next() {
		var item batchChild
		if err := rows.Scan(&item.ID, &item.Status); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// retryBatch mirrors task_actions.retry_batch.
func (s *Service) retryBatch(ctx context.Context, ids []string) ([]tasks.Task, []any, error) {
	accepted := make([]tasks.Task, 0)
	skipped := make([]any, 0)
	pending := make([]string, 0, len(ids))
	seenPending := map[string]bool{}
	for _, id := range ids {
		if !seenPending[id] {
			seenPending[id] = true
			pending = append(pending, id)
		}
	}
	visited := map[string]bool{}

	s.queueMu.Lock()
	defer s.queueMu.Unlock()
	reserved := newReservedSet(s.reservedIDs())
	for len(pending) > 0 {
		taskID := pending[0]
		pending = pending[1:]
		if visited[taskID] {
			continue
		}
		if len(visited) >= maxRetryVisited || len(accepted) >= maxRetryBatch {
			skipped = append(skipped, skipIDReason(taskID, "单次最多提交 50 条，请在失败列表分批重试"))
			continue
		}
		visited[taskID] = true
		original, err := s.store.Record(ctx, taskID, false)
		if err != nil {
			return nil, nil, err
		}
		reason := ""
		if original == nil {
			reason = "记录不存在"
		} else if original.String("task_type") == "media" {
			reason = "媒体库记录不可重试"
		} else if status := original.Status(); status != tasks.TaskFailed && status != tasks.TaskCancelled {
			reason = "任务不再处于失败或停止状态"
		} else if original.Bool("image_retry_running") || original.Bool("google_cover_search_running") {
			reason = "正在补图或搜索封面"
		} else if original.String("input_directory") == "" {
			reason = "历史记录缺少输入路径"
		} else if !s.presetExists(firstNonEmpty(original.String("preset_id"), "default")) {
			reason = "原预设已删除，请单条重试并选择可用预设"
		}
		var previous tasks.Task
		if original != nil && original.String("retry_task_id") != "" {
			previous, err = s.store.Record(ctx, original.String("retry_task_id"), false)
			if err != nil {
				return nil, nil, err
			}
		}
		if reason == "" && reserved.has(taskID) {
			reason = "任务正在停止，请等待进程退出"
		}
		if reason == "" && previous != nil {
			status := previous.Status()
			if status == tasks.TaskQueued || status == tasks.TaskRunning {
				reason = "已提交重试，请等待扫描完成"
			}
		}
		if reason == "" && previous != nil && previous.Status() == tasks.TaskSucceeded {
			children, cerr := s.batchChildren(ctx, previous.ID(), previous.ID())
			if cerr != nil {
				return nil, nil, cerr
			}
			if len(children) > 50 {
				reason = "该批次较大，请直接在失败列表勾选影片任务，分批重试"
			} else {
				failed := make([]string, 0)
				for _, child := range children {
					if child.Status == tasks.TaskFailed || child.Status == tasks.TaskCancelled {
						failed = append(failed, child.ID)
					}
				}
				if len(failed) > 0 {
					pending = append(pending, failed...)
					skipped = append(skipped, skipIDNameReason(taskID, originalName(original),
						fmt.Sprintf("上次扫描已完成，改为处理其中 %d 条失败/停止影片任务", len(failed))))
					continue
				}
				if len(children) > 0 {
					reason = "重试影片仍在处理或已完成，没有需要再次重试的失败影片"
				}
			}
		}
		if reason != "" {
			var name any
			if original != nil {
				name = originalName(original)
			}
			skipped = append(skipped, skipIDNameReason(taskID, name, reason))
			continue
		}

		if original.String("task_type") == "gap" && original["gap_plan"] != nil {
			// Retrying a failed smart plan must run another local plan, not a
			// forced full scrape of the same mount.
			newPlan, planErr := s.createGapPlanLocked(ctx, original.String("input_directory"),
				firstNonEmpty(original.String("preset_id"), "default"), taskInputFiles(original))
			if planErr != nil {
				skipped = append(skipped, skipIDReason(taskID, planErr.Error()))
				continue
			}
			if tasks.ToBool(newPlan["reused"]) {
				skipped = append(skipped, skipIDReason(taskID, "相同范围已有运行中的智能计划，未重复创建："+newPlan.ID()))
				continue
			}
			original["retry_task_id"] = newPlan.ID()
			if err := s.persistTask(ctx, original); err != nil {
				return nil, nil, err
			}
			accepted = append(accepted, newPlan)
			continue
		}

		if taskType := original.String("task_type"); taskType == "copy" || taskType == "preview" || taskType == "artwork_repair" || taskType == "actor_backfill" {
			// Repair children keep their known identity and type; retrying one
			// must never turn into a fresh scan of the mount.
			excluded := map[string]bool{
				"log_tail": true, "log_entries": true, "progress": true,
				"started_at": true, "finished_at": true, "error": true,
				"retry_task_id": true, "retry_of": true,
			}
			clone := tasks.Task{}
			for key, value := range original {
				if excluded[key] {
					continue
				}
				clone[key] = tasks.DeepCopyValue(value)
			}
			cloneID := randomHex(12)
			clone["id"] = cloneID
			clone["status"] = tasks.TaskQueued
			clone["created_at"] = tasks.NowISO()
			clone["retry_of"] = taskID
			clone["log_tail"] = []string{fmt.Sprintf("重试%s任务：%s", taskType,
				firstNonEmpty(original.String("name"), original.String("file_name"), taskID))}
			original["retry_task_id"] = cloneID
			if err := s.persistTask(ctx, original); err != nil {
				return nil, nil, err
			}
			if err := s.persistTask(ctx, clone); err != nil {
				return nil, nil, err
			}
			if s.manager != nil {
				s.manager.Enqueue(clone)
			}
			accepted = append(accepted, clone)
			continue
		}

		scan, scanErr := s.submitScanLocked(ctx, scanRequest{
			InputDirectory: original.String("input_directory"),
			PresetID:       firstNonEmpty(original.String("preset_id"), "default"),
			InputFiles:     taskInputFiles(original),
			SkipScraped:    original.String("task_type") == "artwork_repair",
			RetryOf:        taskID,
			ReviewGuard:    original.Bool("review_guard"),
		})
		if scanErr != nil {
			skipped = append(skipped, skipIDReason(taskID, scanErr.Error()))
			continue
		}
		if tasks.ToBool(scan["reused"]) {
			skipped = append(skipped, skipIDReason(taskID, "相同范围已有活动扫描，未重复提交："+scan.ID()))
			continue
		}
		original["retry_task_id"] = scan.ID()
		if err := s.persistTask(ctx, original); err != nil {
			return nil, nil, err
		}
		accepted = append(accepted, scan)
	}
	return accepted, skipped, nil
}
