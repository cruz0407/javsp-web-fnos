package fnosdb

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/fnos"
	"javsp-go/internal/tasks"
)

// TaskRepository is the A2 store surface poster film resolution needs
// (tasks.get_task -> tasks.list_tasks + task_store.catalog_detail). The A2
// *tasks.TaskStore satisfies it directly.
type TaskRepository interface {
	Record(ctx context.Context, id string, logs bool) (tasks.Task, error)
	CatalogDetail(ctx context.Context, filmID string) (map[string]any, error)
}

// guidPattern mirrors refresh._GUID (pins.pattern accepts both spellings).
var guidPattern = regexp.MustCompile(`^(?:[0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}|[0-9a-fA-F]{32})$`)

// imageExts mirrors runner.IMAGE_EXTS (unexported in A3's fnos package).
var imageExts = []string{".jpg", ".jpeg", ".png", ".webp", ".bmp"}

// manualMarker mirrors refresh.MANUAL_MARKER / cover_edit.MANUAL_MARKER.
const manualMarkerName = fnos.MANUAL_MARKER

// ResolveFilm mirrors refresh.resolve_film: one film by id, using the same
// catalog/task resolution as the film page. The media-server catalogue is not
// ported (phase A), so a media-* id always answers the Python "not found"
// branch instead of the "no local poster" branch.
func ResolveFilm(ctx context.Context, repo TaskRepository, taskID string) (map[string]any, *fnos.RefreshError) {
	trimmed := strings.TrimSpace(taskID)
	if trimmed == "" {
		return nil, &fnos.RefreshError{Message: "缺少影片标识。", Status: 400}
	}
	if strings.HasPrefix(trimmed, "media-") {
		return nil, &fnos.RefreshError{Message: "媒体库影片不存在或已取消绑定。", Status: 404}
	}
	if repo != nil {
		if record, err := repo.Record(ctx, trimmed, false); err == nil && record != nil {
			return map[string]any(record), nil
		}
		if detail, err := repo.CatalogDetail(ctx, trimmed); err == nil && detail != nil {
			return detail, nil
		}
	}
	return nil, &fnos.RefreshError{Message: "影片不存在。", Status: 404}
}

// pyStr mirrors Python str(value) for the scalar shapes JSON payloads carry.
func pyStr(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return v
	case bool:
		if v {
			return "True"
		}
		return "False"
	case int:
		return fmt.Sprintf("%d", v)
	case int64:
		return fmt.Sprintf("%d", v)
	case float64:
		return pyjson.FormatFloat(v)
	case pyjson.Number:
		return string(v)
	default:
		return fmt.Sprint(value)
	}
}

// pyOr mirrors `value or fallback`.
func pyOr(value any, fallback any) any {
	if pyjson.Truthy(value) {
		return value
	}
	return fallback
}

// mapOf mirrors `isinstance(value, dict) ? value : {}`.
func mapOf(value any) map[string]any {
	switch v := value.(type) {
	case map[string]any:
		if v == nil {
			return map[string]any{}
		}
		return v
	case *pyjson.OrderedMap:
		if v == nil {
			return map[string]any{}
		}
		out := map[string]any{}
		for _, key := range v.Keys() {
			item, _ := v.Get(key)
			out[key] = item
		}
		return out
	default:
		return map[string]any{}
	}
}

// folderFor mirrors refresh._folder_for.
func folderFor(task map[string]any) string {
	output := mapOf(pyOr(task["image_output"], map[string]any{}))
	progress := mapOf(pyOr(task["progress"], map[string]any{}))
	progressOutput := mapOf(pyOr(progress["output"], map[string]any{}))
	saveDir := strings.TrimSpace(pyStr(pyOr(output["save_dir"], pyOr(progressOutput["save_dir"], ""))))
	if saveDir != "" {
		return saveDir
	}
	target := strings.TrimSpace(pyStr(pyOr(task["input_directory"], "")))
	if target == "" {
		// Python Path("") is "." and is_dir() is true.
		return "."
	}
	if dirExists(target) {
		return target
	}
	return pyDirname(target)
}

