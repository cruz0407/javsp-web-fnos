package fnos

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"javsp-go/internal/imaging"
)

// LogFn receives human-readable progress lines (the bridge log).
type LogFn func(string)

// IMAGE_EXTS is the artwork file extension order (runner.IMAGE_EXTS).
var imageExts = []string{".jpg", ".jpeg", ".png", ".webp", ".bmp"}

// ARTWORK_COLUMNS maps artwork kind to item column (runner.ARTWORK_COLUMNS).
var artworkColumns = map[string]string{"poster": "posters", "fanart": "backdrops"}

// ModeLabels mirrors runner.MODE_LABELS.
var ModeLabels = map[string]string{
	"manual":       "手动增量",
	"full":         "全库",
	"scheduled":    "定时",
	"scrape-batch": "刮削批次",
	"resume":       "恢复批次",
}

// DiscoveryLimit is the per-round cap on newly discovered (unregistered) NFOs
// (runner.DISCOVERY_LIMIT). The remainder is carried by State.DiscoveryCursor.
var DiscoveryLimit = 50

// RefreshSubtitles is injected by the integration layer (subtitles package):
// it refreshes fnOS subtitle registration for the handled videos and returns
// the count registered. nil skips the phase.
var RefreshSubtitles func(videos []string) (message string, count int)

// ---------- actor aliases ----------

type actorIdentity struct {
	canonical string
	names     []string
}

var (
	aliasMu    sync.Mutex
	aliasCache map[string]actorIdentity
)

func actorAliases() map[string]actorIdentity {
	aliasMu.Lock()
	defer aliasMu.Unlock()
	if aliasCache != nil {
		return aliasCache
	}
	aliasCache = map[string]actorIdentity{}
	path := filepath.Join(VendorDir, "data", "actress_alias.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return aliasCache
	}
	groups := map[string][]string{}
	if err := json.Unmarshal(data, &groups); err != nil {
		return aliasCache
	}
	owners := map[string]map[string]bool{}
	for canonical, aliases := range groups {
		owners[canonical] = map[string]bool{canonical: true}
		for _, name := range aliases {
			if name == "" {
				continue
			}
			if owners[name] == nil {
				owners[name] = map[string]bool{}
			}
			owners[name][canonical] = true
		}
	}
	for canonical, aliases := range groups {
		// Only unambiguous canonical groups keep aliases.
		ownerSet := owners[canonical]
		if len(ownerSet) != 1 || !ownerSet[canonical] {
			continue
		}
		seen := map[string]bool{}
		names := []string{}
		for _, name := range aliases {
			if seen[name] || name == canonical {
				continue
			}
			seen[name] = true
			if len(owners[name]) == 1 && owners[name][canonical] {
				names = append(names, name)
			}
		}
		identity := actorIdentity{canonical: canonical, names: names}
		aliasCache[canonical] = identity
		for _, name := range names {
			aliasCache[name] = identity
		}
	}
	return aliasCache
}

// resetActorAliases clears the alias cache (tests).
func resetActorAliases() {
	aliasMu.Lock()
	aliasCache = nil
	aliasMu.Unlock()
}

// ---------- local file helpers ----------

func findLocalImage(directory string, stems []string, names map[string]bool) string {
	for _, stem := range stems {
		for _, ext := range imageExts {
			name := stem + ext
			candidate := filepath.Join(directory, name)
			if names != nil {
				if names[name] {
					return candidate
				}
				continue
			}
			if fileExists(candidate) {
				return candidate
			}
		}
	}
	return ""
}

func findLocalFanart(directory string, names map[string]bool) string {
	if direct := findLocalImage(directory, []string{"fanart", "background", "backdrop"}, names); direct != "" {
		return direct
	}
	for _, sub := range []string{"extrafanart", "extrathumbs"} {
		subdir := filepath.Join(directory, sub)
		if !dirExists(subdir) {
			continue
		}
		entries, err := os.ReadDir(subdir)
		if err != nil {
			continue
		}
		children := make([]string, 0, len(entries))
		for _, entry := range entries {
			if !entry.IsDir() {
				children = append(children, entry.Name())
			}
		}
		sort.Strings(children)
		for _, name := range children {
			lowered := strings.ToLower(name)
			for _, ext := range imageExts {
				if strings.HasSuffix(lowered, ext) {
					return filepath.Join(subdir, name)
				}
			}
		}
	}
	return ""
}

func artworkTarget(imgRoot, relative string) string { return TargetPath(imgRoot, relative) }

// markerList returns [size, mtime_ns] for an existing file.
func markerList(path string) ([]int64, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, false
	}
	return []int64{info.Size(), info.ModTime().UnixNano()}, true
}

func artworkTargetMarker(imgRoot, relative string) ([]int64, bool) {
	return markerList(artworkTarget(imgRoot, relative))
}

func fileDigest(path string) string {
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	hasher := sha256.New()
	if _, err := io.Copy(hasher, file); err != nil {
		return ""
	}
	return hex.EncodeToString(hasher.Sum(nil))
}

// writeWebP mirrors runner._write_webp: decode source, convert RGB, encode
// WebP with libwebp (quality/method 4) to a temporary file, then replace.
// Returns the source image dimensions or ok=false on any failure.
func writeWebP(source, imgRoot, relative string, quality int) (int, int, bool) {
	target := artworkTarget(imgRoot, relative)
	temporary := fmt.Sprintf("%s.%d.tmp", target, os.Getpid())
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return 0, 0, false
	}
	img, err := imaging.DecodeFile(source)
	if err != nil {
		return 0, 0, false
	}
	rgb := imaging.ToRGB(img)
	width, height := img.Bounds().Dx(), img.Bounds().Dy()
	data, err := imaging.EncodeWebP(rgb, imaging.EncodeWebPOptions{Quality: quality, Method: 4})
	if err != nil || len(data) == 0 {
		return 0, 0, false
	}
	if err := os.WriteFile(temporary, data, 0o644); err != nil {
		_ = os.Remove(temporary)
		return 0, 0, false
	}
	if err := os.Rename(temporary, target); err != nil {
		_ = os.Remove(temporary)
		return 0, 0, false
	}
	return width, height, true
}

func artworkReference(db *TrimDB, guid, kind, relative string) bool {
	column := artworkColumns[kind]
	if !db.HasColumn("item", column) {
		return true
	}
	row, err := db.QueryOne("SELECT "+column+" FROM item WHERE guid = ?", guid)
	if err != nil || row == nil {
		return false
	}
	return pythonStr(row[column]) == relative
}

func artworkInUse(db *TrimDB, kind, relative string) bool {
	column := artworkColumns[kind]
	if !db.HasColumn("item", column) {
		return false
	}
	rows, err := db.QueryMaps("SELECT 1 FROM item WHERE "+column+" = ? LIMIT 1", relative)
	return err == nil && len(rows) > 0
}

func artworkVersion(guid, kind, digest string, stored map[string]any) int {
	storedRel := mapString(stored, "rel")
	storedVersion := 0
	if version, ok := PinVersionOf(guid, kind, storedRel); ok {
		storedVersion = version
	}
	pin := PinEntryFor(guid, kind)
	pinVersion := 0
	if version, ok := PinVersionOf(guid, kind, mapString(pin, "rel")); ok {
		pinVersion = version
	}
	pinDigest := mapString(pin, "source_sha256")
	if storedVersion != 0 && PinPinned(guid, kind, storedRel, digest) {
		if pinVersion > storedVersion {
			return pinVersion
		}
		return storedVersion
	}
	if pinVersion != 0 && (pinDigest == "" || pinDigest == digest) {
		return pinVersion
	}
	if storedVersion != 0 && mapString(stored, "hash") == digest {
		return storedVersion
	}
	floor := storedVersion
	if pinVersion > floor {
		floor = pinVersion
	}
	return PinNextVersion(guid, kind, floor)
}

func pruneArtworkVersions(db *TrimDB, imgRoot, guid, kind, keep string) {
	if db.DryRun || keep == "" {
		return
	}
	directory := filepath.Dir(artworkTarget(imgRoot, keep))
	prefix := kind + "-" + guid
	entries, err := os.ReadDir(directory)
	if err != nil {
		return
	}
	head := keep[:strings.LastIndex(keep, "/")+1]
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".webp") || !(name == prefix+".webp" || strings.HasPrefix(name, prefix+"-")) {
			continue
		}
		relative := head + name
		if relative == keep || artworkInUse(db, kind, relative) {
			continue
		}
		_ = os.Remove(filepath.Join(directory, name))
	}
}

// ---------- artwork sync ----------

