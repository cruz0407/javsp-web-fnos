package wire

import (
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/discovery"
	"javsp-go/internal/httpsrv"
)

// discoverySource adapts A4's RankingCache onto httpsrv.DiscoverySource
// (GET /api/discovery, /api/discovery/sources, /api/discovery/rankings,
// /api/discovery/rankings/first-page).
type discoverySource struct {
	app *App
}

// Sources mirrors discovery_api.list_sources: the frozen source table plus any
// provider feed registered on the A4 RankingCache (discovery.RegisterProvider).
// No provider is registered yet: the javranking markdown/HTML parser is still
// a gap, so only the built-in sources are listed today.
func (d *discoverySource) Sources() (*httpsrv.OrderedMap, *httpsrv.HTTPError) {
	infos := discovery.SourceInfos
	if d.app.Rankings != nil {
		infos = d.app.Rankings.Sources()
	}
	list := make([]any, 0, len(infos))
	for _, info := range infos {
		list = append(list, orderedDiscoveryMap(info))
	}
	return httpsrv.NewOrderedMap().Set("sources", list), nil
}

// Rankings mirrors discovery_api.ranking: chart read, challenge/verification
// payload enrichment, 422 selection errors and 502 source errors.
//
// A challenge fetch failure becomes a challenge chart (not a 502) with the
// verification entry attached; an admin refresh additionally runs the patient
// auto-verification (verif.MaybeAutoVerify) so the UC browser tries first while
// a browser failure keeps the ordinary challenge entry for manual retry.
func (d *discoverySource) Rankings(source string, period *string, refresh bool, user *httpsrv.User) (*httpsrv.OrderedMap, *httpsrv.HTTPError) {
	admin := user != nil && user.Role == "admin"
	chart, err := d.app.Rankings.Get(source, period, refresh)
	if err != nil {
		if challenge, ok := d.challengeChart(source, period, err); ok {
			challenge = d.app.Verif.Attach(challenge)
			if refresh && admin {
				challenge = d.app.Verif.MaybeAutoVerify(challenge)
			}
			return orderedDiscoveryMap(challenge), nil
		}
		return nil, discoveryHTTPError(err)
	}
	// A newer normal page wins over a verification session waiting on the same
	// (source, period) board.
	discovery.SupersedeVerifications(chart, d.app.Verif.Supersede)
	chart = d.app.Verif.Attach(d.markChart(chart))
	if refresh && admin {
		chart = d.app.Verif.MaybeAutoVerify(chart)
	}
	return orderedDiscoveryMap(chart), nil
}

// challengeChart builds the challenge chart discovery_api.ranking returns when
// the ranking fetch is blocked by an anti-bot challenge: only the challenge
// code (and only for a known ranking source) takes this branch, every other
// source error stays a 502.
func (d *discoverySource) challengeChart(source string, period *string, err error) (map[string]any, bool) {
	var sourceErr *discovery.SourceError
	if !errors.As(err, &sourceErr) || sourceErr.Code != "challenge" {
		return nil, false
	}
	if _, known := discovery.RankingSourcePeriods[source]; !known {
		return nil, false
	}
	resolved := ""
	if period != nil {
		resolved = *period
	}
	if resolved == "" {
		if periods := d.app.Rankings.SourcePeriods(source); len(periods) > 0 {
			resolved = periods[0]
		}
	}
	return map[string]any{
		"source": source, "period": resolved, "source_url": d.app.Rankings.ChartURL(source, resolved),
		"error": sourceErr.Error(), "error_code": "challenge", "stale": false,
		"fetched_at": nil, "failed_at": discovery.UtcTime(nowSeconds()),
		"items": []any{}, "is_complete": false,
	}, true
}

