package dlmgr

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"javsp-go/internal/httpsrv"
)

const maxJSONBody = 1 << 20

// RegisterRoutes mounts the download manager API on mux. These routes are not
// part of the frozen Python route table, so each handler applies the existing
// admin session check itself through Deps.RequireAdmin.
func (s *Service) RegisterRoutes(mux *http.ServeMux) {
	if mux == nil {
		return
	}
	mux.Handle("GET /api/download-manager/settings", s.admin(s.handleGetSettings))
	mux.Handle("PUT /api/download-manager/settings", s.admin(s.handlePutSettings))
	mux.Handle("POST /api/download-manager/pair", s.admin(s.handleStartPair))
	mux.Handle("GET /api/download-manager/pair/status", s.admin(s.handlePairStatus))
	mux.Handle("DELETE /api/download-manager/pair", s.admin(s.handleCancelPair))
	mux.Handle("DELETE /api/download-manager/connection", s.admin(s.handleDisconnect))
	mux.Handle("POST /api/download-manager/test", s.admin(s.handleTest))
	mux.Handle("POST /api/download-manager/resolve", s.admin(s.handleResolve))
	mux.Handle("GET /api/download-manager/jobs", s.admin(s.handleListJobs))
	mux.Handle("POST /api/download-manager/jobs", s.admin(s.handleCreateJob))
	mux.Handle("POST /api/download-manager/jobs/clear", s.admin(s.handleClearJobs))
	mux.Handle("GET /api/download-manager/jobs/{id}", s.admin(s.handleGetJob))
	mux.Handle("DELETE /api/download-manager/jobs/{id}", s.admin(s.handleClearJob))
	mux.Handle("POST /api/download-manager/jobs/{id}/refresh", s.admin(s.handleRefreshJob))
	mux.Handle("POST /api/download-manager/jobs/{id}/retry", s.admin(s.handleRetryJob))
	mux.Handle("POST /api/download-manager/jobs/{id}/cancel", s.admin(s.handleCancelJob))
	mux.Handle("POST /api/download-manager/jobs/{id}/scrape", s.admin(s.handleScrapeJob))
}

func (s *Service) admin(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.deps.RequireAdmin != nil {
			if err := s.deps.RequireAdmin(r); err != nil {
				httpsrv.WriteHTTPError(w, err)
				return
			}
		}
		next(w, r)
	})
}

func decodeJSONBody(r *http.Request, out any) error {
	if r.Body == nil {
		return errors.New("请求内容格式无效")
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxJSONBody+1))
	if err != nil {
		return errors.New("请求内容格式无效")
	}
	if len(raw) > maxJSONBody {
		return errors.New("请求内容过大")
	}
	if len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return errors.New("请求内容格式无效")
	}
	return nil
}

func (s *Service) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	httpsrv.WriteJSON(w, http.StatusOK, s.Settings())
}

func (s *Service) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	var update SettingsUpdate
	if err := decodeJSONBody(r, &update); err != nil {
		httpsrv.WriteHTTPError(w, httpsrv.ErrHTTP(http.StatusUnprocessableEntity, err.Error()))
		return
	}
	settings, httpErr := s.UpdateSettings(update)
	if httpErr != nil {
		httpsrv.WriteHTTPError(w, httpErr)
		return
	}
	httpsrv.WriteJSON(w, http.StatusOK, settings)
}

func (s *Service) handleTest(w http.ResponseWriter, r *http.Request) {
	health, httpErr := s.TestConnection(r.Context())
	if httpErr != nil {
		httpsrv.WriteHTTPError(w, httpErr)
		return
	}
	httpsrv.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "health": health})
}

func (s *Service) handleStartPair(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ServiceURL string `json:"service_url"`
	}
	if err := decodeJSONBody(r, &body); err != nil {
		httpsrv.WriteHTTPError(w, httpsrv.ErrHTTP(http.StatusUnprocessableEntity, err.Error()))
		return
	}
	snapshot, httpErr := s.StartPair(r.Context(), body.ServiceURL)
	if httpErr != nil {
		httpsrv.WriteHTTPError(w, httpErr)
		return
	}
	httpsrv.WriteJSON(w, http.StatusOK, snapshot)
}

func (s *Service) handlePairStatus(w http.ResponseWriter, r *http.Request) {
	snapshot, httpErr := s.PollPair(r.Context())
	if httpErr != nil {
		httpsrv.WriteHTTPError(w, httpErr)
		return
	}
	httpsrv.WriteJSON(w, http.StatusOK, snapshot)
}

func (s *Service) handleCancelPair(w http.ResponseWriter, r *http.Request) {
	httpsrv.WriteJSON(w, http.StatusOK, s.CancelPair())
}

