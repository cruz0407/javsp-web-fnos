package discovery

import (
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"strings"

	"golang.org/x/net/html"
)

// WebCatalog ports discovery.WebCatalog: the JavDB online catalog used by
// subscription film/actor refresh, actor search and actor subscription
// creation (G5). fetch mirrors fetch_html (the shared discovery.Client).
type WebCatalog struct {
	Fetch     func(rawURL string) (string, error)
	AliasFile string // vendor/JavSP/data/actress_alias.json
}

// NewWebCatalog builds the catalog over the shared fetcher.
func NewWebCatalog(fetch func(string) (string, error), aliasFile string) *WebCatalog {
	return &WebCatalog{Fetch: fetch, AliasFile: aliasFile}
}

// ErrAmbiguousActor mirrors the ValueError raised when an alias points at
// more than one canonical actress (HTTP 422, not 502).
var ErrAmbiguousActor = errors.New("这个别名指向多人，请搜索各自的演员名或输入 JavDB 演员链接")

// searchQuery mirrors urlencode({'q': value, 'f': kind, 'locale': locale}) in
// dict insertion order (q, f, locale), quote_plus escaping.
func searchQuery(value, kind, locale string) string {
	return "q=" + url.QueryEscape(value) + "&f=" + url.QueryEscape(kind) + "&locale=" + locale
}

// search mirrors WebCatalog._search: the result page must carry the
// section-title h2 or the fetch is not a search result page.
func (c *WebCatalog) search(value, kind string) (*html.Node, error) {
	rawURL := JavDB + "/search?" + searchQuery(value, kind, "en")
	content, err := c.Fetch(rawURL)
	if err != nil {
		return nil, err
	}
	doc, err := parseDocument(content)
	if err != nil {
		return nil, err
	}
	sectionTitle := firstDescendant(doc, func(n *html.Node) bool {
		return strings.EqualFold(n.Data, "h2") && hasClass(n, "section-title")
	})
	if sectionTitle == nil {
		return nil, NewSourceError("JavDB 未返回搜索结果页面", 0, "")
	}
	return doc, nil
}

// Film mirrors WebCatalog.film: FC2 article detail, JavDB search exact-code
// match, then the javdatabase detail fallback; a search failure is only
// re-raised when the fallback found nothing.
func (c *WebCatalog) Film(code string) ([]map[string]any, error) {
	if strings.HasPrefix(code, "FC2-") {
		detailURL := FC2 + "/article/" + code[len("FC2-"):] + "/"
		return c.filmDetail(code, detailURL, "fc2")
	}
	var searchErr error
	rows, err := c.searchMovies(code)
	if err != nil {
		searchErr = err
	} else {
		matching := []map[string]any{}
		for _, row := range rows {
			if row["code"] == code {
				matching = append(matching, row)
			}
		}
		if len(matching) > 0 {
			return matching, nil
		}
	}
	fallback, fallbackErr := c.filmDetail(code, JavDatabase+"/movies/"+strings.ToLower(code)+"/", "javdatabase")
	if fallbackErr != nil {
		return nil, fallbackErr
	}
	if len(fallback) == 0 && searchErr != nil {
		return nil, searchErr
	}
	return fallback, nil
}

func (c *WebCatalog) searchMovies(code string) ([]map[string]any, error) {
	doc, err := c.search(code, "all")
	if err != nil {
		return nil, err
	}
	return javdbMoviesFromDoc(doc, false)
}

// metaProperty mirrors normalize-space(//meta[@property=$property]/@content).
func metaProperty(doc *html.Node, property string) string {
	node := firstDescendant(doc, func(n *html.Node) bool {
		return strings.EqualFold(n.Data, "meta") && nodeAttr(n, "property") == property
	})
	if node == nil {
		return ""
	}
	return normalizeSpace(nodeAttr(node, "content"))
}

