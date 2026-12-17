package browserspike

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// PlatformProfile describes the OS fingerprint that the UA, client hints
// (userAgentMetadata) and navigator.* overrides must agree on. A mismatch
// between any of these is a classic second-order Cloudflare signal, so the
// spike derives all of them from one profile.
type PlatformProfile struct {
	Name              string // "windows" | "linux"
	UAToken           string // UA parenthetical "Windows NT 10.0; Win64; x64"
	NavigatorPlatform string // navigator.platform
	CHPlatform        string // Sec-CH-UA-Platform
	PlatformVersion   string // Sec-CH-UA-Platform-Version
	Architecture      string // Sec-CH-UA-Arch
	Bitness           string // Sec-CH-UA-Bitness
	WebGLVendor       string
	WebGLRenderer     string
}

// DefaultPlatformProfile returns the fingerprint profile for a GOOS. Linux
// mirrors the production container (Debian Chromium + Xvfb); windows mirrors
// the local dev host used for this spike.
func DefaultPlatformProfile(goos string) PlatformProfile {
	if goos == "" {
		goos = runtime.GOOS
	}
	switch strings.ToLower(goos) {
	case "windows":
		return PlatformProfile{
			Name:              "windows",
			UAToken:           "Windows NT 10.0; Win64; x64",
			NavigatorPlatform: "Win32",
			CHPlatform:        "Windows",
			PlatformVersion:   "10.0.0",
			Architecture:      "x86",
			Bitness:           "64",
			WebGLVendor:       "Google Inc. (Intel)",
			WebGLRenderer:     "ANGLE (Intel, Intel(R) UHD Graphics 630 Direct3D11 vs_5_0 ps_5_0, D3D11)",
		}
	default:
		return PlatformProfile{
			Name:              "linux",
			UAToken:           "X11; Linux x86_64",
			NavigatorPlatform: "Linux x86_64",
			CHPlatform:        "Linux",
			PlatformVersion:   "6.5.0",
			Architecture:      "x86",
			Bitness:           "64",
			WebGLVendor:       "Google Inc. (Intel)",
			WebGLRenderer:     "ANGLE (Intel, Mesa Intel(R) UHD Graphics 630 (CFL GT2), OpenGL 4.6 (Core Profile) Mesa 23.2.1)",
		}
	}
}

// BrandVersion is one Sec-CH-UA brand entry.
type BrandVersion struct {
	Brand   string `json:"brand"`
	Version string `json:"version"`
}

// UAMetadata mirrors CDP Emulation.UserAgentMetadata (same fields in rod proto
// and chromedp cdproto, mapped in each driver).
type UAMetadata struct {
	Brands          []BrandVersion `json:"brands"`
	FullVersionList []BrandVersion `json:"full_version_list"`
	Platform        string         `json:"platform"`
	PlatformVersion string         `json:"platform_version"`
	Architecture    string         `json:"architecture"`
	Model           string         `json:"model"`
	Mobile          bool           `json:"mobile"`
	Bitness         string         `json:"bitness"`
	Wow64           bool           `json:"wow64"`
}

// UAProfile is the complete set of overrides applied through CDP.
type UAProfile struct {
	UserAgent      string     `json:"user_agent"`
	AcceptLanguage string     `json:"accept_language"`
	Language       string     `json:"language"`
	Platform       string     `json:"navigator_platform"`
	MajorVersion   string     `json:"major_version"`
	FullVersion    string     `json:"full_version"`
	Metadata       UAMetadata `json:"user_agent_metadata"`
}

// fallbackMajor is used when the Chrome version cannot be detected; matches
// browser_stealth.py's _FALLBACK_MAJOR.
const fallbackMajor = "131"

var chromeMajorRE = regexp.MustCompile(`\b(\d+)(?:\.\d+)*`)

// ChromeMajor extracts the major version from "158.0.8127.91".
func ChromeMajor(version string) string {
	m := chromeMajorRE.FindStringSubmatch(strings.TrimSpace(version))
	if len(m) >= 2 {
		return m[1]
	}
	return ""
}

// BuildUAProfile derives UA string + client hints metadata for a Chrome
// version and locale. Mirrors browser_stealth.user_agent_for + adds the
// userAgentMetadata that Python never set (it relies on the real browser),
// which is exactly what rod/chromedp must set explicitly when overriding UA.
func BuildUAProfile(version string, p PlatformProfile, locale string) UAProfile {
	if locale == "" {
		locale = "zh-CN"
	}
	major := ChromeMajor(version)
	if major == "" {
		major = fallbackMajor
	}
	full := strings.TrimSpace(version)
	if full == "" {
		full = major + ".0.0.0"
	}
	ua := "Mozilla/5.0 (" + p.UAToken + ") AppleWebKit/537.36 (KHTML, like Gecko) Chrome/" + major + ".0.0.0 Safari/537.36"
	lang := locale
	if i := strings.Index(lang, "-"); i > 0 {
		lang = lang[:i]
	}
	accept := locale + "," + lang + ";q=0.9"
	// Brand list shape Chrome 158 sends (GREASE brand + Chromium + Google Chrome).
	grease, greaseVersion := greaseBrand(major)
	brands := []BrandVersion{
		{Brand: grease, Version: greaseVersion},
		{Brand: "Chromium", Version: major},
		{Brand: "Google Chrome", Version: major},
	}
	fullList := []BrandVersion{
		{Brand: grease, Version: greaseVersion + ".0.0.0"},
		{Brand: "Chromium", Version: full},
		{Brand: "Google Chrome", Version: full},
	}
	return UAProfile{
		UserAgent:      ua,
		AcceptLanguage: accept,
		Language:       locale,
		Platform:       p.NavigatorPlatform,
		MajorVersion:   major,
		FullVersion:    full,
		Metadata: UAMetadata{
			Brands:          brands,
			FullVersionList: fullList,
			Platform:        p.CHPlatform,
			PlatformVersion: p.PlatformVersion,
			Architecture:    p.Architecture,
			Model:           "",
			Mobile:          false,
			Bitness:         p.Bitness,
			Wow64:           false,
		},
	}
}

