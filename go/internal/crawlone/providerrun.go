package crawlone

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/crawler"
	"javsp-go/internal/crawler/sites"
	"javsp-go/internal/crawlerconfig"
	"javsp-go/internal/crawlkit"
	"javsp-go/internal/provider"
	"javsp-go/internal/sidecar"
	"javsp-go/internal/tasks"
)

// provider-run is the self-exec scrape sidecar used by the wire app when
// JAVSP_PROVIDER_ENGINE=go|shadow (plan §2/§5.6 gray release). The task
// Manager keeps supervising one subprocess exactly like the Python sidecar;
// only the command line changes (wire.providerCommand).
//
//   - go:     run the Go provider runner (crawler.Runner + sites.RegisterAll)
//     for the task's movies and emit the frozen JAVSP_PROGRESS stream. The
//     crawl phase is pure Go; image download / NFO / organization stay P4
//     (Python) and are NOT performed by this engine yet — the task log says so.
//   - shadow: spawn the Python sidecar unchanged (its results are adopted and
//     its output is forwarded verbatim), run the Go runner in parallel for the
//     same movies, compare the final metadata and write diagnostics to
//     data/task-logs/<task-id>.shadow.json. Go results are never adopted and
//     never change the exit code.
//
// Per-site semantics are preserved: crawler.selection is migrated with
// provider.MigrateSelection against JAVSP_WEB_DISABLED_BUILT_INS /
// JAVSP_WEB_SOURCE_CHOICES (custom .py sources are unavailable in the Go
// engine, plan §4 L2 removal) and the runner honours the skip-source env.
type ProviderOptions struct {
	// Registry overrides the sites registry (tests).
	Registry *provider.Registry
	// PythonSpawn overrides the shadow-mode Python sidecar (tests). It writes
	// the child's combined output to output and returns the child exit code.
	PythonSpawn func(ctx context.Context, configPath string, output io.Writer) (int, error)
	// Now overrides diagnostic timestamps (tests).
	Now func() time.Time
}

// RunProvider executes `javsp-go provider-run` with the sites registry.
func RunProvider(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return RunProviderWithOptions(ctx, args, stdout, stderr, ProviderOptions{})
}

