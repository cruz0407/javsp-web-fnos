package fnos

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"javsp-go/internal/imaging"
)

// VERSIONS_FILE alias (refresh.py exposes pins.VERSIONS_FILE).
const VERSIONS_FILE = VersionsFileName

// CacheEnv and DEFAULT_CACHE_DIRS mirror refresh.py.
const CacheEnv = "JAVSP_FNOS_TRIM_CACHE_DIR"

// DefaultCacheDirs is overridable in tests (Python patches refresh.DEFAULT_CACHE_DIRS).
var DefaultCacheDirs = []string{"/trim/cache"}

// MANUAL_MARKER is the manual-cover marker file (cover_edit.MANUAL_MARKER).
const MANUAL_MARKER = ".javsp-manual-cover.json"

var guidRe = regexp.MustCompile(`^(?:[0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}|[0-9a-fA-F]{32})$`)

// RefreshError is a user-readable failure; Status becomes the HTTP status.
type RefreshError struct {
	Message string
	Status  int
}

func (e *RefreshError) Error() string { return e.Message }

func refreshErr(message string, status int) *RefreshError {
	return &RefreshError{Message: message, Status: status}
}

// RefreshMatch identifies the tracked fnOS row.
type RefreshMatch struct {
	GUID  string
	Path  string
	Title string
}

func clearGUID(guid string) (string, error) {
	guid = strings.TrimSpace(guid)
	if !guidRe.MatchString(guid) || len(guid) > 64 {
		return "", refreshErr("飞牛条目标识无效，无法安全写入封面。", 409)
	}
	return guid, nil
}

func manualMarker(folder string) bool {
	info, err := os.Stat(filepath.Join(folder, MANUAL_MARKER))
	return err == nil && !info.IsDir()
}

func targetPath(imgRoot, relative string) string { return TargetPath(imgRoot, relative) }

// connection mirrors refresh._connection: validate trim db + image dir, open
// TrimDB, require item.posters.
func connection(settings BridgeSettings) (*TrimDB, error) {
	if _, err := os.Stat(settings.TrimDB); err != nil || dirExists(settings.TrimDB) {
		return nil, refreshErr(fmt.Sprintf(
			"飞牛影视数据库不存在：%s。请确认容器已把 /usr/local/apps/@appdata/trim.media/database 挂载到 /trim/db。",
			settings.TrimDB), 503)
	}
	if settings.TrimImgDir == "" {
		return nil, refreshErr("尚未配置飞牛影视图片目录。", 503)
	}
	db, err := OpenTrimDB(TrimDBConfig{
		Path: settings.TrimDB, ImgRoot: settings.TrimImgDir,
		DryRun: false, Backup: settings.BackupDB, Proxy: settings.Proxy,
		DownloadImages: false, HTTPTimeout: settings.HTTPTimeout, MaxImgBytes: settings.MaxImgBytes,
		PathMap: settings.PathMap,
	})
	if err != nil {
		return nil, refreshErr(err.Error(), 503)
	}
	if !db.HasColumn("item", "posters") {
		_ = db.Close()
		return nil, refreshErr("飞牛影视数据库缺少 item.posters 字段，无法强刷封面。", 503)
	}
	return db, nil
}

// ---------- cache boundary / purge ----------

func cacheDirs() []string {
	configured := os.Getenv(CacheEnv)
	values := []string{}
	for _, item := range strings.Split(configured, string(os.PathListSeparator)) {
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			values = append(values, trimmed)
		}
	}
	values = append(values, DefaultCacheDirs...)
	seen := map[string]bool{}
	out := []string{}
	for _, item := range values {
		abs := abspath(item)
		if seen[abs] {
			continue
		}
		seen[abs] = true
		out = append(out, abs)
	}
	return out
}

func cacheBoundary() map[string]any {
	checked := []map[string]any{}
	mounted := []string{}
	for _, path := range cacheDirs() {
		exists := dirExists(path)
		checked = append(checked, map[string]any{"path": path, "exists": exists})
		if exists {
			mounted = append(mounted, path)
		}
	}
	note := ""
	if len(mounted) > 0 {
		note = "已挂载飞牛缓存目录，将按条目标识定向清理派生缩略图。"
	} else {
		paths := []string{}
		for _, item := range checked {
			paths = append(paths, pythonStr(item["path"]))
		}
		note = fmt.Sprintf("未挂载飞牛缩略图缓存目录（%s），没有读取或删除任何缓存；本次通过版本化文件名更换图片 URL，不声称缓存已失效。",
			joinOr(paths, "或", "无候选路径"))
	}
	return map[string]any{
		"mounted": len(mounted) > 0, "checked": checked, "invalidated": 0,
		"files": []string{}, "supported": false, "note": note,
	}
}

