package crawlerconfig

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
)

// ChoiceBuiltIn / ChoiceCustom are the two explicit version choices.
const (
	ChoiceBuiltIn = "built_in"
	ChoiceCustom  = "custom"
)

// LegacyDistributionSHA256 mirrors crawler_resolution.LEGACY_DISTRIBUTION_SHA256:
// byte-identical bundled builds previously shipped to the NAS. Only files
// matching these hashes may be treated as an unmodified old distribution; name
// suffixes and mtimes are not evidence.
var LegacyDistributionSHA256 = map[string]map[string]bool{
	"airavfix":  {"b47e05d7d3ac50b028b5b43d160d8c9c710decb23e22e39ba30708933251348d": true},
	"jabusfix":  {"c7845c5e43c81c2c300c52c83783075f2f5c59516bfda2c9b330ce2502f0c86e": true},
	"jav321fix": {"1ea488daec1ed32fbb6465947d28f3a1c0e8ec5ddcf21bae0c1ccd854e76f278": true},
	"javdbfix":  {"2499bce54e11ace916433bdc56b742c20e4dd4c1c02ac9c5022749311bf681c0": true},
	"javlibfix": {"05926c88303b6c9402c4173ea6e917ba18025f8cefc43bb94707d81c0c4b63f1": true},
}

