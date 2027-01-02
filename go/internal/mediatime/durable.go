package mediatime

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// DurableFileName is the stable, non-clearable SQLite store for each film's
// original creation position. Clearing the repair list (jobs/commits/events),
// clearing the task list, deleting backups or restarting never removes it.
const DurableFileName = "media_creation_time.sqlite3"

const (
	durableSourceOriginal  = "original"
	durableSourceFirstSeen = "first_seen"
	durableMaxRows         = 200000
	// firstSeenCapTolerance avoids capping a normal file whose btime differs
	// from its recorded timestamp by small clock/timezone skew while still
	// treating a repair-rewritten inode (hours/days newer) as "明显更新".
	firstSeenCapTolerance = int64(time.Hour)
)

const durableSchema = `CREATE TABLE IF NOT EXISTS media_creation_time (
	key TEXT PRIMARY KEY,
	time_ns INTEGER NOT NULL,
	source TEXT NOT NULL DEFAULT '',
	updated_at TEXT NOT NULL DEFAULT ''
)`

// durableValue is one persisted creation-time row. source "original" is the
// authoritative pre-repair/original creation time (always wins over the current
// inode's btime); "first_seen" is the earliest library first-record time, used
// only to cap a current birth time that is demonstrably newer than first entry.
type durableValue struct {
	timeNS int64
	source string
}

// FirstSeenRecord is one film's earliest known library entry time used to
// backfill legacy repaired films whose repair ledger is already gone.
type FirstSeenRecord struct {
	IDs    []string
	Paths  []string
	TimeNS int64
}

func durableKeys(ids, paths []string) []string {
	seen := map[string]bool{}
	keys := make([]string, 0, len(ids)+len(paths))
	add := func(key string) {
		if key == "" || seen[key] {
			return
		}
		seen[key] = true
		keys = append(keys, key)
	}
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id != "" {
			add("film:" + id)
		}
	}
	for _, raw := range paths {
		canonical := canonicalPath(raw)
		if canonical == "" {
			continue
		}
		add("file:" + canonical)
		if slash := strings.ReplaceAll(canonical, "\\", "/"); slash != canonical {
			add("file:" + slash)
		}
	}
	return keys
}

