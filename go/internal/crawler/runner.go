package crawler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"javsp-go/internal/crawlerconfig"
	"javsp-go/internal/crawlkit"
	"javsp-go/internal/provider"
	"javsp-go/internal/sidecar"
)

// Movie is the minimal runner input mirroring javsp.datatype.Movie fields used
// by parallel_crawler (dvdid/cid/data_src/info).
type Movie struct {
	DVDID   string
	CID     string
	DataSrc string
	Info    *provider.MovieInfo
}

// RoundResult preserves configured source priority order (Python all_info
// dict order) while exposing map access for aggregation.
type RoundResult struct {
	Order []string
	Items map[string]*provider.MovieInfo
}

// Names returns surviving source names in configured priority order.
func (r *RoundResult) Names() []string {
	if r == nil {
		return nil
	}
	return append([]string(nil), r.Order...)
}

// Get returns one source result.
func (r *RoundResult) Get(name string) (*provider.MovieInfo, bool) {
	if r == nil {
		return nil, false
	}
	info, ok := r.Items[name]
	return info, ok
}

// Map returns the source map.
func (r *RoundResult) Map() map[string]*provider.MovieInfo {
	if r == nil {
		return map[string]*provider.MovieInfo{}
	}
	return r.Items
}

// Sources returns the ordered SourceInfo slice for provider.Aggregate.
func (r *RoundResult) Sources() []provider.SourceInfo {
	if r == nil {
		return nil
	}
	out := make([]provider.SourceInfo, 0, len(r.Order))
	for _, name := range r.Order {
		out = append(out, provider.SourceInfo{Source: name, Info: r.Items[name]})
	}
	return out
}

// RunnerConfig mirrors the parallel_crawler inputs from config.yml + env.
type RunnerConfig struct {
	Retry                int
	Timeout              time.Duration // network.timeout per attempt
	BudgetSeconds        float64       // explicit override; 0 derives from RoundBudget
	FlareSolverrEnabled  bool
	FlaresolverrTimeout  int
	ManualBrowserEnabled bool
	ManualBrowserTimeout int
	Selection            []provider.SelectionGroup // ordered groups
	FallbackGroup        string                    // default "normal"
	IsCIDMediaType       func(source string) bool  // default source == "cid"
	ModuleName           func(name string) string  // default "javsp.web."+name
	SkipSources          map[string]bool
	SkipReasons          map[string]string
	SkipFile             string
	Health               *sidecar.HealthService
	Logf                 func(format string, args ...any)
}

// Runner executes one crawler round.
type Runner struct {
	Config   RunnerConfig
	Registry *provider.Registry
	Writer   io.Writer
	Now      func() time.Time

	mu             sync.Mutex
	completed      map[string]*provider.MovieInfo
	finished       map[string]bool
	completedCount int
	total          int
	scope          *EventScope
}

// NewRunner builds a runner.
func NewRunner(cfg RunnerConfig, registry *provider.Registry) *Runner {
	if cfg.Retry <= 0 {
		cfg.Retry = 1
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = time.Duration(crawlkit.DefaultTimeout * float64(time.Second))
	}
	if cfg.FallbackGroup == "" {
		cfg.FallbackGroup = "normal"
	}
	return &Runner{Config: cfg, Registry: registry, Now: time.Now}
}

func (r *Runner) logf(format string, args ...any) {
	if r.Config.Logf != nil {
		r.Config.Logf(format, args...)
	}
}

func (r *Runner) isCID(source string) bool {
	if r.Config.IsCIDMediaType != nil {
		return r.Config.IsCIDMediaType(source)
	}
	return source == "cid"
}

func (r *Runner) moduleName(name string) string {
	if r.Config.ModuleName != nil {
		return r.Config.ModuleName(name)
	}
	return "javsp.web." + name
}

func stripWebPrefix(name string) string {
	name = strings.TrimPrefix(name, "javsp.web.")
	name = strings.TrimPrefix(name, "web.")
	return name
}

func (r *Runner) selectionFor(movie *Movie) ([]string, []string) {
	groups := map[string][]string{}
	for _, group := range r.Config.Selection {
		groups[group.Group] = append([]string(nil), group.Names...)
	}
	fallback := groups[r.Config.FallbackGroup]
	crawlers, ok := groups[movie.DataSrc]
	if !ok {
		crawlers = fallback
	}
	return crawlers, fallback
}

