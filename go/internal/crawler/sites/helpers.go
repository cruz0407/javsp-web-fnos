// Package sites implements the P1 static-site Go providers (13 sources) plus
// the explicit RegisterAll wiring.  Each provider is a line-by-line port of the
// matching vendor/JavSP/javsp/web/<site>.py parser: HTML is replayed in tests
// through httptest and compared field-for-field with Python-recorded goldens.
package sites

import (
	"context"
	"errors"
	"fmt"
	"html"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/PuerkitoBio/goquery"
	xhtml "golang.org/x/net/html"

	"javsp-go/internal/crawlerconfig"
	"javsp-go/internal/crawlkit"
	"javsp-go/internal/provider"
)

// providerBase carries the shared name/deps plumbing for all site providers.
type providerBase struct {
	name string
	deps provider.Deps
}

func (b providerBase) Name() string { return b.name }
func (b providerBase) Site() string { return crawlerconfig.CrawlerSite(b.name) }

func (b providerBase) newClient() (*crawlkit.Client, error) {
	factory := b.deps.HTTP
	if factory == nil {
		var err error
		factory, err = crawlkit.NewClientFactory(crawlkit.ClientConfig{
			Timeout: 10 * time.Second,
			Retry:   1,
		})
		if err != nil {
			return nil, err
		}
	}
	return factory.NewClient()
}

func (b providerBase) config() *crawlkit.ConfigView {
	if b.deps.Config == nil {
		return &crawlkit.ConfigView{}
	}
	return b.deps.Config
}

func (b providerBase) logf(format string, args ...any) {
	if b.deps.Logf != nil {
		b.deps.Logf(format, args...)
	}
}

// withCookies merges CookieCloud domain cookies with explicit per-request
// cookies exactly like javsp/web/base.py ({**cookies_for_url(url), **cookies}).
func (b providerBase) withCookies(rawurl string, opts crawlkit.RequestOptions) crawlkit.RequestOptions {
	merged := map[string]string{}
	if b.deps.Cookies != nil {
		for k, v := range b.deps.Cookies.FlatForURL(rawurl) {
			merged[k] = v
		}
	}
	for k, v := range opts.Cookies {
		merged[k] = v
	}
	opts.Cookies = merged
	return opts
}

func (b providerBase) get(ctx context.Context, client *crawlkit.Client, rawurl string, opts crawlkit.RequestOptions) (*crawlkit.Response, error) {
	opts = b.withCookies(rawurl, opts)
	resp, err := client.Get(ctx, rawurl, opts)
	if err != nil {
		return nil, networkError(b.name, err)
	}
	return resp, nil
}

func (b providerBase) post(ctx context.Context, client *crawlkit.Client, rawurl string, body []byte, opts crawlkit.RequestOptions) (*crawlkit.Response, error) {
	opts = b.withCookies(rawurl, opts)
	resp, err := client.Post(ctx, rawurl, body, opts)
	if err != nil {
		return nil, networkError(b.name, err)
	}
	return resp, nil
}

// networkError wraps transport failures preserving TLS/DNS/timeout evidence.
func networkError(name string, err error) error {
	if err == nil {
		return nil
	}
	var crawlErr *provider.CrawlError
	if errors.As(err, &crawlErr) {
		return crawlErr
	}
	ce := provider.NetworkError(name, 0, err)
	if crawlkit.IsTLSFailure(err) || errors.Is(err, context.Canceled) {
		ce.Retryable = false
	}
	return ce
}

func withStatus(err error, status int) error {
	var ce *provider.CrawlError
	if errors.As(err, &ce) {
		ce.StatusCode = status
		return ce
	}
	return err
}

func evidenceMarker(status string) string {
	switch status {
	case "ip_banned":
		return "you have been blocked"
	case "geo_blocked":
		return "copyright restrictions"
	case "challenge_required":
		return "Just a moment..."
	case "client_rendered":
		return "client-rendered"
	case "source_defunct":
		return "站点已失效"
	}
	return status
}

// responseEvidence mirrors health.classify_response for 401/403/429 pages.
func responseEvidence(resp *crawlkit.Response) string {
	if resp == nil {
		return ""
	}
	headers := resp.Headers
	if headers == nil {
		headers = resp.Header
	}
	return crawlkit.ClassifyResponse(resp.StatusCode, headers, string(resp.Body))
}

