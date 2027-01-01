package sysupdate

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"javsp-go/internal/httpsrv"
)

// GuardFunc wraps a route handler with the frozen route-table auth check
// (wire's guard(method, frozenPath, handler)).
type GuardFunc func(method, path string, next http.Handler) http.Handler

// RegisterRoutes mounts the admin-only one-click update API:
//
//	GET  /api/system-update/status  current version/startup info + request state
//	POST /api/system-update/run     ask the fixed Watchtower sidecar to update
//
// Both routes are declared AuthAdmin in the frozen route table; the handlers
// take no request parameters and never accept a URL, image, command or token
// from the browser.
func RegisterRoutes(mux *http.ServeMux, guard GuardFunc, svc *Service) {
	if mux == nil {
		return
	}
	wrap := func(method, path string, next http.HandlerFunc) http.Handler {
		var handler http.Handler = next
		if guard != nil {
			handler = guard(method, path, handler)
		}
		return handler
	}
	mux.Handle("GET /api/system-update/status", wrap("GET", "/api/system-update/status", func(w http.ResponseWriter, r *http.Request) {
		svc.statusHandler(w, r)
	}))
	mux.Handle("POST /api/system-update/run", wrap("POST", "/api/system-update/run", func(w http.ResponseWriter, r *http.Request) {
		svc.runHandler(w, r)
	}))
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	data, err := json.Marshal(payload)
	if err != nil {
		writeDetail(w, http.StatusInternalServerError, "升级状态响应序列化失败")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpsrv.WriteRawJSON(w, status, data)
}

func writeDetail(w http.ResponseWriter, status int, detail string) {
	w.Header().Set("Cache-Control", "no-store")
	encoded, err := json.Marshal(detail)
	if err != nil {
		encoded = []byte(`""`)
	}
	httpsrv.WriteRawJSON(w, status, append(append([]byte(`{"detail":`), encoded...), '}'))
}

func (s *Service) statusHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeDetail(w, http.StatusMethodNotAllowed, "方法不允许")
		return
	}
	writeJSON(w, http.StatusOK, s.Status())
}

// runDockerHandler performs the synchronous pull + helper start, then answers
// 200 for already-latest or 202 once the helper container is running. Errors
// are reported honestly (never disguised as success).
func (s *Service) runDockerHandler(w http.ResponseWriter) {
	result, err := s.RunDocker()
	switch {
	case errors.Is(err, ErrNotConfigured):
		writeDetail(w, http.StatusServiceUnavailable, "一键升级尚未配置："+strings.TrimPrefix(err.Error(), ErrNotConfigured.Error()+"："))
		return
	case errors.Is(err, ErrBusy):
		writeDetail(w, http.StatusConflict, "升级请求已在进行中，请等待容器重启后再查看")
		return
	case err != nil:
		writeDetail(w, http.StatusBadGateway, "升级失败："+err.Error())
		return
	}
	if result.AlreadyLatest {
		writeJSON(w, http.StatusOK, struct {
			Status        string `json:"status"`
			AlreadyLatest bool   `json:"already_latest"`
			Detail        string `json:"detail"`
			Image         string `json:"image"`
			ImageTag      string `json:"image_tag"`
			ImageID       string `json:"image_id,omitempty"`
			TargetNote    string `json:"target_note,omitempty"`
		}{
			Status:        "already_latest",
			AlreadyLatest: true,
			Detail:        "已是最新版本",
			Image:         result.ImageRepo,
			ImageTag:      result.ImageTag,
			ImageID:       result.ImageID,
			TargetNote:    result.TargetNote,
		})
		return
	}
	status := s.Status()
	writeJSON(w, http.StatusAccepted, struct {
		Status        string `json:"status"`
		AlreadyLatest bool   `json:"already_latest"`
		Detail        string `json:"detail"`
		Image         string `json:"image"`
		ImageTag      string `json:"image_tag"`
		TargetImage   string `json:"target_image"`
		TargetNote    string `json:"target_note,omitempty"`
		StartedAt     string `json:"started_at_before"`
	}{
		Status:        StateAccepted,
		AlreadyLatest: false,
		Detail:        result.Detail,
		Image:         result.ImageRepo,
		ImageTag:      result.ImageTag,
		TargetImage:   result.TargetImage,
		TargetNote:    result.TargetNote,
		StartedAt:     status.StartedAt,
	})
}

func (s *Service) runHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeDetail(w, http.StatusMethodNotAllowed, "方法不允许")
		return
	}
	// No parameters are accepted: no query string, no body fields, no URL or
	// image override. Everything the call needs is fixed at startup from env.
	if r.URL.RawQuery != "" {
		writeDetail(w, http.StatusBadRequest, "一键升级不接受任何请求参数")
		return
	}
	if r.Body != nil {
		data, err := io.ReadAll(io.LimitReader(r.Body, 1024))
		if err != nil {
			writeDetail(w, http.StatusBadRequest, "无法读取请求内容")
			return
		}
		if strings.TrimSpace(string(data)) != "" {
			writeDetail(w, http.StatusBadRequest, "一键升级不接受任何请求参数")
			return
		}
	}

	// Retry a failed startup Docker probe before deciding between direct-socket
	// and legacy Watchtower handling; Status uses the same bounded cadence.
	s.refreshDockerIfNeeded()
	if s.isDockerMode() {
		s.runDockerHandler(w)
		return
	}

	trigger, err := s.Begin()
	switch {
	case errors.Is(err, ErrNotConfigured):
		writeDetail(w, http.StatusServiceUnavailable, "一键升级尚未配置："+strings.TrimPrefix(err.Error(), ErrNotConfigured.Error()+"："))
		return
	case errors.Is(err, ErrBusy):
		writeDetail(w, http.StatusConflict, "升级请求已在进行中，请等待容器重启后再查看")
		return
	case err != nil:
		writeDetail(w, http.StatusInternalServerError, "无法发起升级请求")
		return
	}

	status := s.Status()
	writeJSON(w, http.StatusAccepted, struct {
		Status    string `json:"status"`
		Detail    string `json:"detail"`
		Image     string `json:"image"`
		StartedAt string `json:"started_at_before"`
	}{
		Status:    StateRequested,
		Detail:    "已发送升级请求，容器将拉取最新镜像并短暂重启",
		Image:     status.Image,
		StartedAt: status.StartedAt,
	})
	// Flush the 202 before Watchtower can kill this process; the background
	// call does not block the response.
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
	go trigger()
}
