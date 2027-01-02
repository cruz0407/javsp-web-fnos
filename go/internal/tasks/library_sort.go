package tasks

import (
	"context"
	"database/sql"
	"encoding/json"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"javsp-go/internal/mediatime"
)

// overviewSortEntry is one overview film candidate for the added_at sort. The
// effective media time prefers the recorded repair original time or local file
// creation (birth) time, then summary.added_at, then created_at; films with
// none of those sort to the tail.
type overviewSortEntry struct {
	id               string
	filmIDs          []string
	addedAt          string
	summaryCreatedAt string
	createdAtColumn  string
	mediaPaths       []string
	timeNS           int64
	hasTime          bool
}

func overviewAddedAtEntries(ctx context.Context, conn *sql.Conn, where string, params []any) ([]overviewSortEntry, error) {
	query := eligibleCTE + `SELECT e.id,
		coalesce(e.created_at,''),
		coalesce(json_extract(e.summary,'$.created_at'),''),
		coalesce(json_extract(e.summary,'$.added_at'),''),
		coalesce(json_extract(e.summary,'$.input_directory'),''),
		coalesce(json_extract(e.summary,'$.file_name'),''),
		coalesce(json_extract(e.summary,'$.progress.output.save_dir'),''),
		coalesce((SELECT json_extract(t.payload,'$.file_organizer.organized_files') FROM tasks t WHERE t.id=e.id),'[]'),
		coalesce((SELECT json_extract(t.payload,'$.input_files') FROM tasks t WHERE t.id=e.id),'[]'),
		coalesce(e.task_ids,'[]')
		FROM eligible e` + where
	rows, err := conn.QueryContext(ctx, query, params...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	entries := make([]overviewSortEntry, 0)
	for rows.Next() {
		var id, createdAtColumn, summaryCreatedAt, addedAt, inputDirectory, fileName, saveDir, organizedJSON, inputsJSON, taskIDsJSON string
		if err := rows.Scan(&id, &createdAtColumn, &summaryCreatedAt, &addedAt,
			&inputDirectory, &fileName, &saveDir, &organizedJSON, &inputsJSON, &taskIDsJSON); err != nil {
			return nil, err
		}
		ids := append([]string{id}, parseStringListJSON(taskIDsJSON)...)
		entries = append(entries, overviewSortEntry{
			id:               id,
			filmIDs:          UniqueStrings(ids),
			addedAt:          addedAt,
			summaryCreatedAt: summaryCreatedAt,
			createdAtColumn:  createdAtColumn,
			mediaPaths:       overviewCandidatePaths(inputDirectory, saveDir, fileName, organizedJSON, inputsJSON),
		})
	}
	return entries, rows.Err()
}

func overviewCandidatePaths(inputDirectory, saveDir, fileName, organizedJSON, inputsJSON string) []string {
	out := make([]string, 0, 4)
	add := func(value string) {
		value = strings.TrimSpace(value)
		if value == "" {
			return
		}
		if !VideoExtensions[strings.ToLower(path.Ext(value))] {
			return
		}
		out = append(out, value)
	}
	for _, value := range parseStringListJSON(organizedJSON) {
		add(value)
	}
	for _, value := range parseStringListJSON(inputsJSON) {
		add(value)
	}
	add(inputDirectory)
	if saveDir != "" && fileName != "" {
		add(filepath.Join(saveDir, fileName))
	}
	if inputDirectory != "" && fileName != "" && !VideoExtensions[strings.ToLower(path.Ext(inputDirectory))] {
		add(filepath.Join(inputDirectory, fileName))
	}
	return UniqueStrings(out)
}

func parseStringListJSON(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" {
		return nil
	}
	var list []any
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		if text, ok := item.(string); ok {
			out = append(out, text)
		}
	}
	return out
}

