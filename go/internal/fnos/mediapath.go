package fnos

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// VideoExtensions mirrors scrape_status.VIDEO_EXTENSIONS.
var VideoExtensions = map[string]bool{
	".3gp": true, ".avi": true, ".f4v": true, ".flv": true, ".iso": true,
	".m2ts": true, ".m4v": true, ".mkv": true, ".mov": true, ".mp4": true,
	".mpeg": true, ".rm": true, ".rmvb": true, ".ts": true, ".vob": true,
	".webm": true, ".wmv": true, ".strm": true, ".mpg": true,
}

// InternalMediaPath mirrors scrape_status.internal_media_path: uncommitted
// transaction/recovery evidence (".javsp-txn-*", ".javsp-backup-*") must never
// be scanned or synchronized as media.
func InternalMediaPath(path string) bool {
	normalized := strings.ReplaceAll(path, "\\", "/")
	for _, part := range strings.Split(normalized, "/") {
		if strings.HasPrefix(part, ".javsp-txn-") || strings.HasPrefix(part, ".javsp-backup-") {
			return true
		}
	}
	return false
}

var movieFileKeyRe = regexp.MustCompile(`(?i)[ ._-]+(?:cd|part|pt|p)[ ._-]*\d+$`)

// MovieFileKey mirrors scrape_status.movie_file_key: conservatively group
// explicit CD/part suffixes, never strip movie IDs.
func MovieFileKey(path string) string {
	base := filepath.Base(strings.ReplaceAll(path, "\\", "/"))
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	return strings.ToLower(movieFileKeyRe.ReplaceAllString(stem, ""))
}

// NFOForVideo mirrors scrape_status.nfo_for_video.
//
// `files` holds the directory's file names (basenames). When nil the directory
// is read from disk. Returns "" when no NFO applies.
func NFOForVideo(video string, files []string) string {
	video = strings.ReplaceAll(video, "\\", "/")
	folder := filepath.Dir(video)
	base := filepath.Base(video)
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	exact := filepath.Join(folder, stem+".nfo")
	resolvedExact := filepath.Join(folder, filepath.Base(exact))
	if fileExists(resolvedExact) {
		return resolvedExact
	}
	if files == nil {
		entries, err := os.ReadDir(folder)
		if err != nil {
			return ""
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				files = append(files, entry.Name())
			}
		}
	}
	var nfos []string
	for _, name := range files {
		if strings.ToLower(filepath.Ext(name)) == ".nfo" {
			nfos = append(nfos, name)
		}
	}
	sortCasefold(nfos)
	for _, name := range nfos {
		s := strings.TrimSuffix(name, filepath.Ext(name))
		if strings.ToLower(s) == strings.ToLower(stem) {
			return filepath.Join(folder, name)
		}
	}
	videoExt := strings.ToLower(filepath.Ext(base))
	var videos []string
	for _, name := range files {
		ext := strings.ToLower(filepath.Ext(name))
		if VideoExtensions[ext] || ext == videoExt {
			videos = append(videos, name)
		}
	}
	if len(videos) == 0 {
		return ""
	}
	key := MovieFileKey(base)
	for _, name := range videos {
		if MovieFileKey(name) != key {
			return ""
		}
	}
	for _, name := range nfos {
		if strings.ToLower(name) == "movie.nfo" {
			return filepath.Join(folder, name)
		}
	}
	if len(nfos) > 0 {
		return filepath.Join(folder, nfos[0])
	}
	return ""
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func sortCasefold(items []string) {
	// Insertion sort keeps this dependency-free and stable for tiny slices.
	for i := 1; i < len(items); i++ {
		for j := i; j > 0; j-- {
			left := strings.ToLower(items[j-1])
			right := strings.ToLower(items[j])
			if left < right || (left == right && items[j-1] <= items[j]) {
				break
			}
			items[j-1], items[j] = items[j], items[j-1]
		}
	}
}

// normcase mirrors os.path.normcase: identity on POSIX, lowercased with
// backslashes on Windows.
func normcase(path string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(strings.ReplaceAll(path, "/", "\\"))
	}
	return path
}

// abspath mirrors os.path.abspath (absolute, cleaned, no symlink resolution).
func abspath(path string) string {
	cleaned := filepath.Clean(path)
	if filepath.IsAbs(cleaned) {
		return cleaned
	}
	abs, err := filepath.Abs(cleaned)
	if err != nil {
		return cleaned
	}
	return abs
}

// PathKey is the stable identity used by the incremental state:
// normcase(abspath(nfo)).
func PathKey(path string) string {
	return normcase(abspath(path))
}