// RunProviderWithOptions executes provider-run against supplied dependencies.
func RunProviderWithOptions(ctx context.Context, args []string, stdout, stderr io.Writer, opts ProviderOptions) int {
	fs := flag.NewFlagSet("provider-run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	engine := fs.String("engine", "", "provider engine: go|shadow")
	configPath := fs.String("config", "", "task config YAML path")
	taskID := fs.String("task-id", "task", "task id for diagnostics")
	dataDir := fs.String("data-dir", "", "data directory (default $JAVSP_WEB_DATA_DIR or data)")
	vendorDir := fs.String("vendor-dir", "", "vendor JavSP directory (default $JAVSP_VENDOR_DIR or vendor/JavSP)")
	pythonPath := fs.String("python", "", "Python interpreter for the shadow sidecar (default $JAVSP_PYTHON or python)")
	if err := fs.Parse(args); err != nil {
		return ExitUsage
	}
	if *engine != "go" && *engine != "shadow" {
		fmt.Fprintln(stderr, "用法: javsp-go provider-run --engine go|shadow --config <task-config.yml> [--task-id id]")
		return ExitUsage
	}
	if strings.TrimSpace(*configPath) == "" {
		fmt.Fprintln(stderr, "provider-run: 缺少 --config 任务配置路径")
		return ExitUsage
	}
	setup, err := newProviderRunSetup(*configPath, *taskID, *dataDir, *vendorDir, *pythonPath, opts)
	if err != nil {
		fmt.Fprintf(stderr, "provider-run: %v\n", err)
		return ExitFailure
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *engine == "go" {
		return runGoEngine(ctx, setup, stdout, stderr)
	}
	return runShadowEngine(ctx, setup, stdout, stderr, opts)
}

// providerRunSetup carries the resolved config/registry/runner inputs shared
// by both engines.
type providerRunSetup struct {
	TaskID       string
	DataDir      string
	VendorDir    string
	PythonPath   string
	ConfigPath   string
	View         *crawlkit.ConfigView
	Registry     *provider.Registry
	RunnerConfig crawler.RunnerConfig
	Aggregate    provider.AggregateConfig
	Selection    []provider.SelectionGroup
	selectionWarnings []string
	Now          func() time.Time
}

func envOrDefault(name, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(name)); value != "" {
		return value
	}
	return fallback
}

func newProviderRunSetup(configPath, taskID, dataDir, vendorDir, pythonPath string, opts ProviderOptions) (*providerRunSetup, error) {
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return nil, fmt.Errorf("读取任务配置失败: %w", err)
	}
	view, err := crawlkit.LoadConfigView(string(raw))
	if err != nil {
		return nil, fmt.Errorf("解析任务配置失败: %w", err)
	}
	dataDir = tasks.DataDirOrDefault(dataDir)
	vendorDir = tasks.VendorDirOrDefault(vendorDir)
	if strings.TrimSpace(pythonPath) == "" {
		pythonPath = envOrDefault("JAVSP_PYTHON", "python")
	}
	if strings.TrimSpace(taskID) == "" {
		taskID = "task"
	}
	// Diagnostic file names stay inside data/task-logs/ even for a hand-run
	// CLI invocation with an odd --task-id.
	taskID = sanitizeTaskID(taskID)
	registry := opts.Registry
	if registry == nil {
		registry, err = sites.NewRegistry()
		if err != nil {
			return nil, fmt.Errorf("注册 Go providers 失败: %w", err)
		}
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	setup := &providerRunSetup{
		TaskID:     taskID,
		DataDir:    dataDir,
		VendorDir:  vendorDir,
		PythonPath: pythonPath,
		ConfigPath: configPath,
		View:       view,
		Registry:   registry,
		Now:        now,
	}
	deps, err := setup.buildDeps()
	if err != nil {
		return nil, err
	}
	registry.SetDeps(deps)
	setup.Aggregate = deps.Aggregate

	// Per-site resolution: disabled_built_ins / SOURCE_CHOICES keep their
	// Python semantics; only registered Go providers count as built-ins and
	// custom .py sources are unavailable in the Go engine (plan §4).
	builtIns := map[string]string{}
	for _, name := range registry.Names() {
		builtIns[name] = "go"
	}
	groups := make([]provider.SelectionGroup, 0, len(view.Crawler.Selection))
	for _, group := range view.Crawler.Selection {
		groups = append(groups, provider.SelectionGroup{Group: group.Group, Names: group.Names})
	}
	migrated, warnings := provider.MigrateSelection(groups, provider.ResolveOptions{
		BuiltIns: builtIns,
		Disabled: provider.DisabledFromEnv(),
		Choices:  provider.SourceChoicesFromEnv(),
	})
	setup.Selection = migrated
	setup.RunnerConfig = crawler.RunnerConfig{
		Retry:                view.Network.Retry,
		Timeout:              view.Network.Timeout,
		FlareSolverrEnabled:  view.Network.FlaresolverrEnabled,
		FlaresolverrTimeout:  view.Network.FlaresolverrTimeout,
		ManualBrowserEnabled: view.Network.ManualBrowserEnabled,
		ManualBrowserTimeout: view.Network.ManualBrowserTimeout,
		Selection:            migrated,
		Logf:                 func(format string, args ...any) { fmt.Fprintf(os.Stderr, format+"\n", args...) },
	}
	for _, warning := range warnings {
		setup.selectionWarnings = append(setup.selectionWarnings, warning)
	}
	return setup, nil
}

// sanitizeTaskID keeps only file-name-safe characters for diagnostic paths.
func sanitizeTaskID(value string) string {
	var out strings.Builder
	for _, ch := range value {
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '-' || ch == '_' {
			out.WriteRune(ch)
		} else {
			out.WriteByte('_')
		}
	}
	if out.Len() == 0 {
		return "task"
	}
	return out.String()
}

// buildDeps wires the shared provider dependencies from the task config and
// the frozen sidecar env (CookieCloud snapshot / manual-browser scope).
func (s *providerRunSetup) buildDeps() (provider.Deps, error) {
	network := s.View.Network
	factory, err := crawlkit.NewClientFactory(crawlkit.ClientConfig{
		Timeout:  network.Timeout,
		Retry:    network.Retry,
		ProxyURL: network.ProxyServer,
		Mirrors:  network.ProxyFree,
	})
	if err != nil {
		return provider.Deps{}, fmt.Errorf("初始化 HTTP 客户端失败: %w", err)
	}
	deps := provider.Deps{
		HTTP:     factory,
		Cookies:  crawlkit.NewCookieStore(os.Getenv(sidecar.EnvCookieCloudFile)),
		Settings: crawlerconfig.NewStore(s.DataDir, tasks.NewDataStore(s.DataDir)),
		Config:   s.View,
		Aggregate: provider.AggregateConfig{
			RemoveTrailingActorName: s.View.Crawler.RemoveTrailingActorName,
			RequiredKeys:            s.View.Crawler.RequiredKeys,
			RespectSiteAvid:         s.View.Crawler.RespectSiteAvid,
			UseJavDBCover:           s.View.Crawler.UseJavDBCover,
			NormalizeActressName:    s.View.Crawler.NormalizeActressName,
			ActressAliases:          loadActressAliases(s.VendorDir),
		},
		Logf: func(format string, args ...any) { fmt.Fprintf(os.Stderr, format+"\n", args...) },
	}
	if network.FlaresolverrEnabled && strings.TrimSpace(network.FlaresolverrURL) != "" {
		flare, err := crawlkit.NewFlareSolverr(crawlkit.FlareSolverrConfig{
			Endpoint:       network.FlaresolverrURL,
			TimeoutSeconds: network.FlaresolverrTimeout,
			Proxy:          network.FlaresolverrProxy,
		})
		if err != nil {
			return provider.Deps{}, fmt.Errorf("FlareSolverr 配置无效: %w", err)
		}
		deps.FlareSolverr = flare
	}
	if url := strings.TrimSpace(os.Getenv(sidecar.EnvManualBrowserURL)); url != "" {
		deps.Manual = crawlkit.NewManualBrowser(crawlkit.ManualBrowserConfig{
			URL:            url,
			Token:          os.Getenv(sidecar.EnvManualBrowserTok),
			TimeoutSeconds: network.ManualBrowserTimeout,
		})
	}
	return deps, nil
}

// loadActressAliases reads vendor data/actress_alias.json in file order
// (resolve_alias iterates insertion order; plan §5.3 read-only injection).
func loadActressAliases(vendorDir string) []provider.ActorAlias {
	raw, err := os.ReadFile(filepath.Join(vendorDir, "data", "actress_alias.json"))
	if err != nil {
		return nil
	}
	parsed, err := pyjson.ParseJSON(raw)
	if err != nil {
		return nil
	}
	root, ok := parsed.(*pyjson.OrderedMap)
	if !ok {
		return nil
	}
	out := make([]provider.ActorAlias, 0, root.Len())
	for _, fixed := range root.Keys() {
		value, _ := root.Get(fixed)
		aliases := []string{}
		if list, ok := value.([]any); ok {
			for _, item := range list {
				if text, ok := item.(string); ok {
					aliases = append(aliases, text)
				}
			}
		}
		out = append(out, provider.ActorAlias{Fixed: fixed, Aliases: aliases})
	}
	return out
}

// selectionTotal mirrors __main__'s crawler_total for the movie's group.
func (s *providerRunSetup) selectionTotal(dataSrc string) int {
	fallback := "normal"
	for _, group := range s.Selection {
		if group.Group == dataSrc {
			return len(group.Names)
		}
		if group.Group == fallback {
			fallback = group.Group
		}
	}
	for _, group := range s.Selection {
		if group.Group == "normal" {
			return len(group.Names)
		}
	}
	return 0
}

// newRoundRunner builds a silent-or-stdout runner for one movie round.
func (s *providerRunSetup) newRoundRunner(writer io.Writer) *crawler.Runner {
	cfg := s.RunnerConfig
	runner := crawler.NewRunner(cfg, s.Registry)
	runner.Writer = writer
	return runner
}

// runGoRound executes one crawl round + aggregation for a movie. It returns
// the aggregated MovieInfo, the surviving source names and any failure.
func (s *providerRunSetup) runGoRound(ctx context.Context, movie *crawler.Movie, writer io.Writer) (*provider.MovieInfo, []string, error) {
	runner := s.newRoundRunner(writer)
	result, err := runner.Run(ctx, movie)
	if err != nil {
		return nil, nil, err
	}
	names := result.Names()
	if len(names) == 0 {
		return nil, names, fmt.Errorf("为其配置的%d个抓取器均未获取到影片信息", s.selectionTotal(movie.DataSrc))
	}
	base := &provider.MovieInfo{}
	if movie.DVDID != "" {
		base.DVDID = provider.StrPtr(movie.DVDID)
	}
	if movie.CID != "" {
		base.CID = provider.StrPtr(movie.CID)
	}
	info, err := provider.Aggregate(base, result.Sources(), s.Aggregate, nil)
	if err != nil {
		return nil, names, errors.New("资料汇总失败：缺少抓取成功必需字段")
	}
	return info, names, nil
}

// ---------------------------------------------------------------------------
// engine=go
// ---------------------------------------------------------------------------

// goMovieResult is one per-movie entry of the data/task-logs/<id>.go.json
// diagnostic artifact (the Go engine's MovieInfo record while NFO stays P4).
type goMovieResult struct {
	DVDID   string         `json:"dvdid"`
	Files   []string       `json:"files"`
	Sources []string       `json:"sources"`
	Info    map[string]any `json:"info,omitempty"`
	Error   string         `json:"error,omitempty"`
}

func runGoEngine(ctx context.Context, setup *providerRunSetup, stdout, stderr io.Writer) int {
	movies, scanWarnings, err := scanInputMovies(setup.View)
	if err != nil {
		fmt.Fprintf(stderr, "provider-run: %v\n", err)
		return ExitFailure
	}
	emit := func(event crawler.Event) { _ = crawler.EmitRaw(stdout, event) }
	emit(crawler.NewEvent(crawler.StageScan, crawler.F("status", crawler.StatusRunning)))
	for _, warning := range setup.selectionWarnings {
		emit(crawler.NewEvent(crawler.StageNotice, crawler.F("message", warning)))
	}
	for _, warning := range scanWarnings {
		emit(crawler.NewEvent(crawler.StageNotice, crawler.F("message", warning)))
	}
	emit(crawler.NewEvent(crawler.StageScan, crawler.F("status", crawler.StatusCompleted), crawler.F("total", len(movies))))
	if len(movies) == 0 {
		fmt.Fprintln(stderr, "provider-run: 未找到影片文件")
		return ExitFailure
	}
	// Honest scope notice: the Go engine covers the crawl phase only; image
	// download / NFO / organization are P4 and remain with the Python engine.
	emit(crawler.NewEvent(crawler.StageNotice, crawler.F("message",
		"Go provider 引擎当前仅覆盖抓取阶段（P1+P2 16 站）；图片下载/NFO/整理仍属 P4，未执行。")))

	results := make([]goMovieResult, 0, len(movies))
	exitCode := ExitOK
	for index, scanned := range movies {
		files := make([]string, 0, len(scanned.Files))
		for _, file := range scanned.Files {
			files = append(files, filepath.Base(file))
		}
		emit(crawler.NewEvent(crawler.StageMovie, crawler.F("status", crawler.StatusRunning),
			crawler.F("index", index+1), crawler.F("total", len(movies)), crawler.F("files", files)))
		emit(crawler.NewEvent(crawler.StageMetadata, crawler.F("dvdid", scanned.DVDID)))
		total := setup.selectionTotal("normal")
		emit(crawler.NewEvent(crawler.StageConcurrent, crawler.F("done", 0), crawler.F("total", total)))
		movie := &crawler.Movie{DVDID: scanned.DVDID, DataSrc: "normal"}
		info, names, roundErr := setup.runGoRound(ctx, movie, stdout)
		emit(crawler.NewEvent(crawler.StageConcurrent, crawler.F("done", total), crawler.F("total", total)))
		entry := goMovieResult{DVDID: scanned.DVDID, Files: files, Sources: names}
		if roundErr != nil {
			entry.Error = roundErr.Error()
			results = append(results, entry)
			emit(crawler.NewEvent(crawler.StageMovie, crawler.F("status", crawler.StatusFailed),
				crawler.F("index", index+1), crawler.F("total", len(movies))))
			emit(crawler.NewEvent(crawler.StageNotice, crawler.F("message", roundErr.Error())))
			fmt.Fprintln(stderr, "provider-run: "+roundErr.Error())
			exitCode = ExitFailure
			break
		}
		emit(crawler.NewEvent(crawler.StageSummary, crawler.F("done", 0), crawler.F("total", 1)))
		emit(crawler.NewEvent(crawler.StageSummary, crawler.F("done", 1), crawler.F("total", 1)))
		entry.Info = info.ToMap()
		results = append(results, entry)
		emitFinalMetadata(stdout, info)
		title := ""
		if info.Title != nil {
			title = *info.Title
		}
		emit(crawler.NewEvent(crawler.StageMovie, crawler.F("status", crawler.StatusCompleted),
			crawler.F("index", index+1), crawler.F("total", len(movies)), crawler.F("title", title)))
	}
	writeGoDiagnostics(setup, results, exitCode)
	if exitCode == ExitOK {
		emit(crawler.NewEvent(crawler.StageTask, crawler.F("status", crawler.StatusCompleted), crawler.F("total", len(movies))))
	}
	return exitCode
}

// emitFinalMetadata mirrors __main__'s final metadata event key set/order.
func emitFinalMetadata(writer io.Writer, info *provider.MovieInfo) {
	if info == nil {
		return
	}
	value := func(p *string) any {
		if p == nil {
			return nil
		}
		return *p
	}
	genre := any(nil)
	if len(info.GenreNorm) > 0 {
		genre = info.GenreNorm
	} else if info.Genre != nil {
		genre = info.Genre
	}
	fieldSources := any(map[string][]string{})
	if info.FieldSources != nil {
		fieldSources = info.FieldSources
	}
	dvdid := value(info.DVDID)
	if dvdid == nil || dvdid == "" {
		dvdid = value(info.CID)
	}
	_ = crawler.EmitRaw(writer, crawler.NewEvent(crawler.StageMetadata,
		crawler.F("dvdid", dvdid),
		crawler.F("title", value(info.Title)),
		crawler.F("actress", orEmptyList(info.Actress)),
		crawler.F("director", value(info.Director)),
		crawler.F("producer", value(info.Producer)),
		crawler.F("publisher", value(info.Publisher)),
		crawler.F("publish_date", value(info.PublishDate)),
		crawler.F("series", value(info.Serial)),
		crawler.F("field_sources", fieldSources),
		crawler.F("plot", value(info.Plot)),
		crawler.F("score", value(info.Score)),
		crawler.F("duration", value(info.Duration)),
		crawler.F("genre", genre),
	))
}

func orEmptyList(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

func writeGoDiagnostics(setup *providerRunSetup, results []goMovieResult, exitCode int) {
	matched := 0
	for _, entry := range results {
		if entry.Error == "" {
			matched++
		}
	}
	payload := map[string]any{
		"task_id":    setup.TaskID,
		"engine":     "go",
		"created_at": tasks.FormatISO(setup.Now()),
		"exit_code":  exitCode,
		"movies":     results,
		"summary": map[string]any{
			"total": len(results), "succeeded": matched, "failed": len(results) - matched,
		},
	}
	path := filepath.Join(setup.DataDir, tasks.DirTaskLogs, setup.TaskID+".go.json")
	if err := writeJSONAtomic(path, payload); err != nil {
		fmt.Fprintf(os.Stderr, "provider-run: 写入诊断失败: %v\n", err)
	}
}

// ---------------------------------------------------------------------------
// engine=shadow
// ---------------------------------------------------------------------------

func runShadowEngine(ctx context.Context, setup *providerRunSetup, stdout, stderr io.Writer, opts ProviderOptions) int {
	tap := newShadowTap(ctx, setup, stdout)
	spawn := opts.PythonSpawn
	if spawn == nil {
		spawn = func(ctx context.Context, configPath string, output io.Writer) (int, error) {
			return spawnPythonSidecar(ctx, setup.PythonPath, configPath, setup.VendorDir, output)
		}
	}
	exitCode, err := spawn(ctx, setup.ConfigPath, tap)
	if err != nil {
		fmt.Fprintf(stderr, "provider-run: Python 侧启动失败: %v\n", err)
		return ExitFailure
	}
	// Go rounds are diagnostic only: wait for them (each runner enforces its
	// own round deadline) but never let them change the adopted exit code.
	waitCtx, cancel := context.WithTimeout(context.Background(), tap.roundBudget()+10*time.Second)
	tap.wait(waitCtx)
	cancel()
	diagnostics := tap.diagnostics(exitCode)
	path := filepath.Join(setup.DataDir, tasks.DirTaskLogs, setup.TaskID+".shadow.json")
	if err := writeJSONAtomic(path, diagnostics); err != nil {
		fmt.Fprintf(stderr, "provider-run: 写入影子诊断失败: %v\n", err)
	}
	summary := diagnostics["summary"].(map[string]any)
	_ = crawler.EmitRaw(stdout, crawler.NewEvent(crawler.StageNotice, crawler.F("message",
		fmt.Sprintf("影子对照完成：%v 部影片，%v 部一致，%v 部存在差异（不采用 Go 结果），诊断已写入 %s",
			summary["total"], summary["matched"], summary["mismatched"], path))))
	return exitCode
}

// spawnPythonSidecar runs the unchanged Python scraper sidecar; its combined
// output goes to output (the shadow tap forwards it verbatim).
func spawnPythonSidecar(ctx context.Context, pythonPath, configPath, vendorDir string, output io.Writer) (int, error) {
	cmd := exec.CommandContext(ctx, pythonPath, "-m", "javsp", "-c", configPath)
	cmd.Dir = vendorDir
	cmd.Env = os.Environ()
	cmd.Stdout = output
	cmd.Stderr = output
	if err := cmd.Start(); err != nil {
		return 1, err
	}
	err := cmd.Wait()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode(), nil
		}
		return 1, err
	}
	return 0, nil
}

