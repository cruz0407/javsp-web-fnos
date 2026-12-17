package sites

import (
	"context"
	"strings"

	xhtml "golang.org/x/net/html"

	"javsp-go/internal/crawlkit"
	"javsp-go/internal/provider"
)

const avsoxDefaultBaseURL = "https://avsox.click"

type avsoxProvider struct {
	providerBase
	baseURL string
}

func newAvsox(deps provider.Deps) (provider.Provider, error) {
	base := ""
	if deps.Config != nil {
		base = deps.Config.Network.ProxyFree["avsox"]
	}
	if strings.TrimSpace(base) == "" {
		base = avsoxDefaultBaseURL
	}
	base = strings.TrimRight(strings.TrimSpace(base), "/") + "/"
	return &avsoxProvider{providerBase: providerBase{name: "avsox", deps: deps}, baseURL: base}, nil
}

func (p *avsoxProvider) getHTML(ctx context.Context, client *crawlkit.Client, url, avid string) (*xhtml.Node, error) {
	resp, err := p.get(ctx, client, url, crawlkit.RequestOptions{})
	if err != nil {
		return nil, err
	}
	if err := httpRaiseError(p.mod(), avid, resp); err != nil {
		return nil, err
	}
	if isEmptyBody(resp.Body) {
		return nil, emptyBodyError(p.mod())
	}
	doc, err := parseDocument(resp.Body, "utf-8", url)
	if err != nil {
		return nil, emptyBodyError(p.mod())
	}
	return docRoot(doc), nil
}

