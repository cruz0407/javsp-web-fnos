// Package imagesearch implements the Go port of javsp_web/image_search.py and
// image_search_api.py: the incremental SQLite image index (background scan
// thread, rebuild/pause, query, matched thumbnails) plus the /api/image-search
// {rebuild,pause} routes and the httpsrv.ImageSearchSource read dependency.
package imagesearch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image/jpeg"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/text/unicode/norm"
	_ "modernc.org/sqlite"

	"javsp-go/internal/httpsrv"
	"javsp-go/internal/imaging"
	"javsp-go/internal/readtrace"
	"javsp-go/internal/tasks"
)

// scanLatencyEnv is a diagnostics-only switch: it sleeps on the background
// scan goroutine once per film to simulate slow FUSE media I/O on a fast
// runner. The default (unset) adds no delay, i.e. production behaviour.
const scanLatencyEnv = "JAVSP_IMAGESEARCH_SCAN_LATENCY_MS"

const (
	indexInterval      = 300 * time.Second
	indexResultLimit   = 12
	indexCandidates    = 60
	indexScoreMin      = 0.82
	indexThumbnailMax  = 64
	indexThumbnailByte = 16 * 1024 * 1024
)

const indexSchema = `
CREATE TABLE IF NOT EXISTS images (
    id TEXT PRIMARY KEY, film_id TEXT NOT NULL, kind TEXT NOT NULL, path TEXT NOT NULL,
    video TEXT NOT NULL, video_hash TEXT NOT NULL, revision BLOB NOT NULL,
    stamp TEXT NOT NULL, digest BLOB NOT NULL, ratio REAL NOT NULL, gradient BLOB NOT NULL, colors BLOB NOT NULL
);
CREATE INDEX IF NOT EXISTS image_search_film ON images(film_id);
CREATE TABLE IF NOT EXISTS video_bindings (film_id TEXT, digest TEXT, PRIMARY KEY(film_id,digest));
` + videoFingerprintCacheSchema

// CatalogRepository is the A2 store surface the index reads (the concrete
// *tasks.TaskStore satisfies it).
type CatalogRepository interface {
	Catalog(ctx context.Context) (map[string]any, error)
	CatalogDetail(ctx context.Context, filmID string) (map[string]any, error)
}

// MediaLookup is tasks/media_index.lookup (the concrete *tasks.MediaIndex
// satisfies it).
type MediaLookup interface {
	Lookup(ctx context.Context, path string) (map[string]any, error)
}

// IndexDeps configures an ImageIndex.
type IndexDeps struct {
	DataDir    string
	DB         *sql.DB // tasks.db for direct library_films reads when provided
	Tasks      CatalogRepository
	MediaIndex MediaLookup
	ScanDelay  float64       // 0 => default 2 (Python scan_delay)
	Interval   time.Duration // 0 => 300s
	Clock      func() time.Time
	// CPUClock replaces the checkpoint CPU-time source (tests); nil =>
	// processCPUSeconds. It mirrors Python's time.thread_time() so a blocking
	// FUSE read does not count as work and inflate the scan_delay sleep.
	CPUClock func() float64
	// ScanLatency simulates slow per-film media I/O (env
	// JAVSP_IMAGESEARCH_SCAN_LATENCY_MS): CI gates use it to keep the
	// background scan running while they assert the first overview is not
	// blocked by it. Zero (default) adds no delay.
	ScanLatency time.Duration
}

type prevRow struct {
	stamp     string
	revision  []byte
	video     string
	videoHash string
}

type indexRow struct {
	ID        string
	FilmID    string
	Kind      string
	Path      string
	Video     string
	VideoHash string
	Revision  []byte
	Stamp     string
	Digest    []byte
	Ratio     float64
	Gradient  []byte
	Colors    []byte
	Score     float64
	Rank      int
}

// ImageIndex mirrors image_search.ImageIndex.
type ImageIndex struct {
	path        string
	dataDir     string
	tasks       CatalogRepository
	db          *sql.DB
	mediaLookup MediaLookup
	fallback    *sqliteMediaLookup
	scanDelay   float64
	interval    time.Duration
	clock       func() time.Time
	cpu         func() float64
	scanLatency time.Duration

	mu       sync.Mutex
	notifyCh chan struct{}
	// Lifecycle (Start/Stop) is restartable through Manager toggles: lifeMu
	// serializes transitions while stopCh/threadDone belong to one run.
	lifeMu     sync.Mutex
	stopCh     chan struct{}
	started    bool
	threadDone chan struct{}
	// runs and scans are lifecycle counters for tests (guarded by mu).
	runs        int
	scans       int
	pending     bool
	rebuild     bool
	paused      bool
	building    bool
	finishedAt  string
	finishedSet bool
	detail      string
	detailSet   bool
	images      int
	films       int
	skipped     int
	scanned     int
	dirty       map[string]bool

	querySlots chan struct{}

	thumbMu       sync.Mutex
	thumbCache    map[thumbKey][]byte
	thumbOrder    []thumbKey
	thumbInflight map[thumbKey]chan struct{}
	thumbBytes    int64

	guard func(method, path string, next http.Handler) http.Handler
}

type thumbKey struct {
	id     string
	digest string
	stamp  string
}

