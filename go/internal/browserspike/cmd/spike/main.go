// Command spike runs the 191·P3a browser comparison: go-rod vs chromedp
// against the three §5.2 targets (f101w / javlibrary / javdb), three rounds
// each, with a fresh profile per round. It is a standalone evidence harness:
// it is not imported by wire/main/providers and writes only JSON evidence.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	spike "javsp-go/browserspike"
)

type RoundResult struct {
	Driver          string           `json:"driver"`
	Site            string           `json:"site"`
	Round           int              `json:"round"`
	URL             string           `json:"url"`
	Binary          string           `json:"binary"`
	ChromeVersion   string           `json:"chrome_version"`
	StartedAt       string           `json:"started_at"`
	LaunchMS        int64            `json:"launch_ms"`
	TotalMS         int64            `json:"total_ms"`
	Success         bool             `json:"success"`
	TimedOut        bool             `json:"timed_out"`
	Error           string           `json:"error,omitempty"`
	FinalURL        string           `json:"final_url"`
	Title           string           `json:"title"`
	ChallengePage   bool             `json:"challenge_page"`
	VerifyOK        bool             `json:"verify_ok"`
	VerifyCounts    map[string]int   `json:"verify_counts,omitempty"`
	HTMLBytes       int              `json:"html_bytes"`
	Polls           int              `json:"polls"`
	CfRay           string           `json:"cf_ray"`
	CfMitigated     string           `json:"cf_mitigated"`
	Preflight       *PreflightResult `json:"preflight,omitempty"`
	JsFetch         map[string]any   `json:"js_fetch,omitempty"`
	JsFetchErr      string           `json:"js_fetch_error,omitempty"`
	ClearedCookies  []CookieSummary  `json:"cleared_cookies,omitempty"`
	Fingerprint     map[string]any   `json:"fingerprint,omitempty"`
	FingerprintErr  string           `json:"fingerprint_error,omitempty"`
	LaunchArgs      []string         `json:"launch_args,omitempty"`
	MemReadyMB      float64          `json:"mem_ready_mb"`
	ProcCountReady  int              `json:"proc_count_ready"`
	MemEndMB        float64          `json:"mem_end_mb"`
	ProcCountEnd    int              `json:"proc_count_end"`
	LeftoverCount   int              `json:"leftover_count"`
	LeftoverPIDs    []int            `json:"leftover_pids,omitempty"`
	LeftoverKilled  int              `json:"leftover_killed"`
	LeftoverZombies int              `json:"leftover_zombies"`
	CleanupNote     string           `json:"cleanup_note,omitempty"`
	Headless        bool             `json:"headless"`
	Stealth         bool             `json:"stealth"`
	ProfileDir      string           `json:"profile_dir"`
	ObservedPIDs    []int            `json:"observed_pids,omitempty"`
	RoundFinishedAt string           `json:"finished_at"`
}

type CookieSummary struct {
	Name     string  `json:"name"`
	Domain   string  `json:"domain"`
	Path     string  `json:"path"`
	Secure   bool    `json:"secure"`
	HTTPOnly bool    `json:"http_only"`
	Expires  float64 `json:"expires"`
	ValueLen int     `json:"value_len"`
}

type PreflightResult struct {
	URL         string `json:"url"`
	Status      int    `json:"status"`
	CfRay       string `json:"cf_ray"`
	CfMitigated string `json:"cf_mitigated"`
	Server      string `json:"server"`
	Title       string `json:"title"`
	Bytes       int    `json:"bytes"`
	Challenge   bool   `json:"challenge"`
	ElapsedMS   int64  `json:"elapsed_ms"`
	Error       string `json:"error,omitempty"`
}

type ExitSnapshot struct {
	Raw   string `json:"raw"`
	Error string `json:"error,omitempty"`
}

type RunResult struct {
	StartedAt  string            `json:"started_at"`
	FinishedAt string            `json:"finished_at"`
	GoVersion  string            `json:"go_version"`
	OS         string            `json:"os"`
	Binary     string            `json:"binary"`
	BinaryVer  string            `json:"chrome_version"`
	Headless   bool              `json:"headless"`
	Stealth    bool              `json:"stealth"`
	TimeoutSec float64           `json:"timeout_sec"`
	Drivers    []string          `json:"drivers"`
	Sites      []string          `json:"sites"`
	RoundCount int               `json:"round_count"`
	ExitBefore ExitSnapshot      `json:"exit_before"`
	ExitAfter  ExitSnapshot      `json:"exit_after"`
	Preflights []PreflightResult `json:"preflights"`
	Rounds     []RoundResult     `json:"rounds"`
	Summary    map[string]any    `json:"summary"`
}

