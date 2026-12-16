package fnos

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"javsp-go/internal/imaging"
)

// Audit constants (fnos_bridge/audit.py).
const (
	AUDIT_FILE                  = "fnos_thumb_audit.json"
	AUDIT_BATCH_LIMIT           = 8
	MAX_REFRESH_ATTEMPTS        = 3
	FRESH_MAE                   = imaging.FreshMAE
	STALE_MAE                   = imaging.StaleMAE
	COMPARE_SIDE                = imaging.CompareSide
	CACHE_MAX_DEPTH             = 3
	CONCURRENT_SKIP_ROW_REASON  = "无法检测：并发跳过（等待影片锁期间封面引用已被其他任务更新）"
	CONCURRENT_SKIP_FILE_REASON = "无法检测：并发跳过（展示图缓存已在扫描后被其他任务清理）"
	CACHE_CONFIG_HINT           = "配置提示：请只读挂载飞牛缩略图缓存目录（/vol2/trim.media/cache/img -> /trim/cache:ro），" +
		"或设置环境变量 JAVSP_FNOS_TRIM_CACHE_DIR 指向该缓存目录后重新巡检。"
)

var displayExts = map[string]bool{".webp": true, ".jpg": true, ".jpeg": true, ".png": true, ".bmp": true}

var displayNameRe = regexp.MustCompile(`(?i)^(.+?\.(?:webp|jpe?g|png|bmp))(?:\.(\d+)(?:\..*)?)?$`)

var nonPosterPrefixes = []string{"fanart-", "act-"}

var auditStateMu sync.Mutex

// AuditPath is DATA_DIR/fnos_thumb_audit.json.
func AuditPath() string { return dataPath(AUDIT_FILE) }

// ---------- state file ----------

type auditFailure struct {
	Attempts    int     `json:"attempts"`
	Error       string  `json:"error"`
	Fingerprint string  `json:"fingerprint,omitempty"`
	UpdatedAt   float64 `json:"updated_at,omitempty"`
}

type auditState struct {
	Version  int                      `json:"version"`
	Cursor   string                   `json:"cursor"`
	Failures map[string]*auditFailure `json:"failures"`
}

func emptyAuditState() *auditState {
	return &auditState{Version: 1, Cursor: "", Failures: map[string]*auditFailure{}}
}

func loadAuditState() *auditState {
	data, err := os.ReadFile(AuditPath())
	if err != nil {
		return emptyAuditState()
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return emptyAuditState()
	}
	state := emptyAuditState()
	if cursor, ok := raw["cursor"].(string); ok {
		state.Cursor = cursor
	}
	if failures, ok := raw["failures"].(map[string]any); ok {
		for guid, value := range failures {
			if item, ok := value.(map[string]any); ok {
				state.Failures[guid] = &auditFailure{
					Attempts:    intValue(item["attempts"]),
					Error:       pythonStr(item["error"]),
					Fingerprint: mapString(item, "fingerprint"),
					UpdatedAt:   floatValue(item["updated_at"]),
				}
			}
		}
	}
	return state
}

func saveAuditState(state *auditState) error {
	payload, err := marshalIndentSorted(state)
	if err != nil {
		return err
	}
	if err := ensureParent(AuditPath()); err != nil {
		return err
	}
	return writeFileAtomic0600(AuditPath(), payload)
}

func mergeAuditState(cursor *string, failureUpdates map[string]*auditFailure, clearFailures map[string]bool) {
	auditStateMu.Lock()
	defer auditStateMu.Unlock()
	current := loadAuditState()
	changed := false
	if cursor != nil && current.Cursor != *cursor {
		current.Cursor = *cursor
		changed = true
	}
	for guid, value := range failureUpdates {
		if value == nil {
			if _, ok := current.Failures[guid]; ok {
				delete(current.Failures, guid)
				changed = true
			}
			continue
		}
		current.Failures[guid] = value
		changed = true
	}
	for guid := range clearFailures {
		if _, ok := current.Failures[guid]; ok {
			delete(current.Failures, guid)
			changed = true
		}
	}
	if changed {
		_ = saveAuditState(current)
	}
}

func floatValue(value any) float64 {
	if number, ok := asNumber(value); ok {
		return number
	}
	return 0
}

// ---------- cache boundary & discovery ----------

