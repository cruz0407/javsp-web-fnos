package sites

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode"

	xhtml "golang.org/x/net/html"

	"javsp-go/internal/crawlkit"
	"javsp-go/internal/provider"
)

const airavBaseURL = "https://airav.io"

type airavfixProvider struct {
	providerBase
	baseURL string
}

func newAiravfix(deps provider.Deps) (provider.Provider, error) {
	return &airavfixProvider{providerBase: providerBase{name: "airavfix", deps: deps}, baseURL: airavBaseURL}, nil
}

func (p *airavfixProvider) requestOptions() crawlkit.RequestOptions {
	timeout := 20 * time.Second
	if p.deps.Config != nil && p.deps.Config.Network.Timeout > timeout {
		timeout = p.deps.Config.Network.Timeout
	}
	return crawlkit.RequestOptions{
		Headers: map[string]string{"Accept-Language": "zh-TW,zh;q=0.9"},
		Timeout: timeout,
	}
}

func (p *airavfixProvider) fetch(ctx context.Context, client *crawlkit.Client, url, dvdid string) (*xhtml.Node, error) {
	resp, err := p.get(ctx, client, url, p.requestOptions())
	if err != nil {
		return nil, err
	}
	switch {
	case resp.StatusCode == 404:
		return nil, provider.NotFoundError(p.mod(), dvdid)
	case resp.StatusCode == 401 || resp.StatusCode == 403 || resp.StatusCode == 429:
		reason := fmt.Sprintf("airav: 请求被拒绝，status=%d, url=%s", resp.StatusCode, resp.URL)
		return nil, withStatus(provider.BlockedError(p.mod(), reason), resp.StatusCode)
	case resp.StatusCode >= 400:
		ce := provider.WebsiteError(p.mod(), fmt.Sprintf("airav: 非预期状态码 %d，url=%s", resp.StatusCode, resp.URL))
		ce.StatusCode = resp.StatusCode
		return nil, ce
	}
	if isEmptyBody(resp.Body) {
		return nil, emptyBodyError(p.mod())
	}
	doc, err := parseDocument(resp.Body, "utf-8", resp.URL)
	if err != nil {
		return nil, emptyBodyError(p.mod())
	}
	return docRoot(doc), nil
}

func airavNormID(value string) string {
	return strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(value), "_", "-"))
}

func airavIDMatches(candidate, target string) bool {
	normalized := []rune(airavNormID(candidate))
	wanted := []rune(airavNormID(target))
	if len(normalized) == 0 || len(wanted) == 0 {
		return false
	}
	if string(normalized) == string(wanted) {
		return true
	}
	for start := 0; start+len(wanted) <= len(normalized); start++ {
		match := true
		for i := range wanted {
			if normalized[start+i] != wanted[i] {
				match = false
				break
			}
		}
		if !match {
			continue
		}
		if start == 0 || !runeIsAlnum(normalized[start-1]) || unicode.IsDigit(wanted[0]) {
			return true
		}
	}
	return false
}

func runeIsAlnum(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsNumber(r)
}

func airavPickDVDID(root *xhtml.Node, target string) string {
	structured := []string{}
	for _, div := range descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "div") && attrContains(n, "class", "info-list")
	}) {
		for _, li := range descendants(div, func(n *xhtml.Node) bool { return isElement(n, "li") }) {
			for _, span := range descendants(li, func(n *xhtml.Node) bool { return isElement(n, "span") }) {
				structured = append(structured, directTextNodes(span)...)
			}
		}
	}
	for _, text := range structured {
		match := dvdidPattern.FindString(unescapeHTML(strings.TrimSpace(text)))
		if match == "" {
			continue
		}
		if target != "" && !airavIDMatches(match, target) {
			continue
		}
		return match
	}
	for _, div := range descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "div") && attrContains(n, "class", "video-title")
	}) {
		h1 := firstDirectChild(div, "h1")
		if h1 == nil {
			continue
		}
		for _, text := range directTextNodes(h1) {
			match := dvdidPattern.FindString(unescapeHTML(strings.TrimSpace(text)))
			if match == "" {
				continue
			}
			if target != "" && !airavIDMatches(match, target) {
				continue
			}
			return match
		}
	}
	return ""
}

