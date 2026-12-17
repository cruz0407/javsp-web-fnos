package javranking

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

type cacheCall struct {
	source  string
	period  string
	refresh bool
}

type fakeCache struct {
	mu      sync.Mutex
	calls   []cacheCall
	fail    map[string]bool
	started chan struct{}
	block   chan struct{}
}

func (f *fakeCache) Get(source string, period *string, refresh bool) (map[string]any, error) {
	resolved := ""
	if period != nil {
		resolved = *period
	}
	f.mu.Lock()
	f.calls = append(f.calls, cacheCall{source: source, period: resolved, refresh: refresh})
	f.mu.Unlock()
	if f.started != nil {
		select {
		case f.started <- struct{}{}:
		default:
		}
	}
	if f.block != nil {
		<-f.block
	}
	if f.fail[source] {
		return nil, errors.New("来源超时")
	}
	return map[string]any{
		"items": []any{map[string]any{"code": "ABC-001", "rank": 1}},
		"stale": false, "error": "",
	}, nil
}

func (f *fakeCache) snapshot() []cacheCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]cacheCall{}, f.calls...)
}

func (f *fakeCache) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = nil
}

func utc(year int, month time.Month, day, hour, minute int) time.Time {
	return time.Date(year, month, day, hour, minute, 0, 0, time.UTC)
}

func TestDisabledAndNonMatchingCronSubmitNothing(t *testing.T) {
	cache := &fakeCache{}
	sync := NewJavRankingSync(t.TempDir()+"/schedule.json", cache, func() float64 { return 1000 }, nil)
	if _, err := sync.Configure(false, "20 4 * * 1"); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if sync.Tick(utc(2026, 12, 7, 4, 20)) {
		t.Fatal("disabled schedule started work")
	}
	if _, err := sync.Configure(true, "20 4 * * 1"); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if sync.Tick(utc(2026, 12, 7, 4, 21)) {
		t.Fatal("non-matching minute started work")
	}
	if calls := cache.snapshot(); len(calls) != 0 {
		t.Fatalf("cache calls = %v", calls)
	}
}

func TestCronClaimRunsFourBoardsOncePerMinute(t *testing.T) {
	cache := &fakeCache{}
	path := t.TempDir() + "/schedule.json"
	sync := NewJavRankingSync(path, cache, func() float64 { return 1000 }, nil)
	sync.Now = func() time.Time { return utc(2026, 12, 7, 4, 20) }
	if _, err := sync.Configure(true, "20 4 * * 1"); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if !sync.Tick(utc(2026, 12, 7, 4, 20)) {
		t.Fatal("matching minute did not start work")
	}
	result := sync.Wait(3 * time.Second)
	if result == nil {
		t.Fatal("Wait returned nil")
	}
	if result.Results.Len() != 4 {
		t.Fatalf("results = %d want 4", result.Results.Len())
	}
	calls := cache.snapshot()
	if len(calls) != 4 {
		t.Fatalf("cache calls = %d want 4", len(calls))
	}
	for i, board := range Boards {
		want := SourceID(board)
		if calls[i].source != want || calls[i].period != Period || !calls[i].refresh {
			t.Fatalf("call[%d] = %+v want %s/%s refresh", i, calls[i], want, Period)
		}
	}
	if sync.Tick(utc(2026, 12, 7, 4, 20)) {
		t.Fatal("same minute claimed twice")
	}
	settings := sync.Settings()
	if !settings.Enabled {
		t.Fatal("settings disabled after configure")
	}
	if settings.LastRunAt == nil || settings.LastRunAt == "" {
		t.Fatalf("last_run_at = %v", settings.LastRunAt)
	}
	if !strings.Contains(settings.LastResult, "已刷新 4/4") {
		t.Fatalf("last_result = %q", settings.LastResult)
	}
	if settings.LastRunKey != "2026-12-07T04:20" {
		t.Fatalf("last_run_key = %q", settings.LastRunKey)
	}
}

