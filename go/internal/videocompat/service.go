package videocompat

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Target is one indexed/linked video path with the library film records that
// point at it. Film IDs let the UI match compatibility results to cards and
// detail pages without exposing filesystem paths.
type Target struct {
	Path    string
	FilmIDs []string
	Title   string
	DVDID   string
}

// Source supplies the indexed video inventory for a scan. Revision must be
// cheap (no filesystem walk/network) so the read API can decide whether a
// background scan is due without blocking the request.
type Source struct {
	Revision func() string
	Targets  func(context.Context) ([]Target, error)
}

// Entry is the persisted cache record for one video path.
type Entry struct {
	Path      string   `json:"path"`
	FilmIDs   []string `json:"film_ids"`
	Title     string   `json:"title"`
	DVDID     string   `json:"dvdid"`
	Size      int64    `json:"size"`
	MTimeNS   int64    `json:"mtime_ns"`
	CheckedAt string   `json:"checked_at"`
	Result    Result   `json:"result"`
}

// Item is the API projection of one cached entry.
type Item struct {
	FilmID       string   `json:"film_id"`
	FilmIDs      []string `json:"film_ids"`
	Title        string   `json:"title"`
	DVDID        string   `json:"dvdid"`
	State        string   `json:"state"`
	Reason       string   `json:"reason"`
	MissingCtts  bool     `json:"missing_ctts"`
	HasBFrames   bool     `json:"has_b_frames"`
	Risk         bool     `json:"risk"`
	RiskLabel    string   `json:"risk_label"`
	Container    string   `json:"container"`
	VideoCodec   string   `json:"video_codec"`
	DetectMethod string   `json:"detect_method"`
	CheckedAt    string   `json:"checked_at"`
	Size         int64    `json:"size"`
	MTimeNS      int64    `json:"mtime_ns"`
	Path         string   `json:"path,omitempty"`
	FileName     string   `json:"file_name,omitempty"`
}

// Summary is the aggregate inventory status shown in the UI.
type Summary struct {
	Total           int `json:"total"`
	Checked         int `json:"checked"`
	Risky           int `json:"risky"`
	MissingCttsOnly int `json:"missing_ctts_only"`
	Safe            int `json:"safe"`
	MissingPaths    int `json:"missing_paths"`
	Unsupported     int `json:"unsupported"`
	Errors          int `json:"errors"`
	BFrames         int `json:"b_frames"`
}

// ScanStatus reports background scan progress without revealing paths.
type ScanStatus struct {
	Running     bool   `json:"running"`
	Total       int    `json:"total"`
	Checked     int    `json:"checked"`
	Scanned     int    `json:"scanned"`
	Reused      int    `json:"reused"`
	Missing     int    `json:"missing"`
	Unsupported int    `json:"unsupported"`
	Errors      int    `json:"errors"`
	Risky       int    `json:"risky"`
	StartedAt   string `json:"started_at,omitempty"`
	FinishedAt  string `json:"finished_at,omitempty"`
	Error       string `json:"error,omitempty"`
}

// Snapshot is the response body of GET /api/library/video-compatibility.
type Snapshot struct {
	Summary     Summary    `json:"summary"`
	Scan        ScanStatus `json:"scan"`
	UpdatedAt   string     `json:"updated_at,omitempty"`
	GeneratedAt string     `json:"generated_at"`
	Items       []Item     `json:"items"`
}

// Service owns the compatibility cache and the single background scan.
type Service struct {
	mu        sync.Mutex
	dataDir   string
	cachePath string
	store     *compatStore
	entries   map[string]*Entry
	revision  string
	updatedAt string
	scanned   bool
	scan      ScanStatus
	running   bool
	closed    bool

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	clock   func() time.Time
	analyze func(string) Result

	// Shared scan/repair lease coordination (item 324 §3.2): a repair job holds
	// the lease from before preflight until refresh+cleanup decision, and a
	// scan holds it for the whole run. GET stays non-blocking; busy scans merge
	// into a pending request that starts after the lease is released.
	leaseMu       sync.Mutex
	scanLease     bool
	repairLease   bool
	repairWaiters int
	pendingScan   bool
	pendingForce  bool
	lastSrc       Source
}