func (s *Service) handleDisconnect(w http.ResponseWriter, r *http.Request) {
	snapshot, httpErr := s.Disconnect(r.Context())
	if httpErr != nil {
		httpsrv.WriteHTTPError(w, httpErr)
		return
	}
	httpsrv.WriteJSON(w, http.StatusOK, snapshot)
}

func (s *Service) handleResolve(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Magnet string `json:"magnet"`
	}
	if err := decodeJSONBody(r, &body); err != nil {
		httpsrv.WriteHTTPError(w, httpsrv.ErrHTTP(http.StatusUnprocessableEntity, err.Error()))
		return
	}
	result, httpErr := s.ResolveMagnet(r.Context(), body.Magnet)
	if httpErr != nil {
		httpsrv.WriteHTTPError(w, httpErr)
		return
	}
	httpsrv.WriteJSON(w, http.StatusOK, result)
}

func (s *Service) handleListJobs(w http.ResponseWriter, r *http.Request) {
	// refresh=active is the browser's timely-sync path: only active jobs are
	// queried against the download service; terminal jobs are never contacted.
	if r.URL.Query().Get("refresh") == "active" {
		httpsrv.WriteJSON(w, http.StatusOK, map[string]any{"jobs": s.RefreshActiveJobs(r.Context())})
		return
	}
	httpsrv.WriteJSON(w, http.StatusOK, map[string]any{"jobs": s.Jobs()})
}

func (s *Service) handleCreateJob(w http.ResponseWriter, r *http.Request) {
	var req CreateRequest
	if err := decodeJSONBody(r, &req); err != nil {
		httpsrv.WriteHTTPError(w, httpsrv.ErrHTTP(http.StatusUnprocessableEntity, err.Error()))
		return
	}
	job, deduplicated, httpErr := s.CreateJob(r.Context(), req)
	if httpErr != nil {
		httpsrv.WriteHTTPError(w, httpErr)
		return
	}
	status := http.StatusCreated
	if deduplicated {
		status = http.StatusOK
	}
	httpsrv.WriteJSON(w, status, map[string]any{"job": job, "deduplicated": deduplicated})
}

func (s *Service) handleClearJob(w http.ResponseWriter, r *http.Request) {
	result, httpErr := s.ClearJob(r.PathValue("id"))
	if httpErr != nil {
		httpsrv.WriteHTTPError(w, httpErr)
		return
	}
	httpsrv.WriteJSON(w, http.StatusOK, result)
}

func (s *Service) handleClearJobs(w http.ResponseWriter, r *http.Request) {
	var body struct {
		IDs []string `json:"ids"`
	}
	if err := decodeJSONBody(r, &body); err != nil {
		httpsrv.WriteHTTPError(w, httpsrv.ErrHTTP(http.StatusUnprocessableEntity, err.Error()))
		return
	}
	result, httpErr := s.ClearJobs(body.IDs)
	if httpErr != nil {
		httpsrv.WriteHTTPError(w, httpErr)
		return
	}
	httpsrv.WriteJSON(w, http.StatusOK, result)
}

func (s *Service) handleGetJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	job, httpErr := s.RefreshJob(r.Context(), id)
	if httpErr != nil {
		if existing, getErr := s.GetJob(id); getErr == nil {
			httpsrv.WriteJSON(w, http.StatusOK, map[string]any{"job": existing})
			return
		}
		httpsrv.WriteHTTPError(w, httpErr)
		return
	}
	httpsrv.WriteJSON(w, http.StatusOK, map[string]any{"job": job})
}

func (s *Service) handleRefreshJob(w http.ResponseWriter, r *http.Request) {
	job, httpErr := s.RefreshJob(r.Context(), r.PathValue("id"))
	if httpErr != nil {
		httpsrv.WriteHTTPError(w, httpErr)
		return
	}
	httpsrv.WriteJSON(w, http.StatusOK, map[string]any{"job": job})
}

func (s *Service) handleRetryJob(w http.ResponseWriter, r *http.Request) {
	job, httpErr := s.RetryJob(r.Context(), r.PathValue("id"))
	if httpErr != nil {
		httpsrv.WriteHTTPError(w, httpErr)
		return
	}
	httpsrv.WriteJSON(w, http.StatusOK, map[string]any{"job": job})
}

func (s *Service) handleCancelJob(w http.ResponseWriter, r *http.Request) {
	job, httpErr := s.CancelJob(r.Context(), r.PathValue("id"))
	if httpErr != nil {
		httpsrv.WriteHTTPError(w, httpErr)
		return
	}
	httpsrv.WriteJSON(w, http.StatusOK, map[string]any{"job": job})
}

func (s *Service) handleScrapeJob(w http.ResponseWriter, r *http.Request) {
	job, httpErr := s.ScrapeJob(r.Context(), r.PathValue("id"))
	if httpErr != nil {
		httpsrv.WriteHTTPError(w, httpErr)
		return
	}
	httpsrv.WriteJSON(w, http.StatusOK, map[string]any{"job": job})
}
