package crawlkit

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func makePNG(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x * 10), G: uint8(y * 10), B: 120, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestDownloadImageSuccessRefererAndAtomicWrite(t *testing.T) {
	pngBytes := makePNG(t, 16, 16)
	var gotReferer []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotReferer = append(gotReferer, r.Header.Get("Referer"))
		switch {
		case strings.Contains(r.URL.Path, "arzon"):
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngBytes)
		case strings.HasSuffix(r.URL.Path, "bad.jpg"):
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("not an image"))
		default:
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("Content-Length", "")
			_, _ = w.Write(pngBytes)
		}
	}))
	defer server.Close()
	dir := t.TempDir()
	dest := filepath.Join(dir, "cover.jpg")
	result, err := Download(context.Background(), server.URL+"/images/cover.jpg", dest, DownloadOptions{})
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	data, _ := os.ReadFile(dest)
	if !bytes.Equal(data, pngBytes) || result.Total != int64(len(pngBytes)) {
		t.Fatalf("downloaded content mismatch: total=%d len=%d", result.Total, len(data))
	}
	if gotReferer[0] != server.URL+"/" {
		t.Fatalf("default Referer = %q, want %q", gotReferer[0], server.URL+"/")
	}
	// arzon special Referer.
	arzonDest := filepath.Join(dir, "arzon.jpg")
	if _, err := Download(context.Background(), server.URL+"/arzon/x.jpg", arzonDest, DownloadOptions{}); err != nil {
		t.Fatal(err)
	}
	if gotReferer[1] != "https://www.arzon.jp/" {
		t.Fatalf("arzon Referer = %q", gotReferer[1])
	}
	// Non-image content type rejected, destination absent and temp cleaned.
	badDest := filepath.Join(dir, "bad.jpg")
	_, err = Download(context.Background(), server.URL+"/bad.jpg", badDest, DownloadOptions{})
	if err == nil || !strings.Contains(err.Error(), "非图片内容") {
		t.Fatalf("bad content type err = %v", err)
	}
	if _, statErr := os.Stat(badDest); !os.IsNotExist(statErr) {
		t.Fatal("bad download left destination")
	}
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		if strings.Contains(entry.Name(), ".part") {
			t.Fatalf("temp file left behind: %s", entry.Name())
		}
	}
}

func TestDownloadImageValidationAndLimits(t *testing.T) {
	tiny := makePNG(t, 4, 4)
	valid := makePNG(t, 16, 16)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		if r.URL.Path == "/tiny.jpg" {
			_, _ = w.Write(tiny)
			return
		}
		if r.URL.Path == "/now_printing.jpg" {
			_, _ = w.Write(valid)
			return
		}
		_, _ = w.Write(valid)
	}))
	defer server.Close()
	dir := t.TempDir()
	_, err := Download(context.Background(), server.URL+"/tiny.jpg", filepath.Join(dir, "tiny.jpg"), DownloadOptions{})
	if err == nil || !strings.Contains(err.Error(), "图片尺寸过小") {
		t.Fatalf("tiny image err = %v", err)
	}
	// Placeholder URL detected before use.
	_, err = Download(context.Background(), server.URL+"/now_printing.jpg", filepath.Join(dir, "p.jpg"), DownloadOptions{})
	if err == nil || !strings.Contains(err.Error(), "占位图") {
		t.Fatalf("placeholder err = %v", err)
	}
	// Content-Length over limit rejected.
	bigLenServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Content-Length", "999999999")
		_, _ = w.Write(valid)
	}))
	defer bigLenServer.Close()
	_, err = Download(context.Background(), bigLenServer.URL+"/big.jpg", filepath.Join(dir, "big.jpg"), DownloadOptions{})
	if err == nil || !strings.Contains(err.Error(), "exceeds maximum allowed size") {
		t.Fatalf("content length limit err = %v", err)
	}
	// Limit override also caps streamed size.
	_, err = Download(context.Background(), server.URL+"/ok.bin", filepath.Join(dir, "ok.bin"), DownloadOptions{MaxBytes: 10})
	if err == nil || !strings.Contains(err.Error(), "exceeds maximum allowed size") {
		t.Fatalf("stream limit err = %v", err)
	}
}

