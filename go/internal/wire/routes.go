package wire

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/crawlerconfig"
	"javsp-go/internal/discovery"
	"javsp-go/internal/fnos"
	"javsp-go/internal/httpsrv"
	"javsp-go/internal/memmon"
	"javsp-go/internal/sidecar"
	"javsp-go/internal/sysupdate"
	"javsp-go/internal/tasks"
)

// registerWiredRoutes mounts the routes A2/A3/A4 implement in front of the
// httpsrv 501 stubs (the httpsrv handler stays the catch-all on "/").
func (a *App) registerWiredRoutes(mux *http.ServeMux) {
	// A4 extension API (session cookie checked through the ExtensionAPI.Auth
	// callback, which resolves the httpsrv session store).
	mux.Handle("POST /api/extension/owned", a.guard("POST", "/api/extension/owned", a.Extension.OwnedHandler()))
	mux.Handle("POST /api/extension/drafts", a.guard("POST", "/api/extension/drafts", a.Extension.CreateDraftHandler()))
	mux.Handle("POST /api/extension/drafts/{key}", a.guard("POST", "/api/extension/drafts/{key}", a.Extension.ConsumeDraftHandler()))

	// A4 AI host (admin, like the frozen route table).
	mux.Handle("GET /api/ai/settings", a.guard("GET", "/api/ai/settings", a.AI.SettingsHandler()))
	mux.Handle("PUT /api/ai/settings", a.guard("PUT", "/api/ai/settings", a.AI.SettingsHandler()))
	mux.Handle("POST /api/ai/test", a.guard("POST", "/api/ai/test", a.AI.TestHandler()))
	mux.Handle("POST /api/ai/models", a.guard("POST", "/api/ai/models", a.AI.ModelsHandler()))

	// A4 manual-browser internal callbacks (loopback + per-task token checks
	// live inside the handlers) and the admin control/desktop endpoints.
	mux.Handle("POST /api/manual-browser/internal/fetch", a.guard("POST", "/api/manual-browser/internal/fetch", a.Scopes.InternalFetchHandler()))
	mux.Handle("GET /api/manual-browser/internal/result/{job_id}", a.guard("GET", "/api/manual-browser/internal/result/{job_id}", a.Scopes.InternalResultHandler()))
	mux.Handle("GET /api/manual-browser", a.guard("GET", "/api/manual-browser", a.Control.SessionsHandler()))
	mux.Handle("DELETE /api/manual-browser/{session_id}", a.guard("DELETE", "/api/manual-browser/{session_id}", a.Control.SessionActionHandler("cancel")))
	mux.Handle("POST /api/manual-browser/{session_id}/extend", a.guard("POST", "/api/manual-browser/{session_id}/extend", a.Control.SessionActionHandler("extend")))
	mux.Handle("POST /api/manual-browser/{session_id}/refresh", a.guard("POST", "/api/manual-browser/{session_id}/refresh", a.Control.SessionActionHandler("refresh")))
	mux.Handle("GET /api/manual-browser/{session_id}/desktop", a.guard("WEBSOCKET", "/api/manual-browser/{session_id}/desktop", a.DesktopHandler))

	// A4 channel health (sidecar.HealthService).
	mux.Handle("GET /api/channel-health", a.guard("GET", "/api/channel-health", http.HandlerFunc(a.channelHealthHandler)))
	mux.Handle("POST /api/channel-health/probe", a.guard("POST", "/api/channel-health/probe", http.HandlerFunc(a.probeChannelsHandler)))
	mux.Handle("POST /api/channel-health/reset", a.guard("POST", "/api/channel-health/reset", http.HandlerFunc(a.resetChannelsHandler)))
	mux.Handle("PUT /api/channel-health/settings", a.guard("PUT", "/api/channel-health/settings", http.HandlerFunc(a.updateHealthSettingsHandler)))
	mux.Handle("POST /api/channel-health/{source}/probe", a.guard("POST", "/api/channel-health/{source}/probe", http.HandlerFunc(a.probeChannelHandler)))
	mux.Handle("POST /api/channel-health/{source}/reset", a.guard("POST", "/api/channel-health/{source}/reset", http.HandlerFunc(a.resetChannelHandler)))

	// A4 CookieCloud settings + sync.
	mux.Handle("GET /api/cookiecloud", a.guard("GET", "/api/cookiecloud", http.HandlerFunc(a.cookieCloudGetHandler)))
	mux.Handle("PUT /api/cookiecloud", a.guard("PUT", "/api/cookiecloud", http.HandlerFunc(a.cookieCloudPutHandler)))
	mux.Handle("POST /api/cookiecloud/sync", a.guard("POST", "/api/cookiecloud/sync", http.HandlerFunc(a.cookieCloudSyncHandler)))
	mux.Handle("POST /api/cookiecloud/test", a.guard("POST", "/api/cookiecloud/test", http.HandlerFunc(a.cookieCloudTestHandler)))

	// A4 subscriptions.
	mux.Handle("GET /api/subscriptions", a.guard("GET", "/api/subscriptions", http.HandlerFunc(a.subscriptionsListHandler)))
	mux.Handle("POST /api/subscriptions", a.guard("POST", "/api/subscriptions", http.HandlerFunc(a.subscriptionCreateHandler)))
	mux.Handle("POST /api/subscriptions/refresh", a.guard("POST", "/api/subscriptions/refresh", http.HandlerFunc(a.subscriptionsRefreshHandler)))
	mux.Handle("GET /api/subscriptions/actors", a.guard("GET", "/api/subscriptions/actors", http.HandlerFunc(a.subscriptionActorsHandler)))
	mux.Handle("GET /api/subscriptions/{subscription_id}", a.guard("GET", "/api/subscriptions/{subscription_id}", http.HandlerFunc(a.subscriptionGetHandler)))
	mux.Handle("PATCH /api/subscriptions/{subscription_id}", a.guard("PATCH", "/api/subscriptions/{subscription_id}", http.HandlerFunc(a.subscriptionPatchHandler)))
	mux.Handle("DELETE /api/subscriptions/{subscription_id}", a.guard("DELETE", "/api/subscriptions/{subscription_id}", http.HandlerFunc(a.subscriptionDeleteHandler)))

	// B5 video direct-play compatibility (missing ctts + B frames). The read
	// path is cache-only and starts an incremental background scan when the
	// catalog revision moves; rescan is admin-only.
	mux.Handle("GET /api/library/video-compatibility", a.guard("GET", "/api/library/video-compatibility", http.HandlerFunc(a.videoCompatHandler)))
	mux.Handle("POST /api/library/video-compatibility/rescan", a.guard("POST", "/api/library/video-compatibility/rescan", http.HandlerFunc(a.videoCompatRescanHandler)))

	// 324/325/326 ctts repair center (all Admin, fixed paths, no dynamic route
	// ambiguity). GET is read-only; POST enforces JSON + same-origin + no-store.
	mux.Handle("GET /api/library/video-repairs", a.guard("GET", "/api/library/video-repairs", http.HandlerFunc(a.videoRepairsRootHandler)))
	mux.Handle("GET /api/library/video-repairs/job", a.guard("GET", "/api/library/video-repairs/job", http.HandlerFunc(a.videoRepairJobHandler)))
	mux.Handle("POST /api/library/video-repairs/preview", a.guard("POST", "/api/library/video-repairs/preview", http.HandlerFunc(a.videoRepairPreviewHandler)))
	mux.Handle("POST /api/library/video-repairs/batches", a.guard("POST", "/api/library/video-repairs/batches", http.HandlerFunc(a.videoRepairBatchesHandler)))
	mux.Handle("POST /api/library/video-repairs/actions", a.guard("POST", "/api/library/video-repairs/actions", http.HandlerFunc(a.videoRepairActionsHandler)))
	mux.Handle("POST /api/library/video-repairs/settings", a.guard("POST", "/api/library/video-repairs/settings", http.HandlerFunc(a.videoRepairSettingsHandler)))
	mux.Handle("POST /api/library/video-repairs/clear", a.guard("POST", "/api/library/video-repairs/clear", http.HandlerFunc(a.videoRepairClearHandler)))

	// A2 task write operations (queue + tasks.db).
	mux.Handle("POST /api/tasks/{task_id}/cancel", a.guard("POST", "/api/tasks/{task_id}/cancel", http.HandlerFunc(a.taskCancelHandler)))
	mux.Handle("DELETE /api/tasks/{task_id}", a.guard("DELETE", "/api/tasks/{task_id}", http.HandlerFunc(a.taskDeleteHandler)))
	mux.Handle("POST /api/tasks/completed/clear", a.guard("POST", "/api/tasks/completed/clear", http.HandlerFunc(a.clearCompletedHandler)))
	mux.Handle("POST /api/tasks/failed/clear", a.guard("POST", "/api/tasks/failed/clear", http.HandlerFunc(a.clearFailedHandler)))
	mux.Handle("POST /api/tasks/clear-batch", a.guard("POST", "/api/tasks/clear-batch", http.HandlerFunc(a.clearBatchHandler)))

	// B2 crawler source management (11 routes: /api/crawler-config*, /api/crawlers,
	// /api/copy-crawlers). The package applies the frozen auth level through
	// Deps.Guard (wire's guard).
	a.CrawlerConfig.RegisterRoutes(mux)

	// B2 verification center (3 routes), javranking schedule/refresh (3 routes)
	// and the retired Sakura plugin routes (7 routes, 410 Gone + X-JavSP-Retired).
	a.Verif.RegisterRoutes(mux)

	// Read-only memory monitor (admin diagnostics: cgroup/proc/Go heap JSONL).
	memmon.RegisterRoutes(mux, a.guard, a.MemoryMonitor)

	// One-click system update (admin only; fixed Docker socket / legacy env).
	sysupdate.RegisterRoutes(mux, a.guard, a.SystemUpdate)

	// A3 fnos bridge read/write surface.
	mux.Handle("GET /api/fnos-bridge/config", a.guard("GET", "/api/fnos-bridge/config", http.HandlerFunc(a.fnosConfigHandler)))
	mux.Handle("PUT /api/fnos-bridge/config", a.guard("PUT", "/api/fnos-bridge/config", http.HandlerFunc(a.fnosSaveConfigHandler)))
	mux.Handle("GET /api/fnos-bridge/status", a.guard("GET", "/api/fnos-bridge/status", http.HandlerFunc(a.fnosStatusHandler)))
	mux.Handle("POST /api/fnos-bridge/run", a.guard("POST", "/api/fnos-bridge/run", http.HandlerFunc(a.fnosRunHandler)))
	mux.Handle("GET /api/fnos-bridge/logs", a.guard("GET", "/api/fnos-bridge/logs", http.HandlerFunc(a.fnosLogsHandler)))
	mux.Handle("GET /api/fnos-bridge/history", a.guard("GET", "/api/fnos-bridge/history", http.HandlerFunc(a.fnosHistoryHandler)))
}

