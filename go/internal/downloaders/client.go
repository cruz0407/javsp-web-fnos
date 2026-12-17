// Package downloaders ports javsp_web.qbittorrent +
// javsp_web.download_cache + the downloader/downloads/qbittorrent routes of
// server.py (item 189 stage B4a).
package downloaders

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"strings"
	"time"

	"javsp-go/internal/contracts/pyjson"
)

// QbittorrentError mirrors qbittorrent.QbittorrentError: every user-facing
// failure carries the frozen Chinese message.
type QbittorrentError struct {
	Message string
}

func (e *QbittorrentError) Error() string { return e.Message }

func qbError(format string, args ...any) *QbittorrentError {
	return &QbittorrentError{Message: fmt.Sprintf(format, args...)}
}

const (
	qbLoginTimeout = 8 * time.Second
	qbAPITimeout   = 10 * time.Second
)

// Settings is one downloader record (qbittorrent.json downloaders[] entry).
type Settings struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Type     string `json:"type"`
	URL      string `json:"url"`
	Username string `json:"username"`
	Password string `json:"password"`
}

// Session is an authenticated qBittorrent WebAPI session (cookie jar + the
// browser-like headers qbittorrent.py sends on every request).
type Session struct {
	baseURL string
	client  *http.Client
	headers http.Header
}

// baseURL mirrors qbittorrent._base_url.
func baseURL(settings Settings) (string, error) {
	value := strings.TrimRight(strings.TrimSpace(settings.URL), "/")
	parsed, err := url.Parse(value)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "", qbError("qBittorrent 地址必须是完整 URL，例如 http://127.0.0.1:8080")
	}
	return value, nil
}

// Open mirrors qbittorrent._open: validate URL, POST /api/v2/auth/login with
// username/password form data and keep the SID cookie for later requests.
func Open(settings Settings) (*Session, error) {
	base, err := baseURL(settings)
	if err != nil {
		return nil, err
	}
	username := settings.Username
	password := settings.Password
	if username == "" || password == "" {
		return nil, qbError("请先填写 qBittorrent 用户名和密码")
	}
	jar, _ := cookiejar.New(nil)
	headers := http.Header{}
	headers.Set("Accept", "application/json, text/plain, */*")
	headers.Set("User-Agent", "JavSP-WEB/0.1")
	headers.Set("Referer", base+"/")
	headers.Set("Origin", base)
	session := &Session{baseURL: base, client: &http.Client{Jar: jar}, headers: headers}
	form := encodeForm(kv{"username", username}, kv{"password", password})
	ctx, cancel := context.WithTimeout(context.Background(), qbLoginTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/v2/auth/login", strings.NewReader(form))
	if err != nil {
		return nil, qbError("无法连接 qBittorrent，请检查服务地址后重试")
	}
	req.Header = headers.Clone()
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := session.client.Do(req)
	if err != nil {
		return nil, qbError("无法连接 qBittorrent，请检查服务地址后重试")
	}
	defer resp.Body.Close()
	data, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		return nil, qbError("无法连接 qBittorrent，请检查服务地址后重试")
	}
	if resp.StatusCode >= 400 {
		detail := strings.TrimSpace(decodeText(data))
		if detail == "" {
			detail = "请检查 Web UI 地址、用户名和反向代理设置"
		}
		return nil, qbError("qBittorrent 拒绝登录（HTTP %d）：%s", resp.StatusCode, detail)
	}
	result := strings.TrimSpace(decodeText(data))
	if result == "Fails." {
		return nil, qbError("qBittorrent 用户名或密码错误")
	}
	// Some HTTPS reverse proxies strip the qB login body while preserving SID;
	// the authenticated API request is the authoritative verification.
	if result == "" {
		return session, nil
	}
	if result != "Ok." {
		shown := result
		if shown == "" {
			shown = "空响应"
		}
		return nil, qbError("qBittorrent 登录响应异常：%s", shown)
	}
	return session, nil
}

