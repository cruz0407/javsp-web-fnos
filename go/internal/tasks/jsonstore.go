package tasks

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Frozen data/ layout names (inventory §10.2, high-risk #17).
const (
	FileConfig              = "config.yml"
	FileUsers               = "users.json"
	FileTasksJSON           = "tasks.json"
	FileTasksDB             = "tasks.db"
	FilePresets             = "presets.json"
	FileQbittorrent         = "qbittorrent.json"
	FileQbittorrentManage   = "qbittorrent-management.json"
	FilePathMappings        = "path-mappings.json"
	FileAutoScrapeHistory   = "auto-scrape-history.json"
	FileAutoScrapeSchedules = "auto-scrape-schedules.json"
	FileMediaServers        = "media-servers.json"
	FileCookieCloud         = "cookiecloud.json"
	FileCrawlerSettings     = "crawler-settings.json"
	FileUpdateSettings      = "update-settings.json"
	FileFFmpegSettings      = "ffmpeg-settings.json"
	FileCollectionRules     = "collection-rules.json"
	FileFnosBridge          = "fnos_bridge.json"
	FileChannelHealth       = "channel-health.json"
	FileChannelHealthSkip   = "channel-health-skip.json"
	FileRankingsCache       = "rankings-cache.json"
	FileJavrankingAwarded   = "javranking-awarded.json"
	FileJavrankingMonths    = "javranking-months.json"
	FileJavrankingSchedule  = "javranking-schedule.json"
	FileSubscriptions       = "subscriptions.json"
	FilePathHistory         = "path-history.json"
	FileManualCopy          = "manual-copy.json"
	FileAISettings          = "ai-settings.json"
	FileAISkills            = "ai-skills.json"
	FileMediaIndexDB        = "media_index.db"
	FileFnosSyncStateDB     = "fnos_sync_state.db"
	FileImageSearchSQLite   = "image-search.sqlite3"
	DirCrawlers             = "crawlers"
	DirTaskConfig           = "task-config"
	DirTaskCovers           = "task-covers"
	DirTaskCookieCloud      = "task-cookiecloud"
	DirTaskLogs             = "task-logs"
	DirThumbnails           = "thumbnails"
	DirCoverBackups         = "cover-backups"
	DirFanartEdit           = "fanart-edit"
	DirUpdates              = "updates"
	DirPreviewCache         = "preview-cache"
	DirState                = "state"
	DirFnosDatabaseBackups  = "fnos_database_backups"
	DirAIConversations      = "ai-conversations"
	DirTasksDBBackupName    = "tasks.pre-sqlite.json"
)

// KnownDataFiles enumerates the legacy data/ layout that must remain usable.
var KnownDataFiles = []string{
	FileConfig, FileUsers, FileTasksJSON, FileTasksDB, FilePresets,
	FileQbittorrent, FileQbittorrentManage, FilePathMappings,
	FileAutoScrapeHistory, FileAutoScrapeSchedules, FileMediaServers,
	FileCookieCloud, FileCrawlerSettings, FileUpdateSettings,
	FileFFmpegSettings, FileCollectionRules, FileFnosBridge,
	FileChannelHealth, FileChannelHealthSkip, FileRankingsCache,
	FileJavrankingAwarded, FileJavrankingMonths, FileJavrankingSchedule,
	FileSubscriptions, FilePathHistory, FileManualCopy, FileAISettings,
	FileAISkills, FileMediaIndexDB, FileFnosSyncStateDB,
	FileImageSearchSQLite,
}

// KnownDataDirs enumerates the data/ subdirectories.
var KnownDataDirs = []string{
	DirCrawlers, DirTaskConfig, DirTaskCovers, DirTaskCookieCloud, DirTaskLogs,
	DirThumbnails, DirCoverBackups, DirFanartEdit, DirUpdates, DirPreviewCache,
	DirState, DirFnosDatabaseBackups, DirAIConversations,
}

// DataStore is the single-writer for data/ JSON and text files. Every write is
// serialized in-process (mutex), guarded across processes by an exclusive
// flock/lockfile, written to a sibling .tmp file, fsynced, atomically renamed
// and the parent directory fsynced (inventory §20#1).
type DataStore struct {
	Dir string
	mu  sync.Mutex
}

// NewDataStore creates a writer for a data/ directory.
func NewDataStore(dir string) *DataStore {
	if strings.TrimSpace(dir) == "" {
		dir = "data"
	}
	return &DataStore{Dir: dir}
}

// Path resolves a data/ relative name.
func (s *DataStore) Path(name string) string {
	if filepath.IsAbs(name) {
		return name
	}
	return filepath.Join(s.Dir, name)
}

// EnsureLayout creates the frozen data/ subdirectories.
func (s *DataStore) EnsureLayout() error {
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return err
	}
	for _, name := range KnownDataDirs {
		if err := os.MkdirAll(filepath.Join(s.Dir, name), 0o755); err != nil {
			return err
		}
	}
	return nil
}

