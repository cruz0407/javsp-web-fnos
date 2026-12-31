package videocompat

import (
	"context"
	"encoding/json"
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
}

type cacheFile struct {
	Version   int               `json:"version"`
	UpdatedAt string            `json:"updated_at"`
	Revision  string            `json:"revision"`
	Entries   map[string]*Entry `json:"entries"`
}

const cacheVersion = 1

// New loads the persisted cache (if any) and prepares a service. The cache is
// keyed by the cleaned path and invalidated by size + mtime on every rescan.
func New(dataDir string) *Service {
	svc := &Service{
		dataDir:   dataDir,
		cachePath: filepath.Join(dataDir, "video-compatibility.json"),
		entries:   map[string]*Entry{},
		clock:     time.Now,
		analyze:   Analyze,
	}
	svc.ctx, svc.cancel = context.WithCancel(context.Background())
	if dataDir != "" {
		svc.load()
	}
	return svc
}

func (s *Service) load() {
	raw, err := os.ReadFile(s.cachePath)
	if err != nil {
		return
	}
	var file cacheFile
	if err := json.Unmarshal(raw, &file); err != nil || file.Version != cacheVersion {
		return
	}
	if file.Entries != nil {
		s.entries = file.Entries
	}
	s.revision = file.Revision
	s.updatedAt = file.UpdatedAt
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
}

// EnsureScan starts a background scan when the source revision changed, the
// service has not scanned yet, or force is set. It never blocks on the scan.
func (s *Service) EnsureScan(src Source, force bool) bool {
	s.mu.Lock()
	if s.closed || s.running {
		s.mu.Unlock()
		return false
	}
	rev := ""
	if src.Revision != nil {
		rev = src.Revision()
	}
	if !force && s.scanned && rev == s.revision {
		s.mu.Unlock()
		return false
	}
	s.running = true
	s.scan = ScanStatus{Running: true, StartedAt: s.nowString()}
	s.wg.Add(1)
	ctx := s.ctx
	s.mu.Unlock()
	go func() {
		defer s.wg.Done()
		s.runScan(ctx, src, force, rev)
	}()
	return true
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
	s.running = false
	s.scan.Running = false
	s.scan.FinishedAt = now
	s.scan.Total = len(order)
	s.scan.Checked = len(order)
	s.revision = rev
	s.scanned = true
	s.updatedAt = now
	s.mu.Unlock()
	_ = s.persist()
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
	if s.dataDir == "" {
		return nil
	}
	s.mu.Lock()
	entries := make(map[string]*Entry, len(s.entries))
	for key, entry := range s.entries {
		entries[key] = cloneEntry(entry)
	}
	file := cacheFile{
		Version:   cacheVersion,
		UpdatedAt: s.updatedAt,
		Revision:  s.revision,
		Entries:   entries,
	}
	s.mu.Unlock()
	raw, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.dataDir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.dataDir, "video-compatibility-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, s.cachePath); err != nil {
		// Windows rename can fail when the destination is open; retry once
		// after removing the stale file (the temp copy is complete).
		if removeErr := os.Remove(s.cachePath); removeErr == nil || errors.Is(removeErr, os.ErrNotExist) {
			if retryErr := os.Rename(tmpName, s.cachePath); retryErr == nil {
				cleanup = false
				return nil
			}
		}
		return err
	}
	cleanup = false
	return nil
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
