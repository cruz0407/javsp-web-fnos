// Package mediaservers ports javsp_web.media (Emby/Jellyfin) and the
// media-server routes of server.py (item 189 stage B4a): server CRUD,
// library probing/sync, client library/playback resolution and the adapters
// consumed by httpsrv LibrarySources and artwork Deps.Media/Playback.
package mediaservers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/httpsrv"
)

const (
	libraryTimeout = 20 * time.Second
	syncTimeout    = 30 * time.Second
	itemsTimeout   = 20 * time.Second
	fetchTimeout   = 30 * time.Second
	imageTimeout   = 20 * time.Second
	imageWriteTime = 30 * time.Second
)

// Server is one data/media-servers.json entry. Field order mirrors the Python
// dict literal so saved JSON and public payloads keep the same key order.
type Server struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Type          string   `json:"type"`
	URL           string   `json:"url"`
	ExternalURL   string   `json:"external_url"`
	APIKey        string   `json:"api_key"`
	AutoScan      bool     `json:"auto_scan"`
	AutoScanDelay int      `json:"auto_scan_delay"`
	Libraries     []string `json:"libraries"`
}

// MediaLibrary is one Emby/Jellyfin virtual folder.
type MediaLibrary struct {
	ID        string
	Name      string
	Locations []string
}

// StatusError reports a non-2xx HTTP response (requests.HTTPError analogue).
type StatusError struct {
	Code int
}

func (e *StatusError) Error() string { return fmt.Sprintf("HTTP %d", e.Code) }

// ConnectionError mirrors media.connection_error.
func ConnectionError(err error) string {
	var status *StatusError
	if errors.As(err, &status) {
		reason := "请检查服务地址与权限"
		switch status.Code {
		case 401:
			reason = "认证未通过，请确认密钥属于当前服务器且未被撤销"
		case 403:
			reason = "密钥没有读取媒体库的权限"
		}
		return fmt.Sprintf("HTTP %d：%s", status.Code, reason)
	}
	if IsTimeout(err) {
		return "请求超时，请检查服务地址与网络"
	}
	return "无法读取媒体服务器，请检查地址、网络及返回数据"
}

// IsTimeout reports whether err is a timeout in the requests.Timeout sense.
func IsTimeout(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

// QueryPair preserves request parameter order (requests encodes dicts in
// insertion order).
type QueryPair struct {
	Key   string
	Value string
}

// Client is the Emby/Jellyfin HTTP client used by the service and exported for
// direct reuse by the coordinator.
type Client struct {
	HTTP *http.Client
	// IsDocker overrides /.dockerenv detection (tests).
	IsDocker *bool
	// DockerHostGateway overrides /proc/net/route (tests).
	DockerHostGateway func() string
}

// ServiceURL mirrors media._service_url: inside Docker a localhost server URL
// resolves to the container's host bridge gateway.
func (c *Client) ServiceURL(server Server) string {
	value := strings.TrimRight(strings.TrimSpace(server.URL), "/")
	inDocker := c.isDocker()
	parsed, err := url.Parse(value)
	if err != nil || !inDocker {
		return value
	}
	hostname := parsed.Hostname()
	if hostname != "127.0.0.1" && hostname != "localhost" && hostname != "::1" {
		return value
	}
	gateway := ""
	if c.DockerHostGateway != nil {
		gateway = strings.TrimSpace(c.DockerHostGateway())
	}
	if gateway == "" {
		gateway = dockerGatewayProbe()
	}
	if gateway == "" {
		gateway = "host.docker.internal"
	}
	host := gateway
	if port := parsed.Port(); port != "" {
		host = host + ":" + port
	}
	out := url.URL{Scheme: parsed.Scheme, Host: host, Path: parsed.Path, RawQuery: parsed.RawQuery, Fragment: parsed.Fragment}
	return strings.TrimRight(out.String(), "/")
}

func (c *Client) isDocker() bool {
	if c.IsDocker != nil {
		return *c.IsDocker
	}
	if os.Getenv("JAVSP_WEB_DOCKER") == "1" {
		return true
	}
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return true
	}
	return false
}

// dockerGatewayProbe resolves the container's default-route gateway without
// a DNS alias. Overridable so tests do not depend on the runner's own
// /proc/net/route (a CI runner usually has one, e.g. 10.1.0.1).
var dockerGatewayProbe = dockerHostGateway