func airavCardDVDID(card *xhtml.Node) string {
	parts := []string{}
	for _, h5 := range descendants(card, func(n *xhtml.Node) bool { return isElement(n, "h5") }) {
		parts = append(parts, descendantTextNodes(h5)...)
	}
	title := unescapeHTML(collapseSpace(strings.Join(parts, "")))
	return dvdidPattern.FindString(title)
}

func (p *airavfixProvider) searchMovie(ctx context.Context, client *crawlkit.Client, dvdid string) (string, string, *xhtml.Node, error) {
	query := dvdid
	if strings.HasPrefix(strings.ToUpper(query), "FC2-") {
		query = "FC2-PPV-" + query[4:]
	}
	url := p.baseURL + "/search_result?kw=" + pythonQuote(query)
	root, err := p.fetch(ctx, client, url, dvdid)
	if err != nil {
		return "", "", nil, err
	}
	candidates := []string{}
	for _, card := range descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "div") && attrContains(n, "class", "oneVideo")
	}) {
		href := ""
		for _, link := range descendants(card, func(n *xhtml.Node) bool { return isElement(n, "a") }) {
			if !attrContains(link, "href", "/video?hid=") {
				continue
			}
			if value, ok := attrOK(link, "href"); ok {
				href = value
				break
			}
		}
		if href == "" {
			continue
		}
		if joined, joinErr := crawlkit.URLJoin(p.baseURL, href); joinErr == nil {
			href = joined
		}
		cardID := airavCardDVDID(card)
		if cardID != "" && airavIDMatches(cardID, query) {
			return href, cardID, nil, nil
		}
		found := false
		for _, existing := range candidates {
			if existing == href {
				found = true
				break
			}
		}
		if !found {
			candidates = append(candidates, href)
		}
	}
	limit := len(candidates)
	if limit > 8 {
		limit = 8
	}
	for _, href := range candidates[:limit] {
		detail, err := p.fetch(ctx, client, href, dvdid)
		if err != nil {
			return "", "", nil, err
		}
		if found := airavPickDVDID(detail, query); found != "" {
			return href, found, detail, nil
		}
	}
	return "", "", nil, provider.NotFoundError(p.mod(), dvdid)
}