// pyDirname mirrors pathlib.Path(x).parent for a POSIX-style string.
func pyDirname(path string) string {
	head, _ := posixSplit(strings.TrimRight(path, "/"))
	if head == "" {
		return "."
	}
	return head
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func manualMarker(folder string) bool {
	return fileExists(filepath.Join(folder, manualMarkerName))
}

// findLocalImage mirrors runner._find_local_image with names == None.
func findLocalImage(directory string, stems []string) string {
	for _, stem := range stems {
		for _, ext := range imageExts {
			candidate := filepath.Join(directory, stem+ext)
			if fileExists(candidate) {
				return candidate
			}
		}
	}
	return ""
}

// sourcePoster mirrors refresh._source_poster.
func sourcePoster(folder string) (string, *fnos.RefreshError) {
	source := findLocalImage(folder, []string{"poster", "cover"})
	if source == "" || !fileExists(source) {
		return "", &fnos.RefreshError{Message: "影片目录里没有可用的 poster/cover 图片，无法强刷。", Status: 400}
	}
	return source, nil
}

// posterConnection mirrors refresh._connection.
func posterConnection(settings fnos.BridgeSettings) (*fnos.TrimDB, *fnos.RefreshError) {
	if info, err := os.Stat(settings.TrimDB); err != nil || info.IsDir() {
		return nil, &fnos.RefreshError{Message: fmt.Sprintf(
			"飞牛影视数据库不存在：%s。请确认容器已把 /usr/local/apps/@appdata/trim.media/database 挂载到 /trim/db。",
			settings.TrimDB), Status: 503}
	}
	if settings.TrimImgDir == "" {
		return nil, &fnos.RefreshError{Message: "尚未配置飞牛影视图片目录。", Status: 503}
	}
	db, err := fnos.OpenTrimDB(fnos.TrimDBConfig{
		Path: settings.TrimDB, ImgRoot: settings.TrimImgDir, DryRun: false,
		Backup: settings.BackupDB, Proxy: settings.Proxy, DownloadImages: false,
		HTTPTimeout: settings.HTTPTimeout, MaxImgBytes: settings.MaxImgBytes,
		PathMap: settings.PathMap,
	})
	if err != nil {
		return nil, &fnos.RefreshError{Message: err.Error(), Status: 503}
	}
	if !db.HasColumn("item", "posters") {
		_ = db.Close()
		return nil, &fnos.RefreshError{Message: "飞牛影视数据库缺少 item.posters 字段，无法强刷封面。", Status: 503}
	}
	return db, nil
}

func clearGUID(guid string) (string, *fnos.RefreshError) {
	trimmed := strings.TrimSpace(guid)
	if !guidPattern.MatchString(trimmed) || len(trimmed) > 64 {
		return "", &fnos.RefreshError{Message: "飞牛条目标识无效，无法安全写入封面。", Status: 409}
	}
	return trimmed, nil
}

// playablePaths mirrors playback._playable_paths.
func playablePaths(task map[string]any, pathMap map[string]string) (map[string]bool, map[string]bool) {
	progress := mapOf(pyOr(task["progress"], map[string]any{}))
	output := mapOf(pyOr(progress["output"], map[string]any{}))
	organizer := mapOf(pyOr(task["file_organizer"], map[string]any{}))
	organized := stringList(pyOr(organizer["organized_files"], []any{}))
	inputs := stringList(pyOr(task["input_files"], []any{}))
	source := strings.TrimRight(strings.ReplaceAll(pyStr(pyOr(task["input_directory"], "")), "\\", "/"), "/")

	hostPath := func(value any) string {
		path := strings.ReplaceAll(pyStr(pyOr(value, "")), "\\", "/")
		if path == "" || !(strings.HasPrefix(path, "/") || drivePrefixRE.MatchString(path)) {
			return ""
		}
		return posixNormpath(fnos.ToHostPath(posixNormpath(path), pathMap))
	}
	mapFiles := func(files []string) map[string]bool {
		out := map[string]bool{}
		for _, file := range files {
			if mapped := hostPath(file); mapped != "" {
				out[mapped] = true
			}
		}
		return out
	}
	if len(organized) > 0 {
		paths := mapFiles(organized)
		folders := map[string]bool{}
		for path := range paths {
			folders[posixDirname(path)] = true
		}
		return paths, folders
	}
	isVideo := fnos.VideoExtensions[strings.ToLower(posixExt(source))]
	candidates := inputs
	if len(candidates) == 0 && isVideo {
		candidates = []string{source}
	}
	paths := mapFiles(candidates)
	if folder := hostPath(output["save_dir"]); folder != "" {
		// An older record can have an output directory but only pre-move file paths.
		filtered := map[string]bool{}
		for path := range paths {
			if posixDirname(path) == folder {
				filtered[path] = true
			}
		}
		return filtered, map[string]bool{folder: true}
	}
	if len(paths) > 0 {
		folders := map[string]bool{}
		for path := range paths {
			folders[posixDirname(path)] = true
		}
		return paths, folders
	}
	folders := map[string]bool{}
	if !isVideo {
		if folder := hostPath(source); folder != "" {
			folders[folder] = true
		}
	}
	return paths, folders
}

var drivePrefixRE = regexp.MustCompile(`^[A-Za-z]:/`)

// stringList mirrors a Python list of strings (non-list values become empty
// except a bare string, which Python iterates character-wise; we only ever see
// JSON lists here).
func stringList(value any) []string {
	switch v := value.(type) {
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			out = append(out, pyStr(item))
		}
		return out
	case []string:
		return append([]string{}, v...)
	case nil:
		return nil
	default:
		return nil
	}
}

