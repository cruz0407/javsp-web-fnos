package tasks

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestKnownDataLayoutConstants(t *testing.T) {
	required := []string{
		"config.yml", "users.json", "tasks.json", "tasks.db", "presets.json",
		"qbittorrent.json", "qbittorrent-management.json", "path-mappings.json",
		"auto-scrape-history.json", "auto-scrape-schedules.json", "media-servers.json",
		"cookiecloud.json", "crawler-settings.json",
		"ffmpeg-settings.json", "collection-rules.json", "fnos_bridge.json",
		"channel-health.json", "channel-health-skip.json", "rankings-cache.json",
		"javranking-awarded.json", "javranking-months.json", "javranking-schedule.json",
		"subscriptions.json", "path-history.json", "manual-copy.json",
		"ai-settings.json", "ai-skills.json", "media_index.db", "fnos_sync_state.db",
		"image-search.sqlite3",
	}
	if len(KnownDataFiles) != len(required) {
		t.Fatalf("KnownDataFiles=%d want %d", len(KnownDataFiles), len(required))
	}
	have := map[string]bool{}
	for _, name := range KnownDataFiles {
		have[name] = true
	}
	for _, name := range required {
		if !have[name] {
			t.Errorf("missing frozen data file %q", name)
		}
	}
	store := NewDataStore(t.TempDir())
	if err := store.EnsureLayout(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(store.Dir, "updates")); !os.IsNotExist(err) {
		t.Fatal("fresh layout must not create a legacy update directory")
	}
	for _, dir := range []string{DirCrawlers, DirTaskConfig, DirTaskCovers, DirTaskCookieCloud, DirTaskLogs, DirPreviewCache, DirState} {
		info, err := os.Stat(filepath.Join(store.Dir, dir))
		if err != nil || !info.IsDir() {
			t.Errorf("layout dir %q missing: %v", dir, err)
		}
	}
}

func TestAtomicJSONFSyncFlockAndSingleWriter(t *testing.T) {
	dir := t.TempDir()
	store := NewDataStore(dir)
	payload := map[string]any{"title": "中文标题", "html": "<a>&b</a>", "nested": map[string]any{"count": 3}}
	if err := store.WriteJSON("sample.json", payload); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "sample.json"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if !strings.Contains(text, "中文标题") || !strings.Contains(text, "<a>&b</a>") {
		t.Fatalf("pretty JSON not ensure_ascii=False / unescaped HTML: %s", text)
	}
	if !strings.Contains(text, "\n  \"html\"") || strings.Contains(text, `\u`) {
		t.Fatalf("unexpected JSON formatting: %s", text)
	}
	if strings.HasSuffix(text, "\n") {
		t.Fatalf("unexpected trailing newline: %q", text)
	}
	if _, err := os.Stat(filepath.Join(dir, "sample.json.tmp")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf(".tmp file left behind: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "sample.json.lock")); err != nil {
		t.Fatalf("flock lock file missing: %v", err)
	}
	decoded, err := store.ReadJSON("sample.json")
	if err != nil {
		t.Fatal(err)
	}
	decodedMap := decoded.(map[string]any)
	if decodedMap["title"] != "中文标题" {
		t.Fatalf("decoded=%v", decodedMap)
	}
	fallback := store.ReadJSONFallback("missing.json", map[string]any{"fallback": true})
	if fallback.(map[string]any)["fallback"] != true {
		t.Fatalf("fallback=%v", fallback)
	}
	if err := os.WriteFile(filepath.Join(dir, "broken.json"), []byte("{oops"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := store.ReadJSONFallback("broken.json", "fb"); got != "fb" {
		t.Fatalf("malformed fallback=%v", got)
	}
	if err := store.WriteText(FileConfig, "scanner:\n  minimum_size: 10\n"); err != nil {
		t.Fatal(err)
	}
	configText, err := store.ReadText(FileConfig)
	if err != nil || configText != "scanner:\n  minimum_size: 10\n" {
		t.Fatalf("config text=%q err=%v", configText, err)
	}

	// Two DataStore instances writing concurrently still produce valid JSON
	// (in-process mutex + exclusive flock + atomic rename).
	storeA := NewDataStore(dir)
	storeB := NewDataStore(dir)
	var wg sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			target := storeA
			if worker%2 == 1 {
				target = storeB
			}
			for i := 0; i < 12; i++ {
				_ = target.WriteJSON("concurrent.json", map[string]any{"worker": worker, "i": i})
			}
		}(worker)
	}
	wg.Wait()
	final, err := store.ReadJSON("concurrent.json")
	if err != nil || final == nil {
		t.Fatalf("concurrent JSON corrupt: %v err=%v", final, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "concurrent.json.tmp")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temp leftover after concurrent writes: %v", err)
	}
}

func TestFileLockBlocksSecondHolder(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, "lock-target")
	first, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if err := lockFile(first); err != nil {
		t.Fatal(err)
	}
	acquired := make(chan struct{})
	go func() {
		second, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
		if err != nil {
			return
		}
		defer second.Close()
		if err := lockFile(second); err == nil {
			close(acquired)
			_ = unlockFile(second)
		}
	}()
	select {
	case <-acquired:
		t.Fatal("second flock acquired while first held")
	case <-time.After(120 * time.Millisecond):
	}
	if err := unlockFile(first); err != nil {
		t.Fatal(err)
	}
	select {
	case <-acquired:
	case <-time.After(2 * time.Second):
		t.Fatal("second flock not released after unlock")
	}
}

