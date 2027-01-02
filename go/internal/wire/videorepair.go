package wire

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"javsp-go/internal/httpsrv"
	"javsp-go/internal/videocompat"
	"javsp-go/internal/videorepair"
)

// initVideoRepair wires the guarded ctts repair manager after the index and
// compatibility cache exist. The feature is enabled/disabled by the admin in
// the conversion & repair center (policy.enabled defaults false); the
// deployment env is only an optional override:
//
//	JAVSP_REPAIR_ENABLED unset -> admin UI policy controls the queue
//	JAVSP_REPAIR_ENABLED=1     -> deployment gate explicitly allowed (policy still required)
//	JAVSP_REPAIR_ENABLED=0     -> deployment kill switch (always disabled)
//
// The repair root comes from trusted server-side sources only (explicit
// JAVSP_REPAIR_ROOT, configured media directories such as
// JAVSP_FNOS_MEDIA_DIRS / an existing /video mount, or a root derived from
// indexed local videos); the web layer can never choose or change the root.
func (a *App) initVideoRepair() {
	mediaDirs := a.repairMediaDirCandidates()
	manager := videorepair.NewManager(videorepair.Deps{
		MediaTimes:       a.Tasks.MediaTimes(),
		DataDir:          a.Options.DataDir,
		Root:             strings.TrimSpace(os.Getenv("JAVSP_REPAIR_ROOT")),
		DeployGate:       videorepair.ParseDeployGate(os.Getenv("JAVSP_REPAIR_ENABLED")),
		MediaDirs:        mediaDirs,
		IndexedPaths:     a.repairIndexedVideoPaths,
		Tools:            videorepair.ResolveToolPaths(),
		ResolveFilm:      a.repairResolveFilm,
		RefreshTarget:    a.repairRefreshTarget,
		ReconcilePreview: a.repairReconcilePreview,
		WaitForScan:      a.repairWaitForScan,
		AcquireRepair:    a.repairAcquireRepairLease,
	})
	manager.Start(context.Background())
	a.VideoRepair = manager
	// App.Close runs closers in reverse order, so this runs first: stop taking
	// work, cancel/wait for any background startup recovery, close the repair
	// DB, then close VideoCompat and the task stores. Start is non-blocking
	// (358): recovery and the initial tools check continue in the background.
	a.closers = append(a.closers, manager.Close)
}

// repairMediaDirCandidates returns trusted server-side media root candidates:
// JAVSP_FNOS_MEDIA_DIRS (and persisted fnos media_dirs via mediaRoots) plus an
// existing /video mount. The web layer never supplies these values.
func (a *App) repairMediaDirCandidates() []string {
	candidates := make([]string, 0, 6)
	seen := map[string]bool{}
	add := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" || seen[dir] {
			return
		}
		seen[dir] = true
		candidates = append(candidates, dir)
	}
	if raw := strings.TrimSpace(os.Getenv("JAVSP_FNOS_MEDIA_DIRS")); raw != "" {
		for _, dir := range splitMediaDirList(raw) {
			add(dir)
		}
	}
	for _, dir := range a.mediaRoots() {
		add(dir)
	}
	add("/video")
	return candidates
}

