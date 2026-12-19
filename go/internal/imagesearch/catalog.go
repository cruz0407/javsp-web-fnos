package imagesearch

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Image suffixes / video extensions mirror image_search_catalog.py and
// scrape_status.VIDEO_EXTENSIONS.
var imageSuffixes = map[string]bool{".jpg": true, ".jpeg": true, ".png": true, ".webp": true}

var videoExtensions = map[string]bool{
	".3gp": true, ".avi": true, ".f4v": true, ".flv": true, ".iso": true, ".m2ts": true,
	".m4v": true, ".mkv": true, ".mov": true, ".mp4": true, ".mpeg": true, ".rm": true,
	".rmvb": true, ".ts": true, ".vob": true, ".webm": true, ".wmv": true, ".strm": true,
	".mpg": true,
}

func suffixLower(name string) string {
	idx := strings.LastIndex(name, ".")
	if idx <= 0 {
		return ""
	}
	return strings.ToLower(name[idx:])
}

func stemLower(name string) string {
	idx := strings.LastIndex(name, ".")
	if idx <= 0 {
		return strings.ToLower(name)
	}
	return strings.ToLower(name[:idx])
}

func internalMediaPath(path string) bool {
	for _, part := range strings.FieldsFunc(filepath.ToSlash(path), func(r rune) bool { return r == '/' }) {
		if strings.HasPrefix(part, ".javsp-txn-") || strings.HasPrefix(part, ".javsp-backup-") {
			return true
		}
	}
	return false
}

func movieFileKey(path string) string {
	base := filepath.Base(path)
	stem := base
	if idx := strings.LastIndex(base, "."); idx > 0 {
		stem = base[:idx]
	}
	lower := strings.ToLower(stem)
	i := len(lower)
	j := i
	for j > 0 && lower[j-1] >= '0' && lower[j-1] <= '9' {
		j--
	}
	if j == i {
		return lower
	}
	k := j
	for k > 0 && (lower[k-1] == ' ' || lower[k-1] == '.' || lower[k-1] == '_' || lower[k-1] == '-') {
		k--
	}
	for _, tag := range []string{"part", "pt", "cd", "p"} {
		t := len(tag)
		if k >= t && lower[k-t:k] == tag {
			m := k - t
			if m > 0 && (lower[m-1] == ' ' || lower[m-1] == '.' || lower[m-1] == '_' || lower[m-1] == '-') {
				for m > 0 && (lower[m-1] == ' ' || lower[m-1] == '.' || lower[m-1] == '_' || lower[m-1] == '-') {
					m--
				}
				return lower[:m]
			}
		}
	}
	return lower
}

// imageIndexFilm mirrors image_search_catalog.Film.
type imageIndexFilm struct {
	ID        string
	Title     string
	Code      string
	Videos    []string
	Explicit  [][2]string
	Overrides map[string]bool
	Revision  [32]byte
}

func mapOf(value any) map[string]any {
	switch t := value.(type) {
	case map[string]any:
		return t
	}
	return nil
}

func listOf(value any) []any {
	if list, ok := value.([]any); ok {
		return list
	}
	return nil
}

func strOf(value any) string {
	if value == nil {
		return ""
	}
	if s, ok := value.(string); ok {
		return s
	}
	return fmt.Sprint(value)
}

func stringsOf(value any) []string {
	var out []string
	for _, item := range listOf(value) {
		if item != nil {
			out = append(out, strOf(item))
		}
	}
	return out
}

func truthy(value any) bool {
	switch t := value.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != ""
	case []any:
		return len(t) > 0
	case map[string]any:
		return len(t) > 0
	}
	return true
}