func TestAutoScrapeScheduleStorageParity(t *testing.T) {
	dir := t.TempDir()
	store := NewDataStore(dir)
	raw := map[string]any{"schedules": []any{
		map[string]any{
			"id": "s1", "cron": "* * * * *", "input_directory": "/media", "enabled": true,
			"runs": []any{
				map[string]any{"id": "run-old", "started_at": "t", "result": "ok", "task_ids": []any{"a", " "}},
				map[string]any{"id": "  ", "task_ids": []any{"ignored"}},
			},
		},
		map[string]any{"id": "ignored-missing-cron", "input_directory": "/x"},
	}}
	if err := store.WriteJSON(FileAutoScrapeSchedules, raw); err != nil {
		t.Fatal(err)
	}
	schedules, err := store.ListAutoScrapeSchedules()
	if err != nil {
		t.Fatal(err)
	}
	if len(schedules) != 1 {
		t.Fatalf("schedules=%d", len(schedules))
	}
	s := schedules[0]
	if s.Name != "自动刮削规则" || s.PresetID != "default" || !s.Enabled || s.CreatedAt == "" || s.UpdatedAt == "" {
		t.Fatalf("normalize defaults wrong: %+v", s)
	}
	if len(s.Runs) != 1 || len(s.Runs[0].TaskIDs) != 1 || s.Runs[0].TaskIDs[0] != "a" {
		t.Fatalf("runs normalization wrong: %+v", s.Runs)
	}

	// Claim atomically reserves the minute.
	claimed, err := store.ClaimAutoScrapeScheduleRun("s1", "2026-01-01T02:00")
	if err != nil || claimed == nil {
		t.Fatalf("claim=%v err=%v", claimed, err)
	}
	if claimed.LastRunKey != "2026-01-01T02:00" || claimed.LastResult != "正在创建刮削任务" || claimed.LastRunAt == "" {
		t.Fatalf("claimed fields=%+v", claimed)
	}
	if len(claimed.Runs) != 2 || claimed.Runs[1].ID != "2026-01-01T02:00" || len(claimed.Runs[1].TaskIDs) != 0 {
		t.Fatalf("claimed runs=%+v", claimed.Runs)
	}
	if again, err := store.ClaimAutoScrapeScheduleRun("s1", "2026-01-01T02:00"); err != nil || again != nil {
		t.Fatalf("second claim=%v err=%v", again, err)
	}
	if missing, _ := store.ClaimAutoScrapeScheduleRun("nope", "key"); missing != nil {
		t.Fatalf("nonexistent claim=%v", missing)
	}
	// Record result updates the matching run.
	if err := store.RecordAutoScrapeScheduleResult("s1", "已创建 2 个任务", []string{"t1", "t2"}); err != nil {
		t.Fatal(err)
	}
	updated, _ := store.ListAutoScrapeSchedules()
	last := updated[0]
	if last.LastResult != "已创建 2 个任务" || len(last.Runs) != 2 ||
		len(last.Runs[1].TaskIDs) != 2 || last.Runs[1].TaskIDs[0] != "t1" || last.Runs[1].Result != "已创建 2 个任务" {
		t.Fatalf("record result wrong: %+v", last)
	}
	// Long results truncate to 500 runes.
	long := strings.Repeat("长", 600)
	if err := store.RecordAutoScrapeScheduleResult("s1", long, nil); err != nil {
		t.Fatal(err)
	}
	updated, _ = store.ListAutoScrapeSchedules()
	if len([]rune(updated[0].LastResult)) != 500 {
		t.Fatalf("result not truncated: %d", len([]rune(updated[0].LastResult)))
	}

	// Skip reserves a minute and records a run; duplicate skip is a no-op.
	skipped, err := store.SkipAutoScrapeScheduleRun("s1", "2026-01-01T02:01", "上一次定时刮削尚未完成，已跳过本次运行")
	if err != nil || skipped == nil || skipped.LastResult != "上一次定时刮削尚未完成，已跳过本次运行" {
		t.Fatalf("skip=%v err=%v", skipped, err)
	}
	if again, err := store.SkipAutoScrapeScheduleRun("s1", "2026-01-01T02:01", "x"); err != nil || again != nil {
		t.Fatalf("second skip=%v err=%v", again, err)
	}

	// Empty-run cleanup keeps the minute claim but removes the run entry.
	claimed2, err := store.ClaimAutoScrapeScheduleRun("s1", "2026-01-01T02:02")
	if err != nil || claimed2 == nil {
		t.Fatal(err)
	}
	if err := store.RecordAutoScrapeScheduleEmpty("s1", "未发现符合条件的影片，已跳过本次运行"); err != nil {
		t.Fatal(err)
	}
	afterEmpty, _ := store.ListAutoScrapeSchedules()
	if afterEmpty[0].LastRunKey != "2026-01-01T02:02" || afterEmpty[0].LastResult != "未发现符合条件的影片，已跳过本次运行" {
		t.Fatalf("empty claim state wrong: %+v", afterEmpty[0])
	}
	for _, run := range afterEmpty[0].Runs {
		if run.ID == "2026-01-01T02:02" {
			t.Fatalf("empty run should be removed: %+v", afterEmpty[0].Runs)
		}
	}
	// Delete only a saved run record.
	removed, err := store.DeleteAutoScrapeScheduleRun("s1", "run-old")
	if err != nil || !removed {
		t.Fatalf("delete run=%v err=%v", removed, err)
	}
	if missing, _ := store.DeleteAutoScrapeScheduleRun("s1", "run-old"); missing {
		t.Fatal("deleted run reported again")
	}
	// Save typed schedules round-trips.
	if err := store.SaveAutoScrapeSchedules([]*AutoScrapeSchedule{{
		ID: "typed", Name: "typed", Enabled: true, Cron: "0 2 * * *",
		InputDirectory: "/typed", PresetID: "default", CreatedAt: "c", UpdatedAt: "u",
		Runs: []AutoScrapeRun{{ID: "r", StartedAt: "s", Result: "ok", TaskIDs: []string{}}},
	}}); err != nil {
		t.Fatal(err)
	}
	typedList, _ := store.ListAutoScrapeSchedules()
	if len(typedList) != 1 || typedList[0].ID != "typed" || len(typedList[0].Runs) != 1 {
		t.Fatalf("typed roundtrip=%+v", typedList)
	}
}

