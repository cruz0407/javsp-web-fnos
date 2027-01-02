//go:build !linux

package videorepair

import "os"

// statFromInfo provides the portable subset (size/mtime/mode). Device+inode
// identity and POSIX ownership are Linux-only; the replacement pipeline is
// disabled on other platforms (files_stub.go).
func statFromInfo(info os.FileInfo) SourceStat {
	return SourceStat{Size: info.Size(), MTimeNS: info.ModTime().UnixNano(), Mode: uint32(info.Mode().Perm())}
}
