package mediaservers

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"

	"javsp-go/internal/httpsrv"
)

// maxBodyBytes matches the frozen JSON request reader limit (32 MiB).
const maxBodyBytes = 32 << 20

// RegisterRoutes mounts the media-server routes on mux.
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
	register("GET", "/api/media-servers", http.HandlerFunc(s.listMediaServersHandler))
	register("POST", "/api/media-servers", http.HandlerFunc(s.createMediaServerHandler))
	register("POST", "/api/media-servers/libraries", http.HandlerFunc(s.probeLibrariesHandler))
	register("PUT", "/api/media-servers/{server_id}", http.HandlerFunc(s.updateMediaServerHandler))
	register("DELETE", "/api/media-servers/{server_id}", http.HandlerFunc(s.removeMediaServerHandler))
	register("POST", "/api/media-servers/{server_id}/sync", http.HandlerFunc(s.syncMediaServerHandler))
}

// RegisterRoutes is the package-level entry point named by PARTITION.md.
func RegisterRoutes(mux *http.ServeMux, deps Deps) *Service {
	service := New(deps)
	service.RegisterRoutes(mux)
	return service
}

// unwiredGuard denies every request: an app that did not wire the auth guard
// must never expose media-server API keys without authentication.
func unwiredGuard(method, path string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeDetail(w, http.StatusServiceUnavailable, "媒体服务器管理路由尚未完成鉴权装配")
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
// MediaServerBody parsing (Pydantic shape -> 422 on failure)
// ---------------------------------------------------------------------------

func runeLen(text string) int { return len([]rune(text)) }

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
	}
	return false, false
}

type mediaServerBody struct {
	ServerID      string
	Name          string
	Type          string
	URL           string
	ExternalURL   string
	APIKey        string
	APIKeyPresent bool
	AutoScan      bool
	AutoScanDelay int
	Libraries     []string
}

func parseMediaServerBody(body map[string]any) (mediaServerBody, bool) {
	out := mediaServerBody{Type: "emby", Libraries: []string{}}
	if raw, ok := body["server_id"]; ok && raw != nil {
		text, isStr := raw.(string)
		if !isStr {
			return out, false
		}
		out.ServerID = text
	}
	rawName, ok := body["name"]
	if !ok || rawName == nil {
		return out, false
	}
	name, isStr := rawName.(string)
	if !isStr || runeLen(name) < 1 || runeLen(name) > 80 {
		return out, false
	}
	out.Name = name
	if raw, exists := body["type"]; exists {
		text, isStr := raw.(string)
		if !isStr || (text != "emby" && text != "jellyfin") {
			return out, false
		}
		out.Type = text
	}
	rawURL, ok := body["url"]
	if !ok || rawURL == nil {
		return out, false
	}
	urlText, isStr := rawURL.(string)
	if !isStr || runeLen(urlText) < 1 || runeLen(urlText) > 512 {
		return out, false
	}
	out.URL = urlText
	if raw, exists := body["external_url"]; exists {
		text, isStr := raw.(string)
		if !isStr || runeLen(text) > 512 {
			return out, false
		}
		out.ExternalURL = text
	}
	if raw, exists := body["api_key"]; exists && raw != nil {
		text, isStr := raw.(string)
		if !isStr || runeLen(text) > 512 {
			return out, false
		}
		if text != "" {
			out.APIKey = text
			out.APIKeyPresent = true
		}
	}
	if raw, exists := body["auto_scan"]; exists {
		value, valid := pydanticBool(raw)
		if !valid {
			return out, false
		}
		out.AutoScan = value
	}
	if raw, exists := body["auto_scan_delay"]; exists {
		value, valid := numericInt(raw)
		if !valid || value < 0 || value > 86400 {
			return out, false
		}
		out.AutoScanDelay = int(value)
	}
	if raw, exists := body["libraries"]; exists {
		list, isList := raw.([]any)
		if !isList || len(list) > 100 {
			return out, false
		}
		libraries := make([]string, 0, len(list))
		for _, entry := range list {
			text, isStr := entry.(string)
			if !isStr {
				return out, false
			}
			libraries = append(libraries, text)
		}
		out.Libraries = libraries
	}
	return out, true
}

