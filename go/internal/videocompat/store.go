package videocompat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	_ "modernc.org/sqlite"
)

// The compatibility cache lives in a small SQLite database next to the other
// lightweight stores (<dataDir>/video-compatibility.sqlite3). Older builds
// wrote <dataDir>/video-compatibility.json; New imports that file once when the
// database has no rows, then renames it so no JSON is read or written again.
const (
	cacheFileName       = "video-compatibility.sqlite3"
	legacyCacheFileName = "video-compatibility.json"
	cacheSchemaVersion  = 1
)

var errCompatStoreClosed = errors.New("videocompat store closed")

var errUnsupportedSchema = errors.New("unsupported videocompat schema version")

var compatSchemaStatements = []string{
	`CREATE TABLE IF NOT EXISTS meta (
		key TEXT PRIMARY KEY,
		value TEXT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS entries (
		path TEXT PRIMARY KEY,
		film_ids TEXT NOT NULL DEFAULT 'null',
		title TEXT NOT NULL DEFAULT '',
		dvdid TEXT NOT NULL DEFAULT '',
		size INTEGER NOT NULL DEFAULT 0,
		mtime_ns INTEGER NOT NULL DEFAULT 0,
		checked_at TEXT NOT NULL DEFAULT '',
		state TEXT NOT NULL DEFAULT '',
		reason TEXT NOT NULL DEFAULT '',
		container TEXT NOT NULL DEFAULT '',
		video_codec TEXT NOT NULL DEFAULT '',
		missing_ctts INTEGER NOT NULL DEFAULT 0,
		has_b_frames INTEGER NOT NULL DEFAULT 0,
		risk INTEGER NOT NULL DEFAULT 0,
		detect_method TEXT NOT NULL DEFAULT '',
		video_tracks INTEGER NOT NULL DEFAULT 0
	)`,
}

type cacheFile struct {
	Version   int               `json:"version"`
	UpdatedAt string            `json:"updated_at"`
	Revision  string            `json:"revision"`
	Entries   map[string]*Entry `json:"entries"`
}

const cacheVersion = 1

type compatStore struct {
	mu     sync.Mutex
	path   string
	db     *sql.DB
	closed bool
}

// newCompatStore opens (or creates) the SQLite cache. A corrupt database file
// is moved aside and recreated empty; if the database still cannot be opened
// the service keeps working with an in-memory cache only.
func newCompatStore(dataDir string) *compatStore {
	st := &compatStore{path: filepath.Join(dataDir, cacheFileName)}
	st.mu.Lock()
	err := st.openLocked()
	st.mu.Unlock()
	if err == nil {
		return st
	}
	if !errors.Is(err, errUnsupportedSchema) && st.quarantineCorrupt() {
		st.mu.Lock()
		retryErr := st.openLocked()
		st.mu.Unlock()
		if retryErr == nil {
			log.Printf("videocompat: unreadable SQLite cache moved aside; rebuilt empty cache")
			return st
		}
	}
	log.Printf("videocompat: SQLite cache unavailable; using in-memory cache only")
	return st
}

func compatDSN(path string) string {
	return "file:" + filepath.ToSlash(path) + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
}

// openLocked creates the parent directory, opens the database with
// WAL/busy_timeout and ensures the schema. Callers hold st.mu.
func (st *compatStore) openLocked() error {
	if st.closed {
		return errCompatStoreClosed
	}
	if st.db != nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(st.path), 0o755); err != nil {
		return err
	}
	// Pre-create the database with 0600 so it never appears group/world
	// readable before the chmod fallback below runs.
	if info, err := os.Stat(st.path); errors.Is(err, os.ErrNotExist) {
		file, createErr := os.OpenFile(st.path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
		if createErr == nil {
			_ = file.Close()
		} else if !errors.Is(createErr, os.ErrExist) {
			return createErr
		}
	} else if err != nil {
		return err
	} else if info.IsDir() {
		return fmt.Errorf("videocompat cache path is a directory")
	}
	_ = os.Chmod(st.path, 0o600)

	db, err := sql.Open("sqlite", compatDSN(st.path))
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(1)
	ctx := context.Background()
	if err := ensureCompatSchema(ctx, db); err != nil {
		_ = db.Close()
		return err
	}
	st.db = db
	return nil
}