// AuditCacheBoundary mirrors audit.cache_boundary.
func auditCacheBoundary() map[string]any {
	dirs := cacheDirs()
	checked := []map[string]any{}
	probeErrors := []map[string]any{}
	for _, path := range dirs {
		item := map[string]any{"path": path, "exists": dirExists(path)}
		if boolValue(item["exists"]) {
			if _, err := os.ReadDir(path); err != nil {
				item["readable"] = false
				message := err.Error()
				if os.IsPermission(err) {
					message = "权限不足：" + message
				}
				item["error"] = message
				probeErrors = append(probeErrors, map[string]any{"path": path, "error": message})
			} else {
				item["readable"] = true
			}
		}
		checked = append(checked, item)
	}
	mounted := []string{}
	unreadable := false
	for _, item := range checked {
		if boolValue(item["exists"]) {
			mounted = append(mounted, pythonStr(item["path"]))
			if readable, ok := item["readable"]; ok && !boolValue(readable) {
				unreadable = true
			}
		}
	}
	note := ""
	if len(mounted) == 0 {
		paths := []string{}
		for _, item := range checked {
			paths = append(paths, pythonStr(item["path"]))
		}
		note = fmt.Sprintf("未挂载飞牛缩略图缓存目录（%s），无法检测 400px 展示图，未读取或删除任何缓存。%s",
			joinOr(paths, "或", "无候选路径"), CACHE_CONFIG_HINT)
	} else if unreadable {
		msgs := []string{}
		for index, item := range probeErrors {
			if index >= 3 {
				break
			}
			msgs = append(msgs, pythonStr(item["error"]))
		}
		note = "飞牛缩略图缓存目录不可读：" + joinOr(msgs, "；", "") + "；无法检测 400px 展示图。" + CACHE_CONFIG_HINT
	} else {
		note = "已挂载飞牛展示图缓存目录，可按需解码比对 400px 展示图。"
	}
	hint := ""
	if len(mounted) == 0 || unreadable {
		hint = CACHE_CONFIG_HINT
	}
	errorList := probeErrors
	if len(errorList) > 10 {
		errorList = errorList[:10]
	}
	return map[string]any{
		"mounted": len(mounted) > 0, "checked": checked, "files": 0,
		"errors": errorList, "unreadable": unreadable, "config_hint": hint, "note": note,
	}
}

// cacheFile is one display-cache file discovered under a mounted cache root.
type cacheFile struct {
	Path     string
	Name     string
	Stem     string
	Width    *int
	Relative string
}

