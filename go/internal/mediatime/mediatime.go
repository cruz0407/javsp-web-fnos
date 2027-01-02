// Package mediatime resolves local media file times for the library
// "最近入库" (added_at) ordering. fnOS orders a media library by the media file
// timestamp, so the overview sort prefers the real file mtime and only falls
// back to database timestamps when no file time can be obtained.
//
// Resolution order for one film's candidate paths: a regular local file's
// mtime (via os.Stat), then the media_index.db cached mtime (files table, then
// media payload), then no time. Every path is an exact absolute path: relative
// paths are resolved with filepath.Abs and lookups never match by basename, so
// a missing or remapped path cannot pin a film to another film's timestamp.
//
// Results are cached per canonical path for a short TTL so overview pages and
// polling probes do not stat every film on every request. Directory walking is
// never performed: only the known video paths of the matched films are probed.
package mediatime

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

const (
	// CacheTTL is how long a resolved or missing path keeps its cached verdict.
	CacheTTL = 30 * time.Second

	cacheMaxEntries = 8192
	statWorkers     = 8
	mediaIndexChunk = 400
)

// Time is a resolved media file timestamp in Unix nanoseconds.
type Time struct {
	NS int64
	OK bool
}

type cacheEntry struct {
	value   Time
	expires time.Time
}

type pathSlot struct {
	key     string   // canonical cache key for the primary candidate path
	stats   []string // paths to probe with os.Stat, in order
	lookups []string // keys to probe in media_index.db, in order
}

type mappingPair struct {
	container string
	host      string
}

// Resolver caches file times and reads media_index.db read-only without
// holding a long-lived database connection.
type Resolver struct {
	dataDir string
	now     func() time.Time

	mu    sync.Mutex
	cache map[string]cacheEntry
}

// NewResolver returns a resolver that may consult <dataDir>/media_index.db.
func NewResolver(dataDir string) *Resolver {
	return &Resolver{
		dataDir: strings.TrimSpace(dataDir),
		now:     time.Now,
		cache:   map[string]cacheEntry{},
	}
}

// Invalidate drops all cached verdicts.
func (r *Resolver) Invalidate() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.cache = map[string]cacheEntry{}
	r.mu.Unlock()
}

// Resolve returns the first candidate path with a known file time.
func (r *Resolver) Resolve(ctx context.Context, candidates []string) Time {
	if r == nil {
		return Time{}
	}
	return r.ResolveBatch(ctx, [][]string{candidates})[0]
}

// ResolveBatch resolves each film's ordered candidate paths. A candidate path
// is only used when it exactly matches a local file or a media_index row.
func (r *Resolver) ResolveBatch(ctx context.Context, batches [][]string) []Time {
	out := make([]Time, len(batches))
	if r == nil {
		return out
	}
	if ctx == nil {
		ctx = context.Background()
	}
	now := r.now()
	slotsByBatch := make([][]pathSlot, len(batches))
	slotByKey := map[string]pathSlot{}
	keys := make([]string, 0)
	for i, batch := range batches {
		seen := map[string]bool{}
		slots := make([]pathSlot, 0, len(batch))
		for _, raw := range batch {
			slot := makeSlot(raw)
			if slot.key == "" || seen[slot.key] {
				continue
			}
			seen[slot.key] = true
			slots = append(slots, slot)
			if _, exists := slotByKey[slot.key]; !exists {
				slotByKey[slot.key] = slot
				keys = append(keys, slot.key)
			}
		}
		slotsByBatch[i] = slots
	}
	if len(keys) == 0 {
		return out
	}
	resolved := make(map[string]Time, len(keys))
	missing := make([]string, 0, len(keys))
	r.mu.Lock()
	for _, key := range keys {
		if entry, ok := r.cache[key]; ok && now.Before(entry.expires) {
			resolved[key] = entry.value
			continue
		}
		missing = append(missing, key)
	}
	r.mu.Unlock()
	if len(missing) > 0 {
		// Probe every distinct stat path once, with bounded concurrency.
		statSet := map[string]bool{}
		statList := make([]string, 0)
		for _, key := range missing {
			for _, p := range slotByKey[key].stats {
				if !statSet[p] {
					statSet[p] = true
					statList = append(statList, p)
				}
			}
		}
		statResults := statPaths(ctx, statList)
		unresolved := make([]string, 0)
		for _, key := range missing {
			slot := slotByKey[key]
			var found Time
			for _, p := range slot.stats {
				if value := statResults[p]; value.OK {
					found = value
					break
				}
			}
			if found.OK {
				resolved[key] = found
			} else {
				unresolved = append(unresolved, key)
			}
		}
		if len(unresolved) > 0 {
			lookupSet := map[string]bool{}
			lookupKeys := make([]string, 0)
			for _, key := range unresolved {
				for _, k := range slotByKey[key].lookups {
					if !lookupSet[k] {
						lookupSet[k] = true
						lookupKeys = append(lookupKeys, k)
					}
				}
			}
			indexTimes := r.lookupMediaIndex(ctx, lookupKeys)
			for _, key := range unresolved {
				for _, k := range slotByKey[key].lookups {
					if value, ok := indexTimes[k]; ok && value.OK {
						resolved[key] = value
						break
					}
				}
			}
		}
		r.mu.Lock()
		if len(r.cache) > cacheMaxEntries {
			r.cache = map[string]cacheEntry{}
		}
		expires := now.Add(CacheTTL)
		for _, key := range missing {
			r.cache[key] = cacheEntry{value: resolved[key], expires: expires}
		}
		r.mu.Unlock()
	}
	for i, slots := range slotsByBatch {
		for _, slot := range slots {
			if value := resolved[slot.key]; value.OK {
				out[i] = value
				break
			}
		}
	}
	return out
}

