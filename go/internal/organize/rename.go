package organize

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// linkFile is a package variable so tests can inject cross-device and late
// publication failures, mirroring the patches used by the Python regressions.
var linkFile = os.Link

type fileSignature struct {
	info os.FileInfo
}

func signaturePath(path string) (fileSignature, error) {
	info, err := os.Stat(path)
	if err != nil {
		return fileSignature{}, err
	}
	return fileSignature{info: info}, nil
}

// matches mirrors organization.signature equality: same device/inode plus
// size and nanosecond mtime.
func (s fileSignature) matches(other fileSignature) bool {
	if s.info == nil || other.info == nil {
		return false
	}
	if !os.SameFile(s.info, other.info) {
		return false
	}
	return s.info.Size() == other.info.Size() &&
		s.info.ModTime().UnixNano() == other.info.ModTime().UnixNano()
}

type conflictEntry struct {
	path string
	sig  fileSignature
}

type renameOp struct {
	source    string
	target    string
	same      bool
	srcSig    fileSignature
	conflicts []conflictEntry
	staged    string
}

type publishedEntry struct {
	path   string
	staged string
	sig    fileSignature
}

type backupEntry struct {
	path    string
	backup  string
	sig     fileSignature
	removed bool
}

func sameFilePaths(a, b string) bool {
	ai, err := os.Stat(a)
	if err != nil {
		return false
	}
	bi, err := os.Stat(b)
	if err != nil {
		return false
	}
	return os.SameFile(ai, bi)
}

func copyFileSync(src, dst string, mode os.FileMode, mtime time.Time) (err error) {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode.Perm())
	if err != nil {
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(dst)
		}
	}()
	if _, err = io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err = out.Sync(); err != nil {
		_ = out.Close()
		return err
	}
	if err = out.Close(); err != nil {
		return err
	}
	if !mtime.IsZero() {
		if err = os.Chtimes(dst, mtime, mtime); err != nil {
			return err
		}
	}
	cleanup = false
	return nil
}

