// Package sites contains the pure-Go implementations of the built-in
// crawlers. P2 covers the three cookie/API sites: prestige, fanza and fc2.
//
// Parity source: vendor/JavSP/javsp/web/{prestige,fanza,fc2}.py and the shared
// helpers in javsp/web/{base,parsing}.py, javsp/artwork_validation.py and
// javsp/lib.py. There is intentionally no python_bridge in this package.
package sites

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/PuerkitoBio/goquery"
	"golang.org/x/net/html"

	"javsp-go/internal/crawlkit"
	"javsp-go/internal/provider"
)

var (
	placeholderURLRE = regexp.MustCompile(`(?:^|/)(?:now[_-]?printing|no[_-]?image|image[_-]not[_-]found)(?:[./_-]|$)`)
	multiSlashRE     = regexp.MustCompile(`/+`)
	offsetSuffixRE   = regexp.MustCompile(`(?:[Zz]|[+-]\d{2}:?\d{2})$`)
	jstZone          = time.FixedZone("JST", 9*60*60)
)

// newHTTPClient returns a fresh client for one external request. Python's
// base.Request uses module-level requests.get/post calls (no cross-call session
// cookie persistence), so a fresh jar per request mirrors that behavior.
func newHTTPClient(deps provider.Deps) (*crawlkit.Client, error) {
	factory := deps.HTTP
	if factory == nil {
		created, err := crawlkit.NewClientFactory(crawlkit.ClientConfig{})
		if err != nil {
			return nil, err
		}
		factory = created
	}
	return factory.NewClient()
}

func mergedCookies(store *crawlkit.CookieStore, rawurl string, explicit map[string]string) map[string]string {
	merged := map[string]string{}
	if store != nil {
		for name, value := range store.FlatForURL(rawurl) {
			merged[name] = value
		}
	}
	for name, value := range explicit {
		merged[name] = value
	}
	return merged
}

func requestGet(ctx context.Context, deps provider.Deps, rawurl string, cookies, headers map[string]string) (*crawlkit.Response, error) {
	client, err := newHTTPClient(deps)
	if err != nil {
		return nil, err
	}
	opts := crawlkit.RequestOptions{Cookies: mergedCookies(deps.Cookies, rawurl, cookies)}
	if len(headers) > 0 {
		opts.Headers = headers
	}
	return client.Get(ctx, rawurl, opts)
}

func requestPost(ctx context.Context, deps provider.Deps, rawurl string, body []byte, cookies, headers map[string]string) (*crawlkit.Response, error) {
	client, err := newHTTPClient(deps)
	if err != nil {
		return nil, err
	}
	opts := crawlkit.RequestOptions{Cookies: mergedCookies(deps.Cookies, rawurl, cookies)}
	if len(headers) > 0 {
		opts.Headers = headers
	}
	return client.Post(ctx, rawurl, body, opts)
}

// decodeResponseText mirrors requests Response.text with encoding='utf-8'
// (replacement characters for invalid UTF-8, BOM stripped like crawlkit).
func decodeResponseText(body []byte) string {
	text := strings.ToValidUTF8(string(body), "\uFFFD")
	return strings.TrimPrefix(text, "\ufeff")
}

// parseResponseHTML mirrors resp2html(resp, encoding='utf-8'): decode as UTF-8,
// parse HTML, then make links absolute using the final response URL. lxml
// raises ParserError on an empty document, which health.py classifies as
// "other"; Go mirrors that by emitting OtherError for empty/unparseable input.
func parseResponseHTML(crawler string, resp *crawlkit.Response) (*goquery.Document, error) {
	if resp == nil {
		return nil, provider.OtherError(crawler, "response is nil")
	}
	text := decodeResponseText(resp.Body)
	if strings.TrimSpace(text) == "" {
		return nil, provider.OtherError(crawler, "Document is empty")
	}
	doc, err := crawlkit.ParseHTML(text)
	if err != nil {
		return nil, provider.OtherError(crawler, err.Error())
	}
	if err := crawlkit.MakeLinksAbsolute(doc, resp.URL); err != nil {
		return nil, provider.OtherError(crawler, err.Error())
	}
	return doc, nil
}