// blockedFromResponse preserves a site-specific message while upgrading
// challenge/geo/ip-ban evidence the same way health.classify_exception does.
func blockedFromResponse(name, reason string, resp *crawlkit.Response) error {
	evidence := responseEvidence(resp)
	status := 0
	if resp != nil {
		status = resp.StatusCode
	}
	if evidence == "challenge_required" {
		return withStatus(provider.ChallengeError(name, reason), status)
	}
	if evidence != "" {
		reason = reason + " (" + evidenceMarker(evidence) + ")"
	}
	return withStatus(provider.BlockedError(name, reason), status)
}

// statusError is the default HTTP status mapping for static-site providers.
func statusError(name, avid string, resp *crawlkit.Response) error {
	if resp == nil {
		return provider.NetworkError(name, 0, errors.New("empty response"))
	}
	code := resp.StatusCode
	switch {
	case code == http.StatusNotFound || code == http.StatusGone:
		return provider.NotFoundError(name, avid)
	case code == http.StatusUnauthorized || code == http.StatusForbidden || code == http.StatusTooManyRequests:
		reason := fmt.Sprintf("%s: 请求被拒绝（HTTP %d）", name, code)
		return blockedFromResponse(name, reason, resp)
	case code >= 400:
		ce := provider.WebsiteError(name, fmt.Sprintf("%s: 非预期状态码 %d", name, code))
		ce.StatusCode = code
		return ce
	}
	return nil
}

// httpRaiseError mirrors requests.raise_for_status() followed by __main__.py's
// requests.HTTPError classification, for sites fetched via get_html / Request.get
// with delay_raise=False (avsox, fc2ppvdb, njav, javmenu). 404/410 -> not_found,
// 401/403 -> blocked (403 CF body upgrades to challenge), 429 and other >=400 ->
// http_error (NOT blocked: Python classifies HTTPError 429 as http_error).
func httpRaiseError(name, avid string, resp *crawlkit.Response) error {
	if resp == nil {
		return provider.NetworkError(name, 0, errors.New("empty response"))
	}
	code := resp.StatusCode
	switch {
	case code == http.StatusNotFound || code == http.StatusGone:
		return provider.NotFoundError(name, avid)
	case code == http.StatusUnauthorized:
		return withStatus(provider.BlockedError(name, fmt.Sprintf("%s: 请求被拒绝（HTTP %d）", name, code)), code)
	case code == http.StatusForbidden:
		return blockedFromResponse(name, fmt.Sprintf("%s: 请求被拒绝（HTTP %d）", name, code), resp)
	case code >= 400:
		ce := provider.WebsiteError(name, fmt.Sprintf("%s: 非预期状态码 %d", name, code))
		ce.StatusCode = code
		return ce
	}
	return nil
}

// emptyBodyError mirrors lxml.html.fromstring('') raising ParserError('Document
// is empty'), which escapes the crawler except tuples and classifies as 'other'.
func emptyBodyError(name string) error {
	return provider.OtherError(name, "Document is empty")
}

// isEmptyBody reports whether the body is empty/whitespace (lxml ParserError).
func isEmptyBody(body []byte) bool {
	return len(strings.TrimSpace(string(body))) == 0
}

// parseDocument decodes body with charset and optionally makes links absolute.
func parseDocument(body []byte, charset, baseURL string) (*goquery.Document, error) {
	doc, err := crawlkit.ParseDocument(body, charset)
	if err != nil {
		return nil, err
	}
	if baseURL != "" {
		if err := crawlkit.MakeLinksAbsolute(doc, baseURL); err != nil {
			return nil, err
		}
	}
	return doc, nil
}

func docRoot(doc *goquery.Document) *xhtml.Node {
	if doc == nil || len(doc.Nodes) == 0 {
		return nil
	}
	return doc.Nodes[0]
}

// ---------- DOM/HTML helpers (mirroring lxml XPath/text semantics) ----------

func isElement(n *xhtml.Node, tag string) bool {
	return n != nil && n.Type == xhtml.ElementNode && (tag == "" || n.Data == tag)
}

func attrOK(n *xhtml.Node, name string) (string, bool) {
	if n == nil || n.Type != xhtml.ElementNode {
		return "", false
	}
	for _, a := range n.Attr {
		if a.Key == name {
			return a.Val, true
		}
	}
	return "", false
}

func attr(n *xhtml.Node, name string) string {
	val, _ := attrOK(n, name)
	return val
}

