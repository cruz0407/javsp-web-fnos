package sites

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	xhtml "golang.org/x/net/html"

	"javsp-go/internal/crawlkit"
	"javsp-go/internal/provider"
)

const (
	mgstageBaseURL    = "https://www.mgstage.com"
	mgstageFixedADC   = "adc"
	mgstageFixedValue = "1"
)

type mgstageProvider struct {
	providerBase
	baseURL string
}

func newMgstage(deps provider.Deps) (provider.Provider, error) {
	return &mgstageProvider{providerBase: providerBase{name: "mgstage", deps: deps}, baseURL: mgstageBaseURL}, nil
}

var mgstageScoreRE = regexp.MustCompile(`^[\.\d]+`)

func (p *mgstageProvider) requestOptions() crawlkit.RequestOptions {
	return crawlkit.RequestOptions{Cookies: map[string]string{mgstageFixedADC: mgstageFixedValue}}
}

func (p *mgstageProvider) missing(field string) error {
	return provider.InvalidResponseError(p.mod(), "mgstage: 页面缺少"+field+"，可能是错误页或结构变化")
}

func mgstageFollowingTDs(root *xhtml.Node, label string) []*xhtml.Node {
	var out []*xhtml.Node
	for _, th := range descendants(root, func(n *xhtml.Node) bool { return isElement(n, "th") }) {
		if nodeFirstDirectText(th) != label {
			continue
		}
		out = append(out, followingSiblingElementsByTag(th, "td")...)
	}
	return out
}

func mgstageTexts(root *xhtml.Node, label string) []string {
	var out []string
	for _, td := range mgstageFollowingTDs(root, label) {
		out = append(out, directTextNodes(td)...)
	}
	return out
}

func mgstageLinks(root *xhtml.Node, label string) []*xhtml.Node {
	var out []*xhtml.Node
	for _, td := range mgstageFollowingTDs(root, label) {
		out = append(out, directChildElements(td, "a")...)
	}
	return out
}

func mgstageLinkTexts(root *xhtml.Node, label string) []string {
	var out []string
	for _, link := range mgstageLinks(root, label) {
		out = append(out, directTextNodes(link)...)
	}
	return out
}

