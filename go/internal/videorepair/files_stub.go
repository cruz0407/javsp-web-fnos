//go:build !linux

package videorepair

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// newPlatformFS on non-Linux is a disabled stub by default. When the explicit
// test-only env JAVSP_REPAIR_TEST_SANDBOX=1 is set (never in production), it
// provides a portable sandbox limited to an isolated temporary root so the
// real engine + browser tests can exercise backup/replace/restore on Windows.
// Security-critical fd anchoring, POSIX ownership/ACL checks and dir fsync are
// Linux-only and reported as such.
func newPlatformFS(root string) (*FileSystem, error) {
	if strings.TrimSpace(os.Getenv("JAVSP_REPAIR_TEST_SANDBOX")) != "1" {
		return &FileSystem{rootPath: root, kind: "stub", available: false, code: CodePlatformUnsupported,
			reason: "当前平台不支持同盘原子替换（Linux 专属 fd 锚定），仅可只读探测/验证"}, nil
	}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return &FileSystem{rootPath: root, kind: "test-sandbox", available: false, code: CodeRootUnavailable,
			reason: "修复根目录不存在或不是目录"}, nil
	}
	fs := &FileSystem{rootPath: root, kind: "test-sandbox", available: true,
		reason: "测试沙箱（仅隔离临时根，非生产替换）"}
	fs.ops = sandboxOps(root)
	return fs, nil
}