// greaseBrand returns Chrome's rotating GREASE brand for a major version,
// mirroring Chromium's GetGreasedUserAgentBrandVersion order.
func greaseBrand(major string) (string, string) {
	// Chromium cycles the GREASE brand text by major version; "Not_A Brand"
	// is the GRAS/Not"A"Brand variant and is what Chrome 130+ commonly emits.
	greases := []struct{ brand, version string }{
		{"Not_A Brand", "24"},
		{"Not(A:Brand", "24"},
		{"Not.A/Brand", "24"},
	}
	// Stable choice keyed by major so the spike stays deterministic.
	n := 0
	for _, c := range major {
		if c >= '0' && c <= '9' {
			n = n*10 + int(c-'0')
		}
	}
	// Chromium's GREASE list rotates between Not_A Brand / Not(A:Brand /
	// Not.A/Brand for Chromium; keep Google Chrome's real pair when possible.
	if n%3 == 0 {
		return greases[0].brand, greases[0].version
	}
	if n%3 == 1 {
		return greases[1].brand, greases[1].version
	}
	return greases[2].brand, greases[2].version
}

// chromeVersionDirRE matches Chrome's per-version install directory.
var chromeVersionDirRE = regexp.MustCompile(`^\d+\.\d+\.\d+\.\d+$`)

var versionOutputRE = regexp.MustCompile(`\b(\d+\.\d+\.\d+\.\d+)\b`)

// DetectChromeVersion returns the full version string ("158.0.8127.91") for a
// browser binary. On Windows chrome.exe --version prints nothing, so the
// version is read from the "<version>" install directory next to the binary;
// on Linux the --version output is parsed.
func DetectChromeVersion(binary string) string {
	if binary == "" {
		return ""
	}
	// Strategy 1: the binary lives in Application/<version>/chrome.exe.
	if v := versionFromDir(filepath.Base(filepath.Dir(binary))); v != "" {
		return v
	}
	// Strategy 2: Application/<version>/chrome.dll siblings.
	appDir := filepath.Dir(binary)
	if entries, err := os.ReadDir(appDir); err == nil {
		for _, e := range entries {
			if !e.IsDir() || !chromeVersionDirRE.MatchString(e.Name()) {
				continue
			}
			// Prefer a version dir that actually carries chrome.dll.
			if fileExists(filepath.Join(appDir, e.Name(), "chrome.dll")) ||
				fileExists(filepath.Join(appDir, e.Name(), "libchrome.dll")) {
				return e.Name()
			}
		}
	}
	// Strategy 3: <binary> --version (Linux/macOS).
	if out, err := exec.Command(binary, "--version").CombinedOutput(); err == nil || len(out) > 0 {
		if m := versionOutputRE.FindStringSubmatch(string(out)); len(m) >= 2 {
			return m[1]
		}
	}
	return ""
}

func versionFromDir(name string) string {
	if chromeVersionDirRE.MatchString(name) {
		return name
	}
	return ""
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// FindChromeBinary locates a system Chrome/Chromium/Edge binary.
func FindChromeBinary(goos string) string {
	if goos == "" {
		goos = runtime.GOOS
	}
	if env := strings.TrimSpace(os.Getenv("JAVSP_SPIKE_CHROME")); env != "" {
		if fileExists(env) {
			return env
		}
	}
	var candidates []string
	if strings.ToLower(goos) == "windows" {
		pf := os.Getenv("ProgramFiles")
		pf86 := os.Getenv("ProgramFiles(x86)")
		local := os.Getenv("LOCALAPPDATA")
		if pf == "" {
			pf = `C:\Program Files`
		}
		if pf86 == "" {
			pf86 = `C:\Program Files (x86)`
		}
		candidates = []string{
			filepath.Join(pf, "Google", "Chrome", "Application", "chrome.exe"),
			filepath.Join(pf86, "Google", "Chrome", "Application", "chrome.exe"),
			filepath.Join(local, "Google", "Chrome", "Application", "chrome.exe"),
			filepath.Join(pf, "Microsoft", "Edge", "Application", "msedge.exe"),
			filepath.Join(pf86, "Microsoft", "Edge", "Application", "msedge.exe"),
		}
	} else {
		candidates = []string{
			"/usr/bin/chromium",
			"/usr/bin/chromium-browser",
			"/usr/bin/google-chrome",
			"/usr/bin/google-chrome-stable",
			"/snap/bin/chromium",
			"/opt/google/chrome/chrome",
		}
	}
	for _, c := range candidates {
		if c != "" && fileExists(c) {
			return c
		}
	}
	return ""
}
