package videorepair

import (
	"os"
	"path/filepath"
	"strings"
)

// DeployGate is the optional deployment-side switch parsed from
// JAVSP_REPAIR_ENABLED. The feature is controlled by the admin UI policy by
// default:
//
//	""  (unset) -> "auto"   : deployment gate open, admin policy.enabled decides
//	"1"         -> "on"     : deployment gate open (force allowed; policy still required)
//	"0"         -> "off"    : deployment kill switch, always disabled
//
// The env never starts repair work on its own; policy.enabled defaults false
// and the admin must enable the queue in the conversion & repair center.
type DeployGate string

const (
	DeployGateAuto     DeployGate = "auto"
	DeployGateForceOn  DeployGate = "enabled"
	DeployGateForceOff DeployGate = "disabled"
)

// ParseDeployGate normalizes JAVSP_REPAIR_ENABLED. Only an explicit "0" is a
// kill switch; "1" opens the deployment gate explicitly; unset/empty uses the
// admin UI policy. Unknown values fall back to the UI policy (fail open to
// the admin-controlled default, never auto-starting work).
func ParseDeployGate(raw string) DeployGate {
	switch strings.TrimSpace(raw) {
	case "0":
		return DeployGateForceOff
	case "1":
		return DeployGateForceOn
	default:
		return DeployGateAuto
	}
}

// normalizeDeployGate accepts an already parsed gate or the legacy bool form.
func normalizeDeployGate(gate DeployGate) DeployGate {
	switch gate {
	case DeployGateForceOff, DeployGateForceOn, DeployGateAuto:
		return gate
	case "off":
		return DeployGateForceOff
	case "on":
		return DeployGateForceOn
	case "":
		return DeployGateAuto
	default:
		return ParseDeployGate(string(gate))
	}
}

// resolveRootFS selects the repair root from trusted server-side sources only:
//
//  1. explicit trusted deployment env JAVSP_REPAIR_ROOT (Deps.Root);
//  2. configured media directories (JAVSP_FNOS_MEDIA_DIRS / fnos media_dirs /
//     an existing /video mount) that are existing directories;
//  3. a common/existing root derived from indexed local video targets.
//
// The web request can never supply or change the root. If no candidate is
// usable the returned FileSystem is unavailable with ROOT_UNAVAILABLE (or the
// concrete reason recorded by the platform layer).
func resolveRootFS(deps Deps) (*FileSystem, string, string) {
	explicit := strings.TrimSpace(deps.Root)
	if explicit != "" {
		clean := filepath.Clean(explicit)
		fs, err := NewFileSystem(clean)
		if err != nil {
			return &FileSystem{rootPath: clean, kind: "invalid", available: false, code: CodeRootUnavailable,
				reason: "部署端 JAVSP_REPAIR_ROOT 必须是绝对路径"}, clean, "env"
		}
		fs.code = rootUnavailableCode(fs)
		return fs, clean, "env"
	}

	var fallback *FileSystem
	var fallbackRoot, fallbackSource string
	tryCandidate := func(candidate, source string) *FileSystem {
		candidate = strings.TrimSpace(candidate)
		if candidate == "" || !filepath.IsAbs(candidate) {
			return nil
		}
		clean := filepath.Clean(candidate)
		info, err := os.Stat(clean)
		if err != nil || !info.IsDir() {
			return nil
		}
		fs, err := NewFileSystem(clean)
		if err != nil {
			fs = &FileSystem{rootPath: clean, kind: "invalid", available: false, code: CodeRootUnavailable,
				reason: "修复根目录必须是绝对路径"}
		}
		fs.code = rootUnavailableCode(fs)
		if ok, _, _ := fs.Available(); ok {
			return fs
		}
		if fallback == nil {
			fallback, fallbackRoot, fallbackSource = fs, clean, source
		}
		return nil
	}

	seen := map[string]bool{}
	for _, dir := range deps.MediaDirs {
		clean := strings.TrimSpace(dir)
		if clean == "" || seen[clean] {
			continue
		}
		seen[clean] = true
		if fs := tryCandidate(clean, "media_dir"); fs != nil {
			return fs, filepath.Clean(clean), "media_dir"
		}
	}

	if deps.IndexedPaths != nil {
		for _, candidate := range IndexedRootCandidates(deps.IndexedPaths()) {
			if fs := tryCandidate(candidate, "indexed"); fs != nil {
				return fs, candidate, "indexed"
			}
		}
	}

	if fallback != nil {
		return fallback, fallbackRoot, fallbackSource
	}
	return &FileSystem{kind: "unconfigured", available: false, code: CodeRootUnavailable,
		reason: "未找到可用的媒体根目录：未设置 JAVSP_REPAIR_ROOT，也未发现可用的媒体目录（JAVSP_FNOS_MEDIA_DIRS、/video 挂载或已索引媒体路径）；可在部署端设置 JAVSP_REPAIR_ROOT 指定可写媒体根目录"}, "", "none"
}

