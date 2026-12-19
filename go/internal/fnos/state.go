package fnos

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	_ "modernc.org/sqlite"
)

// StateFileName is the incremental cursor database under DATA_DIR.
const StateFileName = "fnos_sync_state.db"

// Image/subtitle classification used by the signature (state.py constants).
var (
	ImageSuffixes    = map[string]bool{".jpg": true, ".jpeg": true, ".png": true, ".webp": true, ".bmp": true}
	ImageStems       = map[string]bool{"poster": true, "cover": true, "fanart": true, "background": true, "backdrop": true}
	ImageDirs        = map[string]bool{"extrafanart": true, "extrathumbs": true}
	SubtitleSuffixes = map[string]bool{".srt": true, ".ass": true}
)

// StatePath is DATA_DIR/fnos_sync_state.db.
func StatePath() string { return dataPath(StateFileName) }

// State is the incremental sync cursor store (fnos_sync_state.db).
type State struct {
	Path string
}

// NewState returns a State rooted at dataDir.
func NewState(dataDir string) *State {
	return &State{Path: filepath.Join(dataDir, StateFileName)}
}

var (
	stateReadyMu sync.Mutex
	stateReady   = map[string]bool{}
)

// openStateConn opens one short-lived connection with WAL + busy_timeout and
// ensures the schema (including the artwork column migration) once per path.
func openStateConn(path string) (*sql.DB, *sql.Conn, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, nil, err
	}
	db.SetMaxOpenConns(1)
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		_ = db.Close()
		return nil, nil, err
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA busy_timeout=15000"); err != nil {
		conn.Close()
		_ = db.Close()
		return nil, nil, err
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA journal_mode=WAL"); err != nil {
		conn.Close()
		_ = db.Close()
		return nil, nil, err
	}
	stateReadyMu.Lock()
	ready := stateReady[path]
	stateReadyMu.Unlock()
	if !ready {
		if err := ensureStateSchema(ctx, conn); err != nil {
			conn.Close()
			_ = db.Close()
			return nil, nil, err
		}
		stateReadyMu.Lock()
		stateReady[path] = true
		stateReadyMu.Unlock()
	}
	return db, conn, nil
}

