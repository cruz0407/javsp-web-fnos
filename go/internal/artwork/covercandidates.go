package artwork

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"javsp-go/internal/httpsrv"
	"javsp-go/internal/imaging"
	"javsp-go/internal/tasks"
)

const (
	coverSearchMaxUpload  = 16 * 1024 * 1024
	coverCandidateMaxList = 12
)

var coverQueryRe = regexp.MustCompile(`(?s)(?:(?m)^|[^0-9])(\d{6}[-_]\d{2,3}|[A-Za-z]{2,10}[-_]\d{2,5})(?:[^0-9]|$)`)

// linkedFilmResolver is the optional TaskRepository surface that resolves an
// auxiliary backfill task's existing film record safely (library_id first,
// then unique video-path/NFO/code match). *tasks.TaskStore implements it.
type linkedFilmResolver interface {
	ResolveLinkedFilm(ctx context.Context, task map[string]any) (*tasks.LinkedFilm, string)
	BackfillTaskLibraryID(ctx context.Context, taskID, filmID string) error
}

// getTaskForAPI mirrors tasks.get_task's artwork-relevant behaviour: record or
// catalog detail, linked backfill artwork fields and filtered cover candidates.
func (s *Service) getTaskForAPI(ctx context.Context, id string) map[string]any {
	task := s.getFilmDetail(ctx, id)
	if task == nil {
		return nil
	}
	if tasks.IsAuxiliaryTaskType(stringOf(task["task_type"])) {
		s.attachLinkedCopyArtwork(ctx, task)
	}
	if pythonTruthy(task["google_cover_candidates"]) {
		task["google_cover_candidates"] = s.availableCoverCandidates(task)
	}
	return task
}

func (s *Service) attachLinkedCopyArtwork(ctx context.Context, task map[string]any) {
	originalLibraryID := trimmed(task["library_id"])
	filmID := originalLibraryID
	var linked map[string]any
	backfilled := false
	if resolver, ok := s.deps.Tasks.(linkedFilmResolver); ok {
		resolved, reason := resolver.ResolveLinkedFilm(ctx, task)
		if resolved == nil || resolved.Record == nil {
			task["linked_film_id"] = originalLibraryID
			task["linked_film_status"] = "missing"
			if reason == "" {
				reason = "关联影片记录已不存在"
			}
			task["linked_film_reason"] = reason
			return
		}
		linked = resolved.Record
		filmID = resolved.ID
		backfilled = resolved.Backfilled
		tasks.ApplyLinkedFilmFields(task, resolved)
		if backfilled && filmID != originalLibraryID {
			if taskID := stringOf(task["id"]); taskID != "" {
				_ = resolver.BackfillTaskLibraryID(ctx, taskID, filmID)
				task["library_id"] = filmID
			}
		}
	} else {
		task["linked_film_id"] = filmID
		if filmID == "" {
			task["linked_film_status"] = "missing"
			task["linked_film_reason"] = "任务未记录关联影片标识"
			return
		}
		linked = s.catalogArtworkRecord(ctx, filmID)
		if linked == nil {
			task["linked_film_status"] = "missing"
			task["linked_film_reason"] = "关联影片记录已不存在"
			return
		}
	}
	task["linked_film_id"] = filmID
	output := map[string]any{}
	if out := mapValue(linked, "image_output"); out != nil {
		for k, v := range out {
			output[k] = v
		}
	}
	if progress := mapValue(linked, "progress"); progress != nil {
		if out := mapValue(progress, "output"); out != nil {
			for k, v := range out {
				output[k] = v
			}
		}
	}
	output = resolvedImageOutput(linked, output)
	var stills []string
	if override := mapValue(linked, "artwork_override"); override != nil {
		if _, has := override["fanart"]; has {
			var paths []string
			for _, p := range stringList(override["fanart"]) {
				if fileExists(p) && !isPlaceholder(p) {
					paths = append(paths, p)
				}
			}
			stills = uniqueStills(paths)
		}
	}
	if stills == nil {
		stills = s.fanartPaths(taskInputDirectory(linked), output, false)
	}
	task["linked_film_status"] = "available"
	task["linked_cover_count"] = len(coverPaths(taskInputDirectory(linked), output))
	task["linked_fanart_count"] = len(stills)
}

func (s *Service) availableCoverCandidates(task map[string]any) []any {
	candidates := asList(task["google_cover_candidates"])
	if len(candidates) == 0 {
		return candidates
	}
	disabled := map[string]bool{}
	if s.deps.DisabledCrawlers != nil {
		disabled = s.deps.DisabledCrawlers()
	}
	out := make([]any, 0, len(candidates))
	for _, item := range candidates {
		m := asMap(item)
		if m == nil {
			continue
		}
		if disabled[stringOf(m["source"])] {
			continue
		}
		out = append(out, item)
	}
	return out
}

