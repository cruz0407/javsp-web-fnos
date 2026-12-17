package sites

import (
	"context"
	"strings"

	xhtml "golang.org/x/net/html"

	"javsp-go/internal/crawlkit"
	"javsp-go/internal/provider"
)

const javmenuBaseURL = "https://mrzyx.xyz"

type javmenuProvider struct {
	providerBase
	baseURL string
}

func newJavmenu(deps provider.Deps) (provider.Provider, error) {
	return &javmenuProvider{providerBase: providerBase{name: "javmenu", deps: deps}, baseURL: javmenuBaseURL}, nil
}

func (p *javmenuProvider) Parse(ctx context.Context, m *provider.MovieInfo) error {
	url := p.baseURL + "/" + m.GetDVDID()
	client, err := p.newClient()
	if err != nil {
		return err
	}
	resp, err := p.get(ctx, client, url, crawlkit.RequestOptions{})
	if err != nil {
		return err
	}
	if err := httpRaiseError(p.mod(), m.GetDVDID(), resp); err != nil {
		return err
	}
	if resp.URL != url {
		if parsed := parseURL(resp.URL); parsed != nil && strings.TrimRight(parsed.Path, "/") == "" {
			return provider.NotFoundError(p.mod(), m.GetDVDID())
		}
	}
	if isEmptyBody(resp.Body) {
		return emptyBodyError(p.mod())
	}
	doc, err := parseDocument(resp.Body, "utf-8", resp.URL)
	if err != nil {
		return emptyBodyError(p.mod())
	}
	root := docRoot(doc)
	container, err := javmenuDetailContainer(root, "javmenu", m.GetDVDID())
	if err != nil {
		return err
	}
	titleParts := []string{}
	for _, h1 := range descendants(container, func(n *xhtml.Node) bool { return isElement(n, "h1") }) {
		titleParts = append(titleParts, descendantTextNodes(h1)...)
	}
	title := strings.TrimSpace(strings.Join(titleParts, ""))
	if title == "" {
		return provider.WebsiteError(p.mod(), "javmenu: 页面缺少影片标题，无法确认有效资料")
	}
	title = strings.ReplaceAll(title, "  | JAV目錄大全 | 每日更新", "")
	title = strings.ReplaceAll(title, " 免費在線看", "")
	title = strings.ReplaceAll(title, " 免費AV在線看", "")

	cover := ""
	if coverTag := firstDesc(root, func(n *xhtml.Node) bool {
		return isElement(n, "div") && attr(n, "class") == "single-video"
	}); coverTag != nil {
		if video := firstDirectChild(coverTag, "video"); video != nil {
			value := attr(video, "data-poster")
			if value == "" {
				value = attr(video, "poster")
			}
			cover = strings.TrimSpace(value)
		}
		if cover == "" {
			candidate := ""
			if src, ok := firstDescendantAttr(coverTag, "img", "src"); ok && src != "" {
				candidate = src
			} else if dataSrc, ok := firstDescendantAttr(coverTag, "img", "data-src"); ok && dataSrc != "" {
				candidate = dataSrc
			}
			if candidate != "" {
				cover = strings.TrimSpace(candidate)
			}
		}
	}
	if cover == "" {
		for _, img := range descendants(root, func(n *xhtml.Node) bool {
			return isElement(n, "img") && attr(n, "class") == "lazy rounded"
		}) {
			if value, ok := attrOK(img, "data-src"); ok {
				cover = strings.TrimSpace(value)
				break
			}
		}
	}
	if cover == "" {
		for _, meta := range descendants(root, func(n *xhtml.Node) bool {
			return isElement(n, "meta") && attr(n, "property") == "og:image"
		}) {
			if value, ok := attrOK(meta, "content"); ok {
				cover = value
				break
			}
		}
	}

	info := firstDesc(container, func(n *xhtml.Node) bool {
		return isElement(n, "div") && hasClass(n, "card-body")
	})
	if info == nil {
		info = container
	}
	var publishDate *string
	if value, ok := javmenuFollowingSpanText(info, "日期:"); ok {
		publishDate = strPtr(value)
	}
	if publishDate == nil {
		if value, ok := javmenuFollowingSpanText(info, "發佈於:"); ok {
			publishDate = strPtr(value)
		}
	}
	var duration *string
	durationValue := ""
	if value, ok := javmenuFollowingSpanText(info, "時長:"); ok {
		durationValue = value
	}
	durationValue = strings.TrimSpace(strings.ReplaceAll(durationValue, "分鐘", ""))
	if durationValue != "" {
		duration = strPtr(durationValue)
	}
	var producer *string
	if value, ok := javmenuProducer(info); ok {
		producer = strPtr(value)
	}

	genre := []string{}
	genreID := []string{}
	for _, tag := range descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "a") && attr(n, "class") == "genre"
	}) {
		href := attr(tag, "href")
		items := strings.Split(href, "/")
		tagText := leadingText(tag)
		if len(items) < 3 || tagText == "" {
			continue
		}
		preID := items[len(items)-3] + "/" + items[len(items)-1]
		genre = append(genre, strings.TrimSpace(tagText))
		genreID = append(genreID, preID)
	}
	actress := javmenuActress(info)
	var magnet []string
	tableFound := false
	for _, table := range descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "table") && attrContains(n, "class", "magnet-table")
	}) {
		tbody := firstDirectChild(table, "tbody")
		if tbody == nil {
			continue
		}
		tableFound = true
		magnet = []string{}
		for _, tr := range directChildElements(tbody, "tr") {
			for _, td := range directChildElements(tr, "td") {
				for _, link := range directChildElements(td, "a") {
					if href, ok := attrOK(link, "href"); ok {
						magnet = append(magnet, strings.ReplaceAll(href, "[javdb.com]", ""))
					}
				}
			}
		}
		break
	}
	previews := []string{}
	for _, link := range descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "a") && attr(n, "data-fancybox") == "gallery"
	}) {
		if href, ok := attrOK(link, "href"); ok {
			previews = append(previews, href)
		}
	}
	if cover == "" && len(previews) > 0 {
		cover = previews[0]
	}

	m.URL = strPtr(url)
	cleanedTitle := strings.TrimSpace(strings.ReplaceAll(title, m.GetDVDID(), ""))
	m.Title = strPtr(cleanedTitle)
	m.PreviewPics = previews
	m.PublishDate = publishDate
	m.Duration = duration
	m.Genre = genre
	m.GenreID = genreID
	m.Actress = actress
	m.Cover = optionalNonEmpty(cover)
	m.Producer = producer
	if tableFound {
		m.Magnet = magnet
	}
	return nil
}

