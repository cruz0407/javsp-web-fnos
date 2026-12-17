package txn

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestTransactionLateDestinationNeverOverwritten(t *testing.T) {
	root := t.TempDir()
	output := filepath.Join(root, "output")
	source := writeTestFile(t, filepath.Join(root, "incoming", "TEST-001.mp4"), []byte("new video"))
	target := filepath.Join(output, "TEST-001.mp4")
	tx, err := BeginOrganizationTransaction(output, "never")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.AddVideo(source, target, false, nil); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, target, []byte("competing writer"))
	err = tx.Commit()
	if err == nil || !errors.Is(err, fs.ErrExist) {
		t.Fatalf("Commit error = %v, want exists", err)
	}
	if closeErr := tx.Close(err); closeErr != nil {
		t.Fatalf("Close = %v", closeErr)
	}
	requireBytes(t, target, "competing writer")
	requireBytes(t, source, "new video")
	requireNoTxn(t, output)
	requireAbsent(t, filepath.Join(output, OrganizeLockName))
}

func TestTransactionCrossDeviceCopyFailureNeverPublishesPartialVideo(t *testing.T) {
	root := t.TempDir()
	output := filepath.Join(root, "output")
	source := writeTestFile(t, filepath.Join(root, "incoming", "TEST-002.mp4"), []byte("new video"))
	target := filepath.Join(output, "TEST-002.mp4")
	tx, err := BeginOrganizationTransaction(output, "never")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.AddVideo(source, target, false, nil); err != nil {
		t.Fatal(err)
	}
	withLinkHook(t, func(oldname, newname string) error {
		if filepath.Clean(oldname) == filepath.Clean(source) {
			return &os.LinkError{Op: "link", Old: oldname, New: newname, Err: syscall.EXDEV}
		}
		return os.Link(oldname, newname)
	})
	originalCopy := copyTwo
	copyTwo = func(src, dst string, info os.FileInfo) error {
		if err := os.WriteFile(dst, []byte("partial"), 0o644); err != nil {
			return err
		}
		return errors.New("disk full")
	}
	t.Cleanup(func() { copyTwo = originalCopy })

	err = tx.Commit()
	if err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("Commit error = %v", err)
	}
	if closeErr := tx.Close(err); closeErr != nil {
		t.Fatalf("Close = %v", closeErr)
	}
	requireAbsent(t, target)
	requireBytes(t, source, "new video")
	requireNoTxn(t, output)
	requireAbsent(t, filepath.Join(output, OrganizeLockName))
}

func TestTransactionCrossDeviceSuccessPublishesCompleteCopy(t *testing.T) {
	root := t.TempDir()
	output := filepath.Join(root, "output")
	source := writeTestFile(t, filepath.Join(root, "incoming", "TEST-003.mp4"), []byte("new video"))
	target := filepath.Join(output, "TEST-003.mp4")
	tx, err := BeginOrganizationTransaction(output, "never")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.AddVideo(source, target, false, nil); err != nil {
		t.Fatal(err)
	}
	withLinkHook(t, func(oldname, newname string) error {
		if filepath.Clean(oldname) == filepath.Clean(source) {
			return &os.LinkError{Op: "link", Old: oldname, New: newname, Err: syscall.EXDEV}
		}
		return os.Link(oldname, newname)
	})
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := tx.Close(); err != nil {
		t.Fatal(err)
	}
	requireBytes(t, target, "new video")
	requireAbsent(t, source)
	requireNoTxn(t, output)
	requireAbsent(t, filepath.Join(output, OrganizeLockName))
}

