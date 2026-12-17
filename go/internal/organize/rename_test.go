package organize

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func withLinkFile(t *testing.T, fn func(oldname, newname string) error) {
	t.Helper()
	original := linkFile
	linkFile = fn
	t.Cleanup(func() { linkFile = original })
}

func TestRenameFilesSingleAndHardlink(t *testing.T) {
	t.Run("move", func(t *testing.T) {
		root := t.TempDir()
		output := filepath.Join(root, "output")
		source := writeFile(t, filepath.Join(root, "incoming", "TEST-001.mp4"), []byte("new-video"))
		target := filepath.Join(output, "TEST-001.mp4")
		movie := &Movie{Files: []string{source}, Basename: "TEST-001", SaveDir: output}
		if err := movie.RenameFiles(false, "never"); err != nil {
			t.Fatal(err)
		}
		requireFileBytes(t, target, "new-video")
		requireFileAbsent(t, source)
		requireFileAbsent(t, filepath.Join(output, OrganizeLockName))
		if names := transactionEntries(t, output); len(names) != 0 {
			t.Fatalf("leftover transaction dirs: %v", names)
		}
		if len(movie.NewPaths) != 1 || movie.NewPaths[0] != target {
			t.Fatalf("NewPaths = %v", movie.NewPaths)
		}
		if movie.OrganizationPreexisting == nil || *movie.OrganizationPreexisting {
			t.Fatalf("lock must not count as preexisting output: %v", movie.OrganizationPreexisting)
		}
	})

	t.Run("hardlink", func(t *testing.T) {
		root := t.TempDir()
		output := filepath.Join(root, "output")
		source := writeFile(t, filepath.Join(root, "incoming", "TEST-001.mp4"), []byte("new-video"))
		target := filepath.Join(output, "TEST-001.mp4")
		movie := &Movie{Files: []string{source}, Basename: "TEST-001", SaveDir: output}
		if err := movie.RenameFiles(true, "never"); err != nil {
			t.Fatal(err)
		}
		requireFileBytes(t, target, "new-video")
		requireFileBytes(t, source, "new-video")
		if !sameFilePaths(source, target) {
			t.Fatal("hardlink target must share inode with source")
		}
		requireFileAbsent(t, filepath.Join(output, OrganizeLockName))
		if names := transactionEntries(t, output); len(names) != 0 {
			t.Fatalf("leftover transaction dirs: %v", names)
		}
	})
}

func TestRenameFilesMultipartNumbering(t *testing.T) {
	t.Run("auto_parts_preserve_extensions", func(t *testing.T) {
		root := t.TempDir()
		output := filepath.Join(root, "output")
		first := writeFile(t, filepath.Join(root, "incoming", "TEST-002-1.mp4"), []byte("part-one"))
		second := writeFile(t, filepath.Join(root, "incoming", "TEST-002-2.mkv"), []byte("part-two"))
		movie := &Movie{Files: []string{first, second}, Basename: "TEST-002", SaveDir: output}
		if err := movie.RenameFiles(false, "never"); err != nil {
			t.Fatal(err)
		}
		want1 := filepath.Join(output, "TEST-002-CD1.mp4")
		want2 := filepath.Join(output, "TEST-002-CD2.mkv")
		requireFileBytes(t, want1, "part-one")
		requireFileBytes(t, want2, "part-two")
		requireFileAbsent(t, first)
		requireFileAbsent(t, second)
		if len(movie.NewPaths) != 2 || movie.NewPaths[0] != want1 || movie.NewPaths[1] != want2 {
			t.Fatalf("NewPaths = %v", movie.NewPaths)
		}
	})

	t.Run("explicit_parts_and_retry_number", func(t *testing.T) {
		root := t.TempDir()
		output := filepath.Join(root, "output")
		files := []string{
			writeFile(t, filepath.Join(root, "in", "a.mp4"), []byte("a")),
			writeFile(t, filepath.Join(root, "in", "b.mp4"), []byte("b")),
			writeFile(t, filepath.Join(root, "in", "c.mkv"), []byte("c")),
		}
		movie := &Movie{Files: files, Basename: "TEST-003", PartNumbers: []int{2, 3, 4}, SaveDir: output}
		if err := movie.RenameFiles(false, "never"); err != nil {
			t.Fatal(err)
		}
		for i, name := range []string{"TEST-003-CD2.mp4", "TEST-003-CD3.mp4", "TEST-003-CD4.mkv"} {
			requireFileBytes(t, filepath.Join(output, name), string([]byte{"abc"[i]}))
		}
	})

	t.Run("single_remaining_part_keeps_number_and_sibling", func(t *testing.T) {
		root := t.TempDir()
		output := filepath.Join(root, "output")
		existing := writeFile(t, filepath.Join(output, "TEST-004-CD2.mp4"), []byte("existing"))
		source := writeFile(t, filepath.Join(root, "incoming", "TEST-004-1.mp4"), []byte("part-one"))
		movie := &Movie{Files: []string{source}, Basename: "TEST-004", PartNumbers: []int{1}, SaveDir: output}
		if err := movie.RenameFiles(false, "never"); err != nil {
			t.Fatal(err)
		}
		requireFileBytes(t, filepath.Join(output, "TEST-004-CD1.mp4"), "part-one")
		requireFileBytes(t, existing, "existing")
		requireFileAbsent(t, source)
	})
}

