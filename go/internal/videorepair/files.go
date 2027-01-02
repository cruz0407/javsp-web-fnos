package videorepair

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// FileMeta is the identity/metadata snapshot of a regular file. It never
// carries a path.
type FileMeta struct {
	Dev     uint64 `json:"dev,omitempty"`
	Ino     uint64 `json:"ino,omitempty"`
	Size    int64  `json:"size"`
	MTimeNS int64  `json:"mtime_ns"`
	CTimeNS int64  `json:"ctime_ns,omitempty"`
	Mode    uint32 `json:"mode,omitempty"`
	UID     uint32 `json:"uid,omitempty"`
	GID     uint32 `json:"gid,omitempty"`
	Nlink   uint32 `json:"nlink,omitempty"`
	SHA256  string `json:"sha256,omitempty"`
}

func metaFromSourceStat(stat SourceStat, sha string) FileMeta {
	return FileMeta{Dev: stat.Dev, Ino: stat.Ino, Size: stat.Size, MTimeNS: stat.MTimeNS,
		CTimeNS: stat.CTimeNS, Mode: stat.Mode, UID: stat.UID, GID: stat.GID, Nlink: stat.Nlink, SHA256: sha}
}

// originalMetaRecord is the persisted commits.original_meta payload. It embeds
// the FileMeta identity snapshot used by recovery checks and adds the source's
// pre-repair birth time (btime_ns) for the library order. Recovery decodes
// original_meta into FileMeta, so the extra key is ignored by existing gates.
type originalMetaRecord struct {
	FileMeta
	BTimeNS int64 `json:"btime_ns,omitempty"`
}

// originalMetaJSON serializes an original_meta payload, recording btimeNS when
// a birth time was available before replacement. It never changes FileMeta.
func originalMetaJSON(meta FileMeta, btimeNS int64) string {
	raw, err := json.Marshal(originalMetaRecord{FileMeta: meta, BTimeNS: btimeNS})
	if err != nil {
		return mustJSON(meta)
	}
	return string(raw)
}

// sameInstalledFileMeta compares the stable identity/metadata fields of an
// installed target snapshot. CTimeNS is deliberately excluded: a read-only
// access (ffprobe, QuickCheck, fnOS trim ACL first-access hooks) can refresh
// ctime/atime without touching the file. Every field that only changes through
// a content, permission, ownership, link or rename mutation stays strict.
func sameInstalledFileMeta(actual, expected FileMeta) bool {
	return actual.Dev == expected.Dev && actual.Ino == expected.Ino && actual.Size == expected.Size &&
		actual.MTimeNS == expected.MTimeNS && actual.Mode == expected.Mode &&
		actual.UID == expected.UID && actual.GID == expected.GID && actual.Nlink == expected.Nlink
}

// sameInstalledTargetMeta compares the official installed path against the
// recorded installed output snapshot under the 360 best-effort attribute
// policy. dev/ino/size/mtime/uid/gid/nlink stay strict (ctime excluded per
// 356); mode is treated as an attribute: fnOS's system.trim_acl projection can
// re-apply the original source mode on a file that appears in the media
// directory, so a mode equal to the recorded original source snapshot is a
// safe attribute delta, never an identity mismatch. Any other mode stays a
// real permission/identity change and is rejected, and special permission bits
// recorded in neither snapshot are never accepted.
func sameInstalledTargetMeta(actual, outputMeta, originalMeta FileMeta) bool {
	if !sameInstalledFileMeta(withoutModeField(actual), withoutModeField(outputMeta)) {
		return false
	}
	return installedAttrModeCompatible(actual.Mode, outputMeta.Mode, originalMeta.Mode)
}

// withoutModeField zeroes the mode of every other compared field, so callers
// can reuse the strict identity comparison while deciding mode separately.
func withoutModeField(meta FileMeta) FileMeta {
	meta.Mode = 0
	return meta
}

// installedAttrModeCompatible reports whether the mode read back from the
// installed official path is acceptable: exactly the recorded installed output
// mode, or the recorded original source mode that a vendor ACL/mode projection
// can restore. Special bits (setuid/setgid/sticky) are rejected unless they are
// the recorded value itself.
func installedAttrModeCompatible(actualMode, outputMode, originalMode uint32) bool {
	if actualMode == outputMode {
		return true
	}
	return originalMode != 0 && actualMode == originalMode
}

