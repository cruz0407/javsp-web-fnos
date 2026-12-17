package artwork

import (
	"context"
	"net/http"
	"strings"
)

// MediaCatalog is the bound media-server catalog surface the local<->media
// artwork fallbacks need (server._unique_media_movie / _local_cover_for_media).
// Nil keeps the pre-fallback behavior: missing local artwork answers 404 and
// media-* reads answer the media error, exactly like Python with no configured
// media server.
type MediaCatalog interface {
	// Movies mirrors media.catalog_movies(): every bound library film.
	Movies(ctx context.Context) []map[string]any
	// CatalogTask mirrors media.catalog_task(): one media-* film by id.
	CatalogTask(ctx context.Context, taskID string) map[string]any
}

// folderKey mirrors server._folder_key.
func folderKey(value any) string {
	text := strings.ReplaceAll(stringOf(value), "\\", "/")
	return strings.ToLower(strings.TrimRight(text, "/"))
}

// taskFolder mirrors server._task_folder: the output save_dir, else the
// parent of the input path.
func taskFolder(task map[string]any) string {
	if task == nil {
		return ""
	}
	if output := mapValue(mapValue(task, "progress"), "output"); output != nil {
		if folder := folderKey(output["save_dir"]); folder != "" {
			return folder
		}
	}
	source := folderKey(task["input_directory"])
	if idx := strings.LastIndex(source, "/"); idx >= 0 {
		return source[:idx]
	}
	return ""
}

// folderAliases mirrors server._folder_aliases: translate one container path
// into the media server's mounted path through every path mapping, in both
// directions.
func (s *Service) folderAliases(folder string) map[string]bool {
	aliases := map[string]bool{folder: true}
	if folder == "" {
		return aliases
	}
	for _, mapping := range s.pathMappings() {
		remote := folderKey(mapping["source_path"])
		local := folderKey(mapping["target_path"])
		if remote == "" || local == "" {
			continue
		}
		for _, pair := range [][2]string{{remote, local}, {local, remote}} {
			source, target := pair[0], pair[1]
			if folder == source || strings.HasPrefix(folder, source+"/") {
				aliases[target+folder[len(source):]] = true
			}
		}
	}
	return aliases
}

// uniqueMediaMovie mirrors server._unique_media_movie: match one bound media
// movie by folder alias; ambiguous shared folders must not cross images, so a
// dvdid tie-breaker is required when several movies share the folder.
func (s *Service) uniqueMediaMovie(ctx context.Context, task map[string]any) map[string]any {
	if task == nil || s.deps.MediaCatalog == nil {
		return nil
	}
	folder := taskFolder(task)
	if folder == "" {
		return nil
	}
	aliases := s.folderAliases(folder)
	var matches []map[string]any
	for _, movie := range s.deps.MediaCatalog.Movies(ctx) {
		if aliases[taskFolder(movie)] {
			matches = append(matches, movie)
		}
	}
	if len(matches) <= 1 {
		if len(matches) == 1 {
			return matches[0]
		}
		return nil
	}
	identifier := strings.ToLower(strings.TrimSpace(stringOf(mapValue(mapValue(task, "progress"), "metadata")["dvdid"])))
	var exact []map[string]any
	for _, movie := range matches {
		movieID := strings.ToLower(strings.TrimSpace(stringOf(mapValue(mapValue(movie, "progress"), "metadata")["dvdid"])))
		if identifier != "" && movieID == identifier {
			exact = append(exact, movie)
		}
	}
	if len(exact) == 1 {
		return exact[0]
	}
	return nil
}

// mediaCoverForTask mirrors server._media_cover_for_task: the bound media
// server's cover when the local task artwork is missing (index 0 only).
func (s *Service) mediaCoverForTask(ctx context.Context, w http.ResponseWriter, r *http.Request, taskID string, index int, thumbnail bool) bool {
	if index != 0 || s.deps.Media == nil || s.deps.MediaCatalog == nil {
		return false
	}
	task, err := s.getTaskRecord(ctx, taskID, false)
	if err != nil || task == nil {
		return false
	}
	movie := s.uniqueMediaMovie(ctx, task)
	if movie == nil {
		return false
	}
	return s.mediaImageNoLocalFallback(ctx, w, r, stringOf(movie["id"]), "cover", index, thumbnail)
}

// mediaBackdropForTask mirrors server._media_backdrop_for_task: the bound
// media server's wide backdrop when the local fanart is missing.
func (s *Service) mediaBackdropForTask(ctx context.Context, w http.ResponseWriter, r *http.Request, taskID string) bool {
	if s.deps.Media == nil || s.deps.MediaCatalog == nil {
		return false
	}
	task, err := s.getTaskRecord(ctx, taskID, false)
	if err != nil || task == nil {
		return false
	}
	movie := s.uniqueMediaMovie(ctx, task)
	if movie == nil {
		return false
	}
	return s.mediaImageNoLocalFallback(ctx, w, r, stringOf(movie["id"]), "fanart", 0, false)
}

// mediaImageNoLocalFallback is _media_image_response(local_fallback=False):
// any read failure stays a failure (the caller decides the next step).
func (s *Service) mediaImageNoLocalFallback(ctx context.Context, w http.ResponseWriter, r *http.Request, taskID, kind string, index int, thumbnail bool) bool {
	content, mediaType, err := s.deps.Media.Image(ctx, taskID, kind, index, thumbnail)
	if err != nil || content == nil {
		return false
	}
	writeMediaImagePayload(w, r, content, mediaType)
	return true
}

// localCoverForMedia mirrors server._local_cover_for_media: a locally scraped
// cover when the media server has no Primary image (index 0 only).
func (s *Service) localCoverForMedia(ctx context.Context, w http.ResponseWriter, r *http.Request, taskID string, index int, thumbnail bool) bool {
	if index != 0 || s.deps.MediaCatalog == nil || s.deps.Tasks == nil {
		return false
	}
	movie := s.deps.MediaCatalog.CatalogTask(ctx, taskID)
	folder := taskFolder(movie)
	if folder == "" {
		return false
	}
	aliases := s.folderAliases(folder)
	catalog, err := s.deps.Tasks.Catalog(ctx)
	if err != nil || catalog == nil {
		return false
	}
	for _, item := range asList(catalog["items"]) {
		local := asMap(item)
		if local == nil {
			continue
		}
		id := stringOf(local["id"])
		if id == "" || strings.HasPrefix(id, "media-") || !aliases[taskFolder(local)] {
			continue
		}
		path, _ := s.getCoverPath(ctx, id, index, true)
		if path == "" || !fileExists(path) {
			continue
		}
		if err := s.imageResponse(w, r, path, thumbnail, 0); err == nil {
			return true
		}
	}
	return false
}
