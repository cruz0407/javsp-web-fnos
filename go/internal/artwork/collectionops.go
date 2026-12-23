package artwork

import (
	"context"
	"sort"
	"strings"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/httpsrv"
)

func mapToOrderedMap(item map[string]any) *httpsrv.OrderedMap {
	if item == nil {
		return httpsrv.NewOrderedMap()
	}
	converted := pyjson.ConvertToOrdered(item)
	if ordered, ok := converted.(*pyjson.OrderedMap); ok {
		return ordered
	}
	return httpsrv.NewOrderedMap()
}

// setTaskCollection mirrors PUT /api/tasks/{task_id}/collection.
func (s *Service) setTaskCollection(ctx context.Context, taskID string, manual *string) (*httpsrv.OrderedMap, error) {
	item := s.getFilmDetail(ctx, taskID)
	if item == nil {
		return nil, fail(404, "影片不存在")
	}
	if s.deps.Collection == nil {
		return nil, fail(503, "合集判定服务未配置")
	}
	result, err := s.deps.Collection.SetManual(mapToOrderedMap(item), manual)
	if err != nil {
		return nil, fail(400, err.Error())
	}
	return httpsrv.NewOrderedMap().Set("ok", true).Set("collection", result), nil
}

// recomputeTaskCollection mirrors POST /api/tasks/{task_id}/collection/recompute.
func (s *Service) recomputeTaskCollection(ctx context.Context, taskID string) (*httpsrv.OrderedMap, error) {
	item := s.getFilmDetail(ctx, taskID)
	if item == nil {
		return nil, fail(404, "影片不存在")
	}
	if s.deps.Collection == nil {
		return nil, fail(503, "合集判定服务未配置")
	}
	result, err := s.deps.Collection.JudgeItem(mapToOrderedMap(item))
	if err != nil {
		return nil, fail(400, err.Error())
	}
	return httpsrv.NewOrderedMap().Set("ok", true).Set("collection", result), nil
}

// deleteLibraryEntries mirrors POST /api/library/delete.
func (s *Service) deleteLibraryEntries(ctx context.Context, ids []string) (*httpsrv.OrderedMap, error) {
	if s.deps.Tasks == nil {
		return nil, fail(503, "影片库存储未配置")
	}
	removed, err := s.deps.Tasks.DeleteCatalogEntries(ctx, ids)
	if err != nil {
		return nil, fail(500, err.Error())
	}
	return httpsrv.NewOrderedMap().Set("removed", removed), nil
}

type repairRecord struct {
	id      string
	summary map[string]any
}

// repairLibraryEntries mirrors task_store.repair_catalog: collapse durable
// records only when they identify the same concrete video or source.
func (s *Service) repairLibraryEntries(ctx context.Context) (*httpsrv.OrderedMap, error) {
	if s.deps.Tasks == nil {
		return nil, fail(503, "影片库存储未配置")
	}
	data, err := s.deps.Tasks.Catalog(ctx)
	if err != nil {
		return nil, fail(500, err.Error())
	}
	var records []repairRecord
	for _, raw := range asList(data["items"]) {
		item := asMap(raw)
		if item == nil {
			continue
		}
		records = append(records, repairRecord{id: stringOf(item["id"]), summary: item})
	}
	sort.SliceStable(records, func(i, j int) bool {
		leftIndexed := strings.HasPrefix(records[i].id, "indexed-")
		rightIndexed := strings.HasPrefix(records[j].id, "indexed-")
		if leftIndexed != rightIndexed {
			// reverse sort: non-indexed first
			return !leftIndexed && rightIndexed
		}
		leftTime := repairRecordTime(records[i].summary)
		rightTime := repairRecordTime(records[j].summary)
		return leftTime > rightTime
	})
	seen := map[string]string{}
	var duplicates []string
	duplicateOwners := map[string]string{}
	for _, record := range records {
		summary := record.summary
		progress := mapValue(summary, "progress")
		var folder, source, identifier string
		if progress != nil {
			if output := mapValue(progress, "output"); output != nil {
				folder = normalizePath(output["save_dir"])
			}
			if metadata := mapValue(progress, "metadata"); metadata != nil {
				identifier = strings.ToLower(stringOf(metadata["dvdid"]))
			}
		}
		source = normalizePath(summary["input_directory"])
		files := stringList(summary["_video_paths"])
		if len(files) == 0 {
			if organizer := mapValue(summary, "file_organizer"); organizer != nil {
				files = stringList(organizer["organized_files"])
			}
		}
		if len(files) == 0 {
			files = stringList(summary["input_files"])
		}
		if len(files) == 0 && source != "" && folder != "" {
			parent := source
			if idx := strings.LastIndex(source, "/"); idx >= 0 {
				parent = source[:idx]
			}
			if parent == folder {
				files = []string{source}
			}
		}
		keys := map[string]bool{}
		if folder != "" {
			for _, file := range files {
				if file != "" {
					keys["file\x00"+normalizePath(file)] = true
				}
			}
		}
		if folder != "" && source != "" && identifier != "" {
			keys["source\x00"+folder+"\x00"+source+"\x00"+identifier] = true
		}
		duplicate := false
		owner := ""
		for key := range keys {
			if existing, ok := seen[key]; ok && existing != record.id {
				duplicate = true
				owner = existing
				break
			}
		}
		if duplicate {
			duplicates = append(duplicates, record.id)
			if owner != "" {
				duplicateOwners[record.id] = owner
			}
		}
		for key := range keys {
			if _, ok := seen[key]; !ok {
				seen[key] = record.id
			}
		}
	}
	if len(duplicates) > 0 {
		if _, err := s.deps.Tasks.DeleteCatalogEntries(ctx, duplicates); err != nil {
			return nil, fail(500, err.Error())
		}
		// Re-point backfill tasks whose library_id was the removed duplicate
		// (typically an indexed- record) at the surviving film record so their
		// detail keeps showing the existing poster/stills/metadata.
		if reassigner, ok := s.deps.Tasks.(interface {
			ReassignLibraryID(ctx context.Context, oldID, newID string) (int, error)
		}); ok {
			for oldID, newID := range duplicateOwners {
				_, _ = reassigner.ReassignLibraryID(ctx, oldID, newID)
			}
		}
	}
	return httpsrv.NewOrderedMap().Set("removed", len(duplicates)), nil
}

func repairRecordTime(summary map[string]any) string {
	if value := trimmed(summary["updated_at"]); value != "" {
		return value
	}
	return trimmed(summary["created_at"])
}

var _ = sort.Strings