// detectChallenge converts a Cloudflare challenge page into ChallengeError
// before it can reach any parser (plan invariant: challenge pages never enter
// parsers). HTTP 429 is never a challenge. Site-specific 401/403/429 checks
// run before this helper so prestige 403=Blocked / fanza 403/429=Blocked keep
// their Python semantics.
func detectChallenge(crawler string, resp *crawlkit.Response) error {
	if resp == nil {
		return nil
	}
	result := crawlkit.DetectChallenge(resp.StatusCode, resp.Header, decodeResponseText(resp.Body))
	if result.Detected {
		return provider.ChallengeError(crawler, crawler+": 站点返回挑战页，未交给解析器")
	}
	return nil
}

// artworkURLString mirrors javsp.web.parsing.artwork_url + candidate_url.
func artworkURLString(value, baseURL string) *string {
	candidate := candidateURL(value, baseURL)
	if candidate == nil {
		return nil
	}
	parsed, err := url.Parse(*candidate)
	if err != nil {
		return nil
	}
	if (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Hostname() != "" && parsed.User == nil {
		return candidate
	}
	return nil
}

func artworkURLValue(value any, baseURL string) *string {
	text, ok := value.(string)
	if !ok {
		return nil
	}
	return artworkURLString(text, baseURL)
}

// candidateURL mirrors artwork_validation.candidate_url.
func candidateURL(value, baseURL string) *string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return nil
	}
	raw := trimmed
	if baseURL != "" {
		base, err := url.Parse(baseURL)
		if err != nil {
			return nil
		}
		ref, err := url.Parse(trimmed)
		if err != nil {
			return nil
		}
		raw = base.ResolveReference(ref).String()
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return nil
	}
	if placeholderURLRE.MatchString(strings.ToLower(parsed.Path)) {
		return nil
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		out := raw
		return &out
	}
	scheme := parsed.Scheme
	host := strings.ToLower(parsed.Hostname())
	if host == "pics.dmm.co.jp" || host == "pics.dmm.com" {
		scheme = "https"
	}
	cleanPath := multiSlashRE.ReplaceAllString(parsed.Path, "/")
	clone := &url.URL{
		Scheme:   scheme,
		Host:     parsed.Host,
		User:     parsed.User,
		Path:     cleanPath,
		RawQuery: parsed.RawQuery,
	}
	if parsed.RawPath != "" && cleanPath == parsed.Path {
		clone.RawPath = parsed.RawPath
	}
	result := clone.String()
	return &result
}

// artworkURLs mirrors parsing.artwork_urls: filter + de-duplicate in order.
func artworkURLs(values []string, baseURL string) []string {
	result := make([]string, 0, len(values))
	seen := map[string]bool{}
	for _, value := range values {
		parsed := artworkURLString(value, baseURL)
		if parsed == nil || seen[*parsed] {
			continue
		}
		seen[*parsed] = true
		result = append(result, *parsed)
	}
	return result
}

// sampleImage mirrors fanza._sample_image: numbered catalog thumbnails on
// awsimgsrc.dmm.co.jp map to the full-size jp-N asset.
func sampleImage(value any, cid string) *string {
	parsedURL := artworkURLValue(value, "")
	if parsedURL == nil {
		return nil
	}
	parsed, err := url.Parse(*parsedURL)
	if err != nil {
		return nil
	}
	prefix := "/pics_dig/digital/video/" + cid + "/" + cid
	pattern := regexp.MustCompile("^" + regexp.QuoteMeta(prefix) + `(-[0-9]+\.jpg)$`)
	match := pattern.FindStringSubmatch(parsed.Path)
	if strings.EqualFold(parsed.Hostname(), "awsimgsrc.dmm.co.jp") && match != nil {
		clone := *parsed
		clone.Path = prefix + "jp" + match[1]
		clone.RawPath = ""
		result := clone.String()
		return &result
	}
	return parsedURL
}

// pyJSONString renders a string like Python json.dumps(value, ensure_ascii=True)
// (no HTML escaping, lowercase \uXXXX escapes for non-ASCII).
func pyJSONString(value string) (string, error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return "", err
	}
	raw := strings.TrimSuffix(buf.String(), "\n")
	var out strings.Builder
	for _, r := range raw {
		if r < 0x80 {
			out.WriteRune(r)
			continue
		}
		if r <= 0xFFFF {
			fmt.Fprintf(&out, "\\u%04x", r)
			continue
		}
		r -= 0x10000
		hi := 0xD800 + (r >> 10)
		lo := 0xDC00 + (r & 0x3FF)
		fmt.Fprintf(&out, "\\u%04x\\u%04x", hi, lo)
	}
	return out.String(), nil
}

