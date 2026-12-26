package artwork

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"javsp-go/internal/tasks"
)

// getTaskRecord mirrors tasks.get_task_record (task_store.record), memoized for
// the detail artwork fan-out (259 M-3): every cover/fanart/backdrop/preview/
// playback request used to re-run the same SQLite query + payload parse.
func (s *Service) getTaskRecord(ctx context.Context, id string, logs bool) (map[string]any, error) {
	if s.deps.Tasks == nil {
		return nil, nil
	}
	kind := "task-record:0"
	if logs {
		kind = "task-record:1"
	}
	return s.memoizeRecord(kind, id, func() (map[string]any, error) {
		record, err := s.deps.Tasks.Record(ctx, id, logs)
		if err != nil {
			return nil, err
		}
		if record == nil {
			return nil, nil
		}
		return map[string]any(record), nil
	})
}

// getFilmDetail mirrors server._film_detail's item lookup (task record first,
// then durable catalog detail). Collection enrichment/NFO decoration is not
// required by the artwork routes.
func (s *Service) getFilmDetail(ctx context.Context, id string) map[string]any {
	if id == "" {
		return nil
	}
	if item, err := s.getTaskRecord(ctx, id, true); err == nil && item != nil {
		return item
	}
	if s.deps.Tasks != nil {
		if detail, _ := s.memoizeRecord("catalog-detail", id, func() (map[string]any, error) {
			detail, err := s.deps.Tasks.CatalogDetail(ctx, id)
			if err != nil {
				return nil, err
			}
			return detail, nil
		}); detail != nil {
			return detail
		}
	}
	return nil
}

// catalogArtworkRecord mirrors task_store.catalog_artwork_record (payload only),
// memoized like getTaskRecord for the image fan-out.
func (s *Service) catalogArtworkRecord(ctx context.Context, id string) map[string]any {
	if s.deps.Tasks == nil {
		return nil
	}
	record, _ := s.memoizeRecord("catalog-artwork", id, func() (map[string]any, error) {
		value, err := s.deps.Tasks.CatalogArtworkRecord(ctx, id)
		if err != nil {
			return nil, err
		}
		return value, nil
	})
	return record
}

func mapValue(parent map[string]any, key string) map[string]any {
	if parent == nil {
		return nil
	}
	return asMap(parent[key])
}

func taskInputDirectory(task map[string]any) string {
	if task == nil {
		return ""
	}
	return stringOf(task["input_directory"])
}

// resolvedImageOutput mirrors tasks._resolved_image_output.
func resolvedImageOutput(task map[string]any, output map[string]any) map[string]any {
	out := deepCopyMap(output)
	if out == nil {
		out = map[string]any{}
	}
	var generated []string
	if organizer := mapValue(task, "file_organizer"); organizer != nil {
		generated = stringList(organizer["generated_files"])
	}
	for _, key := range []string{"fanart_file", "poster_file"} {
		value := trimmed(out[key])
		if value == "" {
			continue
		}
		original := value
		if fileExists(original) {
			continue
		}
		origDir := filepath.Dir(original)
		origStem := stemOnly(filepath.Base(original))
		var candidates []string
		for _, gen := range generated {
			if gen == "" {
				continue
			}
			if filepath.Dir(gen) == origDir && stemOnly(filepath.Base(gen)) == origStem && imageExtensions[suffixOf(gen)] {
				candidates = append(candidates, gen)
			}
		}
		for _, ext := range []string{".jpeg", ".jpg", ".png", ".webp"} {
			candidates = append(candidates, strings.TrimSuffix(original, filepath.Ext(original))+ext)
		}
		seen := map[string]bool{}
		for _, candidate := range candidates {
			if seen[candidate] {
				continue
			}
			seen[candidate] = true
			if candidate != original && fileExists(candidate) {
				out[key] = candidate
				break
			}
		}
	}
	return out
}

// stemOnly drops one trailing extension (Python Path.stem) without casefolding.
func stemOnly(name string) string {
	idx := strings.LastIndex(name, ".")
	if idx <= 0 {
		return name
	}
	return name[:idx]
}