func ensureStateSchema(ctx context.Context, conn *sql.Conn) error {
	statements := []string{
		`CREATE TABLE IF NOT EXISTS meta (
    key TEXT PRIMARY KEY,
    value TEXT NOT NULL
)`,
		`CREATE TABLE IF NOT EXISTS entries (
    key TEXT PRIMARY KEY,
    nfo_path TEXT NOT NULL,
    video_path TEXT NOT NULL DEFAULT '',
    item_guid TEXT NOT NULL DEFAULT '',
    signature TEXT NOT NULL,
    status TEXT NOT NULL,
    mode TEXT NOT NULL DEFAULT '',
    updated_at REAL NOT NULL,
    error TEXT NOT NULL DEFAULT '',
    artwork TEXT NOT NULL DEFAULT ''
)`,
		`CREATE TABLE IF NOT EXISTS pending (
    key TEXT PRIMARY KEY,
    nfo_path TEXT NOT NULL,
    reason TEXT NOT NULL,
    added_at REAL NOT NULL,
    attempts INTEGER NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT ''
)`,
		`CREATE TABLE IF NOT EXISTS batches (
    id TEXT PRIMARY KEY,
    mode TEXT NOT NULL,
    scope TEXT NOT NULL,
    status TEXT NOT NULL,
    started_at REAL NOT NULL,
    finished_at REAL,
    total INTEGER NOT NULL DEFAULT 0,
    updated INTEGER NOT NULL DEFAULT 0,
    skipped INTEGER NOT NULL DEFAULT 0,
    failed INTEGER NOT NULL DEFAULT 0,
    resumed INTEGER NOT NULL DEFAULT 0,
    error TEXT NOT NULL DEFAULT ''
)`,
	}
	for _, statement := range statements {
		if _, err := conn.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	rows, err := conn.QueryContext(ctx, "PRAGMA table_info(entries)")
	if err != nil {
		return err
	}
	hasArtwork := false
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		if name == "artwork" {
			hasArtwork = true
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if !hasArtwork {
		// Pre-164 state files only knew metadata; artwork stamps are new.
		if _, err := conn.ExecContext(ctx, "ALTER TABLE entries ADD COLUMN artwork TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
	}
	return nil
}

// withConn runs fn on a fresh connection and commits on success / rolls back on
// error, mirroring state.connection().
func (s *State) withConn(fn func(ctx context.Context, conn *sql.Conn) error) error {
	db, conn, err := openStateConn(s.Path)
	if err != nil {
		return err
	}
	defer func() {
		_ = conn.Close()
		_ = db.Close()
	}()
	ctx := context.Background()
	if _, err := conn.ExecContext(ctx, "BEGIN"); err != nil {
		// SQLite implicit transactions start lazily; explicit BEGIN keeps the
		// commit/rollback boundary identical to sqlite3's connection context.
		return err
	}
	if err := fn(ctx, conn); err != nil {
		_, _ = conn.ExecContext(ctx, "ROLLBACK")
		return err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		_, _ = conn.ExecContext(ctx, "ROLLBACK")
		return err
	}
	return nil
}

// Entry is one row of the entries table plus the computed current signature.
type Entry struct {
	Key              string
	NFOPath          string
	VideoPath        string
	ItemGUID         string
	Signature        string
	Status           string
	Mode             string
	UpdatedAt        float64
	Error            string
	Artwork          string
	CurrentSignature string
}

// PendingEntry is one row of the pending queue.
type PendingEntry struct {
	Key         string
	NFOPath     string
	VideoPath   string
	Reason      string
	AddedAt     float64
	Attempts    int
	LastError   string
	VerifyArt   bool
	OverwriteOk bool
}

// StateStats mirrors sync_state.stats().
type StateStats struct {
	Known           int            `json:"known"`
	Pending         int            `json:"pending"`
	Retry           int            `json:"retry"`
	BaselineAt      float64        `json:"baseline_at"`
	BaselineEntries int            `json:"baseline_entries"`
	LastBatch       map[string]any `json:"last_batch"`
}

func (s *State) readMeta(ctx context.Context, conn *sql.Conn, name string) string {
	var value string
	row := conn.QueryRowContext(ctx, "SELECT value FROM meta WHERE key=?", name)
	if err := row.Scan(&value); err != nil {
		return ""
	}
	return value
}

// BaselineAt mirrors state.baseline_at.
func (s *State) BaselineAt() float64 {
	value := 0.0
	_ = s.withConn(func(ctx context.Context, conn *sql.Conn) error {
		raw := s.readMeta(ctx, conn, "baseline_at")
		if raw == "" {
			return nil
		}
		var parsed float64
		if _, err := fmt.Sscanf(raw, "%g", &parsed); err == nil {
			value = parsed
		}
		return nil
	})
	return value
}

// DiscoveryCursorMeta is the meta key holding the bounded new-NFO discovery
// rotation cursor (state.DISCOVERY_CURSOR_META, same spelling as Python so a
// state file written by either bridge resumes the same backlog).
const DiscoveryCursorMeta = "discover_cursor"

// DiscoveryCursor mirrors state.discovery_cursor: the persisted rotation
// cursor for bounded new-NFO discovery (empty = covered). A missing state file
// reads as "" and is never created by this call.
func (s *State) DiscoveryCursor() string {
	if !s.StateExists() {
		return ""
	}
	value := ""
	_ = s.withConn(func(ctx context.Context, conn *sql.Conn) error {
		value = s.readMeta(ctx, conn, DiscoveryCursorMeta)
		return nil
	})
	return value
}

// SetDiscoveryCursor mirrors state.set_discovery_cursor.
func (s *State) SetDiscoveryCursor(value string) error {
	return s.withConn(func(ctx context.Context, conn *sql.Conn) error {
		_, err := conn.ExecContext(ctx, "INSERT OR REPLACE INTO meta VALUES(?,?)", DiscoveryCursorMeta, value)
		return err
	})
}

// RecordBaseline mirrors state.record_baseline.
func (s *State) RecordBaseline(count int) error {
	return s.withConn(func(ctx context.Context, conn *sql.Conn) error {
		if _, err := conn.ExecContext(ctx, "INSERT OR REPLACE INTO meta VALUES('baseline_at',?)", formatFloat(nowSeconds())); err != nil {
			return err
		}
		_, err := conn.ExecContext(ctx, "INSERT OR REPLACE INTO meta VALUES('baseline_entries',?)", count)
		return err
	})
}

func formatFloat(v float64) string {
	return fmt.Sprintf("%v", v)
}

// ---------- run cache ----------

type dirSnapshot struct {
	identity [4]int64
	entries  []DirEntryInfo
}

type infoSnapshot struct {
	identity [4]int64
	info     *dirInfo
}

type nfoSnapshot struct {
	size    int64
	mtimeNs int64
	ino     uint64
	digest  string
}

// DirEntryInfo is one directory entry snapshot: name, is-file, is-dir.
type DirEntryInfo struct {
	Name   string
	IsFile bool
	IsDir  bool
}

type dirInfo struct {
	Videos    []string
	ByStem    map[string][]string
	Keys      map[string]bool
	Images    []string
	Subtitles []string
}

// RunCache is the one-run directory/NFO snapshot cache (the `cache` dict in
// state.py). It is owned by a single run and never persists between runs.
type RunCache struct {
	dirs  map[string]dirSnapshot
	infos map[string]infoSnapshot
	nfos  map[string]nfoSnapshot
}

// NewRunCache returns an empty snapshot cache.
func NewRunCache() *RunCache {
	return &RunCache{
		dirs:  map[string]dirSnapshot{},
		infos: map[string]infoSnapshot{},
		nfos:  map[string]nfoSnapshot{},
	}
}

func statIdentity(path string) ([4]int64, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return [4]int64{}, false
	}
	// dev/ino are not portable; mtime_ns + size is the cross-platform identity
	// (Python's identity also includes st_dev/st_ino on POSIX, where they make
	// a recreated directory invalidate even at equal mtime/size).
	id := [4]int64{0, 0, info.ModTime().UnixNano(), info.Size()}
	if dev, ino, ok := platformDevIno(info); ok {
		id[0], id[1] = dev, ino
	}
	return id, true
}

func readDirectoryEntries(directory string) ([]DirEntryInfo, bool) {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return nil, false
	}
	out := make([]DirEntryInfo, 0, len(entries))
	for _, entry := range entries {
		item := DirEntryInfo{Name: entry.Name()}
		if info, err := entry.Info(); err == nil {
			item.IsDir = info.IsDir()
			item.IsFile = !info.IsDir()
		} else {
			item.IsDir = entry.IsDir()
			item.IsFile = !entry.IsDir()
		}
		out = append(out, item)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, true
}

func directorySnapshot(directory string, cache *RunCache) (*dirSnapshot, bool) {
	cacheKey := PathKey(directory)
	if cache == nil {
		entries, ok := readDirectoryEntries(directory)
		if !ok {
			return nil, false
		}
		return &dirSnapshot{entries: entries}, true
	}
	identity, ok := statIdentity(directory)
	if !ok {
		delete(cache.dirs, cacheKey)
		return nil, false
	}
	if hit, ok := cache.dirs[cacheKey]; ok && hit.identity == identity {
		copied := hit
		return &copied, true
	}
	entries, ok := readDirectoryEntries(directory)
	if !ok {
		delete(cache.dirs, cacheKey)
		return nil, false
	}
	snapshot := dirSnapshot{identity: identity, entries: entries}
	cache.dirs[cacheKey] = snapshot
	return &snapshot, true
}

// DirectoryEntries mirrors state.directory_entries: a shared per-run directory
// snapshot; nil means the directory could not be read and is never cached.
func DirectoryEntries(directory string, cache *RunCache) []DirEntryInfo {
	snapshot, ok := directorySnapshot(directory, cache)
	if !ok {
		return nil
	}
	return snapshot.entries
}

func directoryInfo(directory string, extensions map[string]bool, cache *RunCache) *dirInfo {
	snapshot, ok := directorySnapshot(directory, cache)
	if !ok {
		return nil
	}
	info := buildDirInfo(directory, snapshot.entries, extensions, cache)
	return info
}

func buildDirInfo(directory string, entries []DirEntryInfo, extensions map[string]bool, cache *RunCache) *dirInfo {
	videos := []string{}
	images := []string{}
	subtitles := []string{}
	byStem := map[string][]string{}
	videoKeys := map[string]bool{}
	for _, entry := range entries {
		stem, suffix := splitExt(entry.Name)
		suffix = strings.ToLower(suffix)
		if entry.IsFile {
			if extensions[suffix] {
				videos = append(videos, entry.Name)
				key := strings.ToLower(stem)
				byStem[key] = append(byStem[key], entry.Name)
				videoKeys[MovieFileKey(entry.Name)] = true
			} else if ImageSuffixes[suffix] && ImageStems[strings.ToLower(stem)] {
				images = append(images, entry.Name)
			} else if SubtitleSuffixes[suffix] {
				subtitles = append(subtitles, entry.Name)
			}
		} else if entry.IsDir && ImageDirs[strings.ToLower(entry.Name)] {
			children := DirectoryEntries(filepath.Join(directory, entry.Name), cache)
			for _, child := range children {
				childStem, childExt := splitExt(child.Name)
				_ = childStem
				if child.IsFile && ImageSuffixes[strings.ToLower(childExt)] {
					images = append(images, entry.Name+"/"+child.Name)
				}
			}
		}
	}
	order := func(items []string) {
		sort.SliceStable(items, func(i, j int) bool {
			li, lj := strings.ToLower(items[i]), strings.ToLower(items[j])
			if li != lj {
				return li < lj
			}
			return items[i] < items[j]
		})
	}
	order(videos)
	order(images)
	order(subtitles)
	sortedByStem := make(map[string][]string, len(byStem))
	for key, names := range byStem {
		copied := append([]string(nil), names...)
		order(copied)
		sortedByStem[key] = copied
	}
	return &dirInfo{Videos: videos, ByStem: sortedByStem, Keys: videoKeys, Images: images, Subtitles: subtitles}
}

func splitExt(name string) (string, string) {
	ext := filepath.Ext(name)
	return strings.TrimSuffix(name, ext), ext
}

func videoForNFO(nfoPath string, mediaExts []string, cache *RunCache) string {
	directory := filepath.Dir(nfoPath)
	extensions := map[string]bool{}
	for _, item := range mediaExts {
		extensions[strings.ToLower(item)] = true
	}
	info := directoryInfo(directory, extensions, cache)
	if info == nil {
		return ""
	}
	stem, _ := splitExt(filepath.Base(nfoPath))
	representative := ""
	exact := info.ByStem[strings.ToLower(stem)]
	if len(exact) > 0 {
		representative = exact[0]
	} else if len(info.Keys) == 1 && len(info.Videos) > 0 {
		representative = info.Videos[0]
	}
	if representative == "" {
		return ""
	}
	return abspath(filepath.Join(directory, representative))
}

// ---------- signature ----------

// marker is [name, size, mtime_ns] or [name, null].
type marker struct {
	name   string
	exists bool
	size   int64
	mtime  int64
}

func fileMarker(directory, name string) marker {
	info, err := os.Stat(filepath.Join(directory, name))
	if err != nil {
		return marker{name: name}
	}
	return marker{name: name, exists: true, size: info.Size(), mtime: info.ModTime().UnixNano()}
}

func nfoHash(nfoPath string, cache *RunCache) string {
	cacheKey := nfoPath
	identity, ok := statIdentity(nfoPath)
	if !ok {
		if cache != nil {
			delete(cache.nfos, cacheKey)
		}
		return ""
	}
	if cache != nil && cache.nfos != nil {
		if hit, ok := cache.nfos[cacheKey]; ok && hit.size == identity[3] && hit.mtimeNs == identity[2] && hit.digest != "" {
			return hit.digest
		}
	}
	data, err := os.ReadFile(nfoPath)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	if cache != nil {
		cache.nfos[cacheKey] = nfoSnapshot{size: identity[3], mtimeNs: identity[2], digest: digest}
	}
	return digest
}

// pyJSONString renders one JSON string the way Python json.dumps does with
// ensure_ascii=False (no HTML escaping, raw UTF-8).
func pyJSONString(value string) string {
	var buf strings.Builder
	buf.WriteByte('"')
	for _, r := range value {
		switch r {
		case '"':
			buf.WriteString(`\"`)
		case '\\':
			buf.WriteString(`\\`)
		case '\b':
			buf.WriteString(`\b`)
		case '\f':
			buf.WriteString(`\f`)
		case '\n':
			buf.WriteString(`\n`)
		case '\r':
			buf.WriteString(`\r`)
		case '\t':
			buf.WriteString(`\t`)
		default:
			if r < 0x20 {
				buf.WriteString(fmt.Sprintf(`\u%04x`, r))
			} else {
				buf.WriteRune(r)
			}
		}
	}
	buf.WriteByte('"')
	return buf.String()
}

func pyJSONMarkers(items []marker) string {
	sorted := append([]marker(nil), items...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].name < sorted[j].name })
	parts := make([]string, 0, len(sorted))
	for _, item := range sorted {
		if item.exists {
			parts = append(parts, fmt.Sprintf("[%s,%d,%d]", pyJSONString(item.name), item.size, item.mtime))
		} else {
			parts = append(parts, fmt.Sprintf("[%s,null]", pyJSONString(item.name)))
		}
	}
	return "[" + strings.Join(parts, ",") + "]"
}

