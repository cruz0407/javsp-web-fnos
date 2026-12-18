package artwork

import (
	"context"
	"net/url"
	"os"
	"path"
	"regexp"
	"strings"

	"javsp-go/internal/fnos"
	"javsp-go/internal/httpsrv"
)

var (
	fnosGUIDRe   = regexp.MustCompile(`^[0-9a-fA-F]{32}$|^[0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)
	fnosHostRe   = regexp.MustCompile(`^(?:[A-Za-z0-9.-]+|\[[0-9A-Fa-f:.]+\])(?::[0-9]+)?$`)
	windowsAbsRe = regexp.MustCompile(`^[A-Za-z]:/`)
)

func fnosHostPath(value any, pathMap map[string]string) string {
	text := strings.ReplaceAll(stringOf(value), "\\", "/")
	if text == "" || !(strings.HasPrefix(text, "/") || windowsAbsRe.MatchString(text)) {
		return ""
	}
	cleaned := path.Clean(text)
	return path.Clean(fnos.ToHostPath(cleaned, pathMap))
}

func fnosPlayablePaths(task map[string]any, pathMap map[string]string) (map[string]bool, map[string]bool) {
	progress := mapValue(task, "progress")
	output := map[string]any{}
	if progress != nil {
		if out := mapValue(progress, "output"); out != nil {
			output = out
		}
	}
	organized := []string{}
	if organizer := mapValue(task, "file_organizer"); organizer != nil {
		organized = stringList(organizer["organized_files"])
	}
	inputs := stringList(task["input_files"])
	source := strings.TrimRight(strings.ReplaceAll(stringOf(task["input_directory"]), "\\", "/"), "/")
	mapFiles := func(files []string) map[string]bool {
		out := map[string]bool{}
		for _, file := range files {
			if host := fnosHostPath(file, pathMap); host != "" {
				out[host] = true
			}
		}
		return out
	}
	if len(organized) > 0 {
		paths := mapFiles(organized)
		folders := map[string]bool{}
		for p := range paths {
			folders[path.Dir(p)] = true
		}
		return paths, folders
	}
	isVideo := videoExtensions[strings.ToLower(path.Ext(source))]
	inputList := inputs
	if len(inputList) == 0 && isVideo && source != "" {
		inputList = []string{source}
	}
	paths := mapFiles(inputList)
	if folder := fnosHostPath(output["save_dir"], pathMap); folder != "" {
		filtered := map[string]bool{}
		for p := range paths {
			if path.Dir(p) == folder {
				filtered[p] = true
			}
		}
		return filtered, map[string]bool{folder: true}
	}
	if len(paths) > 0 {
		folders := map[string]bool{}
		for p := range paths {
			folders[path.Dir(p)] = true
		}
		return paths, folders
	}
	if !isVideo {
		if folder := fnosHostPath(source, pathMap); folder != "" {
			return paths, map[string]bool{folder: true}
		}
	}
	return paths, map[string]bool{}
}

func fnosUniqueMatch(rows []map[string]any) (map[string]any, error) {
	if len(rows) == 0 {
		return nil, nil
	}
	if len(rows) > 1 {
		return nil, &fnosPlaybackError{Message: "飞牛影视找到多个匹配条目，无法确定播放入口。"}
	}
	guid := stringOf(rows[0]["guid"])
	if !fnosGUIDRe.MatchString(guid) {
		return nil, &fnosPlaybackError{Message: "飞牛影视匹配条目缺少有效的播放标识。"}
	}
	return rows[0], nil
}

type fnosPlaybackError struct{ Message string }

func (e *fnosPlaybackError) Error() string { return e.Message }

func fnosFindGUID(db *fnos.TrimDB, paths, folders map[string]bool, metadata map[string]any) (map[string]any, error) {
	playable := "SELECT guid, path, title FROM item WHERE type IN ('Movie', 'Episode')"
	if len(paths) > 0 {
		list := sortedKeys(paths)
		args := make([]any, len(list))
		for i, p := range list {
			args[i] = p
		}
		rows, err := db.QueryMaps(playable+" AND path IN ("+questionMarks(len(list))+") LIMIT 2", args...)
		if err != nil {
			return nil, err
		}
		match, err := fnosUniqueMatch(rows)
		if err != nil {
			return nil, err
		}
		if match != nil {
			return match, nil
		}
	}
	identifier := trimmed(metadata["dvdid"])
	var code *regexp.Regexp
	if identifier != "" {
		parts := regexp.MustCompile(`[-_ ]+`).Split(identifier, -1)
		if len(parts) > 0 {
			escaped := make([]string, len(parts))
			for i, part := range parts {
				escaped[i] = regexp.QuoteMeta(part)
			}
			code = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])` + strings.Join(escaped, `[-_ ]?`) + `(?:$|[^a-z0-9])`)
		}
	}
	title := strings.ToLower(strings.Join(strings.Fields(stringOf(metadata["title"])), " "))
	if code == nil && title == "" {
		return nil, nil
	}
	var matched []map[string]any
	for _, folder := range sortedKeys(folders) {
		prefix := strings.TrimRight(folder, "/") + "/"
		upper := prefix[:len(prefix)-1] + "0"
		rows, err := db.QueryMaps(playable+" AND path >= ? AND path < ?", prefix, upper)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			rowPath := stringOf(row["path"])
			parent, filename := path.Split(rowPath)
			parent = strings.TrimRight(parent, "/")
			if parent != folder || filename == "" {
				continue
			}
			itemTitle := stringOf(row["title"])
			titleMatch := title != "" && strings.ToLower(strings.Join(strings.Fields(itemTitle), " ")) == title
			codeMatch := code != nil && (code.MatchString(strings.TrimSuffix(filename, path.Ext(filename))) || code.MatchString(itemTitle))
			if titleMatch || codeMatch {
				matched = append(matched, row)
			}
		}
	}
	return fnosUniqueMatch(matched)
}

