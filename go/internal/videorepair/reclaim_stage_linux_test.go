//go:build linux

package videorepair

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// stageLauncher fakes the three fixed tools of build(): extract writes
// raw.h264, mkvmerge writes --output rebuilt.mkv, remux writes candidate.part.
type stageLauncher struct {
	Launcher
	t        *testing.T
	steps    int
	onStart  func(step int, spec ExecSpec)
	failStep int
	failCode int
	partial  bool
}

func (l *stageLauncher) Start(_ context.Context, spec ExecSpec) (*ExecProc, error) {
	l.steps++
	step := l.steps
	if l.onStart != nil {
		l.onStart(step, spec)
	}
	out := ""
	switch {
	case spec.Tool == "mkvmerge":
		for i := 0; i+1 < len(spec.Args); i++ {
			if spec.Args[i] == "--output" {
				out = spec.Args[i+1]
				break
			}
		}
	case spec.Tool == "ffmpeg" && len(spec.Args) > 0:
		out = spec.Args[len(spec.Args)-1]
	}
	if out == "" {
		l.t.Fatalf("unexpected tool invocation: %s %v", spec.Tool, spec.Args)
		return nil, errors.New("unexpected tool invocation")
	}
	if l.failStep == step {
		if l.partial {
			if err := os.WriteFile(filepath.Join(spec.Dir, out), []byte("partial-"+out), 0o600); err != nil {
				return nil, err
			}
		}
		code := l.failCode
		if code == 0 {
			code = 2
		}
		return &ExecProc{wait: func() error { return &exitCodeError{code: code} }}, nil
	}
	if err := os.WriteFile(filepath.Join(spec.Dir, out), []byte("stage-"+out), 0o600); err != nil {
		return nil, err
	}
	return &ExecProc{wait: func() error { return nil }}, nil
}

func (l *stageLauncher) Capabilities(Policy) ResourceCapabilities { return ResourceCapabilities{} }
func (l *stageLauncher) Close()                                   {}

type adviceBook struct {
	t      *testing.T
	counts map[uint64]int
	calls  int
}

func (b *adviceBook) advise(fd int) error {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		b.t.Errorf("advice on closed or invalid fd: %v", err)
		return unix.EBADF
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		b.t.Errorf("advice on non-regular fd mode=%o", st.Mode)
		return unix.EINVAL
	}
	b.calls++
	b.counts[st.Ino]++
	return nil
}

func (b *adviceBook) count(ino uint64) int { return b.counts[ino] }

func stageWorkRoot(t *testing.T, advise func(int) error) (string, fsOps, *adviceBook) {
	t.Helper()
	root := t.TempDir()
	rootFD, err := unix.Open(root, unix.O_DIRECTORY|unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(rootFD) })
	if advise == nil {
		book := &adviceBook{t: t, counts: map[uint64]int{}}
		return root, linuxOpsWithAdvice(root, rootFD, book.advise), book
	}
	return root, linuxOpsWithAdvice(root, rootFD, advise), nil
}