// RenameFiles mirrors the standalone Movie.rename_files path: acquire the
// exclusive directory lock, run prepare_organization(policy, include_assets =
// false), stage every source (hardlink, or copy+fsync on cross-device), publish
// with exclusive links while backing up replaced conflicts, verify signatures,
// then retire non-hardlinked sources.
//
// P4b2 replaces the in-memory rollback with organization.py's durable
// journal/recovery. Until then a failed rollback keeps the stage directory and
// returns *RecoveryRequiredError.
func (m *Movie) RenameFiles(useHardlink bool, policy string) error {
	if err := validatePolicy(policy); err != nil {
		return err
	}
	lock, err := AcquireLock(m.SaveDir)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Release() }()

	output := lock.Output
	m.SaveDir = output
	ok, err := m.PrepareOrganization(policy, false)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	destinations := m.OrganizationPaths()
	ops := make([]renameOp, 0, len(m.Files))
	targetSet := map[string]bool{}
	for i, source := range m.Files {
		if i >= len(destinations) {
			break
		}
		destination := destinations[i]
		target, err := NormalizeTarget(output, destination)
		if err != nil {
			return err
		}
		if targetSet[target] {
			return fmt.Errorf("多个文件使用相同整理目标：%s", target)
		}
		targetSet[target] = true

		sourceAbs, err := filepath.Abs(source)
		if err != nil {
			return err
		}
		sourceAbs = filepath.Clean(sourceAbs)
		if pathIsSymlink(sourceAbs) || !pathIsRegular(sourceAbs) {
			return fmt.Errorf("源文件不存在或为符号链接：%s", sourceAbs)
		}
		sourceInfo, err := os.Stat(sourceAbs)
		if err != nil {
			return err
		}
		sourceSig, err := signaturePath(sourceAbs)
		if err != nil {
			return err
		}

		same := false
		if targetInfo, terr := os.Stat(target); terr == nil && targetInfo.Mode().IsRegular() {
			same = os.SameFile(sourceInfo, targetInfo)
		}

		rawConflicts, err := m.OrganizationConflicts(destination)
		if err != nil {
			return err
		}
		conflictPaths := make([]string, 0, len(rawConflicts)+1)
		for _, conflict := range rawConflicts {
			normalized, err := NormalizeTarget(output, conflict)
			if err != nil {
				return err
			}
			if !containsString(conflictPaths, normalized) {
				conflictPaths = append(conflictPaths, normalized)
			}
		}
		if _, terr := os.Stat(target); terr == nil && !same {
			if !containsString(conflictPaths, target) {
				conflictPaths = append(conflictPaths, target)
			}
		}
		if len(conflictPaths) > 0 && policy == string(PolicyNever) && !same {
			return fileExists(target, "保留已有文件："+target)
		}
		if !same {
			for _, conflictPath := range conflictPaths {
				existing, err := os.Stat(conflictPath)
				if err != nil {
					return err
				}
				if policy == string(PolicyLarger) && sourceInfo.Size() <= existing.Size() {
					return fileExists(conflictPath, "整理期间目标版本已变化，按覆盖策略保留已有影片："+conflictPath)
				}
				if policy == string(PolicyNewer) && sourceInfo.ModTime().UnixNano() <= existing.ModTime().UnixNano() {
					return fileExists(conflictPath, "整理期间目标版本已变化，按覆盖策略保留已有影片："+conflictPath)
				}
			}
		}

		conflicts := make([]conflictEntry, 0, len(conflictPaths))
		for _, conflictPath := range conflictPaths {
			if conflictPath == sourceAbs {
				continue
			}
			sig, err := signaturePath(conflictPath)
			if err != nil {
				return err
			}
			conflicts = append(conflicts, conflictEntry{path: conflictPath, sig: sig})
		}
		ops = append(ops, renameOp{
			source:    sourceAbs,
			target:    target,
			same:      same,
			srcSig:    sourceSig,
			conflicts: conflicts,
		})
	}

	stage, err := os.MkdirTemp(output, TransactionPrefix)
	if err != nil {
		return err
	}
	keepStage := false
	defer func() {
		if !keepStage {
			_ = os.RemoveAll(stage)
		}
	}()

	// Stage every source before mutating any output path.
	for i := range ops {
		op := &ops[i]
		if op.same {
			continue
		}
		current, err := signaturePath(op.source)
		if err != nil {
			return err
		}
		if !current.matches(op.srcSig) {
			return fmt.Errorf("源文件在整理期间已变化：%s", op.source)
		}
		_, ext := pythonSplitext(op.source)
		staged := filepath.Join(stage, fmt.Sprintf("publish-%d%s", i, ext))
		if err := linkFile(op.source, staged); err != nil {
			if useHardlink || !isLinkFallbackError(err) {
				return err
			}
			if err := copyFileSync(op.source, staged, op.srcSig.info.Mode(), op.srcSig.info.ModTime()); err != nil {
				return err
			}
		}
		current, err = signaturePath(op.source)
		if err != nil {
			return err
		}
		if !current.matches(op.srcSig) {
			return fmt.Errorf("源文件在整理期间已变化：%s", op.source)
		}
		stagedInfo, err := os.Stat(staged)
		if err != nil {
			return err
		}
		if stagedInfo.Size() != op.srcSig.info.Size() {
			return fmt.Errorf("整理暂存文件验证失败：%s", op.source)
		}
		op.staged = staged
	}

	var published []publishedEntry
	var backups []backupEntry
	backedUp := map[string]bool{}

	publishErr := func(orig error) error {
		var restoreErrs []string
		for i := len(published) - 1; i >= 0; i-- {
			entry := published[i]
			if _, err := os.Stat(entry.path); err == nil {
				if !sameFilePaths(entry.path, entry.staged) {
					restoreErrs = append(restoreErrs, fmt.Sprintf("%s: 目标已被其他写入者更改", entry.path))
					continue
				}
				if err := os.Remove(entry.path); err != nil {
					restoreErrs = append(restoreErrs, fmt.Sprintf("%s: %v", entry.path, err))
				}
			} else if !errors.Is(err, fs.ErrNotExist) {
				restoreErrs = append(restoreErrs, fmt.Sprintf("%s: %v", entry.path, err))
			}
		}
		for i := len(backups) - 1; i >= 0; i-- {
			entry := backups[i]
			if !entry.removed {
				continue
			}
			if _, err := os.Stat(entry.path); err == nil {
				if !sameFilePaths(entry.path, entry.backup) {
					restoreErrs = append(restoreErrs, fmt.Sprintf("%s <- %s: 恢复目标已被占用", entry.path, entry.backup))
				}
				continue
			}
			if err := linkFile(entry.backup, entry.path); err != nil {
				restoreErrs = append(restoreErrs, fmt.Sprintf("%s <- %s: %v", entry.path, entry.backup, err))
			}
		}
		if len(restoreErrs) > 0 {
			keepStage = true
			return recoveryError(orig, "整理失败：%v；部分恢复失败：%s。保留暂存目录：%s", orig, strings.Join(restoreErrs, "；"), stage)
		}
		return orig
	}

	backupConflict := func(conflict conflictEntry) error {
		if backedUp[conflict.path] {
			return nil
		}
		current, err := signaturePath(conflict.path)
		if err != nil {
			return err
		}
		if !current.matches(conflict.sig) {
			return fileExists(conflict.path, "目标文件在检查后发生变化，未覆盖："+conflict.path)
		}
		_, ext := pythonSplitext(conflict.path)
		backup := filepath.Join(stage, fmt.Sprintf("backup-%d%s", len(backups), ext))
		entry := backupEntry{path: conflict.path, backup: backup, sig: conflict.sig}
		backups = append(backups, entry)
		if err := linkFile(conflict.path, backup); err != nil {
			return err
		}
		current, err = signaturePath(conflict.path)
		if err != nil {
			return err
		}
		if !current.matches(conflict.sig) {
			return fileExists(conflict.path, "备份时目标变化："+conflict.path)
		}
		if err := os.Remove(conflict.path); err != nil {
			return err
		}
		backups[len(backups)-1].removed = true
		backedUp[conflict.path] = true
		return nil
	}

	for _, op := range ops {
		if op.same {
			continue
		}
		for _, conflict := range op.conflicts {
			if err := backupConflict(conflict); err != nil {
				return publishErr(err)
			}
		}
		if err := os.MkdirAll(filepath.Dir(op.target), 0o777); err != nil {
			return publishErr(err)
		}
		if err := linkFile(op.staged, op.target); err != nil {
			return publishErr(err)
		}
		sig, err := signaturePath(op.target)
		if err != nil {
			published = append(published, publishedEntry{path: op.target, staged: op.staged, sig: fileSignature{}})
			return publishErr(err)
		}
		published = append(published, publishedEntry{path: op.target, staged: op.staged, sig: sig})
		if err := syncDirectory(filepath.Dir(op.target)); err != nil {
			return publishErr(err)
		}
	}

	for _, op := range ops {
		current, err := signaturePath(op.source)
		if err != nil {
			return publishErr(err)
		}
		if !current.matches(op.srcSig) {
			return publishErr(fmt.Errorf("提交前源文件已变化：%s", op.source))
		}
	}
	for _, entry := range published {
		current, err := signaturePath(entry.path)
		if err != nil || !current.matches(entry.sig) {
			return publishErr(fmt.Errorf("提交前输出文件已变化：%s", entry.path))
		}
	}
	m.NewPaths = m.OrganizationPaths()

	var cleanupErrs []string
	for _, op := range ops {
		if useHardlink || op.same {
			continue
		}
		outputsIntact := true
		for _, entry := range published {
			current, err := signaturePath(entry.path)
			if err != nil || !current.matches(entry.sig) {
				cleanupErrs = append(cleanupErrs, op.source+": 输出文件已变化，保留源文件")
				outputsIntact = false
				break
			}
		}
		if !outputsIntact {
			continue
		}
		current, err := signaturePath(op.source)
		if err != nil || !current.matches(op.srcSig) {
			cleanupErrs = append(cleanupErrs, op.source+": 源文件已变化，保留源文件")
			continue
		}
		if err := os.Remove(op.source); err != nil {
			cleanupErrs = append(cleanupErrs, op.source+": "+err.Error())
		}
	}
	if len(cleanupErrs) > 0 {
		keepStage = true
		return recoveryError(nil, "输出已完整提交，但源文件清理未完成：%s。保留暂存目录：%s", strings.Join(cleanupErrs, "；"), stage)
	}
	return nil
}