// Signature mirrors state.signature: the stable change signature over the NFO
// content hash plus the size and mtime_ns of the relevant sibling videos,
// images and subtitles. The serialized payload is byte-identical to Python's
// json.dumps(payload, ensure_ascii=False, sort_keys=True, separators=(",", ":")).
func Signature(nfoPath string, mediaExts []string, cache *RunCache) string {
	nfoName := filepath.Base(strings.ReplaceAll(nfoPath, "\\", "/"))
	hash := nfoHash(nfoPath, cache)
	if hash == "" {
		return ""
	}
	directory := filepath.Dir(nfoPath)
	extensions := map[string]bool{}
	for _, item := range mediaExts {
		extensions[strings.ToLower(item)] = true
	}
	info := directoryInfo(directory, extensions, cache)
	if info == nil {
		// Python: json.dumps([nfo.name, nfo_hash], ensure_ascii=False) default separators.
		payload := "[" + pyJSONString(nfoName) + ", " + pyJSONString(hash) + "]"
		sum := sha256.Sum256([]byte(payload))
		return hex.EncodeToString(sum[:])
	}
	stem, _ := splitExt(nfoName)
	videos := info.ByStem[strings.ToLower(stem)]
	if len(videos) == 0 {
		videos = info.Videos
	}
	stems := map[string]bool{}
	for _, name := range videos {
		s, _ := splitExt(name)
		stems[strings.ToLower(s)] = true
	}
	if len(stems) == 0 {
		stems[strings.ToLower(stem)] = true
	}
	var subtitles []string
	for _, name := range info.Subtitles {
		s, _ := splitExt(name)
		lowered := strings.ToLower(s)
		if stems[lowered] {
			subtitles = append(subtitles, name)
			continue
		}
		for stemKey := range stems {
			if strings.HasPrefix(lowered, stemKey+".") {
				subtitles = append(subtitles, name)
				break
			}
		}
	}
	videoMarkers := make([]marker, 0, len(videos))
	for _, name := range videos {
		videoMarkers = append(videoMarkers, fileMarker(directory, name))
	}
	imageMarkers := make([]marker, 0, len(info.Images))
	for _, name := range info.Images {
		imageMarkers = append(imageMarkers, fileMarker(directory, name))
	}
	subtitleMarkers := make([]marker, 0, len(subtitles))
	for _, name := range subtitles {
		subtitleMarkers = append(subtitleMarkers, fileMarker(directory, name))
	}
	payload := `{"images":` + pyJSONMarkers(imageMarkers) +
		`,"nfo":[` + pyJSONString(nfoName) + `,` + pyJSONString(hash) + `]` +
		`,"subtitles":` + pyJSONMarkers(subtitleMarkers) +
		`,"videos":` + pyJSONMarkers(videoMarkers) + `}`
	sum := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(sum[:])
}