// filmFromRow mirrors Film.from_row(summary, payload).
func filmFromRow(filmID string, summary, payload map[string]any) *imageIndexFilm {
	if summary == nil {
		summary = map[string]any{}
	}
	if payload == nil {
		payload = map[string]any{}
	}
	organizer := mapOf(payload["file_organizer"])
	var candidatePaths []string
	if organizer != nil {
		for _, value := range stringsOf(organizer["organized_files"]) {
			candidatePaths = append(candidatePaths, value)
		}
	}
	if len(candidatePaths) == 0 {
		for _, value := range stringsOf(payload["input_files"]) {
			candidatePaths = append(candidatePaths, value)
		}
	}
	if len(candidatePaths) == 0 {
		if value := strOf(payload["input_directory"]); value != "" {
			candidatePaths = []string{value}
		}
	}
	var videos []string
	seenVideos := map[string]bool{}
	for _, value := range candidatePaths {
		if value == "" || !filepath.IsAbs(value) || !videoExtensions[suffixLower(value)] || internalMediaPath(value) {
			continue
		}
		if seenVideos[value] {
			continue
		}
		seenVideos[value] = true
		videos = append(videos, value)
	}
	progress := mapOf(summary["progress"])
	var metadata map[string]any
	var output map[string]any
	if progress != nil {
		metadata = mapOf(progress["metadata"])
		output = mapOf(progress["output"])
	}
	if metadata == nil {
		metadata = map[string]any{}
	}
	mergedOutput := map[string]any{}
	for k, v := range output {
		mergedOutput[k] = v
	}
	if payloadOutput := mapOf(payload["image_output"]); payloadOutput != nil {
		for k, v := range payloadOutput {
			mergedOutput[k] = v
		}
	}
	override := mapOf(payload["artwork_override"])
	if override == nil {
		override = map[string]any{}
	}
	var explicit [][2]string
	for _, pair := range [][2]string{{"cover", "poster_file"}, {"fanart", "fanart_file"}} {
		kind, field := pair[0], pair[1]
		var values []any
		if raw, has := override[kind]; has {
			values = listOf(raw)
		} else {
			values = []any{mergedOutput[field]}
		}
		for _, raw := range values {
			value := strOf(raw)
			if value != "" && filepath.IsAbs(value) {
				explicit = append(explicit, [2]string{kind, value})
			}
		}
	}
	revisionPayload := []any{
		stringSliceToAny(videos),
		explicitPairsToAny(explicit),
		sortedMapKeys(override),
	}
	sum := sha256.Sum256([]byte(canonicalJSON(revisionPayload)))
	title := strOf(metadata["title"])
	if title == "" {
		title = strOf(summary["title"])
	}
	if title == "" {
		title = "未命名影片"
	}
	return &imageIndexFilm{
		ID: filmID, Title: title, Code: strOf(metadata["dvdid"]),
		Videos: videos, Explicit: explicit, Overrides: mapKeys(override), Revision: sum,
	}
}

func mapKeys(m map[string]any) map[string]bool {
	out := map[string]bool{}
	for key := range m {
		out[key] = true
	}
	return out
}

func sortedMapKeys(m map[string]any) []any {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sortStrings(keys)
	out := make([]any, len(keys))
	for i, key := range keys {
		out[i] = key
	}
	return out
}

func stringSliceToAny(values []string) []any {
	out := make([]any, len(values))
	for i, value := range values {
		out[i] = value
	}
	return out
}

func explicitPairsToAny(pairs [][2]string) []any {
	out := make([]any, len(pairs))
	for i, pair := range pairs {
		out[i] = []any{pair[0], pair[1]}
	}
	return out
}

