package tasks

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const fileRowsLimit = 200_000

// FileState is one cached image validation entry (files table).
type FileState struct {
	Size    int64
	MtimeNS int64
	CtimeNS int64
	OK      bool
}

// CandidateKey keys candidate media records by (size, identity).
type CandidateKey struct {
	Size     int64
	Identity string
}

// MediaIndex owns media_index.db (3 tables: media, scan_cache, files).
type MediaIndex struct {
	dataDir string
	dbPath  string
	db      *sql.DB
	// Tasks is an optional shared TaskStore used for legacy evidence lookups.
	Tasks *TaskStore
}

// OpenMediaIndex opens/creates media_index.db under dataDir.
func OpenMediaIndex(dataDir string) (*MediaIndex, error) {
	absData := AbsPath(dataDir)
	if err := os.MkdirAll(absData, 0o755); err != nil {
		return nil, err
	}
	dbPath := filepath.Join(absData, FileMediaIndexDB)
	dsn := "file:" + filepath.ToSlash(dbPath) + "?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	m := &MediaIndex{dataDir: absData, dbPath: dbPath, db: db}
	if err := m.initSchema(context.Background()); err != nil {
		_ = db.Close()
		return nil, err
	}
	return m, nil
}

func (m *MediaIndex) Close() error {
	if m.db != nil {
		return m.db.Close()
	}
	return nil
}

func (m *MediaIndex) DB() *sql.DB { return m.db }

// DataDir returns the data directory backing this index.
func (m *MediaIndex) DataDir() string { return m.dataDir }

func (m *MediaIndex) initSchema(ctx context.Context) error {
	conn, err := m.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "PRAGMA journal_mode=WAL"); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys=ON"); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS media (path TEXT PRIMARY KEY,size INTEGER,identity TEXT,payload TEXT)`,
		`CREATE INDEX IF NOT EXISTS media_candidates ON media(size,identity)`,
		`CREATE TABLE IF NOT EXISTS scan_cache (scope TEXT PRIMARY KEY, signature TEXT, decision TEXT)`,
		`CREATE TABLE IF NOT EXISTS files (path TEXT PRIMARY KEY, size INTEGER, mtime_ns INTEGER, ctime_ns INTEGER, ok INTEGER, checked_at INTEGER)`,
	}
	for _, stmt := range stmts {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
			return err
		}
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		return err
	}
	return nil
}

// Key mirrors media_index.key.
func (m *MediaIndex) Key(path string) string { return PathKey(path) }

func (m *MediaIndex) withConn(ctx context.Context, fn func(*sql.Conn) error) error {
	conn, err := m.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys=ON"); err != nil {
		return err
	}
	return fn(conn)
}

// ScanCache mirrors media_index.scan_cache: decision != nil writes and returns
// nil; decision == nil reads a matching cached decision.
func (m *MediaIndex) ScanCache(ctx context.Context, scope, signature string, decision map[string]any) (map[string]any, error) {
	if decision != nil {
		encoded, err := DumpJSON(decision)
		if err != nil {
			return nil, err
		}
		err = m.withConn(ctx, func(conn *sql.Conn) error {
			if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
				return err
			}
			if _, err := conn.ExecContext(ctx, "INSERT OR REPLACE INTO scan_cache VALUES (?, ?, ?)", scope, signature, encoded); err != nil {
				_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
				return err
			}
			_, err := conn.ExecContext(ctx, "COMMIT")
			return err
		})
		return nil, err
	}
	var out map[string]any
	err := m.withConn(ctx, func(conn *sql.Conn) error {
		var raw string
		err := conn.QueryRowContext(ctx, "SELECT decision FROM scan_cache WHERE scope=? AND signature=?", scope, signature).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		out, err = jsonUnmarshalNumber([]byte(raw))
		return err
	})
	return out, err
}

// Lookup mirrors media_index.lookup.
func (m *MediaIndex) Lookup(ctx context.Context, path string) (map[string]any, error) {
	var out map[string]any
	err := m.withConn(ctx, func(conn *sql.Conn) error {
		var raw string
		err := conn.QueryRowContext(ctx, "SELECT payload FROM media WHERE path=?", PathKey(path)).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		out, err = jsonUnmarshalNumber([]byte(raw))
		return err
	})
	return out, err
}

