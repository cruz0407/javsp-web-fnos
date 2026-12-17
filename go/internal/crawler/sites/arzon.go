package sites

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	xhtml "golang.org/x/net/html"

	"javsp-go/internal/crawlkit"
	"javsp-go/internal/provider"
)

const (
	arzonBaseURL     = "https://www.arzon.jp"
	arzonAgeCheckURL = "http://www.arzon.jp/index.php?action=adult_customer_agecheck&agecheck=1"
	arzonIVMode      = "arzon_iv"
	arzonNormalMode  = "arzon"
)

type arzonProvider struct {
	providerBase
	baseURL     string
	ageCheckURL string
	mode        string
}

func newArzon(deps provider.Deps) (provider.Provider, error) {
	return &arzonProvider{
		providerBase: providerBase{name: "arzon", deps: deps},
		baseURL:      arzonBaseURL,
		ageCheckURL:  arzonAgeCheckURL,
		mode:         arzonNormalMode,
	}, nil
}

func newArzonIV(deps provider.Deps) (provider.Provider, error) {
	return &arzonProvider{
		providerBase: providerBase{name: "arzon_iv", deps: deps},
		baseURL:      arzonBaseURL,
		ageCheckURL:  arzonAgeCheckURL,
		mode:         arzonIVMode,
	}, nil
}

var (
	arzonDateRE     = regexp.MustCompile(`\d{4}/\d{2}/\d{2}`)
	arzonDurationRE = regexp.MustCompile(`([\d.]+)分`)
)

func (p *arzonProvider) getCookie(ctx context.Context) (map[string]string, error) {
	ageClient, err := p.newClient()
	if err != nil {
		return nil, err
	}
	opts := crawlkit.RequestOptions{Timeout: 12 * time.Second}
	resp, err := ageClient.Get(ctx, p.ageCheckURL, opts)
	if err != nil {
		return nil, networkError(p.mod(), err)
	}
	_ = resp
	cookies := map[string]string{}
	for _, raw := range []string{p.ageCheckURL, p.baseURL + "/"} {
		parsed, parseErr := url.Parse(raw)
		if parseErr != nil || parsed.Host == "" {
			continue
		}
		for _, cookie := range ageClient.Jar.Cookies(parsed) {
			cookies[cookie.Name] = cookie.Value
		}
	}
	return cookies, nil
}

