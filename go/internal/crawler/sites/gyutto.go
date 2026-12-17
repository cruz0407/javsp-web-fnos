package sites

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	xhtml "golang.org/x/net/html"

	"javsp-go/internal/crawlkit"
	"javsp-go/internal/provider"
)

const gyuttoBaseURL = "http://gyutto.com"

type gyuttoProvider struct {
	providerBase
	baseURL string
}

func newGyutto(deps provider.Deps) (provider.Provider, error) {
	return &gyuttoProvider{providerBase: providerBase{name: "gyutto", deps: deps}, baseURL: gyuttoBaseURL}, nil
}

func (p *gyuttoProvider) Parse(ctx context.Context, m *provider.MovieInfo) error {
	idUC := strings.ToUpper(m.GetDVDID())
	if !strings.HasPrefix(idUC, "GYUTTO-") {
		return provider.InvalidResponseError(p.mod(), "Invalid gyutto number: "+m.GetDVDID())
	}
	gyuttoID := strings.ReplaceAll(idUC, "GYUTTO-", "")
	url := fmt.Sprintf("%s/i/item%s?select_uaflag=1", p.baseURL, gyuttoID)
	client, err := p.newClient()
	if err != nil {
		return err
	}
	resp, err := p.get(ctx, client, url, crawlkit.RequestOptions{})
	if err != nil {
		return err
	}
	switch {
	case resp.StatusCode == 401 || resp.StatusCode == 403 || resp.StatusCode == 429:
		return withStatus(provider.BlockedError(p.mod(), "Gyutto 拒绝请求，请检查访问地区或稍后重试"), resp.StatusCode)
	case resp.StatusCode == 404:
		return provider.NotFoundError(p.mod(), m.GetDVDID())
	case resp.StatusCode >= 500:
		ce := provider.WebsiteError(p.mod(), fmt.Sprintf("gyutto: 服务暂时不可用（HTTP %d）", resp.StatusCode))
		ce.StatusCode = resp.StatusCode
		return ce
	}
	if isEmptyBody(resp.Body) {
		return emptyBodyError(p.mod())
	}
	doc, err := parseEUCJPDocument(resp.Body, resp.URL)
	if err != nil {
		return emptyBodyError(p.mod())
	}
	root := docRoot(doc)

	dlNodes := descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "dl") && attr(n, "class") == "BasicInfo clearfix"
	})
	if len(dlNodes) == 0 {
		return provider.WebsiteError(p.mod(), "gyutto: 页面缺少详情信息，可能是错误页或站点改版")
	}
	h1 := firstDesc(root, func(n *xhtml.Node) bool { return isElement(n, "h1") })
	if h1 == nil {
		return provider.WebsiteError(p.mod(), "gyutto: 页面缺少标题，可能是错误页")
	}
	title := collapseSpace(nodeTextContent(h1))
	if title == "" {
		return provider.WebsiteError(p.mod(), "gyutto: 页面标题为空，可能是错误页")
	}

	var producer string
	var genre []string
	var publishDate string
	for _, row := range dlNodes {
		dt := firstDesc(row, func(n *xhtml.Node) bool { return isElement(n, "dt") })
		if dt == nil {
			continue
		}
		keyTexts := directTextNodes(dt)
		if len(keyTexts) == 0 {
			continue
		}
		label := strings.TrimSpace(keyTexts[0])
		switch label {
		case "サークル":
			var parts []string
			for _, dd := range descendants(row, func(n *xhtml.Node) bool { return isElement(n, "dd") }) {
				for _, a := range directChildElements(dd, "a") {
					for _, text := range directTextNodes(a) {
						parts = append(parts, strings.TrimSpace(text))
					}
				}
			}
			joined := strings.Join(parts, "")
			if joined != "" {
				producer = joined
			} else {
				producer = ""
			}
		case "ジャンル":
			genre = genre[:0]
			for _, dd := range descendants(row, func(n *xhtml.Node) bool { return isElement(n, "dd") }) {
				for _, a := range directChildElements(dd, "a") {
					for _, text := range directTextNodes(a) {
						if trimmed := strings.TrimSpace(text); trimmed != "" {
							genre = append(genre, trimmed)
						}
					}
				}
			}
		case "配信開始日":
			var parts []string
			for _, dd := range descendants(row, func(n *xhtml.Node) bool { return isElement(n, "dd") }) {
				for _, text := range directTextNodes(dd) {
					parts = append(parts, strings.TrimSpace(text))
				}
			}
			dateStr := strings.Join(parts, "")
			if dateStr != "" {
				if formatted, ok := gyuttoDate(dateStr); ok {
					publishDate = formatted
				} else {
					p.logf("gyutto: 无法解析发行日期 %q", dateStr)
				}
			}
		}
	}

	plot := ""
	for _, div := range descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "div") && attr(n, "class") == "unit_DetailLead"
	}) {
		for _, pTag := range directChildElements(div, "p") {
			if texts := directTextNodes(pTag); len(texts) > 0 {
				plot = strings.TrimSpace(texts[0])
				break
			}
		}
		if plot != "" {
			break
		}
	}

	images := descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "a") && attr(n, "class") == "highslide"
	})
	var srcs []string
	for _, link := range images {
		if img := firstDirectChild(link, "img"); img != nil {
			srcs = append(srcs, attr(img, "src"))
		}
	}
	cover := ""
	if len(srcs) > 0 {
		cover = srcs[0]
	}
	previews := make([]string, len(srcs))
	copy(previews, srcs)

	m.Title = strPtr(title)
	m.Cover = optionalNonEmpty(cover)
	m.PreviewPics = previews
	m.DVDID = strPtr(idUC)
	m.URL = strPtr(url)
	if producer != "" {
		m.Producer = strPtr(producer)
	}
	if len(genre) > 0 {
		m.Genre = genre
	}
	if publishDate != "" {
		m.PublishDate = strPtr(publishDate)
	}
	if plot != "" {
		m.Plot = strPtr(plot)
	}
	return nil
}

var gyuttoDateRE = regexp.MustCompile(`^(\d{4})年(\d{1,2})月(\d{1,2})日$`)

func gyuttoDate(value string) (string, bool) {
	match := gyuttoDateRE.FindStringSubmatch(value)
	if match == nil {
		return "", false
	}
	return fmt.Sprintf("%04s-%02s-%02s", match[1], match[2], match[3]), true
}