// taskImageOutput resolves the task's image_output (falling back to the legacy
// progress event stream when the record only carries progress).
func (s *Service) taskImageOutput(ctx context.Context, taskID string, task map[string]any) map[string]any {
	output := mapValue(task, "image_output")
	if output == nil {
		legacy := task
		if record, err := s.getTaskRecord(ctx, taskID, true); err == nil && record != nil {
			legacy = record
		}
		output = mapValue(legacyProgress(legacy), "output")
		if output == nil {
			output = mapValue(mapValue(legacy, "progress"), "output")
		}
	}
	return resolvedImageOutput(task, output)
}

// progressOutput returns the merged output map used by fanart/backdrop reads:
// progress.output updated by truthy image_output entries.
func mergedOutput(task map[string]any) map[string]any {
	merged := map[string]any{}
	if progress := mapValue(task, "progress"); progress != nil {
		if out := mapValue(progress, "output"); out != nil {
			for k, v := range out {
				merged[k] = v
			}
		}
	}
	if output := mapValue(task, "image_output"); output != nil {
		for k, v := range output {
			if pythonTruthy(v) {
				merged[k] = v
			}
		}
	}
	return merged
}

// coverPaths mirrors tasks._cover_paths.
func coverPaths(inputPath string, output map[string]any) []string {
	posterValue := trimmed(output["poster_file"])
	rootValue := trimmed(output["save_dir"])
	if strings.TrimSpace(inputPath) == "" && rootValue == "" {
		return nil
	}
	target := inputPath
	var root string
	recursive := false
	if rootValue != "" && isDir(rootValue) {
		root = rootValue
		recursive = true
	} else if isDir(target) {
		root = target
		recursive = true
	} else {
		root = filepath.Dir(target)
		recursive = false
	}
	stem := ""
	var ownFolder string
	if info, err := os.Stat(target); err == nil && !info.IsDir() {
		stem = strings.ToLower(stemOnly(filepath.Base(target)))
		if abs, err := filepath.Abs(filepath.Dir(target)); err == nil {
			ownFolder = abs
		}
	}
	names := map[string]bool{}
	if stem != "" {
		names[stem] = true
		names[stem+"-poster"] = true
		names[stem+"-cover"] = true
	}
	scanRoot := root
	scanRecursive := recursive
	if posterValue != "" {
		scanRoot = filepath.Dir(posterValue)
		scanRecursive = false
	}
	type foundEntry struct {
		path    string
		rank    int
		mtime   int64
		nameLow string
		key     stillStatKey
		ok      bool
	}
	found := map[string]foundEntry{}
	add := func(item string, info os.FileInfo) {
		base := filepath.Base(item)
		if info.IsDir() || !imageExtensions[suffixOf(base)] {
			return
		}
		stemLower := strings.ToLower(stemOnly(base))
		rank := -1
		switch stemLower {
		case "poster":
			rank = 0
		case "cover":
			rank = 1
		default:
			return
		}
		rel, err := filepath.Rel(scanRoot, item)
		if err != nil {
			return
		}
		parts := splitPathParts(rel)
		if len(parts) > 5 {
			return
		}
		if scanRecursive && stem != "" && len(parts) > 1 {
			inOwn := false
			if ownFolder != "" {
				if abs, err := filepath.Abs(item); err == nil {
					if relOwn, err := filepath.Rel(ownFolder, abs); err == nil && relOwn != ".." && !strings.HasPrefix(relOwn, ".."+string(filepath.Separator)) {
						inOwn = true
					}
				}
			}
			named := false
			for _, part := range parts[:len(parts)-1] {
				if names[strings.ToLower(part)] {
					named = true
					break
				}
			}
			if !inOwn && !named {
				return
			}
		}
		key, ok := statKeyOf(item, info)
		found[item] = foundEntry{path: item, rank: rank, mtime: info.ModTime().UnixNano(), nameLow: strings.ToLower(base), key: key, ok: ok}
	}
	if scanRoot != "" && isDir(scanRoot) {
		walk := func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if !scanRecursive && path != scanRoot {
					return filepath.SkipDir
				}
				return nil
			}
			if info, err := d.Info(); err == nil {
				add(path, info)
			}
			return nil
		}
		if scanRecursive {
			_ = filepath.WalkDir(scanRoot, walk)
		} else {
			entries, err := os.ReadDir(scanRoot)
			if err != nil {
				return nil
			}
			for _, entry := range entries {
				if entry.IsDir() {
					continue
				}
				if info, err := entry.Info(); err == nil {
					add(filepath.Join(scanRoot, entry.Name()), info)
				}
			}
		}
	}
	if posterValue != "" {
		if info, err := os.Stat(posterValue); err == nil && !info.IsDir() {
			if _, seen := found[posterValue]; !seen {
				stemLower := strings.ToLower(stemOnly(filepath.Base(posterValue)))
				rank := -1
				switch stemLower {
				case "poster":
					rank = 0
				case "cover":
					rank = 1
				}
				key, ok := statKeyOf(posterValue, info)
				found[posterValue] = foundEntry{path: posterValue, rank: rank, mtime: info.ModTime().UnixNano(), nameLow: strings.ToLower(filepath.Base(posterValue)), key: key, ok: ok}
			}
		}
	}
	// Cover order memoized under the candidate stat vector: a warm cover
	// revalidation (304) skips the scan's ranking/sorting.
	candidates := make([]galleryCandidate, 0, len(found))
	for path, entry := range found {
		candidates = append(candidates, galleryCandidate{path: path, key: entry.key, ok: entry.ok})
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].path < candidates[j].path })
	return orderedGalleryPaths("cover", candidates, func() []string {
		list := make([]foundEntry, 0, len(found))
		for _, entry := range found {
			list = append(list, entry)
		}
		sort.SliceStable(list, func(i, j int) bool {
			if list[i].rank != list[j].rank {
				return list[i].rank < list[j].rank
			}
			if list[i].mtime != list[j].mtime {
				return list[i].mtime > list[j].mtime
			}
			if list[i].nameLow != list[j].nameLow {
				return list[i].nameLow < list[j].nameLow
			}
			// Deterministic tiebreak (two folders holding the same-named card
			// with the same nanosecond mtime): Python kept the walk order.
			return list[i].path < list[j].path
		})
		if len(list) > 12 {
			list = list[:12]
		}
		out := make([]string, len(list))
		for i, entry := range list {
			out[i] = entry.path
		}
		return out
	})
}

