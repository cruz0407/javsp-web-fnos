package txn

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func assertNoWriteTemps(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".javsp-write-") {
			t.Fatalf("leftover temp file: %s", entry.Name())
		}
	}
}

func TestAtomicTextExactBytesParentsAndParentSync(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "deep", "nested", "journal.json")
	text := "{\"note\": \"中文 & <tag>\\r\\n\"}\n"
	var synced []string
	withSyncHook(t, func(path string) error {
		synced = append(synced, path)
		return nil
	})
	if err := AtomicText(target, text); err != nil {
		t.Fatalf("AtomicText: %v", err)
	}
	requireBytes(t, target, text)
	if len(synced) != 1 || synced[0] != filepath.Dir(target) {
		t.Fatalf("sync dir calls = %v, want [%s]", synced, filepath.Dir(target))
	}
	assertNoWriteTemps(t, filepath.Dir(target))
}

func TestAtomicTextReplacesExisting(t *testing.T) {
	dir := t.TempDir()
	target := writeTestFile(t, filepath.Join(dir, "journal.json"), []byte("old"))
	if err := AtomicText(target, "new"); err != nil {
		t.Fatalf("AtomicText: %v", err)
	}
	requireBytes(t, target, "new")
	assertNoWriteTemps(t, dir)
}

func TestAtomicTextFsyncFailurePreservesExistingAndCleansTemp(t *testing.T) {
	dir := t.TempDir()
	target := writeTestFile(t, filepath.Join(dir, "journal.json"), []byte("old metadata"))
	original := atomicSyncFile
	atomicSyncFile = func(*os.File) error { return errors.New("disk full") }
	t.Cleanup(func() { atomicSyncFile = original })
	if err := AtomicText(target, "new metadata"); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("AtomicText error = %v", err)
	}
	requireBytes(t, target, "old metadata")
	assertNoWriteTemps(t, dir)
}

func TestAtomicTextRenameFailureCleansTemp(t *testing.T) {
	dir := t.TempDir()
	targetDir := filepath.Join(dir, "target.json")
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		t.Fatal(err)
	}
	keep := writeTestFile(t, filepath.Join(targetDir, "keep.txt"), []byte("keep"))
	if err := AtomicText(targetDir, "cannot replace directory"); err == nil {
		t.Fatal("expected rename failure")
	}
	requireBytes(t, keep, "keep")
	assertNoWriteTemps(t, dir)
}