func numericInt(value any) (int64, bool) {
	switch v := value.(type) {
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || v != math.Trunc(v) {
			return 0, false
		}
		return int64(v), true
	case int:
		return int64(v), true
	case int64:
		return v, true
	case json.Number:
		if i, err := v.Int64(); err == nil {
			return i, true
		}
		return 0, false
	case string:
		text := strings.TrimSpace(v)
		if text == "" {
			return 0, false
		}
		value, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return 0, false
		}
		return value, true
	default:
		return 0, false
	}
}

func (s *Service) serverFromBody(body mediaServerBody, current *Server) Server {
	base := Server{}
	if current != nil {
		base = *current
	}
	id := base.ID
	if id == "" {
		id = s.store.uuid()
	}
	apiKey := base.APIKey
	if body.APIKeyPresent && body.APIKey != "" {
		apiKey = strings.TrimSpace(body.APIKey)
	}
	libraries := make([]string, 0, len(body.Libraries))
	for _, value := range body.Libraries {
		trimmed := strings.TrimSpace(value)
		if trimmed != "" {
			libraries = append(libraries, trimmed)
		}
	}
	return Server{
		ID:            id,
		Name:          strings.TrimSpace(body.Name),
		Type:          body.Type,
		URL:           strings.TrimRight(strings.TrimSpace(body.URL), "/"),
		ExternalURL:   strings.TrimRight(strings.TrimSpace(body.ExternalURL), "/"),
		APIKey:        apiKey,
		AutoScan:      body.AutoScan,
		AutoScanDelay: body.AutoScanDelay,
		Libraries:     libraries,
	}
}

func publicMediaServer(server Server) *httpsrv.OrderedMap {
	libraries := server.Libraries
	if libraries == nil {
		libraries = []string{}
	}
	return httpsrv.NewOrderedMap().
		Set("id", server.ID).
		Set("name", server.Name).
		Set("type", server.Type).
		Set("url", server.URL).
		Set("external_url", server.ExternalURL).
		Set("api_key_set", server.APIKey != "").
		Set("auto_scan", server.AutoScan).
		Set("auto_scan_delay", server.AutoScanDelay).
		Set("libraries", libraries)
}

func findMediaServer(list []Server, id string) (int, *Server) {
	for index := range list {
		if list[index].ID == id {
			return index, &list[index]
		}
	}
	return -1, nil
}

// validateMediaServerCtx mirrors server._validate_media_server. It returns
// (0, "") when valid, otherwise the HTTP status and detail.
func (s *Service) validateMediaServerCtx(ctx context.Context, server *Server, requireLibrary bool) (int, string) {
	if ctx == nil {
		ctx = context.Background()
	}
	libraries, err := s.client.ListLibraries(ctx, *server)
	if err != nil {
		return http.StatusBadRequest, "媒体服务器连接失败: " + ConnectionError(err)
	}
	available := map[string]bool{}
	for _, library := range libraries {
		available[library.ID] = true
	}
	selected := map[string]bool{}
	for _, id := range server.Libraries {
		selected[id] = true
	}
	if requireLibrary && len(available) > 0 && len(selected) == 0 {
		return http.StatusBadRequest, "请选择要管理的媒体库"
	}
	for id := range selected {
		if !available[id] {
			return http.StatusBadRequest, "选择的媒体库不存在或已失效，请重新读取"
		}
	}
	return 0, ""
}

// ---------------------------------------------------------------------------
// handlers
// ---------------------------------------------------------------------------

