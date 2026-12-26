package wire

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"javsp-go/internal/tasks"
)

func TestTaskDetailRedactsSecretsForOperatorButNotAdmin(t *testing.T) {
	app := newTestApp(t)
	if _, err := app.Server.Users.UpsertUser("operator", "op-pass", "operator"); err != nil {
		t.Fatalf("create operator: %v", err)
	}
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	admin := login(t, server.URL)
	operator := loginRole(t, server.URL, "operator", "op-pass")
	ctx := context.Background()

	network := map[string]any{
		"proxy_server": "http://user:proxy-pass-7731@proxy.local:8080",
		"retry":        3,
	}
	engines := []any{map[string]any{
		"name":    "openai",
		"api_key": "sk-translate-9911",
		"app_id":  "baidu-app-5521",
		"url":     "https://api.example.com/v1?api_key=query-key-6612&model=x",
	}}
	secrets := []string{"proxy-pass-7731", "sk-translate-9911", "baidu-app-5521", "query-key-6612"}
	for _, taskType := range []string{"copy", "actor_backfill", "artwork_repair", "crawler_test"} {
		id := "SECRET-" + taskType
		task := tasks.Task{
			"id":                  id,
			"task_type":           taskType,
			"name":                "Fixture " + taskType,
			"file_name":           "TEST-001.mp4",
			"input_directory":     t.TempDir(),
			"size_bytes":          5,
			"status":              string("queued"),
			"created_at":          "2026-01-01T00:00:00+00:00",
			"started_at":          nil,
			"finished_at":         nil,
			"error":               nil,
			"source":              "manual",
			"preset_id":           "preset-secret",
			"preset_name":         "Secret preset",
			"network":             network,
			"translation_engines": engines,
			"log_tail":            []any{},
		}
		if err := app.Tasks.Upsert(ctx, task); err != nil {
			t.Fatalf("upsert %s: %v", taskType, err)
		}

		resp, payload := operator.do(t, "GET", "/api/tasks/"+id, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("operator detail %s: %d %s", taskType, resp.StatusCode, payload)
		}
		text := string(payload)
		for _, secret := range secrets {
			if strings.Contains(text, secret) {
				t.Fatalf("operator detail %s leaked %q: %s", taskType, secret, text)
			}
		}
		if !strings.Contains(text, "http://********@proxy.local:8080") || !strings.Contains(text, "api_key=********") {
			t.Fatalf("operator detail %s missing redacted values: %s", taskType, text)
		}
		if !strings.Contains(text, `"retry":3`) || !strings.Contains(text, `"name":"openai"`) {
			t.Fatalf("operator detail %s dropped non-secret fields: %s", taskType, text)
		}

		resp, payload = admin.do(t, "GET", "/api/tasks/"+id, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("admin detail %s: %d %s", taskType, resp.StatusCode, payload)
		}
		for _, secret := range secrets {
			if !strings.Contains(string(payload), secret) {
				t.Fatalf("admin detail %s missing %q: %s", taskType, secret, payload)
			}
		}
	}
}

func TestFnosBridgeProxyRedactedForOperatorButNotAdmin(t *testing.T) {
	app := newTestApp(t)
	if _, err := app.Server.Users.UpsertUser("operator", "op-pass", "operator"); err != nil {
		t.Fatalf("create operator: %v", err)
	}
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	admin := login(t, server.URL)
	operator := loginRole(t, server.URL, "operator", "op-pass")

	proxy := "http://user:fnos-pass-7731@proxy.invalid:8080"
	resp, payload := admin.do(t, "PUT", "/api/fnos-bridge/config", map[string]any{
		"settings": map[string]any{"proxy": proxy},
	})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(payload), "fnos-pass-7731") {
		t.Fatalf("admin save proxy: %d %s", resp.StatusCode, payload)
	}
	saved, err := os.ReadFile(filepath.Join(app.Options.DataDir, "fnos_bridge.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(saved), "fnos-pass-7731") {
		t.Fatalf("saved settings lost the proxy credential: %s", saved)
	}

	for _, path := range []string{"/api/fnos-bridge/config", "/api/fnos-bridge/status"} {
		resp, payload = operator.do(t, "GET", path, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("operator GET %s: %d %s", path, resp.StatusCode, payload)
		}
		if strings.Contains(string(payload), "fnos-pass-7731") {
			t.Fatalf("operator GET %s leaked proxy password: %s", path, payload)
		}
		if !strings.Contains(string(payload), "http://********@proxy.invalid:8080") {
			t.Fatalf("operator GET %s missing redacted proxy: %s", path, payload)
		}
	}

	resp, payload = operator.do(t, "PUT", "/api/fnos-bridge/config", map[string]any{
		"settings": map[string]any{"proxy": "http://other:fnos-pass-7731@proxy.invalid:9090"},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("operator PUT config: %d %s", resp.StatusCode, payload)
	}
	if strings.Contains(string(payload), "fnos-pass-7731") || !strings.Contains(string(payload), "http://********@proxy.invalid:9090") {
		t.Fatalf("operator PUT response not redacted: %s", payload)
	}
	saved, err = os.ReadFile(filepath.Join(app.Options.DataDir, "fnos_bridge.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(saved), "fnos-pass-7731") {
		t.Fatalf("operator update dropped stored credential: %s", saved)
	}
	resp, payload = admin.do(t, "GET", "/api/fnos-bridge/config", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(payload), "fnos-pass-7731") {
		t.Fatalf("admin config lost proxy credential: %d %s", resp.StatusCode, payload)
	}
}
