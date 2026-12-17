package sites

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"golang.org/x/net/html"

	"javsp-go/internal/provider"
)

const (
	// FC2Module mirrors Python __name__ for error/event messages.
	FC2Module  = "javsp.web.fc2"
	fc2BaseURL = "https://adult.contents.fc2.com"
)

var (
	fc2IDRE      = regexp.MustCompile(`(?i)^FC2[-_ ]*(?:PPV[-_ ]*)?([0-9]{5,7})$`)
	fc2DateRE    = regexp.MustCompile(`\d{4}[/-]\d{2}[/-]\d{2}`)
	fc2StarRE    = regexp.MustCompile(`items_article_Star([0-5])\b`)
	fc2Container = "items_article_left"
)

// FC2 implements vendor/JavSP/javsp/web/fc2.py.
type FC2 struct {
	deps provider.Deps
}

// NewFC2 builds the fc2 provider.
func NewFC2(deps provider.Deps) *FC2 { return &FC2{deps: deps} }

// Name implements provider.Provider.
func (c *FC2) Name() string { return "fc2" }

// Site implements provider.Provider.
func (c *FC2) Site() string { return "fc2" }

// SupportsCopy mirrors _COPY_CAPABLE_BUILT_INS (fc2 has no plot parser).
func (c *FC2) SupportsCopy() bool { return false }

func (c *FC2) hardworking() bool {
	return c.deps.Config != nil && c.deps.Config.Crawler.Hardworking
}

func (c *FC2) debugf(format string, args ...any) {
	if c.deps.Logf != nil {
		c.deps.Logf(format, args...)
	}
}

// ParseFC2ID mirrors re.fullmatch(r'FC2[-_ ]*(?:PPV[-_ ]*)?([0-9]{5,7})', dvdid.strip(), re.I).
func ParseFC2ID(dvdid string) (string, bool) {
	match := fc2IDRE.FindStringSubmatch(strings.TrimSpace(dvdid))
	if match == nil {
		return "", false
	}
	return match[1], true
}

