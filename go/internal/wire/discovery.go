package wire

import (
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/discovery"
	"javsp-go/internal/httpsrv"
)

// discoverySource adapts A4's RankingCache onto httpsrv.DiscoverySource
// (GET /api/discovery, /api/discovery/sources, /api/discovery/rankings,
// /api/discovery/rankings/first-page). Payloads are emitted in the Python dict
// insertion order (D1): chart keys follow discovery._view, items carry the
// owned markers in Inventory.mark order.
type discoverySource struct {
	app *App
}

// sourceKeyOrder is the SOURCES dict order (id, name, periods, default_period).
var sourceKeyOrder = []string{"id", "name", "periods", "default_period"}

func orderedSourceInfo(info map[string]any) *httpsrv.OrderedMap {
	out := httpsrv.NewOrderedMap()
	for _, key := range sourceKeyOrder {
		if value, ok := info[key]; ok {
			out.Set(key, orderedValue(value))
		}
	}
	for _, key := range sortedKeys(info) {
		if !out.Has(key) {
			out.Set(key, orderedValue(info[key]))
		}
	}
	return out
}

// Sources mirrors discovery_api.list_sources: the frozen source table plus any
// provider feed registered on the A4 RankingCache (discovery.RegisterProvider).
func (d *discoverySource) Sources() (*httpsrv.OrderedMap, *httpsrv.HTTPError) {
	infos := discovery.SourceInfos
	if d.app.Rankings != nil {
		infos = d.app.Rankings.Sources()
	}
	list := make([]any, 0, len(infos))
	for _, info := range infos {
		list = append(list, orderedSourceInfo(info))
	}
	return httpsrv.NewOrderedMap().Set("sources", list), nil
}

// chartKeyOrder is discovery.RankingCache._view's dict order (items last).
var chartKeyOrder = []string{
	"source", "period", "source_url", "stale", "fetched_at", "failed_at",
	"ttl_seconds", "version", "operation_id", "imported_at", "import_origin",
	"import_scope", "imported_page", "imported_count", "total_items",
	"is_complete", "error", "error_code",
}

// challengeKeyOrder is the challenge chart dict order (is_complete follows items).
var challengeKeyOrder = []string{
	"source", "period", "source_url", "error", "error_code", "stale", "fetched_at", "failed_at",
}

// orderedChart projects a chart map onto the Python dict order: preItems keys,
// then the (marked) items, then postItems keys, then the verification entry,
// then any remaining keys sorted. section dedupes/caps items like discover.
func (d *discoverySource) orderedChart(chart map[string]any, preItems, postItems []string, section bool, seen map[string]bool) *httpsrv.OrderedMap {
	out := httpsrv.NewOrderedMap()
	for _, key := range preItems {
		if value, ok := chart[key]; ok {
			out.Set(key, orderedValue(value))
		}
	}
	owned := d.app.inventory()
	rawItems, _ := chart["items"].([]any)
	items := make([]any, 0, len(rawItems))
	for _, raw := range rawItems {
		item := asOrderedItem(raw)
		if item == nil {
			continue
		}
		if section {
			code, _ := discovery.NormalizeCode(item.String("code"))
			if strings.TrimSpace(code) == "" || seen[code] {
				continue
			}
			seen[code] = true
			items = append(items, owned.markOrdered(item))
			if len(items) == 12 {
				break
			}
			continue
		}
		items = append(items, owned.markOrdered(item))
	}
	out.Set("items", items)
	for _, key := range postItems {
		if value, ok := chart[key]; ok {
			out.Set(key, orderedValue(value))
		}
	}
	if value, ok := chart["verification"]; ok {
		out.Set("verification", orderedValue(value))
	}
	for _, key := range sortedKeys(chart) {
		if key == "items" || key == "verification" || out.Has(key) {
			continue
		}
		out.Set(key, orderedValue(chart[key]))
	}
	return out
}

// Rankings mirrors discovery_api.ranking: chart read, challenge/verification
// payload enrichment, 422 selection errors and 502 source errors.
func (d *discoverySource) Rankings(source string, period *string, refresh bool, user *httpsrv.User) (*httpsrv.OrderedMap, *httpsrv.HTTPError) {
	admin := user != nil && user.Role == "admin"
	chart, err := d.app.Rankings.Get(source, period, refresh)
	if err != nil {
		if challenge, ok := d.challengeChart(source, period, err); ok {
			challenge = d.app.Verif.Attach(challenge)
			if refresh && admin {
				challenge = d.app.Verif.MaybeAutoVerify(challenge)
			}
			return d.orderedChart(challenge, challengeKeyOrder, []string{"is_complete"}, false, nil), nil
		}
		return nil, discoveryHTTPError(err)
	}
	discovery.SupersedeVerifications(chart, d.app.Verif.Supersede)
	chart = d.app.Verif.Attach(chart)
	if refresh && admin {
		chart = d.app.Verif.MaybeAutoVerify(chart)
	}
	return d.orderedChart(chart, chartKeyOrder, nil, false, nil), nil
}