// AtomicWriteFile writes data through .tmp + fsync + rename + dir fsync while
// holding an exclusive file lock. The .tmp sibling name matches Python
// storage._write_json (path + ".tmp").
func AtomicWriteFile(target string, data []byte, perm os.FileMode) error {
	parent := filepath.Dir(target)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	lock, err := os.OpenFile(target+".lock", os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := lockFile(lock); err != nil {
		return err
	}
	defer func() { _ = unlockFile(lock) }()

	tmp := target + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return dirSync(parent)
}

// WriteBytes writes a data/ relative file atomically.
func (s *DataStore) WriteBytes(name string, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return AtomicWriteFile(s.Path(name), data, 0o644)
}

// ReadBytes reads a data/ relative file.
func (s *DataStore) ReadBytes(name string) ([]byte, error) {
	return os.ReadFile(s.Path(name))
}

// WriteText atomically writes text (e.g. config.yml).
func (s *DataStore) WriteText(name, content string) error {
	return s.WriteBytes(name, []byte(content))
}

// ReadText reads text; missing returns ("", os.ErrNotExist).
func (s *DataStore) ReadText(name string) (string, error) {
	b, err := s.ReadBytes(name)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// WriteJSON atomically writes pretty JSON with ensure_ascii=False semantics
// (indent=2, no HTML escaping, no trailing newline).
func (s *DataStore) WriteJSON(name string, payload any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writeJSONLocked(name, payload)
}

func (s *DataStore) writeJSONLocked(name string, payload any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(payload); err != nil {
		return err
	}
	data := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	return AtomicWriteFile(s.Path(name), data, 0o644)
}

// ReadJSON reads and decodes a JSON file. Missing returns (nil, os.ErrNotExist).
func (s *DataStore) ReadJSON(name string) (any, error) {
	b, err := s.ReadBytes(name)
	if err != nil {
		return nil, err
	}
	var value any
	if err := json.Unmarshal(b, &value); err != nil {
		return nil, err
	}
	return value, nil
}

// ReadJSONFallback mirrors storage._read_json: missing or malformed returns
// fallback without error.
func (s *DataStore) ReadJSONFallback(name string, fallback any) any {
	value, err := s.ReadJSON(name)
	if err != nil {
		return fallback
	}
	return value
}

// AutoScrapeRun is one recorded automatic-scrape run.
type AutoScrapeRun struct {
	ID        string   `json:"id"`
	StartedAt string   `json:"started_at"`
	Result    string   `json:"result"`
	TaskIDs   []string `json:"task_ids"`
}

// AutoScrapeSchedule mirrors storage._normalize_auto_scrape_schedule.
type AutoScrapeSchedule struct {
	ID             string          `json:"id"`
	Name           string          `json:"name"`
	Enabled        bool            `json:"enabled"`
	Cron           string          `json:"cron"`
	InputDirectory string          `json:"input_directory"`
	PresetID       string          `json:"preset_id"`
	CreatedAt      string          `json:"created_at"`
	UpdatedAt      string          `json:"updated_at"`
	LastRunKey     string          `json:"last_run_key"`
	LastRunAt      string          `json:"last_run_at"`
	LastResult     string          `json:"last_result"`
	Runs           []AutoScrapeRun `json:"runs"`
}

func asRawMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

func rawString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func normalizeSchedule(item map[string]any) *AutoScrapeSchedule {
	scheduleID := strings.TrimSpace(rawString(item, "id"))
	cron := strings.TrimSpace(rawString(item, "cron"))
	inputDirectory := strings.TrimSpace(rawString(item, "input_directory"))
	presetID := strings.TrimSpace(rawString(item, "preset_id"))
	if presetID == "" {
		presetID = "default"
	}
	if scheduleID == "" || cron == "" || inputDirectory == "" {
		return nil
	}
	name := strings.TrimSpace(rawString(item, "name"))
	if name == "" {
		name = "自动刮削规则"
	}
	enabled := true
	if v, ok := item["enabled"]; ok {
		enabled = ToBool(v)
	}
	createdAt := rawString(item, "created_at")
	if strings.TrimSpace(createdAt) == "" {
		createdAt = NowISO()
	}
	updatedAt := rawString(item, "updated_at")
	if strings.TrimSpace(updatedAt) == "" {
		updatedAt = NowISO()
	}
	runs := make([]AutoScrapeRun, 0)
	if rawRuns, ok := item["runs"].([]any); ok {
		for _, value := range rawRuns {
			runMap := asRawMap(value)
			if runMap == nil {
				continue
			}
			runID := strings.TrimSpace(rawString(runMap, "id"))
			if runID == "" {
				continue
			}
			taskIDs := make([]string, 0)
			if rawIDs, ok := runMap["task_ids"].([]any); ok {
				for _, rawID := range rawIDs {
					id := fmt.Sprint(rawID)
					if strings.TrimSpace(id) != "" {
						taskIDs = append(taskIDs, id)
					}
				}
			}
			runs = append(runs, AutoScrapeRun{
				ID:        runID,
				StartedAt: rawString(runMap, "started_at"),
				Result:    rawString(runMap, "result"),
				TaskIDs:   taskIDs,
			})
		}
	} else if rawRuns, ok := item["runs"].([]AutoScrapeRun); ok {
		runs = append(runs, rawRuns...)
		for i := range runs {
			if runs[i].TaskIDs == nil {
				runs[i].TaskIDs = []string{}
			}
		}
	}
	return &AutoScrapeSchedule{
		ID:             scheduleID,
		Name:           name,
		Enabled:        enabled,
		Cron:           cron,
		InputDirectory: inputDirectory,
		PresetID:       presetID,
		CreatedAt:      createdAt,
		UpdatedAt:      updatedAt,
		LastRunKey:     rawString(item, "last_run_key"),
		LastRunAt:      rawString(item, "last_run_at"),
		LastResult:     rawString(item, "last_result"),
		Runs:           runs,
	}
}

func (s *DataStore) readSchedulesRaw() ([]any, error) {
	value, err := s.ReadJSON(FileAutoScrapeSchedules)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []any{}, nil
		}
		return nil, err
	}
	if raw := asRawMap(value); raw != nil {
		if list, ok := raw["schedules"].([]any); ok {
			return list, nil
		}
		return []any{}, nil
	}
	if list, ok := value.([]any); ok {
		return list, nil
	}
	return []any{}, nil
}

