package memmon

import (
	"math"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The parsers in this file are pure functions so they can be unit-tested on
// any platform (the real /proc and cgroup files only exist on Linux). All of
// them treat malformed lines as absent fields instead of failing the sample.

// parseSizeKB parses a /proc style "<number> kB" value into bytes. A missing
// or unknown unit, a non-numeric value or a multiplication overflow makes the
// field invalid (ok=false).
func parseSizeKB(raw string) (uint64, bool) {
	fields := strings.Fields(strings.TrimSpace(raw))
	if len(fields) == 0 || len(fields) > 2 {
		return 0, false
	}
	n, err := strconv.ParseUint(fields[0], 10, 64)
	if err != nil {
		return 0, false
	}
	switch len(fields) {
	case 2:
		unit := strings.ToLower(fields[1])
		if unit != "kb" && unit != "kib" {
			return 0, false
		}
	case 1:
		// Bare number: treat as kB, matching /proc's implicit unit.
	}
	if n > math.MaxUint64/1024 {
		return 0, false
	}
	return n * 1024, true
}

func parseUint64(raw string) (uint64, bool) {
	value, err := strconv.ParseUint(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		return 0, false
	}
	return value, true
}

func ptrUint64(v uint64) *uint64 { return &v }

// sanitizeText makes arbitrary kernel/error text safe and bounded for JSONL:
// invalid UTF-8 becomes "?", control characters become spaces, surrounding
// whitespace is trimmed and the result is capped at max bytes without cutting
// a multi-byte rune in half.
func sanitizeText(raw string, max int) string {
	cleaned := strings.ToValidUTF8(raw, "?")
	var b strings.Builder
	for _, r := range cleaned {
		if unicode.IsControl(r) {
			b.WriteByte(' ')
			continue
		}
		b.WriteRune(r)
	}
	out := strings.TrimSpace(b.String())
	if max <= 0 || len(out) <= max {
		return out
	}
	for len(out) > max {
		_, size := utf8.DecodeLastRuneInString(out)
		if size <= 0 {
			break
		}
		out = out[:len(out)-size]
	}
	return strings.TrimSpace(out)
}

func sanitizeComm(raw string) string { return sanitizeText(raw, maxCommBytes) }

// parseProcStatus extracts only the whitelisted aggregate fields from
// /proc/<pid>/status. Command lines, environment and file descriptors are
// never read (this parser only sees the status text).
func parseProcStatus(text string) (ProcSample, bool) {
	var sample ProcSample
	found := false
	for _, line := range strings.Split(text, "\n") {
		key, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		rest = strings.TrimSpace(rest)
		switch key {
		case "Name":
			if comm := sanitizeComm(rest); comm != "" {
				sample.Comm = comm
				found = true
			}
		case "VmRSS":
			if value, valid := parseSizeKB(rest); valid {
				sample.RSS = &value
				found = true
			}
		case "VmHWM":
			if value, valid := parseSizeKB(rest); valid {
				sample.HWM = &value
				found = true
			}
		case "RssAnon":
			if value, valid := parseSizeKB(rest); valid {
				sample.RSSAnon = &value
				found = true
			}
		case "RssFile":
			if value, valid := parseSizeKB(rest); valid {
				sample.RSSFile = &value
				found = true
			}
		case "Threads":
			if value, valid := parseUint64(rest); valid {
				sample.Threads = &value
				found = true
			}
		}
	}
	return sample, found
}

// parseSmapsRollup extracts the aggregate PSS numbers from
// /proc/<pid>/smaps_rollup. Only the summary keys are inspected; individual
// mapping paths in /proc/<pid>/smaps are never read.
func parseSmapsRollup(text string) (pss, pssAnon, pssFile *uint64) {
	for _, line := range strings.Split(text, "\n") {
		key, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		if key != "Pss" && key != "Pss_Anon" && key != "Pss_File" {
			continue
		}
		value, valid := parseSizeKB(rest)
		if !valid {
			continue
		}
		switch key {
		case "Pss":
			pss = &value
		case "Pss_Anon":
			pssAnon = &value
		case "Pss_File":
			pssFile = &value
		}
	}
	return pss, pssAnon, pssFile
}

// parseKVUint parses "<key> <uint>" lines (cgroup memory.stat / memory.events).
// Malformed lines are skipped; the last occurrence of a key wins.
func parseKVUint(text string) map[string]uint64 {
	out := map[string]uint64{}
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		value, ok := parseUint64(fields[1])
		if !ok {
			continue
		}
		out[fields[0]] = value
	}
	return out
}

