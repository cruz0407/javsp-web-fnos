package sites

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"

	"javsp-go/internal/crawlkit"
	"javsp-go/internal/provider"
)

const (
	// FanzaModule mirrors Python __name__ for error/event messages.
	FanzaModule       = "javsp.web.fanza"
	fanzaBaseURL      = "https://www.dmm.co.jp"
	fanzaCatalogURL   = "https://api.video.dmm.co.jp/graphql"
	fanzaVideoHost    = "video.dmm.co.jp"
	fanzaCatalogQuery = `query JavSPProduct($id: ID!) {
  ppvContent(id: $id) {
    id title description makerReleasedAt duration
    maker { name }
    label { name }
    series { name }
    actresses { name }
    directors { name }
    genres { id name }
    packageImage { largeUrl mediumUrl }
    sampleImages { imageUrl }
  }
}`
)

var (
	fanzaMainCookies = map[string]string{"age_check_done": "1"}
	fanzaMainHeaders = map[string]string{"Accept-Language": "ja,en-US;q=0.9"}
	fanzaAPIHeaders  = map[string]string{
		"Content-Type": "application/json",
		"Accept":       "application/json",
		"Origin":       "https://" + fanzaVideoHost,
		"Referer":      "https://" + fanzaVideoHost + "/",
	}
	fanzaLegacyDetailRE = regexp.MustCompile(`^/([^/]+)/([^/]+)/-/detail/=/cid=([^/]+)/?$`)
	fanzaBraceRE        = regexp.MustCompile(`\{.*\}`)

	fanzaProductPriority = map[string]int{"digital": 10, "mono": 5, "monthly": 2, "rental": 1}
	fanzaTypePriority    = map[string]int{
		"videoa": 10, "anime": 8, "nikkatsu": 6, "doujin": 4,
		"dvd": 3, "ppr": 2, "paradisetv": 1,
	}
)

// FanzaCandidate is one sorted legacy search result.
type FanzaCandidate struct {
	Product string
	Type    string
	URL     string
}

// fanzaIndexError marks an IndexError-equivalent raised by a legacy page
// parser: parse_data catches it for candidate pages (and finally raises
// WebsiteError), while the default-URL path lets it classify invalid_response.
type fanzaIndexError struct {
	crawl *provider.CrawlError
}

func (e *fanzaIndexError) Error() string { return e.crawl.Error() }
func (e *fanzaIndexError) Unwrap() error { return e.crawl }

func fanzaIndexErrorf(format string, args ...any) error {
	return &fanzaIndexError{crawl: provider.InvalidResponseError(FanzaModule, fmt.Sprintf(format, args...))}
}

// Fanza implements vendor/JavSP/javsp/web/fanza.py.
type Fanza struct {
	deps provider.Deps
}

// NewFanza builds the fanza provider.
func NewFanza(deps provider.Deps) *Fanza { return &Fanza{deps: deps} }

// Name implements provider.Provider.
func (f *Fanza) Name() string { return "fanza" }

// Site implements provider.Provider.
func (f *Fanza) Site() string { return "fanza" }

// SupportsCopy mirrors _COPY_CAPABLE_BUILT_INS containing fanza.
func (f *Fanza) SupportsCopy() bool { return true }

func (f *Fanza) hardworking() bool {
	return f.deps.Config != nil && f.deps.Config.Crawler.Hardworking
}

// Parse mirrors fanza.parse_data.
func (f *Fanza) Parse(ctx context.Context, movie *provider.MovieInfo) error {
	if movie == nil {
		return provider.InvalidResponseError(FanzaModule, "movie is nil")
	}
	if movie.CID == nil {
		return provider.InvalidResponseError(FanzaModule, "'NoneType' object has no attribute 'strip'")
	}
	cid := strings.ToLower(strings.TrimSpace(*movie.CID))
	defaultURL := fanzaBaseURL + "/digital/videoa/-/detail/=/cid=" + cid + "/"
	resp, err := requestGet(ctx, f.deps, defaultURL, fanzaMainCookies, fanzaMainHeaders)
	if err != nil {
		return err
	}
	if resp.StatusCode != 404 {
		return f.parseDetail(ctx, movie, resp, cid, (*Fanza).parseVideoaPage)
	}
	return f.parseLegacyFallback(ctx, movie, cid)
}

type fanzaLegacyParser func(*Fanza, context.Context, *provider.MovieInfo, *goquery.Document) error

