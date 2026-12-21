package memmon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func fixedNow() time.Time {
	return time.Date(2026, 12, 22, 2, 3, 4, 567000000, time.UTC)
}

// A complete fake cgroup v2 + /proc tree. A sentinel cmdline/environ file is
// planted next to the status files: the collector must never read or record it.
func seedLinuxFixture(t *testing.T) (collector *Collector, cgroupRoot, procRoot, sentinel string) {
	t.Helper()
	root := t.TempDir()
	cgroupRoot = filepath.Join(root, "cgroup")
	procRoot = filepath.Join(root, "proc")
	sentinel = "SECRET_MEDIA_PATH=/media/private/film-123.mp4"

	writeTestFile(t, filepath.Join(cgroupRoot, "memory.stat"), `anon 115343360
file 594542592
kernel 8388608
slab 4000000
slab_reclaimable 3000000
slab_unreclaimable 1000000
shmem 1048576
active_file 209715200
inactive_file 384827392
active_anon 62914560
inactive_anon 52428800
sock 65536
page_tables 131072
kernel_stack 262144
file_mapped 1048576
file_dirty 4096
file_writeback 8192
pgfault 123456
pgmajfault 78
file not-a-number
`)
	writeTestFile(t, filepath.Join(cgroupRoot, "memory.current"), "720896000\n")
	writeTestFile(t, filepath.Join(cgroupRoot, "memory.peak"), "900000000\n")
	writeTestFile(t, filepath.Join(cgroupRoot, "memory.max"), "2147483648\n")
	writeTestFile(t, filepath.Join(cgroupRoot, "memory.events"), "low 0\nhigh 1\nmax 2\noom 0\noom_kill 0\noom_group_kill 0\n")
	writeTestFile(t, filepath.Join(cgroupRoot, "memory.pressure"), "some avg10=0.10 avg60=0.20 avg300=0.30 total=1234\nfull avg10=0.01 avg60=0.02 avg300=0.03 total=99\n")
	writeTestFile(t, filepath.Join(cgroupRoot, "cgroup.procs"), "101\n102\n103\n")

	// Process 101: highest RSS with PSS; process 102: medium RSS, no
	// smaps_rollup (PSS unavailable); process 103: smallest RSS.
	writeTestFile(t, filepath.Join(procRoot, "101", "status"), "Name:\tffmpeg\nVmRSS:\t80000 kB\nVmHWM:\t90000 kB\nRssAnon:\t60000 kB\nRssFile:\t20000 kB\nThreads:\t4\n")
	writeTestFile(t, filepath.Join(procRoot, "101", "smaps_rollup"), "Pss:\t50000 kB\nPss_Anon:\t45000 kB\nPss_File:\t5000 kB\n")
	writeTestFile(t, filepath.Join(procRoot, "102", "status"), "Name:\tjavsp-go\nVmRSS:\t60000 kB\nVmHWM:\t61000 kB\nRssAnon:\t50000 kB\nRssFile:\t10000 kB\nThreads:\t12\n")
	writeTestFile(t, filepath.Join(procRoot, "103", "status"), "Name:\tpython3\nVmRSS:\t30000 kB\nVmHWM:\t31000 kB\nRssAnon:\t25000 kB\nRssFile:\t5000 kB\nThreads:\t3\n")

	// Sensitive files that must never be opened or recorded.
	for _, pid := range []string{"101", "102", "103"} {
		writeTestFile(t, filepath.Join(procRoot, pid, "cmdline"), "python\x00"+sentinel+"\x00")
		writeTestFile(t, filepath.Join(procRoot, pid, "environ"), sentinel+"\x00TOKEN=secret-token\n")
		writeTestFile(t, filepath.Join(procRoot, pid, "maps"), "00400000 /media/private/film-123.mp4\n")
	}

	var reads []string
	collector = &Collector{
		CgroupRoot:   cgroupRoot,
		ProcRoot:     procRoot,
		SelfPID:      102,
		PlatformOS:   "linux",
		PlatformArch: "amd64",
		Now:          fixedNow,
		ReadFile: func(path string) ([]byte, error) {
			reads = append(reads, path)
			return os.ReadFile(path)
		},
	}
	t.Cleanup(func() {
		for _, path := range reads {
			base := filepath.Base(path)
			if base == "cmdline" || base == "environ" || base == "maps" || base == "smaps" || base == "exe" || base == "cwd" {
				t.Errorf("collector opened sensitive proc file: %s", path)
			}
		}
	})
	return collector, cgroupRoot, procRoot, sentinel
}