// ---------- NFO resolution ----------

func nfosForDirectory(directory string) []string {
	found := []string{}
	_ = filepath.WalkDir(directory, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if entry.IsDir() {
			if path == directory {
				return nil
			}
			name := entry.Name()
			if strings.HasPrefix(name, ".") || InternalMediaPath(path) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(entry.Name(), ".") && strings.HasSuffix(entry.Name(), ".nfo") {
			// Python only skips hidden directories; hidden files still count.
		}
		if strings.HasSuffix(strings.ToLower(entry.Name()), ".nfo") {
			found = append(found, path)
		}
		return nil
	})
	return found
}

func nfosForPath(path string, cache *RunCache) []string {
	target := filepath.Clean(path)
	info, err := os.Stat(target)
	if err != nil {
		return nil
	}
	suffix := strings.ToLower(filepath.Ext(target))
	if suffix == ".nfo" && info.Mode().IsRegular() {
		return []string{target}
	}
	if info.Mode().IsRegular() && VideoExtensions[suffix] {
		entries := DirectoryEntries(filepath.Dir(target), cache)
		var files []string
		for _, entry := range entries {
			if entry.IsFile {
				files = append(files, entry.Name)
			}
		}
		nfo := NFOForVideo(target, files)
		if nfo == "" {
			return nil
		}
		return []string{nfo}
	}
	if info.IsDir() && !InternalMediaPath(target) {
		return nfosForDirectory(target)
	}
	return nil
}