func TestTransactionSecondPublicationFailureRestoresOldVideosAndAssets(t *testing.T) {
	root := t.TempDir()
	output := filepath.Join(root, "output")
	a := writeTestFile(t, filepath.Join(output, "a.mp4"), []byte("old"))
	b := writeTestFile(t, filepath.Join(output, "b.mp4"), []byte("old"))
	nfo := writeTestFile(t, filepath.Join(output, "movie.nfo"), []byte("old"))
	source := writeTestFile(t, filepath.Join(root, "incoming", "TEST-004-a.mp4"), []byte("new a"))
	second := writeTestFile(t, filepath.Join(root, "incoming", "TEST-004-b.mp4"), []byte("second"))
	tx, err := BeginOrganizationTransaction(output, "always")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.AddVideo(source, a, false, []string{a}); err != nil {
		t.Fatal(err)
	}
	if err := tx.AddVideo(second, b, false, []string{b}); err != nil {
		t.Fatal(err)
	}
	asset := writeTestFile(t, filepath.Join(tx.StageDir(), "movie.nfo"), []byte("new nfo"))
	if err := tx.AddAsset(asset, nfo); err != nil {
		t.Fatal(err)
	}
	withLinkHook(t, func(oldname, newname string) error {
		if filepath.Clean(newname) == filepath.Clean(b) && strings.HasPrefix(filepath.Base(oldname), "publish-") {
			return errors.New("second publish failed")
		}
		return os.Link(oldname, newname)
	})
	err = tx.Commit()
	if err == nil || !strings.Contains(err.Error(), "second publish failed") {
		t.Fatalf("Commit error = %v", err)
	}
	var recovery *RecoveryRequiredError
	if errors.As(err, &recovery) {
		t.Fatalf("successful rollback must not require recovery: %v", err)
	}
	if closeErr := tx.Close(err); closeErr != nil {
		t.Fatalf("Close = %v", closeErr)
	}
	requireBytes(t, a, "old")
	requireBytes(t, b, "old")
	requireBytes(t, nfo, "old")
	requireBytes(t, source, "new a")
	requireBytes(t, second, "second")
	requireNoTxn(t, output)
	requireAbsent(t, filepath.Join(output, OrganizeLockName))
}

func TestTransactionRollbackFailureKeepsJournalAndRecoveryRetries(t *testing.T) {
	root := t.TempDir()
	output := filepath.Join(root, "output")
	a := writeTestFile(t, filepath.Join(output, "a.mp4"), []byte("old a"))
	b := writeTestFile(t, filepath.Join(output, "b.mp4"), []byte("old b"))
	source := writeTestFile(t, filepath.Join(root, "incoming", "TEST-005-a.mp4"), []byte("new a"))
	second := writeTestFile(t, filepath.Join(root, "incoming", "TEST-005-b.mp4"), []byte("second"))
	tx, err := BeginOrganizationTransaction(output, "always")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.AddVideo(source, a, false, []string{a}); err != nil {
		t.Fatal(err)
	}
	if err := tx.AddVideo(second, b, false, []string{b}); err != nil {
		t.Fatal(err)
	}
	withLinkHook(t, func(oldname, newname string) error {
		if filepath.Clean(newname) == filepath.Clean(b) && strings.HasPrefix(filepath.Base(oldname), "publish-") {
			return errors.New("original failure")
		}
		if filepath.Clean(newname) == filepath.Clean(a) && strings.HasPrefix(filepath.Base(oldname), "backup-") {
			return errors.New("restore failure")
		}
		return os.Link(oldname, newname)
	})
	err = tx.Commit()
	if err == nil || !strings.Contains(err.Error(), "original failure") || !strings.Contains(err.Error(), "restore failure") {
		t.Fatalf("Commit error = %v", err)
	}
	var recovery *RecoveryRequiredError
	if !errors.As(err, &recovery) {
		t.Fatalf("error type = %T, want *RecoveryRequiredError", err)
	}
	if closeErr := tx.Close(err); closeErr != nil {
		t.Fatalf("Close after failed rollback = %v", closeErr)
	}
	requireBytes(t, b, "old b")
	requireBytes(t, source, "new a")
	requireBytes(t, second, "second")
	journals, _ := filepath.Glob(filepath.Join(output, TransactionPrefix+"*", JournalFileName))
	if len(journals) != 1 {
		t.Fatalf("journals = %v, want one", journals)
	}
	if _, err := BeginOrganizationTransaction(output, "never"); err == nil || !strings.Contains(err.Error(), "发现未清理的整理事务") {
		t.Fatalf("Begin with stale txn error = %v", err)
	}

	// Default link hook now lets recover restore the missing backup and remove
	// the journal/lock.
	linkFile = os.Link
	result, err := Recover(output, true, nil)
	if err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if result.Recovered != 1 {
		t.Fatalf("Recovered = %d, want 1", result.Recovered)
	}
	requireBytes(t, a, "old a")
	requireBytes(t, b, "old b")
	requireBytes(t, source, "new a")
	requireBytes(t, second, "second")
	requireNoTxn(t, output)
	requireAbsent(t, filepath.Join(output, OrganizeLockName))
	requireNoGuard(t, output)
}