// request mirrors qbittorrent._request. data != nil selects POST and sends the
// already-encoded urlencoded body.
func (s *Session) request(method, path, form string, hasForm bool, timeout time.Duration) ([]byte, error) {
	target := s.baseURL + path
	var body io.Reader
	if hasForm {
		body = strings.NewReader(form)
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, qbError("无法连接 qBittorrent，请检查服务地址后重试")
	}
	req.Header = s.headers.Clone()
	if hasForm {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, qbError("无法连接 qBittorrent，请检查服务地址后重试")
	}
	defer resp.Body.Close()
	data, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		return nil, qbError("无法连接 qBittorrent，请检查服务地址后重试")
	}
	if resp.StatusCode >= 400 {
		detail := strings.TrimSpace(decodeText(data))
		if detail == "" {
			detail = "请检查认证方式与 Web UI 地址"
		}
		return nil, qbError("qBittorrent API 请求失败（HTTP %d）：%s", resp.StatusCode, detail)
	}
	return data, nil
}

// TestConnection mirrors qbittorrent.test_connection.
func TestConnection(settings Settings) (string, error) {
	session, err := Open(settings)
	if err != nil {
		return "", err
	}
	data, err := session.request(http.MethodGet, "/api/v2/app/version", "", false, qbAPITimeout)
	if err != nil {
		if strings.Contains(err.Error(), "HTTP 403") {
			return "", qbError("qBittorrent 未接受登录。请确认填写的是网页管理地址；如使用反向代理，请确保代理保留登录 Cookie（SID）。")
		}
		return "", err
	}
	return strings.TrimSpace(decodeText(data)), nil
}

// TorrentItem mirrors one qbittorrent.list_downloads output object. Field order
// matches the Python dict literal so JSON payloads stay byte-ordered.
type TorrentItem struct {
	Hash                string  `json:"hash"`
	Name                string  `json:"name"`
	Progress            float64 `json:"progress"`
	State               string  `json:"state"`
	Size                int64   `json:"size"`
	Seeds               int64   `json:"seeds"`
	Peers               int64   `json:"peers"`
	ETA                 int64   `json:"eta"`
	Popularity          float64 `json:"popularity"`
	AddedOn             int64   `json:"added_on"`
	CompletedOn         int64   `json:"completed_on"`
	DownloadSpeed       int64   `json:"download_speed"`
	UploadSpeed         int64   `json:"upload_speed"`
	DownloadLimit       int64   `json:"download_limit"`
	UploadLimit         int64   `json:"upload_limit"`
	Ratio               float64 `json:"ratio"`
	SeedingTime         int64   `json:"seeding_time"`
	InactiveSeedingTime int64   `json:"inactive_seeding_time"`
	Tags                any     `json:"tags"`
	Category            any     `json:"category"`
	ContentPath         any     `json:"content_path"`
}

// ListDownloads mirrors qbittorrent.list_downloads.
func ListDownloads(settings Settings) ([]TorrentItem, error) {
	session, err := Open(settings)
	if err != nil {
		return nil, err
	}
	data, err := session.request(http.MethodGet, "/api/v2/torrents/info?filter=all", "", false, qbAPITimeout)
	if err != nil {
		return nil, err
	}
	var raw any
	decoder := json.NewDecoder(strings.NewReader(decodeText(data)))
	decoder.UseNumber()
	if err := decoder.Decode(&raw); err != nil {
		return nil, qbError("qBittorrent 返回的下载列表格式无效")
	}
	records, ok := raw.([]any)
	if !ok {
		return nil, qbError("qBittorrent 返回的下载列表格式无效")
	}
	items := make([]TorrentItem, 0, len(records))
	for _, entry := range records {
		obj, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		items = append(items, torrentItemFrom(obj))
	}
	return items, nil
}