func TestCollectCgroupV2AndProcesses(t *testing.T) {
	collector, cgroupRoot, _, sentinel := seedLinuxFixture(t)
	sample := collector.Collect(7, 60*time.Second)

	if sample.TS != "2026-12-22T02:03:04.567Z" || sample.TSUnixMS != fixedNow().UnixMilli() || sample.Seq != 7 {
		t.Fatalf("sample metadata = %+v", sample)
	}
	if sample.OS != "linux" || sample.Arch != "amd64" || sample.PID != 102 || sample.IntervalS != 60 {
		t.Fatalf("sample identity = %+v", sample)
	}
	cgroup := sample.Cgroup
	if !cgroup.Available || cgroup.Version != 2 || cgroup.Error != "" {
		t.Fatalf("cgroup = %+v", cgroup)
	}
	if cgroup.Current == nil || *cgroup.Current != 720896000 || cgroup.Peak == nil || *cgroup.Peak != 900000000 || cgroup.Limit == nil || *cgroup.Limit != 2147483648 {
		t.Fatalf("cgroup current/peak/limit = %v %v %v", cgroup.Current, cgroup.Peak, cgroup.Limit)
	}
	if cgroup.Stat.File == nil || *cgroup.Stat.File != 594542592 || cgroup.Stat.Anon == nil || *cgroup.Stat.Anon != 115343360 {
		t.Fatalf("stat file/anon = %v %v", cgroup.Stat.File, cgroup.Stat.Anon)
	}
	if cgroup.Stat.Kernel == nil || *cgroup.Stat.Kernel != 8388608 || cgroup.Stat.Sock == nil || *cgroup.Stat.Sock != 65536 {
		t.Fatalf("stat kernel/sock = %v %v", cgroup.Stat.Kernel, cgroup.Stat.Sock)
	}
	if cgroup.Events == nil || cgroup.Events.High != 1 || cgroup.Events.Max != 2 {
		t.Fatalf("events = %+v", cgroup.Events)
	}
	if cgroup.PSI == nil || cgroup.PSI.Some == nil || cgroup.PSI.Some.Avg10 != 0.10 || cgroup.PSI.Some.Total != 1234 {
		t.Fatalf("psi some = %+v", cgroup.PSI)
	}
	if cgroup.PSI.Full == nil || cgroup.PSI.Full.Total != 99 {
		t.Fatalf("psi full = %+v", cgroup.PSI.Full)
	}

	procs := sample.Processes
	if procs.Source != "cgroup.procs" || procs.Listed != 3 || procs.Inspected != 3 || procs.Truncated || procs.Error != "" {
		t.Fatalf("processes meta = %+v", procs)
	}
	if len(procs.Top) != 3 {
		t.Fatalf("top len = %d, want 3", len(procs.Top))
	}
	// Sorted by RSS descending: 101 (80MB), 102 (60MB), 103 (30MB).
	if procs.Top[0].PID != 101 || procs.Top[0].Comm != "ffmpeg" || procs.Top[1].PID != 102 || procs.Top[2].PID != 103 {
		t.Fatalf("top order = %+v", procs.Top)
	}
	if procs.Top[0].RSS == nil || *procs.Top[0].RSS != 80000*1024 {
		t.Fatalf("top[0].rss = %v", procs.Top[0].RSS)
	}
	if procs.Top[0].PSS == nil || *procs.Top[0].PSS != 50000*1024 {
		t.Fatalf("top[0].pss = %v", procs.Top[0].PSS)
	}
	if procs.Top[1].PSS != nil {
		t.Fatalf("process without smaps_rollup must have nil PSS, got %v", *procs.Top[1].PSS)
	}

	if sample.Go.HeapSys == 0 || sample.Go.Goroutines == 0 {
		t.Fatalf("go stats empty: %+v", sample.Go)
	}

	raw, err := json.Marshal(sample)
	if err != nil {
		t.Fatalf("marshal sample: %v", err)
	}
	text := string(raw)
	for _, forbidden := range []string{sentinel, "secret-token", "film-123", cgroupRoot, os.TempDir()} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("sample JSON leaked forbidden content %q: %s", forbidden, text)
		}
	}
	if strings.Contains(text, "cmdline") || strings.Contains(text, "environ") {
		t.Fatalf("sample JSON mentions forbidden fields: %s", text)
	}
	// The json line stays well below the per-line cap.
	if len(raw) > MaxLineBytes {
		t.Fatalf("sample line = %d bytes, exceeds cap %d", len(raw), MaxLineBytes)
	}
}