const repairDirName = ".javsp-repair"

func privateBackup(meta FileMeta, source SourceStat) bool {
	if meta.Size != source.Size || meta.Size <= 0 {
		return false
	}
	if runtime.GOOS != "linux" {
		return true
	} // non-production test sandbox
	return meta.Dev == source.Dev && meta.Ino != 0 && meta.Ino != source.Ino &&
		meta.Nlink == 1 && meta.Mode&07777 == 0600 && meta.UID == uint32(os.Geteuid())
}

// privateInstalledBackup verifies that a retained original backup is still a
// private single-link 0600 copy on its own inode beside the installed target.
// Unlike privateBackup it does not compare sizes, because the original and the
// repaired output legitimately have different sizes.
func privateInstalledBackup(meta FileMeta, target SourceStat) bool {
	if meta.Size <= 0 {
		return false
	}
	if runtime.GOOS != "linux" {
		return true
	} // non-production test sandbox
	return meta.Dev == target.Dev && meta.Ino != 0 && meta.Ino != target.Ino &&
		meta.Nlink == 1 && meta.Mode&07777 == 0600 && meta.UID == uint32(os.Geteuid())
}

// LockedSource is an opened, identity-checked and (on Linux) flock-exclusive
// source file. Release must be called; all fields are internal.
type LockedSource struct {
	File     *os.File
	Path     string // internal filesystem path; never exposed by API/logs
	DirPath  string
	BaseName string
	Relative string
	Stat     SourceStat
	RootID   string

	fs          *FileSystem
	fd          int
	parentFD    int
	lockHeld    bool
	xattrs      map[string][]byte // Linux fd snapshot, never serialized
	workBaseRel string
	closed      bool
}

// WorkDir is the private per-job directory in the media parent directory:
// <parent>/.javsp-repair/<jobID>/ (0700, uid-owned, symlink-free).
type WorkDir struct {
	Path          string
	JobID         string
	Source        *LockedSource
	dirFD         int
	baseFD        int
	prepared      FileMeta          // Linux staging identity after attribute readback
	preparedAttrs map[string][]byte // Linux staging xattr snapshot, never serialized
	attrWarnings  []string          // safe best-effort metadata warning tokens
	reflink       bool              // Set only when FICLONE succeeded for this backup.
	parentFD      int
	closed        bool
}

// FileSystem is the platform-selected file transaction layer. The Linux
// implementation is fd-anchored (openat2/O_NOFOLLOW/flock/renameat/fsync); the
// non-Linux stub serves read-only engine tests and can only be used for the
// explicit, test-only portable sandbox.
type FileSystem struct {
	rootPath  string
	kind      string
	available bool
	reason    string
	code      Code
	ops       fsOps
}

type fsOps struct {
	rootID            func() (string, error)
	freeSpace         func() (int64, int64, error)
	resolve           func(rel string, expect *SourceStat) (*LockedSource, error)
	release           func(*LockedSource)
	createWorkDir     func(*LockedSource, string) (*WorkDir, error)
	openWorkDir       func(*LockedSource, string) (*WorkDir, error)
	copyFromSource    func(*LockedSource, *WorkDir, string, *RateBucket, func(int64)) (string, int64, error)
	hashWorkFile      func(context.Context, *WorkDir, string, *RateBucket, func(int64)) (string, int64, error)
	statWorkFile      func(*WorkDir, string) (FileMeta, error)
	fsyncWorkDir      func(*WorkDir) error
	renameWork        func(*WorkDir, string, string, bool) error
	prepareCandidate  func(*WorkDir, *LockedSource, string) error
	atomicReplace     func(*WorkDir, *LockedSource, string) error
	openTarget        func(*LockedSource) (*os.File, FileMeta, error)
	statTarget        func(*LockedSource) (FileMeta, error)
	copyBackupRestore func(*WorkDir, string, *RateBucket) error
	applySourceAttrs  func(*WorkDir, *LockedSource, string) error
	deleteBackup      func(*WorkDir, FileMeta, FileMeta) error
	releaseWorkPages  func(*WorkDir, string)
	removeWorkFile    func(*WorkDir, string) error
	removeWorkDir     func(*WorkDir) error
	syncDirs          func(*LockedSource, *WorkDir) error
	closeWorkDir      func(*WorkDir)
	verifyParent      func(*LockedSource) error
	// verifyInstalledParent is the post-install variant of verifyParent: it
	// keeps every stable identity field and xattr strict but tolerates
	// read-induced ctime/atime refreshes on the installed official path.
	verifyInstalledParent func(*LockedSource) error
}

