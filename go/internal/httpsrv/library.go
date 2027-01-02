package httpsrv

import (
	"fmt"
	"math"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"javsp-go/internal/mediatime"
)

// Library mirrors media.overview_libraries() entries.
type Library struct {
	Key    string
	Name   string
	Server string
	Roots  []string
}

// PathMapping mirrors one data/path-mappings.json entry.
type PathMapping struct {
	SourcePath string
	TargetPath string
}

// LibrarySources is the data dependency for the overview pipeline. The
// coordinator wires A2's catalog/revision/metrics and A4's media catalog.
type LibrarySources interface {
	Catalog() ([]*OrderedMap, error)
	DeleteCatalogEntries(ids []string) int
	CatalogRevision() string
	CatalogMetrics() *OrderedMap
	MediaCatalog() ([]*OrderedMap, []string)
	MediaRevision() string
	ListPathMappings() []PathMapping
	Libraries() []Library
	Stat(path string) error
}

// ownedCatalogSources marks sources whose Catalog() returns freshly owned rows
// (no caller-visible record is mutated by the collection build), letting the
// pipeline skip a redundant top-level Clone of every film.
type ownedCatalogSources interface {
	OwnedCatalog() bool
}

// emptyLibrarySources keeps the standalone server usable without a database.
type emptyLibrarySources struct{}

func (emptyLibrarySources) Catalog() ([]*OrderedMap, error)       { return nil, nil }
func (emptyLibrarySources) DeleteCatalogEntries(ids []string) int { return 0 }
func (emptyLibrarySources) CatalogRevision() string               { return "0" }
func (emptyLibrarySources) CatalogMetrics() *OrderedMap           { return NewOrderedMap() }
func (emptyLibrarySources) MediaCatalog() ([]*OrderedMap, []string) {
	return nil, nil
}
func (emptyLibrarySources) MediaRevision() string           { return "0" }
func (emptyLibrarySources) ListPathMappings() []PathMapping { return nil }
func (emptyLibrarySources) Libraries() []Library            { return nil }
func (emptyLibrarySources) Stat(string) error               { return os.ErrNotExist }

// videoExtensions matches scrape_status.VIDEO_EXTENSIONS.
var videoExtensions = map[string]bool{
	".3gp": true, ".avi": true, ".f4v": true, ".flv": true, ".iso": true, ".m2ts": true,
	".m4v": true, ".mkv": true, ".mov": true, ".mp4": true, ".mpeg": true, ".rm": true,
	".rmvb": true, ".ts": true, ".vob": true, ".webm": true, ".wmv": true, ".strm": true,
	".mpg": true,
}

var auxiliaryTaskTypes = map[string]bool{"copy": true, "preview": true, "artwork_repair": true, "actor_backfill": true}

// pythonCasefoldReplacer holds the full-fold mappings once: building a
// strings.Replacer compiles a trie, and pythonCasefold runs per path on every
// collection build (millions of times at 10k films); rebuilding it each call
// allocated hundreds of MiB and dominated the cold overview request.
var pythonCasefoldReplacer = strings.NewReplacer(
	"ß", "ss", "ẞ", "ss", "ς", "σ", "µ", "μ", "ſ", "s",
	"ﬀ", "ff", "ﬁ", "fi", "ﬂ", "fl", "ﬃ", "ffi", "ﬄ", "ffl", "ﬅ", "st", "ﬆ", "st",
)

// pythonCasefold approximates CPython str.casefold. strings.ToLower covers
// ASCII and most scripts; the extra mappings handle the common full-fold cases.
func pythonCasefold(value string) string {
	lowered := strings.ToLower(value)
	// Fast path: pure ASCII (and most lowercased text) has no full-fold rune.
	for i := 0; i < len(lowered); i++ {
		if lowered[i] >= 0x80 {
			return pythonCasefoldReplacer.Replace(lowered)
		}
	}
	return lowered
}

// pythonFloatStr mirrors Python str(float) (repr) for the magnitudes used in
// payloads and ETag cache keys.
func pythonFloatStr(f float64) string {
	if math.IsNaN(f) {
		return "nan"
	}
	if math.IsInf(f, 1) {
		return "inf"
	}
	if math.IsInf(f, -1) {
		return "-inf"
	}
	if f == 0 {
		if math.Signbit(f) {
			return "-0.0"
		}
		return "0.0"
	}
	abs := math.Abs(f)
	if abs >= 1e16 || abs < 1e-4 {
		s := strconv.FormatFloat(f, 'e', -1, 64)
		// Go writes e+20/e-05 with at least two exponent digits, same as Python.
		return s
	}
	s := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}

