package txn

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"javsp-go/internal/organize"
)

// OrganizationTransaction mirrors javsp.organization.OrganizationTransaction:
// an exclusive output lock, durable journal in a .javsp-txn-* stage directory,
// exclusive publication, backups and rollback/recovery state machine.
type OrganizationTransaction struct {
	output string
	policy string

	operations []Operation
	backups    []Backup
	published  []Published
	partials   []string

	committed      bool
	failedRecovery bool
	rolledBack     bool

	stage     string
	lockPath  string
	lock      *organize.DirLock
	lockOwned bool
	entered   bool

	state string
}

// NewOrganizationTransaction mirrors OrganizationTransaction.__init__: no
// filesystem mutation happens until Enter.
func NewOrganizationTransaction(output, policy string) (*OrganizationTransaction, error) {
	abs, err := absPath(output)
	if err != nil {
		return nil, err
	}
	return &OrganizationTransaction{
		output:     abs,
		policy:     policy,
		operations: []Operation{},
		backups:    []Backup{},
		published:  []Published{},
		partials:   []string{},
		state:      StateStaging,
	}, nil
}

// BeginOrganizationTransaction constructs and enters a transaction.
func BeginOrganizationTransaction(output, policy string) (*OrganizationTransaction, error) {
	tx, err := NewOrganizationTransaction(output, policy)
	if err != nil {
		return nil, err
	}
	if err := tx.Enter(); err != nil {
		return nil, err
	}
	return tx, nil
}

// Output returns the resolved output directory (or absolute path before Enter).
func (t *OrganizationTransaction) Output() string { return t.output }

// Policy returns the transaction overwrite policy.
func (t *OrganizationTransaction) Policy() string { return t.policy }

// StageDir returns the .javsp-txn-* stage directory.
func (t *OrganizationTransaction) StageDir() string { return t.stage }

// JournalPath returns <stage>/journal.json.
func (t *OrganizationTransaction) JournalPath() string {
	if t.stage == "" {
		return ""
	}
	return filepath.Join(t.stage, JournalFileName)
}

// State returns the in-memory journal state.
func (t *OrganizationTransaction) State() string { return t.state }

// Committed reports whether commit completed.
func (t *OrganizationTransaction) Committed() bool { return t.committed }

// FailedRecovery reports whether the stage/journal must be kept for recovery.
func (t *OrganizationTransaction) FailedRecovery() bool { return t.failedRecovery }

// RolledBack reports whether rollback ran.
func (t *OrganizationTransaction) RolledBack() bool { return t.rolledBack }

// Operations returns the current operation journal entries.
func (t *OrganizationTransaction) Operations() []Operation { return t.operations }

// Backups returns the current backup journal entries.
func (t *OrganizationTransaction) Backups() []Backup { return t.backups }

// Published returns the current published journal entries.
func (t *OrganizationTransaction) Published() []Published { return t.published }

// Partials returns the tracked image partial paths.
func (t *OrganizationTransaction) Partials() []string { return t.partials }

// Enter mirrors OrganizationTransaction.__enter__: create/resolve output,
// acquire .javsp-organize.lock with O_EXCL, reject stale .javsp-txn-*, create
// the stage directory and write the initial staging journal.
func (t *OrganizationTransaction) Enter() error {
	if t.entered {
		return valueError("事务已进入")
	}
	resolved, err := organize.ResolveOutput(t.output)
	if err != nil {
		return err
	}
	t.output = resolved
	lock, err := organize.AcquireLock(t.output)
	if err != nil {
		var locked *organize.LockedError
		if errors.As(err, &locked) {
			return recoveryError(err, "目标目录正在整理或上次异常退出，请检查锁文件：%s", locked.Path)
		}
		return err
	}
	t.lock = lock
	t.lockPath = lock.Path()
	t.lockOwned = true
	release := func() {
		if t.lockOwned && t.lock != nil {
			_ = t.lock.Release()
			t.lockOwned = false
		}
	}

	stale, err := sortedTxnEntries(t.output)
	if err != nil {
		release()
		return err
	}
	if len(stale) > 0 {
		release()
		return recoveryMessage(fmt.Sprintf("发现未清理的整理事务，先检查恢复日志：%s", filepath.Join(stale[0], JournalFileName)))
	}
	stage, err := os.MkdirTemp(t.output, TransactionPrefix)
	if err != nil {
		release()
		return err
	}
	t.stage = filepath.Clean(stage)
	if err := t.journal(); err != nil {
		release()
		return err
	}
	t.entered = true
	return nil
}

