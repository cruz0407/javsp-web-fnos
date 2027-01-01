//go:build linux

package videorepair

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const xattrRel = "DEMO-701/DEMO-701.mp4"

func seedAttrs(t *testing.T, path string, acl bool) map[string][]byte {
	t.Helper()
	attrs := map[string][]byte{"user.DOSATTRIB": {1, 0, 255}, "user.empty": {}, "user.test": []byte("original")}
	if acl {
		// Linux POSIX ACL xattr v2: owner, named user, group, mask, other.
		blob := binary.LittleEndian.AppendUint32(nil, 2)
		for _, entry := range [][3]uint32{{1, 6, ^uint32(0)}, {2, 4, 12345}, {4, 0, ^uint32(0)}, {16, 4, ^uint32(0)}, {32, 0, ^uint32(0)}} {
			blob = binary.LittleEndian.AppendUint16(blob, uint16(entry[0]))
			blob = binary.LittleEndian.AppendUint16(blob, uint16(entry[1]))
			blob = binary.LittleEndian.AppendUint32(blob, entry[2])
		}
		attrs[accessACL] = blob
	}
	for name, v := range attrs {
		if err := unix.Setxattr(path, name, v, 0); err == unix.EOPNOTSUPP {
			t.Skip("test filesystem lacks user xattrs or POSIX ACLs")
		} else if err != nil {
			t.Fatal(err)
		}
	}
	return attrs
}

func checkAttrs(t *testing.T, path string, attrs map[string][]byte, st SourceStat) {
	t.Helper()
	var current unix.Stat_t
	if err := unix.Stat(path, &current); err != nil || current.Uid != st.UID || current.Gid != st.GID || current.Mode != st.Mode {
		t.Fatalf("mode/owner mismatch: %v", err)
	}
	for k, v := range attrs {
		buf := make([]byte, 256)
		n, err := unix.Getxattr(path, k, buf)
		if err != nil || !bytes.Equal(buf[:n], v) {
			t.Fatalf("metadata not preserved: %v", err)
		}
	}
}