func (p *mgstageProvider) Parse(ctx context.Context, m *provider.MovieInfo) error {
	url := p.baseURL + "/product/product_detail/" + m.GetDVDID() + "/"
	client, err := p.newClient()
	if err != nil {
		return err
	}
	resp, err := p.get(ctx, client, url, p.requestOptions())
	if err != nil {
		return err
	}
	if resp.StatusCode == 403 {
		ce := provider.BlockedError(p.mod(), "mgstage不允许从当前IP所在地区访问，请尝试更换为日本地区代理")
		ce.StatusCode = 403
		return ce
	}
	if resp.URL != url {
		return provider.NotFoundError(p.mod(), m.GetDVDID())
	}
	if isEmptyBody(resp.Body) {
		return emptyBodyError(p.mod())
	}
	doc, err := parseDocument(resp.Body, "utf-8", resp.URL)
	if err != nil {
		return emptyBodyError(p.mod())
	}
	root := docRoot(doc)

	var title string
	titleFound := false
	for _, div := range descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "div") && attr(n, "class") == "common_detail_cover"
	}) {
		if h1 := firstDirectChild(div, "h1"); h1 != nil {
			if texts := directTextNodes(h1); len(texts) > 0 {
				title = strings.TrimSpace(texts[0])
				titleFound = true
				break
			}
		}
	}
	if !titleFound {
		return p.missing("标题")
	}
	container := firstDesc(root, func(n *xhtml.Node) bool {
		return isElement(n, "div") && attr(n, "class") == "detail_left"
	})
	if container == nil {
		return p.missing("详情区域")
	}
	var cover string
	coverFound := false
	for _, link := range descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "a") && attr(n, "id") == "EnlargeImage"
	}) {
		if href, ok := attrOK(link, "href"); ok {
			cover = href
			coverFound = true
			break
		}
	}
	if !coverFound {
		return p.missing("封面")
	}

	actressTexts := mgstageTexts(root, "出演：")
	actressLinks := mgstageLinkTexts(root, "出演：")
	actress := []string{}
	for _, raw := range append(actressTexts, actressLinks...) {
		if trimmed := strings.TrimSpace(raw); trimmed != "" {
			actress = append(actress, trimmed)
		}
	}
	producerTexts := mgstageLinkTexts(root, "メーカー：")
	if len(producerTexts) == 0 {
		return p.missing("メーカー")
	}
	producer := strings.TrimSpace(producerTexts[0])
	durationTexts := mgstageTexts(root, "収録時間：")
	if len(durationTexts) == 0 {
		return p.missing("収録時間")
	}
	var duration *string
	if match := numberPattern.FindString(durationTexts[0]); match != "" {
		duration = strPtr(match)
	}
	dvdidTexts := mgstageTexts(root, "品番：")
	if len(dvdidTexts) == 0 {
		return p.missing("品番")
	}
	dvdid := dvdidTexts[0]
	dateTexts := mgstageTexts(root, "配信開始日：")
	if len(dateTexts) == 0 {
		return p.missing("配信開始日")
	}
	publishDate := strings.ReplaceAll(dateTexts[0], "/", "-")
	var serial *string
	if serialTexts := mgstageLinkTexts(root, "シリーズ："); len(serialTexts) > 0 {
		serial = strPtr(strings.TrimSpace(serialTexts[0]))
	}
	genre := []string{}
	for _, link := range mgstageLinks(root, "ジャンル：") {
		genre = append(genre, strings.TrimSpace(leadingText(link)))
	}
	var score *string
	var reviewSpan *xhtml.Node
	for _, td := range descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "td") && attr(n, "class") == "review"
	}) {
		if span := firstDirectChild(td, "span"); span != nil {
			reviewSpan = span
			break
		}
	}
	if reviewSpan == nil {
		return p.missing("评分")
	}
	scoreStr := strings.TrimSpace(nodeTailText(reviewSpan))
	if match := mgstageScoreRE.FindString(scoreStr); match != "" {
		if parsed, parseErr := strconv.ParseFloat(match, 64); parseErr == nil {
			score = strPtr(fmt.Sprintf("%.2f", parsed*2))
		}
	}

	var plotTags []*xhtml.Node
	for _, dl := range descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "dl") && attr(n, "id") == "introduction"
	}) {
		for _, dd := range directChildElements(dl, "dd") {
			for _, pTag := range directChildElements(dd, "p") {
				if attr(pTag, "class") == "more" {
					continue
				}
				plotTags = append(plotTags, pTag)
			}
		}
	}
	plots := []string{}
	for _, pTag := range plotTags {
		children := childElements(pTag)
		if len(children) == 0 {
			plots = append(plots, nodeTextContent(pTag))
			continue
		}
		for _, child := range children {
			if child.Data == "br" && (len(plots) == 0 || plots[len(plots)-1] != "\n") {
				plots = append(plots, "\n")
				continue
			}
			if text := leadingText(child); text != "" {
				plots = append(plots, text)
			}
			if tail := nodeTailText(child); tail != "" {
				plots = append(plots, tail)
			}
		}
	}
	plot := strings.TrimSpace(strings.Join(plots, ""))
	previewPics := []string{}
	for _, link := range descendants(root, func(n *xhtml.Node) bool {
		return isElement(n, "a") && attr(n, "class") == "sample_image"
	}) {
		if href, ok := attrOK(link, "href"); ok {
			previewPics = append(previewPics, href)
		}
	}

	var previewVideo *string
	if p.deps.Config != nil && p.deps.Config.Crawler.Hardworking {
		var buttonURL string
		buttonFound := false
		for _, link := range descendants(root, func(n *xhtml.Node) bool {
			return isElement(n, "a") && attr(n, "class") == "button_sample"
		}) {
			if href, ok := attrOK(link, "href"); ok {
				buttonURL = href
				buttonFound = true
				break
			}
		}
		if !buttonFound {
			return p.missing("sample player")
		}
		parts := strings.Split(buttonURL, "/")
		videoPid := parts[len(parts)-1]
		reqURL := p.baseURL + "/sampleplayer/sampleRespons.php?pid=" + videoPid
		sampleResp, err := p.get(ctx, client, reqURL, p.requestOptions())
		if err != nil {
			return err
		}
		if err := statusError(p.mod(), m.GetDVDID(), sampleResp); err != nil {
			return err
		}
		var payload struct {
			URL string `json:"url"`
		}
		if err := json.Unmarshal(sampleResp.Body, &payload); err != nil {
			return provider.InvalidResponseError(p.mod(), "mgstage: sampleRespons.json 无法解析")
		}
		if payload.URL != "" {
			value := strings.Split(payload.URL, ".ism/")[0] + ".mp4"
			previewVideo = strPtr(value)
		}
	}

	m.DVDID = strPtr(dvdid)
	m.URL = strPtr(url)
	m.Title = strPtr(title)
	m.Cover = strPtr(cover)
	m.Actress = actress
	m.Producer = strPtr(producer)
	m.PublishDate = strPtr(publishDate)
	m.Genre = genre
	m.Plot = strPtr(plot)
	m.PreviewPics = previewPics
	m.Uncensored = boolPtr(false)
	if duration != nil {
		m.Duration = duration
	}
	if serial != nil {
		m.Serial = serial
	}
	if score != nil {
		m.Score = score
	}
	if previewVideo != nil {
		m.PreviewVideo = previewVideo
	}
	return nil
}