// SyncArtwork mirrors runner.sync_artwork (locked per film).
func SyncArtwork(db *TrimDB, itemGUID, directory string, settings BridgeSettings, log LogFn,
	names map[string]bool, previous map[string]any, verify bool) (int, map[string]any, []string) {
	lock := FilmLock(itemGUID)
	lock.Lock()
	defer lock.Unlock()
	return syncArtworkLocked(db, itemGUID, directory, settings, log, names, previous, verify)
}

func syncArtworkLocked(db *TrimDB, itemGUID, directory string, settings BridgeSettings, log LogFn,
	names map[string]bool, previous map[string]any, verify bool) (int, map[string]any, []string) {
	if !settings.SyncArtwork {
		return 0, map[string]any{}, nil
	}
	poster := findLocalImage(directory, []string{"poster", "cover"}, names)
	fanart := findLocalFanart(directory, names)
	if poster == "" && fanart == "" {
		return 0, map[string]any{}, nil
	}
	if db.DryRun {
		log("[dry-run] " + filepath.Base(directory) + " 将写入封面/背景")
		if poster != "" || fanart != "" {
			return 1, map[string]any{}, nil
		}
		return 0, map[string]any{}, nil
	}
	if previous == nil {
		previous = map[string]any{}
	}
	stamps := map[string]any{}
	infos := map[string]*ArtworkInfo{}
	rewritten := map[string]bool{}
	errorsList := []string{}
	written := 0
	type kindSpec struct {
		kind    string
		source  string
		quality int
	}
	for _, spec := range []kindSpec{{"poster", poster, 90}, {"fanart", fanart, 88}} {
		if spec.source == "" {
			continue
		}
		marker, ok := markerList(spec.source)
		if !ok {
			errorsList = append(errorsList, spec.kind)
			continue
		}
		stored := mapAny(previous[spec.kind])
		var digest string
		if sameMarker(stored["src"], marker) && !verify && mapString(stored, "hash") != "" {
			digest = mapString(stored, "hash")
		} else {
			digest = fileDigest(spec.source)
		}
		if digest == "" {
			errorsList = append(errorsList, spec.kind)
			continue
		}
		version := artworkVersion(itemGUID, spec.kind, digest, stored)
		relative := PinRelative(itemGUID, spec.kind, version)
		targetMarker, hasTarget := artworkTargetMarker(settings.TrimImgDir, relative)
		savedRel := mapString(stored, "rel")
		savedW := mapInt(stored, "w")
		savedH := mapInt(stored, "h")
		if savedRel == relative && mapString(stored, "hash") == digest &&
			hasTarget && sameMarker(stored["tgt"], targetMarker) && savedW != 0 && savedH != 0 {
			entry := cloneMap(stored)
			entry["src"] = marker
			entry["ver"] = fmt.Sprintf("%d", version)
			stamps[spec.kind] = entry
			infos[spec.kind] = &ArtworkInfo{Rel: relative, Width: savedW, Height: savedH}
			continue
		}
		width, height, ok := writeWebP(spec.source, settings.TrimImgDir, relative, spec.quality)
		if !ok {
			errorsList = append(errorsList, spec.kind)
			continue
		}
		entry := map[string]any{
			"rel": relative, "w": width, "h": height, "src": marker,
			"hash": digest, "ver": fmt.Sprintf("%d", version),
		}
		if targetMarker, ok := artworkTargetMarker(settings.TrimImgDir, relative); ok {
			entry["tgt"] = targetMarker
		} else {
			entry["tgt"] = nil
		}
		stamps[spec.kind] = entry
		infos[spec.kind] = &ArtworkInfo{Rel: relative, Width: width, Height: height}
		rewritten[spec.kind] = true
		written++
	}
	if len(infos) == 0 {
		return written, stamps, errorsList
	}
	references := []string{itemGUID}
	members, err := db.ItemsForDirectory(db.ToHostPath(directory))
	if err == nil {
		for _, member := range members {
			found := false
			for _, ref := range references {
				if ref == member.GUID {
					found = true
					break
				}
			}
			if !found {
				references = append(references, member.GUID)
			}
		}
	}
	for _, reference := range references {
		posterInfo := infos["poster"]
		if posterInfo != nil && !rewritten["poster"] &&
			artworkReference(db, reference, "poster", posterInfo.Rel) {
			posterInfo = nil
		}
		fanartInfo := infos["fanart"]
		if fanartInfo != nil && !rewritten["fanart"] &&
			artworkReference(db, reference, "fanart", fanartInfo.Rel) {
			fanartInfo = nil
		}
		if posterInfo != nil || fanartInfo != nil {
			if _, err := db.UpdateArtwork(reference, posterInfo, fanartInfo); err != nil {
				errorsList = append(errorsList, err.Error())
			}
		}
	}
	for _, raw := range stamps {
		if entry, ok := raw.(map[string]any); ok {
			entry["refs"] = references
		}
	}
	for kind, info := range infos {
		stamp := mapAny(stamps[kind])
		version := mapInt(stamp, "ver")
		digest := mapString(stamp, "hash")
		pinned := PinEntryFor(itemGUID, kind)
		if mapString(pinned, "rel") != info.Rel || mapInt(pinned, "version") != version ||
			mapString(pinned, "source_sha256") != digest {
			_ = PinsRemember(itemGUID, kind, map[string]any{
				"rel": info.Rel, "version": version, "source_sha256": digest,
				"width": info.Width, "height": info.Height, "updated_at": int(time.Now().Unix()),
			})
		}
		pruneArtworkVersions(db, settings.TrimImgDir, itemGUID, kind, info.Rel)
	}
	return written, stamps, errorsList
}

// mapString / mapInt / mapAny / sameMarker read generic JSON/DB maps.
func mapString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	value, ok := m[key]
	if !ok || value == nil {
		return ""
	}
	if s, ok := value.(string); ok {
		return s
	}
	return fmt.Sprint(value)
}

func mapInt(m map[string]any, key string) int {
	if m == nil {
		return 0
	}
	return intValue(m[key])
}

func mapAny(value any) map[string]any {
	if value == nil {
		return map[string]any{}
	}
	if m, ok := value.(map[string]any); ok {
		return cloneMap(m)
	}
	return map[string]any{}
}

func sameMarker(raw any, marker []int64) bool {
	values, ok := raw.([]any)
	if !ok {
		if typed, ok2 := raw.([]int64); ok2 {
			if len(typed) != len(marker) {
				return false
			}
			for i := range typed {
				if typed[i] != marker[i] {
					return false
				}
			}
			return true
		}
		if typed, ok2 := raw.([]int); ok2 {
			if len(typed) != len(marker) {
				return false
			}
			for i := range typed {
				if int64(typed[i]) != marker[i] {
					return false
				}
			}
			return true
		}
		return false
	}
	if len(values) != len(marker) {
		return false
	}
	for i, value := range values {
		number, ok := asInt64(value)
		if !ok || number != marker[i] {
			return false
		}
	}
	return true
}

// asInt64 reads exact integer values from any JSON/driver representation.
func asInt64(value any) (int64, bool) {
	switch v := value.(type) {
	case int64:
		return v, true
	case int:
		return int64(v), true
	case int32:
		return int64(v), true
	case float64:
		return int64(v), true
	case float32:
		return int64(v), true
	case json.Number:
		if parsed, err := v.Int64(); err == nil {
			return parsed, true
		}
		if parsed, err := v.Float64(); err == nil {
			return int64(parsed), true
		}
	case string:
		if parsed, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
			return parsed, true
		}
	}
	return 0, false
}

func logLines(log LogFn, message, level string) {
	if level == "" {
		level = "INFO"
	}
	log("[" + level + "] " + message)
}

// ---------- NFO collection / mount guards ----------

