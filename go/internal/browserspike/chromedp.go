package browserspike

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

// chromedpDriver implements Driver on chromedp v0.11.0. v0.11.0 is the newest
// chromedp whose go.mod still allows go 1.22 (v0.11.1+ requires go 1.23,
// v0.24.x requires go 1.25), which is itself a finding for the report.
type chromedpDriver struct {
	ctx        context.Context
	allocStop  context.CancelFunc
	browserOff context.CancelFunc
	args       []string
}

// Name implements Driver.
func (d *chromedpDriver) Name() string { return "chromedp" }

// LaunchArgs implements Driver.
func (d *chromedpDriver) LaunchArgs() []string { return d.args }

// Start implements Driver.
func (d *chromedpDriver) Start(ctx context.Context, opts LaunchOptions) error {
	if opts.Locale == "" {
		opts.Locale = "zh-CN"
	}
	if opts.WindowSize[0] == 0 || opts.WindowSize[1] == 0 {
		opts.WindowSize = [2]int{1280, 900}
	}
	langShort := opts.Locale
	if i := strings.Index(langShort, "-"); i > 0 {
		langShort = langShort[:i]
	}
	// Start from chromedp's defaults, then strip the automation fingerprint:
	// --headless, --enable-automation and --disable-features=site-per-process.
	allocOpts := append([]chromedp.ExecAllocatorOption{}, chromedp.DefaultExecAllocatorOptions[:]...)
	allocOpts = append(allocOpts,
		chromedp.ExecPath(opts.Binary),
		chromedp.UserDataDir(opts.ProfileDir),
		chromedp.Flag("headless", opts.Headless),
		chromedp.Flag("enable-automation", false),
		chromedp.Flag("disable-blink-features", "AutomationControlled"),
		chromedp.Flag("disable-features", "TranslateUI"),
		chromedp.Flag("lang", opts.Locale),
		chromedp.Flag("window-size", fmt.Sprintf("%d,%d", opts.WindowSize[0], opts.WindowSize[1])),
		chromedp.NoFirstRun,
		chromedp.NoDefaultBrowserCheck,
	)

	parent, cancelParent := context.WithCancel(context.Background())
	allocCtx, allocStop := chromedp.NewExecAllocator(parent, allocOpts...)
	browserCtx, browserOff := chromedp.NewContext(allocCtx)
	d.allocStop = func() { allocStop(); cancelParent() }
	d.browserOff = browserOff
	d.ctx = browserCtx
	d.args = FormatChromedpArgs(opts.Binary, opts.ProfileDir, opts.Headless, opts.WindowSize)

	// Starts Chrome and attaches to the initial about:blank tab.
	if err := chromedp.Run(browserCtx); err != nil {
		d.Close()
		return fmt.Errorf("chromedp start: %w", err)
	}

	profile := DefaultPlatformProfile(opts.PlatformOS)
	ua, meta := d.resolveUA(browserCtx, opts, profile)
	stealth := StealthJS(profile)
	actions := []chromedp.Action{
		emulation.SetUserAgentOverride(ua).
			WithAcceptLanguage(opts.Locale + "," + langShort).
			WithPlatform(profile.NavigatorPlatform).
			WithUserAgentMetadata(toChromedpMetadata(meta)),
	}
	if opts.Stealth {
		actions = append(actions, chromedp.ActionFunc(func(c context.Context) error {
			_, err := page.AddScriptToEvaluateOnNewDocument(stealth).Do(c)
			return err
		}))
	}
	actions = append(actions, chromedp.Navigate(opts.TargetURL))
	if err := chromedp.Run(browserCtx, actions...); err != nil {
		d.Close()
		return fmt.Errorf("chromedp configure+navigate: %w", err)
	}
	return nil
}

func (d *chromedpDriver) resolveUA(ctx context.Context, opts LaunchOptions, profile PlatformProfile) (string, UAMetadata) {
	fallback := BuildUAProfile(DetectChromeVersion(opts.Binary), profile, opts.Locale)
	ua := ""
	var rawUA string
	if err := chromedp.Run(ctx, chromedp.Evaluate(JSReadUA, &rawUA)); err == nil {
		ua = strings.TrimSpace(rawUA)
	}
	meta := fallback.Metadata
	var rawData string
	if err := chromedp.Run(ctx, chromedp.Evaluate(JSReadUAData, &rawData)); err == nil {
		if live, ok := ParseUAData(rawData); ok {
			meta = live
		}
	}
	if ua == "" {
		ua = fallback.UserAgent
	}
	return ua, meta
}

