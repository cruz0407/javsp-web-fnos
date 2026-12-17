package javranking

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// markdown mirrors tests/test_javranking.py::markdown.
func markdown(slug string, rows [][4]string, title string) string {
	lines := []string{
		"# " + title, "",
		"Canonical HTML: " + Base + slug + "/",
		"更新于: 2026-01-02T03:04:05.000Z", "", "## 完整榜单", "",
		"| Rank | Code | Title | Video |", "| ---: | --- | --- | --- |",
	}
	for _, row := range rows {
		video := ""
		if row[3] != "" {
			video = fmt.Sprintf("[查看榜单](%svideos/%s/)", Site, row[3])
		}
		lines = append(lines, fmt.Sprintf("| %s | %s | %s | %s |", row[0], row[1], row[2], video))
	}
	return strings.Join(lines, "\n") + "\n"
}

func awardedMarkdown(ids []string) string {
	var b strings.Builder
	b.WriteString("# 全站神作总榜 TOP 100\n\nCanonical HTML: " + Site + AwardedSlug + "/\n\n")
	b.WriteString("- [算法](" + Site + "algorithm.md)\n")
	for _, key := range ids {
		b.WriteString("- [作品](" + Site + "videos/" + key + "/)\n")
	}
	return b.String()
}

func detailHTML(code, cover string) string {
	script := ""
	if cover != "" {
		payload, _ := json.Marshal(map[string]any{"@type": "Movie", "image": cover})
		script = `<script type="application/ld+json">` + string(payload) + `</script>`
	}
	return fmt.Sprintf(`<html><p class="video-code">%s</p>%s</html>`, code, script)
}

func boardPageHTML(covers map[string]string) string {
	type film struct {
		Code     string `json:"code"`
		CoverURL string `json:"coverUrl"`
	}
	films := make([]film, 0, len(covers))
	for _, code := range sortedKeys(covers) {
		films = append(films, film{Code: code, CoverURL: covers[code]})
	}
	payload, _ := json.Marshal(films)
	return `<html><script type="application/json" data-films-json>` + string(payload) + `</script></html>`
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	for i := 0; i < len(keys); i++ {
		for j := i + 1; j < len(keys); j++ {
			if keys[j] < keys[i] {
				keys[i], keys[j] = keys[j], keys[i]
			}
		}
	}
	return keys
}

func monthIndexMarkdown(months []string) string {
	lines := []string{"# 榜单目录", "", "Canonical HTML: " + Base, ""}
	for _, period := range months {
		lines = append(lines, fmt.Sprintf("- [DMM](%sdmm-monthly-%s/) · Markdown: %sdmm-monthly-%s.md",
			Base, period, Base, period))
	}
	return strings.Join(lines, "\n") + "\n"
}

func idList(count int) []string {
	ids := make([]string, 0, count)
	for i := 1; i <= count; i++ {
		ids = append(ids, fmt.Sprintf("%d", i))
	}
	return ids
}

func intPtr(value int) *int { return &value }

// setMinItems overrides MinItems for one test and restores it afterwards.
func setMinItems(t *testing.T, values map[string]int) {
	t.Helper()
	saved := MinItems
	merged := map[string]int{}
	for k, v := range saved {
		merged[k] = v
	}
	for k, v := range values {
		merged[k] = v
	}
	MinItems = merged
	t.Cleanup(func() { MinItems = saved })
}

func setMonthlyMin(t *testing.T, value int) {
	t.Helper()
	saved := MonthlyMinItems
	MonthlyMinItems = value
	t.Cleanup(func() { MonthlyMinItems = saved })
}

func setDetailDelay(t *testing.T, seconds float64) {
	t.Helper()
	saved := DetailDelaySeconds
	DetailDelaySeconds = seconds
	t.Cleanup(func() { DetailDelaySeconds = saved })
}

func noSleep(time.Duration) {}

// recordingFetcher captures requested URLs and returns canned pages. It is
// safe for the concurrent awarded detail workers.
type recordingFetcher struct {
	mu    sync.Mutex
	urls  []string
	fetch func(url string) (string, error)
}

func (f *recordingFetcher) call(url string) (string, error) {
	f.mu.Lock()
	f.urls = append(f.urls, url)
	f.mu.Unlock()
	return f.fetch(url)
}

func (f *recordingFetcher) snapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.urls...)
}

func writeRaw(path, content string) error {
	return os.WriteFile(path, []byte(content), 0o644)
}

func readRaw(path string) (string, error) {
	data, err := os.ReadFile(path)
	return string(data), err
}

// waitForSyncIdle blocks until any in-flight async refresh of sync finishes.
// t.Cleanup functions run LIFO, so a cleanup registered after t.TempDir()
// waits here before RemoveAll runs: this keeps a background _run goroutine
// from writing schedule JSON into the temp directory while it is being
// removed (CI Linux: "directory not empty").
func waitForSyncIdle(t *testing.T, sync *JavRankingSync) {
	t.Helper()
	if sync == nil {
		return
	}
	if sync.Wait(10*time.Second) != nil {
		return
	}
	sync.mu.Lock()
	running := sync.running
	sync.mu.Unlock()
	if running {
		t.Errorf("javranking sync still running at test cleanup")
	}
}

// newTestSync builds a JavRankingSync and guarantees the test waits for any
// async refresh it starts before the test's temp directories are removed.
func newTestSync(t *testing.T, path string, cache RankingCacheReader, clock func() float64, monthly *MonthlyCatalog) *JavRankingSync {
	t.Helper()
	sync := NewJavRankingSync(path, cache, clock, monthly)
	t.Cleanup(func() { waitForSyncIdle(t, sync) })
	return sync
}

// trackServiceSync registers a cleanup that waits for service.Sync at test
// end. The field is resolved during cleanup, so tests may replace
// service.Sync after New(...) and still get the wait.
func trackServiceSync(t *testing.T, service *Service) {
	t.Helper()
	t.Cleanup(func() {
		if service == nil {
			return
		}
		waitForSyncIdle(t, service.Sync)
	})
}