// NewFileSystem builds the platform file transaction layer for an explicit
// deployment root. On non-Linux this yields a disabled stub unless the test
// sandbox env is set.
func NewFileSystem(rootPath string) (*FileSystem, error) {
	rootPath = strings.TrimSpace(rootPath)
	if rootPath == "" {
		return &FileSystem{kind: "unconfigured", available: false, code: CodeRootUnavailable,
			reason: "未设置修复根目录，拒绝写入媒体"}, nil
	}
	clean := filepath.Clean(rootPath)
	if !filepath.IsAbs(clean) {
		return nil, failf(CodeInvalidRequest, "修复根目录必须是绝对路径")
	}
	return newPlatformFS(clean)
}

// Platform returns the implementation kind ("linux-fd" / "test-sandbox" / "stub").
func (fs *FileSystem) Platform() string { return fs.kind }

// Available reports whether replacement is allowed and why not.
func (fs *FileSystem) Available() (bool, string, string) {
	return fs.available, fs.reason, fs.kind
}

// RootPath is internal (never exposed by the API).
func (fs *FileSystem) RootPath() string { return fs.rootPath }

func (fs *FileSystem) RootID() string {
	if fs == nil || fs.ops.rootID == nil {
		return ""
	}
	id, err := fs.ops.rootID()
	if err != nil {
		return ""
	}
	return id
}

func (fs *FileSystem) ready() error {
	if fs == nil || !fs.available || fs.ops.resolve == nil {
		reason := "当前平台不支持同盘原子替换"
		if fs != nil && fs.reason != "" {
			reason = fs.reason
		}
		return &Error{Code: CodePlatformUnsupported, Detail: reason}
	}
	return nil
}

// FreeSpace returns (bytes, inodes) available on the repair root filesystem.
func (fs *FileSystem) FreeSpace() (int64, int64, error) {
	if fs == nil || !fs.available || fs.ops.freeSpace == nil {
		return 0, 0, errors.New("filesystem unavailable")
	}
	return fs.ops.freeSpace()
}

// Resolve opens and identity-checks a source file inside the explicit root.
func (fs *FileSystem) Resolve(rel string, expect *SourceStat) (*LockedSource, error) {
	if err := fs.ready(); err != nil {
		return nil, err
	}
	return fs.ops.resolve(rel, expect)
}

// asSource adapts a locked source for ffprobe/ffmpeg: Linux passes the
// inherited fd as /proc/self/fd/3, development platforms pass the path.
func (s *LockedSource) asSource() *Source {
	if s == nil {
		return nil
	}
	return &Source{
		File: s.File, Path: s.Path, Ext: extFromPath(s.Path),
		Size: s.Stat.Size, Stat: s.Stat, UseFD: runtime.GOOS == "linux",
	}
}

// Release unlocks and closes a resolved source.
func (fs *FileSystem) Release(src *LockedSource) {
	if fs == nil || src == nil || src.closed {
		return
	}
	if fs.ops.release != nil {
		fs.ops.release(src)
	}
	src.closed = true
}

func (fs *FileSystem) CreateWorkDir(src *LockedSource, jobID string) (*WorkDir, error) {
	if err := fs.ready(); err != nil {
		return nil, err
	}
	if !validJobID(jobID) {
		return nil, failf(CodeInvalidRequest, "任务 ID 格式无效")
	}
	return fs.ops.createWorkDir(src, jobID)
}