func makeSlot(raw string) pathSlot {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return pathSlot{}
	}
	expanded := expandHome(raw)
	primary := canonicalPath(expanded)
	if primary == "" {
		return pathSlot{}
	}
	stats := make([]string, 0, 4)
	seenStat := map[string]bool{}
	addStat := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" || seenStat[p] {
			return
		}
		seenStat[p] = true
		stats = append(stats, p)
	}
	addStat(expanded)
	addStat(primary)
	variants := pathMapVariants(expanded)
	for _, value := range variants {
		addStat(value)
		addStat(canonicalPath(value))
	}
	lookups := make([]string, 0, 4)
	seenLookup := map[string]bool{}
	addLookup := func(p string) {
		if p == "" {
			return
		}
		canonical := canonicalPath(p)
		for _, key := range []string{canonical, strings.ReplaceAll(canonical, "\\", "/")} {
			if key != "" && !seenLookup[key] {
				seenLookup[key] = true
				lookups = append(lookups, key)
			}
		}
	}
	addLookup(primary)
	for _, value := range variants {
		addLookup(value)
	}
	return pathSlot{key: primary, stats: stats, lookups: lookups}
}

func statPaths(ctx context.Context, paths []string) map[string]Time {
	results := make(map[string]Time, len(paths))
	if len(paths) == 0 {
		return results
	}
	workers := statWorkers
	if workers > len(paths) {
		workers = len(paths)
	}
	values := make([]Time, len(paths))
	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup
	for i, p := range paths {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, p string) {
			defer wg.Done()
			defer func() { <-sem }()
			if ctx == nil || ctx.Err() == nil {
				if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() {
					if mtime := info.ModTime().UnixNano(); mtime > 0 {
						values[i] = Time{NS: mtime, OK: true}
					}
				}
			}
		}(i, p)
	}
	wg.Wait()
	for i, p := range paths {
		results[p] = values[i]
	}
	return results
}

