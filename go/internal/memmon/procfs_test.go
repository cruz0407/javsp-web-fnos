package memmon

import (
	"strings"
	"testing"
)

func TestParseSizeKB(t *testing.T) {
	valid := []struct {
		raw  string
		want uint64
	}{
		{"1234 kB", 1234 * 1024},
		{"0 kB", 0},
		{"12 KiB", 12 * 1024},
		{"42", 42 * 1024},
		{"  7   kB  ", 7 * 1024},
	}
	for _, item := range valid {
		got, ok := parseSizeKB(item.raw)
		if !ok || got != item.want {
			t.Fatalf("parseSizeKB(%q) = %d, %v; want %d, true", item.raw, got, ok, item.want)
		}
	}
	for _, raw := range []string{"", "abc kB", "-1 kB", "12 MB", "12 kB extra", "99999999999999999999 kB"} {
		if value, ok := parseSizeKB(raw); ok {
			t.Fatalf("parseSizeKB(%q) = %d, true; want invalid", raw, value)
		}
	}
}

func TestSanitizeCommAndText(t *testing.T) {
	if got := sanitizeComm("java\x00script\n\u0007"); got != "java script" {
		t.Fatalf("sanitizeComm control = %q", got)
	}
	long := strings.Repeat("a", 100)
	if got := sanitizeComm(long); len(got) != maxCommBytes {
		t.Fatalf("sanitizeComm length = %d, want %d", len(got), maxCommBytes)
	}
	// Multi-byte runes must not be cut in half.
	got := sanitizeText(strings.Repeat("中", 20), 10)
	if !strings.HasPrefix("中中中中中中中中中中中中中中中中中中中中", got) || len(got) > 10 || !strings.Contains("中中中中中中中中中中中中中中中中中中中中", got) {
		t.Fatalf("sanitizeText multi-byte = %q", got)
	}
	for _, r := range got {
		if r == '\uFFFD' {
			t.Fatalf("sanitizeText produced replacement rune: %q", got)
		}
	}
	if got := sanitizeText("a\x00b\nc", 200); got != "a b c" {
		t.Fatalf("sanitizeText control = %q", got)
	}
}

func TestParseProcStatus(t *testing.T) {
	text := `Name:	javsp-go
Umask:	0022
State:	S (sleeping)
Pid:	4242
VmPeak:	  900000 kB
VmSize:	  800000 kB
VmHWM:	  240000 kB
VmRSS:	  120000 kB
RssAnon:	   90000 kB
RssFile:	   30000 kB
RssShmem:	     100 kB
Threads:	17
voluntary_ctxt_switches:	123
`
	sample, ok := parseProcStatus(text)
	if !ok {
		t.Fatal("parseProcStatus rejected valid status")
	}
	if sample.Comm != "javsp-go" {
		t.Fatalf("comm = %q", sample.Comm)
	}
	check := func(name string, got *uint64, want uint64) {
		t.Helper()
		if got == nil || *got != want {
			t.Fatalf("%s = %v, want %d", name, got, want)
		}
	}
	check("rss", sample.RSS, 120000*1024)
	check("hwm", sample.HWM, 240000*1024)
	check("anon", sample.RSSAnon, 90000*1024)
	check("file", sample.RSSFile, 30000*1024)
	check("threads", sample.Threads, 17)
}

func TestParseProcStatusMalformedFieldsAreSkipped(t *testing.T) {
	text := "Name: ok\nVmRSS: broken kB\nVmHWM: 12 MB\nRssAnon: -5 kB\nThreads: many\n"
	sample, ok := parseProcStatus(text)
	if !ok {
		t.Fatal("a valid Name should keep the sample")
	}
	if sample.Comm != "ok" {
		t.Fatalf("comm = %q", sample.Comm)
	}
	if sample.RSS != nil || sample.HWM != nil || sample.RSSAnon != nil || sample.Threads != nil {
		t.Fatalf("malformed fields must stay nil: %+v", sample)
	}
	if _, ok := parseProcStatus("garbage without fields\n"); ok {
		t.Fatal("empty/garbage status must report not found")
	}
}

func TestParseSmapsRollup(t *testing.T) {
	text := `00400000-7ffd0000 ---p 00000000 00:00 0 [rollup]
Rss:             120000 kB
Pss:              80000 kB
Pss_Anon:         60000 kB
Pss_File:         20000 kB
Pss_Shmem:         1000 kB
Shared_Clean:     10000 kB
Private_Dirty:    90000 kB
`
	pss, anon, file := parseSmapsRollup(text)
	if pss == nil || *pss != 80000*1024 {
		t.Fatalf("pss = %v", pss)
	}
	if anon == nil || *anon != 60000*1024 {
		t.Fatalf("pss_anon = %v", anon)
	}
	if file == nil || *file != 20000*1024 {
		t.Fatalf("pss_file = %v", file)
	}
	// Malformed Pss / unknown unit is ignored without dropping the others.
	pss, anon, file = parseSmapsRollup("Pss: nope\nPss_Anon: 2 MB\nPss_File: 3 kB\n")
	if pss != nil || anon != nil || file == nil || *file != 3*1024 {
		t.Fatalf("malformed smaps = %v %v %v", pss, anon, file)
	}
}

