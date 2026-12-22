//go:build linux

package browser

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Test seams: production always uses the kernel roots.
var (
	releaseProcRoot   = "/proc"
	releaseCgroupRoot = "/sys/fs/cgroup"
)

var releaseProtectedPrefixes = []string{
	"/proc", "/sys", "/dev", "/run", "/media", "/mnt", "/video", "/vol",
	"/tmp/.X11-unix", "/snap",
}

var releaseSharedCachePrefixes = []string{
	"/usr/share/fonts", "/var/cache/fontconfig", "/etc/fonts", "/var/lib/fontconfig",
}

type procFull struct {
	releaseProc
	cmdline []string
}

func releaseProtectedRoots() []string {
	roots := append([]string{}, releaseProtectedPrefixes...)
	for _, name := range []string{"JAVSP_WEB_DATA_DIR", "JAVSP_VENDOR_DIR"} {
		if value := strings.TrimSpace(os.Getenv(name)); value != "" {
			if real, err := filepath.EvalSymlinks(value); err == nil {
				roots = append(roots, real)
			} else {
				roots = append(roots, filepath.Clean(value))
			}
		}
	}
	return roots
}

func releaseUnder(path, root string) bool {
	if root == "" {
		return false
	}
	cleanPath := filepath.Clean(path)
	cleanRoot := filepath.Clean(root)
	if strings.HasSuffix(cleanRoot, "/") {
		return strings.HasPrefix(cleanPath, cleanRoot)
	}
	return cleanPath == cleanRoot || strings.HasPrefix(cleanPath, cleanRoot+"/")
}

func releaseProtected(path string, roots []string) bool {
	for _, root := range roots {
		if releaseUnder(path, root) {
			return true
		}
	}
	return false
}

func releaseSharedCache(path string) bool {
	for _, root := range releaseSharedCachePrefixes {
		if releaseUnder(path, root) {
			return true
		}
	}
	return false
}

func realPath(path string) string {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return real
	}
	if abs, err := filepath.Abs(path); err == nil {
		return abs
	}
	return path
}

// readProcTable samples /proc/<pid>/{stat,cmdline,maps}. Never logs cmdline.
func readProcTable() map[int]*procFull {
	entries, err := os.ReadDir(releaseProcRoot)
	if err != nil {
		return nil
	}
	table := map[int]*procFull{}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 {
			continue
		}
		base := filepath.Join(releaseProcRoot, entry.Name())
		raw, err := os.ReadFile(filepath.Join(base, "stat"))
		if err != nil {
			continue
		}
		closeIdx := strings.LastIndexByte(string(raw), ')')
		openIdx := strings.IndexByte(string(raw), '(')
		if openIdx < 0 || closeIdx <= openIdx || closeIdx+2 >= len(raw) {
			continue
		}
		comm := string(raw[openIdx+1 : closeIdx])
		if len(comm) > 32 {
			comm = comm[:32]
		}
		fields := strings.Fields(string(raw[closeIdx+2:]))
		if len(fields) < 3 {
			continue
		}
		ppid, _ := strconv.Atoi(fields[1])
		pgrp, _ := strconv.Atoi(fields[2])
		full := &procFull{releaseProc: releaseProc{
			PID: pid, PPID: ppid, PGRP: pgrp, State: fields[0], Comm: comm,
		}}
		if data, err := os.ReadFile(filepath.Join(base, "cmdline")); err == nil && len(data) > 0 {
			for _, part := range bytes.Split(bytes.TrimRight(data, "\x00"), []byte{0}) {
				full.cmdline = append(full.cmdline, string(part))
			}
		}
		table[pid] = full
	}
	return table
}

// mapsPath returns the pathname column (which may contain spaces, e.g.
// "/tmp/file (deleted)") of one /proc/<pid>/maps line.
func mapsPath(line string) string {
	index := 0
	for field := 0; field < 5; field++ {
		for index < len(line) && (line[index] == ' ' || line[index] == '\t') {
			index++
		}
		for index < len(line) && line[index] != ' ' && line[index] != '\t' {
			index++
		}
		if index >= len(line) {
			return ""
		}
	}
	for index < len(line) && (line[index] == ' ' || line[index] == '\t') {
		index++
	}
	return strings.TrimSpace(line[index:])
}