// parseJSONAny mirrors Python json.loads: numbers preserve their JSON type
// (json.Number distinguishes int from float), trailing content is rejected.
func parseJSONAny(data []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return nil, errors.New("Extra data")
		}
		return nil, err
	}
	return value, nil
}

func isTruthy(value any) bool {
	switch node := value.(type) {
	case nil:
		return false
	case bool:
		return node
	case string:
		return node != ""
	case json.Number:
		number, err := strconv.ParseFloat(string(node), 64)
		return err == nil && number != 0
	case float64:
		return node != 0
	case int:
		return node != 0
	case []any:
		return len(node) > 0
	case map[string]any:
		return len(node) > 0
	}
	return true
}

func asJSONObject(value any) (map[string]any, bool) {
	object, ok := value.(map[string]any)
	return object, ok
}

func asJSONArray(value any) ([]any, bool) {
	array, ok := value.([]any)
	return array, ok
}

// jsonInt mirrors Python isinstance(value, int) (bool is an int subclass).
func jsonInt(value any) (int64, bool) {
	switch node := value.(type) {
	case json.Number:
		text := string(node)
		if strings.ContainsAny(text, ".eE") {
			return 0, false
		}
		parsed, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return 0, false
		}
		return parsed, true
	case bool:
		if node {
			return 1, true
		}
		return 0, true
	}
	return 0, false
}

func optionalString(object map[string]any, key string) (*string, error) {
	value, exists := object[key]
	if !exists || value == nil {
		return nil, nil
	}
	text, ok := value.(string)
	if !ok {
		return nil, errors.New("field " + key + " is not a string")
	}
	return &text, nil
}

// parsePythonISO8601 mirrors datetime.fromisoformat(value.replace('Z','+00:00')).
func parsePythonISO8601(value string) (time.Time, error) {
	normalized := strings.ReplaceAll(value, "Z", "+00:00")
	normalized = strings.ReplaceAll(normalized, "z", "+00:00")
	hasZone := offsetSuffixRE.MatchString(value)
	layouts := []string{
		time.RFC3339Nano,
		"2006-01-02T15:04:05.999999999-0700",
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05.999999999-0700",
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05",
		"2006-01-02",
	}
	var parsed time.Time
	var err error
	for _, layout := range layouts {
		parsed, err = time.Parse(layout, normalized)
		if err == nil {
			break
		}
	}
	if err != nil {
		return time.Time{}, err
	}
	if hasZone {
		parsed = parsed.In(jstZone)
	}
	return parsed, nil
}

// strftimeToMinutes mirrors javsp.lib.strftime_to_minutes (HH:MM:SS or MM:SS,
// Python int parsing and round-half-to-even).
func strftimeToMinutes(value string) (int, error) {
	parts := strings.Split(value, ":")
	items := make([]int, 0, len(parts))
	for _, part := range parts {
		number, err := parsePythonInt(part)
		if err != nil {
			return 0, err
		}
		items = append(items, number)
	}
	switch len(items) {
	case 2:
		return items[0] + int(math.RoundToEven(float64(items[1])/60)), nil
	case 3:
		return items[0]*60 + items[1] + int(math.RoundToEven(float64(items[2])/60)), nil
	default:
		return 0, fmt.Errorf("无法将字符串'%s'转换为分钟", value)
	}
}

// parsePythonInt mirrors int(text) for the forms encountered in FC2 durations:
// surrounding whitespace and an optional sign are accepted.
func parsePythonInt(text string) (int, error) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return 0, errors.New("invalid literal for int()")
	}
	sign := 1
	if trimmed[0] == '+' || trimmed[0] == '-' {
		if trimmed[0] == '-' {
			sign = -1
		}
		trimmed = trimmed[1:]
	}
	if trimmed == "" {
		return 0, errors.New("invalid literal for int()")
	}
	for _, r := range trimmed {
		if !unicode.IsDigit(r) {
			return 0, errors.New("invalid literal for int()")
		}
	}
	number, err := strconv.Atoi(trimmed)
	if err != nil {
		return 0, err
	}
	return sign * number, nil
}

// --- goquery helpers mirroring the XPath/DOM operations in the Python sites ---

