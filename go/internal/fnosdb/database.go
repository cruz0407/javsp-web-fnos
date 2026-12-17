// Package fnosdb ports the "飞牛同步" database editor and poster force-refresh
// surface that stayed 501 stubs after A3/A5 (item 189 phase B4c):
//
//   - javsp_web/fnos_bridge/database.py (bounded schema browsing + optimistic
//     metadata edits on the configured fnOS trimmedia database)
//   - javsp_web/fnos_bridge/database_delete.py (reviewed, backed-up removal of
//     one media/person row plus its known join rows)
//   - javsp_web/fnos_bridge/refresh.py inspect() (poster/status) plus the film
//     resolution that feeds A3's exported fnos.RefreshPoster (poster/refresh)
//
// The package only imports the exported A1/A2/A3 surfaces (httpsrv response
// helpers, tasks store, fnos TrimDB / pin registry / RefreshPoster) and never
// edits them. The coordinator mounts it with RegisterRoutes(mux, deps); the
// frozen-route auth level is applied through Deps.Guard (wire.App.guard).
package fnosdb

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"javsp-go/internal/contracts/pyjson"
)

// DatabaseError mirrors database.DatabaseError: a user-readable failure whose
// status becomes the HTTP status code.
type DatabaseError struct {
	Message string
	Status  int
}

func (e *DatabaseError) Error() string { return e.Message }

func dbError(message string, status int) *DatabaseError {
	return &DatabaseError{Message: message, Status: status}
}

// editableFields mirrors database.EDITABLE.
var editableFields = map[string]map[string]bool{
	"item": {"title": true, "original_title": true, "sort_title": true, "overview": true,
		"runtime": true, "release_date": true, "adult": true, "content_ratings": true},
	"person": {"name": true, "original_name": true, "biography": true, "birthday": true,
		"deathday": true, "place_of_birth": true, "gender": true},
}

// tableLabels mirrors database.LABELS.
var tableLabels = map[string]string{
	"item": "影片", "person": "演员", "item_person": "影片与演员关联", "item_tag": "影片标签",
}

type numberRange struct{ low, high int64 }

// numberRanges mirrors database.NUMBERS.
var numberRanges = map[string]numberRange{
	"runtime": {0, 100000}, "adult": {0, 1}, "gender": {0, 3},
}