// matchRow is the tracked fnOS item row (guid/path/title).
type matchRow struct {
	guid  string
	path  string
	title string
}

func toMatchRow(row map[string]any) *matchRow {
	if row == nil {
		return nil
	}
	return &matchRow{guid: pyStr(row["guid"]), path: pyStr(row["path"]), title: pyStr(row["title"])}
}

// uniqueMatch mirrors playback._unique_match for findGUID and refresh._unique
// for the direct path/folder lookups: the two call sites word an ambiguous
// match differently and only playback validates the identifier early.
func uniqueMatch(candidates []*matchRow, ambiguous string, validateGUID bool) (*matchRow, *fnos.RefreshError) {
	if len(candidates) == 0 {
		return nil, nil
	}
	if len(candidates) > 1 {
		return nil, &fnos.RefreshError{Message: ambiguous, Status: 409}
	}
	first := candidates[0]
	if validateGUID && !guidPattern.MatchString(first.guid) {
		return nil, &fnos.RefreshError{Message: "飞牛影视匹配条目缺少有效的播放标识。", Status: 409}
	}
	return first, nil
}

// findGUID mirrors playback._find_guid.
func findGUID(db *fnos.TrimDB, paths, folders map[string]bool, metadata map[string]any) (*matchRow, *fnos.RefreshError) {
	const playable = "SELECT guid, path, title FROM item WHERE type IN ('Movie', 'Episode')"
	if len(paths) > 0 {
		list := make([]string, 0, len(paths))
		for path := range paths {
			list = append(list, path)
		}
		sort.Strings(list)
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(list)), ",")
		args := make([]any, 0, len(list))
		for _, path := range list {
			args = append(args, path)
		}
		rows, err := db.QueryMaps(playable+" AND path IN ("+placeholders+") LIMIT 2", args...)
		if err != nil {
			return nil, &fnos.RefreshError{Message: "飞牛影视数据库读取失败：" + err.Error(), Status: 503}
		}
		candidates := make([]*matchRow, 0, len(rows))
		for _, row := range rows {
			candidates = append(candidates, toMatchRow(row))
		}
		match, matchErr := uniqueMatch(candidates, "飞牛影视找到多个匹配条目，无法确定播放入口。", true)
		if matchErr != nil || match != nil {
			return match, matchErr
		}
	}
	identifier := strings.TrimSpace(pyStr(pyOr(metadata["dvdid"], "")))
	var code *regexp.Regexp
	if identifier != "" {
		parts := splitIdentifier(identifier)
		escaped := make([]string, 0, len(parts))
		for _, part := range parts {
			escaped = append(escaped, regexp.QuoteMeta(part))
		}
		pattern := `(?i)(?<![a-z0-9])` + strings.Join(escaped, `[-_ ]?`) + `(?![a-z0-9])`
		compiled, err := regexp.Compile(pattern)
		if err == nil {
			code = compiled
		}
	}
	title := normalizeSpaceCasefold(pyStr(pyOr(metadata["title"], "")))
	if code == nil && title == "" {
		return nil, nil
	}
	candidates := []*matchRow{}
	folderList := make([]string, 0, len(folders))
	for folder := range folders {
		folderList = append(folderList, folder)
	}
	sort.Strings(folderList)
	for _, folder := range folderList {
		prefix := strings.TrimRight(folder, "/") + "/"
		// The adjacent ASCII character after '/' is '0', bounding the prefix range.
		upper := prefix[:len(prefix)-1] + "0"
		rows, err := db.QueryMaps(playable+" AND path >= ? AND path < ?", prefix, upper)
		if err != nil {
			continue
		}
		for _, row := range rows {
			match := toMatchRow(row)
			parent, filename := posixSplit(match.path)
			if parent != folder || filename == "" {
				continue
			}
			itemTitle := match.title
			stem := filename
			if ext := posixExt(filename); ext != "" {
				stem = filename[:len(filename)-len(ext)]
			}
			if (title != "" && normalizeSpaceCasefold(itemTitle) == title) ||
				(code != nil && (code.MatchString(stem) || code.MatchString(itemTitle))) {
				candidates = append(candidates, match)
				if len(candidates) > 1 {
					break
				}
			}
		}
		if len(candidates) > 1 {
			break
		}
	}
	return uniqueMatch(candidates, "飞牛影视找到多个匹配条目，无法确定播放入口。", true)
}