// getURLsOfCID mirrors fanza.get_urls_of_cid: keep only matching-cid detail
// links on the base host, normalize the trailing slash, and sort by
// product/type priority (stable descending).
func (f *Fanza) getURLsOfCID(ctx context.Context, cid string) ([]FanzaCandidate, error) {
	query := "redirect=1&enc=UTF-8&category=&searchstr=" + url.QueryEscape(cid) + "&commit.x=0&commit.y=0"
	searchURL := fanzaBaseURL + "/search/?" + query
	resp, err := requestGet(ctx, f.deps, searchURL, fanzaMainCookies, fanzaMainHeaders)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == 404 {
		return nil, provider.NotFoundError(FanzaModule, cid)
	}
	doc, err := f.resp2htmlWrapper(resp)
	if err != nil {
		return nil, err
	}
	baseURL, _ := url.Parse(fanzaBaseURL)
	host := strings.ToLower(baseURL.Hostname())
	anchors := findAttrExact(doc.Selection, "ul", "id", "list").
		ChildrenFiltered("li").
		ChildrenFiltered("div").
		ChildrenFiltered("p").
		ChildrenFiltered("a")
	var matches []FanzaCandidate
	index := map[string]int{}
	for _, href := range selectionAttrValues(anchors, "href") {
		parsed, err := url.Parse(href)
		if err != nil {
			continue
		}
		if !strings.EqualFold(parsed.Hostname(), host) {
			continue
		}
		match := fanzaLegacyDetailRE.FindStringSubmatch(parsed.Path)
		if match == nil || !strings.EqualFold(match[3], cid) {
			continue
		}
		detail := *parsed
		detail.RawQuery = ""
		detail.Fragment = ""
		detail.RawPath = ""
		detail.Path = strings.TrimRight(detail.Path, "/") + "/"
		detailURL := detail.String()
		candidate := FanzaCandidate{Product: match[1], Type: match[2], URL: detailURL}
		if existing, ok := index[detailURL]; ok {
			matches[existing] = candidate
		} else {
			index[detailURL] = len(matches)
			matches = append(matches, candidate)
		}
	}
	if len(matches) == 0 {
		return nil, provider.NotFoundError(FanzaModule, cid)
	}
	sortFanzaSearchResult(matches)
	return matches, nil
}

// sortFanzaSearchResult mirrors fanza.sort_search_result (Python sorted with
// reverse=True keeps equal-key input order, hence SliceStable).
func sortFanzaSearchResult(result []FanzaCandidate) []FanzaCandidate {
	sort.SliceStable(result, func(i, j int) bool {
		leftProduct := fanzaProductPriority[result[i].Product]
		rightProduct := fanzaProductPriority[result[j].Product]
		if leftProduct != rightProduct {
			return leftProduct > rightProduct
		}
		return fanzaTypePriority[result[i].Type] > fanzaTypePriority[result[j].Type]
	})
	return result
}

func fanzaParserForType(kind string) (fanzaLegacyParser, bool) {
	switch kind {
	case "videoa", "ppr", "nikkatsu":
		return (*Fanza).parseVideoaPage, true
	case "anime", "doujin":
		return (*Fanza).parseAnimePage, true
	}
	return nil, false
}

func (f *Fanza) parseLegacyFallback(ctx context.Context, movie *provider.MovieInfo, cid string) error {
	candidates, err := f.getURLsOfCID(ctx, cid)
	if err != nil {
		return err
	}
	var lastErr error
	for _, candidate := range candidates {
		parser, ok := fanzaParserForType(candidate.Type)
		if !ok {
			continue
		}
		resp, err := requestGet(ctx, f.deps, candidate.URL, fanzaMainCookies, fanzaMainHeaders)
		if err != nil {
			return err
		}
		if resp.StatusCode == 404 {
			continue
		}
		err = f.parseDetail(ctx, movie, resp, cid, parser)
		if err == nil {
			return nil
		}
		var indexErr *fanzaIndexError
		if errors.As(err, &indexErr) {
			lastErr = err
			f.debugf("无法解析 FANZA 候选 %s: %v", candidate.URL, err)
			continue
		}
		var crawlErr *provider.CrawlError
		if errors.As(err, &crawlErr) {
			if crawlErr.Kind == provider.KindNotFound {
				continue
			}
			if crawlErr.Kind == provider.KindWebsite {
				lastErr = err
				f.debugf("无法解析 FANZA 候选 %s: %v", candidate.URL, err)
				continue
			}
		}
		return err
	}
	if lastErr != nil {
		return provider.WebsiteError(FanzaModule, fmt.Sprintf("FANZA: 无法解析 CID %s 的候选详情", cid))
	}
	return provider.NotFoundError(FanzaModule, cid)
}