// Quote renders one SQLite identifier (database.quote).
func Quote(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// cell is one column value of a row with its column name.
type cell struct {
	name  string
	value any
}

// rowData is an ordered column/value snapshot of one SQLite row
// (sqlite3.Row.keys() order is the SELECT column order).
type rowData struct {
	cells []cell
}

func (r *rowData) keys() []string {
	out := make([]string, 0, len(r.cells))
	for _, c := range r.cells {
		out = append(out, c.name)
	}
	return out
}

func (r *rowData) has(name string) bool {
	for _, c := range r.cells {
		if c.name == name {
			return true
		}
	}
	return false
}

func (r *rowData) get(name string) (any, bool) {
	for _, c := range r.cells {
		if c.name == name {
			return c.value, true
		}
	}
	return nil, false
}

// dbConn owns one short-lived SQLite connection, opened read-only or rw.
type dbConn struct {
	db     *sql.DB
	conn   *sql.Conn
	ctx    context.Context
	cancel context.CancelFunc
	write  bool
}

// withDeadline bounds the next statements (database_delete's 3s schema scan).
func (c *dbConn) withDeadline(d time.Duration) {
	if c.cancel != nil {
		c.cancel()
	}
	c.ctx, c.cancel = context.WithTimeout(context.Background(), d)
}

// clearDeadline drops the extra deadline (the backup keeps its own budget).
func (c *dbConn) clearDeadline() {
	if c.cancel != nil {
		c.cancel()
		c.cancel = nil
	}
	c.ctx = context.Background()
}

// openDB mirrors database.connect. A missing file is never created (mode=ro /
// mode=rw), the read path is bounded by a 3s deadline and query_only=ON.
func openDB(path string, write bool) (*dbConn, *DatabaseError) {
	return openDBWith(path, write, !write)
}

// openDBWith opens one short-lived connection; queryOnly carries
// PRAGMA query_only=ON (off for the backup reader, whose VACUUM INTO would
// otherwise be rejected as a write on a read-only session).
func openDBWith(path string, write bool, queryOnly bool) (*dbConn, *DatabaseError) {
	resolved, err := resolvePath(path)
	if err != nil {
		return nil, dbError("数据库文件无法访问："+err.Error(), 503)
	}
	info, statErr := os.Stat(resolved)
	if statErr != nil || info.IsDir() {
		return nil, dbError("影视数据库不存在，请先检查同步设置和容器挂载。", 400)
	}
	mode := "ro"
	if write {
		mode = "rw"
	}
	dsn := "file:" + (&url.URL{Path: filepath.ToSlash(resolved)}).EscapedPath() + "?mode=" + mode
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, dbError("数据库读取或写入失败（可能正在占用或查询超时），请刷新重试："+err.Error(), 503)
	}
	db.SetMaxOpenConns(1)
	ctx := context.Background()
	var cancel context.CancelFunc
	if !write {
		ctx, cancel = context.WithTimeout(ctx, 3*time.Second)
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		_ = db.Close()
		if cancel != nil {
			cancel()
		}
		return nil, dbError("数据库读取或写入失败（可能正在占用或查询超时），请刷新重试："+err.Error(), 503)
	}
	c := &dbConn{db: db, conn: conn, ctx: ctx, cancel: cancel, write: write}
	if _, err := conn.ExecContext(ctx, "PRAGMA trusted_schema=OFF"); err != nil {
		_ = c.close()
		if cancel != nil {
			cancel()
		}
		return nil, dbError("数据库读取或写入失败（可能正在占用或查询超时），请刷新重试："+err.Error(), 503)
	}
	if queryOnly {
		if _, err := conn.ExecContext(ctx, "PRAGMA query_only=ON"); err != nil {
			_ = c.close()
			if cancel != nil {
				cancel()
			}
			return nil, dbError("数据库读取或写入失败（可能正在占用或查询超时），请刷新重试："+err.Error(), 503)
		}
	}
	// sqlite3.connect(timeout=3) sets a 3000ms busy timeout.
	_, _ = conn.ExecContext(context.Background(), "PRAGMA busy_timeout=3000")
	return c, nil
}

func (c *dbConn) close() error {
	if c.cancel != nil {
		c.cancel()
		c.cancel = nil
	}
	if c.conn != nil {
		_ = c.conn.Close()
		c.conn = nil
	}
	if c.db != nil {
		err := c.db.Close()
		c.db = nil
		return err
	}
	return nil
}

// fail maps a driver error onto DatabaseError the way database.connect wraps
// sqlite3.Error and OSError.
func (c *dbConn) fail(err error) *DatabaseError {
	var dbErr *DatabaseError
	if errors.As(err, &dbErr) {
		return dbErr
	}
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		return dbError("数据库文件无法访问："+err.Error(), 503)
	}
	return dbError("数据库读取或写入失败（可能正在占用或查询超时），请刷新重试："+err.Error(), 503)
}

