// Command abrun runs ONE arm-B round of the 191 P3b-linux A/B (study §5.2):
// the production browser.Manager (rod driver + cross-process desktop lease)
// against a single URL, with the same frozen budgets/manual-fallback as the
// Python arm. It prints one JSON object; pass/fail is data, not an exit code
// (exit 2 only for harness errors). Zero business wiring is touched.
//
// Usage:
//
//	abrun -url https://... -site f101w -timeout 120 -binary /usr/bin/google-chrome-stable \
//	      -control /tmp/javsp-xdesktop.sock -profile-root /tmp/ab-b-XXXX
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"javsp-go/internal/browser"
	"javsp-go/internal/contracts"
)

type roundResult struct {
	Arm             string         `json:"arm"`
	Site            string         `json:"site"`
	URL             string         `json:"url"`
	Passed          bool           `json:"passed"`
	State           string         `json:"state"`
	Seconds         float64        `json:"seconds"`
	Error           string         `json:"error,omitempty"`
	ErrorCode       string         `json:"error_code,omitempty"`
	Title           string         `json:"title"`
	Challenge       bool           `json:"challenge"`
	Counts          map[string]int `json:"counts"`
	HTMLLen         int            `json:"html_len,omitempty"`
	HTMLHead        string         `json:"html_head,omitempty"`
	HTMLTail        string         `json:"html_tail,omitempty"`
	CfRayChallenge  string         `json:"cf_ray_challenge,omitempty"`
	PeakRSSMB       float64        `json:"peak_rss_mb"`
	PeakProcs       int            `json:"peak_procs"`
	PeakZombies     int            `json:"peak_zombies"`
	LeftoverProcs   int            `json:"leftover_procs"`
	LeftoverZombies int            `json:"leftover_zombies"`
	ProfileLeft     int            `json:"profile_leftovers"`
	LeaseKind       string         `json:"lease_kind"`
	ChromeVersion   string         `json:"chrome_version"`
	Reaper          reaperJSON     `json:"reaper"`
}

type reaperJSON struct {
	Subreaper     bool `json:"subreaper"`
	OrphansReaped int  `json:"orphans_reaped"`
}

var (
	titleRE      = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	challengeRE  = regexp.MustCompile(`(?i)<title[^>]*>\s*(?:just a moment|checking your browser|verifying you are human)|\b_?cf_chl_opt\b|cf-chl-(?:browser|verify|running)|enable javascript and cookies to continue`)
	cRayRE       = regexp.MustCompile(`cRay:\s*'([^']+)'`)
	videoRE      = regexp.MustCompile(`class="[^"]*\bvideo\b[^"]*"`)
	mainTitleRE  = regexp.MustCompile(`class="[^"]*\bmain-title\b[^"]*"`)
	videoTitleRE = regexp.MustCompile(`class="[^"]*\bvideo-title\b[^"]*"`)
)

func titleOf(html string) string {
	m := titleRE.FindStringSubmatch(html)
	if len(m) < 2 {
		return ""
	}
	return strings.Join(strings.Fields(m[1]), " ")
}

// verify mirrors the P3a spike / production parser thresholds: structural
// rows, never the driver's self-reported URL/title alone.
func verify(site, html string) (bool, map[string]int) {
	counts := map[string]int{
		"video_cards": len(videoRE.FindAllString(html, -1)),
		"class_id":    strings.Count(html, `class="id"`),
		"main_title":  len(mainTitleRE.FindAllString(html, -1)),
		"video_title": len(videoTitleRE.FindAllString(html, -1)),
	}
	switch site {
	case "javdb":
		return counts["main_title"] >= 1 && counts["video_title"] >= 5, counts
	default: // f101w / javlibrary
		return counts["video_cards"] >= 5 && counts["class_id"] >= 5, counts
	}
}

func sample() (rss float64, procs, zombies int) {
	for _, p := range browser.BrowserProcs() {
		rss += p.RSSMB
		procs++
	}
	return rss, procs, len(browser.ZombieProcs())
}