func sortedKeys(values map[string]bool) []string {
	out := make([]string, 0, len(values))
	for key := range values {
		out = append(out, key)
	}
	sortStrings(out)
	return out
}

func questionMarks(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.Repeat("?,", n-1) + "?"
}

func fnosWebOrigin(requestHost string) (string, error) {
	configured := strings.TrimSpace(os.Getenv("JAVSP_FNOS_WEB_URL"))
	value := configured
	if value == "" {
		value = "http://" + requestHost
	}
	parsed, err := url.Parse(value)
	if err != nil {
		return "", &fnosPlaybackError{Message: "请检查 JAVSP_FNOS_WEB_URL 或请求的 Host，飞牛影视需要有效的 HTTP(S) 地址。"}
	}
	validScheme := parsed.Scheme == "http" || parsed.Scheme == "https"
	validPath := parsed.Path == "" || parsed.Path == "/"
	validNoSpace := !strings.ContainsAny(value, " \t\r\n?#")
	validHost := fnosHostRe.MatchString(parsed.Host) && validNoSpace
	port := parsed.Port()
	validPort := port != "0"
	if !(validScheme && validPath && validNoSpace && validHost && validPort) {
		return "", &fnosPlaybackError{Message: "请检查 JAVSP_FNOS_WEB_URL 或请求的 Host，飞牛影视需要有效的 HTTP(S) 地址。"}
	}
	if configured != "" {
		return parsed.Scheme + "://" + parsed.Host, nil
	}
	host := parsed.Hostname()
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return "http://" + host + ":5666", nil
}

