package mediaservers

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/httpsrv"
)

type playbackEntry struct {
	libraryName  string
	itemID       string
	serverInfoID string
}

type playbackCacheValue struct {
	expires time.Time
	entries []playbackEntry
}

type serverInfoCacheValue struct {
	expires time.Time
	id      string
}

type playbackTarget struct {
	name         string
	url          string
	server       Server
	serverID     string
	itemID       string
	serverInfoID string
	libraryName  string
}

func cloneEntries(entries []playbackEntry) []playbackEntry {
	out := make([]playbackEntry, len(entries))
	copy(out, entries)
	return out
}

// pythonRegexEscape mirrors re.escape for the ASCII punctuation that matters
// here (alnum and '_' stay literal, everything else gets a backslash).
func pythonRegexEscape(value string) string {
	var builder strings.Builder
	for _, r := range value {
		if r < 128 && !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_') {
			builder.WriteByte('\\')
		}
		builder.WriteRune(r)
	}
	return builder.String()
}

// tokenSearch mirrors:
//
//	re.compile(r"(?<![a-z0-9])" + re.escape(identifier).replace(r"\-", r"[-_ ]?") + r"(?![a-z0-9])", re.I).search(text)
func tokenSearch(text, identifier string) bool {
	if identifier == "" {
		return false
	}
	escaped := pythonRegexEscape(identifier)
	escaped = strings.ReplaceAll(escaped, `\-`, `[-_ ]?`)
	pattern, err := regexp.Compile("(?i)" + escaped)
	if err != nil {
		return false
	}
	for _, loc := range pattern.FindAllStringIndex(text, -1) {
		start, end := loc[0], loc[1]
		if start > 0 && isASCIIAlnum(text[start-1]) {
			continue
		}
		if end < len(text) && isASCIIAlnum(text[end]) {
			continue
		}
		return true
	}
	return false
}

// pythonQuote mirrors urllib.parse.quote(value, safe="").
func pythonQuote(value string) string {
	const unreserved = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_.-~"
	var builder strings.Builder
	for i := 0; i < len(value); i++ {
		b := value[i]
		if strings.IndexByte(unreserved, b) >= 0 {
			builder.WriteByte(b)
			continue
		}
		builder.WriteByte('%')
		const hexDigits = "0123456789ABCDEF"
		builder.WriteByte(hexDigits[b>>4])
		builder.WriteByte(hexDigits[b&0x0f])
	}
	return builder.String()
}

// serverIdentity mirrors media._server_identity.
func (s *Service) serverIdentity(ctx context.Context, server Server) (string, error) {
	key := serverKey(server)
	s.mu.Lock()
	if cached, ok := s.serverInfoCache[key]; ok && cached.expires.After(s.now()) {
		id := cached.id
		s.mu.Unlock()
		return id, nil
	}
	s.mu.Unlock()
	data, _, err := s.client.Do(ctx, server, http.MethodGet, "/System/Info", nil, itemsTimeout, nil, "")
	if err != nil {
		return "", err
	}
	parsed, err := decodeJSON(data)
	if err != nil {
		return "", err
	}
	root, ok := parsed.(map[string]any)
	if !ok {
		return "", errors.New("invalid server info")
	}
	value := strOrEmpty(root["Id"])
	s.mu.Lock()
	s.serverInfoCache[key] = serverInfoCacheValue{expires: s.now().Add(serverInfoSeconds), id: value}
	s.mu.Unlock()
	return value, nil
}

