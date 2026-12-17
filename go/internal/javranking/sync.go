package javranking

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/tasks"
)

// RankingCacheReader is the shared cache contract JavRankingSync drives:
// discovery.RankingCache satisfies it (Get(source, period, refresh)).
type RankingCacheReader interface {
	Get(source string, period *string, refresh bool) (map[string]any, error)
}

// ScheduleSettings is the frozen schedule payload (GET/PUT
// /api/discovery/javranking/schedule): enabled, cron, refreshing,
// last_run_key, last_run_at, last_result, last_failed, next_run_at.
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

// RunResult is the value JavRankingSync._run returns (mirrors the Python dict
// with key/results/errors/message; results and errors keep target order).
type RunResult struct {
	Key     string
	Results *pyjson.OrderedMap
	Errors  *pyjson.OrderedMap
	Message string
}

// JavRankingSync mirrors javranking.JavRankingSync: the configurable weekly
// sync compatible with the existing scheduler thread (DEFAULT_CRON 20 4 * * 1).
type JavRankingSync struct {
	Path    string
	Cache   RankingCacheReader
	Clock   func() float64
	Monthly *MonthlyCatalog
	// Now resolves local_now() for next_run_at and default tick time.
	Now func() time.Time

	mu      sync.Mutex
	running bool
	done    chan struct{}
	lastRun *RunResult
}

// NewJavRankingSync builds the sync state for data/javranking-schedule.json.
func NewJavRankingSync(path string, cache RankingCacheReader, clock func() float64, monthly *MonthlyCatalog) *JavRankingSync {
	return &JavRankingSync{Path: path, Cache: cache, Clock: clock, Monthly: monthly}
}

func (s *JavRankingSync) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return tasks.LocalNow()
}

func (s *JavRankingSync) clock() float64 {
	if s.Clock != nil {
		return s.Clock()
	}
	return float64(time.Now().UnixNano()) / 1e9
}

// read mirrors JavRankingSync._read (ordered so writes preserve Python dict
// insertion order).
func (s *JavRankingSync) read() *pyjson.OrderedMap {
	if s.Path == "" {
		return pyjson.NewOrderedMap()
	}
	raw, err := readOrderedJSON(s.Path)
	if err != nil {
		return pyjson.NewOrderedMap()
	}
	if obj, ok := raw.(*pyjson.OrderedMap); ok {
		return obj
	}
	return pyjson.NewOrderedMap()
}

type jsonChange struct {
	key   string
	value any
}

// writeLocked mirrors JavRankingSync._write (callers hold s.mu).
func (s *JavRankingSync) writeLocked(changes ...jsonChange) {
	if s.Path == "" {
		return
	}
	raw := s.read()
	for _, change := range changes {
		raw.Set(change.key, change.value)
	}
	// A read-only data directory keeps the schedule in memory like Python's
	// storage fallback paths; the in-memory value is returned to the caller.
	_ = writeJSONFile(s.Path, raw)
}

func orderedField(raw *pyjson.OrderedMap, key string) any {
	value, _ := raw.Get(key)
	return value
}

// Settings mirrors JavRankingSync.settings.
func (s *JavRankingSync) Settings() ScheduleSettings {
	s.mu.Lock()
	raw := s.read()
	refreshing := s.running
	s.mu.Unlock()
	enabled := pyjson.Truthy(orderedField(raw, "enabled"))
	cron := DefaultCron
	if rawCron := orderedField(raw, "cron"); pyjson.Truthy(rawCron) {
		cron = pyStr(rawCron)
	}
	var nextRun any
	if enabled {
		if err := tasks.ValidateJavrankingCron(cron); err == nil {
			now := s.now()
			if iso := tasks.CronNextISO(cron, now, now.Location()); iso != nil {
				nextRun = *iso
			}
		}
	}
	lastRunAt := strFieldOr(raw, "last_run_at", "")
	var lastRunValue any
	if lastRunAt != "" {
		lastRunValue = lastRunAt
	}
	lastFailed := make([]any, 0)
	if value := orderedField(raw, "last_failed"); value != nil {
		if list, ok := value.([]any); ok {
			lastFailed = list
		}
	}
	return ScheduleSettings{
		Enabled: enabled, Cron: cron, Refreshing: refreshing,
		LastRunKey: strFieldOr(raw, "last_run_key", ""),
		LastRunAt:  lastRunValue,
		LastResult: strFieldOr(raw, "last_result", ""),
		LastFailed: lastFailed,
		NextRunAt:  nextRun,
	}
}

// strFieldOr mirrors `str(raw.get(key) or ”)`.
func strFieldOr(raw *pyjson.OrderedMap, key, fallback string) string {
	value := orderedField(raw, key)
	if !pyjson.Truthy(value) {
		return fallback
	}
	return pyStr(value)
}

// pyStr mirrors str(value) for the JSON scalars stored in these files.
func pyStr(value any) string {
	switch v := value.(type) {
	case nil:
		return "None"
	case string:
		return v
	case bool:
		if v {
			return "True"
		}
		return "False"
	case pyjson.Number:
		return string(v)
	case int:
		return strconv.Itoa(v)
	case float64:
		return pyjson.FormatFloat(v)
	default:
		return fmt.Sprint(v)
	}
}

