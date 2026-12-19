package browser

import (
	"net/url"
	"os"
	"strings"

	"golang.org/x/net/html"

	"javsp-go/internal/discovery"
)

// EnvContentGate is the diagnostic escape hatch for the acceptance-gate-2
// content readiness check (study §5.2 gate 2). Default on; off/0/false/no
// restores the exact Python first-clean-page semantics (used to reproduce
// the P3b-linux f101w head-only 0/3 root cause for A/B attribution).
const EnvContentGate = "JAVSP_BROWSER_CONTENT_GATE"

// contentGateEnabled mirrors stealthEnabled: on unless explicitly disabled;
// Config.ContentGate overrides the env (tests/diagnostics).
func contentGateEnabled(cfg Config) bool {
	if cfg.ContentGate != nil {
		return *cfg.ContentGate
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv(EnvContentGate))) {
	case "0", "false", "off", "no":
		return false
	}
	return true
}

// pageContentReady reports whether a page_problem-clean document has
// materialized body content: at least one content element or non-whitespace
// text belonging to the body (explicit <body> or parser-implied). Head
// metadata (title/meta/link/base) and script/style/template/noscript payloads
// never count — they are exactly what a head-only skeleton carries.
//
// Root cause fixed (P3b-linux §5.2): f101w serves a ~372-byte <head>-only
// document before its JS builds the body; rod's ~10ms CDP reads hit that
// page_problem-clean skeleton before materialization and the old loop
// returned it as done (0 parseable rows, Go f101w 0/3 while Python's slower
// chromedriver reads happened to wait past rendering). The fetch loop keeps
// re-reading until this returns true or the session deadline ends it, so a
// clean-but-empty skeleton can never reach the ranking importer (gate 2).
//
// Boundary: any body element counts as materialized (even an empty container
// or an image-only page) — the gate separates "body not built yet" from
// "body exists"; row-level validation stays with the importer
// (VerifiedPageRows), never with site parsers here.
func pageContentReady(pageHTML string) bool {
	z := html.NewTokenizer(strings.NewReader(pageHTML))
	inHead := false
	skipDepth := 0
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			return false
		}
		switch tt {
		case html.StartTagToken, html.SelfClosingTagToken:
			name, _ := z.TagName()
			tag := string(name)
			if skipTags[tag] {
				if tt == html.StartTagToken {
					skipDepth++
				}
				continue
			}
			if skipDepth > 0 {
				continue
			}
			switch tag {
			case "head":
				inHead = true
				continue
			case "html", "body":
				continue
			case "meta", "title", "link", "base":
				// Head metadata even when the markup omits <head>.
				continue
			}
			if inHead {
				// Content-looking markup inside an explicit <head> is still
				// head; the body has not materialized.
				continue
			}
			return true
		case html.EndTagToken:
			name, _ := z.TagName()
			tag := string(name)
			if skipTags[tag] {
				if skipDepth > 0 {
					skipDepth--
				}
				continue
			}
			if tag == "head" {
				inHead = false
			}
		case html.TextToken:
			if skipDepth > 0 || inHead {
				continue
			}
			if strings.TrimSpace(string(z.Text())) != "" {
				return true
			}
		}
	}
}

// javLibraryBoardURL reports whether rawURL is a JavLibrary ranking board page
// (vl_bestrated.php / vl_mostwanted.php on f101w.com or javlibrary.com). Those
// pages are server-rendered boards: after a Cloudflare challenge clears, the
// browser can briefly hold a page_problem-clean navigation/login shell
// (~5.6KB, no ranking cards) while the real board is still streaming or being
// swapped in. Only those URLs need the stronger list-structure readiness gate
// (195 javlibrary_wanted not_indexed); every other site keeps the original
// body-materialized content gate.
func javLibraryBoardURL(rawURL string) bool {
	parts, err := url.Parse(rawURL)
	if err != nil || !discovery.IsJavLibraryHost(strings.ToLower(parts.Hostname())) {
		return false
	}
	path := strings.ToLower(strings.TrimRight(parts.Path, "/"))
	for _, board := range discovery.JavLibraryBoards {
		if strings.HasSuffix(path, "/"+strings.ToLower(board)) {
			return true
		}
	}
	return false
}

// pageListReady reports whether a JavLibrary ranking document has the list
// structure ParseJavLibrary needs: a videos/videothumblist container, a video
// card and a class="id" cell. A navigation/login shell has body content (so
// pageContentReady accepts it) but none of these markers, and "complete"
// readyState can already be true after the challenge document is replaced;
// requiring the list structure keeps the shell from being handed to the
// importer before the board renders. All three are parser prerequisites, so a
// document that passes this check is one the parser can turn into rows.
func pageListReady(pageHTML string) bool {
	z := html.NewTokenizer(strings.NewReader(pageHTML))
	skipDepth := 0
	sawContainer, sawVideo, sawID := false, false, false
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			return false
		}
		switch tt {
		case html.StartTagToken, html.SelfClosingTagToken:
			name, _ := z.TagName()
			tag := string(name)
			if skipTags[tag] {
				if tt == html.StartTagToken {
					skipDepth++
				}
				continue
			}
			if skipDepth > 0 {
				continue
			}
			attrs := tokenizerAttrs(z)
			for _, class := range strings.Fields(attrs["class"]) {
				switch class {
				case "videos", "videothumblist":
					sawContainer = true
				case "video":
					sawVideo = true
				case "id":
					sawID = true
				}
			}
			if sawContainer && sawVideo && sawID {
				return true
			}
		case html.EndTagToken:
			name, _ := z.TagName()
			if skipTags[string(name)] && skipDepth > 0 {
				skipDepth--
			}
		}
	}
}