func hasClass(n *xhtml.Node, class string) bool {
	if n == nil || n.Type != xhtml.ElementNode {
		return false
	}
	classes := strings.Fields(attr(n, "class"))
	for _, item := range classes {
		if item == class {
			return true
		}
	}
	return false
}

func attrContains(n *xhtml.Node, name, sub string) bool {
	val, ok := attrOK(n, name)
	return ok && strings.Contains(val, sub)
}

func childElements(n *xhtml.Node) []*xhtml.Node {
	if n == nil {
		return nil
	}
	var out []*xhtml.Node
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == xhtml.ElementNode {
			out = append(out, c)
		}
	}
	return out
}

func directChildElements(n *xhtml.Node, tag string) []*xhtml.Node {
	var out []*xhtml.Node
	for _, c := range childElements(n) {
		if tag == "" || c.Data == tag {
			out = append(out, c)
		}
	}
	return out
}

func firstDirectChild(n *xhtml.Node, tag string) *xhtml.Node {
	children := directChildElements(n, tag)
	if len(children) == 0 {
		return nil
	}
	return children[0]
}

func descendants(n *xhtml.Node, pred func(*xhtml.Node) bool) []*xhtml.Node {
	var out []*xhtml.Node
	var walk func(*xhtml.Node)
	walk = func(node *xhtml.Node) {
		for c := node.FirstChild; c != nil; c = c.NextSibling {
			if c.Type == xhtml.ElementNode && pred(c) {
				out = append(out, c)
			}
			walk(c)
		}
	}
	if n != nil {
		walk(n)
	}
	return out
}

func descendantsAll(n *xhtml.Node) []*xhtml.Node {
	var out []*xhtml.Node
	var walk func(*xhtml.Node)
	walk = func(node *xhtml.Node) {
		for c := node.FirstChild; c != nil; c = c.NextSibling {
			if c.Type == xhtml.ElementNode {
				out = append(out, c)
			}
			walk(c)
		}
	}
	if n != nil {
		walk(n)
	}
	return out
}

func nodeTextContent(n *xhtml.Node) string {
	if n == nil {
		return ""
	}
	var buf strings.Builder
	var walk func(*xhtml.Node)
	walk = func(node *xhtml.Node) {
		for c := node.FirstChild; c != nil; c = c.NextSibling {
			if c.Type == xhtml.TextNode {
				buf.WriteString(c.Data)
			}
			walk(c)
		}
	}
	if n.Type == xhtml.TextNode {
		buf.WriteString(n.Data)
	}
	walk(n)
	return buf.String()
}

func descendantTextNodes(n *xhtml.Node) []string {
	var out []string
	var walk func(*xhtml.Node)
	walk = func(node *xhtml.Node) {
		for c := node.FirstChild; c != nil; c = c.NextSibling {
			if c.Type == xhtml.TextNode {
				out = append(out, c.Data)
			}
			walk(c)
		}
	}
	if n != nil {
		walk(n)
	}
	return out
}

func directTextNodes(n *xhtml.Node) []string {
	var out []string
	if n == nil {
		return out
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == xhtml.TextNode {
			out = append(out, c.Data)
		}
	}
	return out
}

// nodeFirstDirectText is the P1 *html.Node variant; the goquery.Selection
// variant in common.go keeps the firstDirectText name (191-W-int merge fix:
// the P1/P2 merge left both private helpers with one name).
func nodeFirstDirectText(n *xhtml.Node) string {
	texts := directTextNodes(n)
	if len(texts) == 0 {
		return ""
	}
	return texts[0]
}

// leadingText mirrors lxml element.text (direct text before the first child).
func leadingText(n *xhtml.Node) string {
	if n == nil {
		return ""
	}
	var buf strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == xhtml.TextNode {
			buf.WriteString(c.Data)
			continue
		}
		if c.Type == xhtml.ElementNode {
			break
		}
	}
	return buf.String()
}

// nodeTailText mirrors lxml element.tail (text immediately after the element).
func nodeTailText(n *xhtml.Node) string {
	if n == nil {
		return ""
	}
	if next := n.NextSibling; next != nil && next.Type == xhtml.TextNode {
		return next.Data
	}
	return ""
}

func nextElementSibling(n *xhtml.Node) *xhtml.Node {
	for c := n.NextSibling; c != nil; c = c.NextSibling {
		if c.Type == xhtml.ElementNode {
			return c
		}
	}
	return nil
}