// CollectNFOFiles mirrors runner.collect_nfo_files: collect matched sidecars,
// including multiple movies in a flat folder.
func CollectNFOFiles(mediaDirs []string, mediaExts []string) []string {
	extensions := map[string]bool{}
	for _, item := range mediaExts {
		extensions[strings.ToLower(item)] = true
	}
	selected := map[string]bool{}
	for _, rootDir := range mediaDirs {
		if !dirExists(rootDir) {
			continue
		}
		_ = filepath.WalkDir(rootDir, func(current string, entry os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if !entry.IsDir() {
				return nil
			}
			if InternalMediaPath(current) {
				return filepath.SkipDir
			}
			if filepath.Base(current) != "." && strings.HasPrefix(filepath.Base(current), ".") {
				return filepath.SkipDir
			}
			files := []string{}
			entries, err := os.ReadDir(current)
			if err != nil {
				return nil
			}
			for _, child := range entries {
				if !child.IsDir() {
					files = append(files, child.Name())
				}
			}
			nfos := []string{}
			for _, name := range files {
				if strings.HasSuffix(strings.ToLower(name), ".nfo") {
					nfos = append(nfos, name)
				}
			}
			sortCasefold(nfos)
			if len(nfos) == 0 {
				return nil
			}
			fileSet := map[string]bool{}
			for _, name := range files {
				fileSet[name] = true
			}
			videoNames := []string{}
			for _, name := range files {
				if VideoExtensions[strings.ToLower(filepath.Ext(name))] {
					videoNames = append(videoNames, name)
				}
			}
			videoKeys := map[string]bool{}
			for _, name := range videoNames {
				videoKeys[MovieFileKey(name)] = true
			}
			extraKeys := map[string]map[string]bool{}
			movieNFO := ""
			for _, name := range nfos {
				if strings.ToLower(name) == "movie.nfo" {
					movieNFO = name
					break
				}
			}
			if movieNFO == "" {
				movieNFO = nfos[0]
			}
			byStem := map[string]string{}
			for _, name := range nfos {
				stem, _ := splitExt(name)
				lowered := strings.ToLower(stem)
				if _, ok := byStem[lowered]; !ok {
					byStem[lowered] = name
				}
			}
			matches := map[string]bool{}
			for _, name := range files {
				suffix := strings.ToLower(filepath.Ext(name))
				if !extensions[suffix] {
					continue
				}
				stem, _ := splitExt(name)
				exactName := stem + ".nfo"
				if fileSet[exactName] || fileExists(filepath.Join(current, exactName)) {
					matches[filepath.Join(current, exactName)] = true
					continue
				}
				fallback := byStem[strings.ToLower(stem)]
				if fallback == "" {
					keys := videoKeys
					if !VideoExtensions[suffix] {
						extra, ok := extraKeys[suffix]
						if !ok {
							extra = map[string]bool{}
							for _, other := range files {
								if strings.ToLower(filepath.Ext(other)) == suffix {
									extra[MovieFileKey(other)] = true
								}
							}
							extraKeys[suffix] = extra
						}
						keys = map[string]bool{}
						for key := range videoKeys {
							keys[key] = true
						}
						for key := range extra {
							keys[key] = true
						}
					}
					if len(keys) == 1 {
						fallback = movieNFO
					}
				}
				if fallback != "" {
					matches[filepath.Join(current, fallback)] = true
				}
			}
			if len(matches) > 0 {
				for path := range matches {
					selected[path] = true
				}
			} else {
				for _, name := range nfos {
					selected[filepath.Join(current, name)] = true
				}
			}
			return nil
		})
	}
	out := make([]string, 0, len(selected))
	for path := range selected {
		out = append(out, path)
	}
	sort.Strings(out)
	return out
}

func unreachableRoots(mediaDirs []string) []string {
	out := []string{}
	for _, root := range mediaDirs {
		if root != "" && !dirExists(root) {
			out = append(out, root)
		}
	}
	return out
}

func insideRoot(path string, roots []string) bool {
	target := PathKey(path)
	for _, root := range roots {
		base := PathKey(root)
		if target == base || strings.HasPrefix(target, base+string(os.PathSeparator)) {
			return true
		}
	}
	return false
}

// ---------- handle_nfo ----------

// HandleResult is the tuple handle_nfo returns.
type HandleResult struct {
	Status   string
	Detail   string
	Video    string
	ItemGUID string
	Stamp    map[string]any
}

// HandleNFO mirrors runner.handle_nfo: parse NFO, match the fnOS item, write
// metadata/actors/tags in one deferred transaction, then sync artwork.
func HandleNFO(db *TrimDB, nfoPath string, mediaExts []string, settings *BridgeSettings, log LogFn,
	cache *RunCache, previousArtwork map[string]any, verifyArtwork bool) HandleResult {
	meta, err := ParseNFO(nfoPath)
	if err != nil || meta == nil {
		return HandleResult{Status: "解析失败", Detail: "NFO 解析失败"}
	}
	if log == nil {
		log = func(string) {}
	}
	directory := filepath.Dir(nfoPath)
	baseName, _ := splitExt(filepath.Base(nfoPath))
	entries := DirectoryEntries(directory, cache)
	if entries == nil {
		// Unreadable directory: Python falls back to a direct listdir, which
		// fails the same way; surface it as a failure detail.
		read, readErr := os.ReadDir(directory)
		if readErr != nil {
			return HandleResult{Status: "失败", Detail: readErr.Error()}
		}
		for _, item := range read {
			info, _ := item.Info()
			isDir := item.IsDir()
			if info != nil {
				isDir = info.IsDir()
			}
			entries = append(entries, DirEntryInfo{Name: item.Name(), IsFile: !isDir, IsDir: isDir})
		}
	}
	names := map[string]bool{}
	for _, entry := range entries {
		names[entry.Name] = true
	}
	extensions := map[string]bool{}
	for _, item := range mediaExts {
		extensions[strings.ToLower(item)] = true
	}
	candidates := []VideoCandidate{}
	for _, entry := range entries {
		if entry.IsFile && extensions[strings.ToLower(filepath.Ext(entry.Name))] {
			candidates = append(candidates, VideoCandidate{Name: entry.Name, IsFile: true})
		}
	}
	match := MatchVideo(baseName, candidates)
	videos := make([]string, 0, len(match.Videos))
	for _, name := range match.Videos {
		videos = append(videos, filepath.Join(directory, name))
	}
	mixed := FolderMixed(candidates)
	if match.Kind == MatchAmbiguous {
		return HandleResult{Status: "跳过", Detail: match.Reason}
	}
	var item *ItemRow
	matchedVideo := ""
	if len(videos) == 1 {
		matchedVideo = videos[0]
	}
	for _, video := range videos {
		found, err := db.FindItemForVideo(video, !mixed)
		if err != nil {
			return HandleResult{Status: "失败", Detail: err.Error()}
		}
		if found != nil {
			item = found
			matchedVideo = video
			break
		}
	}
	if item == nil && !mixed {
		found, err := db.FindItemAnyByDir(directory)
		if err != nil {
			return HandleResult{Status: "失败", Detail: err.Error()}
		}
		item = found
	}
	if item == nil {
		return HandleResult{Status: "跳过", Detail: "飞牛影视里还没有这个条目", Video: matchedVideo}
	}
	meta.NFOPath = nfoPath
	aliases := actorAliases()
	type castEntry struct {
		identity actorIdentity
		thumb    string
	}
	cast := map[string]*castEntry{}
	castOrder := []string{}
	for _, actor := range meta.Actors {
		identity, ok := aliases[actor.Name]
		if !ok {
			identity = actorIdentity{canonical: actor.Name}
		}
		existing, exists := cast[identity.canonical]
		if !exists {
			cast[identity.canonical] = &castEntry{identity: identity, thumb: actor.Thumb}
			castOrder = append(castOrder, identity.canonical)
		} else if existing.thumb == "" {
			existing.thumb = actor.Thumb
		}
	}
	changed := 0
	linked := []string{}
	linkedSet := map[string]bool{}
	tags := 0
	err = db.WithDeferred(func() error {
		var writeErr error
		changed, writeErr = db.UpdateItem(item.GUID, meta)
		if writeErr != nil {
			return writeErr
		}
		for _, canonical := range castOrder {
			entry := cast[canonical]
			identity := entry.identity
			personGUID, err := db.EnsurePerson(identity.canonical, entry.thumb, identity.names, item.GUID)
			if err != nil {
				return err
			}
			if personGUID == "" || linkedSet[personGUID] {
				continue
			}
			if _, err := db.LinkPerson(item.GUID, personGUID, len(linked)); err != nil {
				return err
			}
			if len(identity.names) > 0 {
				allNames := append([]string{identity.canonical}, identity.names...)
				if err := db.PruneActorAliasLinks(item.GUID, personGUID, allNames); err != nil {
					return err
				}
			}
			linked = append(linked, personGUID)
			linkedSet[personGUID] = true
		}
		var tagErr error
		tags, tagErr = db.SetTags(item.GUID, meta.Genres, "Genre")
		return tagErr
	})
	if err != nil {
		return HandleResult{Status: "失败", Detail: err.Error(), Video: matchedVideo, ItemGUID: item.GUID}
	}
	artwork := 0
	stamp := map[string]any{}
	artworkErrors := []string{}
	if settings != nil && !mixed {
		if settings.SyncArtwork {
			artwork, stamp, artworkErrors = SyncArtwork(db, item.GUID, directory, *settings, log, names, previousArtwork, verifyArtwork)
		}
	}
	if len(artworkErrors) > 0 {
		detail := fmt.Sprintf("字段 %d，演员 %d，标签 %d，图片写入失败：%s", changed, len(linked), tags, joinChinese(artworkErrors))
		if mixed {
			detail += "（多影片目录，跳过无法对应的通用封面/背景图）"
		}
		return HandleResult{Status: "失败", Detail: detail, Video: matchedVideo, ItemGUID: item.GUID}
	}
	if stamp != nil && len(stamp) > 0 {
		stamp["refs"] = stamp["refs"]
	}
	detail := fmt.Sprintf("字段 %d，演员 %d，标签 %d，图片 %d", changed, len(linked), tags, artwork)
	if mixed {
		detail += "（多影片目录，跳过无法对应的通用封面/背景图）"
	}
	return HandleResult{Status: "完成", Detail: detail, Video: matchedVideo, ItemGUID: item.GUID, Stamp: stamp}
}

