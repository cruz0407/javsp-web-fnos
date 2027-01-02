package httpsrv

import (
	"path/filepath"
	"strings"
	"time"

	"javsp-go/internal/mediatime"
)

// mediaTimeTTL bounds how long resolved media creation times keep the overview
// added_at order before a refresh re-stat the known film paths. The response
// cache key includes entry.mediaVersion, so an order change does not reuse an
// older serialized page.
const mediaTimeTTL = mediatime.CacheTTL

func (l *LibraryService) mediaResolver() *mediatime.Resolver {
	l.mediaMu.Lock()
	defer l.mediaMu.Unlock()
	if l.mediaTimes == nil {
		dataDir := ""
		if l.srv != nil {
			dataDir = l.srv.Deps.DataDir
		}
		l.mediaTimes = mediatime.NewResolver(dataDir)
	}
	return l.mediaTimes
}

// entryMediaTimes resolves each film's local media creation time (Unix seconds
// in tsValue, matching timestampValue) and caches it on the collection entry
// for mediaTimeTTL. Repaired films use the repair record's original creation
// time; missing files stay ok=false so ordered() can fall back to
// summary.added_at and then the legacy first-record time.
func (l *LibraryService) entryMediaTimes(entry *collectionEntry) ([]tsValue, int) {
	now := time.Now()
	entry.lock.Lock()
	if entry.mediaSet && now.Before(entry.mediaExpiry) {
		times, version := entry.media, entry.mediaVersion
		entry.lock.Unlock()
		return times, version
	}
	entry.lock.Unlock()

	items := entry.items
	queries := make([]mediatime.Query, len(items))
	for i, item := range items {
		var paths []string
		if i < len(entry.paths) {
			paths = entry.paths[i]
		}
		queries[i] = libraryMediaQuery(item, paths, libraryFirstSeenNS(entry, i, item))
	}
	resolved := l.mediaResolver().ResolveQueries(nil, queries)
	times := make([]tsValue, len(items))
	for i, value := range resolved {
		if value.OK {
			times[i] = tsValue{value: float64(value.NS) / 1e9, ok: true}
		}
	}

	entry.lock.Lock()
	if entry.mediaSet && now.Before(entry.mediaExpiry) {
		// Another request refreshed while this one was probing.
		times, version := entry.media, entry.mediaVersion
		entry.lock.Unlock()
		return times, version
	}
	if !tsValueSlicesEqual(entry.media, times) {
		entry.mediaVersion++
	}
	entry.media = times
	entry.mediaSet = true
	entry.mediaExpiry = now.Add(mediaTimeTTL)
	version := entry.mediaVersion
	entry.lock.Unlock()
	return times, version
}

func libraryMediaQuery(item *OrderedMap, paths []string, firstSeenNS int64) mediatime.Query {
	ids := make([]string, 0, 4)
	addID := func(value string) {
		value = strings.TrimSpace(value)
		if value != "" {
			ids = append(ids, value)
		}
	}
	if item != nil {
		addID(toStringValue(mustGet(item, "id")))
		for _, raw := range item.List("task_ids") {
			addID(toStringValue(raw))
		}
	}
	return mediatime.Query{IDs: ids, Paths: libraryMediaCandidates(item, paths), FirstSeenNS: firstSeenNS}
}

// libraryFirstSeenNS returns the earliest library first-record time for one
// film (summary created_at/finished_at/added_at plus the merged record time).
// The media resolver only uses it to cap a birth time that was refreshed after
// first entry (a repaired inode); a new batch's earlier btime always wins.
func libraryFirstSeenNS(entry *collectionEntry, index int, item *OrderedMap) int64 {
	best := int64(0)
	add := func(seconds float64, ok bool) {
		if !ok || seconds <= 0 {
			return
		}
		ns := int64(seconds * 1e9)
		if best == 0 || ns < best {
			best = ns
		}
	}
	if entry != nil {
		if index < len(entry.added) {
			value := entry.added[index]
			add(value.value, value.ok)
		}
		if index < len(entry.first) {
			value := entry.first[index]
			add(value.value, value.ok)
		}
	}
	if item != nil {
		for _, name := range []string{"created_at", "finished_at", "added_at"} {
			if value, ok := item.Get(name); ok {
				if ts, okTS := timestampValue(value); okTS {
					add(ts, true)
				}
			}
		}
	}
	return best
}

func libraryMediaCandidates(item *OrderedMap, paths []string) []string {
	out := make([]string, 0, 4)
	seen := map[string]bool{}
	add := func(value string) {
		value = strings.TrimSpace(value)
		if value == "" || !videoPath(value) {
			return
		}
		key := osNormCase(value)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, value)
	}
	for _, value := range paths {
		add(value)
	}
	if item != nil {
		if value, ok := item.Get("input_directory"); ok {
			add(toStringValue(value))
		}
		saveDir := ""
		if progress := item.Map("progress"); progress != nil {
			if output := progress.Map("output"); output != nil {
				saveDir = strings.TrimSpace(toStringValue(mustGet(output, "save_dir")))
			}
		}
		fileName := strings.TrimSpace(toStringValue(mustGet(item, "file_name")))
		if saveDir != "" && fileName != "" {
			add(filepath.Join(saveDir, fileName))
		}
	}
	return out
}

func tsValueSlicesEqual(left, right []tsValue) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i].ok != right[i].ok || left[i].value != right[i].value {
			return false
		}
	}
	return true
}
