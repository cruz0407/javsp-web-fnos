// Package javranking ports javsp_web/javranking.py: the four public
// JavRanking Markdown boards (DMM weekly, weekly hottest, JavLibrary TOP250
// and the site-level awarded TOP100), the DMM monthly board discovered from
// the published directory and the configurable weekly sync.
//
// The provider implements discovery.RankingProvider so the boards join the
// shared A4 RankingCache through the exported RegisterProvider seam, and the
// package exposes RegisterRoutes for wiring (schedule GET/PUT, refresh POST
// and the retired Sakura plugin diagnostics route).
//
// Only numbers, titles and public cover URLs are read; organising,
// downloading and metadata completion stay in the existing task pipeline.
package javranking

import "regexp"

// Frozen constants from javsp_web/javranking.py.
const (
	Site          = "https://javranking.cc/zh-hans/"
	Base          = Site + "rankings/"
	IndexURL      = Base + "index.md"
	AwardedSlug   = "most-awarded-videos"
	TopCount      = 100
	Period        = "all"
	DefaultCron   = "20 4 * * 1"
	DetailWorkers = 6
	DetailDelay   = 0.35
	LimitBytes    = 2 * 1024 * 1024
	UserAgent     = "JavSP-Web-JavRanking/1.0"

	MonthlySource = "javranking_dmm_monthly"
	MonthlyList   = "dmm_monthly"
	MonthlyName   = "JavRanking · DMM 月度热销"
	MonthlyMin    = 80
	MonthsTTLSec  = 3600.0

	// RetiredDetail is the Sakura retirement message shared with /api/sakura/*
	// (verif).
	RetiredDetail = "Sakura 插件功能已下线"
)

// Mutable parity knobs. Python patches MIN_ITEMS / MONTHLY_MIN_ITEMS /
// DETAIL_DELAY in tests; keeping them as package variables preserves the
// same override points without changing production defaults.
var (
	// MonthsTTL is the directory listing TTL in seconds.
	MonthsTTL = MonthsTTLSec
	// MonthlyMinItems is the minimum accepted row count for the monthly board.
	MonthlyMinItems = MonthlyMin
	// DetailDelaySeconds mirrors DETAIL_DELAY (seconds between awarded detail
	// requests per worker).
	DetailDelaySeconds = DetailDelay
	// MinItems mirrors MIN_ITEMS keyed by board list id.
	MinItems = map[string]int{
		"dmm_weekly": 70,
		"weekly_hot": 200,
		"javlibrary": 200,
		"awarded":    TopCount,
	}
)

// Board mirrors one javranking.BOARDS entry.
type Board struct {
	List string
	// Source overrides the derived javranking_<list> id (monthly board).
	Source   string
	Slug     string
	Name     string
	Title    string
	MinItems int
}

// Boards preserves the upstream BOARDS order.
var Boards = []Board{
	{List: "dmm_weekly", Slug: "dmm-weekly", Name: "DMM 本周热销", Title: "JavRanking · DMM 本周热销", MinItems: 70},
	{List: "weekly_hot", Slug: "javranking-hottest-top250-weekly", Name: "JavRanking 本周热播", Title: "JavRanking · 本周热播", MinItems: 200},
	{List: "javlibrary", Slug: "javlibrary-top250", Name: "JavLibrary TOP250", Title: "JavRanking · JavLibrary TOP250", MinItems: 200},
	{List: "awarded", Slug: AwardedSlug, Name: "全站神作总榜 TOP 100", Title: "JavRanking · 神作 TOP100", MinItems: TopCount},
}

// BoardBySlug indexes the four fixed boards (monthly boards are dynamic).
var BoardBySlug = func() map[string]Board {
	out := make(map[string]Board, len(Boards))
	for _, board := range Boards {
		out[board.Slug] = board
	}
	return out
}()

// BoardByID indexes the four fixed boards by their ranking source id.
var BoardByID = func() map[string]Board {
	out := make(map[string]Board, len(Boards))
	for _, board := range Boards {
		out[SourceID(board)] = board
	}
	return out
}()

// SourceID mirrors javranking.source_id.
func SourceID(board Board) string {
	if board.Source != "" {
		return board.Source
	}
	return "javranking_" + board.List
}

// Sources mirrors javranking.SOURCES: the four fixed boards, each with the
// single "all" period. A fresh slice is returned on every call.
func Sources() []map[string]any {
	out := make([]map[string]any, 0, len(Boards))
	for _, board := range Boards {
		out = append(out, map[string]any{
			"id":             "javranking_" + board.List,
			"name":           board.Title,
			"periods":        []string{Period},
			"default_period": Period,
		})
	}
	return out
}

var (
	monthRE          = regexp.MustCompile(`^([0-9]{4})-([0-9]{2})$`)
	monthLinkRE      = regexp.MustCompile(`dmm-monthly-([0-9]{4})-([0-9]{2})\.md`)
	codeRE           = regexp.MustCompile(`^[A-Z0-9][A-Z0-9._+ -]{0,63}$`)
	awardedLinkRE    = regexp.MustCompile(`^- \[.+\]\(` + regexp.QuoteMeta(Site) + `videos/([0-9]{1,12})/\)\s*$`)
	videoLinkRE      = regexp.MustCompile(regexp.QuoteMeta(Site) + `videos/[0-9]{1,12}/`)
	videoIDRE        = regexp.MustCompile(`videos/([0-9]{1,12})/`)
	coverPathRE      = regexp.MustCompile(`^/video/cover/[0-9]{1,12}\.(?:webp|jpe?g|png)$`)
	jdbCoverPathRE   = regexp.MustCompile(`^/covers/[A-Za-z0-9._/-]+\.(?:webp|jpe?g|png)$`)
	filmsJSONRE      = regexp.MustCompile(`(?s)data-films-json>(.*?)</script>`)
	ldJSONRE         = regexp.MustCompile(`(?is)<script[^>]+type="application/ld\+json"[^>]*>(.*?)</script>`)
	tableSeparatorRE = regexp.MustCompile(`^\|[ \t\v\f\r\p{Zs}]*:?-+:?[ \t\v\f\r\p{Zs}]*\|`)
	coverHosts       = []string{"static.javranking.cc", "jdbstatic.com"}
)
