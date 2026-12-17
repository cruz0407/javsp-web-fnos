package browser

import (
	"os"
	"strings"

	"golang.org/x/net/html"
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
