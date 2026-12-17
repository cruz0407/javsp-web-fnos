package txn

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRecoveryUncommittedCrashRestoresOldTargetAndPreservesSource(t *testing.T) {
	env := abandonTransaction(t, StatePublishing)
	result, err := Recover(env.output, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Recovered != 1 || result.Output != env.tx.Output() {
		t.Fatalf("result = %+v", result)
	}
	requireBytes(t, env.target, "old")
	requireBytes(t, env.source, "new")
	requireAbsent(t, env.tx.StageDir())
	requireAbsent(t, filepath.Join(env.output, OrganizeLockName))
	requireNoGuard(t, env.output)
}

func TestRecoveryCommittedCrashKeepsOutputAndFinishesSourceCleanup(t *testing.T) {
	env := abandonTransaction(t, StateCommitted)
	result, err := Recover(env.output, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Recovered != 1 {
		t.Fatalf("Recovered = %d", result.Recovered)
	}
	requireBytes(t, env.target, "new")
	requireAbsent(t, env.source)
	requireAbsent(t, env.tx.StageDir())
	requireAbsent(t, filepath.Join(env.output, OrganizeLockName))
	requireNoGuard(t, env.output)
}

func TestRecoveryExternalChangesBlockAndPreserveEvidence(t *testing.T) {
	env := abandonTransaction(t, StatePublishing)
	requirePresent(t, env.target)
	if err := os.Remove(env.target); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, env.target, []byte("other writer"))
	_, err := Recover(env.output, true, nil)
	if err == nil {
		t.Fatal("recover must fail on external target")
	}
	var recovery *RecoveryRequiredError
	if !errors.As(err, &recovery) {
		t.Fatalf("error type = %T, want *RecoveryRequiredError", err)
	}
	requireBytes(t, env.target, "other writer")
	requirePresent(t, env.tx.StageDir())
	requirePresent(t, filepath.Join(env.output, OrganizeLockName))
	requireNoGuard(t, env.output)
}

func TestRecoveryExplicitStoppedConfirmationRequired(t *testing.T) {
	env := abandonTransaction(t, StatePublishing)
	_, err := Recover(env.output, false, nil)
	if err == nil || !strings.Contains(err.Error(), "先停止对应 JavSP 工作进程，再明确确认恢复") {
		t.Fatalf("Recover error = %v", err)
	}
	var valueErr *ValueError
	if !errors.As(err, &valueErr) {
		t.Fatalf("error type = %T, want *ValueError", err)
	}
	requireBytes(t, env.target, "new")
	requireBytes(t, env.source, "new")
	requirePresent(t, env.tx.StageDir())
	requireNoGuard(t, env.output)
}

func TestRecoveryMalformedJournalPathsRejectedBeforeWrites(t *testing.T) {
	env := abandonTransaction(t, StatePublishing)
	journalPath := filepath.Join(env.tx.StageDir(), JournalFileName)
	data := readJSONMap(t, journalPath)
	published := data["published"].([]any)
	published[0].(map[string]any)["path"] = filepath.Join(env.root, "outside")
	writeJSONMap(t, journalPath, data)
	_, err := Recover(env.output, true, nil)
	if err == nil || !strings.Contains(err.Error(), "无效目标路径") {
		t.Fatalf("Recover error = %v", err)
	}
	var recovery *RecoveryRequiredError
	if !errors.As(err, &recovery) {
		t.Fatalf("error type = %T, want *RecoveryRequiredError", err)
	}
	requireBytes(t, env.target, "new")
	requireBytes(t, env.source, "new")
	requirePresent(t, env.tx.StageDir())
	requirePresent(t, filepath.Join(env.output, OrganizeLockName))
	requireNoGuard(t, env.output)
}

func TestRecoveryCommittedInPlaceCorruptionNeverDeletesOriginalSource(t *testing.T) {
	env := abandonCopiedTransaction(t, StateCommitted)
	sourceBytes := readTestFile(t, env.source)
	if err := os.Remove(env.source); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, env.source, sourceBytes)
	journalPath := filepath.Join(env.tx.StageDir(), JournalFileName)
	data := readJSONMap(t, journalPath)
	ops := data["operations"].([]any)
	op := ops[0].(map[string]any)
	sig, err := Signature(env.source)
	if err != nil {
		t.Fatal(err)
	}
	op["signature"] = sig
	writeJSONMap(t, journalPath, data)
	writeTestFile(t, env.target, []byte("corrupt"))
	_, err = Recover(env.output, true, nil)
	if err == nil {
		t.Fatal("recover must fail when committed output changed")
	}
	var recovery *RecoveryRequiredError
	if !errors.As(err, &recovery) {
		t.Fatalf("error type = %T, want *RecoveryRequiredError", err)
	}
	requireBytes(t, env.source, "new")
	requirePresent(t, env.tx.StageDir())
}