func splitPathParts(rel string) []string {
	if rel == "." || rel == "" {
		return nil
	}
	return strings.FieldsFunc(filepath.ToSlash(rel), func(r rune) bool { return r == '/' })
}

// fanartCandidates collects the ordered extrafanart candidate list that
// tasks._fanart_paths filters: one stat per gallery file, sorted by the
// case-folded base name then full path. The directory scan is memoized per
// root with directory-signature validation and a short TTL (259 M-3), so the
// N fanart requests of one detail open enumerate the directory once.
func (s *Service) fanartGalleryCandidates(inputPath string, output map[string]any) []galleryCandidate {
	root, recursive, ok := fanartRootFor(inputPath, output)
	if !ok {
		return nil
	}
	return s.fanartCandidatesForRoot(root, recursive)
}

// fanartPaths mirrors tasks._fanart_paths.
func (s *Service) fanartPaths(inputPath string, output map[string]any, includePlaceholders bool) []string {
	candidates := s.fanartGalleryCandidates(inputPath, output)
	if includePlaceholders {
		out := make([]string, 0, len(candidates))
		for _, candidate := range candidates {
			out = append(out, candidate.path)
		}
		return out
	}
	// Placeholder filter + dedup, answered from the stat-vector-keyed gallery
	// cache; a warm revalidation never re-enters the decode/signature path.
	return decideGallery("fanart", candidates)
}