func sha256Text(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// TestLinuxReclaimStages pins the per-stage order: raw.h264 is advised and
// unlinked right after mkvmerge produced rebuilt.mkv; rebuilt.mkv is advised
// and unlinked right after remux produced candidate.part; the locked source fd
// is advised after the backup hash read while flock/identity checks remain
// valid; backup and candidate pages are dropped after their digest/verification
// without unlinking either file before the atomic replacement.
func TestLinuxReclaimStages(t *testing.T) {
	root, ops, book := stageWorkRoot(t, nil)
	original := []byte("original-media-bytes")
	path := filepath.Join(root, "test.mp4")
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	src, err := ops.resolve("test.mp4", nil)
	if err != nil {
		t.Fatal(err)
	}
	srcReleased := false
	defer func() {
		if !srcReleased {
			ops.release(src)
		}
	}()
	work, err := ops.createWorkDir(src, "j_stage")
	if err != nil {
		t.Fatal(err)
	}
	workClosed := false
	defer func() {
		if !workClosed {
			ops.closeWorkDir(work)
		}
	}()
	exists := func(name string) bool {
		_, err := os.Lstat(filepath.Join(work.Path, name))
		return err == nil
	}

	launcher := &stageLauncher{t: t}
	launcher.onStart = func(step int, _ ExecSpec) {
		switch step {
		case 1:
			if exists("raw.h264") || exists("rebuilt.mkv") || exists("candidate.part") {
				t.Error("extract started with stale intermediates")
			}
		case 2:
			if !exists("raw.h264") || exists("rebuilt.mkv") {
				t.Error("mkvmerge started without raw.h264 or with stale rebuilt.mkv")
			}
		case 3:
			if exists("raw.h264") {
				t.Error("raw.h264 still present when remux starts (must be released after mkvmerge)")
			}
			if !exists("rebuilt.mkv") {
				t.Error("rebuilt.mkv removed before remux consumed it")
			}
			if exists("candidate.part") {
				t.Error("candidate.part existed before remux")
			}
		}
	}
	var removed []string
	r := NewRunner(ToolPaths{}, launcher)
	plan := &Plan{Rate: Rate{Num: 2997, Den: 100}, FrameCount: 300, SizeBytes: int64(len(original))}
	if _, err := r.build(context.Background(), plan, src.asSource(), work.Path, nil, func(name string) {
		meta, err := ops.statWorkFile(work, name)
		if err != nil {
			t.Fatalf("stat intermediate %s: %v", name, err)
		}
		before := book.count(meta.Ino)
		if err := ops.removeWorkFile(work, name); err != nil {
			t.Fatalf("remove intermediate %s: %v", name, err)
		}
		if got := book.count(meta.Ino); got != before+1 {
			t.Fatalf("%s advice count delta = %d, want 1 before unlink", name, got-before)
		}
		if exists(name) {
			t.Fatalf("%s still present after unlink", name)
		}
		removed = append(removed, name)
	}); err != nil {
		t.Fatalf("build: %v", err)
	}
	if strings.Join(removed, ",") != "raw.h264,rebuilt.mkv" {
		t.Fatalf("intermediate removal order = %v", removed)
	}
	if exists("raw.h264") || exists("rebuilt.mkv") {
		t.Fatal("intermediates retained after build")
	}
	if !exists("candidate.part") {
		t.Fatal("candidate.part missing after build")
	}
	// Cleanup after early removal must tolerate the missing intermediates
	// without advising a dead or reused fd.
	callsBefore := book.calls
	if err := ops.removeWorkFile(work, "raw.h264"); err != nil {
		t.Fatalf("cleanup of already removed raw.h264: %v", err)
	}
	if err := ops.removeWorkFile(work, "rebuilt.mkv"); err != nil {
		t.Fatalf("cleanup of already removed rebuilt.mkv: %v", err)
	}
	if book.calls != callsBefore {
		t.Fatal("advice called for already unlinked intermediates")
	}

	// Backup step: the source fd is advised after its final hash read while
	// the exclusive flock and parent identity checks remain valid.
	srcBefore := book.count(src.Stat.Ino)
	wantSHA := sha256Text(original)
	sha, size, err := ops.copyFromSource(src, work, "original.partial", nil, nil)
	if err != nil || size != int64(len(original)) || sha != wantSHA {
		t.Fatalf("copyFromSource: sha=%s size=%d err=%v", sha, size, err)
	}
	if book.count(src.Stat.Ino) != srcBefore+1 {
		t.Fatal("source not advised exactly once after the backup hash read")
	}
	if !src.lockHeld {
		t.Fatal("stage advice released the source flock")
	}
	if err := ops.verifyParent(src); err != nil {
		t.Fatalf("source identity check after stage advice: %v", err)
	}
	if _, err := ops.resolve("test.mp4", nil); CodeOf(err) != CodeConflict {
		t.Fatalf("source flock not held after stage advice: %v", err)
	}

	// Backup reread verification drops the backup pages while the inode is
	// retained (renamed to original.bak) and never unlinked early.
	partial, err := ops.statWorkFile(work, "original.partial")
	if err != nil {
		t.Fatal(err)
	}
	partialBefore := book.count(partial.Ino)
	rereadSHA, rereadSize, err := ops.hashWorkFile(context.Background(), work, "original.partial", nil, nil)
	if err != nil || rereadSHA != sha || rereadSize != size {
		t.Fatalf("backup reread: sha=%s size=%d err=%v", rereadSHA, rereadSize, err)
	}
	if book.count(partial.Ino) != partialBefore+1 {
		t.Fatal("backup not advised exactly once after reread digest")
	}
	if err := ops.renameWork(work, "original.partial", "original.bak", true); err != nil {
		t.Fatal(err)
	}
	backupMeta, err := ops.statWorkFile(work, "original.bak")
	if err != nil || backupMeta.Ino != partial.Ino {
		t.Fatalf("backup identity changed by rename: %+v %v", backupMeta, err)
	}

	// Candidate digest drops candidate pages before the backup copy; the
	// candidate is never unlinked and is advised again after prepareCandidate.
	candMeta, err := ops.statWorkFile(work, "candidate.part")
	if err != nil {
		t.Fatal(err)
	}
	candBefore := book.count(candMeta.Ino)
	if _, _, err := ops.hashWorkFile(context.Background(), work, "candidate.part", nil, nil); err != nil {
		t.Fatal(err)
	}
	if book.count(candMeta.Ino) != candBefore+1 {
		t.Fatal("candidate not advised after its digest")
	}
	// Pipeline ReleaseWorkPages before replace_intent: advisory, backup kept.
	ops.releaseWorkPages(work, "original.bak")
	if got := book.count(backupMeta.Ino); got != partialBefore+2 {
		t.Fatalf("original.bak advice count = %d, want %d", got, partialBefore+2)
	}
	if !exists("original.bak") {
		t.Fatal("original.bak unlinked before replacement")
	}
	prepBefore := book.count(candMeta.Ino)
	if err := ops.prepareCandidate(work, src, "candidate.part"); err != nil {
		t.Fatal(err)
	}
	if book.count(candMeta.Ino) != prepBefore+1 {
		t.Fatal("prepared candidate not advised before atomic replacement")
	}
	if !exists("candidate.part") {
		t.Fatal("candidate unlinked before replacement")
	}

	if err := ops.atomicReplace(work, src, "candidate.part"); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(path); err != nil || !bytes.Equal(b, []byte("stage-candidate.part")) {
		t.Fatalf("installed candidate mismatch: %q %v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(work.Path, "original.bak")); err != nil || !bytes.Equal(b, original) {
		t.Fatalf("retained backup lost or changed: %q %v", b, err)
	}
	// 342 terminal release still advises the anchored source fd.
	ops.release(src)
	srcReleased = true
	if src.lockHeld || src.File != nil {
		t.Fatal("source not released")
	}
	if book.count(src.Stat.Ino) != srcBefore+2 {
		t.Fatalf("source advice count after release = %d, want %d", book.count(src.Stat.Ino), srcBefore+2)
	}
	// Restore copy reads the retained backup and advises it before close.
	restoreBefore := book.count(backupMeta.Ino)
	if err := ops.copyBackupRestore(work, sha, nil); err != nil {
		t.Fatalf("copyBackupRestore: %v", err)
	}
	if book.count(backupMeta.Ino) != restoreBefore+1 {
		t.Fatal("original.bak not advised after restore read")
	}
	if !exists("restore.part") {
		t.Fatal("restore.part missing after restore copy")
	}
	// Retained backup is dropped from cache on close but never unlinked.
	backupBefore := book.count(backupMeta.Ino)
	ops.closeWorkDir(work)
	workClosed = true
	if book.count(backupMeta.Ino) != backupBefore+1 {
		t.Fatal("retained backup not advised on work dir close")
	}
	if _, err := os.Stat(filepath.Join(work.Path, "original.bak")); err != nil {
		t.Fatalf("retained backup must stay after close: %v", err)
	}
}

// TestLinuxReclaimFailureCleansUpAfterEarlyRemoval covers failures after
// raw.h264 was already released: cleanup must tolerate the missing file and
// still remove the remaining intermediates, leaving the source untouched.
func TestLinuxReclaimFailureCleansUpAfterEarlyRemoval(t *testing.T) {
	for _, tc := range []struct {
		name     string
		failStep int
		code     Code
	}{
		{"mkvmerge", 2, CodeToolWarning},
		{"remux", 3, CodeDecodeError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, ops, book := stageWorkRoot(t, nil)
			original := []byte("original-media-bytes")
			path := filepath.Join(root, "test.mp4")
			if err := os.WriteFile(path, original, 0o600); err != nil {
				t.Fatal(err)
			}
			src, err := ops.resolve("test.mp4", nil)
			if err != nil {
				t.Fatal(err)
			}
			defer ops.release(src)
			work, err := ops.createWorkDir(src, "j_fail")
			if err != nil {
				t.Fatal(err)
			}
			launcher := &stageLauncher{t: t, failStep: tc.failStep, failCode: 2, partial: true}
			r := NewRunner(ToolPaths{}, launcher)
			plan := &Plan{Rate: Rate{Num: 2997, Den: 100}, FrameCount: 300, SizeBytes: int64(len(original))}
			_, err = r.build(context.Background(), plan, src.asSource(), work.Path, nil, func(name string) {
				_ = ops.removeWorkFile(work, name)
			})
			if err == nil || CodeOf(err) != tc.code {
				t.Fatalf("build error = %v, want code %s", err, tc.code)
			}
			rawExists := false
			if _, err := os.Lstat(filepath.Join(work.Path, "raw.h264")); err == nil {
				rawExists = true
			}
			if tc.failStep == 3 && rawExists {
				t.Fatal("raw.h264 must already be released before remux")
			}
			// Failure cleanup through the same helper the manager uses.
			fs := &FileSystem{available: true, ops: ops}
			(&Manager{fs: fs}).releaseWork(work, false)
			if _, err := os.Lstat(work.Path); !os.IsNotExist(err) {
				t.Fatalf("work dir not removed by failure cleanup: %v", err)
			}
			if b, err := os.ReadFile(path); err != nil || !bytes.Equal(b, original) {
				t.Fatalf("source changed on failed build cleanup: %q %v", b, err)
			}
			if book.calls == 0 {
				t.Fatal("remaining intermediates were not advised before cleanup unlink")
			}
		})
	}
}

// TestLinuxReclaimAdviceFailureIsAdvisory injects advice failures into every
// stage and requires build/replace/backup flows to keep their results, with
// only a fixed path-free log line emitted.
func TestLinuxReclaimAdviceFailureIsAdvisory(t *testing.T) {
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previous) })
	root, ops, _ := stageWorkRoot(t, func(fd int) error {
		var st unix.Stat_t
		if err := unix.Fstat(fd, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFREG {
			t.Error("advice failure seam received invalid fd")
		}
		return unix.EIO
	})
	original := []byte("original-media-bytes")
	path := filepath.Join(root, "test.mp4")
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	src, err := ops.resolve("test.mp4", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ops.release(src)
	work, err := ops.createWorkDir(src, "j_eio")
	if err != nil {
		t.Fatal(err)
	}
	defer ops.closeWorkDir(work)

	launcher := &stageLauncher{t: t}
	r := NewRunner(ToolPaths{}, launcher)
	plan := &Plan{Rate: Rate{Num: 2997, Den: 100}, FrameCount: 300, SizeBytes: int64(len(original))}
	if _, err := r.build(context.Background(), plan, src.asSource(), work.Path, nil, func(name string) {
		_ = ops.removeWorkFile(work, name)
	}); err != nil {
		t.Fatalf("build failed despite advisory advice: %v", err)
	}
	sha, _, err := ops.copyFromSource(src, work, "original.partial", nil, nil)
	if err != nil || sha != sha256Text(original) {
		t.Fatalf("copyFromSource with failing advice: %s %v", sha, err)
	}
	if _, _, err := ops.hashWorkFile(context.Background(), work, "original.partial", nil, nil); err != nil {
		t.Fatalf("backup hash with failing advice: %v", err)
	}
	if err := ops.renameWork(work, "original.partial", "original.bak", true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ops.hashWorkFile(context.Background(), work, "candidate.part", nil, nil); err != nil {
		t.Fatalf("candidate hash with failing advice: %v", err)
	}
	ops.releaseWorkPages(work, "original.bak")
	if err := ops.prepareCandidate(work, src, "candidate.part"); err != nil {
		t.Fatalf("prepareCandidate with failing advice: %v", err)
	}
	if err := ops.atomicReplace(work, src, "candidate.part"); err != nil {
		t.Fatalf("atomicReplace with failing advice: %v", err)
	}
	if b, err := os.ReadFile(path); err != nil || !bytes.Equal(b, []byte("stage-candidate.part")) {
		t.Fatalf("candidate not installed: %q %v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(work.Path, "original.bak")); err != nil || !bytes.Equal(b, original) {
		t.Fatalf("retained backup affected by advice failure: %q %v", b, err)
	}
	if err := ops.copyBackupRestore(work, sha256Text(original), nil); err != nil {
		t.Fatalf("restore copy with failing advice: %v", err)
	}
	text := logs.String()
	if !strings.Contains(text, "videorepair: file page release hint failed") {
		t.Fatalf("missing fixed advisory failure log: %q", text)
	}
	if strings.Contains(text, root) || strings.Contains(text, "test.mp4") {
		t.Fatalf("advisory log leaked a path: %q", text)
	}
}

// TestLinuxReclaimDeleteBackupGate keeps the 342/345 delete gate: a verified
// retained backup is advised before deletion and the original inode gate is
// still refused.
func TestLinuxReclaimDeleteBackupGate(t *testing.T) {
	root, ops, book := stageWorkRoot(t, nil)
	original := []byte("original-media-bytes")
	path := filepath.Join(root, "test.mp4")
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	src, err := ops.resolve("test.mp4", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ops.release(src)
	work, err := ops.createWorkDir(src, "j_gate")
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	defer func() {
		if !closed {
			ops.closeWorkDir(work)
		}
	}()
	if _, _, err := ops.copyFromSource(src, work, "original.partial", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := ops.renameWork(work, "original.partial", "original.bak", true); err != nil {
		t.Fatal(err)
	}
	backup, err := ops.statWorkFile(work, "original.bak")
	if err != nil {
		t.Fatal(err)
	}
	// Same inode as target (gate simulation) must stay refused.
	if err := ops.deleteBackup(work, backup, backup); CodeOf(err) != CodeConflict {
		t.Fatalf("delete gate must refuse same-inode backup: %v", err)
	}
	if _, err := os.Stat(filepath.Join(work.Path, "original.bak")); err != nil {
		t.Fatalf("refused delete must keep backup: %v", err)
	}
	// A stale recorded identity is refused before any unlink as well.
	stale := backup
	stale.Ino++
	if err := ops.deleteBackup(work, stale, backup); CodeOf(err) != CodeConflict {
		t.Fatalf("delete gate must refuse stale backup identity: %v", err)
	}
	if book.count(backup.Ino) != 2 {
		t.Fatalf("backup advice before refused deletes = %d, want 2", book.count(backup.Ino))
	}
	// A distinct target identity allows deletion, advised before unlink.
	target := backup
	target.Ino++
	before := book.count(backup.Ino)
	if err := ops.deleteBackup(work, backup, target); err != nil {
		t.Fatalf("delete backup: %v", err)
	}
	if book.count(backup.Ino) != before+1 {
		t.Fatal("backup not advised before delete unlink")
	}
	if _, err := os.Stat(filepath.Join(work.Path, "original.bak")); !os.IsNotExist(err) {
		t.Fatal("backup should be gone after allowed delete")
	}
	ops.closeWorkDir(work)
	closed = true
	if b, err := os.ReadFile(path); err != nil || !bytes.Equal(b, original) {
		t.Fatalf("source changed by backup delete: %q %v", b, err)
	}
}
