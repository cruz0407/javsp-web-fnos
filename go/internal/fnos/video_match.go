package fnos

import (
	"path/filepath"
	"sort"
	"strings"
)

// VideoMatch kind constants (video_match.py).
const (
	MatchExact     = "exact"
	MatchSingle    = "single"
	MatchAmbiguous = "ambiguous"
	MatchMissing   = "missing"

	AmbiguousReason = "目录内有多部影片，无法确定此 NFO 的对应视频；请使用同名 NFO 或每部影片独立目录"
)

// VideoCandidate is one directory entry candidate: a file name and whether it
// is a real file. Directories that merely look like videos are not candidates.
type VideoCandidate struct {
	Name   string
	IsFile bool
}

// VideoMatch is the result of matching one NFO to its video(s).
type VideoMatch struct {
	Kind   string
	Videos []string
	Reason string
}

// Representative is the first video in sorted order ("" when none).
func (m VideoMatch) Representative() string {
	if len(m.Videos) == 0 {
		return ""
	}
	return m.Videos[0]
}

func baseName(value string) string {
	return filepath.Base(strings.ReplaceAll(value, "\\", "/"))
}

func stemOf(value string) string {
	base := baseName(value)
	return strings.TrimSuffix(base, filepath.Ext(base))
}

// MatchVideo is a pure library match: candidates → the videos for one NFO.
//
// The NFO base name is already stripped by the caller; it is NOT stripped
// again, so multi-dot stems like "ABC-123.1080p" keep matching
// "ABC-123.1080p.mp4" instead of the sibling "ABC-123.mp4".
func MatchVideo(baseNameInput string, candidates []VideoCandidate) VideoMatch {
	files := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		if candidate.IsFile {
			files = append(files, candidate.Name)
		}
	}
	sort.SliceStable(files, func(i, j int) bool {
		li, lj := strings.ToLower(files[i]), strings.ToLower(files[j])
		if li != lj {
			return li < lj
		}
		return baseName(files[i]) < baseName(files[j])
	})
	if len(files) == 0 {
		return VideoMatch{Kind: MatchMissing, Reason: "目录内没有真实视频文件"}
	}
	base := strings.ToLower(baseName(baseNameInput))
	var exact []string
	for _, name := range files {
		if strings.ToLower(stemOf(name)) == base {
			exact = append(exact, name)
		}
	}
	if len(exact) > 0 {
		return VideoMatch{Kind: MatchExact, Videos: exact}
	}
	keys := map[string]bool{}
	for _, name := range files {
		keys[MovieFileKey(name)] = true
	}
	if len(keys) == 1 {
		return VideoMatch{Kind: MatchSingle, Videos: files}
	}
	return VideoMatch{Kind: MatchAmbiguous, Reason: AmbiguousReason}
}

// FolderMixed reports whether a directory holds more than one film (directories
// pretending to be videos do not count).
func FolderMixed(candidates []VideoCandidate) bool {
	keys := map[string]bool{}
	for _, candidate := range candidates {
		if candidate.IsFile {
			keys[MovieFileKey(candidate.Name)] = true
		}
	}
	return len(keys) > 1
}
