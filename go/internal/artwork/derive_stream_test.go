package artwork

import (
	"bytes"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// partialFailWriter sends up to limit bytes and then fails every write, like a
// client that disconnected mid-stream.
type partialFailWriter struct {
	header       http.Header
	status       int
	statusWrites int
	body         bytes.Buffer
	limit        int
	err          error
}

func (w *partialFailWriter) Header() http.Header { return w.header }

func (w *partialFailWriter) WriteHeader(status int) {
	w.statusWrites++
	if w.status == 0 {
		w.status = status
	}
}

func (w *partialFailWriter) Write(p []byte) (int, error) {
	if w.body.Len() >= w.limit {
		return 0, w.err
	}
	room := w.limit - w.body.Len()
	if len(p) > room {
		w.body.Write(p[:room])
		return room, w.err
	}
	return w.body.Write(p)
}

func TestServeFileStreamErrorDoesNotWriteSecondResponse(t *testing.T) {
	f := newTestFixture(t)
	w := &partialFailWriter{header: http.Header{}, limit: 512, err: errors.New("client gone")}
	if err := f.service.serveFile(w, f.poster, map[string]string{"Cache-Control": "private, no-cache"}, false); err != nil {
		t.Fatalf("serveFile returned %v after the response already started", err)
	}
	if w.statusWrites != 1 || w.status != http.StatusOK {
		t.Fatalf("status writes = %d status = %d, want one 200", w.statusWrites, w.status)
	}
	if bytes.Contains(w.body.Bytes(), []byte(`"detail"`)) {
		t.Fatalf("partial file response got a JSON error appended: %q", w.body.String())
	}
}

func TestBoxedDerivativeStreamErrorDoesNotServeOriginal(t *testing.T) {
	f := newTestFixture(t)
	// First request builds and caches the width=480 derivative.
	if rec := f.request(t, "GET", "/api/tasks/task-1/fanart/0?width=480", nil, ""); rec.Code != http.StatusOK {
		t.Fatalf("warm derivative status = %d body=%s", rec.Code, rec.Body.String())
	}
	info, err := os.Stat(f.fanart)
	if err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(f.fanart)
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest("GET", "/api/tasks/task-1/fanart/0?width=480", nil)
	w := &partialFailWriter{header: http.Header{}, limit: 256, err: errors.New("client gone")}
	if err := f.service.imageResponseInfoPortrait(w, req, f.fanart, info, false, 480, false); err != nil {
		t.Fatalf("imageResponseInfoPortrait returned %v after the response already started", err)
	}
	if w.statusWrites != 1 || w.status != http.StatusOK {
		t.Fatalf("status writes = %d status = %d, want one 200", w.statusWrites, w.status)
	}
	if len(w.body.Bytes()) > 256 {
		t.Fatalf("partial derivative response grew to %d bytes", len(w.body.Bytes()))
	}
	if bytes.Contains(w.body.Bytes(), original) {
		t.Fatal("original source bytes were appended after the partial derivative")
	}
}

// A pre-header failure reports started=false so callers may still fall back.
func TestServeArtworkFileMissingReportsNotStarted(t *testing.T) {
	f := newTestFixture(t)
	w := &partialFailWriter{header: http.Header{}, limit: 1 << 30, err: errors.New("unused")}
	started, err := f.service.serveArtworkFile(w, filepath.Join(f.dataDir, "missing.jpg"), "image/jpeg", nil, false)
	if err == nil || started {
		t.Fatalf("missing file: started=%v err=%v, want false/non-nil", started, err)
	}
	if w.statusWrites != 0 {
		t.Fatalf("missing file wrote %d statuses", w.statusWrites)
	}
}

// A derivative write failure before any response still falls back to the
// original file (baseline behaviour).
func TestBoxedDerivativeWriteFailureFallsBackToOriginal(t *testing.T) {
	f := newTestFixture(t)
	if rec := f.request(t, "GET", "/api/tasks/task-1/fanart/0?width=480", nil, ""); rec.Code != http.StatusOK {
		t.Fatalf("warm derivative status = %d", rec.Code)
	}
	info, err := os.Stat(f.fanart)
	if err != nil {
		t.Fatal(err)
	}
	// Replace every cached derivative with a directory so writing it fails
	// before any response bytes exist.
	entries, err := os.ReadDir(filepath.Join(f.dataDir, "thumbnails"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) == ".jpg" {
			path := filepath.Join(f.dataDir, "thumbnails", entry.Name())
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(path, 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	req, _ := http.NewRequest("GET", "/api/tasks/task-1/fanart/0?width=480", nil)
	w := &partialFailWriter{header: http.Header{}, limit: 1 << 30, err: errors.New("unused")}
	if err := f.service.imageResponseInfoPortrait(w, req, f.fanart, info, false, 480, false); err != nil {
		t.Fatalf("unexpected error %v", err)
	}
	original, err := os.ReadFile(f.fanart)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(w.body.Bytes(), original) {
		t.Fatalf("fallback body = %d bytes, want original %d bytes", w.body.Len(), len(original))
	}
	if w.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("Content-Type = %q", w.Header().Get("Content-Type"))
	}
}