func runAttrTransaction(t *testing.T, acl bool, runner *Runner, fixture, change string) {
	t.Helper()
	fs, root := linuxTestFS(t)
	path := filepath.Join(root, xattrRel)
	if runner != nil {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := copyFileSimple(fixture, path); err != nil {
			t.Fatal(err)
		}
	}
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	attrs := seedAttrs(t, path, acl)
	if change == "vendor" {
		data := []byte{0, 252, 0, 17}
		if err := unix.Setxattr(path, "trusted.vendor_acl", data, 0); err != nil {
			if err == unix.EPERM || err == unix.EOPNOTSUPP {
				t.Skip("test requires trusted namespace write support")
			}
			t.Fatal(err)
		}
		attrs["trusted.vendor_acl"] = data
		// The process owns the staging area, not necessarily the source.
		if os.Geteuid() == 0 {
			if err := os.Chown(path, 1000, 1000); err != nil {
				t.Fatal(err)
			}
		}
		change = ""
	}
	src, err := fs.Resolve(xattrRel, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer fs.Release(src)
	work, err := fs.CreateWorkDir(src, "j_xattr001")
	if err != nil {
		t.Fatal(err)
	}
	defer fs.CloseWorkDir(work)
	cand := filepath.Join(work.Path, "candidate.part")
	if runner != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
		defer cancel()
		input := src.asSource()
		plan, err := runner.Probe(ctx, input)
		if err != nil {
			t.Fatal(err)
		}
		candidate, err := runner.Build(ctx, plan, input, work.Path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if checks, err := runner.Verify(ctx, plan, input, candidate); err != nil || !checks.Passed {
			t.Fatalf("verify: %v", err)
		}
	} else if err := os.WriteFile(cand, []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	sha, _, err := fs.CopyFromSource(src, work, "original.partial", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if reread, _, err := fs.HashWorkFile(work, "original.partial", nil, nil); err != nil || reread != sha {
		t.Fatal("backup verification failed")
	}
	if err := fs.RenameWithinWork(work, "original.partial", "original.bak", true); err != nil {
		t.Fatal(err)
	}
	set := func(p, k string) {
		t.Helper()
		if err := unix.Setxattr(p, k, []byte("changed"), 0); err != nil {
			t.Fatal(err)
		}
	}
	switch change {
	case "unsupported":
		// Simulate a source-only vendor namespace unsupported by the destination.
		src.xattrs["unsupported.vendor"] = []byte{0, 1, 255}
	case "extra":
		set(cand, "user.extra")
	case "conflict":
		set(cand, "user.test")
	case "hardlink":
		if err := os.Link(cand, cand+".link"); err != nil {
			t.Fatal(err)
		}
	}
	err = fs.PrepareCandidate(work, src, "candidate.part")
	if change == "unsupported" && CodeOf(err) != CodeConflict {
		t.Fatal("unwritable metadata must abort before rename")
	}
	if err == nil {
		switch change {
		case "late":
			set(cand, "user.test")
		case "source":
			set(path, "user.test")
			attrs["user.test"] = []byte("changed")
		}
		err = fs.AtomicReplace(work, src, "candidate.part")
	}
	if backup, e := os.ReadFile(filepath.Join(work.Path, "original.bak")); e != nil || !bytes.Equal(backup, original) {
		t.Fatal("backup changed")
	}
	current, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	if change != "" {
		if (CodeOf(err) != CodeConflict && CodeOf(err) != CodeSourceChanged) || !bytes.Equal(current, original) {
			t.Fatalf("unsafe transaction: %v", err)
		}
		checkAttrs(t, path, attrs, src.Stat)
		(&Manager{fs: fs}).releaseWork(work, true)
		if _, e := os.Stat(cand); !os.IsNotExist(e) {
			t.Fatal("candidate left behind")
		}
		if backup, e := os.ReadFile(filepath.Join(work.Path, "original.bak")); e != nil || !bytes.Equal(backup, original) {
			t.Fatal("backup removed")
		}
		return
	}
	if err != nil || bytes.Equal(current, original) {
		t.Fatalf("replacement failed: %v", err)
	}
	checkAttrs(t, path, attrs, src.Stat)
	installed, err := fs.Resolve(xattrRel, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer fs.Release(installed)
	if err := fs.CopyBackupToRestore(work, sha, nil); err != nil {
		t.Fatal(err)
	}
	restore := *installed
	restore.Stat = src.Stat
	if err := fs.ApplySourceAttrs(work, &restore, "restore.part"); err != nil {
		t.Fatal(err)
	}
	if err := fs.AtomicReplace(work, installed, "restore.part"); err != nil {
		t.Fatal(err)
	}
	checkAttrs(t, path, attrs, src.Stat)
	if after, e := os.ReadFile(path); e != nil || !bytes.Equal(after, original) {
		t.Fatal("restore failed")
	}
}

func TestLinuxVendorTransaction(t *testing.T) {
	runAttrTransaction(t, true, nil, "", "vendor")
}

func TestLinuxXattrTransaction(t *testing.T) {
	for _, change := range []string{"", "unsupported", "extra", "conflict", "hardlink", "late", "source"} {
		t.Run("user_"+change, func(t *testing.T) { runAttrTransaction(t, false, nil, "", change) })
	}
	t.Run("acl", func(t *testing.T) { runAttrTransaction(t, true, nil, "", "") })
}

func TestIntegrationXattrProbeBuildVerifyReplace(t *testing.T) {
	runner, manifest, dir := requireEditlistIntegration(t)
	for tag, spec := range manifest.Groups {
		t.Run(tag, func(t *testing.T) { runAttrTransaction(t, true, runner, filepath.Join(dir, spec.File), "") })
	}
	for _, spec := range manifest.Groups {
		t.Run("reject_conflict", func(t *testing.T) { runAttrTransaction(t, true, runner, filepath.Join(dir, spec.File), "conflict") })
		break
	}
}
