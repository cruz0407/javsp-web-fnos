//go:build linux

package videorepair

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLinuxPSIParserAndProcUsage(t *testing.T) {
	dir := t.TempDir()
	cpu := filepath.Join(dir, "cpu.pressure")
	ioFile := filepath.Join(dir, "io.pressure")
	os.WriteFile(cpu, []byte("some avg10=27.50 avg60=10.00 avg300=1.00 total=123\nfull avg10=1.50 avg60=0.00 avg300=0.00 total=1\n"), 0o600)
	os.WriteFile(ioFile, []byte("some avg10=12.25 avg60=5.00 avg300=0.00 total=99\nfull avg10=4.00 avg60=1.00 avg300=0.00 total=5\n"), 0o600)
	sample := readPSIFiles(cpu, ioFile)
	if !sample.Valid || sample.CPUSome != 27.5 || sample.CPUFull != 1.5 || sample.IOSome != 12.25 || sample.IOFull != 4 {
		t.Fatalf("unexpected PSI sample: %+v", sample)
	}
	if _, _, ok := readPSIFile(filepath.Join(dir, "missing")); ok {
		t.Fatal("missing PSI file must be invalid")
	}
	if ioprioLabel(ioprioIdleValue) != "idle" {
		t.Fatalf("ioprio label: %s", ioprioLabel(ioprioIdleValue))
	}
	// Reading our own /proc usage must work on Linux (soft cap monitor input).
	if _, _, ok := readProcUsage(os.Getpid()); !ok {
		t.Fatal("readProcUsage(self) failed on linux")
	}
	// Delegated leaf pressure is only used when a leaf was joined and readable.
	systemOnly, scope := samplePSIFrom("", cpu, ioFile)
	if scope != "system" || systemOnly.Self.Valid {
		t.Fatalf("system scope leaked self pressure: %s %+v", scope, systemOnly)
	}
	leaf := filepath.Join(dir, "leaf")
	os.MkdirAll(leaf, 0o700)
	delegated, scope := samplePSIFrom(leaf, cpu, ioFile)
	if scope != "system" || delegated.Self.Valid {
		t.Fatalf("leaf without pressure files must fall back to system only: %s %+v", scope, delegated)
	}
	os.WriteFile(filepath.Join(leaf, "cpu.pressure"), []byte("some avg10=2.00 avg60=1.00 avg300=0.00 total=3\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=0\n"), 0o600)
	os.WriteFile(filepath.Join(leaf, "io.pressure"), []byte("some avg10=35.00 avg60=20.00 avg300=5.00 total=50\nfull avg10=28.00 avg60=10.00 avg300=2.00 total=30\n"), 0o600)
	delegated, scope = samplePSIFrom(leaf, cpu, ioFile)
	if scope != "delegated-cgroup" || !delegated.Self.Valid || delegated.Self.IOSome != 35 || delegated.System.IOSome != 12.25 {
		t.Fatalf("delegated sample: %s %+v", scope, delegated)
	}
	if unavailable, scope := samplePSIFrom(leaf, filepath.Join(dir, "nope"), ioFile); scope != "unavailable" || unavailable.Valid() {
		t.Fatalf("missing system PSI must be unavailable: %s %+v", scope, unavailable)
	}
	// The internal launcher helper must accept only whitelisted tool basenames.
	// (RunLauncherHelper is exercised by the built binary in CI; here we check
	// the exported dispatch does not react to unrelated args.)
	if _, ok := RunLauncherHelper([]string{"javsp-go"}); ok {
		t.Fatal("unrelated argv must not enter launcher helper mode")
	}
}
