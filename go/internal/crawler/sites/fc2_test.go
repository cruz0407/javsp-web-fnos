package sites

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"javsp-go/internal/provider"
)

func TestParseFC2ID(t *testing.T) {
	valid := map[string]string{
		"FC2-718323":         "718323",
		"fc2-ppv-123456":     "123456",
		"FC2_123456":         "123456",
		"FC2 12345":          "12345",
		"  FC2-PPV_1234567 ": "1234567",
		"FC2___123456":       "123456",
	}
	for input, want := range valid {
		got, ok := ParseFC2ID(input)
		if !ok || got != want {
			t.Fatalf("ParseFC2ID(%q) = %q,%v want %q,true", input, got, ok, want)
		}
	}
	for _, input := range []string{"FC2-1234", "FC2-12345678", "ABC-123", "FC2-12345X", "FC2-PPV-", "", "FC2-123456-1"} {
		if got, ok := ParseFC2ID(input); ok {
			t.Fatalf("ParseFC2ID(%q) = %q,true want false", input, got)
		}
	}
}

func TestFC2StarsMatchesPythonGolden(t *testing.T) {
	article := readTestFile(t, "fc2", "article.html")
	var gotHost, gotPath, gotQuery, gotCookie string
	var calls int
	site := newTestSite(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		gotHost = r.Host
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		gotCookie = r.Header.Get("Cookie")
		_, _ = w.Write([]byte(article))
	})
	fc2 := NewFC2(site.deps(hardworkingConfig(false)))
	movie := provider.NewMovieInfo("FC2-718323")
	if err := fc2.Parse(context.Background(), movie); err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
	if gotHost != "adult.contents.fc2.com" || gotPath != "/article/718323/" || gotQuery != "" || gotCookie != "" {
		t.Fatalf("request = host=%q path=%q query=%q cookie=%q", gotHost, gotPath, gotQuery, gotCookie)
	}
	assertMovieGolden(t, movie, "fc2", "FC2-718323.json")
}

func TestFC2HardworkingMatchesPythonGolden(t *testing.T) {
	article := readTestFile(t, "fc2", "article.html")
	review := readTestFile(t, "fc2", "review.html")
	sample := readTestFile(t, "fc2", "sample.json")
	var calls []string
	site := newTestSite(t, func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, "https://"+r.Host+r.URL.RequestURI())
		switch {
		case r.Host == "adult.contents.fc2.com" && r.URL.Path == "/article/718323/":
			_, _ = w.Write([]byte(article))
		case r.Host == "adult.contents.fc2.com" && r.URL.Path == "/article/718323/review":
			_, _ = w.Write([]byte(review))
		case r.Host == "adult.contents.fc2.com" && r.URL.Path == "/api/v2/videos/718323/sample" &&
			r.URL.RawQuery == "key=samplekey123":
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = w.Write([]byte(sample))
		default:
			t.Errorf("unexpected request %s %s%s", r.Method, r.Host, r.URL.RequestURI())
			w.WriteHeader(500)
		}
	})
	fc2 := NewFC2(site.deps(hardworkingConfig(true)))
	movie := provider.NewMovieInfo("FC2-718323")
	if err := fc2.Parse(context.Background(), movie); err != nil {
		t.Fatalf("Parse: %v", err)
	}
	wantCalls := []string{
		"https://adult.contents.fc2.com/article/718323/",
		"https://adult.contents.fc2.com/article/718323/review",
		"https://adult.contents.fc2.com/api/v2/videos/718323/sample?key=samplekey123",
	}
	if strings.Join(calls, "\n") != strings.Join(wantCalls, "\n") {
		t.Fatalf("calls =\n%s\nwant:\n%s", strings.Join(calls, "\n"), strings.Join(wantCalls, "\n"))
	}
	assertMovieGolden(t, movie, "fc2", "FC2-718323-hardworking.json")
}

