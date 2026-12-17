package fnos

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// TrimDBConfig configures one TrimDB handle.
type TrimDBConfig struct {
	Path           string
	ImgRoot        string
	DryRun         bool
	Backup         bool
	Proxy          string
	Overwrite      bool
	DownloadImages bool
	HTTPTimeout    int
	MaxImgBytes    int64
	PathMap        map[string]string
	// ReadOnly opens the trimmedia database the way javsp_web's playback path
	// does (fnos_bridge/database.py connect()): file: URI with mode=ro,
	// trusted_schema=OFF, query_only=ON and a 3s busy timeout. The handle never
	// creates the file and never writes -wal/-shm, so playback keeps reading a
	// WAL-mode database that fnOS is writing while /trim/db is mounted ro.
	ReadOnly bool
	// BackupHook replaces the real VACUUM INTO backup (test seam for
	// simulating an unwritable backup target). nil means perform the real one.
	BackupHook func(target string) error
	// ReadRetryHook is a test seam called before each retry of a transient
	// read-only WAL read (attempt starts at 1). nil means a short backoff.
	ReadRetryHook func(attempt int)
	// Log receives lightweight progress lines (dry-run / backup notices).
	Log func(string)
}

// ItemRow is (guid, type, path) for an item lookup.
type ItemRow struct {
	GUID string
	Type string
	Path string
}

// ArtworkInfo is one artwork write target: relative path and pixel size.
type ArtworkInfo struct {
	Rel    string
	Width  int
	Height int
}

// SubtitlePair is one (video, subtitle) pair for register_subtitles.
type SubtitlePair struct {
	Video    string
	Subtitle string
}

// TrimDB is the fnOS trim.media SQLite writer.
type TrimDB struct {
	Path           string
	ImgRoot        string
	DryRun         bool
	Backup         bool
	Proxy          string
	Overwrite      bool
	DownloadImages bool
	HTTPTimeout    int
	MaxImgBytes    int64
	PathMap        map[string]string

	backupHook    func(string) error
	readRetryHook func(int)
	logf          func(string)

	readOnly   bool
	db         *sql.DB
	conn       *sql.Conn
	backedUp   bool
	columns    map[string]map[string]bool
	deferDepth int
	txActive   bool
	commits    int
}

// ErrBackupFailed is wrapped by the backup error so callers/tests can match it
// while the user-facing text stays "数据库备份失败，已停止写入：...".
var ErrBackupFailed = errors.New("数据库备份失败，已停止写入")

// OpenTrimDB mirrors TrimDB.open: timeout 30 + busy_timeout 15000, load table
// columns. A missing database file never gets created; the error names the
// expected fnOS mount.
//
// With ReadOnly the handle mirrors database.connect()'s read path instead:
// `file:<abs>?mode=ro` (no CREATE, no write access), trusted_schema=OFF,
// query_only=ON and sqlite3.connect(timeout=3)'s 3s busy timeout.
func OpenTrimDB(cfg TrimDBConfig) (*TrimDB, error) {
	if _, err := os.Stat(cfg.Path); err != nil {
		return nil, fmt.Errorf(
			"数据库不存在：%s（请确认容器已将 /usr/local/apps/@appdata/trim.media/database 挂载到 /trim/db）",
			cfg.Path)
	}
	timeout := cfg.HTTPTimeout
	if timeout <= 0 {
		timeout = 25
	}
	maxBytes := cfg.MaxImgBytes
	if maxBytes <= 0 {
		maxBytes = 8 * 1024 * 1024
	}
	t := &TrimDB{
		Path:           cfg.Path,
		ImgRoot:        cfg.ImgRoot,
		DryRun:         cfg.DryRun,
		Backup:         cfg.Backup,
		Proxy:          cfg.Proxy,
		Overwrite:      cfg.Overwrite,
		DownloadImages: cfg.DownloadImages,
		HTTPTimeout:    timeout,
		MaxImgBytes:    maxBytes,
		PathMap:        cfg.PathMap,
		readOnly:       cfg.ReadOnly,
		backupHook:     cfg.BackupHook,
		readRetryHook:  cfg.ReadRetryHook,
		logf:           cfg.Log,
		columns:        map[string]map[string]bool{},
	}
	mode := "rw"
	busyTimeout := "PRAGMA busy_timeout=15000"
	if cfg.ReadOnly {
		mode = "ro"
		// sqlite3.connect(timeout=3) sets a 3000ms busy timeout.
		busyTimeout = "PRAGMA busy_timeout=3000"
	}
	db, err := sql.Open("sqlite", sqliteFileDSN(cfg.Path, mode))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(context.Background())
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	ctx := context.Background()
	if cfg.ReadOnly {
		// database.connect(): trusted_schema=OFF + query_only=ON on the read path.
		for _, pragma := range []string{"PRAGMA trusted_schema=OFF", "PRAGMA query_only=ON"} {
			if _, err := conn.ExecContext(ctx, pragma); err != nil {
				_ = conn.Close()
				_ = db.Close()
				return nil, err
			}
		}
	}
	if _, err := conn.ExecContext(ctx, busyTimeout); err != nil {
		_ = conn.Close()
		_ = db.Close()
		return nil, err
	}
	t.db = db
	t.conn = conn
	if err := t.loadColumns(); err != nil {
		_ = t.Close()
		return nil, err
	}
	return t, nil
}

