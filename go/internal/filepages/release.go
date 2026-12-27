// Package filepages performs targeted page-cache release for files a media
// operation itself read or produced.
//
// It is deliberately narrower than a global cache drop:
//   - only explicitly listed files are considered (never a directory scan);
//   - every file must sit under a caller-supplied controlled root and have a
//     media/image extension (database, config, JSON/YAML and temporary partial
//     files are rejected by construction);
//   - the process data directory and kernel pseudo filesystems are protected;
//   - files currently mapped or opened by another process are skipped;
//   - non-Linux hosts degrade to an explicit unsupported report;
//   - reports carry counts, bytes, error reasons and cgroup summaries only —
//     never media paths, titles or credentials.
package filepages

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Options describes one targeted release request. Paths must be supplied by
// the caller from what the current task opened or generated.
type Options struct {
	TaskID         string
	Op             string
	Paths          []string
	AllowedRoots   []string
	DataDir        string
	ProtectedRoots []string
	Now            func() time.Time

	// Test seams; production leaves these empty (/proc, /sys/fs/cgroup).
	ProcRoot   string
	CgroupRoot string
}

// Skipped reports untrusted candidates without accepting paths or probing files.
func Skipped(taskID, op string, count int) Report {
	return Report{TaskID: sanitizeToken(taskID, 80), Op: sanitizeToken(op, 64),
		TS:        time.Now().UTC().Format("2006-01-02T15:04:05.000Z"),
		Supported: featureSupported(), Reason: "ownership_unverified", Skipped: count}
}

// Failure is one per-file release error with the path removed.
type Failure struct {
	Kind   string `json:"kind"`
	Reason string `json:"reason"`
}

// Skip is one aggregated skipped-candidate reason (no paths).
type Skip struct {
	Kind   string `json:"kind,omitempty"`
	Reason string `json:"reason"`
}

// CgroupDigest is the small cgroup portion recorded before/after release so it
// is directly comparable to memory-monitor.jsonl.
type CgroupDigest struct {
	Available    bool    `json:"available"`
	Version      int     `json:"version,omitempty"`
	File         *uint64 `json:"file,omitempty"`
	Peak         *uint64 `json:"peak,omitempty"`
	ActiveFile   *uint64 `json:"active_file,omitempty"`
	InactiveFile *uint64 `json:"inactive_file,omitempty"`
	Anon         *uint64 `json:"anon,omitempty"`
	Current      *uint64 `json:"current,omitempty"`
	Error        string  `json:"error,omitempty"`
}

// Report is the bounded, path-free evidence for one release operation.
type Report struct {
	Supported    bool           `json:"supported"`
	Reason       string         `json:"reason,omitempty"`
	TaskID       string         `json:"task_id,omitempty"`
	Op           string         `json:"op"`
	TS           string         `json:"ts"`
	DurationMS   float64        `json:"duration_ms"`
	Attempted    int            `json:"attempted"`
	Released     int            `json:"released"`
	Skipped      int            `json:"skipped"`
	Failed       int            `json:"failed"`
	Deduped      int            `json:"deduped,omitempty"`
	Bytes        int64          `json:"bytes"`
	Kinds        map[string]int `json:"kinds,omitempty"`
	Failures     []Failure      `json:"failures,omitempty"`
	SkippedItems []Skip         `json:"skipped_items,omitempty"`
	CgroupBefore *CgroupDigest  `json:"cgroup_before,omitempty"`
	CgroupAfter  *CgroupDigest  `json:"cgroup_after,omitempty"`
}

// Fields returns a whitelisted, log-safe map for the operation event log.
func (r Report) Fields() map[string]any {
	out := map[string]any{
		"operation":   r.Op,
		"supported":   r.Supported,
		"attempted":   r.Attempted,
		"released":    r.Released,
		"skipped":     r.Skipped,
		"failed":      r.Failed,
		"deduped":     r.Deduped,
		"bytes":       r.Bytes,
		"duration_ms": r.DurationMS,
	}
	if r.TaskID != "" {
		out["task_id"] = r.TaskID
	}
	if r.Reason != "" {
		out["reason"] = r.Reason
	}
	if len(r.Kinds) > 0 {
		out["kinds"] = r.Kinds
	}
	if len(r.Failures) > 0 {
		// Only counts plus bounded reason strings (paths were scrubbed).
		reasons := make([]string, 0, len(r.Failures))
		for _, item := range r.Failures {
			if len(reasons) >= 4 {
				break
			}
			reasons = append(reasons, item.Reason)
		}
		out["failures"] = reasons
	}
	if r.CgroupBefore != nil {
		out["cgroup_before"] = digestMap(r.CgroupBefore)
	}
	if r.CgroupAfter != nil {
		out["cgroup_after"] = digestMap(r.CgroupAfter)
		if r.CgroupBefore != nil {
			out["cgroup_delta"] = digestDelta(r.CgroupBefore, r.CgroupAfter)
		}
	}
	if r.CgroupBefore != nil || r.CgroupAfter != nil {
		for key, value := range WindowFields(r.CgroupBefore, r.CgroupAfter) {
			out[key] = value
		}
	}
	return out
}

