package artwork

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"time"

	"javsp-go/internal/filepages"
)

// LogOperation emits one bounded structured operation event when a sink is
// wired (the memory monitor operation log in production). Nil is a no-op.
func (s *Service) LogOperation(kind string, fields map[string]any) {
	if s == nil || s.deps.LogOperation == nil {
		return
	}
	s.deps.LogOperation(kind, fields)
}

// ReleaseTaskFiles performs targeted posix_fadvise(DONTNEED) on the explicit
// files this task read or generated (never a directory scan), logs one
// path-free structured release report to the operation log and container log,
// and returns the report for callers/tests.
func (s *Service) ReleaseTaskFiles(taskID, op string, paths, roots []string) filepages.Report {
	if s == nil {
		return filepages.Report{}
	}
	report := filepages.Release(filepages.Options{
		TaskID:       taskID,
		Op:           op,
		Paths:        paths,
		AllowedRoots: roots,
		DataDir:      s.dataDir,
	})
	s.LogOperation("file_release", report.Fields())
	if encoded, err := json.Marshal(report); err == nil {
		if len(encoded) > 8000 {
			encoded = encoded[:8000]
		}
		log.Printf("javsp-media-release %s", encoded)
	}
	return report
}

func operationDurationMS(started time.Time) int64 {
	return time.Since(started).Milliseconds()
}

// taskRelease accumulates the explicit files one media task owns so a single
// cleanup path can release them on success, failure, timeout or early return.
// It never scans directories and never adds a path twice.
type taskRelease struct {
	s      *Service
	taskID string
	roots  []string
	paths  []string
	seen   map[string]bool
}

func newTaskRelease(s *Service, taskID string, roots ...string) *taskRelease {
	return &taskRelease{s: s, taskID: taskID, roots: roots, seen: map[string]bool{}}
}

func (r *taskRelease) add(paths ...string) {
	if r == nil {
		return
	}
	for _, path := range paths {
		if path == "" || r.seen[path] {
			continue
		}
		r.seen[path] = true
		r.paths = append(r.paths, path)
	}
}

// take returns the pending explicit paths and clears the pending list so a
// later cleanup does not repeat them.
func (r *taskRelease) take() []string {
	if r == nil {
		return nil
	}
	paths := r.paths
	r.paths = nil
	return paths
}

// release emits one targeted release of everything pending under the task's
// allowed roots. Returns an empty report when nothing is pending.
func (r *taskRelease) release(op string) filepages.Report {
	paths := r.take()
	if r == nil || r.s == nil || len(paths) == 0 {
		return filepages.Report{}
	}
	return r.s.ReleaseTaskFiles(r.taskID, op, paths, r.roots)
}

// dirFiles lists the top-level regular files of a temp directory this task
// created itself (bounded), so cleanup can release them explicitly instead of
// scanning any shared directory.
func dirFiles(dir string) []string {
	if dir == "" {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		if len(out) >= 128 || entry.IsDir() {
			continue
		}
		out = append(out, filepath.Join(dir, entry.Name()))
	}
	return out
}

// cgroupSnapshot reads the read-only cgroup digest at the start/end of a
// media operation so the operation log shows the real file/anon/current/peak
// change instead of only the input file sizes.
func cgroupSnapshot() filepages.CgroupDigest { return filepages.Snapshot() }

// cgroupWindowFields flattens a snapshot pair into before/after/delta keys.
// Unavailable cgroup statistics produce no keys (never zeros).
func cgroupWindowFields(before, after *filepages.CgroupDigest) map[string]any {
	if before == nil && after == nil {
		return map[string]any{}
	}
	return filepages.WindowFields(before, after)
}