func TestFC2HardworkingOptionalFailuresIgnored(t *testing.T) {
	article := readTestFile(t, "fc2", "article.html")
	cases := []struct {
		name   string
		review func(w http.ResponseWriter, r *http.Request)
		sample func(w http.ResponseWriter, r *http.Request)
	}{
		{
			name:   "review_500_and_sample_500",
			review: func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) },
			sample: func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) },
		},
		{
			name: "review_below_two_votes_and_invalid_sample_json",
			review: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`<html><body><ul class="items_comment_headerReviewInArea"><li><div><span>5</span></div><span>1</span></li></ul></body></html>`))
			},
			sample: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`{bad json`))
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			site := newTestSite(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/article/718323/":
					_, _ = w.Write([]byte(article))
				case r.URL.Path == "/article/718323/review":
					tc.review(w, r)
				case r.URL.Path == "/api/v2/videos/718323/sample":
					tc.sample(w, r)
				default:
					t.Errorf("unexpected request %s %s%s", r.Method, r.Host, r.URL.RequestURI())
					w.WriteHeader(500)
				}
			})
			fc2 := NewFC2(site.deps(hardworkingConfig(true)))
			movie := provider.NewMovieInfo("FC2-718323")
			if err := fc2.Parse(context.Background(), movie); err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if movie.Score != nil {
				t.Fatalf("score = %q, want nil", *movie.Score)
			}
			if movie.PreviewVideo != nil {
				t.Fatalf("preview_video = %q, want nil", *movie.PreviewVideo)
			}
			if movie.Title == nil || *movie.Title != "【個人撮影】テスト作品 タイトル" {
				t.Fatalf("title = %v", movie.Title)
			}
			if movie.Duration == nil || *movie.Duration != "78" {
				t.Fatalf("duration = %v", movie.Duration)
			}
		})
	}
}

func TestFC2HardworkingWithoutIframeSkipsSampleAPI(t *testing.T) {
	article := readTestFile(t, "fc2", "article.html")
	article = strings.Replace(article, `<section class="items_article_Contents">`, `<section class="items_article_Contents_Removed">`, 1)
	var paths []string
	site := newTestSite(t, func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if r.URL.Path == "/article/718323/review" {
			_, _ = w.Write([]byte(readTestFile(t, "fc2", "review.html")))
			return
		}
		_, _ = w.Write([]byte(article))
	})
	fc2 := NewFC2(site.deps(hardworkingConfig(true)))
	movie := provider.NewMovieInfo("FC2-718323")
	if err := fc2.Parse(context.Background(), movie); err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(paths) != 2 || paths[0] != "/article/718323/" || paths[1] != "/article/718323/review" {
		t.Fatalf("paths = %v", paths)
	}
	if movie.Score == nil || *movie.Score != "9.60" {
		t.Fatalf("score = %v", movie.Score)
	}
	if movie.PreviewVideo != nil {
		t.Fatalf("preview_video = %q, want nil", *movie.PreviewVideo)
	}
}

func TestFC2GetMovieScore(t *testing.T) {
	cases := []struct {
		name      string
		body      string
		wantFound bool
		wantScore float64
	}{
		{
			name:      "fixture_average",
			body:      readTestFile(t, "fc2", "review.html"),
			wantFound: true,
			wantScore: 9.6,
		},
		{
			name: "less_than_two_votes",
			body: `<html><body><ul class="items_comment_headerReviewInArea">
				<li><div><span>5</span></div><span>1</span></li></ul></body></html>`,
			wantFound: false,
		},
		{
			name: "duplicate_score_overwrites_like_python_dict",
			body: `<html><body><ul class="items_comment_headerReviewInArea">
				<li><div><span>5</span></div><span>8</span></li>
				<li><div><span>5</span></div><span>2</span></li></ul></body></html>`,
			wantFound: true,
			wantScore: 10.0,
		},
		{
			name: "invalid_entries_skipped",
			body: `<html><body><ul class="items_comment_headerReviewInArea">
				<li><div><span> 5 </span></div><span>9</span></li>
				<li><div><span>+4</span></div><span>9</span></li>
				<li><div><span>4</span></div><span>2v</span></li>
				<li><div><span>3</span></div><span>2</span></li></ul></body></html>`,
			wantFound: true,
			wantScore: 6.0, // 3*2/2*2
		},
		{
			name:      "no_list",
			body:      `<html><body><div>changed</div></body></html>`,
			wantFound: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			site := newTestSite(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/article/718323/review" {
					t.Errorf("unexpected request %s", r.URL.Path)
					w.WriteHeader(500)
					return
				}
				_, _ = w.Write([]byte(tc.body))
			})
			fc2 := NewFC2(site.deps(nil))
			score, found, err := fc2.getMovieScore(context.Background(), "718323")
			if err != nil {
				t.Fatalf("getMovieScore: %v", err)
			}
			if found != tc.wantFound {
				t.Fatalf("found = %v, want %v (score=%v)", found, tc.wantFound, score)
			}
			if found && score != tc.wantScore {
				t.Fatalf("score = %v, want %v", score, tc.wantScore)
			}
		})
	}
}

