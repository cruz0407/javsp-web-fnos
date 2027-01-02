//go:build linux

package videorepair

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"javsp-go/internal/mediatime"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func linuxTestFS(t *testing.T) (*FileSystem, string) {
	t.Helper()
	root := t.TempDir()
	media := filepath.Join(root, "DEMO-701")
	if err := os.MkdirAll(media, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(media, "DEMO-701.mp4"), []byte("original-media-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	fs, err := NewFileSystem(root)
	if err != nil {
		t.Fatal(err)
	}
	if ok, reason, kind := fs.Available(); !ok {
		t.Fatalf("linux fs should be available on local temp filesystems: %s %s", kind, reason)
	}
	return fs, root
}

func TestLinuxFSRejectsEscapeSymlinkLockAndHardlink(t *testing.T) {
	fs, root := linuxTestFS(t)
	if _, err := fs.Resolve("../escape.mp4", nil); CodeOf(err) != CodeInvalidRequest {
		t.Fatalf("parent escape must be rejected, got %v", err)
	}
	if _, err := fs.Resolve("/etc/passwd", nil); CodeOf(err) != CodeInvalidRequest {
		t.Fatalf("absolute path must be rejected, got %v", err)
	}
	if _, err := fs.Resolve("DEMO-701/.javsp-repair/x.mp4", nil); CodeOf(err) != CodeInvalidRequest {
		t.Fatalf("reserved dir must be rejected, got %v", err)
	}
	// Symlink to the real file must be rejected by openat2/O_NOFOLLOW.
	link := filepath.Join(root, "DEMO-701", "link.mp4")
	if err := os.Symlink(filepath.Join(root, "DEMO-701", "DEMO-701.mp4"), link); err != nil {
		t.Fatal(err)
	}
	if _, err := fs.Resolve("DEMO-701/link.mp4", nil); CodeOf(err) != CodeConflict {
		t.Fatalf("symlink must be rejected, got %v", err)
	}
	// Exclusive flock: second resolve conflicts while first holds the lock.
	src, err := fs.Resolve("DEMO-701/DEMO-701.mp4", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fs.Resolve("DEMO-701/DEMO-701.mp4", nil); CodeOf(err) != CodeConflict {
		t.Fatalf("second exclusive lock must fail, got %v", err)
	}
	// Expected identity mismatch -> SOURCE_CHANGED.
	fs.Release(src)
	wrong := &SourceStat{Dev: src.Stat.Dev, Ino: src.Stat.Ino + 1, Size: src.Stat.Size}
	if _, err := fs.Resolve("DEMO-701/DEMO-701.mp4", wrong); CodeOf(err) != CodeSourceChanged {
		t.Fatalf("identity mismatch must be SOURCE_CHANGED, got %v", err)
	}
	// Hard link (nlink=2) rejected.
	hard := filepath.Join(root, "DEMO-701", "hard.mp4")
	if err := os.Link(filepath.Join(root, "DEMO-701", "DEMO-701.mp4"), hard); err != nil {
		t.Fatal(err)
	}
	if _, err := fs.Resolve("DEMO-701/hard.mp4", nil); CodeOf(err) != CodeConflict {
		t.Fatalf("hardlink must be rejected, got %v", err)
	}
}

func TestLinuxFSTransactionBackupReplaceRestoreCleanup(t *testing.T) {
	fs, root := linuxTestFS(t)
	path := filepath.Join(root, "DEMO-701", "DEMO-701.mp4")
	original, _ := os.ReadFile(path)
	origSum := sha256.Sum256(original)
	origSHA := hex.EncodeToString(origSum[:])

	src, err := fs.Resolve("DEMO-701/DEMO-701.mp4", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer fs.Release(src)
	work, err := fs.CreateWorkDir(src, "j_linux001")
	if err != nil {
		t.Fatal(err)
	}
	defer fs.CloseWorkDir(work)
	if info, err := os.Stat(work.Path); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("work dir must be 0700: %v %v", info, err)
	}
	// Backup copy + reread hash + no-replace rename.
	sha, size, err := fs.CopyFromSource(src, work, "original.partial", nil, nil)
	if err != nil || sha != origSHA || size != int64(len(original)) {
		t.Fatalf("backup copy mismatch: %s %d %v", sha, size, err)
	}
	reread, rsize, err := fs.HashWorkFile(context.Background(), work, "original.partial", nil, nil)
	if err != nil || reread != origSHA || rsize != size {
		t.Fatalf("backup reread mismatch: %v", err)
	}
	if err := fs.FsyncWorkDir(work); err != nil {
		t.Fatal(err)
	}
	if err := fs.RenameWithinWork(work, "original.partial", "original.bak", true); err != nil {
		t.Fatal(err)
	}
	backupMeta, err := fs.StatWorkFile(work, "original.bak")
	if err != nil {
		t.Fatal(err)
	}
	// Write a candidate, fix attributes and atomically replace the target.
	candidate := []byte("rebuilt-candidate-bytes")
	if err := os.WriteFile(filepath.Join(work.Path, "candidate.part"), candidate, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := fs.PrepareCandidate(work, src, "candidate.part"); err != nil {
		t.Fatal(err)
	}
	outputMeta, err := fs.StatWorkFile(work, "candidate.part")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	r := mediatime.NewResolver(dir)
	manager := &Manager{fs: fs, deps: Deps{MediaTimes: r}}
	if _, err := manager.captureOriginalCreationTime(src, origSHA); err != nil {
		t.Fatal(err)
	}
	want := r.Resolve(nil, []string{path})
	sum := sha256.Sum256(candidate)
	candidateSHA := hex.EncodeToString(sum[:])
	if err := manager.replaceWithTime(work, src, "candidate.part", origSHA, candidateSHA); err != nil {
		t.Fatal(err)
	}
	// Old src lock/fd refers to the old inode; release and reopen target.
	fs.Release(src)
	src2, err := fs.Resolve("DEMO-701/DEMO-701.mp4", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer fs.Release(src2)
	targetMeta, err := fs.StatTarget(src2)
	if err != nil || targetMeta.Ino != outputMeta.Ino || targetMeta.Size != int64(len(candidate)) {
		t.Fatalf("target identity mismatch after replace: %+v %v", targetMeta, err)
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(candidate) {
		t.Fatal("target was not replaced atomically")
	}
	// Restore from backup: copy -> attrs -> atomic replace; original bytes back.
	if err := fs.CopyBackupToRestore(work, origSHA, nil); err != nil {
		t.Fatal(err)
	}
	origStat := src2.Stat
	origStat.MTimeNS = sourceStatFromUnixFile(path).MTimeNS
	if err := fs.ApplySourceAttrs(work, &LockedSource{Stat: origStat}, "restore.part"); err != nil {
		t.Fatal(err)
	}
	if got := r.Resolve(nil, []string{path}); !want.Known || got != want {
		t.Fatal(got, want)
	}
	if err := manager.replaceWithTime(work, src2, "restore.part", candidateSHA, origSHA); err != nil {
		t.Fatal(err)
	}
	restored, _ := os.ReadFile(path)
	if string(restored) != string(original) {
		t.Fatal("restore did not bring back original bytes")
	}
	// Cleanup gate deletes only original.bak and leaves the target intact.
	fs.Release(src2)
	src3, err := fs.Resolve("DEMO-701/DEMO-701.mp4", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer fs.Release(src3)
	targetNow, _ := fs.StatTarget(src3)
	if err := manager.deleteSettledBackup(work, backupMeta, targetNow); err != nil {
		t.Fatalf("delete backup failed: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(work.Path, "original.bak")); !os.IsNotExist(err) {
		t.Fatal("backup should be gone")
	}
	if got := mediatime.NewResolver(dir).Resolve(nil, []string{path}); got != want {
		t.Fatal(got, want)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("target must remain after backup cleanup")
	}
	if err := fs.RemoveWorkDir(work); err != nil {
		t.Fatalf("work dir removal: %v", err)
	}
}

func sourceStatFromUnixFile(path string) SourceStat {
	info, err := os.Stat(path)
	if err != nil {
		return SourceStat{}
	}
	return statFromInfo(info)
}

// 356: a read-only access can refresh ctime on the installed inode. The
// installed-target verification tolerates that move while every real change
// stays rejected; the strict pre-replace VerifyParent keeps rejecting ctime.
func TestLinuxFSVerifyInstalledParentToleratesReadCtimeOnly(t *testing.T) {
	fs, root := linuxTestFS(t)
	path := filepath.Join(root, "DEMO-701", "DEMO-701.mp4")
	src, err := fs.Resolve("DEMO-701/DEMO-701.mp4", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer fs.Release(src)

	// Simulate a read-induced metadata refresh: add then remove an allowed
	// xattr so ctime moves while the xattr set and every other field are equal.
	if err := unix.Setxattr(path, "user.javsp_probe", []byte("1"), 0); err != nil {
		t.Skipf("xattr unsupported: %v", err)
	}
	if err := unix.Removexattr(path, "user.javsp_probe"); err != nil {
		t.Fatal(err)
	}
	st := sourceStatFromUnixFile(path)
	if st.CTimeNS == src.Stat.CTimeNS {
		t.Skip("ctime did not advance on this filesystem")
	}
	if st.Dev != src.Stat.Dev || st.Ino != src.Stat.Ino || st.Size != src.Stat.Size ||
		st.MTimeNS != src.Stat.MTimeNS || st.Mode != src.Stat.Mode || st.UID != src.Stat.UID ||
		st.GID != src.Stat.GID || st.Nlink != src.Stat.Nlink {
		t.Fatalf("simulation changed a stable field: %+v vs %+v", st, src.Stat)
	}

	// Pre-replace protection stays strict.
	if err := fs.VerifyParent(src); CodeOf(err) != CodeSourceChanged {
		t.Fatalf("strict VerifyParent must reject a ctime move, got %v", err)
	}
	if err := fs.VerifyInstalledParent(src); err != nil {
		t.Fatalf("installed verification must tolerate a read-induced ctime move, got %v", err)
	}

	// Real changes remain rejected.
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := fs.VerifyInstalledParent(src); CodeOf(err) != CodeSourceChanged {
		t.Fatalf("mode change must be rejected, got %v", err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := unix.Setxattr(path, "user.javsp_probe2", []byte("1"), 0); err != nil {
		t.Fatal(err)
	}
	if err := fs.VerifyInstalledParent(src); CodeOf(err) != CodeSourceChanged {
		t.Fatalf("xattr change must be rejected, got %v", err)
	}
	if err := unix.Removexattr(path, "user.javsp_probe2"); err != nil {
		t.Fatal(err)
	}
	moved := time.Unix(0, src.Stat.MTimeNS+int64(time.Second))
	if err := os.Chtimes(path, moved, moved); err != nil {
		t.Fatal(err)
	}
	if err := fs.VerifyInstalledParent(src); CodeOf(err) != CodeSourceChanged {
		t.Fatalf("mtime change must be rejected, got %v", err)
	}
}

func TestLinuxFSRejectsSpecialModeBits(t *testing.T) {
	fs, root := linuxTestFS(t)
	path := filepath.Join(root, "DEMO-701", "DEMO-701.mp4")
	if err := os.Chmod(path, 0o644|os.ModeSetuid); err != nil {
		t.Skipf("setuid chmod unsupported: %v", err)
	}
	if _, err := fs.Resolve("DEMO-701/DEMO-701.mp4", nil); CodeOf(err) != CodeConflict {
		t.Fatalf("setuid file must be rejected, got %v", err)
	}
	if err := unix.Unlink(path); err != nil {
		t.Fatal(err)
	}
}

func TestLinuxFSFilesystemTypeGate(t *testing.T) {
	if !filesystemTypeAllowed(0xEF53) || !filesystemTypeAllowed(0x01021994) {
		t.Fatal("ext4/tmpfs must be allowed")
	}
	for _, bad := range []int64{0x6969, 0xff534d42, 0x794c7630, 0x65735546} {
		if filesystemTypeAllowed(bad) {
			t.Fatalf("network/overlay/fuse fs type %x must be rejected", bad)
		}
	}
	_ = context.Background()
}