// fanartPathZero returns tasks._fanart_paths(input, output)[0] without
// decoding every still in the gallery (189·P15).
//
// The first non-placeholder candidate is always still index 0: StillDuplicates
// starts empty, so its first add can never be rejected as a duplicate. Python's
// is_placeholder only samples pixels when the raw aspect is within 0.015 of
// 90/122 (the DMM NOW PRINTING shape), and validate_image failures are treated
// as "not a placeholder"; checking the image header aspect plus readability
// therefore yields the exact same first still while skipping the pure-Go
// decode + 32x32 LANCZOS signature of every other file. A cold GO process
// serving a PY-written derivative cache hit (the NAS 4.35s fanart/0 first hit)
// pays one readdir + one header/read instead of decoding the whole gallery.
func (s *Service) fanartPathZero(inputPath string, output map[string]any) string {
	path, _ := s.fanartPathZeroContext(context.Background(), inputPath, output)
	return path
}

// fanartPathZeroContext is fanartPathZero with cancellation checkpoints before
// each candidate's header/placeholder read.
func (s *Service) fanartPathZeroContext(ctx context.Context, inputPath string, output map[string]any) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	for _, candidate := range s.fanartGalleryCandidates(inputPath, output) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if !candidate.ok {
			continue
		}
		// Header-only placeholder verdict (candidatePlaceholder): shared with
		// the signature cache when the gallery is decoded for another index.
		if candidatePlaceholder(candidate.key) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		// Python: StillDuplicates.add raises OSError on an unreadable file and
		// tasks._unique_stills skips it.
		if file, err := os.Open(candidate.key.path); err != nil {
			continue
		} else {
			_ = file.Close()
		}
		return candidate.path, nil
	}
	return "", nil
}

// fanartPathAt returns tasks._fanart_paths(input, output)[index] for index > 0
// with a lazy prefix decision (189·193): the cold detail paint requests
// fanart/1..5 at once, and each of those used to decode the WHOLE gallery
// (placeholder verdict + 32x32 LANCZOS dedup signature for every still) even
// though index N is decided by the first N+1 distinct stills.
//
// Semantics are decideGallery's exactly: candidates in gallery order, header
// placeholder filter (candidatePlaceholder), then StillDuplicates (exact
// digest + near-duplicate thumbnail) in the same order. Only the prefix needed
// to reach index+1 kept stills is decoded (one batch, warmed in parallel and
// shared with any concurrent detail/other fanart request through
// computeStillShared). If the gallery's decided order is already memoized the
// index is answered from the digest cache without any decode.
func (s *Service) fanartPathAt(inputPath string, output map[string]any, index int) string {
	path, _ := s.fanartPathAtContext(context.Background(), inputPath, output, index)
	return path
}

// fanartPathAtContext is fanartPathAt with cancellation checkpoints before
// every prefix batch/decode. Already-started decodes finish (their per-file
// decision is complete and may be shared); unstarted candidates are dropped
// when the image request is canceled by navigation or a version switch.
func (s *Service) fanartPathAtContext(ctx context.Context, inputPath string, output map[string]any, index int) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	candidates := s.fanartGalleryCandidates(inputPath, output)
	if cached, ok := galleryOrders.get(galleryDigest("fanart", candidates)); ok {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if index >= 0 && index < len(cached) {
			return cached[index], nil
		}
		return "", nil
	}
	duplicates := newStillDuplicates()
	kept := 0
	scanned := 0
	var batch []galleryCandidate
	for scanned < len(candidates) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		// Collect just enough non-placeholder candidates to cover the remaining
		// positions; a duplicate inside the batch extends the loop by one.
		batch = batch[:0]
		need := index + 1 - kept
		for scanned < len(candidates) && len(batch) < need {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			candidate := candidates[scanned]
			scanned++
			if !candidate.ok || candidatePlaceholder(candidate.key) {
				continue
			}
			batch = append(batch, candidate)
		}
		if len(batch) == 0 {
			break
		}
		keys := make([]stillStatKey, 0, len(batch))
		for _, candidate := range batch {
			keys = append(keys, candidate.key)
		}
		// Parallel decode of the prefix batch; coalesced per key with the
		// concurrent detail ClassifyStills warm and the other fanart requests.
		// A canceled request drops the unstarted jobs and returns ctx.Err
		// before writing/returning a partial answer.
		WarmStillKeysContext(ctx, keys)
		if err := ctx.Err(); err != nil {
			return "", err
		}
		for _, candidate := range batch {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			if placeholderForKey(candidate.key, candidate.ok) {
				continue
			}
			distinct, err := duplicates.addKeyContext(ctx, candidate.key, candidate.ok)
			if err != nil {
				if ctx.Err() != nil {
					return "", ctx.Err()
				}
				continue
			}
			if !distinct {
				continue
			}
			if kept == index {
				return candidate.path, nil
			}
			kept++
		}
	}
	return "", nil
}

