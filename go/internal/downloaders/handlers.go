package downloaders

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/httpsrv"
	"javsp-go/internal/tasks"
)

// maxBodyBytes matches the frozen JSON request reader limit (32 MiB).
const maxBodyBytes = 32 << 20

// GuardFunc wraps a handler with the frozen route auth level (wire's guard
// looks the method+path up in httpsrv.Routes()). The coordinator supplies it.
type GuardFunc func(method, path string, next http.Handler) http.Handler

// Deps are the collaborators of the downloader/qBittorrent surface. Only
// DataDir + Guard are required; the rest degrade like the Python code without
// that subsystem.
type Deps struct {
	DataDir   string
	VendorDir string
	// Guard applies the frozen auth level for the given method+path. When nil
	// every route answers 503 so an unwired app never exposes downloader
	// credentials without authentication.
	Guard GuardFunc
	// Data is the shared A2 single-writer store (default: NewDataStore(DataDir)).
	Data *tasks.DataStore
	// Store overrides the data/ store (tests).
	Store *Store
	// Cache overrides the download snapshot cache (tests).
	Cache *Cache
	// Now overrides the snapshot clock (tests).
	Now func() time.Time
	// UUID/ShortID override generated identifiers (tests).
	UUID    func() string
	ShortID func() string
}

// Service owns the downloader, downloads and qBittorrent handlers.
type Service struct {
	Deps
	store *Store
	cache *Cache
	now   func() time.Time
}

// New builds the service.
func New(deps Deps) *Service {
	store := deps.Store
	if store == nil {
		store = NewStore(deps.DataDir, deps.VendorDir, deps.Data)
	}
	if deps.UUID != nil {
		store.uuid = deps.UUID
	}
	if deps.ShortID != nil {
		store.shortID = deps.ShortID
	}
	cache := deps.Cache
	if cache == nil {
		cache = NewCache()
	}
	now := deps.Now
	if now == nil {
		now = time.Now
	}
	return &Service{Deps: deps, store: store, cache: cache, now: now}
}

// RegisterRoutes mounts the downloader/downloads/qbittorrent routes on mux.
func (s *Service) RegisterRoutes(mux *http.ServeMux) {
	if mux == nil {
		return
	}
	guard := s.Guard
	if guard == nil {
		guard = unwiredGuard
	}
	register := func(method, path string, handler http.Handler) {
		mux.Handle(method+" "+path, guard(method, path, handler))
	}
	// Downloader CRUD + test (admin).
	register("GET", "/api/downloaders", http.HandlerFunc(s.getDownloadersHandler))
	register("POST", "/api/downloaders", http.HandlerFunc(s.createDownloaderHandler))
	register("POST", "/api/downloaders/test", http.HandlerFunc(s.testDownloaderHandler))
	register("PUT", "/api/downloaders/{downloader_id}", http.HandlerFunc(s.updateDownloaderHandler))
	register("DELETE", "/api/downloaders/{downloader_id}", http.HandlerFunc(s.removeDownloaderHandler))
	register("POST", "/api/downloaders/{downloader_id}/test", http.HandlerFunc(s.testSavedDownloaderHandler))

	// qBittorrent primary settings (admin).
	register("GET", "/api/qbittorrent/settings", http.HandlerFunc(s.getQbittorrentSettingsHandler))
	register("PUT", "/api/qbittorrent/settings", http.HandlerFunc(s.updateQbittorrentSettingsHandler))
	register("POST", "/api/qbittorrent/test", http.HandlerFunc(s.testQbittorrentHandler))

	// Downloads: management settings, path check, snapshot list, delete (user/admin).
	register("GET", "/api/downloads", http.HandlerFunc(s.downloadsHandler))
	register("GET", "/api/downloads/settings", http.HandlerFunc(s.getDownloadSettingsHandler))
	register("PUT", "/api/downloads/settings", http.HandlerFunc(s.updateDownloadSettingsHandler))
	register("POST", "/api/downloads/auto-scrape/path-check", http.HandlerFunc(s.checkDownloadPathHandler))
	register("DELETE", "/api/downloads/{downloader_id}/{torrent_hash}", http.HandlerFunc(s.removeManagedDownloadHandler))
}

// RegisterRoutes is the package-level entry point named by PARTITION.md.
func RegisterRoutes(mux *http.ServeMux, deps Deps) *Service {
	service := New(deps)
	service.RegisterRoutes(mux)
	return service
}

// unwiredGuard denies every request: an app that did not wire the auth guard
// must never serve downloader settings (they contain passwords).
func unwiredGuard(method, path string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeDetail(w, http.StatusServiceUnavailable, "下载器管理路由尚未完成鉴权装配")
	})
}

// ---------------------------------------------------------------------------
// response helpers
// ---------------------------------------------------------------------------

func writeJSON(w http.ResponseWriter, status int, payload any) {
	httpsrv.WriteJSON(w, status, payload)
}

func writeDetail(w http.ResponseWriter, status int, detail string) {
	httpsrv.WriteHTTPError(w, httpsrv.ErrHTTP(status, detail))
}

