package organize

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestAcquireLockExclusiveAndRelease(t *testing.T) {
	root := t.TempDir()
	output := filepath.Join(root, "nested", "output")
	lock, err := AcquireLock(output)
	if err != nil {
		t.Fatal(err)
	}
	if lock.Output != output && filepath.Clean(lock.Output) != filepath.Clean(output) {
		t.Fatalf("lock output = %q, want %q", lock.Output, output)
	}
	if _, err := os.Stat(lock.Path()); err != nil {
		t.Fatalf("lock file missing: %v", err)
	}
	if filepath.Base(lock.Path()) != OrganizeLockName {
		t.Fatalf("lock path = %q", lock.Path())
	}
	raw := readFile(t, lock.Path())
	if len(raw) < 2 || raw[0] != '{' {
		t.Fatalf("lock payload = %q", raw)
	}
	var payload struct {
		PID int    `json:"pid"`
		ID  string `json:"id"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode lock payload %q: %v", raw, err)
	}
	if payload.PID != os.Getpid() || len(payload.ID) != 32 {
		t.Fatalf("lock payload = %+v", payload)
	}

	_, err = AcquireLock(output)
	if err == nil {
		t.Fatal("second AcquireLock must fail")
	}
	var locked *LockedError
	if !errors.As(err, &locked) {
		t.Fatalf("error type = %T, want *LockedError", err)
	}
	if locked.Path != lock.Path() {
		t.Fatalf("locked path = %q, want %q", locked.Path, lock.Path())
	}

	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
	if err := lock.Release(); err != nil {
		t.Fatalf("second Release = %v", err)
	}
	requireFileAbsent(t, lock.Path())

	again, err := AcquireLock(output)
	if err != nil {
		t.Fatalf("reacquire after release: %v", err)
	}
	if err := again.Release(); err != nil {
		t.Fatal(err)
	}
}

func TestAcquireLockPreservesExistingStaleFile(t *testing.T) {
	output := t.TempDir()
	lockPath := writeFile(t, filepath.Join(output, OrganizeLockName), []byte("stale-owner"))
	if _, err := AcquireLock(output); err == nil {
		t.Fatal("stale lock must block acquisition")
	}
	requireFileBytes(t, lockPath, "stale-owner")
}