func torrentItemFrom(item map[string]any) TorrentItem {
	progress := round1(pyFloat(item["progress"]) * 100)
	contentPath := item["content_path"]
	if !pyjson.Truthy(contentPath) {
		contentPath = item["save_path"]
	}
	if !pyjson.Truthy(contentPath) {
		contentPath = ""
	}
	tags := any("")
	if value, ok := item["tags"]; ok {
		tags = value
	}
	category := any("")
	if value, ok := item["category"]; ok {
		category = value
	}
	return TorrentItem{
		Hash:                pyText(item["hash"], ""),
		Name:                pyText(item["name"], ""),
		Progress:            progress,
		State:               pyText(item["state"], ""),
		Size:                pyInt(item["size"]),
		Seeds:               pyInt(item["num_seeds"]),
		Peers:               pyInt(item["num_leechs"]),
		ETA:                 pyInt(item["eta"]),
		Popularity:          pyFloat(item["popularity"]),
		AddedOn:             pyInt(item["added_on"]),
		CompletedOn:         pyInt(item["completion_on"]),
		DownloadSpeed:       pyInt(item["dlspeed"]),
		UploadSpeed:         pyInt(item["upspeed"]),
		DownloadLimit:       pyInt(item["dl_limit"]),
		UploadLimit:         pyInt(item["up_limit"]),
		Ratio:               pyFloat(item["ratio"]),
		SeedingTime:         pyInt(item["seeding_time"]),
		InactiveSeedingTime: pyInt(item["inactive_seeding_time"]),
		Tags:                tags,
		Category:            category,
		ContentPath:         contentPath,
	}
}

func round1(value float64) float64 {
	return math.RoundToEven(value*10) / 10
}

// SetShareLimits mirrors qbittorrent.set_share_limits. rule values default to
// -1 when absent and are formatted like Python str() (urlencode).
func SetShareLimits(settings Settings, torrentHash string, rule map[string]any) error {
	session, err := Open(settings)
	if err != nil {
		return err
	}
	value := func(key string) any {
		if rule == nil {
			return -1
		}
		if v, ok := rule[key]; ok && v != nil {
			return v
		}
		return -1
	}
	form := encodeForm(
		kv{"hashes", torrentHash},
		kv{"ratioLimit", pyStr(value("ratio_limit"))},
		kv{"seedingTimeLimit", pyStr(value("seeding_time_limit"))},
		kv{"inactiveSeedingTimeLimit", pyStr(value("inactive_seeding_time_limit"))},
	)
	_, err = session.request(http.MethodPost, "/api/v2/torrents/setShareLimits", form, true, qbAPITimeout)
	return err
}

// SetTorrentTransferLimits mirrors qbittorrent.set_torrent_transfer_limits.
// Negative values mean unlimited (0 bytes).
func SetTorrentTransferLimits(settings Settings, torrentHash string, downloadLimitKiB, uploadLimitKiB int64) error {
	session, err := Open(settings)
	if err != nil {
		return err
	}
	downloadBytes := int64(0)
	if downloadLimitKiB >= 0 {
		downloadBytes = downloadLimitKiB * 1024
	}
	uploadBytes := int64(0)
	if uploadLimitKiB >= 0 {
		uploadBytes = uploadLimitKiB * 1024
	}
	form := encodeForm(kv{"hashes", torrentHash}, kv{"limit", strconv.FormatInt(downloadBytes, 10)})
	if _, err := session.request(http.MethodPost, "/api/v2/torrents/setDownloadLimit", form, true, qbAPITimeout); err != nil {
		return err
	}
	form = encodeForm(kv{"hashes", torrentHash}, kv{"limit", strconv.FormatInt(uploadBytes, 10)})
	_, err = session.request(http.MethodPost, "/api/v2/torrents/setUploadLimit", form, true, qbAPITimeout)
	return err
}

// DeleteTorrent mirrors qbittorrent.delete_torrent (keeps the files).
func DeleteTorrent(settings Settings, torrentHash string) error {
	session, err := Open(settings)
	if err != nil {
		return err
	}
	form := encodeForm(kv{"hashes", torrentHash}, kv{"deleteFiles", "false"})
	_, err = session.request(http.MethodPost, "/api/v2/torrents/delete", form, true, qbAPITimeout)
	return err
}

