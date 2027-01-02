package wire

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"javsp-go/internal/aichat"
	"javsp-go/internal/artwork"
	"javsp-go/internal/browser"
	"javsp-go/internal/contracts"
	"javsp-go/internal/crawlerconfig"
	"javsp-go/internal/discovery"
	"javsp-go/internal/dlmgr"
	"javsp-go/internal/downloaders"
	"javsp-go/internal/fnos"
	"javsp-go/internal/fnosdb"
	"javsp-go/internal/httpsrv"
	"javsp-go/internal/imagesearch"
	"javsp-go/internal/javranking"
	"javsp-go/internal/mediaservers"
	"javsp-go/internal/memmon"
	"javsp-go/internal/pathbrowse"
	"javsp-go/internal/presets"
	"javsp-go/internal/profile"
	"javsp-go/internal/sidecar"
	"javsp-go/internal/sysupdate"
	"javsp-go/internal/tasks"
	"javsp-go/internal/taskscan"
	"javsp-go/internal/verif"
	"javsp-go/internal/videocompat"
	"javsp-go/internal/videorepair"
)

// App is the assembled Go web/orchestration process: A1 httpsrv wired with the
// A2/A3/A4 collaborators plus the extra routes those workstreams implement.
type App struct {
	Options Options

	Data    *tasks.DataStore
	Tasks   *tasks.TaskStore
	Manager *tasks.Manager
	Server  *httpsrv.Server
	Handler http.Handler

	// A4 sidecar collaborators.
	Config         *sidecar.ConfigStore
	ConfigHandlers *sidecar.ConfigHandlers
	AISettings     *sidecar.AISettingsStore
	AI             *sidecar.AIHost
	Extension      *sidecar.ExtensionAPI
	Scopes         *sidecar.ScopeManager
	Control        *sidecar.ControlHandler
	Desktop        *sidecar.DesktopHub
	DesktopHandler *sidecar.DesktopHandler
	Health         *sidecar.HealthService
	CookieStore    *sidecar.CookieCloudStore
	CookieSync     *sidecar.CookieCloudSync

	// A4 discovery collaborators. The VerificationRegistry is owned by the B2
	// verif.Service (its BrowserAdapter bridges ScopeManager to the
	// BrowserManager-shaped backend A4 expects).
	Rankings      *discovery.RankingCache
	Subscriptions *discovery.Subscriptions
	Catalog       *discovery.WebCatalog

	// B2 collaborators: crawler source management (crawlerconfig) and the
	// verification center / javranking schedule / retired Sakura routes (verif).
	CrawlerConfig *crawlerconfig.Service
	Verif         *verif.Service

	// B1 collaborator: scrape triggering / smart plan / batch retry /
	// auto-scrape schedules / scrape status. It also owns the
	// "scan" and "gap" task handlers registered on Manager.
	TaskScan *taskscan.Service

	// B3 collaborators: the artwork/cover/stills/ffmpeg/library service and the
	// image-search manager (also assigned to httpsrv.Deps.ImageSearch). The
	// manager owns the persisted enable switch (default off) and lazily creates
	// the single index instance only while enabled.
	Artwork     *artwork.Service
	ImageSearch *imagesearch.Manager

	// B4 collaborators: downloaders/qBittorrent, media servers (Emby/Jellyfin),
	// AI chat, profile, fnos database/poster, path browser, presets and the
	// javranking provider boards.
	Downloaders  *downloaders.Service
	MediaServers *mediaservers.Service
	DownloadMgr  *dlmgr.Service
	AIChat       *aichat.Service
	Profile      *profile.Service
	FnosDB       *fnosdb.Service
	PathBrowse   *pathbrowse.Service
	Presets      *presets.Service
	JavRanking   *javranking.Service

	// browserBackend is the manual-browser session owner shared by
	// ScopeManager (internal fetch/result callbacks), ControlHandler,
	// DesktopHandler and verif.BrowserAdapter (discovery verification).
	// JAVSP_BROWSER_ENGINE=go selects the in-process Go browser.Manager
	// (rod); the default python keeps the HTTPBrowserBackend loopback bridge
	// (nil when JAVSP_MANUAL_BROWSER_URL is unset) — one-key rollback.
	browserBackend sidecar.BrowserBackend

	// BrowserEngine is the resolved JAVSP_BROWSER_ENGINE switch (python
	// default / go); browserManager is non-nil only on the go path.
	BrowserEngine  string
	browserManager *browser.Manager

	// BridgeManager owns the on-demand Python bridge lifecycle when
	// JAVSP_BRIDGE_LAZY=1 (python engine only; nil otherwise). It keeps the
	// frozen loopback bridge contract on 127.0.0.1:JAVSP_BROWSER_BRIDGE_PORT
	// in-process and spawns go_browser_bridge.py only for real sessions.
	BridgeManager *sidecar.BridgeManager

	// crawlerStore holds the disabled built-in crawler set (used by the task
	// detail google_cover_candidates filter alongside the retired crawlers).
	crawlerStore *crawlerconfig.Store

	// A3 fnos collaborators.
	Fnos          *fnos.BridgeManager
	FnosScheduler *tasks.FnosScheduler

	// MemoryMonitor is the in-process, read-only memory diagnostics sampler
	// (default enabled; env JAVSP_MEMORY_MONITOR / JAVSP_MEMORY_MONITOR_INTERVAL).
	// It writes bounded JSONL to <dataDir>/memory-monitor.jsonl and serves the
	// admin-only /api/memory-monitor API plus the system-settings page.
	MemoryMonitor *memmon.Monitor

	// SystemUpdate is the personal one-click update service: an admin-only
	// API that uses the mounted Docker socket (/var/run/docker.sock) to pull
	// the current container image repository's latest tag and run a one-shot
	// helper container that recreates JavSP. Legacy Watchtower env config
	// (JAVSP_UPDATE_URL / JAVSP_UPDATE_TOKEN / JAVSP_UPDATE_IMAGE) remains as
	// a compatibility fallback only when the socket is unavailable.
	SystemUpdate *sysupdate.Service

	// VideoCompat owns the MP4/MOV direct-play compatibility cache and its
	// single background rescan (admin rescan, user read).
	VideoCompat *videocompat.Service

	// VideoRepair owns the guarded lossless ctts repair queue, file
	// transactions and recovery (admin-only API, default disabled).
	VideoRepair *videorepair.Manager

	// A2 scheduler.
	Scheduler   *tasks.Scheduler
	schedulerOK bool

	// fnos run state (single in-process bridge run, like BridgeManager).
	fnosMu           sync.Mutex
	fnosRunning      bool
	fnosCurrentMode  string
	fnosLastRun      any
	fnosResumeNotice string

	// schedulerStarted mirrors BridgeManager's live scheduler thread: true once
	// the background tick loop is started (false under -no-scheduler).
	schedulerStarted bool

	// channel-health active source cache (5s, like source_health._active_cache).
	activeMu      sync.Mutex
	activeCache   []string
	activeCacheAt time.Time
	// healthLastProbe is the source_health._scheduler_loop last_probe clock
	// (0 => the first tick after the initial delay runs the active trial).
	healthLastProbe float64

	// cancelling marks tasks cancelled through the API whose subprocess may
	// still be exiting (task_actions._cancelled_tasks); taskscan's ReservedIDs
	// hook reads it so a retry during that window is refused with the frozen
	// "任务正在停止，请等待进程退出" reason.
	cancellingMu sync.Mutex
	cancelling   map[string]time.Time

	// previewSteps holds the internal local preview steps of running scrape
	// primary tasks, keyed by task id (364: one step per task, never a separate
	// task/card; started in onTaskStart, joined in onTaskFinish, released in
	// onTaskStop).
	previewStepsMu sync.Mutex
	previewSteps   map[string]*scrapePreviewStep

	// previewRecoveryStop bounds the delayed retries for preview recovery when
	// the media mount is not ready at startup (271 06).
	previewRecoveryMu     sync.Mutex
	previewRecoveryStop   chan struct{}
	previewRecoveryClosed bool

	mux     *http.ServeMux
	routes  map[string]httpsrv.Route
	closers []func()
	cancel  context.CancelFunc
}