func (r *Resolver) lookupMediaIndex(ctx context.Context, keys []string) map[string]Time {
	found := map[string]Time{}
	if r == nil || strings.TrimSpace(r.dataDir) == "" || len(keys) == 0 {
		return found
	}
	dbPath := filepath.Join(r.dataDir, "media_index.db")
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
	remember := func(pathValue string, ns int64) {
		if ns <= 0 || strings.TrimSpace(pathValue) == "" {
			return
		}
		canonical := canonicalPath(pathValue)
		for _, key := range []string{canonical, strings.ReplaceAll(canonical, "\\", "/")} {
			if key == "" {
				continue
			}
			if existing, ok := found[key]; ok && existing.NS >= ns {
				continue
			}
			found[key] = Time{NS: ns, OK: true}
		}
	}
	for start := 0; start < len(keys); start += mediaIndexChunk {
		end := start + mediaIndexChunk
		if end > len(keys) {
			end = len(keys)
		}
		chunk := keys[start:end]
		args := make([]any, len(chunk))
		for i, key := range chunk {
			args[i] = key
		}
		marks := strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")
		rows, queryErr := db.QueryContext(ctx, "SELECT path,mtime_ns FROM files WHERE path IN ("+marks+")", args...)
		if queryErr == nil {
			for rows.Next() {
				var pathValue string
				var mtime sql.NullInt64
				if scanErr := rows.Scan(&pathValue, &mtime); scanErr == nil && mtime.Valid {
					remember(pathValue, mtime.Int64)
				}
			}
			rows.Close()
		}
		rows, queryErr = db.QueryContext(ctx,
			"SELECT path, CASE WHEN json_valid(payload) THEN json_extract(payload,'$.mtime_ns') ELSE NULL END FROM media WHERE path IN ("+marks+")",
			args...)
		if queryErr == nil {
			for rows.Next() {
				var pathValue string
				var raw any
				if scanErr := rows.Scan(&pathValue, &raw); scanErr == nil {
					remember(pathValue, numberToInt64(raw))
				}
			}
			rows.Close()
		}
	}
	return found
}

func numberToInt64(value any) int64 {
	switch v := value.(type) {
	case int64:
		return v
	case float64:
		return int64(v)
	case string:
		parsed, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		return parsed
	case []byte:
		parsed, _ := strconv.ParseInt(strings.TrimSpace(string(v)), 10, 64)
		return parsed
	default:
		return 0
	}
}

func canonicalPath(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	value = expandHome(value)
	if abs, err := filepath.Abs(value); err == nil {
		value = abs
	}
	value = filepath.Clean(value)
	if runtime.GOOS == "windows" {
		value = strings.ToLower(value)
	}
	return value
}

func expandHome(value string) string {
	if !strings.HasPrefix(value, "~") {
		return value
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return value
	}
	if value == "~" {
		return home
	}
	if strings.HasPrefix(value, "~/") || strings.HasPrefix(value, `~\`) {
		return filepath.Join(home, value[2:])
	}
	return value
}

func pathMapVariants(value string) []string {
	rawMap := strings.TrimSpace(os.Getenv("JAVSP_FNOS_PATH_MAP"))
	if rawMap == "" {
		return nil
	}
	pairs := make([]mappingPair, 0)
	for _, chunk := range strings.Split(rawMap, ",") {
		chunk = strings.TrimSpace(chunk)
		eq := strings.Index(chunk, "=")
		if chunk == "" || eq <= 0 {
			continue
		}
		container := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(chunk[:eq]), "\\", "/"), "/")
		host := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(chunk[eq+1:]), "\\", "/"), "/")
		if container != "" && host != "" {
			pairs = append(pairs, mappingPair{container: container, host: host})
		}
	}
	if len(pairs) == 0 {
		return nil
	}
	normalized := strings.ReplaceAll(strings.TrimSpace(value), "\\", "/")
	variants := make([]string, 0, 2)
	// Longest container prefix wins for container -> host.
	byContainer := append([]mappingPair(nil), pairs...)
	sort.SliceStable(byContainer, func(i, j int) bool { return len(byContainer[i].container) > len(byContainer[j].container) })
	for _, pair := range byContainer {
		if normalized == pair.container || strings.HasPrefix(normalized, pair.container+"/") {
			variants = append(variants, pair.host+normalized[len(pair.container):])
			break
		}
	}
	// Longest host prefix wins for host -> container.
	byHost := append([]mappingPair(nil), pairs...)
	sort.SliceStable(byHost, func(i, j int) bool { return len(byHost[i].host) > len(byHost[j].host) })
	for _, pair := range byHost {
		if normalized == pair.host || strings.HasPrefix(normalized, pair.host+"/") {
			variants = append(variants, pair.container+normalized[len(pair.host):])
			break
		}
	}
	return dedupeStrings(variants)
}

func dedupeStrings(values []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}