// Configure mirrors JavRankingSync.configure: cron is trimmed (empty falls
// back to DEFAULT_CRON) and must be a valid 5-field expression; the
// invalid-cron message is frozen.
func (s *JavRankingSync) Configure(enabled bool, cron string) (ScheduleSettings, error) {
	if cron == "" {
		cron = DefaultCron
	}
	cron = strings.TrimSpace(cron)
	if err := tasks.ValidateJavrankingCron(cron); err != nil {
		return ScheduleSettings{}, err
	}
	s.mu.Lock()
	s.writeLocked(jsonChange{"enabled", enabled}, jsonChange{"cron", cron})
	s.mu.Unlock()
	return s.Settings(), nil
}

// Tick mirrors JavRankingSync.tick: submit the boards refresh once per
// matching cron minute. Returns true when work was started.
func (s *JavRankingSync) Tick(now time.Time) bool {
	if now.IsZero() {
		now = s.now()
	}
	s.mu.Lock()
	raw := s.read()
	if !pyjson.Truthy(orderedField(raw, "enabled")) {
		s.mu.Unlock()
		return false
	}
	cron := DefaultCron
	if rawCron := orderedField(raw, "cron"); pyjson.Truthy(rawCron) {
		cron = pyStr(rawCron)
	}
	if !tasks.CronMatch(cron, now, now.Location()) {
		s.mu.Unlock()
		return false
	}
	key := now.Format("2006-01-02T15:04")
	if strFieldOr(raw, "last_run_key", "") == key {
		s.mu.Unlock()
		return false
	}
	if s.running {
		s.mu.Unlock()
		return false
	}
	s.writeLocked(jsonChange{"last_run_key", key})
	s.startLocked(key)
	s.mu.Unlock()
	return true
}

// RefreshAll mirrors JavRankingSync.refresh_all: start a manual refresh;
// false when one is already running.
func (s *JavRankingSync) RefreshAll() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return false
	}
	s.startLocked("manual-" + randomHex(16))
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
// returns its result (nil when nothing ran or the wait timed out).
func (s *JavRankingSync) Wait(timeout time.Duration) *RunResult {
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
func (s *JavRankingSync) run(key string) *RunResult {
	type target struct{ source, period string }
	targets := make([]target, 0, len(Boards)+1)
	for _, board := range Boards {
		targets = append(targets, target{SourceID(board), Period})
	}
	errorsBySource := pyjson.NewOrderedMap()
	if s.Monthly != nil {
		months := s.Monthly.Months(true)
		period := LatestMonth(months, s.now())
		if period != "" {
			// The scheduler refreshes one month, never every cached month.
			targets = append(targets, target{MonthlySource, period})
		} else {
			errorsBySource.Set(MonthlySource, "JavRanking 目录未列出 DMM 月度榜单")
		}
	}
	results := pyjson.NewOrderedMap()
	for _, item := range targets {
		if s.Cache == nil {
			errorsBySource.Set(item.source, "榜单缓存尚未装配")
			continue
		}
		period := item.period
		chart, err := s.Cache.Get(item.source, &period, true)
		if err != nil {
			message := err.Error()
			if message == "" {
				message = fmt.Sprintf("%T", err)
			}
			errorsBySource.Set(item.source, message)
			continue
		}
		items := 0
		switch list := chart["items"].(type) {
		case []any:
			items = len(list)
		case []map[string]any:
			items = len(list)
		}
		stale := pyjson.Truthy(chart["stale"])
		result := pyjson.NewOrderedMap().Set("items", items).Set("stale", stale)
		result.Set("error", strValueOr(chart["error"]))
		results.Set(item.source, result)
	}
	summary := fmt.Sprintf("已刷新 %d/%d 个榜单", results.Len(), len(targets))
	failed := make([]any, 0, errorsBySource.Len())
	if errorsBySource.Len() > 0 {
		parts := make([]string, 0, errorsBySource.Len())
		for _, name := range errorsBySource.Keys() {
			value, _ := errorsBySource.Get(name)
			entry := name + "：" + pyStr(value)
			parts = append(parts, entry)
			failed = append(failed, entry)
		}
		summary += "；失败：" + strings.Join(parts, "；")
	}
	timestamp := time.Unix(int64(s.clock()), 0).UTC().Format("2006-01-02T15:04:05+00:00")
	s.mu.Lock()
	s.writeLocked(
		jsonChange{"last_run_at", timestamp},
		jsonChange{"last_result", summary},
		jsonChange{"last_failed", failed},
	)
	s.mu.Unlock()
	return &RunResult{Key: key, Results: results, Errors: errorsBySource, Message: summary}
}

// strValueOr mirrors `chart.get('error') or ”`.
func strValueOr(value any) string {
	if !pyjson.Truthy(value) {
		return ""
	}
	return pyStr(value)
}

func randomHex(nbytes int) string {
	buf := make([]byte, nbytes)
	if _, err := rand.Read(buf); err != nil {
		return time.Now().Format("150405.000000")
	}
	return hex.EncodeToString(buf)
}