// roundBudget mirrors parallel_crawler timeout calculation.
func (r *Runner) roundBudget() float64 {
	if r.Config.BudgetSeconds > 0 {
		return r.Config.BudgetSeconds
	}
	return crawlkit.RoundBudget(crawlkit.NetworkBudget{
		Retry:                r.Config.Retry,
		TimeoutSeconds:       r.Config.Timeout.Seconds(),
		FlareSolverrEnabled:  r.Config.FlareSolverrEnabled,
		FlareSolverrTimeout:  float64(r.Config.FlaresolverrTimeout),
		ManualBrowserEnabled: r.Config.ManualBrowserEnabled,
		ManualBrowserTimeout: float64(r.Config.ManualBrowserTimeout),
	})
}

func parseEnvSkipSources() map[string]bool {
	result := map[string]bool{}
	raw := strings.TrimSpace(os.Getenv(sidecar.EnvSkipSources))
	if raw == "" {
		return result
	}
	var names []string
	if err := json.Unmarshal([]byte(raw), &names); err != nil {
		return result
	}
	for _, name := range names {
		result[name] = true
	}
	return result
}

func parseEnvSkipReasons() map[string]string {
	result := map[string]string{}
	raw := strings.TrimSpace(os.Getenv(sidecar.EnvSkipReasons))
	if raw == "" {
		return result
	}
	var values map[string]any
	if err := json.Unmarshal([]byte(raw), &values); err != nil {
		return result
	}
	for key, value := range values {
		if value != nil {
			result[key] = fmt.Sprint(value)
		}
	}
	return result
}

func (r *Runner) resolveSkipped() (map[string]bool, map[string]string) {
	sources := map[string]bool{}
	for name, skip := range r.Config.SkipSources {
		if skip {
			sources[name] = true
		}
	}
	for name := range parseEnvSkipSources() {
		sources[name] = true
	}
	skipFile := strings.TrimSpace(r.Config.SkipFile)
	if skipFile == "" {
		skipFile = strings.TrimSpace(os.Getenv(sidecar.EnvSkipFile))
	}
	if skipFile != "" {
		if data, err := os.ReadFile(skipFile); err == nil {
			var names []string
			if json.Unmarshal(data, &names) == nil {
				for _, name := range names {
					sources[name] = true
				}
			}
		}
	}
	reasons := map[string]string{}
	for name, reason := range r.Config.SkipReasons {
		reasons[name] = reason
	}
	for name, reason := range parseEnvSkipReasons() {
		reasons[name] = reason
	}
	return sources, reasons
}

func (r *Runner) emitScoped(scope *EventScope, event Event) {
	if scope != nil {
		_ = scope.Emit(event)
	} else {
		_ = EmitRaw(r.Writer, event)
	}
	RecordEvent(r.Config.Health, event)
}

func (r *Runner) emitUnscoped(event Event) {
	_ = EmitRaw(r.Writer, event)
	RecordEvent(r.Config.Health, event)
}

// markComplete mirrors mark_crawler_complete; expect r.mu held. When scoped is
// true the concurrent event flows through the bound event scope (worker);
// main-thread skip/timeout calls use unscoped emission like Python.
func (r *Runner) markCompleteLocked(key string, mod string, scope *EventScope, scoped bool) {
	if scoped && scope != nil && !scope.Accepting() {
		return
	}
	if !scoped && scope != nil && !scope.Accepting() {
		return
	}
	if r.finished[key] {
		return
	}
	r.finished[key] = true
	r.completedCount++
	event := NewEvent(StageConcurrent, F(FieldDone, r.completedCount), F(FieldTotal, r.total))
	if scoped {
		r.emitScoped(scope, event)
	} else {
		r.emitUnscoped(event)
	}
}

func (r *Runner) isCompleted(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.completed[key]
	return ok
}

// manualGate implements javlib's authorize_manual deferral gate.
type manualGate struct {
	mu           sync.Mutex
	changed      chan struct{}
	otherPending map[string]bool
	otherSuccess bool
	scope        *EventScope
	deadline     time.Time
}

func newManualGate(scope *EventScope, deadline time.Time, keys []string) *manualGate {
	pending := map[string]bool{}
	for _, key := range keys {
		pending[key] = true
	}
	return &manualGate{
		changed: make(chan struct{}), otherPending: pending,
		scope: scope, deadline: deadline,
	}
}

func (g *manualGate) signalLocked() {
	close(g.changed)
	g.changed = make(chan struct{})
}