// Keep direct FetchHTML and the confirmed browser on the same domain-filtered
// CookieCloud snapshot. FetchMoreHTML retains its separate transport policy.
func (a *App) newDiscoveryClient() *discovery.Client {
	client := discovery.NewClient(discovery.ClientConfig{TrustEnv: true})
	client.Provider = &verif.CookieProvider{Store: a.CookieStore, Sync: a.CookieSync}
	return client
}

// New assembles the application: opens the A2 stores, builds the A1 server with
// wire's dependency adapters, registers the A4/A2/A3 routes in front of the 501
// stubs and wires the A2 scheduler ticks. No listener is opened yet; call
// Handler()/Listeners() or Start().
func New(opts Options) (*App, error) {
	maintenance := os.Getenv("JAVSP_UPGRADE_MAINTENANCE") == "1"
	if maintenance {
		opts.DisableManager = true
		opts.DisableScheduler = true
	}
	if err := opts.resolve(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(opts.DataDir, 0o755); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}
	// A3 fnos globals (settings + vendor alias file locations).
	fnos.SetDataDir(opts.DataDir)
	fnos.VendorDir = opts.VendorDir

	app := &App{Options: opts}
	app.Data = tasks.NewDataStore(opts.DataDir)
	app.VideoCompat = videocompat.New(opts.DataDir)
	app.closers = append(app.closers, app.VideoCompat.Close)

	store, err := tasks.OpenTaskStore(opts.DataDir)
	if err != nil {
		return nil, fmt.Errorf("open tasks.db: %w", err)
	}
	app.Tasks = store
	app.closers = append(app.closers, func() { _ = store.Close() })

	// A4 sidecar state: config store + seed data, cookiecloud, channel health,
	// AI settings, extension drafts, manual-browser scopes/desktop hub.
	app.Config = sidecar.NewConfigStore(opts.DataDir, opts.VendorDir)
	if err := app.Config.SeedData(); err != nil {
		return nil, fmt.Errorf("seed data dir: %w", err)
	}
	app.ConfigHandlers = &sidecar.ConfigHandlers{Store: app.Config}
	app.CookieStore = sidecar.NewCookieCloudStore(opts.DataDir)
	app.CookieSync = sidecar.NewCookieCloudSync(opts.DataDir, func() sidecar.CookieCloudSettings {
		return app.CookieStore.Settings(true)
	})
	app.Health = sidecar.NewHealthService(opts.DataDir)
	app.AISettings = sidecar.NewAISettingsStore(opts.DataDir)
	app.AI = &sidecar.AIHost{Store: app.AISettings}
	app.Extension = &sidecar.ExtensionAPI{
		Drafts: sidecar.NewDraftStore(),
		Auth:   app.extensionAuth,
		Owned:  app.ownedIdentifiers,
	}
	app.Desktop = sidecar.NewDesktopHub()
	// 189 P8 (ported 191 P3c): the go engine owns manual-browser sessions
	// in-process (browser.Manager implements sidecar.BrowserBackend;
	// discovery/verif verification and the internal fetch callbacks all flow
	// through the same backend). The cross-process desktop lease defaults to
	// the supervisor control socket when present (DefaultDesktopLease),
	// keeping the single-desktop mutual exclusion with the Python Google
	// browser.
	app.BrowserEngine = browser.EngineFromEnv()
	if app.BrowserEngine == "go" {
		mgr := browser.New(browser.Config{
			Port:   app.listenPort(),
			Scheme: app.listenScheme(),
			Hub:    app.Desktop,
		})
		app.browserManager = mgr
		app.browserBackend = mgr
		app.closers = append(app.closers, mgr.Shutdown)
	} else if sidecar.BridgeLazyEnabled() {
		// Item 212 (Go-side): the Go service owns the bridge lifecycle on
		// 127.0.0.1:JAVSP_BROWSER_BRIDGE_PORT and spawns go_browser_bridge.py
		// on demand, so an idle stack has no Python gateway or bridge child.
		// Binding failure only degrades to an external bridge on that port.
		manager, managerErr := sidecar.NewBridgeManager(sidecar.BridgeManagerConfigFromEnv(opts.PythonPath))
		if managerErr != nil {
			log.Printf("javsp-go: 浏览器桥按需管理启动失败: %v（回退到该端口上已存在的桥）", managerErr)
			if bridgeURL := strings.TrimSpace(os.Getenv("JAVSP_MANUAL_BROWSER_URL")); bridgeURL != "" {
				app.browserBackend = &sidecar.HTTPBrowserBackend{BaseURL: bridgeURL}
			}
		} else {
			app.BridgeManager = manager
			app.closers = append(app.closers, manager.Close)
			app.browserBackend = &sidecar.HTTPBrowserBackend{BaseURL: manager.BaseURL()}
		}
	} else if bridgeURL := strings.TrimSpace(os.Getenv("JAVSP_MANUAL_BROWSER_URL")); bridgeURL != "" {
		app.browserBackend = &sidecar.HTTPBrowserBackend{BaseURL: bridgeURL}
	}
	backend := app.browserBackend
	app.Scopes = sidecar.NewScopeManager(app.listenPort(), app.listenScheme(), backend)
	if app.browserManager != nil {
		// Sidecar tokens stay authoritative: BeginJob owns budget/attempts,
		// the attached Manager accepts them without double accounting.
		app.browserManager.AttachScopes(app.Scopes)
	}
	app.Control = &sidecar.ControlHandler{Manager: app.Scopes, Backend: backend}
	app.DesktopHandler = &sidecar.DesktopHandler{Hub: app.Desktop, Backend: backend, Authorized: app.desktopAuthorized}

	// A4 discovery: ranking cache + verification registry + subscriptions.
	client := app.newDiscoveryClient()
	app.Rankings = discovery.NewRankingCache(opts.dataFile(fileRankingsCache), func(url string) (string, error) {
		return client.FetchHTML(url)
	})
	app.Rankings.FetchMore = func(url string) (string, error) {
		return client.FetchMoreHTML(url)
	}
	// G5: the JavDB online catalog (discovery.WebCatalog) backs subscription
	// film/actor refresh, actor search and actor subscription creation.
	app.Catalog = discovery.NewWebCatalog(client.FetchHTML, filepath.Join(opts.VendorDir, "data", "actress_alias.json"))
	app.Subscriptions = discovery.NewSubscriptions(opts.dataFile(fileSubscriptions), app.Catalog)

	// B2 verif: verification center (A4 VerificationRegistry + ScopeManager
	// adapter, ranking cache as importer) + javranking schedule + retired Sakura.
	app.Verif = verif.New(verif.Deps{
		DataDir:  opts.DataDir,
		Data:     app.Data,
		Guard:    app.guard,
		Scopes:   app.Scopes,
		Backend:  app.browserBackend,
		Cookies:  client.Provider,
		Rankings: app.Rankings,
		// Monthly board refresh target (javranking.cc index.md); without it the
		// verif sync skipped the DMM monthly board (B4c gap).
		MonthlyIndexFetch: javranking.FetchMarkdown,
	})

	// B4a downloaders/qBittorrent + media servers (Emby/Jellyfin). The media
	// server service also serves httpsrv.LibrarySources
	// (MediaCatalog/MediaRevision/Libraries) and artwork's Media/Playback seams,
	// so it is built before the server and artwork.
	dockerFlag := detectDocker()
	app.Downloaders = downloaders.New(downloaders.Deps{
		DataDir:   opts.DataDir,
		VendorDir: opts.VendorDir,
		Data:      app.Data,
		Guard:     app.guard,
	})
	app.MediaServers = mediaservers.New(mediaservers.Deps{
		DataDir:  opts.DataDir,
		Data:     app.Data,
		Guard:    app.guard,
		IsDocker: &dockerFlag,
	})

	// Magnet download scheduler (JavSP entry, Guangyapan download-only
	// service). Disabled by default; routes apply the admin session check
	// themselves because they are not part of the frozen route table.
	app.DownloadMgr = dlmgr.New(dlmgr.Deps{
		DataDir: opts.DataDir,
		Data:    app.Data,
		RequireAdmin: func(r *http.Request) *httpsrv.HTTPError {
			if app.Server == nil {
				return httpsrv.ErrHTTP(http.StatusForbidden, "服务尚未就绪")
			}
			_, authErr := app.Server.RequireAdmin(r)
			return authErr
		},
		LookupScan: func(ctx context.Context, externalRef string, files []string) (taskscan.ExternalScanResult, error) {
			if app.TaskScan == nil {
				return taskscan.ExternalScanResult{}, errors.New("扫描服务未初始化")
			}
			return app.TaskScan.LookupExternalScan(ctx, externalRef, files)
		},
		SubmitScan: func(ctx context.Context, externalRef string, files []string, presetID string) (taskscan.ExternalScanResult, error) {
			if app.TaskScan == nil {
				return taskscan.ExternalScanResult{}, errors.New("扫描服务未初始化")
			}
			return app.TaskScan.SubmitExternalScan(ctx, externalRef, files, presetID)
		},
	})

	// B4b AI chat + profile.
	app.AIChat = aichat.New(aichat.Deps{
		DataDir:     opts.DataDir,
		VendorDir:   opts.VendorDir,
		WebDir:      opts.WebDir,
		AI:          app.AI,
		Guard:       app.guard,
		CurrentUser: app.usernameForRequest,
		Tasks:       app.Tasks,
		CookieStore: app.CookieStore,
		CookieSync:  app.CookieSync,
	})
	app.Profile = profile.New(profile.Deps{
		DataDir:     opts.DataDir,
		WebDir:      opts.WebDir,
		Guard:       app.guard,
		CurrentUser: app.usernameForRequest,
	})

	// B4c fnos database/poster, path browser and presets.
	app.FnosDB = fnosdb.New(fnosdb.Deps{
		DataDir:     opts.DataDir,
		Manager:     app.Fnos,
		Guard:       app.guard,
		Tasks:       app.taskRepo(),
		CurrentUser: app.fnosDBUser,
		Syncing:     app.fnosSyncing,
		// SubtitlesHook stays nil: subtitles.py is not ported in phase A, so
		// A3's fnos.RunOnce skips the subtitle phase (honest gap).
	})
	app.PathBrowse = pathbrowse.New(pathbrowse.Deps{
		DataDir:     opts.DataDir,
		Guard:       app.guard,
		CurrentUser: app.pathBrowseUser,
		Docker:      &dockerFlag,
	})
	app.Presets = presets.New(presets.Deps{
		DataDir:      opts.DataDir,
		VendorDir:    opts.VendorDir,
		Guard:        app.guard,
		CurrentUser:  app.presetsUser,
		ResetBreaker: func(name string) { app.Health.ResetSource(name) },
	})

	// B4d javranking provider boards: registering on the A4 RankingCache adds
	// the five javranking_* sources to Sources()/Get()/ChartURL().
	app.JavRanking = javranking.New(javranking.Deps{
		DataDir:  opts.DataDir,
		Guard:    app.guard,
		Rankings: app.Rankings,
	})

	// B2 crawlerconfig: source registry/versions/custom crawlers/copy chain and
	// the single-source Python test (needs the A4 scope + CookieCloud + tasks).
	app.CrawlerConfig = crawlerconfig.New(crawlerconfig.Deps{
		DataDir:      opts.DataDir,
		VendorDir:    opts.VendorDir,
		Data:         app.Data,
		Guard:        app.guard,
		ResetBreaker: func(name string) { app.Health.ResetSource(name) },
		PythonPath:   opts.PythonPath,
		Scopes:       app.Scopes,
		CookieStore:  app.CookieStore,
		CookieSync:   app.CookieSync,
		TaskStore:    app.Tasks,
	})

	// A3 fnos bridge state + A2 fnos deadline scheduler.
	app.Fnos = fnos.NewManager()
	app.FnosScheduler = tasks.NewFnosScheduler(app.Data, app.runFnosNow)
	app.FnosScheduler.Store = app.Data
	app.FnosScheduler.RunResume = app.runFnosResume

	// A2 task queue (worker pool + subprocess supervision + restart recovery).
	if !opts.DisableManager {
		manager, err := tasks.NewManager(tasks.ManagerConfig{
			Store:      app.Tasks,
			DataDir:    opts.DataDir,
			VendorDir:  opts.VendorDir,
			PythonPath: opts.PythonPath,
			Workers:    opts.Workers,
			// 271 04: wire the real incremental recheck before spawning Python;
			// explicit forced scans never carry incremental_check and keep the
			// full-scrape path.
			Classifier: app.classifyIncrementalTask,
			EnvBuilder: app.sidecarEnv,
			// 364: the scrape primary's internal preview step starts when the task
			// row becomes running (before the Python worker is spawned) so preview
			// extraction runs in parallel with metadata/images, is joined by
			// OnFinish before the terminal state and released by OnStop otherwise.
			OnStart:    app.onTaskStart,
			OnFinish:   app.onTaskFinish,
			OnStop:     app.onTaskStop,
			OnOperation: func(kind string, fields map[string]any) {
				if app.MemoryMonitor != nil {
					app.MemoryMonitor.RecordOperation(kind, fields)
				}
			},
		})
		if err != nil {
			return nil, fmt.Errorf("task manager: %w", err)
		}
		app.Manager = manager
		app.closers = append(app.closers, manager.Close)
	}

	// B3 image-search manager: owns the explicit enable switch (default off for
	// new installs and upgrades without configuration). The index instance and
	// its SQLite database are created only when enabled; disabled requests never
	// wake it. The manager implements httpsrv.ImageSearchSource.
	app.ImageSearch = imagesearch.NewManager(imagesearch.IndexDeps{
		DataDir: opts.DataDir,
		DB:      app.Tasks.DB(),
		Tasks:   app.Tasks,
	})

	// A1 httpsrv with the wiring adapters.
	sources := &librarySources{app: app}
	collectionStore := &sqliteCollection{app: app}
	avatarCtx, stopAvatars := context.WithCancel(context.Background())
	app.closers = append(app.closers, stopAvatars)
	server := httpsrv.New(httpsrv.Deps{
		AvatarContext:          avatarCtx,
		AvatarProxy:            func() string { return app.Fnos.Settings().Proxy },
		DisableAvatarDownloads: os.Getenv("JAVSP_AVATAR_DOWNLOADS") == "0",
		DataDir:                opts.DataDir,
		WebDir:                 opts.WebDir,
		NoVncDir:               opts.NoVncDir,
		Version:                opts.Version,
		ReleaseLabel:           opts.ReleaseLabel,
		Deployment:             opts.Deployment,
		VendorConfigPath:       filepath.Join(opts.VendorDir, "config.yml"),
		AIEnabled:              app.aiEnabled,
		LibrarySources:         sources,
		TaskSource:             &taskQuery{app: app},
		Collection:             collectionStore,
		DetailDecorator:        app.decorateDetail,
		MediaRoots:             app.mediaRoots,
		DiscoverySource:        &discoverySource{app: app},
		ImageSearch:            app.ImageSearch,
	})
	app.Server = server

	// B3 artwork: cover/fanart/backdrop images, cover+fanart editing, copy,
	// preview/stills, playback links, metadata, collection writes, artwork
	// retry/upload, ffmpeg settings and library delete/repair (51 routes).
	// Optional collaborators stay nil (Python parity): Search (cover crawler
	// bridge) -> candidates/search report the frozen failure text; Copy /
	// Translate -> Python movie_copy bridge; Playback / Media -> media servers
	// not ported (fnOS fallback / media-* 404); CoverBrowser -> desktop WS 503.
	crawlerStore := crawlerconfig.NewStore(opts.DataDir, app.Data)
	app.crawlerStore = crawlerStore
	// Phase 2: persist still placeholder/signature decisions across restarts
	// (stat-vector keyed, bounded, best-effort; JAVSP_STILL_DECISIONS=0 opts out).
	artwork.ConfigureStillDecisionStore(opts.DataDir)
	app.Artwork = artwork.New(artwork.Deps{
		DataDir:          opts.DataDir,
		Tasks:            app.taskRepo(),
		DB:               app.Tasks.DB(),
		Collection:       collectionStore,
		Guard:            app.guard,
		IsDocker:         &dockerFlag,
		DisabledCrawlers: func() map[string]bool { return disabledCrawlers(crawlerStore) },
		// B4a media servers: media-* films get playback links/sessions/seek and
		// cover/fanart images from the Emby/Jellyfin cache; nil-safe when no
		// media server is configured (fnOS fallback / 404 media detail).
		Playback: app.MediaServers,
		Media:    app.MediaServers,
		// Local<->media artwork fallbacks (server._media_cover_for_task /
		// _media_backdrop_for_task / _local_cover_for_media).
		MediaCatalog: artworkMediaCatalog{app: app},
		LogOperation: func(kind string, fields map[string]any) {
			if app.MemoryMonitor != nil {
				app.MemoryMonitor.RecordOperation(kind, fields)
			}
		},
	})

	// Memory monitor instance is built before the route table is mounted (the
	// wired routes need it); it is started asynchronously after startup so a
	// construction error cannot leak a sampler goroutine.
	app.MemoryMonitor = memmon.New(memmon.LoadConfig(opts.DataDir))
	// One-click system update (direct Docker socket; legacy Watchtower env is
	// an optional fallback). Configuration is read from the process
	// environment and the mounted container socket only; nothing comes from
	// requests.
	app.SystemUpdate = sysupdate.NewFromEnv(systemUpdateVersion(opts), sysupdate.RevisionFromEnv())

	// Outer mux: wired A4/A2/A3 routes first, then the complete httpsrv handler
	// (its own mux with 501 stubs + SPA fallback) as the catch-all.
	app.routes = map[string]httpsrv.Route{}
	for _, route := range httpsrv.Routes() {
		app.routes[route.Method+" "+route.Path] = route
	}
	outer := http.NewServeMux()
	app.registerWiredRoutes(outer)

	// B1 taskscan: 15 routes (scrape trigger/plan/retry/auto-scrape/scrape-status/
	// update) + the scan/gap/copy/preview/artwork_repair task handlers on the A2
	// Manager. Guard is the frozen route-table wrapper. ValidateConfig adapts A1's
	// subset validator so preset config data is checked like
	// config_validation.validate_config_data. Artwork reuses the B3 service
	// (shared preview cache/locks, NFO copy writes, cover/still retries);
	// PythonPath + ManualScopes feed the copy task's movie_copy sidecar bridge;
	// OnFinish mirrors tasks._notify_fnos_after_scrape for handler-owned tasks.
	app.TaskScan = taskscan.RegisterRoutes(outer, taskscan.Deps{
		DataDir:        opts.DataDir,
		VendorDir:      opts.VendorDir,
		Data:           app.Data,
		Tasks:          app.Tasks,
		Manager:        app.Manager,
		Artwork:        app.Artwork,
		PythonPath:     opts.PythonPath,
		ManualScopes:   app.Scopes,
		OnFinish:       app.onTaskFinish,
		Guard:          app.guard,
		ReservedIDs:    app.reservedTaskIDs,
		ValidateConfig: app.validateConfigMap,
	})
	// B3 artwork + imagesearch routes on the outer mux (both wrap handlers with
	// app.guard using the frozen route-table patterns).
	app.Artwork.RegisterRoutes(outer)
	app.ImageSearch.RegisterRoutes(outer, app.guard)

	// B4 route families (all before the httpsrv "/" fallback so they replace the
	// 501 stubs). javranking goes last: verif already owns schedule/refresh on
	// this mux, so javranking only attaches its provider + the retired
	// /api/discovery/plugins 410.
	app.Downloaders.RegisterRoutes(outer)
	app.MediaServers.RegisterRoutes(outer)
	app.DownloadMgr.RegisterRoutes(outer)
	app.AIChat.RegisterRoutes(outer)
	app.Profile.RegisterRoutes(outer)
	app.FnosDB.RegisterRoutes(outer)
	app.PathBrowse.RegisterRoutes(outer)
	app.Presets.RegisterRoutes(outer)
	app.JavRanking.RegisterRoutes(outer)
	outer.Handle("/", server.RawHandler())
	app.mux = outer
	// D13: the whole outer mux (wired routes + httpsrv fallback) gets the
	// frozen middleware chain once, so GZip/asset-cache/panic recovery cover
	// every route exactly like Python's app-level middleware.
	app.Handler = server.WithMiddleware(outer)
	if maintenance {
		// Return before task, fnOS and preview recovery, indexing and timers.
		app.Handler = maintenanceHandler(app.Handler)
		return app, nil
	}

	// Guarded ctts repair manager (item 324/325/326). Wired only after the HTTP
	// handler/routes are assembled and outside maintenance mode; Manager.Start
	// is non-blocking (358) so the tools check and startup recovery (including
	// any large whole-file digest) run in the background while /health and the
	// API already serve. Its closer is appended here so Close stops the worker,
	// cancels/waits for recovery and closes the repair DB before VideoCompat and
	// the task stores close.
	app.initVideoRepair()

	// A2 startup recovery (py-final server.py:132 recover_interrupted_tasks):
	// requeue queued/running tasks before serving; terminal/cancelled rows stay
	// terminal and in-flight sub-operations (image retry / google cover search)
	// are aborted+cleared rather than replayed as whole tasks.
	if app.Manager != nil {
		recoverCtx, cancelRecover := context.WithTimeout(context.Background(), 30*time.Second)
		_, recoverErr := app.Manager.RecoverInterruptedTasks(recoverCtx)
		cancelRecover()
		if recoverErr != nil {
			return nil, fmt.Errorf("recover interrupted tasks: %w", recoverErr)
		}
	}
	// A3 startup recovery (py-final lifespan fnos_bridge_manager.start): mark an
	// interrupted batch and schedule its 5s resume once per process/state path.
	app.recoverFnosInterrupted()

	// Apply the persisted image-search switch (default off: no index instance,
	// no scan, no database initialization) and recover interrupted preview jobs
	// (Python local_preview.start_recovery).
	app.ImageSearch.Start()
	app.Artwork.StartPreviewRecovery()
	app.resumeRecoveredScrapePreviews()

	app.buildScheduler()
	if !opts.DisableScheduler {
		ctx, cancel := context.WithCancel(context.Background())
		app.cancel = cancel
		app.startBackground(ctx)
	}
	// Read-only memory monitor (in-process diagnostic module, not a task/job):
	// default enabled, samples asynchronously in the background, stops on
	// Close. JAVSP_MEMORY_MONITOR=0 disables automatic sampling;
	// JAVSP_MEMORY_MONITOR_INTERVAL adjusts the interval (default 60s, min 10s).
	app.MemoryMonitor.Start(context.Background())
	app.closers = append(app.closers, app.MemoryMonitor.Close)

	// 209 memory diagnostics: loopback-only, opt-in via JAVSP_GO_DIAG_ADDR; a
	// no-op when unset (default).
	if err := app.startMemDiag(); err != nil {
		app.Close()
		return nil, err
	}
	return app, nil
}