// ListAutoScrapeSchedules mirrors storage.list_auto_scrape_schedules.
func (s *DataStore) ListAutoScrapeSchedules() ([]*AutoScrapeSchedule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	list, err := s.readSchedulesRaw()
	if err != nil {
		return nil, err
	}
	out := make([]*AutoScrapeSchedule, 0, len(list))
	for _, entry := range list {
		item := asRawMap(entry)
		if item == nil {
			continue
		}
		if normalized := normalizeSchedule(item); normalized != nil {
			out = append(out, normalized)
		}
	}
	return out, nil
}

// SaveAutoScrapeSchedules mirrors storage.save_auto_scrape_schedules.
func (s *DataStore) SaveAutoScrapeSchedules(schedules []*AutoScrapeSchedule) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, schedule := range schedules {
		if schedule != nil && schedule.Runs == nil {
			schedule.Runs = []AutoScrapeRun{}
		}
	}
	return s.writeJSONLocked(FileAutoScrapeSchedules, map[string]any{"schedules": schedules})
}

// ClaimAutoScrapeScheduleRun atomically reserves a due minute so one schedule
// cannot run twice (storage.py:584).
func (s *DataStore) ClaimAutoScrapeScheduleRun(scheduleID, minuteKey string) (*AutoScrapeSchedule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	source, err := s.readSchedulesRaw()
	if err != nil {
		return nil, err
	}
	var claimed *AutoScrapeSchedule
	changed := false
	for _, entry := range source {
		item := asRawMap(entry)
		if item == nil || rawString(item, "id") != scheduleID {
			continue
		}
		if rawString(item, "last_run_key") == minuteKey {
			break
		}
		now := NowISO()
		item["last_run_key"] = minuteKey
		item["last_run_at"] = now
		item["last_result"] = "正在创建刮削任务"
		runs, _ := item["runs"].([]any)
		runs = append(runs, map[string]any{
			"id":         minuteKey,
			"started_at": now,
			"result":     "正在创建刮削任务",
			"task_ids":   []any{},
		})
		item["runs"] = runs
		item["updated_at"] = now
		claimed = normalizeSchedule(item)
		changed = true
		break
	}
	if !changed {
		return nil, nil
	}
	if err := s.writeJSONLocked(FileAutoScrapeSchedules, map[string]any{"schedules": source}); err != nil {
		return nil, err
	}
	return claimed, nil
}

