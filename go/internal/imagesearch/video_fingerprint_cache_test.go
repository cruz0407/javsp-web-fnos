package imagesearch

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"javsp-go/internal/tasks"
)

// ---------------------------------------------------------------------------
// test seams for the validated video-fingerprint cache
// ---------------------------------------------------------------------------

type fingerprintCalls struct {
	mu   sync.Mutex
	n    int
	hook func(path string)
}

func (c *fingerprintCalls) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}

// installFingerprintCalls wraps the real tasks.Fingerprint seam and counts calls.
func installFingerprintCalls(t *testing.T, hook func(path string)) *fingerprintCalls {
	t.Helper()
	c := &fingerprintCalls{hook: hook}
	prev := videoFingerprintFn
	videoFingerprintFn = func(path string) (string, error) {
		fp, err := prev(path)
		c.mu.Lock()
		c.n++
		h := c.hook
		c.mu.Unlock()
		if h != nil {
			h(path)
		}
		return fp, err
	}
	t.Cleanup(func() { videoFingerprintFn = prev })
	return c
}

type stubIdentityState struct {
	mu        sync.Mutex
	ids       map[string]videoFileID
	supported bool
}

func installStubIdentity(t *testing.T) *stubIdentityState {
	t.Helper()
	s := &stubIdentityState{ids: map[string]videoFileID{}, supported: true}
	prev := videoIdentityFn
	videoIdentityFn = func(path string, info os.FileInfo) (videoFileID, bool) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if !s.supported {
			return videoFileID{}, false
		}
		if id, ok := s.ids[path]; ok {
			return id, true
		}
		id := videoFileID{
			size:    info.Size(),
			mtimeNs: info.ModTime().UnixNano(),
			ctimeNs: 1700000000000000000,
			dev:     7,
			ino:     100,
		}
		s.ids[path] = id
		return id, true
	}
	t.Cleanup(func() { videoIdentityFn = prev })
	return s
}

func (s *stubIdentityState) get(path string) videoFileID {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ids[path]
}

func (s *stubIdentityState) update(path string, fn func(*videoFileID)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := s.ids[path]
	fn(&id)
	s.ids[path] = id
}

func (s *stubIdentityState) setSupported(value bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.supported = value
}

// videoFileIdentityForTest calls the real platform identity implementation
// (not the test seam) so platform tests can assert real stat/handle behavior.
func videoFileIdentityForTest(path string) (videoFileID, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return videoFileID{}, false
	}
	return videoFileIdentity(path, info)
}

