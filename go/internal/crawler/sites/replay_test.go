package sites

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"javsp-go/internal/crawlkit"
	"javsp-go/internal/provider"
)

// rewriteTransport sends every request to a local httptest server while keeping
// the original (real-site) scheme/host on the response Request URL. Providers
// therefore build absolute links against the real site base exactly like the
// Python recording script (which makes links absolute to the real base URL), so
// golden URL fields match byte-for-byte. The wire destination is the test server.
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

// route describes one replayed endpoint. Path is matched exactly (query ignored
// unless matchQuery is set). Method empty means any.
type route struct {
	method      string
	path        string
	fixture     string // testdata-relative file; empty => use body
	body        []byte
	status      int
	contentType string
	setCookie   string
	redirect    string // if set, respond 302 to this path
}

func fixtureBytes(t *testing.T, rel string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", rel))
	if err != nil {
		t.Fatalf("read fixture %s: %v", rel, err)
	}
	return data
}

// replayServer builds an httptest server routing by path/method.
func replayServer(t *testing.T, routes []route) *httptest.Server {
	t.Helper()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, rt := range routes {
			if rt.method != "" && !strings.EqualFold(rt.method, r.Method) {
				continue
			}
			if r.URL.Path != rt.path {
				continue
			}
			if rt.redirect != "" {
				http.Redirect(w, r, rt.redirect, http.StatusFound)
				return
			}
			if rt.setCookie != "" {
				w.Header().Add("Set-Cookie", rt.setCookie)
			}
			ct := rt.contentType
			if ct == "" {
				ct = "text/html; charset=utf-8"
			}
			w.Header().Set("Content-Type", ct)
			status := rt.status
			if status == 0 {
				status = http.StatusOK
			}
			w.WriteHeader(status)
			body := rt.body
			if rt.fixture != "" {
				body = fixtureBytes(t, rt.fixture)
			}
			_, _ = w.Write(body)
			return
		}
		http.NotFound(w, r)
	})
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv
}

func replayDeps(t *testing.T, srv *httptest.Server, cfg *crawlkit.ConfigView) provider.Deps {
	t.Helper()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatalf("parse server url: %v", err)
	}
	factory, err := crawlkit.NewClientFactory(crawlkit.ClientConfig{
		Timeout:   10 * time.Second,
		Retry:     1,
		Transport: &rewriteTransport{host: u.Host, base: http.DefaultTransport},
	})
	if err != nil {
		t.Fatalf("client factory: %v", err)
	}
	if cfg == nil {
		cfg = &crawlkit.ConfigView{}
	}
	return provider.Deps{HTTP: factory, Config: cfg}
}

func runReplay(t *testing.T, site, dvdid string, deps provider.Deps) (*provider.MovieInfo, error) {
	t.Helper()
	reg, err := NewRegistry()
	if err != nil {
		t.Fatalf("registry: %v", err)
	}
	reg.SetDeps(deps)
	built, err := reg.Get(site)
	if err != nil {
		t.Fatalf("get provider %s: %v", site, err)
	}
	parser, ok := built.(provider.MovieParser)
	if !ok {
		t.Fatalf("provider %s is not a MovieParser", site)
	}
	movie := provider.NewMovieInfo(dvdid)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return movie, parser.Parse(ctx, movie)
}

// loadGoldenMap reads a recorded Python golden as a generic JSON map.
func loadGoldenMap(t *testing.T, name string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "golden", name+".json"))
	if err != nil {
		t.Fatalf("read golden %s: %v", name, err)
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("parse golden %s: %v", name, err)
	}
	return out
}

