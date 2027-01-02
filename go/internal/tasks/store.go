package tasks

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"javsp-go/internal/mediatime"

	"modernc.org/sqlite"
)

// VideoExtensions mirrors scrape_status.VIDEO_EXTENSIONS.
var VideoExtensions = map[string]bool{
	".3gp": true, ".avi": true, ".f4v": true, ".flv": true, ".iso": true,
	".m2ts": true, ".m4v": true, ".mkv": true, ".mov": true, ".mp4": true,
	".mpeg": true, ".rm": true, ".rmvb": true, ".ts": true, ".vob": true,
	".webm": true, ".wmv": true, ".strm": true, ".mpg": true,
}

// ImageExtensions mirrors _IMAGE_EXTENSIONS.
var ImageExtensions = map[string]bool{".jpg": true, ".jpeg": true, ".png": true, ".webp": true}

// SignatureSuffixes mirrors incremental._SIGNATURE_SUFFIXES.
var SignatureSuffixes = map[string]bool{
	".3gp": true, ".avi": true, ".f4v": true, ".flv": true, ".iso": true,
	".m2ts": true, ".m4v": true, ".mkv": true, ".mov": true, ".mp4": true,
	".mpeg": true, ".rm": true, ".rmvb": true, ".ts": true, ".vob": true,
	".webm": true, ".wmv": true, ".strm": true, ".mpg": true,
	".nfo": true, ".jpg": true, ".jpeg": true, ".png": true, ".webp": true,
}

func init() {
	_ = sqlite.RegisterDeterministicScalarFunction("casefold", 1, func(ctx *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		if len(args) == 0 || args[0] == nil {
			return "", nil
		}
		switch v := args[0].(type) {
		case string:
			return Casefold(v), nil
		case []byte:
			return Casefold(string(v)), nil
		default:
			return Casefold(fmt.Sprint(v)), nil
		}
	})
}

// TaskStore owns tasks.db (6 tables) and the task library/catalog projections
// (task_store.py parity, inventory §10, high-risk #12/#17).
type TaskStore struct {
	dataDir string
	dbPath  string
	db      *sql.DB

	metricsMu    sync.Mutex
	metricsCache map[string]metricsCacheEntry

	// revision moves on every write path that calls bumpGeneration. Read-only
	// memo caches (artwork record memo, 259 M-3) key on it so a task write,
	// edit or delete invalidates immediately instead of waiting for their
	// short TTL.
	revision atomic.Uint64

	// mediaTimes resolves media creation times (and recorded repair original
	// times) for the overview added_at (最近入库) sort, sharing a short-TTL
	// cache across requests.
	mediaTimes *mediatime.Resolver
}

// StoreRevision returns a process-local write counter for read-only memos.
// It is bumped by every TaskStore write that invalidates the metrics cache
// (Upsert/Replace/Delete/Catalog writes/task mutations).
func (s *TaskStore) StoreRevision() uint64 {
	if s == nil {
		return 0
	}
	return s.revision.Load()
}

// BumpStoreRevision advances the process-local write revision for direct-SQL
// catalog writers (artwork updateCatalogCopySQL, 261 L-4) that bypass the
// normal TaskStore write paths. It also clears the coalesced metrics cache just
// like an in-store write.
func (s *TaskStore) BumpStoreRevision() {
	if s == nil {
		return
	}
	s.bumpGeneration()
}

type metricsCacheEntry struct {
	until time.Time
	value map[string]any
}

// OpenTaskStore opens/creates tasks.db under dataDir and runs the single
// converged schema + migrations under WAL/foreign_keys/BEGIN IMMEDIATE.
func OpenTaskStore(dataDir string) (*TaskStore, error) {
	absData := AbsPath(dataDir)
	if err := os.MkdirAll(absData, 0o755); err != nil {
		return nil, err
	}
	dbPath := filepath.Join(absData, FileTasksDB)
	dsn := "file:" + filepath.ToSlash(dbPath) + "?_pragma=busy_timeout(30000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &TaskStore{dataDir: absData, dbPath: dbPath, db: db, metricsCache: map[string]metricsCacheEntry{}, mediaTimes: mediatime.NewResolver(absData)}
	if err := s.initSchema(context.Background()); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the database.
func (s *TaskStore) Close() error {
	if s.db != nil {
		return s.db.Close()
	}
	return nil
}

// StoreKey returns the resolved tasks.db path used by recovery idempotency.
func (s *TaskStore) StoreKey() string {
	if resolved, err := filepath.EvalSymlinks(s.dbPath); err == nil {
		return resolved
	}
	return s.dbPath
}

// DataDir returns the data directory.
func (s *TaskStore) DataDir() string { return s.dataDir }

// DB returns the underlying sql.DB (tests / wiring only).
func (s *TaskStore) DB() *sql.DB { return s.db }

// withConn runs fn on a dedicated connection.
func (s *TaskStore) withConn(ctx context.Context, fn func(*sql.Conn) error) error {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys=ON"); err != nil {
		return err
	}
	return fn(conn)
}

// withRead runs fn on a connection without a transaction (Python connection()
// commits on exit; reads don't need BEGIN).
func (s *TaskStore) withRead(ctx context.Context, fn func(*sql.Conn) error) error {
	return s.withConn(ctx, fn)
}

// withImmediate runs fn inside BEGIN IMMEDIATE ... COMMIT, mirroring Python's
// schema/migration transaction and single-writer serialization.
func (s *TaskStore) withImmediate(ctx context.Context, fn func(*sql.Conn) error) error {
	return s.withConn(ctx, func(conn *sql.Conn) error {
		if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
			return err
		}
		if err := fn(conn); err != nil {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
			return err
		}
		if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
			return err
		}
		return nil
	})
}

func (s *TaskStore) bumpGeneration() {
	s.revision.Add(1)
	s.metricsMu.Lock()
	s.metricsCache = map[string]metricsCacheEntry{}
	s.metricsMu.Unlock()
}

func (s *TaskStore) initSchema(ctx context.Context) error {
	return s.withConn(ctx, func(conn *sql.Conn) error {
		if _, err := conn.ExecContext(ctx, "PRAGMA journal_mode=WAL"); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys=ON"); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
			return err
		}
		rollback := func(err error) error {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
			return err
		}
		stmts := []string{
			`CREATE TABLE IF NOT EXISTS task_store_meta (key TEXT PRIMARY KEY, value TEXT)`,
			`CREATE TABLE IF NOT EXISTS tasks (id TEXT PRIMARY KEY, created_at TEXT NOT NULL, payload TEXT NOT NULL)`,
		}
		for _, stmt := range stmts {
			if _, err := conn.ExecContext(ctx, stmt); err != nil {
				return rollback(err)
			}
		}
		columns, err := tableColumns(ctx, conn, "tasks")
		if err != nil {
			return rollback(err)
		}
		if !columns["summary"] {
			if _, err := conn.ExecContext(ctx, "ALTER TABLE tasks ADD COLUMN summary TEXT NOT NULL DEFAULT ''"); err != nil {
				return rollback(err)
			}
		}
		if !columns["status"] {
			if _, err := conn.ExecContext(ctx, "ALTER TABLE tasks ADD COLUMN status TEXT NOT NULL DEFAULT ''"); err != nil {
				return rollback(err)
			}
		}
		if !columns["group_key"] {
			if _, err := conn.ExecContext(ctx, "ALTER TABLE tasks ADD COLUMN group_key TEXT NOT NULL DEFAULT ''"); err != nil {
				return rollback(err)
			}
		}
		more := []string{
			`CREATE TABLE IF NOT EXISTS task_logs (id TEXT PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE, lines TEXT NOT NULL)`,
			`CREATE INDEX IF NOT EXISTS tasks_created ON tasks(created_at DESC, id)`,
			`CREATE INDEX IF NOT EXISTS tasks_status ON tasks(status, created_at, id)`,
			`CREATE TABLE IF NOT EXISTS library_films (id TEXT PRIMARY KEY, summary TEXT NOT NULL, payload TEXT NOT NULL)`,
			`CREATE TABLE IF NOT EXISTS film_added (
				film_key TEXT PRIMARY KEY,
				added_at TEXT NOT NULL DEFAULT '',
				source TEXT NOT NULL DEFAULT '',
				first_id TEXT NOT NULL DEFAULT ''
			)`,
			`CREATE TABLE IF NOT EXISTS film_collection (
				film_key TEXT PRIMARY KEY,
				manual_state TEXT NOT NULL DEFAULT '',
				auto_state TEXT NOT NULL DEFAULT '',
				auto_rule TEXT NOT NULL DEFAULT '',
				auto_reason TEXT NOT NULL DEFAULT '',
				auto_confidence REAL,
				auto_at TEXT NOT NULL DEFAULT '',
				manual_at TEXT NOT NULL DEFAULT '',
				updated_at TEXT NOT NULL DEFAULT ''
			)`,
		}
		for _, stmt := range more {
			if _, err := conn.ExecContext(ctx, stmt); err != nil {
				return rollback(err)
			}
		}
		if err := s.migrateJSONImportTx(ctx, conn); err != nil {
			return rollback(err)
		}
		if err := s.rewriteEmptySummariesTx(ctx, conn); err != nil {
			return rollback(err)
		}
		if err := s.migrateLibraryFilmsTx(ctx, conn); err != nil {
			return rollback(err)
		}
		if err := s.migrateFilmAddedTx(ctx, conn); err != nil {
			return rollback(err)
		}
		if err := s.migrateDurableMediaTimesTx(ctx, conn); err != nil {
			return rollback(err)
		}
		indexes := []string{
			`CREATE UNIQUE INDEX IF NOT EXISTS tasks_external_ref ON tasks(json_extract(payload,'$.external_ref'))
				WHERE json_extract(payload,'$.external_ref') IS NOT NULL AND json_extract(payload,'$.external_ref') != ''`,
			`CREATE INDEX IF NOT EXISTS tasks_selection ON tasks(
				created_at DESC, id, status,
				json_extract(summary,'$.task_type'),
				coalesce(json_extract(summary,'$.image_retry_running'),0),
				coalesce(json_extract(summary,'$.google_cover_search_running'),0))`,
			`CREATE INDEX IF NOT EXISTS tasks_active_flags ON tasks(id)
				WHERE coalesce(json_extract(summary,'$.image_retry_running'),0)=1
				OR coalesce(json_extract(summary,'$.google_cover_search_running'),0)=1`,
		}
		for _, stmt := range indexes {
			if _, err := conn.ExecContext(ctx, stmt); err != nil {
				return rollback(err)
			}
		}
		if err := s.migrateSourcesTx(ctx, conn); err != nil {
			return rollback(err)
		}
		if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
			return err
		}
		s.bumpGeneration()
		return nil
	})
}

func tableColumns(ctx context.Context, conn *sql.Conn, table string) (map[string]bool, error) {
	rows, err := conn.QueryContext(ctx, "PRAGMA table_info("+table+")")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt any
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return nil, err
		}
		cols[name] = true
	}
	return cols, rows.Err()
}

func (s *TaskStore) metaHas(ctx context.Context, conn *sql.Conn, key string) (bool, error) {
	var one int
	err := conn.QueryRowContext(ctx, "SELECT 1 FROM task_store_meta WHERE key=?", key).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *TaskStore) metaSet(ctx context.Context, conn *sql.Conn, key, value string) error {
	_, err := conn.ExecContext(ctx, "INSERT OR REPLACE INTO task_store_meta VALUES(?,?)", key, value)
	return err
}

