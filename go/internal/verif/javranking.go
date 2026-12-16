package verif

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/tasks"
)

// JavRanking constants frozen from javsp_web/javranking.py.
const (
	JavRankingSite        = "https://javranking.cc/zh-hans/"
	JavRankingBase        = JavRankingSite + "rankings/"
	JavRankingIndexURL    = JavRankingBase + "index.md"
	JavRankingAwardedSlug = "most-awarded-videos"
	JavRankingTopCount    = 100
	JavRankingPeriod      = "all"
	JavRankingDefaultCron = "20 4 * * 1"
	JavRankingDetailDelay = 0.35
	JavRankingWorkers     = 6
	JavRankingLimitBytes  = 2 * 1024 * 1024
	JavRankingUserAgent   = "JavSP-Web-JavRanking/1.0"
	JavRankingMonthlySrc  = "javranking_dmm_monthly"
	JavRankingMonthlySlug = "dmm_monthly"
	JavRankingMonthlyName = "JavRanking · DMM 月度热销"
	JavRankingMonthlyMin  = 80
	JavRankingMonthsTTL   = 3600.0
)

// JavRankingBoard mirrors one javranking.BOARDS entry.
type JavRankingBoard struct {
	List     string
	Slug     string
	Name     string
	Title    string
	MinItems int
}

// JavRankingBoards preserves the upstream BOARDS order.
var JavRankingBoards = []JavRankingBoard{
	{List: "dmm_weekly", Slug: "dmm-weekly", Name: "DMM 本周热销", Title: "JavRanking · DMM 本周热销", MinItems: 70},
	{List: "weekly_hot", Slug: "javranking-hottest-top250-weekly", Name: "JavRanking 本周热播", Title: "JavRanking · 本周热播", MinItems: 200},
	{List: "javlibrary", Slug: "javlibrary-top250", Name: "JavLibrary TOP250", Title: "JavRanking · JavLibrary TOP250", MinItems: 200},
	{List: "awarded", Slug: JavRankingAwardedSlug, Name: "全站神作总榜 TOP 100", Title: "JavRanking · 神作 TOP100", MinItems: JavRankingTopCount},
}

// JavRankingSourceID mirrors javranking.source_id.
func JavRankingSourceID(board JavRankingBoard) string {
	return "javranking_" + board.List
}

// JavRankingSources mirrors javranking.SOURCES (the four boards, period "all").
func JavRankingSources() []map[string]any {
	sources := make([]map[string]any, 0, len(JavRankingBoards))
	for _, board := range JavRankingBoards {
		sources = append(sources, map[string]any{
			"id": JavRankingSourceID(board), "name": board.Title,
			"periods": []string{JavRankingPeriod}, "default_period": JavRankingPeriod,
		})
	}
	return sources
}

var (
	javRankingMonthRE     = regexp.MustCompile(`^(\d{4})-(\d{2})$`)
	javRankingMonthLinkRE = regexp.MustCompile(`dmm-monthly-(\d{4})-(\d{2})\.md`)
)

// MonthPeriod mirrors javranking.month_period: a strict YYYY-MM period or "".
func MonthPeriod(value any) string {
	text, ok := value.(string)
	if !ok {
		return ""
	}
	match := javRankingMonthRE.FindStringSubmatch(text)
	if match == nil {
		return ""
	}
	year := atoiSafe(match[1])
	month := atoiSafe(match[2])
	if year < 2000 || year > 2100 || month < 1 || month > 12 {
		return ""
	}
	return fmt.Sprintf("%04d-%02d", year, month)
}

func atoiSafe(text string) int {
	value := 0
	for i := 0; i < len(text); i++ {
		if text[i] < '0' || text[i] > '9' {
			return -1
		}
		value = value*10 + int(text[i]-'0')
	}
	return value
}

// ParseMonthIndex mirrors javranking.parse_month_index: the directory page must
// declare its canonical URL and list at least one dmm-monthly-YYYY-MM.md board.
func ParseMonthIndex(content string) ([]string, error) {
	canonical := false
	for _, line := range strings.Split(content, "\n") {
		if strings.TrimSpace(line) == "Canonical HTML: "+JavRankingBase {
			canonical = true
			break
		}
	}
	if !canonical {
		return nil, errors.New("未收到 JavRanking 榜单目录")
	}
	months := map[string]bool{}
	for _, match := range javRankingMonthLinkRE.FindAllStringSubmatch(content, -1) {
		if period := MonthPeriod(match[1] + "-" + match[2]); period != "" {
			months[period] = true
		}
	}
	if len(months) == 0 {
		return nil, errors.New("JavRanking 目录未列出 DMM 月度榜单")
	}
	out := make([]string, 0, len(months))
	for period := range months {
		out = append(out, period)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(out)))
	return out, nil
}

