package artwork

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"javsp-go/internal/httpsrv"
)

// TestImageHTTPParityThroughMiddleware pins the wire behaviour of image
// responses (streamed by serveArtworkFile) through the real middleware chain:
// bytes, Content-Length, ETag, 304, Range pass-through, HEAD, gzip bypass and
// the JSON error path.
func TestImageHTTPParityThroughMiddleware(t *testing.T) {
	f := newTestFixture(t)
	original, err := os.ReadFile(f.backdrop)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	f.service.RegisterRoutes(mux)
	// Same middleware stack the assembled app applies (recover -> asset cache
	// -> gzip) so the wire assertions cover the real response path.
	srv := httptest.NewServer(httpsrv.New(httpsrv.Deps{}).WithMiddleware(mux))
	defer srv.Close()
	client := &http.Client{Transport: &http.Transport{DisableCompression: true}}
	defer client.CloseIdleConnections()

	// GET with Accept-Encoding: gzip must stay uncompressed and byte-exact.
	req, _ := http.NewRequest("GET", srv.URL+"/api/tasks/task-1/backdrop", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET status = %d", res.StatusCode)
	}
	if got := res.Header.Get("Content-Encoding"); got != "" {
		t.Fatalf("image Content-Encoding = %q, want empty", got)
	}
	if !bytesEqual(body, original) {
		t.Fatalf("body = %d bytes, want %d", len(body), len(original))
	}
	if got := res.Header.Get("Content-Length"); got != strconv.Itoa(len(original)) {
		t.Fatalf("Content-Length = %q, want %d", got, len(original))
	}
	if got := res.Header.Get("Accept-Ranges"); got != "bytes" {
		t.Fatalf("Accept-Ranges = %q", got)
	}
	if res.Header.Get("Last-Modified") == "" {
		t.Fatal("Last-Modified missing")
	}
	etag := res.Header.Get("ETag")
	if etag == "" {
		t.Fatal("ETag missing")
	}
	if got := res.Header.Get("Cache-Control"); got != "private, no-cache" {
		t.Fatalf("Cache-Control = %q", got)
	}

	// 304 with Accept-Encoding: gzip keeps ETag/Cache-Control and no body.
	req304, _ := http.NewRequest("GET", srv.URL+"/api/tasks/task-1/backdrop", nil)
	req304.Header.Set("Accept-Encoding", "gzip")
	req304.Header.Set("If-None-Match", etag)
	res304, err := client.Do(req304)
	if err != nil {
		t.Fatal(err)
	}
	body304, _ := io.ReadAll(res304.Body)
	_ = res304.Body.Close()
	if res304.StatusCode != http.StatusNotModified {
		t.Fatalf("304 status = %d", res304.StatusCode)
	}
	if len(body304) != 0 {
		t.Fatalf("304 body = %d bytes", len(body304))
	}
	if res304.Header.Get("ETag") != etag || res304.Header.Get("Cache-Control") != "private, no-cache" {
		t.Fatalf("304 headers = %v", res304.Header)
	}

	// Range is not interpreted by the Go port (same as the 3911c8dc baseline):
	// the full 200 body is returned with Accept-Ranges advertised.
	reqRange, _ := http.NewRequest("GET", srv.URL+"/api/tasks/task-1/backdrop", nil)
	reqRange.Header.Set("Accept-Encoding", "gzip")
	reqRange.Header.Set("Range", "bytes=0-99")
	resRange, err := client.Do(reqRange)
	if err != nil {
		t.Fatal(err)
	}
	bodyRange, _ := io.ReadAll(resRange.Body)
	_ = resRange.Body.Close()
	if resRange.StatusCode != http.StatusOK || !bytesEqual(bodyRange, original) {
		t.Fatalf("Range request = %d / %d bytes, want 200 / %d", resRange.StatusCode, len(bodyRange), len(original))
	}

	// HEAD returns the image headers and Content-Length with no body.
	reqHead, _ := http.NewRequest("HEAD", srv.URL+"/api/tasks/task-1/backdrop", nil)
	reqHead.Header.Set("Accept-Encoding", "gzip")
	resHead, err := client.Do(reqHead)
	if err != nil {
		t.Fatal(err)
	}
	bodyHead, _ := io.ReadAll(resHead.Body)
	_ = resHead.Body.Close()
	if resHead.StatusCode != http.StatusOK {
		t.Fatalf("HEAD status = %d", resHead.StatusCode)
	}
	if len(bodyHead) != 0 {
		t.Fatalf("HEAD body = %d bytes", len(bodyHead))
	}
	if got := resHead.Header.Get("Content-Length"); got != strconv.Itoa(len(original)) {
		t.Fatalf("HEAD Content-Length = %q, want %d", got, len(original))
	}
	if resHead.Header.Get("ETag") != etag {
		t.Fatalf("HEAD ETag = %q", resHead.Header.Get("ETag"))
	}

	// Boxed still route: derivative bytes stream and match its own ETag.
	reqFanart, _ := http.NewRequest("GET", srv.URL+"/api/tasks/task-1/fanart/0?width=480", nil)
	reqFanart.Header.Set("Accept-Encoding", "gzip")
	resFanart, err := client.Do(reqFanart)
	if err != nil {
		t.Fatal(err)
	}
	bodyFanart, _ := io.ReadAll(resFanart.Body)
	_ = resFanart.Body.Close()
	if resFanart.StatusCode != http.StatusOK || len(bodyFanart) == 0 {
		t.Fatalf("fanart status = %d bytes = %d", resFanart.StatusCode, len(bodyFanart))
	}
	if got := resFanart.Header.Get("Content-Encoding"); got != "" {
		t.Fatalf("fanart Content-Encoding = %q", got)
	}
	if got := resFanart.Header.Get("Content-Length"); got != strconv.Itoa(len(bodyFanart)) {
		t.Fatalf("fanart Content-Length = %q, want %d", got, len(bodyFanart))
	}

	// JSON error path stays intact with Accept-Encoding: gzip.
	reqErr, _ := http.NewRequest("GET", srv.URL+"/api/tasks/task-1/fanart/9", nil)
	reqErr.Header.Set("Accept-Encoding", "gzip")
	resErr, err := client.Do(reqErr)
	if err != nil {
		t.Fatal(err)
	}
	bodyErr, _ := io.ReadAll(resErr.Body)
	_ = resErr.Body.Close()
	if resErr.StatusCode != http.StatusNotFound {
		t.Fatalf("missing fanart status = %d", resErr.StatusCode)
	}
	if got := resErr.Header.Get("Content-Type"); got != "application/json" {
		t.Fatalf("error Content-Type = %q", got)
	}
	if len(bodyErr) == 0 || bodyErr[0] != '{' {
		t.Fatalf("error body not JSON: %q", string(bodyErr))
	}
}

func bytesEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// rawHeadExtra sends a HEAD over a raw TCP connection and returns the bytes
// that follow the response headers (net/http's HEAD write-eating must leave
// none on the wire).
func rawHeadExtra(t *testing.T, addr, path, acceptEncoding string) (*http.Response, []byte) {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	req := "HEAD " + path + " HTTP/1.1\r\nHost: x\r\nConnection: close\r\n"
	if acceptEncoding != "" {
		req += "Accept-Encoding: " + acceptEncoding + "\r\n"
	}
	req += "\r\n"
	if _, err := conn.Write([]byte(req)); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: "HEAD"})
	if err != nil {
		t.Fatal(err)
	}
	var extra []byte
	buf := make([]byte, 4096)
	for {
		n, readErr := br.Read(buf)
		extra = append(extra, buf[:n]...)
		if readErr != nil {
			break
		}
	}
	return resp, extra
}

func TestHeadImageResponseSendsNoBodyOnWire(t *testing.T) {
	f := newTestFixture(t)
	original, err := os.ReadFile(f.backdrop)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	f.service.RegisterRoutes(mux)
	srv := httptest.NewServer(httpsrv.New(httpsrv.Deps{}).WithMiddleware(mux))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")

	for _, ae := range []string{"", "gzip"} {
		resp, extra := rawHeadExtra(t, addr, "/api/tasks/task-1/backdrop", ae)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("Accept-Encoding=%q status = %d", ae, resp.StatusCode)
		}
		if len(extra) != 0 {
			t.Fatalf("Accept-Encoding=%q HEAD leaked %d body bytes onto the wire", ae, len(extra))
		}
		if got := resp.Header.Get("Content-Length"); got != strconv.Itoa(len(original)) {
			t.Fatalf("Accept-Encoding=%q Content-Length = %q, want %d", ae, got, len(original))
		}
		if resp.Header.Get("ETag") == "" || resp.Header.Get("Content-Type") != "image/jpeg" {
			t.Fatalf("Accept-Encoding=%q headers = %v", ae, resp.Header)
		}
		if got := resp.Header.Get("Content-Encoding"); got != "" {
			t.Fatalf("Accept-Encoding=%q Content-Encoding = %q", ae, got)
		}
	}
}
