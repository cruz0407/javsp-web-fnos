package discovery

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/sidecar"
)

// RankingProvider mirrors discovery.RankingProvider for extra built-in feeds.
type RankingProvider interface {
	Sources() []map[string]any
	Fetch(source, period string) (any, error)
	URL(source, period string) string
}

type rankingFailure struct {
	at    float64
	error string
	code  string
}

// Closing done publishes the result to overlapping readers. A zero
// written generation means the waiter must retry the normal selection loop.
type rankingFlight struct {
	done                    chan struct{}
	forced                  bool
	url                     string
	base, snapshot, written int
	timestamp               float64
}

func (f *rankingFlight) matches(entry map[string]any, pair [2]string, generation, snapshot int, stamp *float64) bool {
	if f == nil || f.written == 0 || f.written != generation || f.snapshot != snapshot {
		return false
	}
	return stamp != nil && *stamp == f.timestamp && entry["source"] == pair[0] && entry["period"] == pair[1] && entry["url"] == f.url && entry["is_complete"] == true
}

// RankingCache mirrors discovery.RankingCache with store vs store_first_page
// and _supersede_verifications semantics (risk #11).
type RankingCache struct {
	Path        string
	Fetch       func(string) (string, error)
	FetchMore   func(string) (string, error)
	Clock       func() float64
	TTL         float64
	fileLock    sync.Mutex
	stateMu     sync.Mutex // shared maps and whole-file read/modify/write; never held for Fetch
	failures    map[[2]string]rankingFailure
	inflight    map[[2]string]*rankingFlight
	generations map[string]int
	providerMu  sync.Mutex
	providers   []RankingProvider
}

func NewRankingCache(path string, fetch func(string) (string, error)) *RankingCache {
	return &RankingCache{
		Path: path, Fetch: fetch, Clock: func() float64 { return float64(time.Now().UnixNano()) / 1e9 },
		TTL: RankingTTLSeconds, failures: map[[2]string]rankingFailure{},
		inflight: map[[2]string]*rankingFlight{}, generations: map[string]int{},
	}
}

func (c *RankingCache) now() float64 {
	if c.Clock != nil {
		return c.Clock()
	}
	return float64(time.Now().UnixNano()) / 1e9
}

func (c *RankingCache) ttl() float64 {
	if c.TTL <= 0 {
		return RankingTTLSeconds
	}
	return c.TTL
}

func (c *RankingCache) provided(source string) (RankingProvider, map[string]any) {
	if _, ok := RankingSourcePeriods[source]; ok {
		return nil, nil
	}
	c.providerMu.Lock()
	providers := append([]RankingProvider(nil), c.providers...)
	c.providerMu.Unlock()
	for _, provider := range providers {
		for _, item := range provider.Sources() {
			if fmt.Sprint(item["id"]) == source {
				return provider, item
			}
		}
	}
	return nil, nil
}

// RegisterProvider appends an extra ranking feed (javranking boards, plugin
// boards). Its sources then join SourcePeriods/Get/ChartURL and the
// /api/discovery/sources list, mirroring discovery.RankingCache(providers=...)
// in discovery_api. Registration is intended for process wiring before the
// first request; it is safe to call concurrently with reads.
func (c *RankingCache) RegisterProvider(provider RankingProvider) {
	if provider == nil {
		return
	}
	c.providerMu.Lock()
	c.providers = append(c.providers, provider)
	c.providerMu.Unlock()
}

// Sources mirrors discovery.RankingCache.sources: the frozen SOURCES list plus
// every registered provider's declared sources, deduplicated by id.
func (c *RankingCache) Sources() []map[string]any {
	out := make([]map[string]any, 0, len(SourceInfos))
	seen := map[string]bool{}
	for _, info := range SourceInfos {
		out = append(out, info)
		seen[fmt.Sprint(info["id"])] = true
	}
	c.providerMu.Lock()
	providers := append([]RankingProvider(nil), c.providers...)
	c.providerMu.Unlock()
	for _, provider := range providers {
		for _, item := range provider.Sources() {
			id := fmt.Sprint(item["id"])
			if id == "" || id == "<nil>" || seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, item)
		}
	}
	return out
}

// SourcePeriods returns provider-declared periods or built-in periods.
func (c *RankingCache) SourcePeriods(source string) []string {
	if _, declared := c.provided(source); declared != nil {
		periods := []string{}
		switch p := declared["periods"].(type) {
		case []string:
			periods = append(periods, p...)
		case []any:
			for _, v := range p {
				periods = append(periods, fmt.Sprint(v))
			}
		}
		return periods
	}
	return SourcePeriods(source)
}