// dockerHostGateway mirrors media._docker_host_gateway (/proc/net/route): the
// first default route's gateway, rendered little-endian like Python's
// socket.inet_ntoa(struct.pack("<L", int(hex, 16))).
func dockerHostGateway() string {
	data, err := os.ReadFile("/proc/net/route")
	if err != nil {
		return ""
	}
	return parseDockerHostGateway(string(data))
}

func parseDockerHostGateway(routes string) string {
	for _, line := range strings.Split(routes, "\n")[1:] {
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[1] != "00000000" {
			continue
		}
		value, err := strconv.ParseUint(fields[2], 16, 32)
		if err != nil {
			return ""
		}
		return fmt.Sprintf("%d.%d.%d.%d", value&0xff, (value>>8)&0xff, (value>>16)&0xff, (value>>24)&0xff)
	}
	return ""
}

// headers mirrors media._headers.
func headers(server Server) map[string]string {
	key := strings.TrimSpace(server.APIKey)
	out := map[string]string{"Accept": "application/json"}
	if key != "" {
		out["X-Emby-Token"] = key
		if server.Type == "jellyfin" {
			token := strings.ReplaceAll(key, `"`, "")
			out["Authorization"] = `MediaBrowser Client="JavSP Web", Device="Server", DeviceId="javsp-web", Version="1.0", Token="` + token + `"`
		}
	}
	return out
}

// encodeQueryOrdered mirrors urllib.parse.urlencode over an ordered dict.
func encodeQueryOrdered(params []QueryPair) string {
	parts := make([]string, 0, len(params))
	for _, pair := range params {
		parts = append(parts, url.QueryEscape(pair.Key)+"="+url.QueryEscape(pair.Value))
	}
	return strings.Join(parts, "&")
}

// Do performs one media-server request and returns the response body and
// headers. Non-2xx responses become *StatusError; transport/timeout errors are
// returned verbatim for ConnectionError.
func (c *Client) Do(ctx context.Context, server Server, method, path string, params []QueryPair, timeout time.Duration, body []byte, contentType string) ([]byte, http.Header, error) {
	target := c.ServiceURL(server) + path
	if len(params) > 0 {
		target += "?" + encodeQueryOrdered(params)
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(reqCtx, method, target, reader)
	if err != nil {
		return nil, nil, err
	}
	for key, value := range headers(server) {
		req.Header.Set(key, value)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	httpClient := c.HTTP
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil, resp.Header, &StatusError{Code: resp.StatusCode}
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, resp.Header, err
	}
	return data, resp.Header, nil
}

// decodeJSON mirrors requests' response.json(): a JSON document with no
// trailing content, numbers kept as json.Number literals.
func decodeJSON(data []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		if err == nil {
			return nil, errors.New("trailing JSON content")
		}
		return nil, err
	}
	return value, nil
}

// ListLibraries mirrors media.list_media_libraries.
func (c *Client) ListLibraries(ctx context.Context, server Server) ([]MediaLibrary, error) {
	data, _, err := c.Do(ctx, server, http.MethodGet, "/Library/VirtualFolders", nil, libraryTimeout, nil, "")
	if err != nil {
		var status *StatusError
		if errors.As(err, &status) && (status.Code == 401 || status.Code == 403) && server.Type == "jellyfin" {
			data, _, err = c.Do(ctx, server, http.MethodGet, "/Library/MediaFolders", nil, libraryTimeout, nil, "")
		}
	}
	if err != nil {
		return nil, err
	}
	parsed, err := decodeJSON(data)
	if err != nil {
		return nil, err
	}
	var items []any
	switch value := parsed.(type) {
	case nil:
		items = nil
	case map[string]any:
		if len(value) == 0 {
			items = nil
			break
		}
		raw, ok := value["Items"]
		if !ok || raw == nil {
			if ok && raw == nil {
				return nil, errors.New("invalid Items")
			}
			items = nil
			break
		}
		list, ok := raw.([]any)
		if !ok {
			return nil, errors.New("invalid Items")
		}
		items = list
	case []any:
		items = value
	default:
		return nil, errors.New("invalid library payload")
	}
	libraries := make([]MediaLibrary, 0, len(items))
	for _, entry := range items {
		item, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		id := firstTruthyString(item["ItemId"], item["Id"], item["Name"])
		nameRaw := firstTruthy(item["Name"], item["CollectionType"])
		name := "未命名媒体库"
		if pyjson.Truthy(nameRaw) {
			name = strValue(nameRaw)
		}
		locations := []string{}
		if rawLocations := item["Locations"]; pyjson.Truthy(rawLocations) {
			if list, ok := rawLocations.([]any); ok {
				for _, location := range list {
					locations = append(locations, strValue(location))
				}
			} else {
				locations = append(locations, strValue(rawLocations))
			}
		} else if pyjson.Truthy(item["Path"]) {
			locations = append(locations, strValue(item["Path"]))
		}
		libraries = append(libraries, MediaLibrary{ID: id, Name: name, Locations: locations})
	}
	filtered := make([]MediaLibrary, 0, len(libraries))
	for _, library := range libraries {
		if library.ID != "" {
			filtered = append(filtered, library)
		}
	}
	return filtered, nil
}