// Parse mirrors fc2.parse_data.
func (c *FC2) Parse(ctx context.Context, movie *provider.MovieInfo) error {
	if movie == nil {
		return provider.InvalidResponseError(FC2Module, "movie is nil")
	}
	if movie.DVDID == nil {
		return provider.InvalidResponseError(FC2Module, "'NoneType' object has no attribute 'strip'")
	}
	originalDVDID := *movie.DVDID
	fc2ID, ok := ParseFC2ID(originalDVDID)
	if !ok {
		return provider.InvalidResponseError(FC2Module, "Invalid FC2 number: "+originalDVDID)
	}
	urlValue := fc2BaseURL + "/article/" + fc2ID + "/"
	resp, err := requestGet(ctx, c.deps, urlValue, nil, nil)
	if err != nil {
		return err
	}
	finalURL, err := url.Parse(resp.URL)
	if err != nil {
		return provider.InvalidResponseError(FC2Module, err.Error())
	}
	finalHost := strings.ToLower(finalURL.Hostname())
	if resp.StatusCode == 404 {
		return provider.NotFoundError(FC2Module, originalDVDID)
	}
	if resp.StatusCode == 401 || resp.StatusCode == 403 || resp.StatusCode == 429 || finalHost == "id.fc2.com" {
		return provider.BlockedError(FC2Module, "FC2 拒绝请求，请检查访问地区及登录状态")
	}
	if err := detectChallenge(FC2Module, resp); err != nil {
		return err
	}
	if err := resp.RaiseForStatus(); err != nil {
		return err
	}
	doc, err := parseResponseHTML(FC2Module, resp)
	if err != nil {
		return err
	}
	root := doc.Selection

	// FC2 returns HTTP 200 notice pages for removed items; title text varies by language.
	pageTitle := ""
	if title := doc.Find("head title").First(); title.Length() > 0 {
		pageTitle = title.Text()
	}
	if strings.Contains(pageTitle, "找不到您要找的商品") || strings.Contains(pageTitle, "お探しの商品が見つかりませんでした") {
		return provider.NotFoundError(FC2Module, originalDVDID)
	}

	container, err := fc2DetailContainer(root, originalDVDID)
	if err != nil {
		return err
	}

	productSel := findAttrExact(root, "meta", "property", "og:url").First()
	product, productOK := productSel.Attr("content")
	if !productOK || product == "" {
		return provider.WebsiteError(FC2Module, "FC2: 详情页缺少商品地址，无法确认商品号")
	}
	actual, err := url.Parse(product)
	if err != nil {
		return provider.NotFoundError(FC2Module, originalDVDID)
	}
	baseParsed, _ := url.Parse(fc2BaseURL)
	siteHost := strings.ToLower(baseParsed.Hostname())
	expectedPath := "/article/" + fc2ID
	if strings.ToLower(actual.Hostname()) != siteHost ||
		finalHost != siteHost ||
		strings.TrimRight(actual.Path, "/") != expectedPath ||
		strings.TrimRight(finalURL.Path, "/") != expectedPath {
		return provider.NotFoundError(FC2Module, originalDVDID)
	}

	// FC2 inserts anti-scraping artefacts into the title; concatenate the h3 text nodes.
	var titleParts []string
	findClassToken(container, "div", "items_article_headerInfo").ChildrenFiltered("h3").Each(func(_ int, h3 *goquery.Selection) {
		titleParts = append(titleParts, directTexts(h3)...)
	})
	title := strings.TrimSpace(strings.Join(titleParts, ""))
	if title == "" {
		return provider.WebsiteError(FC2Module, "fc2: 页面缺少影片标题，无法确认有效资料")
	}

	thumbTag := findClassToken(container, "div", "items_article_MainitemThumb").First()
	if thumbTag.Length() == 0 {
		thumbTag = container
	}
	thumbSrc := ""
	if img := thumbTag.ChildrenFiltered("span").ChildrenFiltered("img").First(); img.Length() > 0 {
		if src, ok := img.Attr("src"); ok {
			thumbSrc = src
		}
	}
	thumbPic := artworkURLString(thumbSrc, resp.URL)
	var originalCover *string
	if meta := findAttrExact(root, "meta", "property", "og:image").First(); meta.Length() > 0 {
		if content, ok := meta.Attr("content"); ok {
			originalCover = artworkURLString(content, resp.URL)
		}
	}
	durationStr := ""
	if p := thumbTag.ChildrenFiltered("span").ChildrenFiltered("p").FilterFunction(func(_ int, selection *goquery.Selection) bool {
		return hasClassToken(selection, "items_article_info")
	}).First(); p.Length() > 0 {
		if text, ok := firstDirectText(p); ok {
			durationStr = text
		}
	}

	var producer *string
	container.Find("li").EachWithBreak(func(_ int, li *goquery.Selection) bool {
		text, ok := firstDirectText(li)
		if !ok || normalizeSpace(text) != "by" {
			return true
		}
		anchor := li.ChildrenFiltered("a").First()
		if value, ok := firstDirectText(anchor); ok {
			producer = &value
			return false
		}
		return true
	})

	genre := make([]string, 0)
	root.Find("a").FilterFunction(func(_ int, selection *goquery.Selection) bool {
		return classExact(selection, "tag tagTag")
	}).Each(func(_ int, anchor *goquery.Selection) {
		genre = append(genre, directTexts(anchor)...)
	})

	dateParts := []string{}
	findAnyClassToken(container, "items_article_Releasedate").Each(func(_ int, element *goquery.Selection) {
		collectDescendantTextNodes(element, &dateParts)
	})
	dateStr := strings.Join(dateParts, " ")
	var publishDate *string
	if match := fc2DateRE.FindString(dateStr); match != "" {
		value := strings.ReplaceAll(match, "/", "-")
		publishDate = &value
	}

	previewHrefs := selectionAttrValues(
		findAttrExact(container, "ul", "data-feed", "sample-images").
			ChildrenFiltered("li").
			ChildrenFiltered("a"),
		"href",
	)
	previewPics := artworkURLs(previewHrefs, resp.URL)

	if c.hardworking() {
		score, found, err := c.getMovieScore(ctx, fc2ID)
		if err != nil {
			if isContextError(ctx, err) {
				return ctx.Err()
			}
			c.debugf("FC2 可选评分获取失败: %v", err)
		} else if found && score != 0 {
			movie.Score = provider.StrPtr(fmt.Sprintf("%.2f", score))
		}

		if frameSrc := fc2IframeSrc(container); frameSrc != "" {
			key := frameSrc
			if index := strings.LastIndex(frameSrc, "="); index >= 0 {
				key = frameSrc[index+1:]
			}
			apiURL := fc2BaseURL + "/api/v2/videos/" + fc2ID + "/sample?key=" + key
			apiResp, err := requestGet(ctx, c.deps, apiURL, nil, nil)
			if err != nil {
				if isContextError(ctx, err) {
					return ctx.Err()
				}
				c.debugf("FC2 可选预览视频获取失败: %v", err)
			} else if err := apiResp.RaiseForStatus(); err != nil {
				if isContextError(ctx, err) {
					return ctx.Err()
				}
				c.debugf("FC2 可选预览视频获取失败: %v", err)
			} else {
				parsed, err := parseJSONAny(apiResp.Body)
				if err != nil {
					c.debugf("FC2 可选预览视频获取失败: %v", err)
				} else if object, ok := asJSONObject(parsed); ok {
					pathValue, exists := object["path"]
					switch {
					case !exists || pathValue == nil:
						movie.PreviewVideo = nil
					case isString(pathValue):
						movie.PreviewVideo = provider.StrPtr(pathValue.(string))
					default:
						movie.PreviewVideo = provider.StrPtr(fmt.Sprint(pathValue))
					}
				}
			}
		}
	} else {
		scoreAttr := ""
		findClassToken(container, "a", "items_article_Stars").EachWithBreak(func(_ int, anchor *goquery.Selection) bool {
			span := anchor.ChildrenFiltered("p").ChildrenFiltered("span").First()
			if span.Length() == 0 {
				return true
			}
			if attr, ok := span.Attr("class"); ok {
				scoreAttr = attr
				return false
			}
			return true
		})
		if match := fc2StarRE.FindStringSubmatch(scoreAttr); match != nil {
			stars, _ := strconv.Atoi(match[1])
			movie.Score = provider.StrPtr(fmt.Sprintf("%.2f", float64(stars*2)))
		}
	}

	movie.DVDID = provider.StrPtr("FC2-" + fc2ID)
	movie.URL = provider.StrPtr(urlValue)
	movie.Title = provider.StrPtr(title)
	movie.Genre = genre
	movie.Producer = producer
	if durationStr != "" {
		if minutes, err := strftimeToMinutes(durationStr); err == nil {
			movie.Duration = provider.StrPtr(strconv.Itoa(minutes))
		} else {
			c.debugf("FC2 时长格式无法解析: %s", durationStr)
		}
	}
	movie.PublishDate = publishDate
	movie.PreviewPics = previewPics
	movie.BigCover = originalCover
	var cover *string
	if thumbPic != nil && *thumbPic != "" {
		cover = thumbPic
	} else if originalCover != nil && *originalCover != "" {
		cover = originalCover
	} else if len(previewPics) > 0 {
		cover = provider.StrPtr(previewPics[0])
	}
	movie.Cover = cover
	return nil
}

