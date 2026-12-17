package mediaservers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/httpsrv"
)

const (
	filmCacheLimit    = 8
	filmWaitSeconds   = 65 * time.Second
	filmCacheSeconds  = 300 * time.Second
	filmFailureTTL    = 60 * time.Second
	playbackCacheTTL  = 60 * time.Second
	playbackMissTTL   = 15 * time.Second
	playbackCacheCap  = 512
	serverInfoSeconds = 300 * time.Second
)

type filmCacheValue struct {
	expires  time.Time
	records  []*httpsrv.OrderedMap
	failures []string
}

type filmFetch struct {
	done chan struct{}
}

func filmKey(server Server) string {
	return pyjson.DumpString([]any{server.ID, server.URL, server.APIKey, server.Libraries})
}

// movieIdentifierRe is the identifier pattern without lookarounds (RE2 does
// not support them); matchMovieIdentifier enforces the boundaries.
var movieIdentifierRe = regexp.MustCompile(`^([A-Za-z]{2,12})[-_ ]?([0-9]{2,8})`)

var fc2Re = regexp.MustCompile(`(?i)\bFC2[-_ ]*(?:PPV[-_ ]*)?([0-9]{4,9})\b`)

func isASCIIAlnum(value byte) bool {
	return (value >= 'a' && value <= 'z') || (value >= 'A' && value <= 'Z') || (value >= '0' && value <= '9')
}

func isASCIIDigit(value byte) bool {
	return value >= '0' && value <= '9'
}

// matchMovieIdentifier mirrors the `(?<![A-Za-z0-9])([A-Za-z]{2,12})[-_ ]?(\d{2,8})(?!\d)`
// search in media._movie_summary.
func matchMovieIdentifier(text string) (string, bool) {
	for i := 0; i < len(text); i++ {
		if i > 0 && isASCIIAlnum(text[i-1]) {
			continue
		}
		loc := movieIdentifierRe.FindStringSubmatchIndex(text[i:])
		if loc == nil || loc[0] != 0 {
			continue
		}
		end := i + loc[1]
		if end < len(text) && isASCIIDigit(text[end]) {
			continue
		}
		letters := text[i+loc[2] : i+loc[3]]
		digits := text[i+loc[4] : i+loc[5]]
		return strings.ToUpper(letters) + "-" + digits, true
	}
	return "", false
}

func pathFolder(value string) string {
	if index := strings.LastIndex(value, "/"); index >= 0 {
		return value[:index]
	}
	return value
}

func pathBase(value string) string {
	if index := strings.LastIndex(value, "/"); index >= 0 {
		return value[index+1:]
	}
	return value
}

func truncateRunes(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit])
}

// movieSummary mirrors media._movie_summary.
func movieSummary(server Server, library MediaLibrary, item map[string]any) *httpsrv.OrderedMap {
	path := strings.ReplaceAll(strOrEmpty(item["Path"]), "\\", "/")
	title := strOrEmpty(item["Name"])
	identifierText := ""
	if strings.Contains(path, "/") {
		parts := strings.Split(path, "/")
		identifierText = parts[len(parts)-1] + " " + title + " " + parts[len(parts)-2]
	} else {
		identifierText = path + " " + title
	}
	provider := jsonMap(item["ProviderIds"])
	dvdidValue := any(nil)
	if provider != nil {
		dvdidValue = provider["JavSPDVDID"]
	}
	identifier := strOrEmpty(dvdidValue)
	if identifier == "" {
		if matched, ok := matchMovieIdentifier(identifierText); ok {
			identifier = matched
		}
	}
	if match := fc2Re.FindStringSubmatch(identifierText); match != nil && !pyjson.Truthy(dvdidValue) {
		identifier = "FC2-" + match[1]
	}
	people := jsonList(item["People"])
	actress := make([]any, 0)
	directors := make([]string, 0)
	for _, entry := range people {
		person, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		personType := strOrEmpty(person["Type"])
		name := person["Name"]
		if !pyjson.Truthy(name) {
			continue
		}
		if personType == "Actor" {
			actress = append(actress, strValue(name))
		} else if personType == "Director" {
			directors = append(directors, strValue(name))
		}
	}
	studios := jsonList(item["Studios"])
	producers := make([]string, 0)
	for _, entry := range studios {
		studio, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		if name := studio["Name"]; pyjson.Truthy(name) {
			producers = append(producers, strValue(name))
		}
	}
	publisher := ""
	if provider != nil {
		publisher = strOrEmpty(provider["JavSPPublisher"])
	}
	publishText := strOrEmpty(firstTruthy(item["PremiereDate"], item["ProductionYear"]))

	metadata := httpsrv.NewOrderedMap().
		Set("dvdid", identifier).
		Set("title", title).
		Set("plot", strOrEmpty(item["Overview"])).
		Set("actress", actress).
		Set("director", strings.Join(directors, " / ")).
		Set("producer", strings.Join(producers, " / ")).
		Set("publisher", publisher).
		Set("series", strings.TrimSpace(strOrEmpty(item["SeriesName"]))).
		Set("publish_date", truncateRunes(publishText, 10))

	itemID := strValue(item["Id"])
	sum := sha256.Sum256([]byte(server.ID + ":" + itemID))
	key := hex.EncodeToString(sum[:])[:24]

	fileName := pathBase(path)
	if fileName == "" {
		fileName = title
	}
	coverCount := 0
	if imageTags := jsonMap(item["ImageTags"]); imageTags != nil && pyjson.Truthy(imageTags["Primary"]) {
		coverCount = 1
	}
	fanartCount := len(jsonList(item["BackdropImageTags"]))
	createdAt := strOrEmpty(item["DateCreated"])

	return httpsrv.NewOrderedMap().
		Set("id", "media-"+key).
		Set("name", title).
		Set("title", title).
		Set("file_name", fileName).
		Set("input_directory", path).
		Set("status", "succeeded").
		Set("source", "media").
		Set("task_type", "media").
		Set("created_at", createdAt).
		Set("added_at", createdAt).
		Set("updated_at", strOrEmpty(item["DateLastSaved"])).
		Set("preset_name", server.Name+" · "+library.Name).
		Set("cover_count", coverCount).
		Set("fanart_count", fanartCount).
		Set("log_entries", []any{}).
		Set("log_tail", []any{}).
		Set("media_reference", httpsrv.NewOrderedMap().
			Set("server_id", server.ID).
			Set("library_id", library.ID).
			Set("item_id", itemID)).
		Set("library_keys", []any{server.ID + ":" + library.ID}).
		Set("progress", httpsrv.NewOrderedMap().
			Set("metadata", metadata).
			Set("output", httpsrv.NewOrderedMap().Set("save_dir", pathFolder(path))).
			Set("images", httpsrv.NewOrderedMap()))
}