// FirstPage mirrors discovery_api.ranking_first_page: the stored first-page
// snapshot and complete board, both with owned markers.
func (d *discoverySource) FirstPage(source, period string) (*httpsrv.OrderedMap, *httpsrv.HTTPError) {
	snapshot := d.app.Rankings.FirstPage(source, period)
	complete := d.app.Rankings.Peek(source, period)
	return httpsrv.NewOrderedMap().
		Set("snapshot", d.markOptional(snapshot)).
		Set("complete", d.markOptional(complete)), nil
}

// Discover mirrors discovery_api.discover: local recents, active subscription
// releases, the ranking board and subscription errors.
func (d *discoverySource) Discover(source string, period *string, refresh bool, user *httpsrv.User) (*httpsrv.OrderedMap, *httpsrv.HTTPError) {
	owned := d.app.inventory()
	seen := map[string]bool{}
	section := func(items []map[string]any) []any {
		out := make([]any, 0, 12)
		for _, item := range items {
			code, _ := discovery.NormalizeCode(item["code"])
			if strings.TrimSpace(code) == "" || seen[code] {
				continue
			}
			seen[code] = true
			out = append(out, owned.mark(item))
			if len(out) == 12 {
				break
			}
		}
		return out
	}
	local := section(owned.recentItems())
	records, _, err := d.app.Subscriptions.Snapshot()
	if err != nil {
		return nil, httpsrv.ErrHTTP(http.StatusInternalServerError, "订阅数据读取失败："+err.Error())
	}
	activeReleases := []map[string]any{}
	subscriptionErrors := []any{}
	for _, row := range records {
		if paused, _ := row["paused"].(bool); paused {
			continue
		}
		if message, _ := row["last_error"].(string); strings.TrimSpace(message) != "" {
			name, _ := row["name"].(string)
			subscriptionErrors = append(subscriptionErrors, httpsrv.NewOrderedMap().Set("name", name).Set("error", message))
		}
		if items, ok := row["items"].([]any); ok {
			for _, item := range items {
				if entry, ok := item.(map[string]any); ok {
					activeReleases = append(activeReleases, entry)
				}
			}
		}
	}
	sort.SliceStable(activeReleases, func(i, j int) bool {
		left, right := releaseSortKey(activeReleases[i]), releaseSortKey(activeReleases[j])
		if left != right {
			return left > right
		}
		leftCode, _ := activeReleases[i]["code"].(string)
		rightCode, _ := activeReleases[j]["code"].(string)
		return leftCode > rightCode
	})
	releases := section(activeReleases)

	rankingBoard := func(chart map[string]any) *httpsrv.OrderedMap {
		items := []map[string]any{}
		if raw, ok := chart["items"].([]any); ok {
			for _, item := range raw {
				if entry, ok := item.(map[string]any); ok {
					items = append(items, entry)
				}
			}
		}
		marked := section(items)
		boardCopy := map[string]any{}
		for k, v := range chart {
			boardCopy[k] = v
		}
		boardCopy["items"] = marked
		return orderedDiscoveryMap(boardCopy)
	}

	chart, err := d.app.Rankings.Get(source, period, refresh)
	switch {
	case err != nil && discovery.IsSelectionError(err):
		return nil, discoveryHTTPError(err)
	case err != nil:
		resolved := ""
		if period != nil {
			resolved = *period
		}
		if resolved == "" {
			periods := d.app.Rankings.SourcePeriods(source)
			if len(periods) > 0 {
				resolved = periods[0]
			}
		}
		code := ""
		var sourceErr *discovery.SourceError
		if errors.As(err, &sourceErr) {
			code = sourceErr.Code
		}
		failed := map[string]any{
			"source": source, "period": resolved, "source_url": d.app.Rankings.ChartURL(source, resolved),
			"error": err.Error(), "error_code": code, "stale": false, "fetched_at": nil,
			"failed_at": discovery.UtcTime(nowSeconds()), "items": []any{},
		}
		// discovery_api.discover attaches the verification entry (for the
		// challenge code) but never starts the auto-verification.
		board := rankingBoard(d.app.Verif.Attach(failed))
		return httpsrv.NewOrderedMap().
			Set("local", local).
			Set("subscriptions", releases).
			Set("ranking", board).
			Set("subscription_errors", subscriptionErrors), nil
	default:
		discovery.SupersedeVerifications(chart, d.app.Verif.Supersede)
		board := rankingBoard(d.app.Verif.Attach(d.markChart(chart)))
		return httpsrv.NewOrderedMap().
			Set("local", local).
			Set("subscriptions", releases).
			Set("ranking", board).
			Set("subscription_errors", subscriptionErrors), nil
	}
}

