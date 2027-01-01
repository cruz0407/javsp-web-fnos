package videorepair

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParsePSIFileSomeAndFull(t *testing.T) {
	cpuText := "some avg10=27.50 avg60=10.00 avg300=1.00 total=123\nfull avg10=6.25 avg60=1.00 avg300=0.00 total=9\n"
	some, full, ok := parsePSIFile(cpuText)
	if !ok || some != 27.5 || full != 6.25 {
		t.Fatalf("some=%v full=%v ok=%v", some, full, ok)
	}
	// Older kernels expose only the some line; full stays 0 but the reading
	// is still valid.
	some, full, ok = parsePSIFile("some avg10=12.00 avg60=4.00 avg300=0.00 total=7\n")
	if !ok || some != 12 || full != 0 {
		t.Fatalf("some-only parse: some=%v full=%v ok=%v", some, full, ok)
	}
	if _, _, ok := parsePSIFile("garbage line without avg10\n"); ok {
		t.Fatal("text without some avg10 must be invalid")
	}
}

func TestReadPSIFilesRequiresBothFiles(t *testing.T) {
	dir := t.TempDir()
	cpu := filepath.Join(dir, "cpu.pressure")
	ioFile := filepath.Join(dir, "io.pressure")
	os.WriteFile(cpu, []byte("some avg10=27.50 avg60=10.00 avg300=1.00 total=123\nfull avg10=1.50 avg60=0.00 avg300=0.00 total=1\n"), 0o600)
	os.WriteFile(ioFile, []byte("some avg10=12.25 avg60=5.00 avg300=0.00 total=99\nfull avg10=8.00 avg60=2.00 avg300=0.00 total=20\n"), 0o600)
	metrics := readPSIFiles(cpu, ioFile)
	if !metrics.Valid || metrics.CPUSome != 27.5 || metrics.CPUFull != 1.5 || metrics.IOSome != 12.25 || metrics.IOFull != 8 {
		t.Fatalf("unexpected PSI metrics: %+v", metrics)
	}
	if readPSIFiles(cpu, filepath.Join(dir, "missing")).Valid {
		t.Fatal("missing io.pressure must invalidate the pair")
	}
}

func TestParseSysCPUStatAndOtherCPUUtil(t *testing.T) {
	// user nice system idle iowait irq softirq steal guest guest_nice
	text := "cpu  1000 100 500 8000 200 0 50 10 0 0\ncpu0 500 50 250 4000 100 0 25 5 0 0\n"
	stat, ok := parseSysCPUStat(text)
	if !ok {
		t.Fatal("aggregate cpu line must parse")
	}
	// total = 1000+100+500+8000+200+0+50+10 = 9860; idle+iowait = 8200
	if stat.Total != 9860 || stat.Busy != 1660 {
		t.Fatalf("unexpected sys cpu stat: %+v", stat)
	}
	// guest/guest_nice are already inside user/nice and must not be summed.
	withGuest := "cpu  1000 100 500 8000 200 0 50 10 900 800\n"
	statGuest, ok := parseSysCPUStat(withGuest)
	if !ok || statGuest.Total != 9860 {
		t.Fatalf("guest fields double counted: %+v", statGuest)
	}
	if _, ok := parseSysCPUStat("intr 1 2 3\n"); ok {
		t.Fatal("missing aggregate cpu line must fail")
	}

	// 4 visible CPUs over 1000 jiffies total: 900 busy, 600 of them the tool.
	prev := sysCPUStat{Total: 1000, Busy: 100}
	cur := sysCPUStat{Total: 2000, Busy: 1000}
	if got := otherCPUUtilPct(prev, cur, 600); got < 29.9 || got > 30.1 {
		t.Fatalf("other cpu util = %v want 30", got)
	}
	// Own tool saturating the box leaves zero CPU for other apps.
	if got := otherCPUUtilPct(prev, cur, 900); got != 0 {
		t.Fatalf("own saturation must yield 0 other util, got %v", got)
	}
	if got := otherCPUUtilPct(prev, prev, 10); got != -1 {
		t.Fatalf("non-advancing stat must be unavailable (-1), got %v", got)
	}
}