func decodeBodyObject(r *http.Request) (map[string]any, error) {
	if r.Body == nil {
		return nil, errors.New("missing body")
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBodyBytes {
		return nil, errors.New("body too large")
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil, errors.New("missing body")
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	if out == nil {
		return nil, errors.New("not an object")
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// body validation (Pydantic shapes -> 422 on failure)
// ---------------------------------------------------------------------------

func runeLen(text string) int { return len([]rune(text)) }

// pydanticBool accepts the lax bool spellings pydantic v2 accepts.
func pydanticBool(value any) (bool, bool) {
	switch v := value.(type) {
	case bool:
		return v, true
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "true", "1", "yes", "on", "y", "t":
			return true, true
		case "false", "0", "no", "off", "n", "f":
			return false, true
		}
	case float64:
		if v == 1 {
			return true, true
		}
		if v == 0 {
			return false, true
		}
	case int:
		if v == 1 {
			return true, true
		}
		if v == 0 {
			return false, true
		}
	}
	return false, false
}

func numberValue(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case json.Number:
		f, err := v.Float64()
		if err != nil {
			return 0, false
		}
		return f, true
	case string:
		text := strings.TrimSpace(v)
		if text == "" {
			return 0, false
		}
		f, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return 0, false
		}
		return f, true
	default:
		return 0, false
	}
}

func intValue(value any) (int64, bool) {
	f, ok := numberValue(value)
	if !ok || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	if f != math.Trunc(f) {
		return 0, false
	}
	return int64(f), true
}

type qbSettingsBody struct {
	URL      string
	Username string
	Password string
}

// parseQbSettingsBody validates QbittorrentSettingsBody.
func parseQbSettingsBody(body map[string]any) (qbSettingsBody, bool) {
	out := qbSettingsBody{}
	rawURL, ok := body["url"]
	if !ok || rawURL == nil {
		return out, false
	}
	urlText, isStr := rawURL.(string)
	if !isStr || runeLen(urlText) < 1 || runeLen(urlText) > 512 {
		return out, false
	}
	out.URL = urlText
	rawUser, ok := body["username"]
	if !ok || rawUser == nil {
		return out, false
	}
	userText, isStr := rawUser.(string)
	if !isStr || runeLen(userText) < 1 || runeLen(userText) > 128 {
		return out, false
	}
	out.Username = userText
	if rawPass, exists := body["password"]; exists && rawPass != nil {
		passText, isStr := rawPass.(string)
		if !isStr || runeLen(passText) > 256 {
			return out, false
		}
		out.Password = passText
	}
	return out, true
}

type downloaderBody struct {
	Name string
	qbSettingsBody
}

// parseDownloaderBody validates DownloaderBody (QbittorrentSettingsBody + name).
func parseDownloaderBody(body map[string]any) (downloaderBody, bool) {
	out := downloaderBody{}
	settings, ok := parseQbSettingsBody(body)
	if !ok {
		return out, false
	}
	rawName, ok := body["name"]
	if !ok || rawName == nil {
		return out, false
	}
	nameText, isStr := rawName.(string)
	if !isStr || runeLen(nameText) < 1 || runeLen(nameText) > 80 {
		return out, false
	}
	out.Name = nameText
	out.qbSettingsBody = settings
	return out, true
}

// qbSettingsFromBody mirrors server._qbittorrent_settings_from_body.
func qbSettingsFromBody(body qbSettingsBody, current Settings) Settings {
	password := current.Password
	if body.Password != "" {
		password = body.Password
	}
	return Settings{
		ID:       current.ID,
		Name:     current.Name,
		Type:     "qbittorrent",
		URL:      strings.TrimRight(strings.TrimSpace(body.URL), "/"),
		Username: strings.TrimSpace(body.Username),
		Password: password,
	}
}

// downloaderFromBody mirrors server._downloader_from_body.
func (s *Service) downloaderFromBody(body downloaderBody, current *Settings) Settings {
	base := Settings{}
	if current != nil {
		base = *current
	}
	id := base.ID
	if id == "" {
		id = s.store.uuid()
	}
	password := base.Password
	if body.Password != "" {
		password = body.Password
	}
	return Settings{
		ID:       id,
		Name:     strings.TrimSpace(body.Name),
		Type:     "qbittorrent",
		URL:      strings.TrimRight(strings.TrimSpace(body.URL), "/"),
		Username: strings.TrimSpace(body.Username),
		Password: password,
	}
}

// ---------------------------------------------------------------------------
// public payloads
// ---------------------------------------------------------------------------

func publicDownloader(downloader Settings) *httpsrv.OrderedMap {
	return httpsrv.NewOrderedMap().
		Set("id", downloader.ID).
		Set("name", downloader.Name).
		Set("type", "qbittorrent").
		Set("url", downloader.URL).
		Set("username", downloader.Username).
		Set("password_set", downloader.Password != "")
}

func publicQbittorrentSettings(settings map[string]any) *httpsrv.OrderedMap {
	urlValue := any("http://127.0.0.1:8080")
	if value, ok := settings["url"]; ok {
		urlValue = value
	}
	username := any("")
	if value, ok := settings["username"]; ok {
		username = value
	}
	return httpsrv.NewOrderedMap().
		Set("url", urlValue).
		Set("username", username).
		Set("password_set", pyjson.Truthy(settings["password"]))
}

func settingsMap(settings Settings) map[string]any {
	return map[string]any{
		"id":       settings.ID,
		"name":     settings.Name,
		"type":     settings.Type,
		"url":      settings.URL,
		"username": settings.Username,
		"password": settings.Password,
	}
}

func firstDownloader(list []Settings) *Settings {
	if len(list) == 0 {
		return nil
	}
	return &list[0]
}

func findDownloader(list []Settings, id string) (int, *Settings) {
	for index := range list {
		if list[index].ID == id {
			return index, &list[index]
		}
	}
	return -1, nil
}

// ---------------------------------------------------------------------------
// downloader handlers
// ---------------------------------------------------------------------------

func (s *Service) getDownloadersHandler(w http.ResponseWriter, r *http.Request) {
	downloaders := s.store.ListDownloaders()
	out := make([]any, 0, len(downloaders))
	for _, item := range downloaders {
		out = append(out, publicDownloader(item))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Service) createDownloaderHandler(w http.ResponseWriter, r *http.Request) {
	body, err := decodeBodyObject(r)
	if err != nil {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	parsed, ok := parseDownloaderBody(body)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	downloader := s.downloaderFromBody(parsed, nil)
	if _, err := TestConnection(downloader); err != nil {
		writeDetail(w, http.StatusBadRequest, err.Error())
		return
	}
	downloaders := s.store.ListDownloaders()
	downloaders = append(downloaders, downloader)
	if err := s.store.SaveDownloaders(downloaders); err != nil {
		writeDetail(w, http.StatusInternalServerError, "Internal Server Error")
		return
	}
	writeJSON(w, http.StatusOK, publicDownloader(downloader))
}

func (s *Service) updateDownloaderHandler(w http.ResponseWriter, r *http.Request) {
	downloaderID := r.PathValue("downloader_id")
	body, err := decodeBodyObject(r)
	if err != nil {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	parsed, ok := parseDownloaderBody(body)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	downloaders := s.store.ListDownloaders()
	index, current := findDownloader(downloaders, downloaderID)
	if current == nil {
		writeDetail(w, http.StatusNotFound, "下载器不存在")
		return
	}
	downloader := s.downloaderFromBody(parsed, current)
	if _, err := TestConnection(downloader); err != nil {
		writeDetail(w, http.StatusBadRequest, err.Error())
		return
	}
	downloaders[index] = downloader
	if err := s.store.SaveDownloaders(downloaders); err != nil {
		writeDetail(w, http.StatusInternalServerError, "Internal Server Error")
		return
	}
	writeJSON(w, http.StatusOK, publicDownloader(downloader))
}

func (s *Service) testDownloaderHandler(w http.ResponseWriter, r *http.Request) {
	body, err := decodeBodyObject(r)
	if err != nil {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	parsed, ok := parseDownloaderBody(body)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	downloader := s.downloaderFromBody(parsed, nil)
	version, err := TestConnection(downloader)
	if err != nil {
		writeDetail(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, httpsrv.NewOrderedMap().Set("ok", true).Set("version", version))
}

func (s *Service) testSavedDownloaderHandler(w http.ResponseWriter, r *http.Request) {
	downloaderID := r.PathValue("downloader_id")
	body, err := decodeBodyObject(r)
	if err != nil {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	parsed, ok := parseDownloaderBody(body)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	downloaders := s.store.ListDownloaders()
	_, current := findDownloader(downloaders, downloaderID)
	if current == nil {
		writeDetail(w, http.StatusNotFound, "下载器不存在")
		return
	}
	downloader := s.downloaderFromBody(parsed, current)
	version, err := TestConnection(downloader)
	if err != nil {
		writeDetail(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, httpsrv.NewOrderedMap().Set("ok", true).Set("version", version))
}

func (s *Service) removeDownloaderHandler(w http.ResponseWriter, r *http.Request) {
	downloaderID := r.PathValue("downloader_id")
	downloaders := s.store.ListDownloaders()
	filtered := make([]Settings, 0, len(downloaders))
	for _, item := range downloaders {
		if item.ID != downloaderID {
			filtered = append(filtered, item)
		}
	}
	if len(filtered) == len(downloaders) {
		writeDetail(w, http.StatusNotFound, "下载器不存在")
		return
	}
	if err := s.store.SaveDownloaders(filtered); err != nil {
		writeDetail(w, http.StatusInternalServerError, "Internal Server Error")
		return
	}
	writeJSON(w, http.StatusOK, httpsrv.NewOrderedMap().Set("ok", true))
}

// ---------------------------------------------------------------------------
// qBittorrent primary settings handlers
// ---------------------------------------------------------------------------

func (s *Service) getQbittorrentSettingsHandler(w http.ResponseWriter, r *http.Request) {
	current := firstDownloader(s.store.ListDownloaders())
	settings := map[string]any{}
	if current != nil {
		settings = settingsMap(*current)
	}
	writeJSON(w, http.StatusOK, publicQbittorrentSettings(settings))
}

func (s *Service) updateQbittorrentSettingsHandler(w http.ResponseWriter, r *http.Request) {
	body, err := decodeBodyObject(r)
	if err != nil {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	parsed, ok := parseQbSettingsBody(body)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	current := Settings{}
	if found := firstDownloader(s.store.ListDownloaders()); found != nil {
		current = *found
	}
	settings := qbSettingsFromBody(parsed, current)
	if _, err := TestConnection(settings); err != nil {
		writeDetail(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.store.SaveQbittorrentSettings(settings); err != nil {
		writeDetail(w, http.StatusInternalServerError, "Internal Server Error")
		return
	}
	writeJSON(w, http.StatusOK, publicQbittorrentSettings(settingsMap(settings)))
}

func (s *Service) testQbittorrentHandler(w http.ResponseWriter, r *http.Request) {
	body, err := decodeBodyObject(r)
	if err != nil {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	parsed, ok := parseQbSettingsBody(body)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	current := Settings{}
	if found := firstDownloader(s.store.ListDownloaders()); found != nil {
		current = *found
	}
	settings := qbSettingsFromBody(parsed, current)
	version, err := TestConnection(settings)
	if err != nil {
		writeDetail(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, httpsrv.NewOrderedMap().Set("ok", true).Set("version", version))
}

// ---------------------------------------------------------------------------
// downloads handlers
// ---------------------------------------------------------------------------

func (s *Service) downloadsHandler(w http.ResponseWriter, r *http.Request) {
	management := s.store.GetQbittorrentManagement()
	downloaders := s.store.ListDownloaders()
	snapshots := s.cache.Snapshots(downloaders)
	result := make([]any, 0, len(snapshots))
	for _, snapshot := range snapshots {
		items := make([]any, 0, len(snapshot.Items))
		for _, item := range snapshot.Items {
			obj := torrentItemToOrdered(item)
			obj.Set("managed", managedDownload(item, management))
			items = append(items, obj)
		}
		entry := httpsrv.NewOrderedMap().
			Set("id", snapshot.ID).
			Set("name", snapshot.Name).
			Set("items", items)
		if snapshot.Error == nil {
			entry.Set("error", nil)
		} else {
			entry.Set("error", *snapshot.Error)
		}
		if snapshot.UpdatedAt == nil {
			entry.Set("updated_at", nil)
		} else {
			entry.Set("updated_at", *snapshot.UpdatedAt)
		}
		entry.Set("refreshing", snapshot.Refreshing)
		result = append(result, entry)
	}
	writeJSON(w, http.StatusOK, httpsrv.NewOrderedMap().
		Set("takeover_enabled", truthyGet(management, "takeover_enabled")).
		Set("downloaders", result))
}

func torrentItemToOrdered(item TorrentItem) *httpsrv.OrderedMap {
	return httpsrv.NewOrderedMap().
		Set("hash", item.Hash).
		Set("name", item.Name).
		Set("progress", item.Progress).
		Set("state", item.State).
		Set("size", item.Size).
		Set("seeds", item.Seeds).
		Set("peers", item.Peers).
		Set("eta", item.ETA).
		Set("popularity", item.Popularity).
		Set("added_on", item.AddedOn).
		Set("completed_on", item.CompletedOn).
		Set("download_speed", item.DownloadSpeed).
		Set("upload_speed", item.UploadSpeed).
		Set("download_limit", item.DownloadLimit).
		Set("upload_limit", item.UploadLimit).
		Set("ratio", item.Ratio).
		Set("seeding_time", item.SeedingTime).
		Set("inactive_seeding_time", item.InactiveSeedingTime).
		Set("tags", item.Tags).
		Set("category", item.Category).
		Set("content_path", item.ContentPath)
}

func (s *Service) getDownloadSettingsHandler(w http.ResponseWriter, r *http.Request) {
	management := s.store.GetQbittorrentManagement()
	writeJSON(w, http.StatusOK, publicManagement(management))
}

func (s *Service) updateDownloadSettingsHandler(w http.ResponseWriter, r *http.Request) {
	body, err := decodeBodyObject(r)
	if err != nil {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	parsed, ok := parseManagementBody(body)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	management := parsed.toOrdered()
	// Validate every rule preset and fill generated/unique rule ids.
	seen := map[string]bool{}
	rules := make([]any, 0, len(parsed.AutoScrapeRules))
	for _, rule := range parsed.AutoScrapeRules {
		ruleID := strings.TrimSpace(rule.ID)
		if ruleID == "" || seen[ruleID] {
			ruleID = s.store.shortID()
			for seen[ruleID] {
				ruleID = s.store.shortID()
			}
		}
		seen[ruleID] = true
		presetID := strings.TrimSpace(rule.PresetID)
		if presetID == "" {
			presetID = "default"
		}
		if !s.store.PresetExists(presetID) {
			writeDetail(w, http.StatusBadRequest, "指定的刮削预设不存在")
			return
		}
		rules = append(rules, httpsrv.NewOrderedMap().
			Set("id", ruleID).
			Set("enabled", rule.Enabled).
			Set("tags", strings.TrimSpace(rule.Tags)).
			Set("category", strings.TrimSpace(rule.Category)).
			Set("preset_id", presetID))
	}
	management.Set("auto_scrape_rules", rules)
	firstEnabled := false
	firstTags := ""
	firstCategory := ""
	firstPreset := "default"
	if len(rules) > 0 {
		first, _ := rules[0].(*httpsrv.OrderedMap)
		firstEnabled = truthyGet(first, "enabled")
		firstTags = first.String("tags")
		firstCategory = first.String("category")
		firstPreset = first.String("preset_id")
	}
	management.Set("auto_scrape_enabled", firstEnabled)
	management.Set("auto_scrape_tags", firstTags)
	management.Set("auto_scrape_category", firstCategory)
	management.Set("auto_scrape_preset_id", firstPreset)
	if err := s.store.SaveQbittorrentManagement(management); err != nil {
		writeDetail(w, http.StatusInternalServerError, "Internal Server Error")
		return
	}
	applied, applyErrors := s.applyTransferLimits()
	response := publicManagement(management)
	response.Set("limit_applied_count", applied).Set("limit_apply_errors", applyErrors)
	writeJSON(w, http.StatusOK, response)
}

func (s *Service) checkDownloadPathHandler(w http.ResponseWriter, r *http.Request) {
	body, err := decodeBodyObject(r)
	if err != nil {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	tags := ""
	if raw, ok := body["tags"]; ok {
		text, isStr := raw.(string)
		if !isStr || runeLen(text) > 512 {
			writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
			return
		}
		tags = strings.TrimSpace(text)
	}
	category := ""
	if raw, ok := body["category"]; ok {
		text, isStr := raw.(string)
		if !isStr || runeLen(text) > 256 {
			writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
			return
		}
		category = strings.TrimSpace(text)
	}
	rule := scrapeRule{Enabled: true, Tags: tags, Category: category}
	writeJSON(w, http.StatusOK, s.checkDownloadAutoScrapePath(rule))
}

func (s *Service) removeManagedDownloadHandler(w http.ResponseWriter, r *http.Request) {
	downloaderID := r.PathValue("downloader_id")
	torrentHash := r.PathValue("torrent_hash")
	management := s.store.GetQbittorrentManagement()
	downloaders := s.store.ListDownloaders()
	_, settings := findDownloader(downloaders, downloaderID)
	if settings == nil {
		writeDetail(w, http.StatusNotFound, "下载器不存在")
		return
	}
	items, err := ListDownloads(*settings)
	if err != nil {
		writeDetail(w, http.StatusBadRequest, err.Error())
		return
	}
	managedHashes := map[string]bool{}
	for _, item := range items {
		if managedDownload(item, management) {
			managedHashes[item.Hash] = true
		}
	}
	if !managedHashes[torrentHash] {
		writeDetail(w, http.StatusNotFound, "该任务不在当前接管范围内")
		return
	}
	if err := DeleteTorrent(*settings, torrentHash); err != nil {
		writeDetail(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, httpsrv.NewOrderedMap().Set("ok", true))
}

// ---------------------------------------------------------------------------
// qBittorrent management body + rules
// ---------------------------------------------------------------------------

type scrapeRule struct {
	ID       string
	Enabled  bool
	Tags     string
	Category string
	PresetID string
}

type managementBody struct {
	TakeoverEnabled          bool
	TakeoverTags             string
	TakeoverCategory         string
	RatioLimit               float64
	RatioLimitSet            bool
	SeedingTimeLimit         int64
	InactiveSeedingTimeLimit int64
	DownloadLimitKiB         int64
	UploadLimitKiB           int64
	AutoRemove               bool
	AutoScrapeEnabled        bool
	AutoScrapeTags           string
	AutoScrapeCategory       string
	AutoScrapePresetID       string
	AutoScrapeRules          []scrapeRule
}

func parseManagementBody(body map[string]any) (managementBody, bool) {
	out := managementBody{
		RatioLimit:               -1,
		SeedingTimeLimit:         -1,
		InactiveSeedingTimeLimit: -1,
		DownloadLimitKiB:         -1,
		UploadLimitKiB:           -1,
		AutoScrapePresetID:       "default",
		AutoScrapeRules:          []scrapeRule{},
	}
	boolField := func(key string, target *bool) bool {
		raw, ok := body[key]
		if !ok {
			return true
		}
		value, valid := pydanticBool(raw)
		if !valid {
			return false
		}
		*target = value
		return true
	}
	strField := func(key string, max int, target *string) bool {
		raw, ok := body[key]
		if !ok {
			return true
		}
		text, isStr := raw.(string)
		if !isStr || runeLen(text) > max {
			return false
		}
		*target = text
		return true
	}
	intField := func(key string, target *int64) bool {
		raw, ok := body[key]
		if !ok {
			return true
		}
		value, valid := intValue(raw)
		if !valid || value < -1 || value > 10000000 {
			return false
		}
		*target = value
		return true
	}
	if !boolField("takeover_enabled", &out.TakeoverEnabled) ||
		!strField("takeover_tags", 512, &out.TakeoverTags) ||
		!strField("takeover_category", 256, &out.TakeoverCategory) {
		return out, false
	}
	if raw, ok := body["ratio_limit"]; ok {
		value, valid := numberValue(raw)
		if !valid || math.IsNaN(value) || math.IsInf(value, 0) || value < -1 || value > 100000 {
			return out, false
		}
		out.RatioLimit = value
		out.RatioLimitSet = true
	}
	if !intField("seeding_time_limit", &out.SeedingTimeLimit) ||
		!intField("inactive_seeding_time_limit", &out.InactiveSeedingTimeLimit) ||
		!intField("download_limit_kib", &out.DownloadLimitKiB) ||
		!intField("upload_limit_kib", &out.UploadLimitKiB) {
		return out, false
	}
	if !boolField("auto_remove", &out.AutoRemove) ||
		!boolField("auto_scrape_enabled", &out.AutoScrapeEnabled) ||
		!strField("auto_scrape_tags", 512, &out.AutoScrapeTags) ||
		!strField("auto_scrape_category", 256, &out.AutoScrapeCategory) ||
		!strField("auto_scrape_preset_id", 1<<30, &out.AutoScrapePresetID) {
		return out, false
	}
	if raw, ok := body["auto_scrape_rules"]; ok {
		list, isList := raw.([]any)
		if !isList || len(list) > 100 {
			return out, false
		}
		rules := make([]scrapeRule, 0, len(list))
		for _, entry := range list {
			item, isMap := entry.(map[string]any)
			if !isMap {
				return out, false
			}
			rule := scrapeRule{Enabled: true, PresetID: "default"}
			if idValue, ok := item["id"]; ok && idValue != nil {
				text, isStr := idValue.(string)
				if !isStr || runeLen(text) > 64 {
					return out, false
				}
				rule.ID = text
			}
			if enabledValue, ok := item["enabled"]; ok {
				value, valid := pydanticBool(enabledValue)
				if !valid {
					return out, false
				}
				rule.Enabled = value
			}
			if tagsValue, ok := item["tags"]; ok {
				text, isStr := tagsValue.(string)
				if !isStr || runeLen(text) > 512 {
					return out, false
				}
				rule.Tags = text
			}
			if categoryValue, ok := item["category"]; ok {
				text, isStr := categoryValue.(string)
				if !isStr || runeLen(text) > 256 {
					return out, false
				}
				rule.Category = text
			}
			if presetValue, ok := item["preset_id"]; ok {
				text, isStr := presetValue.(string)
				if !isStr || runeLen(text) > 128 {
					return out, false
				}
				rule.PresetID = text
			}
			rules = append(rules, rule)
		}
		out.AutoScrapeRules = rules
	}
	return out, true
}

// toOrdered mirrors body.model_dump() field order for
// QbittorrentManagementBody (rules are validated/replaced by the handler).
func (m managementBody) toOrdered() *httpsrv.OrderedMap {
	ratioLimit := any(-1)
	if m.RatioLimitSet {
		ratioLimit = m.RatioLimit
	}
	return httpsrv.NewOrderedMap().
		Set("takeover_enabled", m.TakeoverEnabled).
		Set("takeover_tags", strings.TrimSpace(m.TakeoverTags)).
		Set("takeover_category", strings.TrimSpace(m.TakeoverCategory)).
		Set("ratio_limit", ratioLimit).
		Set("seeding_time_limit", m.SeedingTimeLimit).
		Set("inactive_seeding_time_limit", m.InactiveSeedingTimeLimit).
		Set("download_limit_kib", m.DownloadLimitKiB).
		Set("upload_limit_kib", m.UploadLimitKiB).
		Set("auto_remove", m.AutoRemove).
		Set("auto_scrape_enabled", m.AutoScrapeEnabled).
		Set("auto_scrape_tags", m.AutoScrapeTags).
		Set("auto_scrape_category", m.AutoScrapeCategory).
		Set("auto_scrape_preset_id", m.AutoScrapePresetID).
		Set("auto_scrape_rules", []any{})
}

// ---------------------------------------------------------------------------
// management helpers (server._public_qbittorrent_management etc.)
// ---------------------------------------------------------------------------

func orderedFromAny(value any) *httpsrv.OrderedMap {
	switch v := value.(type) {
	case *httpsrv.OrderedMap:
		return v
	case map[string]any:
		obj := httpsrv.NewOrderedMap()
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			obj.Set(key, v[key])
		}
		return obj
	default:
		return nil
	}
}

// getOr mirrors dict.get(key, default): an existing key keeps its stored value
// (including null).
func getOr(management *httpsrv.OrderedMap, key string, fallback any) any {
	if management == nil {
		return fallback
	}
	if value, ok := management.Get(key); ok {
		return value
	}
	return fallback
}

func truthyGet(management *httpsrv.OrderedMap, key string) bool {
	return pyjson.Truthy(getOr(management, key, nil))
}

// strOrEmpty mirrors str(value or "").
func strOrEmpty(value any) string {
	if !pyjson.Truthy(value) {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	return pyStr(value)
}

// autoScrapeRules mirrors server._auto_scrape_rules.
func autoScrapeRules(management *httpsrv.OrderedMap) []scrapeRule {
	rules := []scrapeRule{}
	if rawRules, ok := management.Get("auto_scrape_rules"); ok && rawRules != nil {
		if list, isList := rawRules.([]any); isList {
			for _, raw := range list {
				item := orderedFromAny(raw)
				if item == nil {
					continue
				}
				id := strOrEmpty(getOr(item, "id", nil))
				if id == "" {
					id = randomHex(6)
				}
				enabled := true
				if value, has := item.Get("enabled"); has {
					enabled = pyjson.Truthy(value)
				}
				tags := strings.TrimSpace(strOrEmpty(getOr(item, "tags", nil)))
				category := strings.TrimSpace(strOrEmpty(getOr(item, "category", nil)))
				presetID := strings.TrimSpace(strOrEmpty(getOr(item, "preset_id", nil)))
				if presetID == "" {
					presetID = "default"
				}
				rules = append(rules, scrapeRule{ID: id, Enabled: enabled, Tags: tags, Category: category, PresetID: presetID})
			}
		}
	}
	if len(rules) == 0 && truthyGet(management, "auto_scrape_enabled") {
		presetID := strings.TrimSpace(strOrEmpty(getOr(management, "auto_scrape_preset_id", nil)))
		if presetID == "" {
			presetID = "default"
		}
		rules = append(rules, scrapeRule{
			ID:       "legacy-default",
			Enabled:  true,
			Tags:     strings.TrimSpace(strOrEmpty(getOr(management, "auto_scrape_tags", nil))),
			Category: strings.TrimSpace(strOrEmpty(getOr(management, "auto_scrape_category", nil))),
			PresetID: presetID,
		})
	}
	return rules
}

// publicManagement mirrors server._public_qbittorrent_management.
func publicManagement(management *httpsrv.OrderedMap) *httpsrv.OrderedMap {
	rules := autoScrapeRules(management)
	first := scrapeRule{Enabled: false, Tags: "", Category: "", PresetID: "default"}
	if len(rules) > 0 {
		first = rules[0]
	}
	ruleList := make([]any, 0, len(rules))
	for _, rule := range rules {
		ruleList = append(ruleList, httpsrv.NewOrderedMap().
			Set("id", rule.ID).
			Set("enabled", rule.Enabled).
			Set("tags", rule.Tags).
			Set("category", rule.Category).
			Set("preset_id", rule.PresetID))
	}
	return httpsrv.NewOrderedMap().
		Set("takeover_enabled", truthyGet(management, "takeover_enabled")).
		Set("takeover_tags", getOr(management, "takeover_tags", "")).
		Set("takeover_category", getOr(management, "takeover_category", "")).
		Set("ratio_limit", getOr(management, "ratio_limit", -1)).
		Set("seeding_time_limit", getOr(management, "seeding_time_limit", -1)).
		Set("inactive_seeding_time_limit", getOr(management, "inactive_seeding_time_limit", -1)).
		Set("download_limit_kib", getOr(management, "download_limit_kib", -1)).
		Set("upload_limit_kib", getOr(management, "upload_limit_kib", -1)).
		Set("auto_remove", truthyGet(management, "auto_remove")).
		Set("auto_scrape_enabled", first.Enabled).
		Set("auto_scrape_tags", first.Tags).
		Set("auto_scrape_category", first.Category).
		Set("auto_scrape_preset_id", first.PresetID).
		Set("auto_scrape_rules", ruleList)
}

func splitTags(value string) map[string]bool {
	out := map[string]bool{}
	for _, part := range strings.Split(value, ",") {
		trimmed := strings.TrimSpace(part)
		if trimmed != "" {
			out[trimmed] = true
		}
	}
	return out
}

func tagsMatch(ruleTags string, itemTags string) bool {
	expected := splitTags(ruleTags)
	if len(expected) == 0 {
		return true
	}
	actual := splitTags(itemTags)
	for tag := range expected {
		if actual[tag] {
			return true
		}
	}
	return false
}

// managedDownload mirrors server._managed_download.
func managedDownload(item TorrentItem, management *httpsrv.OrderedMap) bool {
	if !truthyGet(management, "takeover_enabled") {
		return false
	}
	tagsOK := tagsMatch(strOrEmpty(getOr(management, "takeover_tags", "")), strOrEmpty(item.Tags))
	category := strings.TrimSpace(strOrEmpty(getOr(management, "takeover_category", "")))
	if category == "" {
		return tagsOK
	}
	actual, ok := item.Category.(string)
	return tagsOK && ok && actual == category
}

// autoScrapeDownloadMatches mirrors server._auto_scrape_download_matches.
func autoScrapeDownloadMatches(item TorrentItem, rule scrapeRule) bool {
	if !tagsMatch(rule.Tags, strOrEmpty(item.Tags)) {
		return false
	}
	category := strings.TrimSpace(rule.Category)
	if category == "" {
		return true
	}
	actual, ok := item.Category.(string)
	return ok && actual == category
}

// applyTransferLimits mirrors server._apply_transfer_limits.
func (s *Service) applyTransferLimits() (int, []string) {
	management := s.store.GetQbittorrentManagement()
	if !truthyGet(management, "takeover_enabled") {
		return 0, []string{}
	}
	downloadLimit := pyInt(getOr(management, "download_limit_kib", -1))
	uploadLimit := pyInt(getOr(management, "upload_limit_kib", -1))
	applied := 0
	errorsList := []string{}
	for _, settings := range s.store.ListDownloaders() {
		name := settings.Name
		if name == "" {
			name = "下载器"
		}
		items, err := ListDownloads(settings)
		if err != nil {
			errorsList = append(errorsList, name+": "+err.Error())
			continue
		}
		managed := make([]TorrentItem, 0, len(items))
		for _, item := range items {
			if managedDownload(item, management) {
				managed = append(managed, item)
			}
		}
		failed := false
		for _, item := range managed {
			if err := SetTorrentTransferLimits(settings, item.Hash, downloadLimit, uploadLimit); err != nil {
				errorsList = append(errorsList, name+": "+err.Error())
				failed = true
				break
			}
		}
		if failed {
			continue
		}
		expectedDownload := int64(0)
		if downloadLimit >= 0 {
			expectedDownload = downloadLimit * 1024
		}
		expectedUpload := int64(0)
		if uploadLimit >= 0 {
			expectedUpload = uploadLimit * 1024
		}
		refreshed, err := ListDownloads(settings)
		if err != nil {
			errorsList = append(errorsList, name+": "+err.Error())
			continue
		}
		byHash := map[string]TorrentItem{}
		for _, item := range refreshed {
			byHash[item.Hash] = item
		}
		for _, item := range managed {
			actual, ok := byHash[item.Hash]
			if !ok || actual.DownloadLimit != expectedDownload || actual.UploadLimit != expectedUpload {
				errorsList = append(errorsList, fmt.Sprintf("%s: qBittorrent 未确认 %s 的限速设置", name, item.Name))
				continue
			}
			applied++
		}
	}
	return applied, errorsList
}

// mapDownloadPath mirrors server._map_download_path.
func mapDownloadPath(sourcePath string, mappings []PathMapping) string {
	source := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(sourcePath), "\\", "/"), "/")
	if source == "" {
		return ""
	}
	sorted := make([]PathMapping, len(mappings))
	copy(sorted, mappings)
	sort.SliceStable(sorted, func(i, j int) bool {
		return len(sorted[i].SourcePath) > len(sorted[j].SourcePath)
	})
	for _, mapping := range sorted {
		sourceRoot := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(mapping.SourcePath), "\\", "/"), "/")
		targetRoot := strings.TrimRight(strings.TrimSpace(mapping.TargetPath), "/\\")
		if sourceRoot == "" || targetRoot == "" {
			continue
		}
		insensitive := runtime.GOOS == "windows" || strings.Contains(sourceRoot, ":")
		comparedSource := source
		comparedRoot := sourceRoot
		if insensitive {
			comparedSource = strings.ToLower(source)
			comparedRoot = strings.ToLower(sourceRoot)
		}
		if comparedSource == comparedRoot || strings.HasPrefix(comparedSource, comparedRoot+"/") {
			suffix := strings.TrimLeft(source[len(sourceRoot):], "/")
			if suffix == "" {
				return filepath.Clean(targetRoot)
			}
			parts := append([]string{targetRoot}, strings.Split(suffix, "/")...)
			return filepath.Clean(filepath.Join(parts...))
		}
	}
	return sourcePath
}

// checkDownloadAutoScrapePath mirrors server._check_download_auto_scrape_path.
func (s *Service) checkDownloadAutoScrapePath(rule scrapeRule) *httpsrv.OrderedMap {
	mappings := s.store.ListPathMappings()
	candidates := 0
	accessible := 0
	issues := []string{}
	for _, downloader := range s.store.ListDownloaders() {
		name := downloader.Name
		if name == "" {
			name = "下载器"
		}
		downloads, err := ListDownloads(downloader)
		if err != nil {
			issues = append(issues, name+" 无法读取："+err.Error())
			continue
		}
		for _, item := range downloads {
			if !autoScrapeDownloadMatches(item, rule) {
				continue
			}
			sourcePath := strings.TrimSpace(strOrEmpty(item.ContentPath))
			if sourcePath == "" {
				continue
			}
			candidates++
			mappedPath := mapDownloadPath(sourcePath, mappings)
			if _, statErr := os.Stat(mappedPath); statErr == nil {
				accessible++
			} else {
				itemName := item.Name
				if itemName == "" {
					itemName = item.Hash
				}
				if itemName == "" {
					itemName = "未命名任务"
				}
				issues = append(issues, fmt.Sprintf("%s：%s 无法映射到当前环境可访问的文件", itemName, sourcePath))
			}
		}
	}
	ok := true
	for _, issue := range issues {
		if strings.Contains(issue, "无法映射") {
			ok = false
			break
		}
	}
	message := "路径映射可识别当前匹配下载任务。"
	if candidates == 0 {
		message = "未找到可验证的现有下载任务；规则已允许创建，首个匹配任务会再次校验路径。"
	}
	return httpsrv.NewOrderedMap().
		Set("ok", ok).
		Set("candidates", candidates).
		Set("accessible", accessible).
		Set("issues", issues).
		Set("message", message)
}
