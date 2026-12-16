package sidecar

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// CookieCloudError is a user-facing CookieCloud synchronization error.
type CookieCloudError struct{ Message string }

func (e *CookieCloudError) Error() string { return e.Message }

func cookieCloudErr(format string, args ...any) error {
	return &CookieCloudError{Message: fmt.Sprintf(format, args...)}
}

// CookieCloudSettings mirrors storage.get_cookiecloud_settings.
type CookieCloudSettings struct {
	Enabled             bool
	ServerURL           string
	UUID                string
	Password            string
	CryptoType          string
	SyncIntervalMinutes int
}

func (s CookieCloudSettings) cryptoType() string {
	if strings.TrimSpace(s.CryptoType) == "" {
		return "auto"
	}
	return strings.TrimSpace(s.CryptoType)
}

func (s CookieCloudSettings) intervalMinutes() int {
	if s.SyncIntervalMinutes <= 0 {
		return 30
	}
	return s.SyncIntervalMinutes
}

// CookieCloudURL mirrors cookiecloud.cookiecloud_url.
func CookieCloudURL(serverURL, uuid string) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(serverURL), "/")
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		return "", cookieCloudErr("CookieCloud 服务地址必须以 http:// 或 https:// 开头")
	}
	if strings.TrimSpace(uuid) == "" {
		return "", cookieCloudErr("请填写 CookieCloud UUID")
	}
	return base + "/get/" + url.PathEscape(strings.TrimSpace(uuid)), nil
}

// CookieEntry is the normalized browser metadata entry.
type CookieEntry struct {
	Value    string  `json:"value"`
	Domain   string  `json:"domain"`
	Path     string  `json:"path"`
	Expires  any     `json:"expires"`
	Secure   bool    `json:"secure"`
	HTTPOnly bool    `json:"httpOnly"`
	SameSite *string `json:"sameSite"`
}

// Cookies is the domain-keyed CookieCloud collection.
type Cookies map[string]map[string]CookieEntry

func cookieExpiry(item map[string]any) any {
	if session, ok := item["session"].(bool); ok && session {
		return nil
	}
	raw, ok := item["expires"]
	if !ok || raw == nil {
		raw = item["expirationDate"]
	}
	if raw == nil {
		return nil
	}
	if _, isBool := raw.(bool); isBool {
		return nil
	}
	var value float64
	switch v := raw.(type) {
	case float64:
		value = v
	case int64:
		value = float64(v)
	case int:
		value = float64(v)
	case json.Number:
		f, err := v.Float64()
		if err != nil {
			return nil
		}
		value = f
	case string:
		parsed, err := parseFloatStrict(v)
		if err != nil {
			return nil
		}
		value = parsed
	default:
		return nil
	}
	if value <= 0 {
		return nil
	}
	if value == float64(int64(value)) {
		return int64(value)
	}
	return value
}

func parseFloatStrict(v string) (float64, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, errors.New("empty")
	}
	return strconv.ParseFloat(v, 64)
}

// DecryptECB decrypts AES-128-ECB + PKCS7 payloads (the CookieCloud variant
// advertised in plan §7.7), keyed like the fixed-IV path: the first 16 hex
// characters of md5("uuid-password"). Trailing padding is validated strictly
// and trimmed tolerantly when a legacy server omitted it.
func DecryptECB(encrypted, uuid, password string) (map[string]any, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encrypted))
	if err != nil {
		return nil, err
	}
	key := []byte(hex.EncodeToString(md5Of([]byte(fmt.Sprintf("%s-%s", uuid, password))))[:16])
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 || len(raw)%aes.BlockSize != 0 {
		return nil, errors.New("invalid ciphertext length")
	}
	plain := make([]byte, len(raw))
	for offset := 0; offset < len(raw); offset += aes.BlockSize {
		block.Decrypt(plain[offset:offset+aes.BlockSize], raw[offset:offset+aes.BlockSize])
	}
	unpadded := UnpadPKCS7Tolerant(plain)
	return parseJSONObject(unpadded)
}

