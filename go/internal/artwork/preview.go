package artwork

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"javsp-go/internal/httpsrv"
	"javsp-go/internal/imaging"
	"javsp-go/internal/readtrace"
	"javsp-go/internal/tasks"
)

// local_preview.py constants.
const (
	previewMaxFrames     = imaging.MaxFrames
	previewFrameColumns  = imaging.FrameColumns
	previewFrameWidth    = imaging.FrameWidth
	previewFrameHeight   = imaging.FrameHeight
	previewHeaderHeight  = imaging.HeaderHeight
	previewName          = "preview.jpg"
	previewJPEGQuality   = imaging.JPEGQuality
	previewMinSpacing    = 2.0
	previewFrameBatch    = 8
	previewFrameAttempts = 4
	previewDefaultBudget = 300.0
	previewStateVersion  = 1
	previewCacheDirName  = "preview-cache"
	previewStateDirName  = "state"
	previewFilter        = "scale=320:180:force_original_aspect_ratio=decrease,pad=320:180:(ow-iw)/2:(oh-ih)/2:color=black"
)

// Preview probe defaults: a 7+ GB NAS file can easily exceed the old shared
// 20 s ffprobe budget, so the preview path allows a configurable 60 s and one
// bounded timeout retry (local stills keep their own 20 s probe).
const (
	previewProbeEnvName        = "JAVSP_PREVIEW_PROBE_TIMEOUT"
	previewProbeTimeoutDefault = 60.0
	previewProbeTimeoutMin     = 1.0
	previewProbeTimeoutMax     = 600.0
)

// previewProbeRetryDelay is one bounded pause before the single timeout retry.
// Variable so tests can shorten it.
var previewProbeRetryDelay = 2 * time.Second

var previewSafeIDRe = regexp.MustCompile(`[^A-Za-z0-9_.-]+`)

// previewReadTTLDefault bounds how long the read-only preview status caches
// (path-mappings.json signature, candidate video existence, folder shared-ness)
// may serve a slightly stale answer. Directory signatures still invalidate
// folder shared-ness immediately when the folder changes (M-3).
const previewReadTTLDefault = 5 * time.Second

// previewReadStats counts physical reads performed by the preview status read
// path. Tests assert polling stays bounded (path-mappings read once, shared
// folder ReadDir once per signature/TTL, zero folder write probes).
var previewReadStats struct {
	pathMappingsLoads atomic.Int64
	videoChecks       atomic.Int64
	sharedDirReads    atomic.Int64
}

type previewFileSig struct {
	exists  bool
	size    int64
	mtimeNs int64
	ctimeNs int64
}

type previewVideoMemoEntry struct {
	resolved string
	expires  time.Time
}

type previewFolderMemoEntry struct {
	shared  bool
	sig     dirScanSignature
	expires time.Time
}

func previewFileSignature(path string) previewFileSig {
	info, err := os.Stat(path)
	if err != nil {
		return previewFileSig{}
	}
	return previewFileSig{
		exists:  true,
		size:    info.Size(),
		mtimeNs: info.ModTime().UnixNano(),
		ctimeNs: tasks.FileCtimeNs(info),
	}
}

func (s *Service) previewReadCacheTTL() time.Duration {
	if s != nil && s.previewReadTTL > 0 {
		return s.previewReadTTL
	}
	return previewReadTTLDefault
}

// PreviewError is a user-facing preview failure.
type PreviewError struct{ Message string }

func (e *PreviewError) Error() string { return e.Message }

// PreviewResult mirrors local_preview.PreviewResult.
type PreviewResult struct {
	Status      string
	FramesDone  int
	FramesTotal int
	Path        string
	Reused      bool
	Error       string
	Columns     int
}

func (s *Service) previewCacheRoot() string { return s.dataPath(previewCacheDirName) }
func (s *Service) previewStateRoot() string {
	return filepath.Join(s.previewCacheRoot(), previewStateDirName)
}

func previewSafeID(taskID string) string {
	name := previewSafeIDRe.ReplaceAllString(taskID, "_")
	runes := []rune(name)
	if len(runes) > 80 {
		runes = runes[:80]
	}
	name = strings.Trim(string(runes), "._")
	if name == "" {
		name = "task"
	}
	sum := sha256.Sum256([]byte(taskID))
	return name + "-" + hex.EncodeToString(sum[:])[:12]
}

func (s *Service) previewStatePath(taskID string) string {
	return filepath.Join(s.previewStateRoot(), previewSafeID(taskID)+".json")
}

func (s *Service) loadPreviewState(taskID string) map[string]any {
	payload := readJSONMap(s.previewStatePath(taskID))
	if payload == nil {
		return map[string]any{}
	}
	if intOf(payload["version"], 0) != previewStateVersion {
		return map[string]any{}
	}
	return payload
}

func (s *Service) writePreviewState(taskID string, payload map[string]any) {
	record := deepCopyMap(payload)
	if record == nil {
		record = map[string]any{}
	}
	record["version"] = previewStateVersion
	record["task_id"] = taskID
	record["updated_at"] = nowISOAt(s.now)
	_ = os.MkdirAll(s.previewStateRoot(), 0o755)
	_ = writeJSONPretty(s.previewStatePath(taskID), record, ".preview-", false)
}

func previewSourceRecord(video string) (map[string]any, error) {
	info, err := os.Stat(video)
	if err != nil {
		return nil, err
	}
	return map[string]any{"path": video, "size": info.Size(), "mtime_ns": info.ModTime().UnixNano()}, nil
}

func samePreviewSource(left, right map[string]any) bool {
	if left == nil || right == nil {
		return false
	}
	return stringOf(left["path"]) == stringOf(right["path"]) &&
		int64Of(left["size"], -1) == int64Of(right["size"], -2) &&
		int64Of(left["mtime_ns"], -1) == int64Of(right["mtime_ns"], -2)
}

func previewTaskFingerprint(item map[string]any) string {
	organizer := mapValue(item, "file_organizer")
	progress := mapValue(item, "progress")
	output := mapValue(progress, "output")
	inputFiles := []any{}
	for _, value := range asList(item["input_files"]) {
		if pythonTruthy(value) {
			inputFiles = append(inputFiles, stringOf(value))
		}
	}
	organized := []any{}
	if organizer != nil {
		for _, value := range asList(organizer["organized_files"]) {
			if pythonTruthy(value) {
				organized = append(organized, stringOf(value))
			}
		}
	}
	saveDir := ""
	if output != nil {
		saveDir = trimmed(output["save_dir"])
	}
	if saveDir == "" {
		saveDir = trimmed(item["save_dir"])
	}
	payload := map[string]any{
		"id":              stringOf(item["id"]),
		"task_type":       stringOf(item["task_type"]),
		"input_directory": stringOf(item["input_directory"]),
		"input_files":     inputFiles,
		"organized_files": organized,
		"save_dir":        saveDir,
	}
	sum := sha256.Sum256([]byte(canonicalJSON(payload)))
	// local_preview.task_fingerprint keeps 32 hex chars; a shorter digest would
	// reject every state file written by the Python runtime (and vice versa).
	return hex.EncodeToString(sum[:])[:32]
}

