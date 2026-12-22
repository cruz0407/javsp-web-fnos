package browser

// Complete release of a manual-browser Chromium session launched by the Go
// engine (JAVSP_BROWSER_ENGINE=go). The production default stays the Python
// Selenium bridge (browser_manager.py + browser_release.py); this file gives
// the optional Go/rod engine the same two guarantees once a session is closed:
//
//   1. confirm the whole Chromium process tree (profile marker, launch root
//      PID and its process group) exited, escalating SIGTERM -> SIGKILL;
//   2. after every process exited, page-drop only the files this launch opened
//      (profile dir files, the Chromium executable and files mapped by the
//      session's own processes) with posix_fadvise(POSIX_FADV_DONTNEED) and
//      delete the temporary profile directory.
//
// Safety mirrors javsp_web/browser_release.py: no global drop_caches, no
// protected data roots (/proc, /sys, /dev, /run, /media, /mnt, /video, /vol,
// JAVSP_WEB_DATA_DIR, JAVSP_VENDOR_DIR), no shared host font caches, skip files
// still mapped by another live process, and every unsupported/failed/blocked
// item is listed in the emitted JSON evidence line.

import (
	"encoding/json"
	"log"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	goReleaseLogPrefix    = "javsp-browser-release "
	goReleaseMaxReport    = 8000
	goReleaseMaxProfile   = 4000
	goProfilePrefix       = "javsp-browser-"
	goProfileLegacyPrefix = "javsp-chromium-"
)

type releaseMeta struct {
	ProfileDir  string
	ProfileRoot string
	Binary      string
	RootPID     int
	WrapperPID  int
	Reason      string
}

type releaseProc struct {
	PID   int    `json:"pid"`
	PPID  int    `json:"ppid"`
	PGRP  int    `json:"pgrp"`
	State string `json:"state"`
	Comm  string `json:"comm"`
}

type releaseFile struct {
	Path string `json:"path"`
	Kind string `json:"kind"`
	Size int64  `json:"size"`
}

type releaseSnapshot struct {
	Meta        releaseMeta
	Started     time.Time
	CgroupStart any
	ProcsBefore []releaseProc
	Candidates  map[string]releaseFile
	Skipped     []map[string]string
	Limitations []string
	SeenPIDs    map[int]bool
}

// beginBrowserRelease snapshots the cgroup counters, session processes and the
// files they currently map, BEFORE the browser is asked to exit.
func beginBrowserRelease(meta releaseMeta) *releaseSnapshot {
	snap := &releaseSnapshot{
		Meta:       meta,
		Started:    time.Now(),
		Candidates: map[string]releaseFile{},
		SeenPIDs:   map[int]bool{},
	}
	snap.CgroupStart = cgroupSnapshot()
	procs, notes := discoverReleaseProcesses(meta)
	snap.ProcsBefore = procs
	snap.Limitations = append(snap.Limitations, notes...)
	for _, proc := range procs {
		snap.SeenPIDs[proc.PID] = true
	}
	files, skipped, more := collectReleaseFiles(meta, procs)
	snap.addFiles(files)
	snap.Skipped = append(snap.Skipped, skipped...)
	snap.Limitations = append(snap.Limitations, more...)
	return snap
}

func (s *releaseSnapshot) addFiles(files []releaseFile) {
	for _, file := range files {
		if file.Path == "" {
			continue
		}
		if _, ok := s.Candidates[file.Path]; !ok {
			s.Candidates[file.Path] = file
		}
	}
}