func (g *manualGate) finish(key string, success bool) {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, ok := g.otherPending[key]; !ok {
		return
	}
	delete(g.otherPending, key)
	if success {
		g.otherSuccess = true
	}
	g.signalLocked()
}

func (g *manualGate) wake() {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.signalLocked()
	g.mu.Unlock()
}

func (g *manualGate) authorize() error {
	if g == nil {
		return nil
	}
	for {
		g.mu.Lock()
		if g.otherSuccess {
			g.mu.Unlock()
			return provider.ManualDeferredError("", "其他来源已成功，未创建 JavLibrary 人工验证")
		}
		if len(g.otherPending) == 0 {
			g.mu.Unlock()
			return nil
		}
		if g.scope != nil && !g.scope.Accepting() {
			g.mu.Unlock()
			return provider.ManualDeferredError("", "抓取时间已用完，未创建 JavLibrary 人工验证")
		}
		remaining := time.Until(g.deadline)
		if remaining <= 0 {
			g.mu.Unlock()
			return provider.ManualDeferredError("", "抓取时间已用完，未创建 JavLibrary 人工验证")
		}
		changed := g.changed
		wait := remaining
		if wait > 250*time.Millisecond {
			wait = 250 * time.Millisecond
		}
		g.mu.Unlock()
		timer := time.NewTimer(wait)
		select {
		case <-changed:
			timer.Stop()
		case <-timer.C:
		}
	}
}

type manualGateContextKey struct{}

func withManualGate(ctx context.Context, gate *manualGate) context.Context {
	return context.WithValue(ctx, manualGateContextKey{}, gate)
}

// AuthorizeManual asks the runner's javlib deferral gate before creating a
// manual browser session. Providers call it from Parse; without a bound gate
// it is a no-op.
func AuthorizeManual(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	gate, _ := ctx.Value(manualGateContextKey{}).(*manualGate)
	if gate == nil {
		return nil
	}
	return gate.authorize()
}

func (r *Runner) setTotal(total int) {
	r.mu.Lock()
	r.total = total
	r.mu.Unlock()
}

