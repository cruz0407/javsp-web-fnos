package tasks

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/robfig/cron/v3"
)

// Cron validation messages (exact Chinese contract strings from Python).
const (
	AutoScrapeCronMessage = "Cron 表达式无效，请使用标准五段格式，例如：0 2 * * *"
	JavrankingCronMessage = "Cron 表达式无效，请使用标准五段格式，例如：20 4 * * 1"
	FnosCronMessage       = "cron 表达式无效（需要 5 段，例如 5 2 * * *）"
)

// Scheduler tick cycles mirrored from inventory §4.6.
const (
	AutoScrapeInterval       = 10 * time.Second
	SubscriptionInterval     = 10 * time.Second
	JavrankingInterval       = 10 * time.Second
	CookieCloudInterval      = 15 * time.Second
	UpdaterInterval          = 60 * time.Second
	SourceHealthInterval     = 5 * time.Second
	SourceHealthInitialDelay = 20 * time.Second
	SubscriptionsCheckPeriod = 6 * time.Hour
	FnosBridgeTZDefault      = "Asia/Shanghai"
	FnosBridgeCronDefault    = "5 2 * * *"
	JavrankingDefaultCron    = "20 4 * * 1"
)

var fiveFieldParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

// CronSchedule parses a standard 5-field cron expression with robfig/cron/v3.
// Descriptors and seconds fields are rejected, matching croniter.is_valid
// usage in auto-scrape/javranking/fnos settings.
func CronSchedule(expr string) (cron.Schedule, error) {
	fields := strings.Fields(strings.TrimSpace(expr))
	if len(fields) != 5 {
		return nil, errors.New("invalid cron")
	}
	return fiveFieldParser.Parse(strings.TrimSpace(expr))
}

// ValidateCron returns message when expr is not a valid 5-field cron.
func ValidateCron(expr, message string) error {
	if _, err := CronSchedule(expr); err != nil {
		return errors.New(message)
	}
	return nil
}

// ValidateAutoScrapeCron mirrors server._validate_auto_scrape_schedule.
func ValidateAutoScrapeCron(expr string) error {
	return ValidateCron(expr, AutoScrapeCronMessage)
}

// ValidateJavrankingCron mirrors javranking sync.configure.
func ValidateJavrankingCron(expr string) error {
	return ValidateCron(expr, JavrankingCronMessage)
}

// ValidateFnosCron mirrors fnos_bridge/config.py BridgeSettings.validate.
func ValidateFnosCron(expr string) error {
	if len(strings.Fields(strings.TrimSpace(expr))) != 5 {
		return errors.New(FnosCronMessage)
	}
	return ValidateCron(expr, FnosCronMessage)
}

// BridgeLocation resolves JAVSP_FNOS_TZ (default Asia/Shanghai).
func BridgeLocation() *time.Location {
	name := strings.TrimSpace(os.Getenv("JAVSP_FNOS_TZ"))
	if name == "" {
		name = FnosBridgeTZDefault
	}
	if loc, err := time.LoadLocation(name); err == nil {
		return loc
	}
	if loc, err := time.LoadLocation(FnosBridgeTZDefault); err == nil {
		return loc
	}
	return time.FixedZone("CST", 8*3600)
}

// CronNext computes the next occurrence strictly after from in loc.
func CronNext(expr string, from time.Time, loc *time.Location) (time.Time, bool) {
	schedule, err := CronSchedule(expr)
	if err != nil {
		return time.Time{}, false
	}
	if loc == nil {
		loc = LocalNow().Location()
	}
	return schedule.Next(from.In(loc)), true
}

// CronNextISO mirrors _schedule_next_run's isoformat(timespec="minutes").
func CronNextISO(expr string, from time.Time, loc *time.Location) *string {
	next, ok := CronNext(expr, from, loc)
	if !ok {
		return nil
	}
	text := next.Format("2006-01-02T15:04-07:00")
	return &text
}