// resumeRecoveredScrapePreviews schedules the preview for scrape tasks whose
// result was checkpointed before a crash/restart (M-1). It runs after
// RecoverInterruptedTasks finalized those tasks to succeeded and after
// StartPreviewRecovery scanned existing preview state files; ResumeTaskPreview
// skips tasks with a current preview, so no duplicate generation is queued.
// When the video is not reachable yet (e.g. a NAS mount still starting) the
// marker is kept and a bounded exponential backoff retries instead of losing
// the only recoverable preview hint (271 06).
func (a *App) resumeRecoveredScrapePreviews() {
	if a == nil || a.Tasks == nil || a.Artwork == nil {
		return
	}
	ctx := context.Background()
	pending, err := a.Tasks.PendingPreviewRecovery(ctx)
	if err != nil || len(pending) == 0 {
		return
	}
	for _, task := range pending {
		a.tryResumeRecoveredPreview(ctx, task, 0)
	}
}

const (
	previewRecoveryMaxRetries = 5
	previewRecoveryRetryBase  = 2 * time.Second
	previewRecoveryRetryCap   = 30 * time.Second
)

// classifyIncrementalTask runs the same incremental inspection as the scan
// before spawning the scraper (271 04): it loads the task's frozen config
// snapshot, excludes active deferral (the task itself is active), re-reads the
// input files and refuses to start a full scrape unless the decision is "new".
func (a *App) classifyIncrementalTask(task tasks.Task) (tasks.Decision, error) {
	if a == nil || a.Tasks == nil {
		return nil, errors.New("任务存储未初始化")
	}
	rawPaths := tasks.ToStrings(task["input_files"])
	paths := make([]string, 0, len(rawPaths)+1)
	for _, p := range rawPaths {
		if strings.TrimSpace(p) != "" {
			paths = append(paths, p)
		}
	}
	if len(paths) == 0 {
		if dir := strings.TrimSpace(task.String("input_directory")); dir != "" {
			paths = append(paths, dir)
		}
	}
	if len(paths) == 0 {
		return nil, errors.New("增量重查缺少输入路径")
	}
	config := map[string]any{}
	if configPath := strings.TrimSpace(task.String("config_path")); configPath != "" {
		if raw, err := os.ReadFile(configPath); err == nil {
			if parsed, parseErr := tasks.ParseYAMLConfig(string(raw)); parseErr == nil {
				if values := tasks.MapValue(parsed); values != nil {
					config = values
				}
			}
		}
	}
	inspector := tasks.NewInspector(tasks.InspectorConfig{
		Config:        config,
		ExcludeActive: true,
		Tasks:         a.Tasks,
	})
	return inspector.ClassifyGroup(context.Background(), paths, false, false)
}