// New loads the persisted SQLite cache (if any) and prepares a service. The
// cache is keyed by the cleaned path and invalidated by size + mtime on every
// rescan. A legacy video-compatibility.json is imported once when the database
// is still empty.
func New(dataDir string) *Service {
	svc := &Service{
		dataDir:   dataDir,
		cachePath: filepath.Join(dataDir, cacheFileName),
		entries:   map[string]*Entry{},
		clock:     time.Now,
		analyze:   Analyze,
	}
	svc.ctx, svc.cancel = context.WithCancel(context.Background())
	if strings.TrimSpace(dataDir) != "" {
		store := newCompatStore(dataDir)
		svc.store = store
		if err := svc.load(); err != nil {
			svc.entries = map[string]*Entry{}
		}
		if len(svc.entries) == 0 {
			if _, migrated := store.migrateLegacyJSON(); migrated {
				if err := svc.load(); err != nil {
					svc.entries = map[string]*Entry{}
				}
			}
		}
	}
	return svc
}

func (s *Service) load() error {
	entries, updatedAt, revision, err := s.store.load()
	if err != nil {
		return err
	}
	s.entries = entries
	s.revision = revision
	s.updatedAt = updatedAt
	return nil
}

func (s *Service) nowString() string { return s.clock().Format(time.RFC3339) }

// Close cancels an in-flight scan and waits for it to exit.
func (s *Service) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.cancel()
	s.mu.Unlock()
	s.wg.Wait()
	if s.store != nil {
		s.store.close()
	}
}

// EnsureScan starts a background scan when the source revision changed, the
// service has not scanned yet, or force is set. It never blocks on the scan.
// A busy scan/repair lease merges the request into a pending flag that runs
// after the lease is released (manual rescan then reports started=false).
func (s *Service) EnsureScan(src Source, force bool) bool {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return false
	}
	s.mu.Unlock()
	s.leaseMu.Lock()
	if s.scanLease || s.repairLease {
		if s.scanLease || s.repairWaiters == 0 {
			s.pendingScan = true
			s.pendingForce = s.pendingForce || force
			s.lastSrc = src
		} else {
			s.pendingScan = true
			s.pendingForce = s.pendingForce || force
			s.lastSrc = src
		}
		s.leaseMu.Unlock()
		return false
	}
	rev := ""
	if src.Revision != nil {
		rev = src.Revision()
	}
	s.mu.Lock()
	if s.closed || s.running {
		s.mu.Unlock()
		s.leaseMu.Unlock()
		return false
	}
	if !force && s.scanned && rev == s.revision {
		s.mu.Unlock()
		s.leaseMu.Unlock()
		return false
	}
	s.running = true
	s.scan = ScanStatus{Running: true, StartedAt: s.nowString()}
	s.scanLease = true
	s.lastSrc = src
	s.wg.Add(1)
	ctx := s.ctx
	s.mu.Unlock()
	s.leaseMu.Unlock()
	go func() {
		defer s.wg.Done()
		defer s.releaseScanLease()
		s.runScan(ctx, src, force, rev)
	}()
	return true
}

func (s *Service) releaseScanLease() {
	s.leaseMu.Lock()
	s.scanLease = false
	if s.pendingScan && s.repairWaiters == 0 && !s.repairLease {
		s.pendingScan = false
		force := s.pendingForce
		s.pendingForce = false
		src := s.lastSrc
		s.leaseMu.Unlock()
		if src.Targets != nil {
			go s.EnsureScan(src, force)
		}
		return
	}
	s.leaseMu.Unlock()
}

