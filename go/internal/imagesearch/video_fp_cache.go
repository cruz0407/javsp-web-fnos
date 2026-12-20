package imagesearch

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"

	"javsp-go/internal/tasks"
)

// videoFingerprintCacheSchema lives in the index's own SQLite database
// (image-search.sqlite3). Keeping it next to the image rows means the scan
// never contends with media_index.db, writes happen in the scan's existing
// final transaction, and an old database gains the table through CREATE TABLE
// IF NOT EXISTS (existing rows are untouched; the first scan after the upgrade
// re-reads each video once to populate the validated cache).
const videoFingerprintCacheSchema = `
CREATE TABLE IF NOT EXISTS video_fingerprints (
    path TEXT PRIMARY KEY,
    fingerprint TEXT NOT NULL,
    algo TEXT NOT NULL,
    size INTEGER NOT NULL,
    mtime_ns INTEGER NOT NULL,
    ctime_ns INTEGER NOT NULL,
    dev INTEGER NOT NULL,
    ino INTEGER NOT NULL
);`

const fingerprintHexLen = 64

// videoFileID is the validated identity of a video file at the moment its
// fingerprint was computed. It intentionally goes beyond size+mtime:
//
//   - dev/ino detect replacement and path reuse (a different file at the same
//     path, even with identical size and mtime, gets a new identity);
//   - ctime detects in-place rewrites even when the writer restored mtime;
//   - size+mtime remain included so ordinary changes are cheap to detect.
//
// Platforms/filesystems that cannot provide this metadata return ok=false from
// the platform identity function; callers then fall back to the original
// tasks.Fingerprint read path.
type videoFileID struct {
	size    int64
	mtimeNs int64
	ctimeNs int64
	dev     uint64
	ino     uint64
}

// Seams for tests; production uses the real implementations.
var (
	videoFingerprintFn = tasks.Fingerprint
	videoIdentityFn    = videoFileIdentity
)

var errVideoChangedDuringScan = errors.New("video changed while its fingerprint was being computed")

type videoFingerprintCacheRow struct {
	path        string
	fingerprint string
	algo        string
	id          videoFileID
}

// videoFingerprintCacheState collects cache writes for one scan. Lookups are
// single primary-key reads per video; writes are deferred to the scan's final
// transaction so unchanged scans never write to the cache.
type videoFingerprintCacheState struct {
	rebuild bool
	pending []videoFingerprintCacheRow
}

func (c *videoFingerprintCacheState) remember(path, fingerprint string, id videoFileID) {
	if c == nil || !validFingerprintHex(fingerprint) {
		return
	}
	c.pending = append(c.pending, videoFingerprintCacheRow{
		path:        path,
		fingerprint: fingerprint,
		algo:        tasks.FingerprintAlgorithmVersion,
		id:          id,
	})
}

func validFingerprintHex(value string) bool {
	if len(value) != fingerprintHexLen {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

// videoStatIdentity mirrors fileStamp's regular-file/symlink checks (the
// previous precondition in scanFilm) and additionally returns the validated
// identity when the platform can provide one.
func videoStatIdentity(path string) (videoFileID, bool, error) {
	info, err := os.Stat(path)
	if err != nil {
		return videoFileID{}, false, err
	}
	if !info.Mode().IsRegular() {
		return videoFileID{}, false, errors.New("不是普通文件")
	}
	if linfo, err := os.Lstat(path); err == nil && linfo.Mode()&os.ModeSymlink != 0 {
		return videoFileID{}, false, errors.New("不是普通文件")
	}
	id, ok := videoIdentityFn(path, info)
	return id, ok, nil
}

// loadVideoFingerprintRow reads one cache row. Any error (missing row, old or
// abnormal table, lock/IO error) is treated as a cache miss so the scan falls
// back to the original read path instead of failing.
func loadVideoFingerprintRow(ctx context.Context, db *sql.DB, key string) (videoFingerprintCacheRow, bool) {
	var row videoFingerprintCacheRow
	err := db.QueryRowContext(ctx,
		`SELECT fingerprint,algo,size,mtime_ns,ctime_ns,dev,ino FROM video_fingerprints WHERE path=?`, key).
		Scan(&row.fingerprint, &row.algo, &row.id.size, &row.id.mtimeNs, &row.id.ctimeNs, &row.id.dev, &row.id.ino)
	if err != nil {
		return videoFingerprintCacheRow{}, false
	}
	row.path = key
	return row, true
}

// videoFingerprint returns the video's fingerprint, reusing a cached value
// only when the cached identity matches the current stat identity exactly AND
// the fingerprint algorithm version is current AND the cached value looks like
// a real sha256 hex digest. Forced rebuilds (rebuild=true) always re-read.
//
// On a miss the original tasks.Fingerprint path runs. When an identity is
// supported, the file is re-checked after the read; a file that changed during
// the read is neither cached nor bound in this scan (same intent as the
// before/after check inside tasks.Fingerprint, but also covering ctime/inode
// changes that preserve size+mtime).
func (i *ImageIndex) videoFingerprint(ctx context.Context, db *sql.DB, video string, cache *videoFingerprintCacheState) (string, error) {
	key := tasks.PathKey(video)
	id, supported, err := videoStatIdentity(video)
	if err != nil {
		return "", err
	}
	if supported && cache != nil && !cache.rebuild {
		if row, ok := loadVideoFingerprintRow(ctx, db, key); ok &&
			row.algo == tasks.FingerprintAlgorithmVersion &&
			validFingerprintHex(row.fingerprint) &&
			row.id == id {
			return row.fingerprint, nil
		}
	}
	fingerprint, err := videoFingerprintFn(video)
	if err != nil {
		return "", err
	}
	if supported {
		after, okAfter, statErr := videoStatIdentity(video)
		if statErr != nil || !okAfter || after != id {
			return "", errVideoChangedDuringScan
		}
		cache.remember(key, fingerprint, id)
	}
	return fingerprint, nil
}

// flushVideoFingerprintCache writes the scan's pending cache rows inside the
// existing final transaction. A best-effort SAVEPOINT keeps cache maintenance
// (for example an abnormal/old cache table) from failing the index update.
func flushVideoFingerprintCache(ctx context.Context, tx *sql.Tx, cache *videoFingerprintCacheState) {
	if cache == nil || (!cache.rebuild && len(cache.pending) == 0) {
		return
	}
	if _, err := tx.ExecContext(ctx, "SAVEPOINT video_fp_cache"); err != nil {
		return
	}
	ok := true
	if cache.rebuild {
		if _, err := tx.ExecContext(ctx, "DELETE FROM video_fingerprints"); err != nil {
			ok = false
		}
	}
	for _, row := range cache.pending {
		if !ok {
			break
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT OR REPLACE INTO video_fingerprints(path,fingerprint,algo,size,mtime_ns,ctime_ns,dev,ino) VALUES(?,?,?,?,?,?,?,?)`,
			row.path, row.fingerprint, row.algo, row.id.size, row.id.mtimeNs, row.id.ctimeNs, row.id.dev, row.id.ino); err != nil {
			ok = false
		}
	}
	if ok {
		_, _ = tx.ExecContext(ctx, "RELEASE SAVEPOINT video_fp_cache")
		return
	}
	_, _ = tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT video_fp_cache")
	_, _ = tx.ExecContext(ctx, "RELEASE SAVEPOINT video_fp_cache")
}