// playbackEntries mirrors media._playback_entries.
func (s *Service) playbackEntries(ctx context.Context, server Server, paths []string, identifier string, reference map[string]any) ([]playbackEntry, error) {
	key := pyjson.DumpString([]any{serverKey(server), paths, identifier, strOrEmpty(reference["item_id"])})
	s.mu.Lock()
	if cached, ok := s.playbackCache[key]; ok && cached.expires.After(s.now()) {
		entries := cloneEntries(cached.entries)
		s.mu.Unlock()
		return entries, nil
	}
	s.mu.Unlock()

	selected := map[string]bool{}
	for _, id := range server.Libraries {
		selected[id] = true
	}
	libraries, err := s.serverLibraries(ctx, server)
	if err != nil {
		return nil, err
	}
	hasReference := len(reference) > 0
	matched := make([]MediaLibrary, 0)
	if hasReference {
		refLibrary := strOrEmpty(reference["library_id"])
		for _, library := range libraries {
			if library.ID == refLibrary && (len(selected) == 0 || selected[library.ID]) {
				matched = append(matched, library)
			}
		}
	} else {
		for _, library := range libraries {
			if len(selected) > 0 && !selected[library.ID] {
				continue
			}
			hit := false
			for _, path := range paths {
				for _, root := range library.Locations {
					if root == "" {
						continue
					}
					normalizedRoot := normalizePath(root)
					if path == normalizedRoot || strings.HasPrefix(path, normalizedRoot+"/") {
						hit = true
						break
					}
				}
				if hit {
					break
				}
			}
			if hit {
				matched = append(matched, library)
			}
		}
		if len(matched) == 0 && identifier != "" {
			for _, library := range libraries {
				if len(selected) == 0 || selected[library.ID] {
					matched = append(matched, library)
				}
			}
		}
	}

	entries := make([]playbackEntry, 0)
	identity := ""
	for _, library := range matched {
		itemID := strOrEmpty(reference["item_id"])
		if itemID == "" {
			params := []QueryPair{
				{Key: "ParentId", Value: library.ID},
				{Key: "Recursive", Value: "true"},
				{Key: "IncludeItemTypes", Value: "Movie"},
				{Key: "SearchTerm", Value: identifier},
				{Key: "Fields", Value: "Path,ProviderIds"},
				{Key: "Limit", Value: "100"},
			}
			data, _, err := s.client.Do(ctx, server, http.MethodGet, "/Items", params, itemsTimeout, nil, "")
			if err != nil {
				return nil, err
			}
			parsed, err := decodeJSON(data)
			if err != nil {
				return nil, err
			}
			root, ok := parsed.(map[string]any)
			if !ok {
				return nil, errors.New("invalid items payload")
			}
			items := jsonList(root["Items"])
			exact := make([]map[string]any, 0)
			for _, entry := range items {
				item, ok := entry.(map[string]any)
				if !ok {
					continue
				}
				folder := pathFolder(normalizePath(strOrEmpty(item["Path"])))
				if containsString(paths, folder) {
					exact = append(exact, item)
				}
			}
			if len(exact) == 0 && identifier != "" {
				for _, entry := range items {
					item, ok := entry.(map[string]any)
					if !ok {
						continue
					}
					text := strOrEmpty(item["Path"]) + " " + strOrEmpty(item["Name"])
					if tokenSearch(text, identifier) {
						exact = append(exact, item)
					}
				}
			}
			if len(exact) != 1 || !pyjson.Truthy(exact[0]["Id"]) {
				continue
			}
			itemID = strOrEmpty(exact[0]["Id"])
		}
		if identity == "" {
			value, err := s.serverIdentity(ctx, server)
			if err != nil {
				return nil, err
			}
			identity = value
		}
		entries = append(entries, playbackEntry{libraryName: library.Name, itemID: itemID, serverInfoID: identity})
	}

	ttl := playbackMissTTL
	if len(entries) > 0 {
		ttl = playbackCacheTTL
	}
	s.mu.Lock()
	if len(s.playbackCache) >= playbackCacheCap && len(s.playbackOrder) > 0 {
		oldest := s.playbackOrder[0]
		s.playbackOrder = s.playbackOrder[1:]
		delete(s.playbackCache, oldest)
	}
	if _, exists := s.playbackCache[key]; !exists {
		s.playbackOrder = append(s.playbackOrder, key)
	}
	s.playbackCache[key] = playbackCacheValue{expires: s.now().Add(ttl), entries: cloneEntries(entries)}
	s.mu.Unlock()
	return entries, nil
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

// playbackTargets mirrors the first half of media.playback_links (all servers,
// with targets retained for sessions/seek).
func (s *Service) playbackTargets(ctx context.Context, task map[string]any) ([]playbackTarget, error) {
	progress := jsonMap(task["progress"])
	var output map[string]any
	if progress != nil {
		output = jsonMap(progress["output"])
	}
	folder := ""
	if output != nil {
		folder = strOrEmpty(output["save_dir"])
	}
	if folder == "" {
		folder = strOrEmpty(task["input_directory"])
	}
	identifier := ""
	if progress != nil {
		if metadata := jsonMap(progress["metadata"]); metadata != nil {
			identifier = strOrEmpty(metadata["dvdid"])
		}
	}
	paths := []string{normalizePath(folder)}
	if organizer := jsonMap(task["file_organizer"]); organizer != nil {
		for _, value := range jsonList(organizer["organized_files"]) {
			normalized := normalizePathValue(value)
			parent := pathFolder(normalized)
			if parent != "" {
				paths = append(paths, parent)
			}
		}
	}
	mappings := s.pathMappings()
	for _, mapping := range mappings {
		local := normalizePath(mapping.TargetPath)
		remote := normalizePath(mapping.SourcePath)
		if local == "" {
			continue
		}
		if paths[0] == local || strings.HasPrefix(paths[0], local+"/") {
			paths = append(paths, remote+paths[0][len(local):])
		}
	}
	reference := jsonMap(task["media_reference"])
	if len(reference) == 0 {
		reference = nil
	}

	targets := make([]playbackTarget, 0)
	for _, server := range s.store.ListMediaServers() {
		externalValue := server.ExternalURL
		if externalValue == "" {
			externalValue = server.URL
		}
		externalValue = strings.TrimSpace(externalValue)
		external, err := url.Parse(externalValue)
		if err != nil || (external.Scheme != "http" && external.Scheme != "https") || external.Host == "" {
			continue
		}
		basePath := strings.TrimRight(external.Path, "/")
		for _, suffix := range []string{"/web/index.html", "/web"} {
			if strings.HasSuffix(basePath, suffix) {
				basePath = basePath[:len(basePath)-len(suffix)]
				break
			}
		}
		base := (&url.URL{Scheme: external.Scheme, Host: external.Host, User: external.User, Path: basePath}).String()
		if reference != nil && strOrEmpty(reference["server_id"]) != server.ID {
			continue
		}
		entries, err := s.playbackEntries(ctx, server, paths, identifier, reference)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			query := encodeQueryOrdered([]QueryPair{{Key: "id", Value: entry.itemID}, {Key: "serverId", Value: entry.serverInfoID}})
			linkURL := ""
			if server.Type == "jellyfin" {
				linkURL = base + "/web/#/details?" + query
			} else {
				linkURL = base + "/web/index.html#!/item?" + query
			}
			targets = append(targets, playbackTarget{
				name:         server.Name + " · " + entry.libraryName,
				url:          linkURL,
				server:       server,
				serverID:     server.ID,
				itemID:       entry.itemID,
				serverInfoID: entry.serverInfoID,
				libraryName:  entry.libraryName,
			})
		}
	}
	return targets, nil
}