// splitMediaDirList splits a deployment media directory list while keeping
// Windows drive letters ("C:\media") intact. Deployment config normally uses
// ":" (fnos bridge convention); ";" and newlines are accepted too.
func splitMediaDirList(raw string) []string {
	out := make([]string, 0, 2)
	start := 0
	flush := func(end int) {
		if item := strings.TrimSpace(raw[start:end]); item != "" {
			out = append(out, item)
		}
		start = end + 1
	}
	for i := 0; i < len(raw); i++ {
		switch raw[i] {
		case ';', '\n':
			flush(i)
		case ':':
			if i == start+1 && isASCIIAlpha(raw[start]) && i+1 < len(raw) && (raw[i+1] == '\\' || raw[i+1] == '/') {
				continue
			}
			flush(i)
		}
	}
	flush(len(raw))
	return out
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// repairIndexedVideoPaths returns already-indexed local video paths used to
// derive a common repair root when no configured media directory is usable.
func (a *App) repairIndexedVideoPaths() []string {
	targets, err := a.videoCompatTargets(context.Background())
	if err != nil {
		return nil
	}
	paths := make([]string, 0, len(targets))
	for _, target := range targets {
		paths = append(paths, target.Path)
	}
	return paths
}

// repairResolveFilm maps one film_id to exactly one indexed local video. Media
// server/remote-only items are not in videoCompatTargets and are rejected;
// multiple distinct paths for one film id are reported ambiguous.
func (a *App) repairResolveFilm(ctx context.Context, filmID string) (*videorepair.FilmTarget, error) {
	if a.VideoCompat == nil {
		return nil, videorepair.Errorf(videorepair.CodeStoreUnavailable, "兼容性检测服务尚未就绪")
	}
	targets, err := a.videoCompatTargets(ctx)
	if err != nil {
		return nil, videorepair.Errorf(videorepair.CodeStoreUnavailable, "读取已索引视频失败")
	}
	var matches []videocompat.Target
	for _, target := range targets {
		for _, id := range target.FilmIDs {
			if id == filmID {
				matches = append(matches, target)
				break
			}
		}
	}
	if len(matches) == 0 {
		return nil, videorepair.Errorf(videorepair.CodeNotFound, "未找到该影片的本地已索引视频")
	}
	if len(matches) > 1 {
		return nil, videorepair.Errorf(videorepair.CodeAmbiguous, "该影片对应多个本地视频，无法唯一修复")
	}
	target := matches[0]
	if !isVideoPath(target.Path) {
		return nil, videorepair.Errorf(videorepair.CodeUnsupportedContain, "不是支持索引的视频文件")
	}
	return &videorepair.FilmTarget{FilmID: filmID, FilmIDs: append([]string(nil), target.FilmIDs...), Path: target.Path}, nil
}

// repairRefreshTarget forces a fresh Analyze and persists the 322 cache entry
// (with SQLite readback) while the manager holds the repair lease.
func (a *App) repairRefreshTarget(ctx context.Context, filmID, targetPath string) (*videorepair.RefreshResult, error) {
	if a.VideoCompat == nil {
		return nil, videorepair.Errorf(videorepair.CodeStoreUnavailable, "兼容性检测服务尚未就绪")
	}
	entry, err := a.VideoCompat.RefreshTarget(ctx, targetPath)
	if err != nil {
		return nil, videorepair.Errorf(videorepair.CodeStoreUnavailable, "兼容性缓存刷新失败")
	}
	ids := entry.FilmIDs
	if len(ids) == 0 && filmID != "" {
		ids = []string{filmID}
	}
	return &videorepair.RefreshResult{
		State: entry.Result.State, MissingCtts: entry.Result.MissingCtts, Risk: entry.Result.Risk,
		FilmIDs: ids, Size: entry.Size, MTimeNS: entry.MTimeNS,
	}, nil
}

// repairReconcilePreview re-binds an owned generated preview state to the
// verified repaired file identity so the detail page keeps serving the existing
// preview.jpg without regenerating it (356). It only updates a generated
// preview whose digest still matches the file and whose recorded source path is
// the repaired video; manual previews, unknown states and ordinary external
// content changes keep their original stale/missing behaviour.
func (a *App) repairReconcilePreview(ctx context.Context, filmID, targetPath string, size, mtimeNS int64) error {
	if a.Artwork == nil {
		return nil
	}
	a.Artwork.ReconcileRepairedVideoPreviewSource(targetPath, size, mtimeNS)
	return nil
}

// repairWaitForScan waits for the single-flight compatibility scan to finish
// (fair ordering before claiming the next job).
func (a *App) repairWaitForScan(ctx context.Context) error {
	if a.VideoCompat == nil {
		return nil
	}
	for {
		if !a.VideoCompat.ScanStatus().Running {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// repairAcquireRepairLease takes the shared scan/repair lease (waits for an
// active scan; blocks new scans until the job's refresh+cleanup decision ends).
func (a *App) repairAcquireRepairLease(ctx context.Context) (func(), error) {
	if a.VideoCompat == nil {
		return func() {}, nil
	}
	release, err := a.VideoCompat.BeginRepairLease(ctx)
	if err != nil {
		return nil, videorepair.Errorf(videorepair.CodeBusy, "等待兼容性扫描结束失败")
	}
	return release, nil
}

// ---------------------------------------------------------------------------
// HTTP handlers (all routes are declared AuthAdmin; guard runs first)
// ---------------------------------------------------------------------------

func repairNoStore(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("Expires", "0")
}

func writeRepairJSON(w http.ResponseWriter, status int, payload any) {
	repairNoStore(w)
	httpsrv.WriteJSON(w, status, payload)
}

func repairCodeStatus(code videorepair.Code) int {
	switch code {
	case videorepair.CodeInvalidRequest:
		return http.StatusBadRequest
	case videorepair.CodeStalePreview, videorepair.CodeConflict, videorepair.CodeActiveJob,
		videorepair.CodeBusy, videorepair.CodeCommitLocked, videorepair.CodeDisabled,
		videorepair.CodeDeploymentDisabled:
		return http.StatusConflict
	case videorepair.CodeNotFound:
		return http.StatusNotFound
	case videorepair.CodeNotRisk, videorepair.CodeAmbiguous, videorepair.CodeUnsupportedTracks,
		videorepair.CodeUnsupportedVideo, videorepair.CodeUnsupportedAudio, videorepair.CodeUnsupportedMeta,
		videorepair.CodeUnsupportedContain, videorepair.CodeEditUnsafe, videorepair.CodeRateUncertain,
		videorepair.CodeFragmented, videorepair.CodeCorrupt, videorepair.CodeTooLarge:
		return http.StatusUnprocessableEntity
	case videorepair.CodeLowSpace:
		return http.StatusInsufficientStorage
	case videorepair.CodeToolUnavailable, videorepair.CodeStoreUnavailable,
		videorepair.CodePlatformUnsupported, videorepair.CodeRootUnavailable:
		return http.StatusServiceUnavailable
	}
	return http.StatusInternalServerError
}

func repairRetryable(code videorepair.Code) bool {
	switch code {
	case videorepair.CodeToolUnavailable, videorepair.CodeStoreUnavailable, videorepair.CodeBusy,
		videorepair.CodeLowSpace, videorepair.CodeRecoveryRequired:
		return true
	}
	return false
}

func writeRepairError(w http.ResponseWriter, err error) {
	code := videorepair.CodeOf(err)
	detail := videorepair.DetailOf(err)
	if code == videorepair.CodeNone || code == videorepair.CodeRecoveryRequired && detail == "处理失败" {
		code = videorepair.CodeStoreUnavailable
		detail = "修复服务暂时不可用"
	}
	status := repairCodeStatus(code)
	if status >= 500 {
		detail = "修复服务暂时不可用"
	}
	if detail == "" || detail == "处理失败" {
		detail = "操作失败，请稍后重试"
	}
	writeRepairJSON(w, status, map[string]any{
		"code": string(code), "detail": detail, "retryable": repairRetryable(code),
	})
}

func (a *App) requireRepairManager(w http.ResponseWriter) bool {
	if a.VideoRepair == nil {
		writeRepairError(w, videorepair.Errorf(videorepair.CodeStoreUnavailable, "修复服务尚未就绪"))
		return false
	}
	return true
}

// WebViews may omit Origin or send the opaque value "null". In those cases
// we still require the admin session, JSON content type and no cross-site signal.
func repairOriginOK(r *http.Request) bool {
	if len(r.Header.Values("Origin")) > 1 || len(r.Header.Values("Sec-Fetch-Site")) > 1 {
		return false
	}
	switch strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")) {
	case "", "same-origin", "same-site", "none":
		origin := strings.TrimSpace(r.Header.Get("Origin"))
		return origin == "null" || httpsrv.OriginAllowed(origin, r.Host)
	default:
		return false
	}
}

// readRepairJSON enforces application/json, 16 KiB limit, single JSON value
// with no unknown fields.
func readRepairJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	if !repairOriginOK(r) {
		return &repairHTTPError{status: http.StatusForbidden, code: videorepair.CodeConflict, detail: "请求来源校验失败（Origin 或 Sec-Fetch-Site）"}
	}
	mediaType, _, err := mime.ParseMediaType(strings.TrimSpace(r.Header.Get("Content-Type")))
	if err != nil || mediaType != "application/json" {
		return &repairHTTPError{status: http.StatusUnsupportedMediaType, code: videorepair.CodeInvalidRequest, detail: "请求必须为 application/json"}
	}
	body := http.MaxBytesReader(w, r.Body, 16<<10)
	defer body.Close()
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return &repairHTTPError{status: http.StatusRequestEntityTooLarge, code: videorepair.CodeInvalidRequest, detail: "请求体超过 16 KiB 限制"}
		}
		return &repairHTTPError{status: http.StatusBadRequest, code: videorepair.CodeInvalidRequest, detail: "请求 JSON 结构无效或包含未知字段"}
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return &repairHTTPError{status: http.StatusBadRequest, code: videorepair.CodeInvalidRequest, detail: "只允许单个 JSON 对象"}
	}
	return nil
}

