package crawlkit

import (
	"bytes"
	"fmt"
	"io"
	"net/url"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/transform"
)

// DecodeBytes mirrors javsp/web/base.py text decoding for the encodings the
// crawlers rely on (UTF-8 default and EUC-JP for dl_getchu/gyutto).
func DecodeBytes(body []byte, charset string) (string, error) {
	normalized := strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(strings.TrimSpace(charset), "-", ""), "_", ""))
	switch normalized {
	case "eucjp", "euc", "xeucomjp", "cseucpkdfmtjapanese":
		decoded, err := io.ReadAll(transform.NewReader(bytes.NewReader(body), japanese.EUCJP.NewDecoder()))
		if err != nil {
			return "", err
		}
		return strings.TrimPrefix(string(decoded), "\ufeff"), nil
	case "shiftjis", "sjis", "cp932", "windows31j":
		decoded, err := io.ReadAll(transform.NewReader(bytes.NewReader(body), japanese.ShiftJIS.NewDecoder()))
		if err != nil {
			return "", err
		}
		return strings.TrimPrefix(string(decoded), "\ufeff"), nil
	case "", "utf8", "utf8mb4":
		return strings.TrimPrefix(string(body), "\ufeff"), nil
	default:
		return strings.TrimPrefix(string(body), "\ufeff"), nil
	}
}

// ParseDocument parses HTML bytes with optional charset decoding.
func ParseDocument(body []byte, charset string) (*goquery.Document, error) {
	text, err := DecodeBytes(body, charset)
	if err != nil {
		return nil, err
	}
	return ParseHTML(text)
}

// ParseHTML parses a UTF-8 HTML string into a goquery document.
func ParseHTML(source string) (*goquery.Document, error) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(source))
	if err != nil {
		return nil, err
	}
	return doc, nil
}

// ClassXPath mirrors javsp/web/parsing.py:class_xpath exactly (XPath predicate
// text used by the Python crawlers; kept for parity tests and recipe tooling).
func ClassXPath(name string) string {
	return "contains(concat(' ', normalize-space(@class), ' '), ' " + name + " ')"
}

// ClassSelector returns the CSS class selector equivalent for goquery use.
func ClassSelector(name string) string {
	return "." + name
}

// First mirrors javsp/web/parsing.py:first for CSS selectors.
func First(selection *goquery.Selection, selector string) (*goquery.Selection, bool) {
	if selection == nil {
		return nil, false
	}
	found := selection.Find(selector)
	if found.Length() == 0 {
		return nil, false
	}
	return found.First(), true
}

// FirstByClass finds the first element matching tag.class (empty tag = any).
func FirstByClass(selection *goquery.Selection, tag, class string) (*goquery.Selection, bool) {
	selector := ""
	if tag != "" {
		selector = tag
	}
	if class != "" {
		if selector != "" {
			selector += "."
		} else {
			selector = "."
		}
		selector += class
	}
	if selector == "" {
		return nil, false
	}
	return First(selection, selector)
}

// FirstText parses html, finds the first selector match and returns its text.
func FirstText(selection *goquery.Selection, selector string) string {
	node, ok := First(selection, selector)
	if !ok {
		return ""
	}
	return strings.TrimSpace(node.Text())
}

// Text returns the whitespace-collapsed text of a selection.
func Text(selection *goquery.Selection) string {
	if selection == nil {
		return ""
	}
	return strings.TrimSpace(selection.Text())
}

// Attr returns an attribute value or "".
func Attr(selection *goquery.Selection, name string) string {
	if selection == nil {
		return ""
	}
	value, _ := selection.Attr(name)
	return value
}

// URLJoin mirrors urllib.parse.urljoin for href/src resolution.
func URLJoin(baseURL, reference string) (string, error) {
	reference = strings.TrimSpace(reference)
	if reference == "" {
		return baseURL, nil
	}
	base, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		return "", err
	}
	ref, err := url.Parse(reference)
	if err != nil {
		return "", err
	}
	return base.ResolveReference(ref).String(), nil
}

// BaseURL resolves <base href> against the page URL
// (lxml html.make_links_absolute(resolve_base_href=True)).
func BaseURL(doc *goquery.Document, pageURL string) string {
	if doc == nil {
		return pageURL
	}
	href, exists := doc.Find("base[href]").First().Attr("href")
	if !exists || strings.TrimSpace(href) == "" {
		return pageURL
	}
	resolved, err := URLJoin(pageURL, href)
	if err != nil {
		return pageURL
	}
	return resolved
}

// MakeLinksAbsolute rewrites href/src attributes to absolute URLs using the
// document base href or page URL, mirroring lxml.html.make_links_absolute.
func MakeLinksAbsolute(doc *goquery.Document, pageURL string) error {
	if doc == nil {
		return nil
	}
	base := BaseURL(doc, pageURL)
	if _, err := url.Parse(base); err != nil {
		return fmt.Errorf("invalid base url: %w", err)
	}
	var firstErr error
	doc.Find("[href], [src]").Each(func(_ int, node *goquery.Selection) {
		if firstErr != nil {
			return
		}
		for _, attr := range []string{"href", "src"} {
			value, ok := node.Attr(attr)
			if !ok || strings.TrimSpace(value) == "" {
				continue
			}
			lower := strings.ToLower(strings.TrimSpace(value))
			if strings.HasPrefix(lower, "javascript:") || strings.HasPrefix(lower, "data:") ||
				strings.HasPrefix(lower, "mailto:") || strings.HasPrefix(lower, "#") {
				continue
			}
			absolute, err := URLJoin(base, value)
			if err != nil {
				firstErr = err
				return
			}
			node.SetAttr(attr, absolute)
		}
	})
	return firstErr
}

// SelectionText returns the text of the first match or default.
func SelectionText(selection *goquery.Selection, selector, fallback string) string {
	node, ok := First(selection, selector)
	if !ok {
		return fallback
	}
	text := strings.TrimSpace(node.Text())
	if text == "" {
		return fallback
	}
	return text
}
