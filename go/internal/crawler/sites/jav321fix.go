package sites

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	xhtml "golang.org/x/net/html"

	"javsp-go/internal/crawlkit"
	"javsp-go/internal/provider"
)

const jav321BaseURL = "https://www.jav321.com"

type jav321fixProvider struct {
	providerBase
	baseURL string
}

func newJav321fix(deps provider.Deps) (provider.Provider, error) {
	return &jav321fixProvider{providerBase: providerBase{name: "jav321fix", deps: deps}, baseURL: jav321BaseURL}, nil
}

type jav321Detail struct {
	root  *xhtml.Node
	url   string
	cid   string
	title string
	info  *xhtml.Node
	dvdid string
}

func (p *jav321fixProvider) Parse(ctx context.Context, m *provider.MovieInfo) error {
	requested := strings.TrimSpace(m.GetDVDID())
	client, err := p.newClient()
	if err != nil {
		return err
	}
	detail, err := p.findDetail(ctx, client, requested)
	if err != nil {
		return err
	}
	joined, joinErr := crawlkit.URLJoin(p.baseURL, detail.url)
	if joinErr != nil {
		joined = detail.url
	}
	m.URL = strPtr(joined)
	m.CID = strPtr(detail.cid)
	m.DVDID = strPtr(strings.ToUpper(detail.dvdid))
	m.Title = strPtr(detail.title)

	info := detail.info
	if info != nil {
		if value := jav321FirstAttrText(info, "a", "href", "/company/", true); strings.TrimSpace(value) != "" {
			m.Producer = strPtr(strings.TrimSpace(value))
		}
		if value := jav321FirstAttrText(info, "a", "href", "/series/", true); strings.TrimSpace(value) != "" {
			m.Serial = strPtr(strings.TrimSpace(value))
		}
		if value := jav321Field(info, "配信開始日"); strings.TrimSpace(value) != "" {
			m.PublishDate = strPtr(strings.TrimSpace(value))
		}
	}
	if value := jav321PreviewVideo(detail.root); strings.TrimSpace(value) != "" {
		m.PreviewVideo = strPtr(strings.TrimSpace(value))
	}
	if value := jav321Plot(detail.root); strings.TrimSpace(value) != "" {
		m.Plot = strPtr(strings.TrimSpace(value))
	}
	if info != nil {
		if match := numberPattern.FindString(jav321Field(info, "収録時間")); match != "" {
			m.Duration = strPtr(match)
		}
		if value := jav321Rating(info); value != "" {
			if match := gifScorePattern.FindStringSubmatch(value); match != nil {
				if number, convErr := strconv.Atoi(match[1]); convErr == nil {
					score := float64(number) / 5.0
					m.Score = strPtr(pythonFloatString(score))
				}
			}
		}
	}
	m.Actress = []string{}
	m.ActressPics = map[string]string{}
	for _, div := range descendants(detail.root, func(n *xhtml.Node) bool {
		return isElement(n, "div") && attr(n, "class") == "thumbnail"
	}) {
		for _, link := range directChildElements(div, "a") {
			if !attrContains(link, "href", "/star/") {
				continue
			}
			img := firstDirectChild(link, "img")
			if img == nil {
				continue
			}
			name := strings.TrimSpace(nodeTailText(img))
			if name != "" {
				m.Actress = append(m.Actress, name)
				m.ActressPics[name] = attr(img, "src")
			}
		}
	}
	m.Genre = []string{}
	m.GenreID = []string{}
	if info != nil {
		for _, tag := range directChildElements(info, "a") {
			if !attrContains(tag, "href", "/genre/") {
				continue
			}
			parsed := parseURL(attr(tag, "href"))
			path := ""
			if parsed != nil {
				path = parsed.Path
			}
			if match := genrePathPattern.FindStringSubmatch(path); match != nil {
				m.Genre = append(m.Genre, leadingText(tag))
				m.GenreID = append(m.GenreID, match[1])
			}
		}
	}
	cover, stills := jav321Artwork(detail.root, detail.cid, p.baseURL)
	m.PreviewPics = stills
	if cover != "" {
		m.Cover = strPtr(cover)
	}
	return nil
}

