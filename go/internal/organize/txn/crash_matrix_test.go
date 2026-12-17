package txn

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type matrixCase struct {
	Name      string `json:"name"`
	State     string `json:"state"`
	Setup     string `json:"setup"`
	Expect    string `json:"expect"`
	Recovered int    `json:"recovered"`
}

type matrixFixture struct {
	env              *crashEnv
	source2          string
	target2          string
	trackedPartial   string
	unrelatedPartial string
	activePartial    string
	stillTarget      string
	fileInPlace      string
}

func newMatrixBase(t *testing.T, basename, sourceData string) (*crashEnv, *OrganizationTransaction) {
	t.Helper()
	root := t.TempDir()
	output := filepath.Join(root, "output")
	source := writeTestFile(t, filepath.Join(root, "incoming", basename+".mp4"), []byte(sourceData))
	target := writeTestFile(t, filepath.Join(output, basename+".mp4"), []byte("old"))
	tx, err := BeginOrganizationTransaction(output, "always")
	if err != nil {
		t.Fatal(err)
	}
	return &crashEnv{root: root, output: output, source: source, target: target, tx: tx}, tx
}

func buildMatrixFixture(t *testing.T, tc matrixCase) *matrixFixture {
	t.Helper()
	state := tc.State
	switch tc.Setup {
	case "staging_empty":
		env, tx := newMatrixBase(t, "TEST-001", "new")
		tx.state = state
		if err := tx.journal(); err != nil {
			t.Fatal(err)
		}
		return &matrixFixture{env: env}
	case "preparing_staged":
		env, tx := newMatrixBase(t, "TEST-002", "new")
		if err := tx.AddVideo(env.source, env.target, false, nil); err != nil {
			t.Fatal(err)
		}
		if err := tx.prepare(0); err != nil {
			t.Fatal(err)
		}
		tx.state = state
		if err := tx.journal(); err != nil {
			t.Fatal(err)
		}
		return &matrixFixture{env: env}
	case "partial_only":
		env, tx := newMatrixBase(t, "TEST-003", "new")
		handle, err := tx.OpenImagePartial(filepath.Join(env.output, "cover.png"))
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, handle.Path(), []byte("incomplete"))
		unrelated := writeTestFile(t, filepath.Join(env.output, ".javsp-image-0123456789abcdef0123456789abcdef.part"), []byte("other task"))
		tx.state = state
		if err := tx.journal(); err != nil {
			t.Fatal(err)
		}
		return &matrixFixture{env: env, trackedPartial: handle.Path(), unrelatedPartial: unrelated}
	case "publishing_backup_only":
		env, tx := newMatrixBase(t, "TEST-004", "new")
		if err := tx.AddVideo(env.source, env.target, false, []string{env.target}); err != nil {
			t.Fatal(err)
		}
		if err := tx.prepare(0); err != nil {
			t.Fatal(err)
		}
		if err := tx.backup(tx.operations[0].Conflicts[0], false); err != nil {
			t.Fatal(err)
		}
		tx.state = state
		if err := tx.journal(); err != nil {
			t.Fatal(err)
		}
		return &matrixFixture{env: env}
	case "publishing_published":
		return &matrixFixture{env: abandonTransaction(t, state)}
	case "publishing_two_published":
		root := t.TempDir()
		output := filepath.Join(root, "output")
		source1 := writeTestFile(t, filepath.Join(root, "incoming", "TEST-006-1.mp4"), []byte("new a"))
		source2 := writeTestFile(t, filepath.Join(root, "incoming", "TEST-006-2.mp4"), []byte("new b"))
		target1 := writeTestFile(t, filepath.Join(output, "TEST-006-CD1.mp4"), []byte("old a"))
		target2 := writeTestFile(t, filepath.Join(output, "TEST-006-CD2.mp4"), []byte("old b"))
		tx, err := BeginOrganizationTransaction(output, "always")
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.AddVideo(source1, target1, false, []string{target1}); err != nil {
			t.Fatal(err)
		}
		if err := tx.AddVideo(source2, target2, false, []string{target2}); err != nil {
			t.Fatal(err)
		}
		for i := range tx.operations {
			if err := tx.prepare(i); err != nil {
				t.Fatal(err)
			}
			op := &tx.operations[i]
			if err := tx.backup(op.Conflicts[0], false); err != nil {
				t.Fatal(err)
			}
			sig, err := Signature(op.Staged)
			if err != nil {
				t.Fatal(err)
			}
			entry := Published{Path: op.Target, Staged: op.Staged, Signature: sig}
			tx.published = append(tx.published, entry)
			if err := os.Link(entry.Staged, op.Target); err != nil {
				t.Fatal(err)
			}
		}
		tx.state = state
		if err := tx.journal(); err != nil {
			t.Fatal(err)
		}
		env := &crashEnv{root: root, output: output, source: source1, target: target1, tx: tx}
		return &matrixFixture{env: env, source2: source2, target2: target2}
	case "publishing_external":
		env := abandonTransaction(t, state)
		if err := os.Remove(env.target); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, env.target, []byte("other writer"))
		return &matrixFixture{env: env}
	case "publishing_missing_backup":
		env := abandonTransaction(t, state)
		if err := os.Remove(env.tx.backups[0].Backup); err != nil {
			t.Fatal(err)
		}
		return &matrixFixture{env: env}
	case "publishing_changed_backup":
		env := abandonTransaction(t, state)
		if err := os.WriteFile(env.tx.backups[0].Backup, []byte("tampered"), 0o644); err != nil {
			t.Fatal(err)
		}
		return &matrixFixture{env: env}
	case "publishing_active_partial":
		root := t.TempDir()
		output := filepath.Join(root, "output")
		source := writeTestFile(t, filepath.Join(root, "incoming", "TEST-009.mp4"), []byte("new"))
		target := writeTestFile(t, filepath.Join(output, "cover.png"), []byte("old"))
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
		unrelated := writeTestFile(t, filepath.Join(output, ".javsp-image-0123456789abcdef0123456789abcdef.part"), []byte("other task"))
		active, err := tx.OpenImagePartial(filepath.Join(output, "still.png"))
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, active.Path(), []byte("incomplete"))
		tx.state = state
		if err := tx.journal(); err != nil {
			t.Fatal(err)
		}
		env := &crashEnv{root: root, output: output, source: source, target: target, tx: tx}
		return &matrixFixture{
			env:              env,
			unrelatedPartial: unrelated,
			activePartial:    active.Path(),
			stillTarget:      filepath.Join(output, "still.png"),
		}
	case "committed":
		return &matrixFixture{env: abandonTransaction(t, state)}
	case "committed_hardlink":
		env, tx := newMatrixBase(t, "TEST-010", "new")
		if err := os.Remove(env.target); err != nil {
			t.Fatal(err)
		}
		if err := tx.AddVideo(env.source, env.target, true, nil); err != nil {
			t.Fatal(err)
		}
		if err := tx.prepare(0); err != nil {
			t.Fatal(err)
		}
		op := &tx.operations[0]
		sig, err := Signature(op.Staged)
		if err != nil {
			t.Fatal(err)
		}
		entry := Published{Path: op.Target, Staged: op.Staged, Signature: sig}
		tx.published = append(tx.published, entry)
		if err := os.Link(entry.Staged, op.Target); err != nil {
			t.Fatal(err)
		}
		tx.state = state
		if err := tx.journal(); err != nil {
			t.Fatal(err)
		}
		return &matrixFixture{env: env}
	case "committed_same":
		root := t.TempDir()
		output := filepath.Join(root, "output")
		file := writeTestFile(t, filepath.Join(output, "TEST-011.mp4"), []byte("in-place"))
		tx, err := BeginOrganizationTransaction(output, "never")
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.AddVideo(file, file, false, nil); err != nil {
			t.Fatal(err)
		}
		tx.state = state
		if err := tx.journal(); err != nil {
			t.Fatal(err)
		}
		env := &crashEnv{root: root, output: output, source: file, target: file, tx: tx}
		return &matrixFixture{env: env, fileInPlace: file}
	case "committed_tampered":
		env := abandonCopiedTransaction(t, state)
		if err := os.WriteFile(env.target, []byte("corrupt"), 0o644); err != nil {
			t.Fatal(err)
		}
		return &matrixFixture{env: env}
	case "committed_missing_output":
		env := abandonCopiedTransaction(t, state)
		if err := os.Remove(env.target); err != nil {
			t.Fatal(err)
		}
		return &matrixFixture{env: env}
	case "committed_source_changed":
		env := abandonCopiedTransaction(t, state)
		if err := os.WriteFile(env.source, []byte("changed-and-longer"), 0o644); err != nil {
			t.Fatal(err)
		}
		return &matrixFixture{env: env}
	case "rolled_back_restored":
		env := abandonTransaction(t, StatePublishing)
		if err := os.Remove(env.target); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(env.tx.backups[0].Backup, env.target); err != nil {
			t.Fatal(err)
		}
		env.tx.state = state
		if err := env.tx.journal(); err != nil {
			t.Fatal(err)
		}
		return &matrixFixture{env: env}
	case "image_committed":
		root := t.TempDir()
		output := filepath.Join(root, "output")
		source := writeTestFile(t, filepath.Join(root, "incoming", "TEST-012.mp4"), []byte("new"))
		target := writeTestFile(t, filepath.Join(output, "cover.png"), []byte("old"))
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
		unrelated := writeTestFile(t, filepath.Join(output, ".javsp-image-0123456789abcdef0123456789abcdef.part"), []byte("other task"))
		tx.state = state
		if err := tx.journal(); err != nil {
			t.Fatal(err)
		}
		env := &crashEnv{root: root, output: output, source: source, target: target, tx: tx}
		return &matrixFixture{env: env, unrelatedPartial: unrelated}
	case "image_uncommitted":
		root := t.TempDir()
		output := filepath.Join(root, "output")
		source := writeTestFile(t, filepath.Join(root, "incoming", "TEST-013.mp4"), []byte("new"))
		target := writeTestFile(t, filepath.Join(output, "cover.png"), []byte("old"))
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
		unrelated := writeTestFile(t, filepath.Join(output, ".javsp-image-0123456789abcdef0123456789abcdef.part"), []byte("other task"))
		tx.state = state
		if err := tx.journal(); err != nil {
			t.Fatal(err)
		}
		env := &crashEnv{root: root, output: output, source: source, target: target, tx: tx}
		return &matrixFixture{env: env, unrelatedPartial: unrelated}
	default:
		t.Fatalf("unknown setup %q", tc.Setup)
		return nil
	}
}