func (fs *FileSystem) OpenWorkDir(src *LockedSource, jobID string) (*WorkDir, error) {
	if err := fs.ready(); err != nil {
		return nil, err
	}
	if !validJobID(jobID) {
		return nil, failf(CodeInvalidRequest, "任务 ID 格式无效")
	}
	return fs.ops.openWorkDir(src, jobID)
}

func (fs *FileSystem) CloseWorkDir(work *WorkDir) {
	if fs == nil || work == nil || work.closed {
		return
	}
	if fs.ops.closeWorkDir != nil {
		fs.ops.closeWorkDir(work)
	}
	work.closed = true
}

func (fs *FileSystem) CopyFromSource(src *LockedSource, work *WorkDir, name string, bucket *RateBucket, onBytes func(int64)) (string, int64, error) {
	if err := fs.ready(); err != nil {
		return "", 0, err
	}
	if err := validWorkName(name, false); err != nil {
		return "", 0, err
	}
	return fs.ops.copyFromSource(src, work, name, bucket, onBytes)
}

// HashWorkFile digests one private work file. ctx cancels the read loop so
// startup recovery and cleanup can abort promptly on Close.
func (fs *FileSystem) HashWorkFile(ctx context.Context, work *WorkDir, name string, bucket *RateBucket, onBytes func(int64)) (string, int64, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := fs.ready(); err != nil {
		return "", 0, err
	}
	if err := validWorkName(name, true); err != nil {
		return "", 0, err
	}
	return fs.ops.hashWorkFile(ctx, work, name, bucket, onBytes)
}

func (fs *FileSystem) StatWorkFile(work *WorkDir, name string) (FileMeta, error) {
	if err := fs.ready(); err != nil {
		return FileMeta{}, err
	}
	if err := validWorkName(name, true); err != nil {
		return FileMeta{}, err
	}
	return fs.ops.statWorkFile(work, name)
}

func (fs *FileSystem) FsyncWorkDir(work *WorkDir) error {
	if err := fs.ready(); err != nil {
		return err
	}
	return fs.ops.fsyncWorkDir(work)
}

func (fs *FileSystem) RenameWithinWork(work *WorkDir, from, to string, noReplace bool) error {
	if err := fs.ready(); err != nil {
		return err
	}
	if err := validWorkName(from, true); err != nil {
		return err
	}
	if err := validWorkName(to, true); err != nil {
		return err
	}
	return fs.ops.renameWork(work, from, to, noReplace)
}

// AttrWarnings drains the safe best-effort metadata warning categories
// recorded while preparing the latest staging inode (candidate or restore).
func (fs *FileSystem) AttrWarnings(work *WorkDir) []string {
	if work == nil || len(work.attrWarnings) == 0 {
		return nil
	}
	out := append([]string(nil), work.attrWarnings...)
	work.attrWarnings = nil
	return out
}

func (fs *FileSystem) PrepareCandidate(work *WorkDir, src *LockedSource, candName string) error {
	if err := fs.ready(); err != nil {
		return err
	}
	if err := validWorkName(candName, true); err != nil {
		return err
	}
	return fs.ops.prepareCandidate(work, src, candName)
}

func (fs *FileSystem) AtomicReplace(work *WorkDir, src *LockedSource, candName string) error {
	if err := fs.ready(); err != nil {
		return err
	}
	if err := validWorkName(candName, true); err != nil {
		return err
	}
	return fs.ops.atomicReplace(work, src, candName)
}

func (fs *FileSystem) OpenTarget(src *LockedSource) (*os.File, FileMeta, error) {
	if err := fs.ready(); err != nil {
		return nil, FileMeta{}, err
	}
	return fs.ops.openTarget(src)
}

func (fs *FileSystem) StatTarget(src *LockedSource) (FileMeta, error) {
	if err := fs.ready(); err != nil {
		return FileMeta{}, err
	}
	return fs.ops.statTarget(src)
}

func (fs *FileSystem) CopyBackupToRestore(work *WorkDir, backupSHA string, bucket *RateBucket) error {
	if err := fs.ready(); err != nil {
		return err
	}
	return fs.ops.copyBackupRestore(work, backupSHA, bucket)
}

func (fs *FileSystem) ApplySourceAttrs(work *WorkDir, src *LockedSource, name string) error {
	if err := fs.ready(); err != nil {
		return err
	}
	return fs.ops.applySourceAttrs(work, src, name)
}