// sqliteFileDSN renders the file: URI Python hands to sqlite3.connect:
// Path(path).resolve().as_uri() + '?mode=ro|rw'. The path is absolute and
// percent-escaped, so '?', '#' and '%' in mount names stay part of the path.
func sqliteFileDSN(path, mode string) string {
	if absolute, err := filepath.Abs(path); err == nil {
		path = absolute
	}
	return "file:" + (&url.URL{Path: filepath.ToSlash(path)}).EscapedPath() + "?mode=" + mode
}

// SQLite result codes a read-only -shm reader can see while fnOS keeps writing
// WAL/shm (modernc.org/sqlite v1.34.5 bundles SQLite 3.46.0).
const (
	sqliteBusy             = 5
	sqliteLocked           = 6
	sqliteReadOnly         = 8
	sqliteReadOnlyRecovery = 264
	sqliteReadOnlyCantLock = 520
)

// trimReadRetries bounds retries of a transient read-only WAL read. The whole
// backoff is ~15ms; a real lock wait is already covered by busy_timeout.
const trimReadRetries = 5

// sqliteCodedError is implemented by modernc.org/sqlite's *sqlite.Error.
type sqliteCodedError interface {
	Code() int
}

// transientReadOnlyError reports the SQLite errors that a read-only -shm
// reader can see when it races a writer rewriting the wal-index header: the
// dirty header read returns a spurious SQLITE_READONLY_RECOVERY ("attempt to
// write a readonly database") instead of waiting for the writer (fixed
// upstream on 2026-10-23; SQLite 3.46.0 still has it). The failed statement
// returned no rows, so the read is simply retried.
func transientReadOnlyError(err error) bool {
	var coded sqliteCodedError
	if !errors.As(err, &coded) {
		return false
	}
	switch coded.Code() {
	case sqliteReadOnlyRecovery, sqliteReadOnlyCantLock, sqliteReadOnly, sqliteBusy, sqliteLocked:
		return true
	}
	return false
}

// retryRead runs one read statement and retries the transient read-only WAL
// errors on a ReadOnly handle. Write handles keep their single-attempt
// semantics so real failures surface immediately.
func (t *TrimDB) retryRead(fn func() error) error {
	err := fn()
	if err == nil || !t.readOnly {
		return err
	}
	for attempt := 1; attempt <= trimReadRetries && transientReadOnlyError(err); attempt++ {
		if t.readRetryHook != nil {
			t.readRetryHook(attempt)
		} else {
			time.Sleep(time.Duration(attempt) * time.Millisecond)
		}
		err = fn()
	}
	return err
}

// Close releases the connection.
func (t *TrimDB) Close() error {
	if t.conn != nil {
		// Roll back an unfinished deferred block so a closed handle never leaves
		// a half-open write transaction behind.
		if t.txActive {
			_, _ = t.conn.ExecContext(context.Background(), "ROLLBACK")
			t.txActive = false
		}
		err := t.conn.Close()
		t.conn = nil
		if t.db != nil {
			_ = t.db.Close()
			t.db = nil
		}
		return err
	}
	if t.db != nil {
		err := t.db.Close()
		t.db = nil
		return err
	}
	return nil
}

func (t *TrimDB) log(message string) {
	if t.logf != nil {
		t.logf(message)
	}
}

func (t *TrimDB) loadColumns() error {
	return t.retryRead(t.loadColumnsOnce)
}

func (t *TrimDB) loadColumnsOnce() error {
	ctx := context.Background()
	for _, table := range []string{"item", "person", "item_person", "item_tag"} {
		rows, err := t.conn.QueryContext(ctx, "PRAGMA table_info("+table+")")
		if err != nil {
			return err
		}
		names := map[string]bool{}
		for rows.Next() {
			var cid int
			var name, ctype string
			var notnull, pk int
			var dflt sql.NullString
			if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
				rows.Close()
				return err
			}
			names[name] = true
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		t.columns[table] = names
	}
	return nil
}

// HasColumn mirrors TrimDB.has_column.
func (t *TrimDB) HasColumn(table, column string) bool {
	return t.columns[table][column]
}

// ToHostPath translates via the configured path map.
func (t *TrimDB) ToHostPath(path string) string { return ToHostPath(path, t.PathMap) }

// ---------- transactions ----------

// WithDeferred mirrors TrimDB.deferred(): group a film's writes into one
// transaction/commit. Nested blocks are counted, and any error rolls the whole
// film back.
func (t *TrimDB) WithDeferred(fn func() error) error {
	if t.DryRun || t.conn == nil {
		return fn()
	}
	t.deferDepth++
	err := fn()
	t.deferDepth--
	if err != nil {
		if t.deferDepth == 0 {
			t.rollback()
		}
		return err
	}
	if t.deferDepth == 0 {
		return t.commit()
	}
	return nil
}