// challengeChart builds the challenge chart discovery_api.ranking returns when
// the ranking fetch is blocked by an anti-bot challenge.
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
	local := d.sectionOrdered(owned.recentItems(), owned, seen)
	records, order, _, err := d.app.Subscriptions.Snapshot()
	if err != nil {
		return nil, httpsrv.ErrHTTP(http.StatusInternalServerError, "订阅数据读取失败："+err.Error())
	}
	activeReleases := []*pyjson.OrderedMap{}
	subscriptionErrors := []any{}
	for _, id := range order {
		row := records[id]
		if paused, _ := row["paused"].(bool); paused {
			continue
		}
		if message, _ := row["last_error"].(string); strings.TrimSpace(message) != "" {
			name, _ := row["name"].(string)
			subscriptionErrors = append(subscriptionErrors, httpsrv.NewOrderedMap().Set("name", name).Set("error", message))
		}
		if items, ok := row["items"].([]any); ok {
			for _, raw := range items {
				if entry := asOrderedItem(raw); entry != nil {
					activeReleases = append(activeReleases, entry)
				}
			}
		}
	}
	discovery.SortOrderedItemsDesc(activeReleases)
	releases := d.sectionOrdered(activeReleases, owned, seen)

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
		board := d.orderedChart(d.app.Verif.Attach(failed), challengeKeyOrder, nil, true, seen)
		return httpsrv.NewOrderedMap().
			Set("local", local).
			Set("subscriptions", releases).
			Set("ranking", board).
			Set("subscription_errors", subscriptionErrors), nil
	default:
		discovery.SupersedeVerifications(chart, d.app.Verif.Supersede)
		board := d.orderedChart(d.app.Verif.Attach(chart), chartKeyOrder, nil, true, seen)
		return httpsrv.NewOrderedMap().
			Set("local", local).
			Set("subscriptions", releases).
			Set("ranking", board).
			Set("subscription_errors", subscriptionErrors), nil
	}
}

// sectionOrdered mirrors discover.section: mark, dedupe by normalized code and
// cap at 12, sharing the seen set across local/releases/ranking.
func (d *discoverySource) sectionOrdered(items []*pyjson.OrderedMap, owned *inventory, seen map[string]bool) []any {
	out := make([]any, 0, 12)
	for _, item := range items {
		code, _ := discovery.NormalizeCode(item.String("code"))
		if strings.TrimSpace(code) == "" || seen[code] {
			continue
		}
		seen[code] = true
		out = append(out, owned.markOrdered(item))
		if len(out) == 12 {
			break
		}
	}
	return out
}

// nowSeconds mirrors time.time() for the failed_at field.
func nowSeconds() float64 { return float64(time.Now().UnixNano()) / 1e9 }

