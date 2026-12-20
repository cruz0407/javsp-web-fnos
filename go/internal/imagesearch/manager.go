package imagesearch

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"javsp-go/internal/httpsrv"
	"javsp-go/internal/imaging"
)

// disabledDetail is the frozen message returned by the image-search data
// endpoints while the feature is off. Disabled requests never create the
// index instance, open SQLite or read media fingerprints.
const disabledDetail = "以图搜片未启用，请在系统设置中启用"

// indexCleanupFiles are the only files the manual cleanup may remove: the
// image-search SQLite index and its SQLite sidecars. Nothing else in data/
// (tasks.db, media_index.db, thumbnails, config or other caches) is touched.
var indexCleanupFiles = []string{
	"image-search.sqlite3",
	"image-search.sqlite3-wal",
	"image-search.sqlite3-shm",
	"image-search.sqlite3-journal",
}

// Manager owns the image-search feature lifecycle: the persisted enable
// switch, the single lazily-created index instance and the serialized
// enable/disable/cleanup transitions.
type Manager struct {
	deps    IndexDeps
	dataDir string
	store   *SettingsStore

	// mu serializes state transitions (startup bootstrap, enable, disable,
	// cleanup, close). opMu separates the data plane (status/query/thumbnail
	// hold a read lock for the whole call) from disable/cleanup (write lock,
	// so they wait for in-flight reads/writes to exit).
	mu   sync.Mutex
	opMu sync.RWMutex

	running atomic.Bool
	index   *ImageIndex
	started bool
}

// NewManager builds a manager without touching the index database or starting
// any goroutine. Start applies the persisted switch.
func NewManager(deps IndexDeps) *Manager {
	dataDir := resolveDataDir(deps.DataDir)
	deps.DataDir = dataDir
	return &Manager{deps: deps, dataDir: dataDir, store: NewSettingsStore(dataDir)}
}

// Start applies the persisted setting: disabled (default when no explicit
// configuration exists) starts nothing and creates no index database.
func (m *Manager) Start() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.started {
		return
	}
	m.started = true
	if !m.store.Load().Enabled {
		return
	}
	m.enableLocked()
}

// Close stops background work for process shutdown without changing the
// persisted setting, so an enabled feature comes back on the next start.
func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.opMu.Lock()
	defer m.opMu.Unlock()
	m.running.Store(false)
	if m.index != nil {
		m.index.Stop()
	}
}

// Enabled reports the current effective state (used by httpsrv's optional
// disabled gate).
func (m *Manager) Enabled() bool { return m.running.Load() }

// SettingsStore exposes the persisted store for tests and routes.
func (m *Manager) SettingsStore() *SettingsStore { return m.store }

// enableLocked creates the single index instance on demand and starts its
// background scan. Existing valid rows in data/image-search.sqlite3 are
// reused by the incremental scan. Caller holds m.mu.
func (m *Manager) enableLocked() {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	if m.index == nil {
		m.index = NewIndex(m.deps)
	} else {
		// Re-enabling resumes scanning even if the index was paused before it
		// was disabled (pause is process-memory state).
		m.index.SetPaused(false)
	}
	m.running.Store(true)
	m.index.Start()
}

// disableLocked cancels the background scan, waits for it to exit and raises
// the disabled gate. Existing index data is kept. Caller holds m.mu.
func (m *Manager) disableLocked() {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	m.running.Store(false)
	if m.index != nil {
		m.index.Stop()
	}
}

// SetEnabled persists an explicit choice and applies it. Calls are idempotent
// and serialized: concurrent toggles cannot create a second index instance or
// a duplicate scan; a failure to persist leaves the previous state untouched.
func (m *Manager) SetEnabled(enabled bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if enabled {
		if m.running.Load() {
			return nil
		}
		if err := m.store.Save(true); err != nil {
			return err
		}
		m.enableLocked()
		return nil
	}
	if !m.running.Load() {
		// Persist the explicit "off" choice even when it was already the
		// default (new installs / upgrades with no file).
		return m.store.Save(false)
	}
	if err := m.store.Save(false); err != nil {
		return err
	}
	m.disableLocked()
	return nil
}

// Status implements httpsrv.ImageSearchSource.
func (m *Manager) Status() *httpsrv.OrderedMap {
	m.opMu.RLock()
	defer m.opMu.RUnlock()
	if !m.running.Load() || m.index == nil {
		return m.disabledStatus()
	}
	return m.index.Status()
}