func purgeCache(guids []string, oldRelative string) map[string]any {
	boundary := cacheBoundary()
	if !boolValue(boundary["mounted"]) {
		return boundary
	}
	needles := map[string]bool{}
	for _, guid := range guids {
		if guid != "" {
			needles[strings.ToLower(guid)] = true
		}
	}
	base := strings.TrimSuffix(filepath.Base(oldRelative), filepath.Ext(oldRelative))
	if base != "" {
		needles[strings.ToLower(base)] = true
	}
	deleted := []string{}
	errorsList := []string{}
	var walk func(root, current string, depth int)
	walk = func(root, current string, depth int) {
		entries, err := os.ReadDir(current)
		if err != nil {
			return
		}
		for _, entry := range entries {
			full := filepath.Join(current, entry.Name())
			if entry.Type()&os.ModeSymlink != 0 {
				continue
			}
			if entry.IsDir() {
				// Python clears dirs when depth >= 2 (root=0, child=1, grandchild=2).
				if depth < 2 {
					walk(root, full, depth+1)
				}
				continue
			}
			folded := strings.ToLower(entry.Name())
			matched := false
			for needle := range needles {
				if needle != "" && strings.Contains(folded, needle) {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
			info, err := os.Lstat(full)
			if err != nil || info.Mode()&os.ModeSymlink != 0 {
				continue
			}
			if err := os.Remove(full); err != nil {
				errorsList = append(errorsList, filepath.Base(full)+"："+err.Error())
				continue
			}
			if rel, err := filepath.Rel(root, full); err == nil {
				deleted = append(deleted, filepath.ToSlash(rel))
			}
		}
	}
	for _, item := range boundary["checked"].([]map[string]any) {
		if !boolValue(item["exists"]) {
			continue
		}
		walk(pythonStr(item["path"]), pythonStr(item["path"]), 0)
	}
	boundary["invalidated"] = len(deleted)
	filesList := deleted
	if len(filesList) > 20 {
		filesList = filesList[:20]
	}
	boundary["files"] = filesList
	boundary["supported"] = true
	if len(deleted) > 0 {
		boundary["note"] = fmt.Sprintf("已定向清理 %d 个属于该影片的缓存文件。", len(deleted))
	} else {
		boundary["note"] = "缓存目录已挂载，但没有找到属于该影片的文件；已改用版本化文件名。"
	}
	if len(errorsList) > 0 {
		if len(errorsList) > 10 {
			errorsList = errorsList[:10]
		}
		boundary["errors"] = errorsList
	}
	return boundary
}

func boolValue(value any) bool {
	switch v := value.(type) {
	case bool:
		return v
	case int:
		return v != 0
	case int64:
		return v != 0
	case float64:
		return v != 0
	}
	return false
}

// ---------- rows / targets ----------

func rowsPosters(db *TrimDB, guids []string) (map[string]string, error) {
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
		return nil, err
	}
	for _, row := range rows {
		out[pythonStr(row["guid"])] = pythonStr(row["posters"])
	}
	return out, nil
}

func uniqueStrings(items []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, item := range items {
		if seen[item] {
			continue
		}
		seen[item] = true
		out = append(out, item)
	}
	return out
}

func refreshTargets(db *TrimDB, filmGUID, hostFolder, oldRelative string, chain *regexp.Regexp) ([]string, map[string]string, []string, error) {
	candidates := []string{filmGUID}
	directory, err := db.FindDirectoryItem(hostFolder)
	if err != nil {
		return nil, nil, nil, err
	}
	if directory != nil {
		candidates = append(candidates, directory.GUID)
	}
	members, err := db.ItemsForDirectory(hostFolder)
	if err != nil {
		return nil, nil, nil, err
	}
	for _, member := range members {
		candidates = append(candidates, member.GUID)
	}
	candidates = uniqueStrings(candidates)
	// The Python implementation iterates the dict built from the SELECT rows,
	// i.e. database row order, so keep the query order for reference lists.
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(candidates)), ",")
	args := make([]any, 0, len(candidates))
	for _, guid := range candidates {
		args = append(args, guid)
	}
	rowList, err := db.QueryMaps("SELECT guid, posters FROM item WHERE guid IN ("+placeholders+")", args...)
	if err != nil {
		return nil, nil, nil, err
	}
	targets := []string{}
	kept := map[string]string{}
	for _, row := range rowList {
		guid := pythonStr(row["guid"])
		reference := pythonStr(row["posters"])
		if guid == filmGUID && reference != "" && !chain.MatchString(reference) {
			return nil, nil, nil, refreshErr(fmt.Sprintf(
				"飞牛条目当前使用的是外部/手动海报（%s），已停止覆盖；请先在飞牛影视恢复本地海报再强刷。",
				filepath.Base(reference)), 409)
		}
		if reference == "" || chain.MatchString(reference) || reference == oldRelative {
			targets = append(targets, guid)
		} else {
			kept[guid] = reference
		}
	}
	if oldRelative != "" {
		rows, err := db.QueryMaps("SELECT guid FROM item WHERE posters = ?", oldRelative)
		if err != nil {
			return nil, nil, nil, err
		}
		for _, row := range rows {
			guid := pythonStr(row["guid"])
			if !containsString(targets, guid) {
				if _, isKept := kept[guid]; !isKept {
					targets = append(targets, guid)
				}
			}
		}
	}
	return targets, kept, candidates, nil
}

