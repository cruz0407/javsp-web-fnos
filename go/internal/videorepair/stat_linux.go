//go:build linux

package videorepair

import (
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

func statFromInfo(info os.FileInfo) SourceStat {
	out := SourceStat{Size: info.Size(), MTimeNS: info.ModTime().UnixNano(), Mode: uint32(info.Mode().Perm())}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st != nil {
		out.Dev = uint64(st.Dev)
		out.Ino = st.Ino
		out.CTimeNS = st.Ctim.Nano()
		out.UID = st.Uid
		out.GID = st.Gid
		out.Nlink = uint32(st.Nlink)
		out.Mode = uint32(st.Mode)
	}
	return out
}

// sourceBTimeNS reads the locked source's creation (birth) time through statx
// STATX_BTIME. It is captured before replacement so a later repair can keep
// the film's original library position despite the new inode's btime/mtime.
// Filesystems without a birth time return 0 and commit records simply omit
// btime_ns (readers then use the pre-repair mtime).
func sourceBTimeNS(src *LockedSource) int64 {
	if src == nil || src.Path == "" {
		return 0
	}
	if ns, ok := statxBtimePath(src.Path); ok {
		return ns
	}
	return 0
}

func statxBtimePath(path string) (int64, bool) {
	var st unix.Statx_t
	if err := unix.Statx(unix.AT_FDCWD, path, unix.AT_STATX_SYNC_AS_STAT, unix.STATX_BTIME, &st); err != nil {
		return 0, false
	}
	if st.Mask&unix.STATX_BTIME == 0 || st.Btime.Sec <= 0 {
		return 0, false
	}
	return int64(st.Btime.Sec)*1e9 + int64(st.Btime.Nsec), true
}
