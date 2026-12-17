package fnosdb

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"time"

	"javsp-go/internal/contracts/pyjson"
)

// linkPair is one known join-table link for a deleted table (LINKS).
type linkPair struct{ table, column string }

// deletionLinks mirrors database_delete.LINKS.
var deletionLinks = map[string][]linkPair{
	"item":   {{"item_person", "item_guid"}, {"item_tag", "item_guid"}},
	"person": {{"item_person", "person_guid"}},
}

var deleteTriggerRE = regexp.MustCompile(`(?i)\bDELETE\s+ON\b`)

type deletionRelated struct {
	table  string
	column string
	count  int
}

type deletionPlan struct {
	table    string
	key      any
	revision string
	title    any
	path     any
	related  []deletionRelated
	allowed  bool
	blocked  []string
	row      *rowData
}

func (p *deletionPlan) toPayload() any {
	related := make([]any, 0, len(p.related))
	for _, item := range p.related {
		related = append(related, pyjson.NewOrderedMap().
			Set("table", item.table).Set("column", item.column).Set("count", item.count))
	}
	blocked := make([]any, 0, len(p.blocked))
	for _, message := range p.blocked {
		blocked = append(blocked, message)
	}
	return pyjson.NewOrderedMap().
		Set("table", p.table).
		Set("key", p.key).
		Set("revision", p.revision).
		Set("title", p.title).
		Set("path", p.path).
		Set("related", related).
		Set("allowed", p.allowed).
		Set("blocked", blocked)
}

type fkInfo struct {
	table string
	from  string
	to    string
}

// schemaSnapshot mirrors the sqlite_master scan used for the plan signature.
func schemaSnapshot(conn *dbConn) ([][]any, *DatabaseError) {
	rows, dbErr := conn.queryRows("SELECT type,name,tbl_name,sql FROM sqlite_master ORDER BY type,name")
	if dbErr != nil {
		return nil, dbErr
	}
	out := make([][]any, 0, len(rows))
	for _, row := range rows {
		tuple := make([]any, 0, 4)
		for _, column := range []string{"type", "name", "tbl_name", "sql"} {
			value, _ := row.get(column)
			tuple = append(tuple, value)
		}
		out = append(out, tuple)
	}
	return out, nil
}