// MonthlyCatalog mirrors javranking.MonthlyCatalog: discover the published
// monthly boards without breaking cached periods. A successful listing is
// persisted so a blocked directory page still advertises cached months.
type MonthlyCatalog struct {
	Path  string
	Fetch func(url string) (string, error)
	Clock func() float64
	TTL   float64
	Data  *tasks.DataStore

	mu      sync.Mutex
	known   []string
	checked float64
	loaded  bool
}

// NewMonthlyCatalog builds the monthly catalogue (path "" keeps it memory-only).
func NewMonthlyCatalog(path string, fetch func(string) (string, error), clock func() float64, data *tasks.DataStore) *MonthlyCatalog {
	if clock == nil {
		clock = defaultClock
	}
	return &MonthlyCatalog{Path: path, Fetch: fetch, Clock: clock, TTL: JavRankingMonthsTTL, Data: data}
}

func defaultClock() float64 { return float64(time.Now().UnixNano()) / 1e9 }

func (c *MonthlyCatalog) loadSaved() ([]string, float64) {
	if c.Path == "" {
		return nil, 0
	}
	var raw map[string]any
	if c.Data != nil {
		if value, ok := c.Data.ReadJSONFallback(c.Path, nil).(map[string]any); ok {
			raw = value
		}
	}
	if raw == nil {
		return nil, 0
	}
	list, ok := raw["months"].([]any)
	if !ok {
		return nil, 0
	}
	set := map[string]bool{}
	for _, value := range list {
		if period := MonthPeriod(value); period != "" {
			set[period] = true
		}
	}
	months := make([]string, 0, len(set))
	for period := range set {
		months = append(months, period)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(months)))
	checked := 0.0
	if value, ok := raw["timestamp"].(float64); ok {
		checked = value
	}
	return months, checked
}

func (c *MonthlyCatalog) storeSaved(months []string, timestamp float64) {
	if c.Path == "" {
		return
	}
	payload := pyjson.NewOrderedMap().Set("timestamp", timestamp)
	list := make([]any, 0, len(months))
	for _, month := range months {
		list = append(list, month)
	}
	payload.Set("months", list)
	if c.Data != nil {
		_ = c.Data.WriteJSON(c.Path, payload)
	}
}

// Months mirrors monthly_catalog.months(refresh=...).
func (c *MonthlyCatalog) Months(refresh bool) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.loaded {
		c.known, c.checked = c.loadSaved()
		c.loaded = true
	}
	now := c.Clock()
	ttl := c.TTL
	if ttl <= 0 {
		ttl = JavRankingMonthsTTL
	}
	if c.Fetch == nil || (!refresh && now < c.checked+ttl) {
		return append([]string{}, c.known...)
	}
	content, err := c.Fetch(JavRankingIndexURL)
	if err == nil {
		if found, parseErr := ParseMonthIndex(content); parseErr == nil {
			c.known = found
			c.checked = now
			c.storeSaved(found, now)
			return append([]string{}, found...)
		}
	}
	// Do not retry a blocked directory on every ranking request.
	c.checked = now
	return append([]string{}, c.known...)
}

// Latest mirrors MonthlyCatalog.latest: prefer the current calendar month,
// else the newest published month.
func (c *MonthlyCatalog) Latest(months []string, today time.Time) string {
	if len(months) == 0 {
		return ""
	}
	current := today.Format("2006-01")
	for _, month := range months {
		if month == current {
			return current
		}
	}
	return months[0]
}

// JavRankingSync mirrors javranking.JavRankingSync: the configurable weekly sync
// compatible with the existing scheduler thread. Refresh is the injected chart
// refresh (RankingCache.Get(source, period, refresh=true)).
type JavRankingSync struct {
	Path    string
	Refresh func(source, period string) (map[string]any, error)
	Monthly *MonthlyCatalog
	Clock   func() time.Time
	// Location resolves "next_run_at" like javranking.local_now().
	Location *time.Location
	Data     *tasks.DataStore

	mu      sync.Mutex
	running bool
	done    chan struct{}
	lastRun map[string]any
}