func TestTransactionOutputLockExclusiveAndReleasedAfterNormalFailure(t *testing.T) {
	output := filepath.Join(t.TempDir(), "output")
	tx, err := BeginOrganizationTransaction(output, "never")
	if err != nil {
		t.Fatal(err)
	}
	_, err = BeginOrganizationTransaction(output, "never")
	if err == nil || !strings.Contains(err.Error(), "目标目录正在整理或上次异常退出") {
		t.Fatalf("second Begin error = %v", err)
	}
	var recovery *RecoveryRequiredError
	if !errors.As(err, &recovery) {
		t.Fatalf("error type = %T, want *RecoveryRequiredError", err)
	}
	if err := tx.Close(); err != nil {
		t.Fatal(err)
	}
	requireAbsent(t, filepath.Join(output, OrganizeLockName))
	requireNoTxn(t, output)
	again, err := BeginOrganizationTransaction(output, "never")
	if err != nil {
		t.Fatalf("reacquire: %v", err)
	}
	if err := again.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestTransactionStaleTxnBlocksEnterAndReleasesLock(t *testing.T) {
	output := filepath.Join(t.TempDir(), "output")
	writeTestFile(t, filepath.Join(output, TransactionPrefix+"abandoned", JournalFileName), []byte("{}"))
	_, err := BeginOrganizationTransaction(output, "never")
	if err == nil || !strings.Contains(err.Error(), "发现未清理的整理事务") {
		t.Fatalf("Begin error = %v", err)
	}
	requireAbsent(t, filepath.Join(output, OrganizeLockName))
}

func TestTransactionVideoSourceRetiredAfterAllPublished(t *testing.T) {
	root := t.TempDir()
	output := filepath.Join(root, "output")
	source := writeTestFile(t, filepath.Join(root, "incoming", "TEST-006.mp4"), []byte("new video"))
	target := filepath.Join(output, "TEST-006.mp4")
	nfo := filepath.Join(output, "movie.nfo")
	tx, err := BeginOrganizationTransaction(output, "never")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.AddVideo(source, target, false, nil); err != nil {
		t.Fatal(err)
	}
	asset := writeTestFile(t, filepath.Join(tx.StageDir(), "movie.nfo"), []byte("metadata"))
	if err := tx.AddAsset(asset, nfo); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := tx.Close(); err != nil {
		t.Fatal(err)
	}
	requireAbsent(t, source)
	requireBytes(t, target, "new video")
	requireBytes(t, nfo, "metadata")
	requireNoTxn(t, output)
	requireAbsent(t, filepath.Join(output, OrganizeLockName))
}

func TestTransactionHardlinkKeepsSource(t *testing.T) {
	root := t.TempDir()
	output := filepath.Join(root, "output")
	source := writeTestFile(t, filepath.Join(root, "incoming", "TEST-007.mp4"), []byte("new video"))
	target := filepath.Join(output, "TEST-007.mp4")
	tx, err := BeginOrganizationTransaction(output, "never")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.AddVideo(source, target, true, nil); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := tx.Close(); err != nil {
		t.Fatal(err)
	}
	same, err := sameFile(source, target)
	if err != nil || !same {
		t.Fatalf("samefile = %v, %v", same, err)
	}
	requireBytes(t, source, "new video")
}

func TestTransactionDuplicateTargetFailsBeforeMutation(t *testing.T) {
	root := t.TempDir()
	output := filepath.Join(root, "output")
	source := writeTestFile(t, filepath.Join(root, "incoming", "TEST-008.mp4"), []byte("new video"))
	target := filepath.Join(output, "TEST-008.mp4")
	tx, err := BeginOrganizationTransaction(output, "never")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.AddVideo(source, target, false, nil); err != nil {
		t.Fatal(err)
	}
	err = tx.AddAsset(source, target)
	if err == nil || !strings.Contains(err.Error(), "多个文件使用相同整理目标") {
		t.Fatalf("AddAsset error = %v", err)
	}
	if closeErr := tx.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	requireBytes(t, source, "new video")
	requireAbsent(t, target)
	requireNoTxn(t, output)
}

func TestTransactionChangedExistingVersionRecheckedBeforePublication(t *testing.T) {
	root := t.TempDir()
	output := filepath.Join(root, "output")
	source := writeTestFile(t, filepath.Join(root, "incoming", "TEST-009.mp4"), []byte("small"))
	target := writeTestFile(t, filepath.Join(output, "TEST-009.mp4"), []byte(strings.Repeat("o", 100)))
	tx, err := BeginOrganizationTransaction(output, "larger")
	if err != nil {
		t.Fatal(err)
	}
	err = tx.AddVideo(source, target, false, []string{target})
	if err == nil || !strings.Contains(err.Error(), "按覆盖策略保留已有影片") {
		t.Fatalf("AddVideo error = %v", err)
	}
	if closeErr := tx.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	requireBytes(t, target, strings.Repeat("o", 100))
	requireAbsent(t, filepath.Join(output, OrganizeLockName))
}

func TestTransactionNeverPolicyConflict(t *testing.T) {
	root := t.TempDir()
	output := filepath.Join(root, "output")
	source := writeTestFile(t, filepath.Join(root, "incoming", "TEST-010.mp4"), []byte("new"))
	target := writeTestFile(t, filepath.Join(output, "TEST-010.mp4"), []byte("old"))
	tx, err := BeginOrganizationTransaction(output, "never")
	if err != nil {
		t.Fatal(err)
	}
	err = tx.AddVideo(source, target, false, []string{target})
	if err == nil || !strings.Contains(err.Error(), "保留已有文件") {
		t.Fatalf("AddVideo error = %v", err)
	}
	if closeErr := tx.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	requireBytes(t, target, "old")
}

func TestTransactionSourceChangedDuringStagingRollsBack(t *testing.T) {
	root := t.TempDir()
	output := filepath.Join(root, "output")
	source := writeTestFile(t, filepath.Join(root, "incoming", "TEST-011.mp4"), []byte("original"))
	target := filepath.Join(output, "TEST-011.mp4")
	tx, err := BeginOrganizationTransaction(output, "never")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.AddVideo(source, target, false, nil); err != nil {
		t.Fatal(err)
	}
	withLinkHook(t, func(oldname, newname string) error {
		if filepath.Clean(oldname) == filepath.Clean(source) && strings.HasPrefix(filepath.Base(newname), "publish-") {
			if err := os.WriteFile(source, []byte("changed-and-longer"), 0o644); err != nil {
				return err
			}
		}
		return os.Link(oldname, newname)
	})
	err = tx.Commit()
	if err == nil || !strings.Contains(err.Error(), "整理暂存文件验证失败") {
		t.Fatalf("Commit error = %v", err)
	}
	if closeErr := tx.Close(err); closeErr != nil {
		t.Fatal(closeErr)
	}
	requireBytes(t, source, "changed-and-longer")
	requireAbsent(t, target)
	requireNoTxn(t, output)
	requireAbsent(t, filepath.Join(output, OrganizeLockName))
}

func TestTransactionJournalShapeAndStates(t *testing.T) {
	output := filepath.Join(t.TempDir(), "output")
	tx, err := BeginOrganizationTransaction(output, "never")
	if err != nil {
		t.Fatal(err)
	}
	raw := readTestFile(t, tx.JournalPath())
	var data map[string]json.RawMessage
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatalf("journal JSON: %v\n%s", err, raw)
	}
	for _, field := range []string{"version", "state", "output", "operations", "backups", "published", "partials"} {
		if _, ok := data[field]; !ok {
			t.Fatalf("journal missing %q: %s", field, raw)
		}
	}
	decoded, err := decodeJournal(raw)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.Version != 1 || decoded.State != StateStaging || decoded.Output != tx.Output() {
		t.Fatalf("journal header = %+v", decoded)
	}
	if decoded.Operations == nil || decoded.Backups == nil || decoded.Published == nil || decoded.Partials == nil {
		t.Fatalf("journal lists must marshal as [] not null: %s", raw)
	}
	if strings.Contains(string(raw), "\\u003c") || strings.Contains(string(raw), "\\u0026") {
		t.Fatalf("journal must not HTML-escape: %s", raw)
	}
	if err := tx.Close(); err != nil {
		t.Fatal(err)
	}
	requireNoTxn(t, output)
}

