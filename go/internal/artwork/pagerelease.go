package artwork

import (
	"encoding/json"
	"log"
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
