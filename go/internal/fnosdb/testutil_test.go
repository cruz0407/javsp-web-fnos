package fnosdb

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	_ "modernc.org/sqlite"

	"javsp-go/internal/fnos"
	"javsp-go/internal/tasks"
)

// fixture is the synthetic trimmedia database + app data dir used by every
// test (mirrors tests/test_fnos_database.py setUp).
type fixture struct {
	t        *testing.T
	root     string
	dataDir  string
	dbPath   string
	imgDir   string
	svc      *Service
	mux      *http.ServeMux
	server   *httptest.Server
	mu       sync.Mutex
	role     string
	username string
	settings fnos.BridgeSettings
	logs     []string
	syncing  bool
	backup   func(path string) (string, error)
	tasks    TaskRepository
}

const oddTableDDL = `CREATE TABLE "odd""table" ("odd""column" TEXT, binary BLOB)`

func newFixture(t *testing.T) *fixture {
	t.Helper()
	root := t.TempDir()
	f := &fixture{t: t, root: root, dataDir: filepath.Join(root, "app"), role: "admin", username: "test"}
	f.dbPath = filepath.Join(root, "trim.db")
	f.imgDir = filepath.Join(root, "img")
	if err := os.MkdirAll(f.imgDir, 0o755); err != nil {
		t.Fatalf("mkdir img: %v", err)
	}
	db, err := sql.Open("sqlite", f.dbPath)
	if err != nil {
		t.Fatalf("open trim db: %v", err)
	}
	statements := []string{
		`CREATE TABLE item (guid TEXT PRIMARY KEY, title TEXT, overview TEXT, path TEXT, runtime INTEGER, adult INTEGER, update_time INTEGER)`,
		`CREATE TABLE person (guid TEXT, name TEXT, original_name TEXT)`,
		`CREATE TABLE item_person (item_guid TEXT, person_guid TEXT)`,
		oddTableDDL,
		`INSERT INTO item VALUES ('a','Alpha',NULL,'/nas/a.mp4',90,0,1),('b','Beta','','/nas/b.mp4',120,1,1)`,
		`INSERT INTO person VALUES ('p','Actor',NULL),('duplicate','one',NULL),('duplicate','two',NULL)`,
		`INSERT INTO "odd""table" VALUES ('100%_value',x'00ff')`,
	}
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("seed %q: %v", statement, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close seed: %v", err)
	}
	f.settings = fnos.BridgeSettings{TrimDB: f.dbPath, TrimImgDir: f.imgDir, BackupDB: false}
	f.build()
	t.Cleanup(func() { f.server.Close() })
	return f
}

func (f *fixture) build() {
	f.t.Helper()
	f.svc = New(Deps{
		DataDir:  f.dataDir,
		Settings: func() fnos.BridgeSettings { f.mu.Lock(); defer f.mu.Unlock(); return f.settings },
		Log: func(message string) {
			f.mu.Lock()
			f.logs = append(f.logs, message)
			f.mu.Unlock()
		},
		Syncing: func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.syncing },
		Guard:   f.guard,
		Tasks:   f.tasks,
		CurrentUser: func(*http.Request) (User, bool) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.role == "" {
				return User{}, false
			}
			return User{Username: f.username, Role: f.role}, true
		},
		Backup: func(path string) (string, error) {
			f.mu.Lock()
			hook := f.backup
			f.mu.Unlock()
			if hook != nil {
				return hook(path)
			}
			return backupDatabase(f.dataDir, path)
		},
	})
	f.mux = http.NewServeMux()
	f.svc.RegisterRoutes(f.mux)
	f.server = httptest.NewServer(f.mux)
}