func (fs *FileSystem) DeleteBackup(work *WorkDir, backupMeta, targetMeta FileMeta) error {
	if err := fs.ready(); err != nil {
		return err
	}
	return fs.ops.deleteBackup(work, backupMeta, targetMeta)
}

// ReleaseWorkPages drops clean file page cache for one private work file that
// stays on disk. It never unlinks, never changes identity and is advisory only.
func (fs *FileSystem) ReleaseWorkPages(work *WorkDir, name string) {
	if fs == nil || work == nil {
		return
	}
	if err := validWorkName(name, true); err != nil {
		return
	}
	if fs.ops.releaseWorkPages != nil {
		fs.ops.releaseWorkPages(work, name)
	}
}

func (fs *FileSystem) RemoveWorkFile(work *WorkDir, name string) error {
	if err := fs.ready(); err != nil {
		return err
	}
	if err := validWorkName(name, true); err != nil {
		return err
	}
	return fs.ops.removeWorkFile(work, name)
}

func (fs *FileSystem) RemoveWorkDir(work *WorkDir) error {
	if err := fs.ready(); err != nil {
		return err
	}
	return fs.ops.removeWorkDir(work)
}

func (fs *FileSystem) SyncDirs(src *LockedSource, work *WorkDir) error {
	if err := fs.ready(); err != nil {
		return err
	}
	return fs.ops.syncDirs(src, work)
}

func (fs *FileSystem) VerifyParent(src *LockedSource) error {
	if err := fs.ready(); err != nil {
		return err
	}
	if fs.ops.verifyParent != nil {
		return fs.ops.verifyParent(src)
	}
	return nil
}

// VerifyInstalledParent re-checks the official directory entry of an already
// installed target after a read-only post-install check (ffprobe/QuickCheck).
// A read may refresh access metadata on some NAS filesystems (fnOS trim ACL or
// vendor hooks), which moves ctime without changing identity. This variant
// therefore compares every stable field (dev/ino/size/mtime/mode/uid/gid/
// nlink) and re-reads the extended attributes from the locked fd, but never
// treats a ctime/atime move as SOURCE_CHANGED. VerifyParent stays strict and
// keeps protecting the pre-replace source.
func (fs *FileSystem) VerifyInstalledParent(src *LockedSource) error {
	if err := fs.ready(); err != nil {
		return err
	}
	if fs.ops.verifyInstalledParent != nil {
		return fs.ops.verifyInstalledParent(src)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Shared validation and hashing helpers
// ---------------------------------------------------------------------------

func validJobID(value string) bool {
	if len(value) < 3 || len(value) > 48 {
		return false
	}
	for _, r := range value {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			continue
		}
		return false
	}
	return true
}

var workNames = map[string]bool{
	"raw.h264": true, "rebuilt.mkv": true, "candidate.part": true,
	"original.partial": true, "original.bak": true, "restore.part": true,
}

func validWorkName(name string, allowBackup bool) error {
	if !workNames[name] {
		return failf(CodeInvalidRequest, "工作文件名不在白名单")
	}
	if name == "original.bak" && !allowBackup {
		return failf(CodeInvalidRequest, "不允许直接创建备份名")
	}
	return nil
}

// validateRelativeMediaPath rejects anything outside a plain relative path
// beneath the root: absolute paths, empty/./.. segments, NUL, backslashes and
// the reserved .javsp-repair directory.
func validateRelativeMediaPath(rel string) (string, error) {
	if rel == "" || len(rel) > 4096 || strings.ContainsRune(rel, 0) {
		return "", failf(CodeInvalidRequest, "路径无效")
	}
	if strings.Contains(rel, "\\") {
		return "", failf(CodeInvalidRequest, "路径包含反斜杠")
	}
	if strings.HasPrefix(rel, "/") || filepath.IsAbs(rel) {
		return "", failf(CodeInvalidRequest, "必须是根目录下的相对路径")
	}
	parts := strings.Split(rel, "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return "", failf(CodeInvalidRequest, "路径包含空段或上跳")
		}
		if part == ".javsp-repair" {
			return "", failf(CodeInvalidRequest, "该目录为修复保留目录")
		}
		if len(part) > 255 {
			return "", failf(CodeInvalidRequest, "路径段过长")
		}
	}
	return strings.Join(parts, "/"), nil
}