func (m *Manager) disabledStatus() *httpsrv.OrderedMap {
	model := httpsrv.NewOrderedMap().
		Set("id", imaging.ModelV2.ID).
		Set("weights_required", imaging.ModelV2.WeightsRequired).
		Set("semantic", imaging.ModelV2.Semantic)
	return httpsrv.NewOrderedMap().
		Set("state", "disabled").
		Set("ready", false).
		Set("images", 0).
		Set("films", 0).
		Set("skipped", 0).
		Set("scanned_films", 0).
		Set("last_finished_at", nil).
		Set("detail", disabledDetail).
		Set("model", model)
}

// Query implements httpsrv.ImageSearchSource.
func (m *Manager) Query(content []byte, mime string) ([]any, *httpsrv.HTTPError) {
	m.opMu.RLock()
	defer m.opMu.RUnlock()
	if !m.running.Load() || m.index == nil {
		return nil, httpsrv.ErrHTTP(http.StatusNotFound, disabledDetail)
	}
	return m.index.Query(content, mime)
}

// Thumbnail implements httpsrv.ImageSearchSource.
func (m *Manager) Thumbnail(imageID string) ([]byte, bool, *httpsrv.HTTPError) {
	m.opMu.RLock()
	defer m.opMu.RUnlock()
	if !m.running.Load() || m.index == nil {
		return nil, false, httpsrv.ErrHTTP(http.StatusNotFound, disabledDetail)
	}
	return m.index.Thumbnail(imageID)
}

// ScheduleRebuild schedules a rebuild while enabled; disabled requests are
// rejected without creating the index.
func (m *Manager) ScheduleRebuild() (*httpsrv.OrderedMap, *httpsrv.HTTPError) {
	m.opMu.RLock()
	defer m.opMu.RUnlock()
	if !m.running.Load() || m.index == nil {
		return nil, httpsrv.ErrHTTP(http.StatusNotFound, disabledDetail)
	}
	return m.index.ScheduleRebuild(), nil
}

// SetPaused pauses/resumes the index while enabled.
func (m *Manager) SetPaused(paused bool) (*httpsrv.OrderedMap, *httpsrv.HTTPError) {
	m.opMu.RLock()
	defer m.opMu.RUnlock()
	if !m.running.Load() || m.index == nil {
		return nil, httpsrv.ErrHTTP(http.StatusNotFound, disabledDetail)
	}
	return m.index.SetPaused(paused), nil
}

// hasIndex reports whether any image-search index file exists. It only stats
// files (never opens SQLite or creates anything).
func (m *Manager) hasIndex() bool {
	for _, name := range indexCleanupFiles {
		info, err := os.Stat(filepath.Join(m.dataDir, name))
		if err == nil && info.Mode().IsRegular() {
			return true
		}
	}
	return false
}

// SettingsPayload is the response of GET/PUT /api/image-search/settings.
func (m *Manager) SettingsPayload() *httpsrv.OrderedMap {
	return httpsrv.NewOrderedMap().
		Set("enabled", m.running.Load()).
		Set("index_present", m.hasIndex())
}

// CleanupResult describes one manual index cleanup.
type CleanupResult struct {
	Removed []string
}

// Cleanup deletes only the image-search index files while the feature is
// disabled. It waits for any in-flight data-plane operation through opMu and
// requires the stopped state, so no read/write can still be using the files.
// The persisted off setting and every non-image-search file stay untouched.
func (m *Manager) Cleanup() ([]string, *httpsrv.HTTPError) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.running.Load() || m.store.Load().Enabled {
		return nil, httpsrv.ErrHTTP(http.StatusConflict, "请先关闭以图搜片再清理图搜索引")
	}
	m.opMu.Lock()
	defer m.opMu.Unlock()
	if m.index != nil {
		// No-op when already stopped; guarantees the scan goroutine exited
		// before deleting its database.
		m.index.Stop()
	}
	removed := make([]string, 0, len(indexCleanupFiles))
	for _, name := range indexCleanupFiles {
		path := filepath.Join(m.dataDir, name)
		if filepath.Dir(path) != m.dataDir {
			return removed, httpsrv.ErrHTTP(http.StatusInternalServerError, "清理图搜索引失败：路径不在数据目录内")
		}
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return removed, httpsrv.ErrHTTP(http.StatusInternalServerError, "清理图搜索引失败："+err.Error())
		}
		if info.IsDir() {
			return removed, httpsrv.ErrHTTP(http.StatusInternalServerError, "清理图搜索引失败：索引路径不是文件")
		}
		if err := os.Remove(path); err != nil {
			return removed, httpsrv.ErrHTTP(http.StatusInternalServerError, "清理图搜索引失败："+err.Error())
		}
		removed = append(removed, name)
	}
	// Drop the stopped instance (status/cache) so the next enable starts a
	// fresh index rather than reporting stale counts for a deleted database.
	m.index = nil
	return removed, nil
}

