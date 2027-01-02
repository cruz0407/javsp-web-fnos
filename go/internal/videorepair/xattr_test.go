package videorepair

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
)

func TestXattrInheritedVendorACL(t *testing.T) {
	// Simulate the inherited descriptor after chmod on an fnOS work inode.
	got := map[string][]byte{trimACL: {99}}
	want := map[string][]byte{trimACL: {0, 255, 0}, accessACL: {7}, "trusted.vendor": {}, "security.NTACL": {2, 0}}
	set := func(k string, v []byte) error { got[k] = bytes.Clone(v); return nil }
	clear := func() error { delete(got, trimACL); return nil }
	if failed := restoreSystemAttrs(want, set, clear); failed || !maps.EqualFunc(got, want, bytes.Equal) {
		t.Fatal("inherited metadata not replaced exactly")
	}
	delete(want, trimACL)
	if failed := restoreSystemAttrs(want, set, clear); failed || !maps.EqualFunc(got, want, bytes.Equal) {
		t.Fatal("unexpected inherited metadata retained")
	}
	// Best effort: a failed clear/write is reported as failed for a safe warning,
	// never as a blocking error and never leaks details.
	fail := func() error { return errors.New("private failure") }
	if failed := restoreSystemAttrs(want, set, fail); !failed {
		t.Fatal("failed cleanup not reported")
	}
	if failed := restoreSystemAttrs(map[string][]byte{accessACL: {6}}, func(string, []byte) error {
		return errors.New("private failure")
	}, clear); !failed {
		t.Fatal("failed attribute write not reported")
	}
	// Protected attributes are never written, even if present in the map.
	called := false
	if failed := restoreSystemAttrs(map[string][]byte{"security.selinux": {1}}, func(string, []byte) error {
		called = true
		return nil
	}, clear); !failed || called {
		t.Fatal("protected attribute was attempted")
	}
}

func TestXattrClearInheritedAttrs(t *testing.T) {
	got := map[string][]byte{
		"user.extra": {}, "user.test": []byte("inherited"), "security.NTACL": {1, 2},
		"trusted.vendor": {3}, trimACL: {9}, accessACL: {7},
	}
	want := map[string][]byte{"user.test": []byte("source"), "security.NTACL": {4}, trimACL: {5}, accessACL: {6}}
	removed := map[string]bool{}
	remove := func(k string) error { removed[k] = true; delete(got, k); return nil }
	if failed, err := clearInheritedAttrs(got, want, remove); err != nil || failed != 0 {
		t.Fatal(err)
	}
	if len(removed) != 2 || !removed["user.extra"] || !removed["trusted.vendor"] {
		t.Fatal("only inherited extras may be removed")
	}
	for _, k := range []string{accessACL, trimACL, "user.test", "security.NTACL"} {
		if _, ok := got[k]; !ok {
			t.Fatalf("dedicated or source attribute removed: %s", k)
		}
	}
	for k, v := range want {
		got[k] = bytes.Clone(v)
	}
	if !maps.EqualFunc(got, want, bytes.Equal) {
		t.Fatal("source attributes were not restored exactly")
	}
	// Removal failures are counted for a safe best-effort warning, never an error.
	fail := func(string) error { return errors.New("private failure") }
	failed, err := clearInheritedAttrs(map[string][]byte{"user.extra": {1}}, want, fail)
	if err != nil || failed != 1 {
		t.Fatal("failed cleanup not reported as best effort")
	}
	called := false
	failed, err = clearInheritedAttrs(map[string][]byte{"security.selinux": {1}}, nil, func(string) error { called = true; return nil })
	if CodeOf(err) != CodeConflict || failed != 0 || called || strings.Contains(err.Error(), "security.selinux") {
		t.Fatal("unsafe inherited attribute was cleared instead of rejected")
	}
}

func TestXattrListBoundsAndRace(t *testing.T) {
	var names strings.Builder
	for i := 0; i < maxXattrCount+1; i++ {
		fmt.Fprintf(&names, "vendor.%d\x00", i)
		if i >= maxXattrCount-1 {
			_, err := snapshotXattrs([]byte(names.String()), func(string, []byte) (int, error) { return 0, nil })
			if (err != nil) != (i == maxXattrCount) {
				t.Fatal("incorrect count limit")
			}
		}
	}
	_, err := snapshotXattrs([]byte("vendor.opaque\x00"), func(_ string, b []byte) (int, error) {
		if b == nil {
			return 3, nil
		}
		return 2, nil
	})
	if CodeOf(err) != CodeConflict {
		t.Fatal("changed value size accepted")
	}
}

func TestAttrWarningEventSafe(t *testing.T) {
	t.Setenv("JAVSP_REPAIR_TEST_SANDBOX", "1")
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	m := &Manager{store: store, fs: &FileSystem{}}
	work := &WorkDir{attrWarnings: []string{attrWarnMode, attrWarnXattr, attrWarnXattr}}
	m.recordAttrWarnings("j_attr_warn", "replacing", work)
	if len(work.attrWarnings) != 0 {
		t.Fatal("warning tokens were not drained")
	}
	events, err := store.ListEvents("j_attr_warn", 10)
	if err != nil || len(events) != 1 {
		t.Fatalf("expected one safe warning event: %v %v", events, err)
	}
	if events[0].Stage != "replacing" || events[0].Code != "attr_warning_mode_xattr" {
		t.Fatalf("unexpected warning event: %+v", events[0])
	}
	m.recordAttrWarnings("j_attr_warn", "replacing", work)
	if events, _ := store.ListEvents("j_attr_warn", 10); len(events) != 1 {
		t.Fatal("empty warnings must not emit an event")
	}
}

func TestXattrSnapshotPolicy(t *testing.T) {
	for _, name := range []string{"system.trim_acl", "trusted.vendor_acl", "vendor.opaque", "user.DOSATTRIB", "user.binary", "security.NTACL", "system.posix_acl_access", "user." + strings.Repeat("x", 250)} {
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
