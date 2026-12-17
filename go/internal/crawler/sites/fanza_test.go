package sites

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"javsp-go/internal/provider"
)

const fanzaExpectedCatalogBody = `{"query": "query JavSPProduct($id: ID!) {\n  ppvContent(id: $id) {\n    id title description makerReleasedAt duration\n    maker { name }\n    label { name }\n    series { name }\n    actresses { name }\n    directors { name }\n    genres { id name }\n    packageImage { largeUrl mediumUrl }\n    sampleImages { imageUrl }\n  }\n}", "variables": {"id": "abc00123"}}`

func TestFanzaCatalogMatchesPythonGolden(t *testing.T) {
	catalog := readTestFile(t, "fanza", "catalog.json")
	var gotDefaultHost, gotPath, gotQuery, gotCookie, gotLang string
	var gotCatalogBody, gotCatalogCookie, gotContentType, gotAccept, gotOrigin, gotReferer string
	site := newTestSite(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.Host == "www.dmm.co.jp":
			gotDefaultHost = r.Host
			gotPath = r.URL.Path
			gotQuery = r.URL.RawQuery
			gotCookie = r.Header.Get("Cookie")
			gotLang = r.Header.Get("Accept-Language")
			http.Redirect(w, r, "https://video.dmm.co.jp/av/content/?id=abc00123", http.StatusFound)
		case r.Method == http.MethodGet && r.Host == "video.dmm.co.jp" && r.URL.Path == "/av/content/":
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.Host == "api.video.dmm.co.jp" && r.URL.Path == "/graphql":
			body, _ := io.ReadAll(r.Body)
			gotCatalogBody = string(body)
			gotCatalogCookie = r.Header.Get("Cookie")
			gotContentType = r.Header.Get("Content-Type")
			gotAccept = r.Header.Get("Accept")
			gotOrigin = r.Header.Get("Origin")
			gotReferer = r.Header.Get("Referer")
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = w.Write([]byte(catalog))
		default:
			t.Errorf("unexpected request %s %s%s", r.Method, r.Host, r.URL.RequestURI())
			w.WriteHeader(http.StatusInternalServerError)
		}
	})
	fanza := NewFanza(site.deps(nil))
	movie := provider.NewMovieInfoByCID("abc00123")
	if err := fanza.Parse(context.Background(), movie); err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if gotDefaultHost != "www.dmm.co.jp" || gotPath != "/digital/videoa/-/detail/=/cid=abc00123/" || gotQuery != "" {
		t.Fatalf("default request = host=%q path=%q query=%q", gotDefaultHost, gotPath, gotQuery)
	}
	if !strings.Contains(gotCookie, "age_check_done=1") {
		t.Fatalf("default cookie missing age_check_done=1: %q", gotCookie)
	}
	if gotLang != "ja,en-US;q=0.9" {
		t.Fatalf("Accept-Language = %q", gotLang)
	}
	if gotCatalogBody != fanzaExpectedCatalogBody {
		t.Fatalf("GraphQL body mismatch\ngot:  %s\nwant: %s", gotCatalogBody, fanzaExpectedCatalogBody)
	}
	if gotCatalogCookie != "" {
		t.Fatalf("catalog request should not send age_check_done, cookie=%q", gotCatalogCookie)
	}
	if gotContentType != "application/json" || gotAccept != "application/json" ||
		gotOrigin != "https://video.dmm.co.jp" || gotReferer != "https://video.dmm.co.jp/" {
		t.Fatalf("catalog headers = content-type=%q accept=%q origin=%q referer=%q",
			gotContentType, gotAccept, gotOrigin, gotReferer)
	}
	assertMovieGolden(t, movie, "fanza", "abc00123.json")
}

func parseFanzaCatalogPayload(t *testing.T, cid, payload string) (*provider.MovieInfo, error) {
	t.Helper()
	site := newTestSite(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.Host == "www.dmm.co.jp":
			http.Redirect(w, r, "https://video.dmm.co.jp/av/content/?id="+cid, http.StatusFound)
		case r.Method == http.MethodGet && r.Host == "video.dmm.co.jp" && r.URL.Path == "/av/content/":
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.Host == "api.video.dmm.co.jp" && r.URL.Path == "/graphql":
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = w.Write([]byte(payload))
		default:
			t.Errorf("unexpected request %s %s%s", r.Method, r.Host, r.URL.RequestURI())
			w.WriteHeader(http.StatusInternalServerError)
		}
	})
	fanza := NewFanza(site.deps(nil))
	movie := provider.NewMovieInfoByCID(cid)
	err := fanza.Parse(context.Background(), movie)
	return movie, err
}