func resolveOverviewSortEntries(ctx context.Context, resolver *mediatime.Resolver, entries []overviewSortEntry) {
	if len(entries) == 0 {
		return
	}
	queries := make([]mediatime.Query, len(entries))
	for i := range entries {
		queries[i] = mediatime.Query{
			IDs:         entries[i].filmIDs,
			Paths:       entries[i].mediaPaths,
			FirstSeenNS: earliestTimestampNano(entries[i].addedAt, entries[i].summaryCreatedAt, entries[i].createdAtColumn),
		}
	}
	resolved := resolver.ResolveQueries(ctx, queries)
	for i := range entries {
		if resolved[i].OK {
			entries[i].timeNS = resolved[i].NS
			entries[i].hasTime = true
			continue
		}
		if ns, ok := timestampToUnixNano(entries[i].addedAt); ok {
			entries[i].timeNS = ns
			entries[i].hasTime = true
			continue
		}
		createdAt := strings.TrimSpace(entries[i].summaryCreatedAt)
		if createdAt == "" {
			createdAt = strings.TrimSpace(entries[i].createdAtColumn)
		}
		if ns, ok := timestampToUnixNano(createdAt); ok {
			entries[i].timeNS = ns
			entries[i].hasTime = true
		}
	}
}

func earliestTimestampNano(values ...string) int64 {
	best := int64(0)
	for _, value := range values {
		if ns, ok := timestampToUnixNano(value); ok && (best == 0 || ns < best) {
			best = ns
		}
	}
	return best
}

func timestampToUnixNano(value string) (int64, bool) {
	seconds, ok := ParseTimestamp(value)
	if !ok {
		return 0, false
	}
	return int64(seconds * 1e9), true
}

func sortOverviewSortEntries(entries []overviewSortEntry, ascending bool) {
	sort.SliceStable(entries, func(i, j int) bool {
		left, right := entries[i], entries[j]
		if left.hasTime != right.hasTime {
			return left.hasTime
		}
		if left.hasTime && left.timeNS != right.timeNS {
			if ascending {
				return left.timeNS < right.timeNS
			}
			return left.timeNS > right.timeNS
		}
		return left.id < right.id
	})
}

func overviewAddedAtPage(ctx context.Context, conn *sql.Conn, where string, params []any, limit, offset int, direction string, resolver *mediatime.Resolver) ([]map[string]any, int, int, error) {
	entries, err := overviewAddedAtEntries(ctx, conn, where, params)
	if err != nil {
		return nil, 0, 0, err
	}
	total := len(entries)
	if total > 0 {
		maxOffset := ((total - 1) / limit) * limit
		if offset > maxOffset {
			offset = maxOffset
		}
	} else {
		offset = 0
	}
	resolveOverviewSortEntries(ctx, resolver, entries)
	sortOverviewSortEntries(entries, strings.EqualFold(direction, "asc"))
	pageIDs := make([]string, 0, limit)
	if total > 0 && offset < len(entries) {
		end := offset + limit
		if end > len(entries) {
			end = len(entries)
		}
		for _, entry := range entries[offset:end] {
			pageIDs = append(pageIDs, entry.id)
		}
	}
	items, err := overviewPageItems(ctx, conn, where, params, pageIDs)
	if err != nil {
		return nil, 0, 0, err
	}
	return items, total, offset, nil
}

func overviewPageItems(ctx context.Context, conn *sql.Conn, where string, params []any, ids []string) ([]map[string]any, error) {
	if len(ids) == 0 {
		return []map[string]any{}, nil
	}
	args := make([]any, 0, len(params)+len(ids))
	args = append(args, params...)
	for _, id := range ids {
		args = append(args, id)
	}
	query := eligibleCTE + "SELECT id,summary,task_ids FROM eligible" + where + " AND id IN (" + placeholders(len(ids)) + ")"
	rows, err := conn.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byID := make(map[string]map[string]any, len(ids))
	for rows.Next() {
		var id, summaryText, taskIDsText string
		if err := rows.Scan(&id, &summaryText, &taskIDsText); err != nil {
			return nil, err
		}
		item, err := jsonUnmarshalNumber([]byte(summaryText))
		if err != nil {
			return nil, err
		}
		var taskIDs []any
		_ = json.Unmarshal([]byte(taskIDsText), &taskIDs)
		item["task_ids"] = taskIDs
		byID[id] = item
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	items := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		if item, ok := byID[id]; ok {
			items = append(items, item)
		}
	}
	return items, nil
}
