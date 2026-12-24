package artwork

import (
	"context"
	"database/sql"
	"net/http"
	"time"

	"javsp-go/internal/httpsrv"
	"javsp-go/internal/tasks"
)

// TaskRepository is the A2 store surface the artwork family needs. The A2
// *tasks.TaskStore satisfies it directly, so the coordinator can pass
// app.Tasks without an adapter.
type TaskRepository interface {
	Record(ctx context.Context, id string, logs bool) (tasks.Task, error)
	Upsert(ctx context.Context, task tasks.Task) error
	Catalog(ctx context.Context) (map[string]any, error)
	CatalogDetail(ctx context.Context, filmID string) (map[string]any, error)
	CatalogArtworkRecord(ctx context.Context, filmID string) (map[string]any, error)
	CatalogDiscoveryMany(ctx context.Context, items []map[string]any) (int, error)
	UpdateFanartCount(ctx context.Context, filmID string, count int) error
	ArtworkVersion(ctx context.Context, filmID string) string
	TouchArtworkVersion(ctx context.Context, filmID string) error
	DeleteCatalogEntries(ctx context.Context, ids []string) (int, error)
}

// ImageFetcher downloads a candidate image while validating redirect targets.
// The default implementation applies the SSRF guard from tasks._is_public_image_url.
type ImageFetcher interface {
	Fetch(ctx context.Context, url, referer string) (content []byte, contentType string, err error)
}

// CoverSearcher runs the optional crawler/Google cover search for a task. It
// returns the raw candidate rows reported by the crawler sidecar:
// {"image_url","thumbnail_url","referer_url","source","title"}.
// A nil searcher keeps the route wired and reports the Python failure status.
type CoverSearcher interface {
	SearchCover(ctx context.Context, task map[string]any, query string) ([]map[string]any, error)
}

// CopyFetcher fetches DMM/FANZA copy through the Python crawler side or a Go
// implementation. The returned map is the movie_copy.fetch_copy result
// (status/source/source_url/plot/original/translated/error/...). A nil fetcher
// makes POST copy/fetch return 502 with a user-facing message.
type CopyFetcher interface {
	FetchCopy(ctx context.Context, code, presetID string) (map[string]any, []map[string]any, error)
}

// CopyTranslator translates fetched copy when translate=true is requested.
type CopyTranslator interface {
	Translate(ctx context.Context, code string, actress []string, plot string) (translated map[string]any, errText, used string)
}

// CopyEngineLister optionally reports the configured translation engine names
// for a task/preset (copy_translate.engines_for_item).
type CopyEngineLister interface {
	Engines(ctx context.Context, item map[string]any) []string
}

// MediaPlayback serves the Emby/Jellyfin playback half (not ported in phase A).
// A nil implementation behaves like no configured media server: no links, no
// sessions, and seek fails with the Python "匹配不唯一" error.
type MediaPlayback interface {
	PlaybackLinks(ctx context.Context, item map[string]any) ([]any, error)
	Sessions(ctx context.Context, item map[string]any) ([]any, error)
	Seek(ctx context.Context, item map[string]any, serverID, sessionID string, seconds int) error
}

// MediaArtwork serves cover/fanart images for media-* films. Nil means the
// media server client is not ported (404 with the Python media error).
type MediaArtwork interface {
	Image(ctx context.Context, taskID, kind string, index int, thumbnail bool) (content []byte, mediaType string, err error)
	WriteImage(ctx context.Context, taskID, kind string, index int, content []byte) error
	DeleteImage(ctx context.Context, taskID, kind string, index int) error
}

// Deps carries every collaborator the artwork surface needs. Zero values are
// safe: handlers that need a missing collaborator return the same user-facing
// status/detail the Python code uses when the underlying read fails.
type Deps struct {
	DataDir string
	Clock   func() time.Time

	Tasks      TaskRepository
	DB         *sql.DB // optional: tasks.db for catalog copy updates / scans
	Collection httpsrv.CollectionStore

	// Guard wraps a route handler with the frozen auth level. The coordinator
	// passes wire's guard(method, path, handler); nil registers handlers bare.
	Guard func(method, path string, next http.Handler) http.Handler

	FFmpeg    *FFmpeg
	Fetcher   ImageFetcher
	Search    CoverSearcher
	Copy      CopyFetcher
	Translate CopyTranslator
	Playback  MediaPlayback
	Media     MediaArtwork

	// MediaCatalog serves the bound media-server movie catalog for the
	// local<->media artwork fallbacks (server._media_cover_for_task /
	// _media_backdrop_for_task / _local_cover_for_media). Nil disables the
	// fallbacks (Python parity with no configured media server).
	MediaCatalog MediaCatalog

	// CoverBrowser is the WebSocket proxy for /cover/browser (A4 DesktopHub).
	// Nil keeps the route registered and answers 503.
	CoverBrowser http.Handler

	// IsDocker overrides /.dockerenv detection for /api/ffmpeg/settings.
	IsDocker *bool

	// DisabledCrawlers mirrors get_disabled_built_in_crawlers | RETIRED_CRAWLERS
	// used when filtering google cover candidates.
	DisabledCrawlers func() map[string]bool

	// LogOperation receives bounded structured operation events (preview/stills/
	// image processing/page release) for the memory operation log. Nil is a no-op.
	LogOperation func(kind string, fields map[string]any)
}