func pyReprString(s string) string {
	quote := byte('\'')
	if strings.Contains(s, "'") && !strings.Contains(s, "\"") {
		quote = '"'
	}
	var b strings.Builder
	b.WriteByte(quote)
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case rune(quote):
			b.WriteByte('\\')
			b.WriteRune(r)
		default:
			if r < 0x20 {
				fmt.Fprintf(&b, `\x%02x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte(quote)
	return b.String()
}

// pyRepr renders Python repr() for JSON-shaped values (used by str(dict) in
// library._search_index).
func pyRepr(v any) string {
	switch t := v.(type) {
	case nil:
		return "None"
	case bool:
		if t {
			return "True"
		}
		return "False"
	case string:
		return pyReprString(t)
	case jsonNumber:
		return string(t)
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	case float64:
		return pythonFloatStr(t)
	case []any:
		parts := make([]string, len(t))
		for i, item := range t {
			parts[i] = pyRepr(item)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case []string:
		parts := make([]string, len(t))
		for i, item := range t {
			parts[i] = pyReprString(item)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case *OrderedMap:
		if t == nil {
			return "None"
		}
		parts := make([]string, 0, t.Len())
		for _, key := range t.Keys() {
			value, _ := t.Get(key)
			parts = append(parts, pyReprString(key)+": "+pyRepr(value))
		}
		return "{" + strings.Join(parts, ", ") + "}"
	default:
		return fmt.Sprint(v)
	}
}

// pyStr mirrors Python str(value) for payload values.
func pyStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return pyRepr(v)
}

func videoPath(value string) bool {
	ext := strings.ToLower(path.Ext(strings.ReplaceAll(value, "\\", "/")))
	return videoExtensions[ext]
}

// normalizePath mirrors task_store.normalize_path.
func normalizePath(value any) string {
	text := toStringValue(value)
	text = strings.ReplaceAll(text, "\\", "/")
	text = strings.TrimRight(text, "/")
	return pythonCasefold(text)
}

func toStringValue(value any) string {
	if value == nil {
		return ""
	}
	switch t := value.(type) {
	case string:
		return t
	default:
		return pyStr(value)
	}
}

func osNormCase(value string) string {
	cleaned := filepath.Clean(value)
	if runtime.GOOS == "windows" {
		return strings.ToLower(cleaned)
	}
	return cleaned
}

func lastSegment(value string) string {
	value = strings.TrimRight(strings.ReplaceAll(value, "\\", "/"), "/")
	if idx := strings.LastIndex(value, "/"); idx >= 0 {
		return value[idx+1:]
	}
	return value
}

// seriesPrefix mirrors series_prefix.series_prefix.
func seriesPrefix(identifier any) string {
	text := strings.TrimSpace(toStringValue(identifier))
	end := 0
	for end < len(text) {
		c := text[end]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') {
			end++
			continue
		}
		break
	}
	if end == 0 {
		return ""
	}
	return strings.ToUpper(text[:end])
}

// studioPrefix mirrors library.studio_prefix.
func studioPrefix(identifier any) string {
	text := toStringValue(identifier)
	for i := 0; i < len(text); i++ {
		c := text[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') {
			j := i
			for j < len(text) && ((text[j] >= 'A' && text[j] <= 'Z') || (text[j] >= 'a' && text[j] <= 'z')) {
				j++
			}
			return strings.ToUpper(text[i:j])
		}
	}
	return ""
}

func timestampValue(value any) (float64, bool) {
	return parsePythonTimestamp(value)
}

// libraryField / timestamps helpers over OrderedMap.

func recordTime(item *OrderedMap) (float64, bool) {
	for _, name := range []string{"finished_at", "updated_at", "created_at"} {
		if v, ok := item.Get(name); ok {
			if ts, ok := timestampValue(v); ok {
				return ts, true
			}
		}
	}
	return 0, false
}

func stringListAny(value any) []string {
	list, ok := value.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		out = append(out, toStringValue(item))
	}
	return out
}

func stringList(value any) []string {
	switch t := value.(type) {
	case []any:
		out := make([]string, 0, len(t))
		for _, item := range t {
			out = append(out, toStringValue(item))
		}
		return out
	case []string:
		return append([]string(nil), t...)
	default:
		return nil
	}
}

func dedupeStrings(values []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(values))
	for _, v := range values {
		if seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

func anyListEqual(a, b any) bool {
	return string(DumpJSON(a)) == string(DumpJSON(b))
}

// mediaLocalRoots mirrors media._local_roots.
func mediaLocalRoots(root string, mappings []PathMapping) []string {
	normalize := func(v string) string { return strings.TrimRight(strings.ReplaceAll(v, "\\", "/"), "/") }
	root = normalize(root)
	roots := []string{}
	if root != "" {
		roots = append(roots, root)
	}
	for _, mapping := range mappings {
		remote := normalize(mapping.SourcePath)
		local := normalize(mapping.TargetPath)
		if remote == "" || local == "" {
			continue
		}
		if pythonCasefold(root) == pythonCasefold(remote) || strings.HasPrefix(pythonCasefold(root), pythonCasefold(remote)+"/") {
			if len(root) >= len(remote) {
				roots = append(roots, local+root[len(remote):])
			}
		}
	}
	return dedupeStrings(roots)
}

// fileKeys mirrors library._file_keys (without the identity memo cache).
func fileKeys(item *OrderedMap, mappings []PathMapping) map[string]bool {
	keys := map[string]bool{}
	values := item.List("_video_paths")
	if values == nil {
		if item.String("task_type") == "media" {
			values = []any{toStringValue(mustGet(item, "input_directory"))}
		}
	}
	source := make([]any, 0, len(values))
	source = append(source, values...)
	source = append(source, item.List("_original_paths")...)
	isMedia := item.String("task_type") == "media"
	for _, raw := range source {
		value := strings.TrimSpace(toStringValue(raw))
		if value == "" {
			continue
		}
		candidates := []string{value}
		if isMedia {
			candidates = mediaLocalRoots(value, mappings)
		}
		for _, candidate := range candidates {
			normalized := normalizePath(candidate)
			if normalized != "" && videoPath(normalized) {
				keys[normalized] = true
			}
		}
	}
	return keys
}

func sourceKeys(item *OrderedMap) map[string]bool {
	keys := map[string]bool{}
	for _, raw := range item.List("_original_paths") {
		value := strings.TrimSpace(toStringValue(raw))
		if value == "" {
			continue
		}
		normalized := normalizePath(value)
		if normalized != "" && videoPath(normalized) {
			keys[normalized] = true
		}
	}
	return keys
}

func setIntersects(a, b map[string]bool) bool {
	for k := range a {
		if b[k] {
			return true
		}
	}
	return false
}

func fileNames(keys map[string]bool) map[string]bool {
	names := map[string]bool{}
	for key := range keys {
		names[lastSegment(key)] = true
	}
	return names
}

// filmMergeable mirrors library._film_mergeable.
func filmMergeable(first, second *OrderedMap, mappings []PathMapping, sameFolder bool) bool {
	return filmMergeableWith(first, second, fileKeys(first, mappings), fileKeys(second, mappings), sameFolder)
}

// filmMergeableWith is filmMergeable with precomputed file key sets: the
// collection build derives those once per film instead of rebuilding maps and
// re-normalising paths for every union-find probe.
func filmMergeableWith(first, second *OrderedMap, firstFiles, secondFiles map[string]bool, sameFolder bool) bool {
	if len(firstFiles) == 0 || len(secondFiles) == 0 || setIntersects(firstFiles, secondFiles) {
		return true
	}
	if sameFolder {
		return false
	}
	firstSources := sourceKeys(first)
	secondSources := sourceKeys(second)
	if len(firstSources) > 0 && len(secondSources) > 0 {
		return setIntersects(firstSources, secondSources)
	}
	return setIntersects(fileNames(firstFiles), fileNames(secondFiles))
}

func folderOf(item *OrderedMap) string {
	if progress := item.Map("progress"); progress != nil {
		if output := progress.Map("output"); output != nil {
			return normalizePath(mustGet(output, "save_dir"))
		}
	}
	return ""
}

func identifierOf(item *OrderedMap) string {
	value := ""
	if progress := item.Map("progress"); progress != nil {
		if metadata := progress.Map("metadata"); metadata != nil {
			value = strings.TrimSpace(toStringValue(mustGet(metadata, "dvdid")))
		}
	}
	value = strings.ToUpper(value)
	// re.fullmatch(r"FC2[-_ ]*(?:PPV[-_ ]*)?(\d+)", value)
	rest := strings.TrimPrefix(value, "FC2")
	if rest != value {
		trimmed := strings.TrimLeft(rest, "-_ ")
		trimmedPPV := strings.TrimPrefix(trimmed, "PPV")
		if trimmedPPV != trimmed {
			trimmed = strings.TrimLeft(trimmedPPV, "-_ ")
		}
		if trimmed != "" && allDigits(trimmed) {
			return "FC2-" + trimmed
		}
	}
	return value
}

func mountRelative(folder string) string {
	if !strings.HasPrefix(folder, "/") || strings.HasPrefix(folder, "//") {
		return ""
	}
	parts := strings.Split(strings.Trim(folder, "/"), "/")
	if len(parts) >= 4 {
		for _, part := range parts {
			if part == "" {
				return ""
			}
		}
		return strings.Join(parts[1:], "/")
	}
	return ""
}

// mergeKeys mirrors library._merge_keys.
func mergeKeys(item, movie *OrderedMap) {
	copied := make([]any, 0, item.Len())
	for _, existing := range item.List("library_keys") {
		copied = append(copied, existing)
	}
	for _, raw := range movie.List("library_keys") {
		copied = append(copied, raw)
	}
	merged := []any{}
	seen := map[string]bool{}
	for _, raw := range copied {
		text := toStringValue(raw)
		if seen[text] {
			continue
		}
		seen[text] = true
		merged = append(merged, raw)
	}
	item.Set("library_keys", merged)
	references := []any{}
	if ref, ok := movie.Get("media_reference"); ok && Truthy(ref) {
		references = append(references, ref)
	} else if refs := movie.List("media_references"); refs != nil {
		references = append(references, refs...)
	}
	if refs := movie.List("media_references"); refs != nil {
		// Python builds [movie.media_reference, *movie.media_references]; the
		// media_reference value is included even when media_references exists.
		references = nil
		if ref, ok := movie.Get("media_reference"); ok {
			references = append(references, ref)
		}
		references = append(references, refs...)
	}
	for _, reference := range references {
		if !Truthy(reference) {
			continue
		}
		if !item.Has("media_reference") {
			item.Set("media_reference", reference)
		}
		var refs []any
		if existing, ok := item.Get("media_references"); ok {
			if list, ok := existing.([]any); ok {
				refs = list
			}
		}
		if refs == nil {
			refs = []any{mustGet(item, "media_reference")}
		}
		found := false
		for _, existing := range refs {
			if anyListEqual(existing, reference) {
				found = true
				break
			}
		}
		if !found {
			refs = append(refs, reference)
		}
		item.Set("media_references", refs)
	}
}

// mergeTimes mirrors library._merge_times.
func mergeTimes(target, item *OrderedMap) {
	var added []string
	if v, ok := target.Get("added_at"); ok && Truthy(v) {
		added = append(added, toStringValue(v))
	}
	if v, ok := item.Get("added_at"); ok && Truthy(v) {
		added = append(added, toStringValue(v))
	}
	if len(added) > 0 {
		best := added[0]
		bestKey := math.Inf(1)
		if ts, ok := timestampValue(best); ok {
			bestKey = ts
		}
		for _, value := range added[1:] {
			key := math.Inf(1)
			if ts, ok := timestampValue(value); ok {
				key = ts
			}
			if key < bestKey {
				best, bestKey = value, key
			}
		}
		target.Set("added_at", best)
	}
	var firsts []float64
	if v, ok := target.Get("_first_at"); ok && v != nil {
		if f, ok := toFloat(v); ok {
			firsts = append(firsts, f)
		}
	}
	if ts, ok := recordTime(item); ok {
		firsts = append(firsts, ts)
	}
	if len(firsts) > 0 {
		minValue := firsts[0]
		for _, value := range firsts[1:] {
			if value < minValue {
				minValue = value
			}
		}
		target.Set("_first_at", minValue)
	}
	var updated []string
	if v, ok := target.Get("updated_at"); ok && Truthy(v) {
		updated = append(updated, toStringValue(v))
	}
	if v, ok := item.Get("updated_at"); ok && Truthy(v) {
		updated = append(updated, toStringValue(v))
	}
	if len(updated) > 0 {
		best := updated[0]
		bestKey := math.Inf(-1)
		if ts, ok := timestampValue(best); ok {
			bestKey = ts
		}
		for _, value := range updated[1:] {
			key := math.Inf(-1)
			if ts, ok := timestampValue(value); ok {
				key = ts
			}
			if key > bestKey {
				best, bestKey = value, key
			}
		}
		target.Set("updated_at", best)
	}
}

// mergeFilm mirrors library._merge_film.
func mergeFilm(target, item *OrderedMap) {
	mergeKeys(target, item)
	mergeTimes(target, item)
	taskIDs := []any{}
	for _, raw := range target.List("task_ids") {
		taskIDs = append(taskIDs, raw)
	}
	for _, raw := range item.List("task_ids") {
		taskIDs = append(taskIDs, raw)
	}
	if id, ok := item.Get("id"); ok {
		taskIDs = append(taskIDs, id)
	}
	target.Set("task_ids", dedupeAny(taskIDs))
	paths := append(
		append([]any{}, target.List("_video_paths")...),
		item.List("_video_paths")...,
	)
	paths = dedupeAny(paths)
	if len(paths) > 0 {
		target.Set("_video_paths", paths)
		target.Delete("_file_keys")
	}
	originals := dedupeAny(append(
		append([]any{}, target.List("_original_paths")...),
		item.List("_original_paths")...,
	))
	if len(originals) > 0 {
		target.Set("_original_paths", originals)
	}
	targetCover := intFromAny(mustGet(target, "cover_count"))
	itemCover := intFromAny(mustGet(item, "cover_count"))
	if itemCover > targetCover {
		target.Set("cover_count", itemCover)
	} else {
		target.Set("cover_count", targetCover)
	}
}

func dedupeAny(values []any) []any {
	out := make([]any, 0, len(values))
	seen := map[string]bool{}
	for _, value := range values {
		key := string(DumpJSON(value))
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, value)
	}
	return out
}

func intFromAny(v any) int {
	switch t := v.(type) {
	case int:
		return t
	case int64:
		return int(t)
	case float64:
		return int(t)
	case jsonNumber:
		f, _ := strconv.ParseFloat(string(t), 64)
		return int(f)
	case bool:
		if t {
			return 1
		}
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(t))
		return n
	}
	return 0
}

// mediaRecord mirrors library._media_record.
func mediaRecord(item *OrderedMap, mappings []PathMapping) bool {
	return mediaRecordWith(item, len(fileKeys(item, mappings)) > 0, folderOf(item), identifierOf(item))
}

func mediaRecordWith(item *OrderedMap, hasFiles bool, folder, identifier string) bool {
	if ref, ok := item.Get("media_reference"); ok && Truthy(ref) {
		return true
	}
	if hasFiles {
		return true
	}
	if auxiliaryTaskTypes[item.String("task_type")] {
		return false
	}
	return folder != "" || identifier != ""
}

type unionFind struct{ parent []int }

func newUnionFind(n int) *unionFind {
	parent := make([]int, n)
	for i := range parent {
		parent[i] = i
	}
	return &unionFind{parent: parent}
}

func (u *unionFind) find(i int) int {
	for u.parent[i] != i {
		u.parent[i] = u.parent[u.parent[i]]
		i = u.parent[i]
	}
	return i
}

func (u *unionFind) union(a, b int) {
	ra, rb := u.find(a), u.find(b)
	if ra != rb {
		u.parent[rb] = ra
	}
}

// localCollection mirrors library._local_collection.
func localCollection(local []*OrderedMap, mappings []PathMapping) ([]*OrderedMap, map[string]map[string]bool) {
	type localSortKey struct {
		aux       bool
		indexed   bool
		succeeded bool
		created   string
		id        string
	}
	type localEntry struct {
		item *OrderedMap
		key  localSortKey
	}
	entries := make([]localEntry, len(local))
	for i, item := range local {
		entries[i] = localEntry{
			item: item,
			key: localSortKey{
				aux:       !auxiliaryTaskTypes[item.String("task_type")],
				indexed:   !strings.HasPrefix(toStringValue(mustGet(item, "id")), "indexed-"),
				succeeded: item.String("status") == "succeeded",
				created:   toStringValue(mustGet(item, "created_at")),
				id:        toStringValue(mustGet(item, "id")),
			},
		}
	}
	// Python sorted(..., reverse=True) with a stable sort: later tuple sorts
	// first; ties keep catalog order.
	sort.SliceStable(entries, func(i, j int) bool {
		ka, kb := entries[i].key, entries[j].key
		if ka.aux != kb.aux {
			return ka.aux
		}
		if ka.indexed != kb.indexed {
			return ka.indexed
		}
		if ka.succeeded != kb.succeeded {
			return ka.succeeded
		}
		if ka.created != kb.created {
			return ka.created > kb.created
		}
		return ka.id > kb.id
	})
	n := len(entries)
	ordered := make([]*OrderedMap, n)
	for i := range entries {
		ordered[i] = entries[i].item
	}
	// Per-film derived values are computed once; the union-find scan, bucket
	// joins and media-record filter all reuse them instead of re-normalising
	// every video path three or four times per film.
	filesCache := make([]map[string]bool, n)
	folderCache := make([]string, n)
	identCache := make([]string, n)
	for i, item := range ordered {
		filesCache[i] = fileKeys(item, mappings)
		folderCache[i] = folderOf(item)
		identCache[i] = identifierOf(item)
	}
	uf := newUnionFind(n)
	files := map[string]int{}
	folders := map[string][]int{}
	folderOrder := []string{}
	histories := map[string][]int{}
	historyOrder := []string{}
	for index := 0; index < n; index++ {
		for key := range filesCache[index] {
			if existing, ok := files[key]; ok {
				uf.union(index, existing)
			} else {
				files[key] = index
			}
		}
		folder, identifier := folderCache[index], identCache[index]
		if folder != "" && identifier != "" {
			fk := folder + "\x00" + identifier
			if _, ok := folders[fk]; !ok {
				folderOrder = append(folderOrder, fk)
			}
			folders[fk] = append(folders[fk], index)
			source := normalizePath(mustGet(ordered[index], "input_directory"))
			if source != "" {
				preset := ordered[index].String("preset_id")
				if preset == "" {
					preset = ordered[index].String("preset_name")
				}
				parentFolder := folder
				if idx := strings.LastIndex(folder, "/"); idx >= 0 {
					parentFolder = folder[:idx]
				}
				hk := source + "\x00" + preset + "\x00" + identifier + "\x00" + parentFolder
				if _, ok := histories[hk]; !ok {
					historyOrder = append(historyOrder, hk)
				}
				histories[hk] = append(histories[hk], index)
			}
		}
	}
	join := func(bucket []int, sameFolder bool) {
		anchor := -1
		pathless := []int{}
		for _, index := range bucket {
			if len(filesCache[index]) > 0 {
				if anchor < 0 {
					anchor = index
				} else if filmMergeableWith(ordered[anchor], ordered[index], filesCache[anchor], filesCache[index], sameFolder) {
					uf.union(anchor, index)
				}
			} else {
				pathless = append(pathless, index)
			}
		}
		base := anchor
		if base < 0 && len(bucket) > 0 {
			base = bucket[0]
		}
		for _, index := range pathless {
			if base >= 0 {
				uf.union(base, index)
			}
		}
	}
	for _, key := range folderOrder {
		join(folders[key], true)
	}
	for _, key := range historyOrder {
		join(histories[key], false)
	}
	groupOrder := []int{}
	groups := map[int][]int{}
	for index := 0; index < n; index++ {
		root := uf.find(index)
		if _, ok := groups[root]; !ok {
			groupOrder = append(groupOrder, root)
		}
		groups[root] = append(groups[root], index)
	}
	items := []*OrderedMap{}
	aliases := map[string]map[string]bool{}
	for _, root := range groupOrder {
		members := groups[root]
		representative := ordered[members[0]]
		// The canonical artwork version comes from the owning film record
		// (the representative, non-auxiliary row), never from the newest
		// merged sibling task's updated_at: an auxiliary copy/preview task
		// merged into the same film must not make the overview snapshot
		// disagree with the film detail (and linked task detail).
		artworkVersion, hasArtworkVersion := representative.Get("_artwork_version")
		mergeTimes(representative, representative)
		for _, memberIndex := range members[1:] {
			mergeFilm(representative, ordered[memberIndex])
		}
		if hasArtworkVersion {
			representative.Set("artwork_version", toStringValue(artworkVersion))
		}
		taskIDs := append([]any{}, representative.List("task_ids")...)
		for _, memberIndex := range members {
			taskIDs = append(taskIDs, mustGet(ordered[memberIndex], "id"))
		}
		representative.Set("task_ids", dedupeAny(taskIDs))
		hasFiles := false
		for _, memberIndex := range members {
			if len(filesCache[memberIndex]) > 0 {
				hasFiles = true
				break
			}
		}
		if mediaRecordWith(representative, hasFiles, folderCache[members[0]], identCache[members[0]]) {
			items = append(items, representative)
			foldersSet := map[string]bool{}
			for _, memberIndex := range members {
				if folder := folderCache[memberIndex]; folder != "" {
					foldersSet[folder] = true
				}
			}
			aliases[representative.String("id")] = foldersSet
		}
	}
	return items, aliases
}

func refFields(ref any) (serverID, itemID string, ok bool) {
	obj, isMap := ref.(*OrderedMap)
	if !isMap || obj == nil {
		return "", "", false
	}
	serverID = toStringValue(mustGet(obj, "server_id"))
	itemID = toStringValue(mustGet(obj, "item_id"))
	return serverID, itemID, true
}

// mergeRemote mirrors library._merge_remote.
func mergeRemote(items []*OrderedMap, aliases map[string]map[string]bool, remote []*OrderedMap, mappings []PathMapping) []*OrderedMap {
	byID := map[string]*OrderedMap{}
	for _, item := range items {
		byID[item.String("id")] = item
	}
	paths := map[string]map[string]bool{}
	relative := map[string]map[string]bool{}
	files := map[string]map[string]bool{}
	seenRemote := map[string]*OrderedMap{}
	seenFiles := map[string]*OrderedMap{}
	occupied := map[string]string{}
	addSet := func(target map[string]map[string]bool, key, id string) {
		if target[key] == nil {
			target[key] = map[string]bool{}
		}
		target[key][id] = true
	}
	for _, item := range items {
		id := item.String("id")
		for folder := range aliases[id] {
			addSet(paths, folder, id)
			suffix := mountRelative(folder)
			if suffix != "" && identifierOf(item) != "" {
				addSet(relative, identifierOf(item)+"\x00"+suffix, id)
			}
		}
		for key := range fileKeys(item, mappings) {
			addSet(files, key, id)
		}
	}
	for _, raw := range remote {
		movie := raw.Clone()
		ref := mustGet(movie, "media_reference")
		serverID, itemID, _ := refFields(ref)
		remoteKey := serverID + "\x00" + itemID
		allRemote := serverID != "" && itemID != ""
		if allRemote {
			if existing, ok := seenRemote[remoteKey]; ok {
				mergeKeys(existing, movie)
				continue
			}
		}
		movieFiles := fileKeys(movie, mappings)
		var target *OrderedMap
		sameFile := false
		fileKeysSorted := make([]string, 0, len(movieFiles))
		for key := range movieFiles {
			fileKeysSorted = append(fileKeysSorted, key)
		}
		sort.Strings(fileKeysSorted)
		for _, key := range fileKeysSorted {
			if candidate, ok := seenFiles[key]; ok {
				target = candidate
				break
			}
		}
		if target != nil {
			sameFile = true
		}
		if target == nil {
			fileMatches := map[string]bool{}
			for key := range movieFiles {
				for id := range files[key] {
					fileMatches[id] = true
				}
			}
			if len(fileMatches) == 1 {
				for id := range fileMatches {
					target = byID[id]
				}
				sameFile = true
			}
		}
		folder := folderOf(movie)
		if target == nil {
			matches := map[string]bool{}
			for _, candidate := range mediaLocalRoots(folder, mappings) {
				for id := range paths[normalizePath(candidate)] {
					matches[id] = true
				}
			}
			if len(matches) == 0 && identifierOf(movie) != "" {
				for id := range relative[identifierOf(movie)+"\x00"+mountRelative(folder)] {
					matches[id] = true
				}
			}
			if len(matches) == 1 {
				for id := range matches {
					target = byID[id]
				}
			}
		}
		slot := ""
		if target != nil {
			currentServer := ""
			if current, ok := target.Get("media_reference"); ok {
				currentServer, _, _ = refFields(current)
			}
			slot = target.String("id") + "\x00" + serverID + "\x00" + folder
			_, currentHasRef := target.Get("media_reference")
			occupiedMismatch := false
			if existing, ok := occupied[slot]; ok && existing != itemID {
				occupiedMismatch = true
			}
			if (!sameFile && currentHasRef && currentServer != serverID) ||
				(!sameFile && occupiedMismatch) ||
				(identifierOf(target) != "" && identifierOf(movie) != "" && identifierOf(target) != identifierOf(movie)) ||
				!filmMergeable(target, movie, mappings, false) {
				target = nil
			}
		}
		if target == nil {
			target = movie
			items = append(items, target)
		} else {
			occupied[slot] = itemID
		}
		mergeKeys(target, movie)
		mergeTimes(target, movie)
		for key := range movieFiles {
			seenFiles[key] = target
		}
		if allRemote {
			seenRemote[remoteKey] = target
		}
	}
	return items
}

// judgedPaths mirrors library._judged_paths.
func judgedPaths(values []string, roots []string) []string {
	if len(values) == 0 {
		return nil
	}
	judged := make([]string, 0, len(values))
	sep := string(os.PathSeparator)
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		normalized := osNormCase(value)
		if !videoPath(normalized) {
			return nil
		}
		under := false
		for _, root := range roots {
			if normalized == root || strings.HasPrefix(normalized, root+sep) {
				under = true
				break
			}
		}
		if !under {
			return nil
		}
		judged = append(judged, normalized)
	}
	if len(judged) == 0 {
		return nil
	}
	return judged
}

func preparePaths(paths [][]string) [][]string {
	prepared := make([][]string, len(paths))
	sep := string(os.PathSeparator)
	_ = sep
	for i, values := range paths {
		cleaned := make([]string, 0, len(values))
		for _, value := range values {
			trimmed := strings.TrimSpace(value)
			if trimmed != "" {
				cleaned = append(cleaned, osNormCase(trimmed))
			}
		}
		if len(cleaned) == 0 {
			prepared[i] = nil
			continue
		}
		ok := true
		for _, value := range cleaned {
			if !videoPath(value) {
				ok = false
				break
			}
		}
		if ok {
			prepared[i] = cleaned
		} else {
			prepared[i] = nil
		}
	}
	return prepared
}

func pathUnderRoots(value string, roots []string, separators []string) bool {
	for i, root := range roots {
		if value == root || strings.HasPrefix(value, separators[i]) {
			return true
		}
	}
	return false
}

// rootOfPath returns the configured media root that holds an already
// normalised path, or "" when no root matches.
func rootOfPath(value string, roots []string) string {
	sep := string(os.PathSeparator)
	for _, root := range roots {
		if value == root || strings.HasPrefix(value, root+sep) {
			return root
		}
	}
	return ""
}

// Availability flags for one judged film of a collection build.
const (
	availabilityUnconditional uint8 = iota
	availabilityPresent
	availabilityGone
)

// Availability result TTL (259 M-4). Every overview page, overview-groups and
// the read-only limit=1 probe used to run a full availability pass (a stat
// per film directory or per film) on every request. The verdict is now shared
// for a short window keyed by the collection entry generation and the current
// media roots, so polling clients reuse one pass. An external deletion is
// therefore noticed at most one TTL later; catalog/revision changes build a
// new entry (new generation) and ClearLibraryCaches drops the cache at once.
const (
	availabilityTTLDefault = 30 * time.Second
	availabilityTTLEnv     = "JAVSP_LIBRARY_AVAILABILITY_TTL"
	availabilityCacheMax   = 32
)

type availabilityResult struct {
	missing []string
	expires time.Time
}

// LibraryService owns the collection/response caches for the overview reads.
type LibraryService struct {
	srv     *Server
	sources LibrarySources

	mu              sync.Mutex
	collection      *lruCache[*collectionEntry]
	building        map[string]*lruBuildWait
	checkInflight   map[string]*lruCheck
	availability    map[string]*availabilityResult
	availabilityTTL time.Duration
	availabilityNow func() time.Time
	// availabilityEpoch isolates explicit manual refreshes from in-flight TTL
	// checks: ClearAvailabilityCache bumps it, so a check that started before
	// the refresh can never satisfy a request after it.
	availabilityEpoch uint64
	generation        int
	responseMu        sync.Mutex
	responseCache     *lruCache[*cacheResponse]
	statsMu           sync.Mutex
	stats             map[string]int
	collectionLock    sync.Mutex
	responseLock      sync.Mutex
	stat              *statDirCache

	mediaMu    sync.Mutex
	mediaTimes *mediatime.Resolver
}

type lruBuildWait struct{ done chan struct{} }

type lruCheck struct {
	done    chan struct{}
	result  []string
	waiters int
}

type cacheResponse struct {
	mu      sync.Mutex
	result  *OrderedMap
	etag    string
	payload []byte
}

type collectionEntry struct {
	items      []*OrderedMap
	errors     []string
	paths      [][]string
	generation int
	lock       sync.Mutex
	orders     map[string][]int
	keys       map[string][][]string
	groups     map[string][]*OrderedMap
	everything *OrderedMap
	under      map[string][]bool
	// catalogDeleted records that this build removed unavailable catalog rows
	// through localCatalog, so the caller refreshes the metrics snapshot.
	catalogDeleted bool
	ids            []string
	added          []tsValue
	updated        []tsValue
	first          []tsValue
	publish        []string
	search         []string
	searchSet      bool
	dirCounts      map[string]int
	media          []tsValue
	mediaSet       bool
	mediaExpiry    time.Time
	mediaVersion   int
}

type tsValue struct {
	value float64
	ok    bool
}

// lruCache is a small ordered capacity-bounded map matching OrderedDict use.
type lruCache[V any] struct {
	capacity int
	keys     []string
	vals     map[string]V
}

func newLRU[V any](capacity int) *lruCache[V] {
	return &lruCache[V]{capacity: capacity, vals: map[string]V{}}
}

func (c *lruCache[V]) Get(key string) (V, bool) {
	if v, ok := c.vals[key]; ok {
		c.touch(key)
		return v, true
	}
	var zero V
	return zero, false
}

func (c *lruCache[V]) Peek(key string) (V, bool) {
	v, ok := c.vals[key]
	return v, ok
}

func (c *lruCache[V]) touch(key string) {
	for i, existing := range c.keys {
		if existing == key {
			c.keys = append(c.keys[:i], c.keys[i+1:]...)
			break
		}
	}
	c.keys = append(c.keys, key)
}

func (c *lruCache[V]) Put(key string, value V) {
	if _, exists := c.vals[key]; !exists {
		c.keys = append(c.keys, key)
	} else {
		c.touch(key)
	}
	c.vals[key] = value
	for len(c.keys) > c.capacity {
		oldest := c.keys[0]
		c.keys = c.keys[1:]
		delete(c.vals, oldest)
	}
}

func (c *lruCache[V]) Delete(key string) {
	if _, ok := c.vals[key]; !ok {
		return
	}
	delete(c.vals, key)
	for i, existing := range c.keys {
		if existing == key {
			c.keys = append(c.keys[:i], c.keys[i+1:]...)
			break
		}
	}
}

func (c *lruCache[V]) Len() int { return len(c.vals) }

func (c *lruCache[V]) Clear() {
	c.keys = nil
	c.vals = map[string]V{}
}

func newLibraryService(srv *Server, sources LibrarySources) *LibraryService {
	if sources == nil {
		sources = emptyLibrarySources{}
	}
	return &LibraryService{
		srv:             srv,
		sources:         sources,
		collection:      newLRU[*collectionEntry](8),
		building:        map[string]*lruBuildWait{},
		checkInflight:   map[string]*lruCheck{},
		availability:    map[string]*availabilityResult{},
		availabilityTTL: availabilityTTLFromEnv(),
		availabilityNow: time.Now,
		responseCache:   newLRU[*cacheResponse](64),
		stats:           map[string]int{},
		stat:            newStatDirCache(),
	}
}

// availabilityTTLFromEnv reads JAVSP_LIBRARY_AVAILABILITY_TTL (seconds).
// 0 / off disables the availability TTL (legacy per-request pass); unset or an
// invalid value keeps the 30s default.
func availabilityTTLFromEnv() time.Duration {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv(availabilityTTLEnv)))
	switch raw {
	case "", "default":
		return availabilityTTLDefault
	case "0", "off", "false", "no":
		return 0
	}
	seconds, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds < 0 {
		return availabilityTTLDefault
	}
	return time.Duration(seconds * float64(time.Second))
}

func (l *LibraryService) availabilityTime() time.Time {
	if l != nil && l.availabilityNow != nil {
		return l.availabilityNow()
	}
	return time.Now()
}

func (l *LibraryService) bumpStat(name string, delta int) {
	l.statsMu.Lock()
	l.stats[name] += delta
	l.statsMu.Unlock()
}

// LibraryCacheStats returns hit/miss/build counters (diagnostics only).
func (l *LibraryService) LibraryCacheStats() map[string]int {
	l.statsMu.Lock()
	defer l.statsMu.Unlock()
	out := make(map[string]int, len(l.stats)+8)
	for k, v := range l.stats {
		out[k] = v
	}
	if l.stat != nil {
		out["stat_path"] = int(l.stat.pathProbes.Load())
		out["stat_dir"] = int(l.stat.dirProbes.Load())
		out["stat_reuse"] = int(l.stat.reuses.Load())
		out["stat_dir_refresh"] = int(l.stat.refreshes.Load())
		out["stat_fallback"] = int(l.stat.fallbacks.Load())
		out["stat_revision_drop"] = int(l.stat.revisionDrops.Load())
	}
	return out
}

// ResetLibraryCacheStats zeroes counters.
func (l *LibraryService) ResetLibraryCacheStats() {
	l.statsMu.Lock()
	l.stats = map[string]int{}
	l.statsMu.Unlock()
	if l.stat != nil {
		l.stat.pathProbes.Store(0)
		l.stat.dirProbes.Store(0)
		l.stat.reuses.Store(0)
		l.stat.refreshes.Store(0)
		l.stat.fallbacks.Store(0)
		l.stat.revisionDrops.Store(0)
	}
}

// ClearLibraryCaches mirrors library.clear_collection_cache.
func (l *LibraryService) ClearLibraryCaches() {
	if l.stat != nil {
		l.stat.reset()
	}
	l.collectionLock.Lock()
	l.mu.Lock()
	l.collection.Clear()
	for _, check := range l.checkInflight {
		select {
		case <-check.done:
		default:
			close(check.done)
		}
	}
	l.checkInflight = map[string]*lruCheck{}
	l.availability = map[string]*availabilityResult{}
	l.availabilityEpoch++
	l.generation++
	l.mu.Unlock()
	l.collectionLock.Unlock()
	l.responseLock.Lock()
	l.responseMu.Lock()
	l.responseCache.Clear()
	l.responseMu.Unlock()
	l.responseLock.Unlock()
}

// ClearAvailabilityCache drops only the shared availability verdict cache
// (261 M-4). It is the explicit manual-refresh hook used by
// overview/overview-groups ?refresh=1 and is available to admin/API callers
// without discarding the collection/response caches: the next request runs a
// fresh availability pass and, if rows were deleted, rebuilds a new collection
// entry/generation.
func (l *LibraryService) ClearAvailabilityCache() {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.availability = map[string]*availabilityResult{}
	l.availabilityEpoch++
	l.mu.Unlock()
}

func (l *LibraryService) mediaRootsNow() []string {
	if l.srv == nil || l.srv.Deps.MediaRoots == nil {
		return nil
	}
	roots := []string{}
	for _, value := range l.srv.Deps.MediaRoots() {
		if value == "" {
			continue
		}
		if !filepath.IsAbs(value) {
			continue
		}
		info, err := os.Stat(value)
		if err != nil || !info.IsDir() {
			continue
		}
		roots = append(roots, osNormCase(value))
	}
	return roots
}

func (l *LibraryService) localCatalog(revision string) ([]*OrderedMap, bool) {
	items, _ := l.sources.Catalog()
	roots := l.mediaRootsNow()
	// Python uses _video_paths (the raw list) for _available_local_items.
	judged := make([][]string, len(items))
	counts := map[string]int{}
	for i, item := range items {
		paths := judgedPaths(stringList(mustGet(item, "_video_paths")), roots)
		judged[i] = paths
		for _, p := range paths {
			counts[dirOf(p)]++
		}
	}
	pass := l.newStatPass(revision, counts)
	// Rank every film's verdict before deleting anything. available records the
	// media roots that still show at least one film: a root where every judged
	// path is gone is an unavailable mount (empty bind source, dead share,
	// unreadable parent), not "every film was deleted". Deleting on that
	// verdict (189·P14) emptied the whole NAS library from a single request
	// while /video was mounted empty; the durable rows must survive so the
	// library comes back with the mount.
	flags := make([]uint8, len(items))
	available := map[string]bool{}
	for i := range items {
		paths := judged[i]
		if paths == nil {
			continue // kept unconditionally (Python _available_local_items)
		}
		allMissing := true
		for _, p := range paths {
			if !pass.gone(p) {
				allMissing = false
				break
			}
		}
		if allMissing {
			flags[i] = availabilityGone
			continue
		}
		flags[i] = availabilityPresent
		if root := rootOfPath(paths[0], roots); root != "" {
			available[root] = true
		}
	}
	out := make([]*OrderedMap, 0, len(items))
	deletedIDs := []string{}
	for i, item := range items {
		if flags[i] != availabilityGone || !available[rootOfPath(judged[i][0], roots)] {
			out = append(out, item)
			continue
		}
		deletedIDs = append(deletedIDs, item.String("id"))
	}
	if len(deletedIDs) > 0 {
		l.sources.DeleteCatalogEntries(deletedIDs)
	}
	return out, len(deletedIDs) > 0
}

func (l *LibraryService) librariesKey(libraries []Library) string {
	arr := make([]any, 0, len(libraries))
	for _, lib := range libraries {
		roots := make([]any, 0, len(lib.Roots))
		for _, root := range lib.Roots {
			roots = append(roots, root)
		}
		arr = append(arr, []any{lib.Key, lib.Name, roots})
	}
	return DumpJSONValue(arr)
}

func sortedDumpJSON(v any) string {
	switch t := v.(type) {
	case *OrderedMap:
		if t == nil {
			return "null"
		}
		keys := append([]string{}, t.Keys()...)
		sort.Strings(keys)
		out := NewOrderedMap()
		for _, key := range keys {
			value, _ := t.Get(key)
			out.Set(key, rawJSON(sortedDumpJSON(value)))
		}
		return DumpJSONValue(out)
	default:
		return DumpJSONValue(v)
	}
}

func (l *LibraryService) metricsKey(metrics *OrderedMap) string {
	if metrics == nil || metrics.Len() == 0 {
		return "{}"
	}
	return sortedDumpJSON(metrics)
}

func (l *LibraryService) rulesKey() string {
	rules := l.rules()
	return sortedDumpJSON(rules)
}

func (l *LibraryService) rules() *OrderedMap {
	if l.srv != nil && l.srv.Collection != nil {
		return l.srv.Collection.PublicRules()
	}
	return DefaultCollectionRules().Public()
}

func (l *LibraryService) signature(libraries []Library, mappings []PathMapping) string {
	mappingList := make([]any, 0, len(mappings))
	for _, m := range mappings {
		mappingList = append(mappingList, []any{m.SourcePath, m.TargetPath})
	}
	return DumpJSONValue([]any{
		l.sources.CatalogRevision(),
		l.sources.MediaRevision(),
		l.librariesKey(libraries),
		mappingList,
	})
}

// WarmOverview pre-builds the overview collection cache so the first overview
// request after a process restart finds the catalog read, availability pass
// and group snapshots already done. It runs in a background goroutine started
// by the wire layer after the listener is bound; HTTP readiness never waits
// for it. Failures degrade to the normal cold build on the first request.
func (l *LibraryService) WarmOverview(libraries []Library) {
	if l == nil || l.sources == nil {
		return
	}
	entry, _ := l.collectionEntry(libraries)
	// The second call hits the collection cache and runs the per-request
	// availability check (missingShared), populating the directory snapshots
	// the first user request will validate against.
	l.collectionEntry(libraries)
	if entry == nil {
		return
	}
	for _, by := range []string{"all", "actress", "producer", "year", "series", "library"} {
		l.groupSnapshot(entry, by, libraries)
	}
}

func (l *LibraryService) collectionEntry(libraries []Library) (*collectionEntry, *OrderedMap) {
	mappings := l.sources.ListPathMappings()
	metrics := l.catalogMetrics()
	signature := l.signature(libraries, mappings)
	l.mu.Lock()
	entry, hit := l.collection.Get(signature)
	if hit {
		l.bumpStat("hit", 1)
	} else {
		l.bumpStat("miss", 1)
	}
	l.mu.Unlock()
	rebuilt := false
	if entry != nil {
		if missing := l.missingShared(entry, signature); len(missing) == 0 {
			return entry, metrics
		}
		l.mu.Lock()
		if cached, ok := l.collection.Peek(signature); ok && cached == entry {
			l.collection.Delete(signature)
		}
		l.mu.Unlock()
		rebuilt = true
	}
	built := l.buildShared(libraries, mappings, signature)
	if built != nil && (rebuilt || built.catalogDeleted) {
		// Availability detection removed catalog rows during this request. The
		// metrics snapshot taken before the build is stale; re-read it (the
		// store clears its 0.5s metrics cache on catalog deletes) so this same
		// response carries consistent metrics/total and its ETag stays stable
		// for the next request.
		metrics = l.catalogMetrics()
	}
	return built, metrics
}

func (l *LibraryService) catalogMetrics() *OrderedMap {
	metrics := l.sources.CatalogMetrics()
	if metrics == nil {
		return NewOrderedMap()
	}
	return metrics
}

func (l *LibraryService) buildShared(libraries []Library, mappings []PathMapping, signature string) *collectionEntry {
	l.mu.Lock()
	if entry, ok := l.collection.Get(signature); ok && entry != nil {
		l.mu.Unlock()
		return entry
	}
	waiting := l.building[signature]
	owner := waiting == nil
	if owner {
		waiting = &lruBuildWait{done: make(chan struct{})}
		l.building[signature] = waiting
	}
	l.mu.Unlock()
	if !owner {
		select {
		case <-waiting.done:
		case <-time.After(120 * time.Second):
		}
		l.mu.Lock()
		entry, ok := l.collection.Get(signature)
		l.mu.Unlock()
		if ok && entry != nil {
			return entry
		}
		return l.buildCollection(libraries, mappings, signature)
	}
	defer func() {
		l.mu.Lock()
		if current, ok := l.building[signature]; ok && current == waiting {
			delete(l.building, signature)
		}
		l.mu.Unlock()
		close(waiting.done)
	}()
	entry := l.buildCollection(libraries, mappings, signature)
	stored := l.signature(libraries, mappings)
	l.mu.Lock()
	l.collection.Put(stored, entry)
	if stored != signature {
		l.collection.Delete(signature)
	}
	l.mu.Unlock()
	return entry
}

func (l *LibraryService) buildCollection(libraries []Library, mappings []PathMapping, signature string) *collectionEntry {
	local, catalogDeleted := l.localCatalog(signature)
	remote, errorsList := l.sources.MediaCatalog()
	// The catalog ownership contract: sources that return freshly parsed rows
	// (the SQLite adapter, which re-reads every summary) can hand them over
	// directly; in-memory fixtures return shared pointers and keep the
	// defensive Clone so a build never mutates a caller-owned record.
	copied := local
	if _, owned := l.sources.(ownedCatalogSources); !owned {
		copied = make([]*OrderedMap, 0, len(local))
		for _, item := range local {
			copied = append(copied, item.Clone())
		}
	}
	items, aliases := localCollection(copied, mappings)
	items = mergeRemote(items, aliases, remote, mappings)
	paths := make([][]string, 0, len(items))
	for _, item := range items {
		paths = append(paths, stringList(mustGet(item, "_video_paths")))
		item.Delete("_video_paths")
		item.Delete("_original_paths")
		item.Delete("_file_keys")
		item.Delete("_artwork_version")
		item.SetDefault("added_at", "")
		item.SetDefault("updated_at", "")
	}
	entry := &collectionEntry{
		items:          items,
		errors:         errorsList,
		paths:          preparePaths(paths),
		orders:         map[string][]int{},
		keys:           map[string][][]string{},
		groups:         map[string][]*OrderedMap{},
		under:          map[string][]bool{},
		catalogDeleted: catalogDeleted,
	}
	entry.ids = make([]string, len(items))
	entry.added = make([]tsValue, len(items))
	entry.updated = make([]tsValue, len(items))
	entry.first = make([]tsValue, len(items))
	entry.publish = make([]string, len(items))
	for i, item := range items {
		entry.ids[i] = item.String("id")
		if ts, ok := timestampValue(mustGet(item, "added_at")); ok {
			entry.added[i] = tsValue{ts, true}
		}
		if ts, ok := timestampValue(mustGet(item, "updated_at")); ok {
			entry.updated[i] = tsValue{ts, true}
		}
		if v, ok := item.Get("_first_at"); ok && v != nil {
			if ts, ok := toFloat(v); ok {
				entry.first[i] = tsValue{ts, true}
			}
		}
		if progress := item.Map("progress"); progress != nil {
			if metadata := progress.Map("metadata"); metadata != nil {
				entry.publish[i] = toStringValue(mustGet(metadata, "publish_date"))
			}
		}
	}
	if entry.errors == nil {
		entry.errors = []string{}
	}
	l.mu.Lock()
	l.generation++
	entry.generation = l.generation
	l.bumpStat("build", 1)
	l.mu.Unlock()
	return entry
}

func (l *LibraryService) underIndex(entry *collectionEntry) []bool {
	roots := l.mediaRootsNow()
	if len(roots) == 0 {
		return nil
	}
	key := strings.Join(roots, "\x00")
	entry.lock.Lock()
	if cached, ok := entry.under[key]; ok {
		entry.lock.Unlock()
		return cached
	}
	entry.lock.Unlock()
	separators := make([]string, len(roots))
	for i, root := range roots {
		separators[i] = root + string(os.PathSeparator)
	}
	under := make([]bool, len(entry.paths))
	for i, judged := range entry.paths {
		if judged == nil {
			under[i] = false
			continue
		}
		ok := true
		for _, value := range judged {
			if !pathUnderRoots(value, roots, separators) {
				ok = false
				break
			}
		}
		under[i] = ok
	}
	entry.lock.Lock()
	if len(entry.under) >= 2 {
		entry.under = map[string][]bool{}
	}
	entry.under[key] = under
	entry.lock.Unlock()
	return under
}

// missingRange collects the indexes whose judged paths are all gone plus the
// media roots that still hold at least one present film inside the range.
func (l *LibraryService) missingRange(entry *collectionEntry, under []bool, start, end int, pass *statPass, roots []string) ([]int, []string) {
	goneIndexes := []int{}
	present := []string{}
	for index := start; index < end; index++ {
		if !under[index] {
			continue
		}
		missing := true
		for _, p := range entry.paths[index] {
			if !pass.gone(p) {
				missing = false
				break
			}
		}
		if missing {
			goneIndexes = append(goneIndexes, index)
			continue
		}
		if root := rootOfPath(entry.paths[index][0], roots); root != "" {
			present = append(present, root)
		}
	}
	return goneIndexes, present
}

func (l *LibraryService) missingFilms(entry *collectionEntry, revision string) []string {
	under := l.underIndex(entry)
	if under == nil {
		return []string{}
	}
	roots := l.mediaRootsNow()
	total := len(entry.items)
	pass := l.newStatPass(revision, l.entryDirCounts(entry))
	goneIndexes := []int{}
	available := map[string]bool{}
	if total < 512 {
		gone, present := l.missingRange(entry, under, 0, total, pass, roots)
		goneIndexes = gone
		for _, root := range present {
			available[root] = true
		}
	} else {
		const workers = 4
		size := (total + workers - 1) / workers
		ranges := make([][2]int, 0, workers)
		for start := 0; start < total; start += size {
			end := start + size
			if end > total {
				end = total
			}
			ranges = append(ranges, [2]int{start, end})
		}
		type partResult struct {
			index   int
			gone    []int
			present []string
		}
		parts := make([][]int, len(ranges))
		results := make(chan partResult, len(ranges))
		for i, bounds := range ranges {
			go func(i int, bounds [2]int) {
				gone, present := l.missingRange(entry, under, bounds[0], bounds[1], pass, roots)
				results <- partResult{index: i, gone: gone, present: present}
			}(i, bounds)
		}
		for range ranges {
			part := <-results
			parts[part.index] = part.gone
			for _, root := range part.present {
				available[root] = true
			}
		}
		for _, part := range parts {
			goneIndexes = append(goneIndexes, part...)
		}
	}
	// The same guard as localCatalog: a media root that shows no present film
	// at all is an unavailable mount, so its films are kept rather than deleted.
	result := make([]string, 0, len(goneIndexes))
	for _, index := range goneIndexes {
		if available[rootOfPath(entry.paths[index][0], roots)] {
			result = append(result, entry.ids[index])
		}
	}
	return result
}

func (l *LibraryService) missingShared(entry *collectionEntry, revision string) []string {
	// The availability verdict is shared across every overview page, the
	// overview-groups endpoint and the limit=1 metrics probe for a short TTL.
	// Media roots are part of the key: a root that disappears must not reuse a
	// cached deletion list (empty-root protection).
	roots := l.mediaRootsNow()
	l.mu.Lock()
	epoch := l.availabilityEpoch
	l.mu.Unlock()
	key := strconv.Itoa(entry.generation) + "|" + strconv.FormatUint(epoch, 10) + "|" + strings.Join(roots, "\x00")
	now := l.availabilityTime()
	if l.availabilityTTL > 0 {
		l.mu.Lock()
		if cached, ok := l.availability[key]; ok && now.Before(cached.expires) {
			missing := cached.missing
			l.mu.Unlock()
			l.bumpStat("check_ttl_reuse", 1)
			return missing
		}
		l.mu.Unlock()
	}
	l.mu.Lock()
	check := l.checkInflight[key]
	owner := check == nil
	if owner {
		check = &lruCheck{done: make(chan struct{})}
		l.checkInflight[key] = check
	} else {
		check.waiters++
	}
	l.mu.Unlock()
	if !owner {
		select {
		case <-check.done:
		case <-time.After(120 * time.Second):
		}
		l.mu.Lock()
		result := check.result
		check.waiters--
		if check.waiters <= 0 {
			delete(l.checkInflight, key)
		}
		l.mu.Unlock()
		if result != nil {
			l.bumpStat("check_reuse", 1)
			return result
		}
		l.bumpStat("check_run", 1)
		return l.missingFilms(entry, revision)
	}
	l.bumpStat("check_run", 1)
	result := l.missingFilms(entry, revision)
	l.mu.Lock()
	check.result = result
	close(check.done)
	if check.waiters <= 0 {
		delete(l.checkInflight, key)
	}
	if l.availabilityTTL > 0 {
		if len(l.availability) >= availabilityCacheMax {
			l.availability = map[string]*availabilityResult{}
		}
		l.availability[key] = &availabilityResult{
			missing: append([]string(nil), result...),
			expires: now.Add(l.availabilityTTL),
		}
	}
	l.mu.Unlock()
	return result
}

func (l *LibraryService) ordered(entry *collectionEntry, sortBy, direction string) []int {
	descending := direction != "asc"
	mediaSort := sortBy != "publish_date" && sortBy != "updated_at"
	var media []tsValue
	mediaVersion := 0
	if mediaSort {
		media, mediaVersion = l.entryMediaTimes(entry)
	}
	key := sortBy + "|" + direction
	if mediaSort {
		key += "|m" + strconv.Itoa(mediaVersion)
	}
	entry.lock.Lock()
	if order, ok := entry.orders[key]; ok {
		entry.lock.Unlock()
		return order
	}
	entry.lock.Unlock()
	n := len(entry.items)
	var order []int
	if sortBy == "publish_date" {
		order = make([]int, n)
		for i := range order {
			order[i] = i
		}
		sort.SliceStable(order, func(a, b int) bool {
			if descending {
				return entry.publish[order[a]] > entry.publish[order[b]]
			}
			return entry.publish[order[a]] < entry.publish[order[b]]
		})
	} else {
		recorded := entry.added
		if sortBy != "updated_at" && len(media) == len(recorded) {
			primary := make([]tsValue, len(recorded))
			for i := range recorded {
				if media[i].ok {
					primary[i] = media[i]
				} else {
					primary[i] = recorded[i]
				}
			}
			recorded = primary
		}
		var fallback []tsValue
		if sortBy == "updated_at" {
			recorded = entry.updated
			fallback = nil
		} else {
			fallback = entry.first
		}
		type sortKey struct {
			index int
			cat   int
			val   float64
			id    string
		}
		keys := make([]sortKey, n)
		for i := 0; i < n; i++ {
			value := recorded[i]
			stamp := value
			if !value.ok && fallback != nil {
				stamp = fallback[i]
			}
			switch {
			case !stamp.ok:
				keys[i] = sortKey{index: i, cat: 2, val: 0, id: entry.ids[i]}
			default:
				cat := 1
				if value.ok {
					cat = 0
				}
				val := stamp.value
				if descending {
					val = -val
				}
				keys[i] = sortKey{index: i, cat: cat, val: val, id: entry.ids[i]}
			}
		}
		sort.SliceStable(keys, func(a, b int) bool {
			if keys[a].cat != keys[b].cat {
				return keys[a].cat < keys[b].cat
			}
			if keys[a].val != keys[b].val {
				return keys[a].val < keys[b].val
			}
			return keys[a].id < keys[b].id
		})
		order = make([]int, n)
		for i := range keys {
			order[i] = keys[i].index
		}
	}
	entry.lock.Lock()
	if len(entry.orders) >= 6 {
		entry.orders = map[string][]int{}
	}
	entry.orders[key] = order
	entry.lock.Unlock()
	return order
}

func (l *LibraryService) searchIndex(entry *collectionEntry) []string {
	entry.lock.Lock()
	if entry.searchSet {
		value := entry.search
		entry.lock.Unlock()
		return value
	}
	entry.lock.Unlock()
	search := make([]string, len(entry.items))
	for i, item := range entry.items {
		var metadata any
		if progress := item.Map("progress"); progress != nil {
			metadata = mustGet(progress, "metadata")
		}
		parts := []string{
			pyStr(mustGet(item, "input_directory")),
			pyStr(mustGet(item, "title")),
			pyStr(metadata),
		}
		search[i] = pythonCasefold(strings.Join(parts, " "))
	}
	entry.lock.Lock()
	entry.search = search
	entry.searchSet = true
	entry.lock.Unlock()
	return search
}

func (l *LibraryService) keysFor(item *OrderedMap, by string, libraries []Library) []string {
	var metadata *OrderedMap
	if progress := item.Map("progress"); progress != nil {
		metadata = progress.Map("metadata")
	}
	switch by {
	case "producer":
		var dvdid any
		if metadata != nil {
			dvdid = mustGet(metadata, "dvdid")
		}
		return []string{studioPrefix(dvdid)}
	case "library":
		combined := append([]string{}, stringList(mustGet(item, "library_keys"))...)
		combined = append(combined, l.groupValues(item, by, libraries)...)
		return dedupeStrings(combined)
	default:
		return l.groupValues(item, by, libraries)
	}
}

func (l *LibraryService) groupValues(item *OrderedMap, by string, libraries []Library) []string {
	var metadata *OrderedMap
	if progress := item.Map("progress"); progress != nil {
		metadata = progress.Map("metadata")
	}
	if metadata == nil {
		metadata = NewOrderedMap()
	}
	switch by {
	case "actress":
		value := mustGet(metadata, "actress")
		var raw []any
		if list, ok := value.([]any); ok {
			raw = list
		} else {
			raw = []any{value}
		}
		names := []string{}
		for _, entry := range raw {
			if entry == nil {
				continue
			}
			name := strings.TrimSpace(toStringValue(entry))
			if name != "" {
				names = append(names, name)
			}
		}
		names = dedupeStrings(names)
		if len(names) == 0 {
			return []string{""}
		}
		return names
	case "producer":
		return []string{strings.TrimSpace(toStringValue(mustGet(metadata, "producer")))}
	case "year":
		publish := strings.TrimSpace(toStringValue(mustGet(metadata, "publish_date")))
		year := publish
		if len(year) > 4 {
			year = year[:4]
		}
		if len(year) == 4 && allDigits(year) {
			return []string{year}
		}
		return []string{""}
	case "series":
		key := seriesPrefix(mustGet(metadata, "dvdid"))
		if key != "" {
			return []string{key}
		}
		return []string{}
	case "library":
		folder := ""
		if progress := item.Map("progress"); progress != nil {
			if output := progress.Map("output"); output != nil {
				folder = normalizePath(mustGet(output, "save_dir"))
			}
		}
		folder += "/"
		keys := []string{}
		for _, lib := range libraries {
			for _, root := range lib.Roots {
				normalizedRoot := normalizePath(root)
				if normalizedRoot == "" {
					continue
				}
				if strings.HasPrefix(folder, normalizedRoot+"/") {
					keys = append(keys, lib.Key)
					break
				}
			}
		}
		return keys
	}
	return []string{}
}

func (l *LibraryService) groupKeyIndex(entry *collectionEntry, by string, libraries []Library) [][]string {
	key := by
	if by == "library" {
		key += "|" + l.librariesKey(libraries)
	}
	entry.lock.Lock()
	if cached, ok := entry.keys[key]; ok {
		entry.lock.Unlock()
		return cached
	}
	entry.lock.Unlock()
	keys := make([][]string, len(entry.items))
	for i, item := range entry.items {
		keys[i] = l.keysFor(item, by, libraries)
	}
	entry.lock.Lock()
	if len(entry.keys) >= 8 {
		entry.keys = map[string][][]string{}
	}
	entry.keys[key] = keys
	entry.lock.Unlock()
	return keys
}

func coverRef(item *OrderedMap) *OrderedMap {
	value := mustGet(item, "artwork_version")
	if !Truthy(value) {
		value = mustGet(item, "updated_at")
	}
	if !Truthy(value) {
		value = mustGet(item, "finished_at")
	}
	if !Truthy(value) {
		value = ""
	}
	return NewOrderedMap().Set("id", mustGet(item, "id")).Set("v", pyStr(value))
}

func (l *LibraryService) everything(entry *collectionEntry) *OrderedMap {
	entry.lock.Lock()
	if entry.everything != nil {
		value := entry.everything
		entry.lock.Unlock()
		return value
	}
	entry.lock.Unlock()
	covers := []any{}
	for _, item := range entry.items {
		if Truthy(mustGet(item, "cover_count")) {
			if len(covers) < 9 {
				covers = append(covers, coverRef(item))
			}
		}
	}
	value := NewOrderedMap().Set("count", len(entry.items)).Set("covers", covers)
	entry.lock.Lock()
	entry.everything = value
	entry.lock.Unlock()
	return value
}

var unknownGroups = map[string]string{"actress": "未知女优", "producer": "未知片商", "year": "未知年份"}

func groupEntry(by, key string, names map[string]string) *OrderedMap {
	if by == "series" {
		return NewOrderedMap().Set("key", key).Set("name", key).Set("producer", "").Set("count", 0).Set("covers", []any{})
	}
	name := names[key]
	if name == "" {
		name = key
	}
	if name == "" {
		name = unknownGroups[by]
		if name == "" {
			name = "未分类"
		}
	}
	return NewOrderedMap().Set("key", key).Set("name", name).Set("count", 0).Set("covers", []any{})
}

func sortGroupValues(values []*OrderedMap, by string) {
	switch by {
	case "year":
		sort.SliceStable(values, func(i, j int) bool {
			return values[i].String("key") > values[j].String("key")
		})
	case "library":
		// Library groups keep the configured order.
	case "all":
	default:
		sort.SliceStable(values, func(i, j int) bool {
			a, b := values[i], values[j]
			aKey, bKey := a.String("key"), b.String("key")
			if (aKey == "") != (bKey == "") {
				return aKey != ""
			}
			aCount, bCount := intFromAny(mustGet(a, "count")), intFromAny(mustGet(b, "count"))
			if aCount != bCount {
				return aCount > bCount
			}
			aName, bName := pythonCasefold(a.String("name")), pythonCasefold(b.String("name"))
			if aName != bName {
				return aName < bName
			}
			return pythonCasefold(a.String("producer")) < pythonCasefold(b.String("producer"))
		})
	}
}

func (l *LibraryService) portraits() (map[string]string, []string, string) {
	portraits := map[string]string{}
	order := []string{}
	if l.srv == nil {
		return portraits, order, "missing"
	}
	entries, stamp := l.srv.avatarEntries()
	for _, entry := range entries {
		if entry.Source != "gfriends" {
			continue
		}
		name := strings.TrimSpace(entry.Name)
		if name == "" {
			continue
		}
		if _, exists := portraits[name]; !exists {
			order = append(order, name)
		}
		portraits[name] = entry.ID
	}
	return portraits, order, stamp
}

func (l *LibraryService) groupSnapshot(entry *collectionEntry, by string, libraries []Library) ([]*OrderedMap, *OrderedMap, string) {
	portraits := map[string]string{}
	portraitOrder := []string{}
	stamp := ""
	if by == "actress" {
		portraits, portraitOrder, stamp = l.portraits()
	}
	key := by + "|" + stamp
	if by == "library" {
		key += "|" + l.librariesKey(libraries)
	}
	entry.lock.Lock()
	if cached, ok := entry.groups[key]; ok {
		entry.lock.Unlock()
		return cached, l.everything(entry), stamp
	}
	entry.lock.Unlock()
	names := map[string]string{}
	for _, lib := range libraries {
		names[lib.Key] = lib.Name
	}
	groups := map[string]*OrderedMap{}
	order := []string{}
	if by == "library" {
		for _, lib := range libraries {
			if _, exists := groups[lib.Key]; !exists {
				order = append(order, lib.Key)
			}
			groups[lib.Key] = NewOrderedMap().Set("key", lib.Key).Set("name", lib.Name).Set("count", 0).Set("covers", []any{})
		}
	}
	if by != "all" {
		keys := l.groupKeyIndex(entry, by, libraries)
		for index, item := range entry.items {
			var cover *OrderedMap
			if Truthy(mustGet(item, "cover_count")) {
				cover = coverRef(item)
			}
			for _, groupKey := range keys[index] {
				group := groups[groupKey]
				if group == nil {
					group = groupEntry(by, groupKey, names)
					groups[groupKey] = group
					order = append(order, groupKey)
				}
				group.Set("count", intFromAny(mustGet(group, "count"))+1)
				if cover != nil {
					covers := group.List("covers")
					if len(covers) < 9 {
						covers = append(covers, cover)
						group.Set("covers", covers)
					}
				}
			}
		}
	}
	if by == "actress" {
		for _, name := range portraitOrder {
			if group, ok := groups[name]; ok {
				group.Set("avatar_id", portraits[name])
			}
		}
	}
	values := []*OrderedMap{}
	if by != "all" {
		for _, groupKey := range order {
			values = append(values, groups[groupKey])
		}
		sortGroupValues(values, by)
	}
	// Only actual library groups, before actressValues adds catalog-only rows.
	if by == "actress" && l.srv != nil {
		for _, group := range values {
			if id := group.String("avatar_id"); id != "" {
				l.srv.queueAvatar(id, false)
			}
		}
	}
	entry.lock.Lock()
	if len(entry.groups) >= 6 {
		entry.groups = map[string][]*OrderedMap{}
	}
	entry.groups[key] = values
	entry.lock.Unlock()
	return values, l.everything(entry), stamp
}

func (l *LibraryService) actressValues(values []*OrderedMap, portraits map[string]string, order []string) []*OrderedMap {
	merged := append([]*OrderedMap{}, values...)
	known := map[string]bool{}
	for _, group := range merged {
		known[group.String("key")] = true
	}
	for _, name := range order {
		if known[name] {
			continue
		}
		known[name] = true
		merged = append(merged, NewOrderedMap().
			Set("key", name).Set("name", name).Set("count", 0).
			Set("covers", []any{}).Set("avatar_id", portraits[name]))
	}
	sortGroupValues(merged, "actress")
	return merged
}

func (l *LibraryService) pageResult(entry *collectionEntry, metrics *OrderedMap, rules *OrderedMap,
	limit, offset int, opts OverviewOptions) *OrderedMap {
	order := l.ordered(entry, opts.Sort, opts.Direction)
	var keys [][]string
	if opts.GroupBy != "" {
		keys = l.groupKeyIndex(entry, opts.GroupBy, l.currentLibraries(opts))
	}
	filterKey := ""
	if opts.GroupBy != "" {
		if opts.GroupBy == "series" {
			filterKey = seriesPrefix(opts.Group)
		} else {
			filterKey = opts.Group
		}
	}
	needle := ""
	if opts.Query != "" {
		needle = pythonCasefold(opts.Query)
	}
	var search []string
	if needle != "" {
		search = l.searchIndex(entry)
	}
	matched := []int{}
	for _, index := range order {
		if keys != nil {
			if filterKey == "" {
				continue
			}
			found := false
			for _, key := range keys[index] {
				if key == filterKey {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}
		if search != nil && !strings.Contains(search[index], needle) {
			continue
		}
		matched = append(matched, index)
	}
	pageFilm := func(item *OrderedMap) *OrderedMap {
		copied := item.Clone()
		copied.Delete("_first_at")
		copied.Delete("_video_paths")
		copied.Delete("_original_paths")
		return copied
	}
	var page []*OrderedMap
	total := 0
	if opts.Collection != "" {
		items := make([]*OrderedMap, 0, len(matched))
		for _, index := range matched {
			items = append(items, pageFilm(entry.items[index]))
		}
		if l.srv != nil && l.srv.Collection != nil {
			_ = l.srv.Collection.Enrich(items)
		}
		filtered := make([]*OrderedMap, 0, len(items))
		for _, item := range items {
			if item.Map("collection") != nil && item.Map("collection").String("state") == opts.Collection {
				filtered = append(filtered, item)
			}
		}
		total = len(filtered)
		offset = clampOffset(offset, total, limit)
		start := offset
		if start > total {
			start = total
		}
		end := start + limit
		if end > total {
			end = total
		}
		page = filtered[start:end]
	} else {
		total = len(matched)
		offset = clampOffset(offset, total, limit)
		start := offset
		if start > total {
			start = total
		}
		end := start + limit
		if end > total {
			end = total
		}
		page = make([]*OrderedMap, 0, end-start)
		for _, index := range matched[start:end] {
			page = append(page, pageFilm(entry.items[index]))
		}
		if l.srv != nil && l.srv.Collection != nil {
			_ = l.srv.Collection.Enrich(page)
		}
	}
	items := make([]any, len(page))
	for i, item := range page {
		items[i] = item
	}
	warnings := make([]any, len(entry.errors))
	for i, message := range entry.errors {
		warnings[i] = message
	}
	return NewOrderedMap().
		Set("items", items).
		Set("total", total).
		Set("limit", limit).
		Set("offset", offset).
		Set("metrics", metricsOrEmpty(metrics)).
		Set("warnings", warnings).
		Set("collection_rules", rulesOrEmpty(rules))
}

func metricsOrEmpty(metrics *OrderedMap) *OrderedMap {
	if metrics == nil {
		return NewOrderedMap()
	}
	return metrics
}

func rulesOrEmpty(rules *OrderedMap) *OrderedMap {
	if rules == nil {
		return NewOrderedMap()
	}
	return rules
}

func clampOffset(offset, total, limit int) int {
	if limit <= 0 {
		return 0
	}
	maxOffset := 0
	if total > 0 {
		maxOffset = ((total - 1) / limit) * limit
	}
	if offset > maxOffset {
		return maxOffset
	}
	return offset
}

// currentLibraries stores the libraries slice used for a page key without
// widening the public options struct; set by pageEntry before pageResult.
func (l *LibraryService) currentLibraries(opts OverviewOptions) []Library {
	return opts.libraries
}

func (l *LibraryService) pageKey(entry *collectionEntry, metrics *OrderedMap, libraries []Library,
	judgments string, params []any, mediaVersion int) string {
	return DumpJSONValue([]any{
		"page", params[8], entry.generation, judgments,
		l.librariesKey(libraries), l.metricsKey(metrics), l.rulesKey(), params[:8], mediaVersion,
	})
}

func (l *LibraryService) pageEntry(limit, offset int, libraries []Library, opts OverviewOptions) *cacheResponse {
	opts.libraries = libraries
	if opts.Sort == "" {
		opts.Sort = "created_at"
	}
	if opts.Direction == "" {
		opts.Direction = "desc"
	}
	entry, metrics := l.collectionEntry(libraries)
	params := []any{limit, offset, opts.GroupBy, opts.Group, opts.Query, opts.Sort, opts.Direction, opts.Collection, opts.Scope}
	mediaVersion := 0
	if opts.Sort != "publish_date" && opts.Sort != "updated_at" {
		_, mediaVersion = l.entryMediaTimes(entry)
	}
	rules := l.rules()
	judgments := ""
	hasJudgments := false
	if l.srv != nil && l.srv.Collection != nil {
		judgments, hasJudgments = l.srv.Collection.JudgmentKey()
	}
	key := ""
	if hasJudgments {
		key = l.pageKey(entry, metrics, libraries, judgments, params, mediaVersion)
		l.responseLock.Lock()
		l.responseMu.Lock()
		if response, ok := l.responseCache.Get(key); ok && response != nil {
			l.bumpStat("page_reuse", 1)
			l.responseMu.Unlock()
			l.responseLock.Unlock()
			return response
		}
		l.responseMu.Unlock()
		l.responseLock.Unlock()
	}
	l.bumpStat("page_build", 1)
	result := l.pageResult(entry, metrics, rules, limit, offset, opts)
	response := &cacheResponse{result: result}
	afterJudgments := ""
	afterOK := false
	if l.srv != nil && l.srv.Collection != nil {
		afterJudgments, afterOK = l.srv.Collection.JudgmentKey()
	}
	if afterOK {
		storeKey := l.pageKey(entry, metrics, libraries, afterJudgments, params, mediaVersion)
		l.storeResponse(storeKey, response)
	}
	return response
}

func (l *LibraryService) storeResponse(key string, response *cacheResponse) {
	l.responseLock.Lock()
	l.responseMu.Lock()
	l.responseCache.Put(key, response)
	l.responseMu.Unlock()
	l.responseLock.Unlock()
}

// OverviewOptions selects an overview page or grouping.
type OverviewOptions struct {
	GroupBy    string
	Group      string
	Query      string
	Sort       string
	Direction  string
	Collection string
	Scope      string
	libraries  []Library
}

// OverviewPage mirrors library.overview_page.
func (l *LibraryService) OverviewPage(limit, offset int, libraries []Library, opts OverviewOptions) *OrderedMap {
	return l.pageEntry(limit, offset, libraries, opts).result
}

func jsonParts(response *cacheResponse) (string, []byte) {
	response.mu.Lock()
	defer response.mu.Unlock()
	if response.payload == nil {
		response.payload = DumpJSON(response.result)
		response.etag = ETagForPayload(response.payload)
	}
	return response.etag, response.payload
}

// OverviewPageJSON mirrors library.overview_page_json.
func (l *LibraryService) OverviewPageJSON(limit, offset int, libraries []Library, opts OverviewOptions) (string, []byte) {
	return jsonParts(l.pageEntry(limit, offset, libraries, opts))
}

func (l *LibraryService) groupResponse(key string, build func() *OrderedMap) *cacheResponse {
	l.responseLock.Lock()
	l.responseMu.Lock()
	if response, ok := l.responseCache.Get(key); ok && response != nil {
		l.bumpStat("group_reuse", 1)
		l.responseMu.Unlock()
		l.responseLock.Unlock()
		return response
	}
	l.responseMu.Unlock()
	l.responseLock.Unlock()
	l.bumpStat("group_build", 1)
	response := &cacheResponse{result: build()}
	l.storeResponse(key, response)
	return response
}

// OverviewGroups mirrors library.overview_groups.
func (l *LibraryService) OverviewGroups(by string, offset, limit int, query string, libraries []Library, actressScope, group, scope string) *OrderedMap {
	return l.groupsEntry(by, offset, limit, query, libraries, actressScope, group, scope).result
}

// OverviewGroupsJSON mirrors library.overview_groups_json.
func (l *LibraryService) OverviewGroupsJSON(by string, offset, limit int, query string, libraries []Library, actressScope, group, scope string) (string, []byte) {
	return jsonParts(l.groupsEntry(by, offset, limit, query, libraries, actressScope, group, scope))
}

func (l *LibraryService) groupsEntry(by string, offset, limit int, query string, libraries []Library, actressScope, group, scope string) *cacheResponse {
	if actressScope == "" {
		actressScope = "existing"
	}
	entry, metrics := l.collectionEntry(libraries)
	values, everything, stamp := l.groupSnapshot(entry, by, libraries)
	key := DumpJSONValue([]any{
		"groups", scope, entry.generation, l.librariesKey(libraries), l.metricsKey(metrics),
		by, offset, limit, query, actressScope, group, stamp,
	})
	build := func() *OrderedMap {
		selected := append([]*OrderedMap{}, values...)
		if by == "actress" && actressScope == "all" {
			portraits, order, _ := l.portraits()
			selected = l.actressValues(values, portraits, order)
		}
		if group != "" {
			wanted := group
			if by == "series" {
				wanted = seriesPrefix(group)
			}
			filtered := []*OrderedMap{}
			if wanted != "" {
				for _, value := range selected {
					if value.String("key") == wanted {
						filtered = append(filtered, value)
					}
				}
			}
			selected = filtered
		}
		if query != "" {
			needle := pythonCasefold(query)
			filtered := []*OrderedMap{}
			for _, value := range selected {
				if strings.Contains(pythonCasefold(value.String("name")), needle) {
					filtered = append(filtered, value)
				}
			}
			selected = filtered
		}
		total := len(selected)
		start := clampOffset(offset, total, limit)
		if start > total {
			start = total
		}
		end := start + limit
		if end > total {
			end = total
		}
		groups := make([]any, 0, end-start)
		for _, value := range selected[start:end] {
			groups = append(groups, value)
		}
		warnings := make([]any, len(entry.errors))
		for i, message := range entry.errors {
			warnings[i] = message
		}
		return NewOrderedMap().
			Set("by", by).
			Set("groups", groups).
			Set("total", total).
			Set("offset", start).
			Set("limit", limit).
			Set("all", everything).
			Set("metrics", metricsOrEmpty(metrics)).
			Set("warnings", warnings).
			Set("libraries_available", len(libraries) > 0)
	}
	return l.groupResponse(key, build)
}
