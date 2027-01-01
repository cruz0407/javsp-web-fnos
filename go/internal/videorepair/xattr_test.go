package videorepair

import (
	"strings"
	"testing"
)

func TestXattrSnapshotPolicy(t *testing.T) {
	for _, name := range []string{"user.DOSATTRIB", "user.binary", "security.NTACL", "system.posix_acl_access", "user." + strings.Repeat("x", 250)} {
		attrs, err := snapshotXattrs([]byte(name+"\x00"), func(string, []byte) (int, error) { return 0, nil })
		if _, ok := attrs[name]; err != nil || !ok {
			t.Fatalf("missing empty attribute: %v", err)
		}
	}
	for _, name := range []string{"security.capability", "security.ima", "security.selinux", "trusted.overlay.redirect", "system.posix_acl_default", "user.", "user." + strings.Repeat("x", 251)} {
		_, err := snapshotXattrs([]byte(name+"\x00"), func(string, []byte) (int, error) { t.Fatal("read forbidden attribute"); return 0, nil })
		if CodeOf(err) != CodeConflict || strings.Contains(err.Error(), name) {
			t.Fatalf("unsafe or unredacted rejection: %v", err)
		}
	}
	for _, delta := range []int{-1, 0, 1} {
		list := []byte("user.a\x00user.b\x00")
		_, err := snapshotXattrs(list, func(name string, b []byte) (int, error) {
			if name == "user.a" {
				return 1, nil
			}
			return maxXattrBytes - 1 + delta, nil
		})
		if (err != nil) != (delta > 0) {
			t.Fatalf("budget delta %d: %v", delta, err)
		}
	}
	for _, list := range []string{"user.a", "user.a\x00user.a\x00", "user.a\x00\x00"} {
		if _, err := snapshotXattrs([]byte(list), func(string, []byte) (int, error) { return 0, nil }); CodeOf(err) != CodeConflict {
			t.Fatal("malformed list accepted")
		}
	}
}