func TestTransactionCloseWithCauseRollsBackPublishedImage(t *testing.T) {
	root := t.TempDir()
	output := filepath.Join(root, "output")
	target := writeTestFile(t, filepath.Join(output, "cover.png"), []byte("old"))
	tx, err := BeginOrganizationTransaction(output, "always")
	if err != nil {
		t.Fatal(err)
	}
	handle, err := tx.OpenImagePartial(target)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, handle.Path(), []byte("new"))
	if err := tx.PublishImage(handle.Path(), target); err != nil {
		t.Fatal(err)
	}
	if err := handle.Close(); err != nil {
		t.Fatal(err)
	}
	requireBytes(t, target, "new")
	cause := errors.New("caller abort")
	if err := tx.Close(cause); err != nil {
		t.Fatalf("Close rollback = %v", err)
	}
	requireBytes(t, target, "old")
	requireNoTxn(t, output)
	requireAbsent(t, filepath.Join(output, OrganizeLockName))
}

func TestTransactionImagePartialLifecycleAndPublish(t *testing.T) {
	root := t.TempDir()
	output := filepath.Join(root, "output")
	target := writeTestFile(t, filepath.Join(output, "cover.png"), []byte("old"))
	tx, err := BeginOrganizationTransaction(output, "always")
	if err != nil {
		t.Fatal(err)
	}
	handle, err := tx.OpenImagePartial(target)
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Base(handle.Path())
	if !validPartialName(base) {
		t.Fatalf("partial name = %q", base)
	}
	if filepath.Dir(handle.Path()) != output {
		t.Fatalf("partial dir = %q, want %q", filepath.Dir(handle.Path()), output)
	}
	if len(tx.Partials()) != 1 || tx.Partials()[0] != handle.Path() {
		t.Fatalf("partials = %v", tx.Partials())
	}
	journal := readJSONMap(t, tx.JournalPath())
	if partials, ok := journal["partials"].([]any); !ok || len(partials) != 1 {
		t.Fatalf("journal partials = %v", journal["partials"])
	}
	writeTestFile(t, handle.Path(), []byte("new"))
	if err := tx.PublishImage(handle.Path(), target); err != nil {
		t.Fatal(err)
	}
	requireBytes(t, target, "new")
	if err := handle.Close(); err != nil {
		t.Fatal(err)
	}
	requireAbsent(t, handle.Path())
	if len(tx.Partials()) != 0 {
		t.Fatalf("partials after close = %v", tx.Partials())
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	// Commit journal updates partials now that the context ended.
	journal = readJSONMap(t, tx.JournalPath())
	if partials, ok := journal["partials"].([]any); !ok || len(partials) != 0 {
		t.Fatalf("committed journal partials = %v", journal["partials"])
	}
	if state := journal["state"]; state != StateCommitted {
		t.Fatalf("state = %v, want committed", state)
	}
	if err := tx.Close(); err != nil {
		t.Fatal(err)
	}
	requireBytes(t, target, "new")
	requireNoTxn(t, output)
}

func TestTransactionImagePartialPolicyNeverAndWithCleanup(t *testing.T) {
	root := t.TempDir()
	output := filepath.Join(root, "output")
	target := writeTestFile(t, filepath.Join(output, "cover.png"), []byte("old"))
	tx, err := BeginOrganizationTransaction(output, "never")
	if err != nil {
		t.Fatal(err)
	}
	handle, err := tx.OpenImagePartial(target)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, handle.Path(), []byte("new"))
	err = tx.PublishImage(handle.Path(), target)
	if err == nil || !strings.Contains(err.Error(), "保留已有文件") {
		t.Fatalf("PublishImage error = %v", err)
	}
	requirePresent(t, handle.Path())
	if err := handle.Close(); err != nil {
		t.Fatal(err)
	}
	requireAbsent(t, handle.Path())
	requireBytes(t, target, "old")
	if err := tx.Close(); err != nil {
		t.Fatal(err)
	}

	// WithImagePartial cleans the active partial on body error.
	tx2, err := BeginOrganizationTransaction(output, "always")
	if err != nil {
		t.Fatal(err)
	}
	var activePath string
	bodyErr := errors.New("download interrupted")
	err = tx2.WithImagePartial(target, func(partial string) error {
		activePath = partial
		writeTestFile(t, partial, []byte("incomplete"))
		return bodyErr
	})
	if !errors.Is(err, bodyErr) {
		t.Fatalf("WithImagePartial error = %v", err)
	}
	requireAbsent(t, activePath)
	if len(tx2.Partials()) != 0 {
		t.Fatalf("partials after body error = %v", tx2.Partials())
	}
	if err := tx2.Close(); err != nil {
		t.Fatal(err)
	}
	requireBytes(t, target, "old")
	requireNoTxn(t, output)
}

