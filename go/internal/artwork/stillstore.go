package artwork

import (
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"image"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"
)

// Phase 2 file-page work: persistent still decision cache.
//
// A cold process used to re-read and re-decode every still of every gallery it
// displayed (detail's ClassifyGalleryStills, fanart/{i}, chooseGallery). The
// in-memory placeholder/signature LRUs (stillcache.go) cannot survive a
// restart, so after every container restart / upgrade the same originals were
// read from disk again — each 1080p still ~0.5–1 MB of page cache — even
// though nothing changed on disk.
//
// This store persists the two deterministic decisions (placeholder verdict and
// dedup signature) keyed by the exact same stat vector the in-memory caches
// use (resolved path, size, mtime_ns, ctime_ns). A replaced or edited file
// changes the key and misses exactly like before; a deleted file never
// matches. It is written lazily (only when a real decode happened on a cache
// miss), bounded by stillDecisionMaxRows (oldest entries pruned), and opened
// best-effort: any failure falls back to the previous in-memory-only path.
//
// Disable with JAVSP_STILL_DECISIONS=0 (restores the baseline behaviour).

const (
	stillDecisionsEnv       = "JAVSP_STILL_DECISIONS"
	stillDecisionThumbBytes = 32 * 32 * 3
	stillDecisionSchema     = `CREATE TABLE IF NOT EXISTS still_decisions (
		key TEXT PRIMARY KEY,
		placeholder INTEGER NOT NULL,
		has_sig INTEGER NOT NULL,
		digest BLOB NOT NULL,
		aspect REAL NOT NULL,
		thumb BLOB,
		touched_ns INTEGER NOT NULL
	)`
)

// stillDecisionMaxRows is a variable so tests can exercise pruning without
// creating 20000 entries.
var (
	stillDecisionMaxRows    = 20000
	stillDecisionPruneEvery = 256
)

type stillDecisionStore struct {
	mu       sync.Mutex
	path     string
	db       *sql.DB
	opened   bool
	failed   bool
	inserts  int
	disabled bool
}

var decisionStore struct {
	mu     sync.Mutex
	active *stillDecisionStore
}

var stillDecisionLookups atomic.Int64
var stillDecisionHits atomic.Int64
var stillDecisionWrites atomic.Int64

// ConfigureStillDecisionStore points the package-level decision store at the
// given data dir. Called once from wire.New (production wiring). Passing an
// empty dir, or setting JAVSP_STILL_DECISIONS=0, disables the disk layer.
func ConfigureStillDecisionStore(dataDir string) {
	storeDecisionStore(dataDir, stillDecisionSettingEnabled())
}

// ConfigureStillDecisionStoreForTest is ConfigureStillDecisionStore without
// the environment kill switch, for deterministic unit tests.
func ConfigureStillDecisionStoreForTest(dataDir string) {
	storeDecisionStore(dataDir, true)
}

func stillDecisionSettingEnabled() bool {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv(stillDecisionsEnv)))
	return raw != "0" && raw != "false" && raw != "off" && raw != "no"
}

func storeDecisionStore(dataDir string, enabled bool) {
	decisionStore.mu.Lock()
	old := decisionStore.active
	decisionStore.active = nil
	decisionStore.mu.Unlock()
	if old != nil {
		old.close()
	}
	if !enabled || strings.TrimSpace(dataDir) == "" {
		return
	}
	store := &stillDecisionStore{path: filepath.Join(dataDir, "still-decisions.sqlite3")}
	decisionStore.mu.Lock()
	decisionStore.active = store
	decisionStore.mu.Unlock()
}

func currentDecisionStore() *stillDecisionStore {
	decisionStore.mu.Lock()
	defer decisionStore.mu.Unlock()
	return decisionStore.active
}

func (s *stillDecisionStore) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db != nil {
		_ = s.db.Close()
		s.db = nil
	}
}

// ensure opens the SQLite database lazily on the first lookup/write. Errors
// permanently disable the store for this process (no retry storm).
func (s *stillDecisionStore) ensure() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed || s.disabled {
		return false
	}
	if s.opened {
		return true
	}
	s.opened = true
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		s.failed = true
		return false
	}
	db, err := sql.Open("sqlite", s.path)
	if err != nil {
		s.failed = true
		return false
	}
	db.SetMaxOpenConns(1)
	for _, pragma := range []string{
		"PRAGMA journal_mode=WAL",
		"PRAGMA synchronous=NORMAL",
		"PRAGMA busy_timeout=2000",
		stillDecisionSchema,
	} {
		if _, err := db.Exec(pragma); err != nil {
			_ = db.Close()
			s.failed = true
			return false
		}
	}
	s.db = db
	return true
}

// decisionKey hashes the stat key (path, size, mtime_ns, ctime_ns) into a
// fixed-size primary key so the table stores a small TEXT key and can be
// shared by both lookups without duplicating path strings.
func decisionKey(key stillStatKey) string {
	hasher := sha256.New()
	var buf [8]byte
	hasher.Write([]byte(key.path))
	hasher.Write([]byte{0})
	binary.LittleEndian.PutUint64(buf[:], uint64(key.size))
	hasher.Write(buf[:])
	binary.LittleEndian.PutUint64(buf[:], uint64(key.mtimeNs))
	hasher.Write(buf[:])
	binary.LittleEndian.PutUint64(buf[:], uint64(key.ctimeNs))
	hasher.Write(buf[:])
	return hex.EncodeToString(hasher.Sum(nil))
}