func TestRecoveryPartiallyRestoredCanBeRetried(t *testing.T) {
	env := abandonTransaction(t, StatePublishing)
	withLinkHook(t, func(oldname, newname string) error {
		if strings.HasPrefix(filepath.Base(oldname), "backup-") {
			return errors.New("temporary failure")
		}
		return os.Link(oldname, newname)
	})
	_, err := Recover(env.output, true, nil)
	if err == nil || !strings.Contains(err.Error(), "temporary failure") {
		t.Fatalf("first recovery error = %v", err)
	}
	requirePresent(t, env.tx.StageDir())
	// Simulate restoration having succeeded before a different step failed:
	// restore the backup by hand, then retry recover with default hooks.
	if err := os.Link(env.tx.backups[0].Backup, env.target); err != nil {
		t.Fatal(err)
	}
	linkFile = os.Link
	result, err := Recover(env.output, true, nil)
	if err != nil {
		t.Fatalf("retry Recover: %v", err)
	}
	if result.Recovered != 1 {
		t.Fatalf("Recovered = %d", result.Recovered)
	}
	requireBytes(t, env.target, "old")
	requireBytes(t, env.source, "new")
	requireAbsent(t, env.tx.StageDir())
	requireAbsent(t, filepath.Join(env.output, OrganizeLockName))
}