func takeKV(kv map[string]uint64, keys ...string) *uint64 {
	for _, key := range keys {
		if value, ok := kv[key]; ok {
			return ptrUint64(value)
		}
	}
	return nil
}

// cgroupStatV2 maps the cgroup v2 memory.stat keys we record.
func cgroupStatV2(kv map[string]uint64) CgroupStat {
	return CgroupStat{
		File:              takeKV(kv, "file"),
		Anon:              takeKV(kv, "anon"),
		Kernel:            takeKV(kv, "kernel"),
		Slab:              takeKV(kv, "slab"),
		SlabReclaimable:   takeKV(kv, "slab_reclaimable"),
		SlabUnreclaimable: takeKV(kv, "slab_unreclaimable"),
		Shmem:             takeKV(kv, "shmem"),
		ActiveFile:        takeKV(kv, "active_file"),
		InactiveFile:      takeKV(kv, "inactive_file"),
		ActiveAnon:        takeKV(kv, "active_anon"),
		InactiveAnon:      takeKV(kv, "inactive_anon"),
		Sock:              takeKV(kv, "sock"),
		PageTables:        takeKV(kv, "page_tables"),
		KernelStack:       takeKV(kv, "kernel_stack"),
		FileMapped:        takeKV(kv, "file_mapped"),
		FileDirty:         takeKV(kv, "file_dirty"),
		FileWriteback:     takeKV(kv, "file_writeback"),
		PGFAULT:           takeKV(kv, "pgfault"),
		PGMAJFAULT:        takeKV(kv, "pgmajfault"),
	}
}

// cgroupStatV1 maps the cgroup v1 memory.stat keys onto the same schema.
// v1 has no single "kernel" counter (only kernel_stack) so Kernel stays nil;
// file maps to cache, anon maps to total_rss/rss.
func cgroupStatV1(kv map[string]uint64) CgroupStat {
	return CgroupStat{
		File:              takeKV(kv, "total_cache", "cache"),
		Anon:              takeKV(kv, "total_rss", "rss"),
		Slab:              takeKV(kv, "slab"),
		SlabReclaimable:   takeKV(kv, "slab_reclaimable"),
		SlabUnreclaimable: takeKV(kv, "slab_unreclaimable"),
		Shmem:             takeKV(kv, "total_shmem", "shmem"),
		ActiveFile:        takeKV(kv, "total_active_file", "active_file"),
		InactiveFile:      takeKV(kv, "total_inactive_file", "inactive_file"),
		ActiveAnon:        takeKV(kv, "total_active_anon", "active_anon"),
		InactiveAnon:      takeKV(kv, "total_inactive_anon", "inactive_anon"),
		Sock:              takeKV(kv, "sock"),
		PageTables:        takeKV(kv, "total_page_tables", "page_tables"),
		KernelStack:       takeKV(kv, "kernel_stack"),
		FileMapped:        takeKV(kv, "total_mapped_file", "mapped_file"),
		FileDirty:         takeKV(kv, "total_dirty", "dirty"),
		FileWriteback:     takeKV(kv, "total_writeback", "writeback"),
		PGFAULT:           takeKV(kv, "pgfault"),
		PGMAJFAULT:        takeKV(kv, "pgmajfault"),
	}
}

// statFieldCount counts populated numeric fields (used to tell a readable but
// unrecognised memory.stat from a normal one).
func statFieldCount(stat CgroupStat) int {
	count := 0
	for _, field := range []*uint64{
		stat.File, stat.Anon, stat.Kernel, stat.Slab, stat.SlabReclaimable,
		stat.SlabUnreclaimable, stat.Shmem, stat.ActiveFile, stat.InactiveFile,
		stat.ActiveAnon, stat.InactiveAnon, stat.Sock, stat.PageTables,
		stat.KernelStack, stat.FileMapped, stat.FileDirty, stat.FileWriteback,
		stat.PGFAULT, stat.PGMAJFAULT,
	} {
		if field != nil {
			count++
		}
	}
	return count
}