func (c *dbConn) queryRows(query string, args ...any) ([]*rowData, *DatabaseError) {
	rows, err := c.conn.QueryContext(c.ctx, query, args...)
	if err != nil {
		return nil, c.fail(err)
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return nil, c.fail(err)
	}
	out := []*rowData{}
	for rows.Next() {
		values := make([]any, len(columns))
		pointers := make([]any, len(columns))
		for i := range values {
			pointers[i] = &values[i]
		}
		if err := rows.Scan(pointers...); err != nil {
			return nil, c.fail(err)
		}
		row := &rowData{cells: make([]cell, len(columns))}
		for i, name := range columns {
			row.cells[i] = cell{name: name, value: normalizeDriverValue(values[i])}
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, c.fail(err)
	}
	return out, nil
}

// normalizeDriverValue maps the driver's driver.Value types onto the Python
// sqlite3 types (int/float/str/bytes/None). modernc may hand back []uint8 for
// BLOBs or text-less columns; keep []byte for BLOB and string for TEXT.
func normalizeDriverValue(value any) any {
	switch v := value.(type) {
	case nil:
		return nil
	case int64, float64, string, []byte, bool:
		return v
	case time.Time:
		return v.Format("2006-01-02 15:04:05")
	default:
		return fmt.Sprint(value)
	}
}

func (c *dbConn) exec(query string, args ...any) (sql.Result, *DatabaseError) {
	result, err := c.conn.ExecContext(c.ctx, query, args...)
	if err != nil {
		return nil, c.fail(err)
	}
	return result, nil
}

// begin mirrors conn.execute('BEGIN') / 'BEGIN IMMEDIATE'.
func (c *dbConn) begin(immediate bool) *DatabaseError {
	statement := "BEGIN"
	if immediate {
		statement = "BEGIN IMMEDIATE"
	}
	if _, dbErr := c.exec(statement); dbErr != nil {
		return dbErr
	}
	return nil
}

func (c *dbConn) commit() *DatabaseError {
	if _, dbErr := c.exec("COMMIT"); dbErr != nil {
		return dbErr
	}
	return nil
}

func (c *dbConn) rollback() {
	_, _ = c.conn.ExecContext(context.Background(), "ROLLBACK")
}

// tablesFor mirrors database.tables_for.
func tablesFor(conn *dbConn) ([]string, *DatabaseError) {
	rows, dbErr := conn.queryRows(
		"SELECT name FROM sqlite_master WHERE type='table' AND substr(name,1,7) != 'sqlite_' ORDER BY name")
	if dbErr != nil {
		return nil, dbErr
	}
	names := make([]string, 0, len(rows))
	for _, row := range rows {
		name, _ := row.get("name")
		names = append(names, asText(name))
	}
	return names, nil
}

func containsString(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}

type columnInfo struct {
	name     string
	kind     string
	nullable bool
	editable bool
}

// columnsFor mirrors database.columns_for (PRAGMA table_xinfo, hidden != 1).
func columnsFor(conn *dbConn, table string) ([]columnInfo, *DatabaseError) {
	tables, dbErr := tablesFor(conn)
	if dbErr != nil {
		return nil, dbErr
	}
	if !containsString(tables, table) {
		return nil, dbError("数据表不存在或不可访问。", 400)
	}
	rows, dbErr := conn.queryRows("PRAGMA table_xinfo(" + Quote(table) + ")")
	if dbErr != nil {
		return nil, dbErr
	}
	names := map[string]bool{}
	for _, row := range rows {
		name, _ := row.get("name")
		names[asText(name)] = true
	}
	fields := editableFields[table]
	columns := make([]columnInfo, 0, len(rows))
	for _, row := range rows {
		hidden, _ := row.get("hidden")
		if asInt(hidden) == 1 {
			continue
		}
		nameValue, _ := row.get("name")
		typeValue, _ := row.get("type")
		notNull, _ := row.get("notnull")
		pk, _ := row.get("pk")
		name := asText(nameValue)
		editable := fields != nil && names["guid"] && fields[name] && asInt(pk) == 0 && asInt(hidden) != 1
		columns = append(columns, columnInfo{
			name:     name,
			kind:     asText(typeValue),
			nullable: asInt(notNull) == 0,
			editable: editable,
		})
	}
	return columns, nil
}

// ListTables mirrors database.list_tables.
func ListTables(dataDir, path string) (any, *DatabaseError) {
	conn, dbErr := openDB(path, false)
	if dbErr != nil {
		return nil, dbErr
	}
	defer conn.close()
	tables, dbErr := tablesFor(conn)
	if dbErr != nil {
		return nil, dbErr
	}
	items := make([]any, 0, len(tables))
	for _, name := range tables {
		columns, colErr := columnsFor(conn, name)
		if colErr != nil {
			return nil, colErr
		}
		editable := false
		for _, column := range columns {
			if column.editable {
				editable = true
				break
			}
		}
		label, ok := tableLabels[name]
		if !ok {
			label = name
		}
		items = append(items, pyjson.NewOrderedMap().
			Set("name", name).Set("label", label).Set("editable", editable))
	}
	return pyjson.NewOrderedMap().
		Set("database", filepath.Base(path)).
		Set("tables", items).
		Set("backup_directory", filepath.Join(dataDir, "fnos_database_backups")), nil
}

// visible mirrors database.visible: BLOB placeholders, truncated long text and
// non-finite float spellings.
func visible(value any, limit int) any {
	switch v := value.(type) {
	case []byte:
		return fmt.Sprintf("[BLOB · %d 字节]", len(v))
	case string:
		runes := []rune(v)
		if len(runes) > limit {
			return string(runes[:limit]) + "…"
		}
		return v
	case float64:
		if v != v {
			return "nan"
		}
		if v > 1.7976931348623157e308 {
			return "inf"
		}
		if v < -1.7976931348623157e308 {
			return "-inf"
		}
		return v
	default:
		return value
	}
}

// typeName mirrors Python's type(value).__name__ for sqlite3 values.
func typeName(value any) string {
	switch value.(type) {
	case nil:
		return "NoneType"
	case int64, int:
		return "int"
	case float64:
		return "float"
	case string:
		return "str"
	case []byte:
		return "bytes"
	case bool:
		return "bool"
	default:
		return fmt.Sprintf("%T", value)
	}
}

// revisionFor mirrors database.revision_for: sha256 over
// json.dumps([path, st_dev, st_ino, table, values], ensure_ascii=True, sort_keys=True).
func revisionFor(path, table string, row *rowData) (string, *DatabaseError) {
	resolved, err := resolvePath(path)
	if err != nil {
		return "", dbError("数据库文件无法访问："+err.Error(), 503)
	}
	info, statErr := os.Stat(resolved)
	if statErr != nil {
		return "", dbError("数据库文件无法访问："+statErr.Error(), 503)
	}
	dev, ino := statIdentity(resolved, info)
	values := make([]any, 0, len(row.cells))
	for _, c := range row.cells {
		var value any
		switch v := c.value.(type) {
		case []byte:
			value = hex.EncodeToString(v)
		default:
			value = v
		}
		values = append(values, []any{c.name, value, typeName(c.value)})
	}
	raw := dumpsASCII([]any{resolved, dev, ino, table, values})
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:]), nil
}