// ---------------------------------------------------------------------------
// request helpers
// ---------------------------------------------------------------------------

func decodeBodyMap(r *http.Request) (map[string]any, error) {
	if r.Body == nil {
		return map[string]any{}, nil
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return map[string]any{}, nil
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	if out == nil {
		out = map[string]any{}
	}
	return out, nil
}

func writeDetail(w http.ResponseWriter, status int, detail string) {
	httpsrv.WriteJSON(w, status, httpsrv.NewOrderedMap().Set("detail", detail))
}

// ---------------------------------------------------------------------------
// channel health (A4 HealthService)
// ---------------------------------------------------------------------------

// knownSources mirrors source_health.known_sources: the union of the state
// file's sources, the vendor built-in crawler registry and the custom crawler
// directory, sorted. The health dashboard lists every registered source, not
// only the enabled selection (G1).
func (a *App) knownSources() []string {
	names := map[string]bool{}
	for _, name := range a.Health.StateSources() {
		names[name] = true
	}
	for name := range crawlerconfig.BuiltInPaths(filepath.Join(a.Options.VendorDir, "javsp", "web")) {
		names[name] = true
	}
	for name := range crawlerconfig.CustomPaths(a.crawlerStore.CustomCrawlersDir()) {
		names[name] = true
	}
	out := make([]string, 0, len(names))
	for name := range names {
		out = append(out, name)
	}
	sortStrings(out)
	return out
}

func (a *App) channelHealthHandler(w http.ResponseWriter, r *http.Request) {
	includeInactive := true
	if r.URL.Query().Has("include_inactive") {
		raw := r.URL.Query().Get("include_inactive")
		parsed, ok := httpsrv.ParsePyBool(raw)
		if !ok {
			httpsrv.WriteValidationErrors(w, []httpsrv.ValidationErrorItem{
				httpsrv.ErrBoolParsing(nil, raw).WithLoc([]any{"query", "include_inactive"}),
			})
			return
		}
		includeInactive = parsed
	}
	httpsrv.WriteJSON(w, http.StatusOK, a.Health.HealthSnapshot(a.knownSources(), a.activeSources(), includeInactive))
}

func (a *App) healthSummary() any {
	snapshot := a.Health.HealthSnapshot(a.knownSources(), a.activeSources(), true)
	value, _ := snapshot.Get("summary")
	return value
}

// probeRunnerWith builds the source_health._default_runner subprocess runner.
// RootDir is the repository root (tasks.SidecarRepoRoot, the same entry the
// task env carries): `python -m javsp_web.health_probe` imports javsp_web from
// there. G2 fixed the previous dirname(VendorDir)=vendor/ value that made every
// probe exit with module-not-found. configPath/budget carry the shared probe
// config and its flaresolverr-extended deadline (0/"" = per-source defaults).
func (a *App) probeRunnerWith(configPath string, budget float64) func(string, float64) sidecar.ProbeResult {
	return func(source string, timeout float64) sidecar.ProbeResult {
		deadline := budget
		if deadline <= 0 {
			deadline = timeout
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Duration((deadline+15)*float64(time.Second)))
		defer cancel()
		python := a.Options.PythonPath
		if strings.TrimSpace(python) == "" {
			python = strings.TrimSpace(os.Getenv("JAVSP_PYTHON"))
		}
		if python == "" {
			python = "python"
		}
		paths := sidecar.TaskPaths{
			RootDir:     tasks.SidecarRepoRoot(a.Options.VendorDir),
			DataDir:     a.Options.DataDir,
			VendorDir:   a.Options.VendorDir,
			CrawlersDir: a.Data.Path("crawlers"),
		}
		if strings.TrimSpace(configPath) == "" {
			configPath = a.Config.ConfigFile()
		}
		disabled := make([]string, 0)
		for name := range a.crawlerStore.DisabledBuiltIns() {
			disabled = append(disabled, name)
		}
		sort.Strings(disabled)
		return sidecar.RunHealthProbe(ctx, sidecar.HealthProbeConfig{
			Python:           python,
			Paths:            paths,
			ConfigPath:       configPath,
			Source:           source,
			Timeout:          timeout,
			Budget:           deadline,
			DisabledBuiltIns: disabled,
		})
	}
}

// probeConfig mirrors source_health._probe_config_data + _probe_deadline +
// _write_probe_config: the preset config (default preset when unset, base
// config fallback), the probe overrides (network timeout/retry, no scraping
// sleep, manual browser off) and a temp probe.yml under the data directory.
func (a *App) probeConfig(presetID string, timeout float64) (string, float64, func(), error) {
	var data map[string]any
	if snapshot, err := tasks.LoadPresetConfigData(a.Options.DataDir, a.Options.VendorDir, presetID); err == nil && snapshot != nil {
		data = snapshot.Config
	}
	if data == nil {
		data = tasks.LoadBaseConfig(a.Options.DataDir, a.Options.VendorDir)
	}
	network, _ := data["network"].(map[string]any)
	if network == nil {
		network = map[string]any{}
		data["network"] = network
	}
	if timeout > 0 {
		network["timeout"] = fmt.Sprintf("PT%dS", int(timeout))
		network["retry"] = 1
	}
	crawler, _ := data["crawler"].(map[string]any)
	if crawler == nil {
		crawler = map[string]any{}
		data["crawler"] = crawler
	}
	crawler["sleep_after_scraping"] = "PT0S"
	network["manual_browser_enabled"] = false
	deadline := probeDeadline(data, timeout)
	if err := os.MkdirAll(a.Options.DataDir, 0o755); err != nil {
		return "", deadline, nil, err
	}
	dir, err := os.MkdirTemp(a.Options.DataDir, "channel-health-")
	if err != nil {
		return "", deadline, nil, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	path := filepath.Join(dir, "probe.yml")
	content := httpsrv.DumpYAML(pyjson.ConvertToOrdered(data))
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		cleanup()
		return "", deadline, nil, err
	}
	return path, deadline, cleanup, nil
}

// probeDeadline mirrors source_health._probe_deadline: a FlareSolverr-enabled
// probe budget includes the configured challenge wait (clamped 5..60s) plus
// service overhead, doubled, on top of the network timeout.
func probeDeadline(data map[string]any, timeout float64) float64 {
	deadline := timeout
	network, _ := data["network"].(map[string]any)
	if network == nil {
		return deadline
	}
	if enabled, _ := network["flaresolverr_enabled"].(bool); !enabled {
		return deadline
	}
	wait := 60 // javsp.flaresolverr.MAX_WAIT_SECONDS
	if raw, ok := network["flaresolverr_timeout"]; ok && raw != nil {
		switch n := raw.(type) {
		case int:
			wait = n
		case int64:
			wait = int(n)
		case float64:
			wait = int(n)
		case string:
			if parsed, err := strconv.Atoi(strings.TrimSpace(n)); err == nil && parsed != 0 {
				wait = parsed
			}
		}
	}
	if wait < 5 {
		wait = 5
	}
	if wait > 60 {
		wait = 60
	}
	return deadline + 2*float64(wait+15) // SERVICE_OVERHEAD_SECONDS = 15
}

// probeAll mirrors source_health.probe_all: normalize+dedupe targets (default
// the sorted active selection), share one probe config, run with the settings
// concurrency and return rows sorted by (severity, source).
func (a *App) probeAll(sources []string, presetID string, force bool, origin string) []sidecar.HealthView {
	settings := a.Health.HealthSettings()
	timeout := float64(settings.ProbeTimeoutSeconds)
	input := sources
	if len(input) == 0 {
		input = a.activeSources()
	}
	targets := make([]string, 0, len(input))
	seen := map[string]bool{}
	for _, name := range input {
		normalized := sidecar.NormalizeSourceName(name)
		if normalized == "" || seen[normalized] {
			continue
		}
		seen[normalized] = true
		targets = append(targets, normalized)
	}
	if len(targets) == 0 {
		return []sidecar.HealthView{}
	}
	configPath, deadline, cleanup, cfgErr := a.probeConfig(presetID, timeout)
	if cleanup != nil {
		defer cleanup()
	}
	activeSet := map[string]bool{}
	for _, name := range a.activeSources() {
		activeSet[name] = true
	}
	workers := settings.ProbeConcurrency
	if workers > len(targets) {
		workers = len(targets)
	}
	if workers < 1 {
		workers = 1
	}
	rows := make([]sidecar.HealthView, len(targets))
	var wg sync.WaitGroup
	sem := make(chan struct{}, workers)
	for i, source := range targets {
		wg.Add(1)
		go func(i int, source string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			runner := a.probeRunnerWith(configPath, deadline)
			probeTimeout := timeout
			if cfgErr != nil {
				// The shared config could not be written: let each source rebuild
				// its own config so a slow source still gets its real budget.
				ownPath, ownDeadline, ownCleanup, _ := a.probeConfig(presetID, timeout)
				if ownCleanup != nil {
					defer ownCleanup()
				}
				runner = a.probeRunnerWith(ownPath, ownDeadline)
			}
			view, err := a.Health.ProbeSource(source, probeTimeout, runner, force, origin)
			if err == nil && view != nil {
				view.Active = activeSet[source]
				rows[i] = *view
			}
		}(i, source)
	}
	wg.Wait()
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].Severity != rows[j].Severity {
			return rows[i].Severity < rows[j].Severity
		}
		return rows[i].Source < rows[j].Source
	})
	return rows
}