func TestFanzaCatalogValidationErrorTable(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		body       string
		headers    map[string]string
		wantHealth string
		check      func(t *testing.T, err error)
	}{
		{
			name: "invalid_json", status: 200, body: "not-json", wantHealth: "http_error",
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindWebsite)
				if crawlErr.Reason != "FANZA 目录没有返回 JSON" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name: "result_not_object", status: 200, body: `[]`, wantHealth: "http_error",
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindWebsite)
				if crawlErr.Reason != "FANZA 目录返回错误或缺少详情字段" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name: "missing_data", status: 200, body: `{"errors":[]}`, wantHealth: "http_error",
			check: func(t *testing.T, err error) {
				requireCrawlError(t, err, provider.KindWebsite)
			},
		},
		{
			name: "data_null", status: 200, body: `{"data":null}`, wantHealth: "http_error",
			check: func(t *testing.T, err error) {
				requireCrawlError(t, err, provider.KindWebsite)
			},
		},
		{
			name: "missing_ppv_content", status: 200, body: `{"data":{}}`, wantHealth: "http_error",
			check: func(t *testing.T, err error) {
				requireCrawlError(t, err, provider.KindWebsite)
			},
		},
		{
			name: "errors_truthy", status: 200,
			body:       `{"data":{"ppvContent":{"id":"x","title":"t"}},"errors":[{"message":"bad"}]}`,
			wantHealth: "http_error",
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindWebsite)
				if crawlErr.Reason != "FANZA 目录返回错误或缺少详情字段" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name: "ppv_content_null", status: 200, body: `{"data":{"ppvContent":null}}`, wantHealth: "not_found",
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindNotFound)
				if crawlErr.Reason != "javsp.web.fanza: 未找到影片: 'x'" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name: "ppv_content_wrong_type", status: 200, body: `{"data":{"ppvContent":[]}}`, wantHealth: "http_error",
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindWebsite)
				if crawlErr.Reason != "FANZA 详情 CID 与查询不匹配" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name: "cid_mismatch", status: 200,
			body:       `{"data":{"ppvContent":{"id":"other","title":"t"}}}`,
			wantHealth: "http_error",
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindWebsite)
				if crawlErr.Reason != "FANZA 详情 CID 与查询不匹配" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name: "blank_title", status: 200,
			body:       `{"data":{"ppvContent":{"id":"x","title":"   "}}}`,
			wantHealth: "http_error",
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindWebsite)
				if crawlErr.Reason != "FANZA 详情缺少标题" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name: "non_string_title", status: 200,
			body:       `{"data":{"ppvContent":{"id":"x","title":123}}}`,
			wantHealth: "http_error",
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindWebsite)
				if crawlErr.Reason != "FANZA 详情缺少标题" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name: "http_401", status: 401, body: "no", wantHealth: "blocked",
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindBlocked)
				if crawlErr.Reason != "FANZA 目录请求受限（HTTP 401）" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name: "http_403", status: 403, body: "no", wantHealth: "blocked",
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindBlocked)
				if crawlErr.Reason != "FANZA 目录请求受限（HTTP 403）" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name: "http_429", status: 429, body: "no", wantHealth: "blocked",
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindBlocked)
				if crawlErr.Reason != "FANZA 目录请求受限（HTTP 429）" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name: "http_404", status: 404, body: "no", wantHealth: "not_found",
			check: func(t *testing.T, err error) {
				requireStatusError(t, err, 404)
			},
		},
		{
			name: "http_500", status: 500, body: "no", wantHealth: "http_error",
			check: func(t *testing.T, err error) {
				requireStatusError(t, err, 500)
			},
		},
		{
			name: "challenge_header", status: 200, body: "<html><body>checking</body></html>",
			headers:    map[string]string{"cf-mitigated": "challenge"},
			wantHealth: "challenge_required",
			check: func(t *testing.T, err error) {
				requireCrawlError(t, err, provider.KindChallenge)
			},
		},
		{
			name: "challenge_body", status: 200,
			body:       `<html><head><title>Just a moment...</title></head><body>cf_chl_opt cloudflare</body></html>`,
			wantHealth: "challenge_required",
			check: func(t *testing.T, err error) {
				requireCrawlError(t, err, provider.KindChallenge)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			site := newTestSite(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.Host == "www.dmm.co.jp":
					http.Redirect(w, r, "https://video.dmm.co.jp/av/content/?id=x", http.StatusFound)
				case r.Method == http.MethodGet && r.Host == "video.dmm.co.jp":
					w.WriteHeader(http.StatusOK)
				case r.Method == http.MethodPost && r.Host == "api.video.dmm.co.jp":
					for key, value := range tc.headers {
						w.Header().Set(key, value)
					}
					w.Header().Set("Content-Type", "application/json; charset=utf-8")
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.body))
				default:
					t.Errorf("unexpected request %s %s%s", r.Method, r.Host, r.URL.RequestURI())
					w.WriteHeader(http.StatusInternalServerError)
				}
			})
			fanza := NewFanza(site.deps(nil))
			err := fanza.Parse(context.Background(), provider.NewMovieInfoByCID("x"))
			if err == nil {
				t.Fatal("expected error")
			}
			tc.check(t, err)
			if got := errorHealth(err); got != tc.wantHealth {
				t.Fatalf("health = %q, want %q (err=%v)", got, tc.wantHealth, err)
			}
		})
	}
}