// filmDetail mirrors WebCatalog._film_detail: canonical URL + code identity +
// title must agree with the subscription code, else the detail is rejected.
func (c *WebCatalog) filmDetail(code, detailURL, source string) ([]map[string]any, error) {
	content, err := c.Fetch(detailURL)
	if err != nil {
		if sourceErr := sourceErrorOf(err); sourceErr != nil && sourceErr.Status == 404 {
			return []map[string]any{}, nil
		}
		return nil, err
	}
	doc, err := parseDocument(content)
	if err != nil {
		return nil, err
	}
	var canonical, title, imageDomain string
	validCode := true
	if source == "fc2" {
		canonical = metaProperty(doc, "og:url")
		title = metaProperty(doc, "og:title")
		imageDomain = "fc2.com"
	} else {
		canonicalNode := firstDescendant(doc, func(n *html.Node) bool {
			return strings.EqualFold(n.Data, "link") && nodeAttr(n, "rel") == "canonical"
		})
		if canonicalNode != nil {
			canonical = normalizeSpace(nodeAttr(canonicalNode, "href"))
		}
		if h1 := firstDescendant(doc, tagIs("h1")); h1 != nil {
			title = normalizedText(h1)
		}
		imageDomain = "dmm.co.jp"
		normalized, ok := NormalizeCode(metaProperty(doc, "og:title"))
		validCode = ok && normalized == code
	}
	if canonical != detailURL || !validCode || title == "" {
		hostname := detailURL
		if parsed, parseErr := url.Parse(detailURL); parseErr == nil {
			hostname = parsed.Hostname()
		}
		return nil, NewSourceError(hostname+" 未返回与订阅番号一致的作品详情", 0, "")
	}
	return []map[string]any{{
		"code": code, "title": title, "source": source, "source_url": detailURL,
		"released_at": "",
		"cover":       SafeURL(detailURL, metaProperty(doc, "og:image"), []string{imageDomain}),
	}}, nil
}

// aliasGroups reads the actress alias registry (primary -> aliases).
func (c *WebCatalog) aliasGroups() map[string][]string {
	data, err := os.ReadFile(c.AliasFile)
	if err != nil {
		return map[string][]string{}
	}
	var raw map[string][]string
	if err := json.Unmarshal(data, &raw); err != nil {
		return map[string][]string{}
	}
	return raw
}

// Actors mirrors WebCatalog.actors: alias canonicalization (ambiguous aliases
// are a ValueError), then one actor search per candidate name, deduped by id.
func (c *WebCatalog) Actors(query string) ([]map[string]any, error) {
	query = NormalizeActorName(query)
	if query == "" {
		return []map[string]any{}, nil
	}
	groups := c.aliasGroups()
	canonical := []string{}
	for name, aliases := range groups {
		if query == NormalizeActorName(name) {
			canonical = append(canonical, name)
			continue
		}
		for _, alias := range aliases {
			if query == NormalizeActorName(alias) {
				canonical = append(canonical, name)
				break
			}
		}
	}
	if len(canonical) > 1 {
		return nil, ErrAmbiguousActor
	}
	names := []string{}
	if len(canonical) == 1 {
		if normalized := NormalizeActorName(canonical[0]); normalized != "" {
			names = append(names, normalized)
		}
	}
	if query != "" {
		names = append(names, query)
	}
	names = dedupeNames(names)
	items := []map[string]any{}
	seen := map[string]bool{}
	for _, name := range names {
		rawURL := JavDB + "/search?" + searchQuery(name, "actor", "zh")
		content, err := c.Fetch(rawURL)
		if err != nil {
			return nil, err
		}
		parsed, err := ParseJavDBActors(content)
		if err != nil {
			return nil, err
		}
		for _, item := range parsed {
			id, _ := item["id"].(string)
			if seen[id] {
				continue
			}
			seen[id] = true
			items = append(items, item)
		}
	}
	return items, nil
}

func dedupeNames(names []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(names))
	for _, name := range names {
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// ActorDetail mirrors WebCatalog.actor: resolve the actor identity from the
// actor page (locale=zh&vst=1) and return it together with the movie rows.
func (c *WebCatalog) ActorDetail(actorID string) (map[string]any, []map[string]any, error) {
	actorURL := JavDB + "/actors/" + actorID
	content, err := c.Fetch(actorURL + "?locale=zh&vst=1")
	if err != nil {
		return nil, nil, err
	}
	doc, err := parseDocument(content)
	if err != nil {
		return nil, nil, err
	}
	label := ""
	for _, h2 := range descendants(doc, tagIs("h2")) {
		if span := firstDescendant(h2, func(n *html.Node) bool {
			return strings.EqualFold(n.Data, "span") && hasClass(n, "actor-section-name")
		}); span != nil {
			label = normalizedText(span)
			break
		}
	}
	name := ""
	for _, part := range strings.FieldsFunc(label, func(r rune) bool { return r == ',' || r == '，' }) {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			name = trimmed
			break
		}
	}
	if name == "" {
		return nil, nil, NewSourceError("JavDB 未返回该演员的身份信息", 0, "")
	}
	movies, err := javdbMoviesFromDoc(doc, false)
	if err != nil {
		return nil, nil, err
	}
	return map[string]any{"id": actorID, "name": name, "url": actorURL}, movies, nil
}

// Actor satisfies SubscriptionCatalog: the refresh only needs the movie rows.
func (c *WebCatalog) Actor(value string) ([]map[string]any, error) {
	_, movies, err := c.ActorDetail(value)
	return movies, err
}