func (a *App) tryResumeRecoveredPreview(ctx context.Context, task tasks.Task, attempt int) {
	if a == nil || a.Tasks == nil || a.Artwork == nil || task == nil {
		return
	}
	if a.previewRecoveryStopped() {
		return
	}
	item := map[string]any(task)
	if strings.TrimSpace(a.Artwork.ResolveTaskVideo(item)) == "" {
		attempts := 1
		if current, ok := task.Int("preview_recovery_attempts"); ok && current > 0 {
			attempts = current + 1
		}
		task["preview_recovery_attempts"] = attempts
		if attempt >= previewRecoveryMaxRetries {
			task["preview_recovery_message"] = "视频暂不可访问，已暂停自动重试；下次启动会继续尝试恢复预览"
		} else {
			task["preview_recovery_message"] = "视频暂不可访问，稍后重试恢复预览"
		}
		task["updated_at"] = tasks.FormatISO(time.Now())
		_ = a.Tasks.Upsert(ctx, task)
		if attempt < previewRecoveryMaxRetries {
			a.schedulePreviewRecoveryRetry(a.previewRecoveryDelay(attempt), func() {
				record, err := a.Tasks.Record(context.Background(), task.ID(), false)
				if err != nil || record == nil || !record.Bool("preview_recovery_pending") {
					return
				}
				a.tryResumeRecoveredPreview(context.Background(), record, attempt+1)
			})
		}
		return
	}
	a.Artwork.ResumeTaskPreview(task.ID(), item)
	_ = a.Tasks.ClearPreviewRecoveryPending(ctx, task.ID())
}