// browseResult is one paged row rendered for the editor.
type browseRow struct {
	values pyjson.OrderedMap
	key    any
}

// browse mirrors database.browse: bounded substring search across non-BLOB
// columns, stable ordering and optimistic-edit metadata.
func browse(path, table, q string, limit, offset int, sort, direction string) (any, *DatabaseError) {
	conn, dbErr := openDB(path, false)
	if dbErr != nil {
		return nil, dbErr
	}
	defer conn.close()
	columns, dbErr := columnsFor(conn, table)
	if dbErr != nil {
		return nil, dbErr
	}
	names := make([]string, 0, len(columns))
	for _, column := range columns {
		names = append(names, column.name)
	}
	if (sort != "" && !containsString(names, sort)) || (direction != "asc" && direction != "desc") {
		return nil, dbError("无效的排序字段或方向。", 400)
	}
	params := []any{}
	where := ""
	if q != "" {
		searchable := []string{}
		for _, column := range columns {
			if !strings.Contains(strings.ToUpper(column.kind), "BLOB") {
				searchable = append(searchable, column.name)
			}
		}
		preferred := []string{}
		for _, name := range []string{"title", "name", "path", "guid"} {
			if containsString(searchable, name) {
				preferred = append(preferred, name)
			}
		}
		rest := []string{}
		for _, name := range searchable {
			if !containsString(preferred, name) {
				rest = append(rest, name)
			}
		}
		searchable = append(preferred, rest...)
		if len(searchable) > 24 {
			searchable = searchable[:24]
		}
		if len(searchable) > 0 {
			clauses := make([]string, 0, len(searchable))
			for _, name := range searchable {
				clauses = append(clauses, fmt.Sprintf("instr(lower(CAST(%s AS TEXT)),lower(?))>0", Quote(name)))
				params = append(params, q)
			}
			where = " WHERE (" + strings.Join(clauses, " OR ") + ")"
		} else {
			where = " WHERE 0"
		}
	}
	if beginErr := conn.begin(false); beginErr != nil {
		return nil, beginErr
	}
	countRows, dbErr := conn.queryRows("SELECT COUNT(*) FROM "+Quote(table)+where, params...)
	if dbErr != nil {
		conn.rollback()
		return nil, dbErr
	}
	total := int64(0)
	if len(countRows) > 0 && len(countRows[0].cells) > 0 {
		total = asInt(countRows[0].cells[0].value)
	}
	// A stable column order supports paging, even on tables without a primary key.
	order := []string{}
	addOrder := func(name string) {
		if name != "" && !containsString(order, name) {
			order = append(order, name)
		}
	}
	if sort != "" {
		addOrder(sort)
	}
	picked := []string{}
	for _, name := range []string{"guid", "item_guid", "person_guid"} {
		if containsString(names, name) {
			picked = append(picked, name)
		}
	}
	if len(picked) == 0 {
		picked = names
	}
	for _, name := range picked {
		addOrder(name)
	}
	ordering := ""
	if len(order) > 0 {
		parts := make([]string, 0, len(order))
		for _, name := range order {
			suffix := " ASC"
			if direction == "desc" {
				suffix = " DESC"
			}
			parts = append(parts, Quote(name)+suffix)
		}
		ordering = " ORDER BY " + strings.Join(parts, ",")
	}
	query := "SELECT * FROM " + Quote(table) + where + ordering + " LIMIT ? OFFSET ?"
	args := append(append([]any{}, params...), limit, offset)
	rows, dbErr := conn.queryRows(query, args...)
	if dbErr != nil {
		conn.rollback()
		return nil, dbErr
	}
	if commitErr := conn.commit(); commitErr != nil {
		return nil, commitErr
	}
	editable := false
	for _, column := range columns {
		if column.editable {
			editable = true
			break
		}
	}
	deletable := editableFields[table] != nil && containsString(names, "guid")
	rendered := make([]any, 0, len(rows))
	for _, row := range rows {
		values := pyjson.NewOrderedMap()
		for _, c := range row.cells {
			values.Set(c.name, visible(c.value, 1000))
		}
		var key any
		if editable || deletable {
			if guid, ok := row.get("guid"); ok && guid != nil {
				key = guid
			}
		}
		rendered = append(rendered, pyjson.NewOrderedMap().Set("values", values).Set("key", key))
	}
	columnList := make([]any, 0, len(columns))
	for _, column := range columns {
		columnList = append(columnList, pyjson.NewOrderedMap().
			Set("name", column.name).Set("type", column.kind).
			Set("nullable", column.nullable).Set("editable", column.editable))
	}
	readonlyReason := ""
	if !editable {
		readonlyReason = "此表只读；仅影片与演员的资料字段支持编辑。"
	}
	return pyjson.NewOrderedMap().
		Set("table", table).
		Set("columns", columnList).
		Set("rows", rendered).
		Set("total", total).
		Set("offset", offset).
		Set("limit", limit).
		Set("editable", editable).
		Set("deletable", deletable).
		Set("readonly_reason", readonlyReason), nil
}