func (a *App) probeChannelsHandler(w http.ResponseWriter, r *http.Request) {
	body, items, ok := decodePydanticBody(r)
	if !ok {
		httpsrv.WriteValidationErrors(w, items)
		return
	}
	// ProbeBody: sources list[str]|None, preset_id str|None (extras ignored).
	var sources []string
	if raw, exists := body.Get("sources"); exists && raw != nil {
		list, isList := raw.([]any)
		if !isList {
			httpsrv.WriteValidationErrors(w, []httpsrv.ValidationErrorItem{httpsrv.ErrListType([]any{"body", "sources"}, raw)})
			return
		}
		for i, entry := range list {
			text, isStr := entry.(string)
			if !isStr {
				httpsrv.WriteValidationErrors(w, []httpsrv.ValidationErrorItem{httpsrv.ErrStringType([]any{"body", "sources", i}, entry)})
				return
			}
			sources = append(sources, text)
		}
	}
	presetID := ""
	if raw, exists := body.Get("preset_id"); exists && raw != nil {
		text, isStr := raw.(string)
		if !isStr {
			httpsrv.WriteValidationErrors(w, []httpsrv.ValidationErrorItem{httpsrv.ErrStringType([]any{"body", "preset_id"}, raw)})
			return
		}
		presetID = text
	}
	rows := a.probeAll(sources, presetID, true, "manual")
	rowValues := make([]any, len(rows))
	for i, row := range rows {
		rowValues[i] = row
	}
	httpsrv.WriteJSON(w, http.StatusOK, httpsrv.NewOrderedMap().
		Set("sources", rowValues).
		Set("summary", a.healthSummary()).
		Set("settings", a.Health.HealthSettings()))
}

func (a *App) probeChannelHandler(w http.ResponseWriter, r *http.Request) {
	source := r.PathValue("source")
	settings := a.Health.HealthSettings()
	timeout := float64(settings.ProbeTimeoutSeconds)
	configPath, deadline, cleanup, _ := a.probeConfig("", timeout)
	if cleanup != nil {
		defer cleanup()
	}
	view, err := a.Health.ProbeSource(source, timeout, a.probeRunnerWith(configPath, deadline), true, "manual")
	if err != nil {
		writeDetail(w, http.StatusBadRequest, err.Error())
		return
	}
	for _, name := range a.activeSources() {
		if name == source {
			view.Active = true
			break
		}
	}
	httpsrv.WriteJSON(w, http.StatusOK, httpsrv.NewOrderedMap().
		Set("source", *view).
		Set("summary", a.healthSummary()))
}

func (a *App) resetChannelsHandler(w http.ResponseWriter, r *http.Request) {
	// source_health.reset_all drops the state/skip files and rebuilds defaults
	// (settings included), then the snapshot lists the full registry (G3).
	a.Health.ResetAll()
	a.activeMu.Lock()
	a.activeCache = nil
	a.activeMu.Unlock()
	httpsrv.WriteJSON(w, http.StatusOK, a.Health.HealthSnapshot(a.knownSources(), a.activeSources(), true))
}

func (a *App) resetChannelHandler(w http.ResponseWriter, r *http.Request) {
	view := a.Health.ResetSourceActive(r.PathValue("source"), a.activeSources())
	if view == nil {
		writeDetail(w, http.StatusBadRequest, "无效的渠道名称")
		return
	}
	httpsrv.WriteJSON(w, http.StatusOK, httpsrv.NewOrderedMap().
		Set("source", *view).
		Set("summary", a.healthSummary()))
}

