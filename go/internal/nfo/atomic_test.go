package nfo

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestAtomicTextWritesExactBytesAndCreatesParents(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "deep", "nested", "movie.nfo")
	text := "<?xml version=\"1.0\"?>\r\nline1\nline2\tend\n"
	if err := AtomicText(target, text); err != nil {
		t.Fatalf("AtomicText: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !bytes.Equal(got, []byte(text)) {
		t.Fatalf("content mismatch: got %q want %q", got, text)
	}
	assertNoTempFiles(t, filepath.Dir(target))
}

func TestAtomicTextReplacesExistingAndSyncsParent(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "movie.nfo")
	if err := os.WriteFile(target, []byte("old content"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	oldSync := syncDir
	calls := []string{}
	syncDir = func(path string) error {
		calls = append(calls, path)
		return nil
	}
	defer func() { syncDir = oldSync }()

	if err := AtomicText(target, "new content"); err != nil {
		t.Fatalf("AtomicText: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(got) != "new content" {
		t.Fatalf("expected replacement, got %q", got)
	}
	if len(calls) != 1 || calls[0] != dir {
		t.Fatalf("expected syncDir(%q), got %v", dir, calls)
	}
	assertNoTempFiles(t, dir)
	if runtime.GOOS != "windows" {
		st, err := os.Stat(target)
		if err != nil {
			t.Fatalf("stat: %v", err)
		}
		if perm := st.Mode().Perm(); perm != 0o600 {
			t.Logf("note: mode = %o (Python mkstemp also applies umask)", perm)
		}
	}
}

func TestAtomicTextFailureKeepsExistingAndCleansTemp(t *testing.T) {
	dir := t.TempDir()
	targetDir := filepath.Join(dir, "target.nfo")
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	keep := filepath.Join(targetDir, "keep.txt")
	if err := os.WriteFile(keep, []byte("keep"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := AtomicText(targetDir, "cannot replace directory"); err == nil {
		t.Fatalf("expected rename failure when target is a directory")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("existing directory content lost: %v", err)
	}
	assertNoTempFiles(t, dir)
}

func TestWritePreservesExistingFileOnGenerateError(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "movie.nfo")
	if err := os.WriteFile(target, []byte("previous"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	err := Write(Info{DVDID: "BAD-1", NfoTitle: "a\x00b"}, target, Options{})
	if err == nil {
		t.Fatalf("expected invalid char error")
	}
	if !errors.Is(err, ErrInvalidXML) {
		t.Fatalf("expected ErrInvalidXML, got %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(got) != "previous" {
		t.Fatalf("existing NFO was modified on failure: %q", got)
	}
	assertNoTempFiles(t, dir)
}

func TestWriteEndToEndUsesAtomicText(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "out", "movie.nfo")
	info := Info{
		DVDID:       "W-1",
		CID:         "w1",
		Title:       String("T"),
		NfoTitle:    "W-1 T",
		Plot:        "p",
		Genre:       []string{"G1"},
		Actress:     []string{"A"},
		ActressPics: map[string]string{"A": "u"},
	}
	opts := Options{CustomGenresFields: []string{}, CustomTagsFields: []string{}}
	if err := Write(info, target, opts); err != nil {
		t.Fatalf("Write: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !strings.Contains(string(got), "<actor>\n    <name>A</name>\n    <thumb>u</thumb>\n  </actor>") {
		t.Fatalf("unexpected end-to-end NFO:\n%s", got)
	}
	assertNoTempFiles(t, filepath.Dir(target))
}

func assertNoTempFiles(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".javsp-write-") {
			t.Fatalf("leftover temp file: %s", entry.Name())
		}
	}
}
