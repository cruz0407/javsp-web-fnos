//go:build linux

package browser

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Real headed-Chromium tests (P3b-linux). Gated behind JAVSP_BROWSER_REAL=1 +
// DISPLAY + a system Chromium so the zero-external-network unit suite never
// needs a browser. Every page is served by a local httptest server: these
// tests exercise launch/stealth/navigation/Close/idle/stress/cancel process
// governance without touching any external site. CI runs them under Xvfb.

func realBrowserBinary(t *testing.T) string {
	t.Helper()
	if os.Getenv("JAVSP_BROWSER_REAL") != "1" {
		t.Skip("set JAVSP_BROWSER_REAL=1 with DISPLAY + Chromium to run real-browser tests")
	}
	if os.Getenv("DISPLAY") == "" {
		t.Skip("no DISPLAY (Xvfb) for headed Chromium")
	}
	bin := FindChromeBinary("linux")
	if bin == "" {
		t.Skip("no system Chromium found")
	}
	return bin
}

func localPage(t *testing.T, body string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprint(w, body)
	}))
	t.Cleanup(server.Close)
	return server
}

// waitNoBrowserProcs polls until no Chromium/chromedriver process remains
// (live or zombie). The CI runner has no other browser during this step.
func waitNoBrowserProcs(t *testing.T, d time.Duration) {
	t.Helper()
	if !waitUntil(t, d, func() bool { return len(BrowserProcs()) == 0 }) {
		for _, p := range BrowserProcs() {
			t.Logf("leftover: pid=%d ppid=%d pgid=%d state=%s rss=%.1fMB cmd=%.160s", p.PID, p.PPid, p.PGid, p.State, p.RSSMB, p.Cmd)
		}
		t.Fatalf("%d browser processes left after close", len(BrowserProcs()))
	}
}

// waitNoResidue additionally waits for the async subreaper to collect the
// orphaned Chromium helpers (zombies keep no cmdline, so BrowserProcs cannot
// see them; the reaper needs its ~300ms persistence window per zombie).
func waitNoResidue(t *testing.T, zombiesBaseline int, d time.Duration) {
	t.Helper()
	waitNoBrowserProcs(t, d)
	if !waitUntil(t, d, func() bool { return len(ZombieProcs()) <= zombiesBaseline }) {
		t.Fatalf("zombies not reaped: baseline %d, now %d", zombiesBaseline, len(ZombieProcs()))
	}
}

func selfRSSMB(t *testing.T) float64 {
	t.Helper()
	raw, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "VmRSS:") {
			if kb, err := strconv.Atoi(strings.Fields(line)[1]); err == nil {
				return float64(kb) / 1024.0
			}
		}
	}
	return 0
}

func fdCount(t *testing.T) int {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return 0
	}
	return len(entries)
}

func TestRealLaunchCloseNoResidue(t *testing.T) {
	bin := realBrowserBinary(t)
	server := localPage(t, cleanHTML)
	profileRoot := t.TempDir()
	profileDir, err := os.MkdirTemp(profileRoot, "javsp-browser-")
	if err != nil {
		t.Fatal(err)
	}
	zombiesBefore := len(ZombieProcs())
	sess, err := NewRodDriver().Launch(context.Background(), LaunchConfig{
		Binary: bin, ProfileDir: profileDir, Stealth: true,
	})
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := sess.Navigate(ctx, server.URL+"/rankings"); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	html, err := sess.HTML(ctx)
	if err != nil || !strings.Contains(html, "ABC-123") {
		t.Fatalf("html read: %v (len=%d)", err, len(html))
	}
	if len(ProcsWithProfile(profileDir)) == 0 {
		t.Fatal("expected a live Chromium tree for the profile")
	}
	if err := sess.Close(); err != nil {
		t.Logf("close returned: %v", err)
	}
	waitNoResidue(t, zombiesBefore, 10*time.Second)
	if _, err := os.Stat(profileDir); !os.IsNotExist(err) {
		t.Fatalf("profile dir not removed: %v", err)
	}
	if !ReaperStats().Subreaper {
		t.Fatal("subreaper must be enabled after a real launch")
	}
}