func containsString(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}

// applyReferences mirrors refresh._apply_references: point every listed row at
// the new file, read back the reference count inside the transaction, and fail
// (rolling back) when it does not match exactly.
func applyReferences(db *TrimDB, targets []string, relative string, width, height int) ([]string, error) {
	now := nowMillis()
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(targets)), ",")
	args := make([]any, 0, len(targets))
	for _, target := range targets {
		args = append(args, target)
	}
	rows, err := db.QueryMaps("SELECT guid, posters FROM item WHERE guid IN ("+placeholders+")", args...)
	if err != nil {
		return nil, err
	}
	before := map[string]string{}
	for _, row := range rows {
		before[pythonStr(row["guid"])] = pythonStr(row["posters"])
	}
	updated := []string{}
	for _, target := range targets {
		if _, ok := before[target]; !ok {
			continue
		}
		_, err := db.ExecResult(
			"UPDATE item SET posters = ?, poster_width = ?, poster_height = ?, "+
				"poster_type = 0, poster_height_width_try = 0, update_time = ? WHERE guid = ?",
			relative, width, height, now, target)
		if err != nil {
			return nil, err
		}
		updated = append(updated, target)
	}
	readArgs := make([]any, 0, len(targets)+1)
	for _, target := range targets {
		readArgs = append(readArgs, target)
	}
	readArgs = append(readArgs, relative)
	storedRows, err := db.QueryInt(
		"SELECT COUNT(*) FROM item WHERE guid IN ("+placeholders+") AND posters = ?", readArgs...)
	if err != nil {
		return nil, err
	}
	if int(storedRows) != len(updated) || len(updated) == 0 {
		return nil, refreshErr("飞牛数据库封面引用校验失败，已回滚。", 500)
	}
	return updated, nil
}

// encodeWebPMirror mirrors refresh._encode_webp: encode source to a temp file
// in the target folder, atomically replace the target, chmod 0644, and return
// width, height, byte size, sha256 hex.
func encodeWebPMirror(source, target string) (int, int, int, string, error) {
	folder := filepath.Dir(target)
	if err := os.MkdirAll(folder, 0o755); err != nil {
		return 0, 0, 0, "", err
	}
	tmp, err := os.CreateTemp(folder, ".poster-*.tmp")
	if err != nil {
		return 0, 0, 0, "", err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	img, err := imaging.DecodeFile(source)
	if err != nil {
		cleanup()
		return 0, 0, 0, "", err
	}
	rgb := imaging.ToRGB(img)
	width, height := img.Bounds().Dx(), img.Bounds().Dy()
	data, err := imaging.EncodeWebP(rgb, imaging.ArtworkWebPOptions)
	if err != nil {
		cleanup()
		return 0, 0, 0, "", err
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return 0, 0, 0, "", err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return 0, 0, 0, "", err
	}
	if err := os.Rename(tmpName, target); err != nil {
		_ = os.Remove(tmpName)
		return 0, 0, 0, "", err
	}
	_ = os.Chmod(target, 0o644)
	sum := sha256.Sum256(data)
	return width, height, len(data), hex.EncodeToString(sum[:]), nil
}

// cleanupVersions mirrors refresh._cleanup_versions: delete only this film's
// unreferenced version files after the commit.
func cleanupVersions(db *TrimDB, settings BridgeSettings, chain *regexp.Regexp, keep string) bool {
	folder := filepath.Dir(targetPath(settings.TrimImgDir, keep))
	entries, err := os.ReadDir(folder)
	if err != nil {
		return false
	}
	root := abspath(settings.TrimImgDir)
	removed := false
	for _, entry := range entries {
		candidate := filepath.Join(folder, entry.Name())
		relative, err := relativeFromRoot(root, abspath(candidate))
		if err != nil {
			continue
		}
		if relative == keep || !chain.MatchString(relative) {
			continue
		}
		referenced, err := db.QueryInt("SELECT COUNT(*) FROM item WHERE posters = ?", relative)
		if err == nil && referenced > 0 {
			continue
		}
		if err := os.Remove(candidate); err == nil {
			removed = true
		}
	}
	return removed
}

func relativeFromRoot(root, target string) (string, error) {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return "", err
	}
	slash := filepath.ToSlash(rel)
	if strings.HasPrefix(slash, "..") {
		return "", fmt.Errorf("outside root")
	}
	return "/" + slash, nil
}