func cookieEntry(host string, rawDomain any, item map[string]any, name string, value any) CookieEntry {
	domain := ""
	if rawDomain != nil {
		domain = strings.TrimSpace(strings.ToLower(fmt.Sprint(rawDomain)))
	}
	if domain == "" {
		domain = host
	}
	path := "/"
	if p, ok := item["path"]; ok && p != nil {
		if t := strings.TrimSpace(fmt.Sprint(p)); t != "" {
			path = t
		}
	}
	var sameSite *string
	if ss, ok := item["sameSite"]; ok && ss != nil {
		if t := strings.TrimSpace(fmt.Sprint(ss)); t != "" {
			sameSite = &t
		}
	}
	valStr := ""
	if value != nil {
		valStr = fmt.Sprint(value)
	}
	return CookieEntry{
		Value: valStr, Domain: domain, Path: path, Expires: cookieExpiry(item),
		Secure: truthy(item["secure"]), HTTPOnly: truthy(item["httpOnly"]), SameSite: sameSite,
	}
}

// CookieValue reads a cookie value from metadata entries and legacy flat
// strings alike (cookiecloud.cookie_value).
func CookieValue(entry any) string {
	switch t := entry.(type) {
	case CookieEntry:
		return t.Value
	case *CookieEntry:
		if t == nil {
			return ""
		}
		return t.Value
	case map[string]any:
		if v, ok := t["value"]; ok && v != nil {
			return fmt.Sprint(v)
		}
		return ""
	case nil:
		return ""
	default:
		return fmt.Sprint(t)
	}
}

// NormalizeCookiePairs mirrors cookiecloud._cookie_pairs.
func NormalizeCookiePairs(cookieData any) Cookies {
	result := Cookies{}
	add := func(domain any, item any) {
		m, ok := item.(map[string]any)
		if !ok {
			return
		}
		rawDomain := domain
		if d, ok := m["domain"]; ok && d != nil && fmt.Sprint(d) != "" {
			rawDomain = d
		}
		host := strings.TrimLeft(strings.TrimSpace(strings.ToLower(fmt.Sprint(rawDomain))), ".")
		name := strings.TrimSpace(fmt.Sprint(m["name"]))
		value, hasValue := m["value"]
		if host != "" && name != "" && hasValue && value != nil {
			if result[host] == nil {
				result[host] = map[string]CookieEntry{}
			}
			result[host][name] = cookieEntry(host, rawDomain, m, name, value)
		}
	}
	switch data := cookieData.(type) {
	case map[string]any:
		for domain, entries := range data {
			switch e := entries.(type) {
			case map[string]any:
				if _, hasName := e["name"]; hasName {
					add(domain, e)
					continue
				}
				for name, value := range e {
					if vm, ok := value.(map[string]any); ok {
						if _, has := vm["name"]; !has {
							copied := map[string]any{}
							for k, v := range vm {
								copied[k] = v
							}
							copied["name"] = name
							add(domain, copied)
						} else {
							add(domain, vm)
						}
					} else if value != nil {
						host := strings.TrimLeft(strings.TrimSpace(strings.ToLower(fmt.Sprint(domain))), ".")
						nameStr := strings.TrimSpace(fmt.Sprint(name))
						if host != "" && nameStr != "" {
							if result[host] == nil {
								result[host] = map[string]CookieEntry{}
							}
							result[host][nameStr] = cookieEntry(host, domain, map[string]any{}, nameStr, value)
						}
					}
				}
			case []any:
				for _, entry := range e {
					add(domain, entry)
				}
			}
		}
	case []any:
		for _, entry := range data {
			add("", entry)
		}
	}
	for domain, cookies := range result {
		if len(cookies) == 0 {
			delete(result, domain)
		}
	}
	return result
}

// NormalizeCookieEntry returns complete metadata from CookieCloud or legacy flat input.
func NormalizeCookieEntry(domain, name string, entry any) CookieEntry {
	host := strings.TrimLeft(strings.TrimSpace(strings.ToLower(domain)), ".")
	if m, ok := entry.(map[string]any); ok {
		rawDomain := domain
		if d, ok := m["domain"]; ok && d != nil && fmt.Sprint(d) != "" {
			rawDomain = fmt.Sprint(d)
		}
		value := m["value"]
		if value == nil {
			value = ""
		}
		return cookieEntry(host, rawDomain, m, name, value)
	}
	return cookieEntry(host, domain, map[string]any{}, name, entry)
}