func main() {
	var (
		driversCSV = flag.String("drivers", "rod,chromedp", "comma-separated drivers")
		sitesCSV   = flag.String("sites", "f101w,javlibrary,javdb", "comma-separated sites")
		rounds     = flag.Int("rounds", 3, "rounds per site per driver")
		timeout    = flag.Duration("timeout", 120*time.Second, "per-round wait budget from launch")
		outPath    = flag.String("out", "", "write JSON result to this path (also printed if empty)")
		headless   = flag.Bool("headless", false, "run headless (expected worse; default headed)")
		stealth    = flag.Bool("stealth", true, "inject ported browser_stealth.py JS")
		binary     = flag.String("binary", "", "explicit Chrome/Chromium binary")
		roundDelay = flag.Duration("round-delay", 1*time.Second, "pause between rounds")
	)
	flag.Parse()

	bin := strings.TrimSpace(*binary)
	if bin == "" {
		bin = spike.FindChromeBinary("")
	}
	if bin == "" {
		fmt.Fprintln(os.Stderr, "no Chrome/Chromium binary found; set -binary or JAVSP_SPIKE_CHROME")
		os.Exit(2)
	}
	version := spike.DetectChromeVersion(bin)
	drivers := splitCSV(*driversCSV)
	sites := spike.SitesByID(splitCSV(*sitesCSV))
	if len(drivers) == 0 || len(sites) == 0 {
		fmt.Fprintln(os.Stderr, "no drivers or sites selected")
		os.Exit(2)
	}
	// Validate driver names before launching anything.
	for _, d := range drivers {
		if _, err := spike.NewDriver(d); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
	}

	res := RunResult{
		StartedAt:  time.Now().Format(time.RFC3339),
		GoVersion:  runtimeVersion(),
		OS:         runtimeGOOS(),
		Binary:     bin,
		BinaryVer:  version,
		Headless:   *headless,
		Stealth:    *stealth,
		TimeoutSec: timeout.Seconds(),
		Drivers:    drivers,
		Sites:      siteIDs(sites),
		RoundCount: *rounds,
		ExitBefore: sampleExit(),
	}
	fmt.Printf("browserspike: binary=%s version=%s drivers=%v sites=%v rounds=%d timeout=%s headless=%v stealth=%v\n",
		bin, version, drivers, res.Sites, *rounds, *timeout, *headless, *stealth)
	fmt.Printf("exit before: %s\n", res.ExitBefore.Raw)

	// Preflight each site once at the start to record edge/cf-ray for the exit.
	for _, site := range sites {
		pf := preflight(site)
		res.Preflights = append(res.Preflights, pf)
		fmt.Printf("preflight %-10s status=%d cf-ray=%s mitigated=%q title=%q challenge=%v bytes=%d\n",
			site.ID, pf.Status, pf.CfRay, pf.CfMitigated, pf.Title, pf.Challenge, pf.Bytes)
	}

	for _, site := range sites {
		for r := 1; r <= *rounds; r++ {
			order := append([]string(nil), drivers...)
			if r%2 == 0 && len(order) > 1 {
				for i, j := 0, len(order)-1; i < j; i, j = i+1, j-1 {
					order[i], order[j] = order[j], order[i]
				}
			}
			for _, driverName := range order {
				rr := runRound(driverName, site, r, bin, version, *timeout, *headless, *stealth)
				res.Rounds = append(res.Rounds, rr)
				fmt.Printf("round %-10s %-8s #%d success=%v total=%.1fs launch=%.1fs challenge=%v verify=%v malloc=%d leave=%d err=%q cf-ray=%s\n",
					site.ID, driverName, r, rr.Success, float64(rr.TotalMS)/1000, float64(rr.LaunchMS)/1000,
					rr.ChallengePage, rr.VerifyOK, rr.HTMLBytes, rr.LeftoverCount, rr.Error, rr.CfRay)
				if *roundDelay > 0 {
					time.Sleep(*roundDelay)
				}
			}
		}
	}
	res.ExitAfter = sampleExit()
	res.FinishedAt = time.Now().Format(time.RFC3339)
	res.Summary = summarize(res.Rounds)

	blob, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		fmt.Fprintln(os.Stderr, "marshal:", err)
		os.Exit(1)
	}
	if *outPath != "" {
		if err := os.MkdirAll(filepath.Dir(*outPath), 0o755); err != nil {
			fmt.Fprintln(os.Stderr, "mkdir:", err)
			os.Exit(1)
		}
		if err := os.WriteFile(*outPath, append(blob, '\n'), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "write:", err)
			os.Exit(1)
		}
		fmt.Printf("wrote %s\n", *outPath)
	}
	printSummary(res.Summary)
}