// deletionPlanFor mirrors database_delete.deletion_plan.
func deletionPlanFor(conn *dbConn, path, table, key string) (*deletionPlan, *DatabaseError) {
	_, row, dbErr := getRow(conn, table, key, false)
	if dbErr != nil {
		return nil, dbErr
	}
	tables, dbErr := tablesFor(conn)
	if dbErr != nil {
		return nil, dbErr
	}
	schemas := map[string][]columnInfo{}
	names := map[string]map[string]bool{}
	for _, name := range tables {
		columns, colErr := columnsFor(conn, name)
		if colErr != nil {
			return nil, colErr
		}
		schemas[name] = columns
		set := map[string]bool{}
		for _, column := range columns {
			set[column.name] = true
		}
		names[name] = set
	}
	related := []deletionRelated{}
	fingerprints := []string{}
	blocked := []string{}
	known := map[linkPair]bool{}
	for _, pair := range deletionLinks[table] {
		known[pair] = true
	}
	for _, pair := range deletionLinks[table] {
		name, column := pair.table, pair.column
		if !containsString(tables, name) {
			continue
		}
		if !names[name][column] {
			blocked = append(blocked, fmt.Sprintf("关联表 %s 缺少 %s，当前版本无法安全清理。", name, column))
			continue
		}
		rows, queryErr := conn.queryRows("SELECT * FROM "+Quote(name)+" WHERE "+Quote(column)+"=?", key)
		if queryErr != nil {
			return nil, queryErr
		}
		related = append(related, deletionRelated{table: name, column: column, count: len(rows)})
		rowRevisions := make([]string, 0, len(rows))
		for _, relatedRow := range rows {
			revision, revErr := revisionFor(path, name, relatedRow)
			if revErr != nil {
				return nil, revErr
			}
			rowRevisions = append(rowRevisions, revision)
		}
		sortStrings(rowRevisions)
		fingerprints = append(fingerprints, rowRevisions...)
	}
	affected := map[string]bool{table: true}
	for _, item := range related {
		if item.count > 0 {
			affected[item.table] = true
		}
	}
	for _, name := range tables {
		type reference struct {
			column string
			value  any
		}
		references := []reference{}
		seen := map[string]bool{}
		addReference := func(column string, value any) {
			if seen[column] {
				return
			}
			seen[column] = true
			references = append(references, reference{column: column, value: value})
		}
		columnNames := make([]string, 0, len(schemas[name]))
		for _, column := range schemas[name] {
			columnNames = append(columnNames, column.name)
		}
		for _, column := range columnNames {
			if strings.HasSuffix(column, "_guid") || column == "parent_id" || column == "item_id" || column == "person_id" {
				addReference(column, key)
			}
		}
		fkRows, fkErr := conn.queryRows("PRAGMA foreign_key_list(" + Quote(name) + ")")
		if fkErr != nil {
			return nil, fkErr
		}
		for _, fkRow := range fkRows {
			tableValue, _ := fkRow.get("table")
			fromValue, _ := fkRow.get("from")
			toValue, _ := fkRow.get("to")
			target := asText(tableValue)
			from := asText(fromValue)
			to := asText(toValue)
			if target == table {
				if to == "" {
					to = "guid"
				}
				if value, ok := row.get(to); ok && value != nil {
					addReference(from, value)
				}
				continue
			}
			if affected[target] {
				// Do not let an automatic cascade from a join table delete unseen records.
				blocked = append(blocked, fmt.Sprintf("%s 引用了关联表 %s，当前版本未适配这项级联关系。", name, target))
			}
		}
		for _, ref := range references {
			if ref.value == nil || known[linkPair{name, ref.column}] {
				continue
			}
			count, countErr := queryCount(conn,
				"SELECT COUNT(*) FROM "+Quote(name)+" WHERE "+Quote(ref.column)+"=?", ref.value)
			if countErr != nil {
				return nil, countErr
			}
			if count > 0 {
				blocked = append(blocked, fmt.Sprintf("%s.%s 有 %d 条引用，请先在飞牛影视中处理该关联。", name, ref.column, count))
			}
		}
	}
	triggers, trigErr := conn.queryRows("SELECT name,tbl_name,sql FROM sqlite_master WHERE type='trigger'")
	if trigErr != nil {
		return nil, trigErr
	}
	for _, trigger := range triggers {
		tableValue, _ := trigger.get("tbl_name")
		nameValue, _ := trigger.get("name")
		sqlValue, _ := trigger.get("sql")
		target := asText(tableValue)
		if affected[target] && deleteTriggerRE.MatchString(asText(sqlValue)) {
			blocked = append(blocked, fmt.Sprintf("表 %s 存在删除触发器 %s，当前版本不执行未知级联。", target, asText(nameValue)))
		}
	}
	schema, schemaErr := schemaSnapshot(conn)
	if schemaErr != nil {
		return nil, schemaErr
	}
	rowRevision, revErr := revisionFor(path, table, row)
	if revErr != nil {
		return nil, revErr
	}
	fingerprintList := make([]any, 0, len(fingerprints))
	for _, value := range fingerprints {
		fingerprintList = append(fingerprintList, value)
	}
	schemaList := make([]any, 0, len(schema))
	for _, tuple := range schema {
		schemaList = append(schemaList, tuple)
	}
	signature := sha256Sum(dumpsASCII([]any{rowRevision, fingerprintList, schemaList}))
	guid, _ := row.get("guid")
	var title any
	if value, ok := row.get("title"); ok {
		title = visible(value, 1000)
	} else if value, ok := row.get("name"); ok {
		title = visible(value, 1000)
	} else {
		title = visible(key, 1000)
	}
	var pathValue any
	if value, ok := row.get("path"); ok {
		pathValue = visible(value, 1000)
	}
	blocked = dedupeSorted(blocked)
	return &deletionPlan{
		table: table, key: guid, revision: signature, title: title, path: pathValue,
		related: related, allowed: len(blocked) == 0, blocked: blocked, row: row,
	}, nil
}

