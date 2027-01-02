//go:build linux

package mediatime

import (
	"fmt"
	"golang.org/x/sys/unix"
	"math"
	"os"
)

func openTrusted(p string) (*os.File, error) {
	fd, e := unix.Openat2(unix.AT_FDCWD, p, &unix.OpenHow{Flags: unix.O_RDONLY | unix.O_NONBLOCK | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS})
	if e != nil {
		return nil, e
	}
	return os.NewFile(uintptr(fd), p), nil
}
func platform(f *os.File) (identity, error) {
	fd := int(f.Fd())
	var st unix.Stat_t
	var fs unix.Statfs_t
	var x unix.Statx_t
	if e := unix.Fstat(fd, &st); e != nil {
		return identity{}, e
	}
	if e := unix.Fstatfs(fd, &fs); e != nil {
		return identity{}, e
	}
	if e := unix.Statx(fd, "", unix.AT_EMPTY_PATH|unix.AT_STATX_SYNC_AS_STAT, unix.STATX_BTIME, &x); e != nil && e != unix.ENOSYS && e != unix.EOPNOTSUPP {
		return identity{}, e
	}
	b, _ := statxBtimeNS(x)
	id := identity{Ino: st.Ino, Birth: b, Dev: uint64(st.Dev), Links: uint64(st.Nlink)}
	if fs.Fsid != (unix.Fsid{}) {
		id.Volume = fmt.Sprintf("%x:%x", fs.Type, fs.Fsid.Val)
	}
	return id, nil
}
func birthTimeNS(p string) (int64, bool) {
	f, e := openTrusted(p)
	if e != nil {
		return 0, false
	}
	defer f.Close()
	id, e := platform(f)
	return id.Birth, e == nil && id.Birth > 0
}
func statxBtimeNS(st unix.Statx_t) (int64, bool) {
	s, n := st.Btime.Sec, int64(st.Btime.Nsec)
	if st.Mask&unix.STATX_BTIME == 0 || s <= 0 || n >= 1e9 || s > (math.MaxInt64-n)/1e9 {
		return 0, false
	}
	return s*1e9 + n, true
}