// pathMappings reads data/path-mappings.json (the read-only view media.py uses
// when resolving local roots). M-3: the file is memoized per Service and
// validated by its (size, mtime, ctime) signature, so repeated detail/status
// polls do not re-read and re-parse it.
func (s *Service) pathMappings() []map[string]any {
	path := filepath.Join(s.dataDir, "path-mappings.json")
	sig := previewFileSignature(path)
	s.previewReadMu.Lock()
	if s.previewPathMappingsValid && s.previewPathMappingsSig == sig {
		out := s.previewPathMappingsList
		s.previewReadMu.Unlock()
		return out
	}
	s.previewReadMu.Unlock()

	previewReadStats.pathMappingsLoads.Add(1)
	var out []map[string]any
	raw := readJSONMap(path)
	if raw != nil {
		var source []any
		if mappings, ok := raw["mappings"]; ok {
			source = asList(mappings)
		} else {
			// The file may itself be a list; readJSONMap only handles objects, so
			// fall back to parsing the file directly.
			data, err := os.ReadFile(path)
			if err == nil {
				var list []any
				if json.Unmarshal(data, &list) == nil {
					source = list
				}
			}
		}
		for _, item := range source {
			m := asMap(item)
			if m == nil {
				continue
			}
			if trimmed(m["source_path"]) != "" && trimmed(m["target_path"]) != "" {
				out = append(out, m)
			}
		}
	}
	s.previewReadMu.Lock()
	s.previewPathMappingsList = out
	s.previewPathMappingsSig = sig
	s.previewPathMappingsValid = true
	s.previewReadMu.Unlock()
	return out
}

func previewMappedCandidates(value string, mappings []map[string]any) []string {
	text := strings.TrimSpace(value)
	if text == "" {
		return nil
	}
	candidates := []string{text}
	normalize := func(v string) string { return strings.TrimRight(strings.ReplaceAll(v, "\\", "/"), "/") }
	root := normalize(text)
	for _, mapping := range mappings {
		remote := normalize(stringOf(mapping["source_path"]))
		local := normalize(stringOf(mapping["target_path"]))
		if remote == "" || local == "" {
			continue
		}
		lowRoot := strings.ToLower(root)
		lowRemote := strings.ToLower(remote)
		if lowRoot == lowRemote || strings.HasPrefix(lowRoot, lowRemote+"/") {
			candidate := local + root[len(remote):]
			if !containsString(candidates, candidate) {
				candidates = append(candidates, candidate)
			}
		}
	}
	return candidates
}

// resolveAuxiliaryPreviewTarget maps an auxiliary backfill child (copy /
// actor_backfill / artwork_repair / preview) onto the existing film record
// whose preview the inspector displays. Unresolved tasks keep their own id.
func (s *Service) resolveAuxiliaryPreviewTarget(ctx context.Context, taskID string, item map[string]any) (string, map[string]any) {
	if item == nil || !tasks.IsAuxiliaryTaskType(stringOf(item["task_type"])) {
		return taskID, item
	}
	resolver, ok := s.deps.Tasks.(linkedFilmResolver)
	if !ok {
		return taskID, item
	}
	resolved, _ := resolver.ResolveLinkedFilm(ctx, item)
	if resolved == nil || resolved.Record == nil {
		return taskID, item
	}
	return resolved.ID, resolved.Record
}

func (s *Service) previewResolveVideo(item map[string]any) string {
	if item == nil {
		return ""
	}
	mappings := s.pathMappings()
	var values []string
	addValue := func(value any) {
		text := stringOf(value)
		if strings.TrimSpace(text) == "" {
			return
		}
		for _, candidate := range previewMappedCandidates(text, mappings) {
			if !containsString(values, candidate) {
				values = append(values, candidate)
			}
		}
	}
	if organizer := mapValue(item, "file_organizer"); organizer != nil {
		for _, value := range asList(organizer["organized_files"]) {
			addValue(value)
		}
	}
	for _, value := range asList(item["input_files"]) {
		addValue(value)
	}
	addValue(item["input_directory"])
	for _, value := range asList(item["_video_paths"]) {
		addValue(value)
	}
	key := strings.Join(values, "\x00")
	now := s.cacheNow()
	s.previewReadMu.Lock()
	if entry, ok := s.previewVideoMemo[key]; ok && now.Before(entry.expires) {
		resolved := entry.resolved
		s.previewReadMu.Unlock()
		return resolved
	}
	s.previewReadMu.Unlock()
	resolved := ""
	for _, value := range values {
		previewReadStats.videoChecks.Add(1)
		if fileExists(value) && videoExtensions[suffixOf(value)] {
			resolved = value
			break
		}
	}
	s.previewReadMu.Lock()
	if s.previewVideoMemo == nil || len(s.previewVideoMemo) >= 256 {
		s.previewVideoMemo = map[string]previewVideoMemoEntry{}
	}
	s.previewVideoMemo[key] = previewVideoMemoEntry{resolved: resolved, expires: now.Add(s.previewReadCacheTTL())}
	s.previewReadMu.Unlock()
	return resolved
}

func previewWritable(folder string) bool {
	ok, _ := folderWritable(folder)
	return ok
}

func previewSharedFolder(folder string) bool {
	previewReadStats.sharedDirReads.Add(1)
	entries, err := os.ReadDir(folder)
	if err != nil {
		return true
	}
	keys := map[string]bool{}
	for _, entry := range entries {
		if entry.IsDir() || !videoExtensions[suffixOf(entry.Name())] {
			continue
		}
		keys[movieFileKey(entry.Name())] = true
	}
	return len(keys) > 1
}

// previewCandidateFolders lists the output folders the preview target may use
// (progress.output.save_dir, save_dir, the video's own folder), de-duplicated
// in order. media-* films never get a local output folder.
func previewCandidateFolders(item map[string]any, video string) []string {
	if item == nil {
		return nil
	}
	if strings.HasPrefix(stringOf(item["id"]), "media-") || stringOf(item["task_type"]) == "media" {
		return nil
	}
	var folders []string
	add := func(value string) {
		value = strings.TrimSpace(value)
		if value == "" {
			return
		}
		for _, existing := range folders {
			if existing == value {
				return
			}
		}
		folders = append(folders, value)
	}
	if progress := mapValue(item, "progress"); progress != nil {
		if output := mapValue(progress, "output"); output != nil {
			add(trimmed(output["save_dir"]))
		}
	}
	add(trimmed(item["save_dir"]))
	if video != "" {
		add(filepath.Dir(video))
	}
	return folders
}

func (s *Service) previewOutputDirectory(item map[string]any, video string) string {
	for _, folder := range previewCandidateFolders(item, video) {
		if isDir(folder) && previewWritable(folder) && !s.previewSharedFolderCached(folder) {
			return folder
		}
	}
	return ""
}

