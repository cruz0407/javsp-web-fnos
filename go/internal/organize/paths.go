package organize

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/text/cases"
)

const (
	// ManualCoverMarker and ManualFanartMarker mirror organization.py constants.
	ManualCoverMarker  = ".javsp-manual-cover.json"
	ManualFanartMarker = ".javsp-manual-fanart.json"
	// OrganizeLockName mirrors OrganizationTransaction.lock.
	OrganizeLockName = ".javsp-organize.lock"
	// TransactionPrefix mirrors OrganizationTransaction stage directories.
	TransactionPrefix = ".javsp-txn-"
)

// Policy mirrors Movie.prepare_organization existing_file_policy values.
type Policy string

const (
	PolicyNever  Policy = "never"
	PolicyAlways Policy = "always"
	PolicyLarger Policy = "larger"
	PolicyNewer  Policy = "newer"
)

func validatePolicy(policy string) error {
	switch Policy(policy) {
	case PolicyNever, PolicyAlways, PolicyLarger, PolicyNewer:
		return nil
	default:
		return invalidPolicyError(policy)
	}
}

// Movie mirrors the organization-relevant fields of javsp.datatype.Movie.
type Movie struct {
	DVDID       string
	CID         string
	Files       []string
	PartNumbers []int // empty = automatic; explicit entries (including 0) produce -CD<n>
	SaveDir     string
	Basename    string
	NFOFile     string
	FanartFile  string
	PosterFile  string

	NewPaths                []string
	OrganizationPreexisting *bool
	OrganizationReplaced    bool
	LastSkipReason          string
}

var (
	videoExtensions = map[string]bool{
		".3gp": true, ".avi": true, ".f4v": true, ".flv": true, ".iso": true,
		".m2ts": true, ".m4v": true, ".mkv": true, ".mov": true, ".mp4": true,
		".mpeg": true, ".rm": true, ".rmvb": true, ".ts": true, ".vob": true,
		".webm": true, ".wmv": true, ".strm": true, ".mpg": true,
	}
	imageExtensions = map[string]bool{
		".jpg": true, ".jpeg": true, ".png": true, ".webp": true,
		".bmp": true, ".gif": true, ".avif": true,
	}
)

func foldCase(s string) string { return cases.Fold().String(s) }