// BeginRepairLease waits fairly for the active scan (and any earlier repair)
// to finish, then holds the lease until the returned release func is called.
// New scans merge into pending while the repair lease is held.
func (s *Service) BeginRepairLease(ctx context.Context) (func(), error) {
	s.leaseMu.Lock()
	s.repairWaiters++
	s.leaseMu.Unlock()
	dec := func() {
		s.leaseMu.Lock()
		if s.repairWaiters > 0 {
			s.repairWaiters--
		}
		s.leaseMu.Unlock()
	}
	for {
		s.leaseMu.Lock()
		if !s.scanLease && !s.repairLease {
			s.repairLease = true
			s.repairWaiters--
			s.leaseMu.Unlock()
			var once sync.Once
			return func() {
				once.Do(func() {
					s.leaseMu.Lock()
					s.repairLease = false
					startPending := s.pendingScan && s.repairWaiters == 0
					force := s.pendingForce
					src := s.lastSrc
					if startPending {
						s.pendingScan = false
						s.pendingForce = false
					}
					s.leaseMu.Unlock()
					if startPending && src.Targets != nil {
						go s.EnsureScan(src, force)
					}
				})
			}, nil
		}
		s.leaseMu.Unlock()
		select {
		case <-ctx.Done():
			dec()
			return nil, failfVideocompat("等待兼容性扫描结束被取消")
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func failfVideocompat(detail string) error {
	return &leaseError{detail: detail}
}

type leaseError struct{ detail string }

func (e *leaseError) Error() string { return e.detail }

// RefreshTarget re-resolves the target while the repair lease is held, forces
// a fresh Analyze, updates all aliases plus size/mtime in the 322 SQLite cache
// and publishes the new snapshot. On persist failure the old entry is
// invalidated and a rescan is queued; it never triggers another repair.
func (s *Service) RefreshTarget(ctx context.Context, path string) (Entry, error) {
	path = filepath.Clean(strings.TrimSpace(path))
	if path == "" || path == "." {
		return Entry{}, &leaseError{detail: "目标路径无效"}
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return Entry{}, &leaseError{detail: "兼容性服务已关闭"}
	}
	existing := s.entries[path]
	var filmIDs []string
	title, dvdid := "", ""
	if existing != nil {
		filmIDs = append([]string(nil), existing.FilmIDs...)
		title, dvdid = existing.Title, existing.DVDID
	}
	s.mu.Unlock()
	result := Result{}
	size, mtime := int64(0), int64(0)
	if info, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			result = Result{State: "missing", Reason: "文件不存在"}
		} else {
			result = Result{State: "error", Reason: "无法读取文件信息"}
		}
	} else if info.IsDir() {
		result = Result{State: "unsupported", Reason: "不是视频文件"}
	} else {
		size = info.Size()
		mtime = info.ModTime().UnixNano()
		if ctx.Err() != nil {
			return Entry{}, &leaseError{detail: "刷新被取消"}
		}
		result = s.analyze(path)
	}
	entry := &Entry{
		Path: path, FilmIDs: filmIDs, Title: title, DVDID: dvdid,
		Size: size, MTimeNS: mtime, CheckedAt: s.nowString(), Result: result,
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return Entry{}, &leaseError{detail: "兼容性服务已关闭"}
	}
	s.entries[path] = entry
	snapshot := make(map[string]*Entry, len(s.entries))
	for key, e := range s.entries {
		snapshot[key] = cloneEntry(e)
	}
	rev := s.revision
	updated := s.nowString()
	s.mu.Unlock()
	var saveErr error
	if s.store != nil {
		saveErr = s.store.save(snapshot, updated, rev)
		if saveErr == nil {
			// Read the SQLite cache back in the same lease to prove the new
			// identity's size/mtime/verdict is actually persisted.
			reloaded, _, _, lerr := s.store.load()
			if lerr != nil {
				saveErr = lerr
			} else if persisted := reloaded[path]; persisted == nil || persisted.Size != size ||
				persisted.MTimeNS != mtime || persisted.Result.State != result.State ||
				persisted.Result.Risk != result.Risk || persisted.Result.MissingCtts != result.MissingCtts {
				saveErr = errors.New("compat cache readback mismatch")
			}
		}
	}
	if saveErr != nil {
		// Invalidate the old entry so GET never shows a stale green verdict,
		// and queue a background rescan.
		s.mu.Lock()
		s.entries[path] = &Entry{Path: path, FilmIDs: filmIDs, Title: title, DVDID: dvdid,
			Size: size, MTimeNS: mtime, CheckedAt: s.nowString(),
			Result: Result{State: "error", Reason: "缓存刷新失败，等待重新扫描"}}
		s.updatedAt = updated
		s.mu.Unlock()
		s.leaseMu.Lock()
		s.pendingScan = true
		s.lastSrc = Source{}
		s.leaseMu.Unlock()
		return Entry{Path: path, FilmIDs: filmIDs, Result: entry.Result, Size: size, MTimeNS: mtime}, &leaseError{detail: "兼容性缓存保存失败"}
	}
	s.mu.Lock()
	s.updatedAt = updated
	clone := cloneEntry(entry)
	s.mu.Unlock()
	return *clone, nil
}

func (s *Service) failScan(message string) {
	now := s.nowString()
	s.mu.Lock()
	s.running = false
	s.scan.Running = false
	s.scan.FinishedAt = now
	s.scan.Error = message
	s.mu.Unlock()
}

func (s *Service) runScan(ctx context.Context, src Source, force bool, rev string) {
	if src.Targets == nil {
		s.failScan("未配置已索引视频来源")
		return
	}
	targets, err := src.Targets(ctx)
	if err != nil {
		s.failScan("读取已索引视频列表失败")
		return
	}
	merged, order := mergeTargets(targets)
	s.mu.Lock()
	s.scan.Total = len(order)
	s.mu.Unlock()

	processed := 0
	for _, key := range order {
		if ctx.Err() != nil {
			s.failScan("扫描已取消")
			return
		}
		target := merged[key]
		entry, reused := s.scanOne(ctx, target, key, force)
		if entry == nil {
			s.failScan("扫描已取消")
			return
		}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return
		}
		s.entries[key] = entry
		s.scan.Checked++
		if reused {
			s.scan.Reused++
		} else {
			s.scan.Scanned++
		}
		switch entry.Result.State {
		case "missing":
			s.scan.Missing++
		case "unsupported":
			s.scan.Unsupported++
		case "error":
			s.scan.Errors++
		}
		if entry.Result.Risk {
			s.scan.Risky++
		}
		s.mu.Unlock()
		processed++
		if processed%25 == 0 {
			_ = s.persist()
		}
	}

	now := s.nowString()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	keep := make(map[string]bool, len(order))
	for _, key := range order {
		keep[key] = true
	}
	for key := range s.entries {
		if !keep[key] {
			delete(s.entries, key)
		}
	}
	finalEntries := make(map[string]*Entry, len(s.entries))
	for key, entry := range s.entries {
		finalEntries[key] = cloneEntry(entry)
	}
	s.mu.Unlock()

	// Persist the complete snapshot before marking the scan successful. A
	// failed write leaves the previous database snapshot intact and forces
	// the next request to retry instead of reporting a false success.
	var saveErr error
	if s.dataDir != "" && s.store != nil {
		saveErr = s.store.save(finalEntries, now, rev)
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.running = false
	s.scan.Running = false
	s.scan.FinishedAt = now
	s.scan.Total = len(order)
	s.scan.Checked = len(order)
	if saveErr != nil {
		s.scanned = false
		s.scan.Error = "保存兼容性缓存失败"
		s.mu.Unlock()
		return
	}
	s.scan.Error = ""
	s.revision = rev
	s.scanned = true
	s.updatedAt = now
	s.mu.Unlock()
}

func (s *Service) scanOne(ctx context.Context, target *Target, key string, force bool) (*Entry, bool) {
	result := Result{}
	size := int64(0)
	mtime := int64(0)
	reused := false

	info, statErr := os.Stat(key)
	if statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			result = Result{State: "missing", Reason: "文件不存在"}
		} else {
			result = Result{State: "error", Reason: "无法读取文件信息"}
		}
	} else if info.IsDir() {
		result = Result{State: "unsupported", Reason: "不是视频文件"}
	} else {
		size = info.Size()
		mtime = info.ModTime().UnixNano()
		s.mu.Lock()
		existing := s.entries[key]
		if !force && existing != nil && existing.Size == size && existing.MTimeNS == mtime && existing.Result.State != "" {
			result = existing.Result
			reused = true
		}
		s.mu.Unlock()
		if !reused {
			if ctx.Err() != nil {
				return nil, false
			}
			result = s.analyze(key)
		}
	}
	if ctx.Err() != nil {
		return nil, false
	}
	entry := &Entry{
		Path:      key,
		FilmIDs:   append([]string(nil), target.FilmIDs...),
		Title:     target.Title,
		DVDID:     target.DVDID,
		Size:      size,
		MTimeNS:   mtime,
		CheckedAt: s.nowString(),
		Result:    result,
	}
	return entry, reused
}