func (s *TaskStore) migrateJSONImportTx(ctx context.Context, conn *sql.Conn) error {
	has, err := s.metaHas(ctx, conn, "json_imported")
	if err != nil {
		return err
	}
	if has {
		return nil
	}
	tasksFile := filepath.Join(s.dataDir, FileTasksJSON)
	var count int
	if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM tasks").Scan(&count); err != nil {
		return err
	}
	if count == 0 {
		raw, readErr := os.ReadFile(tasksFile)
		if readErr == nil {
			var items []any
			if err := json.Unmarshal(raw, &items); err != nil {
				return fmt.Errorf("tasks.json 格式无效，已停止数据库迁移")
			}
			seen := map[string]bool{}
			parsed := make([]Task, 0, len(items))
			for _, entry := range items {
				item, ok := entry.(map[string]any)
				if !ok {
					return fmt.Errorf("tasks.json 格式无效，已停止数据库迁移")
				}
				id := rawString(item, "id")
				if id == "" {
					return fmt.Errorf("tasks.json 格式无效，已停止数据库迁移")
				}
				if seen[id] {
					return fmt.Errorf("tasks.json 有重复任务 ID，已停止数据库迁移")
				}
				seen[id] = true
				parsed = append(parsed, Task(item))
			}
			if len(parsed) > 0 {
				backup := filepath.Join(s.dataDir, DirTasksDBBackupName)
				if _, statErr := os.Stat(backup); errors.Is(statErr, os.ErrNotExist) {
					f, createErr := os.OpenFile(backup, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
					if createErr != nil && !errors.Is(createErr, os.ErrExist) {
						return createErr
					}
					if createErr == nil {
						if _, writeErr := f.Write(raw); writeErr != nil {
							_ = f.Close()
							return writeErr
						}
						if syncErr := f.Sync(); syncErr != nil {
							_ = f.Close()
							return syncErr
						}
						if closeErr := f.Close(); closeErr != nil {
							return closeErr
						}
					}
				}
				for _, item := range parsed {
					if err := s.writeTaskTx(ctx, conn, item); err != nil {
						return err
					}
				}
			}
		} else if !errors.Is(readErr, os.ErrNotExist) {
			return readErr
		}
	}
	return s.metaSet(ctx, conn, "json_imported", "1")
}

