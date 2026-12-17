package sites

import (
	"context"
	"regexp"
	"strconv"
	"strings"

	xhtml "golang.org/x/net/html"

	"javsp-go/internal/crawlkit"
	"javsp-go/internal/provider"
)

const njavBaseURL = "https://njav.tv/ja"

type njavProvider struct {
	providerBase
	baseURL string
}

func newNjav(deps provider.Deps) (provider.Provider, error) {
	return &njavProvider{providerBase: providerBase{name: "njav", deps: deps}, baseURL: njavBaseURL}, nil
}

func (p *njavProvider) getHTML(ctx context.Context, client *crawlkit.Client, url, avid string) (*xhtml.Node, error) {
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

func (p *njavProvider) searchVideo(ctx context.Context, client *crawlkit.Client, m *provider.MovieInfo) (string, error) {
	idUC := m.GetDVDID()
	url := p.baseURL + "/search?keyword=" + idUC
	root, err := p.getHTML(ctx, client, url, m.GetDVDID())
	if err != nil {
		return "", err
	}
	for _, box := range descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "div") && attr(n, "class") == "box-item"
	}) {
		for _, detail := range directChildElements(box, "div") {
			if attr(detail, "class") != "detail" {
				continue
			}
			for _, item := range directChildElements(detail, "a") {
				texts := directTextNodes(item)
				if len(texts) == 0 {
					return "", provider.InvalidResponseError(p.name, "njav: 搜索结果链接缺少标题")
				}
				searchTitle := texts[0]
				if strings.Contains(searchTitle, idUC) {
					if href, ok := attrOK(item, "href"); ok {
						return href, nil
					}
					return "", nil
				}
				if strings.HasPrefix(idUC, "FC2-") {
					fc2ID := strings.ReplaceAll(idUC, "FC2-", "")
					if strings.Contains(searchTitle, "FC2") && strings.Contains(searchTitle, fc2ID) {
						if href, ok := attrOK(item, "href"); ok {
							return href, nil
						}
						return "", nil
					}
				}
			}
		}
	}
	return "", nil
}