func errorTypeLabel(err error) string {
	if err == nil {
		return "Error"
	}
	var statusErr *crawlkit.HTTPStatusError
	if errorsAs(err, &statusErr) {
		return "HTTPError"
	}
	var crawlErr *provider.CrawlError
	if errorsAs(err, &crawlErr) {
		switch crawlErr.Kind {
		case provider.KindNotFound:
			return "MovieNotFoundError"
		case provider.KindInvalidResponse:
			return "ValueError"
		case provider.KindBlocked:
			return "SiteBlocked"
		case provider.KindChallenge:
			return "BrowserChallengeError"
		case provider.KindWebsite:
			return "WebsiteError"
		case provider.KindNetwork:
			return networkTypeLabel(crawlErr.Unwrap())
		}
	}
	return fmt.Sprintf("%T", err)
}

// networkTypeLabel approximates the requests exception class name carried in
// the aggregated jav321 failure message.
func networkTypeLabel(cause error) string {
	if cause == nil {
		return "ConnectionError"
	}
	if crawlkit.IsTLSFailure(cause) {
		return "SSLError"
	}
	var netErr net.Error
	if errorsAs(cause, &netErr) && netErr.Timeout() {
		return "Timeout"
	}
	return "ConnectionError"
}

// small indirection so we only import errors once in helpers.
func errorsAs(err error, target any) bool {
	return errors.As(err, target)
}

func (p *jav321fixProvider) findDetail(ctx context.Context, client *crawlkit.Client, requested string) (*jav321Detail, error) {
	postURL := p.baseURL + "/search"
	failures := []string{}
	var searchErr error
	searchTransport := false

	resp, err := p.post(ctx, client, postURL, []byte("sn="+url.QueryEscape(requested)),
		crawlkit.RequestOptions{ContentType: "application/x-www-form-urlencoded"})
	if err != nil {
		searchErr = err
		searchTransport = true
	} else if resp.StatusCode >= 400 {
		searchErr = &crawlkit.HTTPStatusError{
			StatusCode: resp.StatusCode, URL: resp.URL, Headers: resp.Headers, Body: resp.Body,
		}
		searchTransport = true
	} else {
		// Python post_html -> lxml.html.fromstring raises ParserError('Document is
		// empty') on an empty body; it escapes find_detail's except tuple and
		// classifies as 'other' (no GET fallback).
		if len(strings.TrimSpace(string(resp.Body))) == 0 {
			return nil, provider.OtherError(p.mod(), "Document is empty")
		}
		doc, parseErr := parseDocument(resp.Body, "utf-8", postURL)
		if parseErr != nil {
			searchErr = provider.InvalidResponseError(p.mod(), "jav321: 搜索响应无法解析")
		} else {
			root := docRoot(doc)
			urls := jav321URLs(root)
			// Python post_html sets html.base_url to the request URL; find_detail
			// appends it as a final candidate (its /search path drives NotFound).
			urls = append(urls, postURL)
			paths := make([]string, len(urls))
			for i, item := range urls {
				parsed := parseURL(item)
				if parsed != nil {
					paths[i] = strings.TrimRight(parsed.Path, "/")
				}
			}
			title, info, dvdid := jav321DetailFields(root)
			for i, item := range urls {
				match := jav321PathPattern.FindStringSubmatch(paths[i])
				if match != nil && title != "" && strings.EqualFold(dvdid, requested) {
					return &jav321Detail{root: root, url: item, cid: match[1], title: title, info: info, dvdid: dvdid}, nil
				}
			}
			if hasString(paths, "/search") && dvdid == "" {
				searchErr = provider.NotFoundError(p.mod(), requested)
			} else {
				searchErr = provider.InvalidResponseError(p.mod(), fmt.Sprintf("jav321 %s：搜索响应中没有匹配的影片详情", requested))
			}
		}
	}
	failures = append(failures, fmt.Sprintf("POST /search：%s: %s", errorTypeLabel(searchErr), searchErr.Error()))

	idPattern := regexp.MustCompile(`(?i)^([a-z0-9]+)[-_]([0-9]{1,8})$`)
	if match := idPattern.FindStringSubmatch(requested); match != nil {
		prefix := strings.ToLower(match[1])
		number := match[2]
		padded := number
		for len(padded) < 5 {
			padded = "0" + padded
		}
		candidates := []string{}
		for _, cid := range []string{prefix + padded, prefix + number} {
			duplicate := false
			for _, existing := range candidates {
				if existing == cid {
					duplicate = true
					break
				}
			}
			if !duplicate {
				candidates = append(candidates, cid)
			}
		}
		for _, cid := range candidates {
			detailURL := p.baseURL + "/video/" + cid
			detailResp, getErr := p.get(ctx, client, detailURL, crawlkit.RequestOptions{})
			if getErr != nil {
				failures = append(failures, fmt.Sprintf("GET /video/%s：%s: %s", cid, errorTypeLabel(getErr), getErr.Error()))
				continue
			}
			if detailResp.StatusCode >= 400 {
				// request_get: 403 + '>Just a moment...<' -> SiteBlocked (caught by
				// the inner except as a CrawlerError, recorded and skipped).
				if detailResp.StatusCode == 403 && strings.Contains(string(detailResp.Body), ">Just a moment...<") {
					blocked := provider.BlockedError(p.mod(), fmt.Sprintf("403 Forbidden: 无法通过CloudFlare检测: %s", detailURL))
					blocked.StatusCode = 403
					failures = append(failures, fmt.Sprintf("GET /video/%s：SiteBlocked: %s", cid, blocked.Error()))
					continue
				}
				statusErr := &crawlkit.HTTPStatusError{
					StatusCode: detailResp.StatusCode, URL: detailResp.URL, Headers: detailResp.Headers, Body: detailResp.Body,
				}
				failures = append(failures, fmt.Sprintf("GET /video/%s：HTTPError: %s", cid, statusErr.Error()))
				continue
			}
			if len(strings.TrimSpace(string(detailResp.Body))) == 0 {
				// lxml ParserError is not in the inner except tuple: it propagates.
				return nil, provider.OtherError(p.mod(), "Document is empty")
			}
			doc, parseErr := parseDocument(detailResp.Body, "utf-8", detailURL)
			if parseErr != nil {
				failures = append(failures, fmt.Sprintf("GET /video/%s：页面无法解析", cid))
				continue
			}
			root := docRoot(doc)
			title, info, dvdid := jav321DetailFields(root)
			if title != "" && strings.EqualFold(dvdid, requested) {
				return &jav321Detail{root: root, url: detailURL, cid: cid, title: title, info: info, dvdid: dvdid}, nil
			}
			failures = append(failures, fmt.Sprintf("GET /video/%s：缺少标题或品番不匹配", cid))
		}
	}
	if searchTransport || len(failures) > 1 {
		return nil, provider.InvalidResponseError(p.mod(), fmt.Sprintf("jav321 %s 抓取失败（%s）", requested, strings.Join(failures, "；")))
	}
	if searchErr != nil {
		return nil, searchErr
	}
	return nil, provider.InvalidResponseError(p.mod(), fmt.Sprintf("jav321 %s 抓取失败", requested))
}

