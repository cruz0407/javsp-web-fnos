package browser

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildLauncherSanitizedFlags(t *testing.T) {
	cfg := LaunchConfig{
		Binary:     "/usr/bin/chromium",
		ProfileDir: "/tmp/profile",
		WindowSize: [2]int{1440, 900},
		Locale:     "zh-CN",
		Proxy:      "socks5://127.0.0.1:1080",
	}
	args := buildLauncher(cfg).FormatArgs()
	joined := strings.Join(args, " ")
	for _, banned := range []string{
		"--enable-automation",
		"--disable-site-isolation-trials",
		"--no-startup-window",
		"--headless",
		"site-per-process",
	} {
		if strings.Contains(joined, banned) {
			t.Fatalf("banned flag present: %s in %s", banned, joined)
		}
	}
	for _, required := range []string{
		"--disable-features=TranslateUI",
		"--window-size=1440,900",
		"--lang=zh-CN",
		"--no-sandbox",
		"--disable-dev-shm-usage",
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-blink-features=AutomationControlled",
		"--proxy-server=socks5://127.0.0.1:1080",
	} {
		if !strings.Contains(joined, required) {
			t.Fatalf("required flag missing: %s in %s", required, joined)
		}
	}
	// No proxy: no proxy flag.
	cfg.Proxy = ""
	if strings.Contains(strings.Join(buildLauncher(cfg).FormatArgs(), " "), "--proxy-server") {
		t.Fatal("proxy flag must be absent without a proxy")
	}
}

func TestBuildUAProfile(t *testing.T) {
	p := DefaultPlatformProfile("linux")
	profile := BuildUAProfile("158.0.8127.91", p, "zh-CN")
	if !strings.Contains(profile.UserAgent, "X11; Linux x86_64") || !strings.Contains(profile.UserAgent, "Chrome/158.0.0.0") {
		t.Fatalf("UA = %q", profile.UserAgent)
	}
	if profile.AcceptLanguage != "zh-CN,zh;q=0.9" {
		t.Fatalf("accept-language = %q", profile.AcceptLanguage)
	}
	if profile.Metadata.Platform != "Linux" || profile.Metadata.Bitness != "64" || profile.Metadata.Mobile {
		t.Fatalf("metadata = %+v", profile.Metadata)
	}
	if len(profile.Metadata.Brands) != 3 || len(profile.Metadata.FullVersionList) != 3 {
		t.Fatalf("brands = %+v", profile.Metadata)
	}
	if profile.Metadata.FullVersionList[1].Version != "158.0.8127.91" {
		t.Fatalf("full version list = %+v", profile.Metadata.FullVersionList)
	}
	// Unknown version falls back to major 131 (browser_stealth parity).
	fallback := BuildUAProfile("", p, "")
	if !strings.Contains(fallback.UserAgent, "Chrome/131.0.0.0") || fallback.Language != "zh-CN" {
		t.Fatalf("fallback = %+v", fallback)
	}
}

func TestChromeMajor(t *testing.T) {
	if ChromeMajor("158.0.8127.91") != "158" || ChromeMajor("") != "" || ChromeMajor("garbage") != "" {
		t.Fatal("ChromeMajor extraction drifted")
	}
}

func TestParseUAData(t *testing.T) {
	raw := `{"brands":[{"brand":"Not_A Brand","version":"24"},{"brand":"Chromium","version":"158"}],"platform":"Linux","platformVersion":"6.5.0","architecture":"x86","bitness":"64","mobile":false,"fullVersionList":[{"brand":"Chromium","version":"158.0.8127.91"}]}`
	meta, ok := ParseUAData(raw)
	if !ok || meta.Platform != "Linux" || len(meta.Brands) != 2 || meta.FullVersionList[0].Version != "158.0.8127.91" {
		t.Fatalf("ParseUAData = %+v / %v", meta, ok)
	}
	for _, bad := range []string{"", "null", "garbage", `{"brands":[],"platform":""}`} {
		if _, ok := ParseUAData(bad); ok {
			t.Fatalf("ParseUAData(%q) must fail", bad)
		}
	}
}

func TestStealthJSRendering(t *testing.T) {
	linux := StealthJS(DefaultPlatformProfile("linux"))
	if !strings.Contains(linux, "Linux x86_64") || !strings.Contains(linux, "'zh-CN', 'zh'") {
		t.Fatal("linux stealth must carry the container platform and zh-CN languages")
	}
	windows := StealthJS(DefaultPlatformProfile("windows"))
	if !strings.Contains(windows, "Win32") {
		t.Fatal("windows stealth must not contradict navigator.platform")
	}
	for _, script := range []string{linux, windows} {
		for _, placeholder := range []string{"__NAV_PLATFORM__", "__WEBGL_VENDOR__", "__WEBGL_RENDERER__"} {
			if strings.Contains(script, placeholder) {
				t.Fatalf("unrendered placeholder %s", placeholder)
			}
		}
		if !strings.Contains(script, "webdriver") || !strings.Contains(script, "chrome.runtime") {
			t.Fatal("stealth script lost core patches")
		}
	}
}

func TestDetectChromeVersionFromInstallDir(t *testing.T) {
	root := t.TempDir()
	versionDir := filepath.Join(root, "Application", "158.0.8127.91")
	if err := os.MkdirAll(versionDir, 0o755); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(versionDir, "chrome.exe")
	if err := os.WriteFile(binary, []byte("stub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := DetectChromeVersion(binary); got != "158.0.8127.91" {
		t.Fatalf("DetectChromeVersion = %q", got)
	}
	if got := DetectChromeVersion(""); got != "" {
		t.Fatalf("empty binary = %q", got)
	}
}

func TestDefaultPlatformProfileConsistency(t *testing.T) {
	for _, goos := range []string{"linux", "windows"} {
		p := DefaultPlatformProfile(goos)
		profile := BuildUAProfile("158.0.8127.91", p, "zh-CN")
		// UA token, navigator.platform and Sec-CH-UA-Platform must agree.
		if !strings.Contains(profile.UserAgent, p.UAToken) {
			t.Fatalf("%s UA token mismatch", goos)
		}
		if profile.Metadata.Platform != p.CHPlatform || profile.Platform != p.NavigatorPlatform {
			t.Fatalf("%s platform mismatch: %+v", goos, profile)
		}
	}
}