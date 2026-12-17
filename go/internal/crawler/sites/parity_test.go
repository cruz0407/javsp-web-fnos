package sites

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"javsp-go/internal/crawlkit"
	"javsp-go/internal/crawlone"
	"javsp-go/internal/crawler"
	"javsp-go/internal/provider"
)

// capturingServer records request method/path/headers/body for special-case assertions.
type capturingServer struct {
	srv      *httptest.Server
	requests []capturedRequest
	fixture  string
	status   int
}

type capturedRequest struct {
	method string
	path   string
	query  string
	header http.Header
	body   string
}

func newCapturingServer(t *testing.T, fixture string, status int) *capturingServer {
	t.Helper()
	cs := &capturingServer{fixture: fixture, status: status}
	cs.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := os.ReadFile(filepath.Join("testdata", cs.fixture))
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(r.Body)
		cs.requests = append(cs.requests, capturedRequest{
			method: r.Method, path: r.URL.Path, query: r.URL.RawQuery,
			header: r.Header.Clone(), body: buf.String(),
		})
		if cs.status != 0 && cs.status != 200 {
			w.WriteHeader(cs.status)
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(cs.srv.Close)
	return cs
}

func (cs *capturingServer) deps(t *testing.T, cfg *crawlkit.ConfigView) provider.Deps {
	t.Helper()
	u, _ := url.Parse(cs.srv.URL)
	fac, err := crawlkit.NewClientFactory(crawlkit.ClientConfig{
		Timeout: 10 * time.Second, Retry: 1,
		Transport: &rewriteTransport{host: u.Host, base: http.DefaultTransport},
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg == nil {
		cfg = defaultReplayConfig()
	}
	return provider.Deps{HTTP: fac, Config: cfg}
}

// TestJav321PostForm verifies the search is a POST form (sn=<id>), not a GET.
func TestJav321PostForm(t *testing.T) {
	cs := newCapturingServer(t, "jav321fix/ipx-177.html", 200)
	movie, err := runReplay(t, "jav321fix", "IPX-177", cs.deps(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	assertGolden(t, movie, "jav321fix_IPX-177")
	if len(cs.requests) == 0 {
		t.Fatal("no request captured")
	}
	first := cs.requests[0]
	if first.method != http.MethodPost {
		t.Errorf("jav321 search method = %s, want POST", first.method)
	}
	if first.path != "/search" {
		t.Errorf("jav321 search path = %s, want /search", first.path)
	}
	if !strings.Contains(first.body, "sn=IPX-177") {
		t.Errorf("jav321 form body missing sn=IPX-177: %q", first.body)
	}
	if ct := first.header.Get("Content-Type"); !strings.Contains(ct, "application/x-www-form-urlencoded") {
		t.Errorf("jav321 content-type = %q, want form-urlencoded", ct)
	}
}

// TestMgstageFixedCookie verifies the adc=1 age cookie is sent on every request.
func TestMgstageFixedCookie(t *testing.T) {
	cs := newCapturingServer(t, "mgstage/abp-647.html", 200)
	// serve the sample API JSON for the hardworking request
	cs.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(r.Body)
		cs.requests = append(cs.requests, capturedRequest{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, header: r.Header.Clone(), body: buf.String()})
		if strings.Contains(r.URL.Path, "sampleRespons.php") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"url":"https://sample.mgstage.com/sample/prestige/abp/647/ABP-647.ism/request?uid=XXX&pid=XXX"}`))
			return
		}
		body, _ := os.ReadFile(filepath.Join("testdata", "mgstage/abp-647.html"))
		_, _ = w.Write(body)
	})
	movie, err := runReplay(t, "mgstage", "ABP-647", cs.deps(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	assertGolden(t, movie, "mgstage_ABP-647")
	for _, req := range cs.requests {
		if !strings.Contains(req.header.Get("Cookie"), "adc=1") {
			t.Errorf("mgstage request %s missing adc=1 cookie: %q", req.path, req.header.Get("Cookie"))
		}
	}
}

// TestArzonAgeCheck verifies the one-shot age-check GET and adc cookie propagation.
func TestArzonAgeCheck(t *testing.T) {
	var reqs []capturedRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqs = append(reqs, capturedRequest{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, header: r.Header.Clone()})
		switch r.URL.Path {
		case "/index.php":
			w.Header().Add("Set-Cookie", "adc=1; Path=/")
			_, _ = w.Write([]byte("<html></html>"))
		case "/itemlist.html":
			body, _ := os.ReadFile(filepath.Join("testdata", "arzon/sone-273-search.html"))
			_, _ = w.Write(body)
		case "/item_1782451.html":
			body, _ := os.ReadFile(filepath.Join("testdata", "arzon/sone-273-detail.html"))
			_, _ = w.Write(body)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	fac, _ := crawlkit.NewClientFactory(crawlkit.ClientConfig{Timeout: 10 * time.Second, Retry: 1,
		Transport: &rewriteTransport{host: u.Host, base: http.DefaultTransport}})
	reg, _ := NewRegistry()
	reg.SetDeps(provider.Deps{HTTP: fac, Config: defaultReplayConfig()})
	b, _ := reg.Get("arzon")
	m := provider.NewMovieInfo("SONE-273")
	if err := b.(provider.MovieParser).Parse(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	assertGolden(t, m, "arzon_SONE-273")
	var sawAgeCheck, sawSearchCookie bool
	for _, req := range reqs {
		if req.path == "/index.php" && strings.Contains(req.query, "adult_customer_agecheck") && strings.Contains(req.query, "agecheck=1") {
			sawAgeCheck = true
		}
		if req.path == "/itemlist.html" && strings.Contains(req.header.Get("Cookie"), "adc=1") {
			sawSearchCookie = true
		}
	}
	if !sawAgeCheck {
		t.Error("arzon: age-check GET (adult_customer_agecheck&agecheck=1) not observed")
	}
	if !sawSearchCookie {
		t.Error("arzon: search request did not carry adc=1 cookie")
	}
}

// TestArzonDownloadReferer verifies crawlkit download uses the arzon Referer.
func TestArzonDownloadReferer(t *testing.T) {
	var gotReferer string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotReferer = r.Header.Get("Referer")
		w.Header().Set("Content-Type", "image/jpeg")
		// 1x1 not required; download validates image only for image suffixes.
		_, _ = w.Write([]byte("not-an-image-but-suffix-is-txt"))
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	client := &http.Client{Transport: &rewriteTransport{host: u.Host, base: http.DefaultTransport}}
	out := filepath.Join(t.TempDir(), "cover.txt")
	_, err := crawlkit.Download(context.Background(), "https://www.arzon.jp/image/x.jpg", out,
		crawlkit.DownloadOptions{Client: client, MinImageSide: 0})
	// .jpg suffix triggers image validation which fails on non-image; Referer is
	// set before the request regardless, so assert it even if validation errors.
	_ = err
	if gotReferer != "https://www.arzon.jp/" {
		t.Errorf("arzon download Referer = %q, want https://www.arzon.jp/", gotReferer)
	}
}

// TestFc2fanLocalMirror verifies local-mirror parsing and local preview paths.
func TestFc2fanLocalMirror(t *testing.T) {
	localDir, err := filepath.Abs(filepath.Join("testdata", "fc2fan", "local"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := defaultReplayConfig()
	cfg.Crawler.FC2FanLocalPath = localDir
	reg, _ := NewRegistry()
	reg.SetDeps(provider.Deps{Config: cfg})
	b, _ := reg.Get("fc2fan")
	m := provider.NewMovieInfo("FC2-1879420")
	if err := b.(provider.MovieParser).Parse(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	if m.Title == nil || *m.Title == "" {
		t.Fatal("fc2fan local: empty title")
	}
	want := []string{pythonPathJoin(localDir, "thumbs/1.jpg"), pythonPathJoin(localDir, "thumbs/2.jpg")}
	if len(m.PreviewPics) != len(want) {
		t.Fatalf("fc2fan local preview count = %d, want %d", len(m.PreviewPics), len(want))
	}
	for i, w := range want {
		if m.PreviewPics[i] != w {
			t.Errorf("fc2fan local preview[%d] = %q, want %q", i, m.PreviewPics[i], w)
		}
	}
	if m.Cover == nil || *m.Cover != want[0] {
		t.Errorf("fc2fan local cover = %v, want %q", m.Cover, want[0])
	}
	// Local path download uses the copy branch (no network). Use a non-image
	// suffix so the copy is not subject to image decoding validation.
	src := filepath.Join(t.TempDir(), "src.bin")
	if err := os.WriteFile(src, []byte("local-image-bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "copy.bin")
	if _, err := crawlkit.Download(context.Background(), src, dst, crawlkit.DownloadOptions{}); err != nil {
		t.Fatalf("local copy download: %v", err)
	}
	data, _ := os.ReadFile(dst)
	if string(data) != "local-image-bytes" {
		t.Error("fc2fan local copy content mismatch")
	}
}

// TestMgstageHardworking toggles the extra sample-video request.
func TestMgstageHardworking(t *testing.T) {
	for _, hard := range []bool{false, true} {
		hard := hard
		t.Run(map[bool]string{false: "off", true: "on"}[hard], func(t *testing.T) {
			var sampleCalls int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.Path, "sampleRespons.php") {
					atomic.AddInt32(&sampleCalls, 1)
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"url":"https://sample.mgstage.com/sample/prestige/abp/647/ABP-647.ism/request?uid=XXX&pid=XXX"}`))
					return
				}
				body, _ := os.ReadFile(filepath.Join("testdata", "mgstage/abp-647.html"))
				_, _ = w.Write(body)
			}))
			t.Cleanup(srv.Close)
			u, _ := url.Parse(srv.URL)
			fac, _ := crawlkit.NewClientFactory(crawlkit.ClientConfig{Timeout: 10 * time.Second, Retry: 1,
				Transport: &rewriteTransport{host: u.Host, base: http.DefaultTransport}})
			cfg := defaultReplayConfig()
			cfg.Crawler.Hardworking = hard
			reg, _ := NewRegistry()
			reg.SetDeps(provider.Deps{HTTP: fac, Config: cfg})
			b, _ := reg.Get("mgstage")
			m := provider.NewMovieInfo("ABP-647")
			if err := b.(provider.MovieParser).Parse(context.Background(), m); err != nil {
				t.Fatal(err)
			}
			if hard {
				if atomic.LoadInt32(&sampleCalls) != 1 {
					t.Errorf("hardworking on: sample calls = %d, want 1", sampleCalls)
				}
				if m.PreviewVideo == nil || !strings.HasSuffix(*m.PreviewVideo, ".mp4") {
					t.Errorf("hardworking on: preview_video = %v, want .mp4", m.PreviewVideo)
				}
			} else {
				if atomic.LoadInt32(&sampleCalls) != 0 {
					t.Errorf("hardworking off: sample calls = %d, want 0", sampleCalls)
				}
				if m.PreviewVideo != nil {
					t.Errorf("hardworking off: preview_video = %v, want nil", m.PreviewVideo)
				}
			}
		})
	}
}