// ---------- candidates ----------

// Candidate is one NFO to process in this run.
type Candidate struct {
	Key              string
	NFOPath          string
	VideoPath        string
	ItemGUID         string
	Reason           string
	Signature        string
	VerifyArtwork    bool
	OverviewBackfill bool
	OverviewOnly     bool
	Plot             string
	OverviewGUID     string
	Repair           string
	// Discovered marks a candidate found by the bounded incremental discovery
	// (absent from entries and pending) instead of a recorded/pending row.
	Discovered bool
}

func storedArtwork(entry Entry) map[string]any {
	if entry.Artwork == "" {
		return map[string]any{}
	}
	parsed := map[string]any{}
	decoder := json.NewDecoder(strings.NewReader(entry.Artwork))
	// Markers embed mtime_ns (~1.8e18), beyond float64 precision. UseNumber
	// keeps the exact integer digits so a stamp round-trips unchanged.
	decoder.UseNumber()
	if err := decoder.Decode(&parsed); err != nil {
		return map[string]any{}
	}
	return parsed
}

// artworkChanged mirrors runner._artwork_changed: true when the written WebP no
// longer matches the artwork source (content hash comparison, not stats).
func artworkChanged(settings BridgeSettings, entry Entry, nfoPath string) bool {
	if !settings.SyncArtwork {
		return false
	}
	stored := storedArtwork(entry)
	directory := filepath.Dir(nfoPath)
	sources := []struct{ kind, source string }{
		{"poster", findLocalImage(directory, []string{"poster", "cover"}, nil)},
		{"fanart", findLocalFanart(directory, nil)},
	}
	for _, item := range sources {
		if item.source == "" {
			continue
		}
		rawStamp, ok := stored[item.kind]
		if !ok {
			return true
		}
		stamp, ok := rawStamp.(map[string]any)
		if !ok {
			return true
		}
		marker, ok := markerList(item.source)
		if !ok || !sameMarker(stamp["src"], marker) {
			continue
		}
		digest := fileDigest(item.source)
		if digest != "" && digest != mapString(stamp, "hash") {
			return true
		}
		relative := mapString(stamp, "rel")
		if relative == "" {
			return true
		}
		targetMarker, hasTarget := artworkTargetMarker(settings.TrimImgDir, relative)
		if !hasTarget || !sameMarker(stamp["tgt"], targetMarker) {
			return true
		}
		guid := entry.ItemGUID
		if guid != "" {
			version, ok := PinVersionOf(guid, item.kind, relative)
			if !ok || version == 0 {
				return true
			}
			pinRel := mapString(PinEntryFor(guid, item.kind), "rel")
			if pinRel != "" && pinRel != relative {
				return true
			}
		}
	}
	return false
}

func candidatesForRun(settings BridgeSettings, mode, scope string, paths []string, log LogFn,
	mutate bool, state *State, signatures *RunCache) ([]Candidate, int, int, []Entry) {
	extensions := make([]string, 0, len(settings.MediaExts))
	for _, item := range settings.MediaExts {
		extensions = append(extensions, strings.ToLower(item))
	}
	if scope == "full" {
		dirs := []string{}
		for _, item := range settings.MediaDirs {
			if item != "" {
				dirs = append(dirs, item)
			}
		}
		nfoFiles := CollectNFOFiles(dirs, extensions)
		out := make([]Candidate, 0, len(nfoFiles))
		for _, path := range nfoFiles {
			out = append(out, Candidate{Key: PathKey(path), NFOPath: path, Reason: "full"})
		}
		return out, len(nfoFiles), 0, nil
	}
	if scope == "batch" {
		var rows []PendingEntry
		if len(paths) > 0 {
			rows = state.ForPaths(paths, extensions, "scrape-batch", signatures)
		} else {
			pending, _ := state.PendingEntries()
			rows = pending
		}
		allEntries, _ := state.Entries()
		known := map[string]Entry{}
		for _, entry := range allEntries {
			known[entry.Key] = entry
		}
		candidates := []Candidate{}
		unchanged := 0
		for _, row := range rows {
			stored, hasStored := known[row.Key]
			candidate := Candidate{Key: row.Key, NFOPath: row.NFOPath, VideoPath: row.VideoPath, Reason: row.Reason}
			if candidate.Reason == "" {
				candidate.Reason = "retry"
			}
			if hasStored && stored.Status != "failed" {
				current := Signature(row.NFOPath, extensions, signatures)
				if current != "" && current == stored.Signature {
					if !artworkChanged(settings, stored, row.NFOPath) {
						if mutate {
							_ = state.ClearPending(row.Key)
						}
						unchanged++
						continue
					}
					candidate.Reason = "artwork"
					candidate.VerifyArtwork = true
				}
			}
			candidates = append(candidates, candidate)
		}
		batchKnown := []Entry{}
		for _, row := range rows {
			if stored, ok := known[row.Key]; ok {
				batchKnown = append(batchKnown, stored)
			}
		}
		return candidates, 0, unchanged, batchKnown
	}
	known, _ := state.ScanEntries(extensions, signatures)
	changed := []Entry{}
	unchanged := 0
	for _, row := range known {
		if row.CurrentSignature == row.Signature {
			unchanged++
		} else {
			changed = append(changed, row)
		}
	}
	if unchanged < 0 {
		unchanged = 0
	}
	pending, _ := state.PendingEntries()
	candidatesByKey := map[string]Candidate{}
	order := []string{}
	knownByKey := map[string]Entry{}
	for _, row := range known {
		knownByKey[row.Key] = row
	}
	for _, row := range pending {
		stored, hasStored := knownByKey[row.Key]
		verifyArtwork := false
		if hasStored && stored.Status != "failed" {
			current := stored.CurrentSignature
			if current != "" && current == stored.Signature {
				if !artworkChanged(settings, stored, row.NFOPath) {
					if mutate {
						_ = state.ClearPending(row.Key)
					}
					unchanged++
					continue
				}
				verifyArtwork = true
			}
		}
		reason := row.Reason
		if reason == "" {
			reason = "retry"
		}
		candidatesByKey[row.Key] = Candidate{
			Key: row.Key, NFOPath: row.NFOPath, VideoPath: row.VideoPath,
			Reason: reason, VerifyArtwork: verifyArtwork,
		}
		order = append(order, row.Key)
	}
	for _, row := range changed {
		if _, exists := candidatesByKey[row.Key]; exists {
			continue
		}
		candidatesByKey[row.Key] = Candidate{
			Key: row.Key, NFOPath: row.NFOPath, VideoPath: row.VideoPath,
			Reason: "changed", Signature: row.Signature,
		}
		order = append(order, row.Key)
	}
	knownKeys := map[string]bool{}
	for key := range knownByKey {
		knownKeys[key] = true
	}
	pendingKeys := map[string]bool{}
	for _, row := range pending {
		pendingKeys[row.Key] = true
	}
	discovered, discoveredRemaining := discoverNew(settings, extensions, knownKeys, pendingKeys, mutate, state)
	for _, row := range discovered {
		if _, exists := candidatesByKey[row.Key]; exists {
			continue
		}
		candidatesByKey[row.Key] = row
		order = append(order, row.Key)
	}
	if len(discovered) > 0 && log != nil {
		tail := ""
		if discoveredRemaining > 0 {
			tail = fmt.Sprintf("，其余 %d 条留待后续轮次", discoveredRemaining)
		}
		logLines(log, fmt.Sprintf("发现 %d 条未登记的新 NFO（不在增量记录/待处理队列），本次处理 %d 条%s",
			len(discovered)+discoveredRemaining, len(discovered), tail), "")
	}
	if len(changed) > 0 && log != nil {
		logLines(log, fmt.Sprintf("检测到 %d 条已知条目变更，%d 条待重试/待处理", len(changed), len(pending)), "")
	}
	candidates := make([]Candidate, 0, len(order))
	for _, key := range order {
		candidates = append(candidates, candidatesByKey[key])
	}
	return candidates, len(known), unchanged, known
}