// FileSHA256 mirrors crawler_resolution.file_sha256: "" for a missing file.
func FileSHA256(path string) string {
	if strings.TrimSpace(path) == "" {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// ShortSHA256 mirrors crawler_resolution.short_sha256.
func ShortSHA256(digest string) string {
	if len(digest) > 12 {
		return digest[:12]
	}
	return digest
}

// IsLegacyDistribution mirrors crawler_resolution.is_legacy_distribution.
func IsLegacyDistribution(name, digest string) bool {
	if digest == "" {
		return false
	}
	return LegacyDistributionSHA256[name][digest]
}

// readVersion mirrors crawler_resolution._file_version: one disk read feeds
// both the SHA-256 digest and the AST copy scan. Facts are recomputed per read
// (no cross-request cache) so a same-stamp staged rewrite can never leave a
// stale shadow decision behind.
func readVersion(path string) (Version, bool) {
	if strings.TrimSpace(path) == "" {
		return Version{}, false
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return Version{}, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Version{}, false
	}
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	return Version{
		Exists: true, CopyCapable: SourceSupportsCopy(data),
		SHA256: digest, ShortSHA256: ShortSHA256(digest), Path: path,
	}, true
}

// versionFor mirrors crawler_resolution._version.
func versionFor(name, path string, builtIn bool, disabled map[string]bool) Version {
	details, exists := readVersion(path)
	if !exists {
		details = Version{}
	}
	unavailable := builtIn && disabled[name]
	reason := ""
	if !exists {
		reason = "文件不存在"
	} else if unavailable {
		reason = "内置版本已在资料来源中停用"
	}
	details.Available = exists && !unavailable
	details.Reason = reason
	return details
}

// Decision is a stored same-name version choice (crawler-settings.json).
type Decision struct {
	Choice          string
	Explicit        bool
	Origin          string
	BuiltInSHA256   string
	CustomSHA256    string
	EffectiveSHA256 string
	Warning         string
	Raw             map[string]any
}

// normalizeDecision mirrors crawler_resolution._normalize_decision.
func normalizeDecision(raw map[string]any) Decision {
	if raw == nil {
		return Decision{}
	}
	choice, _ := raw["choice"].(string)
	if choice != ChoiceBuiltIn && choice != ChoiceCustom {
		return Decision{}
	}
	explicit, _ := raw["explicit"].(bool)
	return Decision{
		Choice: choice, Explicit: explicit,
		Origin: asString(raw["origin"]), BuiltInSHA256: asString(raw["built_in_sha256"]),
		CustomSHA256: asString(raw["custom_sha256"]), EffectiveSHA256: asString(raw["effective_sha256"]),
		Warning: asString(raw["warning"]), Raw: raw,
	}
}

func asString(value any) string {
	if value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	return fmt.Sprint(value)
}

// Resolution is the single answer for a crawler name (resolve_source result).
type Resolution struct {
	Name          string
	Conflict      bool
	Choice        string
	Explicit      bool
	Origin        string
	Available     bool
	EffectivePath string
	Reason        string
	Warning       string
	BuiltIn       Version
	Custom        Version
}

// ResolveSource mirrors crawler_resolution.resolve_source: the one effective
// file for name and why it was chosen.
//
//   - an explicit version choice always wins;
//   - every un-explicit same-name conflict uses the bundled version whenever it
//     is loadable, regardless of the custom file's age or origin;
//   - a persisted non-explicit decision is recomputed under the current policy;
//   - only a missing or disabled bundled version falls back to custom, with a
//     visible warning; explicit choices never silently switch.
func ResolveSource(name string, builtIns, custom map[string]string, disabled map[string]bool, decision map[string]any) Resolution {
	builtPath, hasBuilt := builtIns[name]
	customPath, hasCustom := custom[name]
	built := versionFor(name, builtPath, true, disabled)
	user := versionFor(name, customPath, false, nil)
	conflict := hasBuilt && hasCustom
	stored := normalizeDecision(decision)
	explicit := stored.Explicit
	choice := ""
	if explicit {
		choice = stored.Choice
	}
	origin := ""
	switch {
	case hasCustom && !hasBuilt:
		origin = "only_custom"
	case hasBuilt && !hasCustom:
		origin = "only_built_in"
	}
	warning := ""
	reason := ""
	var available bool
	var path string
	if !conflict {
		if explicit {
			// An explicit version that disappeared must fail loudly, not fall
			// through to the only remaining file.
			switch {
			case choice == ChoiceCustom && !hasCustom:
				available, path, reason = false, "", "已选择自定义版本，但文件不存在"
			case choice == ChoiceBuiltIn && !hasBuilt:
				available, path, reason = false, "", "已选择内置版本，但文件不存在"
			case choice == ChoiceCustom:
				available, path, reason = user.Available, customPath, user.Reason
			default:
				available, path, reason = built.Available, builtPath, built.Reason
			}
			origin = "explicit"
		} else if hasCustom {
			choice, available, path, reason = ChoiceCustom, user.Available, customPath, user.Reason
		} else if hasBuilt {
			choice, available, path, reason = ChoiceBuiltIn, built.Available, builtPath, built.Reason
		} else {
			choice, available, path, reason = "", false, "", "未注册或文件缺失"
		}
	} else {
		switch {
		case explicit:
			origin = "explicit"
			if choice == ChoiceBuiltIn {
				path, available, reason = builtPath, built.Available, built.Reason
			} else {
				path, available, reason = customPath, user.Available, user.Reason
			}
		case built.Available:
			choice, origin = ChoiceBuiltIn, "default_built_in"
			path, available = builtPath, true
			switch {
			case built.SHA256 != "" && built.SHA256 == user.SHA256:
				origin = "identical"
				warning = "自定义文件与内置版本字节相同，使用内置版本。"
			case IsLegacyDistribution(name, user.SHA256):
				origin = "legacy_distributed"
				warning = "自定义文件是随旧版分发的未修改副本，默认使用镜像内置版本；可在资料来源中切换。"
			default:
				warning = "检测到同名自定义脚本，默认使用镜像内置版本；可在资料来源中切换。"
			}
		case user.Available:
			choice, origin = ChoiceCustom, "auto_custom_built_in_unavailable"
			path, available = customPath, true
			warning = "内置版本已停用或缺失，自动使用自定义版本；内置版本不会被重新启用。"
		default:
			choice, origin = ChoiceBuiltIn, "default_built_in"
			path, available = builtPath, false
			reason = built.Reason
			if reason == "" {
				reason = "内置版本不可用"
			}
		}
	}
	if available {
		reason = ""
	}
	resolvedPath := ""
	if path != "" {
		resolvedPath = path
	}
	return Resolution{
		Name: name, Conflict: conflict, Choice: choice, Explicit: explicit, Origin: origin,
		Available: available && path != "", EffectivePath: resolvedPath, Reason: reason,
		Warning: warning, BuiltIn: built, Custom: user,
	}
}

// SourceChoiceMap mirrors crawler_resolution.source_choice_map.
func SourceChoiceMap(names []string, builtIns, custom map[string]string, disabled map[string]bool, decisions map[string]map[string]any) map[string]string {
	result := map[string]string{}
	for _, name := range names {
		_, inCustom := custom[name]
		_, inBuilt := builtIns[name]
		if !inCustom && !inBuilt {
			continue
		}
		resolution := ResolveSource(name, builtIns, custom, disabled, decisions[name])
		if resolution.Choice != "" {
			result[name] = resolution.Choice
		}
	}
	return result
}

// disableSet normalizes map[string]bool inputs.
func disableSet(disabled map[string]bool) map[string]bool {
	if disabled == nil {
		return map[string]bool{}
	}
	return disabled
}