// parseCgroupEvents parses memory.events. It returns nil when the file has no
// recognised counter, so a malformed file degrades to "events absent".
func parseCgroupEvents(text string) *CgroupEvents {
	kv := parseKVUint(text)
	known := []string{"low", "high", "max", "oom", "oom_kill", "oom_group_kill"}
	any := false
	for _, key := range known {
		if _, ok := kv[key]; ok {
			any = true
			break
		}
	}
	if !any {
		return nil
	}
	events := &CgroupEvents{
		Low:          kv["low"],
		High:         kv["high"],
		Max:          kv["max"],
		OOM:          kv["oom"],
		OOMKill:      kv["oom_kill"],
		OOMGroupKill: kv["oom_group_kill"],
	}
	return events
}

// parsePSI parses memory.pressure ("some ..." / "full ..." lines). Malformed
// pairs are skipped; a file with no valid line yields nil.
func parsePSI(text string) *CgroupPSI {
	psi := &CgroupPSI{}
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		kind := fields[0]
		if kind != "some" && kind != "full" {
			continue
		}
		var parsed PSILine
		valid := 0
		for _, field := range fields[1:] {
			name, value, ok := strings.Cut(field, "=")
			if !ok {
				continue
			}
			switch name {
			case "avg10", "avg60", "avg300":
				number, err := strconv.ParseFloat(value, 64)
				if err != nil || math.IsNaN(number) || math.IsInf(number, 0) {
					continue
				}
				switch name {
				case "avg10":
					parsed.Avg10 = number
				case "avg60":
					parsed.Avg60 = number
				case "avg300":
					parsed.Avg300 = number
				}
				valid++
			case "total":
				number, ok := parseUint64(value)
				if !ok {
					continue
				}
				parsed.Total = number
				valid++
			}
		}
		if valid == 0 {
			continue
		}
		lineCopy := parsed
		if kind == "some" {
			psi.Some = &lineCopy
		} else {
			psi.Full = &lineCopy
		}
	}
	if psi.Some == nil && psi.Full == nil {
		return nil
	}
	return psi
}

// parseCgroupProcs collects positive PIDs from a cgroup.procs file, preserving
// order and bounding the work (a huge root cgroup cannot make the sampler read
// an unbounded number of entries).
func parseCgroupProcs(text string) []int {
	out := make([]int, 0, 16)
	seen := map[int]bool{}
	for _, line := range strings.Split(text, "\n") {
		raw := strings.TrimSpace(line)
		if raw == "" {
			continue
		}
		pid, err := strconv.Atoi(raw)
		if err != nil || pid <= 0 || seen[pid] {
			continue
		}
		seen[pid] = true
		out = append(out, pid)
		if len(out) >= 4096 {
			break
		}
	}
	return out
}

// parseSelfCgroup extracts the cgroup v2 relative path (hierarchy "0::") and
// the cgroup v1 memory controller relative path from /proc/self/cgroup.
func parseSelfCgroup(text string) (v2Rel string, v2OK bool, v1Rel string, v1OK bool) {
	for _, line := range strings.Split(text, "\n") {
		parts := strings.SplitN(strings.TrimSpace(line), ":", 3)
		if len(parts) != 3 {
			continue
		}
		hierarchy, controllers, path := parts[0], parts[1], strings.TrimSpace(parts[2])
		if path == "" {
			path = "/"
		}
		if hierarchy == "0" && controllers == "" {
			v2Rel, v2OK = path, true
			continue
		}
		for _, controller := range strings.Split(controllers, ",") {
			if strings.TrimSpace(controller) == "memory" {
				v1Rel, v1OK = path, true
			}
		}
	}
	return v2Rel, v2OK, v1Rel, v1OK
}

// parseMountinfoCgroup2 returns the cgroup2 mount root and mount point from
// /proc/self/mountinfo.
func parseMountinfoCgroup2(text string) (mountRoot, mountPoint string, ok bool) {
	for _, line := range strings.Split(text, "\n") {
		before, after, found := strings.Cut(line, " - ")
		if !found {
			continue
		}
		afterFields := strings.Fields(after)
		if len(afterFields) == 0 || afterFields[0] != "cgroup2" {
			continue
		}
		beforeFields := strings.Fields(before)
		if len(beforeFields) < 5 {
			continue
		}
		return beforeFields[3], beforeFields[4], true
	}
	return "", "", false
}