func TestDownloadContentLengthMismatchAndDeadline(t *testing.T) {
	valid := makePNG(t, 16, 16)
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: 200,
			Header: http.Header{
				"Content-Type":   []string{"image/png"},
				"Content-Length": []string{"100000"},
			},
			Body: io.NopCloser(bytes.NewReader(valid)), Request: req,
		}, nil
	})
	client := &http.Client{Transport: transport}
	dir := t.TempDir()
	_, err := Download(context.Background(), "http://fake.test/x.jpg", filepath.Join(dir, "x.jpg"), DownloadOptions{Client: client})
	if err == nil || !strings.Contains(err.Error(), "Incomplete download") {
		t.Fatalf("incomplete err = %v", err)
	}
	// Slow body hits download deadline and cleans temp.
	slowTransport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		pr, pw := io.Pipe()
		go func() {
			_, _ = pw.Write(valid[:10])
			time.Sleep(500 * time.Millisecond)
			_ = pw.Close()
		}()
		return &http.Response{
			StatusCode: 200, Header: http.Header{"Content-Type": []string{"image/png"}},
			Body: pr, Request: req,
		}, nil
	})
	slowClient := &http.Client{Transport: slowTransport}
	_, err = Download(context.Background(), "http://fake.test/slow.jpg", filepath.Join(dir, "slow.jpg"), DownloadOptions{
		Client: slowClient, Deadline: 50 * time.Millisecond,
	})
	if err == nil {
		t.Fatal("slow download should hit deadline")
	}
	if _, statErr := os.Stat(filepath.Join(dir, "slow.jpg")); !os.IsNotExist(statErr) {
		t.Fatal("slow download left destination")
	}
}

func TestDownloadLocalCopyBranch(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source.jpg")
	valid := makePNG(t, 16, 16)
	if err := os.WriteFile(source, valid, 0o644); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(dir, "dest.jpg")
	result, err := Download(context.Background(), source, dest, DownloadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(dest)
	if !bytes.Equal(data, valid) || result.Total != int64(len(valid)) {
		t.Fatalf("local copy mismatch")
	}
	if _, err := Download(context.Background(), filepath.Join(dir, "missing.jpg"), filepath.Join(dir, "x.jpg"), DownloadOptions{}); err == nil {
		t.Fatal("missing local source should fail")
	}
}

func TestCandidateURLAggregationHelpers(t *testing.T) {
	cases := []struct {
		in     string
		base   string
		want   string
		usable bool
	}{
		{"https://img.test/a.jpg", "", "https://img.test/a.jpg", true},
		{" https://img.test/a.jpg#frag ", "", "https://img.test/a.jpg", true},
		{"http://pics.dmm.co.jp/a//b.jpg", "", "https://pics.dmm.co.jp/a/b.jpg", true},
		{"https://img.test/now_printing.jpg", "", "", false},
		{"https://img.test/no-image.png", "", "", false},
		{"rel/path.jpg", "https://site.test/page", "https://site.test/rel/path.jpg", true},
		{"/local/file.jpg", "", "/local/file.jpg", true},
	}
	for _, tc := range cases {
		got, ok := CandidateURL(tc.in, tc.base)
		if ok != tc.usable || got != tc.want {
			t.Errorf("CandidateURL(%q,%q) = %q,%v want %q,%v", tc.in, tc.base, got, ok, tc.want, tc.usable)
		}
	}
	urls := NormalizeURLs([]string{"https://img.test/1.jpg", "https://img.test/1.jpg", "https://img.test/now_printing.jpg", "https://img.test/2.jpg"})
	if len(urls) != 2 || urls[0] != "https://img.test/1.jpg" || urls[1] != "https://img.test/2.jpg" {
		t.Fatalf("NormalizeURLs = %v", urls)
	}
	if err := ValidateImageBytes(makePNG(t, 8, 8), 8); err != nil {
		t.Fatalf("8x8 should validate: %v", err)
	}
	if err := ValidateImageBytes(makePNG(t, 8, 8), 9); err == nil {
		t.Fatal("8x8 below min_side 9 should fail")
	}
}

func TestDownloadErrorType(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "missing", 404)
	}))
	defer server.Close()
	_, err := Download(context.Background(), server.URL+"/x.jpg", filepath.Join(t.TempDir(), "x.jpg"), DownloadOptions{})
	var statusErr *HTTPStatusError
	if !errors.As(err, &statusErr) || statusErr.StatusCode != 404 {
		t.Fatalf("download status error = %v", err)
	}
}