func TestTransactionPublishImageDuplicateTargetFails(t *testing.T) {
	root := t.TempDir()
	output := filepath.Join(root, "output")
	target := filepath.Join(output, "cover.png")
	tx, err := BeginOrganizationTransaction(output, "always")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.WithImagePartial(target, func(partial string) error {
		writeTestFile(t, partial, []byte("one"))
		return tx.PublishImage(partial, target)
	}); err != nil {
		t.Fatal(err)
	}
	_, err = tx.OpenImagePartial(target)
	if err == nil || !strings.Contains(err.Error(), "多个图片使用相同整理目标") {
		t.Fatalf("second OpenImagePartial error = %v", err)
	}
	if err := tx.Close(); err != nil {
		t.Fatal(err)
	}
	requireNoTxn(t, output)
}

func TestTransactionCloseWithoutCommitLeavesNoOutput(t *testing.T) {
	root := t.TempDir()
	output := filepath.Join(root, "output")
	source := writeTestFile(t, filepath.Join(root, "incoming", "TEST-012.mp4"), []byte("new"))
	target := filepath.Join(output, "TEST-012.mp4")
	tx, err := BeginOrganizationTransaction(output, "never")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.AddVideo(source, target, false, nil); err != nil {
		t.Fatal(err)
	}
	if err := tx.Close(); err != nil {
		t.Fatal(err)
	}
	requireBytes(t, source, "new")
	requireAbsent(t, target)
	requireNoTxn(t, output)
	requireAbsent(t, filepath.Join(output, OrganizeLockName))
}

