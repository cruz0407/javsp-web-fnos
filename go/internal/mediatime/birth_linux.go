//go:build linux

package mediatime

import "golang.org/x/sys/unix"

// birthTimeNS returns a file's creation (birth) time in Unix nanoseconds using
// statx STATX_BTIME. Filesystems or kernels that do not expose a birth time
// report ok=false so callers fall back to mtime.
func birthTimeNS(path string) (int64, bool) {
	var st unix.Statx_t
	if err := unix.Statx(unix.AT_FDCWD, path, unix.AT_STATX_SYNC_AS_STAT, unix.STATX_BTIME, &st); err != nil {
		return 0, false
	}
	return statxBtimeNS(st)
}

// statxBtimeNS parses the birth time out of a statx result. The mask must
// advertise STATX_BTIME and the timestamp must be non-zero; a zero seconds
// value is treated as "no birth time" rather than the Unix epoch.
func statxBtimeNS(st unix.Statx_t) (int64, bool) {
	if st.Mask&unix.STATX_BTIME == 0 || st.Btime.Sec <= 0 {
		return 0, false
	}
	return int64(st.Btime.Sec)*1e9 + int64(st.Btime.Nsec), true
}
