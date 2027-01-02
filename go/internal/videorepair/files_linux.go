//go:build linux

package videorepair

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"javsp-go/internal/filepages"

	"golang.org/x/sys/unix"
)

func newPlatformFS(root string) (*FileSystem, error) {
	fs := &FileSystem{rootPath: root, kind: "linux-fd", available: false, code: CodeRootUnavailable}
	rootFD, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		fs.reason = "修复根目录不存在或不可打开"
		return fs, nil
	}
	var st unix.Statfs_t
	if err := unix.Fstatfs(rootFD, &st); err != nil {
		_ = unix.Close(rootFD)
		fs.reason = "无法读取修复根文件系统信息"
		return fs, nil
	}
	if !filesystemTypeAllowed(int64(st.Type)) {
		_ = unix.Close(rootFD)
		fs.reason = "未经认证的文件系统（网络/叠加文件系统），禁止替换"
		return fs, nil
	}
	var rootStat unix.Stat_t
	if err := unix.Fstat(rootFD, &rootStat); err != nil || rootStat.Mode&unix.S_IFMT != unix.S_IFDIR {
		_ = unix.Close(rootFD)
		fs.reason = "修复根不是目录"
		return fs, nil
	}
	if werr := unix.Faccessat(rootFD, ".", unix.W_OK, unix.AT_EACCESS); werr != nil {
		_ = unix.Close(rootFD)
		fs.reason = "修复根目录不可写（只读挂载或无写权限），请检查媒体卷挂载"
		return fs, nil
	}
	fs.available = true
	fs.ops = linuxOps(root, rootFD)
	return fs, nil
}

func linuxRootFD(fs *FileSystem) int {
	// Root fd is captured by closures; no need to store globally.
	return -1
}

// Unsupported clone operations fall back to a verified copy. Real storage
// failures (notably EIO/ENOSPC) must not disappear behind a retry.
func cloneUnavailable(err error) bool {
	switch err {
	case unix.EOPNOTSUPP, unix.ENOTTY, unix.ENOSYS, unix.EXDEV, unix.EINVAL, unix.EPERM, unix.EACCES:
		return true
	}
	return false
}

func linuxOps(root string, rootFD int) fsOps {
	return linuxOpsWithAdvice(root, rootFD, filepages.ReleaseFD)
}

