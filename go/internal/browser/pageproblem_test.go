package browser

import (
	"errors"
	"strings"
	"testing"
)

func TestPageProblemLoginPaths(t *testing.T) {
	for _, path := range []string{"/login", "/signin", "/sign_in", "/users/sign_in", "/doc/driver-verify", "/pay", "/subscribe"} {
		if got := PageProblem("https://javdb.com"+path, "<html><body>hi</body></html>", nil); got != "login" {
			t.Fatalf("path %s = %q", path, got)
		}
	}
	// Trailing slash and case are normalized.
	if got := PageProblem("https://javdb.com/Login/", "<html></html>", nil); got != "login" {
		t.Fatalf("normalized login = %q", got)
	}
	if got := PageProblem("https://javdb.com/rankings", "<html><body>movies</body></html>", nil); got != "" {
		t.Fatalf("normal page = %q", got)
	}
}

func TestPageProblemChallenge(t *testing.T) {
	cases := []string{
		`<html><head><title>Just a moment...</title></head><body>cf</body></html>`,
		`<html><head><title>Checking your browser</title></head></html>`,
		`<html><script>window._cf_chl_opt={};</script></html>`,
		`<html><title>Attention Required! | Cloudflare</title></html>`,
		// Localized title: the markers decide, not the title text.
		`<html><head><title>请稍候…</title></head><body>cf-chl-browser</body></html>`,
	}
	for i, html := range cases {
		if got := PageProblem("https://www.f101w.com/cn/vl_bestrated.php", html, nil); got != "challenge" {
			t.Fatalf("challenge case %d = %q", i, got)
		}
	}
	// A normal page carrying the challenge-platform JSD script is NOT a
	// challenge (javdb control).
	normal := `<html><head><title>Daily rankings</title></head><body><script src="/cdn-cgi/challenge-platform/scripts/jsd/main.js"></script><table>rows</table></body></html>`
	if got := PageProblem("https://javdb.com/rankings", normal, nil); got != "" {
		t.Fatalf("javdb control = %q", got)
	}
}

func TestPageProblemEmpty(t *testing.T) {
	if got := PageProblem("https://x.com/", "   \n ", nil); got != "empty" {
		t.Fatalf("blank = %q", got)
	}
	if got := PageProblem("ftp://x.com/", "<html>content</html>", nil); got != "empty" {
		t.Fatalf("scheme = %q", got)
	}
	if got := PageProblem("https://x.com/", "<html><title>Privacy error</title></html>", nil); got != "empty" {
		t.Fatalf("privacy = %q", got)
	}
}

func TestPageProblemLiveProbe(t *testing.T) {
	html := "<html><body>no form here</body></html>"
	if got := PageProblem("https://x.com/", html, func() (bool, error) { return true, nil }); got != "login" {
		t.Fatalf("visible password = %q", got)
	}
	if got := PageProblem("https://x.com/", html, func() (bool, error) { return false, nil }); got != "" {
		t.Fatalf("no password = %q", got)
	}
	// Unreadable DOM during navigation: keep waiting.
	if got := PageProblem("https://x.com/", html, func() (bool, error) { return false, errors.New("detached") }); got != "login" {
		t.Fatalf("probe error = %q", got)
	}
	// The live probe wins over the static markup (closed modal in HTML).
	modal := `<html><body><div class="modal" style="display:none"><input type="password"></div></body></html>`
	if got := PageProblem("https://javdb.com/", modal, func() (bool, error) { return false, nil }); got != "" {
		t.Fatalf("closed modal with live probe = %q", got)
	}
}

func TestHTMLPasswordFieldStatic(t *testing.T) {
	cases := []struct {
		name string
		html string
		want bool
	}{
		{"visible", `<form><input type="password" name="p"></form>`, true},
		{"type case/space", `<input type=" PASSWORD ">`, true},
		{"hidden attr", `<input type="password" hidden>`, false},
		{"inert attr", `<input type="password" inert>`, false},
		{"aria-hidden", `<input type="password" aria-hidden="true">`, false},
		{"display none self", `<input type="password" style="display:none">`, false},
		{"visibility hidden", `<input type="password" style="visibility:hidden">`, false},
		{"visibility collapse", `<input type="password" style="visibility:collapse">`, false},
		{"opacity zero", `<input type="password" style="opacity:0">`, false},
		{"opacity nonzero", `<input type="password" style="opacity:0.5">`, true},
		{"zero size", `<input type="password" style="width:0;height:0">`, false},
		{"zero size px", `<input type="password" style="width:0px;height:0em">`, false},
		{"width only", `<input type="password" style="width:0">`, true},
		{"hidden ancestor", `<div hidden><input type="password"></div>`, false},
		{"style ancestor", `<div style="display: none"><input type="password"></div>`, false},
		{"nested hidden", `<div hidden><section><input type="password"></section></div>`, false},
		{"javdb closed modal", `<div class="modal" style="display:none"><form><input type="password"></form></div>`, false},
		{"template", `<template><input type="password"></template>`, false},
		{"script", `<script><input type="password"></script>`, false},
		{"noscript", `<noscript><input type="password"></noscript>`, false},
		{"style tag", `<style><input type="password"></style>`, false},
		{"after closed hidden", `<div hidden><input type="password"></div><input type="password">`, true},
		{"text input", `<input type="text">`, false},
		{"no type", `<input>`, false},
		{"void br", `<br><input type="password">`, true},
		{"whitespace style", `<input type="password" style="display : none">`, false},
		{"uppercase tags", `<DIV STYLE="DISPLAY:NONE"><INPUT TYPE="PASSWORD"></DIV>`, false},
	}
	for _, tc := range cases {
		if got := htmlPasswordField(tc.html); got != tc.want {
			t.Errorf("%s: htmlPasswordField = %v, want %v", tc.name, got, tc.want)
		}
	}
	// PageProblem uses the static probe when no live probe is available.
	if got := PageProblem("https://x.com/", `<form><input type="password"></form>`, nil); got != "login" {
		t.Fatalf("static login = %q", got)
	}
	if got := PageProblem("https://x.com/", `<div style="display:none"><input type="password"></div>`, nil); got != "" {
		t.Fatalf("static hidden = %q", got)
	}
}

func TestHTMLPasswordProbeLargeInput(t *testing.T) {
	// The probe must not blow up on a big page; a password field deep in the
	// markup is still found.
	html := "<div>" + strings.Repeat("<span>text</span>", 5000) + `<input type="password"></div>`
	if !htmlPasswordField(html) {
		t.Fatal("deep password field not found")
	}
}