func TestFanzaCatalogFieldEdgeCases(t *testing.T) {
	t.Run("duration_types", func(t *testing.T) {
		cases := []struct {
			name string
			raw  string
			want string // "" means null
		}{
			{"int", "3725", "62"},
			{"float_ignored", "3725.0", ""},
			{"string_ignored", `"3725"`, ""},
			{"zero_ignored", "0", ""},
			{"negative_ignored", "-120", ""},
			{"bool_true_python_int", "true", "0"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				payload := `{"data":{"ppvContent":{"id":"cid1","title":"T","duration":` + tc.raw + `}}}`
				movie, err := parseFanzaCatalogPayload(t, "cid1", payload)
				if err != nil {
					t.Fatalf("Parse: %v", err)
				}
				if tc.want == "" {
					if movie.Duration != nil {
						t.Fatalf("duration = %q, want nil", *movie.Duration)
					}
				} else if movie.Duration == nil || *movie.Duration != tc.want {
					t.Fatalf("duration = %v, want %q", movie.Duration, tc.want)
				}
			})
		}
	})
	t.Run("released_at_timezones", func(t *testing.T) {
		cases := []struct {
			name string
			raw  string
			want string
		}{
			{"utc_rollover", `"2021-01-02T20:04:05Z"`, "2021-01-03"},
			{"naive_keeps_date", `"2021-01-02T03:04:05"`, "2021-01-02"},
			{"jst_offset", `"2021-01-02T23:30:00+09:00"`, "2021-01-02"},
			{"date_only", `"2021-01-02"`, "2021-01-02"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				payload := `{"data":{"ppvContent":{"id":"cid1","title":"T","makerReleasedAt":` + tc.raw + `}}}`
				movie, err := parseFanzaCatalogPayload(t, "cid1", payload)
				if err != nil {
					t.Fatalf("Parse: %v", err)
				}
				if movie.PublishDate == nil || *movie.PublishDate != tc.want {
					t.Fatalf("publish_date = %v, want %q", movie.PublishDate, tc.want)
				}
			})
		}
	})
	t.Run("invalid_released_at", func(t *testing.T) {
		payload := `{"data":{"ppvContent":{"id":"cid1","title":"T","makerReleasedAt":"not-a-date"}}}`
		_, err := parseFanzaCatalogPayload(t, "cid1", payload)
		if err == nil {
			t.Fatal("expected error")
		}
		requireCrawlError(t, err, provider.KindInvalidResponse)
		if health := errorHealth(err); health != "invalid_response" {
			t.Fatalf("health = %q", health)
		}
	})
	t.Run("minimal_fields_match_python_nulls_and_empty_lists", func(t *testing.T) {
		payload := `{"data":{"ppvContent":{"id":"cid1","title":"  T  ","description":null,"packageImage":null,"sampleImages":null,"actresses":null,"genres":null,"maker":null,"label":null,"series":null,"directors":null}}}`
		movie, err := parseFanzaCatalogPayload(t, "cid1", payload)
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}
		for name, ptr := range map[string]*string{
			"plot": movie.Plot, "cover": movie.Cover, "big_cover": movie.BigCover,
			"producer": movie.Producer, "publisher": movie.Publisher, "serial": movie.Serial,
			"director": movie.Director, "publish_date": movie.PublishDate, "duration": movie.Duration,
		} {
			if ptr != nil {
				t.Fatalf("%s = %q, want nil", name, *ptr)
			}
		}
		if movie.Actress == nil || len(movie.Actress) != 0 {
			t.Fatalf("actress = %#v, want empty non-nil slice", movie.Actress)
		}
		if movie.Genre == nil || len(movie.Genre) != 0 || movie.GenreID == nil || len(movie.GenreID) != 0 {
			t.Fatalf("genre = %#v / %#v, want empty non-nil slices", movie.Genre, movie.GenreID)
		}
		if movie.PreviewPics == nil || len(movie.PreviewPics) != 0 {
			t.Fatalf("preview_pics = %#v, want empty non-nil slice", movie.PreviewPics)
		}
		if movie.Title == nil || *movie.Title != "T" {
			t.Fatalf("title = %v", movie.Title)
		}
	})
	t.Run("cover_falls_back_to_big_cover", func(t *testing.T) {
		payload := `{"data":{"ppvContent":{"id":"cid1","title":"T","packageImage":{"largeUrl":"http://pics.dmm.co.jp/x/l.jpg"}}}}`
		movie, err := parseFanzaCatalogPayload(t, "cid1", payload)
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}
		if movie.BigCover == nil || *movie.BigCover != "https://pics.dmm.co.jp/x/l.jpg" {
			t.Fatalf("big_cover = %v", movie.BigCover)
		}
		if movie.Cover == nil || *movie.Cover != "https://pics.dmm.co.jp/x/l.jpg" {
			t.Fatalf("cover = %v", movie.Cover)
		}
	})
}