// AddOptions carries the qBittorrent /torrents/add form fields. Empty optional
// fields are omitted.
type AddOptions struct {
	URLs     string
	SavePath string
	Tags     string
	Category string
}

// AddTorrent adds one or more torrents (URLs or magnet links) through
// /api/v2/torrents/add.
func AddTorrent(settings Settings, opts AddOptions) error {
	session, err := Open(settings)
	if err != nil {
		return err
	}
	pairs := []kv{{"urls", opts.URLs}}
	if opts.SavePath != "" {
		pairs = append(pairs, kv{"savepath", opts.SavePath})
	}
	if opts.Tags != "" {
		pairs = append(pairs, kv{"tags", opts.Tags})
	}
	if opts.Category != "" {
		pairs = append(pairs, kv{"category", opts.Category})
	}
	_, err = session.request(http.MethodPost, "/api/v2/torrents/add", encodeForm(pairs...), true, qbAPITimeout)
	return err
}

// RecheckTorrent asks qBittorrent to recheck the given hashes.
func RecheckTorrent(settings Settings, hashes string) error {
	session, err := Open(settings)
	if err != nil {
		return err
	}
	_, err = session.request(http.MethodPost, "/api/v2/torrents/recheck", encodeForm(kv{"hashes", hashes}), true, qbAPITimeout)
	return err
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

type kv struct {
	Key   string
	Value string
}

// encodeForm builds an application/x-www-form-urlencoded body preserving the
// pair order (urlencode over a Python dict keeps insertion order).
func encodeForm(pairs ...kv) string {
	parts := make([]string, 0, len(pairs))
	for _, pair := range pairs {
		parts = append(parts, url.QueryEscape(pair.Key)+"="+url.QueryEscape(pair.Value))
	}
	return strings.Join(parts, "&")
}

// decodeText mirrors bytes.decode("utf-8", errors="replace").
func decodeText(data []byte) string {
	return strings.ToValidUTF8(string(data), "\uFFFD")
}

// pyStr mirrors Python str() for the scalar values that can arrive in
// settings/rules (ints, floats, bools, JSON literals, strings).
func pyStr(value any) string {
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
	case pyjson.Number:
		return string(v)
	case json.Number:
		return string(v)
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case float64:
		return pyjson.FormatFloat(v)
	default:
		return fmt.Sprint(v)
	}
}

// pyText mirrors `str(item.get(key) or "")` for string-ish fields.
func pyText(value any, fallback string) string {
	if !pyjson.Truthy(value) {
		return fallback
	}
	if s, ok := value.(string); ok {
		return s
	}
	return pyStr(value)
}

func pyFloat(value any) float64 {
	switch v := value.(type) {
	case bool:
		if v {
			return 1
		}
		return 0
	case json.Number:
		f, err := v.Float64()
		if err != nil {
			return 0
		}
		return f
	case pyjson.Number:
		f, err := strconv.ParseFloat(string(v), 64)
		if err != nil {
			return 0
		}
		return f
	case float64:
		return v
	case int:
		return float64(v)
	case int64:
		return float64(v)
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return 0
		}
		return f
	default:
		return 0
	}
}

func pyInt(value any) int64 {
	switch v := value.(type) {
	case bool:
		if v {
			return 1
		}
		return 0
	case json.Number:
		if i, err := v.Int64(); err == nil {
			return i
		}
		f, err := v.Float64()
		if err != nil {
			return 0
		}
		return int64(f)
	case pyjson.Number:
		if i, err := strconv.ParseInt(string(v), 10, 64); err == nil {
			return i
		}
		f, err := strconv.ParseFloat(string(v), 64)
		if err != nil {
			return 0
		}
		return int64(f)
	case float64:
		return int64(v)
	case int:
		return int64(v)
	case int64:
		return v
	case string:
		text := strings.TrimSpace(v)
		if text == "" {
			return 0
		}
		if i, err := strconv.ParseInt(text, 10, 64); err == nil {
			return i
		}
		if f, err := strconv.ParseFloat(text, 64); err == nil {
			return int64(f)
		}
		return 0
	default:
		return 0
	}
}