// splitIdentifier mirrors Python's re.split(r'[-_ ]+', identifier).
func splitIdentifier(identifier string) []string {
	out := []string{}
	current := strings.Builder{}
	separator := false
	for _, r := range identifier {
		if r == '-' || r == '_' || r == ' ' {
			if !separator {
				out = append(out, current.String())
				current.Reset()
				separator = true
			}
			continue
		}
		separator = false
		current.WriteRune(r)
	}
	out = append(out, current.String())
	return out
}

// normalizeSpaceCasefold mirrors `' '.join(text.split()).casefold()`.
func normalizeSpaceCasefold(text string) string {
	return strings.ToLower(strings.Join(strings.Fields(text), " "))
}

// matchFilm mirrors refresh._match.
func matchFilm(db *fnos.TrimDB, task map[string]any, folder string, settings fnos.BridgeSettings) (*matchRow, *fnos.RefreshError) {
	paths, folders := playablePaths(task, settings.PathMap)
	folders[db.ToHostPath(folder)] = true
	const selectQuery = "SELECT guid, path, title FROM item WHERE path = ? LIMIT 2"
	lookup := func(values map[string]bool) (*matchRow, *fnos.RefreshError) {
		list := make([]string, 0, len(values))
		for value := range values {
			list = append(list, value)
		}
		sort.Strings(list)
		for _, path := range list {
			rows, err := db.QueryMaps(selectQuery, path)
			if err != nil {
				return nil, &fnos.RefreshError{Message: "飞牛影视数据库读取失败：" + err.Error(), Status: 503}
			}
			candidates := make([]*matchRow, 0, len(rows))
			for _, row := range rows {
				candidates = append(candidates, toMatchRow(row))
			}
			match, matchErr := uniqueMatch(candidates, "飞牛影视找到多个匹配条目，无法确定要强刷哪一部。", false)
			if matchErr != nil {
				return nil, matchErr
			}
			if match != nil {
				return match, nil
			}
		}
		return nil, nil
	}
	if match, err := lookup(paths); err != nil || match != nil {
		return match, err
	}
	if match, err := lookup(folders); err != nil || match != nil {
		return match, err
	}
	progress := mapOf(pyOr(task["progress"], map[string]any{}))
	metadata := mapOf(pyOr(progress["metadata"], map[string]any{}))
	match, err := findGUID(db, paths, folders, metadata)
	if err != nil {
		return nil, err
	}
	if match == nil {
		return nil, &fnos.RefreshError{Message: "未在飞牛影视中找到对应影片，请检查路径映射及扫描状态。", Status: 404}
	}
	return match, nil
}