// previewSharedFolderCached answers previewSharedFolder with a directory-
// signature + short-TTL memo, so read-only status polling does not os.ReadDir
// the media directory on every request. A membership change moves the
// directory signature and invalidates immediately (M-3).
func (s *Service) previewSharedFolderCached(folder string) bool {
	key := filepath.Clean(folder)
	sig := dirScanSignatureOf(folder)
	now := s.cacheNow()
	s.previewReadMu.Lock()
	if entry, ok := s.previewFolderMemo[key]; ok && entry.sig == sig && now.Before(entry.expires) {
		shared := entry.shared
		s.previewReadMu.Unlock()
		return shared
	}
	s.previewReadMu.Unlock()
	shared := previewSharedFolder(folder)
	s.previewReadMu.Lock()
	if s.previewFolderMemo == nil || len(s.previewFolderMemo) >= 256 {
		s.previewFolderMemo = map[string]previewFolderMemoEntry{}
	}
	s.previewFolderMemo[key] = previewFolderMemoEntry{shared: shared, sig: sig, expires: now.Add(s.previewReadCacheTTL())}
	s.previewReadMu.Unlock()
	return shared
}

func (s *Service) previewCacheFile(taskID string, source map[string]any) string {
	sum := sha256.Sum256([]byte(canonicalJSON(source)))
	revision := hex.EncodeToString(sum[:])[:16]
	return filepath.Join(s.previewCacheRoot(), previewSafeID(taskID)+"-"+revision+"."+"jpg")
}