func runRound(driverName string, site spike.SiteSpec, round int, bin, version string, timeout time.Duration, headless, stealth bool) RoundResult {
	profileDir, err := os.MkdirTemp("", "javsp-spike-"+site.ID+"-"+driverName+"-")
	if err != nil {
		return RoundResult{Driver: driverName, Site: site.ID, Round: round, Error: "profile: " + err.Error()}
	}
	rr := RoundResult{
		Driver:        driverName,
		Site:          site.ID,
		Round:         round,
		URL:           site.URL,
		Binary:        bin,
		ChromeVersion: version,
		StartedAt:     time.Now().Format(time.RFC3339),
		Headless:      headless,
		Stealth:       stealth,
		ProfileDir:    profileDir,
	}
	defer func() {
		// Always keep the host clean after recording leftovers.
		killed := spike.KillProfileProcesses(profileDir)
		killed += spike.KillPIDs(rr.LeftoverPIDs)
		if killed > 0 {
			rr.LeftoverKilled = killed
			rr.CleanupNote = fmt.Sprintf("killed %d leftover browser process(es)", killed)
		}
		_ = os.RemoveAll(profileDir)
	}()

	drv, err := spike.NewDriver(driverName)
	if err != nil {
		rr.Error = err.Error()
		rr.RoundFinishedAt = time.Now().Format(time.RFC3339)
		return rr
	}
	roundCtx, cancelRound := context.WithTimeout(context.Background(), timeout+2*time.Minute)
	defer cancelRound()

	opts := spike.LaunchOptions{
		Binary:     bin,
		Headless:   headless,
		ProfileDir: profileDir,
		TargetURL:  site.URL,
		Locale:     "zh-CN",
		WindowSize: [2]int{1440, 900},
		Stealth:    stealth,
		Timeout:    timeout,
	}
	start := time.Now()
	startDone := make(chan error, 1)
	go func() { startDone <- drv.Start(roundCtx, opts) }()
	var startErr error
	select {
	case startErr = <-startDone:
	case <-time.After(timeout):
		startErr = fmt.Errorf("start exceeded %s", timeout)
	}
	rr.LaunchMS = time.Since(start).Milliseconds()
	rr.LaunchArgs = drv.LaunchArgs()
	if startErr != nil {
		rr.Error = startErr.Error()
		rr.TotalMS = time.Since(start).Milliseconds()
		// Best-effort snapshot/close even on launch error.
		rr.ProcCountEnd, rr.MemEndMB = spike.ProcessStats(profileDir)
		_ = drv.Close()
		time.Sleep(1500 * time.Millisecond)
		snapshotLeftover(&rr, profileDir, map[int]bool{})
		rr.RoundFinishedAt = time.Now().Format(time.RFC3339)
		return rr
	}

	deadline := start.Add(timeout)
	pollEvery := 750 * time.Millisecond
	observed := map[int]bool{}
	observe := func() {
		for _, p := range spike.ProfileProcesses(profileDir) {
			observed[p.PID] = true
		}
	}
	for {
		rr.Polls++
		html, htmlErr := drv.HTML(roundCtx)
		if htmlErr == nil {
			rr.HTMLBytes = len(html)
			title := spike.ExtractTitle(html)
			rr.Title = title
			rr.ChallengePage = spike.IsChallengePage(html)
			if !rr.ChallengePage {
				if ok, counts := site.Verify(html); ok {
					rr.Success = true
					rr.VerifyOK = true
					rr.VerifyCounts = counts
					break
				} else if rr.VerifyCounts == nil {
					rr.VerifyCounts = counts
				}
			}
		} else if rr.Error == "" {
			rr.Error = "html: " + htmlErr.Error()
		}
		if time.Now().After(deadline) {
			rr.TimedOut = true
			rr.TotalMS = time.Since(start).Milliseconds()
			break
		}
		time.Sleep(pollEvery)
	}
	rr.TotalMS = time.Since(start).Milliseconds()

	if u, err := drv.URL(roundCtx); err == nil {
		rr.FinalURL = u
	}
	// Memory snapshot at completion (before any teardown). Poll once more if
	// the round took a while so peak-ish memory is represented.
	observe()
	rr.ProcCountEnd, rr.MemEndMB = spike.ProcessStats(profileDir)
	if rr.Success {
		rr.ProcCountReady, rr.MemReadyMB = rr.ProcCountEnd, rr.MemEndMB
	}

	if fp, err := evalJSON(drv, roundCtx, spike.JSFingerprint); err == nil {
		rr.Fingerprint = fp
	} else {
		rr.FingerprintErr = err.Error()
	}
	if jf, err := evalJSON(drv, roundCtx, spike.JSNavFetch); err == nil {
		rr.JsFetch = jf
		if v, ok := jf["cfRay"].(string); ok {
			rr.CfRay = v
		}
		if v, ok := jf["cfMitigated"].(string); ok {
			rr.CfMitigated = v
		}
	} else {
		rr.JsFetchErr = err.Error()
	}
	if cookies, err := drv.Cookie(roundCtx); err == nil {
		for _, c := range cookies {
			// Values are deliberately never persisted; only length + presence.
			if strings.EqualFold(c.Name, "cf_clearance") || strings.EqualFold(c.Name, "__cf_bm") || strings.EqualFold(c.Name, "cf_chl_2") || strings.EqualFold(c.Name, "__cfuvid") {
				rr.ClearedCookies = append(rr.ClearedCookies, CookieSummary{
					Name: c.Name, Domain: c.Domain, Path: c.Path, Secure: c.Secure,
					HTTPOnly: c.HTTPOnly, Expires: c.Expires, ValueLen: len(c.Value),
				})
			}
		}
	}

	_ = drv.Close()
	// Give the driver a chance to let Chrome exit on its own before counting
	// leftovers; this is what distinguishes graceful Close from a leak.
	time.Sleep(2 * time.Second)
	snapshotLeftover(&rr, profileDir, observed)
	rr.RoundFinishedAt = time.Now().Format(time.RFC3339)
	return rr
}