// rowsPosters mirrors refresh._rows: guid -> posters reference.
func rowsPosters(db *fnos.TrimDB, guids []string) (map[string]string, *fnos.RefreshError) {
	out := map[string]string{}
	if len(guids) == 0 {
		return out, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(guids)), ",")
	args := make([]any, 0, len(guids))
	for _, guid := range guids {
		args = append(args, guid)
	}
	rows, err := db.QueryMaps("SELECT guid, posters FROM item WHERE guid IN ("+placeholders+")", args...)
	if err != nil {
		return nil, &fnos.RefreshError{Message: "飞牛影视数据库读取失败：" + err.Error(), Status: 503}
	}
	for _, row := range rows {
		out[pyStr(row["guid"])] = pyStr(pyOr(row["posters"], ""))
	}
	return out, nil
}

// chainVersion mirrors refresh._chain_version: the deterministic per-guid file
// is version 0, -v<n> starts at 1.
func chainVersion(pattern *regexp.Regexp, relative string) int {
	match := pattern.FindStringSubmatch(relative)
	if match == nil {
		return 0
	}
	if len(match) > 1 && match[1] != "" {
		var version int
		if _, err := fmt.Sscan(match[1], &version); err == nil {
			return version
		}
	}
	return 0
}

// cacheDirs mirrors refresh._cache_dirs.
func cacheDirs() []string {
	configured := os.Getenv(fnos.CacheEnv)
	values := []string{}
	for _, item := range strings.Split(configured, string(os.PathListSeparator)) {
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			values = append(values, trimmed)
		}
	}
	values = append(values, fnos.DefaultCacheDirs...)
	out := []string{}
	seen := map[string]bool{}
	for _, item := range values {
		absolute, err := filepath.Abs(item)
		if err != nil {
			continue
		}
		if seen[absolute] {
			continue
		}
		seen[absolute] = true
		out = append(out, absolute)
	}
	return out
}

// cacheBoundary mirrors refresh._cache_boundary.
func cacheBoundary() *pyjson.OrderedMap {
	dirs := cacheDirs()
	checked := make([]any, 0, len(dirs))
	mounted := []string{}
	for _, path := range dirs {
		exists := dirIsDir(path)
		checked = append(checked, pyjson.NewOrderedMap().Set("path", path).Set("exists", exists))
		if exists {
			mounted = append(mounted, path)
		}
	}
	note := fmt.Sprintf("未挂载飞牛缩略图缓存目录（%s），没有读取或删除任何缓存；本次通过版本化文件名更换图片 URL，不声称缓存已失效。",
		joinOr(dirs, "或"))
	if len(mounted) > 0 {
		note = "已挂载飞牛缓存目录，将按条目标识定向清理派生缩略图。"
	}
	return pyjson.NewOrderedMap().
		Set("mounted", len(mounted) > 0).
		Set("checked", checked).
		Set("invalidated", 0).
		Set("files", []any{}).
		Set("supported", false).
		Set("note", note)
}

func dirIsDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func joinOr(items []string, sep string) string {
	if len(items) == 0 {
		return "无候选路径"
	}
	return strings.Join(items, sep)
}