func hasString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func jav321URLs(root *xhtml.Node) []string {
	var urls []string
	for _, node := range descendantsAll(root) {
		switch {
		case node.Data == "link" && attr(node, "rel") == "canonical":
			if href, ok := attrOK(node, "href"); ok {
				urls = append(urls, href)
			}
		case node.Data == "meta" && attr(node, "property") == "og:url":
			if content, ok := attrOK(node, "content"); ok {
				urls = append(urls, content)
			}
		case node.Data == "ul" && hasClass(node, "dropdown-menu"):
			for _, li := range directChildElements(node, "li") {
				for _, link := range directChildElements(li, "a") {
					if href, ok := attrOK(link, "href"); ok {
						urls = append(urls, href)
					}
				}
			}
		}
	}
	return urls
}

func jav321DetailFields(root *xhtml.Node) (string, *xhtml.Node, string) {
	title := ""
	for _, div := range descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "div") && hasClass(n, "panel-heading")
	}) {
		if h3 := firstDirectChild(div, "h3"); h3 != nil {
			title = normalizeSpace(nodeTextContent(h3))
			break
		}
	}
	var info *xhtml.Node
	for _, div := range descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "div") && hasClass(n, "col-md-9")
	}) {
		found := false
		for _, b := range descendants(div, func(n *xhtml.Node) bool { return isElement(n, "b") }) {
			if normalizeSpace(nodeTextContent(b)) == "品番" {
				found = true
				break
			}
		}
		if found {
			info = div
			break
		}
	}
	dvdid := ""
	if info != nil {
		dvdid = jav321Field(info, "品番")
	}
	return title, info, dvdid
}