func scanCache(boundary map[string]any) ([]cacheFile, map[string]any, []map[string]any) {
	checked := boundary["checked"].([]map[string]any)
	files := []cacheFile{}
	errorsList := []map[string]any{}
	for _, item := range checked {
		if !boolValue(item["exists"]) {
			continue
		}
		root := pythonStr(item["path"])
		type frame struct {
			dir   string
			depth int
		}
		stack := []frame{{root, 0}}
		for len(stack) > 0 {
			current := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			entries, err := os.ReadDir(current.dir)
			if err != nil {
				message := err.Error()
				if os.IsPermission(err) {
					message = "权限不足：" + message
				}
				errorsList = append(errorsList, map[string]any{"path": current.dir, "error": message})
				continue
			}
			for _, entry := range entries {
				Name := entry.Name()
				full := filepath.Join(current.dir, Name)
				if entry.Type()&os.ModeSymlink != 0 {
					continue
				}
				if entry.IsDir() {
					if current.depth < CACHE_MAX_DEPTH {
						stack = append(stack, frame{full, current.depth + 1})
					}
					continue
				}
				match := displayNameRe.FindStringSubmatch(Name)
				if match == nil {
					continue
				}
				var width *int
				if match[2] != "" {
					parsed, err := strconv.Atoi(match[2])
					if err == nil {
						if parsed != 400 {
							continue
						}
						width = &parsed
					}
				}
				rel, _ := filepath.Rel(root, full)
				files = append(files, cacheFile{
					Path: full, Name: strings.ToLower(Name), Stem: strings.ToLower(match[1]),
					Width: width, Relative: filepath.ToSlash(rel),
				})
			}
		}
	}
	sort.SliceStable(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	copied := map[string]any{}
	for k, v := range boundary {
		copied[k] = v
	}
	copied["files"] = len(files)
	errs := errorsList
	if len(errs) > 10 {
		errs = errs[:10]
	}
	copied["errors"] = errs
	copied["unreadable"] = len(errorsList) > 0
	if len(errorsList) > 0 {
		msgs := []string{}
		for index, item := range errorsList {
			if index >= 3 {
				break
			}
			msgs = append(msgs, pythonStr(item["error"]))
		}
		copied["config_hint"] = CACHE_CONFIG_HINT
		copied["note"] = "部分缓存目录不可读：" + joinOr(msgs, "；", "") + "；" + CACHE_CONFIG_HINT
	}
	return files, copied, errorsList
}

func auditNeedles(guid, relative string) map[string]bool {
	values := map[string]bool{}
	lowerGuid := strings.ToLower(guid)
	if lowerGuid != "" {
		values[lowerGuid] = true
		values[strings.ReplaceAll(lowerGuid, "-", "")] = true
	}
	stem := strings.TrimSuffix(filepath.Base(strings.ReplaceAll(relative, "\\", "/")), filepath.Ext(relative))
	if stem != "" && stem != "." {
		values[strings.ToLower(stem)] = true
	}
	if guid != "" {
		values[strings.ToLower("poster-"+guid)] = true
	}
	out := map[string]bool{}
	for value := range values {
		if utf8.RuneCountInString(value) >= 4 {
			out[value] = true
		}
	}
	return out
}

func displayCandidates(files []cacheFile, guid, relative string) []cacheFile {
	needles := auditNeedles(guid, relative)
	current := strings.ToLower(filepath.Base(strings.ReplaceAll(relative, "\\", "/")))
	selected := []cacheFile{}
	for _, item := range files {
		if item.Width != nil {
			// Real fnOS cache names mirror the target basename:
			// <basename>.<width>.<...>. Only the current version's exact
			// basename is authoritative.
			if current != "" && item.Stem == current {
				selected = append(selected, item)
			}
			continue
		}
		name := item.Name
		skip := false
		for _, prefix := range nonPosterPrefixes {
			if strings.HasPrefix(name, prefix) {
				skip = true
				break
			}
		}
		if skip {
			continue
		}
		for needle := range needles {
			if strings.Contains(name, needle) {
				selected = append(selected, item)
				break
			}
		}
	}
	return selected
}

func legacyDisplayCandidates(files []cacheFile, guid, relative string) []cacheFile {
	current := strings.ToLower(filepath.Base(strings.ReplaceAll(relative, "\\", "/")))
	needles := auditNeedles(guid, relative)
	legacy := []cacheFile{}
	for _, item := range files {
		if item.Width == nil {
			continue
		}
		stem := item.Stem
		if current == "" || stem == current {
			continue
		}
		if strings.HasPrefix(stem, "poster-") {
			for needle := range needles {
				if strings.Contains(stem, needle) {
					legacy = append(legacy, item)
					break
				}
			}
		}
	}
	return legacy
}

// ---------- decode & compare ----------

func decodeImage(path string) (image.Image, error) {
	return imaging.DecodeFile(path)
}

func loadAuditImage(path, label string) (image.Image, string) {
	img, err := decodeImage(path)
	if err != nil {
		if os.IsPermission(err) {
			return nil, fmt.Sprintf("无法检测：%s不可读（权限不足）：%s", label, err.Error())
		}
		return nil, fmt.Sprintf("无法检测：%s无法解码：%s", label, err.Error())
	}
	b := img.Bounds()
	if b.Dx() <= 0 || b.Dy() <= 0 {
		return nil, fmt.Sprintf("无法检测：%s尺寸无效", label)
	}
	return img, ""
}

func imageSize(img image.Image) (int, int) { return img.Bounds().Dx(), img.Bounds().Dy() }

func pyRound3(v float64) float64 { return math.RoundToEven(v*1000) / 1000 }

func compareImages(source, target, display image.Image, hasSourceTarget bool, stMAE float64, stCrop string) (string, string, map[string]any) {
	width, height := imageSize(display)
	if minIntAudit(width, height) < 8 || maxIntAudit(width, height) > 8192 {
		return "unverified", fmt.Sprintf("无法检测：展示图尺寸异常（%dx%d）", width, height), map[string]any{}
	}
	sourceTargetMAE, sourceTargetCrop := stMAE, stCrop
	if !hasSourceTarget {
		sourceTargetMAE, sourceTargetCrop = imaging.BestMAE(source, target)
	}
	displaySourceMAE, displaySourceCrop := imaging.BestMAE(source, display)
	displayTargetMAE, _ := imaging.BestMAE(target, display)
	sw, sh := imageSize(source)
	tw, th := imageSize(target)
	metrics := map[string]any{
		"source_size":        []int{sw, sh},
		"target_size":        []int{tw, th},
		"display_size":       []int{width, height},
		"source_target_mae":  pyRound3(sourceTargetMAE),
		"display_source_mae": pyRound3(displaySourceMAE),
		"display_target_mae": pyRound3(displayTargetMAE),
		"crop":               displaySourceCrop,
		"target_crop":        sourceTargetCrop,
	}
	if sourceTargetMAE >= STALE_MAE {
		return "stale", fmt.Sprintf("目标 WebP 与源图内容不一致（差异 %.1f）", sourceTargetMAE), metrics
	}
	if sourceTargetMAE > FRESH_MAE {
		if displaySourceMAE >= STALE_MAE {
			return "stale", fmt.Sprintf("目标 WebP 不确定且展示图与源图明显不一致（差异 %.1f）", displaySourceMAE), metrics
		}
		return "unverified", fmt.Sprintf("无法检测：目标 WebP 与源图差异不足以确证（%.1f）", sourceTargetMAE), metrics
	}
	if displaySourceMAE <= FRESH_MAE {
		return "fresh", "", metrics
	}
	if displaySourceMAE >= STALE_MAE {
		return "stale", fmt.Sprintf("展示图与当前源图/目标不一致（差异 %.1f）", displaySourceMAE), metrics
	}
	return "unverified", fmt.Sprintf("无法检测：展示图与源图差异不足以确证旧图（%.1f）", displaySourceMAE), metrics
}

func minIntAudit(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxIntAudit(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// ---------- films / selection ----------

type auditFilm struct {
	GUID  string
	Entry Entry
}

func auditFilms(entries []Entry) []auditFilm {
	sorted := append([]Entry(nil), entries...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].ItemGUID != sorted[j].ItemGUID {
			return sorted[i].ItemGUID < sorted[j].ItemGUID
		}
		return sorted[i].NFOPath < sorted[j].NFOPath
	})
	films := map[string]auditFilm{}
	for _, entry := range sorted {
		guid := strings.TrimSpace(entry.ItemGUID)
		if guid == "" || entry.NFOPath == "" {
			continue
		}
		if entry.Status != "" && entry.Status != "succeeded" {
			continue
		}
		if _, exists := films[guid]; !exists {
			films[guid] = auditFilm{GUID: guid, Entry: entry}
		}
	}
	guids := make([]string, 0, len(films))
	for guid := range films {
		guids = append(guids, guid)
	}
	sort.Strings(guids)
	out := make([]auditFilm, 0, len(guids))
	for _, guid := range guids {
		out = append(out, films[guid])
	}
	return out
}

func selectAuditFilms(films []auditFilm, scope string, limit *int, state *auditState) ([]auditFilm, string, bool, bool) {
	if scope == "full" {
		return append([]auditFilm(nil), films...), "", state.Cursor != "", false
	}
	batch := AUDIT_BATCH_LIMIT
	if limit != nil {
		batch = *limit
	}
	if batch < 1 {
		batch = 1
	}
	if len(films) <= batch {
		return append([]auditFilm(nil), films...), "", state.Cursor != "", false
	}
	cursor := state.Cursor
	start := 0
	if cursor != "" {
		for index, film := range films {
			if film.GUID > cursor {
				start = index
				break
			}
		}
	}
	selected := make([]auditFilm, 0, batch)
	for offset := 0; offset < batch; offset++ {
		selected = append(selected, films[(start+offset)%len(films)])
	}
	newCursor := selected[len(selected)-1].GUID
	return selected, newCursor, newCursor != cursor, true
}

// ---------- fingerprint ----------

func auditFingerprint(source, targetRelative, targetPath string, candidates []cacheFile) string {
	// Python: json.dumps(payload, ensure_ascii=False, sort_keys=True) with the
	// default separators (", " and ": "), keys sorted display/source/target.
	markerJSON := func(path string) string {
		if list, ok := markerList(path); ok {
			return fmt.Sprintf("[%d, %d]", list[0], list[1])
		}
		return "null"
	}
	displayParts := make([]string, 0, len(candidates))
	for _, item := range candidates {
		displayParts = append(displayParts, "["+pyJSONString(item.Relative)+", "+markerJSON(item.Path)+"]")
	}
	payload := `{"display": [` + strings.Join(displayParts, ", ") + `], ` +
		`"source": [` + pyJSONString(source) + `, ` + markerJSON(source) + `], ` +
		`"target": [` + pyJSONString(targetRelative) + `, ` + markerJSON(targetPath) + `]}`
	sum := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(sum[:])
}

// ---------- result shape ----------

// AuditResult is the audit.run() result (mirrors the Python dict keys).
type AuditResult struct {
	Scope           string           `json:"scope"`
	DryRun          bool             `json:"dry_run"`
	Disabled        bool             `json:"disabled"`
	Checked         int              `json:"checked"`
	Fresh           int              `json:"fresh"`
	Detected        int              `json:"detected"`
	Planned         int              `json:"planned"`
	Refreshed       int              `json:"refreshed"`
	AddressChanged  int              `json:"address_changed"`
	DisplayVerified int              `json:"display_verified"`
	Failed          int              `json:"failed"`
	Unverified      int              `json:"unverified"`
	ConcurrentSkip  int              `json:"concurrent_skip"`
	Protected       int              `json:"protected"`
	Items           []map[string]any `json:"items"`
	Reasons         map[string]int   `json:"reasons"`
	Cache           map[string]any   `json:"cache"`
	Rotation        map[string]any   `json:"rotation"`
	Duration        float64          `json:"duration"`
}

// AuditOptions are the optional audit.run arguments.
type AuditOptions struct {
	Scope   string
	DryRun  bool
	Limit   *int
	Entries []Entry
}

func recordReason(result *AuditResult, reason string) {
	key := reason
	if index := strings.Index(reason, "（"); index >= 0 {
		key = reason[:index]
	}
	key = strings.TrimSpace(key)
	if key == "" {
		key = "未知"
	}
	result.Reasons[key] = result.Reasons[key] + 1
}

func appendAuditItem(result *AuditResult, item map[string]any) {
	if len(result.Items) < 100 {
		result.Items = append(result.Items, item)
	}
}

func emptyAuditItem(film auditFilm) map[string]any {
	folder := filepath.Dir(strings.ReplaceAll(film.Entry.NFOPath, "\\", "/"))
	return map[string]any{
		"key": film.Entry.Key, "guid": film.GUID,
		"name": filepath.Base(folder), "status": "", "reason": "",
		"source": "", "target": "", "manual": false,
		"display": []any{}, "legacy_display": []any{}, "concurrent_skip": false,
		"address_changed": false, "display_verified": false,
		"display_status": "", "display_reason": "",
	}
}

func unverifiedAuditResult(result *AuditResult, item map[string]any, reason string, concurrentSkip bool) {
	result.Unverified++
	if concurrentSkip {
		result.ConcurrentSkip++
	}
	item["status"] = "unverified"
	item["reason"] = reason
	item["concurrent_skip"] = concurrentSkip
	item["display_status"] = "unverified"
	item["display_verified"] = false
	item["display_reason"] = reason
	recordReason(result, reason)
	appendAuditItem(result, item)
}

func markAllUnverified(result *AuditResult, selected []auditFilm, reason string) {
	for _, film := range selected {
		result.Checked++
		unverifiedAuditResult(result, emptyAuditItem(film), reason, false)
	}
}

// ---------- single-film audit ----------

func auditLocked(film auditFilm, settings BridgeSettings, db *TrimDB, files []cacheFile,
	result *AuditResult, state *auditState, dryRun bool, log LogFn,
	scanErrors []map[string]any, hasPrePosters bool, prePosters string) *auditFailure {
	guid := film.GUID
	entry := film.Entry
	folder := filepath.Dir(strings.ReplaceAll(entry.NFOPath, "\\", "/"))
	item := emptyAuditItem(film)
	row, err := db.QueryOne("SELECT * FROM item WHERE guid = ?", guid)
	if err != nil || row == nil {
		unverifiedAuditResult(result, item, "无法检测：飞牛条目不存在", false)
		return nil
	}
	posters := ""
	if row["posters"] != nil {
		posters = pythonStr(row["posters"])
	}
	item["target"] = posters
	if hasPrePosters && posters != prePosters {
		unverifiedAuditResult(result, item, CONCURRENT_SKIP_ROW_REASON, true)
		return nil
	}
	if posters == "" {
		unverifiedAuditResult(result, item, "无法检测：飞牛条目没有封面引用", false)
		return nil
	}
	if _, ok := PinVersionOf(guid, "poster", posters); !ok {
		result.Protected++
		item["status"] = "protected"
		item["reason"] = "外部/手动海报，已跳过"
		appendAuditItem(result, item)
		return nil
	}
	source := findLocalImage(folder, []string{"poster", "cover"}, nil)
	if source != "" {
		item["source"] = filepath.Base(source)
	}
	item["manual"] = manualMarker(folder)
	if source == "" || !fileExists(source) {
		unverifiedAuditResult(result, item, "无法检测：源图缺失", false)
		return nil
	}
	targetPath := TargetPath(settings.TrimImgDir, posters)
	if !fileExists(targetPath) {
		unverifiedAuditResult(result, item, "无法检测：目标 WebP 缺失", false)
		return nil
	}
	sourceImage, sourceError := loadAuditImage(source, "源图")
	if sourceError != "" {
		unverifiedAuditResult(result, item, sourceError, false)
		return nil
	}
	targetImage, targetError := loadAuditImage(targetPath, "目标 WebP")
	if targetError != "" {
		unverifiedAuditResult(result, item, targetError, false)
		return nil
	}
	candidates := displayCandidates(files, guid, posters)
	legacy := legacyDisplayCandidates(files, guid, posters)
	legacyList := make([]any, 0, len(legacy))
	for _, entry := range legacy {
		legacyList = append(legacyList, entry.Relative)
	}
	item["legacy_display"] = legacyList
	if len(candidates) == 0 {
		if len(scanErrors) > 0 {
			msgs := []string{}
			for index, scan := range scanErrors {
				if index >= 3 {
					break
				}
				msgs = append(msgs, pythonStr(scan["error"]))
			}
			unverifiedAuditResult(result, item, "无法检测：缓存目录不可读（"+joinOr(msgs, "；", "")+"）", false)
			return nil
		}
		reason := "无法检测：当前 rel 的 400px 展示图缓存不存在（待生成/未验证）"
		if len(legacy) > 0 {
			reason += fmt.Sprintf("；仅发现 %d 个历史残留缓存", len(legacy))
		}
		unverifiedAuditResult(result, item, reason, false)
		return nil
	}
	staleReason := ""
	uncertainReason := ""
	concurrentReason := ""
	stMAE, stCrop := imaging.BestMAE(sourceImage, targetImage)
	displayEntries := []any{}
	for _, candidate := range candidates {
		if !fileExists(candidate.Path) {
			if concurrentReason == "" {
				concurrentReason = CONCURRENT_SKIP_FILE_REASON
			}
			displayEntries = append(displayEntries, map[string]any{
				"path": candidate.Relative, "status": "concurrent_skip", "reason": CONCURRENT_SKIP_FILE_REASON})
			continue
		}
		display, displayError := loadAuditImage(candidate.Path, "展示图")
		if displayError != "" {
			if !fileExists(candidate.Path) {
				if concurrentReason == "" {
					concurrentReason = CONCURRENT_SKIP_FILE_REASON
				}
				displayEntries = append(displayEntries, map[string]any{
					"path": candidate.Relative, "status": "concurrent_skip", "reason": CONCURRENT_SKIP_FILE_REASON})
				continue
			}
			if uncertainReason == "" {
				uncertainReason = displayError
			}
			displayEntries = append(displayEntries, map[string]any{
				"path": candidate.Relative, "status": "unreadable", "reason": displayError})
			continue
		}
		verdict, reason, metrics := compareImages(sourceImage, targetImage, display, true, stMAE, stCrop)
		detail := map[string]any{"path": candidate.Relative, "status": verdict}
		for k, v := range metrics {
			detail[k] = v
		}
		if reason != "" {
			detail["reason"] = reason
		}
		displayEntries = append(displayEntries, detail)
		if verdict == "stale" && staleReason == "" {
			staleReason = reason
		} else if verdict == "unverified" && uncertainReason == "" {
			uncertainReason = reason
		}
	}
	item["display"] = displayEntries
	if staleReason == "" {
		if concurrentReason != "" {
			unverifiedAuditResult(result, item, concurrentReason, true)
			return nil
		}
		if uncertainReason != "" {
			unverifiedAuditResult(result, item, uncertainReason, false)
			return nil
		}
		if len(scanErrors) > 0 {
			msgs := []string{}
			for index, scan := range scanErrors {
				if index >= 3 {
					break
				}
				msgs = append(msgs, pythonStr(scan["error"]))
			}
			unverifiedAuditResult(result, item, "无法检测：缓存目录不可读（"+joinOr(msgs, "；", "")+"）", false)
			return nil
		}
		result.Fresh++
		result.DisplayVerified++
		item["status"] = "fresh"
		item["reason"] = "展示图与当前源图/目标一致"
		item["concurrent_skip"] = false
		item["address_changed"] = false
		item["display_verified"] = true
		item["display_status"] = "verified"
		item["display_reason"] = ""
		appendAuditItem(result, item)
		return nil
	}
	result.Detected++
	item["reason"] = staleReason
	if dryRun {
		result.Planned++
		item["status"] = "stale"
		item["address_changed"] = false
		item["display_verified"] = false
		item["display_status"] = "unverified"
		item["display_reason"] = "试运行未刷新"
		appendAuditItem(result, item)
		return nil
	}
	failure := state.Failures[guid]
	if failure == nil {
		failure = &auditFailure{}
	}
	fingerprint := auditFingerprint(source, posters, targetPath, candidates)
	attempts := 0
	if failure.Fingerprint == fingerprint {
		attempts = failure.Attempts
	}
	if attempts >= MAX_REFRESH_ATTEMPTS {
		result.Failed++
		reason := fmt.Sprintf("刷新失败已达重试上限（%d 次）：%s", MAX_REFRESH_ATTEMPTS, failure.Error)
		item["status"] = "failed"
		item["reason"] = reason
		recordReason(result, reason)
		appendAuditItem(result, item)
		return &auditFailure{Attempts: attempts, Error: failure.Error, Fingerprint: fingerprint, UpdatedAt: failure.UpdatedAt}
	}
	match := RefreshMatch{GUID: guid, Title: pythonStr(row["title"])}
	if row["path"] != nil {
		match.Path = pythonStr(row["path"])
	}
	label := filepath.Base(folder)
	if label == "." || label == "/" || label == "" {
		label = guid
	}
	refreshed, refreshErrValue := refreshLocked(db, settings, label, match, folder, source, boolValue(item["manual"]), log)
	if refreshErrValue != nil {
		var typed *RefreshError
		if errors.As(refreshErrValue, &typed) && typed.Status == 409 && strings.Contains(typed.Message, "外部/手动海报") {
			result.Protected++
			item["status"] = "protected"
			item["reason"] = typed.Message
			appendAuditItem(result, item)
			return nil
		}
		message := refreshErrValue.Error()
		result.Failed++
		item["status"] = "failed"
		item["reason"] = "刷新失败：" + message
		recordReason(result, pythonStr(item["reason"]))
		appendAuditItem(result, item)
		if log != nil {
			log(fmt.Sprintf("[WARN] 飞牛展示图定向刷新失败（%s）：%s", pythonStr(item["name"]), message))
		}
		return &auditFailure{Attempts: attempts + 1, Error: message, Fingerprint: fingerprint, UpdatedAt: nowSeconds()}
	}
	result.Refreshed++
	poster, _ := refreshed["poster"].(map[string]any)
	addressChanged := boolValue(poster["url_changed"])
	displayReason := "待生成/未验证：已更换新版地址，尚未读取新 400px 展示图缓存"
	if addressChanged {
		result.AddressChanged++
	}
	newTarget := pythonStr(poster["rel"])
	if newTarget == "" {
		newTarget = posters
	}
	item["status"] = "refreshed"
	item["reason"] = staleReason + "；地址已更换，新 400px 展示图待生成/未验证"
	item["target"] = newTarget
	item["address_changed"] = addressChanged
	item["display_verified"] = false
	item["display_status"] = "unverified"
	item["display_reason"] = displayReason
	item["refresh"] = map[string]any{
		"rel": pythonStr(poster["rel"]), "version": poster["version"],
		"width": poster["width"], "height": poster["height"],
		"url_changed": addressChanged, "address_changed": addressChanged,
		"display_verified": false, "old_file_removed": boolValue(refreshed["old_file_removed"]),
		"references": toStringSlice(refreshed["references"]),
	}
	appendAuditItem(result, item)
	if log != nil {
		log(fmt.Sprintf("[INFO] 飞牛 400px 展示图定向刷新（%s）：%s → %s",
			pythonStr(item["name"]), posters, pythonStr(poster["rel"])))
	}
	return nil
}

// AuditRun mirrors audit.run: audit display thumbnails and refresh only
// confirmed stale films. scope="full" covers every known entry; incremental
// runs walk a persistent sorted cursor in bounded batches.
func AuditRun(settings BridgeSettings, log LogFn, opts AuditOptions) *AuditResult {
	if log == nil {
		log = func(string) {}
	}
	started := time.Now()
	scope := "incremental"
	if opts.Scope == "full" {
		scope = "full"
	}
	var allEntries []Entry
	if opts.Entries != nil {
		allEntries = opts.Entries
	} else {
		state := &State{Path: StatePath()}
		allEntries, _ = state.Entries()
	}
	films := auditFilms(allEntries)
	auditStateValue := loadAuditState()
	boundary := auditCacheBoundary()
	selected, newCursor, cursorChanged, partial := selectAuditFilms(films, scope, opts.Limit, auditStateValue)
	result := &AuditResult{
		Scope: scope, DryRun: opts.DryRun, Disabled: !settings.SyncArtwork,
		Items: []map[string]any{}, Reasons: map[string]int{}, Cache: boundary,
		Rotation: map[string]any{
			"total": len(films), "selected": len(selected), "partial": partial, "next_cursor": newCursor,
		},
	}
	if result.Disabled {
		copied := map[string]any{}
		for k, v := range boundary {
			copied[k] = v
		}
		copied["note"] = "封面同步已关闭，未执行展示图巡检。"
		result.Cache = copied
		result.Duration = round4(time.Since(started))
		return result
	}
	if len(selected) == 0 {
		result.Duration = round4(time.Since(started))
		return result
	}
	if !boolValue(boundary["mounted"]) {
		reason := "无法检测：未挂载飞牛缩略图缓存目录；" + CACHE_CONFIG_HINT
		log("[WARN] " + pythonStr(boundary["note"]))
		markAllUnverified(result, selected, reason)
		result.Duration = round4(time.Since(started))
		return result
	}
	if boolValue(boundary["unreadable"]) {
		msgs := []string{}
		for index, item := range boundary["errors"].([]map[string]any) {
			if index >= 3 {
				break
			}
			msgs = append(msgs, pythonStr(item["error"]))
		}
		reason := "无法检测：缓存目录不可读（" + joinOr(msgs, "；", "") + "）"
		log("[WARN] " + pythonStr(boundary["note"]))
		markAllUnverified(result, selected, reason)
		result.Duration = round4(time.Since(started))
		return result
	}
	files, scannedBoundary, scanErrors := scanCache(boundary)
	result.Cache = scannedBoundary
	if len(scanErrors) > 0 {
		msgs := []string{}
		for index, item := range scanErrors {
			if index >= 3 {
				break
			}
			msgs = append(msgs, pythonStr(item["error"]))
		}
		reason := "无法检测：缓存目录不可读（" + joinOr(msgs, "；", "") + "）"
		log("[WARN] " + pythonStr(scannedBoundary["note"]))
		markAllUnverified(result, selected, reason)
		result.Duration = round4(time.Since(started))
		return result
	}
	var db *TrimDB
	dbUnavailable := false
	failureUpdates := map[string]*auditFailure{}
	clearFailures := map[string]bool{}
	func() {
		defer func() {
			if db != nil {
				_ = db.Close()
			}
		}()
		opened, err := connection(settings)
		if err != nil {
			reason := "无法检测：飞牛数据库不可用：" + err.Error()
			markAllUnverified(result, selected, reason)
			dbUnavailable = true
			return
		}
		db = opened
		for _, film := range selected {
			guid := film.GUID
			before, _ := db.QueryOne("SELECT * FROM item WHERE guid = ?", guid)
			hasPre := before != nil
			prePosters := ""
			if hasPre && before["posters"] != nil {
				prePosters = pythonStr(before["posters"])
			}
			lock := FilmLock(guid)
			lock.Lock()
			update := auditLocked(film, settings, db, files, result, auditStateValue, opts.DryRun, log, scanErrors, hasPre, prePosters)
			lock.Unlock()
			if update == nil {
				if _, exists := auditStateValue.Failures[guid]; exists {
					clearFailures[guid] = true
				}
				failureUpdates[guid] = nil
			} else {
				failureUpdates[guid] = update
			}
			result.Checked++
		}
		if !opts.DryRun && !dbUnavailable {
			var cursorUpdate *string
			if len(scanErrors) == 0 {
				if cursorChanged {
					value := newCursor
					cursorUpdate = &value
				} else if scope == "full" && auditStateValue.Cursor != "" {
					value := ""
					cursorUpdate = &value
				}
			}
			updates := map[string]*auditFailure{}
			for guid, value := range failureUpdates {
				if value == nil {
					if clearFailures[guid] {
						updates[guid] = nil
					}
				} else {
					updates[guid] = value
				}
			}
			mergeAuditState(cursorUpdate, updates, nil)
		}
	}()
	result.Duration = round4(time.Since(started))
	return result
}

func round4(d time.Duration) float64 {
	return math.RoundToEven(d.Seconds()*10000) / 10000
}

// AuditStatus mirrors audit.status: read-only audit metadata for API/page
// wiring; never writes state files.
func AuditStatus() map[string]any {
	state := loadAuditState()
	boundary := auditCacheBoundary()
	retries := map[string]any{}
	for guid, value := range state.Failures {
		retries[guid] = map[string]any{
			"attempts": value.Attempts, "error": value.Error, "updated_at": value.UpdatedAt,
		}
	}
	return map[string]any{
		"cache":           boundary,
		"cache_available": boolValue(boundary["mounted"]) && !boolValue(boundary["unreadable"]),
		"config_hint":     pythonStr(boundary["config_hint"]), "cursor": state.Cursor,
		"retry_failures": retries, "batch_limit": AUDIT_BATCH_LIMIT,
		"max_attempts": MAX_REFRESH_ATTEMPTS,
		"thresholds":   map[string]any{"fresh_mae": FRESH_MAE, "stale_mae": STALE_MAE},
	}
}
