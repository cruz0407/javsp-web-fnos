package sites

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"javsp-go/internal/crawler"
	"javsp-go/internal/crawlkit"
	"javsp-go/internal/provider"
)

func splitEventLines(text string) []string {
	lines := []string{}
	for _, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		line = strings.TrimRight(line, "\r")
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

func runProviderEvents(t *testing.T, site *testSite, providerName string, movie *crawler.Movie, cfg *crawlkit.ConfigView) (string, *crawler.RoundResult) {
	t.Helper()
	t.Setenv(crawler.EnvProgress, "1")
	registry := provider.NewRegistry()
	if err := RegisterAll(registry); err != nil {
		t.Fatalf("RegisterAll: %v", err)
	}
	registry.SetDeps(site.deps(cfg))
	runner := crawler.NewRunner(crawler.RunnerConfig{
		Retry:         1,
		Timeout:       5 * time.Second,
		BudgetSeconds: 5,
		Selection:     []provider.SelectionGroup{{Group: "normal", Names: []string{providerName}}},
	}, registry)
	var buf bytes.Buffer
	runner.Writer = &buf
	result, err := runner.Run(context.Background(), movie)
	if err != nil {
		t.Fatalf("runner.Run: %v", err)
	}
	return buf.String(), result
}

func TestProviderEventStreamsMatchGolden(t *testing.T) {
	t.Run("prestige_success", func(t *testing.T) {
		detail := readTestFile(t, "prestige", "detail.html")
		site := newTestSite(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(detail))
		})
		output, result := runProviderEvents(t, site, "prestige", &crawler.Movie{DVDID: "ABP-647", DataSrc: "normal"}, nil)
		want := readTestFile(t, "events", "prestige_success.ndjson")
		if strings.Join(splitEventLines(output), "\n") != strings.Join(splitEventLines(want), "\n") {
			t.Fatalf("event stream drifted\ngot:\n%s\nwant:\n%s", output, want)
		}
		info, ok := result.Get("prestige")
		if !ok {
			t.Fatal("missing prestige result")
		}
		assertMovieGolden(t, info, "prestige", "ABP-647.json")
	})

	t.Run("fanza_catalog_blocked", func(t *testing.T) {
		site := newTestSite(t, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.Host == "www.dmm.co.jp":
				http.Redirect(w, r, "https://video.dmm.co.jp/av/content/?id=abc00123", http.StatusFound)
			case r.Method == http.MethodGet && r.Host == "video.dmm.co.jp":
				w.WriteHeader(http.StatusOK)
			case r.Method == http.MethodPost && r.Host == "api.video.dmm.co.jp":
				w.WriteHeader(http.StatusForbidden)
			default:
				w.WriteHeader(http.StatusInternalServerError)
			}
		})
		output, _ := runProviderEvents(t, site, "fanza", &crawler.Movie{CID: "abc00123", DataSrc: "normal"}, nil)
		want := readTestFile(t, "events", "fanza_catalog_blocked.ndjson")
		if strings.Join(splitEventLines(output), "\n") != strings.Join(splitEventLines(want), "\n") {
			t.Fatalf("event stream drifted\ngot:\n%s\nwant:\n%s", output, want)
		}
	})

	t.Run("fc2_not_found", func(t *testing.T) {
		site := newTestSite(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
		})
		output, result := runProviderEvents(t, site, "fc2", &crawler.Movie{DVDID: "FC2-123456", DataSrc: "normal"}, nil)
		want := readTestFile(t, "events", "fc2_not_found.ndjson")
		if strings.Join(splitEventLines(output), "\n") != strings.Join(splitEventLines(want), "\n") {
			t.Fatalf("event stream drifted\ngot:\n%s\nwant:\n%s", output, want)
		}
		if len(result.Order) != 0 {
			t.Fatalf("not_found result should be empty: %v", result)
		}
	})
}
