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
	got, err := readCandidateXattrs(fd)
	return err == nil && maps.EqualFunc(got, want, bytes.Equal)
}

const candidateFlags = unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK

// Staging-inode syscall seams. Linux tests replace them to simulate fnOS
// trim_acl/mode projection (writing an ACL changes mode bits, chmod rewrites
// the vendor ACL) without touching the locked source inode.
var (
	readCandidateXattrs = readXattrs
	setCandidateAttr    = unix.Fsetxattr
	getCandidateAttr    = unix.Fgetxattr
	removeCandidateAttr = unix.Fremovexattr
	chmodCandidate      = unix.Fchmod
	chownCandidate      = unix.Fchown
)

const maxAttrFixRounds = 2

// candidateMismatch classifies how the staging inode differs from the source
// snapshot. Only safe category tokens leave this package.
type candidateMismatch struct {
	xattrSet   bool // key count or key set differs (never exposes names)
	xattrValue bool // same keys, at least one value differs
	owner      bool
	mode       bool
	nlink      bool
}

func (m candidateMismatch) any() bool {
	return m.xattrSet || m.xattrValue || m.owner || m.mode || m.nlink
}

func (m candidateMismatch) warnings() []string {
	var out []string
	if m.xattrSet || m.xattrValue {
		out = append(out, attrWarnXattr)
	}
	if m.owner {
		out = append(out, attrWarnOwner)
	}
	if m.mode {
		out = append(out, attrWarnMode)
	}
	return out
}

func addAttrWarning(work *WorkDir, category string) {
	if work == nil || category == "" {
		return
	}
	for _, existing := range work.attrWarnings {
		if existing == category {
			return
		}
	}
	work.attrWarnings = append(work.attrWarnings, category)
}

func inspectCandidate(fd int, src *LockedSource) (candidateMismatch, unix.Stat_t, map[string][]byte, error) {
	var m candidateMismatch
	got, err := readCandidateXattrs(fd)
	if err != nil {
		return m, unix.Stat_t{}, nil, err
	}
	if !maps.EqualFunc(got, src.xattrs, bytes.Equal) {
		sameKeys := len(got) == len(src.xattrs)
		if sameKeys {
			for k := range src.xattrs {
				if _, ok := got[k]; !ok {
					sameKeys = false
					break
				}
			}
		}
		if sameKeys {
			m.xattrValue = true
		} else {
			m.xattrSet = true
		}
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return m, st, got, failf(CodeConflict, "待替换文件状态回读失败")
	}
	m.owner = st.Uid != src.Stat.UID || st.Gid != src.Stat.GID
	m.mode = st.Mode&07777 != src.Stat.Mode&0777
	m.nlink = st.Nlink != 1
	return m, st, got, nil
}