// RegisterRoutes mounts the image-search routes on mux (guarded by the frozen
// route-table auth levels through guard): the two frozen admin actions plus
// the settings switch and manual cleanup entry.
func (m *Manager) RegisterRoutes(mux *http.ServeMux, guard GuardFunc) {
	wrap := func(method, path string, fn http.HandlerFunc) http.Handler {
		var handler http.Handler = fn
		if guard != nil {
			handler = guard(method, path, handler)
		}
		return handler
	}
	mux.Handle("POST /api/image-search/rebuild", wrap("POST", "/api/image-search/rebuild", m.rebuildHandler))
	mux.Handle("POST /api/image-search/pause", wrap("POST", "/api/image-search/pause", m.pauseHandler))
	mux.Handle("GET /api/image-search/settings", wrap("GET", "/api/image-search/settings", m.settingsGetHandler))
	mux.Handle("PUT /api/image-search/settings", wrap("PUT", "/api/image-search/settings", m.settingsPutHandler))
	mux.Handle("DELETE /api/image-search/index", wrap("DELETE", "/api/image-search/index", m.cleanupHandler))
}

func (m *Manager) rebuildHandler(w http.ResponseWriter, r *http.Request) {
	status, apiErr := m.ScheduleRebuild()
	if apiErr != nil {
		writeDetail(w, apiErr.Status, apiErr.Detail)
		return
	}
	writeJSON(w, http.StatusAccepted, status)
}

func (m *Manager) pauseHandler(w http.ResponseWriter, r *http.Request) {
	if r.Body == nil {
		writeDetail(w, http.StatusUnprocessableEntity, "请求参数无效：paused")
		return
	}
	dec := json.NewDecoder(r.Body)
	dec.UseNumber()
	raw := map[string]any{}
	if err := dec.Decode(&raw); err != nil {
		writeDetail(w, http.StatusUnprocessableEntity, "请求体不是有效的 JSON")
		return
	}
	value, ok := raw["paused"]
	paused, isBool := value.(bool)
	if !ok || !isBool {
		writeDetail(w, http.StatusUnprocessableEntity, "请求参数无效：paused")
		return
	}
	status, apiErr := m.SetPaused(paused)
	if apiErr != nil {
		writeDetail(w, apiErr.Status, apiErr.Detail)
		return
	}
	writeJSON(w, http.StatusOK, status)
}

func (m *Manager) settingsGetHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, m.SettingsPayload())
}

func (m *Manager) settingsPutHandler(w http.ResponseWriter, r *http.Request) {
	if r.Body == nil {
		writeDetail(w, http.StatusUnprocessableEntity, "请求参数无效：enabled")
		return
	}
	dec := json.NewDecoder(r.Body)
	dec.UseNumber()
	raw := map[string]any{}
	if err := dec.Decode(&raw); err != nil {
		writeDetail(w, http.StatusUnprocessableEntity, "请求体不是有效的 JSON")
		return
	}
	value, ok := raw["enabled"]
	enabled, isBool := value.(bool)
	if !ok || !isBool {
		writeDetail(w, http.StatusUnprocessableEntity, "请求参数无效：enabled")
		return
	}
	if err := m.SetEnabled(enabled); err != nil {
		writeDetail(w, http.StatusInternalServerError, "保存以图搜片设置失败："+err.Error())
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, m.SettingsPayload())
}

func (m *Manager) cleanupHandler(w http.ResponseWriter, r *http.Request) {
	// Explicit second confirmation is enforced server-side too: confirm must
	// be a strict boolean true; missing/other bodies never delete anything.
	if r.Body == nil {
		writeDetail(w, http.StatusUnprocessableEntity, "需要明确确认后才能清理图搜索引")
		return
	}
	dec := json.NewDecoder(r.Body)
	dec.UseNumber()
	raw := map[string]any{}
	if err := dec.Decode(&raw); err != nil {
		writeDetail(w, http.StatusUnprocessableEntity, "需要明确确认后才能清理图搜索引")
		return
	}
	confirmed, _ := raw["confirm"].(bool)
	if !confirmed {
		writeDetail(w, http.StatusUnprocessableEntity, "需要明确确认后才能清理图搜索引")
		return
	}
	removed, apiErr := m.Cleanup()
	if apiErr != nil {
		writeDetail(w, apiErr.Status, apiErr.Detail)
		return
	}
	names := make([]any, 0, len(removed))
	for _, name := range removed {
		names = append(names, name)
	}
	payload := m.SettingsPayload().
		Set("ok", true).
		Set("removed", names)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, payload)
}