// getRow mirrors database.get_row.
func getRow(conn *dbConn, table, key string, requireEditable bool) ([]columnInfo, *rowData, *DatabaseError) {
	if editableFields[table] == nil {
		return nil, nil, dbError("此表只读。", 400)
	}
	columns, dbErr := columnsFor(conn, table)
	if dbErr != nil {
		return nil, nil, dbErr
	}
	hasGUID := false
	editable := false
	for _, column := range columns {
		if column.name == "guid" {
			hasGUID = true
		}
		if column.editable {
			editable = true
		}
	}
	if !hasGUID {
		return nil, nil, dbError("此表没有可定位的 guid，禁止操作。", 400)
	}
	if requireEditable && !editable {
		return nil, nil, dbError("此表没有可编辑的资料字段。", 400)
	}
	rows, dbErr := conn.queryRows("SELECT * FROM "+Quote(table)+` WHERE "guid" = ? LIMIT 2`, key)
	if dbErr != nil {
		return nil, nil, dbErr
	}
	if len(rows) == 0 {
		return nil, nil, dbError("记录已不存在，请刷新表格。", 404)
	}
	if len(rows) != 1 {
		return nil, nil, dbError("记录标识不唯一，已禁止编辑。", 409)
	}
	return columns, rows[0], nil
}

