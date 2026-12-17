package provider

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"

	"javsp-go/internal/crawlerconfig"
	"javsp-go/internal/crawlkit"
)

// BuiltInNames is the frozen sorted list of the 20 built-in crawlers in
// vendor/JavSP/javsp/web (crawler_sources.built_in_paths minus retired/support).
// It is asserted against crawlerconfig.BuiltInPaths in tests; registration
// itself stays explicit via RegisterAll.
var BuiltInNames = []string{
	"airavfix", "arzon", "arzon_iv", "avsox", "avwiki",
	"dl_getchu", "fanza", "fc2", "fc2fan", "fc2ppvdb",
	"gyutto", "jabusfix", "jav321fix", "javdbfix", "javlib",
	"javlibfix", "javmenu", "mgstage", "njav", "prestige",
}

// Provider is the minimal identity contract (name matches crawler_sources,
// including the fix suffix; site collapses javlibfix -> javlib).
type Provider interface {
	Name() string
	Site() string
}

// MovieParser corresponds to parse_data(movie).
type MovieParser interface {
	Provider
	Parse(ctx context.Context, m *MovieInfo) error
}

// Candidate is one search result.
type Candidate struct {
	URL   string
	ID    string
	Title string
}

// RawRetryOne marks crawlers that already run their own retry loop
// (parse_data_raw equivalent): the runner forces retry=1.
type RawRetryOne interface {
	Provider
	RawRetryOne() bool
}

// Searcher corresponds to parse_data_raw/search helpers.
type Searcher interface {
	Provider
	Search(ctx context.Context, id string) ([]Candidate, error)
}

// URLProvider can parse a movie from a detail URL.
type URLProvider interface {
	Provider
	ParseURL(ctx context.Context, url string, m *MovieInfo) error
}

// CopySupport corresponds to copy_crawlers capability.
type CopySupport interface {
	Provider
	SupportsCopy() bool
}

// Hardworker corresponds to config.crawler.hardworking extra fetches.
type Hardworker interface {
	Provider
	FetchExtras(ctx context.Context, m *MovieInfo) error
}

// Prober corresponds to JAVSP_HEALTH probe support.
type Prober interface {
	Provider
	Probe(ctx context.Context, sample string) error
}

// ImageOnly marks reserved image-only providers.
type ImageOnly interface {
	Provider
	ImageOnly() bool
}

// Deps is injected into provider factories. It deliberately carries no Python
// bridge: P0 is pure Go (stdlib + crawlkit HTTP/browser ports).
type Deps struct {
	HTTP         *crawlkit.ClientFactory
	Cookies      *crawlkit.CookieStore
	Browser      crawlkit.BrowserPort
	FlareSolverr *crawlkit.FlareSolverr
	Manual       *crawlkit.ManualBrowser
	Settings     *crawlerconfig.Store
	Config       *crawlkit.ConfigView
	Aggregate    AggregateConfig
	Logf         func(format string, args ...any)
}

// Factory builds one provider from shared Deps.
type Factory func(deps Deps) (Provider, error)

// NamedFactory is one explicit registration entry for RegisterAll.
type NamedFactory struct {
	Name    string
	Factory Factory
}

// Registry is the explicit provider registry (no init() side effects).
type Registry struct {
	mu        sync.RWMutex
	factories map[string]Factory
	providers map[string]Provider
	deps      Deps
}

// NewRegistry creates an empty registry.
func NewRegistry() *Registry {
	return &Registry{
		factories: map[string]Factory{},
		providers: map[string]Provider{},
	}
}

// ValidateProviderName mirrors crawler_sources name constraints.
func ValidateProviderName(name string) error {
	if !crawlerconfig.ValidCrawlerName(name) {
		return fmt.Errorf("无效的爬虫名称: %q", name)
	}
	if _, retired := crawlerconfig.RetiredCrawlers[name]; retired {
		return fmt.Errorf("爬虫 %s 已退役，请使用替代名称", name)
	}
	return nil
}

