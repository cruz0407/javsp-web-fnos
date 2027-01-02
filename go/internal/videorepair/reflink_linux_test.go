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
	cases := []struct {
		name      string
		proof     func(quick bool, size int64) Checks
		quick     bool
		autoOff   bool
		wantKeep  bool
	}{
		{
			name: "full decode proof deletes",
			proof: func(_ bool, size int64) Checks {
				return Checks{CheckVersion: CurrentCheckVersion, Quick: false, Passed: true, StructureOK: true, VideoPayloadOK: true, AudioPayloadOK: true, DecodedFrames: 90, CandidateSize: size}
			},
			wantKeep: false,
		},
		{
			name: "complete quick proof deletes per 357",
			proof: func(_ bool, size int64) Checks {
				return Checks{CheckVersion: CurrentCheckVersion, Quick: true, Passed: true, StructureOK: true,
					CandidateHasCtts: true, CttsHasNonzero: true, AudioParamsOK: true, CandidateSize: size}
			},
			quick:    true,
			wantKeep: false,
		},
		{
			name: "incomplete quick proof retains",
			proof: func(_ bool, size int64) Checks {
				return Checks{CheckVersion: CurrentCheckVersion, Quick: true, Passed: true, StructureOK: true, CandidateSize: size}
			},
			quick:    true,
			wantKeep: true,
		},
		{
			name: "policy off retains even with full proof",
			proof: func(_ bool, size int64) Checks {
				return Checks{CheckVersion: CurrentCheckVersion, Passed: true, StructureOK: true, VideoPayloadOK: true, AudioPayloadOK: true, DecodedFrames: 90, CandidateSize: size}
			},
			autoOff:  true,
			wantKeep: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, _, path := newClearTestManager(t)
			if tc.autoOff {
				p, err := m.store.Policy()
				if err != nil {
					t.Fatal(err)
				}
				p.AutoDeleteVerifiedBackup = false
				if err := m.store.UpdatePolicyCAS(p.Version, p, "admin"); err != nil {
					t.Fatal(err)
				}
			}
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
			backup.SHA256 = sha
			target := metaFromSourceStat(src.Stat, "")
			proof := tc.proof(tc.quick, target.Size)
			c := &CommitRecord{JobID: "j_gate", OriginRelative: xattrRel, OriginalSHA256: sha, OutputSHA256: sha,
				OriginalMeta: mustJSON(target), OutputMeta: mustJSON(target), BackupMeta: mustJSON(backup),
				Phase: "verified_installed", BackupState: "ready", CheckVersion: CurrentCheckVersion, PostCheckedAt: clearTestNow, ChecksJSON: mustJSON(proof)}
			seedClearBatch(t, m, "b_gate", []clearSeedJob{{id: c.JobID, status: "post_verifying", commit: c}})
			job, err := m.store.GetJob(c.JobID)
			if err != nil {
				t.Fatal(err)
			}
			keep := true
			m.cleanupDecision(context.Background(), job, work, src, target, target, backup, nil, true, &keep)
			_, err = os.Stat(filepath.Join(work.Path, "original.bak"))
			backupGone := os.IsNotExist(err)
			if keep != tc.wantKeep || backupGone != !tc.wantKeep || fileDigest(t, path) != sha {
				t.Fatalf("wrong deletion gate: keep=%t backupGone=%t wantKeep=%t", keep, backupGone, tc.wantKeep)
			}
			m.fs.CloseWorkDir(work)
			m.fs.Release(src)
		})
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
