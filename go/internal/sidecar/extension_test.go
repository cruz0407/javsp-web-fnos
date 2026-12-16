package sidecar

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestExtensionIdentifierContract(t *testing.T) {
	cases := map[string]string{
		"abc-123":           "ABC-123",
		" FC2-PPV-1234567 ": "FC2-1234567",
		"fc2_12345":         "FC2-12345",
		"Heydouga-1234":     "HEYDOUGA-1234",
	}
	for input, want := range cases {
		got, err := ValidateExtensionIdentifier(input)
		if err != nil || got != want {
			t.Errorf("ValidateExtensionIdentifier(%q) = %q, %v; want %q", input, got, err, want)
		}
	}
	for _, bad := range []string{"", "ABC", "---", "abc def"} {
		if _, err := ValidateExtensionIdentifier(bad); err == nil || err.Error() != ExtensionIdentifierError {
			t.Errorf("expected identifier error for %q, got %v", bad, err)
		}
	}
}

func TestBackfillMetadataValidationContract(t *testing.T) {
	valid := map[string]json.RawMessage{
		"dvdid":   json.RawMessage(`"abc-123"`),
		"title":   json.RawMessage(`"  标题  "`),
		"actress": json.RawMessage(`[" 演员甲 ", "演员乙"]`),
		"genre":   json.RawMessage(`[]`),
		"cover":   json.RawMessage(`"https://c01.javdb.com/covers/a.jpg"`),
	}
	meta, err := ValidateBackfillMetadata(valid)
	if err != nil {
		t.Fatalf("valid metadata error: %v", err)
	}
	if meta.DVDID != "ABC-123" || meta.Title != "标题" || meta.Actress[0] != "演员甲" {
		t.Fatalf("meta = %+v", meta)
	}
	badCover, _ := ValidateBackfillMetadata(map[string]json.RawMessage{
		"dvdid": json.RawMessage(`"ABC-123"`),
		"cover": json.RawMessage(`"https://evil.example/x.jpg"`),
	})
	_ = badCover
	if _, err := ValidateBackfillMetadata(map[string]json.RawMessage{
		"dvdid": json.RawMessage(`"ABC-123"`),
		"cover": json.RawMessage(`"https://evil.example/x.jpg"`),
	}); err == nil || err.Error() != ExtensionCoverError {
		t.Fatalf("cover error = %v", err)
	}
	if _, err := ValidateBackfillMetadata(map[string]json.RawMessage{
		"dvdid": json.RawMessage(`"ABC-123"`), "extra": json.RawMessage(`1`),
	}); err == nil {
		t.Fatal("extra field must be forbidden")
	}
	if _, err := ValidateBackfillMetadata(map[string]json.RawMessage{}); err == nil {
		t.Fatal("missing dvdid must fail")
	}
	if _, err := ValidateBackfillMetadata(map[string]json.RawMessage{
		"dvdid": json.RawMessage(`"ABC-123"`), "actress": json.RawMessage(`[""]`),
	}); err == nil {
		t.Fatal("blank label must fail")
	}
}

func TestDraftStoreBindingTTLAndCap(t *testing.T) {
	now := 1000.0
	store := NewDraftStore()
	store.SetClock(func() float64 { return now })
	body := BackfillMetadata{DVDID: "ABC-123", Title: "t"}
	key, err := store.Create("session-a", body)
	if err != nil || len(key) < 32 {
		t.Fatalf("create = %q, %v", key, err)
	}
	// Another session cannot consume (and the draft stays intact).
	if _, err := store.Consume(key, "session-b"); err == nil || err.Error() != ExtensionDraftGoneError {
		t.Fatalf("wrong session consume = %v", err)
	}
	got, err := store.Consume(key, "session-a")
	if err != nil || got.DVDID != "ABC-123" {
		t.Fatalf("consume = %+v, %v", got, err)
	}
	if _, err := store.Consume(key, "session-a"); err == nil {
		t.Fatal("second consume must fail")
	}
	// TTL 600s.
	key2, _ := store.Create("session-a", body)
	now += 601
	if _, err := store.Consume(key2, "session-a"); err == nil {
		t.Fatal("expired draft must fail")
	}
	// Cap 1024.
	store2 := NewDraftStore()
	for i := 0; i < ExtensionMaxDrafts; i++ {
		if _, err := store2.Create("s", body); err != nil {
			t.Fatalf("create %d failed: %v", i, err)
		}
	}
	if _, err := store2.Create("s", body); err == nil || err.Error() != ExtensionDraftFullError {
		t.Fatalf("cap error = %v", err)
	}
}