func (p *njavProvider) Parse(ctx context.Context, m *provider.MovieInfo) error {
	client, err := p.newClient()
	if err != nil {
		return err
	}
	url, err := p.searchVideo(ctx, client, m)
	if err != nil {
		return err
	}
	if url == "" {
		return provider.NotFoundError(p.mod(), m.GetDVDID())
	}
	root, err := p.getHTML(ctx, client, url, m.GetDVDID())
	if err != nil {
		return err
	}
	var container *xhtml.Node
	for _, div := range descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "div") && attr(n, "class") == "container"
	}) {
		for _, inner := range directChildElements(div, "div") {
			for _, col := range directChildElements(inner, "div") {
				if attr(col, "class") == "col" {
					container = col
					break
				}
			}
			if container != nil {
				break
			}
		}
		if container != nil {
			break
		}
	}
	if container == nil {
		return provider.NotFoundError(p.mod(), m.GetDVDID())
	}

	var title string
	titleFound := false
	for _, div := range descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "div") && attr(n, "class") == "d-flex justify-content-between align-items-start"
	}) {
		for _, inner := range directChildElements(div, "div") {
			if h1 := firstDirectChild(inner, "h1"); h1 != nil {
				if texts := directTextNodes(h1); len(texts) > 0 {
					title = texts[0]
					titleFound = true
					break
				}
			}
		}
		if titleFound {
			break
		}
	}
	if !titleFound {
		return provider.InvalidResponseError(p.name, "njav: 详情页缺少标题")
	}
	var thumbPic *string
	for _, div := range descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "div") && attr(n, "id") == "player"
	}) {
		if poster, ok := attrOK(div, "data-poster"); ok {
			thumbPic = strPtr(poster)
			break
		}
	}
	var plotTexts []string
	for _, div := range descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "div") && attr(n, "class") == "description"
	}) {
		for _, pTag := range directChildElements(div, "p") {
			plotTexts = append(plotTexts, directTextNodes(pTag)...)
		}
	}
	plot := strings.Join(plotTexts, " ")

	magnet := []string{}
	for _, div := range descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "div") && attr(n, "class") == "magnet"
	}) {
		for _, link := range directChildElements(div, "a") {
			if href, ok := attrOK(link, "href"); ok {
				magnet = append(magnet, href)
			}
		}
	}

	var realID, publishDate, durationStr, serial, publisher, producer *string
	// Python njav.parse_data never populates preview_pics/preview_video (both
	// stay None); cover falls back to the first player data-poster.
	genre := []string{}
	actress := []string{}
	for _, detailItem := range descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "div") && attr(n, "class") == "detail-item"
	}) {
		for _, item := range directChildElements(detailItem, "div") {
			titleTexts := []string{}
			for _, span := range directChildElements(item, "span") {
				titleTexts = append(titleTexts, directTextNodes(span)...)
			}
			if len(titleTexts) == 0 {
				return provider.InvalidResponseError(p.name, "njav: 详情项缺少标签")
			}
			itemTitle := titleTexts[0]
			spans := directChildElements(item, "span")
			if len(spans) < 2 {
				return provider.InvalidResponseError(p.name, "njav: 详情项缺少值")
			}
			second := spans[1]
			linkTexts := func() []string {
				out := []string{}
				for _, link := range directChildElements(second, "a") {
					out = append(out, directTextNodes(link)...)
				}
				return out
			}
			firstOf := func(values []string) *string {
				if len(values) == 0 {
					return nil
				}
				return strPtr(values[0])
			}
			switch {
			case strings.Contains(itemTitle, "タグ:"):
				genre = append(genre, linkTexts()...)
			case strings.Contains(itemTitle, "ジャンル:"):
				genre = append(genre, linkTexts()...)
			case strings.Contains(itemTitle, "レーベル:"):
				genre = append(genre, linkTexts()...)
			case strings.Contains(itemTitle, "女優:"):
				actress = linkTexts()
			case strings.Contains(itemTitle, "シリーズ:"):
				serial = firstOf(linkTexts())
			case strings.Contains(itemTitle, "メーカー:"):
				producer = firstOf(linkTexts())
			case strings.Contains(itemTitle, "コード:"):
				realID = firstOf(directTextNodes(second))
			case strings.Contains(itemTitle, "公開日:"):
				publishDate = firstOf(directTextNodes(second))
			case strings.Contains(itemTitle, "再生時間:"):
				durationStr = firstOf(directTextNodes(second))
			}
		}
	}
	if realID == nil {
		return provider.InvalidResponseError(p.name, "njav: 详情页缺少コード")
	}
	keywords := []string{*realID, " "}
	if strings.HasPrefix(m.GetDVDID(), "FC2") {
		parts := strings.Split(m.GetDVDID(), "-")
		keywords = append(keywords, "FC2", "PPV", "-", parts[len(parts)-1])
	}
	for _, keyword := range keywords {
		if keyword == "" {
			continue
		}
		pattern, compileErr := regexp.Compile("(?i)" + regexp.QuoteMeta(keyword))
		if compileErr == nil {
			title = pattern.ReplaceAllString(title, "")
		}
	}
	var uncensored *bool
	for _, candidate := range append(append([]string{}, magnet...), title) {
		if strings.Contains(strings.ToLower(candidate), "uncensored") {
			uncensored = boolPtr(true)
		}
	}
	if durationStr == nil {
		return provider.InvalidResponseError(p.name, "njav: 缺少再生時間")
	}
	minutes, convErr := strftimeToMinutesAtoi(*durationStr)
	if convErr != nil {
		return provider.InvalidResponseError(p.name, convErr.Error())
	}

	m.URL = strPtr(url)
	m.Title = strPtr(title)
	m.Genre = nonNilStrings(genre)
	m.Actress = nonNilStrings(actress)
	m.Duration = strPtr(strconv.Itoa(minutes))
	m.PublishDate = publishDate
	m.Publisher = publisher
	m.Producer = producer
	m.Uncensored = uncensored
	m.PreviewPics = nil
	m.PreviewVideo = nil
	m.Plot = strPtr(plot)
	m.Serial = serial
	m.Magnet = nonNilStrings(magnet)
	m.Cover = thumbPic
	return nil
}
