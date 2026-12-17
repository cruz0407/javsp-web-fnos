package crawlone

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"javsp-go/internal/crawlkit"
	"javsp-go/internal/tasks"
)

// scanInputMovies is the Go engine's documented minimal scan subset of
// Python file.scan_movies: explicit input_files / single file / directory
// walk, filename_extensions + minimum_size filters (strm exception),
// ignored_id_pattern stripping and dvdid extraction, same-directory
// multipart grouping. Full parity (media_types detectors, legacy CID,
// HEYDOUGA/MUGEN specials, folder-name fallback, ignored folders) is P4.
type scannedMovie struct {
	DVDID string
	Files []string
}

var (
	// fc2ScanID mirrors avid.get_id's FC2 branch (5-7 digit FC2 number).
	fc2ScanID = regexp.MustCompile(`FC2[^A-Z\d]{0,5}(?:PPV[^A-Z\d]{0,5})?(\d{5,7})`)
	// standardScanID mirrors the common separated form ABC-123 (kept digits
	// prefix for 300MIUM/200GANA style ids).
	standardScanID = regexp.MustCompile(`((?:\d{1,4})?[A-Z]{2,10})[-_](\d{2,5})`)
	// looseScanID mirrors the missing-separator fallback.
	looseScanID = regexp.MustCompile(`((?:\d{1,4})?[A-Z]{2,})(\d{2,5})`)
)

// extractScanID extracts a dvdid from one filename stem (already uppercased
// and ignored_id_pattern-stripped). "" means unrecognized.
func extractScanID(norm string) string {
	if strings.Contains(norm, "FC2") {
		if match := fc2ScanID.FindStringSubmatch(norm); match != nil {
			return "FC2-" + match[1]
		}
	}
	if match := standardScanID.FindStringSubmatch(norm); match != nil {
		return match[1] + "-" + match[2]
	}
	if match := looseScanID.FindStringSubmatch(norm); match != nil {
		return match[1] + "-" + match[2]
	}
	return ""
}

func scanInputMovies(view *crawlkit.ConfigView) ([]scannedMovie, []string, error) {
	scanner := map[string]any{}
	if value, ok := view.Raw.Get("scanner"); ok {
		scanner = configSectionMap(value)
	}
	extensions := map[string]bool{}
	if list, ok := scanner["filename_extensions"].([]any); ok {
		for _, item := range list {
			ext := strings.ToLower(strings.TrimSpace(fmt.Sprint(item)))
			if ext != "" {
				if !strings.HasPrefix(ext, ".") {
					ext = "." + ext
				}
				extensions[ext] = true
			}
		}
	}
	if len(extensions) == 0 {
		for ext := range tasks.VideoExtensions {
			extensions[ext] = true
		}
	}
	minimumSize, err := tasks.MinSizeBytes(map[string]any{"scanner": scanner})
	if err != nil {
		return nil, nil, err
	}
	strmIgnore := false
	if flag, ok := scanner["strm_ignore_minimum_size"].(bool); ok {
		strmIgnore = flag
	}
	var ignored []*regexp.Regexp
	if list, ok := scanner["ignored_id_pattern"].([]any); ok {
		for _, item := range list {
			pattern := strings.TrimSpace(fmt.Sprint(item))
			if pattern == "" {
				continue
			}
			if compiled, err := regexp.Compile(pattern); err == nil {
				ignored = append(ignored, compiled)
			}
		}
	}

	var files []string
	if list, ok := scanner["input_files"].([]any); ok && len(list) > 0 {
		for _, item := range list {
			path := strings.TrimSpace(fmt.Sprint(item))
			if path == "" {
				continue
			}
			info, err := os.Stat(path)
			if err != nil || info.IsDir() {
				return nil, nil, fmt.Errorf("分 P 文件不存在: %s", path)
			}
			files = append(files, path)
		}
	} else {
		input := strings.TrimSpace(fmt.Sprint(scanner["input_directory"]))
		if input == "" || input == "<nil>" {
			return nil, nil, fmt.Errorf("未选择要扫描的文件或文件夹")
		}
		info, err := os.Stat(input)
		if err != nil {
			return nil, nil, fmt.Errorf("输入路径不存在: %s", input)
		}
		if !info.IsDir() {
			files = []string{input}
		} else {
			walkErr := filepath.WalkDir(input, func(path string, entry os.DirEntry, err error) error {
				if err != nil {
					return nil
				}
				if entry.IsDir() {
					if strings.HasPrefix(entry.Name(), ".javsp-txn-") || strings.HasPrefix(entry.Name(), ".javsp-backup-") {
						return filepath.SkipDir
					}
					return nil
				}
				files = append(files, path)
				return nil
			})
			if walkErr != nil {
				return nil, nil, walkErr
			}
		}
	}

	warnings := []string{}
	grouped := map[string]*scannedMovie{}
	order := []string{}
	for _, path := range files {
		ext := strings.ToLower(filepath.Ext(path))
		if !extensions[ext] {
			continue
		}
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		if info.Size() < minimumSize && !(ext == ".strm" && strmIgnore) {
			continue
		}
		stem := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
		for _, pattern := range ignored {
			stem = pattern.ReplaceAllString(stem, "")
		}
		dvdid := extractScanID(strings.ToUpper(stem))
		if dvdid == "" {
			warnings = append(warnings, "无法提取影片番号: '"+path+"'")
			continue
		}
		key := filepath.Dir(path) + "\x00" + dvdid
		movie, ok := grouped[key]
		if !ok {
			movie = &scannedMovie{DVDID: dvdid}
			grouped[key] = movie
			order = append(order, key)
		}
		movie.Files = append(movie.Files, path)
	}
	sort.Strings(order)
	movies := make([]scannedMovie, 0, len(order))
	for _, key := range order {
		movie := grouped[key]
		sort.Strings(movie.Files)
		movies = append(movies, *movie)
	}
	return movies, warnings, nil
}

// configSectionMap views a sidecar.OrderedMap / plain map config section as a
// Go map (the YAML parser returns ordered maps).
func configSectionMap(value any) map[string]any {
	switch typed := value.(type) {
	case map[string]any:
		return typed
	case interface{ ToMap() map[string]any }:
		return typed.ToMap()
	}
	return map[string]any{}
}