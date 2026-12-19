package tasks

import "os"

// Filesystem primitives used by the scan/incremental code paths.
//
// Production always points these at the os package (a function value call costs
// ~1ns next to a syscall). Tests and benchmarks replace them with wrappers that
// count calls or inject NAS/FUSE-like latency (see fsdelay_test.go and the
// JAVSP_TEST_STAT_DELAY_MS diagnostic) so the same code paths can be profiled
// and compared without any behaviour toggle.
var (
	fsStat     = os.Stat
	fsReadDir  = os.ReadDir
	fsReadFile = os.ReadFile
	fsOpen     = os.Open
)

func statPath(p string) (os.FileInfo, error)      { return fsStat(p) }
func readDirPath(p string) ([]os.DirEntry, error) { return fsReadDir(p) }
func readFileBytes(p string) ([]byte, error)      { return fsReadFile(p) }
func openPath(p string) (*os.File, error)         { return fsOpen(p) }

// fileStatFromInfo builds the cached FileStat view of an os.FileInfo.
func fileStatFromInfo(info os.FileInfo) *FileStat {
	return &FileStat{Size: info.Size(), MtimeNS: info.ModTime().UnixNano(), CtimeNS: fileCtimeNs(info)}
}