// rotateDiscovery mirrors runner._rotate_discovery: pick at most limit new
// keys after the stored cursor, wrapping once. An empty next cursor means this
// round covered the remaining new keys.
func rotateDiscovery(keys []string, cursor string, limit int) ([]string, string) {
	ordered := append([]string(nil), keys...)
	sort.Strings(ordered)
	if limit <= 0 || len(ordered) <= limit {
		return ordered, ""
	}
	start := 0
	if cursor != "" {
		// bisect_right: first key strictly greater than the cursor.
		start = sort.Search(len(ordered), func(i int) bool { return ordered[i] > cursor })
		if start >= len(ordered) {
			start = 0
		}
	}
	end := start + limit
	if end > len(ordered) {
		end = len(ordered)
	}
	selected := append([]string{}, ordered[start:end]...)
	if len(selected) < limit {
		selected = append(selected, ordered[:limit-len(selected)]...)
	}
	return selected, selected[len(selected)-1]
}

// discoverNew mirrors runner._discover_new: find NFOs on disk that are absent
// from entries and pending. Incremental used to trust recorded entries only, so
// an NFO written by another tool (or one whose state row was lost) stayed a raw
// fnOS Video until a manual full sync. CollectNFOFiles is the same matcher full
// mode uses (exact stem, movie.nfo fallback, mixed-folder rules), so a
// discovered entry resolves to the same video and result as full mode. Already
// registered entries are excluded, and a bounded cursor caps how many new
// entries one round handles.
func discoverNew(settings BridgeSettings, extensions []string, knownKeys map[string]bool,
	pendingKeys map[string]bool, mutate bool, state *State) ([]Candidate, int) {
	mediaDirs := []string{}
	for _, item := range settings.MediaDirs {
		if item != "" {
			mediaDirs = append(mediaDirs, item)
		}
	}
	if len(mediaDirs) == 0 {
		return nil, 0
	}
	fresh := map[string]string{}
	for _, path := range CollectNFOFiles(mediaDirs, extensions) {
		entryKey := PathKey(path)
		if knownKeys[entryKey] || pendingKeys[entryKey] {
			continue
		}
		fresh[entryKey] = path
	}
	cursor := state.DiscoveryCursor()
	if len(fresh) == 0 {
		if mutate && cursor != "" {
			// A previous round left a backlog cursor; the backlog is gone now.
			_ = state.SetDiscoveryCursor("")
		}
		return nil, 0
	}
	keys := make([]string, 0, len(fresh))
	for entryKey := range fresh {
		keys = append(keys, entryKey)
	}
	selected, nextCursor := rotateDiscovery(keys, cursor, DiscoveryLimit)
	if mutate && nextCursor != cursor {
		_ = state.SetDiscoveryCursor(nextCursor)
	}
	rows := make([]Candidate, 0, len(selected))
	for _, entryKey := range selected {
		rows = append(rows, Candidate{Key: entryKey, NFOPath: fresh[entryKey],
			Reason: "discovered", Discovered: true})
	}
	remaining := len(fresh) - len(rows)
	if remaining < 0 {
		remaining = 0
	}
	return rows, remaining
}

func signatureOrPrevious(nfoPath string, extensions []string, previous string, cache *RunCache) string {
	if current := Signature(nfoPath, extensions, cache); current != "" {
		return current
	}
	return previous
}

func nfoName(nfoPath string) string {
	dir := filepath.Base(filepath.Dir(strings.ReplaceAll(nfoPath, "\\", "/")))
	if dir == "" || dir == "." || dir == "/" {
		return filepath.Base(nfoPath)
	}
	return dir
}

// ---------- overview backfill ----------

func overviewProbe(settings BridgeSettings) *TrimDB {
	db, err := OpenTrimDB(TrimDBConfig{
		Path: settings.TrimDB, ImgRoot: settings.TrimImgDir,
		DryRun: true, Backup: false, Proxy: settings.Proxy, Overwrite: settings.Overwrite,
		DownloadImages: false, HTTPTimeout: settings.HTTPTimeout, MaxImgBytes: settings.MaxImgBytes,
		PathMap: settings.PathMap,
	})
	if err != nil {
		return nil
	}
	return db
}

func overviewForItem(db *TrimDB, guid string) (string, bool) {
	row, err := db.QueryOne("SELECT overview FROM item WHERE guid=?", guid)
	if err != nil || row == nil {
		return "", false
	}
	if row["overview"] == nil {
		return "", true
	}
	return pythonStr(row["overview"]), true
}

func overviewForRow(db *TrimDB, row Entry) (string, bool) {
	if row.ItemGUID != "" {
		if overview, ok := overviewForItem(db, row.ItemGUID); ok {
			return overview, true
		}
	}
	if row.VideoPath != "" && fileExists(row.VideoPath) {
		item, err := db.FindItemForVideo(row.VideoPath, true)
		if err == nil && item != nil {
			return overviewForItem(db, item.GUID)
		}
	}
	directory := filepath.Dir(strings.ReplaceAll(row.NFOPath, "\\", "/"))
	if directory != "" && directory != "." {
		item, err := db.FindItemAnyByDir(directory)
		if err == nil && item != nil {
			return overviewForItem(db, item.GUID)
		}
	}
	return "", false
}