func (f *Fanza) debugf(format string, args ...any) {
	if f.deps.Logf != nil {
		f.deps.Logf(format, args...)
	}
}

func (f *Fanza) resp2htmlWrapper(resp *crawlkit.Response) (*goquery.Document, error) {
	if resp == nil {
		return nil, provider.OtherError(FanzaModule, "response is nil")
	}
	parsedURL, err := url.Parse(resp.URL)
	if err != nil {
		return nil, provider.OtherError(FanzaModule, err.Error())
	}
	path := parsedURL.Path
	if resp.StatusCode == 401 || resp.StatusCode == 403 || resp.StatusCode == 429 ||
		strings.HasPrefix(path, "/age_check/") || strings.HasPrefix(path, "/login/") {
		return nil, provider.BlockedError(FanzaModule, "FANZA 请求受限，请检查访问地区和年龄验证状态")
	}
	if err := detectChallenge(FanzaModule, resp); err != nil {
		return nil, err
	}
	if err := resp.RaiseForStatus(); err != nil {
		return nil, err
	}
	doc, err := parseResponseHTML(FanzaModule, resp)
	if err != nil {
		return nil, err
	}
	if strings.Contains(doc.Text(), "not available in your region") {
		return nil, provider.BlockedError(FanzaModule, "FANZA不允许从当前IP所在地区访问，请检查你的网络和代理服务器设置")
	}
	return doc, nil
}

func (f *Fanza) parseDetail(ctx context.Context, movie *provider.MovieInfo, resp *crawlkit.Response, cid string, parser fanzaLegacyParser) error {
	final, err := url.Parse(resp.URL)
	if err != nil {
		return provider.OtherError(FanzaModule, err.Error())
	}
	finalHost := strings.ToLower(final.Hostname())
	finalPath := strings.TrimRight(final.Path, "/")
	if finalHost == fanzaVideoHost && finalPath == "/av/content" {
		if resp.StatusCode == 401 || resp.StatusCode == 403 || resp.StatusCode == 429 {
			return provider.BlockedError(FanzaModule, fmt.Sprintf("FANZA 详情请求受限（HTTP %d）", resp.StatusCode))
		}
		if err := detectChallenge(FanzaModule, resp); err != nil {
			return err
		}
		if err := resp.RaiseForStatus(); err != nil {
			return err
		}
		return f.parseCatalog(ctx, movie, cid)
	}
	doc, err := f.resp2htmlWrapper(resp)
	if err != nil {
		return err
	}
	number := fanzaLegacyNumber(doc.Selection)
	if number == "" || !strings.EqualFold(number, cid) {
		return provider.WebsiteError(FanzaModule, "FANZA 旧版详情缺少 CID 或与查询不匹配")
	}
	if err := parser(f, ctx, movie, doc); err != nil {
		return err
	}
	movie.URL = provider.StrPtr(resp.URL)
	return nil
}

func fanzaLegacyNumber(root *goquery.Selection) string {
	label := findFirstByDirectText(root, "td", "品番：")
	if label.Length() == 0 {
		return ""
	}
	cell := followingSiblingElements(label, "td").First()
	if cell.Length() == 0 {
		return ""
	}
	return normalizeSpace(cell.Text())
}