// recordPayload mirrors database.record_payload.
func recordPayload(path, table string, columns []columnInfo, row *rowData) (any, *DatabaseError) {
	rendered := make([]columnInfo, 0, len(columns))
	editable := map[string]bool{}
	for _, column := range columns {
		value, _ := row.get(column.name)
		valueEditable := column.editable
		if valueEditable {
			if _, isBlob := value.([]byte); isBlob {
				valueEditable = false
			}
			if text, isText := value.(string); isText && len([]rune(text)) > 100000 {
				valueEditable = false
			}
		}
		updated := column
		updated.editable = valueEditable
		if valueEditable {
			editable[column.name] = true
		}
		rendered = append(rendered, updated)
	}
	revision, dbErr := revisionFor(path, table, row)
	if dbErr != nil {
		return nil, dbErr
	}
	values := pyjson.NewOrderedMap()
	for _, c := range row.cells {
		limit := 1000
		if editable[c.name] {
			limit = 100000
		}
		values.Set(c.name, visible(c.value, limit))
	}
	columnList := make([]any, 0, len(rendered))
	for _, column := range rendered {
		columnList = append(columnList, pyjson.NewOrderedMap().
			Set("name", column.name).Set("type", column.kind).
			Set("nullable", column.nullable).Set("editable", column.editable))
	}
	guid, _ := row.get("guid")
	return pyjson.NewOrderedMap().
		Set("table", table).
		Set("key", guid).
		Set("columns", columnList).
		Set("revision", revision).
		Set("values", values), nil
}

// Record mirrors database.record (GET /api/fnos-bridge/database/record).
func Record(path, table, key string) (any, *DatabaseError) {
	conn, dbErr := openDB(path, false)
	if dbErr != nil {
		return nil, dbErr
	}
	defer conn.close()
	columns, row, dbErr := getRow(conn, table, key, true)
	if dbErr != nil {
		return nil, dbErr
	}
	return recordPayload(path, table, columns, row)
}

