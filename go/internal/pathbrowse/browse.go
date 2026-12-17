// Package pathbrowse ports the path picker slice that stayed 501 stubs after
// A5 (item 189 phase B4c):
//
//   - javsp_web/path_browse.py (container directory enumeration; every returned
//     path resolves inside the browse root)
//   - javsp_web/server.py /api/path/{options,select,select-multi}
//   - javsp_web/path_history.py + path_history_api.py (per-account last/recent
//     path memory in data/path-history.json)
//   - storage.list_path_mappings / save_path_mappings
//     (data/path-mappings.json, GET/PUT /api/path-mappings)
//
// The package only imports the exported A1/A2/A3 surfaces (httpsrv response
// helpers, tasks single-writer store, fnos NFO lookup, tasks.Identity) and
// never edits them. The coordinator mounts it with RegisterRoutes(mux, deps);
// the frozen-route auth level is applied through Deps.Guard (wire.App.guard).
package pathbrowse

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

	"javsp-go/internal/fnos"
	"javsp-go/internal/tasks"
)

// PathBrowseError is a browse failure whose message is shown to the user
// (path_browse.PathBrowseError).
type PathBrowseError struct {
	Message string
}

func (e *PathBrowseError) Error() string { return e.Message }

func browseErr(message string) *PathBrowseError { return &PathBrowseError{Message: message} }

// resolveWithin mirrors path_browse._resolve_within: the resolved target must
// stay inside root.
func resolveWithin(root, target string) (string, *PathBrowseError) {
	resolved, err := resolvePath(target)
	if err != nil {
		return "", browseErr("路径超出可浏览范围")
	}
	if !within(root, resolved) {
		return "", browseErr("路径超出可浏览范围")
	}
	return resolved, nil
}

func resolvePath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved, nil
	}
	// Missing targets keep the absolute spelling (Python resolves the parent).
	return abs, nil
}

// within mirrors Path.relative_to: true when child is root or below it.
func within(root, child string) bool {
	if root == child {
		return true
	}
	rel, err := filepath.Rel(root, child)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

func displayPath(root, resolved string) string {
	if resolved == root {
		return "/"
	}
	rel, err := filepath.Rel(root, resolved)
	if err != nil {
		return "/"
	}
	return "/" + filepath.ToSlash(rel)
}

func entryMtime(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.ModTime().Unix()
}

// isScraped mirrors scrape_status.is_scraped: an NFO that resolves to a
// different identity than the file name is not proof of completed metadata.
func isScraped(video string) bool {
	nfo := fnos.NFOForVideo(video, nil)
	if nfo == "" {
		return false
	}
	raw, err := os.ReadFile(nfo)
	if err != nil {
		return false
	}
	if info, statErr := os.Stat(nfo); statErr != nil || info.Size() > 2*1024*1024 {
		return false
	}
	text := strings.ToUpper(string(raw))
	if strings.Contains(text, "<!DOCTYPE") || strings.Contains(text, "<!ENTITY") {
		return false
	}
	meta, err := fnos.ParseNFO(nfo)
	if err != nil {
		return false
	}
	identityValue := tasks.Identity(strings.TrimSpace(meta.Num))
	if identityValue == "" {
		identityValue = tasks.Identity(strings.TrimSpace(meta.Title))
	}
	stem := strings.TrimSuffix(filepath.Base(video), filepath.Ext(video))
	expected := tasks.Identity(stem)
	return !(expected != "" && identityValue != "" && expected != identityValue)
}

// directoryScrapeSummary mirrors scrape_status.directory_scrape_summary.
func directoryScrapeSummary(directory string, videoExtensions map[string]bool) (int, int) {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return 0, 0
	}
	scraped := 0
	total := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		ext := strings.ToLower(filepath.Ext(entry.Name()))
		if !videoExtensions[ext] {
			continue
		}
		total++
		if isScraped(filepath.Join(directory, entry.Name())) {
			scraped++
		}
	}
	return scraped, total - scraped
}