func (f *Fanza) parseCatalog(ctx context.Context, movie *provider.MovieInfo, cid string) error {
	queryJSON, err := pyJSONString(fanzaCatalogQuery)
	if err != nil {
		return provider.OtherError(FanzaModule, err.Error())
	}
	idJSON, err := pyJSONString(cid)
	if err != nil {
		return provider.OtherError(FanzaModule, err.Error())
	}
	payload := []byte(fmt.Sprintf(`{"query": %s, "variables": {"id": %s}}`, queryJSON, idJSON))
	resp, err := requestPost(ctx, f.deps, fanzaCatalogURL, payload, nil, fanzaAPIHeaders)
	if err != nil {
		return err
	}
	if resp.StatusCode == 401 || resp.StatusCode == 403 || resp.StatusCode == 429 {
		return provider.BlockedError(FanzaModule, fmt.Sprintf("FANZA 目录请求受限（HTTP %d）", resp.StatusCode))
	}
	if err := detectChallenge(FanzaModule, resp); err != nil {
		return err
	}
	if err := resp.RaiseForStatus(); err != nil {
		return err
	}
	parsed, err := parseJSONAny(resp.Body)
	if err != nil {
		return provider.WebsiteError(FanzaModule, "FANZA 目录没有返回 JSON")
	}
	resultObj, ok := asJSONObject(parsed)
	if !ok {
		return provider.WebsiteError(FanzaModule, "FANZA 目录返回错误或缺少详情字段")
	}
	dataObj, dataOK := asJSONObject(resultObj["data"])
	var itemVal any
	hasContent := false
	if dataOK {
		itemVal, hasContent = dataObj["ppvContent"]
	}
	if !dataOK || !hasContent || isTruthy(resultObj["errors"]) {
		return provider.WebsiteError(FanzaModule, "FANZA 目录返回错误或缺少详情字段")
	}
	if itemVal == nil {
		return provider.NotFoundError(FanzaModule, cid)
	}
	item, ok := asJSONObject(itemVal)
	if !ok {
		return provider.WebsiteError(FanzaModule, "FANZA 详情 CID 与查询不匹配")
	}
	idValue, ok := item["id"].(string)
	if !ok || idValue != cid {
		return provider.WebsiteError(FanzaModule, "FANZA 详情 CID 与查询不匹配")
	}
	titleValue, ok := item["title"].(string)
	if !ok || strings.TrimSpace(titleValue) == "" {
		return provider.WebsiteError(FanzaModule, "FANZA 详情缺少标题")
	}

	var publishDate *string
	if releasedAt, exists := item["makerReleasedAt"]; exists && isTruthy(releasedAt) {
		releasedStr, ok := releasedAt.(string)
		if !ok {
			return provider.InvalidResponseError(FanzaModule, "makerReleasedAt is not a string")
		}
		released, err := parsePythonISO8601(releasedStr)
		if err != nil {
			return provider.InvalidResponseError(FanzaModule, err.Error())
		}
		publishDate = provider.StrPtr(released.Format("2006-01-02"))
	}
	var duration *string
	if durationValue, exists := item["duration"]; exists {
		if seconds, ok := jsonInt(durationValue); ok && seconds > 0 {
			duration = provider.StrPtr(strconv.FormatInt(seconds/60, 10))
		}
	}

	packageObj := map[string]any{}
	if packageValue, exists := item["packageImage"]; exists && isTruthy(packageValue) {
		parsedPackage, ok := asJSONObject(packageValue)
		if !ok {
			return provider.InvalidResponseError(FanzaModule, "packageImage is not an object")
		}
		packageObj = parsedPackage
	}
	var bigCover *string
	if value, exists := packageObj["largeUrl"]; exists {
		bigCover = artworkURLValue(value, "")
	}
	var cover *string
	if value, exists := packageObj["mediumUrl"]; exists {
		cover = artworkURLValue(value, "")
	}
	if cover == nil {
		cover = bigCover
	}

	previewPics := make([]string, 0)
	if samplesValue, exists := item["sampleImages"]; exists && isTruthy(samplesValue) {
		samples, ok := asJSONArray(samplesValue)
		if !ok {
			return provider.InvalidResponseError(FanzaModule, "sampleImages is not an array")
		}
		seen := map[string]bool{}
		for _, rawSample := range samples {
			if !isTruthy(rawSample) {
				continue
			}
			sampleObj, ok := asJSONObject(rawSample)
			if !ok {
				return provider.InvalidResponseError(FanzaModule, "sampleImages entry is not an object")
			}
			var imageValue any
			if value, exists := sampleObj["imageUrl"]; exists {
				imageValue = value
			}
			if sampleURL := sampleImage(imageValue, cid); sampleURL != nil && !seen[*sampleURL] {
				seen[*sampleURL] = true
				previewPics = append(previewPics, *sampleURL)
			}
		}
	}

	plot, err := optionalString(item, "description")
	if err != nil {
		return provider.InvalidResponseError(FanzaModule, err.Error())
	}
	producer, err := fanzaNestedName(item, "maker")
	if err != nil {
		return provider.InvalidResponseError(FanzaModule, err.Error())
	}
	publisher, err := fanzaNestedName(item, "label")
	if err != nil {
		return provider.InvalidResponseError(FanzaModule, err.Error())
	}
	serial, err := fanzaNestedName(item, "series")
	if err != nil {
		return provider.InvalidResponseError(FanzaModule, err.Error())
	}

	actress := make([]string, 0)
	if actressesValue, exists := item["actresses"]; exists && isTruthy(actressesValue) {
		actresses, ok := asJSONArray(actressesValue)
		if !ok {
			return provider.InvalidResponseError(FanzaModule, "actresses is not an array")
		}
		for _, rawActor := range actresses {
			if !isTruthy(rawActor) {
				continue
			}
			actorObj, ok := asJSONObject(rawActor)
			if !ok {
				return provider.InvalidResponseError(FanzaModule, "actresses entry is not an object")
			}
			nameValue, exists := actorObj["name"]
			if !exists || !isTruthy(nameValue) {
				continue
			}
			name, ok := nameValue.(string)
			if !ok {
				return provider.InvalidResponseError(FanzaModule, "actress name is not a string")
			}
			actress = append(actress, name)
		}
	}

	var director *string
	if directorsValue, exists := item["directors"]; exists && isTruthy(directorsValue) {
		directors, ok := asJSONArray(directorsValue)
		if !ok {
			return provider.InvalidResponseError(FanzaModule, "directors is not an array")
		}
		for _, rawActor := range directors {
			if !isTruthy(rawActor) {
				continue
			}
			actorObj, ok := asJSONObject(rawActor)
			if !ok {
				return provider.InvalidResponseError(FanzaModule, "directors entry is not an object")
			}
			nameValue, exists := actorObj["name"]
			if !exists || !isTruthy(nameValue) {
				continue
			}
			name, ok := nameValue.(string)
			if !ok {
				return provider.InvalidResponseError(FanzaModule, "director name is not a string")
			}
			director = &name
			break
		}
	}

	genre := make([]string, 0)
	genreID := make([]string, 0)
	if genresValue, exists := item["genres"]; exists && isTruthy(genresValue) {
		genres, ok := asJSONArray(genresValue)
		if !ok {
			return provider.InvalidResponseError(FanzaModule, "genres is not an array")
		}
		for _, rawGenre := range genres {
			if !isTruthy(rawGenre) {
				continue
			}
			genreObj, ok := asJSONObject(rawGenre)
			if !ok {
				return provider.InvalidResponseError(FanzaModule, "genres entry is not an object")
			}
			nameValue, hasName := genreObj["name"]
			idValue, hasID := genreObj["id"]
			if !hasName || !isTruthy(nameValue) || !hasID || !isTruthy(idValue) {
				continue
			}
			name, ok := nameValue.(string)
			if !ok {
				return provider.InvalidResponseError(FanzaModule, "genre name is not a string")
			}
			var id string
			switch value := idValue.(type) {
			case string:
				id = value
			case jsonNumber:
				id = string(value)
			default:
				if number, ok := jsonInt(idValue); ok {
					id = strconv.FormatInt(number, 10)
				} else {
					return provider.InvalidResponseError(FanzaModule, "genre id is not a string")
				}
			}
			genre = append(genre, name)
			genreID = append(genreID, id)
		}
	}

	movie.BigCover = bigCover
	movie.Cover = cover
	if movie.Cover == nil {
		movie.Cover = bigCover
	}
	movie.PreviewPics = previewPics
	movie.Plot = plot
	movie.Producer = producer
	movie.Publisher = publisher
	movie.Serial = serial
	movie.Actress = actress
	movie.Director = director
	movie.Genre = genre
	movie.GenreID = genreID
	movie.CID = provider.StrPtr(cid)
	movie.Title = provider.StrPtr(strings.TrimSpace(titleValue))
	movie.Uncensored = provider.BoolPtr(false)
	movie.URL = provider.StrPtr("https://" + fanzaVideoHost + "/av/content/?id=" + url.QueryEscape(cid))
	if publishDate != nil {
		movie.PublishDate = publishDate
	}
	if duration != nil {
		movie.Duration = duration
	}
	return nil
}