// nfosForPaths mirrors state._nfos_for_paths: a walked directory covers every
// later path inside it.
func nfosForPaths(paths []string, cache *RunCache) []string {
	seen := map[string]bool{}
	walked := []string{}
	out := []string{}
	for _, path := range paths {
		key := PathKey(path)
		if seen[key] {
			continue
		}
		seen[key] = true
		covered := false
		for _, base := range walked {
			if key == base || strings.HasPrefix(key, base+string(os.PathSeparator)) {
				covered = true
				break
			}
		}
		if covered {
			continue
		}
		out = append(out, nfosForPath(path, cache)...)
		if info, err := os.Stat(path); err == nil && info.IsDir() && !InternalMediaPath(path) {
			walked = append(walked, key)
		}
	}
	return out
}

// ---------- queue / entries ----------

// Enqueue mirrors state.enqueue: queue every NFO reachable from the paths and
// return the number of newly queued rows. Re-queuing keeps the original reason
// and added_at.
func (s *State) Enqueue(paths []string, reason string, cache *RunCache) (int, error) {
	if cache == nil {
		cache = NewRunCache()
	}
	nfos := map[string]string{}
	for _, nfo := range nfosForPaths(paths, cache) {
		nfos[PathKey(nfo)] = nfo
	}
	if len(nfos) == 0 {
		return 0, nil
	}
	now := nowSeconds()
	queued := 0
	err := s.withConn(func(ctx context.Context, conn *sql.Conn) error {
		existing := map[string]bool{}
		rows, err := conn.QueryContext(ctx, "SELECT key FROM pending")
		if err != nil {
			return err
		}
		for rows.Next() {
			var key string
			if err := rows.Scan(&key); err != nil {
				rows.Close()
				return err
			}
			existing[key] = true
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for key, nfo := range nfos {
			if existing[key] {
				continue
			}
			result, err := conn.ExecContext(ctx,
				"INSERT OR IGNORE INTO pending(key,nfo_path,reason,added_at) VALUES(?,?,?,?)",
				key, abspath(nfo), reason, now)
			if err != nil {
				return err
			}
			if affected, err := result.RowsAffected(); err == nil {
				queued += int(affected)
			}
		}
		return nil
	})
	return queued, err
}

// PendingEntries mirrors state.pending_entries.
func (s *State) PendingEntries() ([]PendingEntry, error) {
	out := []PendingEntry{}
	err := s.withConn(func(ctx context.Context, conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx,
			"SELECT key,nfo_path,reason,added_at,attempts,last_error FROM pending ORDER BY added_at, key")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item PendingEntry
			if err := rows.Scan(&item.Key, &item.NFOPath, &item.Reason, &item.AddedAt, &item.Attempts, &item.LastError); err != nil {
				return err
			}
			out = append(out, item)
		}
		return rows.Err()
	})
	return out, err
}