// UnpadPKCS7 mirrors cookiecloud._unpad_pkcs7 (strict validation).
func UnpadPKCS7(data []byte) ([]byte, error) {
	if len(data) == 0 {
		return nil, errors.New("empty plaintext")
	}
	size := int(data[len(data)-1])
	if size < 1 || size > aes.BlockSize || len(data) < size {
		return nil, errors.New("invalid padding")
	}
	for _, b := range data[len(data)-size:] {
		if int(b) != size {
			return nil, errors.New("invalid padding")
		}
	}
	return data[:len(data)-size], nil
}

// UnpadPKCS7Tolerant trims valid padding and returns the input unchanged when
// trailing padding is absent or malformed (defensive unpad for legacy servers).
func UnpadPKCS7Tolerant(data []byte) []byte {
	if out, err := UnpadPKCS7(data); err == nil {
		return out
	}
	return data
}

func md5Of(data []byte) []byte {
	sum := md5.Sum(data)
	return sum[:]
}

func decryptCBC(key, iv, ciphertext []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	if len(ciphertext) == 0 || len(ciphertext)%aes.BlockSize != 0 {
		return nil, errors.New("invalid ciphertext length")
	}
	plain := make([]byte, len(ciphertext))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(plain, ciphertext)
	return plain, nil
}

func parseJSONObject(plaintext []byte) (map[string]any, error) {
	var result any
	dec := json.NewDecoder(bytes.NewReader(plaintext))
	dec.UseNumber()
	if err := dec.Decode(&result); err != nil {
		return nil, err
	}
	obj, ok := result.(map[string]any)
	if !ok {
		return nil, errors.New("decrypted data is not an object")
	}
	return obj, nil
}

// DecryptLegacy mirrors cookiecloud._decrypt_legacy (CryptoJS dynamic IV,
// AES-256-CBC with md5 key derivation from "uuid-password").
func DecryptLegacy(encrypted, uuid, password string) (map[string]any, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encrypted))
	if err != nil {
		return nil, err
	}
	if len(raw) < 32 || string(raw[:8]) != "Salted__" {
		return nil, errors.New("invalid CryptoJS dynamic-IV payload")
	}
	salt := raw[8:16]
	ciphertext := raw[16:]
	passHash := md5Of([]byte(fmt.Sprintf("%s-%s", uuid, password)))
	passphrase := []byte(hex.EncodeToString(passHash)[:16])
	var keyIV []byte
	var previous []byte
	for len(keyIV) < 48 {
		h := md5.New()
		h.Write(previous)
		h.Write(passphrase)
		h.Write(salt)
		previous = h.Sum(nil)
		keyIV = append(keyIV, previous...)
	}
	plain, err := decryptCBC(keyIV[:32], keyIV[32:48], ciphertext)
	if err != nil {
		return nil, err
	}
	unpadded, err := UnpadPKCS7(plain)
	if err != nil {
		return nil, err
	}
	return parseJSONObject(unpadded)
}

// DecryptFixedIV mirrors cookiecloud._decrypt_fixed_iv (AES-128-CBC zero IV).
func DecryptFixedIV(encrypted, uuid, password string) (map[string]any, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encrypted))
	if err != nil {
		return nil, err
	}
	key := []byte(hex.EncodeToString(md5Of([]byte(fmt.Sprintf("%s-%s", uuid, password))))[:16])
	plain, err := decryptCBC(key, make([]byte, 16), raw)
	if err != nil {
		return nil, err
	}
	unpadded, err := UnpadPKCS7(plain)
	if err != nil {
		return nil, err
	}
	return parseJSONObject(unpadded)
}