func TestManualRefreshKeepsOtherBoardsWhenOneFails(t *testing.T) {
	cache := &fakeCache{fail: map[string]bool{"javranking_awarded": true}}
	sync := NewJavRankingSync(t.TempDir()+"/schedule.json", cache, func() float64 { return 1000 }, nil)
	if !sync.RefreshAll() {
		t.Fatal("RefreshAll did not start")
	}
	result := sync.Wait(3 * time.Second)
	if result == nil {
		t.Fatal("Wait returned nil")
	}
	if result.Results.Len() != 3 {
		t.Fatalf("results = %d want 3", result.Results.Len())
	}
	if _, ok := result.Errors.Get("javranking_awarded"); !ok {
		t.Fatalf("errors = %v", result.Errors.Keys())
	}
	value, _ := result.Errors.Get("javranking_awarded")
	if value != "来源超时" {
		t.Fatalf("error value = %v", value)
	}
	if !strings.Contains(result.Message, "已刷新 3/4") || !strings.Contains(result.Message, "失败：") {
		t.Fatalf("message = %q", result.Message)
	}
	settings := sync.Settings()
	if len(settings.LastFailed) != 1 {
		t.Fatalf("last_failed = %v", settings.LastFailed)
	}
	if text, _ := settings.LastFailed[0].(string); !strings.Contains(text, "来源超时") {
		t.Fatalf("last_failed[0] = %v", settings.LastFailed[0])
	}
}

func TestRefreshAllRejectsConcurrentRun(t *testing.T) {
	cache := &fakeCache{started: make(chan struct{}, 1), block: make(chan struct{})}
	sync := NewJavRankingSync(t.TempDir()+"/schedule.json", cache, func() float64 { return 1000 }, nil)
	if !sync.RefreshAll() {
		t.Fatal("first RefreshAll refused")
	}
	<-cache.started
	settings := sync.Settings()
	if !settings.Refreshing {
		t.Fatalf("refreshing = false while worker blocked")
	}
	if sync.RefreshAll() {
		t.Fatal("second RefreshAll started while running")
	}
	close(cache.block)
	if result := sync.Wait(3 * time.Second); result == nil {
		t.Fatal("Wait returned nil")
	}
	if sync.Settings().Refreshing {
		t.Fatal("refreshing stayed true after wait")
	}
	if sync.Wait(3*time.Second) == nil {
		t.Fatal("Wait should return the last result")
	}
}

func TestInvalidCronIsRejected(t *testing.T) {
	sync := NewJavRankingSync(t.TempDir()+"/schedule.json", &fakeCache{}, nil, nil)
	_, err := sync.Configure(true, "* * *")
	if err == nil || !strings.Contains(err.Error(), "Cron 表达式无效") {
		t.Fatalf("invalid cron err = %v", err)
	}
}

func TestConfigureEmptyCronFallsBackAndWhitespaceIsInvalid(t *testing.T) {
	path := t.TempDir() + "/schedule.json"
	sync := NewJavRankingSync(path, &fakeCache{}, nil, nil)
	settings, err := sync.Configure(true, "")
	if err != nil || settings.Cron != DefaultCron {
		t.Fatalf("empty cron = %v %v", settings, err)
	}
	if _, err := sync.Configure(true, "   "); err == nil || !strings.Contains(err.Error(), "Cron 表达式无效") {
		t.Fatalf("whitespace cron err = %v", err)
	}
}

func TestConfigurePreservesExistingKeysInOrder(t *testing.T) {
	path := t.TempDir() + "/schedule.json"
	// Seed a file with a known insertion order so the assertion is deterministic.
	seed := `{"custom":"kept","enabled":false,"cron":"20 4 * * 1"}`
	if err := writeRaw(path, seed); err != nil {
		t.Fatalf("write seed: %v", err)
	}
	sync := NewJavRankingSync(path, &fakeCache{}, nil, nil)
	if _, err := sync.Configure(true, "0 5 * * *"); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	data, err := readRaw(path)
	if err != nil {
		t.Fatalf("read schedule: %v", err)
	}
	want := "{\n  \"custom\": \"kept\",\n  \"enabled\": true,\n  \"cron\": \"0 5 * * *\"\n}"
	if data != want {
		t.Fatalf("schedule file\n got=%q\nwant=%q", data, want)
	}
}