type repairHTTPError struct {
	status int
	code   videorepair.Code
	detail string
}

func (e *repairHTTPError) Error() string { return e.detail }

func writeRepairHTTPError(w http.ResponseWriter, err error) {
	var target *repairHTTPError
	if errors.As(err, &target) {
		writeRepairJSON(w, target.status, map[string]any{
			"code": string(target.code), "detail": target.detail, "retryable": false,
		})
		return
	}
	writeRepairError(w, err)
}

func (a *App) videoRepairsRootHandler(w http.ResponseWriter, r *http.Request) {
	if !a.requireRepairManager(w) {
		return
	}
	user, authErr := a.Server.RequireAdmin(r)
	if authErr != nil {
		httpsrv.WriteHTTPError(w, authErr)
		return
	}
	q := r.URL.Query()
	limit := 30
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 100 {
			writeRepairError(w, videorepair.Errorf(videorepair.CodeInvalidRequest, "limit 必须在 1–100 之间"))
			return
		}
		limit = parsed
	}
	body, err := a.VideoRepair.Snapshot(r.Context(), user.Username, strings.TrimSpace(q.Get("batch_id")),
		strings.TrimSpace(q.Get("status")), strings.TrimSpace(q.Get("cursor")), limit)
	if err != nil {
		writeRepairError(w, err)
		return
	}
	writeRepairJSON(w, http.StatusOK, body)
}

