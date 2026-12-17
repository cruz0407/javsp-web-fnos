package mediaservers

import (
	"net/http"
	"strconv"
	"sync"
	"time"

	"javsp-go/internal/httpsrv"
	"javsp-go/internal/tasks"
)

// GuardFunc wraps a handler with the frozen route auth level (wire's guard
// looks the method+path up in httpsrv.Routes()). The coordinator supplies it.
type GuardFunc func(method, path string, next http.Handler) http.Handler

// Deps are the collaborators of the media-server surface. Only DataDir + Guard
// are required; optional pieces degrade like the Python code without that
// subsystem.
type Deps struct {
	DataDir string
	// Guard applies the frozen auth level for the given method+path. When nil
	// every route answers 503 so an unwired app never exposes media-server keys
	// without authentication.
	Guard GuardFunc
	// Data is the shared A2 single-writer store (default: NewDataStore(DataDir)).
	Data *tasks.DataStore
	// Store overrides the data/ store (tests).
	Store *Store
	// HTTPClient overrides the Emby/Jellyfin transport (tests).
	HTTPClient *http.Client
	// IsDocker overrides /.dockerenv detection for ServiceURL (tests).
	IsDocker *bool
	// DockerHostGateway overrides /proc/net/route gateway discovery (tests).
	DockerHostGateway func() string
	// Now overrides the cache clock (tests).
	Now func() time.Time
	// UUID overrides generated server ids (tests).
	UUID func() string
	// PathMappings overrides data/path-mappings.json reads (tests).
	PathMappings func() []PathMapping
}

// Service owns the media-server routes and exposes the exported adapters for
// httpsrv LibrarySources (MediaCatalog/MediaRevision/Libraries), artwork
// Deps.Playback (PlaybackLinks/Sessions/Seek) and Deps.Media
// (Image/WriteImage/DeleteImage).
type Service struct {
	Deps
	store  *Store
	client *Client
	now    func() time.Time

	mu              sync.Mutex
	libraryCache    map[string]libraryCacheValue
	libraryFailures map[string]failureCacheValue
	playbackCache   map[string]playbackCacheValue
	playbackOrder   []string
	serverInfoCache map[string]serverInfoCacheValue
	filmCache       map[string]filmCacheValue
	filmOrder       []string
	filmFetching    map[string]*filmFetch
	revision        int
}

// New builds the service.
func New(deps Deps) *Service {
	store := deps.Store
	if store == nil {
		store = NewStore(deps.DataDir, deps.Data)
	}
	if deps.UUID != nil {
		store.uuid = deps.UUID
	}
	now := deps.Now
	if now == nil {
		now = time.Now
	}
	return &Service{
		Deps:            deps,
		store:           store,
		client:          &Client{HTTP: deps.HTTPClient, IsDocker: deps.IsDocker, DockerHostGateway: deps.DockerHostGateway},
		now:             now,
		libraryCache:    map[string]libraryCacheValue{},
		libraryFailures: map[string]failureCacheValue{},
		playbackCache:   map[string]playbackCacheValue{},
		serverInfoCache: map[string]serverInfoCacheValue{},
		filmCache:       map[string]filmCacheValue{},
		filmFetching:    map[string]*filmFetch{},
	}
}

func (s *Service) pathMappings() []PathMapping {
	if s.Deps.PathMappings != nil {
		return s.Deps.PathMappings()
	}
	return s.store.ListPathMappings()
}

// PathMappings exposes the parsed path mappings for the coordinator's
// LibrarySources adapter.
func (s *Service) PathMappings() []httpsrv.PathMapping {
	mappings := s.pathMappings()
	out := make([]httpsrv.PathMapping, 0, len(mappings))
	for _, mapping := range mappings {
		out = append(out, httpsrv.PathMapping{SourcePath: mapping.SourcePath, TargetPath: mapping.TargetPath})
	}
	return out
}

// MediaRevision mirrors media.catalog_revision.
func (s *Service) MediaRevision() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strconv.Itoa(s.revision)
}

func (s *Service) bumpRevisionLocked() {
	s.revision++
}

// clearCatalogCache mirrors media.clear_catalog_cache.
func (s *Service) clearCatalogCache() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.filmCache = map[string]filmCacheValue{}
	s.filmOrder = nil
	s.libraryCache = map[string]libraryCacheValue{}
	s.playbackCache = map[string]playbackCacheValue{}
	s.playbackOrder = nil
	s.serverInfoCache = map[string]serverInfoCacheValue{}
	s.libraryFailures = map[string]failureCacheValue{}
	s.bumpRevisionLocked()
}
