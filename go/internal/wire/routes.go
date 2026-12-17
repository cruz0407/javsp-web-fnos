package wire

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/discovery"
	"javsp-go/internal/fnos"
	"javsp-go/internal/httpsrv"
	"javsp-go/internal/sidecar"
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

func (a *App) channelHealthHandler(w http.ResponseWriter, r *http.Request) {
	snapshot := a.Health.HealthSnapshot(a.activeSources())
	httpsrv.WriteJSON(w, http.StatusOK, orderedDiscoveryMap(snapshot))
}

func (a *App) healthSummary() any {
	value, _ := a.Health.HealthSnapshot(a.activeSources())["summary"]
	return orderedValue(value)
}

func (a *App) probeRunner(source string, timeout float64) sidecar.ProbeResult {
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeout+15)*time.Second)
	defer cancel()
	python := a.Options.PythonPath
	if strings.TrimSpace(python) == "" {
		python = strings.TrimSpace(os.Getenv("JAVSP_PYTHON"))
	}
	if python == "" {
		python = "python"
	}
	paths := sidecar.TaskPaths{
		RootDir:     filepathDir(a.Options.VendorDir),
		DataDir:     a.Options.DataDir,
		VendorDir:   a.Options.VendorDir,
		CrawlersDir: a.Data.Path("crawlers"),
	}
	return sidecar.RunHealthProbe(ctx, sidecar.HealthProbeConfig{
		Python:     python,
		Paths:      paths,
		ConfigPath: a.Config.ConfigFile(),
		Source:     source,
		Timeout:    timeout,
		Budget:     timeout,
	})
}