// CronMatch mirrors croniter.match(expr, now) for a local time.
func CronMatch(expr string, at time.Time, loc *time.Location) bool {
	schedule, err := CronSchedule(expr)
	if err != nil {
		return false
	}
	if loc == nil {
		loc = LocalNow().Location()
	}
	local := at.In(loc).Truncate(time.Minute)
	next := schedule.Next(local.Add(-time.Second))
	return next.Truncate(time.Minute).Equal(local)
}

// NextRunTimestamp mirrors fnos_bridge/manager.py next_run_timestamp.
func NextRunTimestamp(expr string, now float64, loc *time.Location) (float64, bool) {
	if loc == nil {
		loc = BridgeLocation()
	}
	base := time.Unix(int64(now), int64((now-float64(int64(now)))*1e9)).In(loc)
	next, ok := CronNext(expr, base, loc)
	if !ok {
		return 0, false
	}
	return float64(next.UnixNano()) / 1e9, true
}

// AutoScrapeDeps wires the auto-scrape scheduler to the rest of the system.
type AutoScrapeDeps struct {
	Store                 *DataStore
	ActiveScheduleTaskIDs func(ctx context.Context, scheduleID string) ([]string, error)
	CreateTasks           func(ctx context.Context, inputDirectory, presetID, source, scheduleID string, skipScraped bool) ([]Task, error)
	SubscriptionTick      func(ctx context.Context) error
	JavrankingTick        func(ctx context.Context) error
	Now                   func() time.Time
	Location              *time.Location
}

// AutoScrapeScheduler mirrors server._auto_scrape_schedule_worker.
type AutoScrapeScheduler struct {
	deps AutoScrapeDeps
	mu   sync.Mutex
}