func TestCrashRecoveryMatrix(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "crash_matrix.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []matrixCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) < 20 {
		t.Fatalf("crash matrix has only %d cases", len(cases))
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			fixture := buildMatrixFixture(t, tc)
			env := fixture.env
			result, err := Recover(env.output, true, nil)
			blocked := strings.HasPrefix(tc.Expect, "blocked_")
			if blocked {
				if err == nil {
					t.Fatal("Recover must fail")
				}
				var recovery *RecoveryRequiredError
				if !errors.As(err, &recovery) {
					t.Fatalf("error type = %T, want *RecoveryRequiredError: %v", err, err)
				}
				requirePresent(t, env.tx.StageDir())
				requirePresent(t, filepath.Join(env.output, OrganizeLockName))
				requireNoGuard(t, env.output)
				switch tc.Expect {
				case "blocked_target_other":
					if !strings.Contains(err.Error(), "目标不是此事务发布的文件") {
						t.Fatalf("error = %v", err)
					}
					requireBytes(t, env.target, "other writer")
					requireBytes(t, env.source, "new")
				case "blocked_missing_backup":
					if !strings.Contains(err.Error(), "原文件备份缺失") {
						t.Fatalf("error = %v", err)
					}
					requireBytes(t, env.source, "new")
				case "blocked_changed_backup":
					if !strings.Contains(err.Error(), "原文件备份已变化") {
						t.Fatalf("error = %v", err)
					}
					requireBytes(t, env.source, "new")
				case "blocked_committed_tampered":
					if !strings.Contains(err.Error(), "已提交目标被替换或内容属性已变化") {
						t.Fatalf("error = %v", err)
					}
					requireBytes(t, env.source, "new")
					requireBytes(t, env.target, "corrupt")
				case "blocked_committed_missing_output":
					requireAbsent(t, env.target)
					requireBytes(t, env.source, "new")
				case "blocked_committed_source_changed":
					if !strings.Contains(err.Error(), "源文件被更改，保留原文件") {
						t.Fatalf("error = %v", err)
					}
					requireBytes(t, env.source, "changed-and-longer")
					requireBytes(t, env.target, "new")
				default:
					t.Fatalf("unknown blocked expectation %q", tc.Expect)
				}
				return
			}
			if err != nil {
				t.Fatalf("Recover: %v", err)
			}
			if result.Recovered != tc.Recovered {
				t.Fatalf("Recovered = %d, want %d", result.Recovered, tc.Recovered)
			}
			requireAbsent(t, env.tx.StageDir())
			requireAbsent(t, filepath.Join(env.output, OrganizeLockName))
			requireNoGuard(t, env.output)
			switch tc.Expect {
			case "staging_cleanup":
				requireBytes(t, env.target, "old")
				requireBytes(t, env.source, "new")
			case "partial_cleanup":
				requireAbsent(t, fixture.trackedPartial)
				requireBytes(t, fixture.unrelatedPartial, "other task")
				requireBytes(t, env.target, "old")
				requireBytes(t, env.source, "new")
			case "restore_old":
				requireBytes(t, env.target, "old")
				requireBytes(t, env.source, "new")
			case "two_restore_old":
				requireBytes(t, env.target, "old a")
				requireBytes(t, env.source, "new a")
				requireBytes(t, fixture.target2, "old b")
				requireBytes(t, fixture.source2, "new b")
			case "image_restore_old":
				requireBytes(t, env.target, "old")
				requireAbsent(t, fixture.activePartial)
				requireAbsent(t, fixture.stillTarget)
				requireBytes(t, fixture.unrelatedPartial, "other task")
				requireBytes(t, env.source, "new")
			case "committed_cleanup":
				requireBytes(t, env.target, "new")
				requireAbsent(t, env.source)
			case "committed_hardlink":
				requireBytes(t, env.target, "new")
				requireBytes(t, env.source, "new")
				same, err := sameFile(env.source, env.target)
				if err != nil || !same {
					t.Fatalf("hardlink lost: same=%v err=%v", same, err)
				}
			case "committed_same":
				requireBytes(t, fixture.fileInPlace, "in-place")
			case "image_cleanup":
				requireBytes(t, env.target, "new")
				requireBytes(t, fixture.unrelatedPartial, "other task")
				requireBytes(t, env.source, "new")
			default:
				t.Fatalf("unknown expectation %q", tc.Expect)
			}
		})
	}
}