func TestCollectCgroupV1(t *testing.T) {
	root := t.TempDir()
	cgroupRoot := filepath.Join(root, "cgroup")
	procRoot := filepath.Join(root, "proc")
	memoryDir := filepath.Join(cgroupRoot, "memory")
	writeTestFile(t, filepath.Join(memoryDir, "memory.stat"), "total_rss 104857600\ntotal_cache 209715200\nrss 1\ncache 2\ntotal_shmem 4096\nslab 8192\nsock 16\nkernel_stack 32\ntotal_active_file 1024\ntotal_inactive_file 2048\n")
	writeTestFile(t, filepath.Join(memoryDir, "memory.usage_in_bytes"), "314572800\n")
	writeTestFile(t, filepath.Join(memoryDir, "memory.max_usage_in_bytes"), "400000000\n")
	writeTestFile(t, filepath.Join(memoryDir, "memory.limit_in_bytes"), "9223372036854771712\n")
	writeTestFile(t, filepath.Join(memoryDir, "cgroup.procs"), "201\n")
	writeTestFile(t, filepath.Join(procRoot, "201", "status"), "Name:\tjavsp-go\nVmRSS:\t51200 kB\n")

	collector := &Collector{
		CgroupRoot: cgroupRoot, ProcRoot: procRoot, SelfPID: 201,
		PlatformOS: "linux", PlatformArch: "amd64", Now: fixedNow,
	}
	sample := collector.Collect(1, time.Minute)
	cgroup := sample.Cgroup
	if !cgroup.Available || cgroup.Version != 1 {
		t.Fatalf("v1 cgroup = %+v", cgroup)
	}
	if cgroup.Current == nil || *cgroup.Current != 314572800 {
		t.Fatalf("v1 current = %v", cgroup.Current)
	}
	if cgroup.Peak == nil || *cgroup.Peak != 400000000 {
		t.Fatalf("v1 peak = %v", cgroup.Peak)
	}
	if cgroup.Limit != nil {
		t.Fatalf("v1 unlimited sentinel must be omitted, got %d", *cgroup.Limit)
	}
	if cgroup.Stat.Anon == nil || *cgroup.Stat.Anon != 104857600 || cgroup.Stat.File == nil || *cgroup.Stat.File != 209715200 {
		t.Fatalf("v1 stat = %+v", cgroup.Stat)
	}
	if cgroup.Stat.Kernel != nil {
		t.Fatalf("v1 kernel must stay nil, got %v", *cgroup.Stat.Kernel)
	}
	if len(sample.Processes.Top) != 1 || sample.Processes.Top[0].PID != 201 {
		t.Fatalf("v1 processes = %+v", sample.Processes)
	}
}