func TestTransactionErrorMessagesUseParityPrefixes(t *testing.T) {
	root := t.TempDir()
	output := filepath.Join(root, "output")
	outside := filepath.Join(root, "escape.mp4")
	tx, err := BeginOrganizationTransaction(output, "never")
	if err != nil {
		t.Fatal(err)
	}
	source := writeTestFile(t, filepath.Join(root, "incoming", "TEST-013.mp4"), []byte("new"))
	_ = source
	err = tx.AddVideo(source, outside, false, nil)
	if err == nil || !strings.Contains(err.Error(), "整理目标超出输出目录") {
		t.Fatalf("outside target error = %v", err)
	}
	_ = tx.Close()

	tx2, err := BeginOrganizationTransaction(output, "never")
	if err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(root, "incoming", "missing.mp4")
	err = tx2.AddVideo(missing, filepath.Join(output, "TEST-014.mp4"), false, nil)
	if err == nil || !strings.Contains(err.Error(), "源文件不存在或为符号链接") {
		t.Fatalf("missing source error = %v", err)
	}
	_ = tx2.Close()
}

func TestTransactionJournalOperationsBackupsPublishedAndStates(t *testing.T) {
	root := t.TempDir()
	output := filepath.Join(root, "output")
	source := writeTestFile(t, filepath.Join(root, "incoming", "TEST-015.mp4"), []byte("new"))
	target := writeTestFile(t, filepath.Join(output, "TEST-015.mp4"), []byte("old"))
	tx, err := BeginOrganizationTransaction(output, "always")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.AddVideo(source, target, false, []string{target}); err != nil {
		t.Fatal(err)
	}
	journal := readJSONMap(t, tx.JournalPath())
	if journal["state"] != StateStaging {
		t.Fatalf("state after add = %v", journal["state"])
	}
	ops := journal["operations"].([]any)
	if len(ops) != 1 {
		t.Fatalf("operations = %v", journal["operations"])
	}
	op := ops[0].(map[string]any)
	for _, field := range []string{"source", "target", "kind", "hardlink", "same", "signature", "conflicts"} {
		if _, ok := op[field]; !ok {
			t.Fatalf("operation missing %q: %v", field, op)
		}
	}
	if op["kind"] != "video" || len(op["signature"].([]any)) != 4 {
		t.Fatalf("operation = %v", op)
	}
	conflicts := op["conflicts"].([]any)
	if len(conflicts) != 1 {
		t.Fatalf("conflicts = %v", op["conflicts"])
	}
	conflict := conflicts[0].(map[string]any)
	if conflict["path"] != target || len(conflict["signature"].([]any)) != 4 {
		t.Fatalf("conflict = %v", conflict)
	}

	var states []string
	originalRename := atomicRename
	atomicRename = func(oldname, newname string) error {
		if filepath.Base(newname) == JournalFileName {
			if raw, readErr := os.ReadFile(oldname); readErr == nil {
				if decoded, decodeErr := decodeJournal(raw); decodeErr == nil {
					states = append(states, decoded.State)
				}
			}
		}
		return originalRename(oldname, newname)
	}
	t.Cleanup(func() { atomicRename = originalRename })
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, state := range states {
		seen[state] = true
	}
	for _, want := range []string{StatePreparing, StatePublishing, StateCommitted} {
		if !seen[want] {
			t.Fatalf("journal states = %v, missing %s", states, want)
		}
	}
	journal = readJSONMap(t, tx.JournalPath())
	if journal["state"] != StateCommitted {
		t.Fatalf("state after commit = %v", journal["state"])
	}
	op = journal["operations"].([]any)[0].(map[string]any)
	if staged, _ := op["staged"].(string); staged == "" {
		t.Fatalf("operation staged missing: %v", op)
	}
	backups := journal["backups"].([]any)
	if len(backups) != 1 {
		t.Fatalf("backups = %v", journal["backups"])
	}
	backup := backups[0].(map[string]any)
	if backup["path"] != target || backup["removed"] != true || len(backup["signature"].([]any)) != 4 {
		t.Fatalf("backup = %v", backup)
	}
	published := journal["published"].([]any)
	if len(published) != 1 {
		t.Fatalf("published = %v", journal["published"])
	}
	entry := published[0].(map[string]any)
	if entry["path"] != target || entry["staged"] != op["staged"] || len(entry["signature"].([]any)) != 4 {
		t.Fatalf("published = %v", entry)
	}
	if err := tx.Close(); err != nil {
		t.Fatal(err)
	}
	requireNoTxn(t, output)
}