func (a *App) videoRepairJobHandler(w http.ResponseWriter, r *http.Request) {
	if !a.requireRepairManager(w) {
		return
	}
	if _, authErr := a.Server.RequireAdmin(r); authErr != nil {
		httpsrv.WriteHTTPError(w, authErr)
		return
	}
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" || len(id) > 64 {
		writeRepairError(w, videorepair.Errorf(videorepair.CodeInvalidRequest, "缺少有效的任务 ID"))
		return
	}
	detail, err := a.VideoRepair.JobDetail(id)
	if err != nil {
		writeRepairError(w, err)
		return
	}
	writeRepairJSON(w, http.StatusOK, detail)
}

func (a *App) videoRepairPreviewHandler(w http.ResponseWriter, r *http.Request) {
	if !a.requireRepairManager(w) {
		return
	}
	user, authErr := a.Server.RequireAdmin(r)
	if authErr != nil {
		httpsrv.WriteHTTPError(w, authErr)
		return
	}
	var req videorepair.PreviewRequest
	if err := readRepairJSON(w, r, &req); err != nil {
		writeRepairHTTPError(w, err)
		return
	}
	body, err := a.VideoRepair.Preview(r.Context(), user.Username, req)
	if err != nil {
		writeRepairError(w, err)
		return
	}
	writeRepairJSON(w, http.StatusOK, body)
}

func (a *App) videoRepairBatchesHandler(w http.ResponseWriter, r *http.Request) {
	if !a.requireRepairManager(w) {
		return
	}
	user, authErr := a.Server.RequireAdmin(r)
	if authErr != nil {
		httpsrv.WriteHTTPError(w, authErr)
		return
	}
	var req videorepair.CreateBatchRequest
	if err := readRepairJSON(w, r, &req); err != nil {
		writeRepairHTTPError(w, err)
		return
	}
	body, err := a.VideoRepair.CreateBatch(r.Context(), user.Username, req)
	if err != nil {
		writeRepairError(w, err)
		return
	}
	writeRepairJSON(w, http.StatusAccepted, body)
}

func (a *App) videoRepairActionsHandler(w http.ResponseWriter, r *http.Request) {
	if !a.requireRepairManager(w) {
		return
	}
	user, authErr := a.Server.RequireAdmin(r)
	if authErr != nil {
		httpsrv.WriteHTTPError(w, authErr)
		return
	}
	var req videorepair.ActionRequest
	if err := readRepairJSON(w, r, &req); err != nil {
		writeRepairHTTPError(w, err)
		return
	}
	body, err := a.VideoRepair.Action(r.Context(), user.Username, req)
	if err != nil {
		writeRepairError(w, err)
		return
	}
	writeRepairJSON(w, http.StatusOK, body)
}

func (a *App) videoRepairSettingsHandler(w http.ResponseWriter, r *http.Request) {
	if !a.requireRepairManager(w) {
		return
	}
	user, authErr := a.Server.RequireAdmin(r)
	if authErr != nil {
		httpsrv.WriteHTTPError(w, authErr)
		return
	}
	var req videorepair.SettingsRequest
	if err := readRepairJSON(w, r, &req); err != nil {
		writeRepairHTTPError(w, err)
		return
	}
	body, err := a.VideoRepair.UpdateSettings(r.Context(), user.Username, req)
	if err != nil {
		writeRepairError(w, err)
		return
	}
	writeRepairJSON(w, http.StatusOK, body)
}

func (a *App) videoRepairClearHandler(w http.ResponseWriter, r *http.Request) {
	if !a.requireRepairManager(w) {
		return
	}
	user, authErr := a.Server.RequireAdmin(r)
	if authErr != nil {
		httpsrv.WriteHTTPError(w, authErr)
		return
	}
	var req videorepair.ClearRequest
	if err := readRepairJSON(w, r, &req); err != nil {
		writeRepairHTTPError(w, err)
		return
	}
	body, err := a.VideoRepair.ClearList(r.Context(), user.Username, req)
	if err != nil {
		writeRepairError(w, err)
		return
	}
	writeRepairJSON(w, http.StatusOK, body)
}