func TestFanzaSortSearchResult(t *testing.T) {
	input := []FanzaCandidate{
		{Product: "monthly", Type: "anime", URL: "monthly-anime"},
		{Product: "digital", Type: "videoa", URL: "digital-videoa-1"},
		{Product: "digital", Type: "ppr", URL: "digital-ppr"},
		{Product: "mono", Type: "videoa", URL: "mono-videoa"},
		{Product: "digital", Type: "videoa", URL: "digital-videoa-2"},
		{Product: "digital", Type: "doujin", URL: "digital-doujin"},
		{Product: "unknown", Type: "videoa", URL: "unknown-product"},
		{Product: "digital", Type: "unknown", URL: "digital-unknown-type"},
	}
	want := []string{
		"digital-videoa-1", "digital-videoa-2", "digital-doujin", "digital-ppr",
		"digital-unknown-type", "mono-videoa", "monthly-anime", "unknown-product",
	}
	sorted := sortFanzaSearchResult(input)
	for index, candidate := range sorted {
		if candidate.URL != want[index] {
			t.Fatalf("order[%d] = %q, want %q (all=%v)", index, candidate.URL, want[index], sorted)
		}
	}
}

func TestFanzaGetURLsOfCIDFixture(t *testing.T) {
	searchHTML := readTestFile(t, "fanza", "legacy_search.html")
	var gotQuery, gotCookie, gotLang string
	site := newTestSite(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "www.dmm.co.jp" || r.URL.Path != "/search/" || r.Method != http.MethodGet {
			t.Errorf("unexpected request %s %s%s", r.Method, r.Host, r.URL.RequestURI())
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		gotQuery = r.URL.RawQuery
		gotCookie = r.Header.Get("Cookie")
		gotLang = r.Header.Get("Accept-Language")
		_, _ = w.Write([]byte(searchHTML))
	})
	fanza := NewFanza(site.deps(nil))
	candidates, err := fanza.getURLsOfCID(context.Background(), "legacyd002")
	if err != nil {
		t.Fatalf("getURLsOfCID: %v", err)
	}
	wantQuery := "redirect=1&enc=UTF-8&category=&searchstr=legacyd002&commit.x=0&commit.y=0"
	if gotQuery != wantQuery {
		t.Fatalf("query = %q, want %q", gotQuery, wantQuery)
	}
	if !strings.Contains(gotCookie, "age_check_done=1") || gotLang != "ja,en-US;q=0.9" {
		t.Fatalf("headers = cookie=%q lang=%q", gotCookie, gotLang)
	}
	want := []FanzaCandidate{
		{Product: "digital", Type: "videoa", URL: "https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=legacyd002/"},
		{Product: "digital", Type: "doujin", URL: "https://www.dmm.co.jp/digital/doujin/-/detail/=/cid=legacyd002/"},
		{Product: "mono", Type: "videoa", URL: "https://www.dmm.co.jp/mono/videoa/-/detail/=/cid=legacyd002/"},
		{Product: "rental", Type: "dvd", URL: "https://www.dmm.co.jp/rental/dvd/-/detail/=/cid=legacyd002/"},
	}
	if len(candidates) != len(want) {
		t.Fatalf("candidates = %#v, want %#v", candidates, want)
	}
	for i := range want {
		if candidates[i] != want[i] {
			t.Fatalf("candidate[%d] = %#v, want %#v", i, candidates[i], want[i])
		}
	}
}