// fnosPlaybackLink mirrors fnos_bridge.playback.playback_link.
func (s *Service) fnosPlaybackLink(item map[string]any, requestHost string) (*httpsrv.OrderedMap, error) {
	settings := fnos.LoadSettings()
	paths, folders := fnosPlayablePaths(item, settings.PathMap)
	if len(paths) == 0 && len(folders) == 0 {
		return nil, &fnosPlaybackError{Message: "缺少可用于查找飞牛影视的影片路径。"}
	}
	if !fileExists(settings.TrimDB) {
		return nil, &fnosPlaybackError{Message: "飞牛影视数据库不存在：" + settings.TrimDB + "。请确认容器已将 /usr/local/apps/@appdata/trim.media/database 挂载到 /trim/db。"}
	}
	metadata := mapValue(mapValue(item, "progress"), "metadata")
	if metadata == nil {
		metadata = map[string]any{}
	}
	db, err := fnos.OpenTrimDB(fnos.TrimDBConfig{Path: settings.TrimDB, ImgRoot: settings.TrimImgDir, PathMap: settings.PathMap, ReadOnly: true})
	if err != nil {
		return nil, &fnosPlaybackError{Message: "无法读取飞牛影视数据库，请检查飞牛同步设置和数据库挂载。"}
	}
	defer db.Close()
	match, err := fnosFindGUID(db, paths, folders, metadata)
	if err != nil {
		if _, ok := err.(*fnosPlaybackError); ok {
			return nil, err
		}
		return nil, &fnosPlaybackError{Message: "无法读取飞牛影视数据库，请检查飞牛同步设置和数据库挂载。"}
	}
	if match == nil {
		return nil, &fnosPlaybackError{Message: "未在飞牛影视中找到对应影片，请检查路径映射及扫描状态。"}
	}
	origin, err := fnosWebOrigin(requestHost)
	if err != nil {
		return nil, err
	}
	link := httpsrv.NewOrderedMap().
		Set("name", "飞牛影视").
		Set("url", origin+"/v/video/"+stringOf(match["guid"]))
	if title := strings.Join(strings.Fields(stringOf(match["title"])), " "); title != "" {
		link.Set("item", title)
	}
	return link, nil
}

// playlistLinks mirrors GET /api/tasks/{id}/playback.
func (s *Service) playbackLinks(ctx context.Context, taskID, requestHost string) (*httpsrv.OrderedMap, error) {
	item := s.getFilmDetail(ctx, taskID)
	if item == nil {
		return nil, fail(404, "任务不存在")
	}
	var links []any
	if s.deps.Playback != nil {
		value, err := s.deps.Playback.PlaybackLinks(ctx, item)
		if err != nil {
			return nil, fail(400, "媒体库读取失败："+err.Error())
		}
		links = value
	}
	if len(links) == 0 {
		link, err := s.fnosPlaybackLink(item, requestHost)
		if err != nil {
			return nil, fail(404, "未在绑定媒体库中找到影片。"+err.Error())
		}
		links = []any{link}
	}
	if links == nil {
		links = []any{}
	}
	return httpsrv.NewOrderedMap().Set("links", links), nil
}

func (s *Service) playbackSessions(ctx context.Context, taskID string) (*httpsrv.OrderedMap, error) {
	item := s.getFilmDetail(ctx, taskID)
	if item == nil {
		return nil, fail(404, "任务不存在")
	}
	var sessions []any
	if s.deps.Playback != nil {
		value, err := s.deps.Playback.Sessions(ctx, item)
		if err != nil {
			return nil, fail(400, "媒体库会话读取失败："+err.Error())
		}
		sessions = value
	}
	if sessions == nil {
		sessions = []any{}
	}
	return httpsrv.NewOrderedMap().Set("sessions", sessions), nil
}

func (s *Service) playbackSeek(ctx context.Context, taskID, serverID, sessionID string, seconds int) (*httpsrv.OrderedMap, error) {
	item := s.getFilmDetail(ctx, taskID)
	if item == nil {
		return nil, fail(404, "任务不存在")
	}
	if s.deps.Playback == nil {
		return nil, fail(400, "媒体库跳转失败：媒体库影片匹配不唯一")
	}
	if err := s.deps.Playback.Seek(ctx, item, serverID, sessionID, seconds); err != nil {
		return nil, fail(400, "媒体库跳转失败："+err.Error())
	}
	return httpsrv.NewOrderedMap().Set("ok", true).Set("seconds", seconds), nil
}
