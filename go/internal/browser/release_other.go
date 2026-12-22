//go:build !linux

package browser

import (
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

// Non-Linux degradation for the Go browser engine: no /proc attribution, no
// process-tree confirmation and no posix_fadvise. The temporary profile is
// still collected/removed and the report states the unsupported reasons.

func cgroupSnapshot() any {
	return map[string]any{
		"available": false,
		"error":     "cgroup 内存统计仅支持 Linux（当前平台 " + runtime.GOOS + "/" + runtime.GOARCH + "）",
	}
}

func discoverReleaseProcesses(releaseMeta) ([]releaseProc, []string) {
	return nil, []string{"进程树确认仅支持 Linux /proc（当前平台 " + runtime.GOOS + "）"}
}

func collectReleaseFiles(meta releaseMeta, _ []releaseProc) ([]releaseFile, []map[string]string, []string) {
	entries := map[string]releaseFile{}
	var limitations []string
	add := func(path, kind string) {
		real := filepath.Clean(path)
		if real == "" {
			return
		}
		info, err := os.Lstat(real)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return
		}
		if _, ok := entries[real]; ok {
			return
		}
		entries[real] = releaseFile{Path: real, Kind: kind, Size: info.Size()}
	}
	if strings.TrimSpace(meta.ProfileDir) != "" {
		root := filepath.Clean(meta.ProfileDir)
		if _, err := os.Stat(root); err == nil {
			count := 0
			_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
				if err != nil || d == nil || d.IsDir() {
					return nil
				}
				if count >= goReleaseMaxProfile {
					return nil
				}
				count++
				if d.Type().IsRegular() {
					add(path, "profile")
				}
				return nil
			})
		}
	}
	if strings.TrimSpace(meta.Binary) != "" {
		add(meta.Binary, "executable")
	}
	paths := make([]string, 0, len(entries))
	for path := range entries {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	files := make([]releaseFile, 0, len(paths))
	for _, path := range paths {
		files = append(files, entries[path])
	}
	limitations = append(limitations, "mapped 共享库/资源未采集（非 Linux 无 /proc maps）")
	return files, nil, limitations
}

func mappedByOtherProcesses([]string, map[int]bool) []string { return nil }

func releasePages(entries []releaseFile) map[string]any {
	return map[string]any{
		"supported":      false,
		"platform":       runtime.GOOS,
		"reason":         "posix_fadvise 不可用（平台 " + runtime.GOOS + "）",
		"attempted":      0,
		"released":       0,
		"bytes":          int64(0),
		"released_paths": []map[string]any{},
		"failed":         []map[string]any{},
		"skipped":        []map[string]any{},
	}
}

func terminateReleaseProcesses(releaseMeta, time.Duration, time.Duration, time.Duration) map[string]any {
	return map[string]any{
		"supported":  false,
		"ok":         true,
		"confirmed":  false,
		"reason":     "进程树确认仅支持 Linux /proc（当前平台 " + runtime.GOOS + "）",
		"escalated":  false,
		"term_sent":  []map[string]any{},
		"kill_sent":  []map[string]any{},
		"errors":     []string{},
		"remaining":  []releaseProc{},
		"zombies":    []releaseProc{},
		"elapsed_ms": 0.0,
	}
}