func canonicalJSON(value any) string {
	switch t := value.(type) {
	case nil:
		return "null"
	case bool:
		if t {
			return "true"
		}
		return "false"
	case string:
		return jsonQuote(t)
	case []any:
		parts := make([]string, len(t))
		for i, item := range t {
			parts[i] = canonicalJSON(item)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case map[string]any:
		keys := make([]string, 0, len(t))
		for key := range t {
			keys = append(keys, key)
		}
		sortStrings(keys)
		parts := make([]string, 0, len(keys))
		for _, key := range keys {
			parts = append(parts, jsonQuote(key)+": "+canonicalJSON(t[key]))
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
	return jsonQuote(fmt.Sprint(value))
}

func jsonQuote(text string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range text {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				fmt.Fprintf(&b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

func sortStrings(values []string) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}

func fileStamp(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("不是普通文件")
	}
	if linfo, err := os.Lstat(path); err == nil && linfo.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("不是普通文件")
	}
	mtimeNs, ctimeNs, dev, ino := fileTimes(info)
	return fmt.Sprintf("%d:%d:%d:%d:%d", mtimeNs, ctimeNs, info.Size(), dev, ino), nil
}

func isSymlink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

func localArtwork(path, root string) bool {
	if !imageSuffixes[suffixLower(path)] || isSymlink(path) {
		return false
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	parent := filepath.Dir(path)
	if parent == root {
		return true
	}
	grand := filepath.Dir(parent)
	return grand == root && strings.ToLower(filepath.Base(parent)) == "extrafanart" && !isSymlink(parent)
}

// dirEntryInfo is one directory entry with its lstat-backed metadata sampled
// once. Python's os.scandir DirEntry caches the stat result per entry; Go's
// entry.Info() calls lstat on every invocation, so artwork() caches it here
// instead of stat'ing every sibling two or three times (previous behaviour
// was 2-3 lstats per entry on FUSE).
type dirEntryInfo struct {
	name    string
	isDir   bool
	symlink bool
}

// readDirInfos lists a directory and samples each entry's metadata once.
// Entries whose stat fails are kept with isDir=false/symlink=false only when
// the caller previously skipped them; they are omitted here because every
// consumer in artwork() skipped stat errors.
func readDirInfos(root string) []dirEntryInfo {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	infos := make([]dirEntryInfo, 0, len(entries))
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			continue
		}
		infos = append(infos, dirEntryInfo{
			name:    entry.Name(),
			isDir:   info.IsDir(),
			symlink: info.Mode()&os.ModeSymlink != 0,
		})
	}
	return infos
}

// artwork mirrors image_search_catalog.Film.artwork(video).
func (f *imageIndexFilm) artwork(video, dataDir string) map[string]string {
	root := filepath.Dir(video)
	if root == filepath.Dir(root) {
		return map[string]string{}
	}
	entries := readDirInfos(root)
	if entries == nil {
		return map[string]string{}
	}
	videos := map[string]bool{}
	for _, entry := range entries {
		if entry.isDir {
			continue
		}
		if videoExtensions[suffixLower(entry.name)] {
			videos[movieFileKey(entry.name)] = true
		}
	}
	videoKey := movieFileKey(filepath.Base(video))
	isolated := len(videos) == 1 && videos[videoKey]
	stems := map[string]bool{stemLower(filepath.Base(video)): true, videoKey: true}
	named := map[string]string{}
	for stem := range stems {
		named[stem+"-poster"] = "cover"
		named[stem+"-cover"] = "cover"
		named[stem+"-fanart"] = "fanart"
		named[stem+"-thumb"] = "fanart"
	}
	generic := map[string]string{}
	if isolated {
		generic = map[string]string{"poster": "cover", "cover": "cover", "fanart": "fanart", "thumb": "fanart"}
	}
	paths := map[string]string{}
	local := map[string]bool{}
	for _, entry := range entries {
		name := entry.name
		if entry.isDir || entry.symlink || !imageSuffixes[suffixLower(name)] {
			continue
		}
		local[name] = true
		stem := stemLower(name)
		kind := named[stem]
		if kind == "" {
			kind = generic[stem]
		}
		if kind != "" && !f.Overrides[kind] {
			paths[filepath.Join(root, name)] = kind
		}
	}
	for _, pair := range f.Explicit {
		kind, path := pair[0], pair[1]
		if !(isolated || named[stemLower(filepath.Base(path))] == kind) {
			continue
		}
		if filepath.Dir(path) == root {
			if local[filepath.Base(path)] {
				paths[path] = kind
			}
		} else if localArtwork(path, root) {
			paths[path] = kind
		}
	}
	if !f.Overrides["fanart"] && isolated {
		gallery := filepath.Join(root, "extrafanart")
		if !isSymlink(gallery) {
			for _, entry := range readDirInfos(gallery) {
				if entry.isDir || entry.symlink || !imageSuffixes[suffixLower(entry.name)] {
					continue
				}
				paths[filepath.Join(gallery, entry.name)] = "fanart"
			}
		}
	}
	if !f.Overrides["cover"] && f.ID != "" && filepath.Base(f.ID) == f.ID {
		covers := filepath.Join(dataDir, "task-covers")
		fallback := filepath.Join(covers, f.ID+".jpg")
		if !isSymlink(covers) && localArtwork(fallback, covers) {
			paths[fallback] = "cover"
		}
	}
	return paths
}

func hexDigest(sum [32]byte) string { return hex.EncodeToString(sum[:]) }

func sha256HexText(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}