func main() {
	url := flag.String("url", "", "target URL")
	site := flag.String("site", "f101w", "site id (f101w|javlibrary|javdb)")
	timeout := flag.Float64("timeout", 120, "automatic budget seconds (Python parity)")
	binary := flag.String("binary", "", "Chromium/Chrome binary")
	control := flag.String("control", "", "xdesktop control socket (empty = env/default)")
	profileRoot := flag.String("profile-root", "", "fresh profile root for this round")
	htmlDir := flag.String("html-dir", "", "dump full HTML of failed-verification rounds here")
	flag.Parse()
	if *url == "" {
		fmt.Fprintln(os.Stderr, "abrun: -url required")
		os.Exit(2)
	}

	leaseKind := "local"
	var lease browser.DesktopLease = browser.NewLocalLease()
	path := *control
	if path == "" {
		path = browser.XDesktopControlPath()
	}
	if info, err := os.Stat(path); err == nil && !info.IsDir() {
		lease = browser.NewXDesktopLease(path)
		leaseKind = "xdesktop"
	}
	if *profileRoot == "" {
		dir, err := os.MkdirTemp("", "javsp-ab-b-")
		if err != nil {
			fmt.Fprintln(os.Stderr, "abrun:", err)
			os.Exit(2)
		}
		*profileRoot = dir
	}

	m := browser.New(browser.Config{
		Driver:       browser.NewRodDriver(),
		ChromiumPath: *binary,
		ProfileRoot:  *profileRoot,
		Lease:        lease,
	})
	env := m.RegisterScope("ab-b", 300)
	token := env[contracts.EnvManualBrowserTok]

	res := roundResult{Arm: "go", Site: *site, URL: *url, LeaseKind: leaseKind,
		ChromeVersion: browser.DetectChromeVersion(*binary)}
	start := time.Now()
	jobID, err := m.Start(context.Background(), token, *url, *timeout, nil, "")
	if err != nil {
		res.State, res.Error = "error", err.Error()
		res.Seconds = time.Since(start).Seconds()
		emit(res, *profileRoot)
		return
	}
	// Poll past the automatic budget: the frozen one-shot manual fallback can
	// add 120s before the session ends (identical semantics in both arms).
	deadline := time.Now().Add(time.Duration(*timeout+160) * time.Second)
	for time.Now().Before(deadline) {
		rss, procs, zombies := sample()
		if rss > res.PeakRSSMB {
			res.PeakRSSMB = rss
		}
		if procs > res.PeakProcs {
			res.PeakProcs = procs
		}
		if zombies > res.PeakZombies {
			res.PeakZombies = zombies
		}
		state, err := m.Result(context.Background(), token, jobID)
		if err != nil {
			res.State, res.Error = "error", err.Error()
			break
		}
		if state.State == "pending" {
			time.Sleep(250 * time.Millisecond)
			continue
		}
		res.State = state.State
		res.Error, res.ErrorCode = state.Error, state.ErrorCode
		if state.State == "done" {
			html, _ := state.Result["response"].(string)
			res.Title = titleOf(html)
			res.Challenge = challengeRE.MatchString(html)
			var ok bool
			ok, res.Counts = verify(*site, html)
			res.Passed = ok && !res.Challenge
			res.HTMLLen = len(html)
			if len(html) > 400 {
				res.HTMLHead = html[:400]
				res.HTMLTail = html[len(html)-400:]
			} else {
				res.HTMLHead = html
			}
			if !res.Passed && *htmlDir != "" {
				_ = os.MkdirAll(*htmlDir, 0o755)
				_ = os.WriteFile(filepath.Join(*htmlDir, *site+"-go.html"), []byte(html), 0o644)
			}
			if mm := cRayRE.FindStringSubmatch(html); len(mm) >= 2 {
				res.CfRayChallenge = mm[1]
			}
		}
		break
	}
	if res.State == "" {
		res.State, res.Error = "error", "abrun poll deadline"
	}
	res.Seconds = time.Since(start).Seconds()

	// Deterministic cleanup: close the scope (driver + lease) and shut down.
	_ = m.CloseScope(context.Background(), "ab-b")
	m.Shutdown()
	time.Sleep(2 * time.Second)
	_, procs, zombies := sample()
	res.LeftoverProcs, res.LeftoverZombies = procs, zombies
	if entries, err := os.ReadDir(*profileRoot); err == nil {
		res.ProfileLeft = len(entries)
	}
	r := browser.ReaperStats()
	res.Reaper = reaperJSON{Subreaper: r.Subreaper, OrphansReaped: r.OrphansReaped}
	emit(res, *profileRoot)
}

func emit(res roundResult, profileRoot string) {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(res); err != nil {
		fmt.Fprintln(os.Stderr, "abrun:", err)
		os.Exit(2)
	}
}