// WindowFields flattens a before/after cgroup digest pair into log-safe
// before/after/delta keys so a reader can tell whether the requested release
// actually shrank page cache (file/active_file/inactive_file), anon or
// current, and how the peak moved. Missing values simply omit their keys.
func WindowFields(before, after *CgroupDigest) map[string]any {
	out := map[string]any{}
	metrics := []struct {
		name string
		get  func(*CgroupDigest) *uint64
	}{
		{"file", func(d *CgroupDigest) *uint64 { return d.File }},
		{"active_file", func(d *CgroupDigest) *uint64 { return d.ActiveFile }},
		{"inactive_file", func(d *CgroupDigest) *uint64 { return d.InactiveFile }},
		{"anon", func(d *CgroupDigest) *uint64 { return d.Anon }},
		{"current", func(d *CgroupDigest) *uint64 { return d.Current }},
		{"peak", func(d *CgroupDigest) *uint64 { return d.Peak }},
	}
	for _, metric := range metrics {
		var left, right *uint64
		if before != nil {
			left = metric.get(before)
		}
		if after != nil {
			right = metric.get(after)
		}
		if left != nil {
			out[metric.name+"_before_bytes"] = *left
		}
		if right != nil {
			out[metric.name+"_after_bytes"] = *right
		}
		if left != nil && right != nil {
			out[metric.name+"_delta_bytes"] = int64(*right) - int64(*left)
		}
	}
	if before != nil && after != nil && before.File != nil && after.File != nil {
		out["pages_reduced"] = *after.File < *before.File
	}
	return out
}

// Snapshot returns the current read-only cgroup digest (file/active_file/
// inactive_file/anon/current/peak). It never drops caches or changes state.
func Snapshot() CgroupDigest { return readCgroupDigest("", "") }

func digestMap(d *CgroupDigest) map[string]any {
	out := map[string]any{"available": d.Available}
	if d.Version != 0 {
		out["version"] = d.Version
	}
	add := func(key string, value *uint64) {
		if value != nil {
			out[key] = *value
		}
	}
	add("file", d.File)
	add("peak", d.Peak)
	add("active_file", d.ActiveFile)
	add("inactive_file", d.InactiveFile)
	add("anon", d.Anon)
	add("current", d.Current)
	if d.Error != "" {
		out["error"] = d.Error
	}
	return out
}

func digestDelta(before, after *CgroupDigest) map[string]any {
	out := map[string]any{}
	diff := func(key string, left, right *uint64) {
		if left != nil && right != nil {
			out[key] = int64(*right) - int64(*left)
		}
	}
	diff("file", before.File, after.File)
	diff("peak", before.Peak, after.Peak)
	diff("active_file", before.ActiveFile, after.ActiveFile)
	diff("inactive_file", before.InactiveFile, after.InactiveFile)
	diff("anon", before.Anon, after.Anon)
	diff("current", before.Current, after.Current)
	return out
}

var mediaExtensions = map[string]string{
	".mp4": "video", ".mkv": "video", ".avi": "video", ".mov": "video",
	".wmv": "video", ".flv": "video", ".ts": "video", ".m2ts": "video",
	".webm": "video", ".m4v": "video", ".rmvb": "video", ".rm": "video",
	".mpg": "video", ".mpeg": "video", ".vob": "video", ".3gp": "video",
	".jpg": "image", ".jpeg": "image", ".png": "image", ".webp": "image",
	".gif": "image", ".bmp": "image", ".tif": "image", ".tiff": "image",
	".jfif": "image", ".avif": "image",
}

// Protected data/config basenames are rejected even when they sit inside a
// caller-supplied root (the extension allow-list already excludes most of them).
var protectedNames = map[string]bool{
	"tasks.db": true, "tasks.db-wal": true, "tasks.db-shm": true,
	"tasks.sqlite": true, "tasks.sqlite3": true, "config.yml": true,
	"config.yaml": true, "config.json": true, "settings.json": true,
	"memory-monitor.jsonl": true, "memory-monitor-ops.jsonl": true,
}

var systemProtectedRoots = []string{"/proc", "/sys", "/dev", "/run"}