func (a *App) previewRecoveryDelay(attempt int) time.Duration {
	delay := previewRecoveryRetryBase
	for i := 0; i < attempt; i++ {
		delay *= 2
		if delay >= previewRecoveryRetryCap {
			return previewRecoveryRetryCap
		}
	}
	return delay
}

func (a *App) previewRecoveryStopped() bool {
	a.previewRecoveryMu.Lock()
	defer a.previewRecoveryMu.Unlock()
	return a.previewRecoveryClosed
}

func (a *App) schedulePreviewRecoveryRetry(delay time.Duration, fn func()) {
	a.previewRecoveryMu.Lock()
	if a.previewRecoveryClosed {
		a.previewRecoveryMu.Unlock()
		return
	}
	if a.previewRecoveryStop == nil {
		a.previewRecoveryStop = make(chan struct{})
	}
	stop := a.previewRecoveryStop
	a.previewRecoveryMu.Unlock()
	time.AfterFunc(delay, func() {
		select {
		case <-stop:
			return
		default:
		}
		fn()
	})
}

// Close stops background work and releases the stores.
func (a *App) Close() {
	a.previewRecoveryMu.Lock()
	a.previewRecoveryClosed = true
	if a.previewRecoveryStop != nil {
		close(a.previewRecoveryStop)
		a.previewRecoveryStop = nil
	}
	a.previewRecoveryMu.Unlock()
	if a.cancel != nil {
		a.cancel()
		a.cancel = nil
	}
	if a.Scheduler != nil {
		a.Scheduler.Stop()
	}
	if a.ImageSearch != nil {
		a.ImageSearch.Close()
	}
	if a.TaskScan != nil {
		a.TaskScan.Close()
	}
	for i := len(a.closers) - 1; i >= 0; i-- {
		a.closers[i]()
	}
	a.closers = nil
}

// Listeners returns the frozen listener plan (plain / TLS / dual TLS).
func (a *App) Listeners() (httpsrv.ListenerPlan, error) { return httpsrv.PlanListeners() }

// Start serves the assembled app (wire routes in front of httpsrv) on the
// planned listeners until ctx is cancelled.
func (a *App) Start(ctx context.Context) error { return a.Serve(ctx) }

// artworkMediaCatalog adapts the B4a media-server catalog onto
// artwork.MediaCatalog (plain maps, like taskRepo.mediaCatalogTask).
type artworkMediaCatalog struct{ app *App }

func (a artworkMediaCatalog) Movies(ctx context.Context) []map[string]any {
	if a.app.MediaServers == nil {
		return nil
	}
	rows, _ := a.app.MediaServers.MediaCatalog()
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		if item := plainItem(row); len(item) > 0 {
			out = append(out, item)
		}
	}
	return out
}

func (a artworkMediaCatalog) CatalogTask(ctx context.Context, taskID string) map[string]any {
	if a.app.MediaServers == nil {
		return nil
	}
	item := a.app.MediaServers.CatalogTask(taskID)
	if item == nil {
		return nil
	}
	return plainItem(item)
}

// decorateDetail appends the presentation fields the task detail renders:
// local_preview.decorate's contract fields and the structured workflow node
// projection. Both read only fields already loaded by the detail path, so no
// extra request, file read or log parse is introduced.
func (a *App) decorateDetail(item *httpsrv.OrderedMap) {
	if item == nil {
		return
	}
	a.decorateDetailPreview(item)
	a.decorateDetailWorkflow(item)
}

// decorateDetailWorkflow attaches the structured primary-task workflow derived
// from the task record, progress and preview fields already present on item.
func (a *App) decorateDetailWorkflow(item *httpsrv.OrderedMap) {
	if item == nil {
		return
	}
	workflow := tasks.WorkflowFor(plainItem(item))
	if workflow == nil {
		return
	}
	item.Set("workflow", workflow)
}