// jsonNumber is an alias so the switch above can preserve JSON number strings
// without importing encoding/json in this file's main imports.
type jsonNumber = json.Number

func fanzaNestedName(item map[string]any, key string) (*string, error) {
	value, exists := item[key]
	if !exists || !isTruthy(value) {
		return nil, nil
	}
	object, ok := asJSONObject(value)
	if !ok {
		return nil, fmt.Errorf("%s is not an object", key)
	}
	return optionalString(object, "name")
}

// fanzaFollowingTdTexts returns direct text nodes across following td siblings
// of the first td whose direct text equals label, mirroring
// //td[text()='label']/following-sibling::td/text().
func fanzaFollowingTdTexts(root *goquery.Selection, label string) []string {
	labelCell := findFirstByDirectText(root, "td", label)
	if labelCell.Length() == 0 {
		return nil
	}
	var out []string
	labelCell.NextAllFiltered("td").Each(func(_ int, cell *goquery.Selection) {
		out = append(out, directTexts(cell)...)
	})
	return out
}

// fanzaFollowingTdAnchorText returns the first direct text under an anchor
// child of any following td sibling, mirroring
// //td[text()='label']/following-sibling::td/a/text().
func fanzaFollowingTdAnchorText(root *goquery.Selection, label string) (string, bool) {
	labelCell := findFirstByDirectText(root, "td", label)
	if labelCell.Length() == 0 {
		return "", false
	}
	anchors := labelCell.NextAllFiltered("td").ChildrenFiltered("a")
	return firstDirectText(anchors.First())
}

