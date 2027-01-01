//go:build linux

package videorepair

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestReflinkIndependentPrivateBackup(t *testing.T) {
	fs, root := linuxTestFS(t)
	path := filepath.Join(root, xattrRel)
	payload := bytes.Repeat([]byte("0123456789abcdef"), 65536)
	if err := os.WriteFile(path, payload, 0644); err != nil {
		t.Fatal(err)
	}
	attrs := seedAttrs(t, path, true)
	src, err := fs.Resolve(xattrRel, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer fs.Release(src)
	work, err := fs.CreateWorkDir(src, "j_clone")
	if err != nil {
		t.Fatal(err)
	}
	defer fs.CloseWorkDir(work)
	wantSHA := sha256Hex(payload)
	start := time.Now()
	sha, size, err := fs.CopyFromSource(src, work, "original.partial", nil, nil)
	if err != nil || size != int64(len(payload)) || sha != wantSHA {
		t.Fatalf("copy failed: %v", err)
	}
	t.Logf("clone=%t, copy+source digest 1MiB: %v", work.reflink, time.Since(start))
	if os.Getenv("JAVSP_REPAIR_REQUIRE_REFLINK") == "1" && !work.reflink {
		t.Fatal("expected native FICLONE on isolated btrfs")
	}
	if err := fs.RenameWithinWork(work, "original.partial", "original.bak", true); err != nil {
		t.Fatal(err)
	}
	backup, err := fs.StatWorkFile(work, "original.bak")
	if err != nil || !privateBackup(backup, src.Stat) || backup.Mode&0777 != 0600 {
		t.Fatal("backup is not independent and private")
	}
	if err := fs.DeleteBackup(work, backup, backup); CodeOf(err) != CodeConflict {
		t.Fatal("refused to protect same-inode backup")
	}
	if privateBackup(metaFromSourceStat(src.Stat, ""), src.Stat) {
		t.Fatal("same inode authorized")
	}
	linked := backup
	linked.Nlink = 2
	if privateBackup(linked, src.Stat) {
		t.Fatal("hardlink authorized")
	}
	if err := os.WriteFile(path, []byte("new data"), 0644); err != nil {
		t.Fatal(err)
	}
	checkAttrs(t, path, attrs, src.Stat)
	if b, err := os.ReadFile(filepath.Join(work.Path, "original.bak")); err != nil || !bytes.Equal(b, payload) {
		t.Fatal("backup changed with source")
	}
	if err := fs.VerifyParent(src); CodeOf(err) != CodeSourceChanged {
		t.Fatal("concurrent change undetected")
	}
}

func TestReflinkDeleteGate(t *testing.T) {
	for _, quick := range []bool{true, false} {
		m, _, path := newClearTestManager(t)
		src, err := m.fs.Resolve(xattrRel, nil)
		if err != nil {
			t.Fatal(err)
		}
		work, err := m.fs.CreateWorkDir(src, "j_gate")
		if err != nil {
			t.Fatal(err)
		}
		sha, _, err := m.fs.CopyFromSource(src, work, "original.partial", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := m.fs.RenameWithinWork(work, "original.partial", "original.bak", true); err != nil {
			t.Fatal(err)
		}
		backup, err := m.fs.StatWorkFile(work, "original.bak")
		if err != nil {
			t.Fatal(err)
		}
		proof := Checks{CheckVersion: CurrentCheckVersion, Quick: quick, Passed: true, StructureOK: true, VideoPayloadOK: !quick, AudioPayloadOK: !quick, DecodedFrames: 90}
		c := &CommitRecord{JobID: "j_gate", OriginRelative: xattrRel, OriginalSHA256: sha, Phase: "verified_installed", BackupState: "ready", CheckVersion: CurrentCheckVersion, PostCheckedAt: clearTestNow, ChecksJSON: mustJSON(proof)}
		seedClearBatch(t, m, "b_gate", []clearSeedJob{{id: c.JobID, status: "post_verifying", commit: c}})
		job, err := m.store.GetJob(c.JobID)
		if err != nil {
			t.Fatal(err)
		}
		target := metaFromSourceStat(src.Stat, "")
		keep := true
		m.cleanupDecision(context.Background(), job, work, src, target, target, backup, nil, true, &keep)
		_, err = os.Stat(filepath.Join(work.Path, "original.bak"))
		if keep != quick || quick && err != nil || !quick && !os.IsNotExist(err) || fileDigest(t, path) != sha {
			t.Fatalf("incorrect deletion gate for quick=%t", quick)
		}
		m.fs.CloseWorkDir(work)
		m.fs.Release(src)
	}
}

func TestReflinkFailurePolicy(t *testing.T) {
	for _, e := range []error{unix.ENOTTY, unix.EOPNOTSUPP, unix.EXDEV, unix.EINVAL} {
		if !cloneUnavailable(e) {
			t.Fatal(e)
		}
	}
	for _, e := range []error{unix.ENOSPC, unix.EIO, unix.EBADF} {
		if cloneUnavailable(e) {
			t.Fatal("hard failure masked")
		}
	}
}

func TestReflinkCrashWindows(t *testing.T) {
	for _, phase := range []string{"partial", "published", "changed"} {
		t.Run(phase, func(t *testing.T) {
			m, _, path := newClearTestManager(t)
			src, err := m.fs.Resolve(xattrRel, nil)
			if err != nil {
				t.Fatal(err)
			}
			work, err := m.fs.CreateWorkDir(src, "j_crash")
			if err != nil {
				t.Fatal(err)
			}
			c := &CommitRecord{JobID: "j_crash", OriginRelative: xattrRel, Phase: "prepared", BackupState: "none", OriginalMeta: mustJSON(metaFromSourceStat(src.Stat, ""))}
			sha, _, err := m.fs.CopyFromSource(src, work, "original.partial", nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if phase == "published" {
				c.OriginalSHA256 = sha
				if err := m.fs.RenameWithinWork(work, "original.partial", "original.bak", true); err != nil {
					t.Fatal(err)
				}
			}
			if phase == "changed" {
				if err := os.WriteFile(path, []byte("changed"), 0644); err != nil {
					t.Fatal(err)
				}
			}
			before := fileDigest(t, path)
			m.fs.CloseWorkDir(work)
			m.fs.Release(src)
			seedClearBatch(t, m, "b_crash", []clearSeedJob{{id: c.JobID, status: "backing_up", commit: c}})
			m.recoverCommit(context.Background(), c, func(string, ...any) {}, clearTestNow)
			job, err := m.store.GetJob(c.JobID)
			if err != nil {
				t.Fatal(err)
			}
			want := "interrupted"
			if phase == "changed" {
				want = "needs_attention"
			}
			if job.Status != want || fileDigest(t, path) != before {
				t.Fatalf("recovery %s want %s", job.Status, want)
			}
			if phase == "published" {
				saved, err := m.store.GetCommit(c.JobID)
				if err != nil || saved.BackupState != "ready" || saved.BackupMeta == "" || fileDigest(t, filepath.Join(work.Path, "original.bak")) != sha {
					t.Fatal("published backup not recovered")
				}
			}
			if _, err := os.Stat(filepath.Join(work.Path, "original.partial")); !os.IsNotExist(err) {
				t.Fatal("partial left behind")
			}
		})
	}
}