// RecordsFor mirrors media_index.records_for.
func (m *MediaIndex) RecordsFor(ctx context.Context, paths []string) (map[string]map[string]any, error) {
	keys := UniqueStrings(func() []string {
		out := make([]string, len(paths))
		for i, p := range paths {
			out[i] = PathKey(p)
		}
		return out
	}())
	records := map[string]map[string]any{}
	for start := 0; start < len(keys); start += 500 {
		end := minInt(start+500, len(keys))
		chunk := keys[start:end]
		params := make([]any, len(chunk))
		for i, key := range chunk {
			params[i] = key
		}
		if err := m.withConn(ctx, func(conn *sql.Conn) error {
			rows, err := conn.QueryContext(ctx, "SELECT payload FROM media WHERE path IN ("+placeholders(len(chunk))+")", params...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var raw string
				if err := rows.Scan(&raw); err != nil {
					return err
				}
				record, err := jsonUnmarshalNumber([]byte(raw))
				if err != nil {
					return err
				}
				records[rawString(record, "path")] = record
			}
			return rows.Err()
		}); err != nil {
			return nil, err
		}
	}
	return records, nil
}

// Candidates mirrors media_index.candidates.
func (m *MediaIndex) Candidates(ctx context.Context, size int64, identityValue string) ([]map[string]any, error) {
	out := []map[string]any{}
	err := m.withConn(ctx, func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, "SELECT payload FROM media WHERE size=? AND identity=? LIMIT 8", size, identityValue)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw string
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			record, err := jsonUnmarshalNumber([]byte(raw))
			if err != nil {
				return err
			}
			out = append(out, record)
		}
		return rows.Err()
	})
	return out, err
}

// CandidatesFor mirrors media_index.candidates_for.
func (m *MediaIndex) CandidatesFor(ctx context.Context, videos []string) (map[CandidateKey][]map[string]any, map[string]bool, error) {
	identities := map[string]bool{}
	for _, video := range videos {
		value := Identity(strings.TrimSuffix(filepath.Base(video), filepath.Ext(video)))
		if value != "" {
			identities[value] = true
		}
	}
	identityList := make([]string, 0, len(identities))
	for value := range identities {
		identityList = append(identityList, value)
	}
	found := map[CandidateKey][]map[string]any{}
	for start := 0; start < len(identityList); start += 400 {
		end := minInt(start+400, len(identityList))
		chunk := identityList[start:end]
		params := make([]any, len(chunk))
		for i, value := range chunk {
			params[i] = value
		}
		if err := m.withConn(ctx, func(conn *sql.Conn) error {
			rows, err := conn.QueryContext(ctx, "SELECT size,identity,payload FROM media WHERE identity IN ("+placeholders(len(chunk))+")", params...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var size int64
				var identityValue, raw string
				if err := rows.Scan(&size, &identityValue, &raw); err != nil {
					return err
				}
				record, err := jsonUnmarshalNumber([]byte(raw))
				if err != nil {
					return err
				}
				key := CandidateKey{Size: size, Identity: identityValue}
				found[key] = append(found[key], record)
			}
			return rows.Err()
		}); err != nil {
			return nil, nil, err
		}
	}
	return found, identities, nil
}

// Validations mirrors media_index.validations.
func (m *MediaIndex) Validations(ctx context.Context, paths []string) (map[string]FileState, error) {
	keys := UniqueStrings(func() []string {
		out := make([]string, len(paths))
		for i, p := range paths {
			out[i] = PathKey(p)
		}
		return out
	}())
	found := map[string]FileState{}
	for start := 0; start < len(keys); start += 500 {
		end := minInt(start+500, len(keys))
		chunk := keys[start:end]
		params := make([]any, len(chunk))
		for i, key := range chunk {
			params[i] = key
		}
		if err := m.withConn(ctx, func(conn *sql.Conn) error {
			rows, err := conn.QueryContext(ctx, "SELECT path,size,mtime_ns,ctime_ns,ok FROM files WHERE path IN ("+placeholders(len(chunk))+")", params...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var pathValue string
				var size, mtime, ctime int64
				var ok int
				if err := rows.Scan(&pathValue, &size, &mtime, &ctime, &ok); err != nil {
					return err
				}
				found[pathValue] = FileState{Size: size, MtimeNS: mtime, CtimeNS: ctime, OK: ok != 0}
			}
			return rows.Err()
		}); err != nil {
			return nil, err
		}
	}
	return found, nil
}

