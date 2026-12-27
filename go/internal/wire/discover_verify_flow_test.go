package wire

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"javsp-go/internal/discovery"
	"javsp-go/internal/verif"
)

// flowBackend is a deterministic verification browser fake: no network, no
// browser and no cookies. Each job URL decides whether the page comes back,
// fails with a mapped error code, or stays pending (an in-flight session).
type flowBackend struct {
	mu         sync.Mutex
	registers  int
	starts     []string
	jobs       map[string]string // job id -> url
	jobState   map[string]string // job id -> pending|done|error
	jobPayload map[string]string // job id -> html or error message
	jobCode    map[string]string // job id -> error_code
	done       map[string]string // url -> verified page
	fail       map[string]string // url -> error message
	failCode   map[string]string // url -> error_code
	sessions   []map[string]any
	seq        int
}

func newFlowBackend() *flowBackend {
	return &flowBackend{jobs: map[string]string{}, jobState: map[string]string{},
		jobPayload: map[string]string{}, jobCode: map[string]string{},
		done: map[string]string{}, fail: map[string]string{}, failCode: map[string]string{}}
}

func (b *flowBackend) RegisterScope(scope string, manualTimeout float64) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.registers++
	b.seq++
	b.sessions = append(b.sessions, map[string]any{
		"id": "session-" + itoa(b.seq), "scope": scope, "host": "example.invalid",
		"status": "opening", "phase": "opening", "viewable": true,
		"needs_interaction": false, "expires_at": float64(time.Now().Unix()) + 300,
	})
	return "tok-" + scope, nil
}

func (b *flowBackend) Start(token, targetURL string, timeout float64, cookies map[string]any) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	id := "job-" + itoa(len(b.jobs)+1)
	b.jobs[id] = targetURL
	b.starts = append(b.starts, targetURL)
	if msg, ok := b.fail[targetURL]; ok {
		b.jobState[id] = "error"
		b.jobPayload[id] = msg
		b.jobCode[id] = b.failCode[targetURL]
	} else if html, ok := b.done[targetURL]; ok {
		b.jobState[id] = "done"
		b.jobPayload[id] = html
	} else {
		b.jobState[id] = "pending"
	}
	return id, nil
}

func (b *flowBackend) Result(token, jobID string) map[string]any {
	b.mu.Lock()
	defer b.mu.Unlock()
	state := b.jobState[jobID]
	switch state {
	case "done":
		return map[string]any{"state": "done", "result": map[string]any{
			"status": 200, "url": b.jobs[jobID], "response": b.jobPayload[jobID]}}
	case "error":
		out := map[string]any{"state": "error", "error": b.jobPayload[jobID]}
		if code := b.jobCode[jobID]; code != "" {
			out["error_code"] = code
		}
		return out
	}
	return map[string]any{"state": "pending"}
}

func (b *flowBackend) Status() []map[string]any {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]map[string]any(nil), b.sessions...)
}

func (b *flowBackend) Cancel(string) bool { return true }

func (b *flowBackend) CloseScope(scope string) error { return nil }

func (b *flowBackend) setPhase(phase string, viewable, needs bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, session := range b.sessions {
		session["status"] = phase
		session["phase"] = phase
		session["viewable"] = viewable
		session["needs_interaction"] = needs
	}
}

// finishPending completes the still-pending job for one URL, as the real
// browser does once the automatic challenge wait ends.
func (b *flowBackend) finishPending(url, html string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for id, target := range b.jobs {
		if target == url && b.jobState[id] == "pending" {
			b.jobState[id] = "done"
			b.jobPayload[id] = html
		}
	}
}

func (b *flowBackend) registerCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.registers
}

func flowChart(t *testing.T, payload []byte) map[string]any {
	t.Helper()
	var chart map[string]any
	if err := json.Unmarshal(payload, &chart); err != nil {
		t.Fatalf("decode chart: %v body=%s", err, string(payload))
	}
	return chart
}