// shadowGoRound is one in-flight Go comparison round.
type shadowGoRound struct {
	dvdID   string
	done    chan struct{}
	info    *provider.MovieInfo
	sources []string
	err     error
}

// shadowTap forwards the Python sidecar output verbatim while watching the
// metadata events: the start event (dvdid only) launches a silent Go round,
// the final event (title present) records the adopted Python fields.
type shadowTap struct {
	ctx   context.Context
	setup *providerRunSetup
	out   io.Writer

	mu          sync.Mutex
	partial     []byte
	rounds      map[string]*shadowGoRound
	pythonFinal map[string]map[string]any
	order       []string
	wg          sync.WaitGroup
}

func newShadowTap(ctx context.Context, setup *providerRunSetup, out io.Writer) *shadowTap {
	return &shadowTap{
		ctx:         ctx,
		setup:       setup,
		out:         out,
		rounds:      map[string]*shadowGoRound{},
		pythonFinal: map[string]map[string]any{},
	}
}

func (t *shadowTap) roundBudget() time.Duration {
	cfg := t.setup.RunnerConfig
	return time.Duration(crawlkit.RoundBudget(crawlkit.NetworkBudget{
		Retry:                cfg.Retry,
		TimeoutSeconds:       cfg.Timeout.Seconds(),
		FlareSolverrEnabled:  cfg.FlareSolverrEnabled,
		FlareSolverrTimeout:  float64(cfg.FlaresolverrTimeout),
		ManualBrowserEnabled: cfg.ManualBrowserEnabled,
		ManualBrowserTimeout: float64(cfg.ManualBrowserTimeout),
	}) * float64(time.Second))
}