// filesystemTypeAllowed accepts local filesystems used by NAS/container media
// volumes and rejects network/overlay filesystems where atomic rename/flock
// semantics are not trusted. tmpfs is allowed for tests.
func filesystemTypeAllowed(fsType int64) bool {
	switch fsType {
	case 0xEF53, // ext4/ext3/ext2
		0x58465342, // xfs
		0x9123683E, // btrfs
		0x2FC12FC1, // zfs
		0xF2F52010, // f2fs
		0x01021994, // tmpfs
		0x4d44,     // msdos/vfat (NAS mounts)
		0x2011BAB0: // exfat
		return true
	}
	return false
}

// copyReaderToFile is the shared chunked copy + SHA-256 helper with optional
// soft rate bucket and cancellation.
func copyReaderToFile(ctx context.Context, reader io.Reader, write func([]byte) error, bucket *RateBucket, onBytes func(int64)) (string, int64, error) {
	h := sha256.New()
	buf := make([]byte, 256<<10)
	var total int64
	for {
		select {
		case <-ctx.Done():
			return "", 0, &Error{Code: CodeRecoveryRequired, Detail: "任务已取消", Retryable: true}
		default:
		}
		n, rerr := reader.Read(buf)
		if n > 0 {
			if bucket != nil && bucket.Enabled() {
				wait := bucket.Take(int64(n))
				if wait > 0 {
					timer := time.NewTimer(wait)
					select {
					case <-ctx.Done():
						timer.Stop()
						return "", 0, &Error{Code: CodeRecoveryRequired, Detail: "任务已取消", Retryable: true}
					case <-timer.C:
					}
				}
			}
			if werr := write(buf[:n]); werr != nil {
				return "", 0, failf(CodeBackupFailed, "写入失败（短写或磁盘错误）")
			}
			_, _ = h.Write(buf[:n])
			total += int64(n)
			if onBytes != nil {
				onBytes(total)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return "", 0, failf(CodeBackupFailed, "读取失败")
		}
	}
	return hex.EncodeToString(h.Sum(nil)), total, nil
}

// sha256Reader hashes a stream (bounded memory) with an optional rate bucket.
func sha256Reader(ctx context.Context, r io.Reader, bucket *RateBucket) (string, int64, error) {
	return copyReaderToFile(ctx, r, func([]byte) error { return nil }, bucket, nil)
}

// fsErrno classifies common OS errors into stable codes.
func fsErrno(err error) error {
	if err == nil {
		return nil
	}
	text := err.Error()
	switch {
	case strings.Contains(strings.ToLower(text), "no space left"):
		return failf(CodeLowSpace, "磁盘空间不足")
	case strings.Contains(strings.ToLower(text), "cross-device"), strings.Contains(strings.ToLower(text), "exdev"):
		return failf(CodeConflict, "检测到跨文件系统操作，已停止")
	case strings.Contains(strings.ToLower(text), "read-only"):
		return failf(CodeConflict, "目标文件系统只读")
	case strings.Contains(strings.ToLower(text), "permission denied"), strings.Contains(strings.ToLower(text), "operation not permitted"):
		return failf(CodeConflict, "权限不足")
	}
	return &Error{Code: CodeBackupFailed, Detail: "文件操作失败", Err: err}
}

func errnoIs(err error, target error) bool { return errors.Is(err, target) }

// sameFileMeta compares the identity fields expected of the target/candidate.
func sameFileIdentity(a, b FileMeta) bool {
	if a.Dev != 0 || b.Dev != 0 || a.Ino != 0 || b.Ino != 0 {
		return a.Dev == b.Dev && a.Ino == b.Ino
	}
	return a.Size == b.Size && a.MTimeNS == b.MTimeNS
}

// fmtErrCode is a small helper for tests.
func fmtErrCode(err error) string {
	if err == nil {
		return ""
	}
	return fmt.Sprintf("%s: %s", CodeOf(err), DetailOf(err))
}