// NewJavRankingSync builds the sync state for data/javranking-schedule.json.
func NewJavRankingSync(path string, refresh func(string, string) (map[string]any, error), monthly *MonthlyCatalog, data *tasks.DataStore) *JavRankingSync {
	return &JavRankingSync{Path: path, Refresh: refresh, Monthly: monthly, Data: data}
}

func (s *JavRankingSync) now() time.Time {
	if s.Clock != nil {
		return s.Clock()
	}
	return tasks.LocalNow()
}

func (s *JavRankingSync) location() *time.Location {
	if s.Location != nil {
		return s.Location
	}
	return s.now().Location()
}

func (s *JavRankingSync) read() map[string]any {
	if s.Data == nil || s.Path == "" {
		return map[string]any{}
	}
	if raw, ok := s.Data.ReadJSONFallback(s.Path, nil).(map[string]any); ok {
		return raw
	}
	return map[string]any{}
}

func (s *JavRankingSync) write(changes map[string]any) map[string]any {
	raw := s.read()
	for key, value := range changes {
		raw[key] = value
	}
	if s.Data != nil && s.Path != "" {
		_ = s.Data.WriteJSON(s.Path, raw)
	}
	return raw
}

// ScheduleSettings is the frozen GET /api/discovery/javranking/schedule payload
// (enabled, cron, refreshing, last_run_key, last_run_at, last_result,
// last_failed, next_run_at).
type ScheduleSettings struct {
	Enabled    bool   `json:"enabled"`
	Cron       string `json:"cron"`
	Refreshing bool   `json:"refreshing"`
	LastRunKey string `json:"last_run_key"`
	LastRunAt  any    `json:"last_run_at"`
	LastResult string `json:"last_result"`
	LastFailed []any  `json:"last_failed"`
	NextRunAt  any    `json:"next_run_at"`
}

// Settings mirrors JavRankingSync.settings.
func (s *JavRankingSync) Settings() ScheduleSettings {
	s.mu.Lock()
	raw := s.read()
	refreshing := s.running
	clock := s.now()
	location := s.location()
	s.mu.Unlock()
	enabled, _ := raw["enabled"].(bool)
	cron := strings.TrimSpace(textValue(raw["cron"]))
	if cron == "" {
		cron = JavRankingDefaultCron
	}
	var nextRun any
	if enabled {
		if err := tasks.ValidateJavrankingCron(cron); err == nil {
			if iso := tasks.CronNextISO(cron, clock.In(location), location); iso != nil {
				nextRun = *iso
			}
		}
	}
	lastRunAt := textValue(raw["last_run_at"])
	var lastRunValue any
	if lastRunAt != "" {
		lastRunValue = lastRunAt
	}
	lastFailed := make([]any, 0, 4)
	if list, ok := raw["last_failed"].([]any); ok {
		lastFailed = list
	}
	return ScheduleSettings{
		Enabled: enabled, Cron: cron, Refreshing: refreshing,
		LastRunKey: textValue(raw["last_run_key"]), LastRunAt: lastRunValue,
		LastResult: textValue(raw["last_result"]), LastFailed: lastFailed, NextRunAt: nextRun,
	}
}

func textValue(value any) string {
	if value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	return fmt.Sprint(value)
}

// Configure mirrors JavRankingSync.configure: cron is trimmed (empty -> default)
// and must be a valid 5-field expression; the invalid-cron message is frozen.
func (s *JavRankingSync) Configure(enabled bool, cron string) (ScheduleSettings, error) {
	cron = strings.TrimSpace(cron)
	if cron == "" {
		cron = JavRankingDefaultCron
	}
	if err := tasks.ValidateJavrankingCron(cron); err != nil {
		return ScheduleSettings{}, err
	}
	s.mu.Lock()
	s.write(map[string]any{"enabled": enabled, "cron": cron})
	s.mu.Unlock()
	return s.Settings(), nil
}

// Tick mirrors JavRankingSync.tick: submit the board refresh once per matching
// cron minute. Returns true when work was started.
func (s *JavRankingSync) Tick(now time.Time) bool {
	s.mu.Lock()
	raw := s.read()
	enabled, _ := raw["enabled"].(bool)
	if !enabled {
		s.mu.Unlock()
		return false
	}
	cron := strings.TrimSpace(textValue(raw["cron"]))
	if cron == "" {
		cron = JavRankingDefaultCron
	}
	if !tasks.CronMatch(cron, now, now.Location()) {
		s.mu.Unlock()
		return false
	}
	key := now.Format("2006-01-02T15:04")
	if textValue(raw["last_run_key"]) == key {
		s.mu.Unlock()
		return false
	}
	if s.running {
		s.mu.Unlock()
		return false
	}
	s.write(map[string]any{"last_run_key": key})
	s.startLocked(key)
	s.mu.Unlock()
	return true
}

