package memmon

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"javsp-go/internal/httpsrv"
)

// GuardFunc wraps a route handler with the frozen route-table auth check
// (wire's guard(method, frozenPath, handler)).
type GuardFunc func(method, path string, next http.Handler) http.Handler

// RegisterRoutes mounts the admin-only memory monitor API:
//
//	GET  /api/memory-monitor             current status + latest snapshot
//	GET  /api/memory-monitor/history     recent N lines (JSON) or export=1 (JSONL)
//	GET  /api/memory-monitor/operations  recent operation events (JSON) or export=1
//	POST /api/memory-monitor/sample      one on-demand in-process sample
//	POST /api/memory-monitor/clear       clear fixed monitor logs (confirm req.)
//
// The frozen route table declares all five AuthAdmin, and wire wraps each
// handler with guard so unauthenticated/operator requests are rejected before
// the handler runs.
func RegisterRoutes(mux *http.ServeMux, guard GuardFunc, monitor *Monitor) {
	if mux == nil || monitor == nil {
		return
	}
	wrap := func(method, path string, next http.HandlerFunc) http.Handler {
		var handler http.Handler = next
		if guard != nil {
			handler = guard(method, path, handler)
		}
		return handler
	}
	mux.Handle("GET /api/memory-monitor", wrap("GET", "/api/memory-monitor", monitor.statusHandler))
	mux.Handle("GET /api/memory-monitor/history", wrap("GET", "/api/memory-monitor/history", monitor.historyHandler))
	mux.Handle("GET /api/memory-monitor/operations", wrap("GET", "/api/memory-monitor/operations", monitor.operationsHandler))
	mux.Handle("POST /api/memory-monitor/sample", wrap("POST", "/api/memory-monitor/sample", monitor.sampleHandler))
	mux.Handle("POST /api/memory-monitor/clear", wrap("POST", "/api/memory-monitor/clear", monitor.clearHandler))
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	data, err := json.Marshal(payload)
	if err != nil {
		httpsrv.WriteHTTPError(w, httpsrv.ErrHTTP(http.StatusInternalServerError, "内存监控响应序列化失败"))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpsrv.WriteRawJSON(w, status, data)
}

func writeDetail(w http.ResponseWriter, status int, detail string) {
	w.Header().Set("Cache-Control", "no-store")
	httpsrv.WriteRawJSON(w, status, []byte(`{"detail":`+quoteJSON(detail)+`}`))
}

func quoteJSON(value string) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return `""`
	}
	return string(encoded)
}

func truthyQuery(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func (m *Monitor) statusHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeDetail(w, http.StatusMethodNotAllowed, "方法不允许")
		return
	}
	writeJSON(w, http.StatusOK, m.Status())
}

func (m *Monitor) sampleHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeDetail(w, http.StatusMethodNotAllowed, "方法不允许")
		return
	}
	status, err := m.SampleNow()
	switch {
	case errors.Is(err, ErrDisabled):
		writeDetail(w, http.StatusConflict, "内存监控已关闭（JAVSP_MEMORY_MONITOR=0），无法手动采样")
		return
	case errors.Is(err, ErrClosed):
		writeDetail(w, http.StatusServiceUnavailable, "内存监控已停止，无法手动采样")
		return
	case err != nil:
		writeDetail(w, http.StatusInternalServerError, "手动采样失败")
		return
	}
	writeJSON(w, http.StatusOK, status)
}

func (m *Monitor) historyHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeDetail(w, http.StatusMethodNotAllowed, "方法不允许")
		return
	}
	m.writeLogHistory(w, r, false)
}

func (m *Monitor) operationsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeDetail(w, http.StatusMethodNotAllowed, "方法不允许")
		return
	}
	m.writeLogHistory(w, r, true)
}

func (m *Monitor) writeLogHistory(w http.ResponseWriter, r *http.Request, operations bool) {
	query := r.URL.Query()
	export := truthyQuery(query.Get("export")) || truthyQuery(query.Get("download"))
	rawLimit := strings.TrimSpace(query.Get("lines"))
	maxLines := MaxHistoryLines
	defaultLines := DefaultHistoryLines
	if export {
		maxLines = MaxExportLines
		defaultLines = MaxExportLines
	}
	limit := defaultLines
	if rawLimit != "" {
		parsed, err := strconv.Atoi(rawLimit)
		if err != nil || parsed < 1 {
			writeDetail(w, http.StatusUnprocessableEntity, "请求参数无效：lines")
			return
		}
		limit = parsed
		if limit > maxLines {
			limit = maxLines
		}
	}
	fileName := m.writer.FileName()
	if operations {
		fileName = OpsFileName
		if m.ops != nil {
			fileName = m.ops.FileName()
		}
	}
	if export {
		var body []byte
		var count int
		var truncated bool
		var readErr string
		if operations {
			body, count, truncated, readErr = m.ExportOperations(limit, MaxExportBytes)
		} else {
			body, count, truncated, readErr = m.ExportHistory(limit, MaxExportBytes)
		}
		header := w.Header()
		header.Set("Content-Type", "application/x-ndjson; charset=utf-8")
		header.Set("Content-Disposition", `attachment; filename="`+fileName+`"`)
		header.Set("Cache-Control", "no-store")
		header.Set("X-Memory-Monitor-Lines", strconv.Itoa(count))
		header.Set("X-Memory-Monitor-Truncated", strconv.FormatBool(truncated))
		if readErr != "" {
			header.Set("X-Memory-Monitor-Read-Error", "1")
		}
		w.WriteHeader(http.StatusOK)
		if len(body) > 0 {
			_, _ = w.Write(body)
		}
		return
	}
	response := m.RecentHistory(limit)
	if operations {
		response = m.RecentOperations(limit)
	}
	writeJSON(w, http.StatusOK, response)
}

func (m *Monitor) clearHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeDetail(w, http.StatusMethodNotAllowed, "方法不允许")
		return
	}
	query := r.URL.Query()
	var body struct {
		Confirm bool   `json:"confirm"`
		Scope   string `json:"scope"`
	}
	if r.Body != nil {
		decoder := json.NewDecoder(io.LimitReader(r.Body, 4096))
		if err := decoder.Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			writeDetail(w, http.StatusUnprocessableEntity, "请求参数无效：需要 JSON 确认参数")
			return
		}
	}
	confirm := body.Confirm || truthyQuery(query.Get("confirm"))
	if !confirm {
		writeDetail(w, http.StatusUnprocessableEntity, "需要显式确认：confirm=true")
		return
	}
	scope := strings.TrimSpace(body.Scope)
	if scope == "" {
		scope = strings.TrimSpace(query.Get("scope"))
	}
	result, err := m.ClearLogs(scope)
	if errors.Is(err, ErrInvalidScope) {
		writeDetail(w, http.StatusUnprocessableEntity, "请求参数无效：scope 仅支持 all/samples/operations")
		return
	}
	if err != nil {
		writeDetail(w, http.StatusServiceUnavailable, "内存监控日志清理失败")
		return
	}
	writeJSON(w, http.StatusOK, result)
}