func fileDigestHex(path string) string {
	data, err := readtrace.ReadFile(path)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func previewOwned(state map[string]any, target string) bool {
	if len(state) == 0 || stringOf(state["owner"]) != "generated" || stringOf(state["target"]) != target {
		return false
	}
	expected := stringOf(state["output_digest"])
	if expected == "" || !fileExists(target) {
		return false
	}
	return fileDigestHex(target) == expected
}

// ReconcileRepairedVideoPreviewSource re-binds generated preview state records
// to a repaired video's new identity (size, mtime) after a verified in-place
// replacement. preview.jpg is never deleted, edited or regenerated: only a
// state that is an owned generated preview for exactly this path (owner
// generated, target present, output_digest still equal to the file on disk,
// status done) is updated. Manual previews, unknown states, missing targets and
// a video whose current stat no longer matches size/mtimeNS are left
// untouched, so ordinary external content changes keep reporting missing. It
// returns the number of state records updated.
func (s *Service) ReconcileRepairedVideoPreviewSource(videoPath string, size int64, mtimeNS int64) int {
	if s == nil || videoPath == "" || size <= 0 || mtimeNS == 0 {
		return 0
	}
	info, err := os.Stat(videoPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() != size || info.ModTime().UnixNano() != mtimeNS {
		return 0
	}
	entries, err := os.ReadDir(s.previewStateRoot())
	if err != nil {
		return 0
	}
	updated := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		state := readJSONMap(filepath.Join(s.previewStateRoot(), entry.Name()))
		if len(state) == 0 || intOf(state["version"], 0) != previewStateVersion {
			continue
		}
		// Only touches states recorded against the exact repaired video path.
		source := asMap(state["source"])
		taskID := stringOf(state["task_id"])
		if source == nil || stringOf(source["path"]) != videoPath || taskID == "" {
			continue
		}
		lock := s.previewTaskLock(taskID)
		lock.Lock()
		if s.rebindRepairedPreviewStateLocked(s.loadPreviewState(taskID), videoPath, size, mtimeNS) {
			updated++
		}
		lock.Unlock()
	}
	return updated
}

// rebindRepairedPreviewStateLocked updates a loaded preview state under the
// per-task lock. It requires status=done, owner=generated and a target whose
// digest still matches the recorded output_digest (previewOwned), so a manual
// or replaced preview.jpg is never adopted.
func (s *Service) rebindRepairedPreviewStateLocked(state map[string]any, videoPath string, size, mtimeNS int64) bool {
	if len(state) == 0 || stringOf(state["status"]) != "done" || stringOf(state["owner"]) != "generated" {
		return false
	}
	source := asMap(state["source"])
	if source == nil || stringOf(source["path"]) != videoPath {
		return false
	}
	target := stringOf(state["target"])
	if target == "" || !previewOwned(state, target) {
		return false
	}
	if int64Of(source["size"], -1) == size && int64Of(source["mtime_ns"], -1) == mtimeNS {
		return false
	}
	state["source"] = map[string]any{"path": videoPath, "size": size, "mtime_ns": mtimeNS}
	s.writePreviewState(stringOf(state["task_id"]), state)
	return true
}

func (s *Service) previewTargetPath(taskID string, item map[string]any, video string, source map[string]any) string {
	folder := s.previewOutputDirectory(item, video)
	if folder != "" {
		target := filepath.Join(folder, previewName)
		if !fileExists(target) || previewOwned(s.loadPreviewState(taskID), target) {
			return target
		}
	}
	return s.previewCacheFile(taskID, source)
}

func (s *Service) previewStateCurrent(state map[string]any, item map[string]any, video string) bool {
	if len(state) == 0 || intOf(state["version"], 0) != previewStateVersion {
		return false
	}
	if video == "" {
		return false
	}
	source, err := previewSourceRecord(video)
	if err != nil {
		return false
	}
	stateSource := asMap(state["source"])
	if !samePreviewSource(source, stateSource) {
		return false
	}
	if previewTaskFingerprint(item) != stringOf(state["task_fingerprint"]) {
		return false
	}
	target := stringOf(state["target"])
	return target != "" && fileExists(target)
}

func (s *Service) previewManualPreview(item map[string]any, video string, state map[string]any) string {
	// Read-only manual preview lookup: serve an existing preview.jpg directly
	// (single stat) in the first non-shared candidate folder without probing
	// writability. The old path called previewOutputDirectory -> previewWritable,
	// which created and deleted a temp write-probe file on every status poll
	// even though a read-only query never writes anything (M-3).
	for _, folder := range previewCandidateFolders(item, video) {
		if !isDir(folder) || s.previewSharedFolderCached(folder) {
			continue
		}
		target := filepath.Join(folder, previewName)
		if fileExists(target) && !previewOwned(state, target) {
			return target
		}
	}
	return ""
}

// previewPublicStatus mirrors local_preview.public_status.
func (s *Service) previewPublicStatus(taskID string, item map[string]any) *httpsrv.OrderedMap {
	state := s.loadPreviewState(taskID)
	framesDone := intOf(state["frames_done"], 0)
	framesTotal := intOf(state["frames_total"], 0)
	errText := stringOf(state["error"])
	stage := stringOf(state["stage"])
	status := stringOf(state["status"])
	if status == "" {
		status = "pending"
	}
	columns := intOf(state["columns"], previewFrameColumns)
	if columns < 1 || columns > previewMaxFrames {
		columns = previewFrameColumns
	}
	activeJob := len(state) > 0 && (status == "pending" || status == "running")
	// Active jobs report their progress directly; no file-system probe or
	// manual preview lookup is needed while generation is running (M-3).
	if activeJob {
		return httpsrv.NewOrderedMap().
			Set("status", status).Set("frames_done", framesDone).Set("frames_total", framesTotal).
			Set("columns", columns).Set("error", errText).Set("stage", stage)
	}
	video := ""
	if item != nil {
		video = s.previewResolveVideo(item)
	}
	if status == "done" && item != nil && s.previewStateCurrent(state, item, video) {
		if stage == "" {
			stage = "done"
		}
		return httpsrv.NewOrderedMap().
			Set("status", "done").Set("frames_done", framesDone).Set("frames_total", framesTotal).
			Set("columns", columns).Set("error", errText).Set("stage", stage)
	}
	// 364: a staged collage is valid while the film's video content matches the
	// staged source record, even though the organizer moved the file (path) and
	// the task fingerprint/target move with the publish step.
	if item != nil && s.previewStagedCurrent(state, video) {
		return httpsrv.NewOrderedMap().
			Set("status", "done").Set("frames_done", framesDone).Set("frames_total", framesTotal).
			Set("columns", columns).Set("error", "").Set("stage", "done")
	}
	if item != nil && s.previewManualPreview(item, video, state) != "" {
		return httpsrv.NewOrderedMap().
			Set("status", "done").Set("frames_done", 0).Set("frames_total", 0).
			Set("columns", columns).Set("error", "").Set("stage", "done")
	}
	if status == "done" || (len(state) > 0 && status != "pending" && status != "running" && status != "failed") {
		return httpsrv.NewOrderedMap().
			Set("status", "missing").Set("frames_done", 0).Set("frames_total", 0).
			Set("columns", columns).Set("error", "").Set("stage", "missing")
	}
	if len(state) == 0 {
		return httpsrv.NewOrderedMap().
			Set("status", "missing").Set("frames_done", 0).Set("frames_total", 0).
			Set("columns", columns).Set("error", "").Set("stage", "missing")
	}
	return httpsrv.NewOrderedMap().
		Set("status", status).Set("frames_done", framesDone).Set("frames_total", framesTotal).
		Set("columns", columns).Set("error", errText).Set("stage", stage)
}

func (s *Service) previewPath(taskID string, item map[string]any) string {
	state := s.loadPreviewState(taskID)
	video := s.previewResolveVideo(item)
	if s.previewStateCurrent(state, item, video) {
		return stringOf(state["target"])
	}
	if s.previewStagedCurrent(state, video) {
		return stringOf(state["target"])
	}
	return s.previewManualPreview(item, video, state)
}

func (s *Service) previewRecordFailure(taskID, message string, source map[string]any, fingerprint, target string) {
	state := s.loadPreviewState(taskID)
	owner := stringOf(state["owner"])
	if owner == "" && target != "" {
		owner = "generated"
	}
	record := map[string]any{
		"status": "failed", "stage": "failed", "error": message,
		"frames_done": intOf(state["frames_done"], 0), "frames_total": intOf(state["frames_total"], 0),
		"source": source, "task_fingerprint": fingerprint,
		"target": target, "owner": owner, "output_digest": stringOf(state["output_digest"]),
	}
	if source == nil {
		record["source"] = asMap(state["source"])
		if record["source"] == nil {
			record["source"] = map[string]any{}
		}
	}
	if fingerprint == "" {
		record["task_fingerprint"] = stringOf(state["task_fingerprint"])
	}
	if target == "" {
		record["target"] = stringOf(state["target"])
	}
	s.writePreviewState(taskID, record)
}

func (s *Service) previewTaskLock(taskID string) *sync.Mutex {
	s.previewMu.Lock()
	defer s.previewMu.Unlock()
	lock := s.previewLocks[taskID]
	if lock == nil {
		lock = &sync.Mutex{}
		s.previewLocks[taskID] = lock
	}
	return lock
}

func previewFrameTotal(duration float64) int {
	if duration <= 0 {
		return 1
	}
	margin := math.Max(2.0, math.Min(60.0, duration*0.05))
	effective := duration - margin*2
	if effective <= 0 {
		margin = duration * 0.1
		effective = duration - margin*2
	}
	if effective <= 0 {
		return 1
	}
	total := int(math.Floor(effective / previewMinSpacing))
	if total < 1 {
		total = 1
	}
	if total > previewMaxFrames {
		total = previewMaxFrames
	}
	return total
}

func previewRange(duration float64) (float64, float64) {
	margin := math.Max(2.0, math.Min(60.0, duration*0.05))
	start, end := margin, duration-margin
	if end <= start {
		start, end = duration*0.1, duration*0.9
	}
	if end <= start {
		start = 0
		end = math.Max(0.1, duration)
	}
	return start, end
}

func previewPickPoints(start, end float64, index, total int, rng *rand.Rand) []float64 {
	width := (end - start) / float64(maxIntVal(1, total))
	left := start + float64(index)*width
	right := start + float64(index+1)*width
	inset := math.Min(width*0.2, 1.0)
	low, high := left+inset, right-inset
	if high <= low {
		low, high = left, right
	}
	if high <= low {
		return []float64{low}
	}
	points := make([]float64, previewFrameAttempts)
	for i := range points {
		points[i] = low + rng.Float64()*(high-low)
	}
	return points
}

func previewAcceptFrame(candidate string, timestamp float64, seen *stillDuplicates, accepted *[]FrameSpec) bool {
	if imaging.BlackFrame(candidate) {
		_ = os.Remove(candidate)
		return false
	}
	distinct, err := seen.Add(candidate)
	if err != nil {
		distinct = false
	}
	if !distinct {
		_ = os.Remove(candidate)
		return false
	}
	*accepted = append(*accepted, FrameSpec{Timestamp: timestamp, Target: candidate})
	return true
}

func (s *Service) ffmpegBinary(name string) (string, error) {
	path, err := s.ffmpeg.deps.LookPath(name)
	if err != nil || path == "" {
		if name == "ffprobe" {
			return "", &PreviewError{Message: "未找到 ffprobe，请先安装 ffmpeg 后重试（Docker 镜像已内置）"}
		}
		return "", &PreviewError{Message: fmt.Sprintf("未找到 %s，请先安装 ffmpeg 后重试（Docker 镜像已内置）", name)}
	}
	return path, nil
}

func parseRate(value any) float64 {
	text := strings.TrimSpace(stringOf(value))
	if text == "" {
		return 0
	}
	if strings.Contains(text, "/") {
		parts := strings.SplitN(text, "/", 2)
		numerator, e1 := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
		denominator, e2 := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
		if e1 != nil || e2 != nil || denominator == 0 {
			return 0
		}
		return numerator / denominator
	}
	parsed, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return 0
	}
	return parsed
}