func readProcMaps(pid int) ([]string, error) {
	raw, err := os.ReadFile(filepath.Join(releaseProcRoot, strconv.Itoa(pid), "maps"))
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, line := range strings.Split(string(raw), "\n") {
		path := mapsPath(line)
		if strings.HasPrefix(path, "/") {
			paths = append(paths, path)
		}
	}
	if exe, err := os.Readlink(filepath.Join(releaseProcRoot, strconv.Itoa(pid), "exe")); err == nil &&
		strings.HasPrefix(exe, "/") {
		paths = append(paths, exe)
	}
	return paths, nil
}

// discoverReleaseProcesses attributes only this session's process tree: the
// launch root PID, the wrapper PID (when present), any process whose command
// line carries this launch's profile directory, their descendants and a
// process group led by one of those members (or by the Chromium binary).
func discoverReleaseProcesses(meta releaseMeta) ([]releaseProc, []string) {
	table := readProcTable()
	if len(table) == 0 {
		return nil, []string{"proc 不可读或无进程"}
	}
	myPID := os.Getpid()
	myPGRP := unix.Getpgrp()
	// The unique per-launch directory only: using its parent (e.g. /tmp)
	// would attribute every process whose command line mentions /tmp.
	markers := []string{}
	if value := strings.TrimSpace(meta.ProfileDir); value != "" && value != "." && value != "/" {
		markers = append(markers, value)
	}
	binaryReal := ""
	if strings.TrimSpace(meta.Binary) != "" {
		binaryReal = realPath(meta.Binary)
	}
	seeds := map[int]bool{}
	if meta.RootPID > 0 {
		if _, ok := table[meta.RootPID]; ok {
			seeds[meta.RootPID] = true
		}
	}
	if meta.WrapperPID > 0 {
		if _, ok := table[meta.WrapperPID]; ok {
			seeds[meta.WrapperPID] = true
		}
	}
	for pid, proc := range table {
		if pid == myPID {
			continue
		}
		for _, arg := range proc.cmdline {
			matched := false
			for _, marker := range markers {
				if strings.Contains(arg, marker) {
					matched = true
					break
				}
			}
			if matched {
				seeds[pid] = true
				break
			}
		}
	}
	if len(seeds) == 0 {
		return nil, nil
	}
	children := map[int][]int{}
	for pid, proc := range table {
		children[proc.PPID] = append(children[proc.PPID], pid)
	}
	descendants := func(start map[int]bool) map[int]bool {
		seen := map[int]bool{}
		stack := make([]int, 0, len(start))
		for pid := range start {
			stack = append(stack, pid)
		}
		for len(stack) > 0 {
			pid := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if seen[pid] {
				continue
			}
			if _, ok := table[pid]; !ok {
				continue
			}
			seen[pid] = true
			stack = append(stack, children[pid]...)
		}
		return seen
	}
	groupMembers := map[int][]int{}
	for pid, proc := range table {
		groupMembers[proc.PGRP] = append(groupMembers[proc.PGRP], pid)
	}
	members := descendants(seeds)
	for {
		changed := false
		pgrps := map[int]bool{}
		for pid := range members {
			if proc, ok := table[pid]; ok {
				pgrps[proc.PGRP] = true
			}
		}
		for pgrp := range pgrps {
			if pgrp <= 1 || pgrp == myPGRP {
				continue
			}
			peers := groupMembers[pgrp]
			if len(peers) == 0 {
				continue
			}
			ledBySession := members[pgrp]
			exclusive := true
			for _, peer := range peers {
				if !members[peer] {
					exclusive = false
					break
				}
			}
			ledByBinary := false
			if binaryReal != "" {
				if leader, ok := table[pgrp]; ok && len(leader.cmdline) > 0 &&
					realPath(leader.cmdline[0]) == binaryReal {
					ledByBinary = true
				}
			}
			if ledBySession || exclusive || ledByBinary {
				before := len(members)
				for _, peer := range peers {
					members[peer] = true
				}
				members = descendants(members)
				if len(members) != before {
					changed = true
				}
			}
		}
		if !changed {
			break
		}
	}
	delete(members, myPID)
	out := make([]releaseProc, 0, len(members))
	for pid := range members {
		if proc, ok := table[pid]; ok {
			out = append(out, proc.releaseProc)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PID < out[j].PID })
	return out, nil
}

func looksLikeELF(path string) bool {
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	var magic [4]byte
	if _, err := file.Read(magic[:]); err != nil {
		return false
	}
	return string(magic[:]) == "\x7fELF"
}