// uniqueStills mirrors tasks._unique_stills using StillDuplicates.
func uniqueStills(paths []string) []string {
	out, _ := uniqueStillsContext(context.Background(), paths)
	return out
}

func uniqueStillsContext(ctx context.Context, paths []string) ([]string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	seen := newStillDuplicates()
	out := make([]string, 0, len(paths))
	for _, path := range paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		key, ok := stillKey(path)
		distinct, err := seen.addKeyContext(ctx, key, ok)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			continue
		}
		if distinct {
			out = append(out, path)
		}
	}
	return out, nil
}

// liveArtworkPaths mirrors tasks._live_artwork_paths.
func liveArtworkPaths(task map[string]any, kind string) []string {
	if stringOf(task["status"]) != "running" {
		return nil
	}
	live := mapValue(task, "live_artwork")
	if live == nil {
		return nil
	}
	var paths []string
	for _, raw := range stringList(live[kind]) {
		if fileExists(raw) {
			paths = append(paths, raw)
		}
	}
	sort.SliceStable(paths, func(i, j int) bool {
		ni := strings.ToLower(filepath.Base(paths[i]))
		nj := strings.ToLower(filepath.Base(paths[j]))
		if ni != nj {
			return ni < nj
		}
		return paths[i] < paths[j]
	})
	return paths
}

func livePosterPaths(task map[string]any) []string {
	output := mapValue(task, "image_output")
	if output == nil {
		if progress := mapValue(task, "progress"); progress != nil {
			output = mapValue(progress, "output")
		}
	}
	target := trimmed(resolvedImageOutput(task, output)["poster_file"])
	if target == "" {
		return nil
	}
	want := normCaseAbs(target)
	var out []string
	for _, path := range liveArtworkPaths(task, "cover") {
		if normCaseAbs(path) == want {
			out = append(out, path)
		}
	}
	return out
}

func normCaseAbs(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	return strings.ToLower(abs)
}

