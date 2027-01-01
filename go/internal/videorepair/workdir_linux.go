//go:build linux

package videorepair

import (
	"os"

	"golang.org/x/sys/unix"
)

// Inspect only the opened directory. Never follow links, cross mounts, chown,
// walk old jobs, or chmod a pathname. A shared flock lives with each work fd;
// changing privacy requires exclusive access, including for a legacy base.
func openPrivateDir(parent int, name string, fresh bool) (int, error) {
	fd, err := unix.Openat2(parent, name, &unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC | unix.O_NOFOLLOW,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_XDEV | unix.RESOLVE_NO_SYMLINKS,
	})
	if err != nil {
		if err == unix.ENOENT {
			return -1, failf(CodeNotFound, "受保护工作目录不存在")
		}
		return -1, failf(CodeConflict, "无法安全打开工作目录，请检查属主和目录权限")
	}
	if err := ensurePrivateDir(parent, name, fd, fresh); err != nil {
		_ = unix.Close(fd)
		return -1, err
	}
	return fd, nil
}

func ensurePrivateDir(parent int, name string, fd int, fresh bool) error {
	var st unix.Stat_t
	check := func() error {
		var entry unix.Stat_t
		if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFDIR || unix.Fstatat(parent, name, &entry, unix.AT_SYMLINK_NOFOLLOW) != nil || entry.Dev != st.Dev || entry.Ino != st.Ino {
			return failf(CodeConflict, "受保护工作目录身份已变化")
		}
		if st.Uid != uint32(os.Geteuid()) {
			return failf(CodeConflict, "工作目录属主与运行身份不一致，请管理员核对，未更改属主")
		}
		return nil
	}
	if err := check(); err != nil {
		return err
	}
	attrs, err := workACLs(fd)
	if err != nil {
		return err
	}
	if fresh || st.Mode&07777 != 0700 || len(attrs) != 0 {
		if unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB) != nil {
			return failf(CodeConflict, "工作目录正被占用，无法安全收紧权限")
		}
		if err := check(); err != nil {
			return err
		}
		// On fnOS chmod also projects the private mode into inherited native ACLs.
		// Do not blindly delete a vendor ACL: absence can re-enable inheritance.
		if unix.Fchmod(fd, 0700) != nil {
			return failf(CodeConflict, "无法将工作目录调整为私有权限")
		}
		for _, k := range attrs {
			if err := unix.Fremovexattr(fd, k); err != nil && err != unix.ENODATA {
				return failf(CodeConflict, "无法清除工作目录继承的 ACL")
			}
		}
		if unix.Fsync(fd) != nil {
			return failf(CodeBackupFailed, "工作目录权限同步失败")
		}
	}
	if unix.Flock(fd, unix.LOCK_SH|unix.LOCK_NB) != nil {
		return failf(CodeConflict, "无法锁定受保护工作目录")
	}
	if err := check(); err != nil {
		return err
	}
	attrs, err = workACLs(fd)
	if err != nil || len(attrs) != 0 || st.Mode&07777 != 0700 {
		return failf(CodeConflict, "工作目录私有权限或 ACL 回读不一致")
	}
	return nil
}

func workACLs(fd int) ([]string, error) {
	var names []string
	for _, k := range []string{accessACL, defaultACL} {
		if _, err := unix.Fgetxattr(fd, k, nil); err == nil {
			names = append(names, k)
		} else if err != unix.ENODATA && err != unix.EOPNOTSUPP {
			return nil, failf(CodeConflict, "无法检查工作目录继承的 ACL")
		}
	}
	return names, nil
}

// Some NAS ACL implementations project group bits despite the creation mode.
// Verify before writing a single byte, even for a temporary restore copy.
func privateCopyFD(fd int) error {
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Uid != uint32(os.Geteuid()) || st.Nlink != 1 {
		return failf(CodeConflict, "私有副本身份异常")
	}
	if st.Mode&07777 != 0600 && (unix.Fchmod(fd, 0600) != nil || unix.Fstat(fd, &st) != nil || st.Mode&07777 != 0600) {
		return failf(CodeConflict, "无法保证副本私有权限")
	}
	return nil
}