func fanzaContainer(root *goquery.Selection) *goquery.Selection {
	tables := findClassExact(root, "table", "mg-b12")
	if tables.Length() == 0 {
		return nil
	}
	cells := tables.First().Find("tr").ChildrenFiltered("td")
	if cells.Length() == 0 {
		return nil
	}
	return cells.First()
}

func fanzaGenreAnchors(root *goquery.Selection, includeKeywordParam bool) *goquery.Selection {
	labelCell := findFirstByDirectText(root, "td", "ジャンル：")
	if labelCell.Length() == 0 {
		return nil
	}
	anchors := labelCell.NextAllFiltered("td").ChildrenFiltered("a")
	return anchors.FilterFunction(func(_ int, anchor *goquery.Selection) bool {
		href, ok := anchor.Attr("href")
		if !ok {
			return false
		}
		if strings.Contains(href, "article=keyword") {
			return true
		}
		return includeKeywordParam && strings.Contains(href, "?keyword=")
	})
}

func appendFanzaGenres(anchors *goquery.Selection) ([]string, []string) {
	genre := make([]string, 0)
	genreID := make([]string, 0)
	if anchors == nil {
		return genre, genreID
	}
	anchors.Each(func(_ int, anchor *goquery.Selection) {
		genre = append(genre, strings.TrimSpace(anchor.Text()))
		href, _ := anchor.Attr("href")
		parts := strings.Split(href, "=")
		last := parts[len(parts)-1]
		genreID = append(genreID, strings.Trim(last, "/"))
	})
	return genre, genreID
}