func isString(value any) bool {
	_, ok := value.(string)
	return ok
}

func fc2DetailContainer(root *goquery.Selection, avid string) (*goquery.Selection, error) {
	containers := findClassToken(root, "div", fc2Container)
	if containers.Length() > 0 {
		return containers.First(), nil
	}
	text := strings.ToLower(root.Text())
	for _, token := range []string{"just a moment", "verify you are human", "captcha", "access denied"} {
		if strings.Contains(text, token) {
			return nil, provider.BlockedError(FC2Module, "fc2: 站点返回验证页，请检查代理出口及登录状态")
		}
	}
	for _, token := range []string{"ページが見つかりません", "商品は見つかりません", "影片不存在", "video not found"} {
		if strings.Contains(text, token) {
			// parsing.detail_container raises MovieNotFoundError(site, avid)
			// with site='fc2' (the short name, not __name__), so the message
			// prefix is "fc2:" rather than "javsp.web.fc2:".
			return nil, provider.NotFoundError("fc2", avid)
		}
	}
	return nil, provider.WebsiteError(FC2Module, "fc2: 页面缺少影片信息区域，可能是页面结构变化或返回了异常页")
}

func findAnyClassToken(root *goquery.Selection, token string) *goquery.Selection {
	return root.Find("*").FilterFunction(func(_ int, selection *goquery.Selection) bool {
		return hasClassToken(selection, token)
	})
}

