package sites

import (
	"context"
	"regexp"
	"strings"

	"github.com/PuerkitoBio/goquery"

	"javsp-go/internal/provider"
)

const (
	// PrestigeModule mirrors Python __name__ for error/event messages.
	PrestigeModule = "javsp.web.prestige"
	prestigeBase   = "https://www.prestige-av.com"
)

var (
	prestigeCookies = map[string]string{"__age_auth__": "true"}
	digitsRE        = regexp.MustCompile(`\d+`)
)

// Prestige implements vendor/JavSP/javsp/web/prestige.py.
type Prestige struct {
	deps provider.Deps
}

// NewPrestige builds the prestige provider.
func NewPrestige(deps provider.Deps) *Prestige { return &Prestige{deps: deps} }

// Name implements provider.Provider.
func (p *Prestige) Name() string { return "prestige" }

// Site implements provider.Provider.
func (p *Prestige) Site() string { return "prestige" }

// SupportsCopy mirrors _COPY_CAPABLE_BUILT_INS containing prestige.
func (p *Prestige) SupportsCopy() bool { return true }

// Parse mirrors prestige.parse_data.
func (p *Prestige) Parse(ctx context.Context, movie *provider.MovieInfo) error {
	if movie == nil {
		return provider.InvalidResponseError(PrestigeModule, "movie is nil")
	}
	dvdid := "None"
	if movie.DVDID != nil {
		dvdid = *movie.DVDID
	}
	urlValue := prestigeBase + "/goods/goods_detail.php?sku=" + dvdid
	resp, err := requestGet(ctx, p.deps, urlValue, prestigeCookies, nil)
	if err != nil {
		return err
	}
	if resp.StatusCode == 500 {
		// 500 means prestige has no record for this sku, not a network failure.
		return provider.NotFoundError(PrestigeModule, dvdid)
	}
	if resp.StatusCode == 403 {
		return provider.BlockedError(PrestigeModule, "prestige不允许从当前IP所在地区访问，请尝试更换为日本地区代理")
	}
	if err := detectChallenge(PrestigeModule, resp); err != nil {
		return err
	}
	if err := resp.RaiseForStatus(); err != nil {
		return err
	}
	doc, err := parseResponseHTML(PrestigeModule, resp)
	if err != nil {
		return err
	}
	root := doc.Selection
	sections := findClassExact(root, "section", "px-4 mb-4 md:px-8 md:mb-16")
	if sections.Length() == 0 {
		return provider.NotFoundError(PrestigeModule, dvdid)
	}
	container := sections.First()

	// title = container.xpath("h1/span")[0].tail.strip()
	h1 := container.ChildrenFiltered("h1").First()
	if h1.Length() == 0 {
		return provider.InvalidResponseError(PrestigeModule, "IndexError: missing h1/span")
	}
	span := h1.ChildrenFiltered("span").First()
	if span.Length() == 0 {
		return provider.InvalidResponseError(PrestigeModule, "IndexError: missing h1/span")
	}
	tail, ok := tailText(span)
	if !ok {
		return provider.InvalidResponseError(PrestigeModule, "AttributeError: missing title tail")
	}
	title := strings.TrimSpace(tail)

	// cover = //div[@class='c-ratio-image mr-8']/picture/source/img/@src [0]
	coverNodes := findClassExact(root, "div", "c-ratio-image mr-8")
	coverSrc, ok := firstPictureSourceImgSrc(coverNodes.ChildrenFiltered("picture"))
	if !ok {
		return provider.InvalidResponseError(PrestigeModule, "IndexError: missing cover")
	}
	cover := strings.Split(coverSrc, "?")[0]

	// actress = //p[text()='出演者：']/following-sibling::div/p/a/text()
	actress := make([]string, 0)
	if performerLabel := findFirstByDirectText(root, "p", "出演者："); performerLabel.Length() > 0 {
		anchors := performerLabel.NextAllFiltered("div").ChildrenFiltered("p").ChildrenFiltered("a")
		for _, text := range selectionDirectTextNodes(anchors) {
			name := strings.TrimSpace(text)
			name = strings.ReplaceAll(name, " ", "")
			actress = append(actress, name)
		}
	}

	// duration_str = //p[text()='収録時間：'][0].getnext().text_content()
	durationLabel := findFirstByDirectText(root, "p", "収録時間：")
	if durationLabel.Length() == 0 {
		return provider.InvalidResponseError(PrestigeModule, "IndexError: missing duration")
	}
	durationNext := durationLabel.Next()
	if durationNext.Length() == 0 {
		return provider.InvalidResponseError(PrestigeModule, "AttributeError: missing duration sibling")
	}
	durationStr := elementTextContent(durationNext)
	var duration *string
	if match := digitsRE.FindString(durationStr); match != "" {
		duration = provider.StrPtr(match)
	}

	// date_url = //p[text()='発売日：']/following-sibling::div/a/@href [0]
	dateLabel := findFirstByDirectText(root, "p", "発売日：")
	if dateLabel.Length() == 0 {
		return provider.InvalidResponseError(PrestigeModule, "IndexError: missing publish date")
	}
	dateHref := elementAttrOr(dateLabel.NextAllFiltered("div").ChildrenFiltered("a").First(), "href")
	if dateHref == "" {
		return provider.InvalidResponseError(PrestigeModule, "IndexError: missing publish date href")
	}
	publishDate := dateHref
	if index := strings.LastIndex(dateHref, "?date="); index >= 0 {
		publishDate = dateHref[index+len("?date="):]
	}

	// producer = //p[text()='メーカー：']/following-sibling::div/a/text() [0].strip()
	producerLabel := findFirstByDirectText(root, "p", "メーカー：")
	if producerLabel.Length() == 0 {
		return provider.InvalidResponseError(PrestigeModule, "IndexError: missing producer")
	}
	producerText, ok := firstDirectText(producerLabel.NextAllFiltered("div").ChildrenFiltered("a").First())
	if !ok {
		return provider.InvalidResponseError(PrestigeModule, "IndexError: missing producer text")
	}
	producer := strings.TrimSpace(producerText)

	// dvdid = //p[text()='品番：']/following-sibling::div/p/text() [0]
	skuLabel := findFirstByDirectText(root, "p", "品番：")
	if skuLabel.Length() == 0 {
		return provider.InvalidResponseError(PrestigeModule, "IndexError: missing sku")
	}
	skuValue, ok := firstDirectText(skuLabel.NextAllFiltered("div").ChildrenFiltered("p").First())
	if !ok {
		return provider.InvalidResponseError(PrestigeModule, "IndexError: missing sku text")
	}

	// genre = [tag.text.strip() for tag in //p[text()='ジャンル：']/following-sibling::div/a]
	genre := make([]string, 0)
	if genreLabel := findFirstByDirectText(root, "p", "ジャンル："); genreLabel.Length() > 0 {
		genreLabel.NextAllFiltered("div").ChildrenFiltered("a").Each(func(_ int, tag *goquery.Selection) {
			genre = append(genre, strings.TrimSpace(tag.Text()))
		})
	}

	// serial = //p[text()='レーベル：']/following-sibling::div/a/text() [0].strip()
	serialLabel := findFirstByDirectText(root, "p", "レーベル：")
	if serialLabel.Length() == 0 {
		return provider.InvalidResponseError(PrestigeModule, "IndexError: missing serial")
	}
	serialText, ok := firstDirectText(serialLabel.NextAllFiltered("div").ChildrenFiltered("a").First())
	if !ok {
		return provider.InvalidResponseError(PrestigeModule, "IndexError: missing serial text")
	}
	serial := strings.TrimSpace(serialText)

	// plot = //h2[text()='商品紹介']/following-sibling::div/p [0].text.strip()
	plotHeading := findFirstByDirectText(root, "h2", "商品紹介")
	if plotHeading.Length() == 0 {
		return provider.InvalidResponseError(PrestigeModule, "IndexError: missing plot")
	}
	plotText, ok := firstDirectText(plotHeading.NextAllFiltered("div").ChildrenFiltered("p").First())
	if !ok {
		return provider.InvalidResponseError(PrestigeModule, "AttributeError: missing plot text")
	}
	plot := strings.TrimSpace(plotText)

	// preview_pics = //h2[text()='サンプル画像']/following-sibling::div/div/picture/source/img/@src
	previewPics := make([]string, 0)
	root.Find("h2").FilterFunction(func(_ int, selection *goquery.Selection) bool {
		for _, node := range directTexts(selection) {
			if node == "サンプル画像" {
				return true
			}
		}
		return false
	}).Each(func(_ int, heading *goquery.Selection) {
		pictures := heading.NextAllFiltered("div").ChildrenFiltered("div").ChildrenFiltered("picture")
		pictures.Each(func(_ int, picture *goquery.Selection) {
			for _, src := range pictureSourceImgSrcs(picture) {
				previewPics = append(previewPics, strings.Split(src, "?")[0])
			}
		})
	})

	movie.URL = provider.StrPtr(urlValue)
	movie.DVDID = provider.StrPtr(skuValue)
	movie.Title = provider.StrPtr(title)
	movie.Cover = provider.StrPtr(cover)
	movie.Actress = actress
	movie.PublishDate = provider.StrPtr(publishDate)
	movie.Producer = provider.StrPtr(producer)
	movie.Genre = genre
	movie.Serial = provider.StrPtr(serial)
	movie.Plot = provider.StrPtr(plot)
	movie.PreviewPics = previewPics
	movie.Duration = duration
	movie.Uncensored = provider.BoolPtr(false)
	return nil
}