// SaveValidations mirrors media_index.save_validations, pruning over 200k rows.
func (m *MediaIndex) SaveValidations(ctx context.Context, records map[string]FileState) (int, error) {
	if len(records) == 0 {
		return 0, nil
	}
	now := time.Now().Unix()
	paths := make([]string, 0, len(records))
	for p := range records {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	err := m.withConn(ctx, func(conn *sql.Conn) error {
		if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
			return err
		}
		rollback := func(err error) error {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
			return err
		}
		for _, p := range paths {
			state := records[p]
			ok := 0
			if state.OK {
				ok = 1
			}
			if _, err := conn.ExecContext(ctx, `INSERT INTO files(path,size,mtime_ns,ctime_ns,ok,checked_at) VALUES(?,?,?,?,?,?)
				ON CONFLICT(path) DO UPDATE SET size=excluded.size,mtime_ns=excluded.mtime_ns,
				ctime_ns=excluded.ctime_ns,ok=excluded.ok,checked_at=excluded.checked_at`,
				p, state.Size, state.MtimeNS, state.CtimeNS, ok, now); err != nil {
				return rollback(err)
			}
		}
		var total int
		if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM files").Scan(&total); err != nil {
			return rollback(err)
		}
		if total > fileRowsLimit {
			if _, err := conn.ExecContext(ctx, "DELETE FROM files WHERE path IN (SELECT path FROM files ORDER BY checked_at LIMIT ?)", total-fileRowsLimit); err != nil {
				return rollback(err)
			}
		}
		if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
			return rollback(err)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return len(records), nil
}

// Save mirrors media_index.save.
func (m *MediaIndex) Save(ctx context.Context, record map[string]any) error {
	key := PathKey(rawString(record, "path"))
	size, _ := toInt64(record["size"])
	identity := rawString(record, "identity")
	encoded, err := DumpJSON(record)
	if err != nil {
		return err
	}
	return m.withConn(ctx, func(conn *sql.Conn) error {
		if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO media VALUES(?,?,?,?) ON CONFLICT(path) DO UPDATE SET
			size=excluded.size,identity=excluded.identity,payload=excluded.payload`, key, size, identity, encoded); err != nil {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
			return err
		}
		_, err := conn.ExecContext(ctx, "COMMIT")
		return err
	})
}

func toInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case nil:
		return 0, false
	case int:
		return int64(n), true
	case int64:
		return n, true
	case float64:
		return int64(n), true
	case json.Number:
		i, err := n.Int64()
		return i, err == nil
	case string:
		i, err := strconv.ParseInt(strings.TrimSpace(n), 10, 64)
		return i, err == nil
	default:
		i, ok := ToInt(v)
		return int64(i), ok
	}
}

// FingerprintAlgorithmVersion identifies the exact recipe used by Fingerprint
// (sha256 over the decimal size plus the sorted 64 KiB blocks at offset 0,
// size/2-32768 and size-65536). Any change to the offsets, block size or
// hashing must bump this value so caches keyed on it recompute instead of
// trusting fingerprints produced by an older recipe.
const FingerprintAlgorithmVersion = "media-fingerprint-v1"

// Fingerprint mirrors media_index.fingerprint: sha256 over size + three blocks
// with a before/after stat consistency check.
func Fingerprint(path string) (string, error) {
	before, err := statPath(path)
	if err != nil {
		return "", err
	}
	digest := sha256.New()
	digest.Write([]byte(strconv.FormatInt(before.Size(), 10)))
	offsetSet := map[int64]bool{
		0:                                  true,
		maxInt64(0, before.Size()/2-32768): true,
		maxInt64(0, before.Size()-65536):   true,
	}
	offsets := make([]int64, 0, len(offsetSet))
	for offset := range offsetSet {
		offsets = append(offsets, offset)
	}
	sort.Slice(offsets, func(i, j int) bool { return offsets[i] < offsets[j] })
	f, err := openPath(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	buf := make([]byte, 65536)
	for _, offset := range offsets {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return "", err
		}
		n, readErr := io.ReadFull(f, buf)
		if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
			return "", readErr
		}
		digest.Write([]byte(strconv.FormatInt(offset, 10)))
		digest.Write(buf[:n])
	}
	after, err := statPath(path)
	if err != nil {
		return "", err
	}
	if before.Size() != after.Size() || before.ModTime().UnixNano() != after.ModTime().UnixNano() {
		return "", errors.New("文件在检查时变化，可能尚未下载完成")
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// LegacyEvidenceFor mirrors media_index.legacy_evidence_for.
func (m *MediaIndex) LegacyEvidenceFor(ctx context.Context, videos []string) (map[string]map[string]any, error) {
	folders := make([]string, 0)
	seenFolders := map[string]bool{}
	for _, video := range videos {
		folder := filepath.Dir(video)
		if !seenFolders[folder] {
			seenFolders[folder] = true
			folders = append(folders, folder)
		}
	}
	found := map[string]map[string]any{}
	if len(folders) == 0 {
		return found, nil
	}
	ts := m.Tasks
	var transient *TaskStore
	if ts == nil {
		opened, err := OpenTaskStore(m.dataDir)
		if err != nil {
			return found, nil
		}
		transient = opened
		ts = opened
		defer transient.Close()
	}
	foldersJSON, _ := DumpJSON(folders)
	err := ts.withRead(ctx, func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, `SELECT payload FROM tasks WHERE status='succeeded' AND
			(json_extract(payload,'$.image_output.save_dir') IN (SELECT value FROM json_each(?))
			OR json_extract(payload,'$.progress.output.save_dir') IN (SELECT value FROM json_each(?)))
			ORDER BY created_at DESC`, foldersJSON, foldersJSON)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw string
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			task, err := jsonUnmarshalNumber([]byte(raw))
			if err != nil {
				return err
			}
			organizer := MapValue(task["file_organizer"])
			paths := make([]string, 0)
			if organizer != nil {
				paths = ToStrings(organizer["organized_files"])
			}
			if len(paths) == 0 {
				paths = ToStrings(task["input_files"])
			}
			if len(paths) == 0 {
				paths = []string{rawString(task, "input_directory")}
			}
			artwork := map[string]any{}
			output := MapValue(task["image_output"])
			if output == nil {
				if progress := MapValue(task["progress"]); progress != nil {
					output = MapValue(progress["output"])
				}
			}
			for k, v := range output {
				artwork[k] = v
			}
			sources := MapValue(task["image_sources"])
			if sources == nil {
				if progress := MapValue(task["progress"]); progress != nil {
					sources = MapValue(progress["image_sources"])
				}
			}
			for k, v := range sources {
				artwork[k] = v
			}
			for _, p := range paths {
				if p == "" {
					continue
				}
				key := PathKey(p)
				if _, exists := found[key]; !exists {
					found[key] = map[string]any{"artwork": artwork}
				}
			}
		}
		return rows.Err()
	})
	if err != nil {
		return found, nil
	}
	return found, nil
}

// RememberTask mirrors media_index.remember_task.
func (m *MediaIndex) RememberTask(ctx context.Context, task Task) error {
	if task.Status() != TaskSucceeded || task.String("task_type") == "scan" {
		return nil
	}
	organizer := MapValue(task["file_organizer"])
	paths := make([]string, 0)
	if organizer != nil {
		paths = ToStrings(organizer["organized_files"])
	}
	if len(paths) == 0 {
		paths = ToStrings(task["input_files"])
	}
	if len(paths) == 0 {
		paths = []string{task.String("input_directory")}
	}
	sources := MapValue(task["image_sources"])
	if sources == nil {
		if progress := MapValue(task["progress"]); progress != nil {
			sources = MapValue(progress["image_sources"])
		}
	}
	output := MapValue(task["image_output"])
	if output == nil {
		if progress := MapValue(task["progress"]); progress != nil {
			output = MapValue(progress["output"])
		}
	}
	inspector := NewInspector(InspectorConfig{Media: m, Tasks: m.Tasks, NoStabilityWait: true})
	for _, p := range paths {
		if p == "" {
			continue
		}
		info, statErr := statPath(p)
		if statErr != nil || info.IsDir() {
			continue
		}
		decision := inspector.Classify(ctx, p, false)
		if !ToBool(decision["metadata_valid"]) {
			continue
		}
		previous, _ := m.Lookup(ctx, p)
		artwork := map[string]any{}
		if output != nil && rawString(output, "fanart_file") != "" {
			for k, v := range output {
				artwork[k] = v
			}
			for k, v := range sources {
				artwork[k] = v
			}
		} else if previous != nil {
			if prevArtwork := MapValue(previous["artwork"]); prevArtwork != nil {
				for k, v := range prevArtwork {
					artwork[k] = v
				}
			}
		}
		fingerprint, fpErr := Fingerprint(p)
		if fpErr != nil {
			continue
		}
		originalPaths := make([]any, 0)
		if organizer != nil {
			originalPaths = interfaceSlice(ToStrings(organizer["original_files"]))
		}
		if len(originalPaths) == 0 {
			originalPaths = interfaceSlice(ToStrings(task["input_files"]))
		}
		if len(originalPaths) == 0 {
			originalPaths = interfaceSlice([]string{task.String("input_directory")})
		}
		record := map[string]any{
			"path": PathKey(p), "size": info.Size(), "mtime_ns": info.ModTime().UnixNano(),
			"identity": rawString(decision, "identity"), "fingerprint": fingerprint,
			"nfo": rawString(decision, "nfo"), "artwork": artwork, "original_paths": originalPaths,
		}
		if previous != nil {
			for k, v := range previous {
				if _, exists := record[k]; !exists {
					record[k] = v
				}
			}
		}
		if err := m.Save(ctx, record); err != nil {
			return fmt.Errorf("保存媒体索引失败: %w", err)
		}
	}
	return nil
}
