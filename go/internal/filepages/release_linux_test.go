//go:build linux

package filepages

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func init() {
	advise = func(int, int64, int64, int) error { return nil }
}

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

func TestLegacyReleaseFadviseParameters(t *testing.T) {
	original := advise
	t.Cleanup(func() { advise = original })
	calls := 0
	advise = func(fd int, offset, length int64, advice int) error {
		calls++
		if fd < 0 || offset != 0 || length != 0 || advice != unix.FADV_DONTNEED {
			t.Fatal("unexpected legacy advice parameters")
		}
		return nil
	}
	if skipped := Skipped("", "preview_batch_release", 1); skipped.Skipped != 1 || calls != 0 {
		t.Fatal("skip must not call fadvise")
	}
	root := t.TempDir()
	file := writeFile(t, filepath.Join(root, "frame.jpg"), writeContent(4096))
	report := Release(Options{TaskID: "t1", Op: "preview_extraction", Paths: []string{file}, AllowedRoots: []string{root}})
	if calls != 1 || !report.Supported || report.Released != 1 || report.Bytes != 4096 || report.Failed != 0 {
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