func collectReleaseFiles(meta releaseMeta, procs []releaseProc) ([]releaseFile, []map[string]string, []string) {
	roots := releaseProtectedRoots()
	profileRoot := ""
	if strings.TrimSpace(meta.ProfileDir) != "" {
		profileRoot = realPath(meta.ProfileDir)
	}
	binaryReal := ""
	if strings.TrimSpace(meta.Binary) != "" {
		binaryReal = realPath(meta.Binary)
	}
	entries := map[string]releaseFile{}
	var skipped []map[string]string
	var limitations []string
	add := func(path, kind string) {
		real := realPath(path)
		if !filepath.IsAbs(real) {
			return
		}
		if releaseProtected(real, roots) || releaseProtected(path, roots) {
			skipped = append(skipped, map[string]string{"path": real, "reason": "protected_data_root"})
			return
		}
		if releaseSharedCache(real) || releaseSharedCache(path) {
			skipped = append(skipped, map[string]string{"path": real, "reason": "shared_host_cache"})
			return
		}
		if _, ok := entries[real]; ok {
			return
		}
		info, err := os.Lstat(real)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			skipped = append(skipped, map[string]string{"path": real, "reason": "not_regular_file"})
			return
		}
		entries[real] = releaseFile{Path: real, Kind: kind, Size: info.Size()}
	}
	if profileRoot != "" {
		count := 0
		_ = filepath.WalkDir(profileRoot, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				return nil
			}
			if count >= goReleaseMaxProfile {
				return errors.New("profile file cap")
			}
			count++
			if d.Type().IsRegular() {
				add(path, "profile")
			}
			return nil
		})
		if count >= goReleaseMaxProfile {
			limitations = append(limitations, "临时目录文件超过上限，其余未采集")
		}
	}
	if binaryReal != "" {
		add(binaryReal, "executable")
	}
	for _, proc := range procs {
		mapped, err := readProcMaps(proc.PID)
		if err != nil {
			limitations = append(limitations, "进程 maps 不可读: pid="+strconv.Itoa(proc.PID))
			continue
		}
		for _, path := range mapped {
			if strings.HasSuffix(path, " (deleted)") {
				skipped = append(skipped, map[string]string{"path": path, "reason": "deleted"})
				continue
			}
			real := realPath(path)
			if profileRoot != "" && releaseUnder(real, profileRoot) {
				add(real, "profile")
				continue
			}
			if releaseProtected(real, roots) || releaseProtected(path, roots) {
				skipped = append(skipped, map[string]string{"path": real, "reason": "protected_data_root"})
				continue
			}
			if releaseSharedCache(real) || releaseSharedCache(path) {
				skipped = append(skipped, map[string]string{"path": real, "reason": "shared_host_cache"})
				continue
			}
			kind := "resource"
			if binaryReal != "" && real == binaryReal {
				kind = "executable"
			} else if looksLikeELF(real) {
				kind = "library"
			}
			add(real, kind)
		}
	}
	if len(procs) == 0 && len(limitations) == 0 {
		limitations = append(limitations, "没有会话进程可读取 maps，仅采集可执行文件与临时目录")
	}
	paths := make([]string, 0, len(entries))
	for path := range entries {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	out := make([]releaseFile, 0, len(paths))
	for _, path := range paths {
		out = append(out, entries[path])
	}
	return out, skipped, limitations
}

func mappedByOtherProcesses(paths []string, exclude map[int]bool) []string {
	if len(paths) == 0 {
		return nil
	}
	wanted := map[string]string{}
	for _, path := range paths {
		wanted[realPath(path)] = path
	}
	table := readProcTable()
	if len(table) == 0 {
		return nil
	}
	myPID := os.Getpid()
	blocked := map[string]bool{}
	for pid, proc := range table {
		if pid == myPID || exclude[pid] || proc.State == "Z" || proc.State == "X" {
			continue
		}
		mapped, err := readProcMaps(pid)
		if err != nil {
			continue
		}
		for _, path := range mapped {
			if original, ok := wanted[realPath(path)]; ok {
				blocked[original] = true
			}
		}
	}
	out := make([]string, 0, len(blocked))
	for path := range blocked {
		out = append(out, path)
	}
	sort.Strings(out)
	return out
}