func adoptStamp(settings BridgeSettings, filmGUID, folder, relative string, width, height int,
	sourceHash, source string, references []string) int {
	srcMarker, ok := markerList(source)
	if !ok {
		return 0
	}
	tgtMarker, ok := markerList(targetPath(settings.TrimImgDir, relative))
	if !ok {
		return 0
	}
	version := 0
	if parsed, ok := PinVersionOf(filmGUID, "poster", relative); ok {
		version = parsed
	}
	stamp := map[string]any{
		"rel": relative, "w": width, "h": height, "src": srcMarker,
		"hash": sourceHash, "ver": fmt.Sprintf("%d", version), "tgt": tgtMarker,
		"refs": references,
	}
	folderKey := PathKey(folder)
	state := &State{Path: StatePath()}
	entries, err := state.Entries()
	if err != nil {
		return 0
	}
	updated := 0
	for _, entry := range entries {
		if entry.ItemGUID != filmGUID {
			nfo := entry.NFOPath
			dir := filepath.Dir(strings.ReplaceAll(nfo, "\\", "/"))
			if PathKey(dir) != folderKey {
				continue
			}
		}
		artwork := storedArtwork(entry)
		artwork["poster"] = stamp
		encoded, err := marshalCompactSorted(artwork)
		if err != nil {
			continue
		}
		if err := state.UpdateEntryArtwork(entry.Key, string(encoded)); err == nil {
			updated++
		}
	}
	return updated
}

// ---------- locked refresh ----------