func (s *TaskStore) rewriteEmptySummariesTx(ctx context.Context, conn *sql.Conn) error {
	rows, err := conn.QueryContext(ctx, "SELECT payload FROM tasks WHERE summary=''")
	if err != nil {
		return err
	}
	payloads := make([]string, 0)
	for rows.Next() {
		var payload string
		if err := rows.Scan(&payload); err != nil {
			rows.Close()
			return err
		}
		payloads = append(payloads, payload)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, payload := range payloads {
		item, err := jsonUnmarshalNumber([]byte(payload))
		if err != nil {
			return err
		}
		if err := s.writeTaskTx(ctx, conn, Task(item)); err != nil {
			return err
		}
	}
	return nil
}

func (s *TaskStore) migrateLibraryFilmsTx(ctx context.Context, conn *sql.Conn) error {
	has, err := s.metaHas(ctx, conn, "library_films_imported")
	if err != nil || has {
		return err
	}
	stmts := []string{
		`INSERT OR IGNORE INTO library_films SELECT id,summary,payload FROM tasks
			WHERE status='succeeded' AND coalesce(json_extract(payload,'$.task_type'),'scrape')!='scan'
			AND (json_extract(summary,'$.progress.output.save_dir')!='' OR json_extract(summary,'$.title')!=''
				OR json_extract(summary,'$.cover_count')>0 OR json_extract(summary,'$.fanart_count')>0)`,
		`INSERT INTO task_store_meta VALUES('library_films_imported','1')`,
	}
	for _, stmt := range stmts {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return s.touchLibraryTx(ctx, conn)
}

func (s *TaskStore) migrateFilmAddedTx(ctx context.Context, conn *sql.Conn) error {
	has, err := s.metaHas(ctx, conn, "film_added_v1")
	if err != nil || has {
		return err
	}
	type plan struct {
		addedAt string
		firstID string
		hasTime bool
		ts      float64
	}
	plans := map[string]*plan{}
	rows, err := conn.QueryContext(ctx, "SELECT id,summary,payload FROM library_films")
	if err != nil {
		return err
	}
	type filmRow struct {
		id      string
		summary map[string]any
		payload map[string]any
	}
	var films []filmRow
	for rows.Next() {
		var id, summaryText, payloadText string
		if err := rows.Scan(&id, &summaryText, &payloadText); err != nil {
			rows.Close()
			return err
		}
		summary, _ := jsonUnmarshalNumber([]byte(summaryText))
		payload, _ := jsonUnmarshalNumber([]byte(payloadText))
		films = append(films, filmRow{id: id, summary: summary, payload: payload})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, film := range films {
		keys := filmKeys(Task(film.payload))
		if len(keys) == 0 {
			keys = filmKeys(Task(film.summary))
		}
		for _, key := range keys {
			p := plans[key]
			if p == nil {
				p = &plan{}
				plans[key] = p
			}
			status := rawString(film.summary, "status")
			taskType := rawString(film.summary, "task_type")
			finished := rawString(film.summary, "finished_at")
			if ts, ok := ParseTimestamp(finished); ok && status == "succeeded" && (taskType == "" || taskType == "scrape") {
				if !p.hasTime || ts < p.ts {
					p.hasTime = true
					p.ts = ts
					p.addedAt = finished
					p.firstID = film.id
				}
			}
		}
	}
	for key, p := range plans {
		source := "migration-unknown"
		if p.hasTime {
			source = "migration"
		}
		_, err := conn.ExecContext(ctx, `INSERT INTO film_added(film_key,added_at,source,first_id) VALUES(?,?,?,?)
			ON CONFLICT(film_key) DO UPDATE SET added_at=excluded.added_at, source=excluded.source, first_id=excluded.first_id`,
			key, p.addedAt, source, p.firstID)
		if err != nil {
			return err
		}
	}
	for _, film := range films {
		keys := filmKeys(Task(film.payload))
		if len(keys) == 0 {
			keys = filmKeys(Task(film.summary))
		}
		if len(keys) == 0 {
			continue
		}
		addedAt := ""
		for _, key := range keys {
			if p := plans[key]; p != nil && p.hasTime {
				addedAt = p.addedAt
				break
			}
		}
		current := rawString(film.summary, "added_at")
		if current == addedAt {
			continue
		}
		if addedAt != "" {
			film.summary["added_at"] = addedAt
		} else {
			delete(film.summary, "added_at")
		}
		encoded, err := DumpJSON(film.summary)
		if err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, "UPDATE library_films SET summary=? WHERE id=?", encoded, film.id); err != nil {
			return err
		}
	}
	if err := s.touchLibraryTx(ctx, conn); err != nil {
		return err
	}
	return s.metaSet(ctx, conn, "film_added_v1", "1")
}

// migrateDurableMediaTimesTx backfills the stable original-creation-time store
// (media_creation_time.sqlite3) once: repair-ledger original times still present
// in video-repair.sqlite3 are copied as authoritative originals, and every
// library film's earliest record time (summary added_at/created_at and
// film_added) is recorded as a first-seen cap. Legacy repaired films whose
// repair ledger was already cleared (e.g. HMN-446/JUR-769) therefore keep their
// original library position without touching media files or re-running repair.
func (s *TaskStore) migrateDurableMediaTimesTx(ctx context.Context, conn *sql.Conn) error {
	has, err := s.metaHas(ctx, conn, "durable_media_times_v1")
	if err != nil || has {
		return err
	}
	records := make([]mediatime.FirstSeenRecord, 0)
	rows, err := conn.QueryContext(ctx, "SELECT id,summary,payload FROM library_films ORDER BY id")
	if err != nil {
		return err
	}
	type filmRow struct {
		id      string
		summary map[string]any
		payload map[string]any
	}
	films := make([]filmRow, 0)
	for rows.Next() {
		var id, summaryText, payloadText string
		if err := rows.Scan(&id, &summaryText, &payloadText); err != nil {
			rows.Close()
			return err
		}
		summary, _ := jsonUnmarshalNumber([]byte(summaryText))
		payload, _ := jsonUnmarshalNumber([]byte(payloadText))
		films = append(films, filmRow{id: id, summary: summary, payload: payload})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	filmAdded := map[string]string{}
	addedRows, err := conn.QueryContext(ctx, "SELECT film_key,added_at FROM film_added")
	if err != nil {
		return err
	}
	for addedRows.Next() {
		var key, addedAt string
		if err := addedRows.Scan(&key, &addedAt); err != nil {
			addedRows.Close()
			return err
		}
		if addedAt != "" {
			filmAdded[key] = addedAt
		}
	}
	addedRows.Close()
	if err := addedRows.Err(); err != nil {
		return err
	}
	for _, film := range films {
		ids := []string{film.id}
		if id := rawString(film.summary, "id"); id != "" {
			ids = append(ids, id)
		}
		if id := rawString(film.payload, "id"); id != "" {
			ids = append(ids, id)
		}
		paths := UniqueStrings(append(recordVideoPaths(film.summary), recordVideoPaths(film.payload)...))
		keySet := append(filmKeys(Task(film.summary)), filmKeys(Task(film.payload))...)
		for _, pathValue := range paths {
			keySet = append(keySet, "file:"+NormalizePath(pathValue))
		}
		timeCandidates := []string{
			rawString(film.summary, "added_at"),
			rawString(film.summary, "created_at"),
			rawString(film.summary, "finished_at"),
		}
		for _, key := range UniqueStrings(keySet) {
			if addedAt := filmAdded[key]; addedAt != "" {
				timeCandidates = append(timeCandidates, addedAt)
			}
		}
		best := earliestTimestampNano(timeCandidates...)
		if best <= 0 {
			continue
		}
		records = append(records, mediatime.FirstSeenRecord{
			IDs: ids, Paths: paths, TimeNS: best,
		})
	}
	if err := mediatime.BackfillDurableTimes(s.dataDir, records); err != nil {
		return err
	}
	return s.metaSet(ctx, conn, "durable_media_times_v1", "1")
}

func recordVideoPaths(record map[string]any) []string {
	if record == nil {
		return nil
	}
	out := make([]string, 0, 4)
	seen := map[string]bool{}
	add := func(value string, requireVideo bool) {
		value = strings.TrimSpace(value)
		if value == "" {
			return
		}
		if requireVideo && !VideoExtensions[strings.ToLower(path.Ext(value))] {
			return
		}
		key := NormalizePath(value)
		if key == "" || seen[key] {
			return
		}
		seen[key] = true
		out = append(out, value)
	}
	inputDirectory := rawString(record, "input_directory")
	fileName := rawString(record, "file_name")
	add(inputDirectory, true)
	saveDir := ""
	if progress := MapValue(record["progress"]); progress != nil {
		if output := MapValue(progress["output"]); output != nil {
			saveDir = rawString(output, "save_dir")
		}
	}
	if saveDir != "" && fileName != "" {
		add(filepath.Join(saveDir, fileName), true)
	}
	if inputDirectory != "" && fileName != "" && !VideoExtensions[strings.ToLower(path.Ext(inputDirectory))] {
		add(filepath.Join(inputDirectory, fileName), true)
	}
	if organizer := MapValue(record["file_organizer"]); organizer != nil {
		for _, value := range ToStrings(organizer["organized_files"]) {
			add(value, true)
		}
		for _, value := range ToStrings(organizer["original_files"]) {
			add(value, true)
		}
	}
	for _, value := range ToStrings(record["input_files"]) {
		add(value, true)
	}
	return out
}

func (s *TaskStore) migrateSourcesTx(ctx context.Context, conn *sql.Conn) error {
	has, err := s.metaHas(ctx, conn, "sources_migrated")
	if err != nil || has {
		return err
	}
	store := NewDataStore(s.dataDir)
	sources := map[string]string{}
	if list, err := store.ListAutoScrapeSchedules(); err == nil {
		for _, schedule := range list {
			for _, run := range schedule.Runs {
				for _, id := range run.TaskIDs {
					if id != "" {
						sources[id] = "schedule"
					}
				}
			}
		}
	}
	if raw := asRawMap(store.ReadJSONFallback(FileAutoScrapeHistory, map[string]any{})); raw != nil {
		for _, entry := range raw {
			entryMap := asRawMap(entry)
			if entryMap == nil {
				continue
			}
			for _, id := range ToStrings(entryMap["task_ids"]) {
				if id != "" {
					sources[id] = "download"
				}
			}
		}
	}
	rows, err := conn.QueryContext(ctx, `SELECT id,payload,summary FROM tasks WHERE json_extract(summary,'$.source') IS NULL`)
	if err != nil {
		return err
	}
	type row struct{ id, payload, summary string }
	var pending []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.payload, &r.summary); err != nil {
			rows.Close()
			return err
		}
		pending = append(pending, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, item := range pending {
		payload, _ := jsonUnmarshalNumber([]byte(item.payload))
		summary, _ := jsonUnmarshalNumber([]byte(item.summary))
		if payload == nil {
			payload = map[string]any{}
		}
		if summary == nil {
			summary = map[string]any{}
		}
		source := sources[item.id]
		if source == "" {
			source = "manual"
		}
		payload["source"] = source
		summary["source"] = source
		pEnc, err := DumpJSON(payload)
		if err != nil {
			return err
		}
		sEnc, err := DumpJSON(summary)
		if err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, "UPDATE tasks SET payload=?,summary=? WHERE id=?", pEnc, sEnc, item.id); err != nil {
			return err
		}
	}
	return s.metaSet(ctx, conn, "sources_migrated", "1")
}

func (s *TaskStore) touchLibraryTx(ctx context.Context, conn *sql.Conn) error {
	if _, err := conn.ExecContext(ctx, "INSERT OR IGNORE INTO task_store_meta VALUES(?,?)", "library_revision_v1", "0"); err != nil {
		return err
	}
	_, err := conn.ExecContext(ctx, "UPDATE task_store_meta SET value=CAST(value AS INTEGER)+1 WHERE key=?", "library_revision_v1")
	return err
}

// filmKeys mirrors task_store.film_keys.
func filmKeys(item Task) []string {
	progress := MapValue(item["progress"])
	organizer := MapValue(item["file_organizer"])
	raw := make([]string, 0)
	if organizer != nil {
		raw = append(raw, ToStrings(organizer["organized_files"])...)
	}
	raw = append(raw, ToStrings(item["input_files"])...)
	if organizer != nil {
		raw = append(raw, ToStrings(organizer["original_files"])...)
	}
	raw = append(raw, item.String("input_directory"))
	keys := make([]string, 0)
	for _, value := range raw {
		normalized := NormalizePath(value)
		if normalized == "" {
			continue
		}
		if VideoExtensions[strings.ToLower(path.Ext(normalized))] {
			keys = append(keys, "file:"+normalized)
		}
	}
	if len(keys) == 0 && progress != nil {
		output := MapValue(progress["output"])
		metadata := MapValue(progress["metadata"])
		folder := ""
		if output != nil {
			folder = NormalizePath(rawString(output, "save_dir"))
		}
		identifier := ""
		if metadata != nil {
			identifier = strings.ToUpper(strings.TrimSpace(rawString(metadata, "dvdid")))
		}
		if folder != "" && identifier != "" {
			keys = append(keys, "film:"+folder+"|"+identifier)
		}
	}
	return UniqueStrings(keys)
}

func recordAddedAt(ctx context.Context, conn *sql.Conn, item Task, keys []string, observe bool) (string, error) {
	if len(keys) == 0 {
		return "", nil
	}
	stored := make([]string, 0)
	for _, key := range keys {
		rows, err := conn.QueryContext(ctx, "SELECT added_at FROM film_added WHERE film_key=?", key)
		if err != nil {
			return "", err
		}
		for rows.Next() {
			var value string
			if err := rows.Scan(&value); err != nil {
				rows.Close()
				return "", err
			}
			stored = append(stored, value)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return "", err
		}
	}
	if len(stored) > 0 {
		best := ""
		bestTS := 0.0
		found := false
		for _, value := range stored {
			if value == "" {
				continue
			}
			ts, ok := ParseTimestamp(value)
			if !ok {
				continue
			}
			if !found || ts < bestTS {
				found = true
				bestTS = ts
				best = value
			}
		}
		if found {
			return best, nil
		}
		return "", nil
	}
	status := item.Status()
	taskType := item.String("task_type")
	if !observe && (status != TaskSucceeded || (taskType != "" && taskType != "scrape")) {
		return "", nil
	}
	addedAt := item.String("finished_at")
	source := "scrape"
	if observe {
		addedAt = NowISO()
		source = "discovery"
	}
	if _, ok := ParseTimestamp(addedAt); !ok {
		return "", nil
	}
	for _, key := range keys {
		if _, err := conn.ExecContext(ctx, `INSERT OR IGNORE INTO film_added(film_key,added_at,source,first_id) VALUES(?,?,?,?)`,
			key, addedAt, source, item.ID()); err != nil {
			return "", err
		}
	}
	return addedAt, nil
}

// existingArtworkVersionTx reads the explicit artwork revision already stored
// on the tasks and library_films rows for id (summary + payload).
func existingArtworkVersionTx(ctx context.Context, conn *sql.Conn, id string) string {
	values := make([]string, 0, 4)
	collect := func(query string) {
		rows, err := conn.QueryContext(ctx, query, id)
		if err != nil {
			return
		}
		defer rows.Close()
		for rows.Next() {
			var summaryAV, payloadAV sql.NullString
			if err := rows.Scan(&summaryAV, &payloadAV); err != nil {
				return
			}
			if summaryAV.String != "" {
				values = append(values, summaryAV.String)
			}
			if payloadAV.String != "" {
				values = append(values, payloadAV.String)
			}
		}
	}
	collect(`SELECT coalesce(json_extract(summary,'$.artwork_version'),''),
		coalesce(json_extract(payload,'$.artwork_version'),'') FROM tasks WHERE id=?`)
	collect(`SELECT coalesce(json_extract(summary,'$.artwork_version'),''),
		coalesce(json_extract(payload,'$.artwork_version'),'') FROM library_films WHERE id=?`)
	return latestTimestamp(values)
}

func (s *TaskStore) writeTaskTx(ctx context.Context, conn *sql.Conn, item Task) error {
	taskID := item.ID()
	if taskID == "" {
		return errors.New("task id is required")
	}
	summary := SummaryForStorage(item)
	payload := map[string]any{}
	for k, v := range item {
		if k == "log_tail" || k == "list_summary" {
			continue
		}
		payload[k] = v
	}
	// L-5: a preview generated inside the task touches artwork_version on the
	// tasks/library_films rows after this in-memory task map was snapshotted.
	// Preserve that explicit revision when the final task write omits it so the
	// preview URL/version does not fall back to empty or jump twice. When the
	// preserved revision was written after the task's own finished_at (the
	// post-completion preview step), keep updated_at at the revision stamp so
	// the canonical picker (max of artwork_version and terminal updated_at)
	// stays stable instead of moving again on final persistence.
	existingAV := existingArtworkVersionTx(ctx, conn, taskID)
	incomingAV := rawString(payload, "artwork_version")
	if incomingAV == "" {
		incomingAV = rawString(summary, "artwork_version")
	}
	if mergedAV := latestTimestamp([]string{incomingAV, existingAV}); mergedAV != "" {
		payload["artwork_version"] = mergedAV
		summary["artwork_version"] = mergedAV
		if mergedAV != incomingAV {
			finished := rawString(payload, "finished_at")
			if finished == "" {
				finished = rawString(summary, "finished_at")
			}
			if mergedTS, okM := ParseTimestamp(mergedAV); okM {
				if finishedTS, okF := ParseTimestamp(finished); !okF || mergedTS > finishedTS {
					payload["updated_at"] = mergedAV
					summary["updated_at"] = mergedAV
				}
			}
		}
	}
	output := ""
	if progress := MapValue(summary["progress"]); progress != nil {
		if out := MapValue(progress["output"]); out != nil {
			output = rawString(out, "save_dir")
		}
	}
	taskType := item.String("task_type")
	if output != "" && item.Status() == TaskSucceeded && taskTypeOrDefault(taskType) != "scan" {
		payload["fanart_count"] = summary["fanart_count"]
	}
	var keys []string
	if item.Status() == TaskSucceeded {
		keys = filmKeys(item)
	}
	if len(keys) > 0 {
		addedAt, err := recordAddedAt(ctx, conn, item, keys, false)
		if err != nil {
			return err
		}
		summary["added_at"] = addedAt
	}
	group := ""
	if output != "" {
		group = "output:" + strings.ToLower(output)
	} else {
		input := item.String("input_directory")
		if input == "" {
			input = taskID
		}
		group = "input:" + strings.ToLower(input)
	}
	payloadJSON, err := DumpJSON(payload)
	if err != nil {
		return err
	}
	summaryJSON, err := DumpJSON(summary)
	if err != nil {
		return err
	}
	createdAt := item.String("created_at")
	if _, err := conn.ExecContext(ctx, `INSERT INTO tasks(id, created_at, payload, summary, status, group_key)
		VALUES(?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET
		created_at=excluded.created_at, payload=excluded.payload, summary=excluded.summary,
		status=excluded.status, group_key=excluded.group_key`,
		taskID, createdAt, payloadJSON, summaryJSON, item.Status(), group); err != nil {
		return err
	}
	logsJSON, err := DumpJSON(logLinesForStorage(item))
	if err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO task_logs(id, lines) VALUES(?,?) ON CONFLICT(id) DO UPDATE SET lines=excluded.lines`,
		taskID, logsJSON); err != nil {
		return err
	}
	if item.Status() == TaskSucceeded && taskTypeOrDefault(taskType) != "scan" {
		title := rawString(summary, "title")
		coverCount := anyInt(summary["cover_count"])
		fanartCount := anyInt(summary["fanart_count"])
		if output != "" || title != "" || coverCount > 0 || fanartCount > 0 {
			if _, err := conn.ExecContext(ctx, "INSERT OR REPLACE INTO library_films VALUES (?, ?, ?)",
				taskID, summaryJSON, payloadJSON); err != nil {
				return err
			}
			if err := s.touchLibraryTx(ctx, conn); err != nil {
				return err
			}
		}
	}
	return nil
}

func taskTypeOrDefault(taskType string) string {
	if taskType == "" {
		return "scrape"
	}
	return taskType
}

func logLinesForStorage(item Task) []any {
	value, ok := item["log_tail"]
	if !ok || value == nil {
		return []any{}
	}
	switch list := value.(type) {
	case []string:
		return interfaceSlice(list)
	case []any:
		out := make([]any, len(list))
		for i, v := range list {
			out[i] = fmt.Sprint(v)
		}
		return out
	default:
		return interfaceSlice(ToStrings(value))
	}
}

func decodeLogLines(raw string) []any {
	if strings.TrimSpace(raw) == "" {
		return []any{}
	}
	var list []any
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return []any{}
	}
	if list == nil {
		return []any{}
	}
	return list
}

func (s *TaskStore) Upsert(ctx context.Context, task Task) error {
	if err := s.withImmediate(ctx, func(conn *sql.Conn) error {
		return s.writeTaskTx(ctx, conn, task)
	}); err != nil {
		return err
	}
	s.bumpGeneration()
	return nil
}

// statusAllowed reports whether status is one of allowed (empty slice = any).
func statusAllowed(status string, allowed []string) bool {
	if len(allowed) == 0 {
		return true
	}
	for _, candidate := range allowed {
		if candidate == status {
			return true
		}
	}
	return false
}

// taskStatusTx reads the current persisted status of id inside conn. missing is
// true when the row no longer exists (deleted).
func taskStatusTx(ctx context.Context, conn *sql.Conn, id string) (status string, missing bool, err error) {
	err = conn.QueryRowContext(ctx, "SELECT status FROM tasks WHERE id=?", id).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", true, nil
	}
	if err != nil {
		return "", false, err
	}
	return status, false, nil
}

// UpsertIfStatus writes task only when its persisted row still exists and its
// current status is in allowedStatuses (empty allows any existing status). It
// never re-inserts a deleted row. This backs status transitions and progress
// writes that must not overwrite a concurrent cancellation/deletion (271 01/03).
func (s *TaskStore) UpsertIfStatus(ctx context.Context, task Task, allowedStatuses ...string) (bool, error) {
	if task == nil || task.ID() == "" {
		return false, errors.New("task id is required")
	}
	applied := false
	err := s.withImmediate(ctx, func(conn *sql.Conn) error {
		status, missing, err := taskStatusTx(ctx, conn, task.ID())
		if err != nil || missing || !statusAllowed(status, allowedStatuses) {
			return err
		}
		if err := s.writeTaskTx(ctx, conn, task); err != nil {
			return err
		}
		applied = true
		return nil
	})
	if err != nil {
		return false, err
	}
	if applied {
		s.bumpGeneration()
	}
	return applied, nil
}

// CommitBatch atomically writes parent and children in one IMMEDIATE
// transaction only when the parent row still exists with one of
// allowedParentStatuses. A cancelled/deleted parent or any write failure rolls
// the whole batch back, so a scan/gap parent can never report success while its
// children are missing and a cancelled parent can never be revived (271 01/02).
func (s *TaskStore) CommitBatch(ctx context.Context, parent Task, children []Task, allowedParentStatuses ...string) (bool, error) {
	if parent == nil || parent.ID() == "" {
		return false, errors.New("task id is required")
	}
	committed := false
	err := s.withImmediate(ctx, func(conn *sql.Conn) error {
		status, missing, err := taskStatusTx(ctx, conn, parent.ID())
		if err != nil || missing || !statusAllowed(status, allowedParentStatuses) {
			return err
		}
		if err := s.writeTaskTx(ctx, conn, parent); err != nil {
			return err
		}
		for _, child := range children {
			if child == nil {
				return errors.New("task id is required")
			}
			if err := s.writeTaskTx(ctx, conn, child); err != nil {
				return err
			}
		}
		committed = true
		return nil
	})
	if err != nil {
		return false, err
	}
	if committed {
		s.bumpGeneration()
	}
	return committed, nil
}

func (s *TaskStore) UpsertMany(ctx context.Context, tasks []Task) error {
	if err := s.withImmediate(ctx, func(conn *sql.Conn) error {
		for _, task := range tasks {
			if task == nil {
				return errors.New("task id is required")
			}
			if err := s.writeTaskTx(ctx, conn, task); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	s.bumpGeneration()
	return nil
}

// Replace mirrors task_store.replace (DELETE FROM tasks then write items).
func (s *TaskStore) Replace(ctx context.Context, tasks []Task) error {
	if err := s.withImmediate(ctx, func(conn *sql.Conn) error {
		if _, err := conn.ExecContext(ctx, "DELETE FROM tasks"); err != nil {
			return err
		}
		for _, task := range tasks {
			if err := s.writeTaskTx(ctx, conn, task); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	s.bumpGeneration()
	return nil
}

func (s *TaskStore) loadTasks(ctx context.Context, ids []string, withLogs bool) ([]Task, error) {
	if ids != nil && len(ids) == 0 {
		return []Task{}, nil
	}
	var out []Task
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		var query string
		var params []any
		if withLogs {
			query = `SELECT t.payload,l.lines FROM tasks t LEFT JOIN task_logs l ON l.id=t.id`
		} else {
			query = `SELECT t.payload FROM tasks t`
		}
		if ids != nil {
			query += " WHERE t.id IN (" + placeholders(len(ids)) + ")"
			for _, id := range ids {
				params = append(params, id)
			}
		}
		query += " ORDER BY t.created_at,t.id"
		rows, err := conn.QueryContext(ctx, query, params...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var payloadText string
			var linesText sql.NullString
			if withLogs {
				if err := rows.Scan(&payloadText, &linesText); err != nil {
					return err
				}
			} else {
				if err := rows.Scan(&payloadText); err != nil {
					return err
				}
			}
			taskMap, err := jsonUnmarshalNumber([]byte(payloadText))
			if err != nil {
				return err
			}
			task := Task(taskMap)
			if withLogs {
				task["log_tail"] = decodeLogLines(linesText.String)
			}
			out = append(out, task)
		}
		return rows.Err()
	})
	if out == nil {
		out = []Task{}
	}
	return out, err
}

func placeholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.TrimRight(strings.Repeat("?,", n), ",")
}

func (s *TaskStore) Load(ctx context.Context, ids []string, logs bool) ([]Task, error) {
	return s.loadTasks(ctx, ids, logs)
}

func (s *TaskStore) Record(ctx context.Context, id string, logs bool) (Task, error) {
	items, err := s.loadTasks(ctx, []string{id}, logs)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, nil
	}
	return items[0], nil
}

// FindByExternalRef returns every persisted task whose payload carries the
// given stable external_ref, across all statuses (queued/running/completed/
// failed/cancelled). It backs at-most-once reconciliation for external
// schedulers without depending on the active-only task paths.
func (s *TaskStore) FindByExternalRef(ctx context.Context, ref string) ([]Task, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" || s == nil {
		return []Task{}, nil
	}
	var ids []string
	if err := s.withRead(ctx, func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx,
			`SELECT id FROM tasks WHERE json_extract(payload,'$.external_ref') = ? ORDER BY created_at, id`, ref)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return rows.Err()
	}); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return []Task{}, nil
	}
	return s.Load(ctx, ids, false)
}

func (s *TaskStore) Delete(ctx context.Context, id string) (bool, error) {
	var changed int64
	if err := s.withImmediate(ctx, func(conn *sql.Conn) error {
		res, err := conn.ExecContext(ctx, "DELETE FROM tasks WHERE id=?", id)
		if err != nil {
			return err
		}
		changed, err = res.RowsAffected()
		return err
	}); err != nil {
		return false, err
	}
	if changed > 0 {
		s.bumpGeneration()
	}
	return changed > 0, nil
}

// PendingPreviewRecovery lists tasks whose scrape result was recovered after a
// restart and whose post-scrape preview still needs to be scheduled. The app
// startup hook consumes and clears these rows (M-1).
func (s *TaskStore) PendingPreviewRecovery(ctx context.Context) ([]Task, error) {
	var out []Task
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, `SELECT t.payload,l.lines FROM tasks t LEFT JOIN task_logs l ON l.id=t.id
			WHERE json_extract(t.payload,'$.preview_recovery_pending')=1 ORDER BY t.created_at,t.id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var payloadText string
			var linesText sql.NullString
			if err := rows.Scan(&payloadText, &linesText); err != nil {
				return err
			}
			taskMap, err := jsonUnmarshalNumber([]byte(payloadText))
			if err != nil {
				return err
			}
			task := Task(taskMap)
			task["log_tail"] = decodeLogLines(linesText.String)
			out = append(out, task)
		}
		return rows.Err()
	})
	if out == nil {
		out = []Task{}
	}
	return out, err
}