// Run executes one parallel_crawler round. It mirrors event ordering, retry
// policy, snapshot publication, deadline/timeout, skip sources, cid_with_dvdid
// fallback and javlib manual deferral gate.
func (r *Runner) Run(parent context.Context, movie *Movie) (*RoundResult, error) {
	if movie == nil {
		return nil, errors.New("movie is nil")
	}
	if parent == nil {
		parent = context.Background()
	}
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	budget := r.roundBudget()
	deadline := now().Add(time.Duration(budget * float64(time.Second)))
	scope := NewEventScope(deadline, r.Writer)
	r.mu.Lock()
	r.completed = map[string]*provider.MovieInfo{}
	r.finished = map[string]bool{}
	r.completedCount = 0
	r.scope = scope
	r.mu.Unlock()

	crawlerMods, fallbackCrawlers := r.selectionFor(movie)
	sourceKeys := make([]string, 0, len(crawlerMods))
	for _, raw := range crawlerMods {
		sourceKeys = append(sourceKeys, stripWebPrefix(raw))
	}
	cidWithDVDID := r.isCID(movie.DataSrc) && movie.DVDID != ""
	type item struct {
		key  string
		mod  string
		info *provider.MovieInfo
		site string
	}
	ordered := make([]item, 0, len(sourceKeys))
	seen := map[string]bool{}
	addItem := func(key string, info *provider.MovieInfo) {
		if seen[key] {
			return
		}
		seen[key] = true
		ordered = append(ordered, item{key: key, mod: r.moduleName(key), info: info, site: crawlerconfig.CrawlerSite(key)})
	}
	for _, raw := range crawlerMods {
		key := stripWebPrefix(raw)
		info := &provider.MovieInfo{}
		if cidWithDVDID {
			if movie.CID != "" {
				info.CID = provider.StrPtr(movie.CID)
			}
		} else {
			if movie.DVDID != "" {
				info.DVDID = provider.StrPtr(movie.DVDID)
			}
			if movie.CID != "" {
				info.CID = provider.StrPtr(movie.CID)
			}
		}
		addItem(key, info)
	}
	if cidWithDVDID {
		sites := map[string]bool{}
		for _, key := range sourceKeys {
			sites[crawlerconfig.CrawlerSite(key)] = true
		}
		for _, raw := range fallbackCrawlers {
			key := stripWebPrefix(raw)
			site := crawlerconfig.CrawlerSite(key)
			if sites[site] {
				continue
			}
			sites[site] = true
			info := &provider.MovieInfo{}
			if movie.DVDID != "" {
				info.DVDID = provider.StrPtr(movie.DVDID)
			}
			addItem(key, info)
		}
	}
	r.setTotal(len(ordered))

	javlibKeys := map[string]bool{}
	otherKeys := []string{}
	for _, entry := range ordered {
		if crawlerconfig.CrawlerSite(entry.key) == "javlib" {
			javlibKeys[entry.key] = true
		} else {
			otherKeys = append(otherKeys, entry.key)
		}
	}
	gate := newManualGate(scope, deadline, otherKeys)

	skipSources, skipReasons := r.resolveSkipped()
	type threadEntry struct {
		key string
		mod string
	}
	threads := make([]threadEntry, 0, len(ordered))
	var wg sync.WaitGroup

	// Main loop mirrors Python: skipped/missing sources are resolved inline,
	// remaining workers start in configured order.
	for _, entry := range ordered {
		if skipSources[entry.key] || skipSources[entry.mod] {
			reason := "渠道熔断或不可用，本次刮削已跳过"
			if custom := skipReasons[entry.key]; custom != "" {
				reason = custom
			} else if custom := skipReasons[entry.mod]; custom != "" {
				reason = custom
			}
			r.emitUnscoped(NewEvent(StageCrawler,
				F(FieldName, entry.mod), F(FieldStatus, StatusSkipped), F(FieldReason, reason)))
			r.mu.Lock()
			r.markCompleteLocked(entry.key, entry.mod, scope, false)
			r.mu.Unlock()
			gate.finish(entry.key, false)
			continue
		}
		var parser provider.MovieParser
		if r.Registry != nil {
			if built, err := r.Registry.Get(entry.key); err == nil {
				if candidate, ok := built.(provider.MovieParser); ok {
					parser = candidate
				}
			} else {
				r.logf("爬虫 %s 不可用，已跳过: %v", entry.key, err)
			}
		}
		if parser == nil {
			gate.finish(entry.key, false)
			continue
		}
		retry := r.Config.Retry
		if rawRetry, ok := parser.(interface{ RawRetryOne() bool }); ok && rawRetry.RawRetryOne() {
			retry = 1
		}
		threads = append(threads, threadEntry{key: entry.key, mod: entry.mod})
		wg.Add(1)
		entryCopy := entry
		parserCopy := parser
		retryCopy := retry
		isJavlib := javlibKeys[entryCopy.key]
		go func() {
			defer wg.Done()
			workerCtx := WithEventScope(parent, scope)
			workerCtx, cancel := context.WithDeadline(workerCtx, deadline)
			defer cancel()
			if isJavlib {
				workerCtx = withManualGate(workerCtx, gate)
			}
			r.runWrapper(workerCtx, scope, parserCopy, entryCopy.info, retryCopy, entryCopy.key, entryCopy.mod)
			gate.finish(entryCopy.key, r.isCompleted(entryCopy.key))
		}()
	}

	// All joins share the single absolute round deadline.
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	remaining := time.Until(deadline)
	if remaining < 0 {
		remaining = 0
	}
	timer := time.NewTimer(remaining)
	select {
	case <-done:
		timer.Stop()
	case <-timer.C:
	case <-parent.Done():
		timer.Stop()
	}

	scope.Close()
	gate.wake()

	r.mu.Lock()
	// Preserve configured priority independent of completion order.
	result := &RoundResult{Items: map[string]*provider.MovieInfo{}}
	allInfo := make([]item, 0, len(ordered))
	for _, entry := range ordered {
		if info, ok := r.completed[entry.key]; ok {
			allInfo = append(allInfo, entry)
			result.Items[entry.key] = info
		}
	}
	unfinished := make([]threadEntry, 0)
	for _, th := range threads {
		if !r.finished[th.key] {
			unfinished = append(unfinished, th)
		}
	}
	for _, th := range unfinished {
		r.emitUnscoped(NewEvent(StageCrawler,
			F(FieldName, th.mod), F(FieldStatus, StatusTimeout),
			F(FieldReason, "抓取超过本轮时间限制"), F(FieldHealthStatus, "timeout")))
		r.completedCount++
		r.emitUnscoped(NewEvent(StageConcurrent,
			F(FieldDone, r.completedCount), F(FieldTotal, r.total)))
	}
	r.mu.Unlock()

	if cidWithDVDID {
		hasTitle := false
		for _, key := range sourceKeys {
			if info, ok := result.Items[key]; ok && info.Title != nil && *info.Title != "" {
				hasTitle = true
				break
			}
		}
		if hasTitle {
			movie.DVDID = ""
			filtered := &RoundResult{Items: map[string]*provider.MovieInfo{}}
			sourceSet := map[string]bool{}
			for _, key := range sourceKeys {
				sourceSet[key] = true
			}
			for _, entry := range allInfo {
				if sourceSet[entry.key] {
					if info, ok := result.Items[entry.key]; ok {
						filtered.Items[entry.key] = info
						filtered.Order = append(filtered.Order, entry.key)
					}
				}
			}
			result = filtered
		} else {
			movie.DataSrc = r.Config.FallbackGroup
			movie.CID = ""
			filtered := &RoundResult{Items: map[string]*provider.MovieInfo{}}
			sourceSet := map[string]bool{}
			for _, key := range sourceKeys {
				sourceSet[key] = true
			}
			for _, entry := range allInfo {
				if !sourceSet[entry.key] {
					if info, ok := result.Items[entry.key]; ok {
						filtered.Items[entry.key] = info
						filtered.Order = append(filtered.Order, entry.key)
					}
				}
			}
			result = filtered
		}
	}
	if result.Order == nil {
		result.Order = []string{}
		for _, entry := range allInfo {
			if _, ok := result.Items[entry.key]; ok {
				result.Order = append(result.Order, entry.key)
			}
		}
	}
	return result, nil
}

