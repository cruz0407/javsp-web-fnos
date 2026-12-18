package sidecar

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"javsp-go/internal/contracts/pyjson"
)

// Extension API (extension_api.py): Chrome MV3 JavDB backfill helper.
const (
	ExtensionDraftTTLSeconds = 600
	ExtensionMaxDrafts       = 1024
	ExtensionMaxIDs          = 200
	ExtensionMaxIdentifier   = 80
	ExtensionMaxLabel        = 120
	ExtensionMaxLabels       = 100
	ExtensionMaxTitle        = 1000
	ExtensionMaxCover        = 512
	ExtensionCoverError      = "封面请使用 JavDB 图片地址，或留空使用刮削结果"
	ExtensionIdentifierError = "番号格式无效，请核对并修正，例如 ABC-123"
	ExtensionDraftGoneError  = "回填草稿已过期、已使用或不属于当前登录，请从 JavDB 重新回填"
	ExtensionDraftFullError  = "待回填项目过多，请稍后重试"
	ExtensionLibraryError    = "媒体库暂不可用，请检查 NAS 和媒体服务器连接"
)

var (
	extensionFC2RE      = regexp.MustCompile(`^FC2[-_ ]*(?:PPV[-_ ]*)?(\d+)$`)
	extensionIdentRE    = regexp.MustCompile(`^(?:[A-Z0-9]+[-_])+[A-Z0-9]*\d[A-Z0-9]*$`)
	extensionCoverURLRE = regexp.MustCompile(`^https://c0[12]\.javdb\.com/[A-Za-z0-9/_.-]+$`)
)

// NormalizeExtensionIdentifier mirrors extension_api.normalize_identifier.
func NormalizeExtensionIdentifier(value string) string {
	code := strings.ToUpper(strings.TrimSpace(value))
	if m := extensionFC2RE.FindStringSubmatch(code); m != nil {
		return "FC2-" + m[1]
	}
	return code
}

// ValidateExtensionIdentifier mirrors validate_identifier.
func ValidateExtensionIdentifier(value string) (string, error) {
	code := NormalizeExtensionIdentifier(value)
	if !extensionIdentRE.MatchString(code) {
		return "", errors.New(ExtensionIdentifierError)
	}
	return code, nil
}

// BackfillMetadata is the frozen extension draft payload.
type BackfillMetadata struct {
	DVDID   string   `json:"dvdid"`
	Title   string   `json:"title"`
	Actress []string `json:"actress"`
	Genre   []string `json:"genre"`
	Cover   string   `json:"cover"`
}

// ValidateBackfillMetadata mirrors pydantic BackfillMetadata (extra forbid,
// strip whitespace, list length limits, dvdid/cover validators).
func ValidateBackfillMetadata(raw map[string]json.RawMessage) (BackfillMetadata, error) {
	allowed := map[string]bool{"dvdid": true, "title": true, "actress": true, "genre": true, "cover": true}
	for key := range raw {
		if !allowed[key] {
			return BackfillMetadata{}, fmt.Errorf("此配置项不受支持，请检查名称")
		}
	}
	var out BackfillMetadata
	if v, ok := raw["dvdid"]; ok {
		if err := json.Unmarshal(v, &out.DVDID); err != nil {
			return out, errors.New("请输入文本")
		}
	}
	out.DVDID = strings.TrimSpace(out.DVDID)
	if out.DVDID == "" {
		return out, errors.New("此项不能为空")
	}
	if len(out.DVDID) > ExtensionMaxIdentifier {
		return out, errors.New("最多填写 80 个字符")
	}
	code, err := ValidateExtensionIdentifier(out.DVDID)
	if err != nil {
		return out, err
	}
	out.DVDID = code
	if v, ok := raw["title"]; ok {
		if err := json.Unmarshal(v, &out.Title); err != nil {
			return out, errors.New("请输入文本")
		}
	}
	out.Title = strings.TrimSpace(out.Title)
	if len([]rune(out.Title)) > ExtensionMaxTitle {
		return out, errors.New("最多填写 1000 个字符")
	}
	for _, field := range []string{"actress", "genre"} {
		values, err := decodeLabelList(raw[field])
		if err != nil {
			return out, err
		}
		if field == "actress" {
			out.Actress = values
		} else {
			out.Genre = values
		}
	}
	if v, ok := raw["cover"]; ok {
		if err := json.Unmarshal(v, &out.Cover); err != nil {
			return out, errors.New("请输入文本")
		}
	}
	out.Cover = strings.TrimSpace(out.Cover)
	if len(out.Cover) > ExtensionMaxCover {
		return out, errors.New("最多填写 512 个字符")
	}
	if out.Cover != "" && !extensionCoverURLRE.MatchString(out.Cover) {
		return out, errors.New(ExtensionCoverError)
	}
	return out, nil
}

