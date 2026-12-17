package javranking

import (
	"time"

	"javsp-go/internal/discovery"
)

// Provider mirrors javranking.JavRankingProvider: the feed contract consumed
// by the shared RankingCache provider seam (discovery.RankingCache.
// RegisterProvider). It declares the four fixed boards (period "all") plus the
// DMM monthly source whose periods come from the published directory.
type Provider struct {
	// CachePath persists video ID -> {code, cover} for the awarded board
	// ("" keeps the resolved details in memory only).
	CachePath   string
	FetchMD     func(url string) (string, error)
	FetchDetail func(url string) (string, error)
	FetchPage   func(url string) (string, error)
	Catalog     *MonthlyCatalog
	// Sleep delays each awarded detail request; nil uses time.Sleep. Focused
	// tests inject a no-op to keep the 100 requests fast.
	Sleep func(time.Duration)
}

// ProviderConfig mirrors JavRankingProvider's constructor keyword arguments.
type ProviderConfig struct {
	CachePath   string
	FetchMD     func(url string) (string, error)
	FetchDetail func(url string) (string, error)
	FetchPage   func(url string) (string, error)
	MonthsPath  string
	MonthsFetch func(url string) (string, error)
	Clock       func() float64
	MonthsTTL   float64
	Sleep       func(time.Duration)
}

// NewProvider builds the provider with the Python defaults: markdown/HTML
// fetchers over the public site and an optional monthly catalog directory.
func NewProvider(cfg ProviderConfig) *Provider {
	provider := &Provider{
		CachePath:   cfg.CachePath,
		FetchMD:     cfg.FetchMD,
		FetchDetail: cfg.FetchDetail,
		FetchPage:   cfg.FetchPage,
		Sleep:       cfg.Sleep,
	}
	if provider.FetchMD == nil {
		provider.FetchMD = FetchMarkdown
	}
	if provider.FetchDetail == nil {
		provider.FetchDetail = FetchHTML
	}
	if provider.FetchPage == nil {
		provider.FetchPage = FetchHTML
	}
	ttl := cfg.MonthsTTL
	if ttl <= 0 {
		ttl = MonthsTTL
	}
	provider.Catalog = NewMonthlyCatalog(cfg.MonthsPath, cfg.MonthsFetch, cfg.Clock, ttl)
	return provider
}

// Sources mirrors JavRankingProvider.sources: the four boards followed by the
// monthly source (periods empty when no month is known).
func (p *Provider) Sources() []map[string]any {
	months := p.Catalog.Months(false)
	if months == nil {
		months = []string{}
	}
	out := Sources()
	defaultPeriod := ""
	if len(months) > 0 {
		defaultPeriod = months[0]
	}
	out = append(out, map[string]any{
		"id":             MonthlySource,
		"name":           MonthlyName,
		"periods":        months,
		"default_period": defaultPeriod,
	})
	return out
}

// URL mirrors JavRankingProvider.url: the board page URL (not the .md URL).
func (p *Provider) URL(source, period string) string {
	if source == MonthlySource {
		if MonthPeriod(period) == "" {
			return ""
		}
		board, err := MonthlyBoard(period)
		if err != nil {
			return ""
		}
		return BoardPageURL(board)
	}
	board, ok := BoardByID[source]
	if !ok {
		return ""
	}
	return BoardPageURL(board)
}

// Fetch mirrors JavRankingProvider.fetch: JavRanking errors surface as
// discovery.SourceError (the shared ranking cache contract).
func (p *Provider) Fetch(source, period string) (any, error) {
	items, err := p.fetch(source, period)
	if err != nil {
		if IsError(err) {
			return nil, discovery.NewSourceError(err.Error(), 0, "")
		}
		return nil, err
	}
	return items, nil
}

func (p *Provider) fetch(source, period string) ([]map[string]any, error) {
	if source == MonthlySource {
		if !containsString(p.Catalog.Months(false), period) {
			return nil, javError("DMM 月度榜单没有该月份")
		}
		return p.fetchItems(source, period)
	}
	return p.fetchItems(source, Period)
}

func (p *Provider) fetchItems(source, period string) ([]map[string]any, error) {
	if source == MonthlySource {
		board, err := MonthlyBoard(period)
		if err != nil {
			return nil, err
		}
		minimum := MonthlyMinItems
		return FetchBoard(board, p.FetchMD, &minimum, p.FetchPage)
	}
	board, ok := BoardByID[source]
	if !ok {
		return nil, javError("未知或未启用的榜单来源")
	}
	if board.List == "awarded" {
		sleep := p.Sleep
		if sleep == nil {
			sleep = time.Sleep
		}
		return FetchAwardedItems(p.FetchMD, p.FetchDetail, p.CachePath, sleep)
	}
	return FetchBoard(board, p.FetchMD, nil, p.FetchPage)
}

func containsString(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}

var _ discovery.RankingProvider = (*Provider)(nil)