// flowClock returns a shared controllable clock so the ranking cache and the
// verification registry (started clock, page read time, session expiry) agree.
func flowClock() (func() float64, func(float64)) {
	base := float64(time.Now().UnixNano()) / 1e9
	offset := 0.0
	return func() float64 { return base + offset }, func(delta float64) { offset += delta }
}

func seedFlowBoard(t *testing.T, app *App, source, period string) {
	t.Helper()
	url := discovery.RankingPageURL(source, period, 1)
	if _, err := app.Rankings.ImportItems(source, period,
		[]map[string]any{{"code": "OLD-001", "rank": 1, "title": "old board"}}, url, "", "full", 1); err != nil {
		t.Fatalf("seed %s/%s: %v", source, period, err)
	}
	clock, _ := flowClock()
	seedTimestamp(t, app, source+":"+period, clock()-7200)
}

func seedTimestamp(t *testing.T, app *App, key string, ts float64) {
	t.Helper()
	raw, err := os.ReadFile(app.Rankings.Path)
	if err != nil {
		t.Fatal(err)
	}
	var entries map[string]any
	if err := json.Unmarshal(raw, &entries); err != nil {
		t.Fatal(err)
	}
	entry, _ := entries[key].(map[string]any)
	if entry == nil {
		t.Fatalf("missing cache entry %s", key)
	}
	entry["timestamp"] = ts
	if _, ok := entry["imported_at"]; ok {
		entry["imported_at"] = ts
	}
	out, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(app.Rankings.Path, out, 0o644); err != nil {
		t.Fatal(err)
	}
}

func missavVerifiedBoard() string {
	cards := ""
	for i := 1; i <= 3; i++ {
		code := "MOVA-" + itoa(100+i)
		cards += `<div class="thumbnail group"><a href="/cn/` + code + `" alt="` + code + `">` +
			`<img data-src="https://surrit.com/` + code + `.jpg"></a>` +
			`<div class="text-secondary">` + code + ` title</div></div>`
	}
	return `<html><body><div class="row">` + cards + `</div></body></html>`
}

func javdbVerifiedBoard() string {
	return `<html><h3 class="main-title">Rankings</h3><div class="movie-list">` +
		`<div class="item"><a class="box" href="/v/verified" title="Verified title">` +
		`<div class="cover"><img src="https://c0.jdbstatic.com/covers/verified.jpg"></div>` +
		`<div class="video-title"><strong>ABC-001</strong></div></a></div></div></html>`
}

func newFlowServer(t *testing.T, source, period string) *App {
	t.Helper()
	app := newTestApp(t)
	clock, _ := flowClock()
	app.Rankings.Clock = clock
	app.Rankings.TTL = 3600
	app.Verif.Registry.Now = clock
	app.Verif.Registry.Clock = clock
	app.Rankings.Fetch = func(url string) (string, error) {
		if source == "more_hot" {
			return "", discovery.NewSourceError("MissAV 返回 HTTP 403（Cloudflare 人机验证，未自动绕过）", 403, "challenge")
		}
		return "", discovery.NewSourceError("javdb.com 返回 HTTP 403（Cloudflare 人机验证，未自动绕过）", 403, "challenge")
	}
	app.Rankings.FetchMore = app.Rankings.Fetch
	seedFlowBoard(t, app, source, period)
	return app
}

func TestDiscoveryDirectClientHasSharedProvider(t *testing.T) {
	app := newTestApp(t)
	client := app.newDiscoveryClient()
	provider, ok := client.Provider.(*verif.CookieProvider)
	if !ok || provider.Store != app.CookieStore || provider.Sync != app.CookieSync || provider.Enabled() {
		t.Fatal("direct discovery should use the shared, disabled-by-default provider")
	}
}