// ensureTx lazily opens the deferred transaction on the first write, after the
// first-write backup has succeeded. Deferring BEGIN until a write is needed
// keeps VACUUM INTO out of a transaction and keeps no-op runs backup-free.
func (t *TrimDB) ensureTx() error {
	if t.DryRun || t.conn == nil {
		return nil
	}
	if t.txActive {
		return nil
	}
	if err := t.EnsureBackup(); err != nil {
		return err
	}
	if _, err := t.conn.ExecContext(context.Background(), "BEGIN DEFERRED"); err != nil {
		return err
	}
	t.txActive = true
	return nil
}

// commit commits the active transaction (no-op inside a deferred block, like
// TrimDB._commit).
func (t *TrimDB) commit() error {
	if t.DryRun || t.conn == nil || !t.txActive {
		return nil
	}
	if t.deferDepth > 0 {
		return nil
	}
	if _, err := t.conn.ExecContext(context.Background(), "COMMIT"); err != nil {
		t.rollback()
		return err
	}
	t.txActive = false
	t.commits++
	return nil
}

// forceCommit commits regardless of deferDepth (avatar uploads keep their own
// commit point so a slow image fetch never holds the write lock open).
func (t *TrimDB) forceCommit() error {
	if t.DryRun || t.conn == nil || !t.txActive {
		return nil
	}
	if _, err := t.conn.ExecContext(context.Background(), "COMMIT"); err != nil {
		t.rollback()
		return err
	}
	t.txActive = false
	t.commits++
	return nil
}

func (t *TrimDB) rollback() {
	if t.conn == nil || !t.txActive {
		return
	}
	_, _ = t.conn.ExecContext(context.Background(), "ROLLBACK")
	t.txActive = false
}

// CommitCount reports how many transactions this handle committed (used by
// tests to prove one commit per film, never per statement).
func (t *TrimDB) CommitCount() int { return t.commits }

// WithImmediateTx runs fn inside BEGIN IMMEDIATE ... COMMIT (rollback on error).
// Inside an open deferred block it joins that transaction instead of starting
// a nested one (SQLite has no nested transactions).
func (t *TrimDB) WithImmediateTx(fn func() error) error {
	if t.DryRun || t.conn == nil || t.txActive {
		return fn()
	}
	if err := t.EnsureBackup(); err != nil {
		return err
	}
	ctx := context.Background()
	if _, err := t.conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	t.txActive = true
	if err := fn(); err != nil {
		t.rollback()
		return err
	}
	if _, err := t.conn.ExecContext(ctx, "COMMIT"); err != nil {
		t.rollback()
		return err
	}
	t.txActive = false
	t.commits++
	return nil
}

// EnsureBackup mirrors TrimDB._ensure_backup: before the first write of the
// process/instance, create a consistent snapshot including committed WAL pages.
//
// The snapshot is written with VACUUM INTO (which reads the database through
// the normal pager, so committed WAL pages are part of it) to
// "<trimdb>.nfo-bridge-<YYYYmmdd-HHMMSS>-<hex8>.bak". The backup runs once per
// handle and a failure aborts the write with a RuntimeError-equivalent.
func (t *TrimDB) EnsureBackup() error {
	if t.backedUp || !t.Backup {
		return nil
	}
	stamp := time.Now().Format("20060102-150405")
	target := fmt.Sprintf("%s.nfo-bridge-%s-%s.bak", t.Path, stamp, randomHex8())
	var err error
	if t.backupHook != nil {
		err = t.backupHook(target)
	} else {
		_, err = t.conn.ExecContext(context.Background(), "VACUUM INTO ?", target)
	}
	if err != nil {
		return fmt.Errorf("%w：%v", ErrBackupFailed, err)
	}
	t.log("已备份数据库：" + filepath.Base(target))
	t.backedUp = true
	return nil
}

// ---------- values / raw helpers ----------

