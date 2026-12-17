package txn

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTestFile(t *testing.T, path string, data []byte) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

func readTestFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

func requireBytes(t *testing.T, path, want string) {
	t.Helper()
	if got := string(readTestFile(t, path)); got != want {
		t.Fatalf("%s = %q, want %q", path, got, want)
	}
}

func requireAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected %s absent, err=%v", path, err)
	}
}

func requirePresent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("expected %s present: %v", path, err)
	}
}

func txnEntries(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		t.Fatalf("readdir %s: %v", dir, err)
	}
	var names []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), TransactionPrefix) {
			names = append(names, entry.Name())
		}
	}
	return names
}

func requireNoTxn(t *testing.T, dir string) {
	t.Helper()
	if names := txnEntries(t, dir); len(names) != 0 {
		t.Fatalf("leftover transaction dirs: %v", names)
	}
}

func requireNoGuard(t *testing.T, output string) {
	t.Helper()
	requireAbsent(t, filepath.Join(output, RecoveryLockName))
}

func withLinkHook(t *testing.T, fn func(oldname, newname string) error) {
	t.Helper()
	original := linkFile
	linkFile = fn
	t.Cleanup(func() { linkFile = original })
}

func withSyncHook(t *testing.T, fn func(path string) error) {
	t.Helper()
	original := syncDir
	syncDir = fn
	t.Cleanup(func() { syncDir = original })
}

func readJSONMap(t *testing.T, path string) map[string]any {
	t.Helper()
	var data map[string]any
	dec := json.NewDecoder(strings.NewReader(string(readTestFile(t, path))))
	dec.UseNumber()
	if err := dec.Decode(&data); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	return data
}

func writeJSONMap(t *testing.T, path string, data map[string]any) {
	t.Helper()
	raw, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		t.Fatalf("encode %s: %v", path, err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

type crashEnv struct {
	root   string
	output string
	source string
	target string
	tx     *OrganizationTransaction
}

// abandonTransaction mirrors tests/test_core_recovery.py::abandon: a prepared
// and backed-up video is published and the journal is written in state, then
// the transaction is abandoned without Close (simulating a worker crash).
func abandonTransaction(t *testing.T, state string) *crashEnv {
	t.Helper()
	root := t.TempDir()
	output := filepath.Join(root, "output")
	source := writeTestFile(t, filepath.Join(root, "incoming", "TEST-001.mp4"), []byte("new"))
	target := writeTestFile(t, filepath.Join(output, "TEST-001.mp4"), []byte("old"))
	tx, err := NewOrganizationTransaction(output, "always")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Enter(); err != nil {
		t.Fatal(err)
	}
	if err := tx.AddVideo(source, target, false, []string{target}); err != nil {
		t.Fatal(err)
	}
	if err := tx.prepare(0); err != nil {
		t.Fatal(err)
	}
	if err := tx.backup(tx.operations[0].Conflicts[0], false); err != nil {
		t.Fatal(err)
	}
	sig, err := Signature(tx.operations[0].Staged)
	if err != nil {
		t.Fatal(err)
	}
	entry := Published{Path: target, Staged: tx.operations[0].Staged, Signature: sig}
	tx.published = append(tx.published, entry)
	if err := os.Link(entry.Staged, target); err != nil {
		t.Fatal(err)
	}
	tx.state = state
	if err := tx.journal(); err != nil {
		t.Fatal(err)
	}
	return &crashEnv{root: root, output: output, source: source, target: target, tx: tx}
}

// abandonCopiedTransaction is like abandonTransaction but forces the stage
// file to be an independent copy (cross-device fallback) so later changes to
// the source do not mutate the published target inode.
func abandonCopiedTransaction(t *testing.T, state string) *crashEnv {
	t.Helper()
	root := t.TempDir()
	output := filepath.Join(root, "output")
	source := writeTestFile(t, filepath.Join(root, "incoming", "TEST-002.mp4"), []byte("new"))
	target := writeTestFile(t, filepath.Join(output, "TEST-002.mp4"), []byte("old"))
	tx, err := NewOrganizationTransaction(output, "always")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Enter(); err != nil {
		t.Fatal(err)
	}
	if err := tx.AddVideo(source, target, false, []string{target}); err != nil {
		t.Fatal(err)
	}
	if err := prepareWithCopy(tx, 0); err != nil {
		t.Fatal(err)
	}
	if err := tx.backup(tx.operations[0].Conflicts[0], false); err != nil {
		t.Fatal(err)
	}
	sig, err := Signature(tx.operations[0].Staged)
	if err != nil {
		t.Fatal(err)
	}
	entry := Published{Path: target, Staged: tx.operations[0].Staged, Signature: sig}
	tx.published = append(tx.published, entry)
	if err := os.Link(entry.Staged, target); err != nil {
		t.Fatal(err)
	}
	tx.state = state
	if err := tx.journal(); err != nil {
		t.Fatal(err)
	}
	return &crashEnv{root: root, output: output, source: source, target: target, tx: tx}
}

// prepareWithCopy mirrors _prepare while forcing the cross-device copy branch
// for an independent staged inode.
func prepareWithCopy(tx *OrganizationTransaction, index int) error {
	op := &tx.operations[index]
	staged := filepath.Join(tx.stage, "publish-0"+pathlibSuffix(op.Source))
	current, err := Signature(op.Source)
	if err != nil {
		return err
	}
	if !signatureEqual(current, op.Signature) {
		return errors.New("source changed")
	}
	info, err := os.Stat(op.Source)
	if err != nil {
		return err
	}
	if err := copy2File(op.Source, staged, info); err != nil {
		return err
	}
	current, err = Signature(op.Source)
	if err != nil {
		return err
	}
	if !signatureEqual(current, op.Signature) {
		return errors.New("source changed during staging")
	}
	stagedInfo, err := os.Stat(staged)
	if err != nil {
		return err
	}
	if stagedInfo.Size() != op.Signature[2] {
		return errors.New("staged size mismatch")
	}
	op.Staged = staged
	return tx.journal()
}