func mergeTargets(targets []Target) (map[string]*Target, []string) {
	merged := map[string]*Target{}
	var order []string
	for _, item := range targets {
		path := strings.TrimSpace(item.Path)
		if path == "" {
			continue
		}
		key := filepath.Clean(path)
		existing, ok := merged[key]
		if !ok {
			existing = &Target{Path: key}
			merged[key] = existing
			order = append(order, key)
		}
		for _, id := range item.FilmIDs {
			id = strings.TrimSpace(id)
			if id != "" && !containsString(existing.FilmIDs, id) {
				existing.FilmIDs = append(existing.FilmIDs, id)
			}
		}
		if existing.Title == "" && item.Title != "" {
			existing.Title = item.Title
		}
		if existing.DVDID == "" && item.DVDID != "" {
			existing.DVDID = item.DVDID
		}
	}
	return merged, order
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// Snapshot returns the cached verdicts. It never performs file I/O or waits on
// a scan. Admin responses include the filesystem path, all other users do not.
func (s *Service) Snapshot(admin bool, filmID string) Snapshot {
	s.mu.Lock()
	scan := s.scan
	updated := s.updatedAt
	entries := make([]*Entry, 0, len(s.entries))
	for _, entry := range s.entries {
		entries = append(entries, cloneEntry(entry))
	}
	s.mu.Unlock()

	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	summary := Summary{Total: len(entries)}
	items := make([]Item, 0, len(entries))
	for _, entry := range entries {
		res := entry.Result
		summary.Checked++
		if res.Risk {
			summary.Risky++
		}
		if res.State == "ok" && !res.Risk {
			summary.Safe++
		}
		if res.State == "ok" && res.MissingCtts && !res.HasBFrames && !res.Risk {
			summary.MissingCttsOnly++
		}
		if res.State == "ok" && res.HasBFrames {
			summary.BFrames++
		}
		switch res.State {
		case "missing":
			summary.MissingPaths++
		case "unsupported":
			summary.Unsupported++
		case "error":
			summary.Errors++
		}
		if filmID != "" && !containsString(entry.FilmIDs, filmID) {
			continue
		}
		item := Item{
			FilmIDs:      append([]string(nil), entry.FilmIDs...),
			Title:        entry.Title,
			DVDID:        entry.DVDID,
			State:        res.State,
			Reason:       res.Reason,
			MissingCtts:  res.MissingCtts,
			HasBFrames:   res.HasBFrames,
			Risk:         res.Risk,
			RiskLabel:    riskLabel(res),
			Container:    res.Container,
			VideoCodec:   res.VideoCodec,
			DetectMethod: res.DetectMethod,
			CheckedAt:    entry.CheckedAt,
			Size:         entry.Size,
			MTimeNS:      entry.MTimeNS,
		}
		if len(entry.FilmIDs) > 0 {
			item.FilmID = entry.FilmIDs[0]
		}
		if admin {
			item.Path = entry.Path
			item.FileName = filepath.Base(entry.Path)
		}
		items = append(items, item)
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Risk != items[j].Risk {
			return items[i].Risk
		}
		if (items[i].State == "ok") != (items[j].State == "ok") {
			return items[i].State == "ok"
		}
		if items[i].Title != items[j].Title {
			return items[i].Title < items[j].Title
		}
		return items[i].sortKey() < items[j].sortKey()
	})
	if items == nil {
		items = []Item{}
	}
	return Snapshot{
		Summary:     summary,
		Scan:        scan,
		UpdatedAt:   updated,
		GeneratedAt: s.nowString(),
		Items:       items,
	}
}