// TestNoRetryOn429 verifies 429 is not retried (frozen blacklist).
func TestNoRetryOn429(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte("<html>rate limited</html>"))
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	fac, _ := crawlkit.NewClientFactory(crawlkit.ClientConfig{Timeout: 10 * time.Second, Retry: 3,
		Transport: &rewriteTransport{host: u.Host, base: http.DefaultTransport}})
	reg, _ := NewRegistry()
	reg.SetDeps(provider.Deps{HTTP: fac, Config: defaultReplayConfig()})
	b, _ := reg.Get("airavfix")
	m := provider.NewMovieInfo("IPX-177")
	err := b.(provider.MovieParser).Parse(context.Background(), m)
	if err == nil {
		t.Fatal("expected 429 error")
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Errorf("429 request count = %d, want 1 (no retry)", got)
	}
	if h := provider.AsCrawlError("airavfix", err).HealthStatus(); h != "blocked" {
		t.Errorf("airav 429 health = %q, want blocked", h)
	}
}

// TestEUCJPWaveDash verifies the Python-compatible wave-dash mapping.
func TestEUCJPWaveDash(t *testing.T) {
	got, err := decodeEUCJP([]byte{0xa1, 0xc1})
	if err != nil {
		t.Fatal(err)
	}
	if got != "\u301c" {
		t.Errorf("decodeEUCJP(0xA1C1) = %U, want U+301C", []rune(got))
	}
}