type candidate struct {
	real string
	kind string
	size int64
}

// Release filters opts.Paths and drops page cache for the surviving files.
// It never returns an error: unsupported platforms, unsafe paths and kernel
// failures are all represented in the report.
func Release(opts Options) Report {
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	started := now()
	report := Report{
		Supported: true,
		TaskID:    sanitizeToken(opts.TaskID, 80),
		Op:        sanitizeToken(opts.Op, 64),
		TS:        started.UTC().Format("2006-01-02T15:04:05.000Z"),
		Kinds:     map[string]int{},
	}
	procRoot := opts.ProcRoot
	if procRoot == "" {
		procRoot = "/proc"
	}
	cgroupRoot := opts.CgroupRoot
	if cgroupRoot == "" {
		cgroupRoot = "/sys/fs/cgroup"
	}
	roots, rootNotes := resolveAllowedRoots(opts.AllowedRoots)
	dataDir := cleanAbs(opts.DataDir)
	protected := append([]string(nil), systemProtectedRoots...)
	protected = append(protected, opts.ProtectedRoots...)
	protected = resolveProtectedRoots(protected)
	busy := pathsInUseByOtherProcesses(procRoot)

	seen := map[string]bool{}
	skipCounts := map[string]int{}
	skipKind := map[string]string{}
	skip := func(kind, reason string) {
		key := kind + "\x00" + reason
		skipCounts[key]++
		skipKind[key] = kind
		report.Skipped++
	}
	for _, note := range rootNotes {
		skip("root", note)
	}

	var candidates []candidate
	for _, raw := range opts.Paths {
		path := strings.TrimSpace(raw)
		if path == "" {
			skip("", "empty_path")
			continue
		}
		cleaned := filepath.Clean(path)
		if !filepath.IsAbs(cleaned) {
			skip("", "relative_path")
			continue
		}
		resolved, err := filepath.EvalSymlinks(cleaned)
		if err != nil {
			skip("", "unresolvable")
			continue
		}
		resolved = filepath.Clean(resolved)
		info, err := os.Stat(resolved)
		if err != nil {
			skip("", "stat_failed")
			continue
		}
		if !info.Mode().IsRegular() {
			skip("", "not_regular_file")
			continue
		}
		if protectedNames[strings.ToLower(filepath.Base(resolved))] {
			skip("", "protected_data_file")
			continue
		}
		kind, ok := mediaExtensions[strings.ToLower(filepath.Ext(resolved))]
		if !ok {
			skip("", "unsupported_extension")
			continue
		}
		if matchAnyRoot(resolved, protected) {
			skip(kind, "protected_root")
			continue
		}
		matchedRoot, rootOK := matchingRoot(resolved, roots)
		if !rootOK {
			skip(kind, "outside_allowed_roots")
			continue
		}
		if dataDir != "" && withinRoot(resolved, dataDir) && !rootInsideDataDir(matchedRoot, dataDir) {
			skip(kind, "protected_data_root")
			continue
		}
		if busy[resolved] {
			skip(kind, "in_use_by_other_process")
			continue
		}
		if seen[resolved] {
			report.Deduped++
			continue
		}
		seen[resolved] = true
		candidates = append(candidates, candidate{real: resolved, kind: kind, size: info.Size()})
	}
	if featureSupported() {
		before := readCgroupDigest(procRoot, cgroupRoot)
		report.CgroupBefore = &before
		for _, item := range candidates {
			report.Attempted++
			if err := releaseFile(item.real); err != nil {
				report.Failed++
				report.Failures = append(report.Failures, Failure{
					Kind: item.kind, Reason: scrubReason(err.Error(), item.real),
				})
				if len(report.Failures) > 24 {
					report.Failures = report.Failures[:24]
				}
				continue
			}
			report.Released++
			report.Bytes += item.size
			report.Kinds[item.kind]++
		}
		after := readCgroupDigest(procRoot, cgroupRoot)
		report.CgroupAfter = &after
	} else {
		report.Supported = false
		report.Reason = unsupportedReason()
		report.CgroupBefore = &CgroupDigest{Available: false, Error: report.Reason}
		report.CgroupAfter = &CgroupDigest{Available: false, Error: report.Reason}
		for _, item := range candidates {
			report.Attempted++
			skip(item.kind, "unsupported_platform")
		}
	}
	for key := range skipCounts {
		reason := strings.SplitN(key, "\x00", 2)[1]
		report.SkippedItems = append(report.SkippedItems, Skip{Kind: skipKind[key], Reason: reason})
	}
	sort.SliceStable(report.SkippedItems, func(i, j int) bool {
		if report.SkippedItems[i].Reason != report.SkippedItems[j].Reason {
			return report.SkippedItems[i].Reason < report.SkippedItems[j].Reason
		}
		return report.SkippedItems[i].Kind < report.SkippedItems[j].Kind
	})
	if len(report.SkippedItems) > 24 {
		report.SkippedItems = report.SkippedItems[:24]
	}
	if len(report.Kinds) == 0 {
		report.Kinds = nil
	}
	finished := now()
	report.DurationMS = float64(finished.Sub(started).Microseconds()) / 1000.0
	return report
}