// Sync mirrors media.sync_media_server (the HTTP calls only; the caller builds
// the response payload).
func (c *Client) Sync(ctx context.Context, server Server) error {
	libraries := make([]string, 0, len(server.Libraries))
	for _, value := range server.Libraries {
		if strings.TrimSpace(strValue(value)) != "" {
			libraries = append(libraries, strValue(value))
		}
	}
	targets := libraries
	if len(targets) == 0 {
		targets = []string{""}
	}
	for _, libraryID := range targets {
		var params []QueryPair
		if libraryID != "" {
			params = []QueryPair{{Key: "LibraryId", Value: libraryID}}
		}
		if _, _, err := c.Do(ctx, server, http.MethodPost, "/Library/Refresh", params, syncTimeout, nil, ""); err != nil {
			return err
		}
	}
	return nil
}

// ListLibraries is the package-level helper used by callers that need a
// one-shot client (default transport, environment Docker detection).
func ListLibraries(ctx context.Context, server Server) ([]MediaLibrary, error) {
	return (&Client{}).ListLibraries(ctx, server)
}

// SyncMediaServer is the package-level one-shot sync helper.
func SyncMediaServer(ctx context.Context, server Server) error {
	return (&Client{}).Sync(ctx, server)
}

// ---------------------------------------------------------------------------
// scalar helpers sharing Python value semantics
// ---------------------------------------------------------------------------

func firstTruthy(values ...any) any {
	for _, value := range values {
		if pyjson.Truthy(value) {
			return value
		}
	}
	return nil
}

func firstTruthyString(values ...any) string {
	for _, value := range values {
		if pyjson.Truthy(value) {
			return strValue(value)
		}
	}
	return ""
}

// strValue mirrors Python str(value) for JSON scalars.
func strValue(value any) string {
	switch v := value.(type) {
	case nil:
		return "None"
	case string:
		return v
	case bool:
		if v {
			return "True"
		}
		return "False"
	case json.Number:
		return string(v)
	case pyjson.Number:
		return string(v)
	case float64:
		return pyjson.FormatFloat(v)
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	default:
		return fmt.Sprint(v)
	}
}

// strOrEmpty mirrors str(value or "").
func strOrEmpty(value any) string {
	if !pyjson.Truthy(value) {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	return strValue(value)
}

// intValue mirrors Python int(value or 0).
func intValue(value any) int64 {
	if !pyjson.Truthy(value) {
		return 0
	}
	switch v := value.(type) {
	case json.Number:
		if i, err := v.Int64(); err == nil {
			return i
		}
		if f, err := v.Float64(); err == nil {
			return int64(f)
		}
	case pyjson.Number:
		if i, err := strconv.ParseInt(string(v), 10, 64); err == nil {
			return i
		}
		if f, err := strconv.ParseFloat(string(v), 64); err == nil {
			return int64(f)
		}
	case float64:
		return int64(v)
	case int:
		return int64(v)
	case int64:
		return v
	case string:
		text := strings.TrimSpace(v)
		if i, err := strconv.ParseInt(text, 10, 64); err == nil {
			return i
		}
		if f, err := strconv.ParseFloat(text, 64); err == nil {
			return int64(f)
		}
	}
	return 0
}

// boolFalse reports whether value is exactly the JSON boolean false.
func boolFalse(value any) bool {
	b, ok := value.(bool)
	return ok && !b
}

func jsonMap(value any) map[string]any {
	switch v := value.(type) {
	case map[string]any:
		return v
	case *httpsrv.OrderedMap:
		if v == nil {
			return nil
		}
		out := map[string]any{}
		for _, key := range v.Keys() {
			item, _ := v.Get(key)
			out[key] = item
		}
		return out
	default:
		return nil
	}
}

func jsonList(value any) []any {
	list, _ := value.([]any)
	return list
}