// finishBrowserRelease confirms the tree exited, page-drops the collected
// files, removes the temporary profile and emits one bounded JSON evidence
// line. It never panics on non-Linux/unprivileged hosts: the report carries
// the explicit reason.
func finishBrowserRelease(snap *releaseSnapshot) map[string]any {
	meta := snap.Meta
	// Re-scan right after the driver closed: processes that forked while the
	// browser was shutting down and files they mapped are still attributed.
	procsAfterClose, notes := discoverReleaseProcesses(meta)
	for _, proc := range procsAfterClose {
		snap.SeenPIDs[proc.PID] = true
	}
	files2, skipped2, more2 := collectReleaseFiles(meta, procsAfterClose)
	snap.addFiles(files2)
	snap.Skipped = append(snap.Skipped, skipped2...)
	snap.Limitations = append(snap.Limitations, notes...)
	snap.Limitations = append(snap.Limitations, more2...)

	termination := terminateReleaseProcesses(meta, 200*time.Millisecond, 2500*time.Millisecond, 2500*time.Millisecond)
	remaining, _ := termination["remaining"].([]releaseProc)
	for _, proc := range remaining {
		snap.SeenPIDs[proc.PID] = true
	}
	// Files created in the profile/cache during shutdown (tree is gone now).
	files3, skipped3, more3 := collectReleaseFiles(meta, nil)
	snap.addFiles(files3)
	snap.Skipped = append(snap.Skipped, skipped3...)
	snap.Limitations = append(snap.Limitations, more3...)

	cgroupAfterExit := cgroupSnapshot()
	paths := make([]string, 0, len(snap.Candidates))
	for path := range snap.Candidates {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	blocked := mappedByOtherProcesses(paths, snap.SeenPIDs)
	blockedSet := map[string]bool{}
	for _, path := range blocked {
		blockedSet[path] = true
		snap.Skipped = append(snap.Skipped, map[string]string{
			"path": path, "reason": "mapped_by_other_process",
		})
	}
	releasable := make([]releaseFile, 0, len(paths))
	kinds := map[string]int{}
	var candidateBytes int64
	for _, path := range paths {
		entry := snap.Candidates[path]
		kinds[entry.Kind]++
		candidateBytes += entry.Size
		if !blockedSet[path] {
			releasable = append(releasable, entry)
		}
	}
	fadvise := releasePages(releasable)
	cleanup := removeProfileDir(meta.ProfileDir, meta.ProfileRoot)
	cgroupAfter := cgroupSnapshot()

	ok := true
	if confirmed, present := termination["ok"].(bool); present {
		ok = confirmed
	}
	if supported, present := termination["supported"].(bool); present && !supported {
		ok = false
	}
	if removed, present := cleanup["removed"].(bool); present && !removed {
		ok = false
	}
	report := map[string]any{
		"event":  "browser_release",
		"engine": "go",
		"reason": meta.Reason,
		"ok":     ok,
		"session": map[string]any{
			"base_dir":   filepath.Dir(meta.ProfileDir),
			"profile_dir": meta.ProfileDir,
			"binary":     meta.Binary,
		},
		"duration_ms": map[string]any{
			"total": roundMS(time.Since(snap.Started)),
		},
		"processes_before": snap.ProcsBefore,
		"processes_after":  remaining,
		"termination":      termination,
		"files": map[string]any{
			"candidates":      len(paths),
			"candidate_bytes": candidateBytes,
			"kinds":           kinds,
			"fadvise":         fadvise,
			"skipped":         capList[map[string]string](snap.Skipped, 24),
			"limitations":     capList[string](snap.Limitations, 12),
		},
		"cleanup":      cleanup,
		"cgroup_before": compactCgroup(snap.CgroupStart),
		"cgroup_after_exit": compactCgroup(cgroupAfterExit),
		"cgroup_after":      compactCgroup(cgroupAfter),
	}
	emitReleaseReport(report)
	return report
}

func roundMS(d time.Duration) float64 {
	return math.Round(float64(d.Microseconds())/10.0) / 100.0
}

func capList[T any](items []T, limit int) []T {
	if len(items) <= limit {
		return items
	}
	return items[:limit]
}

func compactCgroup(raw any) any {
	if raw == nil {
		return map[string]any{"available": false, "error": "cgroup 内存统计不可用"}
	}
	return raw
}

// emitReleaseReport logs one bounded JSON line (container logs) so an operator
// can read the cgroup file/active_file/anon delta and the process list.
func emitReleaseReport(report map[string]any) {
	data, err := json.Marshal(report)
	if err != nil {
		return
	}
	if len(data) > goReleaseMaxReport {
		trimmed := map[string]any{}
		for _, key := range []string{"event", "engine", "reason", "ok", "session",
			"duration_ms", "processes_before", "processes_after", "termination",
			"cgroup_before", "cgroup_after_exit", "cgroup_after", "cleanup"} {
			if value, ok := report[key]; ok {
				trimmed[key] = value
			}
		}
		trimmed["truncated"] = true
		if files, ok := report["files"].(map[string]any); ok {
			small := map[string]any{}
			for _, key := range []string{"candidates", "candidate_bytes", "kinds", "fadvise"} {
				if value, ok := files[key]; ok {
					small[key] = value
				}
			}
			if skipped, ok := files["skipped"].([]map[string]string); ok {
				small["skipped"] = capList(skipped, 8)
			}
			trimmed["files"] = small
		}
		data, err = json.Marshal(trimmed)
		if err != nil {
			return
		}
		if len(data) > goReleaseMaxReport {
			return
		}
	}
	log.Printf("%s%s", goReleaseLogPrefix, data)
}

// removeProfileDir deletes only a temporary directory this package created
// (javsp-browser-/javsp-chromium- prefix directly under the temp root).
func removeProfileDir(dir, profileRoot string) map[string]any {
	report := map[string]any{"removed": true, "path": dir, "errors": []string{}}
	if strings.TrimSpace(dir) == "" {
		report["removed"] = false
		report["reason"] = "no_session_dir"
		return report
	}
	clean := filepath.Clean(dir)
	name := filepath.Base(clean)
	parent := filepath.Clean(filepath.Dir(clean))
	allowedParents := map[string]bool{}
	addParent := func(value string) {
		if strings.TrimSpace(value) == "" {
			return
		}
		candidate := filepath.Clean(value)
		if real, err := filepath.EvalSymlinks(candidate); err == nil {
			candidate = filepath.Clean(real)
		}
		allowedParents[candidate] = true
	}
	addParent(os.TempDir())
	if strings.TrimSpace(profileRoot) != "" {
		addParent(profileRoot)
	}
	parentResolved := parent
	if real, err := filepath.EvalSymlinks(parent); err == nil {
		parentResolved = filepath.Clean(real)
	}
	if !allowedParents[parentResolved] ||
		(!strings.HasPrefix(name, goProfilePrefix) && !strings.HasPrefix(name, goProfileLegacyPrefix)) {
		report["removed"] = false
		report["reason"] = "unsafe_prefix_refused"
		return report
	}
	var lastErr string
	for attempt := 0; attempt < 3; attempt++ {
		if err := os.RemoveAll(clean); err != nil {
			lastErr = err.Error()
			time.Sleep(100 * time.Millisecond)
			continue
		}
		if _, err := os.Stat(clean); err == nil {
			lastErr = "directory still exists after remove"
			continue
		}
		report["attempts"] = attempt + 1
		return report
	}
	report["removed"] = false
	if lastErr != "" {
		report["errors"] = []string{lastErr}
	}
	report["attempts"] = 3
	return report
}
