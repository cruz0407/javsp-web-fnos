package fnos

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStoreImageSanitizesAndShards(t *testing.T) {
	dir := t.TempDir()
	content := []byte("jpeg-bytes")
	if rel := StoreImage(nil, dir, "actor-123", "act"); rel != "" {
		t.Errorf("empty content rel = %q, want empty", rel)
	}
	if rel := StoreImage(content, dir, "abc", "act"); rel != "" {
		t.Errorf("short sanitized key rel = %q, want empty", rel)
	}
	// Non [A-Za-z0-9._-] characters are stripped before computing the shard.
	rel := StoreImage(content, dir, "9b/3c?act or-xxx", "act")
	if rel != "/9b/3c/act-9b3cactor-xxx.webp" {
		t.Errorf("rel = %q, want /9b/3c/act-9b3cactor-xxx.webp", rel)
	}
	target := TargetPath(dir, rel)
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("stored file missing: %v", err)
	}
	if !bytes.Equal(data, content) {
		t.Error("stored bytes differ")
	}
	// fnOS picks files by extension and does not validate the container, so
	// JPEG bytes under the .webp suffix are the documented behaviour.
	if !strings.HasSuffix(rel, ".webp") {
		t.Errorf("stored rel = %q, want .webp suffix", rel)
	}
	if got := StoreImage(content, dir, "key-with_underscore.1", ""); got != "/ke/y-/act-key-with_underscore.1.webp" && !strings.HasPrefix(got, "/ke/y-/act-") {
		t.Errorf("default prefix path = %q", got)
	}
}

func TestDownloadImageSemantics(t *testing.T) {
	var seenUA string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenUA = r.Header.Get("User-Agent")
		switch r.URL.Path {
		case "/ok":
			if r.URL.Query().Get("big") == "1" {
				_, _ = w.Write(bytes.Repeat([]byte("x"), 64))
				return
			}
			_, _ = w.Write([]byte("image-bytes"))
		case "/empty":
			w.WriteHeader(http.StatusOK)
		case "/missing":
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	got := DownloadImage(server.URL+"/ok", "", 5, 1024)
	if string(got) != "image-bytes" {
		t.Errorf("download = %q", got)
	}
	if !strings.Contains(seenUA, "Chrome/122") {
		t.Errorf("User-Agent = %q, want Chrome/122 UA", seenUA)
	}
	if DownloadImage(server.URL+"/ok?big=1", "", 5, 16) != nil {
		t.Error("oversized image must be rejected")
	}
	if DownloadImage(server.URL+"/empty", "", 5, 1024) != nil {
		t.Error("empty body must be rejected")
	}
	if DownloadImage(server.URL+"/missing", "", 5, 1024) != nil {
		t.Error("non-200 must be rejected")
	}
	if DownloadImage("", "", 5, 1024) != nil {
		t.Error("empty URL must be rejected")
	}
	// Invalid proxy is rejected rather than silently bypassed.
	if DownloadImage(server.URL+"/ok", "://bad-proxy", 5, 1024) != nil {
		t.Error("invalid proxy must not perform a direct request")
	}
}

func TestFetchAndStoreAvatar(t *testing.T) {
	dir := t.TempDir()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("avatar-bytes"))
	}))
	defer server.Close()
	rel := FetchAndStore(server.URL, dir, "abcdef1234", "", 5, 1024)
	if rel != "/ab/cd/act-abcdef1234.webp" {
		t.Errorf("avatar rel = %q, want /ab/cd/act-abcdef1234.webp", rel)
	}
	if _, err := os.Stat(filepath.Join(dir, "ab", "cd", "act-abcdef1234.webp")); err != nil {
		t.Errorf("avatar file missing: %v", err)
	}
	if rel := FetchAndStore(server.URL, dir, "ab", "", 5, 1024); rel != "" {
		t.Errorf("short key rel = %q, want empty", rel)
	}
}