func (t *OrganizationTransaction) journal() error {
	payload := &Journal{
		Version:    JournalVersion,
		State:      t.state,
		Output:     t.output,
		Operations: t.operations,
		Backups:    t.backups,
		Published:  t.published,
		Partials:   t.partials,
	}
	data, err := payload.encode()
	if err != nil {
		return err
	}
	return AtomicText(t.JournalPath(), string(data))
}

// target mirrors OrganizationTransaction._target.
func (t *OrganizationTransaction) target(path string) (string, error) {
	normalized, err := organize.NormalizeTarget(t.output, path)
	if err != nil {
		return "", err
	}
	if t.lockPath != "" && normalized == t.lockPath {
		return "", valueError("无效整理目标：%s", normalized)
	}
	if t.stage != "" && pathInside(t.stage, normalized) {
		return "", valueError("无效整理目标：%s", normalized)
	}
	return normalized, nil
}

// AddVideo mirrors OrganizationTransaction.add_video.
func (t *OrganizationTransaction) AddVideo(source, target string, hardlink bool, conflicts []string) error {
	return t.add(source, target, "video", hardlink, conflicts)
}

// AddAsset mirrors OrganizationTransaction.add_asset.
func (t *OrganizationTransaction) AddAsset(source, target string) error {
	return t.add(source, target, "asset", false, nil)
}

