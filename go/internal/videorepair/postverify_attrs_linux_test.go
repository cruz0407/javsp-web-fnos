//go:build linux

package videorepair

import (
	"os"
	"path/filepath"
	"testing"
)

// 368: the JUR-020 ledger shape (output_meta mode 33216 = 0100700, original
// mode 33221 = 0100705) against real Linux stat modes, including the file type
// bits that fstat reports. A vendor ACL/mode projection that re-applies the
// source mode on the official path is a best-effort attribute delta; any other
// permission change stays an identity mismatch.
func TestLinuxInstalledModeProjectionRealBits(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "JUR-020.mp4")
	if err := os.WriteFile(target, []byte("installed-output"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0o705); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(target)
	if err != nil {
		t.Fatal(err)
	}
	projected := metaFromSourceStat(statFromInfo(info), "")
	if projected.Mode&0o7777 != 0o705 {
		t.Fatalf("expected a real 0705 mode, got %o", projected.Mode)
	}
	output := projected
	output.Mode = projected.Mode ^ 0o005 // recorded output mode 0700
	original := projected
	if !sameInstalledTargetMeta(projected, output, original) {
		t.Fatalf("projected source mode %o must be tolerated against output %o", projected.Mode, output.Mode)
	}
	if !sameInstalledTargetMeta(output, output, original) {
		t.Fatal("recorded output mode must stay acceptable")
	}
	for _, perm := range []uint32{0o755, 0o600, 0o777, 0o4705} {
		changed := output
		changed.Mode = output.Mode&^0o7777 | perm
		if sameInstalledTargetMeta(changed, output, original) {
			t.Fatalf("mode %o must be rejected as an identity mismatch", perm)
		}
	}
	// A backup snapshot comparison (no original baseline) stays strict.
	if sameInstalledTargetMeta(projected, output, FileMeta{}) {
		t.Fatal("mode tolerance must require the recorded original source mode")
	}
}