// Used both after verification and for restore.part. It only mutates the
// private staging inode inside work.dirFD (candidate or restore copy); the
// locked source fd and its xattrs snapshot are read-only inputs. On failure the
// staging file is discarded by releaseWork; original.bak stays private (0600).
//
// Owner/mode/xattr/ACL preservation is best effort per the owner's directive:
// we still attempt an ordered, bounded convergence (restore ACL/trim_acl then
// chmod, rewriting ACLs again if chmod changed them) so most inodes match
// exactly, but a remaining mismatch is recorded as a safe warning and never
// blocks content-safe replacement. Structural checks (regular file, size>0,
// single link, no special bits) and source/snapshot policy errors remain
// fail-closed.
func prepareWithAttrs(work *WorkDir, src *LockedSource, name string, ts unix.Timespec) error {
	work.prepared = FileMeta{}
	work.preparedAttrs = nil
	work.attrWarnings = nil
	fd, err := unix.Openat(work.dirFD, name, candidateFlags, 0)
	if err != nil {
		return failf(CodeBackupFailed, "无法打开待替换文件")
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Size <= 0 || st.Nlink != 1 || st.Mode&07000 != 0 {
		return failf(CodeConflict, "待替换文件类型、链接或权限异常")
	}
	existing, err := readCandidateXattrs(fd)
	if err != nil {
		return err
	}
	// A default ACL on the media directory can propagate through both private
	// directories. Remove its inherited access ACL best-effort before chmod
	// could widen the inherited mask; a remaining mismatch is warned later.
	if _, ok := existing[accessACL]; ok {
		_ = removeCandidateAttr(fd, accessACL)
	}
	// A staging inode created by ffmpeg/mkvmerge or the restore copy can inherit
	// user, vendor, SMB or other allowed attributes from the work directory or
	// filesystem. Remove inherited attributes absent from the source snapshot;
	// same-name attributes are overwritten with the source value below. Only the
	// candidate fd is changed here, never the locked source. Protected names
	// stay rejected; removal failures become best-effort warnings.
	if _, err := clearInheritedAttrs(existing, src.xattrs, func(k string) error {
		return removeCandidateAttr(fd, k)
	}); err != nil {
		return err
	}
	// Write user metadata while the staging inode is still writable, including
	// for read-only sources. Never chmod after restoring the POSIX ACL mask
	// unless the bounded convergence below re-reads and repairs the ACL again.
	for k, v := range src.xattrs {
		if !strings.HasPrefix(k, "user.") || unsafeXattr(k) {
			continue
		}
		_ = setCandidateAttr(fd, k, v, 0)
	}
	_ = chownCandidate(fd, int(src.Stat.UID), int(src.Stat.GID))
	_ = chmodCandidate(fd, src.Stat.Mode&0777)

	applySystemAttrs := func() error {
		restoreSystemAttrs(src.xattrs, func(k string, v []byte) error {
			return setCandidateAttr(fd, k, v, 0)
		}, func() error {
			if _, err := getCandidateAttr(fd, trimACL, nil); err == unix.ENODATA || err == unix.EOPNOTSUPP {
				return nil
			} else if err != nil {
				return err
			}
			return removeCandidateAttr(fd, trimACL)
		})
		// chown/chmod and vendor ACL restoration can synthesize extra metadata on
		// some filesystems. Remove anything that reappeared before readback.
		current, err := readCandidateXattrs(fd)
		if err != nil {
			return err
		}
		_, err = clearInheritedAttrs(current, src.xattrs, func(k string) error {
			return removeCandidateAttr(fd, k)
		})
		return err
	}
	if err := applySystemAttrs(); err != nil {
		return err
	}
	// Ordered, bounded best-effort convergence: writing trim_acl/ACL can project
	// mode bits and chmod can rewrite the vendor ACL. Re-apply the source attrs
	// first, then chmod, and let the next round rewrite whatever chmod changed.
	// After maxAttrFixRounds repairs a remaining mismatch is only warned.
	for round := 0; ; round++ {
		m, _, _, err := inspectCandidate(fd, src)
		if err != nil {
			return err
		}
		if m.nlink {
			return failf(CodeConflict, "待替换文件链接数回读不一致（nlink）")
		}
		if !m.any() || round >= maxAttrFixRounds {
			break
		}
		if m.owner {
			_ = chownCandidate(fd, int(src.Stat.UID), int(src.Stat.GID))
		}
		if m.xattrSet || m.xattrValue {
			if err := applySystemAttrs(); err != nil {
				return err
			}
		}
		if m.mode {
			_ = chmodCandidate(fd, src.Stat.Mode&0777)
		}
	}
	if err := unix.UtimesNanoAt(fd, "", []unix.Timespec{ts, ts}, unix.AT_EMPTY_PATH); err != nil {
		return fsErrno(err)
	}
	if err := unix.Fsync(fd); err != nil {
		return fsErrno(err)
	}
	m, st, got, err := inspectCandidate(fd, src)
	if err != nil {
		return err
	}
	if m.nlink {
		return failf(CodeConflict, "待替换文件链接数回读不一致（nlink）")
	}
	for _, category := range m.warnings() {
		addAttrWarning(work, category)
	}
	work.prepared = fileMetaFromUnix(st)
	work.preparedAttrs = got
	return nil
}