func airavArtworkURL(value, pageURL string) string {
	if strings.TrimSpace(value) == "" {
		return ""
	}
	candidate, ok := crawlkit.CandidateURL(value, pageURL)
	if !ok || candidate == "" {
		return ""
	}
	parsed, err := url.Parse(candidate)
	if err != nil {
		return ""
	}
	if (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Hostname() != "" && parsed.User == nil {
		return candidate
	}
	return ""
}

func (p *airavfixProvider) Parse(ctx context.Context, m *provider.MovieInfo) error {
	requested := strings.TrimSpace(m.GetDVDID())
	if requested == "" {
		return provider.NotFoundError(p.mod(), "(空番号)")
	}
	client, err := p.newClient()
	if err != nil {
		return err
	}
	detailURL, dvdid, root, err := p.searchMovie(ctx, client, requested)
	if err != nil {
		return err
	}
	if root == nil {
		root, err = p.fetch(ctx, client, detailURL, dvdid)
		if err != nil {
			return err
		}
	}
	titleParts := []string{}
	for _, div := range descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "div") && attrContains(n, "class", "video-title")
	}) {
		for _, h1 := range descendants(div, func(n *xhtml.Node) bool { return isElement(n, "h1") }) {
			titleParts = append(titleParts, descendantTextNodes(h1)...)
		}
	}
	title := unescapeHTML(collapseSpace(strings.Join(titleParts, "")))
	if title == "" {
		return provider.WebsiteError(p.mod(), "airav: 详情页未取到标题（页面结构可能已改变）")
	}
	if len(title) >= len(dvdid) && strings.EqualFold(title[:len(dvdid)], dvdid) {
		rest := title[len(dvdid):]
		if rest == "" || startsWithSpace(rest) {
			title = strings.TrimSpace(rest)
		}
	}
	if title == "" {
		return provider.WebsiteError(p.mod(), "airav: 详情页标题缺少番号后的文字")
	}

	coverValue := ""
	for _, div := range descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "div") && attrContains(n, "class", "video-lazy-poster")
	}) {
		found := false
		for _, img := range descendants(div, func(n *xhtml.Node) bool { return isElement(n, "img") }) {
			if src, ok := attrOK(img, "src"); ok {
				coverValue = src
				found = true
				break
			}
		}
		if found {
			break
		}
	}
	cover := airavArtworkURL(coverValue, detailURL)
	if cover == "" {
		for _, meta := range descendants(root, func(n *xhtml.Node) bool {
			return isElement(n, "meta") && attr(n, "property") == "og:image"
		}) {
			if content, ok := attrOK(meta, "content"); ok {
				cover = airavArtworkURL(content, detailURL)
				break
			}
		}
	}
	plotParts := []string{}
	for _, div := range descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "div") && attrContains(n, "class", "video-info")
	}) {
		for _, pTag := range descendants(div, func(n *xhtml.Node) bool { return isElement(n, "p") }) {
			plotParts = append(plotParts, descendantTextNodes(pTag)...)
		}
	}
	plot := unescapeHTML(collapseSpace(strings.Join(plotParts, "")))
	dateTexts := []string{}
	for _, div := range descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "div") && attrContains(n, "class", "video-item")
	}) {
		for _, inner := range descendants(div, func(n *xhtml.Node) bool {
			return isElement(n, "div") && attrContains(n, "class", "me-4")
		}) {
			dateTexts = append(dateTexts, descendantTextNodes(inner)...)
		}
	}
	dateText := strings.Join(dateTexts, " ")
	publishDate := datePattern.FindString(dateText)

	actress := []string{}
	for _, link := range descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "a") && attrContains(n, "href", "/actor?id=")
	}) {
		name := unescapeHTML(collapseSpace(nodeTextContent(link)))
		if name != "" && !strings.Contains(name, "一覽") && !containsString(actress, name) {
			actress = append(actress, name)
		}
	}
	genre := []string{}
	for _, link := range descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "a") && attrContains(n, "href", "/tag?tid=")
	}) {
		name := unescapeHTML(collapseSpace(nodeTextContent(link)))
		if name != "" && !containsString(genre, name) {
			genre = append(genre, name)
		}
	}
	factory := []string{}
	for _, link := range descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "a") && attrContains(n, "href", "/tag?fid=")
	}) {
		name := unescapeHTML(collapseSpace(nodeTextContent(link)))
		if name != "" {
			factory = append(factory, name)
		}
	}

	m.DVDID = strPtr(dvdid)
	m.URL = strPtr(detailURL)
	m.Title = strPtr(title)
	m.Cover = optionalNonEmpty(cover)
	if plot != "" {
		m.Plot = strPtr(plot)
	} else {
		m.Plot = nil
	}
	m.Genre = genre
	m.Actress = actress
	if len(factory) > 0 {
		m.Producer = strPtr(factory[0])
	}
	if publishDate != "" {
		m.PublishDate = strPtr(publishDate)
	}
	for _, keyword := range []string{"馬賽克破壞版", "馬賽克破解版", "無碼流出版"} {
		if m.Title != nil && strings.Contains(*m.Title, keyword) {
			m.Title = nil
			m.Genre = []string{}
		}
		if m.Plot != nil && strings.Contains(*m.Plot, keyword) {
			m.Plot = nil
			m.Genre = []string{}
		}
	}
	return nil
}

func startsWithSpace(value string) bool {
	for _, r := range value {
		return unicode.IsSpace(r)
	}
	return false
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}