// decorateDetailPreview appends local_preview.decorate's contract fields
// (preview_status/frames_done/frames_total/preview_columns/preview_error/
// preview_stage) after the collection enrichment, matching server.task().
func (a *App) decorateDetailPreview(item *httpsrv.OrderedMap) {
	if a.Artwork == nil || item == nil {
		return
	}
	taskID := item.String("id")
	plain := plainItem(item)
	// Auxiliary backfill children (copy / actor_backfill / artwork_repair /
	// preview) show the associated film's existing preview; when the link is
	// resolved, the preview state belongs to that film record.
	if tasks.IsAuxiliaryTaskType(item.String("task_type")) && item.String("linked_film_status") == "available" {
		if linkedID := strings.TrimSpace(item.String("linked_film_id")); linkedID != "" && a.Tasks != nil {
			if record, err := a.Tasks.CatalogDetail(context.Background(), linkedID); err == nil && record != nil {
				taskID = linkedID
				plain = record
			}
		}
	}
	fields := a.Artwork.DetailPreviewFields(taskID, plain)
	for _, key := range fields.Keys() {
		value, _ := fields.Get(key)
		item.Set(key, value)
	}
}

// aiEnabled reports whether an AI provider is configured for /api/runtime.
func (a *App) aiEnabled() bool {
	if a.AISettings == nil {
		return false
	}
	settings, err := a.AISettings.LoadAISettings()
	if err != nil {
		return false
	}
	apiKey := ""
	if settings.APIKey != nil {
		apiKey = strings.TrimSpace(*settings.APIKey)
	}
	return apiKey != "" || strings.TrimSpace(settings.BaseURL) != ""
}

// listenPort / listenScheme derive the loopback bridge URL advertised to the
// Python sidecar (manual browser internal fetch + desktop).
func (a *App) listenPort() int {
	host := strings.TrimSpace(os.Getenv("JAVSP_WEB_PORT"))
	if host == "" {
		return 8090
	}
	port := 0
	for _, ch := range host {
		if ch < '0' || ch > '9' {
			return 8090
		}
		port = port*10 + int(ch-'0')
	}
	if port <= 0 {
		return 8090
	}
	return port
}

func (a *App) listenScheme() string {
	if strings.TrimSpace(os.Getenv("JAVSP_WEB_TLS_CERTFILE")) != "" {
		return "https"
	}
	return "http"
}

// sidecarEnv supplies the per-task env additions tasks.Manager cannot know:
// the manual-browser scope token/URL (A4 ScopeManager), the CookieCloud
// snapshot file when CookieCloud is enabled (A4 CookieCloudSync), the
// channel-health skip files/values and the ffmpeg hwaccel passthrough.
func (a *App) sidecarEnv(task tasks.Task) (map[string]string, error) {
	env := map[string]string{}
	taskID := task.ID()
	if taskID != "" {
		manualTimeout := 180
		if network := taskNetwork(task); network != nil {
			if enabled, _ := network["manual_browser_enabled"].(bool); enabled {
				manualTimeout = int(sidecar.ManualBrowserTimeout(network))
			}
		}
		for key, value := range a.Scopes.RegisterScope(taskID, manualTimeout) {
			env[key] = value
		}
	}
	settings := a.CookieStore.Settings(true)
	if settings.Enabled && taskID != "" {
		cookies, err := a.CookieSync.SyncedCookies(settings, false, 15*time.Second)
		if err == nil {
			if path, err := sidecar.WriteCookieCloudSnapshot(a.Options.DataDir, taskID, cookies); err == nil {
				env[contracts.EnvCookieCloudFile] = path
			}
		}
	}
	healthEnv := a.Health.Env()
	if healthEnv.SkipFile != "" {
		env[contracts.EnvSkipFile] = healthEnv.SkipFile
	}
	if len(healthEnv.SkipSources) > 0 {
		env["JAVSP_WEB_SKIP_SOURCES"] = tasks.MarshalJSONEnv(healthEnv.SkipSources, false)
	}
	if len(healthEnv.SkipReasons) > 0 {
		env["JAVSP_WEB_SKIP_REASONS"] = tasks.MarshalJSONEnv(healthEnv.SkipReasons, false)
	}
	if a.Artwork != nil {
		env["JAVSP_FFMPEG_HWACCEL"] = a.Artwork.FFmpegMode()
	} else if value := strings.TrimSpace(os.Getenv("JAVSP_FFMPEG_HWACCEL")); value != "" {
		env["JAVSP_FFMPEG_HWACCEL"] = value
	}
	return env, nil
}

// taskNetwork extracts the task's network section from its config snapshot
// (tasks carry it under config/network depending on the creator).
func taskNetwork(task tasks.Task) map[string]any {
	if network := tasks.MapValue(task["network"]); network != nil {
		return network
	}
	if config := tasks.MapValue(task["config"]); config != nil {
		if network := tasks.MapValue(config["network"]); network != nil {
			return network
		}
	}
	return nil
}

// onTaskFinish runs the post-success hooks A2 exposes: fnos auto-sync queueing
// (A3), channel-health observation (A4) and — 207 — the local preview collage
// queue for a succeeded scrape (tasks._queue_local_preview parity).
func (a *App) onTaskFinish(task tasks.Task) {
	if task.String("status") != string(contracts.TaskSucceeded) {
		return
	}
	// 364: a preview step started in parallel when the scrape began is joined
	// here (publish + logs); a task without one keeps the synchronous path.
	stopped := false
	if step := a.takeScrapePreviewStep(strings.TrimSpace(task.ID())); step != nil {
		stopped = a.joinScrapePreviewStep(task, step)
	} else {
		stopped = a.queueLocalPreview(task)
	}
	if stopped {
		// The task was cancelled/deleted while the internal preview ran: the
		// manager's final persist will record cancelled (H-2), and post-success
		// hooks (fnOS sync etc.) must not run for a stopped task.
		return
	}
	if a.FnosScheduler != nil {
		paths := outputPaths(task)
		if len(paths) > 0 {
			a.FnosScheduler.QueueAutoSync(paths)
		}
	}
}

// queueLocalPreview generates the film's missing preview.jpg as an internal
// step of the succeeded scrape task (257): OnFinish runs before the manager
// persists the terminal status, so the preview finishes inside the same task
// and the task is never marked succeeded while a separate preview task/cards
// is left behind. Failures (or an already present preview) are log-only: the
// scrape status/result are untouched and the preview state records the error.
// queueLocalPreview generates the film's missing preview.jpg as an internal
// step of the succeeded scrape task (257): OnFinish runs before the manager
// persists the terminal status, so the preview finishes inside the same task
// and the task is never marked succeeded while a separate preview task/cards
// is left behind. Failures (or an already present preview) are log-only: the
// scrape status/result are untouched and the preview state records the error.
// H-2: it returns true when the task was cancelled/deleted while the preview
// ran so the manager records cancelled instead of succeeded.
func (a *App) queueLocalPreview(task tasks.Task) (stopped bool) {
	if taskType := task.String("task_type"); taskType != "" && taskType != "scrape" {
		return false
	}
	if a.Artwork == nil {
		return false
	}
	appendLog := func(lines ...string) {
		logs := tasks.ToStrings(task["log_tail"])
		logs = append(logs, lines...)
		task["log_tail"] = logs
	}
	defer func() {
		if recover() != nil {
			appendLog("本地预览图生成失败，已保留刮削结果")
		}
	}()
	// Freeze the item this synchronous step reads so the caller's later
	// persistence/mutation cannot race nested maps/slices.
	var snapshot map[string]any
	if copied, ok := tasks.DeepCopyValue(map[string]any(task)).(map[string]any); ok {
		snapshot = copied
	} else {
		return false
	}
	video := a.Artwork.ResolveTaskVideo(snapshot)
	if video == "" {
		appendLog("预览图未生成：未找到本地视频文件")
		return false
	}
	if !a.Artwork.TaskPreviewGap(video).Missing {
		appendLog("预览图已存在，跳过生成")
		if a.Tasks != nil {
			_, _ = a.Tasks.ReconcilePairedPreviewChildren(context.Background(), task.ID(), "主任务完成时预览图已存在")
		}
		return false
	}
	watcher := tasks.WatchTaskGone(context.Background(), a.Tasks, task.ID(), 0)
	defer watcher.Stop()
	var lines []string
	result, err := a.Artwork.GenerateTaskPreviewContext(watcher.Context(), task.ID(), snapshot, false, func(line string) {
		lines = append(lines, line)
	})
	if watcher.Gone() {
		appendLog("本地预览图生成已停止；已生成的文件保留")
		return true
	}
	appendLog(lines...)
	if err != nil {
		if len(lines) == 0 || !strings.Contains(lines[len(lines)-1], "失败") {
			appendLog("本地预览图生成失败：" + err.Error())
		}
		return false
	}
	if result.Reused {
		appendLog("预览图已存在，跳过生成")
		if a.Tasks != nil {
			_, _ = a.Tasks.ReconcilePairedPreviewChildren(context.Background(), task.ID(), "主任务完成时预览图已存在")
		}
		return false
	}
	appendLog(fmt.Sprintf("本地预览图已生成：%d/%d 帧", result.FramesDone, result.FramesTotal))
	// Resolve any historical paired preview child once the film's preview.jpg
	// is truly present (a failed child stays failed with its audit fields, but
	// is marked as reconciled by this primary task).
	if a.Tasks != nil {
		_, _ = a.Tasks.ReconcilePairedPreviewChildren(context.Background(), task.ID(), "主任务已生成预览图")
	}
	return false
}