func TestRenameFilesCollisionCheckedBeforeAnyMove(t *testing.T) {
	root := t.TempDir()
	output := filepath.Join(root, "output")
	first := writeFile(t, filepath.Join(root, "incoming", "TEST-005-1.mp4"), []byte("one"))
	second := writeFile(t, filepath.Join(root, "incoming", "TEST-005-2.mp4"), []byte("two"))
	existing := writeFile(t, filepath.Join(output, "TEST-005-CD2.mp4"), []byte("existing"))
	movie := &Movie{Files: []string{first, second}, Basename: "TEST-005", SaveDir: output}
	if err := movie.RenameFiles(false, "never"); err != nil {
		t.Fatal(err)
	}
	requireFileBytes(t, first, "one")
	requireFileBytes(t, second, "two")
	requireFileBytes(t, existing, "existing")
	requireFileAbsent(t, filepath.Join(output, "TEST-005-CD1.mp4"))
	if len(movie.NewPaths) != 2 {
		t.Fatalf("NewPaths = %v", movie.NewPaths)
	}
}

func TestRenameFilesExistingPolicies(t *testing.T) {
	type testCase struct {
		policy   string
		size     int
		newer    bool
		replaced bool
	}
	cases := []testCase{
		{"never", 5, true, false},
		{"always", 40, false, true},
		{"larger", 5, false, true},
		{"larger", 40, true, false},
		{"larger", 20, true, false},
		{"newer", 40, true, true},
		{"newer", 5, false, false},
	}
	oldContent := strings.Repeat("o", 40)
	newContent := strings.Repeat("n", 20)
	for _, tc := range cases {
		name := tc.policy
		if tc.replaced {
			name += "_replace"
		} else {
			name += "_keep"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			output := filepath.Join(root, "output")
			source := writeFile(t, filepath.Join(root, "incoming", "TEST-006.mp4"), []byte(newContent))
			target := writeFile(t, filepath.Join(output, "TEST-006.mp4"), []byte(oldContent[:tc.size]))
			if err := os.Chtimes(source, time.Unix(200, 0), time.Unix(200, 0)); err != nil {
				t.Fatal(err)
			}
			existingTime := int64(300)
			if tc.newer {
				existingTime = 100
			}
			if err := os.Chtimes(target, time.Unix(existingTime, 0), time.Unix(existingTime, 0)); err != nil {
				t.Fatal(err)
			}
			movie := &Movie{Files: []string{source}, Basename: "TEST-006", SaveDir: output}
			if err := movie.RenameFiles(false, tc.policy); err != nil {
				t.Fatal(err)
			}
			if tc.replaced {
				requireFileBytes(t, target, newContent)
				requireFileAbsent(t, source)
				if len(movie.NewPaths) != 1 || movie.NewPaths[0] != target {
					t.Fatalf("NewPaths = %v", movie.NewPaths)
				}
			} else {
				requireFileBytes(t, target, oldContent[:tc.size])
				requireFileBytes(t, source, newContent)
				if len(movie.NewPaths) != 1 || movie.NewPaths[0] != target {
					t.Fatalf("skip NewPaths = %v", movie.NewPaths)
				}
			}
			requireFileAbsent(t, filepath.Join(output, OrganizeLockName))
			if names := transactionEntries(t, output); len(names) != 0 {
				t.Fatalf("leftover transaction dirs: %v", names)
			}
		})
	}
}

func TestRenameFilesAlternateExtensionReplacedAndPolicy(t *testing.T) {
	root := t.TempDir()
	output := filepath.Join(root, "output")
	source := writeFile(t, filepath.Join(root, "incoming", "TEST-007.mp4"), []byte(strings.Repeat("n", 20)))
	old := writeFile(t, filepath.Join(output, "TEST-007.mkv"), []byte(strings.Repeat("o", 40)))
	movie := &Movie{Files: []string{source}, Basename: "TEST-007", SaveDir: output}
	if err := movie.RenameFiles(false, "larger"); err != nil {
		t.Fatal(err)
	}
	requireFileBytes(t, old, strings.Repeat("o", 40))
	requireFileBytes(t, source, strings.Repeat("n", 20))
	requireFileAbsent(t, filepath.Join(output, "TEST-007.mp4"))

	if err := movie.RenameFiles(false, "always"); err != nil {
		t.Fatal(err)
	}
	requireFileAbsent(t, old)
	requireFileAbsent(t, source)
	requireFileBytes(t, filepath.Join(output, "TEST-007.mp4"), strings.Repeat("n", 20))
	if names := transactionEntries(t, output); len(names) != 0 {
		t.Fatalf("leftover transaction dirs: %v", names)
	}
}

