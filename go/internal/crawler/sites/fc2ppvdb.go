package sites

import (
	"context"
	"strconv"
	"strings"

	xhtml "golang.org/x/net/html"

	"javsp-go/internal/crawlkit"
	"javsp-go/internal/provider"
)

const fc2ppvdbBaseURL = "https://fc2ppvdb.com"

type fc2ppvdbProvider struct {
	providerBase
	baseURL string
}

func newFc2ppvdb(deps provider.Deps) (provider.Provider, error) {
	return &fc2ppvdbProvider{providerBase: providerBase{name: "fc2ppvdb", deps: deps}, baseURL: fc2ppvdbBaseURL}, nil
}

func (p *fc2ppvdbProvider) Parse(ctx context.Context, m *provider.MovieInfo) error {
	idUC := strings.ToUpper(m.GetDVDID())
	if !strings.HasPrefix(idUC, "FC2-") {
		return provider.InvalidResponseError(p.name, "Invalid FC2 number: "+m.GetDVDID())
	}
	fc2ID := strings.ReplaceAll(idUC, "FC2-", "")
	url := p.baseURL + "/articles/" + fc2ID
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
	if isEmptyBody(resp.Body) {
		return emptyBodyError(p.mod())
	}
	doc, err := parseDocument(resp.Body, "utf-8", url)
	if err != nil {
		return emptyBodyError(p.mod())
	}
	root := docRoot(doc)
	container := firstDesc(root, func(n *xhtml.Node) bool {
		return isElement(n, "div") && attr(n, "class") == "container lg:px-5 px-2 py-12 mx-auto"
	})
	if container == nil || len(childElements(container)) == 0 {
		return provider.NotFoundError(p.mod(), m.GetDVDID())
	}
	container = childElements(container)[0]

	firstText := func(suffix string) *string {
		div := firstPrefixDiv(root, suffix)
		if div == nil {
			return nil
		}
		for _, span := range directChildElements(div, "span") {
			if texts := directTextNodes(span); len(texts) > 0 {
				return strPtr(texts[0])
			}
		}
		return nil
	}
	firstLinkTexts := func(suffix string) []string {
		values := []string{}
		div := firstPrefixDiv(root, suffix)
		if div == nil {
			return values
		}
		for _, span := range directChildElements(div, "span") {
			for _, link := range directChildElements(span, "a") {
				values = append(values, directTextNodes(link)...)
			}
		}
		return values
	}

	var title *string
	for _, h2 := range descendants(root, func(n *xhtml.Node) bool { return isElement(n, "h2") }) {
		for _, link := range directChildElements(h2, "a") {
			if texts := directTextNodes(link); len(texts) > 0 {
				title = strPtr(texts[0])
				break
			}
		}
		if title != nil {
			break
		}
	}
	var thumbPic *string
	for _, img := range descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "img") && attr(n, "alt") == fc2ID
	}) {
		if src, ok := attrOK(img, "src"); ok {
			thumbPic = strPtr(src)
			break
		}
	}
	durationValue := firstText("収録時間：")
	actress := nonNilStrings(firstLinkTexts("女優："))
	genre := nonNilStrings(firstLinkTexts("タグ："))
	publishDate := firstText("販売日：")
	publisherLinks := firstLinkTexts("販売者：")
	var publisher *string
	if len(publisherLinks) > 0 {
		publisher = strPtr(publisherLinks[0])
	}
	uncensoredRaw := firstText("モザイク：")
	var uncensored *bool
	if uncensoredRaw != nil {
		switch *uncensoredRaw {
		case "無":
			uncensored = boolPtr(true)
		case "有":
			uncensored = boolPtr(false)
		}
	}
	var previewVideo *string
	for _, link := range descendants(root, func(n *xhtml.Node) bool { return isElement(n, "a") }) {
		if !strings.HasPrefix(nodeFirstDirectText(link), "サンプル動画") {
			continue
		}
		if href, ok := attrOK(link, "href"); ok {
			previewVideo = strPtr(href)
			break
		}
	}
	if durationValue == nil {
		return provider.InvalidResponseError(p.name, "fc2ppvdb: 缺少収録時間")
	}
	minutes, convErr := strftimeToMinutesAtoi(*durationValue)
	if convErr != nil {
		return provider.InvalidResponseError(p.name, convErr.Error())
	}

	m.DVDID = strPtr(idUC)
	m.URL = strPtr(url)
	m.Title = title
	m.Genre = genre
	m.Actress = actress
	m.Duration = strPtr(strconv.Itoa(minutes))
	m.PublishDate = publishDate
	m.Publisher = publisher
	m.Uncensored = uncensored
	m.PreviewPics = nil
	m.PreviewVideo = previewVideo
	m.Cover = thumbPic
	return nil
}

// firstPrefixDiv mirrors //div[starts-with(text(), prefix)][1].
func firstPrefixDiv(root *xhtml.Node, prefix string) *xhtml.Node {
	return firstDesc(root, func(n *xhtml.Node) bool {
		return isElement(n, "div") && strings.HasPrefix(nodeFirstDirectText(n), prefix)
	})
}