func snapshotLeftover(rr *RoundResult, profileDir string, observed map[int]bool) {
	unique := map[int]bool{}
	zombies := map[int]bool{}
	for _, p := range spike.ProfileProcesses(profileDir) {
		unique[p.PID] = true
		if p.Zombie {
			zombies[p.PID] = true
		}
	}
	// Orphans/zombies no longer carry the profile dir in their command line,
	// so also probe every PID observed while the round was alive.
	var obs []int
	for pid := range observed {
		obs = append(obs, pid)
		rr.ObservedPIDs = append(rr.ObservedPIDs, pid)
	}
	for i := 0; i < len(rr.ObservedPIDs); i++ {
		for j := i + 1; j < len(rr.ObservedPIDs); j++ {
			if rr.ObservedPIDs[j] < rr.ObservedPIDs[i] {
				rr.ObservedPIDs[i], rr.ObservedPIDs[j] = rr.ObservedPIDs[j], rr.ObservedPIDs[i]
			}
		}
	}
	for _, st := range spike.InspectPIDs(obs) {
		if st.Alive {
			unique[st.PID] = true
			if st.Zombie {
				zombies[st.PID] = true
			}
		}
	}
	rr.LeftoverCount = len(unique)
	rr.LeftoverZombies = len(zombies)
	for pid := range unique {
		rr.LeftoverPIDs = append(rr.LeftoverPIDs, pid)
	}
	for i := 0; i < len(rr.LeftoverPIDs); i++ {
		for j := i + 1; j < len(rr.LeftoverPIDs); j++ {
			if rr.LeftoverPIDs[j] < rr.LeftoverPIDs[i] {
				rr.LeftoverPIDs[i], rr.LeftoverPIDs[j] = rr.LeftoverPIDs[j], rr.LeftoverPIDs[i]
			}
		}
	}
}

func evalJSON(drv spike.Driver, ctx context.Context, expr string) (map[string]any, error) {
	val, err := drv.Eval(ctx, expr)
	if err != nil {
		return nil, err
	}
	var raw string
	switch v := val.(type) {
	case string:
		raw = v
	default:
		blob, mErr := json.Marshal(v)
		if mErr != nil {
			return nil, fmt.Errorf("marshal eval result: %w", mErr)
		}
		raw = string(blob)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, fmt.Errorf("parse eval json: %w (raw=%q)", err, truncate(raw, 200))
	}
	return out, nil
}

