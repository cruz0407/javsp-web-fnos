package artwork

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"javsp-go/internal/httpsrv"
	"javsp-go/internal/imaging"
)

// RouteSpec describes one route owned by this package.
type RouteSpec struct {
	Method      string // mux method (GET for the WebSocket handshake)
	GuardMethod string // frozen route-table method when it differs (WEBSOCKET)
	Pattern     string // Go 1.22 ServeMux pattern
	FrozenPath  string // original FastAPI path used for guard auth-level lookup
	Auth        string
	Handler     http.HandlerFunc
}

// RegisterRoutes is the package-level entry point named by PARTITION.md.
func RegisterRoutes(mux *http.ServeMux, deps Deps) {
	New(deps).RegisterRoutes(mux)
}

// RegisterRoutes mounts every artwork/ffmpeg/library route on mux.
func (s *Service) RegisterRoutes(mux *http.ServeMux) {
	for _, spec := range s.Routes() {
		var handler http.Handler = spec.Handler
		if s.deps.Guard != nil {
			method := spec.GuardMethod
			if method == "" {
				method = spec.Method
			}
			handler = s.deps.Guard(method, spec.FrozenPath, handler)
		}
		mux.Handle(spec.Method+" "+spec.Pattern, handler)
	}
}

func (s *Service) wrap(fn func(http.ResponseWriter, *http.Request) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := fn(w, r); err != nil {
			// A request canceled by navigation/version switch is not a product
			// failure: do not write a 400/404 JSON error to a dead connection or
			// record one. Handlers return ctx.Err only when they checked the
			// context before expensive work; an already-started response keeps
			// its own started/partial-write handling.
			if r.Context().Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return
			}
			writeAPIError(w, err)
		}
	}
}

const (
	taskBase     = "/api/tasks/{task_id}"
	authUser     = "user"
	authAdmin    = "admin"
	authOperator = "op"
	authWS       = "ws"
	authPublic   = "public"
)

// Routes returns every route owned by this package (46 task routes + ffmpeg +
// library delete/repair).
func (s *Service) Routes() []RouteSpec {
	r := func(method, auth, pattern, frozen string, fn func(http.ResponseWriter, *http.Request) error) RouteSpec {
		return RouteSpec{Method: method, Pattern: pattern, FrozenPath: frozen, Auth: auth, Handler: s.wrap(fn)}
	}
	return []RouteSpec{
		// Cover/fanart/backdrop image responses.
		r("GET", authUser, taskBase+"/cover/{index}", taskBase+"/cover/{index:int}", s.handleCoverImage),
		r("GET", authUser, taskBase+"/fanart/{index}", taskBase+"/fanart/{index:int}", s.handleFanartImage),
		r("GET", authUser, taskBase+"/backdrop", taskBase+"/backdrop", s.handleBackdrop),
		// Cover edit (poster).
		r("GET", authOperator, taskBase+"/cover/edit", taskBase+"/cover/edit", s.handleCoverEditInfo),
		r("GET", authOperator, taskBase+"/cover/edit/original", taskBase+"/cover/edit/original", s.handleCoverEditOriginal),
		r("GET", authOperator, taskBase+"/cover/edit/prepared", taskBase+"/cover/edit/prepared", s.handleCoverEditPrepared),
		r("POST", authOperator, taskBase+"/cover/edit/rotate", taskBase+"/cover/edit/rotate", s.handleCoverEditPreview),
		r("POST", authOperator, taskBase+"/cover/edit/crop", taskBase+"/cover/edit/crop", s.handleCoverEditPreview),
		r("POST", authOperator, taskBase+"/cover/edit/reset", taskBase+"/cover/edit/reset", s.handleCoverEditReset),
		r("POST", authOperator, taskBase+"/cover/edit/save", taskBase+"/cover/edit/save", s.handleCoverEditSave),
		r("POST", authOperator, taskBase+"/cover/edit/restore", taskBase+"/cover/edit/restore", s.handleCoverEditRestore),
		// Fanart edit.
		r("GET", authOperator, taskBase+"/cover/edit/fanart", taskBase+"/cover/edit/fanart", s.handleFanartInfo),
		r("GET", authOperator, taskBase+"/cover/edit/fanart/candidates", taskBase+"/cover/edit/fanart/candidates", s.handleFanartCandidates),
		r("GET", authOperator, taskBase+"/cover/edit/fanart/original", taskBase+"/cover/edit/fanart/original", s.handleFanartOriginal),
		r("GET", authOperator, taskBase+"/cover/edit/fanart/selected", taskBase+"/cover/edit/fanart/selected", s.handleFanartSelected),
		r("POST", authOperator, taskBase+"/cover/edit/fanart/rotate", taskBase+"/cover/edit/fanart/rotate", s.handleFanartPreview),
		r("POST", authOperator, taskBase+"/cover/edit/fanart/crop", taskBase+"/cover/edit/fanart/crop", s.handleFanartPreview),
		r("POST", authOperator, taskBase+"/cover/edit/fanart/select", taskBase+"/cover/edit/fanart/select", s.handleFanartSelect),
		r("POST", authOperator, taskBase+"/cover/edit/fanart/deselect", taskBase+"/cover/edit/fanart/deselect", s.handleFanartDeselect),
		r("POST", authOperator, taskBase+"/cover/edit/fanart/save", taskBase+"/cover/edit/fanart/save", s.handleFanartSave),
		r("POST", authOperator, taskBase+"/cover/edit/fanart/restore", taskBase+"/cover/edit/fanart/restore", s.handleFanartRestore),
		// Google/crawler cover candidates and upload/select.
		r("GET", authUser, taskBase+"/cover/candidates", taskBase+"/cover/candidates", s.handleCoverCandidates),
		r("GET", authUser, taskBase+"/cover/google-candidates", taskBase+"/cover/google-candidates", s.handleCoverCandidates),
		r("GET", authUser, taskBase+"/cover/candidates/{candidate_id}/thumbnail", taskBase+"/cover/candidates/{candidate_id}/thumbnail", s.handleCoverCandidateThumbnail),
		r("POST", authUser, taskBase+"/cover/search", taskBase+"/cover/search", s.handleCoverSearch),
		r("POST", authUser, taskBase+"/cover/google-search", taskBase+"/cover/google-search", s.handleCoverSearch),
		r("POST", authUser, taskBase+"/cover/select", taskBase+"/cover/select", s.handleCoverSelect),
		r("POST", authUser, taskBase+"/cover/google-select", taskBase+"/cover/google-select", s.handleCoverSelect),
		r("POST", authUser, taskBase+"/cover/upload", taskBase+"/cover/upload", s.handleCoverUpload),
		{Method: "GET", GuardMethod: "WEBSOCKET", Pattern: taskBase + "/cover/browser", FrozenPath: taskBase + "/cover/browser", Auth: authWS, Handler: s.wrap(s.handleCoverBrowser)},
		// Artwork replace/delete.
		r("PUT", authUser, taskBase+"/artwork/{kind}/{index}", taskBase+"/artwork/{kind}/{index}", s.handleArtworkPut),
		r("DELETE", authUser, taskBase+"/artwork/{kind}/{index}", taskBase+"/artwork/{kind}/{index}", s.handleArtworkDelete),
		// Images retry / metadata / copy / restore / preview / stills.
		r("POST", authUser, taskBase+"/images/retry", taskBase+"/images/retry", s.handleImagesRetry),
		r("PATCH", authUser, taskBase+"/metadata", taskBase+"/metadata", s.handleMetadataPatch),
		r("PUT", authUser, taskBase+"/copy", taskBase+"/copy", s.handleCopySave),
		r("POST", authUser, taskBase+"/copy/fetch", taskBase+"/copy/fetch", s.handleCopyFetch),
		r("GET", authUser, taskBase+"/preview", taskBase+"/preview", s.handlePreviewGet),
		r("POST", authUser, taskBase+"/preview", taskBase+"/preview", s.handlePreviewPost),
		r("GET", authUser, taskBase+"/preview/status", taskBase+"/preview/status", s.handlePreviewStatus),
		r("POST", authUser, taskBase+"/restore", taskBase+"/restore", s.handleRestore),
		r("POST", authUser, taskBase+"/stills/generate", taskBase+"/stills/generate", s.handleStillsGenerate),
		// Collection writes.
		r("PUT", authOperator, taskBase+"/collection", taskBase+"/collection", s.handleCollectionSet),
		r("POST", authOperator, taskBase+"/collection/recompute", taskBase+"/collection/recompute", s.handleCollectionRecompute),
		// Playback.
		r("GET", authUser, taskBase+"/playback", taskBase+"/playback", s.handlePlaybackLinks),
		r("GET", authUser, taskBase+"/playback/sessions", taskBase+"/playback/sessions", s.handlePlaybackSessions),
		r("POST", authUser, taskBase+"/playback/seek", taskBase+"/playback/seek", s.handlePlaybackSeek),
		// FFmpeg hwaccel settings/verify.
		r("GET", authAdmin, "/api/ffmpeg/settings", "/api/ffmpeg/settings", s.handleFFmpegSettingsGet),
		r("PUT", authAdmin, "/api/ffmpeg/settings", "/api/ffmpeg/settings", s.handleFFmpegSettingsPut),
		r("POST", authAdmin, "/api/ffmpeg/verify", "/api/ffmpeg/verify", s.handleFFmpegVerify),
		// Library delete/repair.
		r("POST", authUser, "/api/library/delete", "/api/library/delete", s.handleLibraryDelete),
		r("POST", authUser, "/api/library/repair", "/api/library/repair", s.handleLibraryRepair),
	}
}