// fetchServerMovies mirrors media._fetch_server_movies. A nil records slice
// reports a failed read with the human-readable failure list.
func (s *Service) fetchServerMovies(ctx context.Context, server Server) ([]*httpsrv.OrderedMap, []string) {
	records := make([]*httpsrv.OrderedMap, 0)
	failures := make([]string, 0)
	selected := map[string]bool{}
	for _, id := range server.Libraries {
		selected[strValue(id)] = true
	}
	libraries, err := s.client.ListLibraries(ctx, server)
	if err != nil {
		failures = append(failures, serverDisplayName(server)+"："+ConnectionError(err))
		return nil, failures
	}
	for _, library := range libraries {
		if len(selected) > 0 && !selected[library.ID] {
			continue
		}
		offset := 0
		for {
			params := []QueryPair{
				{Key: "ParentId", Value: library.ID},
				{Key: "Recursive", Value: "true"},
				{Key: "IncludeItemTypes", Value: "Movie"},
				{Key: "Fields", Value: "Path,People,Studios,DateCreated,DateLastSaved,ProviderIds,Overview"},
				{Key: "StartIndex", Value: strconv.Itoa(offset)},
				{Key: "Limit", Value: "1000"},
				{Key: "EnableTotalRecordCount", Value: "true"},
			}
			data, _, err := s.client.Do(ctx, server, http.MethodGet, "/Items", params, fetchTimeout, nil, "")
			if err != nil {
				failures = append(failures, serverDisplayName(server)+"："+ConnectionError(err))
				return nil, failures
			}
			parsed, err := decodeJSON(data)
			if err != nil {
				failures = append(failures, serverDisplayName(server)+"："+ConnectionError(err))
				return nil, failures
			}
			root, ok := parsed.(map[string]any)
			if !ok {
				failures = append(failures, serverDisplayName(server)+"："+ConnectionError(err))
				return nil, failures
			}
			rawBatch := root["Items"]
			batch := jsonList(rawBatch)
			if rawBatch != nil && batch == nil {
				// Items is present but not a list: treat the read as failed.
				failures = append(failures, serverDisplayName(server)+"："+ConnectionError(nil))
				return nil, failures
			}
			for _, entry := range batch {
				item, ok := entry.(map[string]any)
				if !ok || !pyjson.Truthy(item["Id"]) {
					continue
				}
				records = append(records, movieSummary(server, library, item))
			}
			offset += len(batch)
			if len(batch) == 0 {
				break
			}
			if rawTotal, hasTotal := root["TotalRecordCount"]; hasTotal {
				if int64(offset) >= intValue(rawTotal) {
					break
				}
			} else if len(batch) < 1000 {
				break
			}
		}
	}
	return records, failures
}

func serverDisplayName(server Server) string {
	if server.Name == "" {
		return "媒体服务器"
	}
	return server.Name
}