func (p *arzonProvider) Parse(ctx context.Context, m *provider.MovieInfo) error {
	fullID := m.GetDVDID()
	cookies, err := p.getCookie(ctx)
	if err != nil {
		return err
	}
	client, err := p.newClient()
	if err != nil {
		return err
	}
	var searchURL string
	if p.mode == arzonIVMode {
		searchURL = p.baseURL + "/imagelist.html?q=" + fullID
	} else {
		searchURL = p.baseURL + "/itemlist.html?t=&m=all&s=&q=" + fullID
	}
	resp, err := p.get(ctx, client, searchURL, crawlkit.RequestOptions{Cookies: cookies})
	if err != nil {
		return err
	}
	if resp.StatusCode == 404 {
		return provider.NotFoundError(p.mod(), m.GetDVDID())
	}
	if isEmptyBody(resp.Body) {
		return emptyBodyError(p.mod())
	}
	searchDoc, err := crawlkit.ParseDocument(resp.Body, "")
	if err != nil {
		return emptyBodyError(p.mod())
	}
	searchRoot := docRoot(searchDoc)
	var urls []string
	for _, h2 := range descendants(searchRoot, func(n *xhtml.Node) bool { return isElement(n, "h2") }) {
		for _, link := range directChildElements(h2, "a") {
			if href, ok := attrOK(link, "href"); ok {
				urls = append(urls, href)
			}
		}
	}
	if len(urls) == 0 {
		return provider.NotFoundError(p.mod(), m.GetDVDID())
	}
	itemURL := p.baseURL + urls[0]
	itemResp, err := p.get(ctx, client, itemURL, crawlkit.RequestOptions{Cookies: cookies})
	if err != nil {
		return err
	}
	if isEmptyBody(itemResp.Body) {
		return emptyBodyError(p.mod())
	}
	itemDoc, err := crawlkit.ParseDocument(itemResp.Body, "")
	if err != nil {
		return emptyBodyError(p.mod())
	}
	root := docRoot(itemDoc)

	titleClass := "detail_title_new2"
	if p.mode == arzonIVMode {
		titleClass = "detail_title_new"
	}
	title, err := arzonTitle(root, titleClass)
	if err != nil {
		return err
	}
	cover, err := arzonCover(root)
	if err != nil {
		return err
	}
	plot, err := arzonPlot(root)
	if err != nil {
		return err
	}
	var previewPics []string
	if p.mode == arzonNormalMode {
		previewPics = []string{}
		for _, div := range descendants(root, func(n *xhtml.Node) bool {
			return isElement(n, "div") && attr(n, "class") == "detail_img"
		}) {
			for _, img := range descendants(div, func(n *xhtml.Node) bool { return isElement(n, "img") }) {
				if src, ok := attrOK(img, "src"); ok {
					previewPics = append(previewPics, strings.ReplaceAll("https:"+src, "m_", ""))
				}
			}
		}
	}

	rows := []*xhtml.Node{}
	for _, div := range descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "div") && attr(n, "class") == "item_register"
	}) {
		for _, table := range directChildElements(div, "table") {
			rows = append(rows, descendants(table, func(n *xhtml.Node) bool { return isElement(n, "tr") })...)
		}
	}
	var videoType, tagGenre *string
	for _, row := range rows {
		tds := directChildElements(row, "td")
		if len(tds) == 0 {
			return provider.InvalidResponseError(p.mod(), "arzon: 表格行缺少键")
		}
		keyTexts := directTextNodes(tds[0])
		if len(keyTexts) == 0 {
			return provider.InvalidResponseError(p.mod(), "arzon: 表格键为空")
		}
		key := keyTexts[0]
		content := []string{}
		if len(tds) >= 2 {
			for _, text := range descendantTextNodes(tds[1]) {
				if trimmed := strings.TrimSpace(text); trimmed != "" {
					content = append(content, trimmed)
				}
			}
		}
		var value *string
		if len(content) > 0 {
			value = strPtr(content[0])
		}
		actressKey := "AV女優："
		producerKey := "AVメーカー："
		labelKey := "AVレーベル："
		if p.mode == arzonIVMode {
			actressKey = "タレント："
			producerKey = "イメージメーカー："
			labelKey = "イメージレーベル："
		}
		if key == actressKey {
			m.Actress = content
		}
		if key == producerKey {
			m.Producer = value
		}
		if key == labelKey {
			videoType = value
		}
		if p.mode == arzonNormalMode && key == "シリーズ：" {
			m.Serial = value
		}
		if key == "監督：" {
			m.Director = value
		}
		if key == "発売日：" && value != nil {
			match := arzonDateRE.FindString(*value)
			if match == "" {
				return provider.InvalidResponseError(p.mod(), "arzon: 无法解析发售日期")
			}
			m.PublishDate = strPtr(strings.ReplaceAll(match, "/", "-"))
		}
		if key == "収録時間：" && value != nil {
			match := arzonDurationRE.FindStringSubmatch(*value)
			if match == nil {
				return provider.InvalidResponseError(p.mod(), "arzon: 无法解析时长")
			}
			m.Duration = strPtr(match[1])
		}
		if key == "品番：" {
			// dvd_id parsed by Python but never assigned back to movie.dvdid.
		} else if key == "タグ：" {
			tagGenre = value
		}
	}

	var genres []string
	if videoType != nil && *videoType != "" {
		genres = []string{*videoType}
	}
	if tagGenre != nil {
		if genres == nil {
			return provider.InvalidResponseError(p.mod(), "arzon: 缺少レーベル时无法追加タグ")
		}
		genres = append(genres, *tagGenre)
	}

	m.URL = strPtr(itemURL)
	m.Title = strPtr(title)
	m.Plot = strPtr(plot)
	m.Cover = strPtr("https:" + cover)
	if genres != nil {
		m.Genre = genres
	}
	if p.mode == arzonNormalMode {
		m.PreviewPics = previewPics
	}
	return nil
}

func arzonTitle(root *xhtml.Node, className string) (string, error) {
	for _, div := range descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "div") && attr(n, "class") == className
	}) {
		for _, h1 := range descendants(div, func(n *xhtml.Node) bool { return isElement(n, "h1") }) {
			if texts := directTextNodes(h1); len(texts) > 0 {
				return texts[0], nil
			}
		}
	}
	return "", provider.InvalidResponseError("javsp.web.arzon", "arzon: 页面缺少标题")
}

func arzonCover(root *xhtml.Node) (string, error) {
	for _, td := range descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "td") && attr(n, "align") == "center"
	}) {
		for _, link := range descendants(td, func(n *xhtml.Node) bool { return isElement(n, "a") }) {
			for _, img := range descendants(link, func(n *xhtml.Node) bool { return isElement(n, "img") }) {
				if src, ok := attrOK(img, "src"); ok {
					return src, nil
				}
			}
		}
	}
	return "", provider.InvalidResponseError("javsp.web.arzon", "arzon: 页面缺少封面")
}

func arzonPlot(root *xhtml.Node) (string, error) {
	for _, div := range descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "div") && attr(n, "class") == "item_text"
	}) {
		for _, text := range directTextNodes(div) {
			if trimmed := strings.TrimSpace(text); trimmed != "" {
				return trimmed, nil
			}
		}
	}
	return "", provider.InvalidResponseError("javsp.web.arzon", "arzon: 页面缺少简介")
}

var _ = errors.Is
var _ = fmt.Sprintf
