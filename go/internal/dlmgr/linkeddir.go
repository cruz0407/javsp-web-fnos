package dlmgr

import (
	"fmt"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// cleanDirValue normalizes a POSIX-style or Windows drive absolute path while
// keeping the slash form (safe for service-side paths and comparisons).
func cleanDirValue(value string) string {
	trimmed := strings.TrimSpace(strings.ReplaceAll(value, "\\", "/"))
	if trimmed == "" {
		return ""
	}
	if len(trimmed) >= 2 && trimmed[1] == ':' {
		return path.Clean(trimmed)
	}
	return path.Clean("/" + strings.TrimPrefix(trimmed, "/"))
}

func isAbsServiceDir(value string) bool {
	if value == "" {
		return false
	}
	if strings.HasPrefix(value, "/") {
		return true
	}
	return len(value) >= 3 && value[1] == ':' && value[2] == '/'
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// splitMediaDirs splits JAVSP_FNOS_MEDIA_DIRS the same way fnos_bridge does
// (":" separator) while preserving a Windows drive-letter prefix.
func splitMediaDirs(raw string) []string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	parts := strings.Split(trimmed, ":")
	merged := make([]string, 0, len(parts))
	for i := 0; i < len(parts); i++ {
		part := parts[i]
		if len(part) == 1 && isASCIIAlpha(part[0]) && i+1 < len(parts) &&
			(strings.HasPrefix(parts[i+1], "/") || strings.HasPrefix(parts[i+1], "\\")) {
			merged = append(merged, part+":"+parts[i+1])
			i++
			continue
		}
		merged = append(merged, part)
	}
	out := make([]string, 0, len(merged))
	for _, part := range merged {
		if value := cleanDirValue(part); value != "" {
			out = append(out, value)
		}
	}
	return out
}

// parsePathMap mirrors fnos_bridge config.parse_path_map: comma separated
// container=host entries.
func parsePathMap(value string) map[string]string {
	mapping := map[string]string{}
	for _, pair := range strings.Split(value, ",") {
		pair = strings.TrimSpace(pair)
		eq := strings.Index(pair, "=")
		if pair == "" || eq < 0 {
			continue
		}
		container := cleanDirValue(pair[:eq])
		host := cleanDirValue(pair[eq+1:])
		if container != "" && host != "" {
			mapping[container] = host
		}
	}
	return mapping
}

func envOrDefault(getenv func(string) string, name, fallback string) string {
	if getenv != nil {
		if value := strings.TrimSpace(getenv(name)); value != "" {
			return value
		}
	}
	return fallback
}

// deriveLinkedDir computes the single linkage directory from the existing fnOS
// scrape root (JAVSP_FNOS_MEDIA_DIRS) and host path map (JAVSP_FNOS_PATH_MAP).
// Production: /video <-> /vol1/1000/飞牛影视/11.
func deriveLinkedDir(getenv func(string) string) (LinkedDir, error) {
	rawDirs := envOrDefault(getenv, "JAVSP_FNOS_MEDIA_DIRS", "/video")
	dirs := splitMediaDirs(rawDirs)
	unique := make([]string, 0, len(dirs))
	seen := map[string]bool{}
	for _, dir := range dirs {
		if dir == "" || seen[dir] {
			continue
		}
		seen[dir] = true
		unique = append(unique, dir)
	}
	if len(unique) == 0 {
		return LinkedDir{}, fmt.Errorf("未配置刮削根目录（JAVSP_FNOS_MEDIA_DIRS），无法推导联动目录")
	}
	if len(unique) > 1 {
		sort.Strings(unique)
		return LinkedDir{}, fmt.Errorf("检测到多个刮削根目录（%s），无法唯一确定联动目录，请只保留一个媒体根后重试", strings.Join(unique, "、"))
	}
	localDir := unique[0]
	rawMap := envOrDefault(getenv, "JAVSP_FNOS_PATH_MAP", "/video=/vol1/1000/飞牛影视")
	pathMap := parsePathMap(rawMap)
	bestContainer := ""
	bestHost := ""
	for container, host := range pathMap {
		if !withinServiceRoot(localDir, container) {
			continue
		}
		if len(container) > len(bestContainer) {
			bestContainer = container
			bestHost = host
		}
	}
	if bestContainer == "" || bestHost == "" {
		return LinkedDir{}, fmt.Errorf("刮削根目录 %s 缺少宿主机路径映射（JAVSP_FNOS_PATH_MAP），无法推导联动目录", localDir)
	}
	suffix := strings.TrimPrefix(localDir, bestContainer)
	hostDir := cleanDirValue(bestHost + suffix)
	if hostDir == "" || !isAbsServiceDir(hostDir) {
		return LinkedDir{}, fmt.Errorf("宿主机路径映射结果无效: %s", hostDir)
	}
	return LinkedDir{LocalPath: localDir, ServicePath: hostDir}, nil
}

// resolveApprovedLocal maps the Guangyapan-confirmed directory back to the
// JavSP-side path. The approval usually echoes proposed_service; if the
// administrator chose another directory it must still be derivable from the
// existing scrape root / host path map.
func resolveApprovedLocal(approvedService string, proposed LinkedDir, getenv func(string) string) (string, error) {
	approved := cleanDirValue(approvedService)
	if approved == "" {
		return cleanLocalPath(proposed.LocalPath), nil
	}
	proposedService := cleanDirValue(proposed.ServicePath)
	proposedLocal := cleanLocalPath(proposed.LocalPath)
	if proposedService != "" && approved == proposedService {
		return proposedLocal, nil
	}
	if proposedService != "" && withinServiceRoot(approved, proposedService) {
		relative := strings.TrimPrefix(strings.TrimPrefix(approved, proposedService), "/")
		if relative == "" {
			return proposedLocal, nil
		}
		return cleanLocalPath(filepath.Join(proposedLocal, filepath.FromSlash(relative))), nil
	}
	pathMap := parsePathMap(envOrDefault(getenv, "JAVSP_FNOS_PATH_MAP", "/video=/vol1/1000/飞牛影视"))
	bestHost := ""
	bestLocal := ""
	for localContainer, host := range pathMap {
		if !withinServiceRoot(approved, host) {
			continue
		}
		if len(host) > len(bestHost) {
			bestHost = host
			bestLocal = localContainer
		}
	}
	if bestHost == "" || bestLocal == "" {
		return "", fmt.Errorf("光鸭批准的联动目录不在现有刮削路径映射内: %s", approved)
	}
	suffix := strings.TrimPrefix(approved, bestHost)
	return cleanLocalPath(filepath.Join(bestLocal, filepath.FromSlash(strings.TrimPrefix(suffix, "/")))), nil
}