func TestExtensionHandlers(t *testing.T) {
	api := &ExtensionAPI{
		Drafts: NewDraftStore(),
		Auth: func(r *http.Request) (string, bool) {
			cookie, err := r.Cookie("javsp_web_session")
			if err != nil {
				return "", false
			}
			return cookie.Value, true
		},
		Owned: func() ([]string, error) { return []string{"ABC-123", "XYZ-999"}, nil },
	}
	// Unauthenticated -> 401 with Chinese detail.
	req := httptest.NewRequest(http.MethodPost, "/api/extension/owned", strings.NewReader(`{"ids":["ABC-123"]}`))
	rec := httptest.NewRecorder()
	api.OwnedHandler()(rec, req)
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "未登录") {
		t.Fatalf("unauth = %d %s", rec.Code, rec.Body.String())
	}
	// Owned intersection sorted with Cache-Control no-store.
	req = httptest.NewRequest(http.MethodPost, "/api/extension/owned", strings.NewReader(`{"ids":["abc-123","MISS-1"]}`))
	req.AddCookie(&http.Cookie{Name: "javsp_web_session", Value: "sess"})
	rec = httptest.NewRecorder()
	api.OwnedHandler()(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("owned = %d %s", rec.Code, rec.Body.String())
	}
	var owned struct {
		Owned []string `json:"owned"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &owned)
	if len(owned.Owned) != 1 || owned.Owned[0] != "ABC-123" {
		t.Fatalf("owned = %#v", owned)
	}
	// Invalid identifier -> 422.
	req = httptest.NewRequest(http.MethodPost, "/api/extension/owned", strings.NewReader(`{"ids":["bad id"]}`))
	req.AddCookie(&http.Cookie{Name: "javsp_web_session", Value: "sess"})
	rec = httptest.NewRecorder()
	api.OwnedHandler()(rec, req)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid id = %d %s", rec.Code, rec.Body.String())
	}
	// Create + consume draft lifecycle.
	draftBody := `{"dvdid":"abc-123","title":"标题","actress":["演员"],"cover":""}`
	req = httptest.NewRequest(http.MethodPost, "/api/extension/drafts", bytes.NewBufferString(draftBody))
	req.AddCookie(&http.Cookie{Name: "javsp_web_session", Value: "sess"})
	rec = httptest.NewRecorder()
	api.CreateDraftHandler()(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create draft = %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Draft string `json:"draft"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	req = httptest.NewRequest(http.MethodPost, "/api/extension/drafts/"+created.Draft, nil)
	req.AddCookie(&http.Cookie{Name: "javsp_web_session", Value: "sess"})
	rec = httptest.NewRecorder()
	api.ConsumeDraftHandler()(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "ABC-123") {
		t.Fatalf("consume draft = %d %s", rec.Code, rec.Body.String())
	}
	req = httptest.NewRequest(http.MethodPost, "/api/extension/drafts/"+created.Draft, nil)
	req.AddCookie(&http.Cookie{Name: "javsp_web_session", Value: "other"})
	rec = httptest.NewRecorder()
	api.ConsumeDraftHandler()(rec, req)
	if rec.Code != http.StatusGone || !strings.Contains(rec.Body.String(), "回填草稿已过期") {
		t.Fatalf("re-consume = %d %s", rec.Code, rec.Body.String())
	}
}