func TestFC2ErrorHealthTable(t *testing.T) {
	article := readTestFile(t, "fc2", "article.html")
	missingOGURL := strings.Replace(article,
		`<meta property="og:url" content="https://adult.contents.fc2.com/article/718323/">`, ``, 1)
	ogMismatch := strings.Replace(article,
		`<meta property="og:url" content="https://adult.contents.fc2.com/article/718323/">`,
		`<meta property="og:url" content="https://adult.contents.fc2.com/article/999999/">`, 1)
	emptyTitle := strings.Replace(article,
		`<h3>【個人撮影】</h3><h3>テスト作品 タイトル</h3>`, `<h3></h3><h3>   </h3>`, 1)

	cases := []struct {
		name       string
		dvdid      string
		handler    http.HandlerFunc
		wantHealth string
		check      func(t *testing.T, err error)
	}{
		{
			name: "invalid_number", dvdid: "XYZ-123",
			handler: func(w http.ResponseWriter, r *http.Request) {
				t.Errorf("unexpected request for invalid id: %s", r.URL)
				w.WriteHeader(500)
			},
			wantHealth: "not_found", // health._CODE_MISMATCH_RE: "Invalid \\w+ number"
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindInvalidResponse)
				if crawlErr.Reason != "Invalid FC2 number: XYZ-123" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
				if health := crawlErr.HealthStatus(); health != "not_found" {
					t.Fatalf("CrawlError.HealthStatus = %q, want not_found", health)
				}
			},
		},
		{
			name: "http_404", dvdid: "FC2-718323", wantHealth: "not_found",
			handler: func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(404) },
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindNotFound)
				if crawlErr.Reason != "javsp.web.fc2: 未找到影片: 'FC2-718323'" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name: "http_401", dvdid: "FC2-718323", wantHealth: "blocked",
			handler: func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) },
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindBlocked)
				if crawlErr.Reason != "FC2 拒绝请求，请检查访问地区及登录状态" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name: "http_403", dvdid: "FC2-718323", wantHealth: "blocked",
			handler: func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(403) },
			check: func(t *testing.T, err error) {
				requireCrawlError(t, err, provider.KindBlocked)
			},
		},
		{
			name: "http_429", dvdid: "FC2-718323", wantHealth: "blocked",
			handler: func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(429) },
			check: func(t *testing.T, err error) {
				requireCrawlError(t, err, provider.KindBlocked)
			},
		},
		{
			name: "http_500", dvdid: "FC2-718323", wantHealth: "http_error",
			handler: func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) },
			check: func(t *testing.T, err error) {
				requireStatusError(t, err, 500)
			},
		},
		{
			name: "empty_body", dvdid: "FC2-718323", wantHealth: "other",
			handler: func(w http.ResponseWriter, r *http.Request) {},
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindOther)
				if crawlErr.Reason != "Document is empty" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name: "structure_change_no_container", dvdid: "FC2-718323", wantHealth: "http_error",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`<html><head><title>商品</title></head><body><div>layout changed</div></body></html>`))
			},
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindWebsite)
				if crawlErr.Reason != "fc2: 页面缺少影片信息区域，可能是页面结构变化或返回了异常页" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name: "access_denied_page", dvdid: "FC2-718323", wantHealth: "blocked",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`<html><head><title>商品</title></head><body>Access Denied</body></html>`))
			},
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindBlocked)
				if crawlErr.Reason != "fc2: 站点返回验证页，请检查代理出口及登录状态" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name: "body_video_not_found_token", dvdid: "FC2-718323", wantHealth: "not_found",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`<html><head><title>商品</title></head><body>video not found</body></html>`))
			},
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindNotFound)
				// parsing.detail_container passes site='fc2' (short name).
				if crawlErr.Reason != "fc2: 未找到影片: 'FC2-718323'" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name: "notice_page_chinese", dvdid: "FC2-718323", wantHealth: "not_found",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`<html><head><title>找不到您要找的商品</title></head><body></body></html>`))
			},
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindNotFound)
				if crawlErr.Reason != "javsp.web.fc2: 未找到影片: 'FC2-718323'" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name: "notice_page_japanese", dvdid: "FC2-718323", wantHealth: "not_found",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`<html><head><title>お探しの商品が見つかりませんでした</title></head><body></body></html>`))
			},
			check: func(t *testing.T, err error) {
				requireCrawlError(t, err, provider.KindNotFound)
			},
		},
		{
			name: "challenge_200", dvdid: "FC2-718323", wantHealth: "challenge_required",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`<html><head><title>Just a moment...</title></head><body>cf_chl_opt cloudflare</body></html>`))
			},
			check: func(t *testing.T, err error) {
				requireCrawlError(t, err, provider.KindChallenge)
			},
		},
		{
			name: "challenge_header", dvdid: "FC2-718323", wantHealth: "challenge_required",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("cf-mitigated", "challenge")
				_, _ = w.Write([]byte(`<html><body>checking</body></html>`))
			},
			check: func(t *testing.T, err error) {
				requireCrawlError(t, err, provider.KindChallenge)
			},
		},
		{
			name: "missing_og_url", dvdid: "FC2-718323", wantHealth: "http_error",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(missingOGURL))
			},
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindWebsite)
				if crawlErr.Reason != "FC2: 详情页缺少商品地址，无法确认商品号" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name: "og_url_mismatch", dvdid: "FC2-718323", wantHealth: "not_found",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(ogMismatch))
			},
			check: func(t *testing.T, err error) {
				requireCrawlError(t, err, provider.KindNotFound)
			},
		},
		{
			name: "empty_title", dvdid: "FC2-718323", wantHealth: "http_error",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(emptyTitle))
			},
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindWebsite)
				if crawlErr.Reason != "fc2: 页面缺少影片标题，无法确认有效资料" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name: "redirect_to_id_fc2_com", dvdid: "FC2-718323", wantHealth: "blocked",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.Host == "adult.contents.fc2.com" {
					http.Redirect(w, r, "https://id.fc2.com/login?service=adult", http.StatusFound)
					return
				}
				_, _ = w.Write([]byte(`<html><head><title>ログイン</title></head><body>login</body></html>`))
			},
			check: func(t *testing.T, err error) {
				crawlErr := requireCrawlError(t, err, provider.KindBlocked)
				if crawlErr.Reason != "FC2 拒绝请求，请检查访问地区及登录状态" {
					t.Fatalf("reason = %q", crawlErr.Reason)
				}
			},
		},
		{
			name: "redirect_final_path_mismatch", dvdid: "FC2-718323", wantHealth: "not_found",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/article/718323/" {
					http.Redirect(w, r, "https://adult.contents.fc2.com/article/999999/", http.StatusFound)
					return
				}
				_, _ = w.Write([]byte(article))
			},
			check: func(t *testing.T, err error) {
				requireCrawlError(t, err, provider.KindNotFound)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			site := newTestSite(t, tc.handler)
			fc2 := NewFC2(site.deps(hardworkingConfig(false)))
			err := fc2.Parse(context.Background(), provider.NewMovieInfo(tc.dvdid))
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

func TestFC2CoverFallbackAndIdentity(t *testing.T) {
	article := readTestFile(t, "fc2", "article.html")
	article = strings.Replace(article,
		`<img src="https://contents-thumbnail2.fc2.com/w276/storage52000.contents.fc2.com/file/315/31464497/1598506087.22.jpg">`,
		`<img src="https://example.com/no_image.jpg">`, 1)
	article = strings.Replace(article,
		`<meta property="og:image" content="https://storage52000.contents.fc2.com/file/315/31464497/1598506087.22.jpg">`,
		`<meta property="og:image" content="https://example.com/now_printing.jpg">`, 1)
	site := newTestSite(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(article))
	})
	fc2 := NewFC2(site.deps(hardworkingConfig(false)))
	movie := provider.NewMovieInfo("FC2-718323")
	if err := fc2.Parse(context.Background(), movie); err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if movie.BigCover != nil {
		t.Fatalf("big_cover = %q, want nil for placeholder", *movie.BigCover)
	}
	if movie.Cover == nil || *movie.Cover != "https://contents-thumbnail2.fc2.com/w1280/storage58000.contents.fc2.com/file/315/31464497/1642819488.71.jpg" {
		t.Fatalf("cover = %v, want first preview pic", movie.Cover)
	}
	if fc2.Name() != "fc2" || fc2.Site() != "fc2" || fc2.SupportsCopy() {
		t.Fatal("fc2 identity/copy mismatch")
	}
}