// DecodePayload mirrors cookiecloud._decode_payload.
func DecodePayload(body []byte, uuid, password, configuredCryptoType string) (map[string]any, error) {
	var payload any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&payload); err != nil {
		text := strings.TrimSpace(string(body))
		if err2 := json.Unmarshal([]byte(text), &payload); err2 != nil {
			payload = map[string]any{"encrypted": text}
		}
	}
	if s, ok := payload.(string); ok {
		payload = map[string]any{"encrypted": s}
	}
	m, ok := payload.(map[string]any)
	if !ok {
		return nil, cookieCloudErr("CookieCloud 返回的数据格式无效")
	}
	encRaw, hasEnc := m["encrypted"]
	if !hasEnc || encRaw == nil || fmt.Sprint(encRaw) == "" {
		return m, nil
	}
	cryptoType := configuredCryptoType
	if cryptoType == "" || cryptoType == "auto" {
		cryptoType = "legacy"
		if v, ok := m["crypto_type"]; ok && fmt.Sprint(v) != "" {
			cryptoType = fmt.Sprint(v)
		}
	}
	var result map[string]any
	var err error
	if cryptoType == "aes-128-cbc-fixed" {
		result, err = DecryptFixedIV(fmt.Sprint(encRaw), uuid, password)
	} else {
		result, err = DecryptLegacy(fmt.Sprint(encRaw), uuid, password)
	}
	if err != nil {
		label := "CryptoJS（动态 IV）"
		if cryptoType == "aes-128-cbc-fixed" {
			label = "AES-128-CBC（固定 IV）"
		}
		return nil, cookieCloudErr("CookieCloud %s 解密失败，请检查 UUID、密码和加密类型", label)
	}
	return result, nil
}

// FetchCookieCloud mirrors cookiecloud.fetch_cookiecloud. The HTTP client is
// injectable for tests; nil uses a 15s default client.
func FetchCookieCloud(settings CookieCloudSettings, timeout time.Duration, client *http.Client) (Cookies, error) {
	if strings.TrimSpace(settings.ServerURL) == "" || strings.TrimSpace(settings.UUID) == "" || settings.Password == "" {
		return nil, cookieCloudErr("请完整填写 CookieCloud 服务地址、UUID 和密码")
	}
	endpoint, err := CookieCloudURL(settings.ServerURL, settings.UUID)
	if err != nil {
		return nil, err
	}
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	if client == nil {
		client = &http.Client{Timeout: timeout}
	}
	resp, err := client.Get(endpoint)
	if err != nil {
		return nil, cookieCloudErr("无法连接 CookieCloud：网络请求失败")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return nil, cookieCloudErr("无法连接 CookieCloud：HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, cookieCloudErr("无法连接 CookieCloud：网络请求失败")
	}
	payload, err := DecodePayload(body, settings.UUID, settings.Password, settings.cryptoType())
	if err != nil {
		return nil, err
	}
	cookieData, ok := payload["cookie_data"]
	if !ok || cookieData == nil {
		if data, ok := payload["data"]; ok {
			switch data.(type) {
			case map[string]any, []any:
				cookieData = data
			}
		}
	}
	cookies := NormalizeCookiePairs(cookieData)
	if len(cookies) == 0 {
		message := "CookieCloud 未返回可用 Cookie"
		for _, key := range []string{"message", "msg"} {
			if v, ok := payload[key]; ok && fmt.Sprint(v) != "" {
				message = fmt.Sprint(v)
				break
			}
		}
		return nil, cookieCloudErr("%s", message)
	}
	return cookies, nil
}

// CookieCloudSummary mirrors cookiecloud_summary.
func CookieCloudSummary(cookies Cookies) (domains, count int) {
	domains = len(cookies)
	for _, values := range cookies {
		count += len(values)
	}
	return domains, count
}

// WriteCookieCloudSnapshot writes the per-task snapshot consumed by the
// Python worker via JAVSP_COOKIECLOUD_FILE
// (data/task-cookiecloud/<task_id>.json).
func WriteCookieCloudSnapshot(dataDir, taskID string, cookies Cookies) (string, error) {
	dir := filepath.Join(dataDir, "task-cookiecloud")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	payload, err := encodeJSONCompact(cookies)
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, taskID+".json")
	if err := WriteFileAtomic(path, payload, 0o600); err != nil {
		return "", err
	}
	return path, nil
}

// CookieCloudSync is the process-wide snapshot cache (cookiecloud._snapshot).
type CookieCloudSync struct {
	mu              sync.Mutex
	dataDir         string
	identity        string
	nextAttempt     float64
	lastSuccess     float64
	lastAttempt     float64
	lastError       string
	data            Cookies
	now             func() float64
	fetch           func(CookieCloudSettings, time.Duration) (Cookies, error)
	settingsChanged func() CookieCloudSettings
}