func TestDirectBoardSuccessNeverStartsVerification(t *testing.T) {
	for _, source := range []string{"javdb", "more_hot"} {
		t.Run(source, func(t *testing.T) {
			app := newTestApp(t)
			backend := newFlowBackend()
			app.Verif.Registry.Backend = backend
			app.Rankings.Fetch = func(string) (string, error) { return javdbVerifiedBoard(), nil }
			app.Rankings.FetchMore = func(string) (string, error) { return missavVerifiedBoard(), nil }
			server := httptest.NewServer(app.Handler)
			defer server.Close()
			_, payload := login(t, server.URL).do(t, "GET", "/api/discovery/rankings?source="+source+"&period=daily&refresh=true", nil)
			chart := flowChart(t, payload)
			if chart["error_code"] != "" || chart["verification"] != nil || len(chart["items"].([]any)) == 0 || backend.registerCount() != 0 {
				t.Fatal("successful direct board must not offer or start verification")
			}
		})
	}
}

func confirmFlow(t *testing.T, client *testClient, backend *flowBackend, verification map[string]any) string {
	t.Helper()
	if verification["state"] != "pending_confirmation" || verification["id"] != nil || backend.registerCount() != 0 {
		t.Fatal("challenge must not start a browser before confirmation")
	}
	resp, payload := client.do(t, "POST", "/api/discovery/rankings/verification", map[string]any{
		"source": verification["source"], "period": verification["period"], "confirmed": true,
	})
	if resp.StatusCode != http.StatusAccepted || backend.registerCount() != 1 {
		t.Fatalf("confirmed start status=%d registers=%d", resp.StatusCode, backend.registerCount())
	}
	return flowChart(t, payload)["id"].(string)
}