// getCoverPath mirrors tasks.get_cover_path.
func (s *Service) getCoverPath(ctx context.Context, taskID string, index int, includeExisting bool) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	task, err := s.getTaskRecord(ctx, taskID, false)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", nil
	}
	if task == nil {
		task = s.catalogArtworkRecord(ctx, taskID)
	}
	if task == nil || index < 0 {
		return "", nil
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	status := stringOf(task["status"])
	if status == "queued" || status == "running" {
		live := livePosterPaths(task)
		if len(live) > 0 || !includeExisting {
			if index < len(live) {
				return live[index], nil
			}
			return "", nil
		}
	}
	if override := mapValue(task, "artwork_override"); override != nil {
		if _, has := override["cover"]; has {
			var paths []string
			for _, p := range stringList(override["cover"]) {
				if fileExists(p) {
					paths = append(paths, p)
				}
			}
			if strings.HasPrefix(taskID, "indexed-") && len(stringList(override["cover"])) > 0 {
				video := taskInputDirectory(task)
				videoStem := strings.ToLower(stemOnly(filepath.Base(video)))
				matched := false
				for _, path := range paths {
					stem := strings.ToLower(stemOnly(filepath.Base(path)))
					if stem == "poster" || stem == videoStem+"-poster" {
						matched = true
						break
					}
				}
				if !matched {
					// media_index lookup is not ported; keep the override list.
				}
			}
			if index < len(paths) {
				return paths[index], nil
			}
			return "", nil
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	output := s.taskImageOutput(ctx, taskID, task)
	paths := coverPaths(taskInputDirectory(task), output)
	fallbackCover := s.dataPath("task-covers", taskID+".jpg")
	if fileExists(fallbackCover) && !containsString(paths, fallbackCover) {
		paths = append(paths, fallbackCover)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if index < len(paths) {
		return paths[index], nil
	}
	return "", nil
}

// getFanartPath mirrors tasks.get_fanart_path.
func (s *Service) getFanartPath(ctx context.Context, taskID string, index int) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	task, err := s.getTaskRecord(ctx, taskID, false)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", nil
	}
	if task == nil {
		task = s.catalogArtworkRecord(ctx, taskID)
	}
	if task == nil || index < 0 {
		return "", nil
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	live := liveArtworkPaths(task, "fanart")
	hasLiveKey := false
	if liveArtwork := mapValue(task, "live_artwork"); liveArtwork != nil {
		if _, ok := liveArtwork["fanart"]; ok {
			hasLiveKey = true
		}
	}
	if len(live) > 0 || (stringOf(task["status"]) == "running" && hasLiveKey) {
		if index < len(live) {
			return live[index], nil
		}
		return "", nil
	}
	if override := mapValue(task, "artwork_override"); override != nil {
		if _, has := override["fanart"]; has {
			var paths []string
			for _, p := range stringList(override["fanart"]) {
				if err := ctx.Err(); err != nil {
					return "", err
				}
				if fileExists(p) && !isPlaceholder(p) {
					paths = append(paths, p)
				}
			}
			paths, err = uniqueStillsContext(ctx, paths)
			if err != nil {
				return "", err
			}
			if index < len(paths) {
				return paths[index], nil
			}
			return "", nil
		}
	}
	output := mapValue(task, "image_output")
	if output == nil {
		if progress := mapValue(task, "progress"); progress != nil {
			output = mapValue(progress, "output")
		}
	}
	if len(output) == 0 {
		legacy := task
		if record, err := s.getTaskRecord(ctx, taskID, true); err == nil && record != nil {
			legacy = record
		}
		output = mapValue(legacyProgress(legacy), "output")
	}
	if index == 0 {
		path, err := s.fanartPathZeroContext(ctx, taskInputDirectory(task), output)
		if err != nil {
			return "", err
		}
		if path != "" {
			return path, nil
		}
		return "", nil
	}
	path, err := s.fanartPathAtContext(ctx, taskInputDirectory(task), output, index)
	if err != nil {
		return "", err
	}
	return path, nil
}

// getBackdropPath mirrors tasks.get_backdrop_path.
func (s *Service) getBackdropPath(ctx context.Context, taskID string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	task, err := s.getTaskRecord(ctx, taskID, false)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", nil
	}
	if task == nil {
		task = s.catalogArtworkRecord(ctx, taskID)
	}
	if task == nil {
		return "", nil
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	output := mergedOutput(task)
	if trimmed(output["fanart_file"]) == "" {
		legacy := task
		if record, err := s.getTaskRecord(ctx, taskID, true); err == nil && record != nil {
			legacy = record
		}
		if parsed := mapValue(legacyProgress(legacy), "output"); parsed != nil {
			output = parsed
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	output = resolvedImageOutput(task, output)
	value := trimmed(output["fanart_file"])
	if value != "" && imageExtensions[suffixOf(value)] && fileExists(value) {
		return value, nil
	}
	target := taskInputDirectory(task)
	root := filepath.Dir(target)
	if isDir(target) {
		root = target
	}
	stem := ""
	if fileExists(target) {
		stem = strings.ToLower(stemOnly(filepath.Base(target)))
	}
	// One ReadDir serves both the video count and the candidate list (259
	// M-3); the old code read the same directory twice and then stat'ed every
	// matching candidate again through fileExists.
	backdropDirReads.Add(1)
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", nil
	}
	videos := 0
	for _, entry := range entries {
		if !entry.IsDir() && videoExtensions[suffixOf(entry.Name())] {
			videos++
		}
	}
	sorted := append([]os.DirEntry(nil), entries...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name() < sorted[j].Name() })
	patterns := []string{"fanart.*"}
	if stem != "" {
		patterns = append(patterns, stem+"-fanart.*")
	}
	for _, pattern := range patterns {
		for _, entry := range sorted {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			name := entry.Name()
			lower := strings.ToLower(name)
			matched := false
			switch {
			case strings.HasPrefix(pattern, "fanart."):
				matched = strings.HasPrefix(lower, "fanart.")
			default:
				matched = strings.HasPrefix(lower, strings.ToLower(pattern[:len(pattern)-1]))
			}
			if !matched || !imageExtensions[suffixOf(name)] {
				continue
			}
			if !backdropEntryIsFile(root, entry) {
				continue
			}
			if stem != "" && videos > 1 && strings.ToLower(stemOnly(name)) != stem+"-fanart" {
				continue
			}
			return filepath.Join(root, name), nil
		}
	}
	return "", nil
}

// backdropEntryIsFile mirrors fileExists for a candidate already read from the
// directory listing: a symlink still follows the target like os.Stat did.
func backdropEntryIsFile(root string, entry os.DirEntry) bool {
	if entry.Type()&os.ModeSymlink != 0 {
		info, err := os.Stat(filepath.Join(root, entry.Name()))
		return err == nil && !info.IsDir()
	}
	info, err := entry.Info()
	return err == nil && !info.IsDir()
}

func containsString(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}

// metadataFolder mirrors tasks._metadata_folder.
func metadataFolder(task map[string]any) string {
	saveDir := trimmed(mapValue(task, "image_output")["save_dir"])
	if saveDir == "" {
		if progress := mapValue(task, "progress"); progress != nil {
			saveDir = trimmed(mapValue(progress, "output")["save_dir"])
		}
	}
	if saveDir != "" {
		return saveDir
	}
	target := trimmed(task["input_directory"])
	if isDir(target) {
		return target
	}
	return filepath.Dir(target)
}

func taskVideoPaths(task map[string]any) []string {
	var values []string
	if organizer := mapValue(task, "file_organizer"); organizer != nil {
		values = stringList(organizer["organized_files"])
	}
	if len(values) == 0 {
		values = stringList(task["input_files"])
	}
	out := make([]string, 0, len(values))
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			out = append(out, value)
		}
	}
	if len(out) == 0 {
		if raw := trimmed(task["input_directory"]); raw != "" && videoExtensions[suffixOf(raw)] {
			out = append(out, raw)
		}
	}
	return out
}