// RefreshAll mirrors JavRankingSync.refresh_all: start a manual refresh; false
// when one is already running.
func (s *JavRankingSync) RefreshAll() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return false
	}
	s.startLocked("manual-" + randomHex(32))
	return true
}

// startLocked launches the async refresh (callers hold s.mu).
func (s *JavRankingSync) startLocked(key string) {
	done := make(chan struct{})
	s.done = done
	s.running = true
	go func() {
		result := s.run(key)
		s.mu.Lock()
		s.lastRun = result
		s.running = false
		close(done)
		s.mu.Unlock()
	}()
}

// Wait blocks until the running refresh finishes (or timeout elapses) and
// returns its result (nil when nothing ran).
func (s *JavRankingSync) Wait(timeout time.Duration) map[string]any {
	s.mu.Lock()
	done := s.done
	s.mu.Unlock()
	if done == nil {
		return nil
	}
	if timeout <= 0 {
		<-done
	} else {
		select {
		case <-done:
		case <-time.After(timeout):
			return nil
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastRun
}

// run mirrors JavRankingSync._run: refresh the four boards (plus the current or
// latest monthly board) and record the summary/last_failed.
func (s *JavRankingSync) run(key string) map[string]any {
	type target struct{ source, period string }
	targets := make([]target, 0, len(JavRankingBoards)+1)
	for _, board := range JavRankingBoards {
		targets = append(targets, target{JavRankingSourceID(board), JavRankingPeriod})
	}
	errorsBySource := pyjson.NewOrderedMap()
	if s.Monthly != nil {
		months := s.Monthly.Months(true)
		period := s.Monthly.Latest(months, s.now())
		if period != "" {
			// The scheduler refreshes one month, never every cached month.
			targets = append(targets, target{JavRankingMonthsSource(), period})
		} else {
			errorsBySource.Set(JavRankingMonthlySrc, "JavRanking 目录未列出 DMM 月度榜单")
		}
	}
	results := pyjson.NewOrderedMap()
	for _, item := range targets {
		if s.Refresh == nil {
			errorsBySource.Set(item.source, "JavRanking 榜单来源尚未装配")
			continue
		}
		chart, err := s.Refresh(item.source, item.period)
		if err != nil {
			message := err.Error()
			if message == "" {
				message = "JavRankingError"
			}
			errorsBySource.Set(item.source, message)
			continue
		}
		items := 0
		if list, ok := chart["items"].([]any); ok {
			items = len(list)
		}
		stale, _ := chart["stale"].(bool)
		result := pyjson.NewOrderedMap().Set("items", items).Set("stale", stale)
		result.Set("error", textValue(chart["error"]))
		results.Set(item.source, result)
	}
	summary := fmt.Sprintf("已刷新 %d/%d 个榜单", len(results.Keys()), len(targets))
	failed := make([]any, 0, len(errorsBySource.Keys()))
	if len(errorsBySource.Keys()) > 0 {
		parts := make([]string, 0, len(errorsBySource.Keys()))
		for _, name := range errorsBySource.Keys() {
			value, _ := errorsBySource.Get(name)
			entry := name + "：" + textValue(value)
			parts = append(parts, entry)
			failed = append(failed, entry)
		}
		summary += "；失败：" + strings.Join(parts, "；")
	}
	timestamp := s.now().UTC().Format("2006-01-02T15:04:05+00:00")
	s.mu.Lock()
	s.write(map[string]any{
		"last_run_at": timestamp, "last_result": summary, "last_failed": failed,
	})
	s.mu.Unlock()
	return map[string]any{"key": key, "results": results, "errors": errorsBySource, "message": summary}
}

// JavRankingMonthsSource is the monthly board source id.
func JavRankingMonthsSource() string { return JavRankingMonthlySrc }

func randomHex(nbytes int) string {
	buf := make([]byte, nbytes)
	if _, err := rand.Read(buf); err != nil {
		return time.Now().Format("150405.000000")
	}
	return hex.EncodeToString(buf)
}
