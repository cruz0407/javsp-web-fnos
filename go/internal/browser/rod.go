package browser

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/rod/lib/proto"
)

// rodDriver implements Driver on go-rod v0.116.2 (MIT), ported from the P3a
// browserspike winner: sanitized launcher flags (no
// --disable-site-isolation-trials, no --enable-automation, no
// --no-startup-window), NoDefaultDevice, explicit zh-CN UA +
// userAgentMetadata and the ported STEALTH_JS installed before navigation.
//
// Headed only: the container Xvfb DISPLAY is inherited from the environment.
// Linux process hardening (Setpgid/Pdeathsig/subreaper+wait4, group-kill
// backstop on Close) lives in proc_linux.go (P3b-linux).
type rodDriver struct{}

// NewRodDriver returns the default rod-backed Driver.
func NewRodDriver() Driver { return &rodDriver{} }

type rodSession struct {
	browser     *rod.Browser
	page        *rod.Page
	cancel      context.CancelFunc
	profileDir  string
	profileRoot string
	binary      string
	args        []string
	proc        browserProcess
}

// LaunchArgs exposes the sanitized command line for diagnostics/tests.
func (s *rodSession) LaunchArgs() []string { return s.args }

// sanitizeRodFlags removes the automation-smelling rod launcher defaults that
// a real Chrome would not run with (browserspike parity: this was the
// difference between 0/3 and passing on the spike's Cloudflare target).
func sanitizeRodFlags(l *launcher.Launcher) {
	// rod adds --enable-automation by default; every stealth guide strips it.
	l.Delete("enable-automation")
	// rod sets --disable-features=site-per-process,TranslateUI and
	// --disable-site-isolation-trials; a real Chrome keeps site-per-process
	// and site isolation. Only keep TranslateUI disabled (avoids the
	// translate bubble occluding the manual window).
	l.Set("disable-features", "TranslateUI")
	l.Delete("disable-site-isolation-trials")
	// rod's --no-startup-window suppresses the normal startup window; remove
	// it so the initial tab lives in a normal visible window.
	l.Delete("no-startup-window")
}

// buildLauncher assembles the sanitized headed-Chromium command line
// (create_driver flags + browserspike sanitization). Extracted for tests.
func buildLauncher(cfg LaunchConfig) *launcher.Launcher {
	l := launcher.New().
		Bin(cfg.Binary).
		Headless(false).
		UserDataDir(cfg.ProfileDir).
		Leakless(false).
		Set("window-size", fmt.Sprintf("%d,%d", cfg.WindowSize[0], cfg.WindowSize[1])).
		Set("lang", cfg.Locale).
		Set("disable-blink-features", "AutomationControlled").
		Set("no-default-browser-check").
		Set("no-sandbox").
		Set("disable-dev-shm-usage").
		Set("no-first-run")
	if cfg.Proxy != "" {
		l.Set("proxy-server", cfg.Proxy)
	}
	sanitizeRodFlags(l)
	return l
}

// Launch implements Driver. It launches headed Chromium, applies the
// UA/client-hints/locale overrides and installs stealth hooks, but does NOT
// navigate: the Manager injects cookies before the first navigation.
func (d *rodDriver) Launch(ctx context.Context, cfg LaunchConfig) (Session, error) {
	if cfg.Locale == "" {
		cfg.Locale = "zh-CN"
	}
	if cfg.WindowSize[0] == 0 || cfg.WindowSize[1] == 0 {
		cfg.WindowSize = [2]int{1440, 900}
	}
	if cfg.ProfileDir == "" {
		dir, err := os.MkdirTemp("", "javsp-browser-")
		if err != nil {
			return nil, fmt.Errorf("rod profile dir: %w", err)
		}
		cfg.ProfileDir = dir
	}
	langShort := cfg.Locale
	if i := strings.Index(langShort, "-"); i > 0 {
		langShort = langShort[:i]
	}
	l := buildLauncher(cfg)
	args := l.FormatArgs()

	proc, u, err := startBrowserProcess(l, cfg.Binary, 30*time.Second)
	if err != nil {
		_ = os.RemoveAll(cfg.ProfileDir)
		return nil, fmt.Errorf("rod launch: %w", err)
	}
	killProc := func() {
		proc.Kill()
		proc.WaitExit(5 * time.Second)
		proc.Release()
	}
	baseCtx, cancel := context.WithCancel(context.Background())
	b := rod.New().ControlURL(u).Context(baseCtx).NoDefaultDevice()
	if err := b.Connect(); err != nil {
		cancel()
		killProc()
		_ = os.RemoveAll(cfg.ProfileDir)
		return nil, fmt.Errorf("rod connect: %w", err)
	}
	page, err := b.Page(proto.TargetCreateTarget{})
	if err != nil {
		_ = b.Close()
		cancel()
		killProc()
		_ = os.RemoveAll(cfg.ProfileDir)
		return nil, fmt.Errorf("rod new page: %w", err)
	}
	sess := &rodSession{browser: b, page: page, cancel: cancel, profileDir: cfg.ProfileDir,
		profileRoot: cfg.ProfileRoot, binary: cfg.Binary, args: args, proc: proc}

	ua, meta, err := sess.resolveUA(cfg)
	if err != nil {
		_ = sess.Close()
		return nil, err
	}
	if err := (proto.EmulationSetUserAgentOverride{
		UserAgent:         ua,
		AcceptLanguage:    cfg.Locale + "," + langShort,
		Platform:          DefaultPlatformProfile("").NavigatorPlatform,
		UserAgentMetadata: toRodMetadata(meta),
	}).Call(page); err != nil {
		_ = sess.Close()
		return nil, fmt.Errorf("rod set user agent: %w", err)
	}
	if cfg.Stealth {
		if _, err := page.EvalOnNewDocument(StealthJS(DefaultPlatformProfile(""))); err != nil {
			_ = sess.Close()
			return nil, fmt.Errorf("rod eval on new document: %w", err)
		}
	}
	return sess, nil
}