// TestGoldenRoundTrip verifies every golden loads and writes back without losing
// fields, and that explicit dynamic keys survive a ToMap->JSON->FromMap cycle.
func TestGoldenRoundTrip(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("testdata", "golden", "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("glob goldens: %v", err)
	}
	for _, f := range files {
		f := f
		t.Run(filepath.Base(f), func(t *testing.T) {
			data, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			mi, err := provider.FromJSON(data)
			if err != nil {
				t.Fatalf("FromJSON: %v", err)
			}
			// Inject explicit dynamic keys and confirm they survive the cycle.
			mi.Covers = []string{"https://example.test/c.jpg"}
			mi.MarkDynamic("covers")
			mi.BigCovers = []string{}
			mi.MarkDynamic("big_covers")
			mi.FieldSources = map[string][]string{"title": {"src"}}
			mi.MarkDynamic("field_sources")
			mi.PreviewPicGroups = []provider.PreviewPicGroup{{Source: "src", URLs: []string{"https://example.test/p.jpg"}}}
			out, err := mi.MarshalOrderedJSON()
			if err != nil {
				t.Fatal(err)
			}
			back, err := provider.FromJSON(out)
			if err != nil {
				t.Fatalf("FromJSON round-trip: %v", err)
			}
			if !back.HasDynamic("covers") || !back.HasDynamic("big_covers") || !back.HasDynamic("field_sources") {
				t.Error("dynamic keys lost in round-trip")
			}
			if len(back.PreviewPicGroups) != 1 || back.PreviewPicGroups[0].Source != "src" {
				t.Error("preview_pic_groups lost in round-trip")
			}
			// Base fields equal the original golden map.
			var want map[string]any
			_ = json.Unmarshal(data, &want)
			got := back.ToMap()
			for k, v := range want {
				if k == "preview_pic_groups" {
					continue // intentionally injected above
				}
				if !jsonEqual(v, got[k]) {
					t.Errorf("round-trip field %q changed", k)
				}
			}
		})
	}
}

