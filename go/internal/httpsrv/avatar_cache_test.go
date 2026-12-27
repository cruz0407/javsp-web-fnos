package httpsrv

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const avatarTestURL = "https://raw.githubusercontent.com/fixture/"

type avatarMock func(*http.Request) (*http.Response, error)

func (f avatarMock) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func avatarReply(data []byte) *http.Response {
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"image/png"}}, Body: io.NopCloser(bytes.NewReader(data))}
}
func avatarFixture(t *testing.T) []byte {
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}
func avatarRequest(s *Server, id, method, key, value string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(method, "/", nil)
	r.SetPathValue("avatar_id", id)
	if key != "" {
		r.Header.Set(key, value)
	}
	if e := s.AvatarImageHandler(w, r); e != nil {
		w.WriteHeader(e.Status)
	}
	return w
}
func TestAvatarCache(t *testing.T) {
	data := avatarFixture(t)
	var calls atomic.Int32
	d := Deps{WebDir: t.TempDir(), DataDir: t.TempDir(), AvatarCatalog: []AvatarEntry{{ID: "a", URL: avatarTestURL + "a"}}, AvatarTransport: avatarMock(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		time.Sleep(30 * time.Millisecond)
		return avatarReply(data), nil
	})}
	s := New(d)
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := avatarRequest(s, "a", "GET", "", "")
			if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), data) {
				t.Errorf("miss %d", w.Code)
			}
		}()
	}
	wg.Wait()
	s = New(d)
	w := avatarRequest(s, "a", "HEAD", "", "")
	h := w.Header()
	if w.Code != 200 || w.Body.Len() != 0 || h.Get("ETag") == "" || h.Get("Last-Modified") == "" || h.Get("Cache-Control") == "" || h.Get("Content-Type") != "image/png" {
		t.Fatal(w.Code, h)
	}
	if avatarRequest(s, "a", "GET", "If-None-Match", h.Get("ETag")).Code != 304 || avatarRequest(s, "a", "GET", "Range", "bytes=0-2").Code != 206 || calls.Load() != 1 {
		t.Fatal("cache, conditional or range failure", calls.Load())
	}
	dir := filepath.Join(d.WebDir, "assets", "avatars")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.webp"), []byte("bundle"), 0600); err != nil {
		t.Fatal(err)
	}
	if avatarRequest(s, "a", "GET", "", "").Body.String() != "bundle" {
		t.Fatal("bundle did not win")
	}
}
func TestAvatarRejected(t *testing.T) {
	for _, kind := range []string{"invalid", "large", "mime", "status", "timeout", "redirect", "host", "../unsafe"} {
		t.Run(kind, func(t *testing.T) {
			data := avatarFixture(t)
			var calls atomic.Int32
			u := avatarTestURL
			want := int32(1)
			if kind == "host" {
				u = "https://127.0.0.1/"
				want = 0
			}
			if kind == "../unsafe" {
				want = 0
			}
			s := New(Deps{WebDir: t.TempDir(), DataDir: t.TempDir(), AvatarCatalog: []AvatarEntry{{ID: kind, URL: u}}, AvatarTransport: avatarMock(func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				resp := avatarReply(data)
				switch kind {
				case "invalid":
					resp = avatarReply([]byte("invalid"))
				case "large":
					resp = avatarReply(make([]byte, avatarMaxBytes+1))
				case "mime":
					resp.Header.Set("Content-Type", "text/html")
				case "status":
					resp.StatusCode = 500
				case "timeout":
					<-r.Context().Done()
					return nil, r.Context().Err()
				case "redirect":
					resp.StatusCode = 302
					resp.Header.Set("Location", "https://127.0.0.1/")
				}
				return resp, nil
			})})
			if kind == "timeout" {
				s.avatarCache.client.Timeout = 20 * time.Millisecond
			}
			for i := 0; i < 2; i++ {
				if w := avatarRequest(s, kind, "GET", "", ""); w.Code != 404 || w.Header().Get("Location") != "" {
					t.Fatal(w.Code)
				}
			}
			if calls.Load() != want {
				t.Fatal(calls.Load())
			}
		})
	}
}
func TestAvatarGroupPrefetch(t *testing.T) {
	var catalog []AvatarEntry
	var names []any
	for i := 0; i < 10; i++ {
		id := fmt.Sprintf("fixture%d", i)
		catalog = append(catalog, AvatarEntry{ID: id, Name: id, Source: "gfriends", URL: avatarTestURL + id})
		if i < 9 {
			names = append(names, id)
		}
	}
	var active, calls atomic.Int32
	data := avatarFixture(t)
	s := New(Deps{WebDir: t.TempDir(), DataDir: t.TempDir(), AvatarCatalog: catalog, AvatarTransport: avatarMock(func(r *http.Request) (*http.Response, error) {
		if active.Add(1) > 4 || r.URL.Path == "/fixture/fixture9" {
			t.Error("prefetch scope or concurrency")
		}
		defer active.Add(-1)
		calls.Add(1)
		time.Sleep(15 * time.Millisecond)
		return avatarReply(data), nil
	})})
	bundle := filepath.Join(s.WebDir(), "assets", "avatars")
	if err := os.MkdirAll(bundle, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, "fixture0.webp"), data, 0600); err != nil {
		t.Fatal(err)
	}
	item := NewOrderedMap().Set("progress", NewOrderedMap().Set("metadata", NewOrderedMap().Set("actress", names)))
	entry := &collectionEntry{items: []*OrderedMap{item}, keys: map[string][][]string{}, groups: map[string][]*OrderedMap{}}
	s.lib.groupSnapshot(entry, "actress", nil)
	s.avatarCache.work.Wait()
	s = New(s.Deps)
	entry.groups = map[string][]*OrderedMap{}
	s.lib.groupSnapshot(entry, "actress", nil)
	s.avatarCache.work.Wait()
	if calls.Load() != 8 {
		t.Fatal(calls.Load())
	}
}