func (a *App) updateHealthSettingsHandler(w http.ResponseWriter, r *http.Request) {
	body, items, ok := decodePydanticBody(r)
	if !ok {
		httpsrv.WriteValidationErrors(w, items)
		return
	}
	// HealthSettingsBody: six optional fields, pydantic lax coercion, errors
	// collected in field declaration order.
	values := map[string]any{}
	errs := []httpsrv.ValidationErrorItem{}
	if raw, exists := body.Get("auto_probe_enabled"); exists && raw != nil {
		parsed, item, ok := httpsrv.PyBoolFromAny(raw)
		if !ok {
			errs = append(errs, item.WithLoc([]any{"body", "auto_probe_enabled"}))
		} else {
			values["auto_probe_enabled"] = parsed
		}
	}
	for _, key := range []string{"probe_interval_seconds", "probe_timeout_seconds", "probe_concurrency", "cooldown_seconds", "cooldown_max_seconds"} {
		raw, exists := body.Get(key)
		if !exists || raw == nil {
			continue
		}
		parsed, item, ok := httpsrv.PyIntFromAny(raw)
		if !ok {
			errs = append(errs, item.WithLoc([]any{"body", key}))
			continue
		}
		values[key] = parsed
	}
	if len(errs) > 0 {
		httpsrv.WriteValidationErrors(w, errs)
		return
	}
	a.Health.UpdateHealthSettings(values)
	httpsrv.WriteJSON(w, http.StatusOK, a.Health.HealthSnapshot(a.knownSources(), a.activeSources(), true))
}

// decodePydanticBody reads a required JSON object body with FastAPI's error
// shapes: empty body -> missing(body), malformed JSON -> json_invalid at the
// scanner position, non-object -> model_attributes_type. ok=false means the
// items were already written by the caller's WriteValidationErrors path.
func decodePydanticBody(r *http.Request) (*httpsrv.OrderedMap, []httpsrv.ValidationErrorItem, bool) {
	return httpsrv.DecodeBodyOrdered(r)
}

func filepathDir(path string) string {
	trimmed := strings.TrimRight(strings.ReplaceAll(path, "\\", "/"), "/")
	if idx := strings.LastIndex(trimmed, "/"); idx > 0 {
		return trimmed[:idx]
	}
	return "."
}

// ---------------------------------------------------------------------------
// CookieCloud (A4 CookieCloudStore + CookieCloudSync + CookieCloudFetcher)
// ---------------------------------------------------------------------------

// cookieCloudPublic mirrors storage.get_cookiecloud_settings in Python key
// order (enabled, server_url, uuid, crypto_type, sync_interval_minutes,
// has_password, updated_at[, password]).
func (a *App) cookieCloudPublic(includePassword bool) *httpsrv.OrderedMap {
	settings := a.CookieStore.Settings(true)
	updatedAt := ""
	password := settings.Password
	if raw, err := a.Data.ReadBytes(fileCookieCloud); err == nil {
		if parsed, err := pyjson.ParseJSON(raw); err == nil {
			if obj, ok := parsed.(*pyjson.OrderedMap); ok {
				updatedAt = obj.String("updated_at")
				if stored, ok := obj.Get("password"); ok && stored != nil {
					password = strings.TrimSpace(toString(stored))
				}
			}
		}
	}
	out := httpsrv.NewOrderedMap().
		Set("enabled", settings.Enabled).
		Set("server_url", settings.ServerURL).
		Set("uuid", settings.UUID).
		Set("crypto_type", settings.CryptoType).
		Set("sync_interval_minutes", settings.SyncIntervalMinutes).
		Set("has_password", password != "").
		Set("updated_at", updatedAt)
	if includePassword {
		out.Set("password", password)
	}
	return out
}

func (a *App) cookieCloudSyncStatus() *httpsrv.OrderedMap {
	// cookiecloud.sync_status order: last_sync_at, last_attempt_at,
	// next_sync_at, last_error, then cookiecloud_summary (domains, cookies).
	status := a.CookieSync.SyncStatus()
	out := httpsrv.NewOrderedMap()
	for _, key := range []string{"last_sync_at", "last_attempt_at", "next_sync_at", "last_error", "domains", "cookies"} {
		if value, ok := status[key]; ok {
			out.Set(key, value)
		}
	}
	for _, key := range sortedKeys(status) {
		if !out.Has(key) {
			out.Set(key, status[key])
		}
	}
	return out
}

func (a *App) cookieCloudGetHandler(w http.ResponseWriter, r *http.Request) {
	httpsrv.WriteJSON(w, http.StatusOK, a.cookieCloudPublic(false).Set("sync", a.cookieCloudSyncStatus()))
}