func invokeParse(ctx context.Context, parser provider.MovieParser, info *provider.MovieInfo, mod string) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = provider.OtherError(mod, fmt.Sprint(recovered))
		}
	}()
	return parser.Parse(ctx, info)
}

func (r *Runner) runWrapper(ctx context.Context, scope *EventScope, parser provider.MovieParser, info *provider.MovieInfo, retry int, key, mod string) {
	r.emitScoped(scope, NewEvent(StageCrawler,
		F(FieldName, mod), F(FieldStatus, StatusRunning), F(FieldAttempt, 0), F(FieldTotal, retry)))
	for cnt := 0; cnt < retry; cnt++ {
		if !scope.Accepting() {
			break
		}
		err := invokeParse(ctx, parser, info, mod)
		if err == nil {
			snapshot := info.DeepCopy()
			r.mu.Lock()
			if !scope.Accepting() {
				r.mu.Unlock()
				return
			}
			r.completed[key] = snapshot
			dvdidValue := effectiveIDValue(info)
			r.emitScoped(scope, NewEvent(StageCrawler,
				F(FieldName, mod), F(FieldStatus, StatusSuccess),
				F(FieldDVDID, dvdidValue),
				F(FieldTitle, nullableValue(info.Title)),
				F(FieldURL, nullableValue(info.URL))))
			r.markCompleteLocked(key, mod, scope, true)
			r.mu.Unlock()
			return
		}
		event, breakLoop := r.classifyError(err, mod, retry, cnt)
		if event != nil {
			r.emitScoped(scope, *event)
		}
		if breakLoop {
			break
		}
	}
	r.mu.Lock()
	r.markCompleteLocked(key, mod, scope, true)
	r.mu.Unlock()
	_ = ctx
}

func nullableValue(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}

func effectiveIDValue(info *provider.MovieInfo) any {
	if info == nil {
		return nil
	}
	if info.DVDID != nil && *info.DVDID != "" {
		return *info.DVDID
	}
	if info.CID != nil {
		return *info.CID
	}
	return nil
}

const forbidden403Reason = "站点拒绝访问（403），请检查代理出口及该域名的 CookieCloud 登录状态"