// InspectPoster mirrors refresh.inspect: a read-only view of this film's fnOS
// poster reference and the thumbnail-cache boundary.
func InspectPoster(taskID string, task map[string]any, settings fnos.BridgeSettings) (any, *fnos.RefreshError) {
	folder := folderFor(task)
	if !dirExists(folder) {
		return nil, &fnos.RefreshError{Message: "影片目录不可访问：" + folder, Status: 409}
	}
	source, sourceErr := sourcePoster(folder)
	if sourceErr != nil {
		source = ""
	}
	db, dbErr := posterConnection(settings)
	if dbErr != nil {
		return nil, dbErr
	}
	defer func() { _ = db.Close() }()
	match, matchErr := matchFilm(db, task, folder, settings)
	if matchErr != nil {
		return nil, matchErr
	}
	guid, guidErr := clearGUID(match.guid)
	if guidErr != nil {
		return nil, guidErr
	}
	hostFolder := db.ToHostPath(folder)
	chain := fnos.PinPattern(guid, "poster")
	references, refErr := rowsPosters(db, []string{guid})
	if refErr != nil {
		return nil, refErr
	}
	current := references[guid]
	directory, err := db.FindDirectoryItem(hostFolder)
	if err != nil {
		return nil, &fnos.RefreshError{Message: "飞牛影视数据库读取失败：" + err.Error(), Status: 503}
	}
	if directory != nil && current == "" {
		directoryRows, dirErr := rowsPosters(db, []string{directory.GUID})
		if dirErr != nil {
			return nil, dirErr
		}
		current = directoryRows[directory.GUID]
	}
	version := chainVersion(chain, current)
	stored := fnos.PinEntryFor(guid, "poster")
	pinned := ""
	if value, ok := stored["rel"]; ok {
		pinned = pyStr(pyOr(value, ""))
	}
	pinnedVersion := 0
	if pinned != "" {
		pinnedVersion = chainVersion(chain, pinned)
	}
	target := fnos.TargetPath(settings.TrimImgDir, pinned)
	exists := pinned != "" && fileExists(target)
	reverted := pinned != "" && pinned != current && exists
	posterBytes := int64(0)
	if current != "" {
		if info, statErr := os.Stat(fnos.TargetPath(settings.TrimImgDir, current)); statErr == nil && !info.IsDir() {
			posterBytes = info.Size()
		}
	}
	sourceName := ""
	if source != "" {
		sourceName = filepath.Base(source)
	}
	return pyjson.NewOrderedMap().
		Set("task_id", taskID).
		Set("film", match.title).
		Set("guid", guid).
		Set("folder", folder).
		Set("source", sourceName).
		Set("manual", manualMarker(folder)).
		Set("poster", pyjson.NewOrderedMap().
			Set("rel", current).Set("version", version).Set("bytes", posterBytes)).
		Set("pin", pyjson.NewOrderedMap().
			Set("rel", pinned).Set("version", pinnedVersion).Set("file_exists", exists)).
		Set("reverted", reverted).
		Set("cache", cacheBoundary()).
		Set("can_refresh", true), nil
}

// RefreshPoster mirrors refresh.refresh: resolve the film, its folder and
// local poster, resolve the tracked fnOS row, then hand over to A3's exported
// fnos.RefreshPoster (lock, versioned WebP, read-back verified reference
// rewrite, cleanup, pin registry + sync-state stamp).
func RefreshPoster(taskID string, task map[string]any, settings fnos.BridgeSettings, log fnos.LogFn) (any, error) {
	folder := folderFor(task)
	if !dirExists(folder) {
		return nil, &fnos.RefreshError{Message: "影片目录不可访问：" + folder, Status: 409}
	}
	source, sourceErr := sourcePoster(folder)
	if sourceErr != nil {
		return nil, sourceErr
	}
	manual := manualMarker(folder)
	db, dbErr := posterConnection(settings)
	if dbErr != nil {
		return nil, dbErr
	}
	match, matchErr := matchFilm(db, task, folder, settings)
	if dbErr := db.Close(); dbErr != nil {
		_ = dbErr
	}
	if matchErr != nil {
		return nil, matchErr
	}
	if _, guidErr := clearGUID(match.guid); guidErr != nil {
		return nil, guidErr
	}
	return fnos.RefreshPoster(settings, fnos.RefreshMatch{GUID: match.guid, Path: match.path, Title: match.title},
		taskID, folder, source, manual, log)
}