// PeakBytes returns the cgroup memory high-water mark (cgroup v2 memory.peak
// or v1 memory.max_usage_in_bytes). It is read-only and never touches files,
// caches or processes. ok=false when no readable cgroup exists on this host.
func PeakBytes() (uint64, bool) {
	digest := readCgroupDigest("", "")
	if !digest.Available || digest.Peak == nil {
		return 0, false
	}
	return *digest.Peak, true
}

// bytesSentinel reports the cgroup v1 "unlimited" sentinel value.
func bytesSentinel(value uint64) bool { return value >= 1<<60 }

func resolveAllowedRoots(values []string) ([]string, []string) {
	var roots []string
	var notes []string
	for _, value := range values {
		raw := strings.TrimSpace(value)
		if raw == "" {
			continue
		}
		cleaned, err := filepath.Abs(filepath.Clean(raw))
		if err != nil {
			notes = append(notes, "invalid_allowed_root")
			continue
		}
		if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
			cleaned = resolved
		}
		if cleaned == "/" || filepath.Dir(cleaned) == cleaned {
			notes = append(notes, "filesystem_root_not_allowed")
			continue
		}
		roots = append(roots, filepath.Clean(cleaned))
	}
	if len(roots) == 0 {
		notes = append(notes, "missing_allowed_roots")
	}
	return roots, notes
}

func resolveProtectedRoots(values []string) []string {
	var out []string
	for _, value := range values {
		raw := strings.TrimSpace(value)
		if raw == "" {
			continue
		}
		cleaned := filepath.Clean(raw)
		if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
			cleaned = resolved
		}
		if cleaned != "" {
			out = append(out, cleaned)
		}
	}
	return out
}

func cleanAbs(value string) string {
	raw := strings.TrimSpace(value)
	if raw == "" {
		return ""
	}
	if abs, err := filepath.Abs(raw); err == nil {
		raw = abs
	}
	if resolved, err := filepath.EvalSymlinks(raw); err == nil {
		raw = resolved
	}
	return filepath.Clean(raw)
}

func withinRoot(path, root string) bool {
	if root == "" || path == "" {
		return false
	}
	if path == root {
		return true
	}
	prefix := root
	if !strings.HasSuffix(prefix, string(filepath.Separator)) {
		prefix += string(filepath.Separator)
	}
	return strings.HasPrefix(path, prefix)
}

func matchAnyRoot(path string, roots []string) bool {
	for _, root := range roots {
		if withinRoot(path, root) {
			return true
		}
	}
	return false
}

func matchingRoot(path string, roots []string) (string, bool) {
	best := ""
	for _, root := range roots {
		if withinRoot(path, root) {
			if len(root) > len(best) {
				best = root
			}
		}
	}
	return best, best != ""
}

func rootInsideDataDir(root, dataDir string) bool {
	if root == "" || dataDir == "" {
		return false
	}
	return root != dataDir && withinRoot(root, dataDir)
}

func sanitizeToken(raw string, max int) string {
	cleaned := strings.ToValidUTF8(raw, "?")
	var b strings.Builder
	for _, r := range cleaned {
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	out := strings.TrimSpace(b.String())
	if max > 0 && len(out) > max {
		out = out[:max]
	}
	return out
}

// scrubReason drops path-like tokens and bounds free text from kernel errors.
func scrubReason(message, path string) string {
	text := strings.ToValidUTF8(message, "?")
	if path != "" {
		text = strings.ReplaceAll(text, path, "<path>")
		if slashed := filepath.ToSlash(path); slashed != path {
			text = strings.ReplaceAll(text, slashed, "<path>")
		}
	}
	fields := strings.Fields(text)
	for index, field := range fields {
		trimmed := strings.Trim(field, "\"'`()[]{}:,;")
		if strings.HasPrefix(trimmed, "/") || strings.Contains(trimmed, `\`) ||
			(len(trimmed) > 2 && trimmed[1] == ':') {
			fields[index] = "<path>"
		}
	}
	out := strings.Join(fields, " ")
	if len(out) > 160 {
		out = out[:160]
	}
	return strings.TrimSpace(out)
}