func openDurableWrite(dataDir string) (*sql.DB, error) {
	dataDir = strings.TrimSpace(dataDir)
	if dataDir == "" {
		return nil, errors.New("data directory is required")
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, err
	}
	dbPath := filepath.Join(dataDir, DurableFileName)
	dsn := "file:" + filepath.ToSlash(dbPath) +
		"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(durableSchema); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

func mergeDurableUpdate(updates map[string]durableValue, key string, incoming durableValue) {
	if key == "" || incoming.timeNS <= 0 {
		return
	}
	existing, ok := updates[key]
	if !ok {
		updates[key] = incoming
		return
	}
	earliest := incoming.timeNS
	if existing.timeNS > 0 && existing.timeNS < earliest {
		earliest = existing.timeNS
	}
	source := incoming.source
	if existing.source == durableSourceOriginal || incoming.source == durableSourceOriginal {
		source = durableSourceOriginal
	}
	updates[key] = durableValue{timeNS: earliest, source: source}
}

func writeDurableUpdates(dataDir string, updates map[string]durableValue) error {
	if len(updates) == 0 {
		return nil
	}
	db, err := openDurableWrite(dataDir)
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for key, incoming := range updates {
		if key == "" || incoming.timeNS <= 0 {
			continue
		}
		next := incoming
		var existingNS sql.NullInt64
		var existingSource sql.NullString
		qerr := tx.QueryRow(`SELECT time_ns,source FROM media_creation_time WHERE key=?`, key).Scan(&existingNS, &existingSource)
		switch {
		case qerr == nil:
			existingTime := existingNS.Int64
			if incoming.source == durableSourceFirstSeen && existingSource.String == durableSourceOriginal {
				continue // a real original time is never replaced by first-seen
			}
			if existingTime > 0 && existingTime < next.timeNS {
				next.timeNS = existingTime
			}
			if incoming.source == durableSourceOriginal || existingSource.String == durableSourceOriginal {
				next.source = durableSourceOriginal
			}
		case errors.Is(qerr, sql.ErrNoRows):
		default:
			return qerr
		}
		if _, err := tx.Exec(`INSERT INTO media_creation_time(key,time_ns,source,updated_at) VALUES(?,?,?,?)
			ON CONFLICT(key) DO UPDATE SET time_ns=excluded.time_ns,source=excluded.source,updated_at=excluded.updated_at`,
			key, next.timeNS, next.source, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// RecordOriginalTime persists a film's pre-repair (or first-index) original
// creation time into the durable store. It is keyed by every film/task ID and
// exact candidate path so later clears, restarts and rescans still resolve the
// film's original library position. The earliest recorded original time wins.
func RecordOriginalTime(dataDir string, ids, paths []string, timeNS int64) error {
	if timeNS <= 0 {
		return nil
	}
	keys := durableKeys(ids, paths)
	if len(keys) == 0 {
		return nil
	}
	updates := make(map[string]durableValue, len(keys))
	for _, key := range keys {
		updates[key] = durableValue{timeNS: timeNS, source: durableSourceOriginal}
	}
	return writeDurableUpdates(dataDir, updates)
}

// BackfillDurableTimes migrates existing data: repair ledger original times
// still present in video-repair.sqlite3 are copied as authoritative originals,
// and library first-record times are recorded as first_seen caps so legacy
// repaired films whose ledger was already cleared keep their original position.
func BackfillDurableTimes(dataDir string, records []FirstSeenRecord) error {
	updates := map[string]durableValue{}
	if strings.TrimSpace(dataDir) != "" {
		if info, err := os.Stat(filepath.Join(dataDir, repairDBFileName)); err == nil && !info.IsDir() {
			resolver := NewResolver(dataDir)
			repairs := resolver.loadRepairOriginalTimes(context.Background())
			for filmID, value := range repairs {
				if !value.OK || value.NS <= 0 {
					continue
				}
				for _, key := range durableKeys([]string{filmID}, nil) {
					mergeDurableUpdate(updates, key, durableValue{timeNS: value.NS, source: durableSourceOriginal})
				}
			}
		}
	}
	for _, record := range records {
		if record.TimeNS <= 0 {
			continue
		}
		for _, key := range durableKeys(record.IDs, record.Paths) {
			mergeDurableUpdate(updates, key, durableValue{timeNS: record.TimeNS, source: durableSourceFirstSeen})
		}
	}
	if len(updates) == 0 {
		return nil
	}
	return writeDurableUpdates(dataDir, updates)
}

// LookupOriginalTime returns the earliest durable authoritative original time
// for the film IDs/paths. First-seen caps are not returned.
func LookupOriginalTime(dataDir string, ids, paths []string) (int64, bool) {
	keys := durableKeys(ids, paths)
	values := lookupDurableKeys(dataDir, keys)
	best := int64(0)
	for _, key := range keys {
		value, ok := values[key]
		if !ok || value.source != durableSourceOriginal || value.timeNS <= 0 {
			continue
		}
		if best == 0 || value.timeNS < best {
			best = value.timeNS
		}
	}
	return best, best > 0
}

func lookupDurableKeys(dataDir string, keys []string) map[string]durableValue {
	found := map[string]durableValue{}
	if len(keys) == 0 || strings.TrimSpace(dataDir) == "" {
		return found
	}
	dbPath := filepath.Join(dataDir, DurableFileName)
	if info, err := os.Stat(dbPath); err != nil || info.IsDir() {
		return found
	}
	dsn := "file:" + filepath.ToSlash(dbPath) + "?mode=ro&_pragma=busy_timeout(1000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return found
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, key := range keys {
		var ns sql.NullInt64
		var source string
		if err := db.QueryRow(`SELECT time_ns,source FROM media_creation_time WHERE key=?`, key).Scan(&ns, &source); err != nil {
			continue
		}
		if ns.Valid && ns.Int64 > 0 {
			found[key] = durableValue{timeNS: ns.Int64, source: source}
		}
	}
	return found
}

func (r *Resolver) loadDurableTimesCached(ctx context.Context, now time.Time) map[string]durableValue {
	r.mu.Lock()
	if r.durableTimes != nil && now.Before(r.durableExpiry) {
		cached := r.durableTimes
		r.mu.Unlock()
		return cached
	}
	r.mu.Unlock()
	loaded := r.loadDurableTimes(ctx)
	if ctx != nil && ctx.Err() != nil {
		return loaded
	}
	r.mu.Lock()
	r.durableTimes = loaded
	r.durableExpiry = now.Add(CacheTTL)
	r.mu.Unlock()
	return loaded
}

func (r *Resolver) loadDurableTimes(ctx context.Context) map[string]durableValue {
	found := map[string]durableValue{}
	if r == nil || strings.TrimSpace(r.dataDir) == "" {
		return found
	}
	dbPath := filepath.Join(r.dataDir, DurableFileName)
	if info, err := os.Stat(dbPath); err != nil || info.IsDir() {
		return found
	}
	dsn := "file:" + filepath.ToSlash(dbPath) + "?mode=ro&_pragma=busy_timeout(1000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return found
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if ctx == nil {
		ctx = context.Background()
	}
	rows, err := db.QueryContext(ctx, `SELECT key,time_ns,source FROM media_creation_time ORDER BY updated_at DESC LIMIT ?`, durableMaxRows)
	if err != nil {
		return found
	}
	defer rows.Close()
	for rows.Next() {
		var key, source string
		var ns sql.NullInt64
		if scanErr := rows.Scan(&key, &ns, &source); scanErr != nil {
			continue
		}
		if ns.Valid && ns.Int64 > 0 {
			found[strings.TrimSpace(key)] = durableValue{timeNS: ns.Int64, source: source}
		}
	}
	return found
}

func lookupDurableByKeys(durable map[string]durableValue, keys []string, source string) (int64, bool) {
	best := int64(0)
	for _, key := range keys {
		value, ok := durable[key]
		if !ok || value.source != source || value.timeNS <= 0 {
			continue
		}
		if best == 0 || value.timeNS < best {
			best = value.timeNS
		}
	}
	return best, best > 0
}

func durableLookupKeys(ids []string, slots []pathSlot) []string {
	keys := make([]string, 0, len(ids)+4*len(slots))
	seen := map[string]bool{}
	add := func(key string) {
		if key == "" || seen[key] {
			return
		}
		seen[key] = true
		keys = append(keys, key)
	}
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id != "" {
			add("film:" + id)
		}
	}
	for _, slot := range slots {
		for _, lookup := range slot.lookups {
			add("file:" + lookup)
		}
	}
	return keys
}

func lookupDurableOriginal(durable map[string]durableValue, ids []string, slots []pathSlot) (int64, bool) {
	return lookupDurableByKeys(durable, durableLookupKeys(ids, slots), durableSourceOriginal)
}

func lookupDurableFirstSeen(durable map[string]durableValue, ids []string, slots []pathSlot) (int64, bool) {
	return lookupDurableByKeys(durable, durableLookupKeys(ids, slots), durableSourceFirstSeen)
}

// applyFirstSeenCap keeps a legacy repaired film at its first-entry position:
// when the current file's birth time is later than first-seen (the repair
// created a new inode after the film was already in the library), the earlier
// first-seen time wins. A new batch whose birth time is earlier than the first
// record keeps its birth time; mtime/media_index fallbacks are only capped when
// an explicit durable first_seen row exists.
func applyFirstSeenCap(raw Time, queryFirstSeen, durableFirst int64, hasDurableFirst bool) Time {
	capNS := int64(0)
	if raw.kind == timeKindBirth {
		for _, candidate := range []int64{queryFirstSeen, durableFirst} {
			if candidate > 0 && (capNS == 0 || candidate < capNS) {
				capNS = candidate
			}
		}
	} else if hasDurableFirst && durableFirst > 0 {
		capNS = durableFirst
	}
	if capNS > 0 && raw.NS > capNS+firstSeenCapTolerance {
		return Time{NS: capNS, OK: true, kind: timeKindDurable}
	}
	return raw
}
