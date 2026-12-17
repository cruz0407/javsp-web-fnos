package profile

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeJSONFile(t *testing.T, path string, value any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

func newProfileFixture(t *testing.T) (*Service, *httptest.Server, string) {
	t.Helper()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	webDir := filepath.Join(root, "web")
	writeJSONFile(t, filepath.Join(dataDir, "users.json"), []map[string]any{
		{"username": "alice", "password": "pbkdf2_sha256$x$y", "role": "operator", "created_at": "2026-01-01T00:00:00+08:00"},
		{"username": "bob", "password": "pbkdf2_sha256$x$y", "role": "operator", "created_at": "2026-01-01T00:00:00+08:00"},
	})
	writeJSONFile(t, filepath.Join(webDir, "assets", "avatar-catalog.json"), []map[string]any{
		{"id": "av1", "name": "Avatar One"},
		{"id": "av2", "name": "Avatar Two"},
	})
	service := New(Deps{
		DataDir: dataDir,
		WebDir:  webDir,
		CurrentUser: func(r *http.Request) (string, error) {
			name := strings.TrimSpace(r.Header.Get("X-Test-User"))
			if name == "" {
				return "", os.ErrPermission
			}
			return name, nil
		},
	})
	mux := http.NewServeMux()
	service.RegisterRoutes(mux)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return service, server, root
}

func doProfileRequest(t *testing.T, server *httptest.Server, method, path, user string, body any) (*http.Response, map[string]any) {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	req, err := http.NewRequest(method, server.URL+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if user != "" {
		req.Header.Set("X-Test-User", user)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var payload map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&payload)
	return resp, payload
}

func readUsersFile(t *testing.T, root string) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(root, "data", "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	var users []map[string]any
	if err := json.Unmarshal(raw, &users); err != nil {
		t.Fatal(err)
	}
	return users
}

func TestProfileIdentitySurvivesRenameWithoutLeaking(t *testing.T) {
	_, server, root := newProfileFixture(t)
	resp, first := doProfileRequest(t, server, "GET", "/api/profile", "alice", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET profile status=%d body=%v", resp.StatusCode, first)
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q", resp.Header.Get("Cache-Control"))
	}
	token, _ := first["comment_token"].(string)
	if len(token) < 40 {
		t.Fatalf("comment_token length = %d", len(token))
	}
	if name, _ := first["display_name"].(string); !strings.HasPrefix(name, "匿名用户-") || len([]rune(name)) != len([]rune("匿名用户-"))+6 {
		t.Fatalf("anonymous display_name = %q", name)
	}
	if first["identity_ready"] != false {
		t.Fatalf("identity_ready = %v", first["identity_ready"])
	}

	resp, reply := doProfileRequest(t, server, "PUT", "/api/profile", "alice", map[string]any{
		"display_name": "新名字", "avatar_id": "", "role": "admin", "comment_token": "forged",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT profile status=%d body=%v", resp.StatusCode, reply)
	}
	if reply["comment_token"] != token || reply["display_name"] != "新名字" {
		t.Fatalf("PUT profile reply = %v", reply)
	}
	for _, user := range readUsersFile(t, root) {
		if user["username"] == "alice" && user["role"] != "operator" {
			t.Fatalf("profile PUT changed role: %v", user)
		}
	}

	_, bob := doProfileRequest(t, server, "GET", "/api/profile", "bob", nil)
	if bob["comment_token"] == token {
		t.Fatal("bob reused alice's comment_token")
	}

	// Simulate an account rename: the private comment identity stays with the row.
	users := readUsersFile(t, root)
	for i := range users {
		if users[i]["username"] == "alice" {
			users[i]["username"] = "renamed"
		}
	}
	writeJSONFile(t, filepath.Join(root, "data", "users.json"), users)
	_, renamed := doProfileRequest(t, server, "GET", "/api/profile", "renamed", nil)
	if renamed["comment_token"] != token {
		t.Fatalf("token after rename = %v want %v", renamed["comment_token"], token)
	}
}

func TestProfileValidationAndAuthentication(t *testing.T) {
	_, server, _ := newProfileFixture(t)
	resp, _ := doProfileRequest(t, server, "GET", "/api/profile", "", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous GET profile status=%d", resp.StatusCode)
	}
	cases := []struct {
		body   map[string]any
		detail string
	}{
		{map[string]any{"display_name": "  "}, "请填写有效的用户名"},
		{map[string]any{"display_name": "name", "avatar_id": "../../private"}, "请从头像库选择头像"},
		{map[string]any{"display_name": strings.Repeat("a", 33)}, "请求参数无效：display_name"},
		{map[string]any{}, "请求参数无效：display_name"},
		{map[string]any{"display_name": "bad\nname"}, "请填写有效的用户名"},
	}
	for _, tc := range cases {
		resp, payload := doProfileRequest(t, server, "PUT", "/api/profile", "alice", tc.body)
		if resp.StatusCode != http.StatusUnprocessableEntity {
			t.Errorf("PUT %v status=%d want 422 body=%v", tc.body, resp.StatusCode, payload)
			continue
		}
		if payload["detail"] != tc.detail {
			t.Errorf("PUT %v detail=%v want %q", tc.body, payload["detail"], tc.detail)
		}
	}
	resp, payload := doProfileRequest(t, server, "PUT", "/api/profile", "alice", map[string]any{
		"display_name": " 新名字 ", "avatar_id": "av1", "role": "admin", "comment_token": "forged",
	})
	if resp.StatusCode != http.StatusOK || payload["avatar_id"] != "av1" || payload["display_name"] != "新名字" {
		t.Fatalf("valid profile PUT status=%d body=%v", resp.StatusCode, payload)
	}
}

func TestCommunitySessionSelfOnlyAndClearing(t *testing.T) {
	_, server, root := newProfileFixture(t)
	body := map[string]any{
		"display_name": "apecme#AB12", "comment_username": "apecme", "avatar_id": "",
		"comment_token": strings.Repeat("s", 64), "pin": "123456",
	}
	resp, _ := doProfileRequest(t, server, "PUT", "/api/profile/community", "", body)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous community PUT status=%d", resp.StatusCode)
	}
	resp, payload := doProfileRequest(t, server, "PUT", "/api/profile/community", "alice", body)
	if resp.StatusCode != http.StatusOK || payload["identity_ready"] != true {
		t.Fatalf("community PUT status=%d body=%v", resp.StatusCode, payload)
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("community Cache-Control=%q", resp.Header.Get("Cache-Control"))
	}
	rawUsers, err := os.ReadFile(filepath.Join(root, "data", "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawUsers), "123456") {
		t.Fatal("community PIN was persisted")
	}
	_, bob := doProfileRequest(t, server, "GET", "/api/profile", "bob", nil)
	if bob["identity_ready"] != false || bob["comment_token"] == strings.Repeat("s", 64) {
		t.Fatalf("bob inherited community identity: %v", bob)
	}

	invalid := []struct {
		change map[string]any
		detail string
	}{
		{map[string]any{"comment_token": "bad"}, "请求参数无效：comment_token"},
		{map[string]any{"display_name": "forged#AB12"}, "评论身份无效"},
		{map[string]any{"avatar_id": "../../secret"}, "请从头像库选择头像"},
	}
	for _, tc := range invalid {
		merged := map[string]any{}
		for k, v := range body {
			merged[k] = v
		}
		for k, v := range tc.change {
			merged[k] = v
		}
		resp, result := doProfileRequest(t, server, "PUT", "/api/profile/community", "alice", merged)
		if resp.StatusCode != http.StatusUnprocessableEntity || result["detail"] != tc.detail {
			t.Errorf("community %v status=%d body=%v want detail %q", tc.change, resp.StatusCode, result, tc.detail)
		}
	}

	// Both accounts cache their own session; clearing alice must not touch bob.
	for _, name := range []string{"alice", "bob"} {
		own := map[string]any{}
		for k, v := range body {
			own[k] = v
		}
		own["comment_token"] = strings.Repeat(name[:1], 64)
		resp, _ := doProfileRequest(t, server, "PUT", "/api/profile/community", name, own)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("community PUT %s status=%d", name, resp.StatusCode)
		}
	}
	resp, _ = doProfileRequest(t, server, "DELETE", "/api/profile/community", "", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous community DELETE status=%d", resp.StatusCode)
	}
	resp, cleared := doProfileRequest(t, server, "DELETE", "/api/profile/community", "alice", nil)
	if resp.StatusCode != http.StatusOK || cleared["identity_ready"] != false {
		t.Fatalf("community DELETE status=%d body=%v", resp.StatusCode, cleared)
	}
	if cleared["comment_token"] == strings.Repeat("a", 64) {
		t.Fatal("clear kept the cached comment token")
	}
	if name, _ := cleared["display_name"].(string); strings.Contains(name, "#") {
		t.Fatalf("cleared display_name still carries identity: %q", name)
	}
	if cleared["comment_username"] != "apecme" {
		t.Fatalf("clear lost comment_username: %v", cleared)
	}
	_, bobAfter := doProfileRequest(t, server, "GET", "/api/profile", "bob", nil)
	if bobAfter["comment_token"] != strings.Repeat("b", 64) {
		t.Fatalf("clearing alice changed bob: %v", bobAfter)
	}
}

func TestRoutesAndGuardCoverFrozenTable(t *testing.T) {
	root := t.TempDir()
	type call struct{ method, path string }
	var calls []call
	service := New(Deps{
		DataDir: filepath.Join(root, "data"),
		WebDir:  filepath.Join(root, "web"),
		CurrentUser: func(r *http.Request) (string, error) {
			return "admin", nil
		},
		Guard: func(method, path string, next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls = append(calls, call{method, path})
				next.ServeHTTP(w, r)
			})
		},
	})
	mux := http.NewServeMux()
	service.RegisterRoutes(mux)
	expected := []struct {
		method, path, auth string
	}{
		{"GET", "/api/profile", "user"},
		{"PUT", "/api/profile", "user"},
		{"DELETE", "/api/profile/community", "user"},
		{"PUT", "/api/profile/community", "user"},
	}
	specs := service.Routes()
	if len(specs) != len(expected) {
		t.Fatalf("routes len=%d want %d", len(specs), len(expected))
	}
	for i, want := range expected {
		if specs[i].Method != want.method || specs[i].FrozenPath != want.path || specs[i].Auth != want.auth {
			t.Errorf("route %d = %+v want %+v", i, specs[i], want)
		}
	}
	server := httptest.NewServer(mux)
	defer server.Close()
	resp, _ := doProfileRequest(t, server, "GET", "/api/profile", "", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET profile status=%d", resp.StatusCode)
	}
	if len(calls) == 0 || calls[0].method != "GET" || calls[0].path != "/api/profile" {
		t.Fatalf("guard calls = %+v", calls)
	}
}