// ---------------------------------------------------------------------------
// path/query/body parsing helpers
// ---------------------------------------------------------------------------

func parsePathIndex(r *http.Request) (int, error) {
	raw := r.PathValue("index")
	value, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fail(422, "请求参数无效：index")
	}
	return value, nil
}

func parseArtworkKind(r *http.Request) (string, error) {
	kind := r.PathValue("kind")
	if kind != "cover" && kind != "fanart" {
		return "", fail(422, "请求参数无效：kind")
	}
	return kind, nil
}

func parseWidthQuery(r *http.Request) (*int, error) {
	width, err := queryIntOptional(r, "width")
	if err != nil {
		return nil, err
	}
	if width != nil && (*width < 64 || *width > 2560) {
		return nil, fail(422, "请求参数无效：width")
	}
	return width, nil
}

func parseSourceQuery(r *http.Request) (string, error) {
	return queryLiteral(r, "source", "poster", map[string]bool{"poster": true, "fanart": true})
}

type coverEditBody struct {
	Rotation int
	Crop     map[string]any
	Ratio    float64
	Token    string
	Source   string
}

func numericField(value any) (float64, bool) {
	switch t := value.(type) {
	case json.Number:
		f, err := t.Float64()
		return f, err == nil
	case float64:
		return t, true
	case int:
		return float64(t), true
	case int64:
		return float64(t), true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
		return f, err == nil
	}
	return 0, false
}

