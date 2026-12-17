package javranking

import (
	"sort"
	"strconv"
	"sync"
	"time"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/tasks"
)

// MonthlyCatalog mirrors javranking.MonthlyCatalog: discover the published
// monthly boards without breaking cached periods. Fetch is optional: it is
// supplied by the application, while focused tests can keep the catalog
// offline. A successful listing is persisted so a blocked directory page still
// advertises every month that already has a cached board.
type MonthlyCatalog struct {
	Path  string
	Fetch func(url string) (string, error)
	Clock func() float64
	TTL   float64

	mu      sync.Mutex
	known   []string
	checked float64
	loaded  bool
}

// NewMonthlyCatalog builds the catalogue (path "" keeps it memory-only).
// A non-positive ttl falls back to the package MonthsTTL default.
func NewMonthlyCatalog(path string, fetch func(string) (string, error), clock func() float64, ttl float64) *MonthlyCatalog {
	return &MonthlyCatalog{Path: path, Fetch: fetch, Clock: clock, TTL: ttl}
}

func (c *MonthlyCatalog) now() float64 {
	if c.Clock != nil {
		return c.Clock()
	}
	return float64(time.Now().UnixNano()) / 1e9
}

func (c *MonthlyCatalog) ttl() float64 {
	if c.TTL > 0 {
		return c.TTL
	}
	return MonthsTTL
}

// saved mirrors MonthlyCatalog._saved: the persisted months list (newest
// first) and its success timestamp, or empty/0 for missing or malformed data.
func (c *MonthlyCatalog) saved() ([]string, float64) {
	if c.Path == "" {
		return nil, 0
	}
	raw, err := readOrderedJSON(c.Path)
	if err != nil {
		return nil, 0
	}
	root, ok := raw.(*pyjson.OrderedMap)
	if !ok {
		return nil, 0
	}
	rawMonths, ok := root.Get("months")
	if !ok {
		return nil, 0
	}
	list, ok := rawMonths.([]any)
	if !ok {
		return nil, 0
	}
	set := map[string]bool{}
	for _, value := range list {
		if period := MonthPeriod(value); period != "" {
			set[period] = true
		}
	}
	months := make([]string, 0, len(set))
	for period := range set {
		months = append(months, period)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(months)))
	checked := 0.0
	if rawTimestamp, ok := root.Get("timestamp"); ok {
		if number, ok := rawTimestamp.(pyjson.Number); ok {
			if parsed, err := strconv.ParseFloat(string(number), 64); err == nil {
				checked = parsed
			}
		}
	}
	return months, checked
}

// store mirrors MonthlyCatalog._store: persistence failures keep discovery in
// memory only (read-only data directory).
func (c *MonthlyCatalog) store(months []string, timestamp float64) {
	if c.Path == "" {
		return
	}
	list := make([]any, 0, len(months))
	for _, month := range months {
		list = append(list, month)
	}
	payload := pyjson.NewOrderedMap().Set("timestamp", timestamp).Set("months", list)
	_ = writeJSONFile(c.Path, payload)
}

// Months mirrors MonthlyCatalog.months(refresh=...).
func (c *MonthlyCatalog) Months(refresh bool) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.loaded {
		c.known, c.checked = c.saved()
		c.loaded = true
	}
	now := c.now()
	if c.Fetch == nil || (!refresh && now < c.checked+c.ttl()) {
		return copyMonths(c.known)
	}
	found, err := fetchMonthIndex(c.Fetch)
	if err != nil {
		// Do not retry a blocked directory on every ranking request.
		c.checked = now
		return copyMonths(c.known)
	}
	c.known = found
	c.checked = now
	c.store(found, now)
	return copyMonths(found)
}

func copyMonths(months []string) []string {
	if months == nil {
		return []string{}
	}
	return append([]string{}, months...)
}

// FetchMonthIndex mirrors javranking.fetch_month_index.
func FetchMonthIndex(fetch func(url string) (string, error)) ([]string, error) {
	if fetch == nil {
		fetch = FetchMarkdown
	}
	content, err := fetch(IndexURL)
	if err != nil {
		return nil, err
	}
	return ParseMonthIndex(content)
}

func fetchMonthIndex(fetch func(url string) (string, error)) ([]string, error) {
	return FetchMonthIndex(fetch)
}

// LatestMonth mirrors MonthlyCatalog.latest: prefer the current calendar
// month, else the newest published month.
func LatestMonth(months []string, today time.Time) string {
	if len(months) == 0 {
		return ""
	}
	if today.IsZero() {
		today = tasks.LocalNow()
	}
	current := today.Format("2006-01")
	for _, month := range months {
		if month == current {
			return current
		}
	}
	return months[0]
}

// Latest mirrors MonthlyCatalog.latest.
func (c *MonthlyCatalog) Latest(months []string, today time.Time) string {
	return LatestMonth(months, today)
}
