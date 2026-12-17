package sites

import (
	"context"
	"regexp"
	"strings"
	"unicode"

	xhtml "golang.org/x/net/html"

	"javsp-go/internal/crawlkit"
	"javsp-go/internal/provider"
)

const (
	dlGetchuBaseURL = "https://dl.getchu.com"
	dlGetchuCart    = "https://dl.getchu.com/cart/"
)

type dlGetchuProvider struct {
	providerBase
	baseURL string
}

func newDlGetchu(deps provider.Deps) (provider.Provider, error) {
	return &dlGetchuProvider{providerBase: providerBase{name: "dl_getchu", deps: deps}, baseURL: dlGetchuBaseURL}, nil
}

var dlGetchuDurationRE = regexp.MustCompile(`(?:動画)?(\d+)分`)

func (p *dlGetchuProvider) Parse(ctx context.Context, m *provider.MovieInfo) error {
	idUC := strings.ToUpper(m.GetDVDID())
	if !strings.HasPrefix(idUC, "GETCHU-") {
		return provider.InvalidResponseError(p.mod(), "Invalid GETCHU number: "+m.GetDVDID())
	}
	getchuID := strings.ReplaceAll(idUC, "GETCHU-", "")
	url := p.baseURL + "/i/item" + getchuID
	client, err := p.newClient()
	if err != nil {
		return err
	}
	resp, err := p.get(ctx, client, url, crawlkit.RequestOptions{})
	if err != nil {
		return err
	}
	if resp.StatusCode == 404 {
		return provider.NotFoundError(p.mod(), m.GetDVDID())
	}
	if isEmptyBody(resp.Body) {
		return emptyBodyError(p.mod())
	}
	doc, err := parseEUCJPDocument(resp.Body, resp.URL)
	if err != nil {
		return emptyBodyError(p.mod())
	}
	root := docRoot(doc)

	container := dlGetchuTable(root, 3)
	if container == nil {
		return provider.InvalidResponseError(p.mod(), "dl_getchu: 页面缺少详情表格")
	}
	var kvRows []*xhtml.Node
	for _, tr := range descendants(container, func(n *xhtml.Node) bool {
		// Python: container.xpath('.//table/tr'). x/net/html inserts an implicit
		// <tbody> that lxml.html does not, so accept tr under table or tbody>table.
		if !isElement(n, "tr") || n.Parent == nil || n.Parent.Type != xhtml.ElementNode {
			return false
		}
		parent := n.Parent
		if parent.Data == "table" {
			return true
		}
		return parent.Data == "tbody" && parent.Parent != nil && parent.Parent.Type == xhtml.ElementNode && parent.Parent.Data == "table"
	}) {
		if len(childElements(tr)) == 2 {
			kvRows = append(kvRows, tr)
		}
	}
	type kv struct {
		key   string
		value []string
	}
	var data []kv
	for _, row := range kvRows {
		var keyTD *xhtml.Node
		for _, td := range directChildElements(row, "td") {
			if attr(td, "class") == "bluetext" {
				keyTD = td
				break
			}
		}
		if keyTD == nil {
			return provider.InvalidResponseError(p.mod(), "dl_getchu: 表格行缺少键单元格")
		}
		keyTexts := directTextNodes(keyTD)
		if len(keyTexts) == 0 {
			return provider.InvalidResponseError(p.mod(), "dl_getchu: 表格键为空")
		}
		key := keyTexts[0]
		tds := directChildElements(row, "td")
		if len(tds) < 2 {
			return provider.InvalidResponseError(p.mod(), "dl_getchu: 表格行缺少值单元格")
		}
		secondTD := tds[1]
		aLinks := directChildElements(secondTD, "a")
		var value []string
		if len(aLinks) > 0 {
			value = make([]string, 0, len(aLinks))
			for _, link := range aLinks {
				value = append(value, leadingText(link))
			}
		} else {
			value = directTextNodes(secondTD)
			if value == nil {
				value = []string{}
			}
		}
		data = append(data, kv{key: key, value: value})
	}

	for _, entry := range data {
		key, value := entry.key, entry.value
		switch key {
		case "サークル":
			if len(value) == 0 {
				return provider.InvalidResponseError(p.mod(), "dl_getchu: 缺少サークル")
			}
			m.Producer = strPtr(value[0])
		case "作者":
			actress := make([]string, 0, len(value))
			for _, item := range value {
				actress = append(actress, strings.TrimSpace(item))
			}
			m.Actress = actress
		case "画像数&ページ数":
			if match := dlGetchuDurationRE.FindStringSubmatch(strings.Join(value, " ")); match != nil {
				m.Duration = strPtr(match[1])
			}
		case "配信開始日":
			if len(value) == 0 {
				return provider.InvalidResponseError(p.mod(), "dl_getchu: 缺少配信開始日")
			}
			m.PublishDate = strPtr(strings.ReplaceAll(value[0], "/", "-"))
		case "趣向":
			m.Genre = nonNilStrings(append([]string(nil), value...))
		case "作品内容":
			idx := -1
			for i, line := range value {
				if strings.HasPrefix(strings.TrimLeftFunc(line, unicode.IsSpace), "※") {
					idx = i
					break
				}
			}
			end := idx
			if idx < 0 {
				end = len(value) - 1
				if end < 0 {
					end = 0
				}
			}
			plot := strings.Join(value[:end], "")
			m.Plot = strPtr(plot)
		}
	}

	title, err := dlGetchuTitle(root)
	if err != nil {
		return err
	}
	m.Title = strPtr(title)
	m.Cover = strPtr(dlGetchuImg(root, getchuID))
	m.PreviewPics = dlGetchuPreview(root, getchuID)
	m.DVDID = strPtr(idUC)
	m.URL = strPtr(url)
	return nil
}

func dlGetchuTable(root *xhtml.Node, index int) *xhtml.Node {
	form := firstDesc(root, func(n *xhtml.Node) bool {
		return isElement(n, "form") && attr(n, "action") == dlGetchuCart
	})
	if form == nil {
		return nil
	}
	for _, div := range directChildElements(form, "div") {
		tables := directChildElements(div, "table")
		if len(tables) >= index {
			return tables[index-1]
		}
	}
	return nil
}

func dlGetchuTitle(root *xhtml.Node) (string, error) {
	container := dlGetchuTable(root, 2)
	if container == nil {
		return "", provider.InvalidResponseError("dl_getchu", "dl_getchu: 页面缺少标题表格")
	}
	title := ""
	for _, row := range descendants(container, func(n *xhtml.Node) bool { return isElement(n, "tr") }) {
		for _, td := range descendants(row, func(n *xhtml.Node) bool { return isElement(n, "td") }) {
			for _, div := range directChildElements(td, "div") {
				if text := leadingText(div); text != "" {
					title = strings.TrimSpace(text)
				}
			}
		}
	}
	return title, nil
}

func dlGetchuImg(root *xhtml.Node, getchuID string) string {
	needle := getchuID + "top.jpg"
	for _, img := range descendants(root, func(n *xhtml.Node) bool { return isElement(n, "img") }) {
		if strings.Contains(attr(img, "src"), needle) {
			return attr(img, "src")
		}
	}
	return ""
}

func dlGetchuPreview(root *xhtml.Node, getchuID string) []string {
	needle := getchuID + "_"
	previews := []string{}
	for _, img := range descendants(root, func(n *xhtml.Node) bool { return isElement(n, "img") }) {
		if strings.Contains(attr(img, "src"), needle) {
			previews = append(previews, attr(img, "src"))
		}
	}
	return previews
}
