//go:build linux

package videorepair

import (
	"bytes"
	"maps"
	"strings"

	"golang.org/x/sys/unix"
)

func readXattrs(fd int) (map[string][]byte, error) {
	size, err := unix.Flistxattr(fd, nil)
	if err == unix.EOPNOTSUPP {
		return nil, nil
	}
	if err != nil || size < 0 || size > 64<<10 {
		return nil, failf(CodeConflict, "无法安全列出扩展属性/ACL")
	}
	if size == 0 {
		return nil, nil
	}
	list := make([]byte, size)
	if n, err := unix.Flistxattr(fd, list); err != nil || n != size {
		return nil, failf(CodeConflict, "扩展属性/ACL 列表读取失败或已变化")
	}
	return snapshotXattrs(list, func(name string, b []byte) (int, error) { return unix.Fgetxattr(fd, name, b) })
}

func matchXattrs(fd int, want map[string][]byte) bool {
	got, err := readXattrs(fd)
	return err == nil && maps.EqualFunc(got, want, bytes.Equal)
}

const candidateFlags = unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK

// removeCandidateAttr is unix.Fremovexattr. Linux tests replace it to simulate
// an inherited attribute that cannot be removed.
var removeCandidateAttr = unix.Fremovexattr

// Used both after verification and for restore.part. It only mutates the
// private staging inode inside work.dirFD (candidate or restore copy); the
// locked source fd and its xattrs snapshot are read-only inputs. On failure the
// staging file is discarded by releaseWork; original.bak stays private (0600).
func prepareWithAttrs(work *WorkDir, src *LockedSource, name string, ts unix.Timespec) error {
	work.prepared = FileMeta{}
	fd, err := unix.Openat(work.dirFD, name, candidateFlags, 0)
	if err != nil {
		return failf(CodeBackupFailed, "无法打开待替换文件")
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Size <= 0 || st.Nlink != 1 || st.Mode&07000 != 0 {
		return failf(CodeConflict, "待替换文件类型、链接或权限异常")
	}
	existing, err := readXattrs(fd)
	if err != nil {
		return err
	}
	// A default ACL on the media directory can propagate through both private
	// directories. Remove its access ACL before chmod can widen the inherited mask.
	if _, ok := existing[accessACL]; ok {
		if err := unix.Fremovexattr(fd, accessACL); err != nil {
			return failf(CodeConflict, "无法清除待替换文件继承的 ACL")
		}
	}
	// A staging inode created by ffmpeg/mkvmerge or the restore copy can inherit
	// user, vendor, SMB or other allowed attributes from the work directory or
	// filesystem. Remove inherited attributes absent from the source snapshot;
	// same-name attributes are overwritten with the source value below. Only the
	// candidate fd is changed here, never the locked source.
	if err := clearInheritedAttrs(existing, src.xattrs, func(k string) error {
		return removeCandidateAttr(fd, k)
	}); err != nil {
		return err
	}
	// Write user metadata while the staging inode is still writable, including
	// for read-only sources. Never chmod after restoring the POSIX ACL mask.
	for k, v := range src.xattrs {
		if !strings.HasPrefix(k, "user.") {
			continue
		}
		if err := unix.Fsetxattr(fd, k, v, 0); err != nil {
			return failf(CodeConflict, "无法保留文件扩展属性，请检查权限及文件系统支持")
		}
	}
	if err := unix.Fchown(fd, int(src.Stat.UID), int(src.Stat.GID)); err != nil {
		return failf(CodeConflict, "无法保持原文件属主（不申请额外权限）")
	}
	if err := unix.Fchmod(fd, src.Stat.Mode&0777); err != nil {
		return failf(CodeConflict, "无法保持原文件权限")
	}
	// chmod can synthesize or rewrite a vendor ACL, including when the
	// original had no explicit ACL. Only reconcile the private candidate.
	if err := restoreSystemAttrs(src.xattrs, func(k string, v []byte) error {
		return unix.Fsetxattr(fd, k, v, 0)
	}, func() error {
		if _, err := unix.Fgetxattr(fd, trimACL, nil); err == unix.ENODATA || err == unix.EOPNOTSUPP {
			return nil
		} else if err != nil {
			return err
		}
		return unix.Fremovexattr(fd, trimACL)
	}); err != nil {
		return err
	}
	// chown/chmod and vendor ACL restoration can synthesize extra metadata on
	// some filesystems. Remove anything that reappeared before the exact readback.
	current, err := readXattrs(fd)
	if err != nil {
		return err
	}
	if err := clearInheritedAttrs(current, src.xattrs, func(k string) error {
		return removeCandidateAttr(fd, k)
	}); err != nil {
		return err
	}
	if err := unix.UtimesNanoAt(fd, "", []unix.Timespec{ts, ts}, unix.AT_EMPTY_PATH); err != nil {
		return fsErrno(err)
	}
	if err := unix.Fsync(fd); err != nil {
		return fsErrno(err)
	}
	if !matchXattrs(fd, src.xattrs) || unix.Fstat(fd, &st) != nil || st.Uid != src.Stat.UID || st.Gid != src.Stat.GID || st.Mode&07777 != src.Stat.Mode&0777 || st.Nlink != 1 {
		return failf(CodeConflict, "待替换文件权限或扩展属性/ACL 回读不一致")
	}
	work.prepared = fileMetaFromUnix(st)
	return nil
}
