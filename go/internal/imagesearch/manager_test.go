package imagesearch

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"javsp-go/internal/httpsrv"
)

func managerFixtureDeps(f *indexFixture) IndexDeps {
	return IndexDeps{DataDir: f.dataDir, Tasks: f.catalog, ScanDelay: 1e-9, Interval: time.Hour}
}

func waitManagerState(t *testing.T, m *Manager, want string, timeout time.Duration) map[string]any {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last map[string]any
	for {
		last = statusMap(t, m.Status())
		if last["state"] == want {
			return last
		}
		if time.Now().After(deadline) {
			t.Fatalf("manager state = %v, want %s", last, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func waitManagerDetail(t *testing.T, m *Manager, timeout time.Duration) map[string]any {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last map[string]any
	for {
		last = statusMap(t, m.Status())
		if detail, _ := last["detail"].(string); detail != "" {
			return last
		}
		if time.Now().After(deadline) {
			t.Fatalf("manager never reported a scan detail: %v", last)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// readingIndex runs fn with the manager's data-plane read lock held so tests
// observe the same serialization HTTP requests use.
func readingIndex(m *Manager, fn func(index *ImageIndex)) {
	m.opMu.RLock()
	defer m.opMu.RUnlock()
	fn(m.index)
}

func TestSettingsStoreDefaultOffAndExplicitPersistence(t *testing.T) {
	dir := t.TempDir()
	store := NewSettingsStore(dir)
	if got := store.Load(); got.Enabled {
		t.Fatalf("missing settings file must default off, got %+v", got)
	}
	// Malformed JSON and missing/non-boolean enabled are not explicit choices.
	for _, content := range []string{"{", `{"enabled":"yes"}`, `{}`, `null`, `[]`} {
		writeFile(t, store.Path(), []byte(content))
		if got := store.Load(); got.Enabled {
			t.Fatalf("settings %q must default off, got %+v", content, got)
		}
	}
	if err := store.Save(true); err != nil {
		t.Fatalf("Save(true): %v", err)
	}
	if got := NewSettingsStore(dir).Load(); !got.Enabled {
		t.Fatal("explicit enabled must survive a fresh store (restart)")
	}
	raw, err := os.ReadFile(store.Path())
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil || decoded["enabled"] != true {
		t.Fatalf("settings file = %s err=%v", raw, err)
	}
	if err := store.Save(false); err != nil {
		t.Fatalf("Save(false): %v", err)
	}
	if got := NewSettingsStore(dir).Load(); got.Enabled {
		t.Fatal("explicit disabled must survive a fresh store (restart)")
	}
	raw, _ = os.ReadFile(store.Path())
	if err := json.Unmarshal(raw, &decoded); err != nil || decoded["enabled"] != false {
		t.Fatalf("explicit off not persisted: %s err=%v", raw, err)
	}
}

type countingCatalog struct {
	inner CatalogRepository
	mu    sync.Mutex
	calls int
}

func (c *countingCatalog) Catalog(ctx context.Context) (map[string]any, error) {
	c.mu.Lock()
	c.calls++
	c.mu.Unlock()
	return c.inner.Catalog(ctx)
}

func (c *countingCatalog) CatalogDetail(ctx context.Context, filmID string) (map[string]any, error) {
	c.mu.Lock()
	c.calls++
	c.mu.Unlock()
	return c.inner.CatalogDetail(ctx, filmID)
}

func (c *countingCatalog) Calls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

// TestManagerDefaultOffNoIndexNoScanAcrossCycles covers the new default:
// without explicit configuration the feature stays off across scheduled scan
// cycles, never creates the index database, never reads the catalog (the
// scan/fingerprint entry) and every data endpoint refuses without waking it.
func TestManagerDefaultOffNoIndexNoScanAcrossCycles(t *testing.T) {
	f := newIndexFixture(t)
	catalog := &countingCatalog{inner: f.catalog}
	deps := IndexDeps{DataDir: f.dataDir, Tasks: catalog, ScanDelay: 1e-9, Interval: 15 * time.Millisecond}
	m := NewManager(deps)
	m.Start()
	defer m.Close()
	if m.Enabled() {
		t.Fatal("missing settings file must start disabled")
	}
	if m.index != nil {
		t.Fatal("disabled manager must not create an index instance")
	}
	// Several scheduled intervals pass with no scan and no database.
	time.Sleep(120 * time.Millisecond)
	dbPath := filepath.Join(f.dataDir, "image-search.sqlite3")
	if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
		t.Fatalf("disabled manager initialized index db: %v", err)
	}
	if calls := catalog.Calls(); calls != 0 {
		t.Fatalf("disabled manager read the catalog %d times (scan/fingerprint ran)", calls)
	}
	status := statusMap(t, m.Status())
	if status["state"] != "disabled" || status["ready"] != false || m.Enabled() {
		t.Fatalf("disabled status = %v", status)
	}
	if _, apiErr := m.Query(f.posterB, "image/jpeg"); apiErr == nil || apiErr.Status != 404 || apiErr.Detail != disabledDetail {
		t.Fatalf("disabled query = %v", apiErr)
	}
	if _, _, apiErr := m.Thumbnail(strings.Repeat("a", 64)); apiErr == nil || apiErr.Status != 404 || apiErr.Detail != disabledDetail {
		t.Fatalf("disabled thumbnail = %v", apiErr)
	}
	if _, apiErr := m.ScheduleRebuild(); apiErr == nil || apiErr.Status != 404 || apiErr.Detail != disabledDetail {
		t.Fatalf("disabled rebuild = %v", apiErr)
	}
	if _, apiErr := m.SetPaused(true); apiErr == nil || apiErr.Status != 404 || apiErr.Detail != disabledDetail {
		t.Fatalf("disabled pause = %v", apiErr)
	}
	// None of the refused calls woke the feature or created the database.
	if m.index != nil || m.Enabled() {
		t.Fatal("disabled API calls must not wake the index")
	}
	if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
		t.Fatalf("disabled API calls created the index db: %v", err)
	}
	if calls := catalog.Calls(); calls != 0 {
		t.Fatalf("disabled API calls touched the catalog %d times", calls)
	}
	var payload map[string]any
	if err := json.Unmarshal(httpsrv.DumpJSON(m.SettingsPayload()), &payload); err != nil || payload["enabled"] != false || payload["index_present"] != false {
		t.Fatalf("settings payload = %s err=%v", httpsrv.DumpJSON(m.SettingsPayload()), err)
	}
	// An explicit "off" is persisted and survives restart.
	if err := m.SetEnabled(false); err != nil {
		t.Fatalf("SetEnabled(false): %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(f.dataDir, SettingsFile))
	if err != nil {
		t.Fatalf("explicit false not written: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil || decoded["enabled"] != false {
		t.Fatalf("settings file = %s err=%v", raw, err)
	}
}

// TestManagerEnableBuildsIndexReusesOnRestartAndDisable covers on-demand
// creation, query hit, restart persistence and reuse of the existing index.
func TestManagerEnableBuildsIndexReusesOnRestartAndDisable(t *testing.T) {
	f := newIndexFixture(t)
	m := NewManager(managerFixtureDeps(f))
	m.Start()
	if err := m.SetEnabled(true); err != nil {
		t.Fatalf("SetEnabled(true): %v", err)
	}
	status := waitManagerState(t, m, "ready", 5*time.Second)
	if intOfAny(status["images"]) != 3 || intOfAny(status["films"]) != 1 || status["ready"] != true {
		t.Fatalf("enabled scan status = %v", status)
	}
	results, apiErr := m.Query(f.posterB, "image/jpeg")
	if apiErr != nil || len(results) != 1 {
		t.Fatalf("enabled query = %v err=%v", results, apiErr)
	}
	dbPath := filepath.Join(f.dataDir, "image-search.sqlite3")
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatalf("enabled scan did not create index db: %v", err)
	}
	rowID := func() int {
		db, err := sql.Open("sqlite", dbPath)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var id int
		if err := db.QueryRow("SELECT rowid FROM images WHERE path=?", f.poster).Scan(&id); err != nil {
			t.Fatalf("read index rowid: %v", err)
		}
		return id
	}
	beforeRowID := rowID()
	m.Close()

	// Restart: explicit enabled choice re-enables and the existing index is
	// reused (same rows immediately queryable after the incremental scan).
	m2 := NewManager(managerFixtureDeps(f))
	m2.Start()
	if !m2.Enabled() {
		t.Fatal("explicit enabled must persist across restart")
	}
	status2 := waitManagerState(t, m2, "ready", 5*time.Second)
	if intOfAny(status2["images"]) != 3 {
		t.Fatalf("restart reused index status = %v", status2)
	}
	if afterRowID := rowID(); afterRowID != beforeRowID {
		t.Fatalf("restart re-extracted unchanged rows instead of reusing them: rowid %d -> %d", beforeRowID, afterRowID)
	}
	if results, apiErr := m2.Query(f.posterB, "image/jpeg"); apiErr != nil || len(results) != 1 {
		t.Fatalf("query after restart = %v err=%v", results, apiErr)
	}

	// Disable keeps the existing index by default.
	if err := m2.SetEnabled(false); err != nil {
		t.Fatalf("SetEnabled(false): %v", err)
	}
	if m2.Enabled() || statusMap(t, m2.Status())["state"] != "disabled" {
		t.Fatalf("disabled state not applied: %s", httpsrv.DumpJSON(m2.Status()))
	}
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatalf("disabling must keep the existing index: %v", err)
	}
	m2.Close()

	// Restart again: explicit disabled persists and starts nothing.
	m3 := NewManager(managerFixtureDeps(f))
	m3.Start()
	defer m3.Close()
	if m3.Enabled() || m3.index != nil {
		t.Fatal("explicit disabled must stay off across restart")
	}
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatalf("disabled restart must keep the existing index: %v", err)
	}
}

// TestManagerDisableDuringScanCancelsAndStops covers turning the feature off
// while the background scan is mid-film: the scan is cancelled, Stop waits for
// it to exit, and no further scan work happens.
func TestManagerDisableDuringScanCancelsAndStops(t *testing.T) {
	f := newIndexFixture(t)
	deps := managerFixtureDeps(f)
	deps.ScanLatency = 300 * time.Millisecond
	m := NewManager(deps)
	m.Start()
	defer m.Close()
	if err := m.SetEnabled(true); err != nil {
		t.Fatalf("SetEnabled(true): %v", err)
	}
	// Wait until the scan goroutine is actually running (inside the film).
	deadline := time.Now().Add(3 * time.Second)
	for {
		var building bool
		readingIndex(m, func(index *ImageIndex) {
			if index != nil {
				index.mu.Lock()
				building = index.building
				index.mu.Unlock()
			}
		})
		if building {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("background scan never entered building state")
		}
		time.Sleep(5 * time.Millisecond)
	}
	start := time.Now()
	if err := m.SetEnabled(false); err != nil {
		t.Fatalf("SetEnabled(false): %v", err)
	}
	elapsed := time.Since(start)
	if m.Enabled() || statusMap(t, m.Status())["state"] != "disabled" {
		t.Fatal("disable did not apply")
	}
	if elapsed > 1*time.Second {
		t.Fatalf("disable waited %v; the in-flight scan sleep should abort at once", elapsed)
	}
	var scansAfter, startedAfter bool
	var scans int
	// The same index instance is kept stopped; no scan goroutine remains.
	readingIndexKeep(m, func(index *ImageIndex) {
		if index != nil {
			index.lifeMu.Lock()
			startedAfter = index.started
			index.lifeMu.Unlock()
			index.mu.Lock()
			scansAfter = index.building
			scans = index.scans
			index.mu.Unlock()
		}
	})
	if startedAfter || scansAfter {
		t.Fatalf("scan goroutine still running after disable: started=%v building=%v", startedAfter, scansAfter)
	}
	time.Sleep(350 * time.Millisecond)
	readingIndexKeep(m, func(index *ImageIndex) {
		if index != nil {
			index.mu.Lock()
			now := index.scans
			index.mu.Unlock()
			if now != scans {
				t.Fatalf("scan count moved after disable: %d -> %d", scans, now)
			}
		}
	})
	// Re-enabling performs a clean scan that completes and matches.
	if err := m.SetEnabled(true); err != nil {
		t.Fatalf("re-enable: %v", err)
	}
	waitManagerState(t, m, "ready", 5*time.Second)
	if results, apiErr := m.Query(f.posterB, "image/jpeg"); apiErr != nil || len(results) != 1 {
		t.Fatalf("query after re-enable = %v err=%v", results, apiErr)
	}
}

func readingIndexKeep(m *Manager, fn func(index *ImageIndex)) {
	m.opMu.RLock()
	defer m.opMu.RUnlock()
	fn(m.index)
}

// TestManagerConcurrentAndRepeatedTogglesAreIdempotent ensures concurrent or
// repeated enable/disable calls never create duplicate instances or scans.
func TestManagerConcurrentAndRepeatedTogglesAreIdempotent(t *testing.T) {
	f := newIndexFixture(t)
	m := NewManager(managerFixtureDeps(f))
	m.Start()
	defer m.Close()

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- m.SetEnabled(true)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent enable: %v", err)
		}
	}
	waitManagerState(t, m, "ready", 5*time.Second)
	var runs, scans int
	readingIndexKeep(m, func(index *ImageIndex) {
		index.lifeMu.Lock()
		runs = index.runs
		index.lifeMu.Unlock()
		index.mu.Lock()
		scans = index.scans
		index.mu.Unlock()
	})
	if runs != 1 || scans != 1 {
		t.Fatalf("concurrent enable produced runs=%d scans=%d, want 1/1", runs, scans)
	}
	// Repeated enable while enabled is a no-op.
	if err := m.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	readingIndexKeep(m, func(index *ImageIndex) {
		index.lifeMu.Lock()
		if index.runs != 1 {
			t.Errorf("repeated enable started another run: %d", index.runs)
		}
		index.lifeMu.Unlock()
	})

	// Concurrent disable: every caller succeeds, one stop, no goroutine left.
	disableErrs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			disableErrs <- m.SetEnabled(false)
		}()
	}
	wg.Wait()
	close(disableErrs)
	for err := range disableErrs {
		if err != nil {
			t.Fatalf("concurrent disable: %v", err)
		}
	}
	if m.Enabled() {
		t.Fatal("still enabled after concurrent disable")
	}

	// Repeated off/on cycles are idempotent and keep one instance.
	for cycle := 0; cycle < 4; cycle++ {
		if err := m.SetEnabled(true); err != nil {
			t.Fatalf("cycle %d enable: %v", cycle, err)
		}
		waitManagerState(t, m, "ready", 5*time.Second)
		if err := m.SetEnabled(false); err != nil {
			t.Fatalf("cycle %d disable: %v", cycle, err)
		}
		if m.Enabled() {
			t.Fatalf("cycle %d still enabled", cycle)
		}
	}
	readingIndexKeep(m, func(index *ImageIndex) {
		if index == nil {
			t.Fatal("disable dropped the index instance")
		}
		index.lifeMu.Lock()
		if index.runs != 5 {
			t.Fatalf("off/on cycles started %d runs, want 5", index.runs)
		}
		index.lifeMu.Unlock()
	})
}

// TestManagerScanErrorIsRecoverable makes the index database path unusable:
// the scan records an error while the explicit enabled choice remains, then
// disabling, fixing the path and enabling recovers to a working index.
func TestManagerScanErrorIsRecoverable(t *testing.T) {
	f := newIndexFixture(t)
	if err := os.MkdirAll(f.dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(f.dataDir, "image-search.sqlite3")
	if err := os.Mkdir(dbPath, 0o755); err != nil {
		t.Fatal(err)
	}
	m := NewManager(managerFixtureDeps(f))
	m.Start()
	defer m.Close()
	if err := m.SetEnabled(true); err != nil {
		t.Fatalf("SetEnabled(true): %v", err)
	}
	status := waitManagerDetail(t, m, 5*time.Second)
	if status["state"] != "error" || status["ready"] != false {
		t.Fatalf("broken index status = %v", status)
	}
	if !m.Enabled() {
		t.Fatal("explicit enabled choice must remain persisted after a scan error")
	}
	if err := m.SetEnabled(false); err != nil {
		t.Fatalf("disable after error: %v", err)
	}
	if err := os.Remove(dbPath); err != nil {
		t.Fatalf("remove blocking directory: %v", err)
	}
	if err := m.SetEnabled(true); err != nil {
		t.Fatalf("re-enable after fixing path: %v", err)
	}
	waitManagerState(t, m, "ready", 5*time.Second)
	if results, apiErr := m.Query(f.posterB, "image/jpeg"); apiErr != nil || len(results) != 1 {
		t.Fatalf("query after recovery = %v err=%v", results, apiErr)
	}
}

// TestManagerCleanupScopeAndWaitsForInFlightReads verifies the manual cleanup
// entry: only image-search files are removed, the explicit off setting and all
// other data stay, cleanup waits for in-flight data-plane operations and is
// rejected while enabled.
func TestManagerCleanupScopeAndWaitsForInFlightReads(t *testing.T) {
	f := newIndexFixture(t)
	m := NewManager(managerFixtureDeps(f))
	m.Start()
	defer m.Close()
	if err := m.SetEnabled(true); err != nil {
		t.Fatalf("SetEnabled(true): %v", err)
	}
	waitManagerState(t, m, "ready", 5*time.Second)
	if _, apiErr := m.Cleanup(); apiErr == nil || apiErr.Status != 409 {
		t.Fatalf("cleanup while enabled = %v, want 409", apiErr)
	}
	// Sidecar files and unrelated data that must never be deleted.
	writeFile(t, filepath.Join(f.dataDir, "image-search.sqlite3-wal"), []byte("wal"))
	writeFile(t, filepath.Join(f.dataDir, "image-search.sqlite3-shm"), []byte("shm"))
	unrelated := map[string][]byte{
		"tasks.db":                              []byte("tasks-db"),
		"media_index.db":                        []byte("media-index-db"),
		"config.yml":                            []byte("scanner:\n  manual: false\n"),
		"ffmpeg-settings.json":                  []byte(`{"mode":"none"}`),
		filepath.Join("thumbnails", "keep.jpg"): []byte("thumbnail-bytes"),
	}
	for name, content := range unrelated {
		writeFile(t, filepath.Join(f.dataDir, name), content)
	}
	if err := m.SetEnabled(false); err != nil {
		t.Fatalf("SetEnabled(false): %v", err)
	}

	// Simulate an in-flight read: cleanup must wait until it exits.
	m.opMu.RLock()
	done := make(chan struct{})
	var removed []string
	var apiErr *httpsrv.HTTPError
	go func() {
		removed, apiErr = m.Cleanup()
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("cleanup finished while a read was still in flight")
	case <-time.After(80 * time.Millisecond):
	}
	m.opMu.RUnlock()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("cleanup never finished after the in-flight read exited")
	}
	if apiErr != nil {
		t.Fatalf("cleanup: %v", apiErr)
	}
	joined := strings.Join(removed, ",")
	for _, want := range []string{"image-search.sqlite3", "image-search.sqlite3-wal", "image-search.sqlite3-shm"} {
		if !strings.Contains(joined, want) {
			t.Errorf("cleanup removed %v, missing %s", removed, want)
		}
	}
	if strings.Contains(joined, SettingsFile) {
		t.Fatalf("cleanup must not remove the settings file: %v", removed)
	}
	for _, name := range indexCleanupFiles {
		if _, err := os.Stat(filepath.Join(f.dataDir, name)); !os.IsNotExist(err) {
			t.Errorf("image-search file %s still exists: %v", name, err)
		}
	}
	for name, content := range unrelated {
		got, err := os.ReadFile(filepath.Join(f.dataDir, name))
		if err != nil || string(got) != string(content) {
			t.Errorf("unrelated file %s changed: err=%v content=%q", name, err, got)
		}
	}
	if _, err := os.Stat(f.poster); err != nil {
		t.Errorf("media artwork was touched: %v", err)
	}
	if _, err := os.Stat(f.video); err != nil {
		t.Errorf("media video was touched: %v", err)
	}
	if got := NewSettingsStore(f.dataDir).Load(); got.Enabled {
		t.Fatal("cleanup must keep the explicit off setting")
	}
	readingIndexKeep(m, func(index *ImageIndex) {
		if index != nil {
			t.Fatal("cleanup must drop the stopped index instance")
		}
	})
	// Drop the synthetic media_index.db decoy before the next scan: the index's
	// fallback lookup opens that file for the process lifetime on Windows.
	if err := os.Remove(filepath.Join(f.dataDir, "media_index.db")); err != nil {
		t.Fatal(err)
	}
	// Enabling after cleanup builds a fresh index.
	if err := m.SetEnabled(true); err != nil {
		t.Fatalf("re-enable after cleanup: %v", err)
	}
	status := waitManagerState(t, m, "ready", 5*time.Second)
	if intOfAny(status["images"]) != 3 {
		t.Fatalf("rebuilt after cleanup status = %v", status)
	}
	if results, apiErr := m.Query(f.posterB, "image/jpeg"); apiErr != nil || len(results) != 1 {
		t.Fatalf("query after cleanup rebuild = %v err=%v", results, apiErr)
	}
}