func openIndexDB(t *testing.T, dataDir string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(dataDir, "image-search.sqlite3"))
	if err != nil {
		t.Fatalf("open index db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// indexDigestForTest hashes every index row (images + video_bindings) so
// scans/rebuilds/cache hits can be checked for identical index output.
func indexDigestForTest(t *testing.T, dataDir string) string {
	t.Helper()
	db := openIndexDB(t, dataDir)
	h := sha256.New()
	rows, err := db.Query(`SELECT id,film_id,kind,path,video,video_hash,hex(revision),stamp,hex(digest),ratio,hex(gradient),hex(colors) FROM images ORDER BY id`)
	if err != nil {
		t.Fatalf("images query: %v", err)
	}
	for rows.Next() {
		var id, filmID, kind, path, video, videoHash, revision, stamp, digest, gradient, colors string
		var ratio float64
		if err := rows.Scan(&id, &filmID, &kind, &path, &video, &videoHash, &revision, &stamp, &digest, &ratio, &gradient, &colors); err != nil {
			rows.Close()
			t.Fatalf("images scan: %v", err)
		}
		fmt.Fprintf(h, "img|%s|%s|%s|%s|%s|%s|%s|%s|%s|%v|%s|%s\n",
			id, filmID, kind, path, video, videoHash, revision, stamp, digest, ratio, gradient, colors)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("images rows: %v", err)
	}
	rows, err = db.Query(`SELECT film_id,digest FROM video_bindings ORDER BY film_id,digest`)
	if err != nil {
		t.Fatalf("bindings query: %v", err)
	}
	for rows.Next() {
		var filmID, digest string
		if err := rows.Scan(&filmID, &digest); err != nil {
			rows.Close()
			t.Fatalf("bindings scan: %v", err)
		}
		fmt.Fprintf(h, "bind|%s|%s\n", filmID, digest)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("bindings rows: %v", err)
	}
	return hex.EncodeToString(h.Sum(nil))
}

type videoFingerprintRow struct {
	Fingerprint string
	Algo        string
	Size        int64
	MtimeNs     int64
	CtimeNs     int64
	Dev         uint64
	Ino         uint64
}

func readVideoFingerprintRow(t *testing.T, dataDir, video string) (videoFingerprintRow, bool) {
	t.Helper()
	db := openIndexDB(t, dataDir)
	var row videoFingerprintRow
	err := db.QueryRow(`SELECT fingerprint,algo,size,mtime_ns,ctime_ns,dev,ino FROM video_fingerprints WHERE path=?`,
		tasks.PathKey(video)).Scan(&row.Fingerprint, &row.Algo, &row.Size, &row.MtimeNs, &row.CtimeNs, &row.Dev, &row.Ino)
	if err == sql.ErrNoRows {
		return row, false
	}
	if err != nil {
		t.Fatalf("read video_fingerprints row: %v", err)
	}
	return row, true
}

func mustQueryMatch(t *testing.T, idx *ImageIndex, image []byte) {
	t.Helper()
	results, apiErr := idx.Query(image, "image/jpeg")
	if apiErr != nil {
		t.Fatalf("query: %v", apiErr)
	}
	if len(results) != 1 {
		t.Fatalf("query results = %d, want 1", len(results))
	}
	if got := mapOfAny(results[0])["film_id"]; got != "film-1" {
		t.Fatalf("query film_id = %v, want film-1", got)
	}
}

// ---------------------------------------------------------------------------
// cache hit across rescans and restart (new ImageIndex over same data dir)
// ---------------------------------------------------------------------------

func TestVideoFingerprintCacheHitAcrossScansAndRestart(t *testing.T) {
	f := newIndexFixture(t)
	stub := installStubIdentity(t)
	calls := installFingerprintCalls(t, nil)

	if err := f.index.ScanNow(false); err != nil {
		t.Fatalf("first scan: %v", err)
	}
	if calls.count() != 1 {
		t.Fatalf("first scan fingerprint calls = %d, want 1", calls.count())
	}
	wantFP, err := tasks.Fingerprint(f.video)
	if err != nil {
		t.Fatal(err)
	}
	row, ok := readVideoFingerprintRow(t, f.dataDir, f.video)
	if !ok {
		t.Fatal("video_fingerprints row missing after first scan")
	}
	id := stub.get(f.video)
	if row.Fingerprint != wantFP || row.Algo != tasks.FingerprintAlgorithmVersion ||
		row.Size != id.size || row.MtimeNs != id.mtimeNs || row.CtimeNs != id.ctimeNs ||
		row.Dev != id.dev || row.Ino != id.ino {
		t.Fatalf("cache row = %+v, want fp=%s algo=%s id=%+v", row, wantFP, tasks.FingerprintAlgorithmVersion, id)
	}
	digestFirst := indexDigestForTest(t, f.dataDir)
	mustQueryMatch(t, f.index, f.posterB)

	// Same ImageIndex, unchanged files: no video fingerprint recomputation.
	if err := f.index.ScanNow(false); err != nil {
		t.Fatalf("second scan: %v", err)
	}
	if calls.count() != 1 {
		t.Fatalf("unchanged rescan recomputed the video fingerprint: calls=%d", calls.count())
	}

	// Restart: a new ImageIndex over the same data dir (separate DB handle).
	restarted := NewIndex(IndexDeps{DataDir: f.dataDir, Tasks: f.catalog, ScanDelay: 1e-9, Interval: time.Hour})
	if err := restarted.ScanNow(false); err != nil {
		t.Fatalf("restart scan: %v", err)
	}
	if calls.count() != 1 {
		t.Fatalf("restart recomputed the video fingerprint: calls=%d", calls.count())
	}
	if digest := indexDigestForTest(t, f.dataDir); digest != digestFirst {
		t.Fatalf("index digest changed after cached rescans: %s != %s", digest, digestFirst)
	}
	status := statusMap(t, restarted.Status())
	if status["state"] != "ready" || intOfAny(status["images"]) != 3 || intOfAny(status["films"]) != 1 || intOfAny(status["skipped"]) != 0 {
		t.Fatalf("restart status = %v", status)
	}
	mustQueryMatch(t, restarted, f.posterB)
}

// ---------------------------------------------------------------------------
// invalidation: metadata/identity/algo/record changes must recompute
// ---------------------------------------------------------------------------

func TestVideoFingerprintCacheInvalidation(t *testing.T) {
	type testCase struct {
		name          string
		mutate        func(t *testing.T, f *indexFixture, stub *stubIdentityState)
		wantRecompute int
		wantImages    int
	}
	sameLenAlt := []byte("other-vidoe") // same 11 bytes, different content
	if len(sameLenAlt) != len([]byte("video-bytes")) {
		t.Fatal("test video replacement must keep the length")
	}
	cases := []testCase{
		{
			name:          "unchanged hits cache",
			mutate:        func(t *testing.T, f *indexFixture, stub *stubIdentityState) {},
			wantRecompute: 0, wantImages: 3,
		},
		{
			name: "mtime change forces recompute",
			mutate: func(t *testing.T, f *indexFixture, stub *stubIdentityState) {
				stub.update(f.video, func(id *videoFileID) { id.mtimeNs += int64(time.Second) })
			},
			wantRecompute: 1, wantImages: 3,
		},
		{
			name: "ctime-only change forces recompute",
			mutate: func(t *testing.T, f *indexFixture, stub *stubIdentityState) {
				stub.update(f.video, func(id *videoFileID) { id.ctimeNs += 1 })
			},
			wantRecompute: 1, wantImages: 3,
		},
		{
			name: "inode change forces recompute even if size/mtime/ctime match",
			mutate: func(t *testing.T, f *indexFixture, stub *stubIdentityState) {
				stub.update(f.video, func(id *videoFileID) { id.ino += 1 })
			},
			wantRecompute: 1, wantImages: 3,
		},
		{
			name: "device change forces recompute",
			mutate: func(t *testing.T, f *indexFixture, stub *stubIdentityState) {
				stub.update(f.video, func(id *videoFileID) { id.dev += 1 })
			},
			wantRecompute: 1, wantImages: 3,
		},
		{
			name: "size change forces recompute",
			mutate: func(t *testing.T, f *indexFixture, stub *stubIdentityState) {
				writeFile(t, f.video, []byte("this-video-is-longer-now"))
				stub.update(f.video, func(id *videoFileID) { id.size = 25 })
			},
			wantRecompute: 1, wantImages: 0,
		},
		{
			name: "same-size same-mtime replacement detected via inode",
			mutate: func(t *testing.T, f *indexFixture, stub *stubIdentityState) {
				orig, err := os.Stat(f.video)
				if err != nil {
					t.Fatal(err)
				}
				writeFile(t, f.video, sameLenAlt)
				// restore mtime: size and mtime are identical to the cached row,
				// only the inode/identity changed (rename-over replacement).
				if err := os.Chtimes(f.video, orig.ModTime(), orig.ModTime()); err != nil {
					t.Fatal(err)
				}
				stub.update(f.video, func(id *videoFileID) { id.ino += 1 })
			},
			wantRecompute: 1, wantImages: 0,
		},
		{
			name: "in-place rewrite with restored mtime detected via ctime",
			mutate: func(t *testing.T, f *indexFixture, stub *stubIdentityState) {
				orig, err := os.Stat(f.video)
				if err != nil {
					t.Fatal(err)
				}
				writeFile(t, f.video, sameLenAlt)
				if err := os.Chtimes(f.video, orig.ModTime(), orig.ModTime()); err != nil {
					t.Fatal(err)
				}
				stub.update(f.video, func(id *videoFileID) { id.ctimeNs += 1 })
			},
			wantRecompute: 1, wantImages: 0,
		},
		{
			name: "old cache algo version forces recompute",
			mutate: func(t *testing.T, f *indexFixture, stub *stubIdentityState) {
				db := openIndexDB(t, f.dataDir)
				if _, err := db.Exec(`UPDATE video_fingerprints SET algo='legacy-v0' WHERE path=?`, tasks.PathKey(f.video)); err != nil {
					t.Fatal(err)
				}
			},
			wantRecompute: 1, wantImages: 3,
		},
		{
			name: "malformed cached fingerprint forces recompute",
			mutate: func(t *testing.T, f *indexFixture, stub *stubIdentityState) {
				db := openIndexDB(t, f.dataDir)
				if _, err := db.Exec(`UPDATE video_fingerprints SET fingerprint='not-a-fingerprint' WHERE path=?`, tasks.PathKey(f.video)); err != nil {
					t.Fatal(err)
				}
			},
			wantRecompute: 1, wantImages: 3,
		},
		{
			name: "missing cache row recomputes once and repopulates",
			mutate: func(t *testing.T, f *indexFixture, stub *stubIdentityState) {
				db := openIndexDB(t, f.dataDir)
				if _, err := db.Exec(`DELETE FROM video_fingerprints`); err != nil {
					t.Fatal(err)
				}
			},
			wantRecompute: 1, wantImages: 3,
		},
		{
			name: "unsupported identity falls back to the original read path",
			mutate: func(t *testing.T, f *indexFixture, stub *stubIdentityState) {
				stub.setSupported(false)
			},
			wantRecompute: 1, wantImages: 3,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newIndexFixture(t)
			stub := installStubIdentity(t)
			calls := installFingerprintCalls(t, nil)
			if err := f.index.ScanNow(false); err != nil {
				t.Fatalf("initial scan: %v", err)
			}
			if calls.count() != 1 {
				t.Fatalf("initial fingerprint calls = %d, want 1", calls.count())
			}
			tc.mutate(t, f, stub)
			before := calls.count()
			if err := f.index.ScanNow(false); err != nil {
				t.Fatalf("rescan: %v", err)
			}
			if delta := calls.count() - before; delta != tc.wantRecompute {
				t.Fatalf("fingerprint calls delta = %d, want %d", delta, tc.wantRecompute)
			}
			status := statusMap(t, f.index.Status())
			if intOfAny(status["images"]) != tc.wantImages {
				t.Fatalf("images = %v, want %d (status=%v)", status["images"], tc.wantImages, status)
			}
			if stub.supported {
				wantFP, err := tasks.Fingerprint(f.video)
				if err != nil {
					t.Fatal(err)
				}
				row, ok := readVideoFingerprintRow(t, f.dataDir, f.video)
				if !ok || row.Fingerprint != wantFP || row.Algo != tasks.FingerprintAlgorithmVersion {
					t.Fatalf("cache row = %+v ok=%v, want fp=%s algo=%s", row, ok, wantFP, tasks.FingerprintAlgorithmVersion)
				}
			}
			if tc.wantImages == 3 {
				mustQueryMatch(t, f.index, f.posterB)
			}
		})
	}
}

func TestVideoFingerprintCacheUnsupportedIdentityWritesNoCache(t *testing.T) {
	f := newIndexFixture(t)
	stub := installStubIdentity(t)
	stub.setSupported(false)
	calls := installFingerprintCalls(t, nil)
	if err := f.index.ScanNow(false); err != nil {
		t.Fatalf("scan: %v", err)
	}
	if err := f.index.ScanNow(false); err != nil {
		t.Fatalf("rescan: %v", err)
	}
	if calls.count() != 2 {
		t.Fatalf("unsupported identity must always fall back: calls=%d want 2", calls.count())
	}
	if _, ok := readVideoFingerprintRow(t, f.dataDir, f.video); ok {
		t.Fatal("unsupported identity must not write a video_fingerprints row")
	}
	if status := statusMap(t, f.index.Status()); intOfAny(status["images"]) != 3 {
		t.Fatalf("status = %v", status)
	}
}

// ---------------------------------------------------------------------------
// forced rebuild re-verifies, refreshes cache and drops stale rows
// ---------------------------------------------------------------------------

func TestVideoFingerprintCacheRebuildReverifies(t *testing.T) {
	f := newIndexFixture(t)
	installStubIdentity(t)
	calls := installFingerprintCalls(t, nil)
	if err := f.index.ScanNow(false); err != nil {
		t.Fatalf("initial scan: %v", err)
	}
	if err := f.index.ScanNow(false); err != nil {
		t.Fatalf("second scan: %v", err)
	}
	if calls.count() != 1 {
		t.Fatalf("cached rescans calls = %d, want 1", calls.count())
	}
	digestBefore := indexDigestForTest(t, f.dataDir)
	// Add a stale row that only a rebuild is allowed to clear.
	db := openIndexDB(t, f.dataDir)
	if _, err := db.Exec(`INSERT OR REPLACE INTO video_fingerprints(path,fingerprint,algo,size,mtime_ns,ctime_ns,dev,ino) VALUES('c:\\stale\\gone.mp4',?,?,1,2,3,4,5)`,
		"0000000000000000000000000000000000000000000000000000000000000000", tasks.FingerprintAlgorithmVersion); err != nil {
		t.Fatal(err)
	}
	// Forced rebuild must re-read the video even though identity+algo match.
	if err := f.index.ScanNow(true); err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	if calls.count() != 2 {
		t.Fatalf("forced rebuild did not re-verify: calls=%d want 2", calls.count())
	}
	if digestAfter := indexDigestForTest(t, f.dataDir); digestAfter != digestBefore {
		t.Fatalf("index digest changed across rebuild: %s != %s", digestAfter, digestBefore)
	}
	if _, ok := readVideoFingerprintRow(t, f.dataDir, f.video); !ok {
		t.Fatal("rebuild must keep the current video_fingerprints row")
	}
	var stale int
	if err := db.QueryRow(`SELECT count(*) FROM video_fingerprints WHERE path='c:\stale\gone.mp4'`).Scan(&stale); err != nil {
		t.Fatal(err)
	}
	if stale != 0 {
		t.Fatalf("rebuild left stale cache rows: %d", stale)
	}
}

// ---------------------------------------------------------------------------
// old database upgrade: existing index without the cache table
// ---------------------------------------------------------------------------

func TestVideoFingerprintCacheOldDatabaseUpgrade(t *testing.T) {
	f := newIndexFixture(t)
	installStubIdentity(t)
	calls := installFingerprintCalls(t, nil)
	if err := f.index.ScanNow(false); err != nil {
		t.Fatalf("initial scan: %v", err)
	}
	digestBefore := indexDigestForTest(t, f.dataDir)
	// Simulate an old image-search.sqlite3: index rows exist, cache table absent.
	db := openIndexDB(t, f.dataDir)
	if _, err := db.Exec(`DROP TABLE video_fingerprints`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	// Restart on the old database: table is recreated, existing rows survive,
	// and the first scan repopulates the cache by reading the video once.
	restarted := NewIndex(IndexDeps{DataDir: f.dataDir, Tasks: f.catalog, ScanDelay: 1e-9, Interval: time.Hour})
	if err := restarted.ScanNow(false); err != nil {
		t.Fatalf("upgrade scan: %v", err)
	}
	if calls.count() != 2 {
		t.Fatalf("old-db upgrade scan calls = %d, want 2", calls.count())
	}
	if digestAfter := indexDigestForTest(t, f.dataDir); digestAfter != digestBefore {
		t.Fatalf("index digest changed during upgrade: %s != %s", digestAfter, digestBefore)
	}
	if _, ok := readVideoFingerprintRow(t, f.dataDir, f.video); !ok {
		t.Fatal("upgrade scan did not repopulate video_fingerprints")
	}
	// Next restart hits the cache.
	third := NewIndex(IndexDeps{DataDir: f.dataDir, Tasks: f.catalog, ScanDelay: 1e-9, Interval: time.Hour})
	if err := third.ScanNow(false); err != nil {
		t.Fatalf("post-upgrade restart: %v", err)
	}
	if calls.count() != 2 {
		t.Fatalf("post-upgrade restart recomputed fingerprint: calls=%d", calls.count())
	}
	if status := statusMap(t, third.Status()); intOfAny(status["images"]) != 3 {
		t.Fatalf("post-upgrade status = %v", status)
	}
}

// ---------------------------------------------------------------------------
// corrupt/abnormal cache table must never fail the index scan
// ---------------------------------------------------------------------------

func TestVideoFingerprintCacheAbnormalTableFallsBack(t *testing.T) {
	f := newIndexFixture(t)
	installStubIdentity(t)
	calls := installFingerprintCalls(t, nil)
	// A malformed table with the expected name but wrong columns.
	if err := os.MkdirAll(f.dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(f.dataDir, "image-search.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE video_fingerprints (junk TEXT)`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	for i := 0; i < 2; i++ {
		if err := f.index.ScanNow(false); err != nil {
			t.Fatalf("scan %d with abnormal cache table: %v", i+1, err)
		}
	}
	if calls.count() != 2 {
		t.Fatalf("abnormal cache must fall back each scan: calls=%d want 2", calls.count())
	}
	status := statusMap(t, f.index.Status())
	if status["state"] != "ready" || intOfAny(status["images"]) != 3 || intOfAny(status["films"]) != 1 {
		t.Fatalf("status with abnormal cache table = %v", status)
	}
	mustQueryMatch(t, f.index, f.posterB)
}

// ---------------------------------------------------------------------------
// file changing while the fingerprint is being read must not bind/cache it
// ---------------------------------------------------------------------------

func TestVideoFingerprintCacheMidScanChangeNotCached(t *testing.T) {
	f := newIndexFixture(t)
	stub := installStubIdentity(t)
	changed := false
	calls := installFingerprintCalls(t, func(path string) {
		if !changed {
			changed = true
			// Change the video after Fingerprint read it: identity changes.
			writeFile(t, f.video, []byte("changed-mid-scan-video"))
			stub.update(f.video, func(id *videoFileID) {
				id.size = 22
				id.mtimeNs += int64(time.Second)
				id.ctimeNs += 1
			})
		}
	})
	if err := f.index.ScanNow(false); err != nil {
		t.Fatalf("scan: %v", err)
	}
	if !changed || calls.count() != 1 {
		t.Fatalf("mid-scan mutation hook not exercised: changed=%v calls=%d", changed, calls.count())
	}
	if _, ok := readVideoFingerprintRow(t, f.dataDir, f.video); ok {
		t.Fatal("a video that changed during the scan must not be cached")
	}
	status := statusMap(t, f.index.Status())
	if status["state"] != "ready" || intOfAny(status["images"]) != 0 {
		t.Fatalf("mid-scan change status = %v, want ready with 0 images", status)
	}
	// Next scan (file now stable) recomputes and caches it.
	if err := f.index.ScanNow(false); err != nil {
		t.Fatalf("follow-up scan: %v", err)
	}
	if calls.count() != 2 {
		t.Fatalf("follow-up scan calls = %d, want 2", calls.count())
	}
	if _, ok := readVideoFingerprintRow(t, f.dataDir, f.video); !ok {
		t.Fatal("stable follow-up scan should populate the cache")
	}
	if status := statusMap(t, f.index.Status()); intOfAny(status["images"]) != 3 {
		t.Fatalf("follow-up status = %v", status)
	}
}

// ---------------------------------------------------------------------------
// deleted/recreated video: incremental delete semantics preserved
// ---------------------------------------------------------------------------

func TestVideoFingerprintCacheDeletedAndRecreatedVideo(t *testing.T) {
	f := newIndexFixture(t)
	stub := installStubIdentity(t)
	calls := installFingerprintCalls(t, nil)
	if err := f.index.ScanNow(false); err != nil {
		t.Fatalf("initial scan: %v", err)
	}
	if err := os.Remove(f.video); err != nil {
		t.Fatal(err)
	}
	if err := f.index.ScanNow(false); err != nil {
		t.Fatalf("scan after delete: %v", err)
	}
	if calls.count() != 1 {
		t.Fatalf("deleted video must not trigger a fingerprint read: calls=%d", calls.count())
	}
	status := statusMap(t, f.index.Status())
	if status["state"] != "ready" || intOfAny(status["images"]) != 0 {
		t.Fatalf("delete status = %v, want ready with 0 images", status)
	}
	// Recreate the video at the same path with the same bytes: same fingerprint,
	// so the existing binding still matches; identity changed (new inode/ctime),
	// so it re-reads instead of reusing the stale path-keyed cache row.
	writeFile(t, f.video, []byte("video-bytes"))
	stub.update(f.video, func(id *videoFileID) {
		id.ino += 1
		id.ctimeNs += 1
	})
	if err := f.index.ScanNow(false); err != nil {
		t.Fatalf("scan after recreate: %v", err)
	}
	if calls.count() != 2 {
		t.Fatalf("recreated video must be re-verified: calls=%d want 2", calls.count())
	}
	if status := statusMap(t, f.index.Status()); intOfAny(status["images"]) != 3 {
		t.Fatalf("recreate status = %v", status)
	}
}

// ---------------------------------------------------------------------------
// paused/stopped scan must not leave partial cache rows; resume recovers
// ---------------------------------------------------------------------------

func TestVideoFingerprintCachePausedScanDiscardsPending(t *testing.T) {
	f := newIndexFixture(t)
	installStubIdentity(t)
	var once sync.Once
	var idx *ImageIndex
	var hookCalls int
	var mu sync.Mutex
	calls := installFingerprintCalls(t, func(path string) {
		mu.Lock()
		hookCalls++
		mu.Unlock()
		once.Do(func() { idx.SetPaused(true) })
	})
	idx = f.index
	if err := idx.ScanNow(false); err != nil {
		t.Fatalf("paused scan: %v", err)
	}
	mu.Lock()
	seenHook := hookCalls
	mu.Unlock()
	if seenHook != 1 {
		t.Fatalf("hook calls = %d, want 1", seenHook)
	}
	if status := statusMap(t, idx.Status()); status["state"] != "paused" {
		t.Fatalf("status after interrupted scan = %v", status)
	}
	if _, ok := readVideoFingerprintRow(t, f.dataDir, f.video); ok {
		t.Fatal("interrupted scan must not persist pending cache rows")
	}
	// Resume: pending scan recomputes and populates cache + index.
	idx.SetPaused(false)
	if err := idx.ScanNow(false); err != nil {
		t.Fatalf("resume scan: %v", err)
	}
	if calls.count() != 2 {
		t.Fatalf("resume calls = %d, want 2", calls.count())
	}
	if _, ok := readVideoFingerprintRow(t, f.dataDir, f.video); !ok {
		t.Fatal("resume scan did not populate the cache")
	}
	if status := statusMap(t, idx.Status()); intOfAny(status["images"]) != 3 || status["state"] != "ready" {
		t.Fatalf("resume status = %v", status)
	}
}

// ---------------------------------------------------------------------------
// concurrency: duplicate ScanNow calls collapse; concurrent readers stay safe
// ---------------------------------------------------------------------------

func TestVideoFingerprintCacheConcurrentScansAndReaders(t *testing.T) {
	f := newIndexFixture(t)
	installStubIdentity(t)
	calls := installFingerprintCalls(t, nil)
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := f.index.ScanNow(false); err != nil {
				errs <- err
			}
		}()
	}
	// Concurrent readers (status/query) while the scan writes.
	stop := make(chan struct{})
	var readers sync.WaitGroup
	for i := 0; i < 2; i++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-stop:
					return
				default:
					_ = f.index.Status()
					_, _ = f.index.Query(f.posterB, "image/jpeg")
				}
			}
		}()
	}
	wg.Wait()
	close(stop)
	readers.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent ScanNow error: %v", err)
	}
	if calls.count() != 1 {
		t.Fatalf("concurrent scans performed %d fingerprint reads, want 1", calls.count())
	}
	if status := statusMap(t, f.index.Status()); intOfAny(status["images"]) != 3 || status["state"] != "ready" {
		t.Fatalf("concurrent status = %v", status)
	}
	mustQueryMatch(t, f.index, f.posterB)
}