func codecLabel(value any) string {
	text := strings.TrimSpace(stringOf(value))
	if text == "" {
		return "无"
	}
	labels := map[string]string{
		"h264": "H.264", "hevc": "H.265", "h265": "H.265", "mpeg4": "MPEG-4",
		"aac": "AAC", "mp3": "MP3", "opus": "Opus", "flac": "FLAC",
		"ac3": "AC-3", "eac3": "E-AC-3", "dts": "DTS",
	}
	if label, ok := labels[strings.ToLower(text)]; ok {
		return label
	}
	return text
}

func roundN(value float64, digits int) float64 {
	pow := math.Pow(10, float64(digits))
	return math.RoundToEven(value*pow) / pow
}

func previewProbeTimeout() float64 {
	raw := strings.TrimSpace(os.Getenv(previewProbeEnvName))
	if raw == "" {
		return previewProbeTimeoutDefault
	}
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil || value <= 0 {
		return previewProbeTimeoutDefault
	}
	if value < previewProbeTimeoutMin {
		return previewProbeTimeoutMin
	}
	if value > previewProbeTimeoutMax {
		return previewProbeTimeoutMax
	}
	return value
}

// previewProbeText runs ffprobe with the preview timeout and retries exactly
// once only when the first attempt was a timeout (bounded, with a short
// backoff). A real decoder error is returned immediately without retry.
func (s *Service) previewProbeText(ctx context.Context, video, ffprobe string, logf func(string)) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := previewProbeTimeout()
	text, err := s.ffmpeg.ProbeText(ctx, video, ffprobe, timeout)
	if err == nil || !errors.Is(err, ErrProbeTimeout) {
		return text, err
	}
	if logf != nil {
		logf("读取视频信息超时（ffprobe 超过 " + formatProbeSeconds(timeout) + " 秒），准备重试一次")
	}
	timer := time.NewTimer(previewProbeRetryDelay)
	select {
	case <-ctx.Done():
		timer.Stop()
		return "", err
	case <-timer.C:
	}
	text, err = s.ffmpeg.ProbeText(ctx, video, ffprobe, timeout)
	if err != nil && errors.Is(err, ErrProbeTimeout) && logf != nil {
		logf("读取视频信息重试后仍超时")
	}
	return text, err
}

func (s *Service) previewVideoMetadata(ctx context.Context, video string, logf func(string)) (map[string]any, bool, error) {
	ffprobe, err := s.ffmpegBinary("ffprobe")
	if err != nil {
		return nil, false, err
	}
	text, err := s.previewProbeText(ctx, video, ffprobe, logf)
	if err != nil {
		return nil, false, &PreviewError{Message: err.Error()}
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		return nil, false, &PreviewError{Message: "无法读取视频信息：FFprobe 返回内容无效"}
	}
	var videoStream, audioStream map[string]any
	for _, item := range asList(payload["streams"]) {
		stream := asMap(item)
		if stream == nil {
			continue
		}
		switch stringOf(stream["codec_type"]) {
		case "video":
			if videoStream == nil {
				videoStream = stream
			}
		case "audio":
			if audioStream == nil {
				audioStream = stream
			}
		}
	}
	hasVideo := videoStream != nil
	format := mapValue(payload, "format")
	duration := floatOf(format["duration"], 0)
	if duration <= 0 && videoStream != nil {
		duration = floatOf(videoStream["duration"], 0)
	}
	size := int64Of(format["size"], 0)
	if size <= 0 {
		if info, err := os.Stat(video); err == nil {
			size = info.Size()
		}
	}
	width, height := 0, 0
	if videoStream != nil {
		width = intOf(videoStream["width"], 0)
		height = intOf(videoStream["height"], 0)
	}
	frameRate := parseRate(videoStream["r_frame_rate"])
	if frameRate == 0 {
		frameRate = parseRate(videoStream["avg_frame_rate"])
	}
	rawName := stringOf(format["filename"])
	if rawName == "" {
		rawName = filepath.Base(video)
	}
	parts := strings.FieldsFunc(rawName, func(r rune) bool { return r == '/' || r == '\\' })
	filename := filepath.Base(video)
	if len(parts) > 0 && parts[len(parts)-1] != "" {
		filename = parts[len(parts)-1]
	}
	resolution := "未知"
	if width != 0 && height != 0 {
		resolution = fmt.Sprintf("%dx%d", width, height)
	}
	meta := httpsrv.NewOrderedMap().
		Set("filename", filename).
		Set("size", size).
		Set("size_label", imaging.SizeLabel(size)).
		Set("width", width).
		Set("height", height).
		Set("resolution", resolution).
		Set("frame_rate", roundN(frameRate, 3)).
		Set("fps_label", FormatFPSLabel(frameRate)).
		Set("video_codec", codecLabel(videoStream["codec_name"])).
		Set("audio_codec", codecLabel(audioStream["codec_name"])).
		Set("duration", roundN(duration, 3)).
		Set("duration_label", imaging.DurationLabel(duration))
	return asMap(meta), hasVideo, nil
}

func previewSeed(taskID string, source map[string]any) int64 {
	digest := sha256.Sum256([]byte(taskID + canonicalJSON(source)))
	hexText := hex.EncodeToString(digest[:])
	value, _ := strconv.ParseUint(hexText[:16], 16, 64)
	return int64(value)
}

// generatePreview mirrors local_preview.generate (background context wrapper).
func (s *Service) generatePreview(taskID string, item map[string]any, force bool, columns int, budget float64, logf func(string)) (PreviewResult, error) {
	return s.generatePreviewContext(context.Background(), taskID, item, force, columns, budget, logf)
}

func (s *Service) generatePreviewContext(ctx context.Context, taskID string, item map[string]any, force bool, columns int, budget float64, logf func(string)) (PreviewResult, error) {
	return s.generatePreviewContextTo(ctx, taskID, item, force, columns, budget, false, logf)
}