// outputPaths mirrors the save_dir/organized_files extraction used by the fnos
// bridge notification hook.
func outputPaths(task tasks.Task) []string {
	out := []string{}
	if progress := tasks.MapValue(task["progress"]); progress != nil {
		if output := tasks.MapValue(progress["output"]); output != nil {
			if saveDir := strings.TrimSpace(plainString(output["save_dir"])); saveDir != "" {
				out = append(out, saveDir)
			}
		}
	}
	if organizer := tasks.MapValue(task["file_organizer"]); organizer != nil {
		for _, item := range tasks.StringSliceValue(organizer["organized_files"]) {
			if strings.TrimSpace(item) != "" {
				out = append(out, item)
			}
		}
	}
	return out
}

// plainString returns a trimmed string for JSON-ish values.
func plainString(v any) string {
	if text, ok := v.(string); ok {
		return strings.TrimSpace(text)
	}
	return ""
}

// tryStartFnosRun is the single mutual-exclusion gate shared by the manual
// handler, the cron/auto-sync scheduler tick and the startup resume wakeup.
// It mirrors BridgeManager.run_now's `with self._lock: if self._syncing:
// return {"started": False}`: a second caller never starts another RunOnce.
func (a *App) tryStartFnosRun(mode, scope string, paths []string, dryRun bool) bool {
	a.fnosMu.Lock()
	if a.fnosRunning {
		a.fnosMu.Unlock()
		return false
	}
	a.fnosRunning = true
	a.fnosCurrentMode = mode
	a.fnosMu.Unlock()
	settings := a.Fnos.Settings()
	go func() {
		summary := fnos.RunOnce(settings, func(message string) { a.Fnos.Log(message) }, fnos.RunOptions{
			DryRun:  dryRun,
			Mode:    mode,
			Scope:   scope,
			Paths:   paths,
			Resumed: mode == "resume",
		})
		record, err := fnos.AppendHistoryRun(a.Options.DataDir, summary)
		var lastRun any
		if err != nil {
			a.Fnos.Log("[ERROR] 同步已结束，但历史保存失败：" + err.Error())
			lastRun = orderedStruct(summary)
		} else {
			lastRun = record
		}
		a.fnosMu.Lock()
		a.fnosLastRun = lastRun
		a.fnosRunning = false
		a.fnosCurrentMode = ""
		a.fnosMu.Unlock()
	}()
	return true
}

// runFnosNow is the A2 FnosScheduler RunNow hook backed by A3's fnos.RunOnce.
// It mirrors Python run_now: start the background run and return started
// immediately; a busy bridge returns false so the scheduler keeps its due
// deadline (next_run/auto_sync_due) instead of swallowing pending work.
func (a *App) runFnosNow(ctx context.Context, mode string, paths []string) (bool, error) {
	if ctx != nil && ctx.Err() != nil {
		return false, ctx.Err()
	}
	settings := a.Fnos.Settings()
	if !settings.Enabled {
		return false, nil
	}
	if !a.tryStartFnosRun(mode, "", paths, false) {
		return false, nil
	}
	return true, nil
}

// runFnosResume is the FnosScheduler resume hook for an interrupted batch
// recovered at process start (mirrors BridgeManager.run_now(mode="resume",
// scope=resumed_scope)).
func (a *App) runFnosResume(ctx context.Context, scope string) (bool, error) {
	if ctx != nil && ctx.Err() != nil {
		return false, ctx.Err()
	}
	if !a.tryStartFnosRun("resume", scope, nil, false) {
		return false, nil
	}
	return true, nil
}

// fnosStartupRecovered scopes startup recovery idempotency per state DB path,
// matching BridgeManager.start's once-per-process rule (and tasks' recoveredOnce).
var fnosStartupRecovered sync.Map

// recoverFnosInterrupted mirrors BridgeManager.start's first-start recovery:
// a batches.status='running' row left by a crashed process is marked
// interrupted and resumed after 5s with the recovered scope. It runs once per
// state path per process and never runs from read-only status polls.
func (a *App) recoverFnosInterrupted() {
	state := fnos.NewState(a.Options.DataDir)
	if !state.StateExists() {
		return
	}
	if _, loaded := fnosStartupRecovered.LoadOrStore(state.Path, struct{}{}); loaded {
		return
	}
	interrupted, err := state.RecoverInterrupted()
	if err != nil {
		a.Fnos.Log("[WARN] 增量状态恢复检查失败：" + err.Error())
		return
	}
	if interrupted == nil {
		return
	}
	scope := "incremental"
	if value, ok := interrupted["scope"].(string); ok && value != "" {
		scope = value
	}
	due := float64(time.Now().Add(5*time.Second).UnixNano()) / 1e9
	a.FnosScheduler.ScheduleResume(scope, due)
	a.fnosResumeNotice = scope
}

// buildScheduler registers the default periodic jobs: A4 own logic for
// CookieCloud / channel health / subscriptions, plus the A3 fnos tick.
func (a *App) buildScheduler() {
	scheduler := tasks.NewScheduler()
	// source_health.start_scheduler's env gate: when auto-probe is disabled
	// the Python scheduler thread never starts, so the job is not registered.
	var healthTick func(ctx context.Context) error
	if healthAutoProbeEnabled() {
		healthTick = func(ctx context.Context) error { return a.sourceHealthTick(ctx) }
	}
	scheduler.AddDefaultJobs(
		func(ctx context.Context) error {
			a.CookieSync.SchedulerTick()
			return nil
		},
		healthTick,
		func(ctx context.Context) error {
			_, err := a.Subscriptions.Enqueue(true)
			return err
		},
		func(ctx context.Context) error {
			if a.Verif != nil && a.Verif.JavRanking != nil {
				a.Verif.JavRanking.Tick(time.Now())
			}
			return nil
		},
	)
	scheduler.Add(tasks.ScheduledJob{
		Name:     "fnos-bridge-tick",
		Interval: 5 * time.Second,
		Tick: func(ctx context.Context) error {
			a.FnosScheduler.Tick(ctx)
			return nil
		},
	})
	scheduler.Add(tasks.ScheduledJob{
		Name:         "auto-scrape-schedules",
		Interval:     tasks.AutoScrapeInterval,
		InitialDelay: tasks.AutoScrapeInterval,
		Tick:         a.autoScrapeTick,
	})
	a.Scheduler = scheduler
	a.schedulerOK = true
}

func (a *App) startBackground(ctx context.Context) {
	a.schedulerStarted = true
	a.Fnos.Log("[INFO] 飞牛同步调度器已启动")
	if a.fnosResumeNotice != "" {
		a.Fnos.Log("[INFO] 检测到未完成的同步批次，5 秒后自动恢复（范围：" + a.fnosResumeNotice + "）")
		a.fnosResumeNotice = ""
	}
	a.Scheduler.Start(ctx)
	if a.DownloadMgr != nil {
		a.DownloadMgr.Start(ctx)
	}
}