func isT66yCandidate(candidate map[string]any) bool {
	return strings.ToLower(strings.TrimSpace(stringOf(candidate["source"]))) == "t66y"
}

func t66yPoster(img *image.NRGBA) *image.NRGBA {
	targetW, targetH := 378, 538
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	sourceW := imaging.PyIntRound(float64(h) * float64(targetW) / float64(targetH))
	if sourceW < 1 {
		sourceW = 1
	}
	if sourceW > w {
		sourceW = w
	}
	left := w - sourceW
	cropped := cropRect(img, left, 0, sourceW, h)
	return imaging.Resize(cropped, targetW, targetH)
}

func writeSelectedCoverBytes(content []byte, candidate map[string]any) ([]byte, error) {
	cfg, _, err := imaging.DecodeConfigBytes(content)
	if err != nil || cfg.Width*cfg.Height > coverMaxPixels {
		return nil, fmt.Errorf("invalid image")
	}
	img, err := imaging.DecodeBytes(content)
	if err != nil {
		return nil, err
	}
	rgb := imaging.ToRGB(imaging.AutoOrient(img, content))
	if isT66yCandidate(candidate) {
		rgb = t66yPoster(rgb)
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, rgb, &jpeg.Options{Quality: 92}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func writeSelectedCoverToPath(content []byte, destination string, candidate map[string]any) error {
	out, err := writeSelectedCoverBytes(content, candidate)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
		return err
	}
	return os.WriteFile(destination, out, 0o644)
}

func looksLikeImageURL(raw string) bool {
	parts, err := urlParts(raw)
	if err != nil {
		return false
	}
	if parts.scheme != "http" && parts.scheme != "https" {
		return false
	}
	return imageExtensions[strings.ToLower(filepath.Ext(parts.path))]
}

func (s *Service) googleCoverDestination(task map[string]any) string {
	if output := mapValue(task, "image_output"); output != nil {
		if poster := trimmed(output["poster_file"]); poster != "" {
			return poster
		}
		if saveDir := trimmed(output["save_dir"]); saveDir != "" {
			return filepath.Join(saveDir, "poster.jpg")
		}
	}
	return s.dataPath("task-covers", stringOf(task["id"])+".jpg")
}

func (s *Service) persistTask(ctx context.Context, task map[string]any) error {
	if s.deps.Tasks == nil {
		return nil
	}
	return s.deps.Tasks.Upsert(ctx, mapToTask(task))
}

func appendTaskLog(task map[string]any, line string) {
	lines := stringList(task["log_tail"])
	lines = append(lines, line)
	if len(lines) > 5000 {
		lines = lines[len(lines)-5000:]
	}
	out := make([]any, len(lines))
	for i, l := range lines {
		out[i] = l
	}
	task["log_tail"] = out
}

// googleCoverCandidates mirrors the GET candidates endpoint payload.
func (s *Service) googleCoverCandidates(ctx context.Context, taskID string) (*httpsrv.OrderedMap, error) {
	task := s.getTaskForAPI(ctx, taskID)
	if task == nil {
		return nil, fail(404, "任务不存在")
	}
	candidates := task["google_cover_candidates"]
	if !pythonTruthy(candidates) {
		candidates = []any{}
	}
	status := trimmedOr(task["google_cover_search_status"], "idle")
	errText := stringOf(task["google_cover_search_error"])
	return httpsrv.NewOrderedMap().
		Set("candidates", candidates).
		Set("status", status).
		Set("error", errText), nil
}

func (s *Service) googleCoverThumbnail(ctx context.Context, taskID, candidateID string) ([]byte, string, error) {
	task := s.getTaskForAPI(ctx, taskID)
	if task == nil {
		return nil, "", nil
	}
	var candidate map[string]any
	for _, item := range asList(task["google_cover_candidates"]) {
		m := asMap(item)
		if m != nil && stringOf(m["id"]) == candidateID {
			candidate = m
			break
		}
	}
	if candidate == nil {
		return nil, "", nil
	}
	url := trimmedOr(candidate["thumbnail_url"], stringOf(candidate["image_url"]))
	if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
		return nil, "", nil
	}
	if len(url) > 4096 {
		return nil, "", nil
	}
	content, contentType, err := s.fetchPublicImage(ctx, url, stringOf(candidate["referer_url"]))
	if err != nil {
		return nil, "", err
	}
	if len(content) == 0 || len(content) > coverSearchMaxUpload {
		return nil, "", fmt.Errorf("候选封面图片无效或过大")
	}
	if _, _, err := imaging.DecodeConfigBytes(content); err != nil {
		return nil, "", fmt.Errorf("候选封面图片无效或过大")
	}
	if isT66yCandidate(candidate) {
		preview, err := writeSelectedCoverBytes(content, candidate)
		if err != nil {
			return nil, "", err
		}
		return preview, "image/jpeg", nil
	}
	mediaType := strings.ToLower(strings.TrimSpace(strings.SplitN(contentType, ";", 2)[0]))
	if !strings.HasPrefix(mediaType, "image/") {
		mediaType = "image/jpeg"
	}
	return content, mediaType, nil
}