func parseCoverEditBody(r *http.Request) (*coverEditBody, error) {
	body, err := readJSONBody(r, true)
	if err != nil {
		return nil, err
	}
	out := &coverEditBody{Rotation: 0, Ratio: 1.5, Source: "poster"}
	if value, ok := body["rotation"]; ok && value != nil {
		number, valid := numericField(value)
		if !valid || number != math.Trunc(number) || number < -360 || number > 360 {
			return nil, fail(422, "请求参数无效：rotation")
		}
		out.Rotation = int(number)
	}
	if value, ok := body["crop"]; ok && value != nil {
		cropMap := asMap(value)
		if cropMap == nil {
			return nil, fail(422, "请求参数无效：crop")
		}
		fields := map[string]float64{"x": 0, "y": 0, "width": 1, "height": 1}
		for key := range fields {
			if raw, present := cropMap[key]; present {
				number, valid := numericField(raw)
				if !valid || math.IsNaN(number) || math.IsInf(number, 0) {
					return nil, fail(422, "请求参数无效：crop")
				}
				fields[key] = number
			}
		}
		if fields["x"] < 0 || fields["x"] > 1 || fields["y"] < 0 || fields["y"] > 1 ||
			fields["width"] <= 0 || fields["width"] > 1 || fields["height"] <= 0 || fields["height"] > 1 {
			return nil, fail(422, "请求参数无效：crop")
		}
		out.Crop = map[string]any{"x": fields["x"], "y": fields["y"], "width": fields["width"], "height": fields["height"]}
	}
	if value, ok := body["ratio"]; ok && value != nil {
		number, valid := numericField(value)
		if !valid || math.IsNaN(number) || math.IsInf(number, 0) || number < 1.2 || number > 2.2 {
			return nil, fail(422, "请求参数无效：ratio")
		}
		out.Ratio = number
	}
	if value, ok := body["token"]; ok && value != nil {
		text, isString := value.(string)
		if !isString || len([]rune(text)) > 32 {
			return nil, fail(422, "请求参数无效：token")
		}
		out.Token = text
	}
	if value, ok := body["source"]; ok && value != nil {
		text, isString := value.(string)
		if !isString || (text != "poster" && text != "fanart") {
			return nil, fail(422, "请求参数无效：source")
		}
		out.Source = text
	}
	return out, nil
}

func writeImageBytes(w http.ResponseWriter, content []byte, mediaType string, extra map[string]string) {
	headers := map[string]string{"Cache-Control": "private, no-cache"}
	for k, v := range extra {
		headers[k] = v
	}
	writeBytes(w, http.StatusOK, mediaType, content, headers)
}

func (s *Service) mediaImageResponse(ctx context.Context, w http.ResponseWriter, r *http.Request, taskID, kind string, index int, thumbnail bool) error {
	if s.deps.Media == nil {
		return fail(404, "媒体库图片读取失败")
	}
	content, mediaType, err := s.deps.Media.Image(ctx, taskID, kind, index, thumbnail)
	if err != nil {
		// Python _media_image_response(local_fallback=True): a failed cover
		// read falls back to a locally scraped cover sharing the film folder.
		if kind == "cover" && s.localCoverForMedia(ctx, w, r, taskID, index, thumbnail) {
			return nil
		}
		return fail(404, "媒体库图片读取失败")
	}
	writeMediaImagePayload(w, r, content, mediaType)
	return nil
}

// writeMediaImagePayload mirrors the success half of _media_image_response:
// sha256(content) ETag, private no-cache, exact-match/* If-None-Match -> 304.
func writeMediaImagePayload(w http.ResponseWriter, r *http.Request, content []byte, mediaType string) {
	if content == nil {
		content = []byte{}
	}
	if mediaType == "" {
		mediaType = "image/jpeg"
	}
	etag := `"` + imaging.SHA256Hex(content) + `"`
	headers := map[string]string{"Cache-Control": "private, no-cache", "ETag": etag}
	if r.Header.Get("If-None-Match") == etag || r.Header.Get("If-None-Match") == "*" {
		for k, v := range headers {
			w.Header().Set(k, v)
		}
		w.WriteHeader(http.StatusNotModified)
		return
	}
	writeBytes(w, http.StatusOK, mediaType, content, headers)
}

// ---------------------------------------------------------------------------
// image responses
// ---------------------------------------------------------------------------

func (s *Service) handleCoverImage(w http.ResponseWriter, r *http.Request) error {
	taskID := r.PathValue("task_id")
	index, err := parsePathIndex(r)
	if err != nil {
		return err
	}
	thumbnail, err := queryTruthy(r, "thumbnail", false)
	if err != nil {
		return err
	}
	width, err := parseWidthQuery(r)
	if err != nil {
		return err
	}
	scope, err := queryLiteral(r, "scope", "library", map[string]bool{"library": true, "task": true})
	if err != nil {
		return err
	}
	if strings.HasPrefix(taskID, "media-") {
		return s.mediaImageResponse(r.Context(), w, r, taskID, "cover", index, thumbnail)
	}
	path, pathErr := s.getCoverPath(r.Context(), taskID, index, scope == "library")
	if pathErr != nil {
		return pathErr
	}
	if err := r.Context().Err(); err != nil {
		return err
	}
	info, statErr := statImageFile(path)
	if path == "" || statErr != nil {
		if scope == "library" && s.mediaCoverForTask(r.Context(), w, r, taskID, index, thumbnail) {
			return nil
		}
		return fail(404, "封面不存在")
	}
	widthValue := 0
	if width != nil {
		widthValue = *width
	}
	if err := s.imageResponseInfoPortrait(w, r, path, info, thumbnail, widthValue, true); err != nil {
		return derivativeWidthError(err)
	}
	return nil
}

func (s *Service) handleFanartImage(w http.ResponseWriter, r *http.Request) error {
	taskID := r.PathValue("task_id")
	index, err := parsePathIndex(r)
	if err != nil {
		return err
	}
	width, err := parseWidthQuery(r)
	if err != nil {
		return err
	}
	if strings.HasPrefix(taskID, "media-") {
		return s.mediaImageResponse(r.Context(), w, r, taskID, "fanart", index, false)
	}
	path, pathErr := s.getFanartPath(r.Context(), taskID, index)
	if pathErr != nil {
		return pathErr
	}
	if err := r.Context().Err(); err != nil {
		return err
	}
	info, statErr := statImageFile(path)
	if path == "" || statErr != nil {
		return fail(404, "剧照不存在")
	}
	widthValue := 0
	if width != nil {
		widthValue = *width
	}
	if err := s.imageResponseInfo(w, r, path, info, false, widthValue); err != nil {
		return derivativeWidthError(err)
	}
	return nil
}

