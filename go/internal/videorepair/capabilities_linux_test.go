//go:build linux

package videorepair

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// LinuxLauncher re-execs the calling binary, including under go test.
func TestMain(m *testing.M) {
	if code, ok := RunLauncherHelper(os.Args); ok {
		os.Exit(code)
	}
	os.Exit(m.Run())
}

func TestLinuxLauncherRealHelper(t *testing.T) {
	path, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("requires ffmpeg; image smoke is mandatory")
	}
	t.Setenv("JAVSP_REPAIR_CGROUP_DIR", "")
	r := NewRunner(ToolPaths{FFmpeg: path}, NewPlatformLauncher())
	defer r.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err := r.Run(ctx, RunSpec{Tool: "ffmpeg", Args: []string{"-version"}})
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("helper failed: %v exit %d", err, result.ExitCode)
	}
	hs := result.Handshake
	if hs.NiceState != CapStateApplied || hs.Nice != 19 || hs.IOPrioState != CapStateApplied || hs.IOPrio != ioprioIdleValue {
		t.Fatalf("helper scheduling: %+v", hs)
	}
}

func TestPriorityReadbackAndErrors(t *testing.T) {
	if ioprioWhoProcess != 1 || niceFromKernel(1) != 19 || niceFromKernel(20) != 0 || niceFromKernel(40) != -20 {
		t.Fatal("Linux priority ABI")
	}
	for _, tc := range []struct {
		set, get      error
		got           int
		state, reason string
	}{
		{nil, nil, 19, CapStateApplied, ""},
		{syscall.EPERM, nil, 0, CapStateDenied, "setpriority: EPERM"},
		{syscall.ENOSYS, nil, 0, CapStateUnsupported, "ENOSYS"},
		{nil, syscall.EACCES, 0, CapStateUnverified, "getpriority: EACCES"},
		{nil, nil, 0, CapStateUnverified, "读回"},
	} {
		state, reason := priorityResult("setpriority", "getpriority", tc.set, tc.get, tc.got, 19)
		if state != tc.state || !strings.Contains(reason, tc.reason) {
			t.Errorf("got %s %s", state, reason)
		}
	}
}

func TestLauncherCapabilityEvidence(t *testing.T) {
	t.Setenv("JAVSP_REPAIR_CGROUP_DIR", "")
	l := &LinuxLauncher{}
	p := DefaultPolicy()
	c := l.Capabilities(p)
	if c.Nice.Observed == "0" || c.IOPriority.Observed == "none" || c.Cgroup.State != CapStateOff || c.RSS.State == CapStateApplied {
		t.Fatalf("invented evidence: %+v", c)
	}
	l.hasHandshake = true
	l.lastHandshake = Handshake{Nice: 19, NiceState: CapStateApplied, IOPrioState: CapStateDenied, Errors: map[string]string{"ioprio": "ioprio_set: EPERM"}, Cgroup: "leaf", CPUWeight: "100", IOWeight: "default 10"}
	c = l.Capabilities(p)
	if c.Priority.State == CapStateApplied || !strings.Contains(c.IOPriority.Reason, "EPERM") || c.Cgroup.State == CapStateApplied {
		t.Fatalf("false success: %+v", c)
	}
	l.lastHandshake.CPUWeight = "10"
	l.lastHandshake.IOPrioState = CapStateApplied
	l.lastHandshake.IOPrio = ioprioIdleValue
	l.rssKiB = 513 * 1024
	c = l.Capabilities(p)
	if c.Cgroup.State != CapStateApplied || c.Priority.State != CapStateApplied || !c.RSS.OverLimit || !strings.Contains(c.RSS.Reason, "超过") {
		t.Fatalf("missing evidence: %+v", c)
	}
	if readRSSKiB(os.Getpid()) <= 0 {
		t.Fatal("missing self RSS")
	}
	dir := t.TempDir()
	if joinDelegatedCgroup(dir, &Handshake{}) == nil {
		t.Fatal("accepted ordinary directory")
	}
	if _, err := os.Stat(filepath.Join(dir, "cgroup.procs")); !os.IsNotExist(err) {
		t.Fatal("must not create control files")
	}
}