// validatedChanges mirrors database.validated_changes. The change values keep
// the JSON literal shape (int vs float vs string vs null) so the Python
// `type(value) is not int` check stays exact.
func validatedChanges(columns []columnInfo, changes *pyjson.OrderedMap) (*pyjson.OrderedMap, *DatabaseError) {
	if changes == nil || changes.Len() == 0 || changes.Len() > 16 {
		return nil, dbError("请提交 1–16 个修改字段。", 400)
	}
	fields := map[string]columnInfo{}
	for _, column := range columns {
		if column.editable {
			fields[column.name] = column
		}
	}
	for _, key := range changes.Keys() {
		value, _ := changes.Get(key)
		field, ok := fields[key]
		if !ok {
			return nil, dbError("字段不允许修改："+key, 400)
		}
		if value == nil {
			if !field.nullable {
				return nil, dbError(key+" 不允许设置为 NULL。", 400)
			}
			continue
		}
		if bounds, numeric := numberRanges[key]; numeric {
			number, isInt := strictInt(value)
			if !isInt || number < bounds.low || number > bounds.high {
				return nil, dbError(fmt.Sprintf("%s 必须为 %d–%d 的整数。", key, bounds.low, bounds.high), 400)
			}
			continue
		}
		text, isText := value.(string)
		if !isText || len([]rune(text)) > 100000 {
			return nil, dbError(key+" 必须是长度不超过 100000 的文本。", 400)
		}
	}
	return changes, nil
}

// backupDatabase mirrors database.backup_database: a consistent, WAL-aware
// snapshot via VACUUM INTO into data/fnos_database_backups/trimmedia-*.bak.
// The editing connection may already hold BEGIN IMMEDIATE; VACUUM INTO runs on
// a separate read connection, like Python's sqlite3 backup() reader.
func backupDatabase(dataDir, path string) (string, error) {
	folder := filepath.Join(dataDir, "fnos_database_backups")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		return "", err
	}
	target := filepath.Join(folder, fmt.Sprintf("trimmedia-%s-%s.bak",
		time.Now().Format("20060102-150405"), randomHex(6)))
	cleanup := func() {
		_ = os.Remove(target)
	}
	source, dbErr := openDBWith(path, false, false)
	if dbErr != nil {
		return "", errors.New(dbErr.Message)
	}
	defer source.close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// The bounded read connection carries a 3s query deadline; the backup has
	// its own 30s budget like database.backup_database.
	source.ctx = ctx
	if _, err := source.conn.ExecContext(ctx, "VACUUM INTO ?", target); err != nil {
		source.ctx = context.Background()
		cleanup()
		return "", err
	}
	source.ctx = context.Background()
	return target, nil
}

// EditResult is database.update's return value plus the backup path.
type EditResult struct {
	Record  any
	Backup  any // string or nil
	Changed []string
}