// Register registers one factory by crawler name.
func (r *Registry) Register(name string, factory Factory) error {
	if err := ValidateProviderName(name); err != nil {
		return err
	}
	if factory == nil {
		return fmt.Errorf("爬虫 %s 的工厂不能为空", name)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.factories[name]; exists {
		return fmt.Errorf("爬虫 %s 已注册", name)
	}
	if _, exists := r.providers[name]; exists {
		return fmt.Errorf("爬虫 %s 已注册", name)
	}
	r.factories[name] = factory
	return nil
}

// RegisterAll registers an explicit list of factories. Validation is atomic:
// nothing is registered if any entry is invalid or duplicated.
func (r *Registry) RegisterAll(entries ...NamedFactory) error {
	seen := map[string]bool{}
	for _, entry := range entries {
		if err := ValidateProviderName(entry.Name); err != nil {
			return err
		}
		if entry.Factory == nil {
			return fmt.Errorf("爬虫 %s 的工厂不能为空", entry.Name)
		}
		if seen[entry.Name] {
			return fmt.Errorf("爬虫 %s 重复注册", entry.Name)
		}
		seen[entry.Name] = true
	}
	for _, entry := range entries {
		if err := r.Register(entry.Name, entry.Factory); err != nil {
			return err
		}
	}
	return nil
}

// RegisterAll is the package-level explicit registration helper used by
// crawler/sites register.go.
func RegisterAll(r *Registry, entries ...NamedFactory) error {
	return r.RegisterAll(entries...)
}

// RegisterProvider registers an already constructed provider (tests, static sites).
func (r *Registry) RegisterProvider(p Provider) error {
	if p == nil {
		return errors.New("provider 不能为空")
	}
	name := p.Name()
	if err := ValidateProviderName(name); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.providers[name]; exists {
		return fmt.Errorf("爬虫 %s 已注册", name)
	}
	if _, exists := r.factories[name]; exists {
		return fmt.Errorf("爬虫 %s 已注册", name)
	}
	r.providers[name] = p
	return nil
}

// SetDeps injects shared dependencies for lazy factory construction.
func (r *Registry) SetDeps(deps Deps) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.deps = deps
}

// Names returns registered provider names sorted alphabetically.
func (r *Registry) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	seen := map[string]bool{}
	for name := range r.factories {
		seen[name] = true
	}
	for name := range r.providers {
		seen[name] = true
	}
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Has reports whether a provider or factory is registered for name.
func (r *Registry) Has(name string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if _, ok := r.providers[name]; ok {
		return true
	}
	_, ok := r.factories[name]
	return ok
}

// Get returns a constructed provider, instantiating its factory lazily.
func (r *Registry) Get(name string) (Provider, error) {
	r.mu.Lock()
	if p, ok := r.providers[name]; ok {
		r.mu.Unlock()
		return p, nil
	}
	factory, ok := r.factories[name]
	deps := r.deps
	r.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("未注册的爬虫: %s", name)
	}
	p, err := factory(deps)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, fmt.Errorf("爬虫 %s 的工厂返回空实例", name)
	}
	r.mu.Lock()
	if existing, exists := r.providers[name]; exists {
		r.mu.Unlock()
		return existing, nil
	}
	r.providers[name] = p
	r.mu.Unlock()
	return p, nil
}

// Range visits every registered provider in sorted name order until fn returns
// false. Factory construction errors are returned.
func (r *Registry) Range(fn func(name string, p Provider) bool) error {
	for _, name := range r.Names() {
		provider, err := r.Get(name)
		if err != nil {
			return err
		}
		if !fn(name, provider) {
			break
		}
	}
	return nil
}

// BuiltInNamesFromDisk mirrors crawler_sources.built_in_paths for a directory.
func BuiltInNamesFromDisk(directory string) []string {
	paths := crawlerconfig.BuiltInPaths(directory)
	names := make([]string, 0, len(paths))
	for name := range paths {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