func TestCollectCgroupV1SmallLimitKept(t *testing.T) {
	root := t.TempDir()
	memoryDir := filepath.Join(root, "cgroup", "memory")
	writeTestFile(t, filepath.Join(memoryDir, "memory.stat"), "total_rss 100\ntotal_cache 200\n")
	writeTestFile(t, filepath.Join(memoryDir, "memory.usage_in_bytes"), "300\n")
	writeTestFile(t, filepath.Join(memoryDir, "memory.limit_in_bytes"), "536870912\n")
	collector := &Collector{CgroupRoot: filepath.Join(root, "cgroup"), ProcRoot: filepath.Join(root, "proc"), SelfPID: 1, PlatformOS: "linux", PlatformArch: "amd64"}
	cgroup, _ := collector.collectCgroup("linux", "amd64")
	if cgroup.Limit == nil || *cgroup.Limit != 536870912 {
		t.Fatalf("v1 real limit = %v", cgroup.Limit)
	}
}

func TestCollectCgroupMissingAndNonLinux(t *testing.T) {
	root := t.TempDir()
	// Linux with no cgroup files: explicit non-platform reason.
	collector := &Collector{
		CgroupRoot: filepath.Join(root, "missing-cgroup"), ProcRoot: filepath.Join(root, "missing-proc"),
		SelfPID: 1, PlatformOS: "linux", PlatformArch: "amd64", Now: fixedNow,
	}
	sample := collector.Collect(1, time.Minute)
	if sample.Cgroup.Available || sample.Cgroup.Version != 0 {
		t.Fatalf("missing cgroup should be unavailable: %+v", sample.Cgroup)
	}
	if !strings.Contains(sample.Cgroup.Error, "未找到可读的 cgroup") {
		t.Fatalf("missing cgroup reason = %q", sample.Cgroup.Error)
	}
	if statFieldCount(sample.Cgroup.Stat) != 0 || sample.Cgroup.Current != nil {
		t.Fatalf("missing cgroup must have empty stats: %+v", sample.Cgroup)
	}
	if sample.Processes.Error == "" {
		t.Fatalf("missing /proc should report a process reason: %+v", sample.Processes)
	}
	if sample.Go.HeapSys == 0 {
		t.Fatal("Go runtime stats must still be present")
	}

	// Windows/non-Linux: explicit platform reason with empty stats.
	collector = &Collector{
		CgroupRoot: filepath.Join(root, "missing-cgroup"), ProcRoot: filepath.Join(root, "missing-proc"),
		SelfPID: 1, PlatformOS: "windows", PlatformArch: "amd64", Now: fixedNow,
	}
	sample = collector.Collect(1, time.Minute)
	if sample.Cgroup.Available || !strings.Contains(sample.Cgroup.Error, "仅支持 Linux") {
		t.Fatalf("windows cgroup = %+v", sample.Cgroup)
	}
	if sample.Processes.Error == "" || !strings.Contains(sample.Processes.Error, "仅支持 Linux") {
		t.Fatalf("windows processes = %+v", sample.Processes)
	}
	if sample.OS != "windows" || sample.Arch != "amd64" {
		t.Fatalf("platform fields = %s/%s", sample.OS, sample.Arch)
	}
}

func TestCollectCgroupUnreadablePermission(t *testing.T) {
	root := t.TempDir()
	cgroupRoot := filepath.Join(root, "cgroup")
	writeTestFile(t, filepath.Join(cgroupRoot, "memory.stat"), "file 1\n")
	collector := &Collector{
		CgroupRoot: cgroupRoot, ProcRoot: filepath.Join(root, "proc"), SelfPID: 1,
		PlatformOS: "linux", PlatformArch: "amd64", Now: fixedNow,
		ReadFile: func(path string) ([]byte, error) {
			if filepath.Base(path) == "memory.stat" {
				return nil, os.ErrPermission
			}
			return os.ReadFile(path)
		},
	}
	sample := collector.Collect(1, time.Minute)
	if sample.Cgroup.Available || !strings.Contains(sample.Cgroup.Error, "权限不足") {
		t.Fatalf("permission cgroup = %+v", sample.Cgroup)
	}
}