// PlaybackLinks implements artwork.MediaPlayback: media.playback_links(task)
// without include_targets -> [{"name","url"}].
func (s *Service) PlaybackLinks(ctx context.Context, task map[string]any) ([]any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	targets, err := s.playbackTargets(ctx, task)
	if err != nil {
		return nil, err
	}
	links := make([]any, 0, len(targets))
	for _, target := range targets {
		links = append(links, httpsrv.NewOrderedMap().
			Set("name", target.name).
			Set("url", target.url))
	}
	return links, nil
}

// mediaSessions mirrors media.media_sessions.
func (s *Service) mediaSessions(ctx context.Context, task map[string]any) ([]*httpsrv.OrderedMap, error) {
	targets, err := s.playbackTargets(ctx, task)
	if err != nil {
		return nil, err
	}
	sessions := make([]*httpsrv.OrderedMap, 0)
	seen := map[string]bool{}
	for _, target := range targets {
		server := target.server
		params := []QueryPair{{Key: "activeWithinSeconds", Value: "900"}}
		data, _, err := s.client.Do(ctx, server, http.MethodGet, "/Sessions", params, itemsTimeout, nil, "")
		if err != nil {
			return nil, err
		}
		parsed, err := decodeJSON(data)
		if err != nil {
			return nil, err
		}
		var entries []any
		switch value := parsed.(type) {
		case nil:
			entries = nil
		case []any:
			entries = value
		case map[string]any:
			if len(value) > 0 {
				return nil, errors.New("invalid sessions payload")
			}
		default:
			if pyjson.Truthy(value) {
				return nil, errors.New("invalid sessions payload")
			}
		}
		for _, entry := range entries {
			item, ok := entry.(map[string]any)
			if !ok {
				continue
			}
			capabilities := jsonMap(item["Capabilities"])
			if capabilities == nil {
				capabilities = map[string]any{}
			}
			if boolFalse(item["SupportsRemoteControl"]) || boolFalse(capabilities["SupportsMediaControl"]) {
				continue
			}
			playable := firstTruthy(capabilities["PlayableMediaTypes"], item["PlayableMediaTypes"])
			if pyjson.Truthy(playable) {
				if list, ok := playable.([]any); ok {
					hasVideo := false
					for _, value := range list {
						if strValue(value) == "Video" {
							hasVideo = true
							break
						}
					}
					if !hasVideo {
						continue
					}
				} else if text, ok := playable.(string); ok {
					if !strings.Contains(text, "Video") {
						continue
					}
				} else {
					continue
				}
			}
			sessionID := item["Id"]
			key := target.serverID + "\x00" + strOrEmpty(sessionID)
			if seen[key] {
				continue
			}
			seen[key] = true
			if !pyjson.Truthy(sessionID) {
				continue
			}
			sessions = append(sessions, httpsrv.NewOrderedMap().
				Set("server_id", target.serverID).
				Set("item_id", target.itemID).
				Set("server_name", target.name).
				Set("session_id", sessionID).
				Set("client", strOrEmpty(item["Client"])).
				Set("device_name", strOrEmpty(item["DeviceName"])).
				Set("user_name", strOrEmpty(item["UserName"])).
				Set("last_activity", item["LastActivityDate"]))
		}
	}
	return sessions, nil
}