func TestParseCgroupStatV2AndMalformed(t *testing.T) {
	text := `anon 115343360
file 594542592
kernel 8388608
slab 4000000
slab_reclaimable 3000000
slab_unreclaimable 1000000
shmem 100000
active_file 200000
inactive_file 300000
active_anon 400000
inactive_anon 500000
sock 600000
page_tables 700000
kernel_stack 800000
file_mapped 900000
file_dirty 111
file_writeback 222
pgfault 999999
pgmajfault 123
file notanumber
anon_extra -7
page_tables_overflow 999999999999999999999999999
`
	stat := cgroupStatV2(parseKVUint(text))
	checks := map[string]struct {
		got  *uint64
		want uint64
	}{
		"file":               {stat.File, 594542592},
		"anon":               {stat.Anon, 115343360},
		"kernel":             {stat.Kernel, 8388608},
		"slab":               {stat.Slab, 4000000},
		"shmem":              {stat.Shmem, 100000},
		"active_file":        {stat.ActiveFile, 200000},
		"inactive_file":      {stat.InactiveFile, 300000},
		"active_anon":        {stat.ActiveAnon, 400000},
		"inactive_anon":      {stat.InactiveAnon, 500000},
		"sock":               {stat.Sock, 600000},
		"page_tables":        {stat.PageTables, 700000},
		"kernel_stack":       {stat.KernelStack, 800000},
		"slab_reclaimable":   {stat.SlabReclaimable, 3000000},
		"slab_unreclaimable": {stat.SlabUnreclaimable, 1000000},
		"file_mapped":        {stat.FileMapped, 900000},
		"pgfault":            {stat.PGFAULT, 999999},
	}
	for name, item := range checks {
		if item.got == nil || *item.got != item.want {
			t.Fatalf("%s = %v, want %d", name, item.got, item.want)
		}
	}
	if statFieldCount(stat) != 19 {
		t.Fatalf("statFieldCount = %d, want 19 (malformed lines skipped)", statFieldCount(stat))
	}
}

func TestParseCgroupStatV1Mapping(t *testing.T) {
	text := `cache 500
rss 100
total_cache 520
total_rss 120
total_shmem 30
shmem 30
slab 40
sock 5
kernel_stack 6
total_active_file 70
total_inactive_file 80
total_active_anon 90
total_inactive_anon 100
total_mapped_file 11
total_dirty 12
total_writeback 13
pgfault 14
pgmajfault 15
`
	stat := cgroupStatV1(parseKVUint(text))
	check := func(name string, got *uint64, want uint64) {
		t.Helper()
		if got == nil || *got != want {
			t.Fatalf("%s = %v, want %d", name, got, want)
		}
	}
	check("file", stat.File, 520)
	check("anon", stat.Anon, 120)
	check("shmem", stat.Shmem, 30)
	check("slab", stat.Slab, 40)
	check("sock", stat.Sock, 5)
	check("kernel_stack", stat.KernelStack, 6)
	check("active_file", stat.ActiveFile, 70)
	check("inactive_file", stat.InactiveFile, 80)
	check("active_anon", stat.ActiveAnon, 90)
	check("inactive_anon", stat.InactiveAnon, 100)
	check("file_mapped", stat.FileMapped, 11)
	check("file_dirty", stat.FileDirty, 12)
	check("file_writeback", stat.FileWriteback, 13)
	check("pgfault", stat.PGFAULT, 14)
	check("pgmajfault", stat.PGMAJFAULT, 15)
	if stat.Kernel != nil {
		t.Fatal("v1 has no kernel total; Kernel must stay nil")
	}
}

func TestParseCgroupEventsAndMalformed(t *testing.T) {
	events := parseCgroupEvents("low 1\nhigh 2\nmax 3\noom 4\noom_kill 5\noom_group_kill 6\nbad notanumber\n")
	if events == nil {
		t.Fatal("events nil")
	}
	if events.Low != 1 || events.High != 2 || events.Max != 3 || events.OOM != 4 || events.OOMKill != 5 || events.OOMGroupKill != 6 {
		t.Fatalf("events = %+v", events)
	}
	if got := parseCgroupEvents("nonsense\noom broken\n"); got != nil {
		t.Fatalf("malformed events must be nil, got %+v", got)
	}
}