// systemUpdateVersion mirrors httpsrv.Server.displayVersion (release label
// first, then VERSION, without a leading v) for /api/system-update/status.
func systemUpdateVersion(opts Options) string {
	label := strings.TrimSpace(opts.ReleaseLabel)
	if label == "" {
		label = strings.TrimSpace(os.Getenv("JAVSP_WEB_RELEASE_LABEL"))
	}
	if label == "" {
		label = opts.Version
	}
	return strings.TrimLeft(label, "vV")
}

// guard applies the frozen route auth level before a wired handler runs. The
// 401/403 bodies are httpsrv's (identical to the stub routes).
func (a *App) guard(method, path string, next http.Handler) http.Handler {
	route, ok := a.routes[method+" "+path]
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !ok {
			// Unknown route: deny rather than pass through, so a path that drifts
			// from the frozen table can never skip the auth level (crawlerconfig
			// and verif rely on Guard for every route they mount).
			httpsrv.WriteHTTPError(w, httpsrv.ErrHTTP(http.StatusForbidden, "该接口未在冻结路由表中登记鉴权级别"))
			return
		}
		{
			switch route.Auth {
			case httpsrv.AuthUser:
				if _, authErr := a.Server.CurrentUser(r); authErr != nil {
					httpsrv.WriteHTTPError(w, authErr)
					return
				}
			case httpsrv.AuthAdmin:
				if _, authErr := a.Server.RequireAdmin(r); authErr != nil {
					httpsrv.WriteHTTPError(w, authErr)
					return
				}
			case httpsrv.AuthOperator:
				if _, authErr := a.Server.RequireOperator(r); authErr != nil {
					httpsrv.WriteHTTPError(w, authErr)
					return
				}
			case httpsrv.AuthInternal:
				host, _, err := net.SplitHostPort(r.RemoteAddr)
				if err != nil {
					host = r.RemoteAddr
				}
				if host != "127.0.0.1" && host != "::1" && host != "testclient" {
					httpsrv.WriteHTTPError(w, httpsrv.ErrHTTP(http.StatusForbidden, "人工验证内部接口仅供本机任务调用"))
					return
				}
			case httpsrv.AuthWS:
				// WebSocket handlers authenticate themselves (DesktopHandler
				// checks the admin session cookie + same-origin).
			}
		}
		next.ServeHTTP(w, r)
	})
}

// sessionToken extracts the current session token from the request cookies,
// preferring the cookie name matching the connection scheme like
// httpsrv.session_token_for.
func (a *App) sessionToken(r *http.Request) (string, bool) {
	cookies := map[string]string{}
	for _, cookie := range r.Cookies() {
		cookies[cookie.Name] = cookie.Value
	}
	secure := r.TLS != nil
	token := httpsrv.SessionToken(cookies, secure)
	if token == "" {
		return "", false
	}
	if _, ok := a.Server.Sessions.Lookup(token); !ok {
		return "", false
	}
	return token, true
}

// extensionAuth satisfies sidecar.ExtensionAPI.Auth (session cookie required).
func (a *App) extensionAuth(r *http.Request) (string, bool) { return a.sessionToken(r) }

// desktopAuthorized satisfies sidecar.DesktopHandler.Authorized (admin only).
func (a *App) desktopAuthorized(r *http.Request) bool {
	if _, authErr := a.Server.RequireAdmin(r); authErr != nil {
		return false
	}
	return true
}

// reservedTaskIDs satisfies taskscan.Deps.ReservedIDs (task_actions._reserved_ids:
// in-process cancel markers). Manager's running processes are already covered by
// taskscan's queued/running row query; this covers the short window between
// Manager.Cancel persisting status=cancelled and the subprocess exiting.
func (a *App) reservedTaskIDs() []string {
	a.cancellingMu.Lock()
	defer a.cancellingMu.Unlock()
	if len(a.cancelling) == 0 {
		return nil
	}
	now := time.Now()
	out := make([]string, 0, len(a.cancelling))
	for id, at := range a.cancelling {
		if now.Sub(at) > cancelGraceWindow {
			delete(a.cancelling, id)
			continue
		}
		out = append(out, id)
	}
	return out
}

// cancelGraceWindow mirrors tasks.Manager's SIGTERM grace before SIGKILL: after
// it the cancelled subprocess is gone and a retry is allowed again.
const cancelGraceWindow = 5 * time.Second

// markCancelling records a task id cancelled through POST /api/tasks/{id}/cancel.
func (a *App) markCancelling(taskID string) {
	if taskID == "" {
		return
	}
	a.cancellingMu.Lock()
	if a.cancelling == nil {
		a.cancelling = map[string]time.Time{}
	}
	a.cancelling[taskID] = time.Now()
	a.cancellingMu.Unlock()
}

// validateConfigMap adapts A1's config validator to taskscan.Deps.ValidateConfig
// (map[string]any -> httpsrv.OrderedMap). It is the same subset validator the
// A1 /api/config PUT uses, so preset config data is rejected with the frozen
// Chinese messages instead of silently accepted.
func (a *App) validateConfigMap(values map[string]any) error {
	if values == nil {
		return nil
	}
	converted, _ := orderedValue(values).(*httpsrv.OrderedMap)
	if converted == nil {
		return nil
	}
	return httpsrv.ValidateConfigData(converted)
}

// disabledCrawlers mirrors artwork's get_disabled_built_in_crawlers | RETIRED_CRAWLERS
// input for the google cover candidate filter.
func disabledCrawlers(store *crawlerconfig.Store) map[string]bool {
	out := map[string]bool{}
	if store != nil {
		for name := range store.DisabledBuiltIns() {
			out[name] = true
		}
	}
	for name := range crawlerconfig.RetiredCrawlers {
		out[name] = true
	}
	return out
}

// detectDocker mirrors httpsrv's IsDocker default (/.dockerenv or
// JAVSP_WEB_DOCKER=1) for artwork's /api/ffmpeg/settings capability text.
func detectDocker() bool {
	if os.Getenv("JAVSP_WEB_DOCKER") == "1" {
		return true
	}
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return true
	}
	return false
}

// ---------------------------------------------------------------------------
// httpsrv user adapters for the B4 packages (their User types are local)
// ---------------------------------------------------------------------------

// currentUserSnapshot resolves the logged-in account for a request.
func (a *App) currentUserSnapshot(r *http.Request) (string, string, bool) {
	if a.Server == nil || r == nil {
		return "", "", false
	}
	user, herr := a.Server.CurrentUser(r)
	if herr != nil || user == nil {
		return "", "", false
	}
	return user.Username, user.Role, true
}

// usernameForRequest satisfies aichat/profile CurrentUserFunc (string, error).
func (a *App) usernameForRequest(r *http.Request) (string, error) {
	user, herr := a.Server.CurrentUser(r)
	if herr != nil {
		return "", errors.New(herr.Detail)
	}
	if user == nil {
		return "", errors.New("未登录")
	}
	return user.Username, nil
}

// fnosDBUser / pathBrowseUser / presetsUser adapt the snapshot to each
// package's local User struct.
func (a *App) fnosDBUser(r *http.Request) (fnosdb.User, bool) {
	name, role, ok := a.currentUserSnapshot(r)
	return fnosdb.User{Username: name, Role: role}, ok
}

func (a *App) pathBrowseUser(r *http.Request) (pathbrowse.User, bool) {
	name, role, ok := a.currentUserSnapshot(r)
	return pathbrowse.User{Username: name, Role: role}, ok
}

func (a *App) presetsUser(r *http.Request) (presets.User, bool) {
	name, role, ok := a.currentUserSnapshot(r)
	return presets.User{Username: name, Role: role}, ok
}

// fnosSyncing mirrors BridgeManager._syncing: a manual fnOS database edit is
// refused with 409 while a sync batch runs in this process.
func (a *App) fnosSyncing() bool {
	a.fnosMu.Lock()
	defer a.fnosMu.Unlock()
	return a.fnosRunning
}
