//go:build !linux

package filepages

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

func featureSupported() bool { return false }

func unsupportedReason() string {
	return "posix_fadvise 仅支持 Linux（当前平台 " + runtime.GOOS + "/" + runtime.GOARCH + "）"
}

func releaseFile(string) error { return nil }

func pathsInUseByOtherProcesses(string) map[string]bool { return nil }

func readCgroupDigest(procRoot, cgroupRoot string) CgroupDigest {
	// Even on non-Linux, tests may point ProcRoot/CgroupRoot at a fixture to
	// assert the release report shape. Mirror the Linux reader read-only.
	if procRoot == "" {
		procRoot = "/proc"
	}
	if cgroupRoot == "" {
		cgroupRoot = "/sys/fs/cgroup"
	}
	for _, candidate := range []string{cgroupRoot, filepath.Join(cgroupRoot, "memory")} {
		data, err := os.ReadFile(filepath.Join(candidate, "memory.stat"))
		if err != nil {
			continue
		}
		values := map[string]uint64{}
		for _, line := range strings.Split(string(data), "\n") {
			fields := strings.Fields(line)
			if len(fields) != 2 {
				continue
			}
			if value, ok := parseUint(fields[1]); ok {
				values[fields[0]] = value
			}
		}
		if len(values) == 0 {
			continue
		}
		digest := CgroupDigest{Available: true, Version: 2}
		take := func(keys ...string) *uint64 {
			for _, key := range keys {
				if value, ok := values[key]; ok {
					copied := value
					return &copied
				}
			}
			return nil
		}
		digest.File = take("file", "total_cache", "cache")
		digest.ActiveFile = take("active_file", "total_active_file")
		digest.InactiveFile = take("inactive_file", "total_inactive_file")
		digest.Anon = take("anon", "total_rss", "rss")
		for _, name := range []string{"memory.peak", "memory.max_usage_in_bytes"} {
			raw, err := os.ReadFile(filepath.Join(candidate, name))
			if err != nil {
				continue
			}
			if peak, ok := parseUint(string(raw)); ok && !bytesSentinel(peak) {
				copied := peak
				digest.Peak = &copied
				break
			}
		}
		return digest
	}
	return CgroupDigest{
		Available: false,
		Error:     "cgroup 内存统计仅支持 Linux（当前平台 " + runtime.GOOS + "/" + runtime.GOARCH + "）",
	}
}

func parseUint(raw string) (uint64, bool) {
	var value uint64
	for _, r := range strings.TrimSpace(raw) {
		if r < '0' || r > '9' {
			return 0, false
		}
		value = value*10 + uint64(r-'0')
	}
	return value, true
}
