package memmon

import (
	"encoding/json"
	"errors"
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
//	GET  /api/memory-monitor           current status + latest snapshot
//	GET  /api/memory-monitor/history   recent N lines (JSON) or export=1 (JSONL)
//	POST /api/memory-monitor/sample    one on-demand in-process sample
//
// The frozen route table declares all three AuthAdmin, and wire wraps each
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
	mux.Handle("POST /api/memory-monitor/sample", wrap("POST", "/api/memory-monitor/sample", monitor.sampleHandler))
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
	if export {
		body, count, truncated, readErr := m.ExportHistory(limit, MaxExportBytes)
		header := w.Header()
		header.Set("Content-Type", "application/x-ndjson; charset=utf-8")
		header.Set("Content-Disposition", `attachment; filename="`+m.writer.FileName()+`"`)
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
	writeJSON(w, http.StatusOK, response)
}