// Update mirrors database.update: optimistic revision check, validation,
// mandatory pre-write backup, then a single UPDATE inside BEGIN IMMEDIATE.
func Update(dataDir, path, table, key, revision string, changes *pyjson.OrderedMap, backup func(string) (string, error)) (any, *DatabaseError) {
	conn, dbErr := openDB(path, true)
	if dbErr != nil {
		return nil, dbErr
	}
	defer conn.close()
	if beginErr := conn.begin(true); beginErr != nil {
		return nil, beginErr
	}
	columns, row, dbErr := getRow(conn, table, key, true)
	if dbErr != nil {
		conn.rollback()
		return nil, dbErr
	}
	current, dbErr := revisionFor(path, table, row)
	if dbErr != nil {
		conn.rollback()
		return nil, dbErr
	}
	if revision != current {
		conn.rollback()
		return nil, dbError("记录或数据库已发生变化。请重新读取后再修改，当前草稿未写入。", 409)
	}
	validated, dbErr := validatedChanges(columns, changes)
	if dbErr != nil {
		conn.rollback()
		return nil, dbErr
	}
	actual := pyjson.NewOrderedMap()
	changed := []string{}
	for _, name := range validated.Keys() {
		value, _ := validated.Get(name)
		existing, _ := row.get(name)
		if !sameChange(existing, value) {
			actual.Set(name, value)
			changed = append(changed, name)
		}
	}
	if actual.Len() == 0 {
		payload, payloadErr := recordPayload(path, table, columns, row)
		if payloadErr != nil {
			conn.rollback()
			return nil, payloadErr
		}
		conn.rollback() // read-only transaction, nothing was written
		return pyjson.NewOrderedMap().
			Set("record", payload).Set("backup", nil).Set("changed", []any{}), nil
	}
	backupPath := ""
	if backup != nil {
		result, err := backup(path)
		if err != nil {
			conn.rollback()
			return nil, dbError("备份失败，已停止保存："+err.Error(), 503)
		}
		backupPath = result
	} else {
		result, err := backupDatabase(dataDir, path)
		if err != nil {
			conn.rollback()
			return nil, dbError("备份失败，已停止保存："+err.Error(), 503)
		}
		backupPath = result
	}
	values := pyjson.NewOrderedMap()
	assignments := []string{}
	args := []any{}
	for _, name := range actual.Keys() {
		value, _ := actual.Get(name)
		values.Set(name, value)
	}
	if row.has("update_time") {
		values.Set("update_time", time.Now().UnixMilli())
	}
	for _, name := range values.Keys() {
		value, _ := values.Get(name)
		assignments = append(assignments, Quote(name)+"=?")
		args = append(args, value)
	}
	args = append(args, key)
	if _, execErr := conn.exec("UPDATE "+Quote(table)+" SET "+strings.Join(assignments, ",")+` WHERE "guid"=?`, args...); execErr != nil {
		conn.rollback()
		return nil, execErr
	}
	columns, updated, dbErr := getRow(conn, table, key, true)
	if dbErr != nil {
		conn.rollback()
		return nil, dbErr
	}
	payload, dbErr := recordPayload(path, table, columns, updated)
	if dbErr != nil {
		conn.rollback()
		return nil, dbErr
	}
	if commitErr := conn.commit(); commitErr != nil {
		return nil, commitErr
	}
	changedList := make([]any, 0, len(changed))
	for _, name := range changed {
		changedList = append(changedList, name)
	}
	return pyjson.NewOrderedMap().
		Set("record", payload).Set("backup", backupPath).Set("changed", changedList), nil
}

// sameChange mirrors Python's `value != row[key]`: numeric equality across
// int/float spellings, byte-exact text comparison, None equals NULL.
func sameChange(existing, desired any) bool {
	if existing == nil || desired == nil {
		return existing == nil && desired == nil
	}
	if left, ok := numericValue(existing); ok {
		if right, ok := numericValue(desired); ok {
			return left == right
		}
		return false
	}
	switch right := desired.(type) {
	case string:
		left, ok := existing.(string)
		return ok && left == right
	default:
		return fmt.Sprint(existing) == fmt.Sprint(desired)
	}
}

func numericValue(value any) (float64, bool) {
	switch v := value.(type) {
	case int64:
		return float64(v), true
	case int:
		return float64(v), true
	case float64:
		return v, true
	default:
		return 0, false
	}
}

// strictInt mirrors Python's `type(value) is int`: JSON numbers with a
// fraction or exponent are floats and fail the check.
func strictInt(value any) (int64, bool) {
	switch v := value.(type) {
	case int:
		return int64(v), true
	case int64:
		return v, true
	case pyjson.Number:
		literal := string(v)
		if strings.ContainsAny(literal, ".eE") {
			return 0, false
		}
		var parsed int64
		if _, err := fmt.Sscan(literal, &parsed); err != nil {
			return 0, false
		}
		return parsed, true
	default:
		return 0, false
	}
}

func asText(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return v
	case []byte:
		return string(v)
	default:
		return fmt.Sprint(value)
	}
}

func asInt(value any) int64 {
	switch v := value.(type) {
	case int64:
		return v
	case int:
		return int64(v)
	case float64:
		return int64(v)
	case bool:
		if v {
			return 1
		}
		return 0
	case string:
		var parsed int64
		if _, err := fmt.Sscan(v, &parsed); err == nil {
			return parsed
		}
		return 0
	case json.Number:
		if parsed, err := v.Int64(); err == nil {
			return parsed
		}
		return 0
	default:
		return 0
	}
}
