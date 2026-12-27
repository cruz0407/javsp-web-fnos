package artwork

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"
)

// Service owns one artwork surface instance: shared caches/locks, the ffmpeg
// helper and the collaborators supplied through Deps.
type Service struct {
	deps          Deps
	dataDir       string
	now           func() time.Time
	ffmpeg        *FFmpeg
	policyMu      sync.Mutex
	policyWarning bool

	// Derivative single-flight and pruning (artwork._flights/_prune_lock).
	flightMu sync.Mutex
	flights  map[string]chan struct{}
	pruneMu  sync.Mutex

	// cover_edit._lock / fanart_edit._lock.
	coverMu  sync.Mutex
	fanartMu sync.Mutex
	// tasks._lock equivalent for metadata/copy/artwork/restore mutations.
	taskMu sync.Mutex
	// manual_copy._lock.
	manualCopyMu sync.Mutex

	// local_preview state.
	previewMu     sync.Mutex
	previewActive map[string]bool
	previewLocks  map[string]*sync.Mutex
	previewSlots  chan struct{}
	// previewFilms holds the in-flight local preview generation per video
	// file so two task ids that own the same film (a gap-plan preview child
	// and the paired scrape task's post-success queue) never run ffmpeg twice
	// at once (207). Guarded by previewMu.
	previewFilms map[string]*previewFilmJob

	// local_stills state.
	stillsMu    sync.Mutex
	stillsLocks map[string]*sync.Mutex
	stillsSlots chan struct{}

	// Google/crawler cover search bookkeeping.
	coverSearchMu sync.Mutex
	coverSearches map[string]bool

	// image retry bookkeeping.
	retryMu      sync.Mutex
	retryRunning map[string]bool

	// Short-TTL read-only task/catalog record memo (259 M-3).
	memoMu        sync.Mutex
	recordMemo    *recordMemoCache
	recordMemoTTL time.Duration
	// Short-TTL fanart gallery directory-scan cache (259 M-3).
	scanTTL time.Duration

	// M-3 preview status read-path caches: path-mappings.json validated by file
	// signature, candidate video existence and folder shared-ness validated by
	// short TTL / directory signature. Read-only status queries never create
	// write probes in media directories.
	previewReadMu            sync.Mutex
	previewPathMappingsValid bool
	previewPathMappingsSig   previewFileSig
	previewPathMappingsList  []map[string]any
	previewVideoMemo         map[string]previewVideoMemoEntry
	previewFolderMemo        map[string]previewFolderMemoEntry
	previewReadTTL           time.Duration
}

// New builds a Service from Deps, filling defaults for optional fields.
func New(deps Deps) *Service {
	dataDir := deps.DataDir
	if dataDir == "" {
		dataDir = os.Getenv("JAVSP_WEB_DATA_DIR")
	}
	if dataDir == "" {
		dataDir = "data"
	}
	if abs, err := filepath.Abs(dataDir); err == nil {
		dataDir = abs
	}
	clock := deps.Clock
	if clock == nil {
		clock = time.Now
	}
	s := &Service{
		deps:          deps,
		dataDir:       dataDir,
		now:           clock,
		flights:       map[string]chan struct{}{},
		previewActive: map[string]bool{},
		previewLocks:  map[string]*sync.Mutex{},
		previewSlots:  make(chan struct{}, clampInt(runtime.NumCPU(), 1, 4)),
		previewFilms:  map[string]*previewFilmJob{},
		stillsLocks:   map[string]*sync.Mutex{},
		stillsSlots:   make(chan struct{}, clampInt(runtime.NumCPU()/2, 1, 2)),
		coverSearches: map[string]bool{},
		retryRunning:  map[string]bool{},
	}
	if deps.FFmpeg != nil {
		s.ffmpeg = deps.FFmpeg
	} else {
		s.ffmpeg = NewFFmpeg(FFmpegDeps{Env: os.Getenv})
	}
	s.loadPolicy()
	return s
}

// DataDir returns the resolved data directory.
func (s *Service) DataDir() string { return s.dataDir }

func (s *Service) dataPath(parts ...string) string {
	all := append([]string{s.dataDir}, parts...)
	return filepath.Join(all...)
}

func clampInt(value, low, high int) int {
	if value < low {
		return low
	}
	if value > high {
		return high
	}
	return value
}

func (s *Service) ctx() context.Context { return context.Background() }