// NewCookieCloudSync creates the sync state machine. settingsProvider returns
// the current effective settings (identity check detects mid-flight changes).
func NewCookieCloudSync(dataDir string, settingsProvider func() CookieCloudSettings) *CookieCloudSync {
	return &CookieCloudSync{
		dataDir: dataDir, now: func() float64 { return float64(time.Now().UnixNano()) / 1e9 },
		fetch:           func(s CookieCloudSettings, t time.Duration) (Cookies, error) { return FetchCookieCloud(s, t, nil) },
		settingsChanged: settingsProvider,
	}
}

func (c *CookieCloudSync) identityFor(settings CookieCloudSettings) string {
	values := []any{
		c.dataDir, settings.Enabled, settings.ServerURL, settings.UUID,
		settings.Password, settings.CryptoType, settings.SyncIntervalMinutes,
	}
	payload, _ := json.Marshal(values)
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

func (c *CookieCloudSync) ensureIdentityLocked(settings CookieCloudSettings) {
	identity := c.identityFor(settings)
	if c.identity != identity {
		c.identity = identity
		c.nextAttempt = 0
		c.lastSuccess = 0
		c.lastAttempt = 0
		c.lastError = ""
		c.data = nil
	}
}

func (c *CookieCloudSync) timestamp(epoch float64) string {
	if epoch == 0 {
		return ""
	}
	return time.Unix(int64(epoch), 0).UTC().Format(time.RFC3339Nano)
}

// SyncStatus mirrors cookiecloud.sync_status.
func (c *CookieCloudSync) SyncStatus() map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	settings := c.settingsChanged()
	c.ensureIdentityLocked(settings)
	domains, count := CookieCloudSummary(c.data)
	next := ""
	if settings.Enabled {
		next = c.timestamp(c.nextAttempt)
	}
	return map[string]any{
		"last_sync_at":    c.timestamp(c.lastSuccess),
		"last_attempt_at": c.timestamp(c.lastAttempt),
		"next_sync_at":    next,
		"last_error":      c.lastError,
		"domains":         domains,
		"cookies":         count,
	}
}

// SyncedCookies mirrors cookiecloud.get_synced_cookies.
func (c *CookieCloudSync) SyncedCookies(settings CookieCloudSettings, force bool, timeout time.Duration) (Cookies, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ensureIdentityLocked(settings)
	if !settings.Enabled {
		return Cookies{}, nil
	}
	now := c.now()
	if !force && now < c.nextAttempt {
		if c.lastError != "" {
			return nil, cookieCloudErr("%s", c.lastError)
		}
		return cloneCookies(c.data), nil
	}
	c.lastAttempt = now
	cookies, err := c.fetch(settings, timeout)
	if err != nil {
		message := "CookieCloud 同步失败，请测试连接并检查服务设置；一分钟后重试"
		if c.identity == c.identityFor(settings) {
			c.lastError = message
			c.nextAttempt = c.now() + 60
		}
		return nil, cookieCloudErr("%s", message)
	}
	latest := settings
	if c.settingsChanged != nil {
		latest = c.settingsChanged()
	}
	if c.identityFor(latest) != c.identity {
		return nil, cookieCloudErr("CookieCloud 配置已更改，请重新同步")
	}
	if c.identity != c.identityFor(settings) {
		return nil, cookieCloudErr("CookieCloud 配置已更改，请重新同步")
	}
	now = c.now()
	c.data = cookies
	c.lastSuccess = now
	c.lastError = ""
	c.nextAttempt = now + float64(settings.intervalMinutes())*60
	return cloneCookies(cookies), nil
}

func cloneCookies(cookies Cookies) Cookies {
	out := Cookies{}
	for domain, values := range cookies {
		out[domain] = map[string]CookieEntry{}
		for name, entry := range values {
			out[domain][name] = entry
		}
	}
	return out
}

// SchedulerTick mirrors cookiecloud.scheduler_tick.
func (c *CookieCloudSync) SchedulerTick() {
	c.mu.Lock()
	settings := c.settingsChanged()
	c.ensureIdentityLocked(settings)
	due := settings.Enabled && c.now() >= c.nextAttempt
	c.mu.Unlock()
	if due {
		_, _ = c.SyncedCookies(settings, false, 15*time.Second)
	}
}

// SortedDomains returns domain names in deterministic order (helpers/tests).
func (c *CookieCloudSync) SortedDomains() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	names := make([]string, 0, len(c.data))
	for name := range c.data {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