func toChromedpMetadata(m UAMetadata) *emulation.UserAgentMetadata {
	brands := make([]*emulation.UserAgentBrandVersion, 0, len(m.Brands))
	for _, b := range m.Brands {
		brands = append(brands, &emulation.UserAgentBrandVersion{Brand: b.Brand, Version: b.Version})
	}
	full := make([]*emulation.UserAgentBrandVersion, 0, len(m.FullVersionList))
	for _, b := range m.FullVersionList {
		full = append(full, &emulation.UserAgentBrandVersion{Brand: b.Brand, Version: b.Version})
	}
	return &emulation.UserAgentMetadata{
		Brands:          brands,
		FullVersionList: full,
		Platform:        m.Platform,
		PlatformVersion: m.PlatformVersion,
		Architecture:    m.Architecture,
		Model:           m.Model,
		Mobile:          m.Mobile,
		Bitness:         m.Bitness,
		Wow64:           m.Wow64,
	}
}

// HTML implements Driver.
func (d *chromedpDriver) HTML(ctx context.Context) (string, error) {
	var html string
	err := chromedp.Run(d.ctx, chromedp.OuterHTML("html", &html, chromedp.ByQuery))
	return html, err
}

// URL implements Driver.
func (d *chromedpDriver) URL(ctx context.Context) (string, error) {
	var loc string
	err := chromedp.Run(d.ctx, chromedp.Evaluate(`location.href`, &loc))
	return loc, err
}

// Eval implements Driver. chromedp's chromedp.Evaluate does NOT set
// awaitPromise, so the driver issues runtime.Evaluate directly with
// awaitPromise=true to match rod's Eval semantics (needed for the same-origin
// fetch verification).
func (d *chromedpDriver) Eval(ctx context.Context, expression string) (any, error) {
	var out any
	// Match rod's Eval ergonomics: a function expression (arrow/async/function)
	// is invoked, while a plain expression is evaluated directly. Raw
	// Runtime.evaluate would otherwise return the function object itself.
	trimmed := strings.TrimSpace(expression)
	if strings.HasPrefix(trimmed, "(") || strings.HasPrefix(trimmed, "async") || strings.HasPrefix(trimmed, "function") {
		expression = "(" + expression + ")()"
	}
	err := chromedp.Run(d.ctx, chromedp.ActionFunc(func(c context.Context) error {
		res, exp, err := runtime.Evaluate(expression).WithAwaitPromise(true).WithReturnByValue(true).Do(c)
		if err != nil {
			return err
		}
		if exp != nil {
			return fmt.Errorf("js exception: %s", exp.Text)
		}
		if res == nil || len(res.Value) == 0 || string(res.Value) == "undefined" {
			return nil
		}
		return json.Unmarshal(res.Value, &out)
	}))
	return out, err
}

// Cookie implements Driver.
func (d *chromedpDriver) Cookie(ctx context.Context) ([]Cookie, error) {
	var cookies []*network.Cookie
	err := chromedp.Run(d.ctx, chromedp.ActionFunc(func(c context.Context) error {
		list, err := network.GetCookies().Do(c)
		if err != nil {
			return err
		}
		cookies = list
		return nil
	}))
	if err != nil {
		return nil, err
	}
	out := make([]Cookie, 0, len(cookies))
	for _, c := range cookies {
		out = append(out, Cookie{
			Name:     c.Name,
			Value:    c.Value,
			Domain:   c.Domain,
			Path:     c.Path,
			Secure:   c.Secure,
			HTTPOnly: c.HTTPOnly,
			Expires:  c.Expires,
		})
	}
	return out, nil
}

// Close implements Driver: cancel the browser context and wait for the
// allocator (which waits for Chrome to exit), without force-killing so the
// runner can measure leftovers.
func (d *chromedpDriver) Close() error {
	if d.browserOff != nil {
		d.browserOff()
		d.browserOff = nil
	}
	if d.allocStop != nil {
		d.allocStop()
		d.allocStop = nil
	}
	return nil
}

// FormatChromedpArgs lists the effective, spike-relevant command line for the
// report (chromedp keeps the allocator flag map private, so this is the
// explicit override list rather than argv).
func FormatChromedpArgs(binary, profileDir string, headless bool, window [2]int) []string {
	args := []string{binary, "--user-data-dir=" + profileDir}
	if !headless {
		args = append(args, "--headless (stripped)")
	}
	args = append(args,
		"--enable-automation (stripped)",
		"--disable-features=site-per-process (stripped -> TranslateUI)",
		"--disable-blink-features=AutomationControlled",
		"--disable-features=TranslateUI",
		"--lang=zh-CN",
		fmt.Sprintf("--window-size=%d,%d", window[0], window[1]),
		"--no-first-run",
		"--no-default-browser-check",
	)
	return args
}