func hasClassToken(selection *goquery.Selection, token string) bool {
	value, _ := selection.Attr("class")
	for _, field := range strings.Fields(value) {
		if field == token {
			return true
		}
	}
	return false
}

func classExact(selection *goquery.Selection, class string) bool {
	value, _ := selection.Attr("class")
	return value == class
}

func classContains(selection *goquery.Selection, substring string) bool {
	value, _ := selection.Attr("class")
	return strings.Contains(value, substring)
}

func findClassExact(root *goquery.Selection, tag, class string) *goquery.Selection {
	return root.Find(tag).FilterFunction(func(_ int, selection *goquery.Selection) bool {
		return classExact(selection, class)
	})
}

func findClassToken(root *goquery.Selection, tag, token string) *goquery.Selection {
	return root.Find(tag).FilterFunction(func(_ int, selection *goquery.Selection) bool {
		return hasClassToken(selection, token)
	})
}

func findClassContains(root *goquery.Selection, tag, substring string) *goquery.Selection {
	return root.Find(tag).FilterFunction(func(_ int, selection *goquery.Selection) bool {
		return classContains(selection, substring)
	})
}

func findAttrExact(root *goquery.Selection, tag, attr, value string) *goquery.Selection {
	return root.Find(tag).FilterFunction(func(_ int, selection *goquery.Selection) bool {
		found, ok := selection.Attr(attr)
		return ok && found == value
	})
}

// directTexts returns the direct child text nodes of the first node in
// selection, mirroring XPath text().
func directTexts(selection *goquery.Selection) []string {
	if selection == nil || selection.Length() == 0 {
		return nil
	}
	node := selection.Get(0)
	var out []string
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		if child.Type == html.TextNode {
			out = append(out, child.Data)
		}
	}
	return out
}

func firstDirectText(selection *goquery.Selection) (string, bool) {
	texts := directTexts(selection)
	if len(texts) == 0 {
		return "", false
	}
	return texts[0], true
}

func allDirectTexts(selection *goquery.Selection) string {
	return strings.Join(directTexts(selection), "")
}

// selectionDirectTextNodes collects direct text nodes from every matched node
// in document order.
func selectionDirectTextNodes(selection *goquery.Selection) []string {
	if selection == nil {
		return nil
	}
	var out []string
	selection.Each(func(_ int, item *goquery.Selection) {
		out = append(out, directTexts(item)...)
	})
	return out
}

// tailText returns the text immediately following an element (lxml .tail).
// Consecutive text nodes up to the next element are concatenated.
func tailText(selection *goquery.Selection) (string, bool) {
	if selection == nil || selection.Length() == 0 {
		return "", false
	}
	node := selection.Get(0)
	found := false
	var out strings.Builder
	for sibling := node.NextSibling; sibling != nil; sibling = sibling.NextSibling {
		if sibling.Type == html.TextNode {
			found = true
			out.WriteString(sibling.Data)
			continue
		}
		if sibling.Type == html.ElementNode {
			break
		}
	}
	return out.String(), found
}

// findFirstByDirectText mirrors //tag[text()='value'].
func findFirstByDirectText(root *goquery.Selection, tag, text string) *goquery.Selection {
	return root.Find(tag).FilterFunction(func(_ int, selection *goquery.Selection) bool {
		for _, node := range directTexts(selection) {
			if node == text {
				return true
			}
		}
		return false
	}).First()
}

// normalizeSpace mirrors XPath normalize-space().
func normalizeSpace(value string) string {
	return strings.Join(strings.Fields(value), " ")
}

func followingSiblingElements(selection *goquery.Selection, tag string) *goquery.Selection {
	if selection == nil || selection.Length() == 0 {
		return nil
	}
	all := selection.Eq(0).NextAll()
	if tag == "" {
		return all
	}
	return all.Filter(tag)
}

func elementTextContent(selection *goquery.Selection) string {
	if selection == nil {
		return ""
	}
	return selection.Text()
}

func selectionAttrValues(selection *goquery.Selection, attr string) []string {
	var out []string
	selection.Each(func(_ int, item *goquery.Selection) {
		if value, ok := item.Attr(attr); ok {
			out = append(out, value)
		}
	})
	return out
}

func parseURLString(raw string) (*url.URL, error) {
	return url.Parse(raw)
}

func isContextError(ctx context.Context, err error) bool {
	if ctx != nil && ctx.Err() != nil {
		return true
	}
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}
