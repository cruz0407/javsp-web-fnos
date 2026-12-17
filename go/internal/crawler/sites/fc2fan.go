package sites

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	xhtml "golang.org/x/net/html"

	"javsp-go/internal/crawlkit"
	"javsp-go/internal/provider"
)

const fc2fanRemoteURL = "https://fc2club.top/html/%s.html"

type fc2fanProvider struct {
	providerBase
}

func newFc2fan(deps provider.Deps) (provider.Provider, error) {
	return &fc2fanProvider{providerBase: providerBase{name: "fc2fan", deps: deps}}, nil
}

var fc2fanScoreRE = regexp.MustCompile(`\d+`)

func (p *fc2fanProvider) Parse(ctx context.Context, m *provider.MovieInfo) error {
	localPath := ""
	if p.deps.Config != nil {
		localPath = strings.TrimSpace(p.deps.Config.Crawler.FC2FanLocalPath)
	}
	useLocal := false
	if localPath != "" {
		if _, err := os.Stat(localPath); err == nil {
			useLocal = true
		}
	}
	var root *xhtml.Node
	if useLocal {
		htmlFile := filepath.Join(localPath, m.GetDVDID()+".html")
		if _, err := os.Stat(htmlFile); err != nil {
			return provider.NotFoundError(p.mod(), m.GetDVDID())
		}
		data, err := os.ReadFile(htmlFile)
		if err != nil {
			return provider.NotFoundError(p.mod(), m.GetDVDID())
		}
		doc, err := crawlkit.ParseDocument(data, "")
		if err != nil {
			return provider.InvalidResponseError(p.mod(), "fc2fan: 本地镜像页面无法解析")
		}
		root = docRoot(doc)
	} else {
		url := fmt.Sprintf(fc2fanRemoteURL, m.GetDVDID())
		client, err := p.newClient()
		if err != nil {
			return err
		}
		resp, err := p.get(ctx, client, url, crawlkit.RequestOptions{})
		if err != nil {
			return err
		}
		switch {
		case resp.StatusCode == 404:
			return provider.NotFoundError(p.mod(), m.GetDVDID())
		case resp.StatusCode >= 400:
			ce := provider.WebsiteError(p.mod(), fmt.Sprintf("fc2fan: 站点不可用 (HTTP %d): %s", resp.StatusCode, url))
			ce.StatusCode = resp.StatusCode
			return ce
		}
		if len(resp.Body) == 0 {
			return provider.WebsiteError(p.mod(), fmt.Sprintf("fc2fan: 站点不可用 (HTTP %d): %s", resp.StatusCode, url))
		}
		doc, err := parseDocument(resp.Body, "utf-8", resp.URL)
		if err != nil {
			return provider.WebsiteError(p.mod(), "fc2fan: 站点不可用")
		}
		root = docRoot(doc)
	}
	var container *xhtml.Node
	for _, div := range descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "div") && attr(n, "class") == "col-sm-8"
	}) {
		container = div
		break
	}
	if container == nil {
		return provider.WebsiteError(p.mod(), "fc2fan: 站点不可用")
	}
	h3 := firstDirectChild(container, "h3")
	if h3 == nil {
		return provider.InvalidResponseError(p.mod(), "fc2fan: 页面缺少标题")
	}
	titleTexts := directTextNodes(h3)
	if len(titleTexts) == 0 {
		return provider.InvalidResponseError(p.mod(), "fc2fan: 页面标题为空")
	}
	title := titleTexts[0]

	findH5Strong := func(label string) *xhtml.Node {
		for _, h5 := range directChildElements(container, "h5") {
			for _, strong := range directChildElements(h5, "strong") {
				if nodeFirstDirectText(strong) == label {
					return strong
				}
			}
		}
		return nil
	}
	scoreStrong := findH5Strong("影片评分")
	if scoreStrong == nil {
		return provider.InvalidResponseError(p.mod(), "fc2fan: 页面缺少评分")
	}
	scoreStr := strings.TrimSpace(nodeTailText(scoreStrong))
	if match := fc2fanScoreRE.FindString(scoreStr); match != "" {
		if parsed, err := strconv.Atoi(match); err == nil {
			score := float64(parsed) / 10.0
			m.Score = strPtr(fmt.Sprintf("%.1f", score))
		}
	}
	resourceStrong := findH5Strong("资源参数")
	if resourceStrong == nil {
		return provider.InvalidResponseError(p.mod(), "fc2fan: 页面缺少资源参数")
	}
	resourceInfo := nodeTailText(resourceStrong)
	if strings.Contains(resourceInfo, "无码") {
		m.Uncensored = boolPtr(true)
	} else if strings.Contains(resourceInfo, "有码") {
		m.Uncensored = boolPtr(false)
	}
	producerStrong := findH5Strong("卖家信息")
	if producerStrong == nil {
		return provider.InvalidResponseError(p.mod(), "fc2fan: 页面缺少卖家信息")
	}
	next := nextElementSibling(producerStrong)
	if next == nil {
		return provider.InvalidResponseError(p.mod(), "fc2fan: 卖家信息为空")
	}
	if producer := leadingText(next); producer != "" {
		m.Producer = strPtr(strings.TrimSpace(producer))
	}
	collectLinks := func(label string) []string {
		values := []string{}
		for _, h5 := range directChildElements(container, "h5") {
			found := false
			for _, strong := range directChildElements(h5, "strong") {
				if nodeFirstDirectText(strong) == label {
					found = true
					break
				}
			}
			if !found {
				continue
			}
			for _, link := range directChildElements(h5, "a") {
				values = append(values, directTextNodes(link)...)
			}
		}
		return values
	}
	m.Genre = collectLinks("影片标签")
	m.Actress = collectLinks("女优名字")

	previews := []string{}
	for _, ul := range descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "ul") && attr(n, "class") == "slides"
	}) {
		for _, li := range directChildElements(ul, "li") {
			for _, img := range directChildElements(li, "img") {
				if src, ok := attrOK(img, "src"); ok {
					if useLocal {
						src = pythonPathJoin(localPath, src)
					}
					previews = append(previews, src)
				}
			}
		}
	}
	if len(previews) > 0 {
		m.PreviewPics = previews
		m.Cover = strPtr(previews[0])
	}
	m.Title = strPtr(title)
	return nil
}

func pythonPathJoin(base, ref string) string {
	if filepath.IsAbs(ref) || strings.HasPrefix(ref, "/") || strings.HasPrefix(ref, "\\") {
		return filepath.Clean(ref)
	}
	return filepath.Clean(filepath.Join(base, ref))
}