func (a *App) probeChannelsHandler(w http.ResponseWriter, r *http.Request) {
	body, err := decodeBodyMap(r)
	if err != nil {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	sources := a.activeSources()
	if raw, ok := body["sources"].([]any); ok && len(raw) > 0 {
		sources = sources[:0]
		for _, item := range raw {
			if name, ok := item.(string); ok && strings.TrimSpace(name) != "" {
				sources = append(sources, strings.TrimSpace(name))
			}
		}
	}
	rows := make([]any, 0, len(sources))
	for _, source := range sources {
		view, err := a.Health.ProbeSource(source, 0, a.probeRunner, true)
		if err != nil {
			continue
		}
		if view != nil {
			rows = append(rows, orderedDiscoveryMap(healthViewMap(view)))
		}
	}
	snapshot := a.Health.HealthSnapshot(a.activeSources())
	httpsrv.WriteJSON(w, http.StatusOK, httpsrv.NewOrderedMap().
		Set("sources", rows).
		Set("summary", orderedValue(snapshot["summary"])).
		Set("settings", orderedValue(snapshot["settings"])))
}

func (a *App) probeChannelHandler(w http.ResponseWriter, r *http.Request) {
	source := r.PathValue("source")
	view, err := a.Health.ProbeSource(source, 0, a.probeRunner, true)
	if err != nil {
		writeDetail(w, http.StatusBadRequest, err.Error())
		return
	}
	httpsrv.WriteJSON(w, http.StatusOK, httpsrv.NewOrderedMap().
		Set("source", orderedDiscoveryMap(healthViewMap(view))).
		Set("summary", a.healthSummary()))
}

func (a *App) resetChannelsHandler(w http.ResponseWriter, r *http.Request) {
	for _, source := range a.activeSources() {
		a.Health.ResetSource(source)
	}
	httpsrv.WriteJSON(w, http.StatusOK, orderedDiscoveryMap(a.Health.HealthSnapshot(a.activeSources())))
}

func (a *App) resetChannelHandler(w http.ResponseWriter, r *http.Request) {
	view := a.Health.ResetSource(r.PathValue("source"))
	if view == nil {
		writeDetail(w, http.StatusBadRequest, "无效的渠道名称")
		return
	}
	httpsrv.WriteJSON(w, http.StatusOK, httpsrv.NewOrderedMap().
		Set("source", orderedDiscoveryMap(healthViewMap(view))).
		Set("summary", a.healthSummary()))
}

func (a *App) updateHealthSettingsHandler(w http.ResponseWriter, r *http.Request) {
	body, err := decodeBodyMap(r)
	if err != nil {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	values := map[string]any{}
	for key, value := range body {
		if value != nil {
			values[key] = value
		}
	}
	a.Health.UpdateHealthSettings(values)
	httpsrv.WriteJSON(w, http.StatusOK, orderedDiscoveryMap(a.Health.HealthSnapshot(a.activeSources())))
}

// healthViewMap converts a HealthView struct into a JSON map for the payload.
func healthViewMap(view *sidecar.HealthView) map[string]any {
	if view == nil {
		return map[string]any{}
	}
	out := map[string]any{}
	raw, err := json.Marshal(view)
	if err != nil {
		return out
	}
	_ = json.Unmarshal(raw, &out)
	return out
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
	return orderedDiscoveryMap(a.CookieSync.SyncStatus())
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
	records, pending, err := a.Subscriptions.Snapshot()
	if err != nil {
		return nil, false, err
	}
	ids := make([]string, 0, len(records))
	for id := range records {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	owned := a.inventory()
	items := make([]any, 0, len(ids))
	for _, id := range ids {
		row := discovery.PublicSubscriptionRow(records[id], owned.mark, pending)
		items = append(items, orderedDiscoveryMap(row))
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
	body, err := decodeBodyMap(r)
	if err != nil {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	kind := strings.TrimSpace(toStringValue(body["kind"]))
	rawValue := strings.TrimSpace(toStringValue(body["value"]))
	if kind != "film" && kind != "actor" {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	if rawValue == "" || len([]rune(rawValue)) > 250 {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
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
		value := rawValue
		if strings.HasPrefix(value, discovery.JavDB+"/actors/") {
			if idx := strings.Index(value, "/actors/"); idx >= 0 {
				value = strings.Trim(strings.TrimPrefix(value[idx:], "/actors/"), "/")
			}
		}
		if !actorIDPattern.MatchString(value) {
			writeDetail(w, http.StatusUnprocessableEntity, "请选择演员搜索结果，或输入有效的 JavDB 演员链接")
			return
		}
		// Resolving the actor name needs the JavDB catalog (not ported).
		writeDetail(w, http.StatusBadGateway, "订阅刷新需要 JavDB 在线目录（WebCatalog 尚未移植到 Go 版本）")
		return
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
	httpsrv.WriteJSON(w, http.StatusCreated, orderedDiscoveryMap(discovery.PublicSubscriptionRow(row, owned.mark, nil)))
}

func (a *App) subscriptionGetHandler(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("subscription_id")
	records, pending, err := a.Subscriptions.Snapshot()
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
	httpsrv.WriteJSON(w, http.StatusOK, orderedDiscoveryMap(discovery.PublicSubscriptionRow(row, owned.mark, pending)))
}

func (a *App) subscriptionPatchHandler(w http.ResponseWriter, r *http.Request) {
	body, err := decodeBodyMap(r)
	if err != nil {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	paused, ok := body["paused"].(bool)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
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
	query := strings.TrimSpace(r.URL.Query().Get("query"))
	if query == "" {
		writeDetail(w, http.StatusUnprocessableEntity, "请输入演员名")
		return
	}
	writeDetail(w, http.StatusBadGateway, "演员搜索需要 JavDB 在线目录（WebCatalog 尚未移植到 Go 版本）")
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
	httpsrv.WriteJSON(w, http.StatusOK, httpsrv.NewOrderedMap().Set("ok", true))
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
	body, err := decodeBodyMap(r)
	if err != nil {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	rawIDs, ok := body["ids"].([]any)
	if !ok || len(rawIDs) < 1 || len(rawIDs) > 50 {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	ids := make([]string, 0, len(rawIDs))
	for _, item := range rawIDs {
		text, ok := item.(string)
		if !ok || strings.TrimSpace(text) == "" {
			writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
			return
		}
		ids = append(ids, strings.TrimSpace(text))
	}
	ctx, cancel := readCtx()
	defer cancel()
	active := []string{}
	if a.Manager != nil {
		for _, id := range ids {
			if record, _ := a.Tasks.Record(ctx, id, false); record != nil && record.String("status") == "running" {
				active = append(active, id)
			}
		}
	}
	outcome, err := a.Tasks.DeleteSelected(ctx, ids, active)
	if err != nil {
		writeDetail(w, http.StatusInternalServerError, "清理任务记录失败："+err.Error())
		return
	}
	for _, id := range outcome.DeletedIDs {
		a.removeTaskConfig(outcome.ConfigPaths[id])
	}
	deleted := make([]any, 0, len(outcome.DeletedIDs))
	for _, id := range outcome.DeletedIDs {
		deleted = append(deleted, id)
	}
	httpsrv.WriteJSON(w, http.StatusOK, httpsrv.NewOrderedMap().
		Set("deleted", len(deleted)).
		Set("deleted_ids", deleted).
		Set("skipped", len(outcome.Skipped)))
}

// ---------------------------------------------------------------------------
// A3 fnos bridge
// ---------------------------------------------------------------------------

func (a *App) fnosConfigPayload() *httpsrv.OrderedMap {
	settings := a.Fnos.Settings()
	return httpsrv.NewOrderedMap().
		Set("settings", orderedStruct(settings)).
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
	httpsrv.WriteJSON(w, http.StatusOK, a.fnosConfigPayload())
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
		Set("settings", orderedStruct(settings)).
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
	summary := a.fnosLastSummary
	a.fnosMu.Unlock()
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
	var lastRun any
	if summary != nil {
		lastRun = orderedStruct(summary)
	}
	payload := httpsrv.NewOrderedMap().
		Set("running", a.schedulerStarted).
		Set("syncing", syncing).
		Set("enabled", settings.Enabled).
		Set("settings", orderedStruct(settings)).
		Set("last_run", lastRun).
		Set("next_run", nextRun).
		Set("next_run_tz", loc.String()).
		Set("next_run_ts", nextRunTS).
		Set("logs_tail", lastStrings(a.Fnos.Logs(5))).
		Set("auto_sync_pending", schedule.AutoDue != nil).
		Set("auto_sync_due_ts", autoDueTS).
		Set("resume_pending", false).
		Set("current_mode", currentModeValue).
		Set("incremental", a.fnosIncrementalStats()).
		Set("preflight", a.fnosPreflight(settings)).
		Set("thumb_audit_status", fnosThumbAuditStatus(summary))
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
// The Go Summary always carries a zero-value AuditResult for an unrun audit,
// which is Python's falsy {} and therefore None in the status payload.
func fnosThumbAuditStatus(summary *fnos.Summary) any {
	if summary == nil || summary.ThumbAudit == nil {
		return nil
	}
	audit := summary.ThumbAudit
	if audit.Scope == "" && !audit.DryRun && !audit.Disabled && audit.Checked == 0 &&
		audit.Fresh == 0 && audit.Detected == 0 && audit.Planned == 0 && audit.Refreshed == 0 &&
		audit.AddressChanged == 0 && audit.DisplayVerified == 0 && audit.Failed == 0 &&
		audit.Unverified == 0 && audit.ConcurrentSkip == 0 && audit.Protected == 0 &&
		audit.Duration == 0 && audit.Items == nil && audit.Reasons == nil &&
		audit.Cache == nil && audit.Rotation == nil {
		return nil
	}
	return orderedStruct(audit)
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
	a.fnosMu.Lock()
	if a.fnosRunning {
		a.fnosMu.Unlock()
		writeDetail(w, http.StatusConflict, "正在同步中")
		return
	}
	a.fnosRunning = true
	a.fnosCurrentMode = runMode
	a.fnosMu.Unlock()
	go func() {
		settings := a.Fnos.Settings()
		summary := fnos.RunOnce(settings, func(message string) { a.Fnos.Log(message) }, fnos.RunOptions{
			DryRun: dryRun, Mode: runMode,
		})
		a.fnosMu.Lock()
		a.fnosRunning = false
		a.fnosCurrentMode = ""
		a.fnosLastSummary = summary
		a.fnosMu.Unlock()
	}()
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
	// The Go bridge manager keeps no run history file yet (A3 gap); report an
	// empty list instead of inventing entries.
	httpsrv.WriteJSON(w, http.StatusOK, httpsrv.NewOrderedMap().Set("runs", []any{}))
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

// updaterTick runs the B1 application-update checker (taskscan.UpdaterTick:
// check_enabled + interval + auto_update). Nil-safe when B1 is not wired.
func (a *App) updaterTick(ctx context.Context) error {
	if a.TaskScan == nil {
		return nil
	}
	return a.TaskScan.UpdaterTick(ctx)
}

// sourceHealthTick carries the A4 channel-health periodic observation: expired
// breaker windows are recomputed from the persisted state file on each
// snapshot, so the tick only refreshes the skip env for workers.
func (a *App) sourceHealthTick(ctx context.Context) error {
	_ = a.Health.SkipDetails()
	return nil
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