// NewIndex builds an index at <dataDir>/image-search.sqlite3.
func NewIndex(deps IndexDeps) *ImageIndex {
	dataDir := deps.DataDir
	if dataDir == "" {
		dataDir = os.Getenv("JAVSP_WEB_DATA_DIR")
	}
	if dataDir == "" {
		dataDir = "data"
	}
	if abs, err := filepath.Abs(dataDir); err == nil {
		dataDir = abs
	}
	clock := deps.Clock
	if clock == nil {
		clock = time.Now
	}
	interval := deps.Interval
	if interval <= 0 {
		interval = indexInterval
	}
	scanDelay := deps.ScanDelay
	if scanDelay == 0 {
		scanDelay = 2
	}
	cpuClock := deps.CPUClock
	if cpuClock == nil {
		cpuClock = processCPUSeconds
	}
	scanLatency := deps.ScanLatency
	if raw := strings.TrimSpace(os.Getenv(scanLatencyEnv)); raw != "" {
		if ms, err := strconv.ParseFloat(raw, 64); err == nil && ms > 0 {
			scanLatency = time.Duration(ms * float64(time.Millisecond))
		}
	}
	idx := &ImageIndex{
		path:          filepath.Join(dataDir, "image-search.sqlite3"),
		dataDir:       dataDir,
		tasks:         deps.Tasks,
		db:            deps.DB,
		mediaLookup:   deps.MediaIndex,
		scanDelay:     scanDelay,
		interval:      interval,
		clock:         clock,
		cpu:           cpuClock,
		scanLatency:   scanLatency,
		notifyCh:      make(chan struct{}, 1),
		pending:       true,
		dirty:         map[string]bool{},
		querySlots:    make(chan struct{}, 2),
		thumbCache:    map[thumbKey][]byte{},
		thumbInflight: map[thumbKey]chan struct{}{},
	}
	idx.fallback = &sqliteMediaLookup{path: filepath.Join(dataDir, "media_index.db")}
	return idx
}

func (i *ImageIndex) notify() {
	select {
	case i.notifyCh <- struct{}{}:
	default:
	}
}

