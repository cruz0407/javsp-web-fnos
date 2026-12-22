package browser

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRemoveProfileDirSafety(t *testing.T) {
	// Only a javsp-browser-/javsp-chromium- directory directly under the temp
	// root may be removed.
	own, err := os.MkdirTemp("", goProfilePrefix)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(own, "Preferences"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	report := removeProfileDir(own, "")
	if report["removed"] != true {
		t.Fatalf("own temp profile not removed: %#v", report)
	}
	if _, err := os.Stat(own); !os.IsNotExist(err) {
		t.Fatalf("own profile still exists: %v", err)
	}

	foreign, err := os.MkdirTemp("", "not-ours-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(foreign) })
	keep := filepath.Join(foreign, "keep.txt")
	if err := os.WriteFile(keep, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	refused := removeProfileDir(foreign, "")
	if refused["removed"] != false || refused["reason"] != "unsafe_prefix_refused" {
		t.Fatalf("foreign dir must be refused: %#v", refused)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("foreign file was deleted: %v", err)
	}

	empty := removeProfileDir("", "")
	if empty["removed"] != false || empty["reason"] != "no_session_dir" {
		t.Fatalf("empty dir report: %#v", empty)
	}

	// A javsp- prefix outside the configured temp root is refused too.
	customRoot := t.TempDir()
	custom, err := os.MkdirTemp(customRoot, goProfilePrefix)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(customRoot) })
	outside := removeProfileDir(custom, "")
	if outside["removed"] != false {
		t.Fatalf("custom-root path without profile root must be refused: %#v", outside)
	}
	allowed := removeProfileDir(custom, customRoot)
	if allowed["removed"] != true {
		t.Fatalf("configured profile root allowed: %#v", allowed)
	}
}