// Write forwards every byte unchanged and scans complete lines for events.
func (t *shadowTap) Write(p []byte) (int, error) {
	if _, err := t.out.Write(p); err != nil {
		return 0, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	data := append(t.partial, p...)
	for {
		index := strings.IndexByte(string(data), '\n')
		if index < 0 {
			break
		}
		line := strings.TrimRight(string(data[:index]), "\r")
		data = data[index+1:]
		t.observeLineLocked(line)
	}
	t.partial = append([]byte(nil), data...)
	return len(p), nil
}

func (t *shadowTap) observeLineLocked(line string) {
	event, ok := crawler.ParseEventLine(line)
	if !ok || event.Stage != crawler.StageMetadata {
		return
	}
	dvdID := event.StringField("dvdid")
	if dvdID == "" {
		return
	}
	if _, hasTitle := event.Get("title"); hasTitle {
		fields := map[string]any{}
		for _, field := range event.Fields {
			fields[field.Key] = field.Value
		}
		t.pythonFinal[dvdID] = fields
		t.trackOrderLocked(dvdID)
		return
	}
	if _, exists := t.rounds[dvdID]; exists {
		return
	}
	round := &shadowGoRound{dvdID: dvdID, done: make(chan struct{})}
	t.rounds[dvdID] = round
	t.trackOrderLocked(dvdID)
	t.wg.Add(1)
	go func() {
		defer t.wg.Done()
		defer close(round.done)
		movie := shadowMovieFor(dvdID)
		// Silent runner: shadow Go events never enter the adopted task stream
		// (log/health parity stays exactly Python's).
		info, sources, err := t.setup.runGoRound(t.ctx, movie, io.Discard)
		round.info, round.sources, round.err = info, sources, err
	}()
}

func (t *shadowTap) trackOrderLocked(dvdID string) {
	for _, existing := range t.order {
		if existing == dvdID {
			return
		}
	}
	t.order = append(t.order, dvdID)
}

// shadowMovieFor maps the adopted id to a runner input. FC2 ids run the cid
// group; everything else runs the normal group (documented approximation of
// Python's media-type detection, full scan parity is P4).
func shadowMovieFor(dvdID string) *crawler.Movie {
	if strings.HasPrefix(strings.ToUpper(dvdID), "FC2") {
		return &crawler.Movie{CID: dvdID, DataSrc: "cid"}
	}
	return &crawler.Movie{DVDID: dvdID, DataSrc: "normal"}
}

func (t *shadowTap) wait(ctx context.Context) {
	done := make(chan struct{})
	go func() {
		t.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// shadowMovieDiagnostic is one per-movie shadow comparison entry.
type shadowMovieDiagnostic struct {
	DVDID        string         `json:"dvdid"`
	Match        bool           `json:"match"`
	Diffs        []shadowDiff   `json:"diffs"`
	Python       map[string]any `json:"python,omitempty"`
	Go           map[string]any `json:"go,omitempty"`
	GoSources    []string       `json:"go_sources,omitempty"`
	GoError      string         `json:"go_error,omitempty"`
	PythonMissing bool          `json:"python_missing,omitempty"`
	GoMissing    bool           `json:"go_missing,omitempty"`
}

type shadowDiff struct {
	Field  string `json:"field"`
	Python any    `json:"python"`
	Go     any    `json:"go"`
}

func (t *shadowTap) diagnostics(pythonExitCode int) map[string]any {
	t.mu.Lock()
	defer t.mu.Unlock()
	movies := make([]shadowMovieDiagnostic, 0, len(t.order))
	matched, mismatched, goFailed := 0, 0, 0
	for _, dvdID := range t.order {
		entry := shadowMovieDiagnostic{DVDID: dvdID}
		pythonFields, hasPython := t.pythonFinal[dvdID]
		round, hasGo := t.rounds[dvdID]
		switch {
		case !hasPython:
			entry.PythonMissing = true
			entry.GoMissing = !hasGo
		case !hasGo:
			entry.GoMissing = true
			entry.Python = pythonFields
		default:
			entry.Python = pythonFields
			// Only read round results after the round goroutine finished
			// (done closed before wg.Done); on the wait-timeout path the
			// round may still be in flight, so treat it as unavailable.
			select {
			case <-round.done:
				entry.GoSources = round.sources
				if round.err != nil {
					entry.GoError = round.err.Error()
					goFailed++
				}
				if round.info != nil {
					entry.Go = shadowComparableFields(round.info)
					entry.Diffs = compareShadowFields(pythonFields, round.info)
				}
			default:
				entry.GoMissing = true
				entry.GoError = "影子 Go 轮未在等待超时内完成"
				goFailed++
			}
		}
		entry.Match = len(entry.Diffs) == 0 && !entry.PythonMissing && !entry.GoMissing && entry.GoError == ""
		if entry.Match {
			matched++
		} else {
			mismatched++
		}
		movies = append(movies, entry)
	}
	warnings := t.setup.selectionWarnings
	if warnings == nil {
		warnings = []string{}
	}
	return map[string]any{
		"task_id":         t.setup.TaskID,
		"engine":          "shadow",
		"created_at":      tasks.FormatISO(t.setup.Now()),
		"python_exit_code": pythonExitCode,
		"adopted":         "python",
		"selection_warnings": warnings,
		"movies":          movies,
		"summary": map[string]any{
			"total": len(movies), "matched": matched, "mismatched": mismatched, "go_failed": goFailed,
		},
	}
}

// shadowComparableFields projects the Go MovieInfo onto the Python final
// metadata event's key set (genre uses genre_norm when present, series maps
// to serial, actress/field_sources normalize nil to empty containers).
func shadowComparableFields(info *provider.MovieInfo) map[string]any {
	out := map[string]any{}
	if info == nil {
		return out
	}
	value := func(p *string) any {
		if p == nil {
			return nil
		}
		return *p
	}
	dvdid := value(info.DVDID)
	if dvdid == nil || dvdid == "" {
		dvdid = value(info.CID)
	}
	out["dvdid"] = dvdid
	out["title"] = value(info.Title)
	out["actress"] = orEmptyList(info.Actress)
	out["director"] = value(info.Director)
	out["producer"] = value(info.Producer)
	out["publisher"] = value(info.Publisher)
	out["publish_date"] = value(info.PublishDate)
	out["series"] = value(info.Serial)
	out["plot"] = value(info.Plot)
	out["score"] = value(info.Score)
	out["duration"] = value(info.Duration)
	if len(info.GenreNorm) > 0 {
		out["genre"] = info.GenreNorm
	} else if info.Genre != nil {
		out["genre"] = info.Genre
	} else {
		out["genre"] = nil
	}
	if info.FieldSources != nil {
		out["field_sources"] = info.FieldSources
	} else {
		out["field_sources"] = map[string][]string{}
	}
	return out
}

// compareShadowFields diffs the adopted Python metadata against the Go
// aggregate field by field (JSON-normalized so numbers/containers compare
// structurally). Only keys present in the Python event are compared.
func compareShadowFields(python map[string]any, info *provider.MovieInfo) []shadowDiff {
	goFields := shadowComparableFields(info)
	keys := make([]string, 0, len(python))
	for key := range python {
		if key == "stage" {
			continue
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)
	diffs := []shadowDiff{}
	for _, key := range keys {
		pythonValue := normalizeShadowValue(python[key])
		goValue := normalizeShadowValue(goFields[key])
		if !reflect.DeepEqual(pythonValue, goValue) {
			diffs = append(diffs, shadowDiff{Field: key, Python: pythonValue, Go: goValue})
		}
	}
	return diffs
}

// normalizeShadowValue round-trips through JSON so int/float64/json.Number
// and []string/[]any differences do not create false diffs.
func normalizeShadowValue(value any) any {
	if value == nil {
		return nil
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return value
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		return value
	}
	return out
}

// writeJSONAtomic writes one diagnostic JSON file (temp + rename) so a crash
// never leaves a half-written artifact in data/task-logs/.
func writeJSONAtomic(path string, payload any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}