func ensureCompatSchema(ctx context.Context, db *sql.DB) error {
	for _, statement := range compatSchemaStatements {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	var version int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version > cacheSchemaVersion {
		return fmt.Errorf("%w: %d", errUnsupportedSchema, version)
	}
	if version == 0 {
		if _, err := db.ExecContext(ctx, "PRAGMA user_version=1"); err != nil {
			return err
		}
	}
	// Future schema changes (version < cacheSchemaVersion) migrate here before
	// the version is bumped.
	return nil
}

// quarantineCorrupt moves an unreadable database (and its WAL sidecars) out of
// the way so the next open starts clean. Cache data is always rebuildable.
func (st *compatStore) quarantineCorrupt() bool {
	info, err := os.Stat(st.path)
	if err != nil || info.IsDir() || info.Size() == 0 {
		return false
	}
	target := st.path + ".corrupt"
	_ = os.Remove(target)
	if err := os.Rename(st.path, target); err != nil {
		return false
	}
	_ = os.Remove(st.path + "-wal")
	_ = os.Remove(st.path + "-shm")
	return true
}

// load reads all entries plus the persisted meta fields. Invalid rows are
// skipped rather than allowed to surface as bogus verdicts.
func (st *compatStore) load() (map[string]*Entry, string, string, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.closed {
		return nil, "", "", errCompatStoreClosed
	}
	if st.db == nil {
		if err := st.openLocked(); err != nil {
			return nil, "", "", err
		}
	}
	meta := map[string]string{}
	metaRows, err := st.db.Query(`SELECT key, value FROM meta`)
	if err != nil {
		return nil, "", "", err
	}
	for metaRows.Next() {
		var key, value string
		if err := metaRows.Scan(&key, &value); err != nil {
			metaRows.Close()
			return nil, "", "", err
		}
		meta[key] = value
	}
	if err := metaRows.Err(); err != nil {
		metaRows.Close()
		return nil, "", "", err
	}
	metaRows.Close()

	entries := map[string]*Entry{}
	if version := meta["cache_version"]; version != "" {
		if parsed, err := strconv.Atoi(version); err != nil || parsed != cacheVersion {
			// Written by an incompatible build: ignore cached rows and let
			// the next scan recompute them.
			return entries, "", "", nil
		}
	}

	rows, err := st.db.Query(`SELECT path, film_ids, title, dvdid, size, mtime_ns, checked_at,
		state, reason, container, video_codec, missing_ctts, has_b_frames, risk, detect_method, video_tracks
		FROM entries`)
	if err != nil {
		return nil, "", "", err
	}
	defer rows.Close()
	skipped := 0
	for rows.Next() {
		entry, ok, err := scanCompatEntry(rows)
		if err != nil {
			return nil, "", "", err
		}
		if !ok {
			skipped++
			continue
		}
		entries[entry.Path] = entry
	}
	if err := rows.Err(); err != nil {
		return nil, "", "", err
	}
	if skipped > 0 {
		log.Printf("videocompat: ignored %d invalid cached entries", skipped)
	}
	return entries, meta["updated_at"], meta["revision"], nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanCompatEntry(row rowScanner) (*Entry, bool, error) {
	var (
		path, filmIDsJSON, title, dvdid, checkedAt string
		size, mtimeNS                              int64
		state, reason, container, videoCodec       string
		detectMethod                               string
		missingCtts, hasB, risk                    int
		videoTracks                                int
	)
	if err := row.Scan(&path, &filmIDsJSON, &title, &dvdid, &size, &mtimeNS, &checkedAt,
		&state, &reason, &container, &videoCodec, &missingCtts, &hasB, &risk, &detectMethod, &videoTracks); err != nil {
		return nil, false, err
	}
	path = strings.TrimSpace(path)
	if path == "" || !validResultState(state) {
		return nil, false, nil
	}
	if missingCtts < 0 || missingCtts > 1 || hasB < 0 || hasB > 1 || risk < 0 || risk > 1 {
		return nil, false, nil
	}
	var filmIDs []string
	if strings.TrimSpace(filmIDsJSON) != "" {
		if err := json.Unmarshal([]byte(filmIDsJSON), &filmIDs); err != nil {
			return nil, false, nil
		}
	}
	return &Entry{
		Path:      path,
		FilmIDs:   filmIDs,
		Title:     title,
		DVDID:     dvdid,
		Size:      size,
		MTimeNS:   mtimeNS,
		CheckedAt: checkedAt,
		Result: Result{
			State:        state,
			Reason:       reason,
			Container:    container,
			VideoCodec:   videoCodec,
			MissingCtts:  missingCtts == 1,
			HasBFrames:   hasB == 1,
			Risk:         risk == 1,
			DetectMethod: detectMethod,
			VideoTracks:  videoTracks,
		},
	}, true, nil
}

func validResultState(state string) bool {
	switch state {
	case "ok", "unsupported", "error", "missing":
		return true
	}
	return false
}

// save writes the complete cache snapshot in one transaction: every entry is
// upserted, stale paths are deleted, and meta is updated. Any failure rolls
// the whole transaction back so the previous cache stays intact.
func (st *compatStore) save(entries map[string]*Entry, updatedAt, revision string) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.closed {
		return errCompatStoreClosed
	}
	if st.db == nil {
		if err := st.openLocked(); err != nil {
			return err
		}
	}
	tx, err := st.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	// Delete rows that are no longer part of the snapshot.
	rows, err := tx.Query(`SELECT path FROM entries`)
	if err != nil {
		return err
	}
	var stale []string
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			rows.Close()
			return err
		}
		if _, keep := entries[path]; !keep {
			stale = append(stale, path)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, path := range stale {
		if _, err := tx.Exec(`DELETE FROM entries WHERE path=?`, path); err != nil {
			return err
		}
	}

	stmt, err := tx.Prepare(`INSERT INTO entries(
			path, film_ids, title, dvdid, size, mtime_ns, checked_at,
			state, reason, container, video_codec, missing_ctts, has_b_frames,
			risk, detect_method, video_tracks)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(path) DO UPDATE SET
			film_ids=excluded.film_ids,
			title=excluded.title,
			dvdid=excluded.dvdid,
			size=excluded.size,
			mtime_ns=excluded.mtime_ns,
			checked_at=excluded.checked_at,
			state=excluded.state,
			reason=excluded.reason,
			container=excluded.container,
			video_codec=excluded.video_codec,
			missing_ctts=excluded.missing_ctts,
			has_b_frames=excluded.has_b_frames,
			risk=excluded.risk,
			detect_method=excluded.detect_method,
			video_tracks=excluded.video_tracks`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for path, entry := range entries {
		if entry == nil {
			continue
		}
		filmIDsJSON, err := json.Marshal(entry.FilmIDs)
		if err != nil {
			return err
		}
		res := entry.Result
		if _, err := stmt.Exec(
			path, string(filmIDsJSON), entry.Title, entry.DVDID, entry.Size, entry.MTimeNS, entry.CheckedAt,
			res.State, res.Reason, res.Container, res.VideoCodec, boolInt(res.MissingCtts), boolInt(res.HasBFrames),
			boolInt(res.Risk), res.DetectMethod, res.VideoTracks,
		); err != nil {
			return err
		}
	}

	metaStmt, err := tx.Prepare(`INSERT INTO meta(key, value) VALUES(?, ?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`)
	if err != nil {
		return err
	}
	defer metaStmt.Close()
	for key, value := range map[string]string{
		"cache_version":  strconv.Itoa(cacheVersion),
		"schema_version": strconv.Itoa(cacheSchemaVersion),
		"updated_at":     updatedAt,
		"revision":       revision,
	} {
		if _, err := metaStmt.Exec(key, value); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

// migrateLegacyJSON imports an existing video-compatibility.json when the
// SQLite cache has no entries. It validates the version and each entry, writes
// everything in one transaction, and only then renames the JSON file aside so
// the cache never falls back to JSON again.
func (st *compatStore) migrateLegacyJSON() (int, bool) {
	legacyPath := filepath.Join(filepath.Dir(st.path), legacyCacheFileName)
	raw, err := os.ReadFile(legacyPath)
	if err != nil {
		return 0, false
	}
	var file cacheFile
	if err := json.Unmarshal(raw, &file); err != nil || file.Version != cacheVersion {
		log.Printf("videocompat: legacy JSON cache ignored (invalid version or format)")
		return 0, false
	}
	entries := map[string]*Entry{}
	for key, entry := range file.Entries {
		if entry == nil {
			continue
		}
		path := strings.TrimSpace(entry.Path)
		if path == "" {
			path = strings.TrimSpace(key)
		}
		if path == "" {
			continue
		}
		path = filepath.Clean(path)
		if !validResultState(entry.Result.State) {
			continue
		}
		clone := cloneEntry(entry)
		clone.Path = path
		entries[path] = clone
	}
	if len(file.Entries) > 0 && len(entries) == 0 {
		log.Printf("videocompat: legacy JSON cache had no valid entries; left untouched")
		return 0, false
	}
	if err := st.save(entries, file.UpdatedAt, file.Revision); err != nil {
		log.Printf("videocompat: legacy JSON cache migration failed; legacy file kept")
		return 0, false
	}
	if err := os.Rename(legacyPath, legacyPath+".migrated"); err != nil {
		if removeErr := os.Remove(legacyPath); removeErr != nil {
			log.Printf("videocompat: legacy JSON cache migrated but old file could not be removed")
		}
	}
	log.Printf("videocompat: migrated %d cached entries from legacy JSON to SQLite", len(entries))
	return len(entries), true
}

func (st *compatStore) close() {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.closed {
		return
	}
	st.closed = true
	if st.db != nil {
		_ = st.db.Close()
		st.db = nil
	}
}
