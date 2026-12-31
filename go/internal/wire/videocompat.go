package wire

import (
	"context"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"javsp-go/internal/httpsrv"
	"javsp-go/internal/videocompat"
)

// videoCompatHandler serves GET /api/library/video-compatibility.
//
// The read path is cache-only: Snapshot never touches the filesystem. When the
// catalog revision moves (or on the first request after startup) a background
// incremental scan is started so the page stays responsive.
func (a *App) videoCompatHandler(w http.ResponseWriter, r *http.Request) {
	if a.VideoCompat == nil {
		httpsrv.WriteHTTPError(w, httpsrv.ErrHTTP(http.StatusServiceUnavailable, "播放兼容性检测服务尚未就绪"))
		return
	}
	user, authErr := a.Server.CurrentUser(r)
	if authErr != nil {
		httpsrv.WriteHTTPError(w, authErr)
		return
	}
	admin := user.Role == "admin"
	filmID := strings.TrimSpace(r.URL.Query().Get("film_id"))
	a.VideoCompat.EnsureScan(a.videoCompatSource(), false)
	snapshot := a.VideoCompat.Snapshot(admin, filmID)
	httpsrv.WriteJSON(w, http.StatusOK, snapshot)
}

// videoCompatRescanHandler serves POST /api/library/video-compatibility/rescan.
// Admin only (declared in the route table); body {force:false} asks for an
// incremental stat revalidation instead of re-reading every file.
func (a *App) videoCompatRescanHandler(w http.ResponseWriter, r *http.Request) {
	if a.VideoCompat == nil {
		httpsrv.WriteHTTPError(w, httpsrv.ErrHTTP(http.StatusServiceUnavailable, "播放兼容性检测服务尚未就绪"))
		return
	}
	force := true
	if body, err := decodeBodyMap(r); err == nil {
		if value, ok := body["force"].(bool); ok {
			force = value
		}
	}
	started := a.VideoCompat.EnsureScan(a.videoCompatSource(), force)
	status := a.VideoCompat.ScanStatus()
	httpsrv.WriteJSON(w, http.StatusAccepted, map[string]any{
		"started": started,
		"scan":    status,
	})
}

func (a *App) videoCompatSource() videocompat.Source {
	return videocompat.Source{
		Revision: a.videoCompatRevision,
		Targets:  a.videoCompatTargets,
	}
}

// videoCompatRevision is a cheap catalog signature: the durable local library
// revision plus the media-server cache revision. Neither touches the network.
func (a *App) videoCompatRevision() string {
	local := "0"
	if a.Tasks != nil {
		ctx, cancel := readCtx()
		if _, rev, err := a.Tasks.CatalogRevision(ctx); err == nil {
			local = strconv.Itoa(rev)
		}
		cancel()
	}
	media := "0"
	if a.MediaServers != nil {
		media = a.MediaServers.MediaRevision()
	}
	return local + ":" + media
}

// videoCompatTargets collects only videos JavSP already indexed or linked:
// library_films records (organized files, falling back to input files) and
// bound media-server movie paths. It never walks arbitrary directories.
func (a *App) videoCompatTargets(ctx context.Context) ([]videocompat.Target, error) {
	sources := &librarySources{app: a}
	targets := make([]videocompat.Target, 0)
	seen := map[string]int{}

	add := func(path string, filmIDs []string, title, dvdid string) {
		path = strings.TrimSpace(path)
		if path == "" || !isVideoPath(path) {
			return
		}
		key := filepath.Clean(path)
		if index, ok := seen[key]; ok {
			existing := &targets[index]
			for _, id := range filmIDs {
				if id != "" && !containsString(existing.FilmIDs, id) {
					existing.FilmIDs = append(existing.FilmIDs, id)
				}
			}
			if existing.Title == "" {
				existing.Title = title
			}
			if existing.DVDID == "" {
				existing.DVDID = dvdid
			}
			return
		}
		seen[key] = len(targets)
		targets = append(targets, videocompat.Target{
			Path: key, FilmIDs: filmIDs, Title: title, DVDID: dvdid,
		})
	}

	items, err := sources.Catalog()
	if err != nil {
		return nil, err
	}
	for _, item := range items {
		plain := plainItem(item)
		ids := videoCompatFilmIDs(plain)
		if len(ids) == 0 {
			continue
		}
		title, dvdid := videoCompatLabels(plain)
		paths := stringValues(plain["_video_paths"])
		for _, path := range paths {
			add(path, ids, title, dvdid)
		}
	}

	if a.MediaServers != nil {
		items, _ := sources.MediaCatalog()
		for _, item := range items {
			plain := plainItem(item)
			ids := videoCompatFilmIDs(plain)
			if len(ids) == 0 {
				continue
			}
			title, dvdid := videoCompatLabels(plain)
			add(plainString(plain["input_directory"]), ids, title, dvdid)
		}
	}
	return targets, nil
}

func videoCompatFilmIDs(item map[string]any) []string {
	ids := make([]string, 0, 2)
	addID := func(value string) {
		value = strings.TrimSpace(value)
		if value != "" && !containsString(ids, value) {
			ids = append(ids, value)
		}
	}
	addID(plainString(item["id"]))
	for _, id := range stringValues(item["task_ids"]) {
		addID(id)
	}
	return ids
}

func videoCompatLabels(item map[string]any) (title, dvdid string) {
	title = strings.TrimSpace(plainString(item["title"]))
	if title == "" {
		title = strings.TrimSpace(plainString(item["name"]))
	}
	if progress, ok := item["progress"].(map[string]any); ok {
		if metadata, ok := progress["metadata"].(map[string]any); ok {
			if title == "" {
				title = strings.TrimSpace(plainString(metadata["title"]))
			}
			dvdid = strings.TrimSpace(plainString(metadata["dvdid"]))
		}
	}
	if dvdid == "" {
		dvdid = strings.TrimSpace(plainString(item["dvdid"]))
	}
	return title, dvdid
}

func stringValues(value any) []string {
	switch typed := value.(type) {
	case []string:
		return append([]string(nil), typed...)
	case []any:
		out := make([]string, 0, len(typed))
		for _, entry := range typed {
			if text, ok := entry.(string); ok && strings.TrimSpace(text) != "" {
				out = append(out, text)
			}
		}
		return out
	case string:
		if strings.TrimSpace(typed) != "" {
			return []string{typed}
		}
	}
	return nil
}

func isVideoPath(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".mp4", ".m4v", ".mov", ".mkv", ".avi", ".wmv", ".flv", ".webm", ".ts", ".m2ts", ".mpg", ".mpeg":
		return true
	}
	return false
}