// assertGolden compares every golden field with the parsed MovieInfo. It checks
// key set equality plus per-field deep equality (null vs empty list preserved,
// list order, score/duration strings, uncensored tri-state, genre_id length).
func assertGolden(t *testing.T, movie *provider.MovieInfo, goldenName string) {
	t.Helper()
	want := loadGoldenMap(t, goldenName)
	raw, err := movie.MarshalJSON()
	if err != nil {
		t.Fatalf("marshal movie: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("parse movie json: %v", err)
	}
	if len(got) != len(want) {
		t.Errorf("%s: key count got=%d want=%d", goldenName, len(got), len(want))
	}
	for key, wantVal := range want {
		gotVal, ok := got[key]
		if !ok {
			t.Errorf("%s: missing key %q", goldenName, key)
			continue
		}
		if !reflect.DeepEqual(normalizeJSON(wantVal), normalizeJSON(gotVal)) {
			t.Errorf("%s: field %q mismatch\n want=%s\n got =%s", goldenName, key, jsonDebug(wantVal), jsonDebug(gotVal))
		}
	}
	for key := range got {
		if _, ok := want[key]; !ok {
			t.Errorf("%s: unexpected key %q", goldenName, key)
		}
	}
	// genre_id length must equal genre length when present (jav321/javmenu).
	if g, ok := want["genre"].([]any); ok {
		if gid, ok := want["genre_id"].([]any); ok && len(gid) > 0 {
			if len(g) != len(gid) {
				t.Errorf("%s: genre len %d != genre_id len %d", goldenName, len(g), len(gid))
			}
		}
	}
}

func normalizeJSON(v any) any {
	switch x := v.(type) {
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = normalizeJSON(item)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, item := range x {
			out[k] = normalizeJSON(item)
		}
		return out
	default:
		return v
	}
}

func jsonDebug(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func defaultReplayConfig() *crawlkit.ConfigView {
	return &crawlkit.ConfigView{
		Network: crawlkit.NetworkSettings{
			ProxyFree: map[string]string{"avsox": "https://avsox.click/"},
		},
		Crawler: crawlkit.CrawlerSettings{Hardworking: true},
	}
}

// TestReplayGoldens replays each stored HTML fixture through httptest and asserts
// full field equality with the Python-recorded golden (offline, zero network).
func TestReplayGoldens(t *testing.T) {
	cases := []struct {
		site   string
		dvdid  string
		golden string
		routes []route
	}{
		{"jav321fix", "DCV-137", "jav321fix_DCV-137", []route{
			{method: "POST", path: "/search", fixture: "jav321fix/dcv-137.html"},
		}},
		{"jav321fix", "IPX-177", "jav321fix_IPX-177", []route{
			{method: "POST", path: "/search", fixture: "jav321fix/ipx-177.html"},
		}},
		{"airavfix", "IPX-177", "airavfix_IPX-177", []route{
			{path: "/search_result", fixture: "airavfix/ipx-177-search.html"},
			{path: "/video", fixture: "airavfix/ipx-177-detail.html"},
		}},
		{"avsox", "082713-417", "avsox_082713-417", []route{
			{path: "/tw/search/082713-417", fixture: "avsox/082713-417-search.html"},
			{path: "/cn/movie/082713-417", fixture: "avsox/082713-417-detail.html"},
		}},
		{"avsox", "FC2-238629", "avsox_FC2-238629", []route{
			{path: "/tw/search/FC2-PPV-238629", fixture: "avsox/fc2-238629-search.html"},
			{path: "/cn/movie/fc2-238629", fixture: "avsox/fc2-238629-detail.html"},
		}},
		{"avwiki", "300MIUM-1001", "avwiki_300MIUM-1001", []route{
			{path: "/300MIUM-1001", fixture: "avwiki/300mium-1001.html"},
		}},
		{"avwiki", "SSIS-698", "avwiki_SSIS-698", []route{
			{path: "/SSIS-698", fixture: "avwiki/ssis-698.html"},
		}},
		{"dl_getchu", "GETCHU-4049233", "dl_getchu_GETCHU-4049233", []route{
			{path: "/i/item4049233", fixture: "dl_getchu/getchu-4049233.html", contentType: "text/html; charset=euc-jp"},
		}},
		{"dl_getchu", "GETCHU-4052694", "dl_getchu_GETCHU-4052694", []route{
			{path: "/i/item4052694", fixture: "dl_getchu/getchu-4052694.html", contentType: "text/html; charset=euc-jp"},
		}},
		{"gyutto", "GYUTTO-266923", "gyutto_GYUTTO-266923", []route{
			{path: "/i/item266923", fixture: "gyutto/gyutto-266923.html", contentType: "text/html; charset=euc-jp"},
		}},
		{"arzon", "SONE-273", "arzon_SONE-273", []route{
			{path: "/index.php", setCookie: "adc=1; Path=/", body: []byte("<html></html>")},
			{path: "/itemlist.html", fixture: "arzon/sone-273-search.html"},
			{path: "/item_1782451.html", fixture: "arzon/sone-273-detail.html"},
		}},
		{"arzon_iv", "SHMO-031", "arzon_iv_SHMO-031", []route{
			{path: "/index.php", setCookie: "adc=1; Path=/", body: []byte("<html></html>")},
			{path: "/imagelist.html", fixture: "arzon_iv/shmo-031-search.html"},
			{path: "/image_1176276.html", fixture: "arzon_iv/shmo-031-detail.html"},
		}},
		{"fc2fan", "FC2-1879420", "fc2fan_FC2-1879420", []route{
			{path: "/html/FC2-1879420.html", fixture: "fc2fan/fc2-1879420.html"},
		}},
		{"fc2ppvdb", "FC2-4497837", "fc2ppvdb_FC2-4497837", []route{
			{path: "/articles/4497837", fixture: "fc2ppvdb/fc2-4497837.html"},
		}},
		{"javmenu", "FC2-718323", "javmenu_FC2-718323", []route{
			{path: "/FC2-718323", fixture: "javmenu/fc2-718323.html"},
		}},
		{"javmenu", "IPX-177", "javmenu_IPX-177", []route{
			{path: "/IPX-177", fixture: "javmenu/ipx-177.html"},
		}},
		{"javmenu", "FC2-1899973", "javmenu_FC2-1899973", []route{
			{path: "/FC2-1899973", fixture: "javmenu/fc2-1899973.html"},
		}},
		{"javmenu", "FC2-2764073", "javmenu_FC2-2764073", []route{
			{path: "/FC2-2764073", fixture: "javmenu/fc2-2764073.html"},
		}},
		{"njav", "012023_002", "njav_012023_002", []route{
			{path: "/ja/search", fixture: "njav/012023_002-search.html"},
			{path: "/ja/v/012023-002", fixture: "njav/012023_002-detail.html"},
		}},
		{"mgstage", "ABP-647", "mgstage_ABP-647", []route{
			{path: "/product/product_detail/ABP-647/", fixture: "mgstage/abp-647.html"},
			{path: "/sampleplayer/sampleRespons.php", contentType: "application/json",
				body: []byte(`{"url":"https://sample.mgstage.com/sample/prestige/abp/647/ABP-647.ism/request?uid=XXX&pid=XXX"}`)},
		}},
		{"mgstage", "SIRO-4718", "mgstage_SIRO-4718", []route{
			{path: "/product/product_detail/SIRO-4718/", fixture: "mgstage/siro-4718.html"},
			{path: "/sampleplayer/sampleRespons.php", contentType: "application/json",
				body: []byte(`{"url":"https://sample.mgstage.com/sample/shirouto/siro/4718/siro-4718_20211118T152801.ism/request?uid=XXX&pid=XXX"}`)},
		}},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.golden, func(t *testing.T) {
			srv := replayServer(t, tc.routes)
			deps := replayDeps(t, srv, defaultReplayConfig())
			movie, err := runReplay(t, tc.site, tc.dvdid, deps)
			if err != nil {
				t.Fatalf("parse %s %s: %v", tc.site, tc.dvdid, err)
			}
			assertGolden(t, movie, tc.golden)
		})
	}
}

var _ = fmt.Sprintf