func (p *avsoxProvider) Parse(ctx context.Context, m *provider.MovieInfo) error {
	fullID := m.GetDVDID()
	if strings.HasPrefix(fullID, "FC2-") {
		fullID = strings.ReplaceAll(fullID, "FC2-", "FC2-PPV-")
	}
	client, err := p.newClient()
	if err != nil {
		return err
	}
	searchURL := p.baseURL + "tw/search/" + fullID
	root, err := p.getHTML(ctx, client, searchURL, m.GetDVDID())
	if err != nil {
		return err
	}
	var ids []string
	for _, div := range descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "div") && attr(n, "class") == "photo-info"
	}) {
		for _, span := range directChildElements(div, "span") {
			date := firstDirectChild(span, "date")
			if date == nil {
				continue
			}
			ids = append(ids, directTextNodes(date)...)
		}
	}
	var urls []string
	for _, link := range descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "a") && attrContains(n, "class", "movie-box")
	}) {
		if href, ok := attrOK(link, "href"); ok {
			urls = append(urls, href)
		}
	}
	idsLower := make([]string, len(ids))
	for i, id := range ids {
		idsLower[i] = strings.ToLower(id)
	}
	index := -1
	for i, id := range idsLower {
		if id == strings.ToLower(fullID) {
			index = i
			break
		}
	}
	if index < 0 {
		return provider.NotFoundError(p.mod(), m.GetDVDID())
	}
	if index >= len(urls) {
		return provider.InvalidResponseError(p.mod(), "avsox: 搜索结果缺少详情链接")
	}
	detailURL := urls[index]
	detailURL = strings.Replace(detailURL, "/tw/", "/cn/", 1)

	detailRoot, err := p.getHTML(ctx, client, detailURL, m.GetDVDID())
	if err != nil {
		return err
	}
	var container *xhtml.Node
	for _, div := range descendants(detailRoot, func(n *xhtml.Node) bool {
		return isElement(n, "div") && attr(n, "class") == "container"
	}) {
		container = div
		break
	}
	if container == nil {
		return provider.InvalidResponseError(p.mod(), "avsox: 页面缺少 container")
	}
	h3 := firstDirectChild(container, "h3")
	if h3 == nil {
		return provider.InvalidResponseError(p.mod(), "avsox: 页面缺少标题")
	}
	titleTexts := directTextNodes(h3)
	if len(titleTexts) == 0 {
		return provider.InvalidResponseError(p.mod(), "avsox: 页面标题为空")
	}
	title := titleTexts[0]

	var cover string
	coverFound := false
	for _, link := range descendants(detailRoot, func(n *xhtml.Node) bool {
		return isElement(n, "a") && attr(n, "class") == "bigImage"
	}) {
		if href, ok := attrOK(link, "href"); ok {
			cover = href
			coverFound = true
			break
		}
	}
	if !coverFound {
		return provider.InvalidResponseError(p.mod(), "avsox: 页面缺少封面")
	}
	var info *xhtml.Node
	for _, div := range directChildElements(container, "div") {
		for _, inner := range directChildElements(div, "div") {
			if attr(inner, "class") == "col-md-3 info" {
				info = inner
				break
			}
		}
		if info != nil {
			break
		}
	}
	if info == nil {
		return provider.InvalidResponseError(p.mod(), "avsox: 页面缺少详情信息")
	}
	var dvdid string
	dvdidFound := false
	for _, pTag := range directChildElements(info, "p") {
		for _, span := range directChildElements(pTag, "span") {
			if _, ok := attrOK(span, "style"); ok {
				if texts := directTextNodes(span); len(texts) > 0 && !dvdidFound {
					dvdid = texts[0]
					dvdidFound = true
					break
				}
			}
		}
		if dvdidFound {
			break
		}
	}
	if !dvdidFound {
		return provider.InvalidResponseError(p.mod(), "avsox: 页面缺少番号")
	}
	findTail := func(label string) (string, error) {
		for _, pTag := range directChildElements(info, "p") {
			for _, span := range directChildElements(pTag, "span") {
				if nodeFirstDirectText(span) == label {
					return nodeTailText(span), nil
				}
			}
		}
		return "", provider.InvalidResponseError(p.mod(), "avsox: 页面缺少字段 "+label)
	}
	publishRaw, err := findTail("发行时间:")
	if err != nil {
		return err
	}
	publishDate := strings.TrimSpace(publishRaw)
	durationRaw, err := findTail("长度:")
	if err != nil {
		return err
	}
	duration := strings.TrimSpace(strings.ReplaceAll(durationRaw, "分钟", ""))

	findNextP := func(label string) (*xhtml.Node, bool, error) {
		for _, pTag := range directChildElements(info, "p") {
			if nodeFirstDirectText(pTag) == label {
				next := nextElementSibling(pTag)
				if next == nil {
					return nil, true, provider.InvalidResponseError(p.mod(), "avsox: 字段缺少后续节点 "+label)
				}
				return next, true, nil
			}
		}
		return nil, false, nil
	}
	var producer, serial *string
	next, found, err := findNextP("制作商: ")
	if err != nil {
		return err
	}
	if !found {
		return provider.InvalidResponseError(p.mod(), "avsox: 页面缺少制作商")
	}
	if links := directChildElements(next, "a"); len(links) > 0 {
		producer = strPtr(nodeTextContent(links[0]))
	}
	next, found, err = findNextP("系列:")
	if err != nil {
		return err
	}
	if found {
		links := directChildElements(next, "a")
		if len(links) == 0 {
			return provider.InvalidResponseError(p.mod(), "avsox: 系列缺少链接")
		}
		texts := directTextNodes(links[0])
		if len(texts) == 0 {
			return provider.InvalidResponseError(p.mod(), "avsox: 系列链接缺少文本")
		}
		serial = strPtr(texts[0])
	}
	genre := []string{}
	for _, pTag := range directChildElements(info, "p") {
		for _, span := range directChildElements(pTag, "span") {
			if attr(span, "class") != "genre" {
				continue
			}
			for _, link := range directChildElements(span, "a") {
				genre = append(genre, directTextNodes(link)...)
			}
		}
	}
	actress := []string{}
	for _, link := range descendants(detailRoot, func(n *xhtml.Node) bool {
		return isElement(n, "a") && attr(n, "class") == "avatar-box"
	}) {
		for _, span := range directChildElements(link, "span") {
			actress = append(actress, directTextNodes(span)...)
		}
	}

	m.DVDID = strPtr(strings.ReplaceAll(dvdid, "FC2-PPV-", "FC2-"))
	m.URL = strPtr(detailURL)
	m.Title = strPtr(strings.TrimSpace(strings.ReplaceAll(title, dvdid, "")))
	m.Cover = strPtr(cover)
	m.PublishDate = strPtr(publishDate)
	m.Duration = strPtr(duration)
	m.Genre = nonNilStrings(genre)
	m.Actress = nonNilStrings(actress)
	if strings.HasPrefix(fullID, "FC2-") {
		m.Producer = serial
	} else {
		m.Producer = producer
		m.Serial = serial
	}
	return nil
}