func overviewMissingTargets(settings BridgeSettings, known []Entry, candidates []Candidate) ([]Candidate, []map[string]any) {
	if !settings.PlotBackfillEnabled {
		return nil, nil
	}
	rows := map[string]Candidate{}
	for _, row := range known {
		if row.Key != "" {
			rows[row.Key] = Candidate{Key: row.Key, NFOPath: row.NFOPath, VideoPath: row.VideoPath,
				ItemGUID: row.ItemGUID, Signature: row.Signature}
		}
	}
	candidateByKey := map[string]bool{}
	for _, candidate := range candidates {
		if candidate.Key == "" {
			continue
		}
		candidateByKey[candidate.Key] = true
		merged := rows[candidate.Key]
		merged.Key = candidate.Key
		if candidate.NFOPath != "" {
			merged.NFOPath = candidate.NFOPath
		}
		if candidate.VideoPath != "" {
			merged.VideoPath = candidate.VideoPath
		}
		rows[candidate.Key] = merged
	}
	if len(rows) == 0 {
		return nil, nil
	}
	db := overviewProbe(settings)
	if db == nil {
		return nil, nil
	}
	defer db.Close()
	if !db.HasColumn("item", "overview") {
		return nil, nil
	}
	guidToKeys := map[string][]string{}
	pathToKeys := map[string][]string{}
	for key, row := range rows {
		if row.ItemGUID != "" {
			guidToKeys[row.ItemGUID] = append(guidToKeys[row.ItemGUID], key)
		}
		if row.VideoPath != "" {
			host := db.ToHostPath(row.VideoPath)
			pathToKeys[host] = append(pathToKeys[host], key)
		}
	}
	if len(guidToKeys) == 0 && len(pathToKeys) == 0 {
		return nil, nil
	}
	queryIDs := func(column string, keys map[string][]string) []map[string]any {
		values := make([]string, 0, len(keys))
		for key := range keys {
			values = append(values, key)
		}
		sort.Strings(values)
		out := []map[string]any{}
		for start := 0; start < len(values); start += 400 {
			end := start + 400
			if end > len(values) {
				end = len(values)
			}
			chunk := values[start:end]
			placeholders := strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")
			args := make([]any, 0, len(chunk))
			for _, item := range chunk {
				args = append(args, item)
			}
			rows, err := db.QueryMaps("SELECT guid, path FROM item WHERE (overview IS NULL OR trim(overview)='') AND "+column+" IN ("+placeholders+")", args...)
			if err == nil {
				out = append(out, rows...)
			}
		}
		return out
	}
	itemRows := append(queryIDs("guid", guidToKeys), queryIDs("path", pathToKeys)...)
	emptyItem := map[string]string{}
	for _, item := range itemRows {
		guid := pythonStr(item["guid"])
		for _, key := range guidToKeys[guid] {
			emptyItem[key] = guid
		}
		path := pythonStr(item["path"])
		for _, key := range pathToKeys[path] {
			if _, exists := emptyItem[key]; !exists {
				emptyItem[key] = guid
			}
		}
	}
	if len(emptyItem) == 0 {
		return nil, nil
	}
	keys := make([]string, 0, len(emptyItem))
	for key := range emptyItem {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	missing := []map[string]any{}
	for _, key := range keys {
		row := rows[key]
		if row.NFOPath == "" || !fileExists(row.NFOPath) {
			continue
		}
		meta, err := ParseNFO(row.NFOPath)
		if err != nil || meta == nil {
			continue
		}
		plot := strings.TrimSpace(meta.Plot)
		if plot == "" {
			continue
		}
		missing = append(missing, map[string]any{
			"key": row.Key, "nfo_path": row.NFOPath, "video_path": row.VideoPath,
			"item_guid": rows[key].ItemGUID, "plot": plot, "overview_guid": emptyItem[key],
			"signature": row.Signature,
		})
	}
	targets := []Candidate{}
	for _, item := range missing {
		key := pythonStr(item["key"])
		if candidateByKey[key] {
			continue
		}
		targets = append(targets, Candidate{
			Key: key, NFOPath: pythonStr(item["nfo_path"]), VideoPath: pythonStr(item["video_path"]),
			Reason: "overview", OverviewBackfill: true, OverviewOnly: true,
			Plot: pythonStr(item["plot"]), OverviewGUID: pythonStr(item["overview_guid"]),
		})
	}
	return targets, missing
}

// ---------- repair candidates ----------

func samePath(left, right string) bool {
	return normcase(left) == normcase(right)
}

// repairCandidates mirrors runner._repair_candidates: unchanged rows whose fnOS
// target or artwork drifted out of date are re-synced instead of skipped.
func repairCandidates(settings BridgeSettings, known []Entry, processed map[string]bool) []Candidate {
	rows := []Entry{}
	for _, row := range known {
		if processed[row.Key] || row.Status != "succeeded" {
			continue
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		return nil
	}
	db := overviewProbe(settings)
	if db == nil {
		return nil
	}
	defer db.Close()
	wanted := []string{"guid", "path"}
	for _, column := range []string{"posters", "backdrops"} {
		if db.HasColumn("item", column) {
			wanted = append(wanted, column)
		}
	}
	guids := map[string]bool{}
	for _, row := range rows {
		if row.ItemGUID != "" {
			guids[row.ItemGUID] = true
		}
		for _, raw := range storedArtwork(row) {
			if stamp, ok := raw.(map[string]any); ok {
				for _, ref := range toStringSlice(stamp["refs"]) {
					if ref != "" {
						guids[ref] = true
					}
				}
			}
		}
	}
	guidList := make([]string, 0, len(guids))
	for guid := range guids {
		guidList = append(guidList, guid)
	}
	sort.Strings(guidList)
	byGUID := map[string]map[string]any{}
	for start := 0; start < len(guidList); start += 400 {
		end := start + 400
		if end > len(guidList) {
			end = len(guidList)
		}
		chunk := guidList[start:end]
		quoted := make([]string, 0, len(wanted))
		for _, column := range wanted {
			quoted = append(quoted, `"`+column+`"`)
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")
		args := make([]any, 0, len(chunk))
		for _, guid := range chunk {
			args = append(args, guid)
		}
		items, err := db.QueryMaps("SELECT "+strings.Join(quoted, ", ")+" FROM item WHERE guid IN ("+placeholders+")", args...)
		if err != nil {
			return nil
		}
		for _, item := range items {
			byGUID[pythonStr(item["guid"])] = item
		}
	}
	repairs := []Candidate{}
	for _, row := range rows {
		problems := []string{}
		guid := row.ItemGUID
		item, hasItem := byGUID[guid]
		if guid != "" && !hasItem {
			problems = append(problems, "条目已变更")
		} else if item != nil {
			candidates := []string{row.VideoPath}
			if row.NFOPath != "" {
				candidates = append(candidates, filepath.Dir(strings.ReplaceAll(row.NFOPath, "\\", "/")))
			}
			expected := []string{}
			for _, path := range candidates {
				if path != "" {
					expected = append(expected, db.ToHostPath(path))
				}
			}
			matched := false
			for _, path := range expected {
				if samePath(pythonStr(item["path"]), path) {
					matched = true
					break
				}
			}
			if len(expected) > 0 && !matched {
				problems = append(problems, "目标路径变化")
			}
		}
		for kind, raw := range storedArtwork(row) {
			stamp, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if _, knownKind := artworkColumns[kind]; !knownKind {
				continue
			}
			relative := mapString(stamp, "rel")
			if relative == "" || !fileExists(artworkTarget(settings.TrimImgDir, relative)) {
				problems = append(problems, kind+" 文件缺失")
			}
			if guid != "" {
				version, ok := PinVersionOf(guid, kind, relative)
				if !ok || version == 0 {
					problems = append(problems, kind+" 路径版本待迁移")
				} else {
					pinRel := mapString(PinEntryFor(guid, kind), "rel")
					if pinRel != "" && pinRel != relative {
						problems = append(problems, kind+" 与强刷版本不一致")
					}
				}
			}
			references := toStringSlice(stamp["refs"])
			if len(references) == 0 && guid != "" {
				references = []string{guid}
			}
			for _, reference := range references {
				target, exists := byGUID[reference]
				if !exists || target == nil {
					problems = append(problems, kind+" 引用目标缺失")
					break
				}
				if !artworkReference(db, reference, kind, relative) {
					problems = append(problems, kind+" 引用不符")
					break
				}
			}
		}
		if len(problems) > 0 {
			repairs = append(repairs, Candidate{
				Key: row.Key, NFOPath: row.NFOPath, VideoPath: row.VideoPath,
				Reason: "repair", Repair: joinChinese(problems), Signature: row.Signature,
			})
		}
	}
	return repairs
}

func toStringSlice(value any) []string {
	switch typed := value.(type) {
	case []string:
		return typed
	case []any:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			out = append(out, pythonStr(item))
		}
		return out
	}
	return nil
}

// ---------- summary ----------

// RunResult is one per-film result line.
type RunResult struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}

// Summary is the run_once structured result (mirrors the Python dict keys).
type Summary struct {
	DryRun              bool         `json:"dry_run"`
	Mode                string       `json:"mode"`
	ModeLabel           string       `json:"mode_label"`
	Scope               string       `json:"scope"`
	Resumed             bool         `json:"resumed"`
	BaselineCreated     bool         `json:"baseline_created"`
	AutoFull            bool         `json:"auto_full"`
	Checked             int          `json:"checked"`
	Unchanged           int          `json:"unchanged"`
	PendingBefore       int          `json:"pending_before"`
	PendingAfter        int          `json:"pending_after"`
	Subtitles           int          `json:"subtitles"`
	BatchID             string       `json:"batch_id"`
	StartedAt           float64      `json:"started_at"`
	FinishedAt          *float64     `json:"finished_at"`
	Duration            float64      `json:"duration"`
	Found               int          `json:"found"`
	Updated             int          `json:"updated"`
	Skipped             int          `json:"skipped"`
	Failed              int          `json:"failed"`
	Discovered          int          `json:"discovered"`
	PlotBackfillTotal   int          `json:"plot_backfill_total"`
	PlotBackfillPlanned int          `json:"plot_backfill_planned"`
	PlotBackfilled      int          `json:"plot_backfilled"`
	PlotBackfillFailed  int          `json:"plot_backfill_failed"`
	PlotBackfillSkipped int          `json:"plot_backfill_skipped"`
	PlotBackfillSamples []string     `json:"plot_backfill_samples"`
	Results             []RunResult  `json:"results"`
	Error               string       `json:"error"`
	ThumbAudit          *AuditResult `json:"thumb_audit"`
	ThumbDetected       int          `json:"thumb_detected"`
	ThumbRefreshed      int          `json:"thumb_refreshed"`
	ThumbFailed         int          `json:"thumb_failed"`
	ThumbUnverified     int          `json:"thumb_unverified"`
	ThumbConcurrentSkip int          `json:"thumb_concurrent_skip"`
}

func newSummary(dryRun bool, mode, scope string, resumed bool, stateStats StateStats) *Summary {
	return &Summary{
		DryRun: dryRun, Mode: mode, ModeLabel: ModeLabels[mode], Scope: scope, Resumed: resumed,
		PendingBefore: stateStats.Pending, PendingAfter: stateStats.Pending,
		StartedAt: nowSeconds(), Results: []RunResult{}, PlotBackfillSamples: []string{},
		ThumbAudit: &AuditResult{},
	}
}

// RunOptions are the optional run_once arguments.
type RunOptions struct {
	DryRun  bool
	Mode    string
	Scope   string
	Paths   []string
	Resumed bool
	// DataDir overrides fnos.DataDir for this run when non-empty.
	DataDir string
}

func finishSummary(summary *Summary, started time.Time) {
	now := nowSeconds()
	summary.FinishedAt = &now
	summary.Duration = round2(float64(time.Since(started)) / float64(time.Second))
}

func round2(v float64) float64 {
	return float64(int(v*100+0.5)) / 100
}

func copySummaryWithoutAudit(summary *Summary) *Summary { return summary }

// RunOnce mirrors runner.run_once. It always returns a summary; operational
// failures are reported in Summary.Error (as the Python function does).
func RunOnce(settings BridgeSettings, log LogFn, opts RunOptions) *Summary {
	if log == nil {
		log = func(string) {}
	}
	if opts.DataDir != "" {
		DataDir = opts.DataDir
	}
	startedTime := time.Now()
	mode := opts.Mode
	if mode == "" || mode == "full" {
		mode = "full"
	}
	if mode == "incremental" {
		mode = "manual"
	}
	scope := opts.Scope
	if scope == "" {
		switch mode {
		case "full":
			scope = "full"
		case "scrape-batch":
			scope = "batch"
		default:
			if mode == "scheduled" && settings.ScheduleMode == "full" {
				scope = "full"
			} else {
				scope = "incremental"
			}
		}
	}
	state := NewState(DataDir)
	stateStats, _ := state.Stats()
	summary := newSummary(opts.DryRun, mode, scope, opts.Resumed, stateStats)
	if scope != "full" && stateStats.BaselineAt == 0 {
		scope = "full"
		summary.Scope = scope
		summary.AutoFull = true
		logLines(log, "尚无增量基线，本次自动执行一次全库同步并建立基线", "WARN")
	}
	mediaDirs := []string{}
	for _, item := range settings.MediaDirs {
		if item != "" {
			mediaDirs = append(mediaDirs, item)
		}
	}
	unreachable := unreachableRoots(mediaDirs)
	if len(mediaDirs) > 0 && len(unreachable) == len(mediaDirs) {
		// A disconnected mount is not an empty library: keep entries/pending so a
		// reconnect resumes the same baseline instead of rebuilding it from zero.
		summary.Error = "媒体目录不可达：" + joinChinese(unreachable)
		summary.Failed = stateStats.Known
		logLines(log, summary.Error+"；已保留增量记录，恢复挂载后重试", "ERROR")
		runThumbAudit(settings, summary, log, scope, opts.DryRun)
		if count, err := state.PendingCount(); err == nil {
			summary.PendingAfter = count
		}
		summary.FinishedAt = ptrFloat(nowSeconds())
		summary.Duration = round2(float64(time.Since(startedTime)) / float64(time.Second))
		return summary
	}
	scopeLabel := map[string]string{"full": "全库", "batch": "本批刮削路径", "incremental": "增量"}[scope]
	logLines(log, fmt.Sprintf("开始%s同步（范围：%s）媒体目录 %s",
		ModeLabels[mode], scopeLabel, joinOr(mediaDirs, ", ", "(未配置)")), "")
	if len(settings.PathMap) > 0 {
		keys := make([]string, 0, len(settings.PathMap))
		for container := range settings.PathMap {
			keys = append(keys, container)
		}
		sort.Strings(keys)
		for _, container := range keys {
			logLines(log, fmt.Sprintf("路径映射：%s → %s", container, settings.PathMap[container]), "")
		}
	}
	extensions := make([]string, 0, len(settings.MediaExts))
	for _, item := range settings.MediaExts {
		extensions = append(extensions, strings.ToLower(item))
	}
	signatures := NewRunCache()
	candidates, checked, unchanged, known := candidatesForRun(settings, mode, scope, opts.Paths, log, !opts.DryRun, state, signatures)
	summary.Checked = checked
	summary.Unchanged = unchanged
	if len(unreachable) > 0 {
		logLines(log, "部分媒体目录不可达："+joinChinese(unreachable)+"；其条目保留，恢复挂载后再同步", "WARN")
	}
	remaining := make([]Candidate, 0, len(candidates))
	for _, row := range candidates {
		if fileExists(row.NFOPath) {
			remaining = append(remaining, row)
			continue
		}
		name := filepath.Base(filepath.Dir(strings.ReplaceAll(row.NFOPath, "\\", "/")))
		if name == "." || name == "/" {
			name = filepath.Base(row.NFOPath)
		}
		if insideRoot(row.NFOPath, unreachable) {
			summary.Failed++
			logLines(log, "[失败] "+name+"：媒体目录不可达，保留增量记录等待恢复", "ERROR")
			summary.Results = append(summary.Results, RunResult{Name: name, Status: "失败",
				Detail: "媒体目录不可达，保留增量记录等待恢复"})
			continue
		}
		_ = state.Forget(row.Key)
		summary.Failed++
		logLines(log, "[失败] "+name+"：NFO 已不存在，已移出增量队列", "ERROR")
		summary.Results = append(summary.Results, RunResult{Name: name, Status: "失败",
			Detail: "NFO 已不存在，已移出增量队列"})
	}
	candidates = remaining
	allEntries, _ := state.Entries()
	storedEntries := map[string]Entry{}
	for _, row := range allEntries {
		storedEntries[row.Key] = row
	}
	processed := map[string]bool{}
	for _, row := range candidates {
		processed[row.Key] = true
	}
	for _, row := range candidates {
		if row.Discovered {
			summary.Discovered++
		}
	}
	repairs := repairCandidates(settings, known, processed)
	if len(repairs) > 0 {
		logLines(log, fmt.Sprintf("检测到 %d 条飞牛目标/图片漂移，加入本次修复", len(repairs)), "")
		candidates = append(candidates, repairs...)
	}
	var overviewTargets []Candidate
	var overviewMissing []map[string]any
	if scope == "incremental" {
		// A discovered entry gets the full HandleNFO path (including plot), so it
		// never needs the overview-only backfill pass (that would parse it twice).
		baseCandidates := make([]Candidate, 0, len(candidates))
		for _, row := range candidates {
			if row.Discovered {
				continue
			}
			baseCandidates = append(baseCandidates, row)
		}
		overviewTargets, overviewMissing = overviewMissingTargets(settings, known, baseCandidates)
	}
	missingByKey := map[string]map[string]any{}
	for _, row := range overviewMissing {
		missingByKey[pythonStr(row["key"])] = row
	}
	changedKeys := map[string]bool{}
	for _, row := range known {
		if row.CurrentSignature != row.Signature {
			changedKeys[row.Key] = true
		}
	}
	for index := range candidates {
		row, ok := missingByKey[candidates[index].Key]
		if !ok {
			continue
		}
		candidates[index].OverviewBackfill = true
		candidates[index].Plot = pythonStr(row["plot"])
		candidates[index].OverviewGUID = pythonStr(row["overview_guid"])
		if candidates[index].Reason == "overview" && !changedKeys[candidates[index].Key] {
			candidates[index].OverviewOnly = true
		}
	}
	candidates = append(candidates, overviewTargets...)
	summary.PlotBackfillTotal = len(overviewMissing)
	summary.PlotBackfillPlanned = len(overviewMissing)
	for index, row := range overviewMissing {
		if index >= 5 {
			break
		}
		summary.PlotBackfillSamples = append(summary.PlotBackfillSamples, nfoName(pythonStr(row["nfo_path"])))
	}
	if len(overviewMissing) > 0 {
		sample := ""
		if len(summary.PlotBackfillSamples) > 0 {
			sample = "（样本：" + joinChinese(summary.PlotBackfillSamples) + "）"
		}
		logLines(log, fmt.Sprintf("检测到 %d 条 NFO 有简介但飞牛影视 overview 为空，本批只补同步这些条目%s",
			len(overviewMissing), sample), "")
	}
	summary.Found = len(candidates)
	if len(candidates) == 0 {
		if scope == "full" {
			logLines(log, "没有找到 NFO 文件", "")
		} else {
			logLines(log, "没有需要同步的变更", "")
		}
		if scope == "full" && !opts.DryRun {
			_ = state.RecordBaseline(0)
			summary.BaselineCreated = true
		}
		runThumbAudit(settings, summary, log, scope, opts.DryRun)
		if count, err := state.PendingCount(); err == nil {
			summary.PendingAfter = count
		}
		summary.FinishedAt = ptrFloat(nowSeconds())
		summary.Duration = round2(float64(time.Since(startedTime)) / float64(time.Second))
		return summary
	}
	batchID := ""
	if !opts.DryRun {
		batchID, _ = state.BeginBatch(mode, scope, len(candidates), opts.Resumed)
	}
	summary.BatchID = batchID
	logLines(log, fmt.Sprintf("本次处理 %d 条%s", summary.Found, map[bool]string{true: "（试运行）", false: ""}[opts.DryRun]), "")
	db, err := OpenTrimDB(TrimDBConfig{
		Path: settings.TrimDB, ImgRoot: settings.TrimImgDir,
		DryRun: opts.DryRun, Backup: settings.BackupDB, Proxy: settings.Proxy,
		Overwrite: settings.Overwrite, DownloadImages: settings.DownloadActorImages,
		HTTPTimeout: settings.HTTPTimeout, MaxImgBytes: settings.MaxImgBytes, PathMap: settings.PathMap,
	})
	if err != nil {
		logLines(log, "打开数据库失败："+err.Error(), "ERROR")
		summary.Error = "打开数据库失败：" + err.Error()
		summary.Failed += summary.Found
		runThumbAudit(settings, summary, log, scope, opts.DryRun)
		summary.FinishedAt = ptrFloat(nowSeconds())
		summary.Duration = round2(float64(time.Since(startedTime)) / float64(time.Second))
		if batchID != "" {
			_ = state.FinishBatch(batchID, summary)
		}
		return summary
	}
	logLines(log, "已连接飞牛影视数据库："+settings.TrimDB, "")
	handledVideos := map[string]bool{}
	handledOrder := []string{}
	pendingSuccess := []SuccessRow{}
	flushSuccess := func() {
		if len(pendingSuccess) == 0 {
			return
		}
		_, _ = state.MarkSuccessMany(pendingSuccess, mode)
		pendingSuccess = pendingSuccess[:0]
	}
	runErr := func() error {
		for _, candidate := range candidates {
			nfoPath := candidate.NFOPath
			entryKey := candidate.Key
			previousSignature := candidate.Signature
			name := filepath.Base(filepath.Dir(strings.ReplaceAll(nfoPath, "\\", "/")))
			if name == "." || name == "/" {
				name = filepath.Base(nfoPath)
			}
			overviewBackfill := candidate.OverviewBackfill
			discovered := candidate.Discovered
			stored := storedEntries[entryKey]
			previousArtwork := storedArtwork(stored)
			if candidate.OverviewOnly {
				plot := strings.TrimSpace(candidate.Plot)
				guid := candidate.OverviewGUID
				if plot == "" || guid == "" {
					summary.Skipped++
					summary.PlotBackfillSkipped++
					detail := "缺少可补同步的简介或飞牛条目"
					logLines(log, "[跳过] "+name+"："+detail, "WARN")
					summary.Results = append(summary.Results, RunResult{Name: name, Status: "跳过", Detail: detail})
					continue
				}
				if opts.DryRun {
					summary.Updated++
					detail := "试运行：将只补同步飞牛影视 overview（NFO 未变）"
					logLines(log, "[试运行] "+name+" → "+detail, "")
					summary.Results = append(summary.Results, RunResult{Name: name, Status: "完成", Detail: detail})
					continue
				}
				written, err := db.UpdateOverviewIfEmpty(guid, plot)
				if err != nil {
					summary.Failed++
					summary.PlotBackfillFailed++
					_ = state.MarkFailure(entryKey, nfoPath, err.Error(), "overview")
					logLines(log, "[失败] "+name+"：补同步飞牛简介失败："+err.Error(), "ERROR")
					summary.Results = append(summary.Results, RunResult{Name: name, Status: "失败",
						Detail: "补同步飞牛简介失败：" + err.Error()})
					continue
				}
				currentSignature := signatureOrPrevious(nfoPath, extensions, previousSignature, signatures)
				_ = state.MarkSuccess(entryKey, nfoPath, candidate.VideoPath, guid, currentSignature, mode, stored.Artwork)
				if written {
					summary.Updated++
					summary.PlotBackfilled++
					detail := "已只补同步飞牛影视 overview（NFO 未变）"
					logLines(log, "[完成] "+name+" → "+detail, "")
					summary.Results = append(summary.Results, RunResult{Name: name, Status: "完成", Detail: detail})
				} else {
					summary.Skipped++
					summary.PlotBackfillSkipped++
					detail := "飞牛简介已存在，未覆盖"
					logLines(log, "[跳过] "+name+" → "+detail, "")
					summary.Results = append(summary.Results, RunResult{Name: name, Status: "跳过", Detail: detail})
				}
				continue
			}
			result := HandleNFO(db, nfoPath, extensions, &settings, log, signatures,
				previousArtwork, scope == "full" || candidate.VerifyArtwork)
			if result.Status == "失败" && strings.Contains(result.Detail, "unreadable") {
				// handled as ordinary failure below
			}
			currentSignature := signatureOrPrevious(nfoPath, extensions, previousSignature, signatures)
			status := result.Status
			detail := result.Detail
			if result.Status == "失败" && result.ItemGUID == "" && result.Detail != "" && strings.HasPrefix(result.Detail, "字段") == false && result.Stamp == nil && result.Video == "" && result.Status == "解析失败" {
				// parse failures count as failed, not skipped
			}
			switch status {
			case "完成":
				summary.Updated++
				if overviewBackfill && !opts.DryRun {
					summary.PlotBackfilled++
				}
				if result.Video != "" && !handledVideos[result.Video] {
					handledVideos[result.Video] = true
					handledOrder = append(handledOrder, result.Video)
				}
				if discovered {
					detail += "；新发现的未登记 NFO"
				}
				if overviewBackfill {
					detail += "；已补同步飞牛影视缺失简介"
				}
				logLines(log, "[完成] "+name+" → 已更新（"+detail+"）", "")
				if !opts.DryRun {
					artwork := stored.Artwork
					if len(result.Stamp) > 0 {
						if encoded, err := marshalCompactSorted(result.Stamp); err == nil {
							artwork = string(encoded)
						}
					}
					pendingSuccess = append(pendingSuccess, SuccessRow{
						Key: entryKey, NFOPath: nfoPath, VideoPath: result.Video,
						ItemGUID: result.ItemGUID, Signature: currentSignature, Artwork: artwork,
					})
					if len(pendingSuccess) >= 50 {
						flushSuccess()
					}
				}
			case "跳过":
				summary.Skipped++
				if overviewBackfill {
					summary.PlotBackfillSkipped++
				}
				if discovered {
					detail += "；新发现的未登记 NFO"
				}
				logLines(log, "[跳过] "+name+" → "+detail, "")
				if !opts.DryRun {
					_ = state.MarkSkipped(entryKey, nfoPath, result.Video, currentSignature, mode, "")
				}
			default:
				summary.Failed++
				if overviewBackfill {
					summary.PlotBackfillFailed++
				}
				if discovered {
					detail += "；新发现的未登记 NFO"
				}
				logLines(log, "[失败] "+name+"："+detail, "ERROR")
				if !opts.DryRun {
					_ = state.MarkFailure(entryKey, nfoPath, detail, "retry")
				}
			}
			summary.Results = append(summary.Results, RunResult{Name: name, Status: status, Detail: detail})
		}
		return nil
	}()
	_ = runErr
	if !opts.DryRun && len(pendingSuccess) > 0 {
		if _, err := state.MarkSuccessMany(pendingSuccess, mode); err != nil {
			logLines(log, "同步进度写入失败："+err.Error(), "WARN")
		}
	}
	_ = db.Close()

	runThumbAudit(settings, summary, log, scope, opts.DryRun)

	if !opts.DryRun && settings.SyncSubtitles && len(handledOrder) > 0 && RefreshSubtitles != nil {
		message, count := RefreshSubtitles(handledOrder)
		summary.Subtitles = count
		level := "INFO"
		if strings.HasPrefix(message, "飞牛字幕刷新失败") {
			level = "WARN"
		}
		logLines(log, message, level)
	}
	if scope == "full" && !opts.DryRun {
		_ = state.RecordBaseline(len(candidates))
		summary.BaselineCreated = true
	}
	if count, err := state.PendingCount(); err == nil {
		summary.PendingAfter = count
	}
	if batchID != "" {
		_ = state.FinishBatch(batchID, summary)
	}
	summary.FinishedAt = ptrFloat(nowSeconds())
	summary.Duration = round2(float64(time.Since(startedTime)) / float64(time.Second))
	scopeWord := "增量"
	if scope == "full" {
		scopeWord = "全库"
	} else if scope == "batch" {
		scopeWord = "本批"
	}
	logLines(log, fmt.Sprintf("同步结束（%s/%s）：成功 %d（补简介 %d），跳过 %d，失败 %d，用时 %.2f 秒",
		summary.ModeLabel, scopeWord, summary.Updated, summary.PlotBackfilled,
		summary.Skipped, summary.Failed, summary.Duration), "")
	return summary
}

func ptrFloat(v float64) *float64 { return &v }

func joinOr(items []string, sep, empty string) string {
	if len(items) == 0 {
		return empty
	}
	return strings.Join(items, sep)
}

func runThumbAudit(settings BridgeSettings, summary *Summary, log LogFn, scope string, dryRun bool) {
	result := AuditRun(settings, log, AuditOptions{Scope: scope, DryRun: dryRun})
	summary.ThumbAudit = result
	summary.ThumbDetected = result.Detected
	summary.ThumbRefreshed = result.Refreshed
	summary.ThumbFailed = result.Failed
	summary.ThumbUnverified = result.Unverified
	summary.ThumbConcurrentSkip = result.ConcurrentSkip
	if result.Checked > 0 && (result.Detected > 0 || result.Failed > 0 || result.Unverified > 0) {
		word := "轮巡"
		if scope == "full" {
			word = "全库"
		}
		logLines(log, fmt.Sprintf("飞牛 400px 展示图巡检（%s）：检查 %d，检测 %d，刷新 %d，失败 %d，未能验证 %d，并发跳过 %d",
			word, result.Checked, result.Detected, result.Refreshed, result.Failed, result.Unverified, result.ConcurrentSkip), "")
	}
}