// TestRealIdleClose60s is the study §6 "空闲60s关闭" acceptance: a successful
// session keeps its driver for idle reuse, and exactly the frozen 60s window
// later the browser closes with no residue. Runs ~65s; CI-only.
func TestRealIdleClose60s(t *testing.T) {
	bin := realBrowserBinary(t)
	t.Setenv("JAVSP_GOOGLE_BROWSER_VNC", "1")
	server := localPage(t, cleanHTML)
	profileRoot := t.TempDir()
	m := New(Config{
		Driver: NewRodDriver(), ChromiumPath: bin, ProfileRoot: profileRoot,
		Lease: NewLocalLease(),
	})
	token := registerToken(t, m, "idle", 300)
	jobID, err := m.Start(context.Background(), token, server.URL+"/rankings", 60, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	out := waitJobState(t, m, token, jobID, 30*time.Second)
	if out.state != "done" {
		t.Fatalf("idle flow = %q (%q)", out.state, out.errMsg)
	}
	m.mu.Lock()
	driverAlive := m.driver != nil
	m.mu.Unlock()
	if !driverAlive {
		t.Fatal("successful session must keep the driver for idle reuse")
	}
	// The frozen idle window is 60s; poll past it for the timer to fire.
	deadline := time.Now().Add(75 * time.Second)
	for time.Now().Before(deadline) {
		m.mu.Lock()
		alive := m.driver != nil
		m.mu.Unlock()
		if !alive {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	m.mu.Lock()
	alive := m.driver != nil
	m.mu.Unlock()
	if alive {
		t.Fatal("idle driver must close after the 60s reuse window")
	}
	// closeDriver drops the slot before driver.Close finishes; poll for the
	// full cleanup (process tree, zombies, profile dirs).
	zombiesBefore := len(ZombieProcs())
	waitNoResidue(t, zombiesBefore, 10*time.Second)
	if !waitUntil(t, 5*time.Second, func() bool {
		entries, _ := os.ReadDir(profileRoot)
		return len(entries) == 0
	}) {
		entries, _ := os.ReadDir(profileRoot)
		t.Fatalf("idle close left profile dirs: %d", len(entries))
	}
	m.Shutdown()
}

// TestRealStressCycles is the CI short-form of the 48h leak soak: repeated
// launch/navigate/close cycles must not leak processes, zombies, profiles or
// fds. JAVSP_BROWSER_STRESS_CYCLES overrides the cycle count (NAS soak uses
// the same driver path for 48h; see REPORT).
func TestRealStressCycles(t *testing.T) {
	bin := realBrowserBinary(t)
	server := localPage(t, cleanHTML)
	cycles := 8
	if v := os.Getenv("JAVSP_BROWSER_STRESS_CYCLES"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cycles = n
		}
	}
	profileRoot := t.TempDir()
	rssBefore, fdBefore := selfRSSMB(t), fdCount(t)
	zombiesBefore := len(ZombieProcs())
	driver := NewRodDriver()
	for i := 0; i < cycles; i++ {
		profileDir, err := os.MkdirTemp(profileRoot, "javsp-browser-")
		if err != nil {
			t.Fatal(err)
		}
		sess, err := driver.Launch(context.Background(), LaunchConfig{
			Binary: bin, ProfileDir: profileDir, Stealth: true,
		})
		if err != nil {
			t.Fatalf("cycle %d launch: %v", i, err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		if err := sess.Navigate(ctx, server.URL+"/rankings"); err != nil {
			cancel()
			_ = sess.Close()
			t.Fatalf("cycle %d navigate: %v", i, err)
		}
		if _, err := sess.HTML(ctx); err != nil {
			cancel()
			_ = sess.Close()
			t.Fatalf("cycle %d html: %v", i, err)
		}
		cancel()
		if err := sess.Close(); err != nil {
			t.Logf("cycle %d close: %v", i, err)
		}
		if left := ProcsWithProfile(profileDir); len(left) != 0 {
			t.Fatalf("cycle %d left %d processes", i, len(left))
		}
		if _, err := os.Stat(profileDir); !os.IsNotExist(err) {
			t.Fatalf("cycle %d profile not removed", i)
		}
	}
	waitNoResidue(t, zombiesBefore, 15*time.Second)
	entries, _ := os.ReadDir(profileRoot)
	if len(entries) != 0 {
		t.Fatalf("stress left %d profile dirs", len(entries))
	}
	rssAfter, fdAfter := selfRSSMB(t), fdCount(t)
	t.Logf("stress %d cycles: rss %.1f -> %.1f MB, fds %d -> %d, orphans reaped %d",
		cycles, rssBefore, rssAfter, fdBefore, fdAfter, ReaperStats().OrphansReaped)
	if fdAfter > fdBefore+8 {
		t.Fatalf("fd leak: %d -> %d", fdBefore, fdAfter)
	}
	if rssAfter > rssBefore+150 {
		t.Fatalf("rss leak: %.1f -> %.1f MB", rssBefore, rssAfter)
	}
}

// TestRealCancelClosesTree: an unresolved local challenge with a visible
// control keeps the browser viewable (interactive -> waiting); Cancel must
// take the whole Chromium tree down promptly.
func TestRealCancelClosesTree(t *testing.T) {
	bin := realBrowserBinary(t)
	t.Setenv("JAVSP_GOOGLE_BROWSER_VNC", "1")
	// A visible button makes the live PageState probe report interactive,
	// exactly like a Turnstile-style control the operator can act on.
	server := localPage(t, `<html><head><title>Just a moment...</title></head>`+
		`<body><script>window._cf_chl_opt={};</script>`+
		`<button type="button">Verify you are human</button></body></html>`)
	zombiesBefore := len(ZombieProcs())
	m := New(Config{
		Driver: NewRodDriver(), ChromiumPath: bin, ProfileRoot: t.TempDir(),
		Lease: NewLocalLease(),
	})
	token := registerToken(t, m, "cancel", 300)
	if _, err := m.Start(context.Background(), token, server.URL+"/rankings", 60, nil, ""); err != nil {
		t.Fatal(err)
	}
	id := sessionIDFromJob(t, m, "cancel", 15*time.Second)
	waitPhase(t, m, id, 20*time.Second, "waiting")
	if len(BrowserProcs()) == 0 {
		t.Fatal("expected a live browser while waiting")
	}
	if ok, err := m.Cancel(context.Background(), id); err != nil || !ok {
		t.Fatalf("cancel = %v/%v", ok, err)
	}
	waitNoResidue(t, zombiesBefore, 10*time.Second)
	m.Shutdown()
}
