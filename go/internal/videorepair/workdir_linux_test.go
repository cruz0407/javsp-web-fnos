//go:build linux

package videorepair

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func privateDirCheck(t *testing.T, path string) {
	t.Helper()
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil || st.Mode != unix.S_IFDIR|0700 || st.Uid != uint32(os.Geteuid()) {
		t.Fatalf("expected private owned directory: %o, %v", st.Mode, err)
	}
	for _, key := range []string{accessACL, "system.posix_acl_default"} {
		if _, err := unix.Getxattr(path, key, nil); err != unix.ENODATA && err != unix.EOPNOTSUPP {
			t.Fatal("work directory still has inherited ACL")
		}
	}
}

func TestLinuxPrivateWorkDirs(t *testing.T) {
	for _, mode := range []os.FileMode{0, 0770, 0755} {
		t.Run(fmt.Sprintf("%o", mode), func(t *testing.T) {
			fs, root := linuxTestFS(t)
			path := filepath.Join(root, xattrRel)
			dir := filepath.Dir(path)
			base := filepath.Join(dir, repairDirName)
			old := filepath.Join(base, "j_old")
			backup := filepath.Join(old, "original.bak")
			if mode != 0 {
				if err := os.MkdirAll(old, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(base, mode); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(backup, []byte("retained"), 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				acl := seedAttrs(t, path, true)[accessACL]
				if err := unix.Setxattr(dir, "system.posix_acl_default", acl, 0); err != nil {
					t.Fatal(err)
				}
			}
			src, err := fs.Resolve(xattrRel, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer fs.Release(src)
			work, err := fs.CreateWorkDir(src, "j_new")
			if err != nil {
				t.Fatal(err)
			}
			defer fs.CloseWorkDir(work)
			privateDirCheck(t, base)
			privateDirCheck(t, work.Path)
			if _, _, err := fs.CopyFromSource(src, work, "original.partial", nil, nil); err != nil {
				t.Fatal(err)
			}
			if st, err := os.Stat(filepath.Join(work.Path, "original.partial")); err != nil || st.Mode().Perm() != 0600 {
				t.Fatal("new backup not private")
			}
			if mode == 0 {
				if n, err := unix.Getxattr(dir, "system.posix_acl_default", nil); err != nil || n == 0 {
					t.Fatal("parent ACL modified")
				}
				return
			}
			if b, err := os.ReadFile(backup); err != nil || string(b) != "retained" {
				t.Fatal("retained backup changed")
			}
			prior, err := fs.OpenWorkDir(src, "j_old")
			if err != nil {
				t.Fatal(err)
			}
			fs.CloseWorkDir(prior)
		})
	}
}

func TestLinuxPrivateWorkRefusesUnsafeBase(t *testing.T) {
	for _, kind := range []string{"busy", "other_owner", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			fs, root := linuxTestFS(t)
			base := filepath.Join(root, "DEMO-701", repairDirName)
			dest := base
			if kind == "symlink" {
				dest = base + ".other"
				if err := os.Symlink(dest, base); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Mkdir(dest, 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(dest, 0755); err != nil {
				t.Fatal(err)
			}
			if kind == "other_owner" {
				if os.Geteuid() != 0 {
					t.Skip("chown requires root")
				}
				if err := os.Chown(dest, 12345, -1); err != nil {
					t.Fatal(err)
				}
			}
			if kind == "busy" {
				f, err := os.Open(dest)
				if err != nil {
					t.Fatal(err)
				}
				defer f.Close()
				if err := unix.Flock(int(f.Fd()), unix.LOCK_SH|unix.LOCK_NB); err != nil {
					t.Fatal(err)
				}
			}
			src, err := fs.Resolve(xattrRel, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer fs.Release(src)
			if _, err := fs.CreateWorkDir(src, "j_new"); err == nil {
				t.Fatal("unsafe base accepted")
			}
			if st, err := os.Stat(dest); err != nil || st.Mode().Perm() != 0755 {
				t.Fatal("unsafe base modified")
			}
		})
	}
}