func TestFanzaSearchErrorHealthTable(t *testing.T) {
	const cid = "legacyd002"
	cases := []struct {
		name       string
		search     func(w http.ResponseWriter, r *http.Request)
		wantHealth string
		check      func(t *testing.T, err error)
	}{
		{
			name: "search_404", wantHealth: "not_found",
			search: func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(404) },
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindNotFound)
				if crawlErr.Reason != "javsp.web.fanza: 未找到影片: '"+cid+"'" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name: "search_401", wantHealth: "blocked",
			search: func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) },
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindBlocked)
				if crawlErr.Reason != "FANZA 请求受限，请检查访问地区和年龄验证状态" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name: "search_403", wantHealth: "blocked",
			search: func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(403) },
			check: func(t *testing.T, err error) {
				requireCrawlError(t, err, provider.KindBlocked)
			},
		},
		{
			name: "search_429", wantHealth: "blocked",
			search: func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(429) },
			check: func(t *testing.T, err error) {
				requireCrawlError(t, err, provider.KindBlocked)
			},
		},
		{
			name: "search_500", wantHealth: "http_error",
			search: func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) },
			check: func(t *testing.T, err error) {
				requireStatusError(t, err, 500)
			},
		},
		{
			name: "search_empty", wantHealth: "other",
			search: func(w http.ResponseWriter, r *http.Request) {},
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindOther)
				if crawlErr.Reason != "Document is empty" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name: "search_challenge", wantHealth: "challenge_required",
			search: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`<html><head><title>Just a moment...</title></head><body>cf_chl_opt cloudflare</body></html>`))
			},
			check: func(t *testing.T, err error) {
				requireCrawlError(t, err, provider.KindChallenge)
			},
		},
		{
			name: "search_region_block", wantHealth: "blocked",
			search: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`<html><body>This service is not available in your region.</body></html>`))
			},
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindBlocked)
				if crawlErr.Reason != "FANZA不允许从当前IP所在地区访问，请检查你的网络和代理服务器设置" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name: "search_redirect_age_check", wantHealth: "blocked",
			search: func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, "https://www.dmm.co.jp/age_check/?x=1", http.StatusFound)
			},
			check: func(t *testing.T, err error) {
				requireCrawlError(t, err, provider.KindBlocked)
			},
		},
		{
			name: "search_redirect_login", wantHealth: "blocked",
			search: func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, "https://www.dmm.co.jp/login/?x=1", http.StatusFound)
			},
			check: func(t *testing.T, err error) {
				requireCrawlError(t, err, provider.KindBlocked)
			},
		},
		{
			name: "search_no_matches", wantHealth: "not_found",
			search: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`<html><body><ul id="list"></ul></body></html>`))
			},
			check: func(t *testing.T, err error) {
				requireCrawlError(t, err, provider.KindNotFound)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			site := newTestSite(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Host == "www.dmm.co.jp" && r.URL.Path == "/digital/videoa/-/detail/=/cid="+cid+"/":
					w.WriteHeader(404)
				case r.Host == "www.dmm.co.jp" && r.URL.Path == "/search/":
					tc.search(w, r)
				case r.Host == "www.dmm.co.jp" && (strings.HasPrefix(r.URL.Path, "/age_check/") || strings.HasPrefix(r.URL.Path, "/login/")):
					_, _ = w.Write([]byte(`<html><body>restricted</body></html>`))
				default:
					t.Errorf("unexpected request %s %s%s", r.Method, r.Host, r.URL.RequestURI())
					w.WriteHeader(500)
				}
			})
			fanza := NewFanza(site.deps(nil))
			err := fanza.Parse(context.Background(), provider.NewMovieInfoByCID(cid))
			if err == nil {
				t.Fatal("expected error")
			}
			tc.check(t, err)
			if got := errorHealth(err); got != tc.wantHealth {
				t.Fatalf("health = %q, want %q (err=%v)", got, tc.wantHealth, err)
			}
		})
	}
}

func TestFanzaLegacyVideoaMatchesPythonGolden(t *testing.T) {
	html := readTestFile(t, "fanza", "legacy_videoa.html")
	var calls int
	var gotCookie, gotLang string
	site := newTestSite(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Host != "www.dmm.co.jp" || r.URL.Path != "/digital/videoa/-/detail/=/cid=legacyv001/" {
			t.Errorf("unexpected request %s %s%s", r.Method, r.Host, r.URL.RequestURI())
			w.WriteHeader(500)
			return
		}
		gotCookie = r.Header.Get("Cookie")
		gotLang = r.Header.Get("Accept-Language")
		_, _ = w.Write([]byte(html))
	})
	fanza := NewFanza(site.deps(hardworkingConfig(false)))
	movie := provider.NewMovieInfoByCID("legacyv001")
	if err := fanza.Parse(context.Background(), movie); err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
	if !strings.Contains(gotCookie, "age_check_done=1") || gotLang != "ja,en-US;q=0.9" {
		t.Fatalf("headers = cookie=%q lang=%q", gotCookie, gotLang)
	}
	assertMovieGolden(t, movie, "fanza", "legacyv001.json")
}

func TestFanzaLegacyVideoaHardworkingGolden(t *testing.T) {
	html := readTestFile(t, "fanza", "legacy_videoa.html")
	player := readTestFile(t, "fanza", "player.html")
	var calls []string
	site := newTestSite(t, func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, "https://"+r.Host+r.URL.RequestURI())
		switch r.URL.Path {
		case "/digital/videoa/-/detail/=/cid=legacyv001/":
			_, _ = w.Write([]byte(html))
		case "/service/digitalapi/-/html5_player/=/cid=legacyv001":
			_, _ = w.Write([]byte(player))
		default:
			t.Errorf("unexpected request %s %s%s", r.Method, r.Host, r.URL.RequestURI())
			w.WriteHeader(500)
		}
	})
	fanza := NewFanza(site.deps(hardworkingConfig(true)))
	movie := provider.NewMovieInfoByCID("legacyv001")
	if err := fanza.Parse(context.Background(), movie); err != nil {
		t.Fatalf("Parse: %v", err)
	}
	wantCalls := []string{
		"https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=legacyv001/",
		"https://www.dmm.co.jp/service/digitalapi/-/html5_player/=/cid=legacyv001",
	}
	if strings.Join(calls, "\n") != strings.Join(wantCalls, "\n") {
		t.Fatalf("calls = %v, want %v", calls, wantCalls)
	}
	assertMovieGolden(t, movie, "fanza", "legacyv001-hardworking.json")
}