// ChartURL returns the ranking URL for a source/period.
func (c *RankingCache) ChartURL(source, period string) string {
	provider, _ := c.provided(source)
	if provider != nil {
		return provider.URL(source, period)
	}
	return RankingPageURL(source, period, 1)
}

func firstPageKey(source, period string) string {
	return source + ":" + period + ":first_page"
}

func cacheKey(source, period string) string {
	return source + ":" + period
}

func asMap(value any) map[string]any {
	if m, ok := value.(map[string]any); ok {
		return m
	}
	return nil
}

func numberValue(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return v, true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case json.Number:
		f, err := v.Float64()
		return f, err == nil
	case pyjson.Number:
		f, err := strconv.ParseFloat(string(v), 64)
		return f, err == nil
	}
	return 0, false
}

func (c *RankingCache) readStoredLocked() map[string]any {
	value := sidecar.ReadJSONFile(c.Path, map[string]any{})
	if m, ok := value.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

func (c *RankingCache) readStored() map[string]any {
	c.fileLock.Lock()
	defer c.fileLock.Unlock()
	return c.readStoredLocked()
}

func (c *RankingCache) writeStoredLocked(stored map[string]any) error {
	c.fileLock.Lock()
	defer c.fileLock.Unlock()
	payload, err := json.MarshalIndent(stored, "", "  ")
	if err != nil {
		return err
	}
	return sidecar.WriteFileAtomic(c.Path, payload, 0o644)
}

func (c *RankingCache) put(key string, entry map[string]any) bool {
	stored := c.readStored()
	stored[key] = entry
	err := c.writeStoredLocked(stored)
	c.generations[key]++
	return err == nil
}

// Get mirrors RankingCache.get. refresh bypasses TTL/throttle but still merges
// newer concurrent writes.
func (c *RankingCache) Get(source string, period *string, refresh bool) (map[string]any, error) {
	provider, declared := c.provided(source)
	var periods []string
	resolvedPeriod := ""
	if declared != nil {
		periods = c.SourcePeriods(source)
		if len(periods) == 0 {
			return nil, selectionErr("榜单来源没有可用周期")
		}
		if period == nil {
			if def, ok := declared["default_period"].(string); ok && def != "" {
				resolvedPeriod = def
			} else {
				resolvedPeriod = periods[0]
			}
		} else {
			resolvedPeriod = *period
		}
		if !containsString(periods, resolvedPeriod) {
			return nil, selectionErr("不支持的榜单周期")
		}
	} else if _, ok := RankingSourcePeriods[source]; ok {
		periods = RankingSourcePeriods[source]
		if period == nil {
			resolvedPeriod = periods[0]
		} else {
			resolvedPeriod = *period
		}
		if !containsString(periods, resolvedPeriod) {
			return nil, selectionErr("不支持的榜单周期")
		}
	} else {
		return nil, selectionErr("未知或未启用的榜单来源")
	}
	keyPair := [2]string{source, resolvedPeriod}
	key := cacheKey(source, resolvedPeriod)
	url := c.ChartURL(source, resolvedPeriod)
	lock := &c.stateMu
	paged := PagedSources[source]
	var generation, snapshotGeneration int
	var baseTimestamp *float64
	var ownedWait, joined *rankingFlight

	for {
		lock.Lock()
		stored := c.readStored()
		entry := asMap(stored[key])
		var snapshot map[string]any
		if paged {
			snapshot = asMap(stored[firstPageKey(source, resolvedPeriod)])
		}
		generation = c.generations[key]
		snapshotGeneration = c.generations[firstPageKey(source, resolvedPeriod)]
		baseTimestamp = nil
		if entry != nil {
			if ts, ok := numberValue(entry["timestamp"]); ok {
				baseTimestamp = &ts
			}
		}
		now := c.now()
		failure, hasFailure := c.failures[keyPair]
		errMsg, code := "", ""
		if entry != nil {
			errMsg, _ = entry["error"].(string)
			code, _ = entry["error_code"].(string)
		}
		// Re-read the committed board instead of sharing a mutable response.
		if !hasFailure && errMsg == "" && code == "" && joined.matches(entry, keyPair, generation, snapshotGeneration, baseTimestamp) {
			view := c.view(source, resolvedPeriod, url, entry, "", "")
			lock.Unlock()
			return view, nil
		}
		joined = nil
		if !refresh && hasFailure && now < failure.at+60 {
			errMsg, code = failure.error, failure.code
			if entry == nil {
				lock.Unlock()
				return nil, NewSourceError(errMsg, 0, code)
			}
			view := c.view(source, resolvedPeriod, url, entry, errMsg, code)
			lock.Unlock()
			return view, nil
		}
		if entry != nil && errMsg != "" {
			if lastAttempt, ok := numberValue(entry["last_attempt"]); ok && !refresh && now < lastAttempt+60 {
				view := c.view(source, resolvedPeriod, url, entry, errMsg, code)
				lock.Unlock()
				return view, nil
			}
		}
		if !refresh && entry != nil && errMsg == "" {
			if ts, ok := numberValue(entry["timestamp"]); ok && now < ts+c.ttl() {
				view := c.view(source, resolvedPeriod, url, entry, errMsg, code)
				lock.Unlock()
				return view, nil
			}
		}
		if !refresh && snapshot != nil {
			origin, _ := snapshot["import_origin"].(string)
			sErr, _ := snapshot["error"].(string)
			if origin == "verification" && sErr == "" {
				if ts, ok := numberValue(snapshot["timestamp"]); ok && now < ts+c.ttl() {
					if entry != nil {
						view := c.view(source, resolvedPeriod, url, entry, errMsg, code)
						lock.Unlock()
						return view, nil
					}
					snapURL, _ := snapshot["url"].(string)
					if snapURL == "" {
						snapURL = url
					}
					view := c.view(source, resolvedPeriod, snapURL, snapshot, "", "")
					lock.Unlock()
					return view, nil
				}
			}
		}
		waiting, exists := c.inflight[keyPair]
		if !exists {
			waiting = &rankingFlight{done: make(chan struct{}), forced: refresh, url: url, base: generation, snapshot: snapshotGeneration}
			c.inflight[keyPair] = waiting
			ownedWait = waiting
			lock.Unlock()
			break
		}
		lock.Unlock()
		select {
		case <-waiting.done:
			if refresh && waiting.forced && waiting.url == url && waiting.base == generation && waiting.snapshot == snapshotGeneration {
				joined = waiting
			}
		case <-time.After(30 * time.Second):
		}
	}

	newerWrite := func(includeSnapshot bool) (map[string]any, bool, map[string]any) {
		currentGeneration := c.generations[key]
		storedNow := c.readStored()
		current := asMap(storedNow[key])
		var latestSnapshot map[string]any
		if paged {
			latestSnapshot = asMap(storedNow[firstPageKey(source, resolvedPeriod)])
		}
		var currentTimestamp *float64
		if current != nil {
			if ts, ok := numberValue(current["timestamp"]); ok {
				currentTimestamp = &ts
			}
		}
		changed := currentGeneration != generation
		if currentTimestamp != nil && baseTimestamp != nil && *currentTimestamp > *baseTimestamp {
			changed = true
		}
		if !changed && current != nil && baseTimestamp == nil {
			changed = true
		}
		if includeSnapshot && paged && c.generations[firstPageKey(source, resolvedPeriod)] != snapshotGeneration {
			changed = true
		}
		return current, changed, latestSnapshot
	}

	defer func() {
		lock.Lock()
		delete(c.inflight, keyPair)
		if ownedWait != nil {
			close(ownedWait.done)
		}
		lock.Unlock()
	}()

	var items []map[string]any
	var fetchErr error
	if provider != nil {
		result, err := provider.Fetch(source, resolvedPeriod)
		if err != nil {
			fetchErr = err
		} else {
			items = providerItems(result, source)
			if len(items) == 0 {
				declaredName, _ := declared["name"].(string)
				if declaredName == "" {
					declaredName = source
				}
				fetchErr = NewSourceError(declaredName+" 未返回可识别的排行榜", 0, "not_indexed")
			}
		}
	} else {
		items, fetchErr = c.fetchRanking(source, resolvedPeriod)
	}

	if fetchErr != nil {
		lock.Lock()
		current, changed, latestSnapshot := newerWrite(true)
		if changed && current != nil {
			curURL, _ := current["url"].(string)
			if curURL == "" {
				curURL = url
			}
			curErr, _ := current["error"].(string)
			curCode, _ := current["error_code"].(string)
			view := c.view(source, resolvedPeriod, curURL, current, curErr, curCode)
			lock.Unlock()
			return view, nil
		}
		if changed && latestSnapshot != nil {
			if origin, _ := latestSnapshot["import_origin"].(string); origin == "verification" {
				if sErr, _ := latestSnapshot["error"].(string); sErr == "" {
					snapURL, _ := latestSnapshot["url"].(string)
					if snapURL == "" {
						snapURL = url
					}
					view := c.view(source, resolvedPeriod, snapURL, latestSnapshot, "", "")
					lock.Unlock()
					return view, nil
				}
			}
		}
		code := ""
		if srcErr := sourceErrorOf(fetchErr); srcErr != nil {
			code = srcErr.Code
		}
		errText := fetchErr.Error()
		c.failures[keyPair] = rankingFailure{at: c.now(), error: errText, code: code}
		if current == nil {
			lock.Unlock()
			if srcErr := sourceErrorOf(fetchErr); srcErr != nil {
				return nil, srcErr
			}
			return nil, NewSourceError(errText, 0, "")
		}
		updated := map[string]any{}
		for k, v := range current {
			updated[k] = v
		}
		updated["error"] = errText
		updated["error_code"] = code
		updated["last_attempt"] = c.now()
		c.put(key, updated)
		view := c.view(source, resolvedPeriod, url, updated, errText, code)
		lock.Unlock()
		return view, nil
	}

	lock.Lock()
	current, changed, _ := newerWrite(false)
	if changed && current != nil {
		curURL, _ := current["url"].(string)
		if curURL == "" {
			curURL = url
		}
		curErr, _ := current["error"].(string)
		curCode, _ := current["error_code"].(string)
		view := c.view(source, resolvedPeriod, curURL, current, curErr, curCode)
		lock.Unlock()
		return view, nil
	}
	entry := map[string]any{
		"timestamp": c.now(), "items": toAnySlice(items), "url": url,
		"source": source, "period": resolvedPeriod, "is_complete": true,
		"error": "", "error_code": "",
	}
	saved := c.put(key, entry)
	if saved && !changed && refresh && c.generations[firstPageKey(source, resolvedPeriod)] == snapshotGeneration {
		ownedWait.written = c.generations[key]
		ownedWait.timestamp = entry["timestamp"].(float64)
	}
	c.dropFirstPage(source, resolvedPeriod)
	delete(c.failures, keyPair)
	view := c.view(source, resolvedPeriod, url, entry, "", "")
	lock.Unlock()
	return view, nil
}

func toAnySlice(items []map[string]any) []any {
	out := make([]any, len(items))
	for i, item := range items {
		out[i] = item
	}
	return out
}

func itemsFromEntry(entry map[string]any) []any {
	if items, ok := entry["items"].([]any); ok {
		return items
	}
	if items, ok := entry["items"].([]map[string]any); ok {
		out := make([]any, len(items))
		for i, item := range items {
			out[i] = item
		}
		return out
	}
	return []any{}
}

func (c *RankingCache) view(source, period, url string, entry map[string]any, errMsg, errCode string) map[string]any {
	ts, _ := numberValue(entry["timestamp"])
	var failedAt any
	if errMsg != "" {
		if lastAttempt, ok := numberValue(entry["last_attempt"]); ok && lastAttempt != 0 {
			failedAt = UtcTime(lastAttempt)
		}
	}
	var importedAt any
	if imported, ok := numberValue(entry["imported_at"]); ok && imported != 0 {
		importedAt = UtcTime(imported)
	}
	var complete bool
	if v, ok := entry["is_complete"].(bool); ok {
		complete = v
	} else {
		origin, _ := entry["import_origin"].(string)
		complete = origin != "browser"
	}
	version := ""
	if s, ok := importedAt.(string); ok {
		version = s
	} else if ts != 0 {
		version = UtcTime(ts)
	}
	entryURL, _ := entry["url"].(string)
	if entryURL == "" {
		entryURL = url
	}
	items := itemsFromEntry(entry)
	totalItems := len(items)
	if v, ok := numberValue(entry["total_items"]); ok {
		totalItems = int(v)
	}
	importOrigin, _ := entry["import_origin"].(string)
	importScope, _ := entry["import_scope"].(string)
	operationID, _ := entry["operation_id"].(string)
	finalCode := errCode
	if finalCode == "" {
		finalCode, _ = entry["error_code"].(string)
	}
	fetchedAt := any(nil)
	if ts != 0 {
		fetchedAt = UtcTime(ts)
	}
	return map[string]any{
		"source": source, "period": period, "source_url": entryURL, "stale": errMsg != "",
		"fetched_at": fetchedAt, "failed_at": failedAt, "ttl_seconds": c.ttl(),
		"version": version, "operation_id": operationID, "imported_at": importedAt,
		"import_origin": importOrigin, "import_scope": importScope,
		"imported_page": entry["imported_page"], "imported_count": entry["imported_count"],
		"total_items": totalItems, "is_complete": complete, "error": errMsg,
		"error_code": finalCode, "items": items,
	}
}

func (c *RankingCache) validatedRows(source string, rows []map[string]any) ([]map[string]any, error) {
	if len(rows) == 0 {
		return nil, NewSourceError(SourceName(source)+" 未返回可识别的榜单", 0, "not_indexed")
	}
	seen := map[string]bool{}
	clean := []map[string]any{}
	for _, row := range rows {
		code, ok := NormalizeCode(row["code"])
		if !ok {
			continue
		}
		if declared, _ := row["source"].(string); declared != "" && declared != source {
			continue
		}
		if seen[code] {
			continue
		}
		seen[code] = true
		copied := map[string]any{}
		for k, v := range row {
			copied[k] = v
		}
		copied["code"] = code
		clean = append(clean, copied)
	}
	if len(clean) == 0 {
		return nil, NewSourceError("验证页面没有可识别的有效榜单条目，未写入缓存", 0, "not_indexed")
	}
	return clean, nil
}

// VerifiedPageRows mirrors RankingCache.verified_page_rows.
func (c *RankingCache) VerifiedPageRows(source, period, content, rawURL string, page int, allowEmpty bool) ([]map[string]any, error) {
	if _, ok := RankingSourcePeriods[source]; !ok {
		return nil, selectionErr("该来源不支持人工验证恢复")
	}
	if !containsString(c.SourcePeriods(source), period) {
		return nil, selectionErr("不支持的榜单周期")
	}
	if page < 1 {
		return nil, selectionErr("榜单页码无效")
	}
	if !VerifiedURLMatches(source, period, page, rawURL) {
		return nil, NewSourceError("验证页面与请求的来源、周期或页码不一致，未写入缓存", 0, "page")
	}
	rows, err := ParseRankingPage(source, period, content, page, allowEmpty)
	if err != nil {
		return nil, err
	}
	if len(rows) > 0 || !allowEmpty {
		return c.validatedRows(source, rows)
	}
	return []map[string]any{}, nil
}

// ImportVerified mirrors RankingCache.import_verified: paged boards store an
// independent first-page snapshot and never overwrite the complete board.
func (c *RankingCache) ImportVerified(source, period, content, rawURL string, page int, notBefore, pageReadAt *float64, operationID string) (map[string]any, error) {
	if page != 1 {
		return nil, NewSourceError("人工验证当前只支持榜单首页，后续页请稍后重试", 0, "page")
	}
	rows, err := c.VerifiedPageRows(source, period, content, rawURL, page, false)
	if err != nil {
		return nil, err
	}
	now := c.now()
	if pageReadAt == nil {
		pageReadAt = &now
	}
	entry := map[string]any{
		"timestamp": now, "items": toAnySlice(rows), "url": rawURL, "source": source,
		"period": period, "imported_at": now, "import_origin": "verification",
		"imported_page": page, "imported_count": len(rows), "total_items": len(rows),
		"error": "", "error_code": "",
	}
	if operationID != "" {
		entry["operation_id"] = operationID
	}
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	if notBefore != nil {
		if current := c.storedTimestampLocked(source, period); current != nil && *current > *notBefore {
			return c.storedViewLocked(source, period, rawURL), nil
		}
	}
	newerFailure := failureOutranksRead(c.storedFailure(source, period), pageReadAt)
	if PagedSources[source] {
		entry["import_scope"] = "first_page"
		entry["is_complete"] = false
		c.put(firstPageKey(source, period), entry)
		// Same-round failures (recorded before the browser read this page) are
		// superseded by the successful verified read; a failure from a newer
		// refresh round stays on the complete board.
		c.clearSupersededFailure(source, period, pageReadAt)
	} else {
		entry["import_scope"] = "full"
		entry["is_complete"] = true
		if newerFailure {
			// The verified board is real data, but a refresh that failed after
			// the browser read it belongs to a newer round: keep it visible.
			c.carryNewerFailure(entry, source, period)
		}
		c.put(cacheKey(source, period), entry)
		c.dropFirstPage(source, period)
	}
	if !newerFailure {
		delete(c.failures, [2]string{source, period})
	}
	errText, _ := entry["error"].(string)
	errCode, _ := entry["error_code"].(string)
	return c.view(source, period, rawURL, entry, errText, errCode), nil
}

// ImportVerifiedBoard mirrors RankingCache.import_verified_board.
func (c *RankingCache) ImportVerifiedBoard(source, period string, rows []map[string]any, rawURL, pageURL string, notBefore, pageReadAt *float64, operationID string) (map[string]any, error) {
	if _, ok := RankingSourcePeriods[source]; !ok {
		return nil, selectionErr("该来源不支持人工验证恢复")
	}
	if !containsString(c.SourcePeriods(source), period) {
		return nil, selectionErr("不支持的榜单周期")
	}
	if !VerifiedURLMatches(source, period, 1, rawURL) {
		return nil, NewSourceError("验证页面与请求的来源、周期或页码不一致，未写入缓存", 0, "page")
	}
	clean, err := c.validatedRows(source, rows)
	if err != nil {
		return nil, err
	}
	now := c.now()
	if pageReadAt == nil {
		pageReadAt = &now
	}
	entryURL := pageURL
	if entryURL == "" {
		entryURL = rawURL
	}
	entry := map[string]any{
		"timestamp": now, "items": toAnySlice(clean), "url": entryURL, "source": source,
		"period": period, "imported_at": now, "import_origin": "verification",
		"imported_page": 1, "import_scope": "full", "imported_count": len(clean),
		"total_items": len(clean), "is_complete": true, "error": "", "error_code": "",
	}
	if operationID != "" {
		entry["operation_id"] = operationID
	}
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	if notBefore != nil {
		if current := c.storedTimestampLocked(source, period); current != nil && *current > *notBefore {
			return c.storedViewLocked(source, period, rawURL), nil
		}
	}
	if failureOutranksRead(c.storedFailure(source, period), pageReadAt) {
		// A refresh failed after the browser read these pages: that round is
		// newer than this board, so the complete entry keeps its failure and
		// the verified rows stay available as the independent snapshot.
		entry["import_scope"] = "first_page"
		entry["is_complete"] = false
		c.put(firstPageKey(source, period), entry)
		return c.view(source, period, rawURL, entry, "", ""), nil
	}
	c.put(cacheKey(source, period), entry)
	c.dropFirstPage(source, period)
	delete(c.failures, [2]string{source, period})
	return c.view(source, period, rawURL, entry, "", ""), nil
}

func (c *RankingCache) storedTimestampLocked(source, period string) *float64 {
	entries := c.readStored()
	var stamps []float64
	for _, key := range []string{cacheKey(source, period), firstPageKey(source, period)} {
		if entry := asMap(entries[key]); entry != nil {
			if ts, ok := numberValue(entry["timestamp"]); ok {
				stamps = append(stamps, ts)
			}
		}
	}
	if len(stamps) == 0 {
		return nil
	}
	sort.Float64s(stamps)
	max := stamps[len(stamps)-1]
	return &max
}

// StoredTimestamp returns the newest complete/first-page timestamp without I/O.
func (c *RankingCache) StoredTimestamp(source, period string) *float64 {
	return c.storedTimestampLocked(source, period)
}

func (c *RankingCache) storedViewLocked(source, period, url string) map[string]any {
	entries := c.readStored()
	entry := asMap(entries[cacheKey(source, period)])
	if entry == nil {
		entry = asMap(entries[firstPageKey(source, period)])
	}
	if entry == nil {
		return nil
	}
	entryURL, _ := entry["url"].(string)
	if entryURL == "" {
		entryURL = url
	}
	errMsg, _ := entry["error"].(string)
	errCode, _ := entry["error_code"].(string)
	return c.view(source, period, entryURL, entry, errMsg, errCode)
}

// FirstPage mirrors RankingCache.first_page (browser first-page snapshot).
func (c *RankingCache) FirstPage(source, period string) map[string]any {
	if !containsString(c.SourcePeriods(source), period) {
		return nil
	}
	c.fileLock.Lock()
	defer c.fileLock.Unlock()
	entry := asMap(c.readStoredLocked()[firstPageKey(source, period)])
	if entry == nil {
		return nil
	}
	url, _ := entry["url"].(string)
	errMsg, _ := entry["error"].(string)
	return c.view(source, period, url, entry, errMsg, "")
}

// Peek mirrors RankingCache.peek (cached complete board, no fetch).
func (c *RankingCache) Peek(source, period string) map[string]any {
	if !containsString(c.SourcePeriods(source), period) {
		return nil
	}
	c.fileLock.Lock()
	defer c.fileLock.Unlock()
	entry := asMap(c.readStoredLocked()[cacheKey(source, period)])
	if entry == nil {
		return nil
	}
	url, _ := entry["url"].(string)
	errMsg, _ := entry["error"].(string)
	return c.view(source, period, url, entry, errMsg, "")
}

// ImportItems mirrors RankingCache.import_items (browser capture).
func (c *RankingCache) ImportItems(source, period string, items any, rawURL, importedBy, scope string, page int) (map[string]any, error) {
	if !containsString(c.SourcePeriods(source), period) {
		return nil, selectionErr("不支持的榜单周期")
	}
	if scope != "first_page" && scope != "full" {
		return nil, selectionErr("不支持的导入范围")
	}
	if scope == "first_page" && page != 1 {
		return nil, selectionErr("首页回传必须使用第 1 页")
	}
	rows := providerItems(items, source)
	if len(rows) == 0 {
		return nil, NewSourceError("导入榜单没有可识别的番号", 0, "")
	}
	now := c.now()
	entry := map[string]any{
		"timestamp": now, "items": toAnySlice(rows), "url": rawURL, "source": source,
		"period": period, "imported_at": now, "import_origin": "browser",
		"import_scope": scope, "imported_page": nil, "imported_count": len(rows),
		"total_items": len(rows), "is_complete": scope == "full",
	}
	if scope == "first_page" {
		entry["imported_page"] = 1
	}
	if importedBy != "" {
		entry["imported_by"] = importedBy
	}
	lock := &c.stateMu
	lock.Lock()
	defer lock.Unlock()
	if scope == "first_page" {
		c.put(firstPageKey(source, period), entry)
	} else {
		c.put(cacheKey(source, period), entry)
		c.dropFirstPage(source, period)
		delete(c.failures, [2]string{source, period})
	}
	return c.view(source, period, rawURL, entry, "", ""), nil
}

// storedFailure returns the complete board's recorded refresh failure (if any).
// Callers hold stateMu; the file lock guards the read.
func (c *RankingCache) storedFailure(source, period string) map[string]any {
	c.fileLock.Lock()
	defer c.fileLock.Unlock()
	entry := asMap(c.readStoredLocked()[cacheKey(source, period)])
	if entry == nil {
		return nil
	}
	errMsg, _ := entry["error"].(string)
	errCode, _ := entry["error_code"].(string)
	if errMsg == "" && errCode == "" {
		return nil
	}
	return entry
}

// failureOutranksRead reports whether the stored complete-board failure was
// recorded after the page the verified browser actually read. Such a failure
// belongs to a newer refresh round and must neither be cleared nor hidden by
// the older verified data.
func failureOutranksRead(entry map[string]any, pageReadAt *float64) bool {
	if entry == nil || pageReadAt == nil {
		return false
	}
	lastAttempt, ok := numberValue(entry["last_attempt"])
	return ok && lastAttempt > *pageReadAt
}

// carryNewerFailure copies a newer round's failure onto a restored entry.
func (c *RankingCache) carryNewerFailure(entry map[string]any, source, period string) {
	stored := c.storedFailure(source, period)
	if stored == nil {
		return
	}
	if errMsg, _ := stored["error"].(string); errMsg != "" {
		entry["error"] = errMsg
	}
	if errCode, _ := stored["error_code"].(string); errCode != "" {
		entry["error_code"] = errCode
	}
	if lastAttempt, ok := numberValue(stored["last_attempt"]); ok {
		entry["last_attempt"] = lastAttempt
	}
}

// clearSupersededFailure drops the refresh failure recorded on the complete
// board when that failure predates the verified page the browser read: the same
// verification round ended with a successful page, so a partial restore must
// not leave the complete board labelled with that round's old challenge state.
// A failure recorded after the browser read (a genuinely newer refresh round)
// is still current and stays.
func (c *RankingCache) clearSupersededFailure(source, period string, pageReadAt *float64) {
	key := cacheKey(source, period)
	c.fileLock.Lock()
	entry := asMap(c.readStoredLocked()[key])
	if entry == nil {
		c.fileLock.Unlock()
		return
	}
	errMsg, _ := entry["error"].(string)
	errCode, _ := entry["error_code"].(string)
	if errMsg == "" && errCode == "" {
		c.fileLock.Unlock()
		return
	}
	if failureOutranksRead(entry, pageReadAt) {
		c.fileLock.Unlock()
		return
	}
	updated := map[string]any{}
	for k, v := range entry {
		updated[k] = v
	}
	updated["error"] = ""
	updated["error_code"] = ""
	delete(updated, "last_attempt")
	c.fileLock.Unlock()
	c.put(key, updated)
}

func (c *RankingCache) dropFirstPage(source, period string) {
	key := firstPageKey(source, period)
	stored := c.readStored()
	if _, ok := stored[key]; ok {
		delete(stored, key)
		_ = c.writeStoredLocked(stored)
	}
}

func providerItems(raw any, source string) []map[string]any {
	rows := []map[string]any{}
	seen := map[string]bool{}
	position := 0
	var list []any
	switch v := raw.(type) {
	case []string:
		for _, s := range v {
			list = append(list, s)
		}
	case []map[string]any:
		for _, m := range v {
			list = append(list, m)
		}
	case []any:
		list = v
	}
	for _, value := range list {
		position++
		fields := map[string]any{}
		var code string
		var ok bool
		switch v := value.(type) {
		case string:
			code, ok = NormalizeCode(v)
		case map[string]any:
			fields = v
			code, ok = NormalizeCode(v["code"])
		default:
			continue
		}
		if !ok || seen[code] {
			continue
		}
		seen[code] = true
		rank := position
		if r, ok := numberValue(fields["rank"]); ok && r >= 1 {
			rank = int(r)
		}
		title, _ := fields["title"].(string)
		if title == "" {
			title = code
		}
		sourceURL, _ := fields["source_url"].(string)
		cover, _ := fields["cover"].(string)
		releasedAt, _ := fields["released_at"].(string)
		rows = append(rows, map[string]any{
			"code": code, "rank": rank, "title": title, "source": source,
			"source_url": sourceURL, "cover": cover, "released_at": releasedAt,
		})
	}
	return uniqueRows(rows)
}

// FetchRanking mirrors discovery.fetch_ranking (paged budgets and partial rules).
func (c *RankingCache) FetchRanking(source, period string) ([]map[string]any, error) {
	return c.fetchRanking(source, period)
}

func (c *RankingCache) fetchRanking(source, period string) ([]map[string]any, error) {
	fetch := c.Fetch
	if fetch == nil {
		return nil, NewSourceError("来源抓取不可用", 0, "offline")
	}
	switch source {
	case "javdb":
		content, err := fetch(RankingPageURL(source, period, 1))
		if err != nil {
			return nil, err
		}
		return ParseJavDB(content, true)
	case "fc2":
		content, err := fetch(RankingPageURL(source, period, 1))
		if err != nil {
			return nil, err
		}
		return ParseFC2(content)
	case "more_hot":
		moreFetch := c.FetchMore
		if moreFetch == nil {
			moreFetch = fetch
		}
		return c.pagedRanking(source, period, moreFetch, true, func(content string, offset int) []map[string]any {
			return ParseMoreHot(content, source, offset)
		})
	default:
		if _, ok := JavLibraryBoards[source]; ok {
			return c.pagedRanking(source, period, fetch, false, func(content string, offset int) []map[string]any {
				return ParseJavLibrary(content, source, offset)
			})
		}
	}
	return nil, selectionErr("未知或未启用的榜单来源")
}

func (c *RankingCache) pagedRanking(source, period string, fetch func(string) (string, error), allowPartial bool, parser func(string, int) []map[string]any) ([]map[string]any, error) {
	items := []map[string]any{}
	seen := map[string]bool{}
	pageSize := RankingPageSize[source]
	deadline := time.Now().Add(time.Duration(RankingBudgetSeconds * float64(time.Second)))
	for page := 1; page <= RankingMaxPages[source]; page++ {
		if page > 1 && time.Now().After(deadline) {
			if !allowPartial {
				return nil, NewSourceError("JavLibrary 分页抓取超时，保留上次完整榜单", 0, "")
			}
			break
		}
		content, err := fetch(RankingPageURL(source, period, page))
		if err != nil {
			if page == 1 || !allowPartial {
				return nil, err
			}
			break
		}
		rows := parser(content, (page-1)*pageSize)
		fresh := []map[string]any{}
		for _, row := range rows {
			code, _ := row["code"].(string)
			if !seen[code] {
				fresh = append(fresh, row)
			}
		}
		if len(fresh) == 0 {
			break
		}
		items = append(items, fresh...)
		for _, row := range fresh {
			code, _ := row["code"].(string)
			seen[code] = true
		}
	}
	items = uniqueRows(items)
	if len(items) == 0 {
		return nil, NewSourceError(SourceName(source)+" 未返回可识别的排行榜", 0, "")
	}
	if max, ok := RankingMaxItems[source]; ok && len(items) > max {
		items = items[:max]
	}
	return items, nil
}

// SupersedeHook is called when a fresh normal read wins over waiting manual
// verifications (discovery_api._supersede_verifications). Wiring supplies the
// verification registry callback; Go never changes verification semantics.
func SupersedeVerifications(chart map[string]any, cancel func(source, period string, fetched float64)) {
	if cancel == nil {
		return
	}
	source, _ := chart["source"].(string)
	period, _ := chart["period"].(string)
	if source == "" || period == "" {
		return
	}
	if stale, _ := chart["stale"].(bool); stale {
		return
	}
	if errText, _ := chart["error"].(string); errText != "" {
		return
	}
	fetchedText, _ := chart["fetched_at"].(string)
	if fetchedText == "" {
		return
	}
	// chart fetchers include the +00:00 suffix; Python fromisoformat accepts it.
	t, err := time.Parse(time.RFC3339, fetchedText)
	if err != nil {
		t, err = time.Parse("2006-01-02T15:04:05+00:00", fetchedText)
		if err != nil {
			return
		}
	}
	cancel(source, period, float64(t.Unix()))
}

var _ = os.Getenv
var _ = strings.TrimSpace