func elementAttrOr(selection *goquery.Selection, name string) string {
	if selection == nil || selection.Length() == 0 {
		return ""
	}
	value, _ := selection.Attr(name)
	return value
}

// firstPictureSourceImgSrc handles `picture/source/img/@src` in both lxml
// (libxml2 keeps img inside source) and x/net/html (source is a void element so
// img becomes the next sibling inside picture).
func firstPictureSourceImgSrc(pictures *goquery.Selection) (string, bool) {
	if pictures == nil || pictures.Length() == 0 {
		return "", false
	}
	srcs := pictureSourceImgSrcs(pictures.First())
	if len(srcs) == 0 {
		return "", false
	}
	return srcs[0], true
}

func pictureSourceImgSrcs(picture *goquery.Selection) []string {
	if picture == nil || picture.Length() == 0 {
		return nil
	}
	var out []string
	picture.ChildrenFiltered("source").Each(func(_ int, source *goquery.Selection) {
		source.ChildrenFiltered("img").Each(func(_ int, img *goquery.Selection) {
			if src, ok := img.Attr("src"); ok {
				out = append(out, src)
			}
		})
	})
	if len(out) > 0 {
		return out
	}
	picture.ChildrenFiltered("img").Each(func(_ int, img *goquery.Selection) {
		if src, ok := img.Attr("src"); ok {
			out = append(out, src)
		}
	})
	return out
}