// resolveUA keeps the live UA/GREASE brands byte-identical to the installed
// Chromium (browserspike parity); the fallback profile is only used when the
// live read fails.
func (s *rodSession) resolveUA(cfg LaunchConfig) (string, UAMetadata, error) {
	profile := DefaultPlatformProfile("")
	version := DetectChromeVersion(cfg.Binary)
	fallback := BuildUAProfile(version, profile, cfg.Locale)
	liveUA := ""
	if obj, err := s.page.Eval(JSReadUA); err == nil {
		liveUA = strings.TrimSpace(obj.Value.Str())
	}
	meta := fallback.Metadata
	metaJSON := ""
	if obj, err := s.page.Eval(JSReadUAData); err == nil {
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

// SetCookies installs cookies through CDP Network.setCookie before the first
// navigation (_inject_browser_cookies parity). A per-cookie CDP failure
// degrades to the simplified name/value/domain/path cookie once; a second
// failure aborts (rod has no non-CDP add_cookie path).
func (s *rodSession) SetCookies(ctx context.Context, cookies []CookieParam) error {
	p := s.page.Context(ctx)
	for _, c := range cookies {
		param := proto.NetworkSetCookie{
			Name:     c.Name,
			Value:    c.Value,
			Domain:   c.Domain,
			Path:     c.Path,
			Secure:   c.Secure,
			HTTPOnly: c.HTTPOnly,
		}
		if c.Expires != nil {
			param.Expires = proto.TimeSinceEpoch(*c.Expires)
		}
		if c.SameSite != "" {
			param.SameSite = proto.NetworkCookieSameSite(c.SameSite)
		}
		if _, err := param.Call(p); err != nil {
			simple := proto.NetworkSetCookie{Name: c.Name, Value: c.Value, Domain: c.Domain, Path: c.Path}
			if _, err2 := simple.Call(p); err2 != nil {
				return fmt.Errorf("set cookie: %w", err2)
			}
		}
	}
	return nil
}

// Navigate loads url and waits for the load event within ctx. The Manager
// caps this at 15s and treats context.DeadlineExceeded as non-fatal
// (set_page_load_timeout parity: a challenge may still be interactive).
func (s *rodSession) Navigate(ctx context.Context, url string) error {
	p := s.page.Context(ctx)
	if err := p.Navigate(url); err != nil {
		return err
	}
	return p.WaitLoad()
}

// Refresh reloads the page (driver.refresh parity).
func (s *rodSession) Refresh(ctx context.Context) error {
	return s.page.Context(ctx).Reload()
}

// HTML implements Session.
func (s *rodSession) HTML(ctx context.Context) (string, error) {
	return s.page.Context(ctx).HTML()
}

// URL implements Session.
func (s *rodSession) URL(ctx context.Context) (string, error) {
	obj, err := s.page.Context(ctx).Eval(`() => location.href`)
	if err != nil {
		return "", err
	}
	return obj.Value.Str(), nil
}

// Eval implements Session (promises are awaited by rod's Eval).
func (s *rodSession) Eval(ctx context.Context, expression string) (any, error) {
	obj, err := s.page.Context(ctx).Eval(expression)
	if err != nil {
		return nil, err
	}
	return obj.Value.Val(), nil
}

// Close releases the CDP session, asks Chromium to exit (Browser.close),
// waits a bounded window for the process tree and then kills the whole
// process group as a backstop (Linux pgid; a hung CDP connection can never
// keep the browser alive). The temp profile is removed afterwards.
func (s *rodSession) Close() error {
	var firstErr error
	// Snapshot the session's processes, mapped files and cgroup counters
	// BEFORE the browser exits so the release step can page-drop exactly the
	// files this launch opened once every process is confirmed gone.
	var snapshot *releaseSnapshot
	if s.profileDir != "" {
		rootPID := 0
		if s.proc != nil {
			rootPID = s.proc.PID()
		}
		snapshot = beginBrowserRelease(releaseMeta{
			ProfileDir:  s.profileDir,
			ProfileRoot: s.profileRoot,
			Binary:      s.binary,
			RootPID:     rootPID,
			Reason:      "close",
		})
	}
	if s.page != nil {
		if err := s.page.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		s.page = nil
	}
	if s.browser != nil {
		if err := s.browser.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		s.browser = nil
	}
	if s.proc != nil {
		if !s.proc.WaitExit(5 * time.Second) {
			s.proc.Kill()
			s.proc.WaitExit(5 * time.Second)
		}
		s.proc.Release()
		s.proc = nil
	}
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
	if snapshot != nil {
		finishBrowserRelease(snapshot)
		s.profileDir = ""
		s.profileRoot = ""
		s.binary = ""
	} else if s.profileDir != "" {
		_ = os.RemoveAll(s.profileDir)
		s.profileDir = ""
	}
	return firstErr
}

var _ Session = (*rodSession)(nil)