// sortKey is a stable tiebreaker for snapshot ordering.
func (i Item) sortKey() string {
	if i.FilmID != "" {
		return i.FilmID
	}
	return i.DVDID
}

func riskLabel(res Result) string {
	switch {
	case res.Risk:
		return "直放兼容性：缺 ctts + B 帧，可能抽搐；建议转码或修复 ctts"
	case res.State == "ok" && res.MissingCtts && !res.HasBFrames:
		return "缺 ctts 但未检测到 B 帧，通常可正常直放"
	case res.State == "ok" && !res.MissingCtts && res.HasBFrames:
		return "含 ctts 与 B 帧，时间戳完整"
	case res.State == "ok":
		return "未发现直放兼容性问题"
	default:
		return ""
	}
}

func cloneEntry(entry *Entry) *Entry {
	if entry == nil {
		return nil
	}
	clone := *entry
	clone.FilmIDs = append([]string(nil), entry.FilmIDs...)
	return &clone
}

func (s *Service) persist() error {
	if s.dataDir == "" || s.store == nil {
		return nil
	}
	s.mu.Lock()
	entries := make(map[string]*Entry, len(s.entries))
	for key, entry := range s.entries {
		entries[key] = cloneEntry(entry)
	}
	updatedAt := s.updatedAt
	revision := s.revision
	s.mu.Unlock()
	return s.store.save(entries, updatedAt, revision)
}

// CachePath exposes the persistence file location (tests/diagnostics).
func (s *Service) CachePath() string { return s.cachePath }

// ScanStatus returns a copy of the current background scan progress.
func (s *Service) ScanStatus() ScanStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.scan
}

// Wait blocks until the current scan finishes (tests). It does not start one.
func (s *Service) Wait() {
	s.mu.Lock()
	if !s.running {
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	s.wg.Wait()
}

func (s *Service) String() string {
	status := s.ScanStatus()
	return fmt.Sprintf("videocompat cache=%s scan=%d/%d risk=%d", s.cachePath, status.Checked, status.Total, status.Risky)
}