func (t *OrganizationTransaction) add(source, target, kind string, hardlink bool, conflicts []string) error {
	sourceAbs, err := absPath(source)
	if err != nil {
		return err
	}
	targetPath, err := t.target(target)
	if err != nil {
		return err
	}
	for _, op := range t.operations {
		if op.Target == targetPath {
			return valueError("多个文件使用相同整理目标：%s", targetPath)
		}
	}
	for _, entry := range t.published {
		if entry.Path == targetPath {
			return valueError("多个文件使用相同整理目标：%s", targetPath)
		}
	}
	if pathIsSymlink(sourceAbs) || !pathIsRegular(sourceAbs) {
		return valueError("源文件不存在或为符号链接：%s", sourceAbs)
	}
	sourceInfo, err := os.Stat(sourceAbs)
	if err != nil {
		return err
	}
	same := false
	if pathIsRegular(targetPath) {
		if targetInfo, terr := os.Stat(targetPath); terr == nil {
			same = os.SameFile(sourceInfo, targetInfo)
		}
	}

	conflictPaths := make([]string, 0, len(conflicts)+1)
	for _, conflict := range conflicts {
		normalized, err := t.target(conflict)
		if err != nil {
			return err
		}
		if !containsString(conflictPaths, normalized) {
			conflictPaths = append(conflictPaths, normalized)
		}
	}
	if pathExists(targetPath) && !same {
		if !containsString(conflictPaths, targetPath) {
			conflictPaths = append(conflictPaths, targetPath)
		}
	}
	if len(conflictPaths) > 0 && t.policy == string(organize.PolicyNever) && !same {
		return fileExists(targetPath, "保留已有文件："+targetPath)
	}
	if kind == "video" && !same {
		for _, conflict := range conflictPaths {
			existing, err := os.Stat(conflict)
			if err != nil {
				return err
			}
			if (t.policy == string(organize.PolicyLarger) && sourceInfo.Size() <= existing.Size()) ||
				(t.policy == string(organize.PolicyNewer) && sourceInfo.ModTime().UnixNano() <= existing.ModTime().UnixNano()) {
				return fileExists(conflict, "整理期间目标版本已变化，按覆盖策略保留已有影片："+conflict)
			}
		}
	}
	operationsConflicts := make([]Conflict, 0, len(conflictPaths))
	for _, conflict := range conflictPaths {
		if conflict == sourceAbs {
			continue
		}
		sig, err := Signature(conflict)
		if err != nil {
			return err
		}
		operationsConflicts = append(operationsConflicts, Conflict{Path: conflict, Signature: sig})
	}
	op := Operation{
		Source:    sourceAbs,
		Target:    targetPath,
		Kind:      kind,
		Hardlink:  hardlink,
		Same:      same,
		Signature: []int64{},
		Conflicts: operationsConflicts,
	}
	if sig, err := Signature(sourceAbs); err == nil {
		op.Signature = sig
	} else {
		return err
	}
	t.operations = append(t.operations, op)
	return t.journal()
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func (t *OrganizationTransaction) prepare(index int) error {
	op := &t.operations[index]
	source := op.Source
	staged := filepath.Join(t.stage, fmt.Sprintf("publish-%d%s", index, pathlibSuffix(source)))
	current, err := Signature(source)
	if err != nil {
		return err
	}
	if !signatureEqual(current, op.Signature) {
		return fmt.Errorf("源文件在整理期间已变化：%s", source)
	}
	if err := linkFile(source, staged); err != nil {
		if op.Hardlink || !isLinkFallbackError(err) {
			return err
		}
		info, statErr := os.Stat(source)
		if statErr != nil {
			return statErr
		}
		if err := copyTwo(source, staged, info); err != nil {
			return err
		}
	}
	current, err = Signature(source)
	if err != nil {
		return err
	}
	if !signatureEqual(current, op.Signature) {
		return fmt.Errorf("整理暂存文件验证失败：%s", source)
	}
	stagedInfo, err := os.Stat(staged)
	if err != nil {
		return err
	}
	if len(op.Signature) < 3 || stagedInfo.Size() != op.Signature[2] {
		return fmt.Errorf("整理暂存文件验证失败：%s", source)
	}
	op.Staged = staged
	return t.journal()
}

func (t *OrganizationTransaction) backup(conflict Conflict, keepTarget bool) error {
	path := conflict.Path
	for _, existing := range t.backups {
		if existing.Path == path {
			return nil
		}
	}
	current, err := Signature(path)
	if err != nil {
		return err
	}
	if !signatureEqual(current, conflict.Signature) {
		return fileExists(path, "目标文件在检查后发生变化，未覆盖："+path)
	}
	backupPath := filepath.Join(t.stage, fmt.Sprintf("backup-%d%s", len(t.backups), pathlibSuffix(path)))
	entry := Backup{Path: path, Signature: conflict.Signature, Backup: backupPath, Removed: false}
	t.backups = append(t.backups, entry)
	if err := t.journal(); err != nil {
		return err
	}
	if err := linkFile(path, backupPath); err != nil {
		return err
	}
	current, err = Signature(path)
	if err != nil {
		return err
	}
	if !signatureEqual(current, conflict.Signature) {
		return fileExists(path, "备份时目标变化："+path)
	}
	if !keepTarget {
		if err := unlinkStrict(path); err != nil {
			return err
		}
	}
	t.backups[len(t.backups)-1].Removed = true
	return t.journal()
}

func (t *OrganizationTransaction) rollbackBackupMatches(target string) (bool, error) {
	for _, entry := range t.backups {
		if entry.Path != target {
			continue
		}
		if !pathExists(entry.Backup) {
			continue
		}
		same, err := sameFile(target, entry.Backup)
		if err != nil {
			return false, err
		}
		if same {
			return true, nil
		}
	}
	return false, nil
}

func (t *OrganizationTransaction) rollback(original error) error {
	t.rolledBack = true
	var errorsList []string
	for i := len(t.published) - 1; i >= 0; i-- {
		entry := t.published[i]
		target := entry.Path
		if !pathExists(target) {
			continue
		}
		same, err := sameFile(target, entry.Staged)
		if err != nil {
			errorsList = append(errorsList, fmt.Sprintf("%s: %v", target, err))
			continue
		}
		if !same {
			restored, err := t.rollbackBackupMatches(target)
			if err != nil {
				errorsList = append(errorsList, fmt.Sprintf("%s: %v", target, err))
				continue
			}
			if restored {
				continue
			}
			errorsList = append(errorsList, fmt.Sprintf("%s: 目标已被其他写入者更改", target))
			continue
		}
		if err := unlinkStrict(target); err != nil {
			errorsList = append(errorsList, fmt.Sprintf("%s: %v", target, err))
		}
	}
	for i := len(t.backups) - 1; i >= 0; i-- {
		entry := t.backups[i]
		if !entry.Removed {
			continue
		}
		target := entry.Path
		backup := entry.Backup
		if pathExists(target) {
			same, err := sameFile(target, backup)
			if err != nil {
				errorsList = append(errorsList, fmt.Sprintf("%s <- %s: %v", target, backup, err))
				continue
			}
			if !same {
				errorsList = append(errorsList, fmt.Sprintf("%s <- %s: 恢复目标已被占用", target, backup))
			}
			continue
		}
		if err := linkFile(backup, target); err != nil {
			errorsList = append(errorsList, fmt.Sprintf("%s <- %s: %v", target, backup, err))
		}
	}
	if len(errorsList) > 0 {
		t.state = StateRecoveryRequired
	} else {
		t.state = StateRolledBack
	}
	if err := t.journal(); err != nil {
		errorsList = append(errorsList, "恢复日志写入失败："+err.Error())
	}
	if len(errorsList) > 0 {
		t.failedRecovery = true
		return recoveryError(original, "整理失败：%v；部分恢复失败：%s。保留恢复日志：%s",
			original, strings.Join(errorsList, "；"), t.JournalPath())
	}
	return nil
}

func (t *OrganizationTransaction) commitStaged() error {
	t.state = StatePreparing
	if err := t.journal(); err != nil {
		return err
	}
	for i := range t.operations {
		if t.operations[i].Same {
			continue
		}
		if err := t.prepare(i); err != nil {
			return err
		}
	}
	t.state = StatePublishing
	if err := t.journal(); err != nil {
		return err
	}
	for i := range t.operations {
		op := &t.operations[i]
		if op.Same {
			continue
		}
		for _, conflict := range op.Conflicts {
			if err := t.backup(conflict, false); err != nil {
				return err
			}
		}
		if err := os.MkdirAll(filepath.Dir(op.Target), 0o777); err != nil {
			return err
		}
		sig, err := Signature(op.Staged)
		if err != nil {
			return err
		}
		t.published = append(t.published, Published{Path: op.Target, Staged: op.Staged, Signature: sig})
		if err := t.journal(); err != nil {
			return err
		}
		if err := linkFile(op.Staged, op.Target); err != nil {
			t.published = t.published[:len(t.published)-1]
			if jerr := t.journal(); jerr != nil {
				return jerr
			}
			return err
		}
		if err := syncDir(filepath.Dir(op.Target)); err != nil {
			return err
		}
	}
	for _, op := range t.operations {
		current, err := Signature(op.Source)
		if err != nil {
			return err
		}
		if !signatureEqual(current, op.Signature) {
			return fmt.Errorf("提交前源文件已变化：%s", op.Source)
		}
	}
	for _, entry := range t.published {
		current, err := Signature(entry.Path)
		if err != nil {
			return err
		}
		if !signatureEqual(current, entry.Signature) {
			return fmt.Errorf("提交前输出文件已变化：%s", entry.Path)
		}
		if strings.HasPrefix(filepath.Base(entry.Staged), "publish-image-") {
			if err := syncDir(filepath.Dir(entry.Path)); err != nil {
				return err
			}
		}
	}
	t.state = StateCommitted
	if err := t.journal(); err != nil {
		return err
	}
	t.committed = true
	return nil
}

// Commit mirrors OrganizationTransaction.commit: prepare all sources, publish
// exclusively, verify signatures, write committed, then retire non-hardlinked
// video sources. A failed stage triggers in-process rollback; a cleanup failure
// stays committed_cleanup_required with the journal intact.
func (t *OrganizationTransaction) Commit() error {
	if t.committed {
		return valueError("事务已提交")
	}
	if err := t.commitStaged(); err != nil {
		if rollbackErr := t.rollback(err); rollbackErr != nil {
			return rollbackErr
		}
		return err
	}
	var cleanup []string
	for _, op := range t.operations {
		if op.Kind != "video" || op.Hardlink || op.Same {
			continue
		}
		var failure string
		for _, entry := range t.published {
			current, err := Signature(entry.Path)
			if err != nil {
				failure = op.Source + ": " + err.Error()
				break
			}
			if !signatureEqual(current, entry.Signature) {
				failure = op.Source + ": 输出文件已变化，保留源文件"
				break
			}
		}
		if failure == "" {
			current, err := Signature(op.Source)
			if err != nil {
				failure = op.Source + ": " + err.Error()
			} else if !signatureEqual(current, op.Signature) {
				failure = op.Source + ": 源文件已变化，保留源文件"
			} else if err := unlinkStrict(op.Source); err != nil {
				failure = op.Source + ": " + err.Error()
			}
		}
		if failure != "" {
			cleanup = append(cleanup, failure)
		}
	}
	if len(cleanup) > 0 {
		t.failedRecovery = true
		t.state = StateCommittedCleanupRequired
		if err := t.journal(); err != nil {
			return err
		}
		return recoveryMessage(fmt.Sprintf("输出已完整提交，但源文件清理未完成：%s。日志：%s",
			strings.Join(cleanup, "；"), t.JournalPath()))
	}
	return nil
}

// Close mirrors OrganizationTransaction.__exit__. When cause is non-nil and
// the transaction is neither committed nor already rolled back, it rolls back.
// Unless failedRecovery is set it removes the stage directory, and it always
// releases the organizer lock. It returns any rollback/stage/lock error; a
// successful rollback leaves the caller's original cause as the operation error.
func (t *OrganizationTransaction) Close(causes ...error) error {
	var cause error
	if len(causes) > 0 {
		cause = causes[0]
	}
	var resultErr error
	if cause != nil && !t.committed && !t.rolledBack {
		resultErr = t.rollback(cause)
	}
	if resultErr == nil && !t.failedRecovery && t.stage != "" {
		if err := os.RemoveAll(t.stage); err != nil {
			resultErr = err
		}
	}
	if t.lockOwned && t.lock != nil {
		if err := t.lock.Release(); err != nil && resultErr == nil {
			resultErr = err
		}
		t.lockOwned = false
	}
	return resultErr
}

// ImagePartial is the handle returned by OpenImagePartial; Close mirrors the
// finally block of OrganizationTransaction.image_partial.
type ImagePartial struct {
	tx     *OrganizationTransaction
	path   string
	closed bool
}

// Path returns the .javsp-image-<32hex>.part path.
func (p *ImagePartial) Path() string {
	if p == nil {
		return ""
	}
	return p.path
}

// Publish publishes this partial to destination via PublishImage.
func (p *ImagePartial) Publish(destination string) error {
	return p.tx.PublishImage(p.path, destination)
}

// Close unlinks the partial (missing OK) and stops tracking it, mirroring the
// contextmanager finally block (which intentionally does not rewrite journal).
func (p *ImagePartial) Close() error {
	if p == nil || p.closed {
		return nil
	}
	p.closed = true
	if err := unlinkMissingOK(p.path); err != nil {
		return err
	}
	p.tx.removePartial(p.path)
	return nil
}

func uuidHex() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// OpenImagePartial mirrors entering OrganizationTransaction.image_partial:
// allocate .javsp-image-<uuidhex>.part beside destination, journal it, and
// create it exclusively with mode 0600.
func (t *OrganizationTransaction) OpenImagePartial(destination string) (*ImagePartial, error) {
	target, err := t.target(destination)
	if err != nil {
		return nil, err
	}
	for _, entry := range t.published {
		if entry.Path == target {
			return nil, fileExists(target, "多个图片使用相同整理目标："+target)
		}
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o777); err != nil {
		return nil, err
	}
	token, err := uuidHex()
	if err != nil {
		return nil, err
	}
	partial := filepath.Join(filepath.Dir(target), ImagePartialPrefix+token+ImagePartialSuffix)
	t.partials = append(t.partials, partial)
	if err := t.journal(); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(partial, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			t.removePartial(partial)
			_ = t.journal()
		}
		return nil, err
	}
	if err := file.Close(); err != nil {
		return nil, err
	}
	return &ImagePartial{tx: t, path: partial}, nil
}