// PendingCount mirrors state.pending_count.
func (s *State) PendingCount() (int, error) {
	count := 0
	err := s.withConn(func(ctx context.Context, conn *sql.Conn) error {
		return conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM pending").Scan(&count)
	})
	return count, err
}

func scanEntriesRows(rows *sql.Rows) ([]Entry, error) {
	defer rows.Close()
	out := []Entry{}
	for rows.Next() {
		var item Entry
		var errorText, artwork sql.NullString
		if err := rows.Scan(&item.Key, &item.NFOPath, &item.VideoPath, &item.ItemGUID,
			&item.Signature, &item.Status, &item.Mode, &item.UpdatedAt, &errorText, &artwork); err != nil {
			return nil, err
		}
		item.Error = errorText.String
		item.Artwork = artwork.String
		out = append(out, item)
	}
	return out, rows.Err()
}

// Entries mirrors state.entries (all known rows, no signature scan).
func (s *State) Entries() ([]Entry, error) {
	out := []Entry{}
	err := s.withConn(func(ctx context.Context, conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx,
			"SELECT key,nfo_path,video_path,item_guid,signature,status,mode,updated_at,error,artwork FROM entries")
		if err != nil {
			return err
		}
		items, err := scanEntriesRows(rows)
		if err != nil {
			return err
		}
		out = items
		return nil
	})
	return out, err
}

// ScanEntries mirrors state.scan_entries: stat every known entry once, never
// walking media directories.
func (s *State) ScanEntries(mediaExts []string, cache *RunCache) ([]Entry, error) {
	rows, err := s.Entries()
	if err != nil {
		return nil, err
	}
	for index := range rows {
		rows[index].CurrentSignature = Signature(rows[index].NFOPath, mediaExts, cache)
	}
	return rows, nil
}

// ForPaths mirrors state.for_paths: resolve explicit scrape-batch paths for
// this run only.
func (s *State) ForPaths(paths []string, mediaExts []string, reason string, cache *RunCache) []PendingEntry {
	if cache == nil {
		cache = NewRunCache()
	}
	resolved := map[string]PendingEntry{}
	order := []string{}
	for _, nfo := range nfosForPaths(paths, cache) {
		key := PathKey(nfo)
		if _, ok := resolved[key]; !ok {
			order = append(order, key)
		}
		resolved[key] = PendingEntry{
			Key:       key,
			NFOPath:   abspath(nfo),
			VideoPath: videoForNFO(nfo, mediaExts, cache),
			Reason:    reason,
		}
	}
	out := make([]PendingEntry, 0, len(order))
	for _, key := range order {
		out = append(out, resolved[key])
	}
	return out
}

// ClearPending mirrors state.clear_pending.
func (s *State) ClearPending(entryKey string) error {
	return s.withConn(func(ctx context.Context, conn *sql.Conn) error {
		_, err := conn.ExecContext(ctx, "DELETE FROM pending WHERE key=?", entryKey)
		return err
	})
}

// Forget mirrors state.forget: drop the entry from pending and entries (a NFO
// that no longer exists must not linger in the baseline).
func (s *State) Forget(entryKey string) error {
	return s.withConn(func(ctx context.Context, conn *sql.Conn) error {
		if _, err := conn.ExecContext(ctx, "DELETE FROM pending WHERE key=?", entryKey); err != nil {
			return err
		}
		_, err := conn.ExecContext(ctx, "DELETE FROM entries WHERE key=?", entryKey)
		return err
	})
}