func sha256Sum(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func sortStrings(items []string) {
	for i := 1; i < len(items); i++ {
		for j := i; j > 0 && items[j] < items[j-1]; j-- {
			items[j], items[j-1] = items[j-1], items[j]
		}
	}
}

func dedupeSorted(items []string) []string {
	copied := append([]string{}, items...)
	sortStrings(copied)
	out := []string{}
	for _, item := range copied {
		if len(out) == 0 || out[len(out)-1] != item {
			out = append(out, item)
		}
	}
	return out
}

func queryCount(conn *dbConn, query string, args ...any) (int, *DatabaseError) {
	rows, dbErr := conn.queryRows(query, args...)
	if dbErr != nil {
		return 0, dbErr
	}
	if len(rows) == 0 || len(rows[0].cells) == 0 {
		return 0, nil
	}
	return int(asInt(rows[0].cells[0].value)), nil
}

// DeletePreview mirrors database_delete.preview.
func DeletePreview(path, table, key string) (any, *DatabaseError) {
	conn, dbErr := openDB(path, false)
	if dbErr != nil {
		return nil, dbErr
	}
	defer conn.close()
	if beginErr := conn.begin(false); beginErr != nil {
		return nil, beginErr
	}
	plan, dbErr := deletionPlanFor(conn, path, table, key)
	if dbErr != nil {
		conn.rollback()
		return nil, dbErr
	}
	conn.rollback()
	return plan.toPayload(), nil
}

// DeleteRecord mirrors database_delete.delete: re-plan inside BEGIN IMMEDIATE
// with foreign_keys=ON, verify the revision and blocked list, back up, then
// delete the known join rows and the target row with rowcount assertions.
func DeleteRecord(dataDir, path, table, key, revision string, backup func(string) (string, error)) (any, *DatabaseError) {
	conn, dbErr := openDB(path, true)
	if dbErr != nil {
		return nil, dbErr
	}
	defer conn.close()
	if _, execErr := conn.exec("PRAGMA foreign_keys=ON"); execErr != nil {
		return nil, execErr
	}
	if beginErr := conn.begin(true); beginErr != nil {
		return nil, beginErr
	}
	// Schema scans are bounded independently of the backup operation.
	conn.withDeadline(3 * time.Second)
	plan, dbErr := deletionPlanFor(conn, path, table, key)
	conn.clearDeadline()
	if dbErr != nil {
		conn.rollback()
		return nil, dbErr
	}
	if revision != plan.revision {
		conn.rollback()
		return nil, dbError("记录、关联或数据库结构已变化，请关闭确认窗口并重新预览删除。", 409)
	}
	if !plan.allowed {
		conn.rollback()
		return nil, dbError("无法删除："+strings.Join(plan.blocked, "；"), 409)
	}
	backupPath := ""
	if backup != nil {
		result, err := backup(path)
		if err != nil {
			conn.rollback()
			return nil, dbError("备份失败，未删除任何记录："+err.Error(), 503)
		}
		backupPath = result
	} else {
		result, err := backupDatabase(dataDir, path)
		if err != nil {
			conn.rollback()
			return nil, dbError("备份失败，未删除任何记录："+err.Error(), 503)
		}
		backupPath = result
	}
	before, countErr := queryCount(conn, "SELECT total_changes()")
	if countErr != nil {
		conn.rollback()
		return nil, countErr
	}
	expected := 1
	for _, relation := range plan.related {
		result, execErr := conn.exec("DELETE FROM "+Quote(relation.table)+" WHERE "+Quote(relation.column)+"=?", key)
		if execErr != nil {
			conn.rollback()
			return nil, execErr
		}
		affected, _ := result.RowsAffected()
		if int(affected) != relation.count {
			conn.rollback()
			return nil, dbError("关联数量不一致，删除已回滚。", 409)
		}
		expected += int(affected)
	}
	result, execErr := conn.exec("DELETE FROM "+Quote(table)+` WHERE "guid"=?`, key)
	if execErr != nil {
		conn.rollback()
		return nil, execErr
	}
	affected, _ := result.RowsAffected()
	total, totalErr := queryCount(conn, "SELECT total_changes()")
	if totalErr != nil {
		conn.rollback()
		return nil, totalErr
	}
	if int(affected) != 1 || total-before != expected {
		conn.rollback()
		return nil, dbError("检测到未预览的级联修改，删除已回滚。", 409)
	}
	if commitErr := conn.commit(); commitErr != nil {
		return nil, commitErr
	}
	return pyjson.NewOrderedMap().
		Set("deleted", 1).
		Set("table", table).
		Set("key", key).
		Set("related_deleted", expected-1).
		Set("backup", backupPath), nil
}