// NewAutoScrapeScheduler builds the scheduler.
func NewAutoScrapeScheduler(deps AutoScrapeDeps) *AutoScrapeScheduler {
	if deps.Store == nil {
		deps.Store = NewDataStore("data")
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.Location == nil {
		deps.Location = LocalNow().Location()
	}
	return &AutoScrapeScheduler{deps: deps}
}

// RunSchedule mirrors server._run_auto_scrape_schedule.
func (s *AutoScrapeScheduler) RunSchedule(ctx context.Context, scheduleID, runKey string) (*AutoScrapeSchedule, []Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	activeIDs := []string{}
	if s.deps.ActiveScheduleTaskIDs != nil {
		ids, err := s.deps.ActiveScheduleTaskIDs(ctx, scheduleID)
		if err != nil {
			return nil, nil, err
		}
		activeIDs = ids
	}
	if len(activeIDs) > 0 {
		skipped, err := s.deps.Store.SkipAutoScrapeScheduleRun(scheduleID, runKey, "上一次定时刮削尚未完成，已跳过本次运行")
		if err != nil {
			return nil, nil, err
		}
		if skipped == nil {
			return nil, nil, errors.New("本次定时运行已处理")
		}
		return skipped, []Task{}, nil
	}
	claimed, err := s.deps.Store.ClaimAutoScrapeScheduleRun(scheduleID, runKey)
	if err != nil {
		return nil, nil, err
	}
	if claimed == nil {
		return nil, nil, errors.New("无法创建定时自动刮削运行记录")
	}
	if s.deps.CreateTasks == nil {
		return nil, nil, errors.New("create_tasks 未注册")
	}
	created, err := s.deps.CreateTasks(ctx, claimed.InputDirectory, claimed.PresetID, "schedule", claimed.ID, true)
	if err != nil {
		if IsNoScrapeTasks(err) {
			message := "未发现符合条件的影片，已跳过本次运行"
			if recordErr := s.deps.Store.RecordAutoScrapeScheduleEmpty(claimed.ID, message); recordErr != nil {
				return claimed, nil, recordErr
			}
			claimed.LastResult = message
			return claimed, []Task{}, nil
		}
		if _, isValue := err.(*ValueError); isValue {
			_ = s.deps.Store.RecordAutoScrapeScheduleResult(claimed.ID, "执行失败："+err.Error(), nil)
			return claimed, nil, err
		}
		_ = s.deps.Store.RecordAutoScrapeScheduleResult(claimed.ID, "执行异常："+err.Error(), nil)
		return claimed, nil, err
	}
	ids := make([]string, 0, len(created))
	for _, task := range created {
		ids = append(ids, task.ID())
	}
	message := fmt.Sprintf("已创建 %d 个任务", len(created))
	if err := s.deps.Store.RecordAutoScrapeScheduleResult(claimed.ID, message, ids); err != nil {
		return claimed, created, err
	}
	claimed.LastResult = message
	return claimed, created, nil
}

// RunOnce executes one scheduler tick (schedules + subscription/javranking ticks).
func (s *AutoScrapeScheduler) RunOnce(ctx context.Context) {
	now := s.deps.Now().In(s.deps.Location)
	minuteKey := now.Format("2006-01-02T15:04")
	schedules, err := s.deps.Store.ListAutoScrapeSchedules()
	if err == nil {
		for _, schedule := range schedules {
			if !schedule.Enabled {
				continue
			}
			if !CronMatch(schedule.Cron, now, s.deps.Location) {
				continue
			}
			_, _, _ = s.RunSchedule(ctx, schedule.ID, minuteKey)
		}
	}
	if s.deps.SubscriptionTick != nil {
		_ = s.deps.SubscriptionTick(ctx)
	}
	if s.deps.JavrankingTick != nil {
		_ = s.deps.JavrankingTick(ctx)
	}
}

// Start runs RunOnce immediately and every interval until ctx is cancelled or
// Stop is called.
func (s *AutoScrapeScheduler) Start(ctx context.Context) {
	go func() {
		for {
			s.RunOnce(ctx)
			select {
			case <-ctx.Done():
				return
			case <-time.After(AutoScrapeInterval):
			}
		}
	}()
}

// ValueError mirrors Python's ValueError category for auto-scrape failures.
type ValueError struct{ Message string }

func (e *ValueError) Error() string { return e.Message }

// ScheduledJob is a periodic callback for the generic scheduler.
type ScheduledJob struct {
	Name         string
	Interval     time.Duration
	InitialDelay time.Duration
	Tick         func(ctx context.Context) error
}

// Scheduler runs periodic jobs with independent cycles (CookieCloud 15s,
// updater 60s, channel health 5s after 20s, fnos tick deadlines).
type Scheduler struct {
	mu      sync.Mutex
	jobs    []ScheduledJob
	stop    chan struct{}
	once    sync.Once
	wg      sync.WaitGroup
	started bool
}

// NewScheduler builds a generic scheduler.
func NewScheduler() *Scheduler {
	return &Scheduler{stop: make(chan struct{})}
}

// Add registers a job.
func (s *Scheduler) Add(job ScheduledJob) {
	if job.Interval <= 0 || job.Tick == nil {
		return
	}
	s.mu.Lock()
	s.jobs = append(s.jobs, job)
	s.mu.Unlock()
}

// Start launches each job's loop.
func (s *Scheduler) Start(ctx context.Context) {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return
	}
	s.started = true
	jobs := append([]ScheduledJob(nil), s.jobs...)
	s.mu.Unlock()
	for _, job := range jobs {
		job := job
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			if job.InitialDelay > 0 {
				select {
				case <-ctx.Done():
					return
				case <-s.stop:
					return
				case <-time.After(job.InitialDelay):
				}
			}
			for {
				_ = job.Tick(ctx)
				select {
				case <-ctx.Done():
					return
				case <-s.stop:
					return
				case <-time.After(job.Interval):
				}
			}
		}()
	}
}

// Stop terminates all loops and waits.
func (s *Scheduler) Stop() {
	s.once.Do(func() { close(s.stop) })
	s.wg.Wait()
}

