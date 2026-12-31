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
	os.WriteFile(cpu, []byte("some avg10=27.50 avg60=10.00 avg300=1.00 total=123\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=0\n"), 0o600)
	os.WriteFile(ioFile, []byte("some avg10=12.25 avg60=5.00 avg300=0.00 total=99\n"), 0o600)
	sample := readPSIFiles(cpu, ioFile)
	if !sample.Valid || sample.CPUAvg10 != 27.5 || sample.IOAvg10 != 12.25 {
		t.Fatalf("unexpected PSI sample: %+v", sample)
	}
	if _, ok := readPSIValue(filepath.Join(dir, "missing")); ok {
		t.Fatal("missing PSI file must be invalid")
	}
	if ioprioLabel(ioprioIdleValue) != "idle" {
		t.Fatalf("ioprio label: %s", ioprioLabel(ioprioIdleValue))
	}
	// Reading our own /proc usage must work on Linux (soft cap monitor input).
	if _, _, ok := readProcUsage(os.Getpid()); !ok {
		t.Fatal("readProcUsage(self) failed on linux")
	}
	// The internal launcher helper must accept only whitelisted tool basenames.
	// (RunLauncherHelper is exercised by the built binary in CI; here we check
	// the exported dispatch does not react to unrelated args.)
	if _, ok := RunLauncherHelper([]string{"javsp-go"}); ok {
		t.Fatal("unrelated argv must not enter launcher helper mode")
	}
}