func taskCoverQuery(task map[string]any) string {
	metadata := mapValue(mapValue(task, "progress"), "metadata")
	if metadata != nil {
		if dvdid := trimmed(metadata["dvdid"]); dvdid != "" {
			return dvdid
		}
	}
	for _, value := range []any{task["input_directory"], task["file_name"], task["name"]} {
		text := stringOf(value)
		if text == "" {
			continue
		}
		// (?!\d) ... (?!\d) around the identifier
		re := regexp.MustCompile(`(\d{6}[-_]\d{2,3}|[A-Za-z]{2,10}[-_]\d{2,5})`)
		matches := re.FindAllStringIndex(text, -1)
		for _, match := range matches {
			start, end := match[0], match[1]
			if start > 0 && text[start-1] >= '0' && text[start-1] <= '9' {
				continue
			}
			if end < len(text) && text[end] >= '0' && text[end] <= '9' {
				continue
			}
			return strings.ReplaceAll(text[start:end], "_", "-")
		}
	}
	return ""
}

// searchGoogleCover mirrors tasks.search_google_cover's synchronous gate: it
// returns false with the Python 400 detail when the task is missing, already
// searching, or already has a cover.
func (s *Service) searchGoogleCover(ctx context.Context, taskID string) (bool, error) {
	s.coverSearchMu.Lock()
	defer s.coverSearchMu.Unlock()
	task, err := s.getTaskRecord(ctx, taskID, true)
	if err != nil || task == nil {
		return false, nil
	}
	if pythonTruthy(task["google_cover_search_running"]) {
		return false, nil
	}
	if path, _ := s.getCoverPath(ctx, taskID, 0, false); path != "" {
		return false, nil
	}
	task["google_cover_search_running"] = true
	task["google_cover_search_status"] = "queued"
	task["google_cover_search_error"] = ""
	task["google_cover_candidates"] = []any{}
	task["google_cover_search_started_at"] = nowISO()
	if err := s.persistTask(ctx, task); err != nil {
		return false, nil
	}
	s.coverSearches[taskID] = true
	go s.runGoogleCoverSearch(context.Background(), taskID, deepCopyMap(task))
	return true, nil
}

func (s *Service) runGoogleCoverSearch(ctx context.Context, taskID string, task map[string]any) {
	defer func() {
		s.coverSearchMu.Lock()
		delete(s.coverSearches, taskID)
		s.coverSearchMu.Unlock()
	}()
	failWith := func(reason string) {
		appendTaskLog(task, "爬虫搜索封面失败："+reason)
		task["google_cover_search_status"] = "failed"
		task["google_cover_search_error"] = "已配置爬虫未返回可下载封面，请查看任务日志"
		task["google_cover_search_running"] = false
		_ = s.persistTask(ctx, task)
	}
	query := taskCoverQuery(task)
	if query == "" {
		failWith("未能从任务中识别影片番号")
		return
	}
	task["google_cover_search_status"] = "running"
	task["google_cover_search_error"] = ""
	appendTaskLog(task, "正在使用可用爬虫搜索封面："+query)
	_ = s.persistTask(ctx, task)
	if s.deps.Search == nil {
		failWith("未配置爬虫封面搜索运行器")
		return
	}
	results, err := s.deps.Search.SearchCover(ctx, task, query)
	if err != nil {
		failWith(err.Error())
		return
	}
	var candidates []any
	seen := map[string]bool{}
	for _, item := range results {
		rawURL := trimmed(item["image_url"])
		if !looksLikeImageURL(rawURL) || len(rawURL) > 4096 || seen[rawURL] {
			continue
		}
		seen[rawURL] = true
		if len(candidates) >= coverCandidateMaxList {
			break
		}
		title := stringOf(item["title"])
		if runes := []rune(title); len(runes) > 160 {
			title = string(runes[:160])
		}
		source := trimmedOr(item["source"], "爬虫")
		candidates = append(candidates, map[string]any{
			"image_url":     rawURL,
			"thumbnail_url": rawURL,
			"referer_url":   stringOf(item["referer_url"]),
			"source":        source,
			"title":         title,
		})
	}
	if len(candidates) == 0 {
		failWith("已配置爬虫未返回可下载封面")
		return
	}
	withID := make([]any, len(candidates))
	for i, item := range candidates {
		m := asMap(item)
		out := map[string]any{"id": fmt.Sprintf("image-%d", i+1)}
		for k, v := range m {
			out[k] = v
		}
		withID[i] = out
	}
	task["google_cover_candidates"] = withID
	task["google_cover_search_status"] = "succeeded"
	task["google_cover_search_running"] = false
	_ = s.persistTask(ctx, task)
}