// AddDefaultJobs registers the mirrored default cycles. Callers wire the
// actual tick implementations (A4/discovery/fnos/updater).
func (s *Scheduler) AddDefaultJobs(
	cookieCloudTick, updaterTick, sourceHealthTick, subscriptionTick, javrankingTick func(ctx context.Context) error,
) {
	if cookieCloudTick != nil {
		s.Add(ScheduledJob{Name: "cookiecloud-sync", Interval: CookieCloudInterval, Tick: cookieCloudTick})
	}
	if updaterTick != nil {
		s.Add(ScheduledJob{Name: "update-checker", Interval: UpdaterInterval, InitialDelay: UpdaterInterval, Tick: updaterTick})
	}
	if sourceHealthTick != nil {
		s.Add(ScheduledJob{Name: "channel-health-scheduler", Interval: SourceHealthInterval, InitialDelay: SourceHealthInitialDelay, Tick: sourceHealthTick})
	}
	if subscriptionTick != nil {
		s.Add(ScheduledJob{Name: "subscription-refresh", Interval: SubscriptionInterval, Tick: subscriptionTick})
	}
	if javrankingTick != nil {
		s.Add(ScheduledJob{Name: "javranking-sync", Interval: JavrankingInterval, Tick: javrankingTick})
	}
}

// FnosSettings are the subset of data/fnos_bridge.json needed by the scheduler.
type FnosSettings struct {
	Enabled             bool
	AutoSyncAfterScrape bool
	Cron                string
}

// LoadFnosSettings reads fnos_bridge.json with Python defaults.
func LoadFnosSettings(store *DataStore) FnosSettings {
	settings := FnosSettings{Enabled: true, AutoSyncAfterScrape: true, Cron: FnosBridgeCronDefault}
	raw := asRawMap(store.ReadJSONFallback(FileFnosBridge, map[string]any{}))
	if raw == nil {
		return settings
	}
	if v, ok := raw["enabled"]; ok {
		settings.Enabled = ToBool(v)
	}
	if v, ok := raw["auto_sync_after_scrape"]; ok {
		settings.AutoSyncAfterScrape = ToBool(v)
	}
	if cron := strings.TrimSpace(rawString(raw, "cron")); cron != "" {
		settings.Cron = cron
	}
	return settings
}

// FnosScheduler mirrors BridgeManager._tick deadline computation.
type FnosScheduler struct {
	Store  *DataStore
	RunNow func(ctx context.Context, mode string, paths []string) (bool, error)
	// RunResume is the optional wakeup for an interrupted batch recovered at
	// process start (mirrors BridgeManager._tick's resume_due branch). When nil
	// Tick falls back to RunNow(ctx, "resume", nil).
	RunResume   func(ctx context.Context, scope string) (bool, error)
	Now         func() time.Time
	Loc         *time.Location
	mu          sync.Mutex
	nextRun     *float64
	autoDue     *float64
	paths       []string
	resumeDue   *float64
	resumeScope string
}

// NewFnosScheduler builds the fnos bridge scheduler.
func NewFnosScheduler(store *DataStore, runNow func(ctx context.Context, mode string, paths []string) (bool, error)) *FnosScheduler {
	return &FnosScheduler{Store: store, RunNow: runNow, Now: time.Now, Loc: BridgeLocation()}
}

// FnosScheduleState is the live deadline snapshot for /api/fnos-bridge/status
// (BridgeManager.status fields next_run_ts / auto_sync_due_ts).
type FnosScheduleState struct {
	NextRun   *float64
	AutoDue   *float64
	ResumeDue *float64
}