// guard mirrors wire's frozen-route guard for the levels this package uses.
func (f *fixture) guard(method, path string, next http.Handler) http.Handler {
	levels := map[string]string{}
	for _, route := range f.svc.Routes() {
		levels[route.GuardMethod+" "+route.Pattern] = route.Auth
	}
	level, ok := levels[method+" "+path]
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !ok {
			writeDetail(w, http.StatusForbidden, "该接口未在冻结路由表中登记鉴权级别")
			return
		}
		f.mu.Lock()
		role := f.role
		f.mu.Unlock()
		if role == "" {
			writeDetail(w, http.StatusUnauthorized, "未登录")
			return
		}
		switch level {
		case "admin":
			if role != "admin" {
				writeDetail(w, http.StatusForbidden, "需要管理员权限")
				return
			}
		case "op":
			if role != "admin" && role != "operator" {
				writeDetail(w, http.StatusForbidden, "需要操作权限")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (f *fixture) setRole(role string) {
	f.mu.Lock()
	f.role = role
	f.mu.Unlock()
}

func (f *fixture) setSettings(settings fnos.BridgeSettings) {
	f.mu.Lock()
	f.settings = settings
	f.mu.Unlock()
}

func (f *fixture) setSyncing(syncing bool) {
	f.mu.Lock()
	f.syncing = syncing
	f.mu.Unlock()
}

func (f *fixture) logLines() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.logs...)
}

// do issues one request with a JSON body (nil body sends no body).
func (f *fixture) do(method, path string, body any) (*http.Response, map[string]any, string) {
	f.t.Helper()
	var reader *bytes.Reader
	if body == nil {
		reader = bytes.NewReader(nil)
	} else if raw, ok := body.([]byte); ok {
		reader = bytes.NewReader(raw)
	} else {
		encoded, err := json.Marshal(body)
		if err != nil {
			f.t.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequest(method, f.server.URL+path, reader)
	if err != nil {
		f.t.Fatalf("new request: %v", err)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		f.t.Fatalf("request %s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	buf := new(bytes.Buffer)
	_, _ = buf.ReadFrom(response.Body)
	text := buf.String()
	var parsed map[string]any
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	_ = decoder.Decode(&parsed)
	return response, parsed, text
}

func (f *fixture) get(path string) (*http.Response, map[string]any, string) {
	return f.do(http.MethodGet, path, nil)
}

// record fetches one record payload (database.record).
func (f *fixture) record(key, table string) map[string]any {
	f.t.Helper()
	response, payload, text := f.get("/api/fnos-bridge/database/record?table=" + url.QueryEscape(table) + "&key=" + url.QueryEscape(key))
	if response.StatusCode != http.StatusOK {
		f.t.Fatalf("record %s/%s: %d %s", table, key, response.StatusCode, text)
	}
	return payload
}

// save posts a PATCH record request with an explicit revision.
func (f *fixture) save(changes map[string]any, revision, table, key string) (*http.Response, map[string]any, string) {
	f.t.Helper()
	body := map[string]any{"table": table, "key": key, "revision": revision, "changes": changes}
	return f.do(http.MethodPatch, "/api/fnos-bridge/database/record", body)
}

func (f *fixture) exec(query string, args ...any) {
	f.t.Helper()
	db, err := sql.Open("sqlite", f.dbPath)
	if err != nil {
		f.t.Fatalf("open: %v", err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(query, args...); err != nil {
		f.t.Fatalf("exec %q: %v", query, err)
	}
}

func (f *fixture) queryInt(query string, args ...any) int {
	f.t.Helper()
	db, err := sql.Open("sqlite", f.dbPath)
	if err != nil {
		f.t.Fatalf("open: %v", err)
	}
	defer func() { _ = db.Close() }()
	var count int
	if err := db.QueryRow(query, args...).Scan(&count); err != nil {
		f.t.Fatalf("query %q: %v", query, err)
	}
	return count
}

func (f *fixture) queryString(query string, args ...any) string {
	f.t.Helper()
	db, err := sql.Open("sqlite", f.dbPath)
	if err != nil {
		f.t.Fatalf("open: %v", err)
	}
	defer func() { _ = db.Close() }()
	var value sql.NullString
	if err := db.QueryRow(query, args...).Scan(&value); err != nil {
		f.t.Fatalf("query %q: %v", query, err)
	}
	return value.String
}

// fakeTasks is a TaskRepository over fixed id -> payload maps.
type fakeTasks struct {
	items   map[string]map[string]any
	catalog map[string]map[string]any
}

func (f *fakeTasks) Record(_ context.Context, id string, _ bool) (tasks.Task, error) {
	if item, ok := f.items[id]; ok {
		return tasks.Task(item), nil
	}
	return nil, os.ErrNotExist
}

func (f *fakeTasks) CatalogDetail(_ context.Context, filmID string) (map[string]any, error) {
	if item, ok := f.catalog[filmID]; ok {
		return item, nil
	}
	return nil, nil
}