func TestCronValidationMessagesAndNextMatch(t *testing.T) {
	if err := ValidateAutoScrapeCron("bad"); err == nil || err.Error() != AutoScrapeCronMessage {
		t.Fatalf("auto cron err=%v want %q", err, AutoScrapeCronMessage)
	}
	if err := ValidateJavrankingCron("0 2 * *"); err == nil || err.Error() != JavrankingCronMessage {
		t.Fatalf("javranking cron err=%v want %q", err, JavrankingCronMessage)
	}
	if err := ValidateFnosCron("5 2 * *"); err == nil || err.Error() != FnosCronMessage {
		t.Fatalf("fnos cron err=%v want %q", err, FnosCronMessage)
	}
	if err := ValidateAutoScrapeCron("60 * * * *"); err == nil {
		t.Fatal("out-of-range minute should be invalid")
	}
	if err := ValidateAutoScrapeCron("0 2 * * * *"); err == nil {
		t.Fatal("6 fields should be invalid")
	}
	if err := ValidateAutoScrapeCron("0 2 * * *"); err != nil {
		t.Fatalf("valid cron rejected: %v", err)
	}
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Skipf("tzdata unavailable: %v", err)
	}
	from := time.Date(2026, 1, 1, 1, 0, 0, 0, loc)
	next := CronNextISO("0 2 * * *", from, loc)
	if next == nil || *next != "2026-01-01T02:00+08:00" {
		t.Fatalf("next=%v", next)
	}
	atTwo := time.Date(2026, 1, 1, 2, 0, 0, 0, loc)
	next2 := CronNextISO("0 2 * * *", atTwo, loc)
	if next2 == nil || *next2 != "2026-01-02T02:00+08:00" {
		t.Fatalf("strictly-after next=%v", next2)
	}
	if !CronMatch("0 2 * * *", time.Date(2026, 1, 1, 2, 0, 30, 0, loc), loc) {
		t.Fatal("02:00:30 should match 0 2 * * *")
	}
	if CronMatch("0 2 * * *", time.Date(2026, 1, 1, 2, 1, 0, 0, loc), loc) {
		t.Fatal("02:01 should not match")
	}
	// 2026-01-05 is a Monday.
	if !CronMatch("20 4 * * 1", time.Date(2026, 1, 5, 4, 20, 0, 0, loc), loc) {
		t.Fatal("Monday 04:20 should match")
	}
	if CronMatch("20 4 * * 1", time.Date(2026, 1, 6, 4, 20, 0, 0, loc), loc) {
		t.Fatal("Tuesday should not match")
	}
	nextTS, ok := NextRunTimestamp("0 2 * * *", float64(from.Unix()), loc)
	if !ok || int64(nextTS) != time.Date(2026, 1, 1, 2, 0, 0, 0, loc).Unix() {
		t.Fatalf("next_ts=%v ok=%v", nextTS, ok)
	}
}