func (f *Fanza) parseVideoaPage(ctx context.Context, movie *provider.MovieInfo, doc *goquery.Document) error {
	root := doc.Selection
	titleNodes := selectionDirectTextNodes(findClassExact(root, "div", "hreview").ChildrenFiltered("h1"))
	if len(titleNodes) == 0 {
		return fanzaIndexErrorf("IndexError: missing videoa title")
	}
	title := titleNodes[0]

	container := fanzaContainer(root)
	if container == nil {
		return fanzaIndexErrorf("IndexError: missing videoa container")
	}
	_ = container

	coverAnchor := findAttrExact(root, "div", "id", "sample-video").ChildrenFiltered("a").First()
	cover, ok := coverAnchor.Attr("href")
	if !ok {
		return fanzaIndexErrorf("IndexError: missing videoa cover")
	}

	if dateTexts := fanzaFollowingTdTexts(root, "配信開始日："); len(dateTexts) > 0 {
		value := strings.ReplaceAll(strings.TrimSpace(dateTexts[0]), "/", "-")
		movie.PublishDate = provider.StrPtr(value)
	}

	durationNodes := fanzaFollowingTdTexts(root, "収録時間：")
	if len(durationNodes) == 0 {
		return fanzaIndexErrorf("IndexError: missing videoa duration")
	}
	if match := digitsRE.FindString(strings.TrimSpace(durationNodes[0])); match != "" {
		movie.Duration = provider.StrPtr(match)
	}

	actressAnchors := findAttrExact(root, "span", "id", "performer").ChildrenFiltered("a")
	actress := make([]string, 0)
	for _, text := range selectionDirectTextNodes(actressAnchors) {
		actress = append(actress, text)
	}

	if directorText, ok := fanzaFollowingTdAnchorText(root, "監督："); ok {
		movie.Director = provider.StrPtr(strings.TrimSpace(directorText))
	}
	if serialText, ok := fanzaFollowingTdAnchorText(root, "シリーズ："); ok {
		movie.Serial = provider.StrPtr(strings.TrimSpace(serialText))
	}
	if producerText, ok := fanzaFollowingTdAnchorText(root, "メーカー："); ok {
		movie.Producer = provider.StrPtr(strings.TrimSpace(producerText))
	}

	genre, genreID := appendFanzaGenres(fanzaGenreAnchors(root, true))

	cidNodes := fanzaFollowingTdTexts(root, "品番：")
	if len(cidNodes) == 0 {
		return fanzaIndexErrorf("IndexError: missing videoa cid")
	}
	cid := strings.TrimSpace(cidNodes[0])

	plotNodes := []string{}
	findClassContains(root, "div", "mg-b20 lh4").EachWithBreak(func(_ int, div *goquery.Selection) bool {
		if text, ok := firstDirectText(div); ok {
			plotNodes = append(plotNodes, text)
			return false
		}
		return true
	})
	if len(plotNodes) == 0 {
		return fanzaIndexErrorf("IndexError: missing videoa plot")
	}
	plot := strings.TrimSpace(plotNodes[0])

	previewPics := make([]string, 0)
	previewAnchors := findAttrExact(root, "a", "name", "sample-image")
	previewAnchors.ChildrenFiltered("img").Each(func(_ int, img *goquery.Selection) {
		if src, ok := img.Attr("src"); ok {
			previewPics = append(previewPics, src)
		}
	})

	scoreTexts := selectionDirectTextNodes(findClassExact(root, "p", "d-review__average").ChildrenFiltered("strong"))
	if len(scoreTexts) > 0 {
		if match := digitsRE.FindString(strings.TrimSpace(scoreTexts[0])); match != "" {
			value, _ := strconv.ParseFloat(match, 64)
			movie.Score = provider.StrPtr(fmt.Sprintf("%.2f", value*2))
		}
	} else {
		scoreSrcs := fanzaScoreSrcs(root)
		if len(scoreSrcs) == 0 {
			return fanzaIndexErrorf("IndexError: missing videoa score image")
		}
		parts := strings.Split(scoreSrcs[0], "/")
		numberPart := strings.Split(parts[len(parts)-1], ".")[0]
		number, err := strconv.Atoi(numberPart)
		if err != nil {
			return provider.InvalidResponseError(FanzaModule, err.Error())
		}
		// Python assigns int(number) here; P0 MovieInfo keeps score as string.
		movie.Score = provider.StrPtr(strconv.Itoa(number))
	}

	if f.hardworking() {
		if err := f.fetchVideoaPreviewVideo(ctx, movie); err != nil {
			return err
		}
	}

	movie.CID = provider.StrPtr(cid)
	movie.Title = provider.StrPtr(title)
	movie.Cover = provider.StrPtr(cover)
	movie.Actress = actress
	movie.Genre = genre
	movie.GenreID = genreID
	movie.Plot = provider.StrPtr(plot)
	movie.PreviewPics = previewPics
	movie.Uncensored = provider.BoolPtr(false)
	return nil
}

// fanzaScoreSrcs mirrors //td[text()='平均評価：']/following-sibling::td/img/@src.
func fanzaScoreSrcs(root *goquery.Selection) []string {
	labelCell := findFirstByDirectText(root, "td", "平均評価：")
	if labelCell.Length() == 0 {
		return nil
	}
	imgs := labelCell.NextAllFiltered("td").ChildrenFiltered("img")
	return selectionAttrValues(imgs, "src")
}

func (f *Fanza) fetchVideoaPreviewVideo(ctx context.Context, movie *provider.MovieInfo) error {
	videoURL := fanzaBaseURL + "/service/digitalapi/-/html5_player/=/cid=" + movie.GetCID()
	resp, err := requestGet(ctx, f.deps, videoURL, fanzaMainCookies, fanzaMainHeaders)
	if err != nil {
		return err
	}
	if err := resp.RaiseForStatus(); err != nil {
		return err
	}
	doc, err := parseResponseHTML(FanzaModule, resp)
	if err != nil {
		return err
	}
	var scriptText string
	found := false
	doc.Find("script").EachWithBreak(func(_ int, script *goquery.Selection) bool {
		node, ok := firstDirectText(script)
		if ok && strings.Contains(node, `getElementById("dmmplayer")`) {
			scriptText = strings.TrimSpace(node)
			found = true
			return false
		}
		return true
	})
	if !found {
		return fanzaIndexErrorf("IndexError: missing dmmplayer script")
	}
	match := fanzaBraceRE.FindString(scriptText)
	if match == "" {
		return nil
	}
	parsed, err := parseJSONAny([]byte(match))
	if err != nil {
		return nil
	}
	object, ok := asJSONObject(parsed)
	if !ok {
		return nil
	}
	srcValue, exists := object["src"]
	if !exists || srcValue == nil {
		movie.PreviewVideo = nil
		return nil
	}
	switch value := srcValue.(type) {
	case string:
		if strings.HasPrefix(value, "//") {
			value = "https:" + value
		}
		movie.PreviewVideo = provider.StrPtr(value)
	case jsonNumber:
		movie.PreviewVideo = provider.StrPtr(string(value))
	default:
		movie.PreviewVideo = provider.StrPtr(fmt.Sprint(value))
	}
	return nil
}