// generatePreviewContextTo is generatePreviewContext with a staged flag (364): a
// staged extraction writes its collage to the task's preview cache entry instead
// of the film folder and marks the terminal done state as staged, so the scrape
// primary's parallel preview step never drops a preview.jpg into a folder the
// file organizer is about to move the video out of. publishStagedTaskPreview
// moves the collage to the film's final target once the scrape result is known.
func (s *Service) generatePreviewContextTo(ctx context.Context, taskID string, item map[string]any, force bool, columns int, budget float64, staged bool, logf func(string)) (result PreviewResult, retErr error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if logf == nil {
		logf = func(string) {}
	}
	opStarted := time.Now()
	// Correlate the preview window with the cgroup readings: this task's
	// window_start snapshot feeds preview_end's file/anon/current/peak delta so
	// a log review can tell whether pages actually dropped (not just how large
	// the inputs were). Read-only; a missing cgroup simply omits the keys.
	windowStart := cgroupSnapshot()
	startFields := map[string]any{"task_id": taskID, "status": "running", "columns": columns}
	for key, value := range cgroupWindowFields(&windowStart, nil) {
		startFields[key] = value
	}
	s.LogOperation("preview_start", startFields)
	defer func() {
		status := result.Status
		if retErr != nil || status == "" {
			status = "failed"
		}
		endFields := map[string]any{
			"task_id": taskID, "status": status, "frames": result.FramesDone,
			"duration_ms": operationDurationMS(opStarted),
		}
		windowEnd := cgroupSnapshot()
		for key, value := range cgroupWindowFields(&windowStart, &windowEnd) {
			endFields[key] = value
		}
		s.LogOperation("preview_end", endFields)
	}()
	if item == nil {
		return PreviewResult{}, &PreviewError{Message: "任务不存在或已失效"}
	}
	columns = clampInt(columns, 1, previewMaxFrames)
	if columns <= 0 {
		columns = previewFrameColumns
	}
	if budget <= 0 {
		budget = previewDefaultBudget
	}
	lock := s.previewTaskLock(taskID)
	lock.Lock()
	defer lock.Unlock()
	video := s.previewResolveVideo(item)
	if video == "" {
		message := "未找到可用的本地视频文件，请确认影片未移走且当前环境可以访问该目录"
		s.previewRecordFailure(taskID, message, nil, "", "")
		return PreviewResult{}, &PreviewError{Message: message}
	}
	source, err := previewSourceRecord(video)
	if err != nil {
		message := "无法读取视频文件：" + err.Error()
		s.previewRecordFailure(taskID, message, nil, "", "")
		return PreviewResult{}, &PreviewError{Message: message}
	}
	fingerprint := previewTaskFingerprint(item)
	state := s.loadPreviewState(taskID)
	if !force && s.previewStateCurrent(state, item, video) {
		return PreviewResult{
			Status: "done", FramesDone: intOf(state["frames_done"], 0),
			FramesTotal: intOf(state["frames_total"], 0), Path: stringOf(state["target"]),
			Reused: true, Columns: columns,
		}, nil
	}
	target := s.previewTargetPath(taskID, item, video, source)
	if staged {
		target = s.previewCacheFile(taskID, source)
	}
	// Shared candidates only produce skip markers. RemoveAll remains the
	// fallback for rejected, unread or undeletable private frames on all exits.
	release := newTaskRelease(s, taskID, s.previewCacheRoot(), filepath.Dir(target), filepath.Dir(video))
	release.add(video, target)
	var tempDir string
	finished := false
	defer func() {
		if !finished {
			release.add(dirFiles(tempDir)...)
			release.release("preview_failed_release")
		}
		if tempDir != "" {
			_ = os.RemoveAll(tempDir)
		}
	}()
	if ctx.Err() != nil {
		message := "预览图生成已停止"
		s.previewRecordFailure(taskID, message, source, fingerprint, target)
		return PreviewResult{}, &PreviewError{Message: message}
	}
	startedAt := trimmedOr(state["started_at"], nowISOAt(s.now))
	s.writePreviewState(taskID, map[string]any{
		"status": "running", "stage": "probe", "error": "",
		"frames_done": 0, "frames_total": 0,
		"source": source, "task_fingerprint": fingerprint, "columns": columns,
		"target": target, "owner": "generated",
		"output_digest": stringOf(state["output_digest"]), "started_at": nowISOAt(s.now),
	})
	metadata, hasVideo, metaErr := s.previewVideoMetadata(ctx, video, logf)
	if metaErr != nil {
		message := metaErr.Error()
		if ctx.Err() != nil {
			message = "预览图生成已停止"
		}
		s.previewRecordFailure(taskID, message, source, fingerprint, target)
		logf("影片预览图生成失败：" + message)
		return PreviewResult{}, &PreviewError{Message: message}
	}
	if !hasVideo {
		message := "视频不含画面轨道，无法生成预览图"
		s.previewRecordFailure(taskID, message, source, fingerprint, target)
		logf("影片预览图生成失败：" + message)
		return PreviewResult{}, &PreviewError{Message: message}
	}
	duration := floatOf(metadata["duration"], 0)
	if duration <= 0 {
		message := "无法读取视频时长，文件可能尚未下载完成或不可解码"
		s.previewRecordFailure(taskID, message, source, fingerprint, target)
		logf("影片预览图生成失败：" + message)
		return PreviewResult{}, &PreviewError{Message: message}
	}
	total := previewFrameTotal(duration)
	start, end := previewRange(duration)
	s.writePreviewState(taskID, map[string]any{
		"status": "running", "stage": "extract", "error": "",
		"frames_done": 0, "frames_total": total,
		"source": source, "task_fingerprint": fingerprint, "metadata": metadata,
		"columns": columns, "target": target, "owner": "generated", "started_at": startedAt,
	})
	logf(fmt.Sprintf("正在生成影片预览图：0/%d 帧", total))
	rng := rand.New(rand.NewSource(previewSeed(taskID, source)))
	tmpRoot := filepath.Join(s.previewCacheRoot(), "tmp")
	_ = os.MkdirAll(tmpRoot, 0o755)
	temp, err := os.MkdirTemp(tmpRoot, ".preview-")
	if err != nil {
		message := "影片预览图生成失败：" + err.Error()
		s.previewRecordFailure(taskID, message, source, fingerprint, target)
		return PreviewResult{}, &PreviewError{Message: message}
	}
	tempDir = temp
	deadline := time.Now().Add(time.Duration(math.Max(10.0, budget) * float64(time.Second)))
	seen := newStillDuplicates()
	var accepted []FrameSpec
	skipped := 0
	points := make([][]float64, total)
	for index := 0; index < total; index++ {
		points[index] = previewPickPoints(start, end, index, total, rng)
	}
	ffmpegPath, binErr := s.ffmpegBinary("ffmpeg")
	if binErr != nil {
		message := binErr.Error()
		s.previewRecordFailure(taskID, message, source, fingerprint, target)
		return PreviewResult{}, &PreviewError{Message: message}
	}
	expired := false
	stopped := false
	for first := 0; first < total; first += previewFrameBatch {
		if ctx.Err() != nil {
			stopped = true
			break
		}
		if time.Now().After(deadline) {
			logf("影片预览图：抽帧耗时超限，已保留已生成的画面")
			break
		}
		last := first + previewFrameBatch
		if last > total {
			last = total
		}
		remaining := math.Min(20.0, time.Until(deadline).Seconds())
		var batch []FrameSpec
		var indexes []int
		for index := first; index < last; index++ {
			batch = append(batch, FrameSpec{
				Timestamp: points[index][0],
				Target:    filepath.Join(temp, fmt.Sprintf("%03d-0.jpg", index+1)),
			})
			indexes = append(indexes, index)
		}
		var settled []bool
		if remaining > 1.0 {
			settled = s.ffmpeg.ExtractFrames(ctx, ffmpegPath, video, batch, previewFilter, remaining, "3", nil)
		} else {
			settled = make([]bool, len(batch))
		}
		for i, done := range settled {
			index := indexes[i]
			if ctx.Err() != nil {
				stopped = true
				break
			}
			if time.Now().After(deadline) {
				logf("影片预览图：抽帧耗时超限，已保留已生成的画面")
				expired = true
				break
			}
			picked := false
			candidate := filepath.Join(temp, fmt.Sprintf("%03d-0.jpg", index+1))
			if done && previewAcceptFrame(candidate, points[index][0], seen, &accepted) {
				picked = true
			} else {
				for attempt := 1; attempt < len(points[index]); attempt++ {
					remaining = math.Min(20.0, time.Until(deadline).Seconds())
					if remaining <= 1.0 {
						break
					}
					candidate = filepath.Join(temp, fmt.Sprintf("%03d-%d.jpg", index+1, attempt))
					if !s.ffmpeg.ExtractFrame(ctx, ffmpegPath, video, points[index][attempt], candidate, previewFilter, remaining, "3", nil) {
						continue
					}
					if previewAcceptFrame(candidate, points[index][attempt], seen, &accepted) {
						picked = true
						break
					}
				}
			}
			if !picked {
				skipped++
			}
			s.writePreviewState(taskID, map[string]any{
				"status": "running", "stage": "extract", "error": "",
				"frames_done": len(accepted), "frames_total": total,
				"source": source, "task_fingerprint": fingerprint, "metadata": metadata,
				"columns": columns, "target": target, "owner": "generated", "started_at": nowISOAt(s.now),
			})
			if len(accepted) > 0 && len(accepted)%10 == 0 {
				logf(fmt.Sprintf("正在生成影片预览图：%d/%d 帧", len(accepted), total))
			}
		}
		// Preserve batch timing without evicting source video pages.
		s.ReleaseTaskFiles(taskID, "preview_batch_release", []string{video}, []string{filepath.Dir(video)})
		if expired || stopped {
			break
		}
	}
	if stopped || ctx.Err() != nil {
		message := "预览图生成已停止"
		s.previewRecordFailure(taskID, message, source, fingerprint, target)
		return PreviewResult{}, &PreviewError{Message: message}
	}
	if len(accepted) == 0 {
		message := "未能从视频中提取有效画面（可能全黑、近似重复或无法解码）"
		s.previewRecordFailure(taskID, message, source, fingerprint, target)
		return PreviewResult{}, &PreviewError{Message: message}
	}
	if ctx.Err() != nil {
		message := "预览图生成已停止"
		s.previewRecordFailure(taskID, message, source, fingerprint, target)
		return PreviewResult{}, &PreviewError{Message: message}
	}
	targetExisted := fileExists(target)
	s.writePreviewState(taskID, map[string]any{
		"status": "running", "stage": "compose", "error": "",
		"frames_done": len(accepted), "frames_total": total,
		"source": source, "task_fingerprint": fingerprint, "metadata": metadata,
		"columns": columns, "target": target, "owner": "generated", "started_at": nowISOAt(s.now),
	})
	collageFrames := make([]imaging.CollageFrame, len(accepted))
	for i, frame := range accepted {
		collageFrames[i] = imaging.CollageFrame{Path: frame.Target, Timestamp: frame.Timestamp}
	}
	header := imaging.HeaderMeta{
		Filename: stringOf(metadata["filename"]), SizeLabel: stringOf(metadata["size_label"]),
		Resolution: stringOf(metadata["resolution"]), FPSLabel: stringOf(metadata["fps_label"]),
		VideoCodec: stringOf(metadata["video_codec"]), AudioCodec: stringOf(metadata["audio_codec"]),
		DurationLabel: stringOf(metadata["duration_label"]),
	}
	if err := s.composePrivateFrames(temp, collageFrames, header, target, columns); err != nil {
		message := "影片预览图生成失败：" + err.Error()
		s.previewRecordFailure(taskID, message, source, fingerprint, target)
		logf(message)
		return PreviewResult{}, &PreviewError{Message: message}
	}
	if ctx.Err() != nil {
		// Cancellation raced with the collage encode: never publish a success
		// state or leave a newly-created target behind for a stopped task.
		if !targetExisted {
			_ = os.Remove(target)
		}
		message := "预览图生成已停止"
		s.previewRecordFailure(taskID, message, source, fingerprint, target)
		logf(message)
		return PreviewResult{}, &PreviewError{Message: message}
	}
	doneState := map[string]any{
		"status": "done", "stage": "done", "error": "",
		"frames_done": len(accepted), "frames_total": total,
		"source": source, "task_fingerprint": fingerprint, "metadata": metadata,
		"columns": columns, "target": target, "owner": "generated",
		"output_digest": fileDigestHex(target),
		"started_at":    startedAt, "finished_at": nowISOAt(s.now),
	}
	if staged {
		doneState["staged"] = true
	}
	s.writePreviewState(taskID, doneState)
	message := fmt.Sprintf("影片预览图已生成：%d/%d 帧", len(accepted), total)
	if skipped > 0 {
		message += fmt.Sprintf("，%d 段跳过", skipped)
	}
	logf(message)
	release.add(dirFiles(tempDir)...)
	release.release("preview_extraction")
	finished = true
	s.touchArtworkVersion(context.Background(), taskID, item)
	return PreviewResult{Status: "done", FramesDone: len(accepted), FramesTotal: total, Path: target, Columns: columns}, nil
}