const upsertEntrySQL = "INSERT INTO entries(key,nfo_path,video_path,item_guid,signature,status,mode,updated_at,error,artwork) " +
	"VALUES(?,?,?,?,?,'succeeded',?,?,'',?) " +
	"ON CONFLICT(key) DO UPDATE SET nfo_path=excluded.nfo_path, video_path=excluded.video_path, " +
	"item_guid=excluded.item_guid, signature=excluded.signature, status='succeeded', " +
	"mode=excluded.mode, updated_at=excluded.updated_at, error='', artwork=excluded.artwork"

// MarkSuccess mirrors state.mark_success.
func (s *State) MarkSuccess(entryKey, nfoPath, videoPath, itemGUID, signature, mode, artwork string) error {
	return s.withConn(func(ctx context.Context, conn *sql.Conn) error {
		if _, err := conn.ExecContext(ctx, upsertEntrySQL,
			entryKey, nfoPath, videoPath, itemGUID, signature, mode, nowSeconds(), artwork); err != nil {
			return err
		}
		_, err := conn.ExecContext(ctx, "DELETE FROM pending WHERE key=?", entryKey)
		return err
	})
}

// SuccessRow is one pending-success tuple buffered by the runner.
type SuccessRow struct {
	Key       string
	NFOPath   string
	VideoPath string
	ItemGUID  string
	Signature string
	Artwork   string
}