func jav321Field(info *xhtml.Node, label string) string {
	for _, b := range descendants(info, func(n *xhtml.Node) bool { return isElement(n, "b") }) {
		if normalizeSpace(nodeTextContent(b)) != label {
			continue
		}
		if next := b.NextSibling; next != nil && next.Type == xhtml.TextNode {
			value := strings.TrimSpace(next.Data)
			value = strings.TrimLeft(value, ":：")
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func jav321FirstAttrText(root *xhtml.Node, tag, attrName, contains string, descendant bool) string {
	if descendant {
		for _, node := range descendants(root, func(n *xhtml.Node) bool {
			return isElement(n, tag) && attrContains(n, attrName, contains)
		}) {
			return nodeTextContent(node)
		}
	}
	return ""
}

func jav321PreviewVideo(root *xhtml.Node) string {
	for _, video := range descendants(root, func(n *xhtml.Node) bool { return isElement(n, "video") }) {
		for _, source := range directChildElements(video, "source") {
			if src, ok := attrOK(source, "src"); ok {
				return src
			}
		}
	}
	return ""
}

func jav321Plot(root *xhtml.Node) string {
	panel := firstDesc(root, func(n *xhtml.Node) bool {
		return isElement(n, "div") && hasClass(n, "panel-body")
	})
	if panel == nil {
		return ""
	}
	candidate := ""
	found := false
	for _, div := range descendants(panel, func(n *xhtml.Node) bool {
		return isElement(n, "div") && hasClass(n, "col-md-12")
	}) {
		texts := directTextNodes(div)
		if len(texts) == 0 || normalizeSpace(texts[0]) == "" {
			continue
		}
		candidate = nodeTextContent(div)
		found = true
	}
	if !found {
		return ""
	}
	return strings.TrimSpace(candidate)
}

func jav321Rating(info *xhtml.Node) string {
	for _, b := range descendants(info, func(n *xhtml.Node) bool { return isElement(n, "b") }) {
		if normalizeSpace(nodeTextContent(b)) != "平均評価" {
			continue
		}
		for _, sibling := range followingElementSiblings(b) {
			if sibling.Data == "img" {
				if value, ok := attrOK(sibling, "data-original"); ok {
					return value
				}
				return ""
			}
		}
	}
	return ""
}

func jav321Artwork(root *xhtml.Node, cid, baseURL string) (string, []string) {
	var nodes []*xhtml.Node
	for _, div := range descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "div") && attr(n, "class") == "col-xs-12 col-md-12"
	}) {
		for _, pTag := range directChildElements(div, "p") {
			for _, link := range directChildElements(pTag, "a") {
				for _, img := range directChildElements(link, "img") {
					if attr(img, "class") == "img-responsive" {
						nodes = append(nodes, img)
					}
				}
			}
		}
	}
	if len(nodes) == 0 {
		for _, div := range descendants(root, func(n *xhtml.Node) bool {
			return isElement(n, "div") && attr(n, "class") == "col-md-3"
		}) {
			if div.Parent == nil || div.Parent.Type != xhtml.ElementNode || div.Parent.Data != "div" {
				continue
			}
			grand := div.Parent.Parent
			if grand == nil || grand.Type != xhtml.ElementNode || grand.Data != "div" {
				continue
			}
			for _, img := range directChildElements(div, "img") {
				_, hasOnerror := attrOK(img, "onerror")
				if hasOnerror && attr(img, "class") == "img-responsive" {
					nodes = append(nodes, img)
				}
			}
		}
	}
	cover := ""
	stills := []string{}
	seen := map[string]bool{}
	for index, node := range nodes {
		candidate := ""
		for _, key := range []string{"data-original", "data-src", "src"} {
			raw, ok := attrOK(node, key)
			if !ok {
				continue
			}
			if resolved, valid := crawlkit.CandidateURL(raw, baseURL); valid && resolved != "" {
				candidate = resolved
				break
			}
		}
		if candidate == "" || seen[candidate] {
			continue
		}
		if match := videoPathPattern.FindStringSubmatch(candidate); match != nil && !strings.EqualFold(match[1], cid) {
			continue
		}
		seen[candidate] = true
		if index == 0 {
			cover = candidate
		} else {
			stills = append(stills, candidate)
		}
	}
	return cover, stills
}
