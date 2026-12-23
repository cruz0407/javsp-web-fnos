//go:build linux

package filepages

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestReleaseFadviseFailureDegradesPerFile(t *testing.T) {
	root := t.TempDir()
	good := writeFile(t, filepath.Join(root, "good.jpg"), "good")
	bad := writeFile(t, filepath.Join(root, "bad.jpg"), "bad")
	original := fadviseFile
	t.Cleanup(func() { fadviseFile = original })
	fadviseFile = func(path string) error {
		if path == bad {
			return errors.New("permission denied for /secret/media/bad.jpg")
		}
		return original(path)
	}
	report := Release(Options{Op: "image_processing", Paths: []string{good, bad}, AllowedRoots: []string{root}})
	if report.Released != 1 || report.Failed != 1 || report.Attempted != 2 {
		t.Fatalf("release report = %+v", report)
	}
	if len(report.Failures) != 1 || report.Failures[0].Kind != "image" {
		t.Fatalf("failures = %+v", report.Failures)
	}
	if got := report.Failures[0].Reason; got == "" || got == "/secret/media/bad.jpg" {
		t.Fatalf("failure reason not scrubbed: %q", got)
	}
	if _, err := os.Stat(good); err != nil {
		t.Fatalf("release must not delete the file: %v", err)
	}
}

func TestReleaseRealFadviseOnLinux(t *testing.T) {
	root := t.TempDir()
	file := writeFile(t, filepath.Join(root, "frame.jpg"), writeContent(4096))
	report := Release(Options{TaskID: "t1", Op: "preview_extraction", Paths: []string{file}, AllowedRoots: []string{root}})
	if !report.Supported || report.Released != 1 || report.Bytes != 4096 || report.Failed != 0 {
		t.Fatalf("linux release = %+v", report)
	}
}

func writeContent(n int) string {
	buf := make([]byte, n)
	for i := range buf {
		buf[i] = 'a' + byte(i%26)
	}
	return string(buf)
}