func TestAutoScrapeSchedulerParity(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	store := NewDataStore(t.TempDir())
	base := time.Date(2026, 1, 1, 2, 0, 10, 0, loc)
	if err := store.SaveAutoScrapeSchedules([]*AutoScrapeSchedule{{
		ID: "s1", Name: "rule", Enabled: true, Cron: "* * * * *",
		InputDirectory: "/media", PresetID: "default", CreatedAt: "c", UpdatedAt: "u",
	}}); err != nil {
		t.Fatal(err)
	}
	createdCalls := 0
	var gotArgs map[string]any
	activeIDs := []string{}
	deps := AutoScrapeDeps{
		Store:    store,
		Now:      func() time.Time { return base },
		Location: loc,
		ActiveScheduleTaskIDs: func(ctx context.Context, scheduleID string) ([]string, error) {
			return activeIDs, nil
		},
		CreateTasks: func(ctx context.Context, inputDirectory, presetID, source, scheduleID string, skipScraped bool) ([]Task, error) {
			createdCalls++
			gotArgs = map[string]any{
				"input": inputDirectory, "preset": presetID, "source": source,
				"schedule": scheduleID, "skip": skipScraped,
			}
			if createdCalls == 1 {
				return []Task{{"id": "t1", "status": TaskQueued}}, nil
			}
			return nil, &NoScrapeTasksError{Message: "empty"}
		},
	}
	scheduler := NewAutoScrapeScheduler(deps)
	scheduler.RunOnce(context.Background())
	if createdCalls != 1 {
		t.Fatalf("createdCalls=%d want 1", createdCalls)
	}
	if gotArgs["input"] != "/media" || gotArgs["preset"] != "default" || gotArgs["source"] != "schedule" ||
		gotArgs["schedule"] != "s1" || gotArgs["skip"] != true {
		t.Fatalf("create args=%v", gotArgs)
	}
	list, _ := store.ListAutoScrapeSchedules()
	if list[0].LastRunKey != "2026-01-01T02:00" || list[0].LastResult != "已创建 1 个任务" ||
		len(list[0].Runs) != 1 || len(list[0].Runs[0].TaskIDs) != 1 || list[0].Runs[0].TaskIDs[0] != "t1" {
		t.Fatalf("schedule after run=%+v", list[0])
	}
	// Same minute again: claim is empty -> no duplicate creation.
	scheduler.RunOnce(context.Background())
	if createdCalls != 1 {
		t.Fatalf("duplicate same-minute run created %d", createdCalls)
	}

	// Active task skips the run with Chinese message.
	base = time.Date(2026, 1, 1, 2, 1, 10, 0, loc)
	activeIDs = []string{"active"}
	scheduler.RunOnce(context.Background())
	list, _ = store.ListAutoScrapeSchedules()
	if list[0].LastRunKey != "2026-01-01T02:01" || list[0].LastResult != "上一次定时刮削尚未完成，已跳过本次运行" {
		t.Fatalf("skip state=%+v", list[0])
	}
	if createdCalls != 1 {
		t.Fatalf("skip should not create tasks")
	}
	// Explicit duplicate run key reports handled.
	if _, _, err := scheduler.RunSchedule(context.Background(), "s1", "2026-01-01T02:01"); err == nil || err.Error() != "本次定时运行已处理" {
		t.Fatalf("duplicate skip err=%v", err)
	}

	// NoScrapeTasksError records empty and omits the run.
	activeIDs = nil
	base = time.Date(2026, 1, 1, 2, 2, 10, 0, loc)
	scheduler.RunOnce(context.Background())
	list, _ = store.ListAutoScrapeSchedules()
	if createdCalls != 2 || list[0].LastRunKey != "2026-01-01T02:02" || list[0].LastResult != "未发现符合条件的影片，已跳过本次运行" {
		t.Fatalf("empty state=%+v calls=%d", list[0], createdCalls)
	}
	for _, run := range list[0].Runs {
		if run.ID == "2026-01-01T02:02" {
			t.Fatalf("empty run saved: %+v", list[0].Runs)
		}
	}

	// ValueError path saves 执行失败; generic error saves 执行异常.
	base = time.Date(2026, 1, 1, 2, 3, 10, 0, loc)
	deps.CreateTasks = func(ctx context.Context, inputDirectory, presetID, source, scheduleID string, skipScraped bool) ([]Task, error) {
		return nil, &ValueError{Message: "坏输入"}
	}
	scheduler2 := NewAutoScrapeScheduler(deps)
	if _, _, err := scheduler2.RunSchedule(context.Background(), "s1", "2026-01-01T02:03"); err == nil {
		t.Fatal("expected ValueError")
	}
	list, _ = store.ListAutoScrapeSchedules()
	if list[0].LastResult != "执行失败：坏输入" {
		t.Fatalf("value error result=%q", list[0].LastResult)
	}
	deps.CreateTasks = func(ctx context.Context, inputDirectory, presetID, source, scheduleID string, skipScraped bool) ([]Task, error) {
		return nil, errors.New("boom")
	}
	scheduler3 := NewAutoScrapeScheduler(deps)
	if _, _, err := scheduler3.RunSchedule(context.Background(), "s1", "2026-01-01T02:04"); err == nil {
		t.Fatal("expected generic error")
	}
	list, _ = store.ListAutoScrapeSchedules()
	if list[0].LastResult != "执行异常：boom" {
		t.Fatalf("generic error result=%q", list[0].LastResult)
	}

	// Subscription and javranking ticks run on every scheduler tick.
	subCalls, rankCalls := 0, 0
	deps.SubscriptionTick = func(ctx context.Context) error { subCalls++; return nil }
	deps.JavrankingTick = func(ctx context.Context) error { rankCalls++; return nil }
	scheduler4 := NewAutoScrapeScheduler(deps)
	scheduler4.RunOnce(context.Background())
	if subCalls != 1 || rankCalls != 1 {
		t.Fatalf("subCalls=%d rankCalls=%d", subCalls, rankCalls)
	}
}

