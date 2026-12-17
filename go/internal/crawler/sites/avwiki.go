package sites

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	xhtml "golang.org/x/net/html"

	"javsp-go/internal/provider"
)

const avwikiBaseURL = "https://av-wiki.net"

type avwikiProvider struct {
	providerBase
	baseURL string
}

func newAvwiki(deps provider.Deps) (provider.Provider, error) {
	return &avwikiProvider{providerBase: providerBase{name: "avwiki", deps: deps}, baseURL: avwikiBaseURL}, nil
}

func (p *avwikiProvider) Parse(ctx context.Context, m *provider.MovieInfo) error {
	url := p.baseURL + "/" + m.GetDVDID()
	m.URL = strPtr(url)
	client, err := p.newClient()
	if err != nil {
		return err
	}
	resp, err := p.get(ctx, client, url, crawlkitRequestOptions())
	if err != nil {
		return err
	}
	if resp.StatusCode == 404 {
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

	// cover: srcset picks the widest candidate; malformed srcset falls back to src.
	for _, header := range descendants(root, func(n *xhtml.Node) bool { return isElement(n, "header") }) {
		for _, div := range directChildElements(header, "div") {
			for _, a := range directChildElements(div, "a") {
				if attr(a, "class") != "image-link-border" {
					continue
				}
				found := false
				if img := firstDirectChild(a, "img"); img != nil {
					m.Cover = avwikiCover(img)
					found = true
				}
				if found {
					break
				}
			}
		}
	}

	body := firstDesc(root, func(n *xhtml.Node) bool {
		return isElement(n, "section") && attr(n, "class") == "article-body"
	})
	if body == nil {
		return provider.InvalidResponseError(p.mod(), "avwiki: 页面缺少 article-body 区域")
	}
	var titleText string
	titleFound := false
	for _, div := range directChildElements(body, "div") {
		for _, pTag := range directChildElements(div, "p") {
			if texts := directTextNodes(pTag); len(texts) > 0 {
				titleText = texts[0]
				titleFound = true
				break
			}
		}
		if titleFound {
			break
		}
	}
	if !titleFound {
		return provider.InvalidResponseError(p.mod(), "avwiki: 页面缺少标题")
	}
	title := strings.ReplaceAll(titleText, "【"+m.GetDVDID()+"】", "")

	var info *xhtml.Node
	for _, dl := range directChildElements(body, "dl") {
		if attr(dl, "class") == "dltable" {
			info = dl
			break
		}
	}
	if info == nil {
		return provider.InvalidResponseError(p.mod(), "avwiki: 页面缺少 dl.dltable")
	}
	var dtTexts []string
	for _, dt := range directChildElements(info, "dt") {
		dtTexts = append(dtTexts, directTextNodes(dt)...)
	}
	ddTags := directChildElements(info, "dd")
	data := map[string]any{}
	for index := 0; index < len(dtTexts) && index < len(ddTags); index++ {
		dtText := strings.TrimSpace(dtTexts[index])
		dd := ddTags[index]
		aLinks := directChildElements(dd, "a")
		var ddValue any
		if len(aLinks) == 0 {
			ddValue = strings.TrimSpace(leadingText(dd))
		} else {
			values := make([]string, 0, len(aLinks))
			for _, link := range aLinks {
				values = append(values, strings.TrimSpace(leadingText(link)))
			}
			if dtText != "AV女優名" {
				ddValue = values[0]
			} else {
				ddValue = values
			}
		}
		data[dtText] = ddValue
	}

	setString := func(key string, target **string) {
		value, ok := data[key]
		if !ok || value == nil {
			*target = nil
			return
		}
		if text, ok := value.(string); ok {
			*target = strPtr(text)
			return
		}
		*target = nil
	}
	setString("メーカー", &m.Producer)
	setString("メーカー品番", &m.DVDID)
	setString("シリーズ", &m.Serial)
	setString("配信開始日", &m.PublishDate)
	if value, ok := data["AV女優名"]; ok && value != nil {
		switch typed := value.(type) {
		case []string:
			m.Actress = typed
		case string:
			m.Actress = []string{typed}
		}
	} else {
		m.Actress = nil
	}
	m.Title = strPtr(title)
	m.Uncensored = boolPtr(false)
	return nil
}

// avwikiCover mirrors the try/except srcset extraction in avwiki.py.
func avwikiCover(img *xhtml.Node) *string {
	if srcset, ok := attrOK(img, "srcset"); ok {
		if cover, parsed := avwikiMaxSrcset(srcset); parsed {
			return &cover
		}
	}
	if src, ok := attrOK(img, "src"); ok {
		return &src
	}
	return nil
}

func avwikiMaxSrcset(srcset string) (string, bool) {
	parts := strings.Split(srcset, ", ")
	widths := map[int]string{}
	for _, item := range parts {
		fields := strings.Fields(item)
		if len(fields) != 2 {
			return "", false
		}
		widthText := strings.TrimRight(fields[1], "w")
		width, err := strconv.Atoi(widthText)
		if err != nil {
			return "", false
		}
		widths[width] = fields[0]
	}
	if len(widths) == 0 {
		return "", false
	}
	maxWidth := -1
	maxURL := ""
	for width, value := range widths {
		if width > maxWidth {
			maxWidth = width
			maxURL = value
		}
	}
	if maxURL == "" {
		return "", false
	}
	return maxURL, true
}

var _ = fmt.Sprintf