func collectDescendantTextNodes(selection *goquery.Selection, out *[]string) {
	if selection == nil || selection.Length() == 0 {
		return
	}
	node := selection.Get(0)
	collectTextNodesFromNode(node, out)
}

func collectTextNodesFromNode(node *html.Node, out *[]string) {
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		switch child.Type {
		case html.TextNode:
			*out = append(*out, child.Data)
		case html.ElementNode:
			collectTextNodesFromNode(child, out)
		}
	}
}

func allDescendantTexts(selection *goquery.Selection) string {
	parts := []string{}
	selection.Each(func(_ int, item *goquery.Selection) {
		collectDescendantTextNodes(item, &parts)
	})
	return strings.Join(parts, "")
}

func pyIsDigit(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if !(r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

// getMovieScore mirrors fc2.get_movie_score.
func (c *FC2) getMovieScore(ctx context.Context, fc2ID string) (float64, bool, error) {
	reviewURL := fc2BaseURL + "/article/" + fc2ID + "/review"
	resp, err := requestGet(ctx, c.deps, reviewURL, nil, nil)
	if err != nil {
		return 0, false, err
	}
	if err := resp.RaiseForStatus(); err != nil {
		return 0, false, err
	}
	doc, err := parseResponseHTML(FC2Module, resp)
	if err != nil {
		return 0, false, err
	}
	reviews := map[int]int{}
	findClassExact(doc.Selection, "ul", "items_comment_headerReviewInArea").
		ChildrenFiltered("li").
		Each(func(_ int, tag *goquery.Selection) {
			scoreText := ""
			if span := tag.ChildrenFiltered("div").ChildrenFiltered("span").First(); span.Length() > 0 {
				if text, ok := firstDirectText(span); ok {
					scoreText = text
				}
			}
			voteText := allDescendantTexts(tag.ChildrenFiltered("span"))
			if !pyIsDigit(scoreText) || !pyIsDigit(voteText) {
				return
			}
			score, scoreErr := parsePythonInt(scoreText)
			vote, voteErr := parsePythonInt(voteText)
			if scoreErr != nil || voteErr != nil || score < 0 || vote < 0 {
				return
			}
			reviews[score] = vote
		})
	totalVotes := 0
	for _, vote := range reviews {
		totalVotes += vote
	}
	if totalVotes < 2 {
		return 0, false, nil
	}
	summary := 0
	for score, vote := range reviews {
		summary += score * vote
	}
	return float64(summary) / float64(totalVotes) * 2, true, nil
}

func fc2IframeSrc(container *goquery.Selection) string {
	sections := findClassToken(container, "section", "items_article_Contents")
	iframe := sections.ChildrenFiltered("iframe").First()
	if iframe.Length() == 0 {
		return ""
	}
	src, _ := iframe.Attr("src")
	return src
}
