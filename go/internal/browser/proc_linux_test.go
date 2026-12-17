//go:build linux

package browser

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Process-governance tests (P3b-linux). No Chromium, no shell and no external
// network: re-executed test helpers and sleep stand in for the browser tree.
// CI runs these under -race as well.

func waitUntil(t *testing.T, d time.Duration, pred func() bool) bool {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if pred() {
			return true
		}
		time.Sleep(25 * time.Millisecond)
	}
	return pred()
}

func procGone(pid int) bool {
	_, err := os.Stat("/proc/" + strconv.Itoa(pid))
	return err != nil
}

// ownedCommand runs cmd with the reaper told to keep its hands off: the same
// registration startProcessGroup uses for Chromium.
func ownedCommand(cmd *exec.Cmd) error {
	if err := cmd.Start(); err != nil {
		return err
	}
	reaperRegister(cmd.Process.Pid)
	err := cmd.Wait()
	reaperUnregister(cmd.Process.Pid)
	return err
}

// TestOrphanHelperProcess is re-executed by TestSubreaperReapsOrphan: it
// starts a short sleeper and exits WITHOUT waiting, orphaning the sleeper.
func TestOrphanHelperProcess(t *testing.T) {
	if os.Getenv("GO_BROWSER_ORPHAN_HELPER") != "1" {
		t.Skip("helper process, re-exec only")
	}
	cmd := exec.Command("sleep", "0.4")
	if err := cmd.Start(); err != nil {
		os.Exit(1)
	}
	fmt.Println(cmd.Process.Pid)
	os.Exit(0)
}

func TestSubreaperReapsOrphan(t *testing.T) {
	if err := EnableSubreaper(); err != nil {
		t.Fatalf("subreaper: %v", err)
	}
	if !ReaperStats().Subreaper {
		t.Fatal("subreaper not enabled")
	}
	before := ReaperStats().OrphansReaped
	// The helper backgrounds a short sleep and exits at once: the sleep is
	// orphaned and must reparent to this (subreaper) process, exit, and be
	// wait4'd by the reaper instead of lingering as a zombie.
	cmd := exec.Command(os.Args[0], "-test.run=^TestOrphanHelperProcess$")
	cmd.Env = append(os.Environ(), "GO_BROWSER_ORPHAN_HELPER=1")
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := ownedCommand(cmd); err != nil {
		t.Fatalf("helper: %v", err)
	}
	orphan, err := strconv.Atoi(strings.TrimSpace(out.String()))
	if err != nil || orphan <= 0 {
		t.Fatalf("orphan pid = %q (%v)", out.String(), err)
	}
	ok := waitUntil(t, 4*time.Second, func() bool {
		s := ReaperStats()
		return s.OrphansReaped > before && s.LastOrphanPID == orphan && procGone(orphan)
	})
	if !ok {
		t.Fatalf("orphan %d not reaped: %+v", orphan, ReaperStats())
	}
}

func TestReaperDoesNotStealOwnedChild(t *testing.T) {
	if err := EnableSubreaper(); err != nil {
		t.Fatalf("subreaper: %v", err)
	}
	before := ReaperStats().OrphansReaped
	// A normal exec.Cmd lifecycle must keep working with the reaper running:
	// cmd.Wait reaps its own child (no ECHILD), the reaper never counts it.
	for i := 0; i < 3; i++ {
		if err := ownedCommand(exec.Command("sleep", "0.2")); err != nil {
			t.Fatalf("owned child %d: %v", i, err)
		}
	}
	if got := ReaperStats().OrphansReaped; got != before {
		t.Fatalf("reaper stole owned children: %d -> %d", before, got)
	}
}

// TestGroupHelperProcess is re-executed by TestProcessGroupKillTakesWholeTree:
// it spawns two sleepers (same process group) and stays alive as the leader.
func TestGroupHelperProcess(t *testing.T) {
	if os.Getenv("GO_BROWSER_GROUP_HELPER") != "1" {
		t.Skip("helper process, re-exec only")
	}
	for i := 0; i < 2; i++ {
		cmd := exec.Command("sleep", "30")
		if err := cmd.Start(); err != nil {
			os.Exit(1)
		}
	}
	time.Sleep(30 * time.Second)
}

func TestProcessGroupKillTakesWholeTree(t *testing.T) {
	if err := EnableSubreaper(); err != nil {
		t.Fatalf("subreaper: %v", err)
	}
	// Helper plus two sleepers: one process group, three processes.
	helperEnv := append(os.Environ(), "GO_BROWSER_GROUP_HELPER=1")
	p, err := startProcessGroup(os.Args[0], []string{"-test.run=^TestGroupHelperProcess$"}, helperEnv)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	defer p.Release()
	pid := p.PID()
	if !waitUntil(t, 3*time.Second, func() bool {
		n := 0
		for _, q := range ScanProcs() {
			if q.PGid == pid && q.State != "Z" {
				n++
			}
		}
		return n >= 3
	}) {
		t.Fatalf("process group %d did not materialize", pid)
	}
	// Setpgid: the leader's pgid equals its pid.
	for _, q := range ScanProcs() {
		if q.PID == pid && q.PGid != pid {
			t.Fatalf("pgid = %d, want %d (Setpgid)", q.PGid, pid)
		}
	}
	p.Kill()
	if !p.WaitExit(3 * time.Second) {
		t.Fatal("group leader did not exit after Kill")
	}
	if !waitUntil(t, 4*time.Second, func() bool {
		for _, q := range ScanProcs() {
			if q.PGid == pid {
				return false // live or zombie member left
			}
		}
		return true
	}) {
		t.Fatalf("process group %d left members behind", pid)
	}
}

// TestPdeathsigHelperProcess is re-executed by TestPdeathsigOnParentDeath: it
// launches a sleeper with Pdeathsig and exits WITHOUT killing it. The kernel
// must SIGKILL the sleeper when this process dies.
func TestPdeathsigHelperProcess(t *testing.T) {
	if os.Getenv("GO_BROWSER_PDEATH_HELPER") != "1" {
		t.Skip("helper process, re-exec only")
	}
	p, err := startProcessGroup("sleep", []string{"30"}, nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(p.PID())
	os.Exit(0)
}

func TestPdeathsigOnParentDeath(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestPdeathsigHelperProcess$")
	cmd.Env = append(os.Environ(), "GO_BROWSER_PDEATH_HELPER=1")
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := ownedCommand(cmd); err != nil {
		t.Fatalf("helper: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(out.String()))
	if err != nil || pid <= 0 {
		t.Fatalf("helper pid = %q (%v)", out.String(), err)
	}
	if !waitUntil(t, 3*time.Second, func() bool { return procGone(pid) }) {
		// Clean up so a failure does not leak a 30s sleeper.
		_ = exec.Command("kill", "-9", strconv.Itoa(pid)).Run()
		t.Fatalf("sleeper %d survived parent death (Pdeathsig missing)", pid)
	}
}

func TestScanProcsSeesSelf(t *testing.T) {
	found := false
	for _, p := range ScanProcs() {
		if p.PID == os.Getpid() {
			found = true
			if p.State == "" || p.Cmd == "" {
				t.Fatalf("self sample incomplete: %+v", p)
			}
		}
	}
	if !found {
		t.Fatal("ScanProcs missed this process")
	}
}