func sandboxOps(root string) fsOps {
	join := func(parts ...string) string { return filepath.Join(append([]string{root}, parts...)...) }
	rootID := func() (string, error) {
		info, err := os.Stat(root)
		if err != nil {
			return "", err
		}
		return "sandbox:" + filepath.Base(root) + ":" + fmt.Sprintf("%d", statFromInfo(info).Size), nil
	}
	freeSpace := func() (int64, int64, error) {
		// Best-effort for the test sandbox: report a large enough budget.
		return 1 << 40, 1 << 20, nil
	}
	checkNoSymlink := func(rel string) (string, error) {
		clean, err := validateRelativeMediaPath(rel)
		if err != nil {
			return "", err
		}
		cur := root
		for _, part := range strings.Split(clean, "/") {
			cur = filepath.Join(cur, part)
			info, lerr := os.Lstat(cur)
			if lerr != nil {
				return "", failf(CodeSourceChanged, "源文件不存在")
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return "", failf(CodeConflict, "路径包含符号链接，已拒绝")
			}
		}
		return clean, nil
	}
	resolve := func(rel string, expect *SourceStat) (*LockedSource, error) {
		clean, err := checkNoSymlink(rel)
		if err != nil {
			return nil, err
		}
		path := join(clean)
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			return nil, failf(CodeUnsupportedTracks, "源不是普通文件")
		}
		f, err := os.Open(path)
		if err != nil {
			return nil, failf(CodeConflict, "无法打开源文件")
		}
		if err := platformLockFile(f); err != nil {
			_ = f.Close()
			return nil, failf(CodeConflict, "源文件被占用")
		}
		stat := statFromInfo(info)
		if expect != nil {
			if expect.Size != 0 && expect.Size != stat.Size {
				_ = f.Close()
				return nil, failf(CodeSourceChanged, "源文件大小已变化")
			}
			if expect.MTimeNS != 0 && expect.MTimeNS != stat.MTimeNS {
				_ = f.Close()
				return nil, failf(CodeSourceChanged, "源文件修改时间已变化")
			}
		}
		return &LockedSource{
			File: f, Path: path, DirPath: filepath.Dir(path), BaseName: filepath.Base(path),
			Relative: clean, Stat: stat, RootID: "sandbox", fd: -1, parentFD: -1, lockHeld: true,
		}, nil
	}
	release := func(src *LockedSource) {
		if src.File != nil {
			_ = src.File.Close()
			src.File = nil
		}
	}
	createWorkDir := func(src *LockedSource, jobID string) (*WorkDir, error) {
		base := filepath.Join(src.DirPath, repairDirName)
		if info, err := os.Lstat(base); err == nil {
			if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
				return nil, failf(CodeConflict, "受保护工作目录异常")
			}
		} else if err := os.Mkdir(base, 0o700); err != nil {
			return nil, failf(CodeBackupFailed, "无法创建工作目录")
		}
		_ = os.Chmod(base, 0o700)
		dir := filepath.Join(base, jobID)
		if err := os.Mkdir(dir, 0o700); err != nil {
			if errors.Is(err, os.ErrExist) {
				return nil, failf(CodeConflict, "任务工作目录已存在（拒绝复用）")
			}
			return nil, failf(CodeBackupFailed, "无法创建任务工作目录")
		}
		return &WorkDir{Path: dir, JobID: jobID, Source: src, dirFD: -1, baseFD: -1, parentFD: -1}, nil
	}
	openWorkDir := func(src *LockedSource, jobID string) (*WorkDir, error) {
		dir := filepath.Join(src.DirPath, repairDirName, jobID)
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return nil, failf(CodeNotFound, "任务工作目录不存在")
		}
		return &WorkDir{Path: dir, JobID: jobID, Source: src, dirFD: -1, baseFD: -1, parentFD: -1}, nil
	}
	copyFromSource := func(src *LockedSource, work *WorkDir, name string, bucket *RateBucket, onBytes func(int64)) (string, int64, error) {
		dst, err := os.OpenFile(filepath.Join(work.Path, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return "", 0, failf(CodeBackupFailed, "无法创建受保护文件")
		}
		cleanup := true
		defer func() {
			if cleanup {
				_ = dst.Close()
				_ = os.Remove(filepath.Join(work.Path, name))
			}
		}()
		reader := io.NewSectionReader(src.File, 0, src.Stat.Size)
		sha, size, cerr := copyReaderToFile(context.Background(), reader, func(chunk []byte) error {
			_, werr := dst.Write(chunk)
			return werr
		}, bucket, onBytes)
		if cerr != nil {
			return "", 0, fsErrno(cerr)
		}
		if size != src.Stat.Size {
			return "", 0, failf(CodeBackupFailed, "备份复制长度不完整")
		}
		if err := dst.Sync(); err != nil {
			return "", 0, fsErrno(err)
		}
		if err := dst.Close(); err != nil {
			return "", 0, fsErrno(err)
		}
		cleanup = false
		return sha, size, nil
	}
	hashWorkFile := func(ctx context.Context, work *WorkDir, name string, bucket *RateBucket, onBytes func(int64)) (string, int64, error) {
		if ctx == nil {
			ctx = context.Background()
		}
		f, err := os.Open(filepath.Join(work.Path, name))
		if err != nil {
			return "", 0, failf(CodeBackupFailed, "无法打开受保护文件")
		}
		defer f.Close()
		sha, size, cerr := copyReaderToFile(ctx, f, func([]byte) error { return nil }, bucket, onBytes)
		if cerr != nil {
			return "", 0, cerr
		}
		return sha, size, nil
	}
	statWorkFile := func(work *WorkDir, name string) (FileMeta, error) {
		info, err := os.Lstat(filepath.Join(work.Path, name))
		if err != nil {
			return FileMeta{}, failf(CodeNotFound, "受保护文件不存在")
		}
		if !info.Mode().IsRegular() {
			return FileMeta{}, failf(CodeCorrupt, "受保护文件不是普通文件")
		}
		st := statFromInfo(info)
		return metaFromSourceStat(st, ""), nil
	}
	fsyncWorkDir := func(work *WorkDir) error { return nil }
	renameWork := func(work *WorkDir, from, to string, noReplace bool) error {
		target := filepath.Join(work.Path, to)
		if noReplace {
			if _, err := os.Lstat(target); err == nil {
				return failf(CodeConflict, "目标已存在")
			}
		}
		if err := os.Rename(filepath.Join(work.Path, from), target); err != nil {
			return fsErrno(err)
		}
		return nil
	}
	prepareCandidate := func(work *WorkDir, src *LockedSource, candName string) error {
		path := filepath.Join(work.Path, candName)
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			return failf(CodeBackupFailed, "候选产物不是普通文件")
		}
		now := time.Now()
		if err := os.Chtimes(path, now, now); err != nil {
			return fsErrno(err)
		}
		if f, oerr := os.Open(path); oerr == nil {
			_ = f.Sync()
			_ = f.Close()
		}
		return nil
	}
	verifyParent := func(src *LockedSource) error {
		info, err := os.Lstat(src.Path)
		if err != nil {
			return failf(CodeSourceChanged, "目标文件已变化")
		}
		st := statFromInfo(info)
		if st.Size != src.Stat.Size || st.MTimeNS != src.Stat.MTimeNS {
			return failf(CodeSourceChanged, "目标文件身份或元数据已变化")
		}
		return nil
	}
	// The portable sandbox has no POSIX ctime/xattr observation; it re-checks
	// every field statFromInfo exposes and keeps the same strict binding.
	verifyInstalledParent := func(src *LockedSource) error {
		info, err := os.Lstat(src.Path)
		if err != nil {
			return failf(CodeSourceChanged, "目标文件已变化")
		}
		st := statFromInfo(info)
		if !sameInstalledFileMeta(metaFromSourceStat(st, ""), metaFromSourceStat(src.Stat, "")) {
			return failf(CodeSourceChanged, "目标文件身份或元数据已变化")
		}
		return nil
	}
	atomicReplace := func(work *WorkDir, src *LockedSource, candName string) error {
		if err := verifyParent(src); err != nil {
			return err
		}
		// The test sandbox must close its own read handle before MoveFileEx on
		// Windows (the Linux pipeline keeps the fd anchored through rename).
		if src.File != nil {
			_ = src.File.Close()
			src.File = nil
		}
		if err := platformAtomicReplace(filepath.Join(work.Path, candName), src.Path); err != nil {
			return fsErrno(err)
		}
		return nil
	}
	openTarget := func(src *LockedSource) (*os.File, FileMeta, error) {
		info, err := os.Lstat(src.Path)
		if err != nil || !info.Mode().IsRegular() {
			return nil, FileMeta{}, failf(CodeSourceChanged, "无法重新打开目标文件")
		}
		f, err := os.Open(src.Path)
		if err != nil {
			return nil, FileMeta{}, failf(CodeSourceChanged, "无法重新打开目标文件")
		}
		return f, metaFromSourceStat(statFromInfo(info), ""), nil
	}
	statTarget := func(src *LockedSource) (FileMeta, error) {
		info, err := os.Lstat(src.Path)
		if err != nil {
			return FileMeta{}, failf(CodeSourceChanged, "目标文件不存在")
		}
		if !info.Mode().IsRegular() {
			return FileMeta{}, failf(CodeSourceChanged, "目标不是普通文件")
		}
		return metaFromSourceStat(statFromInfo(info), ""), nil
	}
	copyBackupRestore := func(work *WorkDir, backupSHA string, bucket *RateBucket) error {
		srcF, err := os.Open(filepath.Join(work.Path, "original.bak"))
		if err != nil {
			return failf(CodeBackupFailed, "无法打开原片备份")
		}
		defer srcF.Close()
		dstPath := filepath.Join(work.Path, "restore.part")
		dst, err := os.OpenFile(dstPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return failf(CodeBackupFailed, "无法创建恢复临时文件")
		}
		sha, _, cerr := copyReaderToFile(context.Background(), srcF, func(chunk []byte) error {
			_, werr := dst.Write(chunk)
			return werr
		}, bucket, nil)
		if cerr != nil {
			_ = dst.Close()
			_ = os.Remove(dstPath)
			return fsErrno(cerr)
		}
		if backupSHA != "" && sha != backupSHA {
			_ = dst.Close()
			_ = os.Remove(dstPath)
			return failf(CodeBackupFailed, "恢复副本摘要与备份不一致")
		}
		if err := dst.Sync(); err != nil {
			_ = dst.Close()
			return fsErrno(err)
		}
		return dst.Close()
	}
	applySourceAttrs := func(work *WorkDir, src *LockedSource, name string) error {
		t := time.Unix(0, src.Stat.MTimeNS)
		return fsErrno(os.Chtimes(filepath.Join(work.Path, name), t, t))
	}
	deleteBackup := func(work *WorkDir, backupMeta, targetMeta FileMeta) error {
		info, err := os.Lstat(filepath.Join(work.Path, "original.bak"))
		if err != nil {
			return failf(CodeBackupFailed, "备份文件不存在")
		}
		meta := metaFromSourceStat(statFromInfo(info), "")
		if meta.Size != backupMeta.Size || meta.MTimeNS != backupMeta.MTimeNS {
			return failf(CodeConflict, "备份文件身份与验收记录不一致")
		}
		if err := os.Remove(filepath.Join(work.Path, "original.bak")); err != nil {
			return fsErrno(err)
		}
		if _, err := os.Lstat(filepath.Join(work.Path, "original.bak")); err == nil {
			return failf(CodeBackupFailed, "备份删除后仍存在")
		}
		return nil
	}
	removeWorkFile := func(work *WorkDir, name string) error {
		err := os.Remove(filepath.Join(work.Path, name))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return fsErrno(err)
		}
		return nil
	}
	removeWorkDir := func(work *WorkDir) error {
		for _, name := range []string{"raw.h264", "rebuilt.mkv", "candidate.part", "original.partial", "restore.part"} {
			_ = os.Remove(filepath.Join(work.Path, name))
		}
		if _, err := os.Lstat(filepath.Join(work.Path, "original.bak")); err == nil {
			return failf(CodeConflict, "工作目录仍含备份，未删除")
		}
		if err := os.Remove(work.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fsErrno(err)
		}
		return nil
	}
	syncDirs := func(src *LockedSource, work *WorkDir) error { return nil }
	closeWorkDir := func(work *WorkDir) {}
	return fsOps{
		rootID: rootID, freeSpace: freeSpace, resolve: resolve, release: release,
		createWorkDir: createWorkDir, openWorkDir: openWorkDir,
		copyFromSource: copyFromSource, hashWorkFile: hashWorkFile, statWorkFile: statWorkFile,
		fsyncWorkDir: fsyncWorkDir, renameWork: renameWork, prepareCandidate: prepareCandidate,
		atomicReplace: atomicReplace, openTarget: openTarget, statTarget: statTarget,
		copyBackupRestore: copyBackupRestore, applySourceAttrs: applySourceAttrs,
		deleteBackup: deleteBackup, removeWorkFile: removeWorkFile, removeWorkDir: removeWorkDir,
		syncDirs: syncDirs, closeWorkDir: closeWorkDir, verifyParent: verifyParent,
		verifyInstalledParent: verifyInstalledParent,
	}
}