func rootUnavailableCode(fs *FileSystem) Code {
	if fs == nil {
		return CodeRootUnavailable
	}
	if fs.code != "" {
		return fs.code
	}
	if fs.kind == "stub" {
		return CodePlatformUnsupported
	}
	if fs.kind == "test-sandbox" || fs.kind == "linux-fd" {
		return CodeRootUnavailable
	}
	return CodeRootPlatform(fs.kind)
}

func CodeRootPlatform(kind string) Code {
	if kind == "unconfigured" || kind == "invalid" {
		return CodeRootUnavailable
	}
	return CodePlatformUnsupported
}

// IndexedRootCandidates derives bounded candidate roots from trusted indexed
// video paths: the common ancestor directory of the indexed videos (or the
// parent directory when there is a single target), never a filesystem root.
func IndexedRootCandidates(paths []string) []string {
	cleaned := make([]string, 0, len(paths))
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" || !filepath.IsAbs(p) {
			continue
		}
		cleaned = append(cleaned, filepath.Clean(p))
	}
	if len(cleaned) == 0 {
		return nil
	}
	dirs := make([]string, 0, len(cleaned))
	for _, p := range cleaned {
		dirs = append(dirs, filepath.Dir(p))
	}
	common := commonDir(dirs)
	candidates := make([]string, 0, 2)
	if common != "" && !isFilesystemRoot(common) {
		candidates = append(candidates, common)
	}
	// Keep a few distinct existing media-parent candidates as fallbacks, in
	// deterministic order, for indexed videos spread across sibling roots.
	seen := map[string]bool{}
	for _, d := range dirs {
		clean := filepath.Clean(d)
		if seen[clean] || isFilesystemRoot(clean) {
			continue
		}
		seen[clean] = true
		if len(candidates) >= 5 {
			break
		}
		dup := false
		for _, existing := range candidates {
			if existing == clean {
				dup = true
				break
			}
		}
		if !dup {
			candidates = append(candidates, clean)
		}
	}
	return candidates
}

func commonDir(dirs []string) string {
	if len(dirs) == 0 {
		return ""
	}
	parts := splitCleanPath(dirs[0])
	commonLen := len(parts)
	for _, dir := range dirs[1:] {
		other := splitCleanPath(dir)
		limit := commonLen
		if len(other) < limit {
			limit = len(other)
		}
		index := 0
		for index < limit && parts[index] == other[index] {
			index++
		}
		commonLen = index
		if commonLen == 0 {
			return ""
		}
	}
	return joinCleanPath(parts[:commonLen])
}

func splitCleanPath(path string) []string {
	clean := filepath.Clean(path)
	volume := filepath.VolumeName(clean)
	rest := strings.TrimPrefix(clean, volume)
	rest = strings.Trim(rest, string(filepath.Separator))
	parts := []string{}
	if volume != "" {
		parts = append(parts, volume)
	} else if strings.HasPrefix(clean, string(filepath.Separator)) {
		parts = append(parts, string(filepath.Separator))
	}
	if rest == "" {
		return parts
	}
	parts = append(parts, strings.Split(rest, string(filepath.Separator))...)
	return parts
}

func joinCleanPath(parts []string) string {
	if len(parts) == 0 {
		return ""
	}
	volume := ""
	rest := parts
	if len(parts[0]) == 2 && parts[0][1] == ':' {
		volume = parts[0]
		rest = parts[1:]
	} else if parts[0] == string(filepath.Separator) {
		rest = parts[1:]
		return string(filepath.Separator) + filepath.Join(rest...)
	}
	if len(rest) == 0 {
		if volume != "" {
			return volume + string(filepath.Separator)
		}
		return ""
	}
	joined := filepath.Join(rest...)
	if volume != "" {
		return volume + string(filepath.Separator) + joined
	}
	return joined
}

func isFilesystemRoot(path string) bool {
	clean := filepath.Clean(path)
	volume := filepath.VolumeName(clean)
	rest := strings.TrimPrefix(clean, volume)
	if volume == "" {
		return clean == string(filepath.Separator) || clean == "."
	}
	return rest == string(filepath.Separator) || rest == ""
}
