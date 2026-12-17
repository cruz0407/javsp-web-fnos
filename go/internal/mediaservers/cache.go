package mediaservers

import (
	"context"
	"strings"
	"time"

	"javsp-go/internal/httpsrv"
)

const (
	libraryCacheSeconds = 300 * time.Second
	libraryFailureTTL   = 60 * time.Second
)

type libraryCacheValue struct {
	expires   time.Time
	libraries []MediaLibrary
}

type failureCacheValue struct {
	expires time.Time
	err     error
}

// serverKey mirrors media._server_key: any configuration change is a new key.
func serverKey(server Server) string {
	return strings.Join([]string{
		server.ID,
		server.URL,
		server.APIKey,
		strings.Join(server.Libraries, ","),
	}, "|")
}

// serverLibraries mirrors media._server_libraries: cached library list with a
// short failure window and last-good fallback.
func (s *Service) serverLibraries(ctx context.Context, server Server) ([]MediaLibrary, error) {
	key := serverKey(server)
	s.mu.Lock()
	now := s.now()
	cached, hasCached := s.libraryCache[key]
	if hasCached && cached.expires.After(now) {
		libraries := cached.libraries
		s.mu.Unlock()
		return libraries, nil
	}
	if failure, ok := s.libraryFailures[key]; ok && failure.expires.After(now) {
		err := failure.err
		s.mu.Unlock()
		return nil, err
	}
	s.mu.Unlock()

	libraries, err := s.client.ListLibraries(ctx, server)
	s.mu.Lock()
	defer s.mu.Unlock()
	now = s.now()
	if err == nil {
		s.libraryCache[key] = libraryCacheValue{expires: now.Add(libraryCacheSeconds), libraries: libraries}
		delete(s.libraryFailures, key)
		return libraries, nil
	}
	s.libraryFailures[key] = failureCacheValue{expires: now.Add(libraryFailureTTL), err: err}
	if !hasCached {
		return nil, err
	}
	// An expired last-good list is still served for the short failure window.
	s.libraryCache[key] = libraryCacheValue{expires: now.Add(libraryFailureTTL), libraries: cached.libraries}
	return cached.libraries, nil
}

// normalizePath mirrors media.normalize_path.
func normalizePath(value string) string {
	return strings.TrimRight(pythonCasefold(strings.ReplaceAll(value, "\\", "/")), "/")
}

// normalizePathValue mirrors normalize_path(value) with Python str coercion.
func normalizePathValue(value any) string {
	return normalizePath(pyStrValue(value))
}

// pyStrValue mirrors Python str(value) including None for nil.
func pyStrValue(value any) string {
	if value == nil {
		return "None"
	}
	return strValue(value)
}

var pythonCasefoldReplacer = strings.NewReplacer(
	"ß", "ss", "ẞ", "ss", "ς", "σ", "µ", "μ", "ſ", "s",
	"ﬀ", "ff", "ﬁ", "fi", "ﬂ", "fl", "ﬃ", "ffi", "ﬄ", "ffl", "ﬅ", "st", "ﬆ", "st",
)

func pythonCasefold(value string) string {
	lowered := strings.ToLower(value)
	for i := 0; i < len(lowered); i++ {
		if lowered[i] >= 0x80 {
			return pythonCasefoldReplacer.Replace(lowered)
		}
	}
	return lowered
}

// localRoots mirrors media._local_roots.
func localRoots(root string, mappings []PathMapping) []string {
	normalize := func(value string) string {
		return strings.TrimRight(strings.ReplaceAll(value, "\\", "/"), "/")
	}
	root = normalize(root)
	roots := []string{}
	if root != "" {
		roots = append(roots, root)
	}
	for _, mapping := range mappings {
		remote := normalize(mapping.SourcePath)
		local := normalize(mapping.TargetPath)
		if remote == "" || local == "" {
			continue
		}
		foldedRoot := pythonCasefold(root)
		foldedRemote := pythonCasefold(remote)
		if foldedRoot == foldedRemote || strings.HasPrefix(foldedRoot, foldedRemote+"/") {
			roots = append(roots, local+root[len(remote):])
		}
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(roots))
	for _, value := range roots {
		if seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}

// Libraries mirrors media.overview_libraries (the httpsrv LibrarySources
// dependency): selected media libraries with local folder roots.
func (s *Service) Libraries() []httpsrv.Library {
	mappings := s.pathMappings()
	result := make([]httpsrv.Library, 0)
	ctx := context.Background()
	for _, server := range s.store.ListMediaServers() {
		if server.URL == "" || server.APIKey == "" {
			continue
		}
		libraries, err := s.serverLibraries(ctx, server)
		if err != nil {
			libraries = []MediaLibrary{}
		}
		selected := map[string]bool{}
		for _, id := range server.Libraries {
			selected[id] = true
		}
		for _, library := range libraries {
			if len(selected) > 0 && !selected[library.ID] {
				continue
			}
			roots := make([]string, 0)
			for _, location := range library.Locations {
				roots = append(roots, localRoots(location, mappings)...)
			}
			result = append(result, httpsrv.Library{
				Key:    server.ID + ":" + library.ID,
				Name:   library.Name,
				Server: server.Name,
				Roots:  roots,
			})
		}
	}
	return result
}