// MarkSuccessMany mirrors state.mark_success_many: persist several successful
// entries in one transaction (50-row batches come from the runner).
func (s *State) MarkSuccessMany(rows []SuccessRow, mode string) (int, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	now := nowSeconds()
	err := s.withConn(func(ctx context.Context, conn *sql.Conn) error {
		for _, row := range rows {
			if _, err := conn.ExecContext(ctx, upsertEntrySQL,
				row.Key, row.NFOPath, row.VideoPath, row.ItemGUID, row.Signature, mode, now, row.Artwork); err != nil {
				return err
			}
			if _, err := conn.ExecContext(ctx, "DELETE FROM pending WHERE key=?", row.Key); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return len(rows), nil
}

// MarkSkipped mirrors state.mark_skipped.
func (s *State) MarkSkipped(entryKey, nfoPath, videoPath, signature, mode, detail string) error {
	return s.withConn(func(ctx context.Context, conn *sql.Conn) error {
		if _, err := conn.ExecContext(ctx,
			"INSERT INTO entries(key,nfo_path,video_path,item_guid,signature,status,mode,updated_at,error) "+
				"VALUES(?,?,?,'',?,'skipped',?,?,?) "+
				"ON CONFLICT(key) DO UPDATE SET nfo_path=excluded.nfo_path, video_path=excluded.video_path, "+
				"signature=excluded.signature, status='skipped', mode=excluded.mode, "+
				"updated_at=excluded.updated_at, error=excluded.error",
			entryKey, nfoPath, videoPath, signature, mode, nowSeconds(), detail); err != nil {
			return err
		}
		_, err := conn.ExecContext(ctx, "DELETE FROM pending WHERE key=?", entryKey)
		return err
	})
}

// MarkFailure mirrors state.mark_failure: mark the entry failed and keep it in
// pending with attempts+1 so the next run retries only that film.
func (s *State) MarkFailure(entryKey, nfoPath, errorText, reason string) error {
	now := nowSeconds()
	if reason == "" {
		reason = "retry"
	}
	return s.withConn(func(ctx context.Context, conn *sql.Conn) error {
		if _, err := conn.ExecContext(ctx,
			"INSERT INTO entries(key,nfo_path,video_path,item_guid,signature,status,mode,updated_at,error) "+
				"VALUES(?,?,'','','','failed','',?,?) "+
				"ON CONFLICT(key) DO UPDATE SET status='failed', updated_at=excluded.updated_at, error=excluded.error",
			entryKey, nfoPath, now, errorText); err != nil {
			return err
		}
		_, err := conn.ExecContext(ctx,
			"INSERT INTO pending(key,nfo_path,reason,added_at,attempts,last_error) VALUES(?,?,?,?,1,?) "+
				"ON CONFLICT(key) DO UPDATE SET nfo_path=excluded.nfo_path, reason=excluded.reason, "+
				"attempts=attempts+1, last_error=excluded.last_error",
			entryKey, nfoPath, reason, now, errorText)
		return err
	})
}

// BeginBatch mirrors state.begin_batch.
func (s *State) BeginBatch(mode, scope string, total int, resumed bool) (string, error) {
	batchID := randomHex32()
	flag := 0
	if resumed {
		flag = 1
	}
	err := s.withConn(func(ctx context.Context, conn *sql.Conn) error {
		_, err := conn.ExecContext(ctx,
			"INSERT INTO batches(id,mode,scope,status,started_at,total,resumed) VALUES(?,?,?,'running',?,?,?)",
			batchID, mode, scope, nowSeconds(), total, flag)
		return err
	})
	return batchID, err
}

// FinishBatch mirrors state.finish_batch (total comes from summary.found).
func (s *State) FinishBatch(batchID string, summary *Summary) error {
	status := "completed"
	errorText := ""
	if summary.Error != "" {
		status = "failed"
		errorText = summary.Error
	}
	return s.withConn(func(ctx context.Context, conn *sql.Conn) error {
		_, err := conn.ExecContext(ctx,
			"UPDATE batches SET status=?, finished_at=?, total=?, updated=?, skipped=?, failed=?, error=? WHERE id=?",
			status, nowSeconds(), summary.Found, summary.Updated, summary.Skipped, summary.Failed, errorText, batchID)
		return err
	})
}

// RecoverInterrupted mirrors state.recover_interrupted: mark a batch abandoned
// by a previous process so a resume can be scheduled.
func (s *State) RecoverInterrupted() (map[string]any, error) {
	var found map[string]any
	err := s.withConn(func(ctx context.Context, conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, "SELECT id,mode,scope,status,started_at,total,updated,skipped,failed,resumed,error FROM batches WHERE status='running' ORDER BY started_at DESC LIMIT 1")
		if err != nil {
			return err
		}
		row := map[string]any{}
		hasRow := false
		if rows.Next() {
			var id, mode, scope, status, errText string
			var startedAt float64
			var total, updated, skipped, failed, resumed int
			if err := rows.Scan(&id, &mode, &scope, &status, &startedAt, &total, &updated, &skipped, &failed, &resumed, &errText); err != nil {
				rows.Close()
				return err
			}
			hasRow = true
			row = map[string]any{"id": id, "mode": mode, "scope": scope, "status": status,
				"started_at": startedAt, "total": total, "updated": updated, "skipped": skipped,
				"failed": failed, "resumed": resumed, "error": errText}
		}
		rows.Close()
		if !hasRow {
			return nil
		}
		if _, err := conn.ExecContext(ctx, "UPDATE batches SET status='interrupted' WHERE status='running'"); err != nil {
			return err
		}
		found = row
		return nil
	})
	return found, err
}

// Stats mirrors state.stats.
func (s *State) Stats() (StateStats, error) {
	out := StateStats{}
	err := s.withConn(func(ctx context.Context, conn *sql.Conn) error {
		row := conn.QueryRowContext(ctx,
			"SELECT (SELECT COUNT(*) FROM entries) AS known, "+
				"(SELECT COUNT(*) FROM pending) AS pending, "+
				"(SELECT COUNT(*) FROM pending WHERE attempts > 0) AS retry")
		if err := row.Scan(&out.Known, &out.Pending, &out.Retry); err != nil {
			return err
		}
		var baselineEntries string
		if raw := s.readMeta(ctx, conn, "baseline_at"); raw != "" {
			_, _ = fmt.Sscanf(raw, "%g", &out.BaselineAt)
		}
		baselineEntries = s.readMeta(ctx, conn, "baseline_entries")
		_, _ = fmt.Sscanf(baselineEntries, "%d", &out.BaselineEntries)
		rows, err := conn.QueryContext(ctx,
			"SELECT id,mode,scope,status,started_at,finished_at,total,updated,skipped,failed,resumed,error FROM batches ORDER BY started_at DESC LIMIT 1")
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			var id, mode, scope, status, errText string
			var startedAt float64
			var finished sql.NullFloat64
			var total, updated, skipped, failed, resumed int
			if err := rows.Scan(&id, &mode, &scope, &status, &startedAt, &finished, &total, &updated, &skipped, &failed, &resumed, &errText); err != nil {
				return err
			}
			batch := map[string]any{"id": id, "mode": mode, "scope": scope, "status": status,
				"started_at": startedAt, "total": total, "updated": updated, "skipped": skipped,
				"failed": failed, "resumed": resumed, "error": errText}
			if finished.Valid {
				batch["finished_at"] = finished.Float64
			} else {
				batch["finished_at"] = nil
			}
			out.LastBatch = batch
		}
		return rows.Err()
	})
	return out, err
}

func randomHex32() string {
	buf, err := randomBytes(16)
	if err != nil {
		return "00000000000000000000000000000000"
	}
	return hex.EncodeToString(buf)
}

// StateExists reports whether the state DB file exists (status polls must not
// create it).
func (s *State) StateExists() bool {
	_, err := os.Stat(s.Path)
	return err == nil
}

// UpdateEntryArtwork persists the artwork stamp JSON for one entry key
// (refresh._adopt_stamp's UPDATE entries SET artwork = ? WHERE key = ?).
func (s *State) UpdateEntryArtwork(entryKey, artwork string) error {
	return s.withConn(func(ctx context.Context, conn *sql.Conn) error {
		_, err := conn.ExecContext(ctx, "UPDATE entries SET artwork = ? WHERE key = ?", artwork, entryKey)
		return err
	})
}