func preflight(site spike.SiteSpec) PreflightResult {
	pr := PreflightResult{URL: site.URL}
	client := &http.Client{
		Timeout: 15 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	req, err := http.NewRequest(http.MethodGet, site.URL, nil)
	if err != nil {
		pr.Error = err.Error()
		return pr
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/158.0.0.0 Safari/537.36")
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")
	start := time.Now()
	resp, err := client.Do(req)
	pr.ElapsedMS = time.Since(start).Milliseconds()
	if err != nil {
		pr.Error = err.Error()
		return pr
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	pr.Status = resp.StatusCode
	pr.CfRay = resp.Header.Get("cf-ray")
	pr.CfMitigated = resp.Header.Get("cf-mitigated")
	pr.Server = resp.Header.Get("server")
	pr.Bytes = len(body)
	pr.Title = spike.ExtractTitle(string(body))
	pr.Challenge = spike.IsChallengePage(string(body))
	return pr
}

func sampleExit() ExitSnapshot {
	client := &http.Client{Timeout: 12 * time.Second}
	urls := []string{
		"https://www.cloudflare.com/cdn-cgi/trace",
		"https://ipinfo.io/json",
	}
	var errs []string
	for _, u := range urls {
		req, _ := http.NewRequest(http.MethodGet, u, nil)
		req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/158.0.0.0 Safari/537.36")
		resp, err := client.Do(req)
		if err != nil {
			errs = append(errs, u+": "+err.Error())
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		if resp.StatusCode != 200 {
			errs = append(errs, fmt.Sprintf("%s: HTTP %d", u, resp.StatusCode))
			continue
		}
		text := strings.TrimSpace(string(body))
		// Only keep non-sensitive network metadata. cloudflare trace has ip=,
		// colo=, loc=; ipinfo has ip/city/region/country/org. No account data.
		return ExitSnapshot{Raw: redactExit(text)}
	}
	return ExitSnapshot{Error: strings.Join(errs, "; ")}
}

func redactExit(text string) string {
	// Keep IP + ASN/org + colo/loc so the report can identify the exit; there
	// are no credentials here. ipinfo may include hostname; cap the text.
	if len(text) > 1200 {
		text = text[:1200]
	}
	return text
}

func summarize(rounds []RoundResult) map[string]any {
	type agg struct {
		Total   int     `json:"total"`
		Passed  int     `json:"passed"`
		Timeout int     `json:"timeout"`
		TotalMS []int64 `json:"total_ms"`
	}
	by := map[string]*agg{}
	for _, r := range rounds {
		key := r.Site + "/" + r.Driver
		a := by[key]
		if a == nil {
			a = &agg{}
			by[key] = a
		}
		a.Total++
		if r.Success {
			a.Passed++
		}
		if r.TimedOut {
			a.Timeout++
		}
		a.TotalMS = append(a.TotalMS, r.TotalMS)
	}
	out := map[string]any{}
	for k, a := range by {
		var sum int64
		for _, ms := range a.TotalMS {
			sum += ms
		}
		avg := int64(0)
		if len(a.TotalMS) > 0 {
			avg = sum / int64(len(a.TotalMS))
		}
		out[k] = map[string]any{
			"total":        a.Total,
			"passed":       a.Passed,
			"timeout":      a.Timeout,
			"success_rate": fmt.Sprintf("%d/%d", a.Passed, a.Total),
			"avg_total_ms": avg,
			"total_ms":     a.TotalMS,
		}
	}
	return out
}

func printSummary(s map[string]any) {
	fmt.Println("── summary ──")
	for k, v := range s {
		m, _ := v.(map[string]any)
		fmt.Printf("%-24s success=%v avg_total_ms=%v timeout=%v\n", k, m["success_rate"], m["avg_total_ms"], m["timeout"])
	}
}

func splitCSV(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func siteIDs(sites []spike.SiteSpec) []string {
	out := make([]string, 0, len(sites))
	for _, s := range sites {
		out = append(out, s.ID)
	}
	return out
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func runtimeVersion() string { return runtime.Version() }
func runtimeGOOS() string    { return runtime.GOOS }
