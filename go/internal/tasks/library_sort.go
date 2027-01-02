package tasks

import (
	"context"
	"database/sql"
	"encoding/json"
	"javsp-go/internal/mediatime"
	"sort"
	"strings"
)

func mediaQuery(summary, payload map[string]any) mediatime.Query {
	organizer := MapValue(payload["file_organizer"])
	out := MapValue(MapValue(summary["progress"])["output"])
	return mediatime.Candidates(ToStrings(organizer["organized_files"]), ToStrings(payload["input_files"]), rawString(out, "save_dir"), rawString(summary, "file_name"), rawString(summary, "input_directory"))
}

// Use the same task snapshot for the complete ranking and page materialization.
func overviewAddedAtPage(ctx context.Context, conn *sql.Conn, where string, params []any, limit, offset int, direction string, resolver *mediatime.Resolver) ([]map[string]any, int, int, error) {
	tx, e := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if e != nil {
		return nil, 0, 0, e
	}
	defer tx.Rollback()
	rows, e := tx.QueryContext(ctx, eligibleCTE+`SELECT e.id,e.summary,
 coalesce((SELECT json_extract(t.payload,'$.file_organizer.organized_files') FROM tasks t WHERE t.id=e.id),'[]'),
 coalesce((SELECT json_extract(t.payload,'$.input_files') FROM tasks t WHERE t.id=e.id),'[]') FROM eligible e`+where, params...)
	if e != nil {
		return nil, 0, 0, e
	}
	defer rows.Close()
	var ids []string
	var queries []mediatime.Query
	for rows.Next() {
		var id, summary, organized, inputs string
		if e = rows.Scan(&id, &summary, &organized, &inputs); e != nil {
			return nil, 0, 0, e
		}
		s, e := jsonUnmarshalNumber([]byte(summary))
		if e != nil {
			return nil, 0, 0, e
		}
		var files, src []any
		_ = json.Unmarshal([]byte(organized), &files)
		_ = json.Unmarshal([]byte(inputs), &src)
		ids = append(ids, id)
		queries = append(queries, mediaQuery(s, map[string]any{"file_organizer": map[string]any{"organized_files": files}, "input_files": src}))
	}
	if e = rows.Err(); e != nil {
		return nil, 0, 0, e
	}
	keys := resolver.ResolveQueries(ctx, queries)
	order := make([]int, len(ids))
	for i := range order {
		order[i] = i
	}
	asc := strings.EqualFold(direction, "asc")
	sort.Slice(order, func(i, j int) bool {
		a, b := order[i], order[j]
		return mediatime.Less(keys[a], keys[b], ids[a], ids[b], asc)
	})
	total := len(ids)
	offset = min(offset, ((total-1)/limit)*limit)
	var page []string
	for _, i := range order[offset:min(total, offset+limit)] {
		page = append(page, ids[i])
	}
	items, e := overviewPageItems(ctx, tx, where, params, page)
	return items, total, offset, e
}
func overviewPageItems(ctx context.Context, tx *sql.Tx, where string, params []any, ids []string) ([]map[string]any, error) {
	if len(ids) == 0 {
		return []map[string]any{}, nil
	}
	args := append([]any(nil), params...)
	for _, id := range ids {
		args = append(args, id)
	}
	rows, e := tx.QueryContext(ctx, eligibleCTE+"SELECT id,summary,task_ids FROM eligible"+where+" AND id IN ("+placeholders(len(ids))+")", args...)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	byID := map[string]map[string]any{}
	for rows.Next() {
		var id, summaryText, taskIDsText string
		if e = rows.Scan(&id, &summaryText, &taskIDsText); e != nil {
			return nil, e
		}
		item, e := jsonUnmarshalNumber([]byte(summaryText))
		if e != nil {
			return nil, e
		}
		var taskIDs []any
		_ = json.Unmarshal([]byte(taskIDsText), &taskIDs)
		item["task_ids"] = taskIDs
		byID[id] = item
	}
	if e = rows.Err(); e != nil {
		return nil, e
	}
	items := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		if item, ok := byID[id]; ok {
			items = append(items, item)
		}
	}
	return items, nil
}