func (s *Service) listMediaServersHandler(w http.ResponseWriter, r *http.Request) {
	servers := s.store.ListMediaServers()
	out := make([]any, 0, len(servers))
	for _, server := range servers {
		out = append(out, publicMediaServer(server))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Service) createMediaServerHandler(w http.ResponseWriter, r *http.Request) {
	body, err := decodeBodyObject(r)
	if err != nil {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	parsed, ok := parseMediaServerBody(body)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	server := s.serverFromBody(parsed, nil)
	if status, detail := s.validateMediaServerCtx(r.Context(), &server, true); status != 0 {
		writeDetail(w, status, detail)
		return
	}
	servers := s.store.ListMediaServers()
	servers = append(servers, server)
	if err := s.store.SaveMediaServers(servers); err != nil {
		writeDetail(w, http.StatusInternalServerError, "Internal Server Error")
		return
	}
	s.clearCatalogCache()
	writeJSON(w, http.StatusOK, publicMediaServer(server))
}

func (s *Service) updateMediaServerHandler(w http.ResponseWriter, r *http.Request) {
	serverID := r.PathValue("server_id")
	body, err := decodeBodyObject(r)
	if err != nil {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	parsed, ok := parseMediaServerBody(body)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	servers := s.store.ListMediaServers()
	index, current := findMediaServer(servers, serverID)
	if current == nil {
		writeDetail(w, http.StatusNotFound, "媒体服务器不存在")
		return
	}
	server := s.serverFromBody(parsed, current)
	if status, detail := s.validateMediaServerCtx(r.Context(), &server, true); status != 0 {
		writeDetail(w, status, detail)
		return
	}
	servers[index] = server
	if err := s.store.SaveMediaServers(servers); err != nil {
		writeDetail(w, http.StatusInternalServerError, "Internal Server Error")
		return
	}
	s.clearCatalogCache()
	writeJSON(w, http.StatusOK, publicMediaServer(server))
}

func (s *Service) removeMediaServerHandler(w http.ResponseWriter, r *http.Request) {
	serverID := r.PathValue("server_id")
	servers := s.store.ListMediaServers()
	filtered := make([]Server, 0, len(servers))
	for _, server := range servers {
		if server.ID != serverID {
			filtered = append(filtered, server)
		}
	}
	if len(filtered) == len(servers) {
		writeDetail(w, http.StatusNotFound, "媒体服务器不存在")
		return
	}
	if err := s.store.SaveMediaServers(filtered); err != nil {
		writeDetail(w, http.StatusInternalServerError, "Internal Server Error")
		return
	}
	s.clearCatalogCache()
	writeJSON(w, http.StatusOK, httpsrv.NewOrderedMap().Set("ok", true))
}

func (s *Service) syncMediaServerHandler(w http.ResponseWriter, r *http.Request) {
	serverID := r.PathValue("server_id")
	servers := s.store.ListMediaServers()
	_, server := findMediaServer(servers, serverID)
	if server == nil {
		writeDetail(w, http.StatusNotFound, "媒体服务器不存在")
		return
	}
	s.clearCatalogCache()
	if err := s.client.Sync(r.Context(), *server); err != nil {
		writeDetail(w, http.StatusBadRequest, "媒体库同步失败: "+ConnectionError(err))
		return
	}
	writeJSON(w, http.StatusOK, httpsrv.NewOrderedMap().
		Set("id", server.ID).
		Set("name", server.Name).
		Set("ok", true).
		Set("message", "媒体库扫描已启动"))
}

func (s *Service) probeLibrariesHandler(w http.ResponseWriter, r *http.Request) {
	body, err := decodeBodyObject(r)
	if err != nil {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	parsed, ok := parseMediaServerBody(body)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	var current *Server
	if parsed.ServerID != "" {
		if _, found := findMediaServer(s.store.ListMediaServers(), parsed.ServerID); found != nil {
			current = found
		}
	}
	server := s.serverFromBody(parsed, current)
	libraries, err := s.client.ListLibraries(r.Context(), server)
	if err != nil {
		writeDetail(w, http.StatusBadRequest, "媒体服务器连接失败: "+ConnectionError(err))
		return
	}
	rows := make([]any, 0, len(libraries))
	for _, library := range libraries {
		locations := library.Locations
		if locations == nil {
			locations = []string{}
		}
		rows = append(rows, httpsrv.NewOrderedMap().
			Set("id", library.ID).
			Set("name", library.Name).
			Set("locations", locations))
	}
	writeJSON(w, http.StatusOK, httpsrv.NewOrderedMap().Set("libraries", rows))
}