func TestRenameFilesRollbackOnPublishFailure(t *testing.T) {
	root := t.TempDir()
	output := filepath.Join(root, "output")
	first := writeFile(t, filepath.Join(root, "incoming", "TEST-008-1.mp4"), []byte("new-one"))
	second := writeFile(t, filepath.Join(root, "incoming", "TEST-008-2.mp4"), []byte("new-two"))
	target1 := filepath.Join(output, "TEST-008-CD1.mp4")
	target2 := filepath.Join(output, "TEST-008-CD2.mp4")
	oldMkv := writeFile(t, filepath.Join(output, "TEST-008-CD1.mkv"), []byte("old-mkv"))
	writeFile(t, target1, []byte("old-one"))
	writeFile(t, target2, []byte("old-two"))

	withLinkFile(t, func(oldname, newname string) error {
		if filepath.Clean(newname) == filepath.Clean(target2) && strings.HasPrefix(filepath.Base(oldname), "publish-") {
			return errors.New("simulated failure")
		}
		return os.Link(oldname, newname)
	})
	movie := &Movie{Files: []string{first, second}, Basename: "TEST-008", SaveDir: output}
	err := movie.RenameFiles(false, "always")
	if err == nil || !strings.Contains(err.Error(), "simulated failure") {
		t.Fatalf("RenameFiles error = %v", err)
	}
	var recovery *RecoveryRequiredError
	if errors.As(err, &recovery) {
		t.Fatalf("successful in-process rollback must not require recovery: %v", err)
	}
	requireFileBytes(t, first, "new-one")
	requireFileBytes(t, second, "new-two")
	requireFileBytes(t, target1, "old-one")
	requireFileBytes(t, target2, "old-two")
	requireFileBytes(t, oldMkv, "old-mkv")
	requireFileAbsent(t, filepath.Join(output, OrganizeLockName))
	if names := transactionEntries(t, output); len(names) != 0 {
		t.Fatalf("leftover transaction dirs: %v", names)
	}
}

func TestRenameFilesCrossDeviceCopyFallback(t *testing.T) {
	t.Run("move_copies_and_retires_source", func(t *testing.T) {
		root := t.TempDir()
		output := filepath.Join(root, "output")
		source := writeFile(t, filepath.Join(root, "incoming", "TEST-009.mp4"), []byte("cross-device-content"))
		withLinkFile(t, func(oldname, newname string) error {
			if filepath.Clean(oldname) == filepath.Clean(source) && strings.HasPrefix(filepath.Base(newname), "publish-") {
				return &os.LinkError{Op: "link", Old: oldname, New: newname, Err: syscall.EXDEV}
			}
			return os.Link(oldname, newname)
		})
		movie := &Movie{Files: []string{source}, Basename: "TEST-009", SaveDir: output}
		if err := movie.RenameFiles(false, "never"); err != nil {
			t.Fatal(err)
		}
		requireFileBytes(t, filepath.Join(output, "TEST-009.mp4"), "cross-device-content")
		requireFileAbsent(t, source)
		if names := transactionEntries(t, output); len(names) != 0 {
			t.Fatalf("leftover transaction dirs: %v", names)
		}
	})

	t.Run("hardlink_cross_device_fails_without_publish", func(t *testing.T) {
		root := t.TempDir()
		output := filepath.Join(root, "output")
		source := writeFile(t, filepath.Join(root, "incoming", "TEST-009.mp4"), []byte("cross-device-content"))
		withLinkFile(t, func(oldname, newname string) error {
			if filepath.Clean(oldname) == filepath.Clean(source) && strings.HasPrefix(filepath.Base(newname), "publish-") {
				return &os.LinkError{Op: "link", Old: oldname, New: newname, Err: syscall.EXDEV}
			}
			return os.Link(oldname, newname)
		})
		movie := &Movie{Files: []string{source}, Basename: "TEST-009", SaveDir: output}
		if err := movie.RenameFiles(true, "never"); err == nil {
			t.Fatal("hardlink cross-device must fail")
		}
		requireFileBytes(t, source, "cross-device-content")
		requireFileAbsent(t, filepath.Join(output, "TEST-009.mp4"))
		if names := transactionEntries(t, output); len(names) != 0 {
			t.Fatalf("leftover transaction dirs: %v", names)
		}
	})
}