func jsonEqual(a, b any) bool {
	ab, _ := json.Marshal(a)
	bb, _ := json.Marshal(b)
	return bytes.Equal(ab, bb)
}

// TestRegisterAll verifies the 13 P1 providers register with correct site mapping.
func TestRegisterAll(t *testing.T) {
	reg, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"airavfix", "arzon", "arzon_iv", "avsox", "avwiki", "dl_getchu",
		"fc2fan", "fc2ppvdb", "gyutto", "jav321fix", "javmenu", "mgstage", "njav"}
	names := reg.Names()
	if len(names) != len(want) {
		t.Fatalf("registered %d providers, want %d", len(names), len(want))
	}
	for _, n := range want {
		if !reg.Has(n) {
			t.Errorf("missing provider %s", n)
		}
	}
	// P1 sites map to themselves (only javlibfix collapses to javlib, not in P1).
	reg.SetDeps(provider.Deps{Config: defaultReplayConfig()})
	for _, n := range want {
		p, err := reg.Get(n)
		if err != nil {
			t.Fatal(err)
		}
		if p.Site() != n {
			t.Errorf("%s Site() = %q, want %q", n, p.Site(), n)
		}
		if _, ok := p.(provider.MovieParser); !ok {
			t.Errorf("%s is not a MovieParser", n)
		}
	}
}