func TestTransactionCommitCleanupFailureEntersCommittedCleanupRequiredAndRecovers(t *testing.T) {
	root := t.TempDir()
	output := filepath.Join(root, "output")
	source := writeTestFile(t, filepath.Join(root, "incoming", "TEST-016.mp4"), []byte("new"))
	target := filepath.Join(output, "TEST-016.mp4")
	tx, err := BeginOrganizationTransaction(output, "never")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.AddVideo(source, target, false, nil); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	originalMtime := info.ModTime()
	future := originalMtime.Add(10 * time.Second)
	originalRename := atomicRename
	atomicRename = func(oldname, newname string) error {
		if filepath.Base(newname) == JournalFileName {
			if raw, readErr := os.ReadFile(oldname); readErr == nil {
				if decoded, decodeErr := decodeJournal(raw); decodeErr == nil && decoded.State == StateCommitted {
					if err := os.Chtimes(source, future, future); err != nil {
						return err
					}
				}
			}
		}
		return originalRename(oldname, newname)
	}
	t.Cleanup(func() { atomicRename = originalRename })
	err = tx.Commit()
	if err == nil || !strings.Contains(err.Error(), "输出已完整提交，但源文件清理未完成") {
		t.Fatalf("Commit error = %v", err)
	}
	var recovery *RecoveryRequiredError
	if !errors.As(err, &recovery) {
		t.Fatalf("error type = %T, want *RecoveryRequiredError", err)
	}
	if err := tx.Close(err); err != nil {
		t.Fatalf("Close = %v", err)
	}
	requireBytes(t, target, "new")
	requireBytes(t, source, "new")
	requirePresent(t, tx.StageDir())
	if _, err := os.Stat(filepath.Join(output, OrganizeLockName)); err == nil {
		t.Fatal("Close must release organizer lock even when stage is kept")
	}
	journal := readJSONMap(t, tx.JournalPath())
	if journal["state"] != StateCommittedCleanupRequired {
		t.Fatalf("journal state = %v", journal["state"])
	}
	// Restore the original source mtime so recovery can verify and retire it.
	if err := os.Chtimes(source, originalMtime, originalMtime); err != nil {
		t.Fatal(err)
	}
	result, err := Recover(output, true, nil)
	if err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if result.Recovered != 1 {
		t.Fatalf("Recovered = %d", result.Recovered)
	}
	requireBytes(t, target, "new")
	requireAbsent(t, source)
	requireAbsent(t, tx.StageDir())
	requireAbsent(t, filepath.Join(output, OrganizeLockName))
}