// Start launches the background scan thread. It is idempotent and may be
// called again after Stop (Manager toggles enable/disable in-process): each
// run gets its own stop/done channels and schedules an incremental scan.
func (i *ImageIndex) Start() {
	i.lifeMu.Lock()
	defer i.lifeMu.Unlock()
	i.mu.Lock()
	if i.started {
		i.mu.Unlock()
		return
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	i.started = true
	i.stopCh = stop
	i.threadDone = done
	i.pending = true
	i.runs++
	i.mu.Unlock()
	go i.run(stop, done)
}

func (i *ImageIndex) run(stop, done chan struct{}) {
	defer close(done)
	for {
		if stoppedChan(stop) {
			return
		}
		i.mu.Lock()
		if i.pending && !i.paused {
			rebuild := i.rebuild
			i.mu.Unlock()
			_ = i.ScanNow(rebuild)
			continue
		}
		interval := i.interval
		i.mu.Unlock()
		timer := time.NewTimer(interval)
		select {
		case <-stop:
			timer.Stop()
			return
		case <-i.notifyCh:
			timer.Stop()
			continue
		case <-timer.C:
			// Periodic rescan like wait_for(..., 300) returning False.
			_ = i.ScanNow(false)
		}
	}
}

func stoppedChan(ch chan struct{}) bool {
	if ch == nil {
		return false
	}
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func (i *ImageIndex) isStoppedLocked() bool {
	return stoppedChan(i.stopCh)
}

// Stop cancels and safely joins the background scan thread. It waits until the
// scan actually exits (checkpoints abort the current film/image before the
// next unit of work) so callers can rely on no further reads or writes after
// Stop returns. Safe to call twice and after a completed Stop.
func (i *ImageIndex) Stop() {
	i.lifeMu.Lock()
	defer i.lifeMu.Unlock()
	i.mu.Lock()
	if !i.started {
		i.mu.Unlock()
		return
	}
	stop := i.stopCh
	done := i.threadDone
	i.started = false
	i.mu.Unlock()
	close(stop)
	i.notify()
	if done != nil {
		<-done
	}
}

// Status mirrors ImageIndex.status (payload order matches Python).
func (i *ImageIndex) Status() *httpsrv.OrderedMap {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.statusLocked()
}

func (i *ImageIndex) statusLocked() *httpsrv.OrderedMap {
	state := "waiting"
	if i.paused {
		state = "paused"
	} else if i.building || i.pending {
		state = "building"
	} else if i.detailSet {
		state = "error"
	} else if i.finishedSet {
		state = "ready"
	}
	ready := i.finishedSet && !i.detailSet
	var lastFinished any
	if i.finishedSet {
		lastFinished = i.finishedAt
	}
	var detail any
	if i.detailSet {
		detail = i.detail
	}
	model := httpsrv.NewOrderedMap().
		Set("id", imaging.ModelV2.ID).
		Set("weights_required", imaging.ModelV2.WeightsRequired).
		Set("semantic", imaging.ModelV2.Semantic)
	return httpsrv.NewOrderedMap().
		Set("state", state).
		Set("ready", ready).
		Set("images", i.images).
		Set("films", i.films).
		Set("skipped", i.skipped).
		Set("scanned_films", i.scanned).
		Set("last_finished_at", lastFinished).
		Set("detail", detail).
		Set("model", model)
}

// SetPaused mirrors ImageIndex.set_paused.
func (i *ImageIndex) SetPaused(paused bool) *httpsrv.OrderedMap {
	i.mu.Lock()
	i.paused = paused
	if !paused {
		i.pending = true
	}
	status := i.statusLocked()
	i.mu.Unlock()
	i.notify()
	return status
}

// ScheduleRebuild mirrors ImageIndex.schedule_rebuild.
func (i *ImageIndex) ScheduleRebuild() *httpsrv.OrderedMap {
	i.mu.Lock()
	i.rebuild = true
	i.pending = true
	status := i.statusLocked()
	i.mu.Unlock()
	i.notify()
	return status
}

var errScanStopped = errors.New("scan stopped")

// ScanNow runs one scan synchronously (also used by tests). The background
// loop calls it when pending & !paused.
func (i *ImageIndex) ScanNow(rebuild bool) error {
	i.mu.Lock()
	if i.building || i.paused || i.isStoppedLocked() {
		i.mu.Unlock()
		return nil
	}
	i.building = true
	i.scans++
	rebuildFlag := rebuild || i.rebuild
	i.pending = false
	i.rebuild = false
	dirty := i.dirty
	i.dirty = map[string]bool{}
	i.scanned = 0
	i.skipped = 0
	i.mu.Unlock()
	defer func() {
		i.mu.Lock()
		i.building = false
		i.mu.Unlock()
		i.notify()
	}()
	ctx := context.Background()
	if err := os.MkdirAll(filepath.Dir(i.path), 0o755); err != nil {
		i.setDetail("无法建立图片索引，请检查数据目录和影片资料。")
		return err
	}
	db, err := sql.Open("sqlite", i.path)
	if err != nil {
		i.setDetail("SQLite 图片索引无法读取或写入，请检查数据目录权限和磁盘空间。若文件损坏，请从备份恢复。")
		return err
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, "PRAGMA busy_timeout=3000"); err != nil {
		i.setDetail("SQLite 图片索引无法读取或写入，请检查数据目录权限和磁盘空间。若文件损坏，请从备份恢复。")
		return err
	}
	if _, err := db.ExecContext(ctx, "PRAGMA journal_mode=WAL"); err != nil {
		i.setDetail("SQLite 图片索引无法读取或写入，请检查数据目录权限和磁盘空间。若文件损坏，请从备份恢复。")
		return err
	}
	for _, stmt := range splitSQLStatements(indexSchema) {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			i.setDetail("SQLite 图片索引无法读取或写入，请检查数据目录权限和磁盘空间。若文件损坏，请从备份恢复。")
			return err
		}
	}
	count, filmCount, err := i.scanStaged(ctx, db, rebuildFlag, dirty)
	if err != nil {
		if errors.Is(err, errScanStopped) {
			i.mu.Lock()
			i.rebuild = i.rebuild || rebuildFlag
			i.pending = true
			for id := range dirty {
				i.dirty[id] = true
			}
			i.mu.Unlock()
			return nil
		}
		// OSError and ValueError share the generic "无法建立" message.
		if isSQLiteError(err) {
			i.setDetail("SQLite 图片索引无法读取或写入，请检查数据目录权限和磁盘空间。若文件损坏，请从备份恢复。")
		} else {
			i.setDetail("无法建立图片索引，请检查数据目录和影片资料。")
		}
		return err
	}
	i.mu.Lock()
	i.finishedAt = isoSeconds(i.clock())
	i.finishedSet = true
	i.images = count
	i.films = filmCount
	i.detail = ""
	i.detailSet = false
	i.mu.Unlock()
	return nil
}

func (i *ImageIndex) setDetail(message string) {
	i.mu.Lock()
	i.detail = message
	i.detailSet = true
	i.mu.Unlock()
}

func isSQLiteError(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	if strings.Contains(message, "sqlite") || strings.Contains(message, "database") || strings.Contains(message, "constraint") || strings.Contains(message, "locked") {
		return true
	}
	var sqliteCode interface{ Code() int }
	return errors.As(err, &sqliteCode)
}

func localLocation() *time.Location {
	name := httpsrv.TimezoneName()
	if name == "" {
		name = httpsrv.DefaultTimezone
	}
	if loc, err := time.LoadLocation(name); err == nil {
		return loc
	}
	if name == httpsrv.DefaultTimezone {
		return time.FixedZone("CST", 8*60*60)
	}
	return time.UTC
}

func isoSeconds(now time.Time) string {
	loc := localLocation()
	return now.In(loc).Format("2006-01-02T15:04:05-07:00")
}

func splitSQLStatements(script string) []string {
	var out []string
	for _, part := range strings.Split(script, ";") {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func (i *ImageIndex) scanStaged(ctx context.Context, db *sql.DB, rebuild bool, dirty map[string]bool) (int, int, error) {
	for _, stmt := range []string{
		"CREATE TEMP TABLE seen(id TEXT PRIMARY KEY)",
		"CREATE TEMP TABLE changed AS SELECT * FROM images WHERE 0",
		"CREATE TEMP TABLE bindings AS SELECT * FROM video_bindings WHERE 0",
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			return 0, 0, err
		}
	}
	bound := map[string]map[string]bool{}
	rows, err := db.QueryContext(ctx, "SELECT film_id,digest FROM video_bindings")
	if err != nil {
		return 0, 0, err
	}
	for rows.Next() {
		var filmID, digest string
		if err := rows.Scan(&filmID, &digest); err != nil {
			rows.Close()
			return 0, 0, err
		}
		if bound[filmID] == nil {
			bound[filmID] = map[string]bool{}
		}
		bound[filmID][digest] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, 0, err
	}
	cache := &videoFingerprintCacheState{rebuild: rebuild}
	if err := i.forEachFilm(ctx, func(film *imageIndexFilm) error {
		return i.scanFilm(ctx, db, film, rebuild, dirty, bound, cache)
	}); err != nil {
		return 0, 0, err
	}
	if err := i.checkpoint(i.cpu()); err != nil {
		return 0, 0, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO video_bindings SELECT * FROM temp.bindings"); err != nil {
		return 0, 0, err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM images WHERE NOT EXISTS (SELECT 1 FROM seen WHERE seen.id=images.id)"); err != nil {
		return 0, 0, err
	}
	if _, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO images SELECT * FROM temp.changed"); err != nil {
		return 0, 0, err
	}
	var count, filmCount int
	if err := tx.QueryRowContext(ctx, "SELECT count(*), count(DISTINCT film_id) FROM images").Scan(&count, &filmCount); err != nil {
		return 0, 0, err
	}
	flushVideoFingerprintCache(ctx, tx, cache)
	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	return count, filmCount, nil
}

// scanFilm indexes one film. It mirrors one iteration of Python's
// Python for-film-in-films loop (image_search._scan); the caller streams films
// from forEachFilm so a paused scan does not materialise the whole catalog.
func (i *ImageIndex) scanFilm(ctx context.Context, db *sql.DB, film *imageIndexFilm, rebuild bool, dirty map[string]bool, bound map[string]map[string]bool, cache *videoFingerprintCacheState) error {
	if i.scanLatency > 0 {
		// Simulated media I/O latency (CI gate): wall-clock blocking time, not
		// CPU work, so the checkpoint below still measures CPU only. The wait
		// aborts on Stop like a real checkpoint so disable stays prompt.
		timer := time.NewTimer(i.scanLatency)
		select {
		case <-timer.C:
		case <-i.stopChannel():
			timer.Stop()
			return errScanStopped
		}
	}
	started := i.cpu()
	known := bound[film.ID]
	previous := map[string]prevRow{}
	if !rebuild {
		prevRows, err := db.QueryContext(ctx, "SELECT id,stamp,revision,video,video_hash FROM images WHERE film_id=?", film.ID)
		if err != nil {
			return err
		}
		for prevRows.Next() {
			var id, stamp, video, videoHash string
			var revision []byte
			if err := prevRows.Scan(&id, &stamp, &revision, &video, &videoHash); err != nil {
				prevRows.Close()
				return err
			}
			previous[id] = prevRow{stamp: stamp, revision: revision, video: video, videoHash: videoHash}
		}
		prevRows.Close()
		if err := prevRows.Err(); err != nil {
			return err
		}
	}
	seen := map[string]bool{}
	for _, video := range film.Videos {
		fingerprint, err := i.videoFingerprint(ctx, db, video, cache)
		if err != nil {
			continue
		}
		if len(known) > 0 && !known[fingerprint] {
			i.incSkipped()
			continue
		}
		if len(known) == 0 {
			evidence := i.lookupMedia(ctx, video)
			if evidence != nil {
				if value, ok := evidence["fingerprint"]; ok && value != nil && strOf(value) != fingerprint {
					i.incSkipped()
					continue
				}
			}
			if _, err := db.ExecContext(ctx, "INSERT INTO temp.bindings VALUES(?,?)", film.ID, fingerprint); err != nil {
				return err
			}
		}
		paths := film.artwork(video, i.dataDir)
		for path, kind := range paths {
			if err := i.checkpoint(started); err != nil {
				return err
			}
			started = i.cpu()
			imageID := sha256HexText(film.ID + "\x00" + kind + "\x00" + path)
			if seen[imageID] {
				continue
			}
			stamp, err := fileStamp(path)
			if err != nil {
				i.incSkipped()
				continue
			}
			row, hasPrev := previous[imageID]
			unchanged := hasPrev && !dirty[imageID] && row.stamp == stamp &&
				bytes.Equal(row.revision, film.Revision[:]) && row.video == video && row.videoHash == fingerprint
			if !unchanged {
				content, err := readPicture(path, stamp)
				if err != nil {
					i.incSkipped()
					continue
				}
				features, err := imaging.ExtractFeatures(content, "")
				if err != nil {
					i.incSkipped()
					continue
				}
				if _, err := db.ExecContext(ctx,
					"INSERT INTO temp.changed VALUES(?,?,?,?,?,?,?,?,?,?,?,?)",
					imageID, film.ID, kind, path, video, fingerprint, film.Revision[:], stamp,
					features.Digest[:], features.Ratio, features.Gradient, features.Colors); err != nil {
					return err
				}
			}
			seen[imageID] = true
		}
	}
	for imageID := range seen {
		if _, err := db.ExecContext(ctx, "INSERT INTO temp.seen VALUES(?)", imageID); err != nil {
			return err
		}
	}
	i.incScanned()
	if err := i.checkpoint(started); err != nil {
		return err
	}
	return nil
}

func (i *ImageIndex) incSkipped() {
	i.mu.Lock()
	i.skipped++
	i.mu.Unlock()
}

func (i *ImageIndex) incScanned() {
	i.mu.Lock()
	i.scanned++
	i.mu.Unlock()
}

// stopChannel returns the current run's stop channel (nil before the first
// Start); a select on a nil channel never fires, i.e. no stop while not running.
func (i *ImageIndex) stopChannel() chan struct{} {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.stopCh
}

func (i *ImageIndex) checkpoint(started float64) error {
	stop := i.stopChannel()
	i.mu.Lock()
	paused := i.paused
	i.mu.Unlock()
	if paused || stoppedChan(stop) {
		return errScanStopped
	}
	// Python: delay = max(0, time.thread_time() - started) * self.scan_delay.
	// CPU time (not wall time) keeps FUSE I/O waits out of the throttling
	// budget: the scan never sleeps for time it spent blocked on the mount.
	delay := (i.cpu() - started) * i.scanDelay
	if delay < 0 {
		delay = 0
	}
	delaySeconds := delay
	if delaySeconds > 0 {
		timer := time.NewTimer(time.Duration(delaySeconds * float64(time.Second)))
		select {
		case <-timer.C:
		case <-stop:
			timer.Stop()
			return errScanStopped
		}
	}
	i.mu.Lock()
	paused = i.paused
	i.mu.Unlock()
	if paused || stoppedChan(stop) {
		return errScanStopped
	}
	return nil
}

func (i *ImageIndex) isStopped() bool {
	i.mu.Lock()
	stop := i.stopCh
	i.mu.Unlock()
	return stoppedChan(stop)
}

// forEachFilm streams the library catalog one film at a time, matching
// Python's image_search_catalog.films() generator. Loading every summary and
// payload up-front (the old loadFilms slice) put ~10k decoded maps on the heap
// before the first checkpoint, which dominated the 10k peak RSS and kept
// burning CPU after the benchmark paused the background scan.
func (i *ImageIndex) forEachFilm(ctx context.Context, fn func(*imageIndexFilm) error) error {
	if i.db != nil {
		last := ""
		type filmRow struct {
			id      string
			summary string
			payload string
		}
		for {
			rows, err := i.db.QueryContext(ctx, "SELECT id, summary, payload FROM library_films WHERE id>? ORDER BY id LIMIT 128", last)
			if err != nil {
				return err
			}
			// Materialise the chunk and release the connection BEFORE calling
			// fn, exactly like Python's films() (`.fetchall()` inside `with
			// task_store.connection()`). tasks.db is opened with a single
			// connection; iterating rows while fn does FUSE reads/fingerprints
			// held that one connection for the whole scan and blocked every
			// concurrent overview/detail request behind it (NAS: 12.8s on the
			// first request after a restart).
			batch := make([]filmRow, 0, 128)
			for rows.Next() {
				var row filmRow
				if err := rows.Scan(&row.id, &row.summary, &row.payload); err != nil {
					rows.Close()
					return err
				}
				batch = append(batch, row)
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
			if len(batch) == 0 {
				return nil
			}
			for _, row := range batch {
				last = row.id
				film := filmFromRow(row.id, decodeMap(row.summary), decodeMap(row.payload))
				if err := fn(film); err != nil {
					return err
				}
			}
			if len(batch) < 128 {
				return nil
			}
		}
	}
	if i.tasks != nil {
		catalog, err := i.tasks.Catalog(ctx)
		if err != nil {
			return err
		}
		for _, raw := range listOf(catalog["items"]) {
			item := mapOf(raw)
			if item == nil {
				continue
			}
			id := strOf(item["id"])
			if id == "" {
				continue
			}
			detail, err := i.tasks.CatalogDetail(ctx, id)
			if err != nil {
				return err
			}
			if detail == nil {
				continue
			}
			if err := fn(filmFromRow(id, detail, detail)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (i *ImageIndex) filmsByIDs(ctx context.Context, ids []string) (map[string]*imageIndexFilm, error) {
	unique := uniqueStrings(ids)
	found := map[string]*imageIndexFilm{}
	if len(unique) == 0 {
		return found, nil
	}
	if i.db != nil {
		for start := 0; start < len(unique); start += 500 {
			end := start + 500
			if end > len(unique) {
				end = len(unique)
			}
			chunk := unique[start:end]
			args := make([]any, len(chunk))
			for k, v := range chunk {
				args[k] = v
			}
			rows, err := i.db.QueryContext(ctx, "SELECT id, summary, payload FROM library_films WHERE id IN ("+placeholders(len(chunk))+")", args...)
			if err != nil {
				return nil, err
			}
			for rows.Next() {
				var id, summaryText, payloadText string
				if err := rows.Scan(&id, &summaryText, &payloadText); err != nil {
					rows.Close()
					return nil, err
				}
				found[id] = filmFromRow(id, decodeMap(summaryText), decodeMap(payloadText))
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return nil, err
			}
		}
		return found, nil
	}
	if i.tasks != nil {
		for _, id := range unique {
			detail, err := i.tasks.CatalogDetail(ctx, id)
			if err != nil {
				return nil, err
			}
			if detail != nil {
				found[id] = filmFromRow(id, detail, detail)
			}
		}
	}
	return found, nil
}

func (i *ImageIndex) lookupMedia(ctx context.Context, video string) map[string]any {
	if i.mediaLookup != nil {
		value, err := i.mediaLookup.Lookup(ctx, video)
		if err == nil {
			return value
		}
		return nil
	}
	if i.fallback != nil {
		return i.fallback.lookup(video)
	}
	return nil
}

func decodeMap(text string) map[string]any {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil || out == nil {
		return map[string]any{}
	}
	return out
}

func placeholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.Repeat("?,", n-1) + "?"
}

func uniqueStrings(values []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, value := range values {
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}

func readPicture(path, stamp string) ([]byte, error) {
	file, err := readtrace.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	content, err := io.ReadAll(io.LimitReader(file, imaging.MaxUploadBytes+1))
	if err != nil {
		return nil, err
	}
	if len(content) == 0 || len(content) > imaging.MaxUploadBytes {
		return nil, fmt.Errorf("图片超出大小限制或在读取期间变化")
	}
	current, err := fileStamp(path)
	if err != nil || current != stamp {
		return nil, fmt.Errorf("图片超出大小限制或在读取期间变化")
	}
	return content, nil
}

// ---------------------------------------------------------------------------
// query / thumbnail
// ---------------------------------------------------------------------------

// Query implements httpsrv.ImageSearchSource.
func (i *ImageIndex) Query(content []byte, mime string) ([]any, *httpsrv.HTTPError) {
	select {
	case i.querySlots <- struct{}{}:
		defer func() { <-i.querySlots }()
	default:
		return nil, httpsrv.ErrHTTP(http.StatusTooManyRequests, "图搜正在处理其他图片，请稍后重试")
	}
	features, err := imaging.ExtractFeatures(content, mime)
	if err != nil {
		detail := featureErrorDetail(err)
		if errors.Is(err, imaging.ErrUnsupportedImage) {
			return nil, httpsrv.ErrHTTP(http.StatusUnsupportedMediaType, detail)
		}
		return nil, httpsrv.ErrHTTP(http.StatusUnprocessableEntity, detail)
	}
	matches, err := i.search(features)
	if err != nil {
		return nil, httpsrv.ErrHTTP(http.StatusServiceUnavailable, "SQLite 图片索引暂不可读，请检查索引状态")
	}
	if matches == nil {
		matches = []any{}
	}
	return matches, nil
}

func featureErrorDetail(err error) string {
	message := err.Error()
	if idx := strings.Index(message, ": "); idx >= 0 {
		return message[idx+2:]
	}
	return message
}

func (i *ImageIndex) search(features *imaging.Features) ([]any, error) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", i.path)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, "PRAGMA busy_timeout=3000"); err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx,
		`SELECT id,film_id,kind,path,video,video_hash,revision,stamp,digest,ratio,gradient,colors FROM images
		 WHERE ratio BETWEEN ? AND ? OR digest=?`,
		features.Ratio-0.14, features.Ratio+0.14, features.Digest[:])
	if err != nil {
		return nil, err
	}
	var scored []indexRow
	for rows.Next() {
		var row indexRow
		if err := rows.Scan(&row.ID, &row.FilmID, &row.Kind, &row.Path, &row.Video, &row.VideoHash,
			&row.Revision, &row.Stamp, &row.Digest, &row.Ratio, &row.Gradient, &row.Colors); err != nil {
			rows.Close()
			return nil, err
		}
		if len(row.Digest) != 32 {
			continue
		}
		var digest [32]byte
		copy(digest[:], row.Digest)
		score := imaging.Score(*features, digest, row.Ratio, row.Gradient, row.Colors)
		if score < indexScoreMin {
			continue
		}
		row.Score = score
		scored = append(scored, row)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// row_number() OVER(PARTITION BY film_id ORDER BY score DESC, id)
	byFilm := map[string][]indexRow{}
	for _, row := range scored {
		byFilm[row.FilmID] = append(byFilm[row.FilmID], row)
	}
	var ranked []indexRow
	for _, group := range byFilm {
		sort.SliceStable(group, func(a, b int) bool {
			if group[a].Score != group[b].Score {
				return group[a].Score > group[b].Score
			}
			return group[a].ID < group[b].ID
		})
		for idx := range group {
			group[idx].Rank = idx + 1
			ranked = append(ranked, group[idx])
		}
	}
	sort.SliceStable(ranked, func(a, b int) bool {
		if ranked[a].Rank != ranked[b].Rank {
			return ranked[a].Rank < ranked[b].Rank
		}
		if ranked[a].Score != ranked[b].Score {
			return ranked[a].Score > ranked[b].Score
		}
		return ranked[a].ID < ranked[b].ID
	})
	if len(ranked) > indexCandidates {
		ranked = ranked[:indexCandidates]
	}
	sort.SliceStable(ranked, func(a, b int) bool {
		if ranked[a].Score != ranked[b].Score {
			return ranked[a].Score > ranked[b].Score
		}
		return ranked[a].ID < ranked[b].ID
	})
	filmIDs := make([]string, 0, len(ranked))
	for _, row := range ranked {
		filmIDs = append(filmIDs, row.FilmID)
	}
	checked, err := i.filmsByIDs(ctx, filmIDs)
	if err != nil {
		return nil, err
	}
	type matchGroup struct {
		key      string
		versions []*matchVersion
		index    map[searchVersionKey]*matchVersion
	}
	var groupOrder []string
	groups := map[string]*matchGroup{}
	matched := map[string]bool{}
	checks := newChecks(i)
	for _, row := range ranked {
		filmID := row.FilmID
		if matched[filmID] {
			continue
		}
		film := checked[filmID]
		if film == nil {
			continue
		}
		code := normalizedCode(film.Code)
		groupKey := "\x00" + filmID
		if code != "" {
			groupKey = code + "\x00"
		}
		if len(groupOrder) == indexResultLimit {
			if _, exists := groups[groupKey]; !exists {
				continue
			}
		}
		if !i.validatedRow(ctx, &row, film, checks) {
			continue
		}
		matched[filmID] = true
		group := groups[groupKey]
		if group == nil {
			group = &matchGroup{key: groupKey, index: map[searchVersionKey]*matchVersion{}}
			groups[groupKey] = group
			groupOrder = append(groupOrder, groupKey)
		}
		versionKeyValue := searchVersionKey{video: mediaKey(row.Video), hash: row.VideoHash}
		version := group.index[versionKeyValue]
		detailURL := "/next#/film/" + quotePath(filmID)
		if version == nil {
			dirName := filepath.Base(filepath.Dir(row.Video))
			baseName := filepath.Base(row.Video)
			var labelParts []string
			if dirName != "" && dirName != "." && dirName != string(filepath.Separator) {
				labelParts = append(labelParts, dirName)
			}
			if baseName != "" && baseName != "." {
				labelParts = append(labelParts, baseName)
			}
			version = &matchVersion{
				filmID: filmID, title: film.Title, code: film.Code, detailURL: detailURL,
				fileLabel: strings.Join(labelParts, "/"), score: row.Score,
				kind: row.Kind, imageURL: "/api/image-search/images/" + row.ID,
			}
			group.index[versionKeyValue] = version
			group.versions = append(group.versions, version)
		} else if strings.HasPrefix(version.filmID, "indexed-") && !strings.HasPrefix(filmID, "indexed-") {
			version.filmID = filmID
			version.title = film.Title
			version.code = film.Code
			version.detailURL = detailURL
		}
	}
	results := make([]any, 0, len(groupOrder))
	for _, key := range groupOrder {
		group := groups[key]
		if group == nil || len(group.versions) == 0 {
			continue
		}
		versions := group.versions
		best := versions[0]
		primary := best
		for _, version := range versions {
			if !strings.HasPrefix(version.filmID, "indexed-") {
				primary = version
				break
			}
		}
		var otherVersions []any
		for _, version := range versions {
			if version == primary {
				continue
			}
			otherVersions = append(otherVersions, versionOrdered(version))
		}
		if otherVersions == nil {
			otherVersions = []any{}
		}
		results = append(results, matchOrdered(primary, best, otherVersions))
	}
	return results, nil
}

func matchOrdered(primary, best *matchVersion, versions []any) *httpsrv.OrderedMap {
	return httpsrv.NewOrderedMap().
		Set("film_id", primary.filmID).
		Set("title", primary.title).
		Set("code", primary.code).
		Set("detail_url", primary.detailURL).
		Set("file_label", primary.fileLabel).
		Set("score", best.score).
		Set("kind", best.kind).
		Set("image_url", best.imageURL).
		Set("versions", versions)
}

func versionOrdered(v *matchVersion) *httpsrv.OrderedMap {
	return httpsrv.NewOrderedMap().
		Set("film_id", v.filmID).
		Set("title", v.title).
		Set("code", v.code).
		Set("detail_url", v.detailURL).
		Set("file_label", v.fileLabel).
		Set("score", v.score).
		Set("kind", v.kind).
		Set("image_url", v.imageURL)
}

type searchVersionKey struct{ video, hash string }

type matchVersion struct {
	filmID    string
	title     string
	code      string
	detailURL string
	fileLabel string
	score     float64
	kind      string
	imageURL  string
}

// ---------------------------------------------------------------------------
// validation helpers
// ---------------------------------------------------------------------------

type checksCache struct {
	index        *ImageIndex
	fingerprints map[string]string
	listings     map[string]map[string]string
}

func newChecks(index *ImageIndex) *checksCache {
	return &checksCache{index: index, fingerprints: map[string]string{}, listings: map[string]map[string]string{}}
}

func (c *checksCache) fingerprint(video string) (string, error) {
	key := mediaKey(video)
	if value, ok := c.fingerprints[key]; ok {
		return value, nil
	}
	value, err := tasks.Fingerprint(video)
	if err != nil {
		return "", err
	}
	c.fingerprints[key] = value
	return value, nil
}

func (c *checksCache) artwork(film *imageIndexFilm, video string) map[string]string {
	key := film.ID + "\x00" + mediaKey(video)
	if value, ok := c.listings[key]; ok {
		return value
	}
	value := film.artwork(video, c.index.dataDir)
	c.listings[key] = value
	return value
}

func mediaKey(path string) string { return tasks.PathKey(path) }

func (i *ImageIndex) contentForRow(row *indexRow) []byte {
	content, err := readPicture(row.Path, row.Stamp)
	if err == nil {
		sum := sha256.Sum256(content)
		if bytes.Equal(sum[:], row.Digest) {
			return content
		}
	} else {
		return nil
	}
	i.invalidateRow(row.ID)
	return nil
}

func (i *ImageIndex) invalidateRow(id string) {
	i.mu.Lock()
	i.dirty[id] = true
	i.pending = true
	i.mu.Unlock()
	i.notify()
}

func (i *ImageIndex) mappedRow(row *indexRow, film *imageIndexFilm, checks *checksCache) bool {
	if film == nil || !bytes.Equal(row.Revision, film.Revision[:]) {
		return false
	}
	videoKnown := false
	for _, video := range film.Videos {
		if video == row.Video {
			videoKnown = true
			break
		}
	}
	if !videoKnown {
		return false
	}
	if _, err := fileStamp(row.Video); err != nil {
		return false
	}
	fingerprint, err := checks.fingerprint(row.Video)
	if err != nil || fingerprint != row.VideoHash {
		return false
	}
	return checks.artwork(film, row.Video)[row.Path] == row.Kind
}

func (i *ImageIndex) validatedRow(ctx context.Context, row *indexRow, film *imageIndexFilm, checks *checksCache) bool {
	if i.contentForRow(row) == nil {
		return false
	}
	return i.mappedRow(row, film, checks)
}

// Thumbnail implements httpsrv.ImageSearchSource.
func (i *ImageIndex) Thumbnail(imageID string) ([]byte, bool, *httpsrv.HTTPError) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", i.path)
	if err != nil {
		return nil, false, httpsrv.ErrHTTP(http.StatusServiceUnavailable, "无法读取索引图片，请刷新或重新查询")
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, "PRAGMA busy_timeout=3000"); err != nil {
		return nil, false, httpsrv.ErrHTTP(http.StatusServiceUnavailable, "无法读取索引图片，请刷新或重新查询")
	}
	var row indexRow
	err = db.QueryRowContext(ctx,
		`SELECT id,film_id,kind,path,video,video_hash,revision,stamp,digest,ratio,gradient,colors FROM images WHERE id=?`, imageID).
		Scan(&row.ID, &row.FilmID, &row.Kind, &row.Path, &row.Video, &row.VideoHash,
			&row.Revision, &row.Stamp, &row.Digest, &row.Ratio, &row.Gradient, &row.Colors)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, httpsrv.ErrHTTP(http.StatusServiceUnavailable, "无法读取索引图片，请刷新或重新查询")
	}
	content := i.contentForRow(&row)
	if content == nil {
		return nil, false, nil
	}
	films, err := i.filmsByIDs(ctx, []string{row.FilmID})
	if err != nil {
		return nil, false, httpsrv.ErrHTTP(http.StatusServiceUnavailable, "无法读取索引图片，请刷新或重新查询")
	}
	if !i.mappedRow(&row, films[row.FilmID], newChecks(i)) {
		return nil, false, nil
	}
	key := thumbKey{id: row.ID, digest: hex.EncodeToString(row.Digest), stamp: row.Stamp}
	thumbnail, err := i.sharedThumbnail(key, func() ([]byte, error) {
		img, err := imaging.OpenFeatureImage(content, "")
		if err != nil {
			return nil, err
		}
		img = imaging.Thumbnail(img, 320, 320)
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 82}); err != nil {
			return nil, err
		}
		return buf.Bytes(), nil
	})
	if err != nil {
		return nil, false, httpsrv.ErrHTTP(http.StatusServiceUnavailable, "无法读取索引图片，请刷新或重新查询")
	}
	return thumbnail, true, nil
}

func (i *ImageIndex) sharedThumbnail(key thumbKey, produce func() ([]byte, error)) ([]byte, error) {
	for {
		i.thumbMu.Lock()
		if cached, ok := i.thumbCache[key]; ok {
			i.thumbMu.Unlock()
			return cached, nil
		}
		if wait, ok := i.thumbInflight[key]; ok {
			i.thumbMu.Unlock()
			<-wait
			continue
		}
		wait := make(chan struct{})
		i.thumbInflight[key] = wait
		i.thumbMu.Unlock()
		content, err := produce()
		i.thumbMu.Lock()
		delete(i.thumbInflight, key)
		if err == nil && content != nil {
			i.thumbCache[key] = content
			i.thumbOrder = append(i.thumbOrder, key)
			i.thumbBytes += int64(len(content))
			for len(i.thumbOrder) > indexThumbnailMax || i.thumbBytes > indexThumbnailByte {
				oldest := i.thumbOrder[0]
				i.thumbOrder = i.thumbOrder[1:]
				if dropped, ok := i.thumbCache[oldest]; ok {
					delete(i.thumbCache, oldest)
					i.thumbBytes -= int64(len(dropped))
				}
			}
		}
		close(wait)
		i.thumbMu.Unlock()
		if err != nil {
			return nil, err
		}
		return content, nil
	}
}

// sqliteMediaLookup reads data/media_index.db's media table when the
// coordinator does not supply a MediaIndex.
type sqliteMediaLookup struct {
	path string
	once sync.Once
	db   *sql.DB
}

func (l *sqliteMediaLookup) lookup(video string) map[string]any {
	l.once.Do(func() {
		if _, err := os.Stat(l.path); err != nil {
			return
		}
		db, err := sql.Open("sqlite", l.path)
		if err == nil {
			l.db = db
		}
	})
	if l.db == nil {
		return nil
	}
	var payload string
	err := l.db.QueryRow("SELECT payload FROM media WHERE path=?", tasks.PathKey(video)).Scan(&payload)
	if err != nil {
		return nil
	}
	return decodeMap(payload)
}

// normalizedCode mirrors image_search._normalized_code.
var codeSepRe = regexp.MustCompile("[\\s_\\x{2010}-\\x{2015}\\x{2212}]+")
var codeLettersRe = regexp.MustCompile("^([A-Z]+)-(\\d)")
var codeFC2Re = regexp.MustCompile("^FC-?2-?(?:PPV-?)?")

func normalizedCode(value string) string {
	code := strings.ToUpper(strings.TrimSpace(norm.NFKC.String(value)))
	code = codeSepRe.ReplaceAllString(code, "-")
	if loc := codeFC2Re.FindStringIndex(code); loc != nil {
		end := loc[1]
		if end < len(code) && code[end] >= '0' && code[end] <= '9' {
			code = "FC2-" + code[end:]
		}
	}
	code = codeLettersRe.ReplaceAllString(code, "$1$2")
	return code
}

func quotePath(value string) string {
	encoded := url.PathEscape(value)
	var b strings.Builder
	for i := 0; i < len(encoded); i++ {
		c := encoded[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '_' || c == '.' || c == '-' || c == '~' || c == '%' {
			b.WriteByte(c)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", c)
	}
	return b.String()
}

var _ = sql.ErrNoRows
var _ = sqliteMediaLookup{}