func TestScheduledJobCyclesAndSchedulerStop(t *testing.T) {
	if CookieCloudInterval != 15*time.Second ||
		SourceHealthInterval != 5*time.Second || SourceHealthInitialDelay != 20*time.Second ||
		AutoScrapeInterval != 10*time.Second || SubscriptionsCheckPeriod != 6*time.Hour {
		t.Fatal("mirrored scheduler period constants drifted")
	}
	scheduler := NewScheduler()
	var mu sync.Mutex
	counts := map[string]int{}
	for _, name := range []string{"a", "b"} {
		name := name
		scheduler.Add(ScheduledJob{Name: name, Interval: 5 * time.Millisecond, Tick: func(ctx context.Context) error {
			mu.Lock()
			counts[name]++
			mu.Unlock()
			return nil
		}})
	}
	ctx, cancel := context.WithCancel(context.Background())
	scheduler.Start(ctx)
	time.Sleep(40 * time.Millisecond)
	scheduler.Stop()
	cancel()
	mu.Lock()
	defer mu.Unlock()
	if counts["a"] == 0 || counts["b"] == 0 {
		t.Fatalf("jobs did not tick: %v", counts)
	}
}

func TestFnosSchedulerTickDeadlines(t *testing.T) {
	store := NewDataStore(t.TempDir())
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 1, 1, 2, 0, 0, 0, loc)
	if err := store.WriteJSON(FileFnosBridge, map[string]any{"enabled": true, "auto_sync_after_scrape": true, "cron": "5 2 * * *"}); err != nil {
		t.Fatal(err)
	}
	modes := []string{}
	pathsSeen := [][]string{}
	scheduler := NewFnosScheduler(store, func(ctx context.Context, mode string, paths []string) (bool, error) {
		modes = append(modes, mode)
		pathsSeen = append(pathsSeen, append([]string(nil), paths...))
		return true, nil
	})
	scheduler.Now = func() time.Time { return now }
	scheduler.Loc = loc
	wait := scheduler.Tick(context.Background())
	if wait != 30*time.Second {
		t.Fatalf("wait=%v want 30s cap", wait)
	}
	if len(modes) != 0 {
		t.Fatalf("not due yet but ran: %v", modes)
	}
	// Queue auto-sync due 30s after the scrape batch.
	scheduler.QueueAutoSync([]string{"/media/A.mp4"})
	now = now.Add(31 * time.Second)
	wait = scheduler.Tick(context.Background()) // 02:00:31, auto due
	if len(modes) != 1 || modes[0] != "scrape-batch" || len(pathsSeen[0]) != 1 || pathsSeen[0][0] != "/media/A.mp4" {
		t.Fatalf("auto sync modes=%v paths=%v", modes, pathsSeen)
	}
	if wait != 30*time.Second {
		t.Fatalf("wait after auto sync=%v", wait)
	}
	// Advance to 02:05 scheduled cron.
	now = time.Date(2026, 1, 1, 2, 5, 0, 0, loc)
	wait = scheduler.Tick(context.Background())
	if len(modes) != 2 || modes[1] != "scheduled" {
		t.Fatalf("cron modes=%v", modes)
	}
	if wait < time.Second || wait > 30*time.Second {
		t.Fatalf("wait out of range: %v", wait)
	}
	// Disabled clears next run.
	if err := store.WriteJSON(FileFnosBridge, map[string]any{"enabled": false}); err != nil {
		t.Fatal(err)
	}
	scheduler.Tick(context.Background())
	if scheduler.nextRun != nil {
		t.Fatalf("nextRun should clear when disabled: %v", *scheduler.nextRun)
	}
}