func TestFanzaHardworkingPlayerErrorCases(t *testing.T) {
	html := readTestFile(t, "fanza", "legacy_videoa.html")
	cases := []struct {
		name       string
		player     func(w http.ResponseWriter, r *http.Request)
		wantErr    bool
		wantHealth string
		wantKind   provider.Kind
	}{
		{
			name: "missing_script",
			player: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`<html><body><p>no script</p></body></html>`))
			},
			wantErr: true, wantHealth: "invalid_response", wantKind: provider.KindInvalidResponse,
		},
		{
			name: "script_without_json_ignored",
			player: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`<html><body><script>getElementById("dmmplayer")</script></body></html>`))
			},
		},
		{
			name: "invalid_json_ignored",
			player: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`<html><body><script>var x = {bad json}; getElementById("dmmplayer")</script></body></html>`))
			},
		},
		{
			name: "player_http_500",
			player: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(500)
			},
			wantErr: true, wantHealth: "http_error",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			site := newTestSite(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/digital/videoa/-/detail/=/cid=legacyv001/" {
					_, _ = w.Write([]byte(html))
					return
				}
				tc.player(w, r)
			})
			fanza := NewFanza(site.deps(hardworkingConfig(true)))
			movie := provider.NewMovieInfoByCID("legacyv001")
			err := fanza.Parse(context.Background(), movie)
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected error")
				}
				if tc.wantKind != "" {
					requireCrawlError(t, err, tc.wantKind)
				}
				if got := errorHealth(err); got != tc.wantHealth {
					t.Fatalf("health = %q, want %q (err=%v)", got, tc.wantHealth, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if movie.PreviewVideo != nil {
				t.Fatalf("preview_video = %q, want nil", *movie.PreviewVideo)
			}
			if movie.Title == nil || *movie.Title != "レガシー作品タイトル" {
				t.Fatalf("title = %v", movie.Title)
			}
		})
	}
}

func TestFanzaLegacyAnimeFlowMatchesPythonGolden(t *testing.T) {
	searchHTML := readTestFile(t, "fanza", "legacy_search.html")
	animeHTML := readTestFile(t, "fanza", "legacy_anime.html")
	var calls []string
	site := newTestSite(t, func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, "https://"+r.Host+r.URL.RequestURI())
		switch {
		case r.Host == "www.dmm.co.jp" && r.URL.Path == "/digital/videoa/-/detail/=/cid=legacyd002/":
			w.WriteHeader(404)
		case r.Host == "www.dmm.co.jp" && r.URL.Path == "/search/":
			if r.URL.RawQuery != "redirect=1&enc=UTF-8&category=&searchstr=legacyd002&commit.x=0&commit.y=0" {
				t.Errorf("search query = %q", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(searchHTML))
		case r.Host == "www.dmm.co.jp" && r.URL.Path == "/digital/doujin/-/detail/=/cid=legacyd002/":
			_, _ = w.Write([]byte(animeHTML))
		default:
			t.Errorf("unexpected request %s %s%s", r.Method, r.Host, r.URL.RequestURI())
			w.WriteHeader(500)
		}
	})
	fanza := NewFanza(site.deps(hardworkingConfig(false)))
	movie := provider.NewMovieInfoByCID("legacyd002")
	if err := fanza.Parse(context.Background(), movie); err != nil {
		t.Fatalf("Parse: %v", err)
	}
	wantCalls := []string{
		"https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=legacyd002/",
		"https://www.dmm.co.jp/search/?redirect=1&enc=UTF-8&category=&searchstr=legacyd002&commit.x=0&commit.y=0",
		"https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=legacyd002/",
		"https://www.dmm.co.jp/digital/doujin/-/detail/=/cid=legacyd002/",
	}
	if strings.Join(calls, "\n") != strings.Join(wantCalls, "\n") {
		t.Fatalf("calls =\n%s\nwant:\n%s", strings.Join(calls, "\n"), strings.Join(wantCalls, "\n"))
	}
	assertMovieGolden(t, movie, "fanza", "legacyd002.json")
}