// lookup returns the persisted decision for key. Corruption (bad digest or
// thumbnail length) is treated as a miss so the in-memory path recomputes the
// exact answer from the file bytes.
func (s *stillDecisionStore) lookup(key stillStatKey) (bool, stillSignature, bool) {
	if s == nil || !s.ensure() {
		return false, stillSignature{}, false
	}
	stillDecisionLookups.Add(1)
	dbKey := decisionKey(key)
	s.mu.Lock()
	if s.db == nil {
		s.mu.Unlock()
		return false, stillSignature{}, false
	}
	var placeholder int
	var hasSig int
	var digest []byte
	var aspect float64
	var thumb []byte
	err := s.db.QueryRow(
		"SELECT placeholder,has_sig,digest,aspect,thumb FROM still_decisions WHERE key=?",
		dbKey).Scan(&placeholder, &hasSig, &digest, &aspect, &thumb)
	s.mu.Unlock()
	if err != nil {
		return false, stillSignature{}, false
	}
	if len(digest) != 32 || placeholder < 0 || placeholder > 1 || hasSig < 0 || hasSig > 1 {
		return false, stillSignature{}, false
	}
	sig := stillSignature{aspect: aspect, hasThumb: hasSig == 1}
	copy(sig.digest[:], digest)
	if sig.hasThumb {
		if len(thumb) != stillDecisionThumbBytes {
			return false, stillSignature{}, false
		}
		sig.thumb = append([]uint8(nil), thumb...)
	}
	stillDecisionHits.Add(1)
	return placeholder == 1, sig, true
}

// store persists a decision and prunes old rows every stillDecisionPruneEvery
// inserts. Any write error disables the store (in-memory behavior continues).
func (s *stillDecisionStore) store(key stillStatKey, placeholder bool, sig stillSignature) {
	if s == nil || !s.ensure() {
		return
	}
	placeholderInt := 0
	if placeholder {
		placeholderInt = 1
	}
	hasSig := 0
	if sig.hasThumb {
		hasSig = 1
	}
	var thumb any
	if sig.hasThumb && len(sig.thumb) == stillDecisionThumbBytes {
		thumb = sig.thumb
	}
	now := time.Now().UnixNano()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return
	}
	if _, err := s.db.Exec(
		`INSERT INTO still_decisions(key,placeholder,has_sig,digest,aspect,thumb,touched_ns)
		 VALUES(?,?,?,?,?,?,?)
		 ON CONFLICT(key) DO UPDATE SET
		   placeholder=excluded.placeholder, has_sig=excluded.has_sig,
		   digest=excluded.digest, aspect=excluded.aspect,
		   thumb=excluded.thumb, touched_ns=excluded.touched_ns`,
		decisionKey(key), placeholderInt, hasSig, sig.digest[:], sig.aspect, thumb, now); err != nil {
		s.failed = true
		return
	}
	s.inserts++
	stillDecisionWrites.Add(1)
	if s.inserts%stillDecisionPruneEvery == 0 && stillDecisionMaxRows > 0 {
		_, _ = s.db.Exec(
			`DELETE FROM still_decisions WHERE key NOT IN (
			   SELECT key FROM still_decisions ORDER BY touched_ns DESC LIMIT ?)`,
			stillDecisionMaxRows)
	}
}

// stillDecisionRowCount is a test helper.
func stillDecisionRowCount(dataDir string) int {
	store := currentDecisionStore()
	if store == nil {
		return 0
	}
	if !store.ensure() {
		return 0
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.db == nil {
		return 0
	}
	var count int
	if err := store.db.QueryRow("SELECT count(*) FROM still_decisions").Scan(&count); err != nil {
		return 0
	}
	return count
}

// stillDecisionStats returns (lookups, hits, writes) for tests/benchmarks.
func stillDecisionStats() (int64, int64, int64) {
	return stillDecisionLookups.Load(), stillDecisionHits.Load(), stillDecisionWrites.Load()
}

func resetStillDecisionStats() {
	stillDecisionLookups.Store(0)
	stillDecisionHits.Store(0)
	stillDecisionWrites.Store(0)
}

// StillDecisionsEnabled reports whether a persistent still decision store is
// configured (used by the image-index scan to decide whether seeding is worth
// the extra 32x32 signature pass).
func StillDecisionsEnabled() bool {
	return currentDecisionStore() != nil
}

// SeedStillDecisionFromImage persists the placeholder verdict and dedup
// signature for an already decoded still. The image-index scan calls it right
// after ExtractFeaturesWithRaw, so the first index pass writes the same
// decisions that a detail request would later compute — the detail request
// then answers from still-decisions.sqlite3 without reading the original
// again. Only extrafanart gallery files are seeded (the only place the
// placeholder/signature LRUs are used); the raw decoded image and content
// bytes are not stored.
//
// It uses the exact same placeholderFromImage/signatureFromImage functions and
// stat-vector key as computeStill, so the decisions are identical; the only
// difference is that the memory LRUs are not populated (the detail request
// fills them on its disk hit).
func SeedStillDecisionFromImage(path string, img image.Image, content []byte) bool {
	if img == nil {
		return false
	}
	store := currentDecisionStore()
	if store == nil {
		return false
	}
	if !strings.EqualFold(filepath.Base(filepath.Dir(filepath.Clean(path))), "extrafanart") {
		return false
	}
	key, ok := stillKey(path)
	if !ok {
		return false
	}
	digest := sha256.Sum256(content)
	placeholder := placeholderFromImage(img)
	sig := signatureFromImage(img, content, digest)
	store.store(key, placeholder, sig)
	return true
}