func TestCollectCgroupMalformedFieldsDegrade(t *testing.T) {
	root := t.TempDir()
	cgroupRoot := filepath.Join(root, "cgroup")
	procRoot := filepath.Join(root, "proc")
	writeTestFile(t, filepath.Join(cgroupRoot, "memory.stat"), "file broken\nanon 2097152\nsock also-bad\ninactive_file 4096\n")
	writeTestFile(t, filepath.Join(cgroupRoot, "memory.current"), "not-a-number\n")
	writeTestFile(t, filepath.Join(cgroupRoot, "memory.max"), "max\n")
	writeTestFile(t, filepath.Join(cgroupRoot, "memory.peak"), "bad\n")
	writeTestFile(t, filepath.Join(cgroupRoot, "memory.events"), "garbage\noom broken\n")
	writeTestFile(t, filepath.Join(cgroupRoot, "memory.pressure"), "garbage\n")
	collector := &Collector{CgroupRoot: cgroupRoot, ProcRoot: procRoot, SelfPID: 1, PlatformOS: "linux", PlatformArch: "amd64", Now: fixedNow}
	sample := collector.Collect(1, time.Minute)
	cgroup := sample.Cgroup
	if !cgroup.Available || cgroup.Version != 2 {
		t.Fatalf("malformed cgroup should still be detected: %+v", cgroup)
	}
	if cgroup.Stat.File != nil || cgroup.Stat.Sock != nil {
		t.Fatalf("malformed fields must be nil: %+v", cgroup.Stat)
	}
	if cgroup.Stat.Anon == nil || *cgroup.Stat.Anon != 2097152 || cgroup.Stat.InactiveFile == nil || *cgroup.Stat.InactiveFile != 4096 {
		t.Fatalf("valid fields lost: %+v", cgroup.Stat)
	}
	if cgroup.Current != nil || cgroup.Peak != nil || cgroup.Limit != nil {
		t.Fatalf("malformed current/peak/max must be nil: %+v", cgroup)
	}
	if !strings.Contains(cgroup.Error, "memory.current 格式异常") {
		t.Fatalf("malformed current reason = %q", cgroup.Error)
	}
	if cgroup.Events != nil || cgroup.PSI != nil {
		t.Fatalf("malformed events/psi must be nil: %+v %+v", cgroup.Events, cgroup.PSI)
	}

	// memory.stat where every line is garbage: still available, explicit note.
	writeTestFile(t, filepath.Join(cgroupRoot, "memory.stat"), "total garbage\n")
	sample = collector.Collect(2, time.Minute)
	if !sample.Cgroup.Available || !strings.Contains(sample.Cgroup.Error, "memory.stat 无可识别字段") {
		t.Fatalf("empty stat note = %+v", sample.Cgroup)
	}
}