func (d *discoverySource) markOptional(chart map[string]any) any {
	if chart == nil {
		return nil
	}
	return d.orderedChart(chart, chartKeyOrder, nil, false, nil)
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
// keys). Used by payloads without a frozen Python dict order; the discovery
// family uses the explicit ordered projections above instead.
func orderedDiscoveryMap(payload map[string]any) *httpsrv.OrderedMap {
	converted, _ := pyjson.ConvertToOrdered(payload).(*pyjson.OrderedMap)
	if converted == nil {
		return httpsrv.NewOrderedMap()
	}
	return converted
}

// asOrderedItem views a catalog item (ordered map or plain map) as ordered.
func asOrderedItem(raw any) *pyjson.OrderedMap {
	switch item := raw.(type) {
	case *pyjson.OrderedMap:
		return item
	case map[string]any:
		return discovery.OrderedCatalogItem(item)
	}
	return nil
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
// Owned inventory (discovery.Inventory parity)
// ---------------------------------------------------------------------------

// inventoryEntry maps a normalized film code to its catalog film id.
type inventoryEntry struct {
	filmID  string
	cover   string
	version string
}

// taskArtworkQuery matches the frontend artwork helper's fixed parameter order
// (v first, then the derivative selector) so discovery cards and film detail
// share the browser cache entry for the same artwork.
func taskArtworkQuery(version string) string {
	return "v=" + url.QueryEscape(version)
}

func taskCoverURL(filmID, version string) string {
	return "/api/tasks/" + filmID + "/cover/0?" + taskArtworkQuery(version) + "&thumbnail=true"
}

func taskBackdropURL(filmID, version string) string {
	return "/api/tasks/" + filmID + "/backdrop?" + taskArtworkQuery(version)
}

type inventory struct {
	entries map[string]inventoryEntry
	recent  []*pyjson.OrderedMap
}

// markOrdered mirrors discovery.Inventory.mark: {**item, cover, source_cover,
// source_fanart, backdrop, film_id, owned}, preserving the item key order.
func (inv *inventory) markOrdered(item *pyjson.OrderedMap) *pyjson.OrderedMap {
	out := item.Clone()
	code, _ := discovery.NormalizeCode(item.String("code"))
	entry, owned := inv.entries[code]
	sourceCover := item.String("cover")
	cover := sourceCover
	if owned && entry.cover != "" {
		cover = entry.cover
	}
	backdrop := ""
	filmID := ""
	if owned {
		filmID = entry.filmID
		backdrop = taskBackdropURL(filmID, entry.version)
	}
	out.Set("cover", cover)
	out.Set("source_cover", sourceCover)
	out.Set("source_fanart", wideCoverSource(sourceCover))
	out.Set("backdrop", backdrop)
	out.Set("film_id", filmID)
	out.Set("owned", owned)
	return out
}

// recentItems returns the local recent entries (most recent first).
func (inv *inventory) recentItems() []*pyjson.OrderedMap { return inv.recent }

// posterNameRE mirrors discovery._POSTER_NAME: only a portrait DMM/JavLibrary
// ``<id>ps.jpg`` source poster has a derivable wide sibling (``<id>pl.jpg``).
// A generic image URL (for example FC2's contents-thumbnail2 ``<id>.jpg``) has
// no derivable sibling; fabricating ``_fanart`` for it yields a URL the CDN
// answers with its 404 placeholder image.
var posterNameRE = regexp.MustCompile(`(?i)^(.+)ps\.jpg$`)

// wideCoverSource mirrors discovery.wide_cover_source exactly: the derivable
// wide sibling of a source poster URL, or "" when there is none.
func wideCoverSource(source string) string {
	if source == "" {
		return ""
	}
	parts, err := url.Parse(source)
	if err != nil || parts.Scheme != "https" || parts.User != nil {
		return ""
	}
	folder, name := "", parts.Path
	if i := strings.LastIndex(parts.Path, "/"); i >= 0 {
		folder, name = parts.Path[:i], parts.Path[i+1:]
	}
	match := posterNameRE.FindStringSubmatch(name)
	if match == nil {
		return ""
	}
	folderLast := folder
	if i := strings.LastIndex(folder, "/"); i >= 0 {
		folderLast = folder[i+1:]
	}
	base := name
	if i := strings.LastIndex(name, "."); i >= 0 {
		base = name[:i]
	}
	if strings.EqualFold(folderLast, base) {
		return ""
	}
	out := url.URL{
		Scheme: "https", Host: parts.Host, Path: folder + "/" + match[1] + "pl.jpg",
		RawQuery: parts.RawQuery, Fragment: parts.Fragment,
	}
	return out.String()
}

// inventory builds the owned identifier index from the A2 catalog.
func (a *App) inventory() *inventory {
	inv := &inventory{entries: map[string]inventoryEntry{}, recent: []*pyjson.OrderedMap{}}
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
		version := item.String("updated_at")
		if value, ok := item.Get("_artwork_version"); ok {
			version = toStringValue(value)
		} else if !httpsrv.Truthy(version) {
			version = item.String("finished_at")
		}
		cover := ""
		if httpsrv.Truthy(metadataValue(item, "cover_count")) {
			cover = taskCoverURL(filmID, version)
		}
		inv.entries[code] = inventoryEntry{filmID: filmID, cover: cover, version: version}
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
		recent := pyjson.NewOrderedMap().
			Set("code", code).
			Set("title", title).
			Set("cover", cover).
			Set("source", "local").
			Set("added_at", item.String("created_at"))
		inv.recent = append(inv.recent, inv.markOrdered(recent))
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

// ensure discoverySource satisfies the httpsrv contract at compile time.
var _ httpsrv.DiscoverySource = (*discoverySource)(nil)