func (a *App) cookieCloudPutHandler(w http.ResponseWriter, r *http.Request) {
	body, err := decodeBodyMap(r)
	if err != nil {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	current := a.CookieStore.Settings(true)
	enabled, _ := body["enabled"].(bool)
	serverURL := strings.TrimSpace(strings.TrimRight(toStringValue(body["server_url"]), "/"))
	uuid := strings.TrimSpace(toStringValue(body["uuid"]))
	cryptoType := strings.TrimSpace(toStringValue(body["crypto_type"]))
	if cryptoType == "" {
		cryptoType = current.CryptoType
	}
	switch cryptoType {
	case "auto", "legacy", "aes-128-cbc-fixed":
	default:
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	clearPassword, _ := body["clear_password"].(bool)
	password := current.Password
	if raw, ok := body["password"]; ok && raw != nil {
		if text, ok := raw.(string); ok && text != "" {
			password = text
		}
	}
	if clearPassword {
		password = ""
	}
	interval := current.SyncIntervalMinutes
	if value, ok := intValue(body["sync_interval_minutes"]); ok {
		if value < 1 {
			value = 1
		}
		if value > 1440 {
			value = 1440
		}
		interval = value
	}
	if enabled && (serverURL == "" || uuid == "") {
		writeDetail(w, http.StatusBadRequest, "启用 CookieCloud 前请填写服务地址和 UUID")
		return
	}
	if enabled && clearPassword {
		writeDetail(w, http.StatusBadRequest, "启用 CookieCloud 时不能清除密码")
		return
	}
	if enabled && password == "" {
		writeDetail(w, http.StatusBadRequest, "启用 CookieCloud 前请填写密码")
		return
	}
	if err := sidecar.ValidateServerURL(serverURL); err != nil {
		writeDetail(w, http.StatusBadRequest, err.Error())
		return
	}
	saved := sidecar.CookieCloudSettings{
		Enabled: enabled, ServerURL: serverURL, UUID: uuid, Password: password,
		CryptoType: cryptoType, SyncIntervalMinutes: interval,
	}
	if err := a.CookieStore.Save(saved); err != nil {
		writeDetail(w, http.StatusInternalServerError, "保存 CookieCloud 设置失败："+err.Error())
		return
	}
	// The Python file carries updated_at; A4's Save owns every other field.
	a.touchCookieCloudTimestamp()
	httpsrv.WriteJSON(w, http.StatusOK, a.cookieCloudPublic(false).Set("sync", a.cookieCloudSyncStatus()))
}

// touchCookieCloudTimestamp adds storage's updated_at field to cookiecloud.json
// without disturbing the A4 writer's field set.
func (a *App) touchCookieCloudTimestamp() {
	raw, err := a.Data.ReadBytes(fileCookieCloud)
	if err != nil {
		return
	}
	parsed, err := pyjson.ParseJSON(raw)
	if err != nil {
		return
	}
	obj, ok := parsed.(*pyjson.OrderedMap)
	if !ok {
		return
	}
	obj.Set("updated_at", time.Now().UTC().Format("2006-01-02T15:04:05+00:00"))
	_ = a.Data.WriteJSON(fileCookieCloud, obj)
}

func (a *App) cookieCloudSyncHandler(w http.ResponseWriter, r *http.Request) {
	settings := a.CookieStore.Settings(true)
	if !settings.Enabled {
		writeDetail(w, http.StatusBadRequest, "请先保存并启用 CookieCloud")
		return
	}
	if _, err := a.CookieSync.SyncedCookies(settings, true, 15*time.Second); err != nil {
		var ccErr *sidecar.CookieCloudError
		if errors.As(err, &ccErr) {
			writeDetail(w, http.StatusBadRequest, ccErr.Error())
			return
		}
		writeDetail(w, http.StatusBadRequest, err.Error())
		return
	}
	httpsrv.WriteJSON(w, http.StatusOK, httpsrv.NewOrderedMap().
		Set("ok", true).
		Set("sync", a.cookieCloudSyncStatus()))
}

func (a *App) cookieCloudTestHandler(w http.ResponseWriter, r *http.Request) {
	body, err := decodeBodyMap(r)
	if err != nil {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	configured := a.CookieStore.Settings(true)
	settings := configured
	settings.Enabled, _ = body["enabled"].(bool)
	if value := strings.TrimSpace(toStringValue(body["server_url"])); value != "" {
		settings.ServerURL = strings.TrimRight(value, "/")
	}
	if value := strings.TrimSpace(toStringValue(body["uuid"])); value != "" {
		settings.UUID = value
	}
	if value := strings.TrimSpace(toStringValue(body["crypto_type"])); value != "" {
		settings.CryptoType = value
	}
	if text, ok := body["password"].(string); ok && text != "" {
		settings.Password = text
	} else {
		settings.Password = configured.Password
	}
	if err := sidecar.ValidateServerURL(settings.ServerURL); err != nil {
		writeDetail(w, http.StatusBadRequest, err.Error())
		return
	}
	cookies, err := sidecar.FetchCookieCloud(settings, 15*time.Second, nil)
	if err != nil {
		var ccErr *sidecar.CookieCloudError
		if errors.As(err, &ccErr) {
			writeDetail(w, http.StatusBadRequest, ccErr.Error())
			return
		}
		writeDetail(w, http.StatusBadRequest, err.Error())
		return
	}
	domains, count := sidecar.CookieCloudSummary(cookies)
	httpsrv.WriteJSON(w, http.StatusOK, httpsrv.NewOrderedMap().
		Set("ok", true).
		Set("domains", domains).
		Set("cookies", count))
}

// ---------------------------------------------------------------------------
// subscriptions (A4 discovery.Subscriptions)
// ---------------------------------------------------------------------------

func (a *App) subscriptionRows() ([]any, bool, error) {
	records, order, pending, err := a.Subscriptions.Snapshot()
	if err != nil {
		return nil, false, err
	}
	owned := a.inventory()
	items := make([]any, 0, len(order))
	for _, id := range order {
		items = append(items, discovery.PublicSubscriptionRow(records[id], owned.markOrdered, pending))
	}
	return items, len(pending) > 0, nil
}

func (a *App) subscriptionsListHandler(w http.ResponseWriter, r *http.Request) {
	items, refreshing, err := a.subscriptionRows()
	if err != nil {
		writeDetail(w, http.StatusInternalServerError, "订阅数据读取失败："+err.Error())
		return
	}
	httpsrv.WriteJSON(w, http.StatusOK, httpsrv.NewOrderedMap().
		Set("refreshing", refreshing).
		Set("items", items))
}

func (a *App) subscriptionsRefreshHandler(w http.ResponseWriter, r *http.Request) {
	ids, err := a.Subscriptions.Enqueue(false)
	if err != nil {
		writeDetail(w, http.StatusInternalServerError, "订阅刷新排队失败："+err.Error())
		return
	}
	httpsrv.WriteJSON(w, http.StatusAccepted, httpsrv.NewOrderedMap().Set("refreshing", len(ids) > 0))
}

var actorIDPattern = regexp.MustCompile(`^[A-Za-z0-9]{2,32}$`)

func (a *App) subscriptionCreateHandler(w http.ResponseWriter, r *http.Request) {
	body, items, ok := decodePydanticBody(r)
	if !ok {
		httpsrv.WriteValidationErrors(w, items)
		return
	}
	// CreateSubscription: kind Literal['film','actor'], value str(1..250).
	errs := []httpsrv.ValidationErrorItem{}
	kind := ""
	if raw, exists := body.Get("kind"); !exists {
		errs = append(errs, httpsrv.ErrMissing([]any{"body", "kind"}, body))
	} else if text, isStr := raw.(string); !isStr || (text != "film" && text != "actor") {
		errs = append(errs, httpsrv.ErrLiteral([]any{"body", "kind"}, raw, "'film' or 'actor'"))
	} else {
		kind = text
	}
	rawValue := ""
	if raw, exists := body.Get("value"); !exists {
		errs = append(errs, httpsrv.ErrMissing([]any{"body", "value"}, body))
	} else if text, isStr := raw.(string); !isStr {
		errs = append(errs, httpsrv.ErrStringType([]any{"body", "value"}, raw))
	} else {
		n := utf8.RuneCountInString(text)
		switch {
		case n < 1:
			errs = append(errs, httpsrv.ErrStringTooShort([]any{"body", "value"}, text, 1, n))
		case n > 250:
			errs = append(errs, httpsrv.ErrStringTooLong([]any{"body", "value"}, text, 250, n))
		default:
			rawValue = text
		}
	}
	if len(errs) > 0 {
		httpsrv.WriteValidationErrors(w, errs)
		return
	}
	name := ""
	sourceURL := ""
	if kind == "film" {
		value, ok := discovery.NormalizeCode(rawValue)
		if !ok || value == "" {
			writeDetail(w, http.StatusUnprocessableEntity, "请输入完整的影片番号，例如 ABC-123 或 FC2-PPV-1234567")
			return
		}
		name = value
		rawValue = value
	} else {
		value := strings.TrimSpace(rawValue)
		if strings.HasPrefix(value, discovery.JavDB+"/actors/") {
			if parsed, parseErr := url.Parse(value); parseErr == nil {
				value = strings.TrimRight(strings.TrimPrefix(parsed.Path, "/actors/"), "/")
			}
		}
		if !actorIDPattern.MatchString(value) {
			writeDetail(w, http.StatusUnprocessableEntity, "请选择演员搜索结果，或输入有效的 JavDB 演员链接")
			return
		}
		actor, _, err := a.Catalog.ActorDetail(value)
		if err != nil {
			var sourceErr *discovery.SourceError
			if errors.As(err, &sourceErr) && sourceErr.Status == 404 {
				writeDetail(w, http.StatusUnprocessableEntity, "无法识别演员，请从搜索结果选择或检查演员链接")
				return
			}
			writeDetail(w, http.StatusBadGateway, err.Error())
			return
		}
		name, _ = actor["name"].(string)
		sourceURL, _ = actor["url"].(string)
		rawValue = value
	}
	row, err := a.Subscriptions.Create(kind, rawValue, name, sourceURL)
	if err != nil {
		writeDetail(w, http.StatusInternalServerError, "订阅保存失败："+err.Error())
		return
	}
	if row == nil {
		writeDetail(w, http.StatusConflict, "该影片或演员已订阅")
		return
	}
	owned := a.inventory()
	httpsrv.WriteJSON(w, http.StatusCreated, discovery.PublicSubscriptionRow(row, owned.markOrdered, nil))
}

func (a *App) subscriptionGetHandler(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("subscription_id")
	records, _, pending, err := a.Subscriptions.Snapshot()
	if err != nil {
		writeDetail(w, http.StatusInternalServerError, "订阅数据读取失败："+err.Error())
		return
	}
	row, ok := records[id]
	if !ok {
		writeDetail(w, http.StatusNotFound, "订阅不存在")
		return
	}
	owned := a.inventory()
	httpsrv.WriteJSON(w, http.StatusOK, discovery.PublicSubscriptionRow(row, owned.markOrdered, pending))
}

func (a *App) subscriptionPatchHandler(w http.ResponseWriter, r *http.Request) {
	body, items, ok := decodePydanticBody(r)
	if !ok {
		httpsrv.WriteValidationErrors(w, items)
		return
	}
	// PauseSubscription: paused bool (required).
	raw, exists := body.Get("paused")
	if !exists {
		httpsrv.WriteValidationErrors(w, []httpsrv.ValidationErrorItem{httpsrv.ErrMissing([]any{"body", "paused"}, body)})
		return
	}
	paused, item, ok := httpsrv.PyBoolFromAny(raw)
	if !ok {
		httpsrv.WriteValidationErrors(w, []httpsrv.ValidationErrorItem{item.WithLoc([]any{"body", "paused"})})
		return
	}
	row, err := a.Subscriptions.Modify(r.PathValue("subscription_id"), &paused)
	if err != nil {
		writeDetail(w, http.StatusInternalServerError, "订阅保存失败："+err.Error())
		return
	}
	if row == nil {
		writeDetail(w, http.StatusNotFound, "订阅不存在")
		return
	}
	a.subscriptionGetHandler(w, r)
}

func (a *App) subscriptionDeleteHandler(w http.ResponseWriter, r *http.Request) {
	row, err := a.Subscriptions.Modify(r.PathValue("subscription_id"), nil)
	if err != nil {
		writeDetail(w, http.StatusInternalServerError, "订阅保存失败："+err.Error())
		return
	}
	if row == nil {
		writeDetail(w, http.StatusNotFound, "订阅不存在")
		return
	}
	httpsrv.WriteJSON(w, http.StatusOK, httpsrv.NewOrderedMap().Set("ok", true))
}

func (a *App) subscriptionActorsHandler(w http.ResponseWriter, r *http.Request) {
	if !r.URL.Query().Has("query") {
		httpsrv.WriteValidationErrors(w, []httpsrv.ValidationErrorItem{httpsrv.ErrMissing([]any{"query", "query"}, nil)})
		return
	}
	raw := r.URL.Query().Get("query")
	n := utf8.RuneCountInString(raw)
	if n < 1 {
		httpsrv.WriteValidationErrors(w, []httpsrv.ValidationErrorItem{httpsrv.ErrStringTooShort([]any{"query", "query"}, raw, 1, n)})
		return
	}
	if n > 120 {
		httpsrv.WriteValidationErrors(w, []httpsrv.ValidationErrorItem{httpsrv.ErrStringTooLong([]any{"query", "query"}, raw, 120, n)})
		return
	}
	value := strings.TrimSpace(raw)
	if value == "" {
		writeDetail(w, http.StatusUnprocessableEntity, "请输入演员名")
		return
	}
	items, err := a.Catalog.Actors(value)
	if err != nil {
		var sourceErr *discovery.SourceError
		if errors.As(err, &sourceErr) {
			writeDetail(w, http.StatusBadGateway, err.Error())
			return
		}
		// ValueError (e.g. an ambiguous alias) is a 422 like find_actors.
		writeDetail(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	out := make([]any, 0, len(items))
	for _, item := range items {
		out = append(out, httpsrv.NewOrderedMap().
			Set("id", item["id"]).
			Set("name", item["name"]).
			Set("url", item["url"]))
	}
	httpsrv.WriteJSON(w, http.StatusOK, httpsrv.NewOrderedMap().Set("items", out))
}

// ---------------------------------------------------------------------------
// A2 task write operations
// ---------------------------------------------------------------------------

func (a *App) taskCancelHandler(w http.ResponseWriter, r *http.Request) {
	if a.Manager == nil {
		writeDetail(w, http.StatusServiceUnavailable, "任务队列未启动")
		return
	}
	ctx, cancel := readCtx()
	defer cancel()
	cancelled, err := a.Manager.Cancel(ctx, r.PathValue("task_id"))
	if err != nil || !cancelled {
		writeDetail(w, http.StatusBadRequest, "任务当前不可取消")
		return
	}
	a.Scopes.CloseScope(r.PathValue("task_id"))
	a.markCancelling(r.PathValue("task_id"))
	httpsrv.WriteJSON(w, http.StatusOK, httpsrv.NewOrderedMap().Set("ok", true))
}

func (a *App) taskDeleteHandler(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := readCtx()
	defer cancel()
	taskID := r.PathValue("task_id")
	record, err := a.Tasks.Record(ctx, taskID, false)
	if err != nil {
		writeDetail(w, http.StatusInternalServerError, "任务读取失败："+err.Error())
		return
	}
	if record == nil || record.String("status") == "running" {
		writeDetail(w, http.StatusBadRequest, "任务不存在或仍在运行，请先停止任务")
		return
	}
	if record.String("status") == "queued" && a.Manager != nil {
		_, _ = a.Manager.Cancel(ctx, taskID)
	}
	deleted, err := a.Tasks.Delete(ctx, taskID)
	if err != nil || !deleted {
		writeDetail(w, http.StatusBadRequest, "任务不存在或仍在运行，请先停止任务")
		return
	}
	a.removeTaskConfig(record.String("config_path"))
	a.cleanupTaskPreviewArtifacts(taskID)
	httpsrv.WriteJSON(w, http.StatusOK, httpsrv.NewOrderedMap().Set("ok", true))
}

// cleanupTaskPreviewArtifacts deletes the deleted tasks' controlled preview
// state/cache files (L-3), leaving other tasks' cache and media directories
// untouched.
func (a *App) cleanupTaskPreviewArtifacts(taskIDs ...string) {
	if a == nil || a.Artwork == nil {
		return
	}
	for _, id := range taskIDs {
		if strings.TrimSpace(id) != "" {
			a.Artwork.CleanupTaskPreview(id)
		}
	}
}

// removeTaskConfig mirrors tasks._unlink_task_config: only files inside
// data/task-config are removed.
func (a *App) removeTaskConfig(configPath string) {
	value := strings.TrimSpace(configPath)
	if value == "" {
		return
	}
	folder := a.Data.Path("task-config")
	absFolder, err := absPath(folder)
	if err != nil {
		return
	}
	absConfig, err := absPath(value)
	if err != nil {
		return
	}
	if parentDir(absConfig) != absFolder {
		return
	}
	_ = os.Remove(absConfig)
}

func (a *App) clearIdleTasks(w http.ResponseWriter, candidates []string, status string) {
	ctx, cancel := readCtx()
	defer cancel()
	removed, err := a.Tasks.DeleteIdle(ctx, candidates, status)
	if err != nil {
		writeDetail(w, http.StatusInternalServerError, "清理任务记录失败："+err.Error())
		return
	}
	deleted := make([]any, 0, len(removed))
	for _, id := range candidates {
		if configPath, ok := removed[id]; ok {
			deleted = append(deleted, id)
			a.removeTaskConfig(configPath)
		}
	}
	if len(removed) > 0 {
		cleaned := make([]string, 0, len(removed))
		for id := range removed {
			cleaned = append(cleaned, id)
		}
		a.cleanupTaskPreviewArtifacts(cleaned...)
	}
	httpsrv.WriteJSON(w, http.StatusOK, httpsrv.NewOrderedMap().
		Set("deleted", len(deleted)).
		Set("deleted_ids", deleted).
		Set("skipped", len(candidates)-len(deleted)))
}

func (a *App) clearCompletedHandler(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := readCtx()
	defer cancel()
	ids, err := a.Tasks.CompletedIDs(ctx)
	if err != nil {
		writeDetail(w, http.StatusInternalServerError, "清理任务记录失败："+err.Error())
		return
	}
	a.clearIdleTasks(w, ids, "succeeded")
}

func (a *App) clearFailedHandler(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := readCtx()
	defer cancel()
	ids, err := a.Tasks.FailedIDs(ctx)
	if err != nil {
		writeDetail(w, http.StatusInternalServerError, "清理任务记录失败："+err.Error())
		return
	}
	a.clearIdleTasks(w, ids, "failed")
}

func (a *App) clearBatchHandler(w http.ResponseWriter, r *http.Request) {
	body, items, ok := decodePydanticBody(r)
	if !ok {
		httpsrv.WriteValidationErrors(w, items)
		return
	}
	ids, errs := httpsrv.ValidateBatchIDs(body)
	if len(errs) > 0 {
		httpsrv.WriteValidationErrors(w, errs)
		return
	}
	for i, id := range ids {
		ids[i] = strings.TrimSpace(id)
	}
	ctx, cancel := readCtx()
	defer cancel()
	// tasks.clear_selected_tasks passes active = _processes | running_jobs |
	// _cancelled_tasks so a row whose subprocess is still exiting is reported as
	// "任务进程仍在退出" instead of being deleted.
	active := []string{}
	if a.Manager != nil {
		for _, id := range ids {
			if record, _ := a.Tasks.Record(ctx, id, false); record != nil && record.String("status") == "running" {
				active = append(active, id)
			}
		}
		active = append(active, a.reservedTaskIDs()...)
	}
	outcome, err := a.Tasks.DeleteSelected(ctx, ids, active)
	if err != nil {
		writeDetail(w, http.StatusInternalServerError, "清理任务记录失败："+err.Error())
		return
	}
	for _, id := range outcome.DeletedIDs {
		a.removeTaskConfig(outcome.ConfigPaths[id])
	}
	a.cleanupTaskPreviewArtifacts(outcome.DeletedIDs...)
	deleted := make([]any, 0, len(outcome.DeletedIDs))
	for _, id := range outcome.DeletedIDs {
		deleted = append(deleted, id)
	}
	// task_store.delete_selected reports skipped as [{id, reason}]; the frontend
	// spreads it into an array, so the count must never be emitted here.
	skipped := make([]any, 0, len(outcome.Skipped))
	for _, item := range outcome.Skipped {
		skipped = append(skipped, httpsrv.NewOrderedMap().
			Set("id", item.ID).
			Set("reason", item.Reason))
	}
	httpsrv.WriteJSON(w, http.StatusOK, httpsrv.NewOrderedMap().
		Set("deleted", len(deleted)).
		Set("deleted_ids", deleted).
		Set("skipped", skipped))
}

// ---------------------------------------------------------------------------
// A3 fnos bridge
// ---------------------------------------------------------------------------

func (a *App) fnosSettingsPayload(settings fnos.BridgeSettings, r *http.Request) *httpsrv.OrderedMap {
	payload := orderedStruct(settings)
	_, role, ok := a.currentUserSnapshot(r)
	if !ok || role != "admin" {
		if proxy := payload.String("proxy"); proxy != "" {
			payload.Set("proxy", httpsrv.RedactURL(proxy))
		}
	}
	return payload
}

func (a *App) fnosConfigPayload(r *http.Request) *httpsrv.OrderedMap {
	settings := a.Fnos.Settings()
	return httpsrv.NewOrderedMap().
		Set("settings", a.fnosSettingsPayload(settings, r)).
		Set("preflight", a.fnosPreflight(settings))
}

// fnosPreflight mirrors fnos_bridge.manager.preflight: per-path existence
// blocks for media_dirs (a list of {path, exists}), trim_db (a single
// {path, exists} file check) and trim_img_dir (a {path, exists} directory
// check). The mount probe result is recomputed by RunOnce itself.
func (a *App) fnosPreflight(settings fnos.BridgeSettings) *httpsrv.OrderedMap {
	dirs := make([]any, 0, len(settings.MediaDirs))
	for _, dir := range settings.MediaDirs {
		info, err := os.Stat(dir)
		dirs = append(dirs, httpsrv.NewOrderedMap().
			Set("path", dir).
			Set("exists", err == nil && info.IsDir()))
	}
	trimDBInfo, trimDBErr := os.Stat(settings.TrimDB)
	trimImgInfo, trimImgErr := os.Stat(settings.TrimImgDir)
	return httpsrv.NewOrderedMap().
		Set("media_dirs", dirs).
		Set("trim_db", httpsrv.NewOrderedMap().
			Set("path", settings.TrimDB).
			Set("exists", trimDBErr == nil && trimDBInfo.Mode().IsRegular())).
		Set("trim_img_dir", httpsrv.NewOrderedMap().
			Set("path", settings.TrimImgDir).
			Set("exists", trimImgErr == nil && trimImgInfo.IsDir()))
}

func (a *App) fnosConfigHandler(w http.ResponseWriter, r *http.Request) {
	httpsrv.WriteJSON(w, http.StatusOK, a.fnosConfigPayload(r))
}

func (a *App) fnosSaveConfigHandler(w http.ResponseWriter, r *http.Request) {
	body, err := decodeBodyMap(r)
	if err != nil {
		writeDetail(w, http.StatusBadRequest, "请求内容必须是 JSON 对象")
		return
	}
	values := body
	if inner, ok := body["settings"].(map[string]any); ok {
		values = inner
	}
	settings, problems := a.Fnos.SaveSettings(values)
	if len(problems) > 0 {
		writeDetail(w, http.StatusBadRequest, strings.Join(problems, "；"))
		return
	}
	httpsrv.WriteJSON(w, http.StatusOK, httpsrv.NewOrderedMap().
		Set("settings", a.fnosSettingsPayload(settings, r)).
		Set("preflight", a.fnosPreflight(settings)))
}

// fnosStatusHandler mirrors fnos_bridge_api.fnos_bridge_status: the full
// BridgeManager.status dict (running/syncing/enabled/settings/last_run/
// next_run*/logs_tail/auto_sync_*/resume_pending/current_mode/incremental/
// preflight) plus the appended thumb_audit_status key.
func (a *App) fnosStatusHandler(w http.ResponseWriter, r *http.Request) {
	a.fnosMu.Lock()
	syncing := a.fnosRunning
	currentMode := a.fnosCurrentMode
	lastRun := a.fnosLastRun
	a.fnosMu.Unlock()
	if lastRun == nil {
		// BridgeManager.status loads persisted history when _last_run is None so
		// a finished run survives a container/process restart.
		if runs, err := fnos.LoadHistoryRuns(a.Options.DataDir); err != nil {
			a.Fnos.Log("[ERROR] 同步历史读取失败：" + err.Error())
		} else if len(runs) > 0 {
			lastRun = runs[0]
			a.fnosMu.Lock()
			if a.fnosLastRun == nil {
				a.fnosLastRun = lastRun
			}
			a.fnosMu.Unlock()
		}
	}
	settings := a.Fnos.Settings()
	loc := tasks.BridgeLocation()
	schedule := a.FnosScheduler.Status()
	var nextRun any
	var nextRunTS any
	if schedule.NextRun != nil {
		nextRun = time.Unix(int64(*schedule.NextRun), 0).In(loc).Format("2006-01-02 15:04:05")
		nextRunTS = *schedule.NextRun
	}
	var autoDueTS any
	if schedule.AutoDue != nil {
		autoDueTS = *schedule.AutoDue
	}
	var currentModeValue any
	if currentMode != "" {
		currentModeValue = currentMode
	}
	var lastRunValue any
	if lastRun != nil {
		lastRunValue = lastRun
	}
	payload := httpsrv.NewOrderedMap().
		Set("running", a.schedulerStarted).
		Set("syncing", syncing).
		Set("enabled", settings.Enabled).
		Set("settings", a.fnosSettingsPayload(settings, r)).
		Set("last_run", lastRunValue).
		Set("next_run", nextRun).
		Set("next_run_tz", loc.String()).
		Set("next_run_ts", nextRunTS).
		Set("logs_tail", lastStrings(a.Fnos.Logs(5))).
		Set("auto_sync_pending", schedule.AutoDue != nil).
		Set("auto_sync_due_ts", autoDueTS).
		Set("resume_pending", schedule.ResumeDue != nil).
		Set("current_mode", currentModeValue).
		Set("incremental", a.fnosIncrementalStats()).
		Set("preflight", a.fnosPreflight(settings)).
		Set("thumb_audit_status", fnosThumbAuditStatus(lastRun))
	httpsrv.WriteJSON(w, http.StatusOK, payload)
}

// fnosIncrementalStats mirrors manager._state_stats: the empty literal when no
// state file exists (status polls must never create it), otherwise the state
// stats projection in sync_state.stats key order.
func (a *App) fnosIncrementalStats() *httpsrv.OrderedMap {
	empty := func() *httpsrv.OrderedMap {
		return httpsrv.NewOrderedMap().
			Set("known", 0).Set("pending", 0).Set("retry", 0).
			Set("baseline_at", 0).Set("baseline_entries", 0).
			Set("last_batch", nil)
	}
	state := fnos.NewState(a.Options.DataDir)
	if !state.StateExists() {
		return empty()
	}
	stats, err := state.Stats()
	if err != nil {
		return empty()
	}
	out := httpsrv.NewOrderedMap().
		Set("known", stats.Known).
		Set("pending", stats.Pending).
		Set("retry", stats.Retry).
		Set("baseline_at", stats.BaselineAt).
		Set("baseline_entries", stats.BaselineEntries)
	if stats.LastBatch == nil {
		out.Set("last_batch", nil)
		return out
	}
	batch := httpsrv.NewOrderedMap()
	for _, key := range []string{"id", "mode", "scope", "status", "started_at", "finished_at",
		"total", "updated", "skipped", "failed", "resumed", "error"} {
		batch.Set(key, stats.LastBatch[key])
	}
	out.Set("last_batch", batch)
	return out
}

// fnosThumbAuditStatus mirrors the API's `last_run.get("thumb_audit") or None`.
// lastRun is the ordered history record (or a fallback struct rendering); the
// Go Summary always carries a zero-value AuditResult for an unrun audit, which
// is Python's falsy {} and therefore None in the status payload.
func fnosThumbAuditStatus(lastRun any) any {
	run, ok := lastRun.(*httpsrv.OrderedMap)
	if !ok || run == nil {
		return nil
	}
	value, ok := run.Get("thumb_audit")
	if !ok || value == nil {
		return nil
	}
	audit, ok := value.(*httpsrv.OrderedMap)
	if !ok {
		return value
	}
	if audit.Len() == 0 {
		return nil
	}
	zero := true
	for _, key := range audit.Keys() {
		field, _ := audit.Get(key)
		if pyjson.Truthy(field) {
			zero = false
			break
		}
	}
	if zero {
		return nil
	}
	return value
}

func (a *App) fnosRunHandler(w http.ResponseWriter, r *http.Request) {
	body, err := decodeBodyMap(r)
	if err != nil {
		writeDetail(w, http.StatusBadRequest, "请求内容必须是 JSON 对象")
		return
	}
	dryRun, _ := body["dry_run"].(bool)
	requested := strings.ToLower(strings.TrimSpace(toStringValue(body["mode"])))
	if requested == "" {
		requested = "incremental"
	}
	if requested != "incremental" && requested != "full" {
		writeDetail(w, http.StatusBadRequest, "同步模式只能是增量或全库")
		return
	}
	runMode := "manual"
	if requested == "full" {
		runMode = "full"
	}
	if !a.tryStartFnosRun(runMode, "", nil, dryRun) {
		writeDetail(w, http.StatusConflict, "正在同步中，请稍候")
		return
	}
	scope := "incremental"
	if runMode == "full" {
		scope = "full"
	}
	httpsrv.WriteJSON(w, http.StatusOK, httpsrv.NewOrderedMap().
		Set("started", true).
		Set("dry_run", dryRun).
		Set("mode", runMode).
		Set("scope", scope))
}

func (a *App) fnosLogsHandler(w http.ResponseWriter, r *http.Request) {
	limit := 200
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if value, err := strconv.Atoi(raw); err == nil {
			if value < 1 {
				value = 1
			}
			if value > 800 {
				value = 800
			}
			limit = value
		} else {
			writeDetail(w, http.StatusUnprocessableEntity, "请求参数无效")
			return
		}
	}
	logs := a.Fnos.Logs(limit)
	out := make([]any, 0, len(logs))
	for _, line := range logs {
		out = append(out, line)
	}
	httpsrv.WriteJSON(w, http.StatusOK, httpsrv.NewOrderedMap().Set("logs", out))
}

func (a *App) fnosHistoryHandler(w http.ResponseWriter, r *http.Request) {
	runs, err := fnos.LoadHistoryRuns(a.Options.DataDir)
	if err != nil {
		a.Fnos.Log("[ERROR] 同步历史读取失败：" + err.Error())
		runs = []*pyjson.OrderedMap{}
	}
	if len(runs) > 0 {
		a.fnosMu.Lock()
		if a.fnosLastRun == nil {
			a.fnosLastRun = runs[0]
		}
		a.fnosMu.Unlock()
	}
	out := make([]any, len(runs))
	for index, run := range runs {
		out[index] = run
	}
	httpsrv.WriteJSON(w, http.StatusOK, httpsrv.NewOrderedMap().Set("runs", out))
}

// ---------------------------------------------------------------------------
// misc helpers
// ---------------------------------------------------------------------------

func lastStrings(values []string) []any {
	out := make([]any, 0, len(values))
	for _, value := range values {
		out = append(out, value)
	}
	return out
}

// orderedStruct renders a struct with JSON tags as an ordered object.
func orderedStruct(v any) *httpsrv.OrderedMap {
	raw, err := json.Marshal(v)
	if err != nil {
		return httpsrv.NewOrderedMap()
	}
	parsed, err := pyjson.ParseJSON(raw)
	if err != nil {
		return httpsrv.NewOrderedMap()
	}
	if obj, ok := parsed.(*httpsrv.OrderedMap); ok {
		return obj
	}
	return httpsrv.NewOrderedMap()
}

func toStringValue(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case pyjson.Number:
		return string(t)
	case json.Number:
		return string(t)
	case float64:
		if t == float64(int64(t)) {
			return strconv.FormatInt(int64(t), 10)
		}
		return strconv.FormatFloat(t, 'g', -1, 64)
	case int:
		return strconv.Itoa(t)
	case bool:
		if t {
			return "true"
		}
		return "false"
	default:
		return ""
	}
}

func intValue(v any) (int, bool) {
	switch t := v.(type) {
	case float64:
		return int(t), true
	case int:
		return t, true
	case int64:
		return int(t), true
	case pyjson.Number:
		n, err := strconv.Atoi(string(t))
		return n, err == nil
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(t))
		return n, err == nil
	}
	return 0, false
}

// autoScrapeTick runs the B1 auto-scrape scheduler (taskscan.Service owns the
// claim + PrepareTasks task creation); it degrades to a plain schedule listing
// when the B1 service is not wired.
func (a *App) autoScrapeTick(ctx context.Context) error {
	if a.TaskScan != nil {
		return a.TaskScan.AutoScrapeTick(ctx)
	}
	_, err := a.Data.ListAutoScrapeSchedules()
	return err
}

// sourceHealthTick carries the source_health._scheduler_loop body: when
// auto-probe is enabled, retry open breakers whose cooldown expired (force,
// origin=probe) and run the periodic active-source trial every
// probe_interval_seconds (G4). The scheduler job itself runs every 5s after a
// 20s initial delay, mirroring the Python loop cadence.
func (a *App) sourceHealthTick(ctx context.Context) error {
	settings := a.Health.HealthSettings()
	if !settings.AutoProbeEnabled {
		return nil
	}
	if due := a.Health.SchedulerDue(settings); len(due) > 0 {
		a.probeAll(due, "", true, "probe")
	}
	if nowSeconds()-a.healthLastProbe >= float64(settings.ProbeIntervalSeconds) {
		if active := a.activeSources(); len(active) > 0 {
			a.probeAll(active, "", false, "probe")
		}
		a.healthLastProbe = nowSeconds()
	}
	return nil
}

// healthAutoProbeEnabled mirrors source_health.start_scheduler's env gate:
// JAVSP_WEB_HEALTH_AUTO_PROBE in {0,false,no,off} keeps the scheduler off.
func healthAutoProbeEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("JAVSP_WEB_HEALTH_AUTO_PROBE"))) {
	case "0", "false", "no", "off":
		return false
	}
	return true
}

// absPath normalises a path to an absolute, cleaned slash form (used by the
// task-config unlink guard).
func absPath(path string) (string, error) {
	value := strings.TrimSpace(path)
	if value == "" {
		return "", errors.New("empty path")
	}
	abs, err := filepath.Abs(value)
	if err != nil {
		return "", err
	}
	return filepath.Clean(abs), nil
}

func parentDir(path string) string { return filepath.Dir(path) }