func followingElementSiblings(n *xhtml.Node) []*xhtml.Node {
	var out []*xhtml.Node
	for c := n.NextSibling; c != nil; c = c.NextSibling {
		if c.Type == xhtml.ElementNode {
			out = append(out, c)
		}
	}
	return out
}

func followingSiblingElementsByTag(n *xhtml.Node, tag string) []*xhtml.Node {
	var out []*xhtml.Node
	for _, c := range followingElementSiblings(n) {
		if c.Data == tag {
			out = append(out, c)
		}
	}
	return out
}

func collapseSpace(value string) string {
	return strings.Join(strings.Fields(value), " ")
}

func unescapeHTML(value string) string {
	return html.UnescapeString(value)
}

func nonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

func strPtr(value string) *string { return &value }
func boolPtr(value bool) *bool    { return &value }

func optionalStr(value string, ok bool) *string {
	if !ok {
		return nil
	}
	return &value
}

func optionalNonEmpty(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

// pythonQuote mirrors urllib.parse.quote(value) default safe='/' for IDs.
func pythonQuote(value string) string {
	var buf strings.Builder
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' || c == '/' {
			buf.WriteByte(c)
		} else {
			const hexDigits = "0123456789ABCDEF"
			buf.WriteByte('%')
			buf.WriteByte(hexDigits[c>>4])
			buf.WriteByte(hexDigits[c&0x0f])
		}
	}
	return buf.String()
}

func pythonFloatString(value float64) string {
	text := strconv.FormatFloat(value, 'f', -1, 64)
	if !strings.ContainsAny(text, ".eE") && !math.IsInf(value, 0) && !math.IsNaN(value) {
		text += ".0"
	}
	return text
}

// strftimeToMinutesAtoi ports javsp.lib.strftime_to_minutes (HH:MM:SS or
// MM:SS) with strconv.Atoi part parsing (P1 variant; common.go keeps the
// parsePythonInt variant under strftimeToMinutes).
func strftimeToMinutesAtoi(input string) (int, error) {
	parts := strings.Split(input, ":")
	values := make([]int, 0, len(parts))
	for _, part := range parts {
		parsed, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil {
			return 0, fmt.Errorf("无法将字符串'%s'转换为分钟", input)
		}
		values = append(values, parsed)
	}
	switch len(values) {
	case 2:
		return values[0] + int(math.RoundToEven(float64(values[1])/60.0)), nil
	case 3:
		return values[0]*60 + values[1] + int(math.RoundToEven(float64(values[2])/60.0)), nil
	default:
		return 0, fmt.Errorf("无法将字符串'%s'转换为分钟", input)
	}
}

// isAllDigits reports whether value has only ASCII digits.
func isAllDigits(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

func runeBefore(value string, index int) rune {
	if index <= 0 {
		return 0
	}
	r, _ := utf8.DecodeLastRuneInString(value[:index])
	return r
}

func firstRune(value string) rune {
	if value == "" {
		return 0
	}
	r, _ := utf8.DecodeRuneInString(value)
	return r
}

var (
	dvdidPattern      = regexp.MustCompile(`[A-Za-z0-9]+(?:[-_][A-Za-z0-9]+)+`)
	datePattern       = regexp.MustCompile(`\d{4}-\d{2}-\d{2}`)
	numberPattern     = regexp.MustCompile(`\d+`)
	videoPathPattern  = regexp.MustCompile(`/video/([^/]+)/`)
	jav321PathPattern = regexp.MustCompile(`^/video/([^/]+)$`)
	genrePathPattern  = regexp.MustCompile(`/genre/([^/]+)`)
	gifScorePattern   = regexp.MustCompile(`/(\d+)\.gif(?:[?#]|$)`)
)

func parseURL(raw string) *url.URL {
	parsed, err := url.Parse(raw)
	if err != nil {
		return nil
	}
	return parsed
}

func firstDesc(root *xhtml.Node, pred func(*xhtml.Node) bool) *xhtml.Node {
	matches := descendants(root, pred)
	if len(matches) == 0 {
		return nil
	}
	return matches[0]
}

func crawlkitRequestOptions() crawlkit.RequestOptions {
	return crawlkit.RequestOptions{}
}

func (b providerBase) mod() string { return "javsp.web." + b.name }
