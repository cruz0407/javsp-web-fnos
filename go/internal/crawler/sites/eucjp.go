package sites

import (
	"bytes"
	"io"
	"strings"

	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/transform"

	"javsp-go/internal/crawlkit"
	"github.com/PuerkitoBio/goquery"
)

// decodeEUCJP decodes EUC-JP bytes with the same wave-dash mapping as Python's
// euc-jp codec. JIS X 0208 row 1 cell 33 (0xA1C1) is WAVE DASH U+301C in Python,
// but golang.org/x/text/encoding/japanese maps it to FULLWIDTH TILDE U+FF5E
// (the CP932 convention). EUC-JP has no other source for U+FF5E, so normalizing
// every U+FF5E back to U+301C reproduces Python byte-for-byte. This is the
// euc-jp special case required by dl_getchu / gyutto parity.
func decodeEUCJP(body []byte) (string, error) {
	decoded, err := io.ReadAll(transform.NewReader(bytes.NewReader(body), japanese.EUCJP.NewDecoder()))
	if err != nil {
		return "", err
	}
	text := strings.TrimPrefix(string(decoded), "\ufeff")
	return strings.ReplaceAll(text, "\uff5e", "\u301c"), nil
}

// parseEUCJPDocument decodes EUC-JP (Python-compatible) and parses to a goquery
// document, optionally making links absolute against baseURL.
func parseEUCJPDocument(body []byte, baseURL string) (*goquery.Document, error) {
	text, err := decodeEUCJP(body)
	if err != nil {
		return nil, err
	}
	doc, err := crawlkit.ParseHTML(text)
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