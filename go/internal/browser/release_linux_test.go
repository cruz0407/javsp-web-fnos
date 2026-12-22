//go:build linux

package browser

import (
	"bytes"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func writeFakeProc(t *testing.T, root string, pid int, comm, state string, ppid, pgrp int, cmdline []string, maps []string) {
	t.Helper()
	base := filepath.Join(root, strconv.Itoa(pid))
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatalf("mkdir proc: %v", err)
	}
	stat := strconv.Itoa(pid) + " (" + comm + ") " + state + " " + strconv.Itoa(ppid) + " " + strconv.Itoa(pgrp) + " 0 0 0 0\n"
	if err := os.WriteFile(filepath.Join(base, "stat"), []byte(stat), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "cmdline"), []byte(strings.Join(cmdline, "\x00")), 0o644); err != nil {
		t.Fatal(err)
	}
	if len(maps) > 0 {
		var lines []string
		for i, path := range maps {
			lines = append(lines, "0040000"+strconv.Itoa(i)+"-0050000"+strconv.Itoa(i)+" r-xp 00000000 08:01 "+strconv.Itoa(100+i)+" "+path)
		}
		if err := os.WriteFile(filepath.Join(base, "maps"), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}


func TestDiscoverReleaseProcessesAttributesSessionTree(t *testing.T) {
	procRoot := t.TempDir()
	old := releaseProcRoot
	releaseProcRoot = procRoot
	t.Cleanup(func() { releaseProcRoot = old })
	profile := filepath.Join(os.TempDir(), "javsp-browser-fake-session", "profile")
	meta := releaseMeta{
		ProfileDir: profile,
		Binary:     "/usr/lib/chromium/chromium",
		WrapperPID: 100,
	}
	writeFakeProc(t, procRoot, 100, "python3", "S", 1, 5000, []string{"python3", "-m", "javsp_web.browser_reaper"}, nil)
	writeFakeProc(t, procRoot, 101, "chromedriver", "S", 100, 101, []string{"/usr/lib/chromium/chromedriver", "--port=1"}, nil)
	writeFakeProc(t, procRoot, 102, "chromium", "S", 101, 101,
		[]string{"/usr/lib/chromium/chromium", "--user-data-dir=" + profile}, nil)
	writeFakeProc(t, procRoot, 103, "chromium", "S", 102, 101,
		[]string{"/usr/lib/chromium/chromium", "--type=renderer"}, nil)
	writeFakeProc(t, procRoot, 104, "chromium", "Z", 1, 101,
		[]string{"/usr/lib/chromium/chromium", "--type=gpu-process"}, nil)
	writeFakeProc(t, procRoot, 900, "chromium", "S", 1, 900,
		[]string{"/usr/lib/chromium/chromium", "--user-data-dir=/tmp/javsp-browser-other/profile"}, nil)

	rows, notes := discoverReleaseProcesses(meta)
	if len(notes) != 0 {
		t.Fatalf("unexpected notes: %v", notes)
	}
	got := map[int]bool{}
	for _, row := range rows {
		got[row.PID] = true
	}
	for _, pid := range []int{100, 101, 102, 103, 104} {
		if !got[pid] {
			t.Fatalf("missing session pid %d in %v", pid, got)
		}
	}
	if got[900] || got[os.Getpid()] {
		t.Fatalf("unrelated pid leaked into session: %v", got)
	}
}

func TestCollectReleaseFilesPolicyAndKinds(t *testing.T) {
	procRoot := t.TempDir()
	old := releaseProcRoot
	releaseProcRoot = procRoot
	t.Cleanup(func() { releaseProcRoot = old })
	base := filepath.Join(os.TempDir(), "javsp-browser-"+filepath.Base(t.TempDir()))
	profile := filepath.Join(base, "profile")
	if err := os.MkdirAll(filepath.Join(profile, "Default"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	prefs := filepath.Join(profile, "Default", "Preferences")
	if err := os.WriteFile(prefs, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	binary := filepath.Join(binDir, "chromium")
	if err := os.WriteFile(binary, append([]byte("\x7fELF"), bytes.Repeat([]byte{1}, 64)...), 0o755); err != nil {
		t.Fatal(err)
	}
	lib := filepath.Join(binDir, "libGLESv2.so")
	if err := os.WriteFile(lib, append([]byte("\x7fELF"), bytes.Repeat([]byte{2}, 32)...), 0o644); err != nil {
		t.Fatal(err)
	}
	pak := filepath.Join(binDir, "resources.pak")
	if err := os.WriteFile(pak, []byte("PAK data"), 0o644); err != nil {
		t.Fatal(err)
	}
	dataRoot := t.TempDir()
	media := filepath.Join(dataRoot, "poster.jpg")
	if err := os.WriteFile(media, []byte("jpeg"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("JAVSP_WEB_DATA_DIR", dataRoot)
	writeFakeProc(t, procRoot, 102, "chromium", "S", 1, 101,
		[]string{binary, "--user-data-dir=" + profile},
		[]string{binary, lib, pak, media, "/tmp/deleted-file.so (deleted)",
			"/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf"})
	rows, _ := discoverReleaseProcesses(releaseMeta{ProfileDir: profile, RootPID: 102, Binary: binary})
	files, skipped, _ := collectReleaseFiles(releaseMeta{ProfileDir: profile, RootPID: 102, Binary: binary}, rows)
	byName := map[string]releaseFile{}
	for _, file := range files {
		byName[filepath.Base(file.Path)] = file
	}
	if byName["Preferences"].Kind != "profile" {
		t.Fatalf("Preferences kind=%q", byName["Preferences"].Kind)
	}
	if byName["chromium"].Kind != "executable" {
		t.Fatalf("chromium kind=%q", byName["chromium"].Kind)
	}
	if byName["libGLESv2.so"].Kind != "library" {
		t.Fatalf("lib kind=%q", byName["libGLESv2.so"].Kind)
	}
	if byName["resources.pak"].Kind != "resource" {
		t.Fatalf("pak kind=%q", byName["resources.pak"].Kind)
	}
	if _, ok := byName["poster.jpg"]; ok {
		t.Fatalf("protected media path collected: %v", byName)
	}
	reasons := map[string]string{}
	for _, item := range skipped {
		reasons[filepath.Base(item["path"])] = item["reason"]
	}
	for name, want := range map[string]string{
		"poster.jpg":              "protected_data_root",
		"deleted-file.so (deleted)": "deleted",
		"DejaVuSans.ttf":          "shared_host_cache",
	} {
		if reasons[name] != want {
			t.Fatalf("skipped[%s]=%q want %q (all %v)", name, reasons[name], want, reasons)
		}
	}
}

func TestMappedByOtherProcessesBlocksSharedFiles(t *testing.T) {
	procRoot := t.TempDir()
	old := releaseProcRoot
	releaseProcRoot = procRoot
	t.Cleanup(func() { releaseProcRoot = old })
	lib := filepath.Join(t.TempDir(), "libc.so.6")
	if err := os.WriteFile(lib, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	unique := filepath.Join(t.TempDir(), "resources.pak")
	if err := os.WriteFile(unique, []byte("y"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeFakeProc(t, procRoot, 102, "chromium", "S", 1, 101, nil, []string{lib, unique})
	writeFakeProc(t, procRoot, 500, "python3", "S", 1, 500, nil, []string{lib})
	blocked := mappedByOtherProcesses([]string{lib, unique}, map[int]bool{102: true})
	if len(blocked) != 1 || blocked[0] != lib {
		t.Fatalf("blocked=%v want [%s]", blocked, lib)
	}
}

func TestFinishBrowserReleaseFadvisesRemovesAndLogs(t *testing.T) {
	base := filepath.Join(os.TempDir(), "javsp-browser-test-"+filepath.Base(t.TempDir()))
	profile := filepath.Join(base, "profile")
	if err := os.MkdirAll(profile, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(profile, "Preferences")
	if err := os.WriteFile(file, bytes.Repeat([]byte("x"), 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	var logBuffer bytes.Buffer
	oldWriter := log.Writer()
	log.SetOutput(&logBuffer)
	t.Cleanup(func() { log.SetOutput(oldWriter) })

	snap := beginBrowserRelease(releaseMeta{ProfileDir: profile, Reason: "close"})
	report := finishBrowserRelease(snap)
	cleanup, _ := report["cleanup"].(map[string]any)
	if cleanup == nil || cleanup["removed"] != true {
		t.Fatalf("profile not removed: %#v", report["cleanup"])
	}
	if _, err := os.Stat(base); !os.IsNotExist(err) {
		t.Fatalf("profile base still exists: %v", err)
	}
	filesSection, _ := report["files"].(map[string]any)
	fadvise, _ := filesSection["fadvise"].(map[string]any)
	if fadvise == nil || fadvise["supported"] != true {
		t.Fatalf("fadvise unsupported on linux: %v", filesSection)
	}
	if released, _ := fadvise["released"].(int); released < 1 {
		t.Fatalf("expected the profile file to be released, got %v", fadvise)
	}
	if !strings.Contains(logBuffer.String(), goReleaseLogPrefix) ||
		!strings.Contains(logBuffer.String(), `"engine":"go"`) {
		t.Fatalf("release log line missing: %q", logBuffer.String())
	}
}

func TestTerminateReleaseProcessesKillsTreeAndEscalates(t *testing.T) {
	profile := filepath.Join(os.TempDir(), "javsp-browser-term-"+filepath.Base(t.TempDir()))
	cmd := exec.Command("sh", "-c", "trap '' TERM; sleep 30", profile)
	if err := cmd.Start(); err != nil {
		t.Skipf("sh unavailable: %v", err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
	})
	meta := releaseMeta{ProfileDir: profile, RootPID: cmd.Process.Pid}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		rows, _ := discoverReleaseProcesses(meta)
		if len(rows) >= 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	report := terminateReleaseProcesses(meta, 100*time.Millisecond, 300*time.Millisecond, 1500*time.Millisecond)
	if report["ok"] != true {
		t.Fatalf("terminate failed: %#v", report)
	}
	if report["escalated"] != true {
		t.Fatalf("expected SIGTERM -> SIGKILL escalation for trap '' TERM: %#v", report)
	}
	remaining, _ := report["remaining"].([]releaseProc)
	if len(remaining) != 0 {
		t.Fatalf("remaining processes: %#v", remaining)
	}
	_, _ = cmd.Process.Wait()
	if rows, _ := discoverReleaseProcesses(meta); len(rows) != 0 {
		t.Fatalf("session still present after terminate: %#v", rows)
	}
}
func TestReleaseProtectedPrefixesNeverMatchMedia(t *testing.T) {
	roots := []string{"/proc", "/sys", "/video", "/vol1"}
	if releaseProtected("/usr/lib/chromium/chromium", roots) {
		t.Fatalf("chromium binary misclassified as protected")
	}
	if !releaseProtected("/video/movie/poster.jpg", roots) {
		t.Fatalf("media path not protected")
	}
	if releaseProtected("/usr/lib/x86_64-linux-gnu/libc.so.6", roots) {
		t.Fatalf("system library misclassified as protected")
	}
}