func TestRecoveryStoppedWorkerRollsBackDirectImagesAndOnlyActivePartial(t *testing.T) {
	root := t.TempDir()
	output := filepath.Join(root, "output")
	target := writeTestFile(t, filepath.Join(output, "cover.png"), []byte("old"))
	unrelated := writeTestFile(t, filepath.Join(output, ".javsp-image-0123456789abcdef0123456789abcdef.part"), []byte("other task"))
	tx, err := BeginOrganizationTransaction(output, "always")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.WithImagePartial(target, func(partial string) error {
		writeTestFile(t, partial, []byte("new"))
		return tx.PublishImage(partial, target)
	}); err != nil {
		t.Fatal(err)
	}
	active, err := tx.OpenImagePartial(filepath.Join(output, "still.png"))
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, active.Path(), []byte("incomplete"))
	if _, err := BeginOrganizationTransaction(output, "always"); err == nil || !strings.Contains(err.Error(), "目标目录正在整理或上次异常退出") {
		t.Fatalf("second transaction acquired active output lock: %v", err)
	}
	pidOther := os.Getpid() + 1
	result, err := Recover(output, true, &pidOther)
	if err != nil {
		t.Fatal(err)
	}
	if result.Recovered != 0 {
		t.Fatalf("Recovered with mismatched pid = %d", result.Recovered)
	}
	requireBytes(t, active.Path(), "incomplete")
	requireNoGuard(t, output)

	pidSelf := os.Getpid()
	result, err = Recover(output, true, &pidSelf)
	if err != nil {
		t.Fatal(err)
	}
	if result.Recovered != 1 {
		t.Fatalf("Recovered = %d", result.Recovered)
	}
	requireBytes(t, target, "old")
	requireAbsent(t, active.Path())
	requireAbsent(t, filepath.Join(output, "still.png"))
	requireBytes(t, unrelated, "other task")
	requireNoGuard(t, output)
	if err := active.Close(); err != nil {
		t.Fatal(err)
	}
	if err := tx.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestRecoveryExpectedPIDWithNoLockReturnsZeroWithoutGuard(t *testing.T) {
	env := abandonTransaction(t, StatePublishing)
	if err := os.Remove(filepath.Join(env.output, OrganizeLockName)); err != nil {
		t.Fatal(err)
	}
	pid := os.Getpid()
	result, err := Recover(env.output, true, &pid)
	if err != nil {
		t.Fatal(err)
	}
	if result.Recovered != 0 {
		t.Fatalf("Recovered = %d, want 0", result.Recovered)
	}
	requirePresent(t, env.tx.StageDir())
	requireNoGuard(t, env.output)
	requireAbsent(t, filepath.Join(env.output, OrganizeLockName))

	// Without expected_pid the abandoned transaction is recovered normally.
	result, err = Recover(env.output, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Recovered != 1 {
		t.Fatalf("Recovered = %d, want 1", result.Recovered)
	}
	requireBytes(t, env.target, "old")
	requireAbsent(t, env.tx.StageDir())
}

func TestRecoveryGuardLockMutex(t *testing.T) {
	env := abandonTransaction(t, StatePublishing)
	guard := writeTestFile(t, filepath.Join(env.output, RecoveryLockName), []byte("existing guard"))
	_, err := Recover(env.output, true, nil)
	if err == nil || !strings.Contains(err.Error(), "已有恢复操作或遗留恢复锁") {
		t.Fatalf("Recover error = %v", err)
	}
	var recovery *RecoveryRequiredError
	if !errors.As(err, &recovery) {
		t.Fatalf("error type = %T, want *RecoveryRequiredError", err)
	}
	requireBytes(t, guard, "existing guard")
	requireBytes(t, env.target, "new")
	requirePresent(t, env.tx.StageDir())
	if err := os.Remove(guard); err != nil {
		t.Fatal(err)
	}
	result, err := Recover(env.output, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Recovered != 1 {
		t.Fatalf("Recovered = %d", result.Recovered)
	}
	requireBytes(t, env.target, "old")
	requireNoGuard(t, env.output)
}

func TestRecoverySymlinkLockStopsRecovery(t *testing.T) {
	output := filepath.Join(t.TempDir(), "output")
	if err := os.MkdirAll(output, 0o777); err != nil {
		t.Fatal(err)
	}
	real := writeTestFile(t, filepath.Join(output, "real.lock"), []byte(`{"pid": 1}`))
	lock := filepath.Join(output, OrganizeLockName)
	if err := os.Symlink(real, lock); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	_, err := Recover(output, true, nil)
	if err == nil || !strings.Contains(err.Error(), "整理锁为符号链接，停止恢复") {
		t.Fatalf("Recover error = %v", err)
	}
	requireNoGuard(t, output)

	pid := 1
	result, err := Recover(output, true, &pid)
	if err != nil {
		t.Fatalf("expected_pid symlink lock should return 0: %v", err)
	}
	if result.Recovered != 0 {
		t.Fatalf("Recovered = %d", result.Recovered)
	}
	requireNoGuard(t, output)
	requirePresent(t, lock)
}

func TestInspectTransactionsAndMalformedJournal(t *testing.T) {
	env := abandonTransaction(t, StatePublishing)
	broken := filepath.Join(env.output, TransactionPrefix+"zzbroken")
	writeTestFile(t, filepath.Join(broken, JournalFileName), []byte("{not-json"))
	result, err := Inspect(env.output)
	if err != nil {
		t.Fatal(err)
	}
	if result.Output != env.tx.Output() || !result.Locked {
		t.Fatalf("inspect header = %+v", result)
	}
	if len(result.Transactions) != 2 {
		t.Fatalf("transactions = %+v", result.Transactions)
	}
	var foundGood, foundBroken bool
	for _, record := range result.Transactions {
		if filepath.Base(filepath.Dir(record.Journal)) == filepath.Base(env.tx.StageDir()) {
			foundGood = true
			if record.State != StatePublishing || record.Files != 1 || record.Error != "" {
				t.Fatalf("good record = %+v", record)
			}
		}
		if filepath.Base(filepath.Dir(record.Journal)) == TransactionPrefix+"zzbroken" {
			foundBroken = true
			if record.Error == "" || record.Journal != filepath.Join(broken, JournalFileName) {
				t.Fatalf("broken record = %+v", record)
			}
			raw, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(raw), `"error"`) || strings.Contains(string(raw), `"files"`) {
				t.Fatalf("broken record JSON = %s", raw)
			}
		}
	}
	if !foundGood || !foundBroken {
		t.Fatalf("records missing: good=%v broken=%v (%+v)", foundGood, foundBroken, result.Transactions)
	}
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"output"`) || !strings.Contains(string(raw), `"locked":true`) || !strings.Contains(string(raw), `"transactions"`) {
		t.Fatalf("inspect JSON = %s", raw)
	}
}

func TestInspectNonexistentOutputDoesNotCreateDirectory(t *testing.T) {
	root := t.TempDir()
	output := filepath.Join(root, "missing", "output")
	result, err := Inspect(output)
	if err != nil {
		t.Fatal(err)
	}
	if result.Output != output && filepath.Clean(result.Output) != filepath.Clean(output) {
		t.Fatalf("output = %q, want %q", result.Output, output)
	}
	if result.Locked || len(result.Transactions) != 0 || result.Transactions == nil {
		t.Fatalf("result = %+v", result)
	}
	requireAbsent(t, output)
}

func TestRecoveryValidationMatrix(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(t *testing.T, env *crashEnv, data map[string]any)
	}{
		{
			name: "version_mismatch",
			mutate: func(t *testing.T, env *crashEnv, data map[string]any) {
				data["version"] = 2
			},
		},
		{
			name: "output_mismatch",
			mutate: func(t *testing.T, env *crashEnv, data map[string]any) {
				data["output"] = filepath.Join(env.root, "other-output")
			},
		},
		{
			name: "missing_published_field",
			mutate: func(t *testing.T, env *crashEnv, data map[string]any) {
				delete(data, "published")
			},
		},
		{
			name: "published_path_outside",
			mutate: func(t *testing.T, env *crashEnv, data map[string]any) {
				data["published"].([]any)[0].(map[string]any)["path"] = filepath.Join(env.root, "escape.mp4")
			},
		},
		{
			name: "published_staged_prefix",
			mutate: func(t *testing.T, env *crashEnv, data map[string]any) {
				data["published"].([]any)[0].(map[string]any)["staged"] = filepath.Join(env.tx.StageDir(), "wrong-0")
			},
		},
		{
			name: "published_signature_short",
			mutate: func(t *testing.T, env *crashEnv, data map[string]any) {
				data["published"].([]any)[0].(map[string]any)["signature"] = []any{1, 2, 3}
			},
		},
		{
			name: "backup_path_outside",
			mutate: func(t *testing.T, env *crashEnv, data map[string]any) {
				data["backups"].([]any)[0].(map[string]any)["path"] = filepath.Join(env.root, "escape.mp4")
			},
		},
		{
			name: "backup_staged_prefix",
			mutate: func(t *testing.T, env *crashEnv, data map[string]any) {
				data["backups"].([]any)[0].(map[string]any)["backup"] = filepath.Join(env.tx.StageDir(), "wrong-0")
			},
		},
		{
			name: "operation_target_outside",
			mutate: func(t *testing.T, env *crashEnv, data map[string]any) {
				data["operations"].([]any)[0].(map[string]any)["target"] = filepath.Join(env.root, "escape.mp4")
			},
		},
		{
			name: "operation_source_relative",
			mutate: func(t *testing.T, env *crashEnv, data map[string]any) {
				data["operations"].([]any)[0].(map[string]any)["source"] = "relative.mp4"
			},
		},
		{
			name: "operation_signature_short",
			mutate: func(t *testing.T, env *crashEnv, data map[string]any) {
				data["operations"].([]any)[0].(map[string]any)["signature"] = []any{1}
			},
		},
		{
			name: "operation_staged_prefix",
			mutate: func(t *testing.T, env *crashEnv, data map[string]any) {
				data["operations"].([]any)[0].(map[string]any)["staged"] = filepath.Join(env.tx.StageDir(), "wrong-0")
			},
		},
		{
			name: "partial_outside",
			mutate: func(t *testing.T, env *crashEnv, data map[string]any) {
				data["partials"] = []any{filepath.Join(env.root, ".javsp-image-0123456789abcdef0123456789abcdef.part")}
			},
		},
		{
			name: "partial_bad_token",
			mutate: func(t *testing.T, env *crashEnv, data map[string]any) {
				data["partials"] = []any{filepath.Join(env.output, ".javsp-image-0123456789ABCDEF0123456789abcdef.part")}
			},
		},
		{
			name: "partial_bad_name",
			mutate: func(t *testing.T, env *crashEnv, data map[string]any) {
				data["partials"] = []any{filepath.Join(env.output, ".javsp-image-0123456789abcdef0123456789abcdef.tmp")}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := abandonTransaction(t, StatePublishing)
			journalPath := filepath.Join(env.tx.StageDir(), JournalFileName)
			data := readJSONMap(t, journalPath)
			tc.mutate(t, env, data)
			writeJSONMap(t, journalPath, data)
			_, err := Recover(env.output, true, nil)
			if err == nil {
				t.Fatal("Recover must reject malformed journal")
			}
			var recovery *RecoveryRequiredError
			if !errors.As(err, &recovery) {
				t.Fatalf("error type = %T, want *RecoveryRequiredError: %v", err, err)
			}
			if !strings.Contains(err.Error(), "恢复日志校验失败") {
				t.Fatalf("error = %v", err)
			}
			requireBytes(t, env.target, "new")
			requireBytes(t, env.source, "new")
			requirePresent(t, env.tx.StageDir())
			requirePresent(t, filepath.Join(env.output, OrganizeLockName))
			requireNoGuard(t, env.output)
		})
	}
}

func TestRecoveryAllJournalsValidatedBeforeWrites(t *testing.T) {
	env := abandonTransaction(t, StatePublishing)
	broken := filepath.Join(env.output, TransactionPrefix+"zzbroken")
	writeTestFile(t, filepath.Join(broken, JournalFileName), []byte("not json"))
	_, err := Recover(env.output, true, nil)
	if err == nil || !strings.Contains(err.Error(), "恢复日志校验失败") {
		t.Fatalf("Recover error = %v", err)
	}
	requireBytes(t, env.target, "new")
	requireBytes(t, env.source, "new")
	requirePresent(t, env.tx.StageDir())
	requirePresent(t, broken)
	requireNoGuard(t, env.output)

	if err := os.RemoveAll(broken); err != nil {
		t.Fatal(err)
	}
	result, err := Recover(env.output, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Recovered != 1 {
		t.Fatalf("Recovered = %d", result.Recovered)
	}
	requireBytes(t, env.target, "old")
	requireBytes(t, env.source, "new")
	requireAbsent(t, env.tx.StageDir())
}
