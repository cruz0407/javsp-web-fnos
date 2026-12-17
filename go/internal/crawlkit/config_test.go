package crawlkit

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"javsp-go/internal/sidecar"
)

func TestConfigKeysCoverVendorConfigYML(t *testing.T) {
	path := filepath.Join("..", "..", "..", "vendor", "JavSP", "config.yml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := sidecar.ParseYAML(string(data))
	if err != nil {
		t.Fatalf("ParseYAML: %v", err)
	}
	checked := 0
	var missing []string
	WalkConfigKeys(parsed, "", func(path string) {
		checked++
		if !ConfigKeyCovered(path) {
			missing = append(missing, path)
		}
	})
	if checked == 0 {
		t.Fatal("no config keys walked")
	}
	if len(missing) > 0 {
		t.Fatalf("Go config contract missing %d Python config keys: %v", len(missing), missing)
	}
	// Dynamic maps are accepted only under their parent.
	if !ConfigKeyCovered("crawler.selection.custom_group") {
		t.Fatal("selection dynamic group not covered")
	}
	if !ConfigKeyCovered("network.proxy_free.example") {
		t.Fatal("proxy_free dynamic site not covered")
	}
	if ConfigKeyCovered("crawler.unknown_key") {
		t.Fatal("unknown key unexpectedly covered")
	}
}

func TestLoadConfigViewMatchesPythonDefaultsAndFields(t *testing.T) {
	path := filepath.Join("..", "..", "..", "vendor", "JavSP", "config.yml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	view, err := LoadConfigView(string(data))
	if err != nil {
		t.Fatal(err)
	}
	network := view.Network
	if network.Retry != 3 || network.Timeout != 10*time.Second {
		t.Fatalf("network retry/timeout = %d/%v", network.Retry, network.Timeout)
	}
	if network.FlaresolverrEnabled || network.ManualBrowserEnabled {
		t.Fatal("browser services should default disabled")
	}
	if network.FlaresolverrTimeout != 60 || network.ManualBrowserTimeout != 180 {
		t.Fatalf("browser timeouts = %d/%d", network.FlaresolverrTimeout, network.ManualBrowserTimeout)
	}
	if network.FlaresolverrURL != "" || network.FlaresolverrProxy != "" || network.ProxyServer != "" {
		t.Fatalf("unexpected explicit endpoints: %+v", network)
	}
	if network.ProxyFree["javbus"] != "https://www.javbus.com" || network.ProxyFree["javdb"] != "https://javdb.com" {
		t.Fatalf("legacy proxy_free keys missing: %v", network.ProxyFree)
	}
	if network.ProxyFree["avsox"] != "https://avsox.click" || network.ProxyFree["javlib"] != "https://www.y78k.com" {
		t.Fatalf("proxy_free values = %v", network.ProxyFree)
	}
	if budget := RoundBudget(network.ToBudget()); budget != 30 {
		t.Fatalf("ToBudget/RoundBudget = %v, want 30", budget)
	}
	crawler := view.Crawler
	wantGroups := []string{"normal", "fc2", "cid", "getchu", "gyutto"}
	if len(crawler.Selection) != len(wantGroups) {
		t.Fatalf("selection groups = %+v", crawler.Selection)
	}
	for i, group := range wantGroups {
		if crawler.Selection[i].Group != group {
			t.Fatalf("selection order[%d] = %s, want %s", i, crawler.Selection[i].Group, group)
		}
	}
	if len(crawler.SelectionMap["normal"]) == 0 || crawler.SelectionMap["normal"][0] != "jabusfix" {
		t.Fatalf("normal selection = %v", crawler.SelectionMap["normal"])
	}
	if len(crawler.RequiredKeys) != 2 || crawler.RequiredKeys[0] != "cover" || crawler.RequiredKeys[1] != "title" {
		t.Fatalf("required_keys = %v", crawler.RequiredKeys)
	}
	if !crawler.Hardworking || !crawler.RespectSiteAvid || !crawler.NormalizeActressName {
		t.Fatalf("crawler booleans = %+v", crawler)
	}
	if crawler.UseJavDBCover != "fallback" || crawler.SleepAfterScraping != time.Second {
		t.Fatalf("cover policy/sleep = %s/%v", crawler.UseJavDBCover, crawler.SleepAfterScraping)
	}
	if !crawler.RemoveTrailingActorName {
		t.Fatal("remove_trailing_actor_name not parsed")
	}
	if crawler.FC2FanLocalPath != "" {
		t.Fatalf("fc2fan_local_path = %q", crawler.FC2FanLocalPath)
	}
}

func TestParseISO8601Duration(t *testing.T) {
	cases := map[string]time.Duration{
		"PT10S":   10 * time.Second,
		"PT1.5S":  1500 * time.Millisecond,
		"PT1M30S": 90 * time.Second,
		"PT2H":    2 * time.Hour,
		"P1D":     24 * time.Hour,
	}
	for input, want := range cases {
		got, err := ParseISO8601Duration(input)
		if err != nil || got != want {
			t.Errorf("ParseISO8601Duration(%q) = %v,%v want %v", input, got, err, want)
		}
	}
	for _, bad := range []string{"", "P", "PT", "10s", "nope"} {
		if _, err := ParseISO8601Duration(bad); err == nil {
			t.Errorf("ParseISO8601Duration(%q) should fail", bad)
		}
	}
}
