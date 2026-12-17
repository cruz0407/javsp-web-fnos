package browser

import (
	"net/url"
	"regexp"
	"strings"

	"golang.org/x/net/html"

	"javsp-go/internal/discovery"
)

// loginPaths mirrors LOGIN_PATHS.
var loginPaths = map[string]bool{
	"/login":              true,
	"/signin":             true,
	"/sign_in":            true,
	"/users/sign_in":      true,
	"/doc/driver-verify":  true,
	"/pay":                true,
	"/subscribe":          true,
}

var (
	attentionTitleRE = regexp.MustCompile(`<title[^>]*>\s*attention required`)
	styleSpaceRE     = regexp.MustCompile(`\s+`)
	opacityZeroRE    = regexp.MustCompile(`(?:^|;)opacity:0(?:;|$)`)
	widthZeroRE      = regexp.MustCompile(`(?:^|;)width:0(?:px|em|rem|%)?(?:;|$)`)
	heightZeroRE     = regexp.MustCompile(`(?:^|;)height:0(?:px|em|rem|%)?(?:;|$)`)
)

// PageProblem ports page_problem(url, html, login_visible): one challenge
// definition for HTTP and browser paths. loginVisible is the live DOM password
// probe (nil = conservative markup-only path); a probe error keeps waiting
// ('login') exactly like an unreadable DOM during navigation.
func PageProblem(rawURL, pageHTML string, loginVisible func() (bool, error)) string {
	path := ""
	scheme := ""
	if parts, err := url.Parse(rawURL); err == nil {
		path = strings.ToLower(strings.TrimRight(parts.Path, "/"))
		scheme = parts.Scheme
	}
	sample := strings.ToLower(sampleChars(pageHTML, 256_000))
	if loginPaths[path] {
		return "login"
	}
	// Cloudflare serves localized titles ("请稍候…"), so title text alone
	// cannot decide; the block page carries no challenge markers, only this
	// title.
	if discovery.IsChallengePage(pageHTML) || attentionTitleRE.MatchString(sample) {
		return "challenge"
	}
	if strings.TrimSpace(pageHTML) == "" || (scheme != "http" && scheme != "https") ||
		strings.Contains(sample, "<title>privacy error") {
		return "empty"
	}
	if loginVisible != nil {
		visible, err := loginVisible()
		if err != nil {
			return "login"
		}
		if visible {
			return "login"
		}
		return ""
	}
	if htmlPasswordField(pageHTML) {
		return "login"
	}
	return ""
}

// sampleChars takes the first n characters (Python str slice semantics).
func sampleChars(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n])
}

// voidTags mirrors _VOID_TAGS (never pushed on the probe stack).
var voidTags = map[string]bool{
	"area": true, "base": true, "br": true, "col": true, "embed": true,
	"hr": true, "img": true, "input": true, "link": true, "meta": true,
	"param": true, "source": true, "track": true, "wbr": true,
}

// skipTags mirrors _SKIP_TAGS: template/script/noscript contents are not
// rendered by a browser.
var skipTags = map[string]bool{
	"script": true, "style": true, "template": true, "noscript": true,
}

// hiddenByDeclaration ports _hidden_by_declaration: hiding the static markup
// already states (CSS classes need a live DOM).
func hiddenByDeclaration(attrs map[string]string) bool {
	if _, ok := attrs["hidden"]; ok {
		return true
	}
	if _, ok := attrs["inert"]; ok {
		return true
	}
	if strings.ToLower(strings.TrimSpace(attrs["aria-hidden"])) == "true" {
		return true
	}
	style := styleSpaceRE.ReplaceAllString(strings.ToLower(attrs["style"]), "")
	if strings.Contains(style, "display:none") || strings.Contains(style, "visibility:hidden") ||
		strings.Contains(style, "visibility:collapse") {
		return true
	}
	if opacityZeroRE.MatchString(style) {
		return true
	}
	return widthZeroRE.MatchString(style) && heightZeroRE.MatchString(style)
}

type probeFrame struct {
	tag    string
	hidden bool
}

// htmlPasswordField ports _PasswordProbe/_html_password_field: find password
// inputs that the markup does not already hide. Hidden ancestors or inline
// hiding make a field unreachable for a human; any parse failure stays False.
func htmlPasswordField(pageHTML string) bool {
	z := html.NewTokenizer(strings.NewReader(pageHTML))
	var stack []probeFrame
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
			attrs := tokenizerAttrs(z)
			hidden := (len(stack) > 0 && stack[len(stack)-1].hidden) || hiddenByDeclaration(attrs)
			if tag == "input" && !hidden && strings.ToLower(strings.TrimSpace(attrs["type"])) == "password" {
				return true
			}
			if tt == html.StartTagToken && !voidTags[tag] {
				stack = append(stack, probeFrame{tag: tag, hidden: hidden})
			}
		case html.EndTagToken:
			name, _ := z.TagName()
			tag := string(name)
			if skipTags[tag] {
				if skipDepth > 0 {
					skipDepth--
				}
				continue
			}
			if skipDepth > 0 {
				continue
			}
			for i := len(stack) - 1; i >= 0; i-- {
				if stack[i].tag == tag {
					stack = stack[:i]
					break
				}
			}
		}
	}
}

func tokenizerAttrs(z *html.Tokenizer) map[string]string {
	attrs := map[string]string{}
	for {
		key, val, more := z.TagAttr()
		if len(key) > 0 {
			attrs[string(key)] = string(val)
		}
		if !more {
			break
		}
	}
	return attrs
}