func cloneRecords(records []*httpsrv.OrderedMap) []*httpsrv.OrderedMap {
	out := make([]*httpsrv.OrderedMap, len(records))
	copy(out, records)
	return out
}

func cloneStrings(values []string) []string {
	out := make([]string, len(values))
	copy(out, values)
	return out
}

// storeFilmRecords mirrors media._store_film_records.
func (s *Service) storeFilmRecords(key string, records []*httpsrv.OrderedMap, failures []string) {
	if records == nil {
		records = []*httpsrv.OrderedMap{}
	}
	if failures == nil {
		failures = []string{}
	}
	ttl := filmCacheSeconds
	if len(failures) > 0 {
		ttl = filmFailureTTL
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, existed := s.filmCache[key]
	s.filmCache[key] = filmCacheValue{expires: s.now().Add(ttl), records: records, failures: failures}
	if !existed {
		s.filmOrder = append(s.filmOrder, key)
	}
	for len(s.filmCache) > filmCacheLimit && len(s.filmOrder) > 0 {
		oldest := s.filmOrder[0]
		s.filmOrder = s.filmOrder[1:]
		delete(s.filmCache, oldest)
	}
	s.bumpRevisionLocked()
}

// filmRecords mirrors media._film_records: cached read per server with at most
// one refresh per configuration at a time.
func (s *Service) filmRecords(ctx context.Context, server Server, key string) ([]*httpsrv.OrderedMap, []string) {
	startedHere := false
	var previous *filmCacheValue
	var fetch *filmFetch
	s.mu.Lock()
	now := s.now()
	if cached, ok := s.filmCache[key]; ok && cached.expires.After(now) {
		records := cloneRecords(cached.records)
		failures := cloneStrings(cached.failures)
		s.mu.Unlock()
		return records, failures
	} else if ok {
		prev := cached
		previous = &prev
	}
	fetch = s.filmFetching[key]
	if fetch == nil {
		fetch = &filmFetch{done: make(chan struct{})}
		s.filmFetching[key] = fetch
		startedHere = true
	}
	s.mu.Unlock()

	if !startedHere {
		timer := time.NewTimer(filmWaitSeconds)
		select {
		case <-fetch.done:
		case <-timer.C:
		}
		timer.Stop()
		s.mu.Lock()
		if cached, ok := s.filmCache[key]; ok && cached.expires.After(s.now()) {
			records := cloneRecords(cached.records)
			failures := cloneStrings(cached.failures)
			s.mu.Unlock()
			return records, failures
		}
		if s.filmFetching[key] == fetch {
			delete(s.filmFetching, key)
		}
		s.mu.Unlock()
		return s.filmRecords(ctx, server, key)
	}

	records, failures := s.fetchServerMovies(ctx, server)
	var result []*httpsrv.OrderedMap
	if records == nil {
		if previous != nil {
			result = cloneRecords(previous.records)
		} else {
			result = []*httpsrv.OrderedMap{}
		}
		s.storeFilmRecords(key, result, failures)
	} else {
		result = records
		s.storeFilmRecords(key, records, failures)
	}
	s.mu.Lock()
	if s.filmFetching[key] == fetch {
		delete(s.filmFetching, key)
	}
	s.mu.Unlock()
	close(fetch.done)
	return result, failures
}

// MediaCatalog mirrors media.catalog_movies (httpsrv LibrarySources).
func (s *Service) MediaCatalog() ([]*httpsrv.OrderedMap, []string) {
	ctx := context.Background()
	movies := make([]*httpsrv.OrderedMap, 0)
	errorsList := make([]string, 0)
	for _, server := range s.store.ListMediaServers() {
		if server.URL == "" || server.APIKey == "" {
			continue
		}
		records, failures := s.filmRecords(ctx, server, filmKey(server))
		movies = append(movies, records...)
		errorsList = append(errorsList, failures...)
	}
	return movies, errorsList
}

// CatalogTask mirrors media.catalog_task: look up one media-* film by id.
func (s *Service) CatalogTask(taskID string) *httpsrv.OrderedMap {
	if !strings.HasPrefix(taskID, "media-") {
		return nil
	}
	type target struct {
		server Server
		key    string
	}
	targets := make([]target, 0)
	for _, server := range s.store.ListMediaServers() {
		if server.URL == "" || server.APIKey == "" {
			continue
		}
		targets = append(targets, target{server: server, key: filmKey(server)})
	}
	for _, entry := range targets {
		s.mu.Lock()
		cached, ok := s.filmCache[entry.key]
		if ok && cached.expires.After(s.now()) {
			for _, record := range cached.records {
				if record.String("id") == taskID {
					s.mu.Unlock()
					return record
				}
			}
		}
		s.mu.Unlock()
	}
	ctx := context.Background()
	for _, entry := range targets {
		records, _ := s.filmRecords(ctx, entry.server, entry.key)
		for _, record := range records {
			if record.String("id") == taskID {
				return record
			}
		}
	}
	return nil
}