// SkipAutoScrapeScheduleRun records a skipped run and reserves its minute.
func (s *DataStore) SkipAutoScrapeScheduleRun(scheduleID, minuteKey, result string) (*AutoScrapeSchedule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	source, err := s.readSchedulesRaw()
	if err != nil {
		return nil, err
	}
	for _, entry := range source {
		item := asRawMap(entry)
		if item == nil || rawString(item, "id") != scheduleID {
			continue
		}
		if rawString(item, "last_run_key") == minuteKey {
			return nil, nil
		}
		now := NowISO()
		item["last_run_key"] = minuteKey
		item["last_run_at"] = now
		item["last_result"] = truncateRunes(result, 500)
		runs, _ := item["runs"].([]any)
		runs = append(runs, map[string]any{
			"id":         minuteKey,
			"started_at": now,
			"result":     truncateRunes(result, 500),
			"task_ids":   []any{},
		})
		item["runs"] = runs
		item["updated_at"] = now
		normalized := normalizeSchedule(item)
		if err := s.writeJSONLocked(FileAutoScrapeSchedules, map[string]any{"schedules": source}); err != nil {
			return nil, err
		}
		return normalized, nil
	}
	return nil, nil
}

// RecordAutoScrapeScheduleResult mirrors storage.record_auto_scrape_schedule_result.
func (s *DataStore) RecordAutoScrapeScheduleResult(scheduleID, result string, taskIDs []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	source, err := s.readSchedulesRaw()
	if err != nil {
		return err
	}
	for _, entry := range source {
		item := asRawMap(entry)
		if item == nil || rawString(item, "id") != scheduleID {
			continue
		}
		now := NowISO()
		item["last_result"] = truncateRunes(result, 500)
		item["updated_at"] = now
		if runs, ok := item["runs"].([]any); ok {
			lastRunKey := rawString(item, "last_run_key")
			for i := len(runs) - 1; i >= 0; i-- {
				runMap := asRawMap(runs[i])
				if runMap == nil || rawString(runMap, "id") != lastRunKey {
					continue
				}
				runMap["result"] = truncateRunes(result, 500)
				if taskIDs != nil {
					ids := make([]any, 0, len(taskIDs))
					for _, id := range taskIDs {
						ids = append(ids, id)
					}
					runMap["task_ids"] = ids
				}
				break
			}
			item["runs"] = runs
		}
		if err := s.writeJSONLocked(FileAutoScrapeSchedules, map[string]any{"schedules": source}); err != nil {
			return err
		}
		return nil
	}
	return nil
}

// RecordAutoScrapeScheduleEmpty keeps the minute claim but removes the empty run.
func (s *DataStore) RecordAutoScrapeScheduleEmpty(scheduleID, result string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	source, err := s.readSchedulesRaw()
	if err != nil {
		return err
	}
	for _, entry := range source {
		item := asRawMap(entry)
		if item == nil || rawString(item, "id") != scheduleID {
			continue
		}
		lastRunKey := rawString(item, "last_run_key")
		if runs, ok := item["runs"].([]any); ok {
			filtered := make([]any, 0, len(runs))
			for _, run := range runs {
				runMap := asRawMap(run)
				if runMap != nil && rawString(runMap, "id") == lastRunKey {
					continue
				}
				filtered = append(filtered, run)
			}
			item["runs"] = filtered
		}
		item["last_result"] = truncateRunes(result, 500)
		item["updated_at"] = NowISO()
		return s.writeJSONLocked(FileAutoScrapeSchedules, map[string]any{"schedules": source})
	}
	return nil
}

// DeleteAutoScrapeScheduleRun removes only a saved run record.
func (s *DataStore) DeleteAutoScrapeScheduleRun(scheduleID, runID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	source, err := s.readSchedulesRaw()
	if err != nil {
		return false, err
	}
	for _, entry := range source {
		item := asRawMap(entry)
		if item == nil || rawString(item, "id") != scheduleID {
			continue
		}
		runs, _ := item["runs"].([]any)
		remaining := make([]any, 0, len(runs))
		removed := false
		for _, run := range runs {
			runMap := asRawMap(run)
			if runMap != nil && rawString(runMap, "id") == runID {
				removed = true
				continue
			}
			remaining = append(remaining, run)
		}
		if !removed {
			return false, nil
		}
		item["runs"] = remaining
		item["updated_at"] = NowISO()
		if err := s.writeJSONLocked(FileAutoScrapeSchedules, map[string]any{"schedules": source}); err != nil {
			return false, err
		}
		return true, nil
	}
	return false, nil
}

func truncateRunes(s string, limit int) string {
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	return string(r[:limit])
}