func TestRenameFilesRejectsDuplicateAndUnsafeTargets(t *testing.T) {
	t.Run("duplicate_target", func(t *testing.T) {
		root := t.TempDir()
		output := filepath.Join(root, "output")
		first := writeFile(t, filepath.Join(root, "in", "a.mp4"), []byte("a"))
		second := writeFile(t, filepath.Join(root, "in", "b.mp4"), []byte("b"))
		movie := &Movie{Files: []string{first, second}, Basename: "TEST-010", PartNumbers: []int{1, 1}, SaveDir: output}
		if err := movie.RenameFiles(false, "never"); err == nil || !strings.Contains(err.Error(), "多个文件使用相同整理目标") {
			t.Fatalf("error = %v", err)
		}
		requireFileBytes(t, first, "a")
		requireFileBytes(t, second, "b")
		requireFileAbsent(t, filepath.Join(output, "TEST-010-CD1.mp4"))
		requireFileAbsent(t, filepath.Join(output, OrganizeLockName))
	})

	t.Run("outside_output", func(t *testing.T) {
		root := t.TempDir()
		output := filepath.Join(root, "output")
		source := writeFile(t, filepath.Join(root, "in", "a.mp4"), []byte("a"))
		movie := &Movie{Files: []string{source}, Basename: filepath.Join("..", "escape"), SaveDir: output}
		if err := movie.RenameFiles(false, "never"); err == nil || !strings.Contains(err.Error(), "整理目标超出输出目录") {
			t.Fatalf("error = %v", err)
		}
		requireFileBytes(t, source, "a")
		requireFileAbsent(t, filepath.Join(root, "escape.mp4"))
		requireFileAbsent(t, filepath.Join(output, OrganizeLockName))
	})

	t.Run("missing_source", func(t *testing.T) {
		root := t.TempDir()
		output := filepath.Join(root, "output")
		source := filepath.Join(root, "in", "missing.mp4")
		movie := &Movie{Files: []string{source}, Basename: "TEST-011", SaveDir: output}
		if err := movie.RenameFiles(false, "never"); err == nil || !strings.Contains(err.Error(), "源文件不存在") {
			t.Fatalf("error = %v", err)
		}
		requireFileAbsent(t, filepath.Join(output, "TEST-011.mp4"))
		requireFileAbsent(t, filepath.Join(output, OrganizeLockName))
	})
}

func TestRenameFilesSourceChangedDuringStaging(t *testing.T) {
	root := t.TempDir()
	output := filepath.Join(root, "output")
	source := writeFile(t, filepath.Join(root, "incoming", "TEST-012.mp4"), []byte("original"))
	withLinkFile(t, func(oldname, newname string) error {
		if filepath.Clean(oldname) == filepath.Clean(source) && strings.HasPrefix(filepath.Base(newname), "publish-") {
			if err := os.WriteFile(source, []byte("changed-and-longer"), 0o644); err != nil {
				return err
			}
		}
		return os.Link(oldname, newname)
	})
	movie := &Movie{Files: []string{source}, Basename: "TEST-012", SaveDir: output}
	err := movie.RenameFiles(false, "never")
	if err == nil || !strings.Contains(err.Error(), "源文件在整理期间已变化") {
		t.Fatalf("error = %v", err)
	}
	requireFileBytes(t, source, "changed-and-longer")
	requireFileAbsent(t, filepath.Join(output, "TEST-012.mp4"))
	requireFileAbsent(t, filepath.Join(output, OrganizeLockName))
	if names := transactionEntries(t, output); len(names) != 0 {
		t.Fatalf("leftover transaction dirs: %v", names)
	}
}

func TestRenameFilesSamefileNoOp(t *testing.T) {
	root := t.TempDir()
	output := filepath.Join(root, "output")
	source := writeFile(t, filepath.Join(output, "TEST-013.mp4"), []byte("in-place"))
	movie := &Movie{Files: []string{source}, Basename: "TEST-013", SaveDir: output}
	if err := movie.RenameFiles(false, "never"); err != nil {
		t.Fatal(err)
	}
	requireFileBytes(t, source, "in-place")
	if len(movie.NewPaths) != 1 || movie.NewPaths[0] != source {
		t.Fatalf("NewPaths = %v", movie.NewPaths)
	}
	requireFileAbsent(t, filepath.Join(output, OrganizeLockName))
	if names := transactionEntries(t, output); len(names) != 0 {
		t.Fatalf("leftover transaction dirs: %v", names)
	}
}