func TestSchedulerRefreshesOnlyCurrentOrLatestMonth(t *testing.T) {
	cache := &fakeCache{}
	path := t.TempDir() + "/schedule.json"
	pages := []string{monthIndexMarkdown([]string{"2026-11", "2026-10"})}
	catalog := NewMonthlyCatalog("", func(string) (string, error) {
		return pages[len(pages)-1], nil
	}, func() float64 { return 1000 }, 3600)
	sync := NewJavRankingSync(path, cache, func() float64 { return 1000 }, catalog)
	sync.Now = func() time.Time { return utc(2026, 12, 14, 4, 20) }
	if _, err := sync.Configure(true, "20 4 * * 1"); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if !sync.Tick(utc(2026, 12, 14, 4, 20)) {
		t.Fatal("tick did not start")
	}
	result := sync.Wait(3 * time.Second)
	if result == nil {
		t.Fatal("Wait nil")
	}
	if calls := filterCalls(cache.snapshot(), MonthlySource); len(calls) != 1 ||
		calls[0].period != "2026-11" || !calls[0].refresh {
		t.Fatalf("monthly calls = %v", calls)
	}
	if result.Results.Len() != 5 || !strings.Contains(result.Message, "已刷新 5/5") {
		t.Fatalf("result = %v / %q", result.Results.Keys(), result.Message)
	}

	pages = append(pages, monthIndexMarkdown([]string{"2027-01", "2026-12", "2026-11"}))
	cache.reset()
	sync.Now = func() time.Time { return utc(2027, 1, 11, 4, 20) }
	if !sync.Tick(utc(2027, 1, 11, 4, 20)) {
		t.Fatal("second tick did not start")
	}
	if result = sync.Wait(3 * time.Second); result == nil {
		t.Fatal("Wait nil for second tick")
	}
	if calls := filterCalls(cache.snapshot(), MonthlySource); len(calls) != 1 || calls[0].period != "2027-01" {
		t.Fatalf("monthly calls (new month) = %v", calls)
	}

	pages = append(pages, monthIndexMarkdown([]string{"2026-10", "2026-08"}))
	held := NewMonthlyCatalog("", func(string) (string, error) {
		return pages[len(pages)-1], nil
	}, func() float64 { return 1000 }, 3600)
	missing := NewJavRankingSync(path, cache, func() float64 { return 1000 }, held)
	missing.Now = func() time.Time { return utc(2027, 2, 8, 4, 20) }
	if _, err := missing.Configure(true, "20 4 * * 1"); err != nil {
		t.Fatalf("Configure missing: %v", err)
	}
	cache.reset()
	if !missing.Tick(utc(2027, 2, 8, 4, 20)) {
		t.Fatal("missing tick did not start")
	}
	if result = missing.Wait(3 * time.Second); result == nil {
		t.Fatal("Wait nil for held tick")
	}
	if calls := filterCalls(cache.snapshot(), MonthlySource); len(calls) != 1 || calls[0].period != "2026-10" {
		t.Fatalf("monthly calls (held months) = %v", calls)
	}
}

func filterCalls(calls []cacheCall, source string) []cacheCall {
	out := make([]cacheCall, 0)
	for _, call := range calls {
		if call.source == source {
			out = append(out, call)
		}
	}
	return out
}

func TestTickWithoutMonthlySkipsMonthlySource(t *testing.T) {
	cache := &fakeCache{}
	sync := NewJavRankingSync(t.TempDir()+"/schedule.json", cache, func() float64 { return 1000 }, nil)
	if _, err := sync.Configure(true, DefaultCron); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if !sync.Tick(utc(2026, 12, 7, 4, 20)) {
		t.Fatal("tick did not start")
	}
	result := sync.Wait(3 * time.Second)
	if result == nil || result.Results.Len() != 4 {
		t.Fatalf("result = %v", result)
	}
	for _, call := range cache.snapshot() {
		if call.source == MonthlySource {
			t.Fatalf("monthly source refreshed without a catalog: %v", call)
		}
	}
}

func TestRunReportsMonthlyCatalogMissingAsError(t *testing.T) {
	cache := &fakeCache{}
	// A directory with no usable monthly links fails parse_month_index.
	catalog := NewMonthlyCatalog("", func(string) (string, error) {
		return "Canonical HTML: " + Base + "\n", nil
	}, func() float64 { return 1000 }, 3600)
	sync := NewJavRankingSync(t.TempDir()+"/schedule.json", cache, func() float64 { return 1000 }, catalog)
	if !sync.RefreshAll() {
		t.Fatal("RefreshAll did not start")
	}
	result := sync.Wait(3 * time.Second)
	if result == nil {
		t.Fatal("Wait nil")
	}
	value, ok := result.Errors.Get(MonthlySource)
	if !ok || value != "JavRanking 目录未列出 DMM 月度榜单" {
		t.Fatalf("monthly error = %v (keys=%v)", value, result.Errors.Keys())
	}
	if result.Results.Len() != 4 || result.Message != "已刷新 4/4 个榜单；失败：javranking_dmm_monthly：JavRanking 目录未列出 DMM 月度榜单" {
		t.Fatalf("result = %v / %q", result.Results.Keys(), result.Message)
	}
	settings := sync.Settings()
	if len(settings.LastFailed) != 1 || settings.LastFailed[0] != "javranking_dmm_monthly：JavRanking 目录未列出 DMM 月度榜单" {
		t.Fatalf("last_failed = %v", settings.LastFailed)
	}
}