func TestCollectNestedCgroupPathFromSelfCgroup(t *testing.T) {
	root := t.TempDir()
	cgroupRoot := filepath.Join(root, "cgroup")
	procRoot := filepath.Join(root, "proc")
	nested := filepath.Join(cgroupRoot, "docker", "abc")
	writeTestFile(t, filepath.Join(nested, "memory.stat"), "file 100\nanon 200\nkernel 300\n")
	writeTestFile(t, filepath.Join(nested, "memory.current"), "600\n")
	writeTestFile(t, filepath.Join(nested, "cgroup.procs"), "7\n")
	writeTestFile(t, filepath.Join(procRoot, "self", "cgroup"), "0::/docker/abc\n")
	writeTestFile(t, filepath.Join(procRoot, "7", "status"), "Name:\tserver\nVmRSS:\t1024 kB\n")
	collector := &Collector{CgroupRoot: cgroupRoot, ProcRoot: procRoot, SelfPID: 7, PlatformOS: "linux", PlatformArch: "amd64", Now: fixedNow}
	sample := collector.Collect(1, time.Minute)
	if !sample.Cgroup.Available || sample.Cgroup.Path != "/docker/abc" {
		t.Fatalf("nested cgroup = %+v", sample.Cgroup)
	}
	if sample.Cgroup.Stat.File == nil || *sample.Cgroup.Stat.File != 100 {
		t.Fatalf("nested stat = %+v", sample.Cgroup.Stat)
	}
	if len(sample.Processes.Top) != 1 || sample.Processes.Top[0].PID != 7 {
		t.Fatalf("nested processes = %+v", sample.Processes)
	}
}

func TestCollectProcessTopAndInspectCaps(t *testing.T) {
	root := t.TempDir()
	cgroupRoot := filepath.Join(root, "cgroup")
	procRoot := filepath.Join(root, "proc")
	writeTestFile(t, filepath.Join(cgroupRoot, "memory.stat"), "file 1\n")
	writeTestFile(t, filepath.Join(cgroupRoot, "memory.current"), "2\n")
	writeTestFile(t, filepath.Join(cgroupRoot, "cgroup.procs"), "11\n12\n13\n14\n15\n")
	// RSS values out of PID order, with a tie between 12 and 14.
	writeTestFile(t, filepath.Join(procRoot, "11", "status"), "Name:\tp11\nVmRSS:\t100 kB\n")
	writeTestFile(t, filepath.Join(procRoot, "12", "status"), "Name:\tp12\nVmRSS:\t500 kB\n")
	writeTestFile(t, filepath.Join(procRoot, "13", "status"), "Name:\tp13\nVmRSS:\t900 kB\n")
	writeTestFile(t, filepath.Join(procRoot, "14", "status"), "Name:\tp14\nVmRSS:\t500 kB\n")
	writeTestFile(t, filepath.Join(procRoot, "15", "status"), "Name:\tp15\nVmRSS:\t100 kB\n")
	collector := &Collector{
		CgroupRoot: cgroupRoot, ProcRoot: procRoot, SelfPID: 1, PlatformOS: "linux", PlatformArch: "amd64",
		TopProcs: 2, InspectProcs: 4, Now: fixedNow,
	}
	sample := collector.Collect(1, time.Minute)
	procs := sample.Processes
	if procs.Listed != 5 || procs.Inspected != 4 || !procs.Truncated || len(procs.Top) != 2 {
		t.Fatalf("caps: %+v", procs)
	}
	// Inspected 11..14: top 2 are 13 (900) then 12 (500, lower PID wins tie).
	if procs.Top[0].PID != 13 || procs.Top[1].PID != 12 {
		t.Fatalf("top order = %+v", procs.Top)
	}
}

func TestCollectCgroupProcsUnreadableFallsBackToSelf(t *testing.T) {
	root := t.TempDir()
	cgroupRoot := filepath.Join(root, "cgroup")
	procRoot := filepath.Join(root, "proc")
	writeTestFile(t, filepath.Join(cgroupRoot, "memory.stat"), "file 1\n")
	writeTestFile(t, filepath.Join(cgroupRoot, "memory.current"), "2\n")
	// cgroup.procs intentionally missing.
	writeTestFile(t, filepath.Join(procRoot, "77", "status"), "Name:\tjavsp-go\nVmRSS:\t2048 kB\n")
	collector := &Collector{CgroupRoot: cgroupRoot, ProcRoot: procRoot, SelfPID: 77, PlatformOS: "linux", PlatformArch: "amd64", Now: fixedNow}
	sample := collector.Collect(1, time.Minute)
	if sample.Processes.Source != "self" {
		t.Fatalf("source = %q, want self", sample.Processes.Source)
	}
	if !strings.Contains(sample.Processes.Error, "cgroup.procs 文件不存在") {
		t.Fatalf("fallback note = %q", sample.Processes.Error)
	}
	if len(sample.Processes.Top) != 1 || sample.Processes.Top[0].PID != 77 {
		t.Fatalf("fallback processes = %+v", sample.Processes)
	}
}

