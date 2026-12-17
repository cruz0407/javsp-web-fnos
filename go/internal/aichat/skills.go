package aichat

import (
	"embed"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/httpsrv"
	"javsp-go/internal/sidecar"
)

// Built-in SKILL.md defaults are embedded verbatim from javsp_web/skills.
// CRLF is normalised to LF so catalog sources match Python's text-mode reads.
//
//go:embed skills/*/SKILL.md
var skillFiles embed.FS

// Skill is one entry of ai_skills.catalog().
type Skill struct {
	Name        string
	Description string
	Source      string
	Kind        string
}

// skillMetaRE mirrors ai_skills._metadata's fullmatch regex.
var skillMetaRE = regexp.MustCompile(`(?s)^---\n(.*?)\n---\n(.*)$`)

var skillNameRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`)

// SkillStore owns data/ai-skills.json and the built-in skill defaults
// (ai_skills.py).
type SkillStore struct {
	dataDir string
	mu      sync.Mutex
}

// NewSkillStore creates a skill store rooted at dataDir.
func NewSkillStore(dataDir string) *SkillStore {
	if strings.TrimSpace(dataDir) == "" {
		dataDir = "data"
	}
	return &SkillStore{dataDir: dataDir}
}

func (s *SkillStore) settingsPath() string { return filepath.Join(s.dataDir, "ai-skills.json") }

type skillSettings struct {
	custom   *pyjson.OrderedMap // name -> source (insertion order preserved)
	disabled []string
}

func (s *SkillStore) readSettings() *skillSettings {
	out := &skillSettings{custom: pyjson.NewOrderedMap()}
	raw, err := os.ReadFile(s.settingsPath())
	if err != nil {
		return out
	}
	parsed, err := pyjson.ParseJSON(raw)
	if err != nil {
		return out
	}
	obj, ok := parsed.(*pyjson.OrderedMap)
	if !ok {
		return out
	}
	if custom := obj.Map("custom"); custom != nil {
		out.custom = custom
	}
	if list, ok := obj.Get("disabled"); ok {
		switch disabled := list.(type) {
		case []any:
			for _, item := range disabled {
				if name, ok := item.(string); ok && name != "" {
					out.disabled = append(out.disabled, name)
				}
			}
		case []string:
			out.disabled = append(out.disabled, disabled...)
		}
	}
	return out
}

func (s *SkillStore) writeSettings(settings *skillSettings) error {
	disabled := make([]any, 0, len(settings.disabled))
	for _, name := range settings.disabled {
		disabled = append(disabled, name)
	}
	payload := pyjson.NewOrderedMap().
		Set("custom", settings.custom).
		Set("disabled", disabled)
	text, err := pyjson.EncodePrettyString(payload)
	if err != nil {
		return err
	}
	return sidecar.WriteFileAtomic(s.settingsPath(), []byte(text), 0o644)
}

func (s *SkillStore) isDisabled(settings *skillSettings, name string) bool {
	for _, item := range settings.disabled {
		if item == name {
			return true
		}
	}
	return false
}

func yamlLookup(value any, key string) (any, bool) {
	switch m := value.(type) {
	case *sidecar.OrderedMap:
		return m.Get(key)
	case map[string]any:
		v, ok := m[key]
		return v, ok
	}
	return nil, false
}

// parseSkillMetadata mirrors ai_skills._metadata (exact Chinese errors).
func parseSkillMetadata(source string) (name, description string, err error) {
	parts := skillMetaRE.FindStringSubmatch(source)
	if parts == nil {
		return "", "", &sidecar.AIError{Message: "Skill 需要包含 name、description 的 YAML 头部"}
	}
	metadata, perr := sidecar.ParseYAML(parts[1])
	if perr != nil {
		return "", "", &sidecar.AIError{Message: "Skill 的 YAML 头部格式错误"}
	}
	rawName, ok := yamlLookup(metadata, "name")
	if metadata == nil || !ok {
		return "", "", &sidecar.AIError{Message: "Skill 名称仅支持小写字母、数字和连字符，最多 64 个字符"}
	}
	nameText := ""
	if text, isStr := rawName.(string); isStr {
		nameText = text
	} else {
		nameText = fmt.Sprint(rawName)
	}
	if !skillNameRE.MatchString(nameText) {
		return "", "", &sidecar.AIError{Message: "Skill 名称仅支持小写字母、数字和连字符，最多 64 个字符"}
	}
	rawDesc, hasDesc := yamlLookup(metadata, "description")
	descText, isStr := rawDesc.(string)
	if !hasDesc || !isStr || len([]rune(strings.TrimSpace(descText))) < 1 || len([]rune(strings.TrimSpace(descText))) > 1024 {
		return "", "", &sidecar.AIError{Message: "请提供 1 至 1024 字符的 Skill 描述"}
	}
	if strings.TrimSpace(parts[2]) == "" {
		return "", "", &sidecar.AIError{Message: "Skill 正文不能为空"}
	}
	return nameText, strings.TrimSpace(descText), nil
}

func (s *SkillStore) builtins() []Skill {
	paths, err := skillFiles.ReadDir("skills")
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(paths))
	for _, entry := range paths {
		if entry.IsDir() {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	out := make([]Skill, 0, len(names))
	for _, dir := range names {
		raw, err := skillFiles.ReadFile("skills/" + dir + "/SKILL.md")
		if err != nil {
			continue
		}
		source := strings.ReplaceAll(string(raw), "\r\n", "\n")
		name, description, perr := parseSkillMetadata(source)
		if perr != nil {
			continue
		}
		out = append(out, Skill{Name: name, Description: description, Source: source, Kind: "built-in"})
	}
	return out
}

// Catalog mirrors ai_skills.catalog(): built-ins (minus disabled) in sorted
// directory order, then custom skills in persisted insertion order. A custom
// skill with the same name replaces an earlier entry in place like a Python
// dict assignment.
func (s *SkillStore) Catalog() []Skill {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.catalogLocked()
}

func (s *SkillStore) catalogLocked() []Skill {
	settings := s.readSettings()
	index := map[string]int{}
	out := make([]Skill, 0)
	put := func(key string, skill Skill) {
		if at, ok := index[key]; ok {
			out[at] = skill
			return
		}
		index[key] = len(out)
		out = append(out, skill)
	}
	paths, _ := skillFiles.ReadDir("skills")
	dirs := make([]string, 0, len(paths))
	for _, entry := range paths {
		if entry.IsDir() {
			dirs = append(dirs, entry.Name())
		}
	}
	sort.Strings(dirs)
	for _, dir := range dirs {
		if s.isDisabled(settings, dir) {
			continue
		}
		raw, err := skillFiles.ReadFile("skills/" + dir + "/SKILL.md")
		if err != nil {
			continue
		}
		source := strings.ReplaceAll(string(raw), "\r\n", "\n")
		name, description, perr := parseSkillMetadata(source)
		if perr != nil {
			continue
		}
		put(dir, Skill{Name: name, Description: description, Source: source, Kind: "built-in"})
	}
	for _, key := range settings.custom.Keys() {
		rawSource, _ := settings.custom.Get(key)
		source, ok := rawSource.(string)
		if !ok {
			continue
		}
		name, description, perr := parseSkillMetadata(source)
		if perr != nil {
			continue
		}
		put(key, Skill{Name: name, Description: description, Source: source, Kind: "custom"})
	}
	return out
}

// Read mirrors ai_skills.read.
func (s *SkillStore) Read(name string) (Skill, error) {
	for _, item := range s.Catalog() {
		if item.Name == name {
			return item, nil
		}
	}
	return Skill{}, &sidecar.AIError{Message: "Skill 不存在或已删除"}
}

// Public returns the skill payload in ai_skills.read order.
func (s *SkillStore) Public(skill Skill) *httpsrv.OrderedMap {
	return httpsrv.NewOrderedMap().
		Set("name", skill.Name).
		Set("description", skill.Description).
		Set("source", skill.Source).
		Set("kind", skill.Kind)
}

// SkillCatalog mirrors ai_tools.skill_catalog() (name/description/kind only).
func (s *SkillStore) SkillCatalog() []any {
	items := s.Catalog()
	out := make([]any, 0, len(items))
	for _, item := range items {
		out = append(out, httpsrv.NewOrderedMap().
			Set("name", item.Name).
			Set("description", item.Description).
			Set("kind", item.Kind))
	}
	return out
}

// Save mirrors ai_skills.save.
func (s *SkillStore) Save(source string) (Skill, error) {
	normalized := strings.TrimSpace(strings.ReplaceAll(source, "\r\n", "\n")) + "\n"
	name, _, perr := parseSkillMetadata(normalized)
	if perr != nil {
		return Skill{}, perr
	}
	s.mu.Lock()
	settings := s.readSettings()
	settings.custom.Set(name, normalized)
	total := 0
	for _, key := range settings.custom.Keys() {
		value, _ := settings.custom.Get(key)
		if text, ok := value.(string); ok {
			total += len([]rune(text))
		}
	}
	if settings.custom.Len() > 30 || total > 200000 {
		s.mu.Unlock()
		return Skill{}, &sidecar.AIError{Message: "自定义 Skills 最多 30 项，总内容不能超过 200000 字符"}
	}
	err := s.writeSettings(settings)
	s.mu.Unlock()
	if err != nil {
		return Skill{}, err
	}
	return s.Read(name)
}

// Delete mirrors ai_skills.delete.
func (s *SkillStore) Delete(name string) error {
	if _, err := s.Read(name); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	settings := s.readSettings()
	settings.custom.Delete(name)
	if !s.isDisabled(settings, name) {
		settings.disabled = append(settings.disabled, name)
	}
	return s.writeSettings(settings)
}

// RestoreDefaults mirrors ai_skills.restore_defaults.
func (s *SkillStore) RestoreDefaults() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	settings := s.readSettings()
	settings.disabled = []string{}
	return s.writeSettings(settings)
}