// ClearPreviewRecoveryPending removes the startup preview-recovery marker.
func (s *TaskStore) ClearPreviewRecoveryPending(ctx context.Context, taskID string) error {
	taskID = strings.TrimSpace(taskID)
	if s == nil || taskID == "" {
		return nil
	}
	changed := false
	err := s.withImmediate(ctx, func(conn *sql.Conn) error {
		res, err := conn.ExecContext(ctx, `UPDATE tasks SET
			payload=json_remove(payload,'$.preview_recovery_pending'),
			summary=json_remove(summary,'$.preview_recovery_pending')
			WHERE id=?`, taskID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			changed = true
		}
		return nil
	})
	if err == nil && changed {
		s.bumpGeneration()
	}
	return err
}

// Recoverable mirrors task_store.recoverable.
func (s *TaskStore) Recoverable(ctx context.Context) ([]Task, error) {
	var out []Task
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, `SELECT t.payload,l.lines FROM tasks t LEFT JOIN task_logs l ON l.id=t.id
			WHERE t.status IN ('queued','running') OR json_extract(t.payload,'$.image_retry_running')=1
			OR json_extract(t.payload,'$.google_cover_search_running')=1 ORDER BY t.created_at,t.id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var payloadText string
			var linesText sql.NullString
			if err := rows.Scan(&payloadText, &linesText); err != nil {
				return err
			}
			taskMap, err := jsonUnmarshalNumber([]byte(payloadText))
			if err != nil {
				return err
			}
			task := Task(taskMap)
			task["log_tail"] = decodeLogLines(linesText.String)
			out = append(out, task)
		}
		return rows.Err()
	})
	if out == nil {
		out = []Task{}
	}
	return out, err
}

// CompletedIDs mirrors task_store.completed_ids.
func (s *TaskStore) CompletedIDs(ctx context.Context) ([]string, error) {
	return s.statusIDs(ctx, TaskSucceeded)
}

// FailedIDs mirrors task_store.failed_ids.
func (s *TaskStore) FailedIDs(ctx context.Context) ([]string, error) {
	return s.statusIDs(ctx, TaskFailed)
}

func (s *TaskStore) statusIDs(ctx context.Context, status string) ([]string, error) {
	var ids []string
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, "SELECT id FROM tasks WHERE status=? ORDER BY created_at,id", status)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return rows.Err()
	})
	if ids == nil {
		ids = []string{}
	}
	return ids, err
}

// DeleteIdle maps id -> config_path for eligible terminal rows of one status.
func (s *TaskStore) DeleteIdle(ctx context.Context, ids []string, status string) (map[string]string, error) {
	out := map[string]string{}
	if len(ids) == 0 {
		return out, nil
	}
	rawIDs, _ := DumpJSON(ids)
	err := s.withImmediate(ctx, func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, `DELETE FROM tasks WHERE status=?
			AND id IN (SELECT value FROM json_each(?))
			AND NOT coalesce(json_extract(payload,'$.image_retry_running'),0)
			AND NOT coalesce(json_extract(payload,'$.google_cover_search_running'),0)
			RETURNING id, json_extract(payload,'$.config_path')`, status, rawIDs)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			var configPath sql.NullString
			if err := rows.Scan(&id, &configPath); err != nil {
				return err
			}
			out[id] = configPath.String
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	if len(out) > 0 {
		s.bumpGeneration()
	}
	return out, nil
}

// SkippedRecord is one delete_selected skip entry.
type SkippedRecord struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

// DeleteSelectedOutcome mirrors task_store.delete_selected.
type DeleteSelectedOutcome struct {
	DeletedIDs  []string          `json:"deleted_ids"`
	Skipped     []SkippedRecord   `json:"skipped"`
	ConfigPaths map[string]string `json:"config_paths"`
}

// DeleteSelected deletes only requested idle terminal records; report why each
// kept ID was kept (exact Chinese reasons).
func (s *TaskStore) DeleteSelected(ctx context.Context, ids []string, activeIDs []string) (*DeleteSelectedOutcome, error) {
	deduped := make([]string, 0, len(ids))
	seen := map[string]bool{}
	for _, raw := range ids {
		id := fmt.Sprint(raw)
		if seen[id] {
			continue
		}
		seen[id] = true
		deduped = append(deduped, id)
	}
	outcome := &DeleteSelectedOutcome{DeletedIDs: []string{}, Skipped: []SkippedRecord{}, ConfigPaths: map[string]string{}}
	if len(deduped) == 0 {
		return outcome, nil
	}
	active := map[string]bool{}
	for _, id := range activeIDs {
		active[fmt.Sprint(id)] = true
	}
	rawIDs, _ := DumpJSON(deduped)
	err := s.withImmediate(ctx, func(conn *sql.Conn) error {
		type rowInfo struct {
			status    string
			flagsJSON string
		}
		found := map[string]rowInfo{}
		rows, err := conn.QueryContext(ctx, `SELECT id,status,
			json_extract(summary,'$.task_type','$.image_retry_running','$.google_cover_search_running') AS flags
			FROM tasks WHERE id IN (SELECT value FROM json_each(?))`, rawIDs)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id, status string
			var flags sql.NullString
			if err := rows.Scan(&id, &status, &flags); err != nil {
				rows.Close()
				return err
			}
			found[id] = rowInfo{status: status, flagsJSON: flags.String}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		eligible := make([]string, 0)
		for _, id := range deduped {
			row, ok := found[id]
			if !ok {
				outcome.Skipped = append(outcome.Skipped, SkippedRecord{ID: id, Reason: "记录不存在或已被清除"})
				continue
			}
			if row.status == TaskQueued || row.status == TaskRunning {
				outcome.Skipped = append(outcome.Skipped, SkippedRecord{ID: id, Reason: "任务执行中或排队中，不能清除"})
				continue
			}
			if active[id] {
				outcome.Skipped = append(outcome.Skipped, SkippedRecord{ID: id, Reason: "任务进程仍在退出，请稍后再清除"})
				continue
			}
			var flags []any
			if row.flagsJSON != "" {
				_ = json.Unmarshal([]byte(row.flagsJSON), &flags)
			}
			var taskType any
			var imageRetry, googleRunning bool
			if len(flags) > 0 {
				taskType = flags[0]
			}
			if len(flags) > 1 {
				imageRetry = ToBool(flags[1])
			}
			if len(flags) > 2 {
				googleRunning = ToBool(flags[2])
			}
			if imageRetry || googleRunning {
				outcome.Skipped = append(outcome.Skipped, SkippedRecord{ID: id, Reason: "正在补图或搜索封面，不能清除"})
				continue
			}
			if taskType != nil && fmt.Sprint(taskType) == "media" {
				outcome.Skipped = append(outcome.Skipped, SkippedRecord{ID: id, Reason: "影片库记录需在影片页维护，不随工作台清除"})
				continue
			}
			if row.status != TaskSucceeded && row.status != TaskFailed && row.status != TaskCancelled {
				outcome.Skipped = append(outcome.Skipped, SkippedRecord{ID: id, Reason: "任务状态已变化，不能清除"})
				continue
			}
			eligible = append(eligible, id)
		}
		if len(eligible) > 0 {
			rawEligible, _ := DumpJSON(eligible)
			rows, err := conn.QueryContext(ctx, `DELETE FROM tasks WHERE id IN (SELECT value FROM json_each(?))
				AND status IN ('succeeded','failed','cancelled')
				AND NOT coalesce(json_extract(payload,'$.image_retry_running'),0)
				AND NOT coalesce(json_extract(payload,'$.google_cover_search_running'),0)
				AND coalesce(json_extract(payload,'$.task_type'),'')<>'media'
				RETURNING id, json_extract(payload,'$.config_path')`, rawEligible)
			if err != nil {
				return err
			}
			deletedSet := map[string]bool{}
			for rows.Next() {
				var id string
				var configPath sql.NullString
				if err := rows.Scan(&id, &configPath); err != nil {
					rows.Close()
					return err
				}
				outcome.DeletedIDs = append(outcome.DeletedIDs, id)
				deletedSet[id] = true
				if configPath.String != "" {
					outcome.ConfigPaths[id] = configPath.String
				}
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			for _, id := range eligible {
				if !deletedSet[id] {
					outcome.Skipped = append(outcome.Skipped, SkippedRecord{ID: id, Reason: "任务状态已变化，未清除"})
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(outcome.DeletedIDs) > 0 {
		s.bumpGeneration()
	}
	return outcome, nil
}

// ReconcilePairedPreviewChildren marks historical (207-era) failed/cancelled
// paired preview children as reconciled once their primary task itself has
// generated the film's preview.jpg. The child keeps its original status/error
// for audit; only explicit reconciliation fields are added to payload/summary
// (257 compatibility, no new paired children are created).
func (s *TaskStore) ReconcilePairedPreviewChildren(ctx context.Context, primaryID, reason string) (int, error) {
	primaryID = strings.TrimSpace(primaryID)
	if s == nil || primaryID == "" {
		return 0, nil
	}
	now := NowISO()
	count := 0
	err := s.withImmediate(ctx, func(conn *sql.Conn) error {
		type pairedRow struct {
			id          string
			payloadText string
			summaryText string
		}
		rows, err := conn.QueryContext(ctx,
			`SELECT id, coalesce(payload,''), coalesce(summary,'') FROM tasks
			 WHERE json_extract(payload,'$.parallel_preview_of')=? AND status IN ('failed','cancelled')`,
			primaryID)
		if err != nil {
			return err
		}
		var list []pairedRow
		for rows.Next() {
			var row pairedRow
			if scanErr := rows.Scan(&row.id, &row.payloadText, &row.summaryText); scanErr != nil {
				rows.Close()
				return scanErr
			}
			list = append(list, row)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for _, row := range list {
			payload := decodeLinkedJSON(row.payloadText)
			if payload == nil {
				continue
			}
			if rawString(payload, "preview_reconciled_by") == primaryID {
				continue
			}
			payload["preview_reconciled_by"] = primaryID
			payload["preview_reconciled_at"] = now
			payload["preview_reconciled_reason"] = reason
			encodedPayload, dumpErr := DumpJSON(payload)
			if dumpErr != nil {
				return dumpErr
			}
			encodedSummary := encodedPayload
			if summary := decodeLinkedJSON(row.summaryText); summary != nil {
				summary["preview_reconciled_by"] = primaryID
				summary["preview_reconciled_at"] = now
				summary["preview_reconciled_reason"] = reason
				if _, ok := summary["parallel_preview_of"]; !ok {
					summary["parallel_preview_of"] = rawString(payload, "parallel_preview_of")
				}
				if encoded, dumpErr := DumpJSON(summary); dumpErr == nil {
					encodedSummary = encoded
				}
			}
			if _, execErr := conn.ExecContext(ctx, "UPDATE tasks SET payload=?, summary=? WHERE id=?",
				encodedPayload, encodedSummary, row.id); execErr != nil {
				return execErr
			}
			count++
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	if count > 0 {
		s.bumpGeneration()
	}
	return count, nil
}

// RecordNoLogs returns payload only (mirrors record(task_id, logs=False)).
func (s *TaskStore) RecordNoLogs(ctx context.Context, id string) (Task, error) {
	return s.Record(ctx, id, false)
}

// ManualOverrideRecords mirrors task_store.manual_override_records.
func (s *TaskStore) ManualOverrideRecords(ctx context.Context) ([][2]map[string]any, error) {
	var out [][2]map[string]any
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, "SELECT payload, summary FROM tasks WHERE json_extract(payload,'$.metadata_override') IS NOT NULL")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var payloadText, summaryText sql.NullString
			if err := rows.Scan(&payloadText, &summaryText); err != nil {
				return err
			}
			payload, _ := jsonUnmarshalNumber([]byte(payloadText.String))
			summary := map[string]any{}
			if summaryText.String != "" {
				summary, _ = jsonUnmarshalNumber([]byte(summaryText.String))
			}
			if payload == nil {
				payload = map[string]any{}
			}
			if summary == nil {
				summary = map[string]any{}
			}
			out = append(out, [2]map[string]any{payload, summary})
		}
		return rows.Err()
	})
	return out, err
}

// Children mirrors task_store.children.
func (s *TaskStore) Children(ctx context.Context, batchID string) ([]map[string]any, error) {
	var out []map[string]any
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, `SELECT summary FROM tasks
			WHERE json_extract(summary,'$.batch_id')=? AND id<>?
				AND coalesce(json_extract(payload,'$.parallel_preview_of'),'')=''
			ORDER BY created_at,id`, batchID, batchID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var summaryText string
			if err := rows.Scan(&summaryText); err != nil {
				return err
			}
			summary, err := jsonUnmarshalNumber([]byte(summaryText))
			if err != nil {
				return err
			}
			out = append(out, summary)
		}
		return rows.Err()
	})
	if out == nil {
		out = []map[string]any{}
	}
	return out, err
}

// Catalog mirrors task_store.catalog.
func (s *TaskStore) Catalog(ctx context.Context) (map[string]any, error) {
	items := make([]map[string]any, 0)
	var metrics map[string]any
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, `SELECT summary, coalesce(json_extract(payload,'$.file_organizer.organized_files'), '[]'),
			coalesce(json_extract(payload,'$.input_files'), '[]'),
			coalesce(json_extract(payload,'$.file_organizer.original_files'), '[]') FROM library_films`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var summaryText, organizedText, inputsText, originalsText string
			if err := rows.Scan(&summaryText, &organizedText, &inputsText, &originalsText); err != nil {
				return err
			}
			item, err := jsonUnmarshalNumber([]byte(summaryText))
			if err != nil {
				return err
			}
			var organized, inputs, originals []any
			_ = json.Unmarshal([]byte(organizedText), &organized)
			_ = json.Unmarshal([]byte(inputsText), &inputs)
			_ = json.Unmarshal([]byte(originalsText), &originals)
			videoPaths := organized
			if len(videoPaths) == 0 {
				videoPaths = inputs
			}
			if len(videoPaths) == 0 {
				videoPaths = []any{item["input_directory"]}
			}
			item["_video_paths"] = videoPaths
			item["_original_paths"] = originals
			items = append(items, item)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		var err2 error
		metrics, err2 = s.metricsTx(ctx, conn)
		return err2
	})
	return map[string]any{"items": items, "metrics": metrics}, err
}

// CatalogDetail mirrors task_store.catalog_detail.
func (s *TaskStore) CatalogDetail(ctx context.Context, filmID string) (map[string]any, error) {
	var out map[string]any
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		var summaryText, payloadText string
		err := conn.QueryRowContext(ctx, "SELECT summary,payload FROM library_films WHERE id=?", filmID).Scan(&summaryText, &payloadText)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		payload, _ := jsonUnmarshalNumber([]byte(payloadText))
		summary, _ := jsonUnmarshalNumber([]byte(summaryText))
		out = map[string]any{}
		for k, v := range payload {
			out[k] = v
		}
		for k, v := range summary {
			out[k] = v
		}
		return nil
	})
	return out, err
}

// CatalogArtworkRecord returns payload JSON for a film id.
func (s *TaskStore) CatalogArtworkRecord(ctx context.Context, filmID string) (map[string]any, error) {
	var out map[string]any
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		var payloadText string
		err := conn.QueryRowContext(ctx, "SELECT payload FROM library_films WHERE id=?", filmID).Scan(&payloadText)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		out, err = jsonUnmarshalNumber([]byte(payloadText))
		return err
	})
	return out, err
}

// CatalogRecordsForVideo returns the durable library records that reference a
// video path (by film key) plus the record with id filmID. Each returned Task
// is the display-effective record: library_films.summary overlaid on payload
// (the same merge catalog_detail uses), so the #215 actor backfill re-verifies
// the exact record/values the film detail shows (metadata_override guards
// manual edits, including a deliberate clear) without scanning the mount or
// the whole library.
func (s *TaskStore) CatalogRecordsForVideo(ctx context.Context, videoPath, filmID string) ([]Task, error) {
	key := NormalizePath(videoPath)
	var out []Task
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, `SELECT coalesce(summary,'{}'), coalesce(payload,'{}') FROM library_films
			WHERE id = ?
			   OR (? <> '' AND (
			       lower(rtrim(replace(coalesce(json_extract(payload,'$.input_directory'),''),'\','/'),'/')) = ?
			       OR EXISTS (SELECT 1 FROM json_each(coalesce(json_extract(payload,'$.input_files'),'[]')) WHERE lower(rtrim(replace(coalesce(value,''),'\','/'),'/')) = ?)
			       OR EXISTS (SELECT 1 FROM json_each(coalesce(json_extract(payload,'$.file_organizer.organized_files'),'[]')) WHERE lower(rtrim(replace(coalesce(value,''),'\','/'),'/')) = ?)
			       OR EXISTS (SELECT 1 FROM json_each(coalesce(json_extract(payload,'$.file_organizer.original_files'),'[]')) WHERE lower(rtrim(replace(coalesce(value,''),'\','/'),'/')) = ?)))
			ORDER BY id
			LIMIT 100`, filmID, key, key, key, key, key)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var summaryText, payloadText sql.NullString
			if err := rows.Scan(&summaryText, &payloadText); err != nil {
				return err
			}
			payload, err := jsonUnmarshalNumber([]byte(payloadText.String))
			if err != nil || payload == nil {
				continue
			}
			if summary, summaryErr := jsonUnmarshalNumber([]byte(summaryText.String)); summaryErr == nil && summary != nil {
				for field, value := range summary {
					payload[field] = value
				}
			}
			out = append(out, Task(payload))
		}
		return rows.Err()
	})
	return out, err
}

// PatchFilmActors writes progress.metadata.actress on the durable library rows
// and task rows for ids. metadata_override and every other field stay
// untouched: the backfill is source-provided, never a manual edit.
func (s *TaskStore) PatchFilmActors(ctx context.Context, ids []string, actors []string) ([]string, error) {
	names := CleanActorNames(ActorNamesAny(actors))
	if len(names) == 0 {
		return nil, nil
	}
	encoded, err := DumpJSON(ActorNamesAny(names))
	if err != nil {
		return nil, err
	}
	updated := make([]string, 0, len(ids))
	err = s.withImmediate(ctx, func(conn *sql.Conn) error {
		now := NowISO()
		for _, id := range ids {
			id = strings.TrimSpace(id)
			if id == "" {
				continue
			}
			res, err := conn.ExecContext(ctx, `UPDATE library_films SET
				summary=json_set(summary,'$.progress.metadata.actress',json(?),'$.updated_at',?),
				payload=json_set(payload,'$.progress.metadata.actress',json(?),'$.updated_at',?)
				WHERE id=?`, encoded, now, encoded, now, id)
			if err != nil {
				return err
			}
			changed := false
			if n, _ := res.RowsAffected(); n > 0 {
				changed = true
			}
			if _, err := conn.ExecContext(ctx, `UPDATE tasks SET
				summary=json_set(summary,'$.progress.metadata.actress',json(?),'$.updated_at',?),
				payload=json_set(payload,'$.progress.metadata.actress',json(?),'$.updated_at',?)
				WHERE id=?`, encoded, now, encoded, now, id); err != nil {
				return err
			}
			if changed {
				updated = append(updated, id)
			}
		}
		if len(updated) == 0 {
			return nil
		}
		return s.touchLibraryTx(ctx, conn)
	})
	if err != nil {
		return nil, err
	}
	if len(updated) > 0 {
		s.bumpGeneration()
	}
	return updated, nil
}

// CatalogArtworkRecords returns payloads for multiple film ids.
func (s *TaskStore) CatalogArtworkRecords(ctx context.Context, filmIDs []string) (map[string]map[string]any, error) {
	found := map[string]map[string]any{}
	ids := UniqueStrings(filmIDs)
	if len(ids) == 0 {
		return found, nil
	}
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		for start := 0; start < len(ids); start += 500 {
			end := start + 500
			if end > len(ids) {
				end = len(ids)
			}
			chunk := ids[start:end]
			params := make([]any, len(chunk))
			for i, id := range chunk {
				params[i] = id
			}
			rows, err := conn.QueryContext(ctx, "SELECT id, payload FROM library_films WHERE id IN ("+placeholders(len(chunk))+")", params...)
			if err != nil {
				return err
			}
			for rows.Next() {
				var id, payloadText string
				if err := rows.Scan(&id, &payloadText); err != nil {
					rows.Close()
					return err
				}
				payload, err := jsonUnmarshalNumber([]byte(payloadText))
				if err != nil {
					rows.Close()
					return err
				}
				found[id] = payload
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
		}
		return nil
	})
	return found, err
}

// CatalogDiscoveryMany persists observed records (task_store.catalog_discovery_many).
func (s *TaskStore) CatalogDiscoveryMany(ctx context.Context, items []map[string]any) (int, error) {
	filtered := make([]Task, 0, len(items))
	for _, item := range items {
		if item == nil || rawString(item, "id") == "" {
			continue
		}
		filtered = append(filtered, Task(DeepCopyValue(item).(map[string]any)))
	}
	if len(filtered) == 0 {
		return 0, nil
	}
	if err := s.withImmediate(ctx, func(conn *sql.Conn) error {
		for _, item := range filtered {
			keys := filmKeys(item)
			addedAt, err := recordAddedAt(ctx, conn, item, keys, true)
			if err != nil {
				return err
			}
			item["added_at"] = addedAt
			encoded, err := DumpJSON(item)
			if err != nil {
				return err
			}
			if _, err := conn.ExecContext(ctx, "INSERT OR REPLACE INTO library_films VALUES (?, ?, ?)", item.ID(), encoded, encoded); err != nil {
				return err
			}
		}
		return s.touchLibraryTx(ctx, conn)
	}); err != nil {
		return 0, err
	}
	s.bumpGeneration()
	return len(filtered), nil
}

// DeleteCatalogEntries removes film records and touches the revision.
func (s *TaskStore) DeleteCatalogEntries(ctx context.Context, ids []string) (int, error) {
	removed := 0
	if err := s.withImmediate(ctx, func(conn *sql.Conn) error {
		for _, id := range ids {
			res, err := conn.ExecContext(ctx, "DELETE FROM library_films WHERE id=?", id)
			if err != nil {
				return err
			}
			n, _ := res.RowsAffected()
			removed += int(n)
		}
		if removed > 0 {
			return s.touchLibraryTx(ctx, conn)
		}
		return nil
	}); err != nil {
		return 0, err
	}
	if removed > 0 {
		s.bumpGeneration()
	}
	return removed, nil
}

// UpdateFanartCount mirrors task_store.update_fanart_count.
func (s *TaskStore) UpdateFanartCount(ctx context.Context, filmID string, count int) error {
	err := s.withImmediate(ctx, func(conn *sql.Conn) error {
		updateTask := `UPDATE tasks SET
			summary=json_set(summary,'$.fanart_count',?,'$.progress.images.fanart_done',?),
			payload=json_set(payload,'$.fanart_count',?)
			WHERE id=? AND (json_extract(summary,'$.fanart_count') IS NOT ?
				OR json_extract(payload,'$.fanart_count') IS NOT ?)`
		if _, err := conn.ExecContext(ctx, updateTask, count, count, count, filmID, count, count); err != nil {
			return err
		}
		updateFilm := `UPDATE library_films SET
			summary=json_set(summary,'$.fanart_count',?,'$.progress.images.fanart_done',?),
			payload=json_set(payload,'$.fanart_count',?)
			WHERE id=? AND (json_extract(summary,'$.fanart_count') IS NOT ?
				OR json_extract(payload,'$.fanart_count') IS NOT ?)`
		res, err := conn.ExecContext(ctx, updateFilm, count, count, count, filmID, count, count)
		if err != nil {
			return err
		}
		if changed, _ := res.RowsAffected(); changed > 0 {
			if err := s.touchLibraryTx(ctx, conn); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		s.bumpGeneration()
	}
	return err
}

// CatalogRevision mirrors task_store.catalog_revision.
func (s *TaskStore) CatalogRevision(ctx context.Context) (string, int, error) {
	pathValue := s.dbPath
	var value int
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		var raw string
		err := conn.QueryRowContext(ctx, "SELECT value FROM task_store_meta WHERE key=?", "library_revision_v1").Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			value = 0
			return nil
		}
		if err != nil {
			return err
		}
		value, _ = ToInt(raw)
		return nil
	})
	if err != nil {
		return pathValue, -1, nil
	}
	return pathValue, value, nil
}

func (s *TaskStore) metricsTx(ctx context.Context, conn *sql.Conn) (map[string]any, error) {
	var total, running, executing, queued, failed, cancelled, succeeded int
	err := conn.QueryRowContext(ctx, `SELECT count(*) AS total,
		coalesce(sum(status IN ('queued','running')),0) AS running,
		coalesce(sum(status='running'),0) AS executing,
		coalesce(sum(status='queued'),0) AS queued,
		coalesce(sum(status='failed'),0) AS failed,
		coalesce(sum(status='cancelled'),0) AS cancelled,
		coalesce(sum(status='succeeded'),0) AS succeeded
		FROM tasks WHERE coalesce(json_extract(payload,'$.parallel_preview_of'),'')=''`).
		Scan(&total, &running, &executing, &queued, &failed, &cancelled, &succeeded)
	if err != nil {
		return nil, err
	}
	latest := ""
	_ = conn.QueryRowContext(ctx, "SELECT status FROM tasks WHERE coalesce(json_extract(payload,'$.parallel_preview_of'),'')='' ORDER BY created_at DESC,id LIMIT 1").Scan(&latest)
	return map[string]any{
		"total": total, "running": running, "executing": executing, "queued": queued,
		"failed": failed, "cancelled": cancelled, "succeeded": succeeded, "latest_status": latest,
	}, nil
}

// CatalogMetrics mirrors task_store.catalog_metrics (0.5s TTL, per store).
func (s *TaskStore) CatalogMetrics(ctx context.Context) (map[string]any, error) {
	now := time.Now()
	s.metricsMu.Lock()
	if cached, ok := s.metricsCache[s.dbPath]; ok && cached.until.After(now) {
		out := make(map[string]any, len(cached.value))
		for k, v := range cached.value {
			out[k] = v
		}
		s.metricsMu.Unlock()
		return out, nil
	}
	s.metricsMu.Unlock()
	var value map[string]any
	if err := s.withRead(ctx, func(conn *sql.Conn) error {
		var err error
		value, err = s.metricsTx(ctx, conn)
		return err
	}); err != nil {
		return nil, err
	}
	s.metricsMu.Lock()
	s.metricsCache[s.dbPath] = metricsCacheEntry{until: now.Add(500 * time.Millisecond), value: value}
	s.metricsMu.Unlock()
	out := make(map[string]any, len(value))
	for k, v := range value {
		out[k] = v
	}
	return out, nil
}

// RunSummaryCounts mirrors task_store.run_counts (statuses aggregated per run).
func (s *TaskStore) RunSummaryCounts(ctx context.Context, runs []map[string]any) ([]map[string]any, error) {
	idSet := map[string]bool{}
	for _, run := range runs {
		for _, id := range ToStrings(run["task_ids"]) {
			idSet[id] = true
		}
	}
	ids := make([]string, 0, len(idSet))
	for id := range idSet {
		ids = append(ids, id)
	}
	statuses := map[string]string{}
	if len(ids) > 0 {
		if err := s.withRead(ctx, func(conn *sql.Conn) error {
			for start := 0; start < len(ids); start += 500 {
				end := minInt(start+500, len(ids))
				chunk := ids[start:end]
				params := make([]any, len(chunk))
				for i, id := range chunk {
					params[i] = id
				}
				rows, err := conn.QueryContext(ctx, "SELECT id,status FROM tasks WHERE id IN ("+placeholders(len(chunk))+")", params...)
				if err != nil {
					return err
				}
				for rows.Next() {
					var id, status string
					if err := rows.Scan(&id, &status); err != nil {
						rows.Close()
						return err
					}
					statuses[id] = status
				}
				rows.Close()
				if err := rows.Err(); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return nil, err
		}
	}
	result := make([]map[string]any, 0, len(runs))
	for _, run := range runs {
		taskIDs := ToStrings(run["task_ids"])
		counts := map[string]int{"total": len(taskIDs), "succeeded": 0, "failed": 0, "running": 0, "queued": 0}
		for _, id := range taskIDs {
			state := statuses[id]
			if state == TaskCancelled {
				state = TaskFailed
			}
			if _, ok := counts[state]; ok && state != "total" {
				counts[state]++
			}
		}
		copied := map[string]any{}
		for k, v := range run {
			copied[k] = v
		}
		copied["counts"] = map[string]any{
			"total": counts["total"], "succeeded": counts["succeeded"], "failed": counts["failed"],
			"running": counts["running"], "queued": counts["queued"],
		}
		result = append(result, copied)
	}
	return result, nil
}

// TaskFilters mirrors task_store.page/selection keyword parameters.
type TaskFilters struct {
	View       string
	Query      string
	Field      string
	Status     string
	SizeMin    *int
	SizeMax    *int
	DateFrom   string
	DateTo     string
	Sort       string
	Direction  string
	GroupBy    string
	Group      string
	GroupRoots []string
	Limit      int
	Offset     int
}

var groupFields = map[string]bool{"library": true, "actress": true, "producer": true, "year": true, "series": true}

func taskConditions(f TaskFilters) ([]string, []any) {
	conditions := make([]string, 0)
	params := make([]any, 0)
	if f.View == "manual" {
		conditions = append(conditions, "(coalesce(json_extract(summary,'$.source'),'manual')='manual' OR json_extract(summary,'$.image_retry_started_at') IS NOT NULL)")
	}
	if f.Status != "" {
		conditions = append(conditions, "status=?")
		params = append(params, f.Status)
	}
	fields := map[string]string{
		"path": "$.input_directory", "title": "$.title",
		"dvdid": "$.progress.metadata.dvdid", "actress": "$.progress.metadata.actress",
	}
	if f.Query != "" {
		var expressions []string
		if path, ok := fields[f.Field]; ok {
			expressions = []string{fmt.Sprintf("coalesce(json_extract(summary,'%s'),'')", path)}
		} else {
			expressions = []string{
				"coalesce(json_extract(summary,'$.input_directory'),'')",
				"coalesce(json_extract(summary,'$.title'),'')",
				"coalesce(json_extract(summary,'$.progress.metadata.dvdid'),'')",
				"coalesce(json_extract(summary,'$.progress.metadata.actress'),'')",
			}
		}
		conditions = append(conditions, fmt.Sprintf("instr(casefold(%s),?)>0", strings.Join(expressions, " || ' ' || ")))
		params = append(params, Casefold(f.Query))
	}
	if f.SizeMin != nil {
		conditions = append(conditions, "coalesce(json_extract(summary,'$.size_bytes'),0)>=?")
		params = append(params, *f.SizeMin*1024*1024)
	}
	if f.SizeMax != nil {
		conditions = append(conditions, "coalesce(json_extract(summary,'$.size_bytes'),0)<=?")
		params = append(params, *f.SizeMax*1024*1024)
	}
	if f.DateFrom != "" {
		conditions = append(conditions, "julianday(created_at)>=julianday(?)")
		params = append(params, f.DateFrom)
	}
	if f.DateTo != "" {
		conditions = append(conditions, "julianday(created_at)<=julianday(?)")
		params = append(params, f.DateTo)
	}
	// 257 compatibility: historical (207-era) paired preview children are an
	// internal substep of their primary task, never a separate top-level
	// workbench row/selection item. New plans no longer create them. Overview
	// queries apply the same predicate inside eligibleCTE (outer table has no
	// payload column).
	if f.View != "overview" {
		conditions = append(conditions, "coalesce(json_extract(payload,'$.parallel_preview_of'),'')=''")
	}
	return conditions, params
}

// Selection mirrors task_store.selection.
func (s *TaskStore) Selection(ctx context.Context, view, query, field, status string) (map[string]any, error) {
	filters := TaskFilters{View: view, Query: query, Field: field, Status: status}
	conditions, params := taskConditions(filters)
	where := ""
	if len(conditions) > 0 {
		where = " WHERE " + strings.Join(conditions, " AND ")
	}
	items := make([]map[string]any, 0)
	if err := s.withRead(ctx, func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, `SELECT id,status,
			coalesce(json_extract(summary,'$.task_type'),'') AS task_type,
			coalesce(json_extract(summary,'$.image_retry_running'),0) AS image_retry_running,
			coalesce(json_extract(summary,'$.google_cover_search_running'),0) AS google_cover_search_running
			FROM tasks`+where+" ORDER BY created_at DESC,id", params...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, statusValue, taskType string
			var imageRetry, googleRunning any
			if err := rows.Scan(&id, &statusValue, &taskType, &imageRetry, &googleRunning); err != nil {
				return err
			}
			terminal := statusValue == TaskSucceeded || statusValue == TaskFailed || statusValue == TaskCancelled
			retryable := (statusValue == TaskFailed || statusValue == TaskCancelled) && taskType != "media" && !ToBool(imageRetry) && !ToBool(googleRunning)
			clearable := terminal && taskType != "media" && !ToBool(imageRetry) && !ToBool(googleRunning)
			items = append(items, map[string]any{"id": id, "status": statusValue, "retryable": retryable, "clearable": clearable})
		}
		return rows.Err()
	}); err != nil {
		return nil, err
	}
	return map[string]any{"items": items, "total": len(items)}, nil
}

const eligibleCTE = `WITH eligible AS (SELECT id,created_at,summary,status,group_key, json_group_array(id) OVER (PARTITION BY group_key) AS task_ids, row_number() OVER (
	PARTITION BY group_key ORDER BY (status='succeeded') DESC,created_at DESC,id) AS rank
	FROM tasks WHERE status IN ('succeeded','failed','cancelled') AND
	coalesce(json_extract(payload,'$.parallel_preview_of'),'')='' AND
	(json_extract(summary,'$.cover_count')>0 OR json_extract(summary,'$.fanart_count')>0 OR json_extract(summary,'$.has_artwork_sources')=1)) `

// Page mirrors task_store.page (high-risk #12 SQL pagination/grouping).
func (s *TaskStore) Page(ctx context.Context, f TaskFilters) (map[string]any, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}
	conditions := make([]string, 0)
	params := make([]any, 0)
	if f.View == "overview" && groupFields[f.GroupBy] {
		condition, values := groupCondition(f.GroupBy, f.Group, f.GroupRoots)
		conditions = append(conditions, condition)
		params = append(params, values...)
	}
	moreConditions, moreParams := taskConditions(f)
	conditions = append(conditions, moreConditions...)
	params = append(params, moreParams...)
	where := ""
	if len(conditions) > 0 {
		where = " WHERE " + strings.Join(conditions, " AND ")
	}
	var result map[string]any
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		metrics, err := s.metricsTx(ctx, conn)
		if err != nil {
			return err
		}
		items := make([]map[string]any, 0)
		var total int
		if f.View == "overview" {
			libraryWhere := " WHERE rank=1"
			if len(conditions) > 0 {
				libraryWhere += " AND " + strings.Join(conditions, " AND ")
			}
			if f.Sort == "added_at" {
				pageItems, pageTotal, pageOffset, err := overviewAddedAtPage(ctx, conn, libraryWhere, params, limit, offset, f.Direction, s.mediaTimes)
				if err != nil {
					return err
				}
				items = pageItems
				total = pageTotal
				offset = pageOffset
			} else {
				if err := conn.QueryRowContext(ctx, eligibleCTE+"SELECT count(*) FROM eligible"+libraryWhere, params...).Scan(&total); err != nil {
					return err
				}
				if total > 0 {
					maxOffset := ((total - 1) / limit) * limit
					if offset > maxOffset {
						offset = maxOffset
					}
				} else {
					offset = 0
				}
				order := "created_at"
				if f.Sort == "publish_date" {
					order = "coalesce(json_extract(summary,'$.progress.metadata.publish_date'),'')"
				}
				if strings.EqualFold(f.Direction, "asc") {
					order += " ASC"
				} else {
					order += " DESC"
				}
				queryParams := append(append([]any{}, params...), limit, offset)
				rows, err := conn.QueryContext(ctx, eligibleCTE+fmt.Sprintf("SELECT summary,task_ids FROM eligible%s ORDER BY %s,id LIMIT ? OFFSET ?", libraryWhere, order), queryParams...)
				if err != nil {
					return err
				}
				for rows.Next() {
					var summaryText, taskIDsText string
					if err := rows.Scan(&summaryText, &taskIDsText); err != nil {
						rows.Close()
						return err
					}
					item, err := jsonUnmarshalNumber([]byte(summaryText))
					if err != nil {
						rows.Close()
						return err
					}
					var taskIDs []any
					_ = json.Unmarshal([]byte(taskIDsText), &taskIDs)
					item["task_ids"] = taskIDs
					items = append(items, item)
				}
				rows.Close()
				if err := rows.Err(); err != nil {
					return err
				}
			}
		} else {
			if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM tasks"+where, params...).Scan(&total); err != nil {
				return err
			}
			if total > 0 {
				maxOffset := ((total - 1) / limit) * limit
				if offset > maxOffset {
					offset = maxOffset
				}
			} else {
				offset = 0
			}
			order := " ORDER BY (status IN ('queued','running')) DESC, CASE WHEN status IN ('queued','running') THEN created_at END ASC, created_at DESC,id"
			queryParams := append(append([]any{}, params...), limit, offset)
			rows, err := conn.QueryContext(ctx, "SELECT summary FROM tasks"+where+order+" LIMIT ? OFFSET ?", queryParams...)
			if err != nil {
				return err
			}
			for rows.Next() {
				var summaryText string
				if err := rows.Scan(&summaryText); err != nil {
					rows.Close()
					return err
				}
				item, err := jsonUnmarshalNumber([]byte(summaryText))
				if err != nil {
					rows.Close()
					return err
				}
				items = append(items, item)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
		}
		result = map[string]any{
			"items": items, "total": total, "limit": limit, "offset": offset, "metrics": metrics,
		}
		return nil
	})
	return result, err
}

var (
	yearSQL = "CASE WHEN substr(trim(coalesce(json_extract(summary,'$.progress.metadata.publish_date'),'')),1,4) GLOB '[0-9][0-9][0-9][0-9]' " +
		"THEN substr(trim(coalesce(json_extract(summary,'$.progress.metadata.publish_date'),'')),1,4) ELSE '' END"
	saveDirSQL = `rtrim(casefold(replace(coalesce(json_extract(summary,'$.progress.output.save_dir'),''),'\','/')),'/') || '/'`
	dvdidSQL   = "upper(trim(coalesce(json_extract(summary,'$.progress.metadata.dvdid'),'')))"
)

func seriesPrefix(identifier string) string {
	s := strings.TrimSpace(identifier)
	i := 0
	for i < len(s) && ((s[i] >= 'A' && s[i] <= 'Z') || (s[i] >= 'a' && s[i] <= 'z')) {
		i++
	}
	if i == 0 {
		return ""
	}
	return strings.ToUpper(s[:i])
}

func groupCondition(groupBy, group string, roots []string) (string, []any) {
	group = strings.TrimSpace(group)
	switch groupBy {
	case "actress":
		if group == "" {
			return "NOT EXISTS (SELECT 1 FROM json_each(summary,'$.progress.metadata.actress') WHERE trim(value)<>'')", nil
		}
		return "EXISTS (SELECT 1 FROM json_each(summary,'$.progress.metadata.actress') WHERE trim(value)=?)", []any{group}
	case "producer":
		return "trim(coalesce(json_extract(summary,'$.progress.metadata.producer'),''))=?", []any{group}
	case "year":
		return yearSQL + "=?", []any{group}
	case "library":
		prefixes := make([]string, 0)
		for _, root := range roots {
			normalized := NormalizePath(root)
			if normalized != "" {
				prefixes = append(prefixes, normalized+"/")
			}
		}
		if len(prefixes) == 0 {
			return "0", nil
		}
		parts := make([]string, 0, len(prefixes))
		params := make([]any, 0, len(prefixes))
		for _, prefix := range prefixes {
			parts = append(parts, "instr("+saveDirSQL+",?)=1")
			params = append(params, prefix)
		}
		return "(" + strings.Join(parts, " OR ") + ")", params
	case "series":
		prefix := seriesPrefix(group)
		if prefix == "" {
			return "0", nil
		}
		return fmt.Sprintf("substr(%s,1,?)=? AND substr(%s,?,1) NOT GLOB '[A-Z]'", dvdidSQL, dvdidSQL), []any{len(prefix), prefix, len(prefix) + 1}
	default:
		return "", nil
	}
}

func groupEntry(groupBy, key string, names map[string]string) map[string]any {
	if groupBy == "series" {
		return map[string]any{"key": key, "name": key, "producer": "", "count": 0, "covers": []any{}}
	}
	name := ""
	if names != nil {
		name = names[key]
	}
	if name == "" {
		name = key
	}
	if name == "" {
		switch groupBy {
		case "actress":
			name = "未知女优"
		case "producer":
			name = "未知片商"
		case "year":
			name = "未知年份"
		default:
			name = "未分类"
		}
	}
	return map[string]any{"key": key, "name": name, "count": 0, "covers": []any{}}
}

func groupValues(summary map[string]any, groupBy string, libraries []map[string]any) []string {
	progress := MapValue(summary["progress"])
	metadata := map[string]any{}
	if progress != nil {
		if m := MapValue(progress["metadata"]); m != nil {
			metadata = m
		}
	}
	switch groupBy {
	case "actress":
		values := make([]string, 0)
		if raw, ok := metadata["actress"]; ok && raw != nil {
			switch v := raw.(type) {
			case []any:
				for _, item := range v {
					name := strings.TrimSpace(fmt.Sprint(item))
					if name != "" {
						values = append(values, name)
					}
				}
			case []string:
				for _, item := range v {
					name := strings.TrimSpace(item)
					if name != "" {
						values = append(values, name)
					}
				}
			default:
				name := strings.TrimSpace(fmt.Sprint(v))
				if name != "" {
					values = append(values, name)
				}
			}
		}
		values = UniqueStrings(values)
		if len(values) == 0 {
			return []string{""}
		}
		return values
	case "producer":
		return []string{strings.TrimSpace(rawString(metadata, "producer"))}
	case "year":
		date := strings.TrimSpace(rawString(metadata, "publish_date"))
		if len(date) >= 4 {
			year := date[:4]
			allDigits := true
			for _, r := range year {
				if r < '0' || r > '9' {
					allDigits = false
				}
			}
			if allDigits {
				return []string{year}
			}
		}
		return []string{""}
	case "series":
		key := seriesPrefix(rawString(metadata, "dvdid"))
		if key == "" {
			return nil
		}
		return []string{key}
	case "library":
		folder := ""
		if progress != nil {
			if output := MapValue(progress["output"]); output != nil {
				folder = NormalizePath(rawString(output, "save_dir")) + "/"
			}
		}
		keys := make([]string, 0)
		for _, library := range libraries {
			key := rawString(library, "key")
			for _, root := range ToStrings(library["roots"]) {
				normalized := NormalizePath(root)
				if normalized != "" && strings.HasPrefix(folder, normalized+"/") {
					keys = append(keys, key)
					break
				}
			}
		}
		return keys
	default:
		return nil
	}
}

// OverviewGroups mirrors task_store.overview_groups (risk #12).
func (s *TaskStore) OverviewGroups(ctx context.Context, groupBy string, offset, limit int, query string, libraries []map[string]any) (map[string]any, error) {
	if limit <= 0 {
		limit = 24
	}
	if offset < 0 {
		offset = 0
	}
	names := map[string]string{}
	for _, library := range libraries {
		names[rawString(library, "key")] = rawString(library, "name")
	}
	groups := map[string]map[string]any{}
	everything := map[string]any{"count": 0, "covers": []any{}}
	var metrics map[string]any
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		var err error
		metrics, err = s.metricsTx(ctx, conn)
		if err != nil {
			return err
		}
		rows, err := conn.QueryContext(ctx, eligibleCTE+"SELECT summary FROM eligible WHERE rank=1 ORDER BY created_at DESC,id")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var summaryText string
			if err := rows.Scan(&summaryText); err != nil {
				return err
			}
			summary, err := jsonUnmarshalNumber([]byte(summaryText))
			if err != nil {
				return err
			}
			hasCover := anyInt(summary["cover_count"]) > 0
			everything["count"] = anyInt(everything["count"]) + 1
			if hasCover && len(anySlice(everything["covers"])) < 9 {
				covers := append(anySlice(everything["covers"]), coverRef(summary))
				everything["covers"] = covers
			}
			for _, key := range groupValues(summary, groupBy, libraries) {
				entry, ok := groups[key]
				if !ok {
					entry = groupEntry(groupBy, key, names)
					groups[key] = entry
				}
				entry["count"] = anyInt(entry["count"]) + 1
				if hasCover && len(anySlice(entry["covers"])) < 9 {
					covers := append(anySlice(entry["covers"]), coverRef(summary))
					entry["covers"] = covers
				}
			}
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	items := make([]map[string]any, 0, len(groups))
	for _, entry := range groups {
		items = append(items, entry)
	}
	if groupBy == "library" {
		known := map[string]bool{}
		order := make([]string, 0, len(libraries))
		for _, library := range libraries {
			key := rawString(library, "key")
			known[key] = true
			order = append(order, key)
			if _, exists := groups[key]; !exists {
				items = append(items, map[string]any{"key": key, "name": rawString(library, "name"), "count": 0, "covers": []any{}})
			}
		}
		sort.SliceStable(items, func(i, j int) bool {
			ki, kj := rawString(items[i], "key"), rawString(items[j], "key")
			indexOf := func(k string) int {
				if !known[k] {
					return len(order)
				}
				for idx, v := range order {
					if v == k {
						return idx
					}
				}
				return len(order)
			}
			return indexOf(ki) < indexOf(kj)
		})
	} else if groupBy == "year" {
		sort.SliceStable(items, func(i, j int) bool {
			ki, kj := rawString(items[i], "key"), rawString(items[j], "key")
			if ki == "" {
				ki = "0000"
			}
			if kj == "" {
				kj = "0000"
			}
			return ki > kj
		})
	} else {
		sort.SliceStable(items, func(i, j int) bool {
			ki, kj := rawString(items[i], "key"), rawString(items[j], "key")
			if (ki != "") != (kj != "") {
				return ki != ""
			}
			ci, cj := anyInt(items[i]["count"]), anyInt(items[j]["count"])
			if ci != cj {
				return ci > cj
			}
			ni, nj := Casefold(rawString(items[i], "name")), Casefold(rawString(items[j], "name"))
			if ni != nj {
				return ni < nj
			}
			return Casefold(rawString(items[i], "producer")) < Casefold(rawString(items[j], "producer"))
		})
	}
	if query != "" {
		needle := Casefold(query)
		filtered := make([]map[string]any, 0, len(items))
		for _, item := range items {
			if strings.Contains(Casefold(rawString(item, "name")), needle) {
				filtered = append(filtered, item)
			}
		}
		items = filtered
	}
	total := len(items)
	if total > 0 {
		maxOffset := ((total - 1) / limit) * limit
		if offset > maxOffset {
			offset = maxOffset
		}
	} else {
		offset = 0
	}
	start := offset
	if start > len(items) {
		start = len(items)
	}
	end := start + limit
	if end > len(items) {
		end = len(items)
	}
	return map[string]any{
		"by": groupBy, "groups": items[start:end], "total": total,
		"offset": offset, "limit": limit, "all": everything, "metrics": metrics,
	}, nil
}

func coverRef(summary map[string]any) map[string]any {
	v := rawString(summary, "updated_at")
	if v == "" {
		v = rawString(summary, "finished_at")
	}
	return map[string]any{"id": summary["id"], "v": v}
}

// ActiveRecords mirrors task_actions.active_records projection (for scan
// dedupe / deferred incremental decisions).
func (s *TaskStore) ActiveRecords(ctx context.Context, reservedIDs []string) ([]map[string]any, error) {
	ids := make([]string, 0)
	if err := s.withRead(ctx, func(conn *sql.Conn) error {
		clauses := []string{
			"SELECT id FROM tasks WHERE status IN ('queued','running')",
			"SELECT id FROM tasks WHERE coalesce(json_extract(summary,'$.image_retry_running'),0)=1 OR coalesce(json_extract(summary,'$.google_cover_search_running'),0)=1",
		}
		params := []any{}
		if len(reservedIDs) > 0 {
			clauses = append(clauses, "SELECT id FROM tasks WHERE id IN ("+placeholders(len(reservedIDs))+")")
			for _, id := range reservedIDs {
				params = append(params, id)
			}
		}
		rows, err := conn.QueryContext(ctx, strings.Join(clauses, " UNION "), params...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		rows.Close()
		return rows.Err()
	}); err != nil {
		return nil, err
	}
	ids = UniqueStrings(ids)
	out := make([]map[string]any, 0, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		for start := 0; start < len(ids); start += 500 {
			end := minInt(start+500, len(ids))
			chunk := ids[start:end]
			params := make([]any, len(chunk))
			for i, id := range chunk {
				params[i] = id
			}
			rows, err := conn.QueryContext(ctx, `SELECT id,status,
				json_extract(payload,'$.task_type','$.input_directory','$.input_files','$.gap_plan','$.preset_id','$.file_organizer.organized_files') AS parts
				FROM tasks WHERE id IN (`+placeholders(len(chunk))+")", params...)
			if err != nil {
				return err
			}
			for rows.Next() {
				var id, status string
				var partsText sql.NullString
				if err := rows.Scan(&id, &status, &partsText); err != nil {
					rows.Close()
					return err
				}
				var parts []any
				if partsText.String != "" {
					_ = json.Unmarshal([]byte(partsText.String), &parts)
				}
				fields := []string{"task_type", "input_directory", "input_files", "gap_plan", "preset_id"}
				item := map[string]any{"id": id, "status": status}
				for i, name := range fields {
					if i < len(parts) {
						item[name] = parts[i]
					} else {
						item[name] = nil
					}
				}
				var organized any
				if len(parts) > 5 {
					organized = parts[5]
				}
				if organized != nil {
					item["file_organizer"] = map[string]any{"organized_files": organized}
				} else {
					item["file_organizer"] = map[string]any{}
				}
				out = append(out, item)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}