func (s *Service) handleBackdrop(w http.ResponseWriter, r *http.Request) error {
	taskID := r.PathValue("task_id")
	width, err := parseWidthQuery(r)
	if err != nil {
		return err
	}
	if strings.HasPrefix(taskID, "media-") {
		return s.mediaImageResponse(r.Context(), w, r, taskID, "fanart", 0, false)
	}
	path, pathErr := s.getBackdropPath(r.Context(), taskID)
	if pathErr != nil {
		return pathErr
	}
	if err := r.Context().Err(); err != nil {
		return err
	}
	if path == "" {
		if s.mediaBackdropForTask(r.Context(), w, r, taskID) {
			return nil
		}
		return fail(404, "背景图不存在")
	}
	widthValue := 0
	if width != nil {
		widthValue = *width
	}
	if err := s.imageResponse(w, r, path, false, widthValue); err != nil {
		return derivativeWidthError(err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// cover edit
// ---------------------------------------------------------------------------

func (s *Service) handleCoverEditInfo(w http.ResponseWriter, r *http.Request) error {
	taskID := r.PathValue("task_id")
	source, err := parseSourceQuery(r)
	if err != nil {
		return err
	}
	context, err := s.coverEditContext(r.Context(), taskID)
	if err != nil {
		return err
	}
	if source == "fanart" {
		writeJSON(w, http.StatusOK, s.coverEditFanartInfo(r.Context(), context, nil, ""))
		return nil
	}
	writeJSON(w, http.StatusOK, s.coverEditInfo(r.Context(), context, nil, ""))
	return nil
}

func (s *Service) handleCoverEditOriginal(w http.ResponseWriter, r *http.Request) error {
	taskID := r.PathValue("task_id")
	source, err := parseSourceQuery(r)
	if err != nil {
		return err
	}
	context, err := s.coverEditContext(r.Context(), taskID)
	if err != nil {
		return err
	}
	content, mediaType, err := s.coverEditOriginal(r.Context(), context, source)
	if err != nil {
		return err
	}
	writeImageBytes(w, content, mediaType, nil)
	return nil
}

func (s *Service) handleCoverEditPrepared(w http.ResponseWriter, r *http.Request) error {
	taskID := r.PathValue("task_id")
	source, err := parseSourceQuery(r)
	if err != nil {
		return err
	}
	context, err := s.coverEditContext(r.Context(), taskID)
	if err != nil {
		return err
	}
	content, mediaType, err := s.prepared(r.Context(), context, source)
	if err != nil {
		return err
	}
	writeImageBytes(w, content, mediaType, nil)
	return nil
}

func (s *Service) coverEditResult(ctx context.Context, taskID string, fn func(*editContext) (*httpsrv.OrderedMap, error)) (*httpsrv.OrderedMap, error) {
	context, err := s.coverEditContext(ctx, taskID)
	if err != nil {
		return nil, err
	}
	result, err := fn(context)
	if err != nil {
		if _, ok := err.(*apiError); ok {
			return nil, err
		}
		return nil, fail(400, "封面调整失败："+err.Error())
	}
	return result, nil
}

func (s *Service) handleCoverEditPreview(w http.ResponseWriter, r *http.Request) error {
	body, err := parseCoverEditBody(r)
	if err != nil {
		return err
	}
	result, err := s.coverEditResult(r.Context(), r.PathValue("task_id"), func(context *editContext) (*httpsrv.OrderedMap, error) {
		return s.coverEditPreview(r.Context(), context, body.Rotation, body.Crop, body.Source)
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, result)
	return nil
}

func (s *Service) handleCoverEditReset(w http.ResponseWriter, r *http.Request) error {
	source, err := parseSourceQuery(r)
	if err != nil {
		return err
	}
	result, err := s.coverEditResult(r.Context(), r.PathValue("task_id"), func(context *editContext) (*httpsrv.OrderedMap, error) {
		return s.coverEditPreview(r.Context(), context, 0, nil, source)
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, result)
	return nil
}

func (s *Service) handleCoverEditSave(w http.ResponseWriter, r *http.Request) error {
	body, err := parseCoverEditBody(r)
	if err != nil {
		return err
	}
	result, err := s.coverEditResult(r.Context(), r.PathValue("task_id"), func(context *editContext) (*httpsrv.OrderedMap, error) {
		return s.coverEditSave(r.Context(), context, body.Rotation, body.Crop, body.Source)
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, result)
	return nil
}

func (s *Service) handleCoverEditRestore(w http.ResponseWriter, r *http.Request) error {
	result, err := s.coverEditResult(r.Context(), r.PathValue("task_id"), func(context *editContext) (*httpsrv.OrderedMap, error) {
		return s.coverEditRestore(r.Context(), context)
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, result)
	return nil
}

// ---------------------------------------------------------------------------
// fanart edit
// ---------------------------------------------------------------------------

func (s *Service) fanartResult(ctx context.Context, taskID string, fn func(*editContext) (*httpsrv.OrderedMap, error)) (*httpsrv.OrderedMap, error) {
	context, err := s.fanartEditContext(ctx, taskID)
	if err != nil {
		return nil, err
	}
	result, err := fn(context)
	if err != nil {
		if _, ok := err.(*apiError); ok {
			return nil, err
		}
		return nil, fail(400, "横版主图调整失败："+err.Error())
	}
	return result, nil
}

func (s *Service) handleFanartInfo(w http.ResponseWriter, r *http.Request) error {
	context, err := s.fanartEditContext(r.Context(), r.PathValue("task_id"))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, s.fanartEditInfo(r.Context(), context, nil, ""))
	return nil
}

func (s *Service) handleFanartCandidates(w http.ResponseWriter, r *http.Request) error {
	result, err := s.fanartResult(r.Context(), r.PathValue("task_id"), func(context *editContext) (*httpsrv.OrderedMap, error) {
		return s.fanartCandidates(r.Context(), context)
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, result)
	return nil
}

func (s *Service) handleFanartOriginal(w http.ResponseWriter, r *http.Request) error {
	context, err := s.fanartEditContext(r.Context(), r.PathValue("task_id"))
	if err != nil {
		return err
	}
	content, mediaType, err := s.fanartOriginal(r.Context(), context)
	if err != nil {
		if _, ok := err.(*apiError); ok {
			return err
		}
		return fail(400, "横版主图调整失败："+err.Error())
	}
	writeImageBytes(w, content, mediaType, nil)
	return nil
}

func (s *Service) handleFanartSelected(w http.ResponseWriter, r *http.Request) error {
	context, err := s.fanartEditContext(r.Context(), r.PathValue("task_id"))
	if err != nil {
		return err
	}
	content, mediaType, err := s.fanartSelectedBytes(r.Context(), context)
	if err != nil {
		return err
	}
	writeImageBytes(w, content, mediaType, nil)
	return nil
}

func (s *Service) handleFanartPreview(w http.ResponseWriter, r *http.Request) error {
	body, err := parseCoverEditBody(r)
	if err != nil {
		return err
	}
	result, err := s.fanartResult(r.Context(), r.PathValue("task_id"), func(context *editContext) (*httpsrv.OrderedMap, error) {
		return s.fanartPreview(r.Context(), context, body.Rotation, body.Crop, body.Ratio)
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, result)
	return nil
}

func (s *Service) handleFanartSelect(w http.ResponseWriter, r *http.Request) error {
	body, err := parseCoverEditBody(r)
	if err != nil {
		return err
	}
	if body.Token == "" {
		return fail(400, "请选择候选横版图")
	}
	result, err := s.fanartResult(r.Context(), r.PathValue("task_id"), func(context *editContext) (*httpsrv.OrderedMap, error) {
		return s.fanartSelect(r.Context(), context, body.Token)
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, result)
	return nil
}

func (s *Service) handleFanartDeselect(w http.ResponseWriter, r *http.Request) error {
	context, err := s.fanartEditContext(r.Context(), r.PathValue("task_id"))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, s.fanartDeselect(r.Context(), context))
	return nil
}

func (s *Service) handleFanartSave(w http.ResponseWriter, r *http.Request) error {
	body, err := parseCoverEditBody(r)
	if err != nil {
		return err
	}
	result, err := s.fanartResult(r.Context(), r.PathValue("task_id"), func(context *editContext) (*httpsrv.OrderedMap, error) {
		return s.fanartSave(r.Context(), context, body.Rotation, body.Crop, body.Ratio)
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, result)
	return nil
}

func (s *Service) handleFanartRestore(w http.ResponseWriter, r *http.Request) error {
	result, err := s.fanartResult(r.Context(), r.PathValue("task_id"), func(context *editContext) (*httpsrv.OrderedMap, error) {
		return s.fanartRestore(r.Context(), context)
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, result)
	return nil
}

// ---------------------------------------------------------------------------
// cover candidates / search / upload / select
// ---------------------------------------------------------------------------

func (s *Service) handleCoverCandidates(w http.ResponseWriter, r *http.Request) error {
	result, err := s.googleCoverCandidates(r.Context(), r.PathValue("task_id"))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, result)
	return nil
}

func (s *Service) handleCoverCandidateThumbnail(w http.ResponseWriter, r *http.Request) error {
	content, mediaType, err := s.googleCoverThumbnail(r.Context(), r.PathValue("task_id"), r.PathValue("candidate_id"))
	if err != nil {
		return fail(502, "候选封面预览下载失败")
	}
	if len(content) == 0 {
		return fail(404, "候选封面不存在")
	}
	writeImageBytes(w, content, mediaType, map[string]string{"Cache-Control": "private, max-age=300"})
	return nil
}

func (s *Service) handleCoverSearch(w http.ResponseWriter, r *http.Request) error {
	ok, err := s.searchGoogleCover(r.Context(), r.PathValue("task_id"))
	if err != nil {
		return err
	}
	if !ok {
		return fail(400, "任务不存在、封面已存在，或爬虫封面搜索正在进行")
	}
	writeJSON(w, http.StatusAccepted, httpsrv.NewOrderedMap().Set("ok", true))
	return nil
}

func (s *Service) handleCoverSelect(w http.ResponseWriter, r *http.Request) error {
	body, err := readJSONBody(r, true)
	if err != nil {
		return err
	}
	candidateID := stringOf(body["candidate_id"])
	if candidateID == "" {
		return fail(400, "封面候选项无效或下载正在进行")
	}
	ok, err := s.selectGoogleCover(r.Context(), r.PathValue("task_id"), candidateID)
	if err != nil {
		return err
	}
	if !ok {
		return fail(400, "封面候选项无效或下载正在进行")
	}
	writeJSON(w, http.StatusOK, httpsrv.NewOrderedMap().Set("ok", true))
	return nil
}

func (s *Service) handleCoverUpload(w http.ResponseWriter, r *http.Request) error {
	content, err := uploadFileContent(r, "file", coverSearchMaxUpload)
	if err != nil {
		return err
	}
	if !s.saveUploadedCover(r.Context(), r.PathValue("task_id"), content) {
		return fail(400, "封面文件无效、过大，或该任务已有封面")
	}
	writeJSON(w, http.StatusOK, httpsrv.NewOrderedMap().Set("ok", true))
	return nil
}

func (s *Service) handleCoverBrowser(w http.ResponseWriter, r *http.Request) error {
	if s.deps.CoverBrowser != nil {
		s.deps.CoverBrowser.ServeHTTP(w, r)
		return nil
	}
	return fail(503, "封面搜索浏览器代理未配置")
}

// ---------------------------------------------------------------------------
// artwork replace/delete
// ---------------------------------------------------------------------------

func (s *Service) handleArtworkPut(w http.ResponseWriter, r *http.Request) error {
	taskID := r.PathValue("task_id")
	kind, err := parseArtworkKind(r)
	if err != nil {
		return err
	}
	index, err := parsePathIndex(r)
	if err != nil {
		return err
	}
	content, err := uploadFileContent(r, "file", 16*1024*1024)
	if err != nil {
		return err
	}
	if index < -1 || len(content) == 0 || len(content) > 16*1024*1024 {
		return fail(400, "图片保存失败，请确认文件格式、影片状态及媒体库写入权限")
	}
	if strings.HasPrefix(taskID, "media-") {
		if s.deps.Media == nil {
			return fail(400, "图片保存失败，请确认文件格式、影片状态及媒体库写入权限")
		}
		transcoded, err := writeSelectedCoverBytes(content, nil)
		if err != nil {
			return fail(400, "图片保存失败，请确认文件格式、影片状态及媒体库写入权限")
		}
		if err := s.deps.Media.WriteImage(r.Context(), taskID, kind, index, transcoded); err != nil {
			return fail(400, "图片保存失败，请确认文件格式、影片状态及媒体库写入权限")
		}
	} else if err := s.editTaskArtwork(r.Context(), taskID, kind, index, content, false); err != nil {
		return fail(400, "图片保存失败，请确认文件格式、影片状态及媒体库写入权限")
	}
	writeJSON(w, http.StatusOK, httpsrv.NewOrderedMap().Set("ok", true))
	return nil
}

func (s *Service) handleArtworkDelete(w http.ResponseWriter, r *http.Request) error {
	taskID := r.PathValue("task_id")
	kind, err := parseArtworkKind(r)
	if err != nil {
		return err
	}
	index, err := parsePathIndex(r)
	if err != nil {
		return err
	}
	if index < 0 {
		return fail(400, "图片删除失败，请刷新后重试并确认写入权限")
	}
	if strings.HasPrefix(taskID, "media-") {
		if s.deps.Media == nil || s.deps.Media.DeleteImage(r.Context(), taskID, kind, index) != nil {
			return fail(400, "图片删除失败，请刷新后重试并确认写入权限")
		}
	} else if err := s.editTaskArtwork(r.Context(), taskID, kind, index, nil, true); err != nil {
		return fail(400, "图片删除失败，请刷新后重试并确认写入权限")
	}
	writeJSON(w, http.StatusOK, httpsrv.NewOrderedMap().Set("ok", true))
	return nil
}

// ---------------------------------------------------------------------------
// retry / metadata / copy / preview / stills / restore / collection / playback
// ---------------------------------------------------------------------------

func (s *Service) handleImagesRetry(w http.ResponseWriter, r *http.Request) error {
	result, err := s.imagesRetryHandlerResult(r.Context(), r.PathValue("task_id"))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, result)
	return nil
}

func (s *Service) handleMetadataPatch(w http.ResponseWriter, r *http.Request) error {
	taskID := r.PathValue("task_id")
	body, err := readJSONBody(r, true)
	if err != nil {
		return err
	}
	if err := validateMetadataBody(body); err != nil {
		return err
	}
	applyToFolder := boolOf(body["apply_to_folder"], false)
	if strings.HasPrefix(taskID, "media-") {
		return fail(400, "媒体库资料保存失败：未配置媒体服务器")
	}
	result, err := s.updateTaskMetadata(r.Context(), taskID, body, applyToFolder)
	if err != nil {
		return err
	}
	if result == nil {
		return fail(400, "任务不存在，或任务仍在运行中")
	}
	out := httpsrv.NewOrderedMap().Set("ok", true)
	for _, key := range result.Keys() {
		value, _ := result.Get(key)
		out.Set(key, value)
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func validateMetadataBody(body map[string]any) error {
	limits := map[string]int{"dvdid": 160, "title": 1000, "plot": 8000, "director": 300, "producer": 300, "publisher": 300, "publish_date": 32}
	for key, maxLen := range limits {
		value, ok := body[key]
		if !ok || value == nil {
			continue
		}
		text, isString := value.(string)
		if !isString || len([]rune(text)) > maxLen {
			return fail(422, "请求参数无效："+key)
		}
	}
	if value, ok := body["actress"]; ok && value != nil {
		list, isList := value.([]any)
		if !isList {
			return fail(422, "请求参数无效：actress")
		}
		if len(list) > 100 {
			return fail(422, "请求参数无效：actress")
		}
		for _, item := range list {
			if _, isString := item.(string); !isString {
				return fail(422, "请求参数无效：actress")
			}
		}
	}
	return nil
}

func (s *Service) handleCopySave(w http.ResponseWriter, r *http.Request) error {
	taskID := r.PathValue("task_id")
	body, err := readJSONBody(r, true)
	if err != nil {
		return err
	}
	values := map[string]string{}
	if plot, ok := body["plot"]; ok && plot != nil {
		text, isString := plot.(string)
		if !isString || len([]rune(text)) > 8000 {
			return fail(422, "请求参数无效：plot")
		}
		if strings.TrimSpace(text) != "" {
			values["plot"] = strings.TrimSpace(text)
		}
	}
	if len(values) == 0 {
		return fail(400, "请选择要保存的简介")
	}
	if original, ok := body["original_plot"]; ok && original != nil {
		text, isString := original.(string)
		if !isString || len([]rune(text)) > 8000 {
			return fail(422, "请求参数无效：original_plot")
		}
		if strings.TrimSpace(text) != "" {
			values["original_plot"] = strings.TrimSpace(text)
		}
	}
	if strings.HasPrefix(taskID, "media-") {
		return fail(400, "媒体库资料保存失败：未配置媒体服务器")
	}
	result, err := s.updateFilmCopy(r.Context(), taskID, values)
	if err != nil {
		return err
	}
	if result == nil {
		return fail(404, "影片不存在")
	}
	out := httpsrv.NewOrderedMap().Set("ok", true)
	for _, key := range result.Keys() {
		value, _ := result.Get(key)
		out.Set(key, value)
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (s *Service) handleCopyFetch(w http.ResponseWriter, r *http.Request) error {
	body, err := readJSONBody(r, false)
	if err != nil {
		return err
	}
	translate := boolOf(body["translate"], false)
	result, err := s.copyFetchResult(r.Context(), r.PathValue("task_id"), translate)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, result)
	return nil
}

func (s *Service) handlePreviewGet(w http.ResponseWriter, r *http.Request) error {
	taskID := r.PathValue("task_id")
	item := s.getFilmDetail(r.Context(), taskID)
	if item == nil {
		return fail(404, "任务不存在")
	}
	taskID, item = s.resolveAuxiliaryPreviewTarget(r.Context(), taskID, item)
	path := s.previewPath(taskID, item)
	if path == "" || !fileExists(path) {
		return fail(404, "预览图尚未生成")
	}
	return s.imageResponse(w, r, path, false, 0)
}

func (s *Service) handlePreviewStatus(w http.ResponseWriter, r *http.Request) error {
	taskID := r.PathValue("task_id")
	item := s.getFilmDetail(r.Context(), taskID)
	if item == nil {
		return fail(404, "任务不存在")
	}
	taskID, item = s.resolveAuxiliaryPreviewTarget(r.Context(), taskID, item)
	writeJSON(w, http.StatusOK, s.previewPublicStatus(taskID, item))
	return nil
}

func (s *Service) handlePreviewPost(w http.ResponseWriter, r *http.Request) error {
	taskID := r.PathValue("task_id")
	columns := previewFrameColumns
	if raw := queryString(r, "columns"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 || value > previewMaxFrames {
			return fail(422, "请求参数无效：columns")
		}
		columns = value
	}
	item := s.getFilmDetail(r.Context(), taskID)
	if item == nil {
		return fail(404, "任务不存在")
	}
	taskID, item = s.resolveAuxiliaryPreviewTarget(r.Context(), taskID, item)
	s.queuePreview(taskID, item, true, columns, nil)
	writeJSON(w, http.StatusAccepted, httpsrv.NewOrderedMap().Set("status", "queued"))
	return nil
}

func (s *Service) handleStillsGenerate(w http.ResponseWriter, r *http.Request) error {
	taskID := r.PathValue("task_id")
	count := 0
	if raw := queryString(r, "count"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 || value > stillsMaxCount {
			return fail(422, "请求参数无效：count")
		}
		count = value
	}
	item := s.getFilmDetail(r.Context(), taskID)
	if item == nil {
		return fail(404, "影片不存在")
	}
	if strings.HasPrefix(taskID, "media-") || stringOf(item["task_type"]) == "media" {
		return fail(400, "媒体库影片请在本地刮削记录中生成剧照")
	}
	if taskFC2Code(item) == "" {
		return fail(400, "仅 FC2 影片支持生成 FC2 本地剧照")
	}
	if stringOf(item["status"]) != "succeeded" {
		return fail(400, "仅已完成的影片可手动生成本地剧照")
	}
	_, configured := stillsSettings(item)
	if count == 0 {
		count = configured
	}
	if count == 0 {
		count = stillsDefaultCount
	}
	result, err := s.generateStills(item, count, nil, nil, 0)
	if err != nil {
		if _, ok := err.(*LocalStillsError); ok {
			return fail(400, err.Error())
		}
		return fail(400, err.Error())
	}
	if s.deps.Tasks != nil {
		_ = s.deps.Tasks.UpdateFanartCount(r.Context(), taskID, result.Total)
	}
	if result.Generated > 0 {
		s.touchArtworkVersion(r.Context(), taskID, item)
	}
	writeJSON(w, http.StatusOK, httpsrv.NewOrderedMap().
		Set("ok", true).
		Set("generated", result.Generated).
		Set("reused", result.Reused).
		Set("count", result.Total).
		Set("skipped", result.Skipped).
		Set("message", result.Message))
	return nil
}

func (s *Service) handleRestore(w http.ResponseWriter, r *http.Request) error {
	result, err := s.restoreHandlerResult(r.Context(), r.PathValue("task_id"))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, result)
	return nil
}

func (s *Service) handleCollectionSet(w http.ResponseWriter, r *http.Request) error {
	taskID := r.PathValue("task_id")
	body, err := readJSONBody(r, true)
	if err != nil {
		return err
	}
	var manual *string
	if value, ok := body["manual"]; ok && value != nil {
		text, isString := value.(string)
		if !isString || (text != "collection" && text != "not_collection") {
			return fail(422, "请求参数无效：manual")
		}
		manual = &text
	}
	result, err := s.setTaskCollection(r.Context(), taskID, manual)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, result)
	return nil
}

func (s *Service) handleCollectionRecompute(w http.ResponseWriter, r *http.Request) error {
	result, err := s.recomputeTaskCollection(r.Context(), r.PathValue("task_id"))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, result)
	return nil
}

func (s *Service) handlePlaybackLinks(w http.ResponseWriter, r *http.Request) error {
	result, err := s.playbackLinks(r.Context(), r.PathValue("task_id"), r.Host)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, result)
	return nil
}

func (s *Service) handlePlaybackSessions(w http.ResponseWriter, r *http.Request) error {
	result, err := s.playbackSessions(r.Context(), r.PathValue("task_id"))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, result)
	return nil
}

func (s *Service) handlePlaybackSeek(w http.ResponseWriter, r *http.Request) error {
	body, err := readJSONBody(r, true)
	if err != nil {
		return err
	}
	serverID, ok := body["server_id"].(string)
	if !ok || serverID == "" || len([]rune(serverID)) > 128 {
		return fail(422, "请求参数无效：server_id")
	}
	sessionID, ok := body["session_id"].(string)
	if !ok || sessionID == "" || len([]rune(sessionID)) > 256 {
		return fail(422, "请求参数无效：session_id")
	}
	seconds := 0
	if value, present := body["seconds"]; present {
		number, valid := numericField(value)
		if !valid || number != math.Trunc(number) || number < 0 || number > 604800 {
			return fail(422, "请求参数无效：seconds")
		}
		seconds = int(number)
	}
	result, err := s.playbackSeek(r.Context(), r.PathValue("task_id"), serverID, sessionID, seconds)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, result)
	return nil
}

// ---------------------------------------------------------------------------
// ffmpeg
// ---------------------------------------------------------------------------

func (s *Service) isDocker() bool {
	if s.deps.IsDocker != nil {
		return *s.deps.IsDocker
	}
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return true
	}
	return os.Getenv("JAVSP_WEB_DOCKER") == "1"
}

func (s *Service) ffmpegSettingsFile() string {
	return filepath.Join(s.dataDir, "ffmpeg-settings.json")
}

func (s *Service) getFFmpegSettings() map[string]any {
	saved := readJSONMap(s.ffmpegSettingsFile())
	if saved == nil {
		saved = map[string]any{}
	}
	return map[string]any{
		"mode":       strings.ToLower(strings.TrimSpace(stringOf(saved["mode"]))),
		"updated_at": stringOf(saved["updated_at"]),
	}
}

func (s *Service) saveFFmpegSettings(mode string) {
	record := map[string]any{"mode": strings.ToLower(strings.TrimSpace(mode)), "updated_at": nowISO()}
	_ = writeJSONPretty(s.ffmpegSettingsFile(), record, ".ffmpeg-settings-", false)
}

func (s *Service) ffmpegPayload() *httpsrv.OrderedMap {
	payload := s.ffmpeg.Status()
	payload.Set("docker", s.isDocker())
	return payload
}

func (s *Service) applySavedFFmpegMode() {
	saved := stringOf(s.getFFmpegSettings()["mode"])
	if saved == "" {
		_ = s.ffmpeg.SetMode(nil)
		return
	}
	if err := s.ffmpeg.SetMode(&saved); err != nil {
		_ = s.ffmpeg.SetMode(nil)
	}
}

func (s *Service) handleFFmpegSettingsGet(w http.ResponseWriter, r *http.Request) error {
	s.applySavedFFmpegMode()
	writeJSON(w, http.StatusOK, s.ffmpegPayload())
	return nil
}

func (s *Service) handleFFmpegSettingsPut(w http.ResponseWriter, r *http.Request) error {
	body, err := readJSONBody(r, true)
	if err != nil {
		return err
	}
	raw, ok := body["mode"].(string)
	if !ok || raw == "" || len([]rune(raw)) > 32 {
		return fail(422, "请求参数无效：mode")
	}
	mode, err := s.ffmpeg.NormalizeMode(raw)
	if err != nil {
		return fail(400, err.Error())
	}
	s.saveFFmpegSettings(mode)
	if err := s.ffmpeg.SetMode(&mode); err != nil {
		return fail(400, err.Error())
	}
	writeJSON(w, http.StatusOK, s.ffmpegPayload())
	return nil
}

func (s *Service) handleFFmpegVerify(w http.ResponseWriter, r *http.Request) error {
	body, err := readJSONBody(r, false)
	if err != nil {
		return err
	}
	saved := stringOf(s.getFFmpegSettings()["mode"])
	modeRequest := ""
	if rawValue, present := body["mode"]; present && rawValue != nil {
		raw, ok := rawValue.(string)
		if !ok || len([]rune(raw)) > 32 {
			return fail(422, "请求参数无效：mode")
		}
		modeRequest = raw
	}
	if modeRequest == "" {
		if saved != "" {
			modeRequest = saved
		} else {
			modeRequest = s.ffmpeg.CurrentMode()
		}
	}
	normalized, err := s.ffmpeg.NormalizeMode(modeRequest)
	if err != nil {
		return fail(400, err.Error())
	}
	result := s.ffmpeg.Verify(&normalized)
	okValue, _ := result.Get("ok")
	if !pythonTruthy(okValue) && normalized != "auto" && normalized != "none" && normalized == saved {
		s.saveFFmpegSettings("none")
		_ = s.ffmpeg.SetMode(&[]string{"none"}[0])
		result.Set("switched_to", "none")
		message := stringOf(mustGet(result, "message"))
		result.Set("message", message+"；已将策略切换为关闭（软件解码）")
	}
	writeJSON(w, http.StatusOK, result)
	return nil
}

func mustGet(m *httpsrv.OrderedMap, key string) any {
	value, _ := m.Get(key)
	return value
}

// ---------------------------------------------------------------------------
// library delete/repair
// ---------------------------------------------------------------------------

func readJSONStringArray(r *http.Request) ([]string, error) {
	if r.Body == nil {
		return nil, fail(422, "请求参数无效：ids")
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		return nil, fail(422, "请求参数无效：ids")
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.UseNumber()
	var raw any
	if err := dec.Decode(&raw); err != nil {
		return nil, fail(422, "请求参数无效：ids")
	}
	list := asList(raw)
	if list == nil {
		return nil, fail(422, "请求参数无效：ids")
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		text, ok := item.(string)
		if !ok {
			return nil, fail(422, "请求参数无效：ids")
		}
		out = append(out, text)
	}
	return out, nil
}

func (s *Service) handleLibraryDelete(w http.ResponseWriter, r *http.Request) error {
	ids, err := readJSONStringArray(r)
	if err != nil {
		return err
	}
	result, err := s.deleteLibraryEntries(r.Context(), ids)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, result)
	return nil
}

func (s *Service) handleLibraryRepair(w http.ResponseWriter, r *http.Request) error {
	result, err := s.repairLibraryEntries(r.Context())
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, result)
	return nil
}

var _ = authPublic
var _ = imaging.SHA256Hex