func linuxOpsWithAdvice(root string, rootFD int, advise func(int) error) fsOps {
	releasePages := func(fd int) {
		if err := advise(fd); err != nil {
			log.Print("videorepair: file page release hint failed")
		}
	}
	// Never follow a pathname outside the anchored work directory or pass a
	// linked, non-regular or cross-mount file to the advisory syscall. When
	// syncFirst is set the file is fsynced first so dirty pages become clean
	// and can actually be dropped. Every failure is advisory: only a fixed,
	// path-free log line is emitted and the caller's result is unchanged.
	reclaimWorkPages := func(work *WorkDir, name string, syncFirst bool) {
		fd, err := unix.Openat2(work.dirFD, name, &unix.OpenHow{
			Flags: candidateFlags, Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV,
		})
		if err != nil {
			if !errors.Is(err, unix.ENOENT) {
				log.Print("videorepair: work file page release skipped")
			}
			return
		}
		defer unix.Close(fd)
		var st unix.Stat_t
		if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 {
			log.Print("videorepair: work file page release skipped")
			return
		}
		if syncFirst {
			if err := unix.Fsync(fd); err != nil {
				log.Print("videorepair: work file page release skipped")
				return
			}
		}
		releasePages(fd)
	}
	releaseWorkPages := func(work *WorkDir, name string) {
		reclaimWorkPages(work, name, false)
	}
	// Advise the anchored source fd only after the caller's final read. The
	// flock, identity snapshot and open parent fd are left untouched so the
	// remaining metadata checks still run against the same locked inode.
	releaseSourcePages := func(src *LockedSource) {
		if src == nil || !src.lockHeld || src.fd < 0 || src.File == nil {
			return
		}
		releasePages(src.fd)
	}
	rootID := func() (string, error) {
		var st unix.Stat_t
		if err := unix.Fstat(rootFD, &st); err != nil {
			return "", err
		}
		return fmt.Sprintf("dev:%d:ino:%d", st.Dev, st.Ino), nil
	}
	freeSpace := func() (int64, int64, error) {
		var st unix.Statfs_t
		if err := unix.Fstatfs(rootFD, &st); err != nil {
			return 0, 0, err
		}
		avail := int64(st.Bavail) * int64(st.Frsize)
		return avail, int64(st.Ffree), nil
	}
	resolve := func(rel string, expect *SourceStat) (*LockedSource, error) {
		clean, err := validateRelativeMediaPath(rel)
		if err != nil {
			return nil, err
		}
		openFlags := uint64(unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK)
		resolveFlags := uint64(unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS | unix.RESOLVE_NO_XDEV)
		fd, oerr := unix.Openat2(rootFD, clean, &unix.OpenHow{Flags: openFlags, Resolve: resolveFlags})
		if oerr != nil {
			switch oerr {
			case unix.EXDEV:
				return nil, failf(CodeConflict, "路径逃逸或跨挂载，已拒绝")
			case unix.ELOOP:
				return nil, failf(CodeConflict, "路径包含符号链接，已拒绝")
			case unix.ENOENT:
				return nil, failf(CodeSourceChanged, "源文件不存在")
			case unix.EACCES, unix.EPERM:
				return nil, failf(CodeConflict, "无权限访问源文件")
			}
			return nil, failf(CodeSourceChanged, "无法安全打开源文件")
		}
		closeFD := true
		defer func() {
			if closeFD {
				_ = unix.Close(fd)
			}
		}()
		var st unix.Stat_t
		if err := unix.Fstat(fd, &st); err != nil {
			return nil, failf(CodeCorrupt, "无法读取源文件状态")
		}
		if st.Mode&unix.S_IFMT != unix.S_IFREG {
			return nil, failf(CodeUnsupportedTracks, "源不是普通文件")
		}
		if st.Nlink != 1 {
			return nil, failf(CodeConflict, "源文件存在硬链接，已拒绝")
		}
		if st.Mode&(unix.S_ISUID|unix.S_ISGID|unix.S_ISVTX) != 0 {
			return nil, failf(CodeConflict, "源文件包含特殊权限位，已拒绝")
		}
		if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
			if errors.Is(err, unix.EWOULDBLOCK) {
				return nil, failf(CodeConflict, "源文件被占用（flock），已停止")
			}
			return nil, failf(CodeConflict, "无法锁定源文件")
		}
		attrs, err := readXattrs(fd)
		if err != nil {
			return nil, err
		}
		dir := filepath.Dir(clean)
		base := filepath.Base(clean)
		parentRel := dir
		if parentRel == "." {
			parentRel = ""
		}
		var parentFD int
		if parentRel == "" {
			parentFD, err = unix.Openat(rootFD, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		} else {
			parentFD, err = unix.Openat2(rootFD, parentRel, &unix.OpenHow{
				Flags:   uint64(unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC),
				Resolve: resolveFlags,
			})
		}
		if err != nil {
			_ = unix.Flock(fd, unix.LOCK_UN)
			return nil, failf(CodeConflict, "无法打开源文件父目录")
		}
		closeParent := true
		defer func() {
			if closeParent {
				_ = unix.Close(parentFD)
			}
		}()
		var pst unix.Stat_t
		if err := unix.Fstat(parentFD, &pst); err != nil || pst.Mode&unix.S_IFMT != unix.S_IFDIR {
			return nil, failf(CodeCorrupt, "父目录状态异常")
		}
		if pst.Mode&0o002 != 0 {
			return nil, failf(CodeConflict, "父目录全局可写，非受控目录")
		}
		var at unix.Stat_t
		if err := unix.Fstatat(parentFD, base, &at, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return nil, failf(CodeSourceChanged, "源文件已变化")
		}
		if sourceStatFromUnix(at) != sourceStatFromUnix(st) {
			return nil, failf(CodeSourceChanged, "源文件身份已变化")
		}
		if pst.Dev != st.Dev {
			return nil, failf(CodeConflict, "源文件与父目录不在同一文件系统")
		}
		stat := sourceStatFromUnix(st)
		if expect != nil {
			if (expect.Dev != 0 || expect.Ino != 0) && (expect.Dev != stat.Dev || expect.Ino != stat.Ino) {
				return nil, failf(CodeSourceChanged, "源文件 inode 已变化")
			}
			if expect.Size != 0 && expect.Size != stat.Size {
				return nil, failf(CodeSourceChanged, "源文件大小已变化")
			}
			if expect.MTimeNS != 0 && expect.MTimeNS != stat.MTimeNS {
				return nil, failf(CodeSourceChanged, "源文件修改时间已变化")
			}
		}
		src := &LockedSource{
			File: os.NewFile(uintptr(fd), base), Path: filepath.Join(root, clean),
			DirPath: filepath.Join(root, dir), BaseName: base, Relative: clean,
			Stat: stat, RootID: func() string { id, _ := rootID(); return id }(),
			fd: fd, parentFD: parentFD, lockHeld: true, xattrs: attrs,
		}
		closeFD = false
		closeParent = false
		return src, nil
	}
	release := func(src *LockedSource) {
		if src == nil {
			return
		}
		if src.lockHeld && src.fd >= 0 {
			releasePages(src.fd)
			_ = unix.Flock(src.fd, unix.LOCK_UN)
			src.lockHeld = false
		}
		if src.File != nil {
			_ = src.File.Close()
			src.File = nil
		}
		if src.parentFD >= 0 {
			_ = unix.Close(src.parentFD)
			src.parentFD = -1
		}
	}
	openWorkBase := func(src *LockedSource, create bool) (int, error) {
		fresh := false
		if create {
			err := unix.Mkdirat(src.parentFD, repairDirName, 0o700)
			fresh = err == nil
			if err != nil && !errors.Is(err, unix.EEXIST) {
				return -1, failf(CodeBackupFailed, "无法创建受保护工作目录")
			}
		}
		return openPrivateDir(src.parentFD, repairDirName, fresh)
	}
	createWorkDir := func(src *LockedSource, jobID string) (*WorkDir, error) {
		baseFD, err := openWorkBase(src, true)
		if err != nil {
			return nil, err
		}
		if err := unix.Mkdirat(baseFD, jobID, 0o700); err != nil {
			_ = unix.Close(baseFD)
			if errors.Is(err, unix.EEXIST) {
				return nil, failf(CodeConflict, "任务工作目录已存在（拒绝复用）")
			}
			return nil, failf(CodeBackupFailed, "无法创建任务工作目录")
		}
		dirFD, err := openPrivateDir(baseFD, jobID, true)
		if err != nil {
			_ = unix.Close(baseFD)
			return nil, err
		}
		return &WorkDir{
			Path: filepath.Join(src.DirPath, repairDirName, jobID), JobID: jobID, Source: src,
			dirFD: dirFD, baseFD: baseFD, parentFD: src.parentFD,
		}, nil
	}
	openWorkDir := func(src *LockedSource, jobID string) (*WorkDir, error) {
		baseFD, err := openWorkBase(src, false)
		if err != nil {
			return nil, err
		}
		dirFD, err := openPrivateDir(baseFD, jobID, false)
		if err != nil {
			_ = unix.Close(baseFD)
			return nil, err
		}
		return &WorkDir{
			Path: filepath.Join(src.DirPath, repairDirName, jobID), JobID: jobID, Source: src,
			dirFD: dirFD, baseFD: baseFD, parentFD: src.parentFD,
		}, nil
	}
	copyFromSource := func(src *LockedSource, work *WorkDir, name string, bucket *RateBucket, onBytes func(int64)) (string, int64, error) {
		dst, err := unix.Openat(work.dirFD, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0o600)
		if err != nil {
			return "", 0, failf(CodeBackupFailed, "无法创建受保护文件")
		}
		var writeErr error
		cleanup := true
		defer func() {
			if cleanup {
				releasePages(dst)
				_ = unix.Close(dst)
				_ = unix.Unlinkat(work.dirFD, name, 0)
			}
		}()
		if err := privateCopyFD(dst); err != nil {
			return "", 0, err
		}
		// FICLONE shares data extents, never the inode, mode or source ACL.
		// Still hash the locked source once and independently reread the backup.
		work.reflink = false
		if name == "original.partial" {
			if err := unix.IoctlFileClone(dst, src.fd); err == nil {
				work.reflink = true
			} else if !cloneUnavailable(err) {
				return "", 0, fsErrno(err)
			} else if err := unix.Ftruncate(dst, 0); err != nil {
				return "", 0, fsErrno(err)
			}
		}
		reader := io.NewSectionReader(src.File, 0, src.Stat.Size)
		sha, size, cerr := copyReaderToFile(context.Background(), reader, func(chunk []byte) error {
			if work.reflink {
				return nil
			}
			off := 0
			for off < len(chunk) {
				n, werr := unix.Write(dst, chunk[off:])
				if werr != nil {
					writeErr = werr
					return werr
				}
				if n <= 0 {
					writeErr = unix.EIO
					return writeErr
				}
				off += n
			}
			return nil
		}, bucket, onBytes)
		if cerr != nil {
			if writeErr != nil {
				return "", 0, fsErrno(writeErr)
			}
			return "", 0, cerr
		}
		var copied, original unix.Stat_t
		if unix.Fstat(src.fd, &original) != nil || sourceStatFromUnix(original) != src.Stat {
			return "", 0, failf(CodeSourceChanged, "备份期间原片已变化")
		}
		// The locked source hash read is the last content read of the source
		// before replacement; drop its clean pages while keeping the flock.
		releaseSourcePages(src)
		if size != src.Stat.Size || unix.Fstat(dst, &copied) != nil || !privateBackup(fileMetaFromUnix(copied), src.Stat) {
			return "", 0, failf(CodeBackupFailed, "备份副本长度、权限或身份异常")
		}
		if err := unix.Fsync(dst); err != nil {
			return "", 0, fsErrno(err)
		}
		// Linux consumes the fd even on close error. Never advise or close
		// that number again: another goroutine may already have reused it.
		cleanup = false
		if err := unix.Close(dst); err != nil {
			_ = unix.Unlinkat(work.dirFD, name, 0)
			return "", 0, fsErrno(err)
		}
		return sha, size, nil
	}
	hashWorkFile := func(ctx context.Context, work *WorkDir, name string, bucket *RateBucket, onBytes func(int64)) (string, int64, error) {
		if ctx == nil {
			ctx = context.Background()
		}
		fd, err := unix.Openat(work.dirFD, name, candidateFlags, 0)
		if err != nil {
			return "", 0, failf(CodeBackupFailed, "无法打开受保护文件")
		}
		defer unix.Close(fd)
		var st unix.Stat_t
		if err := unix.Fstat(fd, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 {
			return "", 0, failf(CodeCorrupt, "受保护文件不是单链接普通文件")
		}
		reader := &fdPreadReader{fd: fd, size: st.Size}
		sha, size, cerr := copyReaderToFile(ctx, reader, func([]byte) error { return nil }, bucket, onBytes)
		if cerr != nil {
			return "", 0, cerr
		}
		if size != st.Size {
			return "", 0, failf(CodeBackupFailed, "摘要读取不完整")
		}
		// Digest/verification finished: fsync so the pages are clean, then drop
		// them (candidate before the backup copy, backup after its reread).
		reclaimWorkPages(work, name, true)
		return sha, size, nil
	}
	statWorkFile := func(work *WorkDir, name string) (FileMeta, error) {
		var st unix.Stat_t
		if err := unix.Fstatat(work.dirFD, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return FileMeta{}, failf(CodeNotFound, "受保护文件不存在")
		}
		if st.Mode&unix.S_IFMT != unix.S_IFREG {
			return FileMeta{}, failf(CodeCorrupt, "受保护文件不是普通文件")
		}
		return fileMetaFromUnix(st), nil
	}
	fsyncWorkDir := func(work *WorkDir) error {
		if err := unix.Fsync(work.dirFD); err != nil {
			return fsErrno(err)
		}
		if err := unix.Fsync(work.baseFD); err != nil {
			return fsErrno(err)
		}
		return nil
	}
	renameWork := func(work *WorkDir, from, to string, noReplace bool) error {
		flags := uint(0)
		if noReplace {
			flags = unix.RENAME_NOREPLACE
		}
		if err := unix.Renameat2(work.dirFD, from, work.dirFD, to, flags); err != nil {
			return fsErrno(err)
		}
		return unix.Fsync(work.dirFD)
	}
	prepareCandidate := func(work *WorkDir, src *LockedSource, candName string) error {
		if err := prepareWithAttrs(work, src, candName, unix.NsecToTimespec(time.Now().UnixNano())); err != nil {
			return err
		}
		// prepareWithAttrs fsynced the candidate; drop its pages right before
		// the atomic replacement while keeping the file untouched on disk.
		releaseWorkPages(work, candName)
		return nil
	}
	verifyParent := func(src *LockedSource) error {
		var at unix.Stat_t
		if err := unix.Fstatat(src.parentFD, src.BaseName, &at, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return failf(CodeSourceChanged, "目标文件已变化")
		}
		if sourceStatFromUnix(at) != src.Stat {
			return failf(CodeSourceChanged, "目标文件身份或元数据已变化")
		}
		var pst unix.Stat_t
		if err := unix.Fstat(src.parentFD, &pst); err != nil || uint64(pst.Dev) != uint64(src.Stat.Dev) || pst.Ino == 0 {
			return failf(CodeConflict, "目标父目录已变化")
		}
		return nil
	}
	verifyInstalledParent := func(src *LockedSource) error {
		var at unix.Stat_t
		if err := unix.Fstatat(src.parentFD, src.BaseName, &at, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return failf(CodeSourceChanged, "目标文件已变化")
		}
		// Bind the directory entry to the locked installed inode on every
		// stable field; only a read-induced ctime/atime refresh is tolerated.
		if !sameInstalledFileMeta(fileMetaFromUnix(at), metaFromSourceStat(src.Stat, "")) {
			return failf(CodeSourceChanged, "目标文件身份或元数据已变化")
		}
		// ctime alone cannot prove an attribute change survived; re-read the
		// extended attributes/ACL from the locked fd against the snapshot.
		if !matchXattrs(src.fd, src.xattrs) {
			return failf(CodeSourceChanged, "目标文件扩展属性/ACL 已变化")
		}
		var pst unix.Stat_t
		if err := unix.Fstat(src.parentFD, &pst); err != nil || uint64(pst.Dev) != uint64(src.Stat.Dev) || pst.Ino == 0 {
			return failf(CodeConflict, "目标父目录已变化")
		}
		return nil
	}
	atomicReplace := func(work *WorkDir, src *LockedSource, candName string) error {
		fd, err := unix.Openat(work.dirFD, candName, candidateFlags, 0)
		if err != nil {
			return failf(CodeConflict, "无法复核待替换文件")
		}
		defer unix.Close(fd)
		got, xerr := readCandidateXattrs(fd)
		var cst unix.Stat_t
		if unix.Fstat(fd, &cst) != nil || fileMetaFromUnix(cst) != work.prepared || xerr != nil || !maps.EqualFunc(got, work.preparedAttrs, bytes.Equal) {
			return failf(CodeConflict, "待替换文件身份或扩展属性/ACL 已变化")
		}
		if !matchXattrs(src.fd, src.xattrs) {
			return failf(CodeSourceChanged, "源文件扩展属性/ACL 已变化")
		}
		if err := verifyParent(src); err != nil {
			return err
		}
		if err := unix.Fstatat(work.dirFD, candName, &cst, unix.AT_SYMLINK_NOFOLLOW); err != nil || cst.Mode&unix.S_IFMT != unix.S_IFREG {
			return failf(CodeBackupFailed, "候选产物状态异常")
		}
		if fileMetaFromUnix(cst) != work.prepared {
			return failf(CodeConflict, "待替换文件已变化")
		}
		if cst.Dev != uint64(src.Stat.Dev) {
			return failf(CodeConflict, "候选产物不在同一文件系统（EXDEV）")
		}
		if err := unix.Renameat(work.dirFD, candName, src.parentFD, src.BaseName); err != nil {
			return fsErrno(err)
		}
		if err := unix.Fsync(src.parentFD); err != nil {
			return fsErrno(err)
		}
		_ = unix.Fsync(work.dirFD)
		return nil
	}
	openTarget := func(src *LockedSource) (*os.File, FileMeta, error) {
		fd, err := unix.Openat(src.parentFD, src.BaseName, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return nil, FileMeta{}, failf(CodeSourceChanged, "无法重新打开目标文件")
		}
		var st unix.Stat_t
		if err := unix.Fstat(fd, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFREG {
			_ = unix.Close(fd)
			return nil, FileMeta{}, failf(CodeSourceChanged, "目标不是普通文件")
		}
		return os.NewFile(uintptr(fd), src.BaseName), fileMetaFromUnix(st), nil
	}
	statTarget := func(src *LockedSource) (FileMeta, error) {
		var st unix.Stat_t
		if err := unix.Fstatat(src.parentFD, src.BaseName, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return FileMeta{}, failf(CodeSourceChanged, "目标文件不存在")
		}
		if st.Mode&unix.S_IFMT != unix.S_IFREG {
			return FileMeta{}, failf(CodeChangedCode(), "目标不是普通文件")
		}
		return fileMetaFromUnix(st), nil
	}
	copyBackupRestore := func(work *WorkDir, backupSHA string, bucket *RateBucket) error {
		srcFD, err := unix.Openat(work.dirFD, "original.bak", unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return failf(CodeBackupFailed, "无法打开原片备份")
		}
		var st unix.Stat_t
		if err := unix.Fstat(srcFD, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFREG {
			_ = unix.Close(srcFD)
			return failf(CodeBackupFailed, "原片备份不是普通文件")
		}
		dstFD, err := unix.Openat(work.dirFD, "restore.part", unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0o600)
		if err != nil {
			_ = unix.Close(srcFD)
			return failf(CodeBackupFailed, "无法创建恢复临时文件")
		}
		if err := privateCopyFD(dstFD); err != nil {
			_ = unix.Close(srcFD)
			_ = unix.Close(dstFD)
			_ = unix.Unlinkat(work.dirFD, "restore.part", 0)
			return err
		}
		reader := &fdPreadReader{fd: srcFD, size: st.Size}
		sha, size, cerr := copyReaderToFile(context.Background(), reader, func(chunk []byte) error {
			for off := 0; off < len(chunk); {
				n, werr := unix.Write(dstFD, chunk[off:])
				if werr != nil {
					return werr
				}
				if n <= 0 {
					return unix.EIO
				}
				off += n
			}
			return nil
		}, bucket, nil)
		if cerr != nil {
			_ = unix.Close(dstFD)
			_ = unix.Close(srcFD)
			_ = unix.Unlinkat(work.dirFD, "restore.part", 0)
			return fsErrno(cerr)
		}
		if cerr == nil && size != st.Size {
			cerr = failf(CodeBackupFailed, "恢复复制长度不完整")
		}
		if cerr == nil {
			// The backup read finished; drop its pages before closing the fd.
			releasePages(srcFD)
		}
		_ = unix.Close(srcFD)
		if cerr != nil {
			_ = unix.Close(dstFD)
			_ = unix.Unlinkat(work.dirFD, "restore.part", 0)
			return cerr
		}
		if backupSHA != "" && sha != backupSHA {
			_ = unix.Close(dstFD)
			_ = unix.Unlinkat(work.dirFD, "restore.part", 0)
			return failf(CodeBackupFailed, "恢复副本摘要与备份不一致")
		}
		if err := unix.Fsync(dstFD); err != nil {
			_ = unix.Close(dstFD)
			return fsErrno(err)
		}
		return unix.Close(dstFD)
	}
	applySourceAttrs := func(work *WorkDir, src *LockedSource, name string) error {
		return prepareWithAttrs(work, src, name, unix.NsecToTimespec(src.Stat.MTimeNS))
	}
	deleteBackup := func(work *WorkDir, backupMeta, targetMeta FileMeta) error {
		releaseWorkPages(work, "original.bak")
		var st unix.Stat_t
		if err := unix.Fstatat(work.dirFD, "original.bak", &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return failf(CodeBackupFailed, "备份文件不存在")
		}
		meta := fileMetaFromUnix(st)
		if meta.Dev != backupMeta.Dev || meta.Ino != backupMeta.Ino || meta.Size != backupMeta.Size ||
			meta.MTimeNS != backupMeta.MTimeNS || meta.CTimeNS != backupMeta.CTimeNS || meta.Nlink != 1 {
			return failf(CodeConflict, "备份文件身份与验收记录不一致")
		}
		if backupMeta.Dev == targetMeta.Dev && backupMeta.Ino == targetMeta.Ino {
			return failf(CodeConflict, "备份与目标指向同一 inode")
		}
		if err := unix.Unlinkat(work.dirFD, "original.bak", 0); err != nil {
			return fsErrno(err)
		}
		if err := unix.Fsync(work.dirFD); err != nil {
			return fsErrno(err)
		}
		var after unix.Stat_t
		if err := unix.Fstatat(work.dirFD, "original.bak", &after, unix.AT_SYMLINK_NOFOLLOW); err == nil {
			return failf(CodeBackupFailed, "备份删除后仍存在")
		}
		return nil
	}
	removeWorkFile := func(work *WorkDir, name string) error {
		releaseWorkPages(work, name)
		if err := unix.Unlinkat(work.dirFD, name, 0); err != nil && !errors.Is(err, unix.ENOENT) {
			return fsErrno(err)
		}
		return nil
	}
	removeWorkDir := func(work *WorkDir) error {
		for _, name := range []string{"raw.h264", "rebuilt.mkv", "candidate.part", "original.partial", "restore.part"} {
			_ = unix.Unlinkat(work.dirFD, name, 0)
		}
		_ = unix.Fsync(work.dirFD)
		if err := unix.Unlinkat(work.baseFD, work.JobID, unix.AT_REMOVEDIR); err != nil {
			if errors.Is(err, unix.ENOTEMPTY) || errors.Is(err, unix.EEXIST) {
				return failf(CodeConflict, "工作目录仍含备份或未决文件，未删除")
			}
			if errors.Is(err, unix.ENOENT) {
				return nil
			}
			return fsErrno(err)
		}
		return unix.Fsync(work.baseFD)
	}
	syncDirs := func(src *LockedSource, work *WorkDir) error {
		_ = unix.Fsync(work.dirFD)
		_ = unix.Fsync(work.baseFD)
		_ = unix.Fsync(src.parentFD)
		return nil
	}
	closeWorkDir := func(work *WorkDir) {
		if work.dirFD >= 0 {
			// Retained backup: drop clean pages only; never unlink here.
			releaseWorkPages(work, "original.bak")
			_ = unix.Close(work.dirFD)
			work.dirFD = -1
		}
		if work.baseFD >= 0 {
			_ = unix.Close(work.baseFD)
			work.baseFD = -1
		}
	}
	return fsOps{
		rootID: rootID, freeSpace: freeSpace, resolve: resolve, release: release,
		createWorkDir: createWorkDir, openWorkDir: openWorkDir,
		copyFromSource: copyFromSource, hashWorkFile: hashWorkFile, statWorkFile: statWorkFile,
		fsyncWorkDir: fsyncWorkDir, renameWork: renameWork, prepareCandidate: prepareCandidate,
		atomicReplace: atomicReplace, openTarget: openTarget, statTarget: statTarget,
		copyBackupRestore: copyBackupRestore, applySourceAttrs: applySourceAttrs,
		deleteBackup: deleteBackup, releaseWorkPages: releaseWorkPages, removeWorkFile: removeWorkFile, removeWorkDir: removeWorkDir,
		syncDirs: syncDirs, closeWorkDir: closeWorkDir, verifyParent: verifyParent,
		verifyInstalledParent: verifyInstalledParent,
	}
}

// CodeChangedCode is a tiny helper to avoid repeating a literal in one branch.
func CodeChangedCode() Code { return CodeSourceChanged }

// fdPreadReader streams a file descriptor without owning/closing it.
type fdPreadReader struct {
	fd   int
	off  int64
	size int64
}

func (r *fdPreadReader) Read(p []byte) (int, error) {
	if r.off >= r.size {
		return 0, io.EOF
	}
	if int64(len(p)) > r.size-r.off {
		p = p[:r.size-r.off]
	}
	n, err := unix.Pread(r.fd, p, r.off)
	if n > 0 {
		r.off += int64(n)
	}
	if err != nil {
		if err == io.EOF {
			return n, io.EOF
		}
		return n, err
	}
	if r.off >= r.size || n == 0 {
		return n, io.EOF
	}
	return n, nil
}

func sourceStatFromUnix(st unix.Stat_t) SourceStat {
	return SourceStat{
		Dev: uint64(st.Dev), Ino: st.Ino, Size: st.Size,
		MTimeNS: st.Mtim.Sec*1e9 + st.Mtim.Nsec,
		CTimeNS: st.Ctim.Sec*1e9 + st.Ctim.Nsec,
		Mode:    uint32(st.Mode), UID: st.Uid, GID: st.Gid, Nlink: uint32(st.Nlink),
	}
}

func fileMetaFromUnix(st unix.Stat_t) FileMeta {
	return FileMeta{
		Dev: uint64(st.Dev), Ino: st.Ino, Size: st.Size,
		MTimeNS: st.Mtim.Sec*1e9 + st.Mtim.Nsec,
		CTimeNS: st.Ctim.Sec*1e9 + st.Ctim.Nsec,
		Mode:    uint32(st.Mode), UID: st.Uid, GID: st.Gid, Nlink: uint32(st.Nlink),
	}
}

var _ = syscall.Getpid
var _ = strings.Contains
var _ = fmt.Sprintf