// parseMountinfoCgroup1Memory returns the cgroup v1 memory mount root and
// mount point from /proc/self/mountinfo (fstype "cgroup" with the memory
// super option).
func parseMountinfoCgroup1Memory(text string) (mountRoot, mountPoint string, ok bool) {
	for _, line := range strings.Split(text, "\n") {
		before, after, found := strings.Cut(line, " - ")
		if !found {
			continue
		}
		afterFields := strings.Fields(after)
		if len(afterFields) < 2 || afterFields[0] != "cgroup" {
			continue
		}
		hasMemory := false
		for _, field := range afterFields[2:] {
			for _, option := range strings.Split(field, ",") {
				if strings.TrimSpace(option) == "memory" {
					hasMemory = true
				}
			}
		}
		// Some kernels also list the controller in the per-mount options
		// before the separator.
		if !hasMemory {
			beforeFields := strings.Fields(before)
			if len(beforeFields) >= 6 {
				for _, option := range strings.Split(beforeFields[5], ",") {
					if strings.TrimSpace(option) == "memory" {
						hasMemory = true
					}
				}
			}
		}
		if !hasMemory {
			continue
		}
		beforeFields := strings.Fields(before)
		if len(beforeFields) < 5 {
			continue
		}
		return beforeFields[3], beforeFields[4], true
	}
	return "", "", false
}

// adjustCgroupRel maps a /proc/self/cgroup relative path when the cgroup
// filesystem is mounted with a non-"/" root (container mount namespaces).
func adjustCgroupRel(mountRoot, rel string) string {
	if rel == "" {
		rel = "/"
	}
	if mountRoot == "" || mountRoot == "/" {
		return rel
	}
	if rel == mountRoot {
		return "/"
	}
	prefix := strings.TrimSuffix(mountRoot, "/") + "/"
	if strings.HasPrefix(rel, prefix) {
		return "/" + strings.TrimPrefix(rel, prefix)
	}
	return rel
}

func addUnique(out []string, candidate string) []string {
	if candidate == "" {
		return out
	}
	cleaned := candidate
	for _, existing := range out {
		if existing == cleaned {
			return out
		}
	}
	return append(out, cleaned)
}

// cgroupV2Candidates lists the directories that may hold the process' cgroup
// v2 files, in priority order: mountinfo mount point + relative path, the
// mount point itself, then the conventional /sys/fs/cgroup base.
func cgroupV2Candidates(cgroupRoot, rel, mountRoot, mountPoint string, haveMount bool, v2OK bool) []string {
	var out []string
	if haveMount && mountPoint != "" {
		if v2OK {
			adjusted := adjustCgroupRel(mountRoot, rel)
			out = addUnique(out, joinCgroupPath(mountPoint, adjusted))
		}
		out = addUnique(out, mountPoint)
	}
	if v2OK {
		out = addUnique(out, joinCgroupPath(cgroupRoot, adjustCgroupRel("", rel)))
	}
	out = addUnique(out, cgroupRoot)
	return out
}

// cgroupV1Candidates lists directories that may hold the cgroup v1 memory
// controller files.
func cgroupV1Candidates(cgroupRoot, rel, mountRoot, mountPoint string, haveMount bool, v1OK bool) []string {
	var out []string
	if haveMount && mountPoint != "" {
		if v1OK {
			out = addUnique(out, joinCgroupPath(mountPoint, adjustCgroupRel(mountRoot, rel)))
		}
		out = addUnique(out, mountPoint)
	}
	if v1OK {
		out = addUnique(out, joinCgroupPath(joinCgroupPath(cgroupRoot, "memory"), adjustCgroupRel("", rel)))
	}
	out = addUnique(out, joinCgroupPath(cgroupRoot, "memory"))
	return out
}

// joinCgroupPath merges a base directory and a cgroup relative path in a
// platform-neutral way (filepath.Join behavior is not used directly here so
// tests can exercise both separators through the fake filesystem paths).
func joinCgroupPath(base, rel string) string {
	rel = strings.TrimSpace(rel)
	if rel == "" || rel == "/" {
		return base
	}
	sep := "/"
	if strings.Contains(base, "\\") {
		sep = "\\"
	}
	base = strings.TrimRight(base, "/\\")
	rel = strings.Trim(rel, "/")
	return base + sep + strings.ReplaceAll(rel, "/", sep)
}
