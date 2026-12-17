package crawlone

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"javsp-go/internal/crawlkit"
	"javsp-go/internal/crawler/sites"
	"javsp-go/internal/provider"
)

// rewriteTransport redirects every request host to the replay server (the
// sites parity tests use the same mechanism; zero external network).
type rewriteTransport struct {
	host string
	base http.RoundTripper
}

func (t *rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	wire := req.Clone(req.Context())
	wire.URL.Scheme = "http"
	wire.URL.Host = t.host
	wire.Host = t.host
	resp, err := t.base.RoundTrip(wire)
	if err != nil {
		return nil, err
	}
	if resp != nil && resp.Request != nil && resp.Request.URL != nil {
		mapped := *resp.Request.URL
		mapped.Scheme = req.URL.Scheme
		mapped.Host = req.URL.Host
		rc := *resp.Request
		rc.URL = &mapped
		resp.Request = &rc
	}
	return resp, nil
}

// TestDefaultRegistryWiresAllSites verifies crawl-one's default registry is
// the explicit sites.RegisterAll list (P1 13 + P2 3 = 16 sites).
func TestDefaultRegistryWiresAllSites(t *testing.T) {
	registry, err := defaultRegistry()
	if err != nil {
		t.Fatalf("defaultRegistry: %v", err)
	}
	want := []string{
		"airavfix", "arzon", "arzon_iv", "avsox", "avwiki", "dl_getchu",
		"fc2fan", "fc2ppvdb", "gyutto", "jav321fix", "javmenu", "mgstage", "njav",
		"fanza", "fc2", "prestige",
	}
	names := registry.Names()
	if len(names) != len(want) {
		t.Fatalf("registered %d providers, want %d: %v", len(names), len(want), names)
	}
	for _, name := range want {
		if !registry.Has(name) {
			t.Errorf("missing provider %s", name)
		}
	}
	// P3 sites are not ported yet and must stay absent.
	for _, name := range []string{"jabusfix", "javdbfix", "javlibfix", "javlib"} {
		if registry.Has(name) {
			t.Errorf("P3 provider %s registered too early", name)
		}
	}
}

// TestCrawlOneDebug verifies the read-only crawl-one command works against a
// real P1 provider from the sites registry (httptest replay, zero network).
// Moved here from sites/parity_test.go when crawl-one gained the sites
// default registry (import cycle).
func TestCrawlOneDebug(t *testing.T) {
	fixture, err := os.ReadFile(filepath.Join("..", "crawler", "sites", "testdata", "javmenu", "ipx-177.html"))
	if err != nil {
		t.Fatalf("fixture: %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/IPX-177" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(fixture)
	}))
	defer srv.Close()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	factory, err := crawlkit.NewClientFactory(crawlkit.ClientConfig{
		Timeout:   10 * time.Second,
		Retry:     1,
		Transport: &rewriteTransport{host: u.Host, base: http.DefaultTransport},
	})
	if err != nil {
		t.Fatal(err)
	}
	registry, err := sites.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := RunWithOptions(context.Background(),
		[]string{"--crawler", "javmenu", "--dvdid", "IPX-177"}, &stdout, &stderr,
		Options{Registry: registry, Deps: provider.Deps{HTTP: factory, Config: &crawlkit.ConfigView{}}})
	if code != ExitOK {
		t.Fatalf("crawl-one exit = %d, stderr=%s", code, stderr.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		t.Fatalf("crawl-one output not JSON: %v", err)
	}
	if payload["dvdid"] != "IPX-177" {
		t.Errorf("crawl-one dvdid = %v", payload["dvdid"])
	}
}

// TestCrawlOneUnregisteredP3 verifies unported names keep the frozen absent
// message/exit code even with the sites registry wired in.
func TestCrawlOneUnregisteredP3(t *testing.T) {
	factory, _ := crawlkit.NewClientFactory(crawlkit.ClientConfig{})
	var stdout, stderr bytes.Buffer
	code := RunWithOptions(context.Background(),
		[]string{"--crawler", "javlib", "--dvdid", "ABC-001"}, &stdout, &stderr,
		Options{Registry: mustDefaultRegistry(t), Deps: provider.Deps{HTTP: factory}})
	if code != ExitProviderAbsent {
		t.Fatalf("exit = %d, want %d (stderr=%s)", code, ExitProviderAbsent, stderr.String())
	}
	if !bytes.Contains(stderr.Bytes(), []byte("尚未实现或未注册")) {
		t.Fatalf("stderr = %s", stderr.String())
	}
}

func mustDefaultRegistry(t *testing.T) *provider.Registry {
	t.Helper()
	registry, err := defaultRegistry()
	if err != nil {
		t.Fatal(err)
	}
	return registry
}