func releasePages(entries []releaseFile) map[string]any {
	result := map[string]any{
		"supported": true,
		"advice":    "POSIX_FADV_DONTNEED",
		"attempted": 0, "released": 0, "bytes": int64(0),
		"released_paths": []map[string]any{},
		"failed":         []map[string]any{},
		"skipped":        []map[string]any{},
	}
	attempted, released := 0, 0
	var totalBytes int64
	releasedPaths := []map[string]any{}
	failed := []map[string]any{}
	skipped := []map[string]any{}
	for _, entry := range entries {
		info, err := os.Stat(entry.Path)
		if err != nil {
			skipped = append(skipped, map[string]any{"path": entry.Path, "reason": "stat 失败"})
			continue
		}
		if !info.Mode().IsRegular() {
			skipped = append(skipped, map[string]any{"path": entry.Path, "reason": "not_regular_file"})
			continue
		}
		attempted++
		file, err := os.Open(entry.Path)
		if err != nil {
			failed = append(failed, map[string]any{"path": entry.Path, "kind": entry.Kind, "reason": err.Error()})
			continue
		}
		fadviseErr := unix.Fadvise(int(file.Fd()), 0, 0, unix.FADV_DONTNEED)
		_ = file.Close()
		if fadviseErr != nil {
			failed = append(failed, map[string]any{"path": entry.Path, "kind": entry.Kind, "reason": fadviseErr.Error()})
			continue
		}
		released++
		totalBytes += info.Size()
		if len(releasedPaths) < 64 {
			releasedPaths = append(releasedPaths, map[string]any{
				"path": entry.Path, "kind": entry.Kind, "size": info.Size(),
			})
		}
	}
	if len(skipped) > 24 {
		skipped = skipped[:24]
	}
	if len(failed) > 24 {
		failed = failed[:24]
	}
	result["attempted"] = attempted
	result["released"] = released
	result["bytes"] = totalBytes
	result["released_paths"] = releasedPaths
	result["failed"] = failed
	result["skipped"] = skipped
	return result
}

func signalReleaseTargets(procs []releaseProc, live map[int]bool, sig syscall.Signal) ([]map[string]any, []string) {
	myPID := os.Getpid()
	myPGRP := unix.Getpgrp()
	sent := []map[string]any{}
	var errs []string
	byGroup := map[int][]releaseProc{}
	for _, proc := range procs {
		byGroup[proc.PGRP] = append(byGroup[proc.PGRP], proc)
	}
	signalledGroups := map[int]bool{}
	for pgrp, members := range byGroup {
		if pgrp <= 1 || pgrp == myPGRP {
			continue
		}
		allTargets := true
		count := 0
		for _, member := range members {
			if member.State == "Z" || member.State == "X" {
				continue
			}
			count++
			if !live[member.PID] {
				allTargets = false
				break
			}
		}
		if count == 0 || !allTargets {
			continue
		}
		if err := syscall.Kill(-pgrp, sig); err == nil {
			sent = append(sent, map[string]any{"target": "pgrp", "pgrp": pgrp, "signal": int(sig)})
			signalledGroups[pgrp] = true
		} else if !errors.Is(err, syscall.ESRCH) {
			errs = append(errs, "killpg "+strconv.Itoa(pgrp)+": "+err.Error())
		}
	}
	pids := make([]int, 0, len(live))
	for pid := range live {
		pids = append(pids, pid)
	}
	sort.Ints(pids)
	for _, pid := range pids {
		if pid == myPID {
			continue
		}
		if err := syscall.Kill(pid, sig); err == nil {
			sent = append(sent, map[string]any{"target": "pid", "pid": pid, "signal": int(sig)})
		} else if !errors.Is(err, syscall.ESRCH) {
			errs = append(errs, "kill "+strconv.Itoa(pid)+": "+err.Error())
		}
	}
	_ = signalledGroups
	return sent, errs
}