func decodeLabelList(raw json.RawMessage) ([]string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return []string{}, nil
	}
	var values []string
	if err := json.Unmarshal(raw, &values); err != nil {
		return nil, errors.New("请填写列表，例如 [第一项, 第二项]")
	}
	if values == nil {
		values = []string{}
	}
	if len(values) > ExtensionMaxLabels {
		return nil, errors.New("最多填写 100 项")
	}
	out := make([]string, len(values))
	for i, item := range values {
		trimmed := strings.TrimSpace(item)
		if trimmed == "" {
			return nil, errors.New("至少填写 1 个字符")
		}
		if len([]rune(trimmed)) > ExtensionMaxLabel {
			return nil, errors.New("最多填写 120 个字符")
		}
		out[i] = trimmed
	}
	return out, nil
}

func extensionSessionDigest(cookie string) []byte {
	sum := sha256.Sum256([]byte(cookie))
	return sum[:]
}

type extensionDraft struct {
	expires float64
	digest  []byte
	body    BackfillMetadata
}

// DraftStore is the in-memory backfill draft table bound to the session
// cookie (extension_api._drafts: key -> (expiry, session_digest, payload)).
type DraftStore struct {
	mu     sync.Mutex
	drafts map[string]extensionDraft
	now    func() float64
}

func NewDraftStore() *DraftStore {
	return &DraftStore{
		drafts: map[string]extensionDraft{},
		now:    func() float64 { return float64(time.Now().UnixNano()) / 1e9 },
	}
}

func (s *DraftStore) SetClock(now func() float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if now != nil {
		s.now = now
	}
}

func randomURLToken(nbytes int) string {
	buf := make([]byte, nbytes)
	_, _ = rand.Read(buf)
	return base64.RawURLEncoding.EncodeToString(buf)
}

// Create stores a draft and returns its key; enforces TTL cleanup and the
// 1024-entry cap.
func (s *DraftStore) Create(cookie string, body BackfillMetadata) (string, error) {
	now := s.now()
	key := randomURLToken(32)
	s.mu.Lock()
	defer s.mu.Unlock()
	for existing, record := range s.drafts {
		if record.expires <= now {
			delete(s.drafts, existing)
		}
	}
	if len(s.drafts) >= ExtensionMaxDrafts {
		return "", errors.New(ExtensionDraftFullError)
	}
	s.drafts[key] = extensionDraft{expires: now + ExtensionDraftTTLSeconds, digest: extensionSessionDigest(cookie), body: body}
	return key, nil
}

// Consume validates binding to the current session cookie and removes the
// draft atomically. Constant-time digest comparison mirrors secrets.compare_digest.
func (s *DraftStore) Consume(key, cookie string) (BackfillMetadata, error) {
	now := s.now()
	digest := extensionSessionDigest(cookie)
	s.mu.Lock()
	defer s.mu.Unlock()
	record, ok := s.drafts[key]
	if !ok || record.expires <= now || subtle.ConstantTimeCompare(record.digest, digest) != 1 {
		return BackfillMetadata{}, errors.New(ExtensionDraftGoneError)
	}
	delete(s.drafts, key)
	return record.body, nil
}

// ExtensionAPI provides the three retained extension endpoints.
// Auth returns the current session token (cookie value) and whether a user is
// authenticated; Owned returns the library's canonical identifiers and an
// availability error (media library unreachable -> 503).
type ExtensionAPI struct {
	Drafts *DraftStore
	Auth   func(r *http.Request) (sessionToken string, ok bool)
	Owned  func() (identifiers []string, err error)
}

type ownedRequest struct {
	IDs []string `json:"ids"`
}

func (a *ExtensionAPI) requireSession(w http.ResponseWriter, r *http.Request) (string, bool) {
	if a.Auth == nil {
		writeError(w, http.StatusUnauthorized, "未登录")
		return "", false
	}
	token, ok := a.Auth(r)
	if !ok || token == "" {
		writeError(w, http.StatusUnauthorized, "未登录")
		return "", false
	}
	return token, true
}

