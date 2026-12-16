package fnos

import (
	"os"
	"strings"
	"sync"
	"time"
)

// MAX_LOG_LINES mirrors manager.MAX_LOG_LINES.
const MAX_LOG_LINES = 800

// BridgeManager is the in-process bridge state holder: settings cache, bounded
// log ring, and the durable scrape-completion queue (pending). The cron
// scheduler thread itself lives in the coordinator's scheduler wiring.
type BridgeManager struct {
	mu       sync.RWMutex
	logMu    sync.Mutex
	settings *BridgeSettings
	logs     []string
	syncing  bool
	lastRun  *Summary
}

// NewManager returns a manager with lazily loaded settings.
func NewManager() *BridgeManager {
	return &BridgeManager{logs: []string{}}
}

// Settings returns the cached settings, loading data/fnos_bridge.json once.
func (m *BridgeManager) Settings() BridgeSettings {
	m.mu.RLock()
	if m.settings != nil {
		cached := *m.settings
		m.mu.RUnlock()
		return cached
	}
	m.mu.RUnlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.settings == nil {
		loaded := LoadSettings()
		m.settings = &loaded
	}
	return *m.settings
}

// SaveSettings merges payload into the current settings, validates, persists
// atomically and returns the new settings plus any validation problems.
func (m *BridgeManager) SaveSettings(payload map[string]any) (BridgeSettings, []string) {
	current := m.Settings()
	merged, err := current.Merged(payload)
	if err != nil {
		return current, []string{"设置格式不正确：" + err.Error()}
	}
	if problems := merged.Validate(); len(problems) > 0 {
		return current, problems
	}
	m.mu.Lock()
	m.settings = &merged
	m.mu.Unlock()
	if err := SaveSettings(merged); err != nil {
		m.Log("[WARN] 设置保存失败：" + err.Error())
	} else {
		message := "[INFO] 设置已保存"
		if merged.Cron != current.Cron {
			message += "（定时已更新）"
		}
		m.Log(message)
	}
	return merged, nil
}

// ReloadSettings drops the cache and rereads the settings file.
func (m *BridgeManager) ReloadSettings() BridgeSettings {
	m.mu.Lock()
	loaded := LoadSettings()
	m.settings = &loaded
	m.mu.Unlock()
	return loaded
}

// Log appends one timestamped line to the bounded log ring.
func (m *BridgeManager) Log(message string) {
	stamp := time.Now().Format("15:04:05")
	m.logMu.Lock()
	m.logs = append(m.logs, stamp+" "+message)
	if len(m.logs) > MAX_LOG_LINES {
		m.logs = m.logs[len(m.logs)-MAX_LOG_LINES:]
	}
	m.logMu.Unlock()
}

// Logs returns up to limit most recent log lines (limit <= 0 means all).
func (m *BridgeManager) Logs(limit int) []string {
	m.logMu.Lock()
	items := append([]string(nil), m.logs...)
	m.logMu.Unlock()
	if limit > 0 && len(items) > limit {
		items = items[len(items)-limit:]
	}
	return items
}

// NotifyScrapeCompleted queues this batch's paths durably (pending) and reports
// whether the auto-sync trigger is armed. Queuing happens even when
// auto_sync_after_scrape is disabled so the next manual run picks the films up.
func (m *BridgeManager) NotifyScrapeCompleted(paths []string) bool {
	queued := 0
	if len(paths) > 0 {
		state := &State{Path: StatePath()}
		if count, err := state.Enqueue(paths, "scrape", nil); err == nil {
			queued = count
		} else {
			m.Log("[WARN] 刮削变更入队失败：" + err.Error())
		}
	}
	settings := m.Settings()
	if !settings.AutoSyncAfterScrape {
		return false
	}
	if queued > 0 {
		m.Log("[INFO] 刮削成功（新增 " + itoa(queued) + " 条待处理路径），等待 30 秒合并后自动同步飞牛影视")
	} else {
		m.Log("[INFO] 刮削成功，等待 30 秒合并后自动同步飞牛影视")
	}
	return true
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	negative := n < 0
	if negative {
		n = -n
	}
	digits := []byte{}
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	if negative {
		return "-" + string(digits)
	}
	return string(digits)
}

// SettingsDefaultsFromEnv is a convenience wrapper used by wiring.
func SettingsDefaultsFromEnv() BridgeSettings { return DefaultSettings() }

var _ = os.Getenv
var _ = strings.TrimSpace