func TestFnosSchedulerResumePriorityAndRetry(t *testing.T) {
	store := NewDataStore(t.TempDir())
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 1, 1, 2, 0, 55, 0, loc)
	if err := store.WriteJSON(FileFnosBridge, map[string]any{
		"enabled": true, "auto_sync_after_scrape": false, "cron": "* * * * *",
	}); err != nil {
		t.Fatal(err)
	}
	calls := []string{}
	resumeOK := false
	scheduler := NewFnosScheduler(store, func(ctx context.Context, mode string, paths []string) (bool, error) {
		calls = append(calls, mode)
		return true, nil
	})
	scheduler.RunResume = func(ctx context.Context, scope string) (bool, error) {
		calls = append(calls, "resume:"+scope)
		return resumeOK, nil
	}
	scheduler.Now = func() time.Time { return now }
	scheduler.Loc = loc
	due := float64(now.Add(5*time.Second).UnixNano()) / 1e9
	scheduler.ScheduleResume("full", due)
	if state := scheduler.Status(); state.ResumeDue == nil {
		t.Fatal("ResumeDue should be pending before it is started")
	}
	// First tick before the deadline initialises cron next_run=02:01 and reports
	// the resume deadline as the nearest heartbeat (5s).
	if wait := scheduler.Tick(context.Background()); wait != 5*time.Second {
		t.Fatalf("wait=%v want 5s", wait)
	}
	if len(calls) != 0 {
		t.Fatalf("not due yet but called: %v", calls)
	}
	// Tick at the deadline: resume is due and cron is also due; resume must run
	// first, and a not-started resume keeps resume_pending (no cron fallback).
	now = time.Date(2026, 1, 1, 2, 1, 0, 0, loc)
	if wait := scheduler.Tick(context.Background()); wait < time.Second || wait > 30*time.Second {
		t.Fatalf("wait=%v out of range", wait)
	}
	if len(calls) != 1 || calls[0] != "resume:full" {
		t.Fatalf("resume not-started calls=%v want resume first", calls)
	}
	if state := scheduler.Status(); state.ResumeDue == nil {
		t.Fatal("ResumeDue must stay pending while run is busy")
	}
	// A later tick while still busy: resume is retried, cron still not run.
	scheduler.Tick(context.Background())
	if len(calls) != 2 || calls[1] != "resume:full" {
		t.Fatalf("resume retry calls=%v", calls)
	}
	// Once accepted, resume_pending clears; the due cron run is still pending and
	// executes on the next tick instead of being swallowed.
	resumeOK = true
	scheduler.Tick(context.Background())
	if len(calls) != 3 || calls[2] != "resume:full" {
		t.Fatalf("resume accept calls=%v", calls)
	}
	if state := scheduler.Status(); state.ResumeDue != nil {
		t.Fatalf("ResumeDue should clear after start: %v", *state.ResumeDue)
	}
	scheduler.Tick(context.Background())
	if len(calls) != 4 || calls[3] != "scheduled" {
		t.Fatalf("cron after resume calls=%v want scheduled", calls)
	}
	if state := scheduler.Status(); state.ResumeDue != nil {
		t.Fatal("ResumeDue must stay cleared")
	}
}