func waitFlowRecord(t *testing.T, client *testClient, id string, wanted ...string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		resp, payload := client.do(t, "GET", "/api/discovery/rankings/verification/"+id, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("verification status=%d body=%s", resp.StatusCode, string(payload))
		}
		record := flowChart(t, payload)
		state, _ := record["state"].(string)
		for _, want := range wanted {
			if state == want {
				return record
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("verification never reached %v: %v", wanted, record)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// MissAV (paged): first refresh returns a real challenge with the old cached
// board and waits for user confirmation. While the confirmed browser is still
// opening (viewable=true, needs_interaction=false), a second refresh joins the
// SAME session and records a same-round failure. When the browser later hands
// back the verified first page, that same-round failure is cleared instead of
// keeping the restored board labelled challenge for the rest of the TTL.
func TestMissavAutoChallengeRestoreClearsSameRoundFailure(t *testing.T) {
	app := newFlowServer(t, "more_hot", "daily")
	firstURL := discovery.RankingPageURL("more_hot", "daily", 1)
	backend := newFlowBackend()
	app.Verif.Registry.Backend = backend
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	client := login(t, server.URL)

	resp, payload := client.do(t, "GET", "/api/discovery/rankings?source=more_hot&period=daily&refresh=true", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("refresh status=%d body=%s", resp.StatusCode, string(payload))
	}
	chart := flowChart(t, payload)
	verification, _ := chart["verification"].(map[string]any)
	if chart["error_code"] != "challenge" {
		t.Fatalf("first refresh chart=%v verification=%v", chart, verification)
	}
	if len(chart["items"].([]any)) != 1 {
		t.Fatalf("old cached board was dropped: %v", chart["items"])
	}
	id := confirmFlow(t, client, backend, verification)

	// Automatic session still opening: the window is viewable, no interaction needed.
	backend.setPhase("opening", true, false)
	deadline := time.Now().Add(3 * time.Second)
	for {
		_, payload = client.do(t, "GET", "/api/discovery/rankings/verification/"+id, nil)
		record := flowChart(t, payload)
		if record["phase"] == "opening" && record["viewable"] == true {
			if record["needs_interaction"] != false {
				t.Fatalf("opening session must not ask for interaction: %v", record)
			}
			if record["session_id"] == "" {
				t.Fatalf("opening session has no session id: %v", record)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("opening phase never observed: %v", record)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Second refresh during opening: joins the same session, records a same-round failure.
	_, payload = client.do(t, "GET", "/api/discovery/rankings?source=more_hot&period=daily&refresh=true", nil)
	joined := flowChart(t, payload)
	if joined["verification"].(map[string]any)["id"] != id || backend.registerCount() != 1 {
		t.Fatalf("second refresh created a second session: %v registers=%d", joined["verification"], backend.registerCount())
	}

	backend.fail[discovery.RankingPageURL("more_hot", "daily", 2)] = "后续榜单页面读取失败"
	backend.finishPending(firstURL, missavVerifiedBoard())
	record := waitFlowRecord(t, client, id, "done")
	if record["import_scope"] != "first_page" || record["error_code"] != "partial" {
		t.Fatalf("verified restore record = %v", record)
	}
	if note, _ := record["error"].(string); note == "" {
		t.Fatalf("partial restore note was lost: %v", record)
	}

	// The complete board keeps its old rows but not the same-round challenge label.
	_, payload = client.do(t, "GET", "/api/discovery/rankings?source=more_hot&period=daily", nil)
	after := flowChart(t, payload)
	if after["error_code"] != "" || after["stale"] != false || after["verification"] != nil {
		t.Fatalf("same-round challenge stayed on the restored board: %v", after)
	}
	if len(after["items"].([]any)) != 1 {
		t.Fatalf("complete board rows changed: %v", after["items"])
	}
	_, payload = client.do(t, "GET", "/api/discovery/rankings/first-page?source=more_hot&period=daily", nil)
	snapshots := flowChart(t, payload)
	if snapshots["snapshot"] == nil {
		t.Fatalf("verified first-page snapshot missing: %s", string(payload))
	}

	// A later explicit refresh is a real new round: the fake site still answers
	// 403, so another confirmation is required.
	_, payload = client.do(t, "GET", "/api/discovery/rankings?source=more_hot&period=daily&refresh=true", nil)
	again := flowChart(t, payload)
	if again["error_code"] != "challenge" || again["verification"].(map[string]any)["state"] != "pending_confirmation" {
		t.Fatalf("new refresh round = %v", again)
	}
	if backend.registerCount() != 1 {
		t.Fatalf("new refresh round registers=%d want 1", backend.registerCount())
	}
}

// JavDB (not paged): the verified board replaces the complete board and clears
// the challenge failure without leaving any verification entry behind.
func TestJavdbAutoChallengeRestoreReplacesBoard(t *testing.T) {
	app := newFlowServer(t, "javdb", "daily")
	backend := newFlowBackend()
	javdbURL := discovery.RankingPageURL("javdb", "daily", 1)
	app.Verif.Registry.Backend = backend
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	client := login(t, server.URL)

	_, payload := client.do(t, "GET", "/api/discovery/rankings?source=javdb&period=daily&refresh=true", nil)
	chart := flowChart(t, payload)
	verification, _ := chart["verification"].(map[string]any)
	if chart["error_code"] != "challenge" {
		t.Fatalf("javdb first refresh chart=%v verification=%v registers=%d", chart, verification, backend.registerCount())
	}
	id := confirmFlow(t, client, backend, verification)
	backend.finishPending(javdbURL, javdbVerifiedBoard())
	record := waitFlowRecord(t, client, id, "done")
	if record["import_scope"] != "full" || record["error"] != "" {
		t.Fatalf("javdb restore record = %v", record)
	}
	_, payload = client.do(t, "GET", "/api/discovery/rankings?source=javdb&period=daily", nil)
	after := flowChart(t, payload)
	items := after["items"].([]any)
	code := items[0].(map[string]any)["code"]
	if after["error_code"] != "" || after["stale"] != false || code != "ABC-001" {
		t.Fatalf("javdb restored board = %v", after)
	}
}

// Automatic verification that ends in the browser timeout keeps the old cached
// board and the real challenge state; it never imports a partial board and
// never claims the automatic browser is still working.
func TestMissavAutoChallengeTimeoutKeepsOldBoardHonestly(t *testing.T) {
	app := newFlowServer(t, "more_hot", "daily")
	backend := newFlowBackend()
	backend.fail[discovery.RankingPageURL("more_hot", "daily", 1)] = "人工验证等待超时"
	backend.failCode[discovery.RankingPageURL("more_hot", "daily", 1)] = "timeout"
	app.Verif.Registry.Backend = backend
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	client := login(t, server.URL)

	_, payload := client.do(t, "GET", "/api/discovery/rankings?source=more_hot&period=daily&refresh=true", nil)
	chart := flowChart(t, payload)
	verification, _ := chart["verification"].(map[string]any)
	record := waitFlowRecord(t, client, confirmFlow(t, client, backend, verification), "expired")
	if record["error_code"] != "timeout" || record["terminal_reason"] != "timeout" {
		t.Fatalf("timeout record = %v", record)
	}
	// The old cached board stays and the genuine challenge is still reported.
	_, payload = client.do(t, "GET", "/api/discovery/rankings?source=more_hot&period=daily", nil)
	after := flowChart(t, payload)
	if after["error_code"] != "challenge" || len(after["items"].([]any)) != 1 {
		t.Fatalf("board after timeout = %v", after)
	}
	_, payload = client.do(t, "GET", "/api/discovery/rankings/first-page?source=more_hot&period=daily", nil)
	snapshots := flowChart(t, payload)
	if snapshots["snapshot"] != nil {
		t.Fatalf("timeout must not write a verified snapshot: %s", string(payload))
	}
	// A plain (non-refresh) read never starts a browser session by itself.
	if backend.registerCount() != 1 {
		t.Fatalf("plain reads started sessions: registers=%d", backend.registerCount())
	}
	// A retry after the timeout needs fresh confirmation.
	_, payload = client.do(t, "GET", "/api/discovery/rankings?source=more_hot&period=daily&refresh=true", nil)
	retry := flowChart(t, payload)
	if retry["verification"].(map[string]any)["state"] != "pending_confirmation" || backend.registerCount() != 1 {
		t.Fatalf("retry after timeout = %v registers=%d", retry["verification"], backend.registerCount())
	}
}

// Non-challenge failures (rate limit, login, network, parse) must never attach
// a verification entry or start the browser.
func TestNonChallengeFailuresNeverOfferVerification(t *testing.T) {
	for _, code := range []string{"rate_limit", "login", "offline", "parse", "forbidden", "unavailable"} {
		t.Run(code, func(t *testing.T) {
			app := newTestApp(t)
			app.Rankings.TTL = 3600
			app.Rankings.Fetch = func(string) (string, error) {
				return "", discovery.NewSourceError("来源站错误："+code, 0, code)
			}
			app.Rankings.FetchMore = app.Rankings.Fetch
			backend := newFlowBackend()
			app.Verif.Registry.Backend = backend
			// Old cache: a failed refresh keeps the old board with its own error code.
			if _, err := app.Rankings.ImportItems("more_hot", "daily",
				[]map[string]any{{"code": "OLD-001", "rank": 1, "title": "old"}},
				discovery.RankingPageURL("more_hot", "daily", 1), "", "full", 1); err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(app.Handler)
			defer server.Close()
			client := login(t, server.URL)
			_, payload := client.do(t, "GET", "/api/discovery/rankings?source=more_hot&period=daily&refresh=true", nil)
			chart := flowChart(t, payload)
			if chart["error_code"] != code {
				t.Fatalf("error_code=%v want %s", chart["error_code"], code)
			}
			if chart["verification"] != nil {
				t.Fatalf("%s must not offer verification: %v", code, chart["verification"])
			}
			if backend.registerCount() != 0 {
				t.Fatalf("%s started a browser session: %d", code, backend.registerCount())
			}
		})
	}
}