func lastSeparator(path string) int {
	return strings.LastIndexAny(path, `/\`)
}

func pythonBasename(path string) string {
	if path == "" {
		return ""
	}
	idx := lastSeparator(path)
	if idx < 0 {
		return path
	}
	if idx == len(path)-1 {
		return ""
	}
	return path[idx+1:]
}

func pythonDirname(path string) string {
	if lastSeparator(path) < 0 {
		return ""
	}
	return filepath.Dir(path)
}

// pythonSplitext mirrors Python os.path.splitext: leading dots in the base
// name are not an extension (".mp4" -> (".mp4", "")).
func pythonSplitext(path string) (root, ext string) {
	sepIdx := lastSeparator(path)
	dotIdx := strings.LastIndexByte(path, '.')
	if dotIdx <= sepIdx {
		return path, ""
	}
	prefix := path[sepIdx+1 : dotIdx]
	if strings.Trim(prefix, ".") == "" {
		return path, ""
	}
	return path[:dotIdx], path[dotIdx:]
}

// joinPath mirrors os.path.join closely enough for generated names: an
// absolute second component is not folded under save_dir.
func joinPath(dir, name string) string {
	if filepath.IsAbs(name) || filepath.VolumeName(name) != "" {
		return name
	}
	if dir == "" {
		return name
	}
	return filepath.Join(dir, name)
}

// OrganizationPaths mirrors Movie.organization_paths.
func (m *Movie) OrganizationPaths() []string {
	numbers := m.PartNumbers
	autoSingle := false
	if len(numbers) == 0 {
		if len(m.Files) > 1 {
			numbers = make([]int, len(m.Files))
			for i := range numbers {
				numbers[i] = i + 1
			}
		} else {
			autoSingle = true
		}
	}
	limit := len(numbers)
	if autoSingle {
		limit = 1
	}
	if len(m.Files) < limit {
		limit = len(m.Files)
	}
	destinations := make([]string, 0, limit)
	for i := 0; i < limit; i++ {
		suffix := ""
		if !autoSingle {
			suffix = fmt.Sprintf("-CD%d", numbers[i])
		}
		_, ext := pythonSplitext(m.Files[i])
		destinations = append(destinations, joinPath(m.SaveDir, m.Basename+suffix+ext))
	}
	return destinations
}

// pathLexists mirrors os.path.lexists.
func pathLexists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func pathIsDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func pathIsRegular(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func pathIsSymlink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

// OrganizationConflicts mirrors Movie.organization_conflicts.
func (m *Movie) OrganizationConflicts(destination string) ([]string, error) {
	base := pythonBasename(destination)
	root, _ := pythonSplitext(base)
	stem := foldCase(root)
	matches := make([]string, 0, 4)
	if pathLexists(destination) {
		matches = append(matches, destination)
	}
	if pathIsDir(m.SaveDir) {
		entries, err := os.ReadDir(m.SaveDir)
		if err != nil {
			return nil, err
		}
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		sort.Strings(names)
		for _, name := range names {
			nameStem, ext := pythonSplitext(name)
			path := joinPath(m.SaveDir, name)
			if foldCase(nameStem) != stem || !videoExtensions[foldCase(ext)] {
				continue
			}
			if !containsString(matches, path) {
				matches = append(matches, path)
			}
		}
	}
	return matches, nil
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// PrepareOrganization mirrors Movie.prepare_organization. It returns false
// (without error) when an existing video or asset means the caller should
// retain the current output; LastSkipReason/NewPaths are then populated.
func (m *Movie) PrepareOrganization(policy string, includeAssets bool) (bool, error) {
	if err := validatePolicy(policy); err != nil {
		return false, err
	}
	destinations := m.OrganizationPaths()
	m.OrganizationReplaced = false
	m.LastSkipReason = ""
	if includeAssets || m.OrganizationPreexisting == nil {
		preexisting := pathIsDir(m.SaveDir)
		if preexisting {
			entries, err := os.ReadDir(m.SaveDir)
			if err != nil {
				return false, err
			}
			preexisting = false
			for _, entry := range entries {
				name := entry.Name()
				if !strings.HasPrefix(name, TransactionPrefix) && !strings.HasPrefix(name, OrganizeLockName) {
					preexisting = true
					break
				}
			}
		}
		m.OrganizationPreexisting = &preexisting
	}
	for i, source := range m.Files {
		if i >= len(destinations) {
			break
		}
		destination := destinations[i]
		conflicts, err := m.OrganizationConflicts(destination)
		if err != nil {
			return false, err
		}
		for _, existingPath := range conflicts {
			info, statErr := os.Stat(existingPath)
			if statErr != nil || !info.Mode().IsRegular() || pathIsSymlink(existingPath) {
				abs, err := filepath.Abs(existingPath)
				if err != nil {
					abs = existingPath
				}
				return false, fileExists(abs, "File exists: "+abs)
			}
			sourceInfo, err := os.Stat(source)
			if err != nil {
				return false, err
			}
			if os.SameFile(sourceInfo, info) {
				continue
			}
			replace := policy == string(PolicyAlways) ||
				(policy == string(PolicyLarger) && sourceInfo.Size() > info.Size()) ||
				(policy == string(PolicyNewer) && sourceInfo.ModTime().UnixNano() > info.ModTime().UnixNano())
			if !replace {
				m.NewPaths = destinations
				m.LastSkipReason = "existing_video"
				return false, nil
			}
			m.OrganizationReplaced = true
		}
	}
	if includeAssets && policy == string(PolicyNever) {
		assets := make([]string, 0, 8)
		for _, path := range []string{m.NFOFile, m.FanartFile, m.PosterFile} {
			if path != "" {
				assets = append(assets, path)
			}
		}
		for _, artwork := range []string{m.FanartFile, m.PosterFile} {
			if artwork == "" {
				continue
			}
			dir := pythonDirname(artwork)
			if dir == "" || !pathIsDir(dir) {
				continue
			}
			stem := foldCase(pythonStem(pythonBasename(artwork)))
			entries, err := os.ReadDir(dir)
			if err != nil {
				return false, err
			}
			for _, entry := range entries {
				name := entry.Name()
				nameStem, ext := pythonSplitext(name)
				if foldCase(nameStem) == stem && imageExtensions[foldCase(ext)] {
					assets = append(assets, joinPath(dir, name))
				}
			}
		}
		stills := joinPath(m.SaveDir, "extrafanart")
		if pathIsDir(stills) {
			entries, err := os.ReadDir(stills)
			if err != nil {
				return false, err
			}
			for _, entry := range entries {
				name := entry.Name()
				_, ext := pythonSplitext(name)
				if imageExtensions[foldCase(ext)] {
					assets = append(assets, joinPath(stills, name))
				}
			}
		}
		for _, asset := range assets {
			if pathLexists(asset) {
				m.NewPaths = destinations
				m.LastSkipReason = "existing_assets"
				return false, nil
			}
		}
	}
	return true, nil
}

func pythonStem(name string) string {
	root, _ := pythonSplitext(name)
	return root
}

// resolvePath mirrors pathlib.Path.resolve(strict=False) for existing and
// not-yet-existing paths: resolve symlinks in the deepest existing ancestor
// and append the remaining components.
func resolvePath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	cur := filepath.Clean(abs)
	var tail []string
	for {
		resolved, evalErr := filepath.EvalSymlinks(cur)
		if evalErr == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return filepath.Clean(resolved), nil
		}
		if !errors.Is(evalErr, fs.ErrNotExist) {
			return "", evalErr
		}
		if _, lerr := os.Lstat(cur); lerr == nil {
			// Existing entry (for example a dangling symlink) whose target
			// cannot be resolved.
			return "", evalErr
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			for i := len(tail) - 1; i >= 0; i-- {
				abs = filepath.Join(abs, tail[i])
			}
			return filepath.Clean(abs), nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

func pathInside(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// ResolveOutput mirrors OrganizationTransaction.__enter__ output.mkdir(...)
// followed by output.resolve().
func ResolveOutput(output string) (string, error) {
	if output == "" {
		output = "."
	}
	if err := os.MkdirAll(output, 0o777); err != nil {
		return "", err
	}
	return resolvePath(output)
}

// NormalizeTarget mirrors OrganizationTransaction._target for the P4b1
// (journal-free) surface: absolute path, no symlink target, resolved path must
// stay inside output, and the lock path is not a valid target.
func NormalizeTarget(output, target string) (string, error) {
	outputResolved, err := resolvePath(output)
	if err != nil {
		return "", err
	}
	abs, err := filepath.Abs(target)
	if err != nil {
		return "", err
	}
	abs = filepath.Clean(abs)
	if pathIsSymlink(abs) {
		return "", fmt.Errorf("整理目标超出输出目录或为符号链接：%s", abs)
	}
	resolved, err := resolvePath(abs)
	if err != nil {
		return "", err
	}
	if !pathInside(outputResolved, resolved) {
		return "", fmt.Errorf("整理目标超出输出目录或为符号链接：%s", abs)
	}
	lockPath := filepath.Join(outputResolved, OrganizeLockName)
	if abs == lockPath || resolved == lockPath {
		return "", fmt.Errorf("无效整理目标：%s", abs)
	}
	return abs, nil
}

// LogPath mirrors the cross-drive-safe relative path used by
// Movie.rename_files when logging: os.path.relpath(source) with an absolute
// fallback when Windows cannot relate two drives.
func LogPath(source string) string {
	cwd, err := os.Getwd()
	if err != nil {
		return source
	}
	abs, err := filepath.Abs(source)
	if err != nil {
		return source
	}
	relative, err := filepath.Rel(cwd, abs)
	if err != nil {
		return abs
	}
	return relative
}