// nowSeconds mirrors time.time() for the failed_at field.
func nowSeconds() float64 { return float64(time.Now().UnixNano()) / 1e9 }

// markChart attaches owned markers to every chart item.
func (d *discoverySource) markChart(chart map[string]any) map[string]any {
	if chart == nil {
		return nil
	}
	owned := d.app.inventory()
	marked := make(map[string]any, len(chart))
	for k, v := range chart {
		marked[k] = v
	}
	items := []any{}
	if raw, ok := chart["items"].([]any); ok {
		for _, item := range raw {
			if entry, ok := item.(map[string]any); ok {
				items = append(items, owned.mark(entry))
				continue
			}
			items = append(items, item)
		}
	}
	marked["items"] = items
	return marked
}

func (d *discoverySource) markOptional(chart map[string]any) any {
	if chart == nil {
		return nil
	}
	return orderedDiscoveryMap(d.markChart(chart))
}

// discoveryHTTPError maps discovery errors onto the FastAPI statuses/details
// used by discovery_api (422 selection, 502 source).
func discoveryHTTPError(err error) *httpsrv.HTTPError {
	if discovery.IsSelectionError(err) {
		return httpsrv.ErrHTTP(http.StatusUnprocessableEntity, err.Error())
	}
	return httpsrv.ErrHTTP(http.StatusBadGateway, err.Error())
}

// orderedDiscoveryMap converts an A4 payload map into an OrderedMap (sorted
// keys: A4 returns Go maps, whose insertion order is unrecoverable). Discovery
// responses carry no ETag contract, so key order is presentation-only.
func orderedDiscoveryMap(payload map[string]any) *httpsrv.OrderedMap {
	converted, _ := pyjson.ConvertToOrdered(payload).(*pyjson.OrderedMap)
	if converted == nil {
		return httpsrv.NewOrderedMap()
	}
	return converted
}

func releaseSortKey(item map[string]any) string {
	if value, ok := item["released_at"]; ok && value != nil {
		return strings.TrimSpace(strings.Trim(strings.ReplaceAll(strings.TrimSpace(toString(value)), "\"", ""), "'"))
	}
	return ""
}

func toString(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return strings.TrimSpace(pyjson.DumpString(v))
}

// ---------------------------------------------------------------------------
// Owned inventory (discovery.Inventory parity, simplified)
// ---------------------------------------------------------------------------

// inventoryEntry maps a normalized film code to its catalog film id.
type inventoryEntry struct {
	filmID string
	cover  string
}

type inventory struct {
	entries map[string]inventoryEntry
	recent  []map[string]any
}

// mark mirrors discovery.Inventory.mark: owned/cover/backdrop/film_id flags.
func (inv *inventory) mark(item map[string]any) map[string]any {
	out := make(map[string]any, len(item)+6)
	for k, v := range item {
		out[k] = v
	}
	code, _ := discovery.NormalizeCode(item["code"])
	entry, owned := inv.entries[code]
	sourceCover, _ := item["cover"].(string)
	cover := sourceCover
	if owned && entry.cover != "" {
		cover = entry.cover
	}
	backdrop := ""
	filmID := ""
	if owned {
		filmID = entry.filmID
		backdrop = "/api/tasks/" + filmID + "/backdrop"
	}
	out["cover"] = cover
	out["source_cover"] = sourceCover
	out["source_fanart"] = wideCoverSource(sourceCover)
	out["backdrop"] = backdrop
	out["film_id"] = filmID
	out["owned"] = owned
	return out
}