// Status returns a consistent snapshot of the scheduler deadlines.
func (f *FnosScheduler) Status() FnosScheduleState {
	f.mu.Lock()
	defer f.mu.Unlock()
	state := FnosScheduleState{}
	if f.nextRun != nil {
		value := *f.nextRun
		state.NextRun = &value
	}
	if f.autoDue != nil {
		value := *f.autoDue
		state.AutoDue = &value
	}
	if f.resumeDue != nil {
		value := *f.resumeDue
		state.ResumeDue = &value
	}
	return state
}

// ScheduleResume mirrors BridgeManager._resume_due/_resume_scope: an
// interrupted batch recovered at process start is resumed after delay seconds
// (Python uses time.time()+5). A second call overwrites the pending resume.
func (f *FnosScheduler) ScheduleResume(scope string, due float64) {
	if scope == "" {
		scope = "incremental"
	}
	f.mu.Lock()
	f.resumeScope = scope
	value := due
	f.resumeDue = &value
	f.mu.Unlock()
}

// QueueAutoSync schedules a merged auto-sync 30 seconds after a scrape batch.
func (f *FnosScheduler) QueueAutoSync(paths []string) {
	now := f.Now().Unix()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.paths = append(f.paths, paths...)
	due := float64(now + 30)
	f.autoDue = &due
}

// Tick mirrors manager._tick: returns the next heartbeat delay (1..30s).
func (f *FnosScheduler) Tick(ctx context.Context) time.Duration {
	now := float64(f.Now().UnixNano()) / 1e9
	settings := LoadFnosSettings(f.Store)
	f.mu.Lock()
	if !settings.Enabled {
		f.nextRun = nil
	} else if f.nextRun == nil {
		if next, ok := NextRunTimestamp(settings.Cron, now, f.Loc); ok {
			f.nextRun = &next
		}
	}
	if !settings.AutoSyncAfterScrape {
		f.autoDue = nil
	}
	cronDue := f.nextRun != nil && *f.nextRun <= now
	autoDue := f.autoDue != nil && *f.autoDue <= now
	// Python manager._tick checks resume_due first and does not gate it on
	// settings.enabled; an interrupted batch recovered at startup must still
	// resume (manual/auto run_now has no enabled check either).
	resumeDue := f.resumeDue != nil && *f.resumeDue <= now
	resumeScope := f.resumeScope
	paths := append([]string(nil), f.paths...)
	f.mu.Unlock()
	started := false
	if resumeDue {
		if f.RunResume != nil {
			started, _ = f.RunResume(ctx, resumeScope)
		} else if f.RunNow != nil {
			started, _ = f.RunNow(ctx, "resume", nil)
		}
		if started {
			f.mu.Lock()
			f.resumeDue = nil
			f.resumeScope = ""
			f.mu.Unlock()
		}
	} else if f.RunNow != nil {
		if cronDue {
			started, _ = f.RunNow(ctx, "scheduled", nil)
			if started {
				if next, ok := NextRunTimestamp(settings.Cron, now, f.Loc); ok {
					f.mu.Lock()
					f.nextRun = &next
					f.mu.Unlock()
				}
			}
		} else if autoDue {
			started, _ = f.RunNow(ctx, "scrape-batch", paths)
			if started {
				f.mu.Lock()
				f.autoDue = nil
				f.paths = nil
				f.mu.Unlock()
			}
		}
	}
	f.mu.Lock()
	deadlines := make([]float64, 0, 3)
	if f.nextRun != nil {
		deadlines = append(deadlines, *f.nextRun)
	}
	if f.autoDue != nil {
		deadlines = append(deadlines, *f.autoDue)
	}
	if f.resumeDue != nil {
		deadlines = append(deadlines, *f.resumeDue)
	}
	f.mu.Unlock()
	wait := 30.0
	if len(deadlines) > 0 {
		min := deadlines[0]
		for _, d := range deadlines[1:] {
			if d < min {
				min = d
			}
		}
		if diff := min - now; diff < wait {
			wait = diff
		}
	}
	if wait < 1 {
		wait = 1
	}
	return time.Duration(wait * float64(time.Second))
}