// classifyError maps one parser error to the exact Python wrapper event and
// retry decision.
func (r *Runner) classifyError(err error, mod string, retry, cnt int) (*Event, bool) {
	var crawlErr *provider.CrawlError
	if errors.As(err, &crawlErr) {
		switch crawlErr.Kind {
		case provider.KindNotFound:
			return ptrEvent(NewEvent(StageCrawler, F(FieldName, mod), F(FieldStatus, StatusNotFound), F(FieldReason, crawlErr.Error()))), true
		case provider.KindDuplicate:
			return ptrEvent(NewEvent(StageCrawler, F(FieldName, mod), F(FieldStatus, StatusDuplicate), F(FieldReason, crawlErr.Error()))), true
		case provider.KindManualDeferred:
			return ptrEvent(NewEvent(StageCrawler, F(FieldName, mod), F(FieldStatus, StatusSkipped), F(FieldReason, crawlErr.Error()))), true
		case provider.KindBlocked, provider.KindPermission, provider.KindCredential, provider.KindWebsite, provider.KindChallenge:
			return ptrEvent(NewEvent(StageCrawler, F(FieldName, mod), F(FieldStatus, StatusFailed),
				F(FieldReason, crawlErr.Error()), F(FieldHealthStatus, crawlkit.ClassifyException(err)))), true
		case provider.KindInvalidResponse:
			return ptrEvent(NewEvent(StageCrawler, F(FieldName, mod), F(FieldStatus, StatusFailed),
				F(FieldReason, crawlErr.Error()), F(FieldHealthStatus, crawlkit.ClassifyException(err)))), true
		case provider.KindNetwork:
			status := crawlErr.StatusCode
			nonRetryable := !crawlErr.Retryable || crawlkit.NonRetryableStatus(status) || crawlkit.IsTLSFailure(err)
			if nonRetryable {
				reason := crawlErr.Error()
				if status == 403 {
					reason = forbidden403Reason
				}
				eventStatus := StatusFailed
				if status == 404 || status == 410 {
					eventStatus = StatusNotFound
				}
				return ptrEvent(NewEvent(StageCrawler, F(FieldName, mod), F(FieldStatus, eventStatus),
					F(FieldReason, reason), F(FieldHealthStatus, crawlkit.ClassifyException(err)))), true
			}
			return r.retryEvent(err, mod, retry, cnt)
		default: // KindOther
			return ptrEvent(NewEvent(StageCrawler, F(FieldName, mod), F(FieldStatus, StatusFailed),
				F(FieldReason, crawlErr.Error()), F(FieldHealthStatus, crawlkit.ClassifyException(err)))), true
		}
	}
	var statusErr *crawlkit.HTTPStatusError
	if errors.As(err, &statusErr) {
		status := statusErr.StatusCode
		if statusErr.TLSFailure || crawlkit.NonRetryableStatus(status) {
			reason := statusErr.Error()
			if status == 403 {
				reason = forbidden403Reason
			}
			eventStatus := StatusFailed
			if status == 404 || status == 410 {
				eventStatus = StatusNotFound
			}
			return ptrEvent(NewEvent(StageCrawler, F(FieldName, mod), F(FieldStatus, eventStatus),
				F(FieldReason, reason), F(FieldHealthStatus, crawlkit.ClassifyException(statusErr)))), true
		}
		return r.retryEvent(statusErr, mod, retry, cnt)
	}
	if crawlkit.IsTLSFailure(err) {
		return ptrEvent(NewEvent(StageCrawler, F(FieldName, mod), F(FieldStatus, StatusFailed),
			F(FieldReason, err.Error()), F(FieldHealthStatus, "tls_error"))), true
	}
	var netErr net.Error
	var urlErr interface{ Timeout() bool }
	if errors.As(err, &netErr) || errors.As(err, &urlErr) || errors.Is(err, crawlkit.ErrNetworkDeadline) || errors.Is(err, context.DeadlineExceeded) {
		return r.retryEvent(err, mod, retry, cnt)
	}
	// OtherError / generic Exception: failed without retry.
	return ptrEvent(NewEvent(StageCrawler, F(FieldName, mod), F(FieldStatus, StatusFailed),
		F(FieldReason, err.Error()), F(FieldHealthStatus, crawlkit.ClassifyException(err)))), true
}

func (r *Runner) retryEvent(err error, mod string, retry, cnt int) (*Event, bool) {
	reason := err.Error()
	health := crawlkit.ClassifyException(err)
	if cnt+1 >= retry {
		return ptrEvent(NewEvent(StageCrawler, F(FieldName, mod), F(FieldStatus, StatusFailed),
			F(FieldReason, reason), F(FieldHealthStatus, health))), false
	}
	return ptrEvent(NewEvent(StageCrawler, F(FieldName, mod), F(FieldStatus, StatusRetrying),
		F(FieldAttempt, cnt+1), F(FieldTotal, retry-1), F(FieldReason, reason))), false
}

func ptrEvent(event Event) *Event { return &event }
