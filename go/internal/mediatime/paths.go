package mediatime

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// Query keeps roles separate, even if the display layer has pruned missing paths.
type Query struct {
	Paths, Output, Inputs []string
	Remote                bool
}

func Candidates(organized, inputs []string, saveDir, name, input string) Query {
	q := Query{Paths: organized, Inputs: append([]string(nil), inputs...)}
	if video(input) {
		q.Inputs = append(q.Inputs, input)
	}
	if name != "" && !strings.ContainsAny(name, `/\`) && video(name) {
		if saveDir != "" {
			q.Output = []string{filepath.Join(saveDir, name)}
		}
		if input != "" && !video(input) {
			q.Inputs = append(q.Inputs, filepath.Join(input, name))
		}
	}
	return q
}
func video(p string) bool {
	ext := strings.ToLower(filepath.Ext(p))
	if ext == "" || !strings.Contains(" .3gp .avi .f4v .flv .iso .m2ts .m4v .mkv .mov .mp4 .mpeg .rm .rmvb .ts .vob .webm .wmv .mpg ", " "+ext+" ") {
		return false
	}
	s := strings.ToLower(strings.TrimSuffix(filepath.Base(p), filepath.Ext(p)))
	for _, suffix := range []string{"-preview", ".preview", "_preview", ".bak", ".part", "-trailer", ".backup"} {
		if strings.HasSuffix(s, suffix) {
			return false
		}
	}
	return !strings.Contains(strings.ToLower(filepath.ToSlash(p)), "/.javsp")
}

type mapping struct {
	Source string `json:"source_path"`
	Target string `json:"target_path"`
}
type layout struct {
	Maps  []mapping
	Roots []string
}

func loadLayout(dir string) layout {
	var l layout
	if raw, e := os.ReadFile(filepath.Join(dir, "path-mappings.json")); e == nil {
		var obj struct {
			Mappings []mapping `json:"mappings"`
		}
		if json.Unmarshal(raw, &obj) == nil {
			l.Maps = obj.Mappings
		} else {
			_ = json.Unmarshal(raw, &l.Maps)
		}
	}
	for _, pair := range strings.Split(os.Getenv("JAVSP_FNOS_PATH_MAP"), ",") {
		if local, host, ok := strings.Cut(pair, "="); ok {
			l.Maps = append(l.Maps, mapping{host, local})
		}
	}
	for _, root := range strings.FieldsFunc(os.Getenv("JAVSP_FNOS_MEDIA_DIRS"), func(r rune) bool { return r == ',' || r == ';' || r == '\n' || r == ':' && runtime.GOOS != "windows" }) {
		root = strings.TrimSpace(root)
		if filepath.IsAbs(root) {
			l.Roots = append(l.Roots, canonical(root))
		}
	}
	if root := strings.TrimSpace(os.Getenv("JAVSP_REPAIR_ROOT")); filepath.IsAbs(root) {
		l.Roots = append(l.Roots, canonical(root))
	}
	for i, m := range l.Maps {
		l.Maps[i] = mapping{slash(m.Source), slash(m.Target)}
	}
	return l
}
func slash(p string) string {
	return strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(p), `\`, "/"), "/")
}
func canonical(p string) string {
	p = filepath.Clean(p)
	if runtime.GOOS == "windows" {
		p = strings.ToLower(p)
	}
	return p
}
func below(p, root string) bool {
	rel, e := filepath.Rel(root, p)
	return e == nil && filepath.IsLocal(rel)
}
func (l layout) path(raw string) string {
	raw = slash(raw)
	if raw == "" || strings.Contains("/"+raw+"/", "/../") || !video(raw) {
		return ""
	}
	best := 0
	var matched []string
	for _, m := range l.Maps {
		if m.Source == "" || m.Target == "" || len(m.Source) < best || !strings.HasPrefix(raw, m.Source+"/") {
			continue
		}
		if len(m.Source) > best {
			matched = nil
			best = len(m.Source)
		}
		matched = append(matched, canonical(filepath.FromSlash(m.Target+raw[best:])))
	}
	p := canonical(filepath.FromSlash(raw))
	if len(matched) > 0 {
		sort.Strings(matched)
		p = matched[0]
		for _, alt := range matched[1:] {
			if alt != p {
				a, e := os.Stat(p)
				b, f := os.Stat(alt)
				if e != nil || f != nil || !os.SameFile(a, b) {
					return ""
				}
			}
		}
	}
	if !filepath.IsAbs(p) {
		return ""
	}
	if len(l.Roots) > 0 {
		for _, root := range l.Roots {
			if below(p, root) {
				return p
			}
		}
		for _, m := range l.Maps {
			if below(p, filepath.FromSlash(m.Target)) {
				return p
			}
		}
		return ""
	}
	return p
}
func (l layout) groups(q Query) [][]string {
	var groups [][]string
	seen := map[string]bool{}
	for _, role := range [][]string{q.Paths, q.Output, q.Inputs} {
		var paths []string
		for _, s := range role {
			if q.Remote {
				mapped := false
				for _, m := range l.Maps {
					if m.Source != "" && m.Target != "" && strings.HasPrefix(slash(s), m.Source+"/") {
						mapped = true
						break
					}
				}
				if !mapped {
					continue
				}
			}
			if p := l.path(s); p != "" && !seen[p] {
				seen[p] = true
				paths = append(paths, p)
			}
		}
		if len(paths) > 0 {
			sort.Strings(paths)
			groups = append(groups, paths)
		}
	}
	return groups
}