// WithImagePartial runs fn with an opened partial and always performs the
// contextmanager cleanup (unlink + stop tracking) before returning.
func (t *OrganizationTransaction) WithImagePartial(destination string, fn func(partial string) error) error {
	handle, err := t.OpenImagePartial(destination)
	if err != nil {
		return err
	}
	bodyErr := fn(handle.Path())
	closeErr := handle.Close()
	if closeErr != nil {
		return closeErr
	}
	return bodyErr
}

func (t *OrganizationTransaction) removePartial(partial string) {
	for i, value := range t.partials {
		if value == partial {
			t.partials = append(t.partials[:i], t.partials[i+1:]...)
			return
		}
	}
}

// PublishImage mirrors OrganizationTransaction.publish_image: keep an inode
// reference in the stage directory, back up an existing target without removing
// it, journal the published entry, then atomically replace the destination.
func (t *OrganizationTransaction) PublishImage(partial, destination string) error {
	target, err := t.target(destination)
	if err != nil {
		return err
	}
	var old *Conflict
	if pathLexists(target) {
		if t.policy == string(organize.PolicyNever) {
			return fileExists(target, "保留已有文件："+target)
		}
		sig, err := Signature(target)
		if err != nil {
			return err
		}
		old = &Conflict{Path: target, Signature: sig}
	}
	staged := filepath.Join(t.stage, fmt.Sprintf("publish-image-%d", len(t.published)))
	oldBackupCount := len(t.backups)
	if err := linkFile(partial, staged); err != nil {
		return err
	}
	publishErr := func() error {
		if old != nil {
			if err := t.backup(*old, true); err != nil {
				return err
			}
		}
		sig, err := Signature(staged)
		if err != nil {
			return err
		}
		entry := Published{Path: target, Staged: staged, Signature: sig}
		t.published = append(t.published, entry)
		if err := t.journal(); err != nil {
			return err
		}
		if old != nil {
			current, err := Signature(target)
			if err != nil {
				return err
			}
			if !signatureEqual(current, old.Signature) {
				return fileExists(target, "目标文件在检查后发生变化，未覆盖："+target)
			}
		} else if pathLexists(target) {
			return fileExists(target, "目标文件在检查后发生变化，未覆盖："+target)
		}
		return os.Rename(partial, target)
	}()
	if publishErr == nil {
		return nil
	}
	if len(t.published) > 0 && t.published[len(t.published)-1].Staged == staged {
		t.published = t.published[:len(t.published)-1]
	}
	backups := append([]Backup(nil), t.backups[oldBackupCount:]...)
	t.backups = t.backups[:oldBackupCount]
	if jerr := t.journal(); jerr != nil {
		return jerr
	}
	for _, backup := range backups {
		if err := unlinkMissingOK(backup.Backup); err != nil {
			return err
		}
	}
	if err := unlinkStrict(staged); err != nil {
		return err
	}
	return publishErr
}
