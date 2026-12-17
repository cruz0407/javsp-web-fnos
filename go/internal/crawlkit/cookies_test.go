package crawlkit

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"javsp-go/internal/sidecar"
)

func TestCookieStoreSnapshotMatchingAndReload(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "task-cookiecloud.json")
	payload := map[string]any{
		"javbus.com": map[string]any{
			"dv":  map[string]any{"value": "1", "domain": ".javbus.com", "path": "/"},
			"sid": map[string]any{"value": "abc", "httpOnly": true},
		},
		"example.test": map[string]any{
			"shared": map[string]any{"value": "short"},
		},
		"sub.example.test": map[string]any{
			"shared": map[string]any{"value": "long"},
			"extra":  "flat-value",
		},
	}
	data, _ := json.Marshal(payload)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	store := NewCookieStore(path)
	cookies := store.FlatForURL("https://www.javbus.com/ABC-001")
	if cookies["dv"] != "1" || cookies["sid"] != "abc" {
		t.Fatalf("javbus cookies = %v", cookies)
	}
	if got := store.FlatForURL("https://unrelated.test/"); len(got) != 0 {
		t.Fatalf("unrelated cookies = %v", got)
	}
	sub := store.FlatForURL("https://api.sub.example.test/x")
	if sub["shared"] != "long" || sub["extra"] != "flat-value" {
		t.Fatalf("specific domain override = %v", sub)
	}
	entries := store.EntriesForURL("https://www.javbus.com/")
	if entries["dv"].Domain != ".javbus.com" || !entries["sid"].HTTPOnly {
		t.Fatalf("entries = %+v", entries)
	}
	browser := BrowserPayload(store.Load(), "https://www.javbus.com/", map[string]string{"sid": "override"})
	if browser["sid"] != "override" {
		t.Fatalf("browser payload extra override = %v", browser)
	}
	dvEntry, ok := browser["dv"].(map[string]any)
	if !ok || dvEntry["value"] != "1" || dvEntry["httpOnly"] != false {
		t.Fatalf("browser metadata = %v", browser["dv"])
	}
	// mtime change reloads.
	updated := map[string]any{"javbus.com": map[string]any{"dv": map[string]any{"value": "2"}}}
	updatedData, _ := json.Marshal(updated)
	future := time.Now().Add(2 * time.Second)
	if err := os.WriteFile(path, updatedData, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, future, future); err != nil {
		t.Fatal(err)
	}
	if got := store.FlatForURL("https://www.javbus.com/"); got["dv"] != "2" || got["sid"] != "" {
		t.Fatalf("reloaded cookies = %v", got)
	}
	// Missing and invalid files behave like Python ({}).
	if got := NewCookieStore(filepath.Join(dir, "missing.json")).Load(); len(got) != 0 {
		t.Fatalf("missing file cookies = %v", got)
	}
	badPath := filepath.Join(dir, "bad.json")
	_ = os.WriteFile(badPath, []byte("{not json"), 0o600)
	if got := NewCookieStore(badPath).Load(); len(got) != 0 {
		t.Fatalf("invalid file cookies = %v", got)
	}
	if len(NewCookieStore("").Load()) != 0 {
		t.Fatal("empty path should be empty")
	}
}

func TestCookieDomainHelpers(t *testing.T) {
	if !DomainMatches("www.javbus.com", "javbus.com") || !DomainMatches("javbus.com", "javbus.com") {
		t.Fatal("domain match failed")
	}
	if DomainMatches("eviljavbus.com", "javbus.com") {
		t.Fatal("suffix without dot must not match")
	}
	if got := HostFromSite("www.JavBus.com"); got != "www.javbus.com" {
		t.Fatalf("HostFromSite domain = %q", got)
	}
	if got := HostFromSite("https://Sub.Example.test/path"); got != "sub.example.test" {
		t.Fatalf("HostFromSite url = %q", got)
	}
	if HostFromSite("") != "" {
		t.Fatal("empty site host")
	}
}

func TestSitePoolRotationMatchesPythonPopOrder(t *testing.T) {
	pool := NewSitePool(
		PoolEntry{Profile: "p1", Site: "javbus.com", Cookies: map[string]string{"sid": "one"}},
		PoolEntry{Profile: "p2", Site: "www.javbus.com", Cookies: map[string]string{"sid": "two"}},
		PoolEntry{Profile: "p3", Site: "javdb.com", Cookies: map[string]string{"sid": "three"}},
	)
	pool.Add(PoolEntry{Profile: "empty", Site: "javbus.com", Cookies: nil})
	if pool.Len() != 3 {
		t.Fatalf("Len = %d", pool.Len())
	}
	entry, ok := pool.NextForHosts("javbus.com")
	if !ok || entry.Profile != "p2" {
		t.Fatalf("NextForHosts = %+v, %v", entry, ok)
	}
	entry, ok = pool.NextForHosts("javbus.com")
	if !ok || entry.Profile != "p1" {
		t.Fatalf("second NextForHosts = %+v, %v", entry, ok)
	}
	if _, ok := pool.NextForHosts("javbus.com"); ok {
		t.Fatal("pool should have no javbus entries left")
	}
	entry, ok = pool.Pop()
	if !ok || entry.Profile != "p3" {
		t.Fatalf("Pop = %+v, %v", entry, ok)
	}
	if pool.Len() != 0 {
		t.Fatal("pool not empty")
	}
	if _, ok := pool.Pop(); ok {
		t.Fatal("empty pool pop should fail")
	}
	// Snapshot order preserved.
	ordered := NewSitePool(PoolEntry{Profile: "a", Cookies: map[string]string{"x": "1"}}, PoolEntry{Profile: "b", Cookies: map[string]string{"x": "2"}})
	snap := ordered.Snapshot()
	if len(snap) != 2 || snap[0].Profile != "a" || snap[1].Profile != "b" {
		t.Fatalf("snapshot = %+v", snap)
	}
	// Direct cookies map compatibility.
	direct := sidecar.Cookies{"javbus.com": {"dv": {Value: "1", Domain: ".javbus.com", Path: "/"}}}
	if got := CookiesForURL(direct, "https://javbus.com/x"); got["dv"] != "1" {
		t.Fatalf("direct cookies = %v", got)
	}
}