func TestParsePSIAndMalformed(t *testing.T) {
	text := "some avg10=0.12 avg60=0.34 avg300=0.56 total=789\nfull avg10=bad avg60=bad avg300=bad total=oops\n"
	psi := parsePSI(text)
	if psi == nil || psi.Some == nil {
		t.Fatalf("psi = %+v", psi)
	}
	some := psi.Some
	if some.Avg10 != 0.12 || some.Avg60 != 0.34 || some.Avg300 != 0.56 || some.Total != 789 {
		t.Fatalf("some = %+v", some)
	}
	if psi.Full != nil {
		t.Fatalf("full with all-malformed pairs must be absent: %+v", psi.Full)
	}
	if got := parsePSI("bogus\nsome avg10=nan total=1\n"); got == nil || got.Some == nil || got.Some.Total != 1 {
		t.Fatalf("partial psi = %+v", got)
	}
	if got := parsePSI("garbage\n"); got != nil {
		t.Fatalf("garbage psi = %+v", got)
	}
}

func TestParseCgroupProcs(t *testing.T) {
	pids := parseCgroupProcs("10\n\n20\n10\nbad\n-1\n0\n30\n")
	if len(pids) != 3 || pids[0] != 10 || pids[1] != 20 || pids[2] != 30 {
		t.Fatalf("pids = %v", pids)
	}
}

func TestParseSelfCgroupAndMountinfo(t *testing.T) {
	v2Rel, v2OK, v1Rel, v1OK := parseSelfCgroup("12:memory:/docker/py\n0::/docker/abc\n")
	if !v2OK || v2Rel != "/docker/abc" || !v1OK || v1Rel != "/docker/py" {
		t.Fatalf("self cgroup = %q %v %q %v", v2Rel, v2OK, v1Rel, v1OK)
	}
	if _, v2Found, _, v1Found := parseSelfCgroup("garbage\n"); v2Found || v1Found {
		t.Fatal("garbage self cgroup must not parse")
	}
	// Malformed v1 controller line is skipped.
	v2Rel, v2OK, v1Rel, v1OK = parseSelfCgroup("5:cpu,cpuacct:/x\n")
	if v2OK || v1OK || v2Rel != "" || v1Rel != "" {
		t.Fatalf("unexpected cgroup parse: %q %v %q %v", v2Rel, v2OK, v1Rel, v1OK)
	}

	mountinfo := strings.Join([]string{
		"1 0 0:1 / /sys rw - sysfs sysfs rw",
		"2 0 0:30 /docker/abc /sys/fs/cgroup rw - cgroup2 cgroup2 rw",
	}, "\n")
	root, point, ok := parseMountinfoCgroup2(mountinfo)
	if !ok || root != "/docker/abc" || point != "/sys/fs/cgroup" {
		t.Fatalf("mountinfo2 = %q %q %v", root, point, ok)
	}
	root, point, ok = parseMountinfoCgroup1Memory("3 0 0:20 / /sys/fs/cgroup/memory rw - cgroup cgroup rw,memory\n")
	if !ok || root != "/" || point != "/sys/fs/cgroup/memory" {
		t.Fatalf("mountinfo1 = %q %q %v", root, point, ok)
	}
	if _, _, ok := parseMountinfoCgroup2("1 0 0:1 / /sys rw - sysfs sysfs rw\n"); ok {
		t.Fatal("sysfs line must not look like cgroup2")
	}

	if got := adjustCgroupRel("/docker/abc", "/docker/abc"); got != "/" {
		t.Fatalf("adjust same root = %q", got)
	}
	if got := adjustCgroupRel("/docker", "/docker/abc/sub"); got != "/abc/sub" {
		t.Fatalf("adjust nested = %q", got)
	}
	if got := adjustCgroupRel("/", "/docker/abc"); got != "/docker/abc" {
		t.Fatalf("adjust root = %q", got)
	}
	if got := adjustCgroupRel("/other", "/docker/abc"); got != "/docker/abc" {
		t.Fatalf("adjust unmatched = %q", got)
	}
}

func TestCgroupCandidateOrder(t *testing.T) {
	v2 := cgroupV2Candidates("/sys/fs/cgroup", "/docker/abc", "/", "/host/cgroup", true, true)
	if len(v2) < 3 || v2[0] != "/host/cgroup/docker/abc" || v2[1] != "/host/cgroup" {
		t.Fatalf("v2 candidates = %v", v2)
	}
	v1 := cgroupV1Candidates("/sys/fs/cgroup", "/docker/py", "/", "/host/memory", true, true)
	if len(v1) < 3 || v1[0] != "/host/memory/docker/py" || v1[1] != "/host/memory" {
		t.Fatalf("v1 candidates = %v", v1)
	}
	// Non-cgroup2 mount: only the conventional base remains.
	fallback := cgroupV2Candidates(`C:\fake\cgroup`, "", "", "", false, false)
	if len(fallback) != 1 || fallback[0] != `C:\fake\cgroup` {
		t.Fatalf("fallback candidates = %v", fallback)
	}
}