func (f *Fanza) parseAnimePage(ctx context.Context, movie *provider.MovieInfo, doc *goquery.Document) error {
	root := doc.Selection
	titleNode, ok := firstDirectText(findAttrExact(root, "h1", "id", "title").First())
	if !ok {
		return fanzaIndexErrorf("IndexError: missing anime title")
	}
	title := titleNode

	if container := fanzaContainer(root); container == nil {
		return fanzaIndexErrorf("IndexError: missing anime container")
	}

	cover, ok := findAttrExact(root, "img", "name", "package-image").First().Attr("src")
	if !ok {
		return fanzaIndexErrorf("IndexError: missing anime cover")
	}

	dateNodes := fanzaFollowingTdTexts(root, "発売日：")
	if len(dateNodes) == 0 {
		return fanzaIndexErrorf("IndexError: missing anime publish date")
	}
	publishDate := strings.ReplaceAll(strings.TrimSpace(dateNodes[0]), "/", "-")

	if durationNodes := fanzaFollowingTdTexts(root, "収録時間："); len(durationNodes) > 0 {
		value := strings.ReplaceAll(strings.TrimSpace(durationNodes[0]), "分", "")
		movie.Duration = provider.StrPtr(value)
	}
	if serialText, ok := fanzaFollowingTdAnchorText(root, "シリーズ："); ok {
		movie.Serial = provider.StrPtr(strings.TrimSpace(serialText))
	}
	if producerText, ok := fanzaFollowingTdAnchorText(root, "メーカー："); ok {
		movie.Producer = provider.StrPtr(strings.TrimSpace(producerText))
	}
	genre, genreID := appendFanzaGenres(fanzaGenreAnchors(root, false))

	cidNodes := fanzaFollowingTdTexts(root, "品番：")
	if len(cidNodes) == 0 {
		return fanzaIndexErrorf("IndexError: missing anime cid")
	}
	cid := strings.TrimSpace(cidNodes[0])

	plotDiv := findClassExact(root, "div", "mg-b20 lh4").First()
	plotParagraph := plotDiv.ChildrenFiltered("p").First()
	if plotParagraph.Length() == 0 {
		return fanzaIndexErrorf("IndexError: missing anime plot")
	}
	plot := strings.TrimSpace(plotParagraph.Text())

	previewPics := make([]string, 0)
	findAttrExact(root, "a", "name", "sample-image").ChildrenFiltered("img").Each(func(_ int, img *goquery.Selection) {
		if lazy, ok := img.Attr("data-lazy"); ok {
			previewPics = append(previewPics, lazy)
		}
	})

	scoreSrcs := fanzaScoreSrcs(root)
	if len(scoreSrcs) == 0 {
		return fanzaIndexErrorf("IndexError: missing anime score image")
	}
	scoreParts := strings.Split(scoreSrcs[0], "/")
	scoreNumberPart := strings.Split(scoreParts[len(scoreParts)-1], ".")[0]
	scoreNumber, err := strconv.Atoi(scoreNumberPart)
	if err != nil {
		return provider.InvalidResponseError(FanzaModule, err.Error())
	}

	movie.CID = provider.StrPtr(cid)
	movie.Title = provider.StrPtr(title)
	movie.Cover = provider.StrPtr(cover)
	movie.PublishDate = provider.StrPtr(publishDate)
	movie.Genre = genre
	movie.GenreID = genreID
	movie.Plot = provider.StrPtr(plot)
	movie.Score = provider.StrPtr(fmt.Sprintf("%.2f", float64(scoreNumber)/5))
	movie.PreviewPics = previewPics
	movie.Uncensored = provider.BoolPtr(false)
	return nil
}