func (s *Service) selectGoogleCover(ctx context.Context, taskID, candidateID string) (bool, error) {
	s.coverSearchMu.Lock()
	task, err := s.getTaskRecord(ctx, taskID, true)
	if err != nil || task == nil || pythonTruthy(task["google_cover_search_running"]) {
		s.coverSearchMu.Unlock()
		return false, nil
	}
	if path, _ := s.getCoverPath(ctx, taskID, 0, false); path != "" {
		s.coverSearchMu.Unlock()
		return false, nil
	}
	var candidate map[string]any
	for _, item := range s.availableCoverCandidates(task) {
		m := asMap(item)
		if m != nil && stringOf(m["id"]) == candidateID {
			candidate = m
			break
		}
	}
	url := ""
	referer := ""
	if candidate != nil {
		url = stringOf(candidate["image_url"])
		referer = stringOf(candidate["referer_url"])
	}
	if (!strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://")) || len(url) > 4096 {
		s.coverSearchMu.Unlock()
		return false, nil
	}
	task["google_cover_search_running"] = true
	task["google_cover_search_status"] = "downloading"
	_ = s.persistTask(ctx, task)
	s.coverSearchMu.Unlock()
	snapshot := deepCopyMap(task)
	go s.runGoogleCoverDownload(taskID, candidateID, snapshot, candidate, url, referer)
	return true, nil
}

func (s *Service) runGoogleCoverDownload(taskID, candidateID string, snapshot, candidate map[string]any, url, referer string) {
	defer func() {
		s.coverSearchMu.Lock()
		delete(s.coverSearches, taskID)
		s.coverSearchMu.Unlock()
	}()
	destination := s.googleCoverDestination(snapshot)
	content, _, fetchErr := s.fetchPublicImage(context.Background(), url, referer)
	if fetchErr == nil {
		if _, _, derr := imaging.DecodeConfigBytes(content); derr != nil {
			fetchErr = fmt.Errorf("invalid image")
		}
	}
	if fetchErr == nil {
		fetchErr = writeSelectedCoverToPath(content, destination, candidate)
	}
	if fetchErr != nil {
		snapshot["google_cover_search_status"] = "failed"
		snapshot["google_cover_search_error"] = "图片下载失败：" + fetchErr.Error()
	} else {
		output := nestedMap(snapshot, "image_output", true)
		output["poster_file"] = destination
		if trimmed(output["save_dir"]) == "" {
			output["save_dir"] = filepath.Dir(destination)
		}
		appendTaskLog(snapshot, "爬虫封面下载成功："+destination)
		snapshot["google_cover_search_status"] = "selected"
		snapshot["google_cover_selected_id"] = candidateID
		snapshot["google_cover_candidates"] = []any{}
		snapshot["artwork_version"] = nowISO()
	}
	snapshot["google_cover_search_running"] = false
	_ = s.persistTask(context.Background(), snapshot)
}

// saveUploadedCover mirrors tasks.save_uploaded_cover.
func (s *Service) saveUploadedCover(ctx context.Context, taskID string, content []byte) bool {
	if len(content) == 0 || len(content) > coverSearchMaxUpload {
		return false
	}
	s.coverSearchMu.Lock()
	defer s.coverSearchMu.Unlock()
	task, err := s.getTaskRecord(ctx, taskID, true)
	if err != nil || task == nil {
		return false
	}
	if pythonTruthy(task["google_cover_search_running"]) {
		return false
	}
	if path, _ := s.getCoverPath(ctx, taskID, 0, false); path != "" {
		return false
	}
	destination := s.googleCoverDestination(task)
	if _, _, derr := imaging.DecodeConfigBytes(content); derr != nil {
		return false
	}
	if err := writeSelectedCoverToPath(content, destination, nil); err != nil {
		return false
	}
	output := nestedMap(task, "image_output", true)
	output["poster_file"] = destination
	if trimmed(output["save_dir"]) == "" {
		output["save_dir"] = filepath.Dir(destination)
	}
	task["google_cover_search_running"] = false
	task["google_cover_search_status"] = "selected"
	task["google_cover_candidates"] = []any{}
	task["artwork_version"] = nowISO()
	appendTaskLog(task, "本机浏览器选择的封面已保存："+destination)
	return s.persistTask(ctx, task) == nil
}