// TestCrawlOneDebug verifies the read-only crawl-one command works against a P1
// provider through an injected registry (httptest replay, zero network).
func TestCrawlOneDebug(t *testing.T) {
	srv := replayServer(t, []route{{path: "/IPX-177", fixture: "javmenu/ipx-177.html"}})
	deps := replayDeps(t, srv, defaultReplayConfig())
	reg, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := crawlone.RunWithOptions(context.Background(),
		[]string{"--crawler", "javmenu", "--dvdid", "IPX-177"}, &stdout, &stderr,
		crawlone.Options{Registry: reg, Deps: deps})
	if code != crawlone.ExitOK {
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

// TestEventStreamSnapshot runs a P1 source through the runner and snapshots the
// JAVSP_PROGRESS event sequence (success + not_found), comparing title/url with
// the recorded golden (no explicit literals in code).
func TestEventStreamSnapshot(t *testing.T) {
	t.Setenv("JAVSP_PROGRESS", "1")
	cases := []struct {
		site   string
		dvdid  string
		golden string
		routes []route
		status string
	}{
		{"javmenu", "IPX-177", "javmenu_IPX-177", []route{{path: "/IPX-177", fixture: "javmenu/ipx-177.html"}}, "success"},
		{"airavfix", "IPX-177", "", []route{{path: "/search_result", status: 404, body: []byte("<html>nf</html>")}}, "not_found"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.site+"/"+tc.status, func(t *testing.T) {
			srv := replayServer(t, tc.routes)
			deps := replayDeps(t, srv, defaultReplayConfig())
			reg, _ := NewRegistry()
			reg.SetDeps(deps)
			var buf bytes.Buffer
			runner := crawler.NewRunner(crawler.RunnerConfig{
				Retry: 1, Timeout: 5 * time.Second, BudgetSeconds: 30,
				Selection: []provider.SelectionGroup{{Group: "normal", Names: []string{tc.site}}},
			}, reg)
			runner.Writer = &buf
			movie := &crawler.Movie{DVDID: tc.dvdid, DataSrc: "normal"}
			if _, err := runner.Run(context.Background(), movie); err != nil {
				t.Fatalf("runner: %v", err)
			}
			lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
			var events []crawler.Event
			for _, ln := range lines {
				if !strings.HasPrefix(ln, crawler.EventPrefix) {
					t.Fatalf("non-progress line: %q", ln)
				}
				ev, ok := crawler.ParseEventLine(ln)
				if !ok {
					t.Fatalf("parse event failed: %q", ln)
				}
				events = append(events, ev)
			}
			// First crawler event is running; a terminal event follows.
			var crawlerEvents []crawler.Event
			for _, ev := range events {
				if ev.Stage == "crawler" {
					crawlerEvents = append(crawlerEvents, ev)
				}
			}
			if len(crawlerEvents) < 2 {
				t.Fatalf("expected running + terminal crawler events, got %d", len(crawlerEvents))
			}
			if crawlerEvents[0].StringField("status") != "running" {
				t.Errorf("first crawler status = %q, want running", crawlerEvents[0].StringField("status"))
			}
			terminal := crawlerEvents[len(crawlerEvents)-1]
			if terminal.StringField("status") != tc.status {
				t.Errorf("terminal status = %q, want %q", terminal.StringField("status"), tc.status)
			}
			if terminal.StringField("name") != "javsp.web."+tc.site {
				t.Errorf("terminal name = %q, want %q", terminal.StringField("name"), "javsp.web."+tc.site)
			}
			if tc.status == "success" {
				golden := loadGoldenMap(t, tc.golden)
				if terminal.StringField("dvdid") != golden["dvdid"] {
					t.Errorf("success dvdid = %q, want %v", terminal.StringField("dvdid"), golden["dvdid"])
				}
				if terminal.StringField("title") != golden["title"] {
					t.Errorf("success title mismatch with golden")
				}
				if terminal.StringField("url") != golden["url"] {
					t.Errorf("success url mismatch with golden")
				}
			}
		})
	}
}

// TestAggregateP1Feed feeds real P1 site output through info_summary and checks
// genre_id length preservation and preview_pic_groups formation.
func TestAggregateP1Feed(t *testing.T) {
	srv := replayServer(t, []route{{path: "/IPX-177", fixture: "javmenu/ipx-177.html"}})
	deps := replayDeps(t, srv, defaultReplayConfig())
	movie, err := runReplay(t, "javmenu", "IPX-177", deps)
	if err != nil {
		t.Fatal(err)
	}
	base := provider.NewMovieInfo("IPX-177")
	out, err := provider.Aggregate(base, []provider.SourceInfo{{Source: "javmenu", Info: movie}},
		provider.AggregateConfig{UseJavDBCover: "fallback"}, nil)
	if err != nil {
		t.Fatalf("aggregate: %v", err)
	}
	if len(out.Genre) != len(out.GenreID) {
		t.Errorf("aggregate genre len %d != genre_id len %d", len(out.Genre), len(out.GenreID))
	}
	if len(out.Genre) == 0 {
		t.Error("aggregate lost genre")
	}
	if len(out.PreviewPics) > 0 && len(out.PreviewPicGroups) == 0 {
		t.Error("aggregate did not form preview_pic_groups from preview_pics")
	}
}