func TestCollectProcStatusMalformedAndCommSanitized(t *testing.T) {
	root := t.TempDir()
	cgroupRoot := filepath.Join(root, "cgroup")
	procRoot := filepath.Join(root, "proc")
	writeTestFile(t, filepath.Join(cgroupRoot, "memory.stat"), "file 1\n")
	writeTestFile(t, filepath.Join(cgroupRoot, "memory.current"), "2\n")
	writeTestFile(t, filepath.Join(cgroupRoot, "cgroup.procs"), "31\n32\n33\n")
	writeTestFile(t, filepath.Join(procRoot, "31", "status"), "Name:\tbad\x01\nname\nVmRSS:\tbroken\n")
	writeTestFile(t, filepath.Join(procRoot, "32", "status"), "Name:\t"+strings.Repeat("x", 80)+"\nVmRSS:\t2048 kB\n")
	// PID 33 has no status (exited); it must be skipped without failing.
	collector := &Collector{CgroupRoot: cgroupRoot, ProcRoot: procRoot, SelfPID: 1, PlatformOS: "linux", PlatformArch: "amd64", Now: fixedNow}
	sample := collector.Collect(1, time.Minute)
	procs := sample.Processes
	if procs.Listed != 3 || procs.Inspected != 2 || len(procs.Top) != 2 {
		t.Fatalf("malformed status processes = %+v", procs)
	}
	for _, row := range procs.Top {
		if len(row.Comm) > maxCommBytes {
			t.Fatalf("comm longer than cap: %q", row.Comm)
		}
		for _, r := range row.Comm {
			if r < 0x20 {
				t.Fatalf("comm kept control char: %q", row.Comm)
			}
		}
	}
	if procs.Top[0].PID != 32 {
		t.Fatalf("top[0] = %+v", procs.Top[0])
	}
}

// TestCollectCostIsBounded documents the sampler's cost: one sample opens a
// small fixed set of files (cgroup memory files + cgroup.procs + per-PID
// status/smaps_rollup, capped at InspectProcs) and reads only those. The test
// uses the fake Linux fixture; real values depend on the number of processes.
func TestCollectCostIsBounded(t *testing.T) {
	collector, cgroupRoot, procRoot, _ := seedLinuxFixture(t)
	var reads int
	var bytesRead int64
	collector.ReadFile = func(path string) ([]byte, error) {
		data, err := os.ReadFile(path)
		reads++
		bytesRead += int64(len(data))
		return data, err
	}
	const samples = 20
	start := time.Now()
	for i := 0; i < samples; i++ {
		collector.Collect(uint64(i+1), time.Minute)
	}
	elapsed := time.Since(start)
	readsPerSample := reads / samples
	bytesPerSample := bytesRead / samples
	t.Logf("cost: %d file reads/sample, %d bytes/sample, %v/sample (fixture cgroup=%s proc=%s)",
		readsPerSample, bytesPerSample, elapsed/samples, cgroupRoot, procRoot)
	if readsPerSample > 40 {
		t.Fatalf("file reads/sample = %d, want <= 40 for the 3-process fixture", readsPerSample)
	}
	if bytesPerSample > 64*1024 {
		t.Fatalf("bytes/sample = %d, want <= 64 KiB", bytesPerSample)
	}
	if perSample := elapsed / samples; perSample > 100*time.Millisecond {
		t.Fatalf("sample took %v, want << 100ms", perSample)
	}
}