// BrowseDirectory mirrors path_browse.browse_directory and returns the
// Python-shaped payload {path, parent, entries}.
func BrowseDirectory(root, requested string, videoExtensions map[string]bool) (any, *PathBrowseError) {
	resolvedRoot, err := resolvePath(root)
	if err != nil {
		return nil, browseErr("无法访问该路径：" + err.Error())
	}
	requested = strings.TrimSpace(requested)
	if requested == "" {
		requested = "/"
	}
	candidate := resolvedRoot
	if requested != "/" {
		candidate = filepath.Join(resolvedRoot, filepath.FromSlash(strings.TrimLeft(requested, "/")))
	}
	current, resolveErr := resolveWithin(resolvedRoot, candidate)
	if resolveErr != nil {
		return nil, resolveErr
	}
	if info, statErr := os.Stat(current); statErr != nil || !info.IsDir() {
		return nil, browseErr("目录不存在或不可访问")
	}
	children, readErr := os.ReadDir(current)
	if readErr != nil {
		return nil, browseErr("无法读取目录：" + readErr.Error())
	}
	// Folders first, then case-insensitive name order (Python's sort key).
	sort.SliceStable(children, func(i, j int) bool {
		leftDir := isDirEntry(current, children[i])
		rightDir := isDirEntry(current, children[j])
		if leftDir != rightDir {
			return leftDir
		}
		return casefoldCompare(children[i].Name(), children[j].Name()) < 0
	})
	entries := make([]any, 0, len(children))
	for _, child := range children {
		itemPath := filepath.Join(current, child.Name())
		resolved, withinErr := resolveWithin(resolvedRoot, itemPath)
		if withinErr != nil {
			continue
		}
		info, statErr := os.Stat(resolved)
		if statErr != nil {
			continue
		}
		if info.IsDir() {
			scraped, unscraped := directoryScrapeSummary(resolved, videoExtensions)
			entries = append(entries, newOrdered().
				Set("name", child.Name()).
				Set("path", displayPath(resolvedRoot, resolved)).
				Set("kind", "directory").
				Set("size", 0).
				Set("mtime", entryMtime(resolved)).
				Set("scraped", scraped > 0).
				Set("unscraped", unscraped))
			continue
		}
		if info.Mode().IsRegular() && videoExtensions[strings.ToLower(filepath.Ext(resolved))] {
			entries = append(entries, newOrdered().
				Set("name", child.Name()).
				Set("path", displayPath(resolvedRoot, resolved)).
				Set("kind", "file").
				Set("size", info.Size()).
				Set("mtime", entryMtime(resolved)).
				Set("scraped", isScraped(resolved)))
		}
	}
	var parent any
	if current != resolvedRoot {
		parentDir := filepath.Dir(current)
		if parentDir == resolvedRoot {
			parent = "/"
		} else {
			parent = displayPath(resolvedRoot, parentDir)
		}
	}
	return newOrdered().
		Set("path", displayPath(resolvedRoot, current)).
		Set("parent", parent).
		Set("entries", entries), nil
}

func isDirEntry(parent string, entry os.DirEntry) bool {
	if entry.IsDir() {
		return true
	}
	// Symlinks resolve through the target.
	if entry.Type()&os.ModeSymlink != 0 {
		if info, err := os.Stat(filepath.Join(parent, entry.Name())); err == nil {
			return info.IsDir()
		}
	}
	return false
}

func casefoldCompare(left, right string) int {
	a := strings.ToLower(left)
	b := strings.ToLower(right)
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return strings.Compare(left, right)
	}
}

// Options mirrors server.path_options: the compatibility endpoint that exposes
// only the first level of the container browse root.
func Options(root string, docker bool, videoExtensions map[string]bool) (any, *PathBrowseError) {
	if !docker {
		return []any{}, nil
	}
	resolvedRoot, err := resolvePath(root)
	if err != nil {
		return []any{}, nil
	}
	if info, statErr := os.Stat(resolvedRoot); statErr != nil || !info.IsDir() {
		return []any{}, nil
	}
	options := []any{newOrdered().Set("path", "/").Set("kind", "directory")}
	children, readErr := os.ReadDir(resolvedRoot)
	if readErr != nil {
		return options, nil
	}
	sort.SliceStable(children, func(i, j int) bool {
		leftDir := isDirEntry(resolvedRoot, children[i])
		rightDir := isDirEntry(resolvedRoot, children[j])
		if leftDir != rightDir {
			return leftDir
		}
		return casefoldCompare(children[i].Name(), children[j].Name()) < 0
	})
	for _, child := range children {
		itemPath := filepath.Join(resolvedRoot, child.Name())
		info, statErr := os.Stat(itemPath)
		if statErr != nil {
			continue
		}
		slash := filepath.ToSlash(itemPath)
		if info.IsDir() {
			options = append(options, newOrdered().Set("path", slash).Set("kind", "directory"))
			continue
		}
		if info.Mode().IsRegular() && videoExtensions[strings.ToLower(filepath.Ext(itemPath))] {
			options = append(options, newOrdered().Set("path", slash).Set("kind", "file"))
		}
	}
	return options, nil
}

// containerBrowsePath mirrors server._container_browse_path.
func containerBrowsePath(root, requested string) (string, *PathBrowseError) {
	resolvedRoot, err := resolvePath(root)
	if err != nil {
		return "", browseErr("路径必须位于容器文件系统内")
	}
	trimmed := strings.TrimSpace(requested)
	if trimmed == "" {
		trimmed = resolvedRoot
	}
	candidate := trimmed
	if !filepath.IsAbs(trimmed) {
		candidate = filepath.Join(resolvedRoot, filepath.FromSlash(trimmed))
	}
	resolved, resolveErr := resolveWithin(resolvedRoot, candidate)
	if resolveErr != nil {
		return "", browseErr("路径必须位于容器文件系统内")
	}
	return resolved, nil
}