func javmenuDetailContainer(root *xhtml.Node, site, avid string) (*xhtml.Node, error) {
	if node := firstDesc(root, func(n *xhtml.Node) bool {
		return isElement(n, "div") && hasClass(n, "col-md-9")
	}); node != nil {
		return node, nil
	}
	text := strings.ToLower(nodeTextContent(root))
	for _, token := range []string{"just a moment", "verify you are human", "captcha", "access denied"} {
		if strings.Contains(text, token) {
			return nil, provider.BlockedError("javsp.web."+site, site+": 站点返回验证页，请检查代理出口及登录状态")
		}
	}
	for _, token := range []string{"ページが見つかりません", "商品は見つかりません", "影片不存在", "video not found"} {
		if strings.Contains(text, token) {
			return nil, provider.NotFoundError(site, avid)
		}
	}
	return nil, provider.WebsiteError("javsp.web."+site, site+": 页面缺少影片信息区域，可能是页面结构变化或返回了异常页")
}

func firstDescendantAttr(root *xhtml.Node, tag, attrName string) (string, bool) {
	for _, node := range descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, tag)
	}) {
		if value, ok := attrOK(node, attrName); ok {
			return value, true
		}
	}
	return "", false
}

func javmenuFollowingSpanText(info *xhtml.Node, contains string) (string, bool) {
	for _, span := range descendants(info, func(n *xhtml.Node) bool { return isElement(n, "span") }) {
		if !strings.Contains(nodeFirstDirectText(span), contains) {
			continue
		}
		next := nextElementSibling(span)
		if next == nil {
			continue
		}
		if texts := directTextNodes(next); len(texts) > 0 {
			return texts[0], true
		}
	}
	return "", false
}

func javmenuProducer(info *xhtml.Node) (string, bool) {
	for _, div := range directChildElements(info, "div") {
		for _, span := range directChildElements(div, "span") {
			if !strings.Contains(nodeFirstDirectText(span), "製作:") {
				continue
			}
			for _, sibling := range followingElementSiblings(span) {
				if sibling.Data != "a" {
					continue
				}
				for _, inner := range directChildElements(sibling, "span") {
					if texts := directTextNodes(inner); len(texts) > 0 {
						return texts[0], true
					}
				}
			}
		}
	}
	return "", false
}

func javmenuActress(info *xhtml.Node) []string {
	out := []string{}
	for _, div := range directChildElements(info, "div") {
		for _, span := range directChildElements(div, "span") {
			if !strings.Contains(nodeFirstDirectText(span), "女優:") {
				continue
			}
			for _, sibling := range followingElementSiblings(span) {
				for _, link := range directChildElements(sibling, "a") {
					out = append(out, directTextNodes(link)...)
				}
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