// Sessions implements artwork.MediaPlayback.
func (s *Service) Sessions(ctx context.Context, task map[string]any) ([]any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	rows, err := s.mediaSessions(ctx, task)
	if err != nil {
		return nil, err
	}
	out := make([]any, 0, len(rows))
	for _, row := range rows {
		out = append(out, row)
	}
	return out, nil
}

// Seek implements artwork.MediaPlayback (media.seek_media).
func (s *Service) Seek(ctx context.Context, task map[string]any, serverID, sessionID string, seconds int) error {
	if ctx == nil {
		ctx = context.Background()
	}
	targets, err := s.playbackTargets(ctx, task)
	if err != nil {
		return err
	}
	unique := make([]playbackTarget, 0)
	positions := map[string]int{}
	for _, target := range targets {
		if target.serverID != serverID {
			continue
		}
		pair := target.serverID + "\x00" + target.itemID
		if index, ok := positions[pair]; ok {
			unique[index] = target
			continue
		}
		positions[pair] = len(unique)
		unique = append(unique, target)
	}
	if len(unique) != 1 {
		return errors.New("媒体库影片匹配不唯一")
	}
	target := unique[0]
	server := target.server
	sessions, err := s.mediaSessions(ctx, task)
	if err != nil {
		return err
	}
	found := false
	for _, session := range sessions {
		if session.String("server_id") == serverID && session.String("session_id") == sessionID {
			found = true
			break
		}
	}
	if !found {
		return errors.New("播放器会话不存在、已离线或无远程控制权限")
	}
	if seconds < 0 || seconds > 7*24*3600 {
		return errors.New("播放时间超出允许范围")
	}
	params := []QueryPair{
		{Key: "playCommand", Value: "PlayNow"},
		{Key: "itemIds", Value: target.itemID},
		{Key: "startPositionTicks", Value: strconv.Itoa(seconds * 10_000_000)},
	}
	path := "/Sessions/" + pythonQuote(sessionID) + "/Playing"
	_, _, err = s.client.Do(ctx, server, http.MethodPost, path, params, itemsTimeout, nil, "")
	return err
}
