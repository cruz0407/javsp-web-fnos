package imagesearch

import (
	"encoding/json"
	"net/http"
	"strings"

	"javsp-go/internal/httpsrv"
)

// GuardFunc wraps a route handler with the frozen auth-level check (wire's
// guard(method, frozenPath, handler)).
type GuardFunc func(method, path string, next http.Handler) http.Handler

// Deps is the package-level wiring entry point (PARTITION.md convention):
// Index is the running ImageIndex (also assigned to httpsrv.Deps.ImageSearch
// for the read endpoints); Guard wraps routes with the frozen auth levels.
type Deps struct {
	Index *ImageIndex
	Guard GuardFunc
}

// RegisterRoutes mounts the index's rebuild/pause routes on mux.
func RegisterRoutes(mux *http.ServeMux, deps Deps) {
	if deps.Index == nil {
		return
	}
	deps.Index.RegisterRoutes(mux, deps.Guard)
}

// RegisterRoutes mounts POST /api/image-search/rebuild and /pause. The index
// also implements httpsrv.ImageSearchSource for the read endpoints (status,
// query, images/{id}); the coordinator assigns it to httpsrv.Deps.ImageSearch
// to turn those read paths from the 503 "starting" fallback into ready
// semantics.
func (i *ImageIndex) RegisterRoutes(mux *http.ServeMux, guard GuardFunc) {
	wrap := func(method, path string, fn http.HandlerFunc) http.Handler {
		var handler http.Handler = fn
		if guard != nil {
			handler = guard(method, path, handler)
		}
		return handler
	}
	mux.Handle("POST /api/image-search/rebuild", wrap("POST", "/api/image-search/rebuild", i.rebuildHandler))
	mux.Handle("POST /api/image-search/pause", wrap("POST", "/api/image-search/pause", i.pauseHandler))
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	httpsrv.WriteJSON(w, status, payload)
}

func writeDetail(w http.ResponseWriter, status int, detail string) {
	httpsrv.WriteJSON(w, status, httpsrv.NewOrderedMap().Set("detail", detail))
}

func (i *ImageIndex) rebuildHandler(w http.ResponseWriter, r *http.Request) {
	if i == nil {
		writeDetail(w, http.StatusServiceUnavailable, "图片索引正在启动，请稍后重试")
		return
	}
	writeJSON(w, http.StatusAccepted, i.ScheduleRebuild())
}

func (i *ImageIndex) pauseHandler(w http.ResponseWriter, r *http.Request) {
	if i == nil {
		writeDetail(w, http.StatusServiceUnavailable, "图片索引正在启动，请稍后重试")
		return
	}
	if r.Body == nil {
		writeDetail(w, http.StatusUnprocessableEntity, "请求参数无效：paused")
		return
	}
	dec := json.NewDecoder(r.Body)
	dec.UseNumber()
	var raw map[string]any
	if err := dec.Decode(&raw); err != nil {
		writeDetail(w, http.StatusUnprocessableEntity, "请求体不是有效的 JSON")
		return
	}
	value, ok := raw["paused"]
	paused, isBool := value.(bool)
	if !ok || !isBool {
		writeDetail(w, http.StatusUnprocessableEntity, "请求参数无效：paused")
		return
	}
	writeJSON(w, http.StatusOK, i.SetPaused(paused))
}

var _ = strings.TrimSpace