// Each accepted frame has a unique index/attempt name in this job's MkdirTemp
// directory. Extraction and duplicate detection are done; only Compose reads it.
func (s *Service) composePrivateFrames(temp string, frames []imaging.CollageFrame, header imaging.HeaderMeta, target string, columns int) error {
	if os.Getenv("JAVSP_PREVIEW_EARLY_UNLINK") == "0" {
		return imaging.Compose(frames, header, target, columns)
	}
	removed, failed := 0, 0
	err := imaging.ComposeWithFrameDone(frames, header, target, columns, func(path string) {
		if temp == "" || filepath.Dir(path) != temp || filepath.Ext(path) != ".jpg" {
			return
		}
		if os.Remove(path) != nil {
			failed++
		} else {
			removed++
		}
	})
	s.LogOperation("preview_frame_cleanup", map[string]any{"frames": removed, "failed": failed})
	return err
}

// previewFilmJob is one in-flight local preview generation for a video file.
// done is closed when the generation finishes (success or failure).
type previewFilmJob struct {
	owner string
	done  chan struct{}
}

// previewFilmKey is the film-level single-flight key: the resolved video path
// (case-folded on Windows where the filesystem is case-insensitive).
func previewFilmKey(video string) string {
	cleaned := filepath.Clean(video)
	if runtime.GOOS == "windows" {
		cleaned = strings.ToLower(cleaned)
	}
	return cleaned
}