// pythonStr converts a driver value to the string form Python's str() gives,
// so _same_value comparisons behave the same for TEXT vs int columns.
func pythonStr(value any) string {
	switch v := value.(type) {
	case nil:
		return "None"
	case string:
		return v
	case []byte:
		return string(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case int:
		return strconv.Itoa(v)
	case float64:
		text := strconv.FormatFloat(v, 'g', -1, 64)
		if !strings.ContainsAny(text, ".eE") {
			text += ".0"
		}
		return text
	case bool:
		if v {
			return "True"
		}
		return "False"
	default:
		return fmt.Sprint(v)
	}
}

func asNumber(value any) (float64, bool) {
	switch v := value.(type) {
	case int64:
		return float64(v), true
	case int:
		return float64(v), true
	case float64:
		return v, true
	}
	return 0, false
}

// SameValue mirrors trimdb._same_value: nil never matches; two numbers compare
// numerically; everything else compares as strings.
func SameValue(existing, desired any) bool {
	if existing == nil {
		return false
	}
	if left, okLeft := asNumber(existing); okLeft {
		if right, okRight := asNumber(desired); okRight {
			return left == right
		}
	}
	return pythonStr(existing) == pythonStr(desired)
}

// QueryMaps runs a SELECT and returns generic row maps (raw SQL access for
// runner/refresh/audit, mirroring db.conn.execute(...).fetchall()).
func (t *TrimDB) QueryMaps(query string, args ...any) ([]map[string]any, error) {
	var out []map[string]any
	err := t.retryRead(func() error {
		rows, err := t.queryMapsOnce(query, args...)
		if err != nil {
			return err
		}
		out = rows
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (t *TrimDB) queryMapsOnce(query string, args ...any) ([]map[string]any, error) {
	rows, err := t.conn.QueryContext(context.Background(), query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for rows.Next() {
		values := make([]any, len(columns))
		pointers := make([]any, len(columns))
		for i := range values {
			pointers[i] = &values[i]
		}
		if err := rows.Scan(pointers...); err != nil {
			return nil, err
		}
		row := make(map[string]any, len(columns))
		for i, name := range columns {
			row[name] = values[i]
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// QueryOne returns the first row map or nil.
func (t *TrimDB) QueryOne(query string, args ...any) (map[string]any, error) {
	rows, err := t.QueryMaps(query, args...)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	return rows[0], nil
}

// QueryInt runs a single-value integer query.
func (t *TrimDB) QueryInt(query string, args ...any) (int64, error) {
	var value int64
	err := t.retryRead(func() error {
		var scanned int64
		if err := t.conn.QueryRowContext(context.Background(), query, args...).Scan(&scanned); err != nil {
			return err
		}
		value = scanned
		return nil
	})
	return value, err
}

// ExecResult runs one statement and returns affected rows.
func (t *TrimDB) ExecResult(query string, args ...any) (int64, error) {
	result, err := t.conn.ExecContext(context.Background(), query, args...)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// ExecInTx is a helper for writes that participate in an explicit transaction
// (refresh/audit use WithImmediateTx + this helper).
func (t *TrimDB) ExecInTx(query string, args ...any) (int64, error) {
	return t.ExecResult(query, args...)
}

// ---------- item lookup ----------

// FindItemForVideo mirrors trimdb.find_item_for_video: match by video path,
// then by the same directory's Directory row when allowed.
func (t *TrimDB) FindItemForVideo(videoPath string, allowDirectory bool) (*ItemRow, error) {
	hostPath := t.ToHostPath(videoPath)
	row, err := t.QueryOne("SELECT guid, type, path FROM item WHERE path = ? LIMIT 1", hostPath)
	if err != nil {
		return nil, err
	}
	if row == nil && allowDirectory {
		directory := t.ToHostPath(dirnamePOSIX(videoPath))
		row, err = t.QueryOne("SELECT guid, type, path FROM item WHERE path = ? AND type = 'Directory' LIMIT 1", directory)
		if err != nil {
			return nil, err
		}
	}
	if row == nil {
		return nil, nil
	}
	return &ItemRow{GUID: pythonStr(row["guid"]), Type: pythonStr(row["type"]), Path: pythonStr(row["path"])}, nil
}

// FindItemAnyByDir mirrors trimdb.find_item_any_by_dir.
func (t *TrimDB) FindItemAnyByDir(directory string) (*ItemRow, error) {
	hostDir := t.ToHostPath(directory)
	row, err := t.QueryOne("SELECT guid, type, path FROM item WHERE path = ? LIMIT 1", hostDir)
	if err != nil || row == nil {
		return nil, err
	}
	return &ItemRow{GUID: pythonStr(row["guid"]), Type: pythonStr(row["type"]), Path: pythonStr(row["path"])}, nil
}

// FindDirectoryItem mirrors trimdb.find_directory_item.
func (t *TrimDB) FindDirectoryItem(hostDirectory string) (*ItemRow, error) {
	if !t.HasColumn("item", "path") {
		return nil, nil
	}
	row, err := t.QueryOne("SELECT guid, type, path FROM item WHERE path = ? LIMIT 1", hostDirectory)
	if err != nil || row == nil {
		return nil, err
	}
	return &ItemRow{GUID: pythonStr(row["guid"]), Type: pythonStr(row["type"]), Path: pythonStr(row["path"])}, nil
}

// ItemsForDirectory mirrors trimdb.items_for_directory: the directory row plus
// the film rows directly inside it. LIKE wildcards in the folder name are
// escaped and only direct children are returned.
func (t *TrimDB) ItemsForDirectory(hostDirectory string) ([]ItemRow, error) {
	if !t.HasColumn("item", "path") {
		return nil, nil
	}
	prefix := strings.TrimRight(hostDirectory, `/\`) + "/"
	escaped := strings.ReplaceAll(prefix, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `%`, `\%`)
	escaped = strings.ReplaceAll(escaped, `_`, `\_`)
	rows, err := t.QueryMaps("SELECT guid, type, path FROM item WHERE path = ? OR path LIKE ? ESCAPE '\\'", hostDirectory, escaped+"%")
	if err != nil {
		return nil, err
	}
	out := []ItemRow{}
	for _, row := range rows {
		path := pythonStr(row["path"])
		if path == hostDirectory {
			out = append(out, ItemRow{GUID: pythonStr(row["guid"]), Type: pythonStr(row["type"]), Path: path})
			continue
		}
		if len(path) < len(prefix) {
			continue
		}
		rest := strings.TrimRight(path[len(prefix):], "/")
		if !strings.Contains(rest, "/") {
			out = append(out, ItemRow{GUID: pythonStr(row["guid"]), Type: pythonStr(row["type"]), Path: path})
		}
	}
	return out, nil
}

// ---------- metadata writes ----------

// UpdateItem mirrors trimdb.update_item: only writes columns that exist, skips
// empty values, respects overwrite, diffs against the live row so an unchanged
// film never bumps update_time, and returns the changed-field count.
func (t *TrimDB) UpdateItem(guid string, meta *Meta) (int, error) {
	type columnValue struct {
		column string
		value  any
	}
	values := []columnValue{}
	add := func(column string, value any) {
		values = append(values, columnValue{column: column, value: value})
	}
	add("title", meta.Title)
	add("original_title", meta.OriginalTitle)
	sortTitle := meta.Num
	if sortTitle == "" {
		sortTitle = meta.Title
	}
	add("sort_title", sortTitle)
	add("overview", meta.Plot)
	add("runtime", meta.Runtime)
	if meta.Premiered != "" {
		add("release_date", meta.Premiered)
	}
	adult := 0
	if meta.IsAdult {
		adult = 1
	}
	add("adult", adult)
	add("status", "Released")
	add("fetch_status", 1)
	add("type", "Movie")
	add("nfo_path", meta.NFOPath)
	if meta.MPAA != "" {
		add("content_ratings", meta.MPAA)
	}
	payload := []columnValue{}
	for _, item := range values {
		if !t.HasColumn("item", item.column) {
			continue
		}
		if item.value == nil {
			continue
		}
		if text, ok := item.value.(string); ok && text == "" {
			continue
		}
		if !t.Overwrite {
			has, err := t.hasValue(guid, item.column)
			if err != nil {
				return 0, err
			}
			if has {
				continue
			}
		}
		payload = append(payload, item)
	}
	if len(payload) == 0 {
		return 0, nil
	}
	row, err := t.QueryOne("SELECT * FROM item WHERE guid = ?", guid)
	if err != nil {
		return 0, err
	}
	if row != nil {
		filtered := payload[:0]
		for _, item := range payload {
			existing := row[item.column]
			if !SameValue(existing, item.value) {
				filtered = append(filtered, item)
			}
		}
		payload = filtered
	}
	if len(payload) == 0 {
		return 0, nil
	}
	if t.DryRun {
		names := make([]string, 0, len(payload))
		for _, item := range payload {
			names = append(names, item.column)
		}
		sort.Strings(names)
		t.log(fmt.Sprintf("[dry-run] 将更新 %s：%s", shortGUID(guid), strings.Join(names, ", ")))
		return len(payload), nil
	}
	if err := t.ensureTx(); err != nil {
		return 0, err
	}
	assignments := make([]string, 0, len(payload)+1)
	args := make([]any, 0, len(payload)+2)
	for _, item := range payload {
		assignments = append(assignments, item.column+" = ?")
		args = append(args, item.value)
	}
	if t.HasColumn("item", "update_time") {
		assignments = append(assignments, "update_time = ?")
		args = append(args, nowMillis())
	}
	args = append(args, guid)
	ctx := context.Background()
	result, err := t.conn.ExecContext(ctx, "UPDATE item SET "+strings.Join(assignments, ", ")+" WHERE guid = ?", args...)
	if err != nil {
		return 0, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	if err := t.commit(); err != nil {
		return 0, err
	}
	return int(affected), nil
}

func shortGUID(guid string) string {
	if len(guid) > 8 {
		return guid[:8]
	}
	return guid
}

func (t *TrimDB) hasValue(guid, column string) (bool, error) {
	rows, err := t.QueryMaps("SELECT "+column+" FROM item WHERE guid = ?", guid)
	if err != nil {
		return false, err
	}
	if len(rows) == 0 {
		return false, nil
	}
	// Python's bool(value): NULL and zero/empty are false, but the TEXT "0" is
	// truthy. Text columns in the fixture schema must therefore count as set.
	switch value := rows[0][column].(type) {
	case nil:
		return false, nil
	case int64:
		return value != 0, nil
	case float64:
		return value != 0, nil
	case []byte:
		return len(value) > 0, nil
	case string:
		return value != "", nil
	default:
		text := pythonStr(value)
		return text != "" && text != "None", nil
	}
}

// UpdateOverviewIfEmpty mirrors trimdb.update_overview_if_empty: write only
// overview and only while it is still empty.
func (t *TrimDB) UpdateOverviewIfEmpty(guid, overview string) (bool, error) {
	text := strings.TrimSpace(overview)
	if text == "" || !t.HasColumn("item", "overview") {
		return false, nil
	}
	if t.DryRun {
		count, err := t.QueryInt("SELECT COUNT(*) FROM item WHERE guid=? AND (overview IS NULL OR trim(overview)='')", guid)
		return count > 0, err
	}
	if err := t.ensureTx(); err != nil {
		return false, err
	}
	result, err := t.conn.ExecContext(context.Background(),
		"UPDATE item SET overview=? WHERE guid=? AND (overview IS NULL OR trim(overview)='')", text, guid)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if err := t.commit(); err != nil {
		return false, err
	}
	return affected > 0, nil
}

// EnsurePerson mirrors trimdb.ensure_person: returns the person guid, creating
// the person and downloading the avatar on demand.
func (t *TrimDB) EnsurePerson(name, thumbURL string, aliases []string, itemGUID string) (string, error) {
	names := append([]string{name}, aliases...)
	slots := strings.TrimSuffix(strings.Repeat("?,", len(names)), ",")
	query := "SELECT p.guid, p.profile_path FROM person p WHERE p.name IN (" + slots + ") " +
		"ORDER BY EXISTS (SELECT 1 FROM item_person ip " +
		"WHERE ip.item_guid = ? AND ip.person_guid = p.guid AND ip.job = 'Actor') DESC, " +
		"(p.name = ?) DESC, p.guid LIMIT 1"
	args := make([]any, 0, len(names)+2)
	for _, n := range names {
		args = append(args, n)
	}
	args = append(args, itemGUID, name)
	row, err := t.QueryOne(query, args...)
	if err != nil {
		return "", err
	}
	if row != nil {
		guid := pythonStr(row["guid"])
		profile := strings.TrimSpace(pythonStr(row["profile_path"]))
		if row["profile_path"] == nil || profile == "" || profile == "None" {
			profile = ""
		}
		if profile == "" && thumbURL != "" && t.DownloadImages {
			if _, err := t.attachAvatar(guid, thumbURL); err != nil {
				return "", err
			}
		}
		return guid, nil
	}
	guid := randomHex32()
	now := nowMillis()
	payload := []struct {
		column string
		value  any
	}{
		{"guid", guid},
		{"lan", "zh-CN"},
		{"name", name},
		{"original_name", name},
		{"know_for_department", "Acting"},
		{"gender", 1},
		{"create_time", now},
		{"update_time", now},
	}
	filtered := payload[:0]
	for _, item := range payload {
		if t.HasColumn("person", item.column) {
			filtered = append(filtered, item)
		}
	}
	if t.DryRun {
		t.log("[dry-run] 将新建演员：" + name)
		return guid, nil
	}
	if err := t.ensureTx(); err != nil {
		return "", err
	}
	columns := make([]string, 0, len(filtered))
	placeholders := make([]string, 0, len(filtered))
	args = make([]any, 0, len(filtered))
	for _, item := range filtered {
		columns = append(columns, item.column)
		placeholders = append(placeholders, "?")
		args = append(args, item.value)
	}
	if _, err := t.conn.ExecContext(context.Background(),
		"INSERT INTO person ("+strings.Join(columns, ", ")+") VALUES ("+strings.Join(placeholders, ", ")+")", args...); err != nil {
		return "", err
	}
	if err := t.commit(); err != nil {
		return "", err
	}
	if thumbURL != "" && t.DownloadImages {
		if _, err := t.attachAvatar(guid, thumbURL); err != nil {
			return "", err
		}
	}
	return guid, nil
}

func (t *TrimDB) attachAvatar(guid, url string) (bool, error) {
	relative := FetchAndStore(url, t.ImgRoot, guid, t.Proxy, t.HTTPTimeout, t.MaxImgBytes)
	if relative == "" {
		return false, nil
	}
	if t.DryRun {
		t.log("[dry-run] 头像将保存到 " + relative)
		return true, nil
	}
	if err := t.ensureTx(); err != nil {
		return false, err
	}
	if _, err := t.conn.ExecContext(context.Background(),
		"UPDATE person SET profile_path = ?, update_time = ? WHERE guid = ?", relative, nowMillis(), guid); err != nil {
		return false, err
	}
	// Avatar writes keep their own commit point even inside a deferred block.
	if err := t.forceCommit(); err != nil {
		return false, err
	}
	return true, nil
}

// UpdateArtwork mirrors trimdb.update_artwork: write poster/backdrop columns
// that exist, stamping update_time.
func (t *TrimDB) UpdateArtwork(guid string, poster, fanart *ArtworkInfo) (int, error) {
	sets := []string{}
	args := []any{}
	if poster != nil {
		if t.HasColumn("item", "posters") {
			sets = append(sets, "posters = ?")
			args = append(args, poster.Rel)
		}
		if t.HasColumn("item", "poster_width") {
			sets = append(sets, "poster_width = ?")
			args = append(args, poster.Width)
		}
		if t.HasColumn("item", "poster_height") {
			sets = append(sets, "poster_height = ?")
			args = append(args, poster.Height)
		}
		if t.HasColumn("item", "poster_type") {
			sets = append(sets, "poster_type = 0")
		}
		if t.HasColumn("item", "poster_height_width_try") {
			sets = append(sets, "poster_height_width_try = 0")
		}
	}
	if fanart != nil {
		if t.HasColumn("item", "backdrops") {
			sets = append(sets, "backdrops = ?")
			args = append(args, fanart.Rel)
		}
		if t.HasColumn("item", "backdrop_width") {
			sets = append(sets, "backdrop_width = ?")
			args = append(args, fanart.Width)
		}
		if t.HasColumn("item", "backdrop_height") {
			sets = append(sets, "backdrop_height = ?")
			args = append(args, fanart.Height)
		}
		if t.HasColumn("item", "backdrop_height_width_try") {
			sets = append(sets, "backdrop_height_width_try = 0")
		}
	}
	if len(sets) == 0 {
		return 0, nil
	}
	if t.DryRun {
		return len(sets), nil
	}
	if err := t.ensureTx(); err != nil {
		return 0, err
	}
	sets = append(sets, "update_time = ?")
	args = append(args, nowMillis(), guid)
	result, err := t.conn.ExecContext(context.Background(),
		"UPDATE item SET "+strings.Join(sets, ", ")+" WHERE guid = ?", args...)
	if err != nil {
		return 0, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	if err := t.commit(); err != nil {
		return 0, err
	}
	return int(affected), nil
}

// LinkPerson mirrors trimdb.link_person.
func (t *TrimDB) LinkPerson(itemGUID, personGUID string, order int) (int, error) {
	count, err := t.QueryInt(
		"SELECT COUNT(*) FROM item_person WHERE item_guid = ? AND person_guid = ? AND job = 'Actor' LIMIT 1",
		itemGUID, personGUID)
	if err != nil {
		return 0, err
	}
	if count > 0 {
		return 0, nil
	}
	if t.DryRun {
		return 1, nil
	}
	if err := t.ensureTx(); err != nil {
		return 0, err
	}
	if _, err := t.conn.ExecContext(context.Background(),
		`INSERT INTO item_person (item_guid, person_guid, role, job, "order", department) VALUES (?, ?, ?, ?, ?, ?)`,
		itemGUID, personGUID, "", "Actor", order, ""); err != nil {
		return 0, err
	}
	if err := t.commit(); err != nil {
		return 0, err
	}
	return 1, nil
}

// PruneActorAliasLinks mirrors trimdb.prune_actor_alias_links: remove only
// plain actor links resolved to this movie's retained actor.
func (t *TrimDB) PruneActorAliasLinks(itemGUID, personGUID string, names []string) error {
	if t.DryRun {
		return nil
	}
	slots := strings.TrimSuffix(strings.Repeat("?,", len(names)), ",")
	candidates := `
            WITH cast AS (
                SELECT p.guid, p.name, ip.role, ip.department
                FROM item_person ip JOIN person p ON p.guid = ip.person_guid
                WHERE ip.item_guid = ? AND ip.job = 'Actor' AND p.name IN (` + slots + `)
            )
            SELECT c.guid FROM cast c JOIN cast kept ON kept.guid = ?
            WHERE c.name <> kept.name
              AND coalesce(c.role, '') = '' AND coalesce(c.department, '') = ''
              AND NOT EXISTS (SELECT 1 FROM cast GROUP BY name HAVING count(DISTINCT guid) > 1)
        `
	params := make([]any, 0, len(names)+2)
	params = append(params, itemGUID)
	for _, name := range names {
		params = append(params, name)
	}
	params = append(params, personGUID)
	rows, err := t.QueryMaps(candidates, params...)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		return nil
	}
	deleteSQL := "DELETE FROM item_person WHERE item_guid = ? AND job = 'Actor' " +
		"AND coalesce(role, '') = '' AND coalesce(department, '') = '' " +
		"AND person_guid IN (" + candidates + ")"
	deleteArgs := make([]any, 0, len(params)+1)
	deleteArgs = append(deleteArgs, itemGUID)
	deleteArgs = append(deleteArgs, params...)
	return t.WithImmediateTx(func() error {
		_, err := t.conn.ExecContext(context.Background(), deleteSQL, deleteArgs...)
		return err
	})
}

// SetTags mirrors trimdb.set_tags: add missing tags (Genre by default) and
// return how many were new. Adds share the current deferred transaction.
func (t *TrimDB) SetTags(itemGUID string, tags []string, tagType string) (int, error) {
	if tagType == "" {
		tagType = "Genre"
	}
	added := 0
	for _, tag := range tags {
		if tag == "" {
			continue
		}
		count, err := t.QueryInt(
			"SELECT COUNT(*) FROM item_tag WHERE item_guid = ? AND tag = ? AND type = ? LIMIT 1",
			itemGUID, tag, tagType)
		if err != nil {
			return added, err
		}
		if count > 0 {
			continue
		}
		if t.DryRun {
			added++
			continue
		}
		if err := t.ensureTx(); err != nil {
			return added, err
		}
		if _, err := t.conn.ExecContext(context.Background(),
			"INSERT OR REPLACE INTO item_tag (item_guid, tag, type) VALUES (?, ?, ?)",
			itemGUID, tag, tagType); err != nil {
			return added, err
		}
		added++
	}
	if added > 0 && !t.DryRun {
		if err := t.commit(); err != nil {
			return added, err
		}
	}
	return added, nil
}

// RegisterSubtitles mirrors trimdb.register_subtitles: create/repair
// media_stream rows for external subtitle files. Returns the number of
// changes (or 0 in dry-run / when nothing qualifies).
func (t *TrimDB) RegisterSubtitles(pairs []SubtitlePair) (int, error) {
	if t.DryRun {
		return 0, nil
	}
	type pendingSub struct {
		mediaGUID string
		title     string
		path      string
		codec     string
	}
	pending := []pendingSub{}
	for _, pair := range pairs {
		rows, err := t.QueryMaps("SELECT guid FROM item_media WHERE path=? LIMIT 2", t.ToHostPath(pair.Video))
		if err != nil {
			return 0, err
		}
		if len(rows) != 1 {
			continue
		}
		mediaGUID := pythonStr(rows[0]["guid"])
		hostPath := t.ToHostPath(pair.Subtitle)
		ext := strings.ToLower(filepath.Ext(pair.Subtitle))
		codec := map[string]string{".srt": "subrip", ".ass": "ass"}[ext]
		if codec == "" {
			continue
		}
		existing, err := t.QueryOne("SELECT * FROM media_stream WHERE media_guid=? AND filepath=?", mediaGUID, hostPath)
		if err != nil {
			return 0, err
		}
		streamRows, err := t.QueryMaps("PRAGMA table_info(media_stream)")
		if err != nil {
			return 0, err
		}
		needs := existing == nil
		if !needs {
			for _, info := range streamRows {
				name := pythonStr(info["name"])
				if name == "source_id" {
					continue
				}
				if existing[name] == nil {
					needs = true
					break
				}
			}
		}
		if needs {
			stem := strings.TrimSuffix(filepath.Base(pair.Subtitle), filepath.Ext(pair.Subtitle))
			pending = append(pending, pendingSub{mediaGUID: mediaGUID, title: stem, path: hostPath, codec: codec})
		}
	}
	if len(pending) == 0 {
		return 0, nil
	}
	streamRows, err := t.QueryMaps("PRAGMA table_info(media_stream)")
	if err != nil {
		return 0, err
	}
	columns := make(map[string]map[string]any, len(streamRows))
	columnNames := make([]string, 0, len(streamRows))
	for _, info := range streamRows {
		name := pythonStr(info["name"])
		columns[name] = info
		columnNames = append(columnNames, name)
	}
	total := 0
	err = t.WithImmediateTx(func() error {
		now := nowMillis()
		for _, item := range pending {
			values := map[string]any{}
			for _, name := range columnNames {
				if name == "guid" || name == "media_guid" {
					continue
				}
				column := columns[name]
				if dflt, ok := column["dflt_value"]; ok && dflt != nil {
					value, err := t.QueryMaps("SELECT " + pythonStr(dflt) + " AS v")
					if err == nil && len(value) > 0 {
						values[name] = value[0]["v"]
						continue
					}
				}
				if strings.Contains(strings.ToUpper(pythonStr(column["type"])), "TEXT") {
					values[name] = ""
				} else {
					values[name] = 0
				}
			}
			values["media_guid"] = item.mediaGUID
			values["title"] = item.title
			values["origin_filename"] = item.title
			values["filepath"] = item.path
			values["codec_name"] = item.codec
			values["codec_type"] = "subtitle"
			values["language"] = "zh"
			values["is_external"] = 1
			values["status"] = 1
			values["ext1"] = 1
			values["create_time"] = now
			values["update_time"] = now
			if _, ok := columns["pix_fmt"]; ok {
				if item.codec == "subrip" {
					values["pix_fmt"] = "srt"
				} else {
					values["pix_fmt"] = "ass"
				}
			}
			existing, err := t.QueryOne("SELECT guid FROM media_stream WHERE media_guid=? AND filepath=?", item.mediaGUID, item.path)
			if err != nil {
				return err
			}
			if existing != nil {
				// Only coalesce NULL columns, preserving existing values.
				names := make([]string, 0, len(values))
				for name := range values {
					if name == "create_time" {
						continue
					}
					names = append(names, name)
				}
				sort.Strings(names)
				assignments := make([]string, 0, len(names))
				args := make([]any, 0, len(names)+1)
				for _, name := range names {
					assignments = append(assignments, `"`+name+`"=coalesce("`+name+`",?)`)
					args = append(args, values[name])
				}
				args = append(args, pythonStr(existing["guid"]))
				ctx := context.Background()
				result, err := t.conn.ExecContext(ctx,
					"UPDATE media_stream SET "+strings.Join(assignments, ",")+" WHERE guid=?", args...)
				if err != nil {
					return err
				}
				if affected, err := result.RowsAffected(); err == nil {
					total += int(affected)
				}
			} else {
				values["guid"] = randomHex32()
				names := make([]string, 0, len(values))
				for name := range values {
					names = append(names, name)
				}
				sort.Strings(names)
				quoted := make([]string, 0, len(names))
				placeholders := make([]string, 0, len(names))
				args := make([]any, 0, len(names))
				for _, name := range names {
					quoted = append(quoted, `"`+name+`"`)
					placeholders = append(placeholders, "?")
					args = append(args, values[name])
				}
				ctx := context.Background()
				result, err := t.conn.ExecContext(ctx,
					"INSERT INTO media_stream ("+strings.Join(quoted, ",")+") VALUES ("+strings.Join(placeholders, ",")+")", args...)
				if err != nil {
					return err
				}
				if affected, err := result.RowsAffected(); err == nil {
					total += int(affected)
				}
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return total, nil
}

// dirnamePOSIX mirrors os.path.dirname using forward slashes (the bridge uses
// POSIX paths internally even on Windows).
func dirnamePOSIX(path string) string {
	normalized := strings.ReplaceAll(path, "\\", "/")
	index := strings.LastIndex(normalized, "/")
	switch {
	case index < 0:
		return ""
	case index == 0:
		return "/"
	default:
		return normalized[:index]
	}
}
