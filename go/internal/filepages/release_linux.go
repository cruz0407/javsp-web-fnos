//go:build linux

package filepages

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

func featureSupported() bool { return true }

func unsupportedReason() string { return "" }

// Tests replace the syscall so even legacy Release tests cannot evict pages.
var advise = unix.Fadvise

// ReleaseFD advises the kernel about a caller-validated, already open file.
// The caller retains ownership and must keep fd live until the call returns.
func ReleaseFD(fd int) error {
	return advise(fd, 0, 0, unix.FADV_DONTNEED)
}

// fadviseFile is a seam so tests can exercise per-file failure degradation.
var fadviseFile = func(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	fadviseErr := ReleaseFD(int(file.Fd()))
	closeErr := file.Close()
	if fadviseErr != nil {
		return fadviseErr
	}
	return closeErr
}

func releaseFile(path string) error {
	if err := fadviseFile(path); err != nil {
		return errors.New(fadviseErrText(err))
	}
	return nil
}

func fadviseErrText(err error) string {
	switch {
	case errors.Is(err, unix.EBADF):
		return "bad file descriptor"
	case errors.Is(err, unix.EINVAL):
		return "invalid fadvise range"
	case errors.Is(err, os.ErrPermission):
		return "permission denied"
	case errors.Is(err, os.ErrNotExist):
		return "file disappeared"
	default:
		return "fadvise failed"
	}
}

// pathsInUseByOtherProcesses returns canonical paths mapped or opened by live
// processes other than ourselves. It is bounded and never logs paths.
func pathsInUseByOtherProcesses(procRoot string) map[string]bool {
	if procRoot == "" {
		procRoot = "/proc"
	}
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return nil
	}
	self := strconv.Itoa(os.Getpid())
	busy := map[string]bool{}
	add := func(raw string) {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return
		}
		raw = strings.TrimSuffix(raw, " (deleted)")
		if !strings.HasPrefix(raw, "/") {
			return
		}
		cleaned := filepath.Clean(raw)
		busy[cleaned] = true
		if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
			busy[filepath.Clean(resolved)] = true
		}
	}
	scanned := 0
	for _, entry := range entries {
		if !entry.IsDir() || scanned >= 256 {
			continue
		}
		pid := entry.Name()
		if _, err := strconv.Atoi(pid); err != nil || pid == self {
			continue
		}
		scanned++
		base := filepath.Join(procRoot, pid)
		if data, err := os.ReadFile(filepath.Join(base, "maps")); err == nil {
			text := string(data)
			for _, line := range strings.Split(text, "\n") {
				// address perms offset dev inode path...
				fields := strings.Fields(line)
				if len(fields) >= 6 && strings.HasPrefix(fields[5], "/") {
					add(strings.Join(fields[5:], " "))
				}
			}
		}
		fdDir, err := os.Open(filepath.Join(base, "fd"))
		if err != nil {
			continue
		}
		names, _ := fdDir.Readdirnames(128)
		_ = fdDir.Close()
		for _, name := range names {
			if target, err := os.Readlink(filepath.Join(base, "fd", name)); err == nil {
				add(target)
			}
		}
	}
	return busy
}

func readCgroupDigest(procRoot, cgroupRoot string) CgroupDigest {
	if procRoot == "" {
		procRoot = "/proc"
	}
	if cgroupRoot == "" {
		cgroupRoot = "/sys/fs/cgroup"
	}
	var candidates []string
	if data, err := os.ReadFile(filepath.Join(procRoot, "self", "cgroup")); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			parts := strings.SplitN(line, ":", 3)
			if len(parts) != 3 {
				continue
			}
			rel := strings.Trim(parts[2], "/")
			if parts[0] == "0" && parts[1] == "" {
				if rel != "" {
					candidates = append(candidates, filepath.Join(cgroupRoot, rel))
				}
				candidates = append(candidates, cgroupRoot)
			} else if strings.Contains(parts[1], "memory") {
				if rel != "" {
					candidates = append(candidates, filepath.Join(cgroupRoot, "memory", rel))
				}
				candidates = append(candidates, filepath.Join(cgroupRoot, "memory"))
			}
		}
	}
	candidates = append(candidates, cgroupRoot, filepath.Join(cgroupRoot, "memory"))
	seen := map[string]bool{}
	for _, candidate := range candidates {
		if candidate == "" || seen[candidate] {
			continue
		}
		seen[candidate] = true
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
			if value, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
				values[fields[0]] = value
			}
		}
		if len(values) == 0 {
			continue
		}
		digest := CgroupDigest{Available: true}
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
		_, v1 := values["total_cache"]
		if v1 {
			digest.Version = 1
		} else {
			digest.Version = 2
		}
		for _, name := range []string{"memory.current", "memory.usage_in_bytes"} {
			if raw, err := os.ReadFile(filepath.Join(candidate, name)); err == nil {
				if current, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64); err == nil {
					digest.Current = &current
					break
				}
			}
		}
		// High-water mark (memory.peak on v2, memory.max_usage_in_bytes on v1)
		// so release events can be correlated with the memory monitor's peak.
		for _, name := range []string{"memory.peak", "memory.max_usage_in_bytes"} {
			if raw, err := os.ReadFile(filepath.Join(candidate, name)); err == nil {
				if peak, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64); err == nil {
					if digest.Version == 1 && bytesSentinel(peak) {
						continue
					}
					digest.Peak = &peak
					break
				}
			}
		}
		return digest
	}
	return CgroupDigest{
		Available: false,
		Error:     "未找到可读的 cgroup memory.stat（" + runtime.GOOS + "/" + runtime.GOARCH + "）",
	}
}