// acquirePreviewFilm mirrors local_preview's "one generation per film"
// guarantee across task ids (207): a gap-plan preview child and the paired
// scrape task's post-success queue point at the same video, so the film itself
// is the single-flight key (queuePreview/previewActive stay keyed by task id).
// wait <= 0 never blocks and reports ok=false when another task owns the film;
// a positive wait joins the running generation (bounded by wait) before
// claiming it.
func (s *Service) acquirePreviewFilm(taskID, video string, wait time.Duration) (func(), bool) {
	return s.acquirePreviewFilmContext(context.Background(), taskID, video, wait)
}

func (s *Service) acquirePreviewFilmContext(ctx context.Context, taskID, video string, wait time.Duration) (func(), bool) {
	if video == "" {
		return func() {}, true
	}
	if ctx == nil {
		ctx = context.Background()
	}
	key := previewFilmKey(video)
	deadline := time.Now().Add(wait)
	for {
		if ctx.Err() != nil {
			return nil, false
		}
		s.previewMu.Lock()
		current := s.previewFilms[key]
		if current == nil || current.owner == taskID {
			job := &previewFilmJob{owner: taskID, done: make(chan struct{})}
			s.previewFilms[key] = job
			s.previewMu.Unlock()
			var once sync.Once
			return func() {
				once.Do(func() {
					s.previewMu.Lock()
					if s.previewFilms[key] == job {
						delete(s.previewFilms, key)
					}
					close(job.done)
					s.previewMu.Unlock()
				})
			}, true
		}
		done := current.done
		s.previewMu.Unlock()
		if wait <= 0 {
			return nil, false
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil, false
		}
		timer := time.NewTimer(remaining)
		select {
		case <-done:
			timer.Stop()
		case <-timer.C:
			return nil, false
		case <-ctx.Done():
			timer.Stop()
			return nil, false
		}
	}
}

// queuePreview mirrors local_preview.queue. 207: besides the per-task
// previewActive guard it also claims the film-level single-flight, so a second
// task id for the same video is told "already generating" (false) instead of
// extracting the same frames twice.
func (s *Service) queuePreview(taskID string, item map[string]any, force bool, columns int, logf func(string)) bool {
	if item == nil {
		return false
	}
	// The queued worker below reads item (including nested progress/file_organizer/
	// input_files fields) after this call returns; keep an immutable snapshot so
	// the caller can mutate or persist its own task map without racing us.
	item = deepCopyMap(item)
	taskID, item = s.resolveAuxiliaryPreviewTarget(context.Background(), taskID, item)
	releaseFilm, ok := s.acquirePreviewFilm(taskID, s.previewResolveVideo(item), 0)
	if !ok {
		return false
	}
	s.previewMu.Lock()
	if s.previewActive[taskID] {
		s.previewMu.Unlock()
		releaseFilm()
		return false
	}
	state := s.loadPreviewState(taskID)
	if columns <= 0 {
		columns = intOf(state["columns"], previewFrameColumns)
	}
	columns = clampInt(columns, 1, previewMaxFrames)
	s.previewActive[taskID] = true
	s.previewMu.Unlock()
	source := asMap(state["source"])
	if source == nil {
		source = map[string]any{}
	}
	s.writePreviewState(taskID, map[string]any{
		"status": "pending", "stage": "queued", "error": "",
		"frames_done": 0, "frames_total": 0, "columns": columns,
		"source": source, "task_fingerprint": previewTaskFingerprint(item),
		"target": stringOf(state["target"]), "owner": stringOf(state["owner"]),
		"output_digest": stringOf(state["output_digest"]),
	})
	go func() {
		defer releaseFilm()
		s.previewSlots <- struct{}{}
		defer func() { <-s.previewSlots }()
		defer func() {
			s.previewMu.Lock()
			delete(s.previewActive, taskID)
			s.previewMu.Unlock()
		}()
		_, err := s.generatePreview(taskID, item, force, columns, previewDefaultBudget, logf)
		if err != nil {
			if logf != nil {
				logf("影片预览图生成失败：" + err.Error())
			}
		}
	}()
	return true
}

// StartPreviewRecovery mirrors local_preview.start_recovery: resume jobs
// interrupted by a restart.
func (s *Service) StartPreviewRecovery() {
	go func() {
		root := s.previewStateRoot()
		entries, err := os.ReadDir(root)
		if err != nil {
			return
		}
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".json") {
				names = append(names, entry.Name())
			}
		}
		sort.Strings(names)
		for _, name := range names {
			s.recoverPreviewState(filepath.Join(root, name))
		}
	}()
}

// CleanupTaskPreview deletes exactly the controlled preview artifacts owned by
// taskID: data/preview-cache/state/<safe>.json and the task-named cache JPEGs
// data/preview-cache/<safe>-<revision>.jpg. Files outside preview-cache (e.g. a
// preview.jpg in the media directory) and other tasks' cache entries are never
// touched (L-3).
func (s *Service) CleanupTaskPreview(taskID string) int {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return 0
	}
	removed := 0
	if err := os.Remove(s.previewStatePath(taskID)); err == nil {
		removed++
	}
	root := s.previewCacheRoot()
	prefix := previewSafeID(taskID) + "-"
	entries, err := os.ReadDir(root)
	if err != nil {
		return removed
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(strings.ToLower(name), ".jpg") {
			continue
		}
		if err := os.Remove(filepath.Join(root, name)); err == nil {
			removed++
		}
	}
	return removed
}

func (s *Service) recoverPreviewState(path string) {
	state := readJSONMap(path)
	if state == nil || intOf(state["version"], 0) != previewStateVersion {
		return
	}
	status := stringOf(state["status"])
	if status != "pending" && status != "running" {
		return
	}
	if tasks.ToBool(state["staged"]) {
		// 364: a staged collage belongs to the scrape primary's own parallel
		// preview step. The recovered task restarts that step (or the OnFinish
		// fallback), so never queue an independent background preview that would
		// publish a preview.jpg into a folder the film is about to leave.
		return
	}
	taskID := stringOf(state["task_id"])
	if taskID == "" {
		return
	}
	item := s.getFilmDetail(context.Background(), taskID)
	if item == nil {
		// The task/film row no longer exists (deleted while the job was
		// interrupted): clean up its stale state/cache instead of leaving a
		// permanent orphan/failed file for every restart (L-3).
		s.CleanupTaskPreview(taskID)
		return
	}
	originalID := taskID
	taskID, item = s.resolveAuxiliaryPreviewTarget(context.Background(), taskID, item)
	if taskID != originalID {
		_ = os.Remove(s.previewStatePath(originalID))
	}
	video := s.previewResolveVideo(item)
	if video != "" && s.previewStateCurrent(state, item, video) {
		updated := deepCopyMap(state)
		updated["status"] = "done"
		updated["stage"] = "done"
		updated["error"] = ""
		s.writePreviewState(taskID, updated)
		return
	}
	s.queuePreview(taskID, item, false, intOf(state["columns"], previewFrameColumns), nil)
}