// OwnedHandler serves POST /api/extension/owned.
func (a *ExtensionAPI) OwnedHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if _, ok := a.requireSession(w, r); !ok {
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			writeError(w, http.StatusUnprocessableEntity, ExtensionIdentifierError)
			return
		}
		var req ownedRequest
		if err := json.Unmarshal(body, &req); err != nil {
			writeError(w, http.StatusUnprocessableEntity, "请填写列表，例如 [第一项, 第二项]")
			return
		}
		if len(req.IDs) < 1 {
			writeError(w, http.StatusUnprocessableEntity, "至少填写 1 项")
			return
		}
		if len(req.IDs) > ExtensionMaxIDs {
			writeError(w, http.StatusUnprocessableEntity, "最多填写 200 项")
			return
		}
		requested := map[string]bool{}
		for _, identifier := range req.IDs {
			if len(identifier) > ExtensionMaxIdentifier {
				writeError(w, http.StatusUnprocessableEntity, "最多填写 80 个字符")
				return
			}
			code, err := ValidateExtensionIdentifier(identifier)
			if err != nil {
				writeError(w, http.StatusUnprocessableEntity, err.Error())
				return
			}
			requested[code] = true
		}
		if a.Owned == nil {
			writeError(w, http.StatusServiceUnavailable, ExtensionLibraryError)
			return
		}
		identifiers, err := a.Owned()
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, ExtensionLibraryError)
			return
		}
		owned := []string{}
		for _, identifier := range identifiers {
			if requested[identifier] {
				owned = append(owned, identifier)
			}
		}
		sort.Strings(owned)
		owned = uniqueStrings(owned)
		writeJSONNoStore(w, http.StatusOK, map[string]any{"owned": owned})
	}
}

func uniqueStrings(sorted []string) []string {
	out := sorted[:0]
	var previous string
	for i, item := range sorted {
		if i > 0 && item == previous {
			continue
		}
		previous = item
		out = append(out, item)
	}
	return out
}

// CreateDraftHandler serves POST /api/extension/drafts (201).
func (a *ExtensionAPI) CreateDraftHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		cookie, ok := a.requireSession(w, r)
		if !ok {
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			writeError(w, http.StatusUnprocessableEntity, "填写内容不符合要求，请检查此项的格式和取值")
			return
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(body, &raw); err != nil {
			writeError(w, http.StatusUnprocessableEntity, "填写内容不符合要求，请检查此项的格式和取值")
			return
		}
		meta, err := ValidateBackfillMetadata(raw)
		if err != nil {
			writeError(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
		store := a.Drafts
		if store == nil {
			store = defaultDraftStore
		}
		key, err := store.Create(cookie, meta)
		if err != nil {
			status := http.StatusBadRequest
			if err.Error() == ExtensionDraftFullError {
				status = http.StatusTooManyRequests
			}
			writeError(w, status, err.Error())
			return
		}
		writeJSONNoStore(w, http.StatusCreated, map[string]any{"draft": key})
	}
}

// ConsumeDraftHandler serves POST /api/extension/drafts/{key}.
func (a *ExtensionAPI) ConsumeDraftHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		cookie, ok := a.requireSession(w, r)
		if !ok {
			return
		}
		key := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/extension/drafts/"), "/")
		if key == "" {
			writeError(w, http.StatusGone, ExtensionDraftGoneError)
			return
		}
		store := a.Drafts
		if store == nil {
			store = defaultDraftStore
		}
		meta, err := store.Consume(key, cookie)
		if err != nil {
			writeError(w, http.StatusGone, err.Error())
			return
		}
		writeJSONNoStore(w, http.StatusOK, pyjson.NewOrderedMap().
			Set("dvdid", meta.DVDID).Set("title", meta.Title).Set("actress", meta.Actress).
			Set("genre", meta.Genre).Set("cover", meta.Cover))
	}
}

var defaultDraftStore = NewDraftStore()

// RegisterExtensionRoutes mounts /api/extension/* on mux.
func (a *ExtensionAPI) RegisterExtensionRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/extension/owned", a.OwnedHandler())
	mux.HandleFunc("/api/extension/drafts", a.CreateDraftHandler())
	mux.HandleFunc("/api/extension/drafts/", a.ConsumeDraftHandler())
}
