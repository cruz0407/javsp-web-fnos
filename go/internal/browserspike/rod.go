package browserspike

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/rod/lib/proto"
)

// rodDriver implements Driver on go-rod v0.116.2 (MIT, module go 1.21 so it
// compiles with the repo's go 1.22 toolchain without an upgrade).
type rodDriver struct {
	launcher *launcher.Launcher
	browser  *rod.Browser
	page     *rod.Page
	removeJS func() error
	cancel   context.CancelFunc
	args     []string
}

// Name implements Driver.
func (d *rodDriver) Name() string { return "rod" }

// LaunchArgs implements Driver.
func (d *rodDriver) LaunchArgs() []string { return d.args }

// sanitizeRodFlags removes the automation-smelling rod launcher defaults that
// a real Chrome would not run with. Everything else stays at rod's default.
func sanitizeRodFlags(l *launcher.Launcher) {
	// rod adds --enable-automation by default; every stealth guide strips it.
	l.Delete("enable-automation")
	// rod sets --disable-features=site-per-process,TranslateUI and
	// --disable-site-isolation-trials; a real Chrome keeps site-per-process and
	// site isolation. Only keep TranslateUI disabled (avoids the translate
	// bubble occluding the manual window).
	l.Set("disable-features", "TranslateUI")
	l.Delete("disable-site-isolation-trials")
	// rod's --no-startup-window suppresses the normal startup window; remove it
	// so the initial tab lives in a normal visible window (chromedp never passes
	// it). Empirically, --disable-site-isolation-trials was the flag that made
	// rod 0/3 on f101w while chromedp passed; a real Chrome keeps isolation on.
	l.Delete("no-startup-window")
	// Keep the renderer/Occlusion defaults rod ships (they are standard
	// puppeteer flags and Cloudflare does not gate on them).
}

// Start implements Driver.
func (d *rodDriver) Start(ctx context.Context, opts LaunchOptions) error {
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
	l := launcher.New().
		Bin(opts.Binary).
		Headless(opts.Headless).
		UserDataDir(opts.ProfileDir).
		Leakless(false).
		Set("window-size", fmt.Sprintf("%d,%d", opts.WindowSize[0], opts.WindowSize[1])).
		Set("lang", opts.Locale).
		Set("disable-blink-features", "AutomationControlled").
		Set("no-default-browser-check")
	sanitizeRodFlags(l)
	d.launcher = l
	d.args = l.FormatArgs()

	u, err := l.Launch()
	if err != nil {
		return fmt.Errorf("rod launch: %w", err)
	}
	baseCtx, cancel := context.WithCancel(context.Background())
	d.cancel = cancel
	b := rod.New().ControlURL(u).Context(baseCtx).NoDefaultDevice()
	if err := b.Connect(); err != nil {
		cancel()
		return fmt.Errorf("rod connect: %w", err)
	}
	d.browser = b
	page, err := b.Page(proto.TargetCreateTarget{})
	if err != nil {
		_ = b.Close()
		cancel()
		return fmt.Errorf("rod new page: %w", err)
	}
	page = page.Context(ctx)
	d.page = page

	ua, meta, err := d.resolveUA(page, opts)
	if err != nil {
		return err
	}
	if err := (proto.EmulationSetUserAgentOverride{
		UserAgent:         ua,
		AcceptLanguage:    opts.Locale + "," + langShort,
		Platform:          DefaultPlatformProfile(opts.PlatformOS).NavigatorPlatform,
		UserAgentMetadata: toRodMetadata(meta),
	}).Call(page); err != nil {
		return fmt.Errorf("rod set user agent: %w", err)
	}
	if opts.Stealth {
		remove, err := page.EvalOnNewDocument(StealthJS(DefaultPlatformProfile(opts.PlatformOS)))
		if err != nil {
			return fmt.Errorf("rod eval on new document: %w", err)
		}
		d.removeJS = remove
	}
	if err := page.Navigate(opts.TargetURL); err != nil {
		return fmt.Errorf("rod navigate: %w", err)
	}
	return nil
}

