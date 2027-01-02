//go:build linux

package videorepair

import (
	"bytes"
	"context"
	"encoding/binary"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const xattrRel = "DEMO-701/DEMO-701.mp4"

func aclBlob(named uint32) []byte {
	// Linux POSIX ACL xattr v2: owner, named user, group, mask, other.
	blob := binary.LittleEndian.AppendUint32(nil, 2)
	for _, entry := range [][3]uint32{{1, 6, ^uint32(0)}, {2, 4, named}, {4, 0, ^uint32(0)}, {16, 4, ^uint32(0)}, {32, 0, ^uint32(0)}} {
		blob = binary.LittleEndian.AppendUint16(blob, uint16(entry[0]))
		blob = binary.LittleEndian.AppendUint16(blob, uint16(entry[1]))
		blob = binary.LittleEndian.AppendUint32(blob, entry[2])
	}
	return blob
}

func seedAttrs(t *testing.T, path string, acl bool) map[string][]byte {
	t.Helper()
	attrs := map[string][]byte{"user.DOSATTRIB": {1, 0, 255}, "user.empty": {}, "user.test": []byte("original")}
	if acl {
		attrs[accessACL] = aclBlob(12345)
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

func pathXattrs(t *testing.T, path string) map[string][]byte {
	t.Helper()
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	attrs, err := readXattrs(fd)
	if err != nil {
		t.Fatal(err)
	}
	return attrs
}

func requireExactAttrs(t *testing.T, path string, want map[string][]byte) {
	t.Helper()
	got := pathXattrs(t, path)
	if !maps.EqualFunc(got, want, bytes.Equal) {
		t.Fatalf("xattr set differs: got %d keys, want %d keys", len(got), len(want))
	}
}

func setxattrForTest(t *testing.T, path, name string, value []byte) {
	t.Helper()
	if err := unix.Setxattr(path, name, value, 0); err != nil {
		if err == unix.EPERM || err == unix.EACCES || err == unix.EOPNOTSUPP {
			t.Skip("test filesystem lacks required xattr namespace support")
		}
		t.Fatal(err)
	}
}

func preparedChangeSucceeds(change string) bool {
	switch change {
	case "extra", "conflict", "inherit_acl", "inherit_vendor", "inherit_ntacl", "overwrite_vendor", "overwrite_ntacl":
		return true
	}
	return false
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
	switch change {
	case "vendor":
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
	case "overwrite_vendor":
		data := []byte{0, 252, 0, 17}
		setxattrForTest(t, path, "trusted.vendor_acl", data)
		attrs["trusted.vendor_acl"] = data
	case "overwrite_ntacl":
		data := []byte{1, 2, 3}
		setxattrForTest(t, path, "security.NTACL", data)
		attrs["security.NTACL"] = data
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
	if reread, _, err := fs.HashWorkFile(context.Background(), work, "original.partial", nil, nil); err != nil || reread != sha {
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
	case "unremovable":
		set(cand, "user.extra")
		origRemove := removeCandidateAttr
		t.Cleanup(func() { removeCandidateAttr = origRemove })
		removeCandidateAttr = func(fd int, name string) error {
			if name == "user.extra" {
				return unix.EPERM
			}
			return origRemove(fd, name)
		}
	case "inherit_acl":
		setxattrForTest(t, cand, accessACL, aclBlob(22222))
	case "inherit_vendor":
		setxattrForTest(t, cand, "trusted.vendor_acl", []byte{9, 9})
	case "overwrite_vendor":
		setxattrForTest(t, cand, "trusted.vendor_acl", []byte{7, 7})
	case "inherit_ntacl":
		setxattrForTest(t, cand, "security.NTACL", []byte{5, 6})
	case "overwrite_ntacl":
		setxattrForTest(t, cand, "security.NTACL", []byte{5, 6})
	case "inherit_unsafe":
		setxattrForTest(t, cand, "user.overlay.extra", []byte{1})
	case "hardlink":
		if err := os.Link(cand, cand+".link"); err != nil {
			t.Fatal(err)
		}
	}
	err = fs.PrepareCandidate(work, src, "candidate.part")
	if change == "unsupported" {
		if err == nil || CodeOf(err) != CodeConflict || strings.Contains(err.Error(), "unsupported.vendor") {
			t.Fatalf("unwritable metadata must abort before rename: %v", err)
		}
	}
	if change == "inherit_unsafe" {
		if err == nil || CodeOf(err) != CodeConflict || strings.Contains(err.Error(), "user.overlay.extra") {
			t.Fatalf("unsafe inherited metadata must be rejected: %v", err)
		}
	}
	if change == "unremovable" {
		if err == nil || CodeOf(err) != CodeConflict || strings.Contains(err.Error(), "user.extra") || strings.Contains(err.Error(), "private") {
			t.Fatalf("unremovable inherited metadata must fail closed: %v", err)
		}
	}
	if err == nil {
		requireExactAttrs(t, cand, src.xattrs)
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
	if change != "" && !preparedChangeSucceeds(change) {
		if (CodeOf(err) != CodeConflict && CodeOf(err) != CodeSourceChanged) || !bytes.Equal(current, original) {
			t.Fatalf("unsafe transaction: %v", err)
		}
		checkAttrs(t, path, attrs, src.Stat)
		requireExactAttrs(t, path, attrs)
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
	requireExactAttrs(t, path, attrs)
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
	requireExactAttrs(t, filepath.Join(work.Path, "restore.part"), attrs)
	if err := fs.AtomicReplace(work, installed, "restore.part"); err != nil {
		t.Fatal(err)
	}
	checkAttrs(t, path, attrs, src.Stat)
	requireExactAttrs(t, path, attrs)
	if after, e := os.ReadFile(path); e != nil || !bytes.Equal(after, original) {
		t.Fatal("restore failed")
	}
}

func TestLinuxVendorTransaction(t *testing.T) {
	runAttrTransaction(t, true, nil, "", "vendor")
}

func TestLinuxXattrTransaction(t *testing.T) {
	for _, change := range []string{"", "unsupported", "extra", "conflict", "hardlink", "late", "source", "unremovable", "inherit_unsafe", "inherit_acl", "inherit_vendor", "overwrite_vendor", "inherit_ntacl", "overwrite_ntacl"} {
		t.Run("user_"+change, func(t *testing.T) { runAttrTransaction(t, false, nil, "", change) })
	}
	t.Run("acl", func(t *testing.T) { runAttrTransaction(t, true, nil, "", "") })
	t.Run("acl_inherited_candidate", func(t *testing.T) { runAttrTransaction(t, true, nil, "", "inherit_acl") })
}

func TestLinuxRestoreStagingInheritedAttrs(t *testing.T) {
	fs, root := linuxTestFS(t)
	path := filepath.Join(root, xattrRel)
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	attrs := seedAttrs(t, path, true)
	src, err := fs.Resolve(xattrRel, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer fs.Release(src)
	work, err := fs.CreateWorkDir(src, "j_restorexattr")
	if err != nil {
		t.Fatal(err)
	}
	defer fs.CloseWorkDir(work)
	sha, _, err := fs.CopyFromSource(src, work, "original.partial", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := fs.RenameWithinWork(work, "original.partial", "original.bak", true); err != nil {
		t.Fatal(err)
	}
	if err := fs.CopyBackupToRestore(work, sha, nil); err != nil {
		t.Fatal(err)
	}
	restorePath := filepath.Join(work.Path, "restore.part")
	setxattrForTest(t, restorePath, "user.extra", []byte("inherited"))
	setxattrForTest(t, restorePath, accessACL, aclBlob(22222))
	setxattrForTest(t, restorePath, "trusted.vendor_acl", []byte{4, 5})
	if err := fs.ApplySourceAttrs(work, src, "restore.part"); err != nil {
		t.Fatal(err)
	}
	requireExactAttrs(t, restorePath, src.xattrs)
	if err := fs.AtomicReplace(work, src, "restore.part"); err != nil {
		t.Fatal(err)
	}
	requireExactAttrs(t, path, attrs)
	checkAttrs(t, path, attrs, src.Stat)
	if restored, err := os.ReadFile(path); err != nil || !bytes.Equal(restored, original) {
		t.Fatal("restore failed")
	}
}

func TestIntegrationXattrProbeBuildVerifyReplace(t *testing.T) {
	runner, manifest, dir := requireEditlistIntegration(t)
	for tag, spec := range manifest.Groups {
		t.Run(tag, func(t *testing.T) { runAttrTransaction(t, true, runner, filepath.Join(dir, spec.File), "") })
	}
	for _, spec := range manifest.Groups {
		file := filepath.Join(dir, spec.File)
		t.Run("candidate_inherited", func(t *testing.T) { runAttrTransaction(t, true, runner, file, "conflict") })
		t.Run("reject_unwritable", func(t *testing.T) { runAttrTransaction(t, true, runner, file, "unsupported") })
		t.Run("reject_hardlink", func(t *testing.T) { runAttrTransaction(t, true, runner, file, "hardlink") })
		break
	}
}