func TestFanzaLegacyDefaultErrorHealthTable(t *testing.T) {
	videoaHTML := readTestFile(t, "fanza", "legacy_videoa.html")
	badScoreHTML := strings.Replace(videoaHTML, `<p class="d-review__average"><strong>4.5</strong></p>`, "", 1)
	badScoreHTML = strings.Replace(badScoreHTML, "/rating/40.gif", "/rating/bad.gif", 1)
	missingTitleHTML := `<html><body><table class="mg-b12"><tr><td><table><tr><td>品番：</td><td>legacyv001</td></tr></table></td></tr></table></body></html>`
	cases := []struct {
		name       string
		handler    http.HandlerFunc
		wantHealth string
		check      func(t *testing.T, err error)
	}{
		{
			name: "missing_cid_number",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`<html><body><div class="hreview"><h1>T</h1></div></body></html>`))
			},
			wantHealth: "http_error",
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindWebsite)
				if crawlErr.Reason != "FANZA 旧版详情缺少 CID 或与查询不匹配" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name: "cid_mismatch",
			handler: func(w http.ResponseWriter, r *http.Request) {
				body := strings.Replace(videoaHTML, "<td>legacyv001</td>", "<td>other001</td>", 1)
				_, _ = w.Write([]byte(body))
			},
			wantHealth: "http_error",
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindWebsite)
				if crawlErr.Reason != "FANZA 旧版详情缺少 CID 或与查询不匹配" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name: "missing_title_is_index_error",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(missingTitleHTML))
			},
			wantHealth: "invalid_response",
			check: func(t *testing.T, err error) {
				requireCrawlError(t, err, provider.KindInvalidResponse)
			},
		},
		{
			name: "score_value_error_invalid_response",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(badScoreHTML))
			},
			wantHealth: "invalid_response",
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindInvalidResponse)
				if !strings.Contains(crawlErr.Reason, "invalid syntax") {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name: "empty_body",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(200)
			},
			wantHealth: "other",
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindOther)
				if crawlErr.Reason != "Document is empty" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name: "region_block_text",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`<html><body>not available in your region</body></html>`))
			},
			wantHealth: "blocked",
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindBlocked)
				if crawlErr.Reason != "FANZA不允许从当前IP所在地区访问，请检查你的网络和代理服务器设置" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name: "redirect_age_check",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/digital/videoa/-/detail/=/cid=legacyv001/" {
					http.Redirect(w, r, "https://www.dmm.co.jp/age_check/?x=1", http.StatusFound)
					return
				}
				_, _ = w.Write([]byte(`<html><body>age check</body></html>`))
			},
			wantHealth: "blocked",
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindBlocked)
				if crawlErr.Reason != "FANZA 请求受限，请检查访问地区和年龄验证状态" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name: "redirect_login",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/digital/videoa/-/detail/=/cid=legacyv001/" {
					http.Redirect(w, r, "https://www.dmm.co.jp/login/?x=1", http.StatusFound)
					return
				}
				_, _ = w.Write([]byte(`<html><body>login</body></html>`))
			},
			wantHealth: "blocked",
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindBlocked)
				if crawlErr.Reason != "FANZA 请求受限，请检查访问地区和年龄验证状态" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name: "http_401",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(401)
			},
			wantHealth: "blocked",
			check: func(t *testing.T, err error) {
				requireCrawlError(t, err, provider.KindBlocked)
			},
		},
		{
			name: "http_403",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(403)
			},
			wantHealth: "blocked",
			check: func(t *testing.T, err error) {
				requireCrawlError(t, err, provider.KindBlocked)
			},
		},
		{
			name: "http_429",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(429)
			},
			wantHealth: "blocked",
			check: func(t *testing.T, err error) {
				requireCrawlError(t, err, provider.KindBlocked)
			},
		},
		{
			name: "http_500",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(500)
			},
			wantHealth: "http_error",
			check: func(t *testing.T, err error) {
				requireStatusError(t, err, 500)
			},
		},
		{
			name: "challenge_200",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`<html><head><title>Just a moment...</title></head><body>cf_chl_opt cloudflare</body></html>`))
			},
			wantHealth: "challenge_required",
			check: func(t *testing.T, err error) {
				requireCrawlError(t, err, provider.KindChallenge)
			},
		},
		{
			name: "challenge_header",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("cf-mitigated", "challenge")
				_, _ = w.Write([]byte(`<html><body>checking</body></html>`))
			},
			wantHealth: "challenge_required",
			check: func(t *testing.T, err error) {
				requireCrawlError(t, err, provider.KindChallenge)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			site := newTestSite(t, tc.handler)
			fanza := NewFanza(site.deps(hardworkingConfig(false)))
			err := fanza.Parse(context.Background(), provider.NewMovieInfoByCID("legacyv001"))
			if err == nil {
				t.Fatal("expected error")
			}
			tc.check(t, err)
			if got := errorHealth(err); got != tc.wantHealth {
				t.Fatalf("health = %q, want %q (err=%v)", got, tc.wantHealth, err)
			}
		})
	}
}