func refreshLocked(db *TrimDB, settings BridgeSettings, taskID string, match RefreshMatch,
	folder, source string, manual bool, log LogFn) (map[string]any, error) {
	guid, err := clearGUID(match.GUID)
	if err != nil {
		return nil, err
	}
	hostFolder := db.ToHostPath(folder)
	chain := PinPattern(guid, "poster")
	baseRows, err := rowsPosters(db, []string{guid})
	if err != nil {
		return nil, err
	}
	oldRelative := baseRows[guid]
	directory, err := db.FindDirectoryItem(hostFolder)
	if err != nil {
		return nil, err
	}
	directoryGUID := ""
	if directory != nil {
		directoryGUID = directory.GUID
	}
	if oldRelative == "" && directoryGUID != "" {
		dirRows, err := rowsPosters(db, []string{directoryGUID})
		if err != nil {
			return nil, err
		}
		oldRelative = dirRows[directoryGUID]
		if oldRelative != "" && !chain.MatchString(oldRelative) {
			return nil, refreshErr(fmt.Sprintf(
				"飞牛目录条目当前使用的是外部/手动海报（%s），已停止覆盖；请先在飞牛影视恢复本地海报再强刷。",
				filepath.Base(oldRelative)), 409)
		}
	}
	targets, kept, _, err := refreshTargets(db, guid, hostFolder, oldRelative, chain)
	if err != nil {
		return nil, err
	}
	if len(targets) == 0 {
		return nil, refreshErr("没有可更新的飞牛条目引用。", 409)
	}
	stored := PinEntryFor(guid, "poster")
	currentVersions := []int{}
	targetRows, err := rowsPosters(db, targets)
	if err != nil {
		return nil, err
	}
	for _, target := range targets {
		if version, ok := PinVersionOf(guid, "poster", targetRows[target]); ok && version != 0 {
			currentVersions = append(currentVersions, version)
		}
	}
	if mapString(stored, "rel") != "" {
		if version, ok := PinVersionOf(guid, "poster", mapString(stored, "rel")); ok {
			currentVersions = append(currentVersions, version)
		} else {
			currentVersions = append(currentVersions, 0)
		}
	}
	floor := 0
	for _, version := range currentVersions {
		if version > floor {
			floor = version
		}
	}
	version := PinNextVersion(guid, "poster", floor)
	relative := PinRelative(guid, "poster", version)
	target := targetPath(settings.TrimImgDir, relative)
	if _, err := os.Stat(target); err == nil {
		return nil, refreshErr("目标版本文件已存在，请重试。", 409)
	}
	width, height, size, digest, err := encodeWebPMirror(source, target)
	if err != nil {
		return nil, err
	}
	sourceHash := fileDigest(source)
	oldPath := ""
	if oldRelative != "" {
		oldPath = targetPath(settings.TrimImgDir, oldRelative)
	}
	previous := map[string]any{}
	if oldRelative != "" && fileExists(oldPath) {
		if info, err := os.Stat(oldPath); err == nil {
			previous = map[string]any{"rel": oldRelative, "bytes": info.Size()}
		} else {
			previous = map[string]any{"rel": oldRelative, "bytes": 0}
		}
	}
	var updated []string
	txErr := db.WithImmediateTx(func() error {
		var applyErr error
		updated, applyErr = applyReferences(db, targets, relative, width, height)
		return applyErr
	})
	if txErr != nil {
		_ = os.Remove(target)
		return nil, txErr
	}
	// Committed: the new file is live. Only now may unreferenced versions go.
	removedOld := cleanupVersions(db, settings, chain, relative)
	stamped := adoptStamp(settings, guid, folder, relative, width, height, sourceHash, source, updated)
	_ = PinsRemember(guid, "poster", map[string]any{
		"rel": relative, "version": version, "sha256": digest,
		"source_sha256": sourceHash, "bytes": size, "width": width, "height": height,
		"source": filepath.Base(source), "manual": manual, "references": updated,
		"previous": previous, "updated_at": int(time.Now().Unix()),
	})
	cache := purgeCache(updated, oldRelative)
	mechanism := "versioned_path"
	if mapInt(cache, "invalidated") > 0 {
		mechanism = "targeted_cache+versioned_path"
	}
	cacheDesc := "未挂载"
	if count := mapInt(cache, "invalidated"); count > 0 {
		cacheDesc = fmt.Sprintf("清理 %d 个", count)
	}
	if log != nil {
		title := match.Title
		if title == "" {
			title = taskID
		}
		log(fmt.Sprintf("[INFO] 飞牛封面强刷：%s → %s（%d 引用，%d 字节，缓存%s）",
			title, relative, len(updated), size, cacheDesc))
	}
	boundary := []string{
		"只改这部影片引用的飞牛封面路径；本地 poster/cover 与人工封面标记未改动。",
		"提交后旧图片仅在没有任何 item 行引用时删除。",
	}
	if !boolValue(cache["mounted"]) {
		boundary = append(boundary, "未挂载飞牛缩略图缓存目录：本次没有读取或删除缓存，无法证明 400px 派生图已失效。")
	}
	return map[string]any{
		"ok": true, "task_id": taskID, "film": match.Title, "guid": guid,
		"mechanism": mechanism,
		"poster": map[string]any{
			"rel": relative, "version": version, "width": width, "height": height,
			"bytes": size, "sha256": digest, "url_changed": relative != oldRelative,
		},
		"previous": previous, "references": updated, "skipped": kept,
		"manual": manual, "old_file_removed": removedOld,
		"sync_state_updated": stamped, "cache": cache, "boundary": boundary,
	}, nil
}

// RefreshPoster is the force-refresh entry point for one film (the API layer
// resolves the film and calls this): takes the version lock, encodes a new
// versioned WebP, rewrites references with read-bound verification, cleans up,
// and records the new version in the sync state + pin registry.
func RefreshPoster(settings BridgeSettings, match RefreshMatch, taskID, folder, source string,
	manual bool, log LogFn) (map[string]any, error) {
	if !dirExists(folder) {
		return nil, refreshErr("影片目录不可访问："+folder, 409)
	}
	db, err := connection(settings)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	guid, err := clearGUID(match.GUID)
	if err != nil {
		return nil, err
	}
	lock := FilmLock(guid)
	lock.Lock()
	defer lock.Unlock()
	return refreshLocked(db, settings, taskID, match, folder, source, manual, log)
}

// JSONMarshalCompact is exposed for the API layer to serialize refresh results
// with the same compact shape Python produced.
func JSONMarshalCompact(value any) ([]byte, error) {
	return json.Marshal(value)
}
