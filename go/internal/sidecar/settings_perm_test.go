package sidecar

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestConfigStoreCredentialFilesArePrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX file modes are not meaningful on Windows")
	}
	store, data := newTestConfigStore(t)
	if err := store.SeedData(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"config.yml", "presets.json"} {
		info, err := os.Stat(filepath.Join(data, name))
		if err != nil {
			t.Fatal(err)
		}
		if mode := info.Mode().Perm(); mode != 0o600 {
			t.Fatalf("%s mode = %o, want 600", name, mode)
		}
	}
	if err := store.WriteConfig("network:\n  retry: 2\n"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(data, "config.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("config.yml mode after write = %o, want 600", mode)
	}
}