// recentItems returns the local recent entries (most recent first).
func (inv *inventory) recentItems() []map[string]any { return inv.recent }

// wideCoverSource mirrors discovery_api.wide_cover_source: the derivable wide
// sibling of a source poster URL, or "" when there is none.
func wideCoverSource(source string) string {
	value := strings.TrimSpace(source)
	if value == "" {
		return ""
	}
	base := value
	for _, suffix := range []string{".webp", ".jpg", ".jpeg", ".png"} {
		if strings.HasSuffix(strings.ToLower(base), suffix) {
			return base[:len(base)-len(suffix)] + "_fanart" + suffix
		}
	}
	return ""
}

// inventory builds the owned identifier index from the A2 catalog.
func (a *App) inventory() *inventory {
	inv := &inventory{entries: map[string]inventoryEntry{}, recent: []map[string]any{}}
	items, err := (&librarySources{app: a}).Catalog()
	if err != nil {
		return inv
	}
	// Most recent first, like discovery.Inventory (created_at, id descending).
	sort.SliceStable(items, func(i, j int) bool {
		leftCreated, rightCreated := items[i].String("created_at"), items[j].String("created_at")
		if leftCreated != rightCreated {
			return leftCreated > rightCreated
		}
		return items[i].String("id") > items[j].String("id")
	})
	for _, item := range items {
		metadata := metadataOf(item)
		if metadata == nil {
			continue
		}
		code, ok := discovery.NormalizeCode(metadataValue(metadata, "dvdid"))
		if !ok || code == "" {
			continue
		}
		filmID := item.String("id")
		if filmID == "" {
			continue
		}
		if _, exists := inv.entries[code]; exists {
			continue
		}
		cover := ""
		if httpsrv.Truthy(metadataValue(item, "cover_count")) {
			cover = "/api/tasks/" + filmID + "/cover/0?thumbnail=true"
		}
		inv.entries[code] = inventoryEntry{filmID: filmID, cover: cover}
		title := ""
		if value := metadataValue(metadata, "title"); value != nil {
			title, _ = value.(string)
		}
		if strings.TrimSpace(title) == "" {
			title = item.String("title")
		}
		if strings.TrimSpace(title) == "" {
			title = code
		}
		inv.recent = append(inv.recent, inv.mark(map[string]any{
			"code": code, "title": title, "cover": cover, "source": "local",
			"added_at": item.String("created_at"),
		}))
	}
	return inv
}

func metadataValue(m *httpsrv.OrderedMap, key string) any {
	if m == nil {
		return nil
	}
	value, _ := m.Get(key)
	return value
}

// ownedIdentifiers satisfies sidecar.ExtensionAPI.Owned: the canonical
// identifiers the library owns (normalized film codes).
func (a *App) ownedIdentifiers() ([]string, error) {
	items, err := (&librarySources{app: a}).Catalog()
	if err != nil {
		return nil, err
	}
	return ownedIdentifiersFromCatalog(items), nil
}

// subscriptionCatalog satisfies discovery.SubscriptionCatalog. Resolving film
// and actor feeds needs the JavDB WebCatalog scraper, which is not ported yet;
// subscription rows are stored/listed but refreshes record a clear error.
type subscriptionCatalog struct{}

func (subscriptionCatalog) Actor(value string) ([]map[string]any, error) {
	return nil, errors.New("订阅刷新需要 JavDB 在线目录（WebCatalog 尚未移植到 Go 版本）")
}

func (subscriptionCatalog) Film(value string) ([]map[string]any, error) {
	return nil, errors.New("订阅刷新需要 JavDB 在线目录（WebCatalog 尚未移植到 Go 版本）")
}

// ensure discoverySource satisfies the httpsrv contract at compile time.
var _ httpsrv.DiscoverySource = (*discoverySource)(nil)
