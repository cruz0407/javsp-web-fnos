package sites

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"javsp-go/internal/crawlkit"
	"javsp-go/internal/provider"
)

// hostRouter lets httptest replay fixtures for the real production hosts
// (www.prestige-av.com, www.dmm.co.jp, video.dmm.co.jp, api.video.dmm.co.jp,
// adult.contents.fc2.com, id.fc2.com) while keeping provider code free of
// test-only endpoint overrides and keeping MovieInfo URLs byte-identical to
// Python's output.
type hostRouter struct {
	addr      string
	transport *http.Transport
}

func (h *hostRouter) RoundTrip(req *http.Request) (*http.Response, error) {
	original := req
	clone := req.Clone(req.Context())
	local := *clone.URL
	local.Scheme = "http"
	local.Host = h.addr
	clone.URL = &local
	clone.Host = original.URL.Host
	resp, err := h.transport.RoundTrip(clone)
	if err != nil {
		return nil, err
	}
	// Preserve the production URL so Go's redirect resolution and
	// crawlkit.Response.URL match requests.Response.url in Python.
	resp.Request = original
	return resp, nil
}

type testSite struct {
	Server  *httptest.Server
	Factory *crawlkit.ClientFactory
}

func newTestSite(t *testing.T, handler http.HandlerFunc) *testSite {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatalf("parse test server url: %v", err)
	}
	transport := &http.Transport{Proxy: nil}
	t.Cleanup(transport.CloseIdleConnections)
	factory, err := crawlkit.NewClientFactory(crawlkit.ClientConfig{
		Timeout:   5 * time.Second,
		Retry:     1,
		Transport: &hostRouter{addr: parsed.Host, transport: transport},
	})
	if err != nil {
		t.Fatalf("NewClientFactory: %v", err)
	}
	return &testSite{Server: server, Factory: factory}
}

func (s *testSite) deps(cfg *crawlkit.ConfigView) provider.Deps {
	return provider.Deps{
		HTTP:    s.Factory,
		Cookies: crawlkit.NewCookieStore(""),
		Config:  cfg,
	}
}

func hardworkingConfig(hardworking bool) *crawlkit.ConfigView {
	return &crawlkit.ConfigView{Crawler: crawlkit.CrawlerSettings{Hardworking: hardworking}}
}

func readTestFile(t *testing.T, parts ...string) string {
	t.Helper()
	path := filepath.Join(append([]string{"testdata"}, parts...)...)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

func assertMovieGolden(t *testing.T, movie *provider.MovieInfo, goldenParts ...string) {
	t.Helper()
	golden := readTestFile(t, goldenParts...)
	var want any
	if err := json.Unmarshal([]byte(golden), &want); err != nil {
		t.Fatalf("decode golden %v: %v", goldenParts, err)
	}
	raw, err := json.Marshal(movie.ToMap())
	if err != nil {
		t.Fatalf("marshal movie: %v", err)
	}
	var got any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("decode movie json: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		gotPretty, _ := json.MarshalIndent(got, "", "  ")
		wantPretty, _ := json.MarshalIndent(want, "", "  ")
		t.Fatalf("golden mismatch for %v\n--- got ---\n%s\n--- want ---\n%s", goldenParts, gotPretty, wantPretty)
	}
}

func errorHealth(err error) string {
	if err == nil {
		return "ok"
	}
	return crawlkit.ClassifyException(err)
}

func requireCrawlError(t *testing.T, err error, kind provider.Kind) *provider.CrawlError {
	t.Helper()
	if err == nil {
		t.Fatalf("expected CrawlError kind=%s, got nil", kind)
	}
	var crawlErr *provider.CrawlError
	if !errors.As(err, &crawlErr) {
		t.Fatalf("expected *provider.CrawlError kind=%s, got %T: %v", kind, err, err)
	}
	if crawlErr.Kind != kind {
		t.Fatalf("kind = %s, want %s (reason=%q)", crawlErr.Kind, kind, crawlErr.Reason)
	}
	return crawlErr
}

func requireStatusError(t *testing.T, err error, status int) *crawlkit.HTTPStatusError {
	t.Helper()
	if err == nil {
		t.Fatalf("expected HTTPStatusError %d, got nil", status)
	}
	statusErr, ok := err.(*crawlkit.HTTPStatusError)
	if !ok {
		t.Fatalf("expected *crawlkit.HTTPStatusError %d, got %T: %v", status, err, err)
	}
	if statusErr.StatusCode != status {
		t.Fatalf("status = %d, want %d", statusErr.StatusCode, status)
	}
	return statusErr
}

func serveStatus(handler *http.HandlerFunc, status int, body string) {
	*handler = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

func assertContextAlive(t *testing.T, ctx context.Context) {
	t.Helper()
	if err := ctx.Err(); err != nil {
		t.Fatalf("context canceled: %v", err)
	}
}