func TestFanzaDetailCatalogErrorHealthTable(t *testing.T) {
	const cid = "legacyv001"
	cases := []struct {
		name       string
		video      func(w http.ResponseWriter, r *http.Request)
		wantHealth string
		check      func(t *testing.T, err error)
	}{
		{
			name: "detail_401", wantHealth: "blocked",
			video: func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) },
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindBlocked)
				if crawlErr.Reason != "FANZA 详情请求受限（HTTP 401）" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name: "detail_403", wantHealth: "blocked",
			video: func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(403) },
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindBlocked)
				if crawlErr.Reason != "FANZA 详情请求受限（HTTP 403）" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name: "detail_429", wantHealth: "blocked",
			video: func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(429) },
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindBlocked)
				if crawlErr.Reason != "FANZA 详情请求受限（HTTP 429）" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			// parse_data checks response.status_code == 404 before
			// _parse_detail, so a redirected video 404 falls into the legacy
			// search path and ends as MovieNotFoundError.
			name: "detail_404_falls_back_to_legacy_search", wantHealth: "not_found",
			video: func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(404) },
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindNotFound)
				if crawlErr.Reason != "javsp.web.fanza: 未找到影片: 'legacyv001'" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name: "detail_500", wantHealth: "http_error",
			video: func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) },
			check: func(t *testing.T, err error) {
				requireStatusError(t, err, 500)
			},
		},
		{
			name: "detail_challenge_200", wantHealth: "challenge_required",
			video: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`<html><head><title>Just a moment...</title></head><body>cf_chl_opt cloudflare</body></html>`))
			},
			check: func(t *testing.T, err error) {
				requireCrawlError(t, err, provider.KindChallenge)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			site := newTestSite(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Host {
				case "www.dmm.co.jp":
					http.Redirect(w, r, "https://video.dmm.co.jp/av/content/?id="+cid, http.StatusFound)
				case "video.dmm.co.jp":
					tc.video(w, r)
				default:
					t.Errorf("unexpected request %s %s%s", r.Method, r.Host, r.URL.RequestURI())
					w.WriteHeader(500)
				}
			})
			fanza := NewFanza(site.deps(nil))
			err := fanza.Parse(context.Background(), provider.NewMovieInfoByCID(cid))
			if err == nil {
				t.Fatal("expected error")
			}
			tc.check(t, err)
			if got := errorHealth(err); got != tc.wantHealth {
				t.Fatalf("health = %q, want %q (err=%v)", got, tc.wantHealth, err)
			}
		})
	}
}

func TestFanzaLegacyCandidateErrors(t *testing.T) {
	const cid = "legacyd002"
	searchHTML := readTestFile(t, "fanza", "legacy_search.html")
	animeHTML := readTestFile(t, "fanza", "legacy_anime.html")
	missingRatingHTML := strings.Replace(animeHTML, `<tr><td>平均評価：</td><td><img src="/rating/40.gif"></td></tr>`, "", 1)
	badRatingHTML := strings.Replace(animeHTML, "/rating/40.gif", "/rating/bad.gif", 1)
	cases := []struct {
		name       string
		doujin     string
		wantHealth string
		check      func(t *testing.T, err error)
	}{
		{
			name:       "website_error_caught_into_candidate_summary",
			doujin:     `<html><body>changed</body></html>`,
			wantHealth: "http_error",
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindWebsite)
				if crawlErr.Reason != "FANZA: 无法解析 CID "+cid+" 的候选详情" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name:       "index_error_caught_into_candidate_summary",
			doujin:     missingRatingHTML,
			wantHealth: "http_error",
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindWebsite)
				if crawlErr.Reason != "FANZA: 无法解析 CID "+cid+" 的候选详情" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name:       "value_error_not_caught",
			doujin:     badRatingHTML,
			wantHealth: "invalid_response",
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindInvalidResponse)
				if strings.Contains(crawlErr.Reason, "候选详情") {
					t.Fatalf("ValueError should not be wrapped into candidate summary: %q", crawlErr.Reason)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			site := newTestSite(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Host == "www.dmm.co.jp" && r.URL.Path == "/digital/videoa/-/detail/=/cid="+cid+"/":
					w.WriteHeader(404)
				case r.Host == "www.dmm.co.jp" && r.URL.Path == "/search/":
					_, _ = w.Write([]byte(searchHTML))
				case r.Host == "www.dmm.co.jp" && r.URL.Path == "/digital/doujin/-/detail/=/cid="+cid+"/":
					_, _ = w.Write([]byte(tc.doujin))
				case r.Host == "www.dmm.co.jp" && r.URL.Path == "/mono/videoa/-/detail/=/cid="+cid+"/":
					w.WriteHeader(404)
				default:
					t.Errorf("unexpected request %s %s%s", r.Method, r.Host, r.URL.RequestURI())
					w.WriteHeader(500)
				}
			})
			fanza := NewFanza(site.deps(hardworkingConfig(false)))
			err := fanza.Parse(context.Background(), provider.NewMovieInfoByCID(cid))
			if err == nil {
				t.Fatal("expected error")
			}
			tc.check(t, err)
			if got := errorHealth(err); got != tc.wantHealth {
				t.Fatalf("health = %q, want %q (err=%v)", got, tc.wantHealth, err)
			}
		})
	}
}

func TestFanzaCIDRequiredAndIdentity(t *testing.T) {
	site := newTestSite(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s %s%s", r.Method, r.Host, r.URL.RequestURI())
	})
	fanza := NewFanza(site.deps(nil))
	err := fanza.Parse(context.Background(), provider.NewMovieInfo("ABC-001"))
	if err == nil {
		t.Fatal("expected error when cid is nil")
	}
	requireCrawlError(t, err, provider.KindInvalidResponse)
	if health := errorHealth(err); health != "invalid_response" {
		t.Fatalf("health = %q", health)
	}
	if fanza.Name() != "fanza" || fanza.Site() != "fanza" || !fanza.SupportsCopy() {
		t.Fatal("fanza identity/copy mismatch")
	}
}