// editTaskArtwork mirrors tasks.edit_task_artwork.
func (s *Service) editTaskArtwork(ctx context.Context, taskID, kind string, index int, content []byte, deleteMode bool) error {
	if (kind != "cover" && kind != "fanart") || index < -1 || (deleteMode && index < 0) {
		return fail(400, "图片位置无效")
	}
	s.taskMu.Lock()
	defer s.taskMu.Unlock()
	task, err := s.getTaskRecord(ctx, taskID, true)
	if err != nil || task == nil {
		return fail(400, "任务不存在或仍在运行中")
	}
	status := stringOf(task["status"])
	if status == "queued" || status == "running" || pythonTruthy(task["image_retry_running"]) {
		return fail(400, "任务不存在或仍在运行中")
	}
	getPath := func(ctx context.Context, id string, number int) (string, error) {
		return s.getCoverPath(ctx, id, number, false)
	}
	if kind == "fanart" {
		getPath = s.getFanartPath
	}
	var paths []string
	for number := 0; number < 1000; number++ {
		path, _ := getPath(ctx, taskID, number)
		if path == "" {
			break
		}
		paths = append(paths, path)
	}
	if index >= len(paths) {
		return fail(400, "图片不存在，请刷新后重试")
	}
	if deleteMode {
		path := paths[index]
		paths = append(paths[:index], paths[index+1:]...)
		backupDir := filepath.Join(filepath.Dir(path), ".javsp-artwork-backup")
		_ = os.MkdirAll(backupDir, 0o755)
		_ = copyFile2(path, filepath.Join(backupDir, randomHex(16)+filepath.Ext(path)))
		if err := os.Remove(path); err != nil {
			return err
		}
	} else {
		if len(content) == 0 || len(content) > coverSearchMaxUpload {
			return fail(400, "图片为空或超过 16 MB")
		}
		if _, _, derr := imaging.DecodeConfigBytes(content); derr != nil {
			return fmt.Errorf("invalid image")
		}
		folder := metadataFolder(task)
		var destination string
		if index >= 0 {
			destination = paths[index]
			backupDir := filepath.Join(filepath.Dir(destination), ".javsp-artwork-backup")
			_ = os.MkdirAll(backupDir, 0o755)
			_ = copyFile2(destination, filepath.Join(backupDir, randomHex(16)+filepath.Ext(destination)))
			ext := strings.ToLower(filepath.Ext(destination))
			if ext != ".jpg" && ext != ".jpeg" {
				old := destination
				destination = strings.TrimSuffix(old, filepath.Ext(old)) + "-edited-" + randomHex(4) + ".jpg"
				paths[index] = destination
			}
		} else if kind == "cover" {
			destination = filepath.Join(folder, "poster-"+randomHex(4)+".jpg")
			paths = append(paths, destination)
		} else {
			destination = filepath.Join(folder, "extrafanart", "manual-"+randomHex(16)+".jpg")
			paths = append(paths, destination)
		}
		if err := writeSelectedCoverToPath(content, destination, nil); err != nil {
			return err
		}
	}
	override := nestedMap(task, "artwork_override", true)
	list := make([]any, len(paths))
	for i, p := range paths {
		list[i] = p
	}
	override[kind] = list
	if kind == "fanart" {
		task["fanart_count"] = len(paths)
	} else {
		task["cover_count"] = len(paths)
	}
	task["artwork_version"] = nowISO()
	if err := s.persistTask(ctx, task); err != nil {
		return err
	}
	s.touchArtworkVersion(ctx, taskID, task)
	return nil
}

func uploadFileContent(r *http.Request, field string, limit int64) ([]byte, error) {
	if err := r.ParseMultipartForm(limit + 1); err != nil {
		return nil, fail(422, "请求参数无效："+field)
	}
	file, _, err := r.FormFile(field)
	if err != nil {
		return nil, fail(422, "请求参数无效："+field)
	}
	defer file.Close()
	content, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, fail(422, "请求参数无效："+field)
	}
	return content, nil
}