// terminateReleaseProcesses confirms every session process exited; escalates
// SIGTERM -> SIGKILL only for this session's own PIDs and session-exclusive
// process groups (never our own group, never unrelated group peers).
func terminateReleaseProcesses(meta releaseMeta, grace, termTimeout, killTimeout time.Duration) map[string]any {
	started := time.Now()
	termSent := []map[string]any{}
	killSent := []map[string]any{}
	var errs []string
	escalated := false

	snapshot := func() ([]releaseProc, []releaseProc, []releaseProc) {
		procs, _ := discoverReleaseProcesses(meta)
		var live, zombies []releaseProc
		for _, proc := range procs {
			if proc.PID == os.Getpid() {
				continue
			}
			if proc.State == "Z" || proc.State == "X" {
				zombies = append(zombies, proc)
				continue
			}
			live = append(live, proc)
		}
		return procs, live, zombies
	}
	waitEmpty := func(limit time.Duration) ([]releaseProc, []releaseProc, []releaseProc) {
		deadline := time.Now().Add(limit)
		procs, live, zombies := snapshot()
		for len(live) > 0 && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
			procs, live, zombies = snapshot()
		}
		return procs, live, zombies
	}
	procs, live, zombies := waitEmpty(grace)
	if len(live) > 0 {
		liveSet := map[int]bool{}
		for _, proc := range live {
			liveSet[proc.PID] = true
		}
		sent, signalErrs := signalReleaseTargets(procs, liveSet, syscall.SIGTERM)
		termSent = append(termSent, sent...)
		errs = append(errs, signalErrs...)
		procs, live, zombies = waitEmpty(termTimeout)
	}
	if len(live) > 0 {
		escalated = true
		liveSet := map[int]bool{}
		for _, proc := range live {
			liveSet[proc.PID] = true
		}
		sent, signalErrs := signalReleaseTargets(procs, liveSet, syscall.SIGKILL)
		killSent = append(killSent, sent...)
		errs = append(errs, signalErrs...)
		procs, live, zombies = waitEmpty(killTimeout)
	}
	return map[string]any{
		"supported":  true,
		"ok":         len(live) == 0,
		"escalated":  escalated,
		"term_sent":  termSent,
		"kill_sent":  killSent,
		"errors":     errs,
		"remaining":  live,
		"zombies":    zombies,
		"elapsed_ms": roundMS(time.Since(started)),
	}
}

// cgroupSnapshot reads the same memory.stat fields the in-app memory monitor
// records (file / active_file / inactive_file / anon / current) so release
// evidence is directly comparable to memory-monitor.jsonl.
func cgroupSnapshot() any {
	candidates := []string{releaseCgroupRoot}
	if raw, err := os.ReadFile(filepath.Join(releaseProcRoot, "self", "cgroup")); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			parts := strings.SplitN(line, ":", 3)
			if len(parts) != 3 {
				continue
			}
			if parts[0] == "0" && parts[1] == "" {
				rel := strings.Trim(parts[2], "/")
				if rel != "" {
					candidates = append([]string{
						filepath.Join(releaseCgroupRoot, rel),
					}, candidates...)
				}
			} else if strings.Contains(parts[1], "memory") {
				rel := strings.Trim(parts[2], "/")
				if rel != "" {
					candidates = append(candidates, filepath.Join(releaseCgroupRoot, "memory", rel))
				}
			}
		}
	}
	for _, candidate := range candidates {
		stat, err := os.ReadFile(filepath.Join(candidate, "memory.stat"))
		if err != nil {
			continue
		}
		values := map[string]int64{}
		for _, line := range strings.Split(string(stat), "\n") {
			fields := strings.Fields(line)
			if len(fields) != 2 {
				continue
			}
			value, err := strconv.ParseInt(fields[1], 10, 64)
			if err != nil {
				continue
			}
			values[fields[0]] = value
		}
		if len(values) == 0 {
			continue
		}
		statMap := map[string]int64{}
		for _, key := range []string{"file", "active_file", "inactive_file", "anon",
			"active_anon", "inactive_anon", "shmem", "kernel", "sock", "slab", "file_mapped"} {
			if value, ok := values[key]; ok {
				statMap[key] = value
			}
		}
		if value, ok := values["total_cache"]; ok {
			if _, seen := statMap["file"]; !seen {
				statMap["file"] = value
			}
		}
		if value, ok := values["total_rss"]; ok {
			if _, seen := statMap["anon"]; !seen {
				statMap["anon"] = value
			}
		}
		version := 2
		if _, ok := values["total_cache"]; ok {
			version = 1
		}
		snapshot := map[string]any{
			"available": true,
			"version":   version,
			"stat":      statMap,
		}
		for _, name := range []string{"memory.current", "memory.usage_in_bytes"} {
			if raw, err := os.ReadFile(filepath.Join(candidate, name)); err == nil {
				if current, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64); err == nil {
					snapshot["current"] = current
					break
				}
			}
		}
		return snapshot
	}
	return map[string]any{"available": false, "error": "未找到可读的 cgroup memory.stat"}
}