func explicitTaskNFO(task map[string]any) (string, bool) {
	if raw := trimmed(task["nfo_file"]); raw != "" && strings.ToLower(filepath.Ext(raw)) == ".nfo" {
		return raw, true
	}
	if organizer := mapValue(task, "file_organizer"); organizer != nil {
		for _, value := range stringList(organizer["generated_files"]) {
			if strings.ToLower(filepath.Ext(value)) == ".nfo" {
				return value, true
			}
		}
	}
	return "", false
}

// selectTaskNFOPath mirrors tasks._resolve_task_nfo: explicit task bindings
// win, then a same-stem NFO, then a single-film movie.nfo/single NFO. The
// second result is false when the folder is ambiguous.
func selectTaskNFOPath(task map[string]any) (string, bool) {
	if explicit, ok := explicitTaskNFO(task); ok {
		return explicit, true
	}
	folder := metadataFolder(task)
	entries, err := os.ReadDir(folder)
	var names []string
	if err == nil {
		for _, entry := range entries {
			if !entry.IsDir() && strings.ToLower(filepath.Ext(entry.Name())) == ".nfo" {
				names = append(names, entry.Name())
			}
		}
	}
	sort.SliceStable(names, func(i, j int) bool {
		left, right := strings.ToLower(names[i]), strings.ToLower(names[j])
		if left == right {
			return names[i] < names[j]
		}
		return left < right
	})
	videos := taskVideoPaths(task)
	if len(names) == 0 {
		return filepath.Join(folder, "movie.nfo"), true
	}
	if len(videos) > 0 {
		stems := map[string]bool{}
		for _, video := range videos {
			stems[strings.ToLower(stemOnly(filepath.Base(video)))] = true
		}
		var exact []string
		for _, name := range names {
			if stems[strings.ToLower(stemOnly(name))] {
				exact = append(exact, name)
			}
		}
		if len(exact) == 1 {
			return filepath.Join(folder, exact[0]), true
		}
		if len(exact) > 1 {
			return "", false
		}
		keys := map[string]bool{}
		for _, video := range videos {
			keys[movieFileKey(video)] = true
		}
		if len(keys) == 1 {
			for _, name := range names {
				if strings.ToLower(name) == "movie.nfo" {
					return filepath.Join(folder, name), true
				}
			}
			if len(names) == 1 {
				return filepath.Join(folder, names[0]), true
			}
		}
		return "", false
	}
	if len(names) == 1 {
		return filepath.Join(folder, names[0]), true
	}
	for _, name := range names {
		if strings.ToLower(name) == "movie.nfo" {
			return filepath.Join(folder, name), true
		}
	}
	return "", false
}