func (d *rodDriver) resolveUA(page *rod.Page, opts LaunchOptions) (string, UAMetadata, error) {
	profile := DefaultPlatformProfile(opts.PlatformOS)
	version := DetectChromeVersion(opts.Binary)
	fallback := BuildUAProfile(version, profile, opts.Locale)
	liveUA := ""
	if obj, err := page.Eval(JSReadUA); err == nil {
		liveUA = strings.TrimSpace(obj.Value.Str())
	}
	meta := fallback.Metadata
	metaJSON := ""
	if obj, err := page.Eval(JSReadUAData); err == nil {
		metaJSON = obj.Value.Str()
	}
	if live, ok := ParseUAData(metaJSON); ok {
		meta = live
	}
	if liveUA != "" {
		return liveUA, meta, nil
	}
	return fallback.UserAgent, meta, nil
}

func toRodMetadata(m UAMetadata) *proto.EmulationUserAgentMetadata {
	brands := make([]*proto.EmulationUserAgentBrandVersion, 0, len(m.Brands))
	for _, b := range m.Brands {
		brands = append(brands, &proto.EmulationUserAgentBrandVersion{Brand: b.Brand, Version: b.Version})
	}
	full := make([]*proto.EmulationUserAgentBrandVersion, 0, len(m.FullVersionList))
	for _, b := range m.FullVersionList {
		full = append(full, &proto.EmulationUserAgentBrandVersion{Brand: b.Brand, Version: b.Version})
	}
	return &proto.EmulationUserAgentMetadata{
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
func (d *rodDriver) HTML(ctx context.Context) (string, error) {
	return d.page.Timeout(timeoutOf(ctx)).HTML()
}

// URL implements Driver.
func (d *rodDriver) URL(ctx context.Context) (string, error) {
	obj, err := d.page.Timeout(timeoutOf(ctx)).Eval(`() => location.href`)
	if err != nil {
		return "", err
	}
	return obj.Value.Str(), nil
}

// Eval implements Driver (promises are awaited by rod's Eval).
func (d *rodDriver) Eval(ctx context.Context, expression string) (any, error) {
	obj, err := d.page.Timeout(timeoutOf(ctx)).Eval(expression)
	if err != nil {
		return nil, err
	}
	return obj.Value.Val(), nil
}

// Cookie implements Driver (cookies for the current page URL).
func (d *rodDriver) Cookie(ctx context.Context) ([]Cookie, error) {
	list, err := d.page.Timeout(timeoutOf(ctx)).Cookies(nil)
	if err != nil {
		return nil, err
	}
	out := make([]Cookie, 0, len(list))
	for _, c := range list {
		out = append(out, Cookie{
			Name:     c.Name,
			Value:    c.Value,
			Domain:   c.Domain,
			Path:     c.Path,
			Secure:   c.Secure,
			HTTPOnly: c.HTTPOnly,
			Expires:  float64(c.Expires),
		})
	}
	return out, nil
}

// Close implements Driver. It releases the CDP session and lets Chrome exit on
// its own (Browser.close); it deliberately does NOT force-kill the process
// tree so the runner can measure genuine leftover processes / zombies.
func (d *rodDriver) Close() error {
	var firstErr error
	if d.page != nil {
		if err := d.page.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		d.page = nil
	}
	if d.browser != nil {
		if err := d.browser.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		d.browser = nil
	}
	if d.cancel != nil {
		d.cancel()
		d.cancel = nil
	}
	return firstErr
}

func timeoutOf(ctx context.Context) time.Duration {
	if deadline, ok := ctx.Deadline(); ok {
		if d := time.Until(deadline); d > 0 {
			return d
		}
		return time.Millisecond
	}
	return 20 * time.Second
}