func metadataNFOPath(task map[string]any) string {
	path, _ := selectTaskNFOPath(task)
	return path
}

// validateTaskNFOTarget mirrors tasks._validate_task_nfo_target.
func validateTaskNFOTarget(task map[string]any, path, dvdid string) string {
	folder := metadataFolder(task)
	videos := taskVideoPaths(task)
	videoStems := map[string]bool{}
	for _, video := range videos {
		videoStems[strings.ToLower(stemOnly(filepath.Base(video)))] = true
	}
	entries, err := os.ReadDir(folder)
	var folderFiles []string
	if err == nil {
		for _, entry := range entries {
			if !entry.IsDir() {
				folderFiles = append(folderFiles, entry.Name())
			}
		}
	}
	base := filepath.Base(path)
	stem := strings.ToLower(stemOnly(base))
	if len(videos) > 0 && !videoStems[stem] && strings.ToLower(base) != "movie.nfo" {
		for _, name := range folderFiles {
			if strings.ToLower(stemOnly(name)) == stem && !videoStems[strings.ToLower(stemOnly(name))] && videoExtensions[suffixOf(name)] {
				return "NFO 与任务影片不匹配，未写入"
			}
		}
	}
	explicit, hasExplicit := explicitTaskNFO(task)
	explicitlyBound := hasExplicit && filepath.Clean(explicit) == filepath.Clean(path)
	if strings.ToLower(base) == "movie.nfo" && !explicitlyBound {
		keys := map[string]bool{}
		for _, name := range folderFiles {
			if videoExtensions[suffixOf(name)] {
				keys[movieFileKey(name)] = true
			}
		}
		if len(keys) > 1 {
			return "目录包含多部影片，无法安全写入 movie.nfo"
		}
	}
	code := strings.TrimSpace(dvdid)
	if code != "" {
		if info, statErr := os.Stat(path); statErr == nil && !info.IsDir() && info.Size() <= 2*1024*1024 {
			if root, valid := parseNFOTree(path); valid {
				var ids []string
				for _, node := range root.childTags("uniqueid") {
					typ := ""
					for _, attr := range node.Attr {
						if attr.Name.Local == "type" {
							typ = strings.ToLower(attr.Value)
						}
					}
					if (typ == "num" || typ == "cid") && strings.TrimSpace(node.Text) != "" {
						ids = append(ids, strings.TrimSpace(node.Text))
					}
				}
				if len(ids) > 0 {
					expected := tasks.Identity(code)
					matched := false
					for _, id := range ids {
						if tasks.Identity(id) == expected {
							matched = true
							break
						}
					}
					if expected != "" && !matched {
						return "NFO 影片标识与任务不一致，未写入"
					}
				}
			}
		}
	}
	return ""
}
