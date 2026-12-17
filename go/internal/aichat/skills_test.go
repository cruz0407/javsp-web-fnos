package aichat

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSkillsBuiltInDefaultsMatchPythonCatalog(t *testing.T) {
	store := NewSkillStore(t.TempDir())
	catalog := store.Catalog()
	want := []string{
		"javsp-author-crawlers", "javsp-develop", "javsp-github-release", "javsp-scrape",
		"javsp-settings", "javsp-translate", "javsp-use-crawlers",
	}
	if len(catalog) != len(want) {
		t.Fatalf("builtin skills = %d want %d", len(catalog), len(want))
	}
	for i, name := range want {
		if catalog[i].Name != name || catalog[i].Kind != "built-in" || catalog[i].Description == "" {
			t.Errorf("skill[%d] = %+v want name %q", i, catalog[i], name)
		}
		if !strings.HasPrefix(catalog[i].Source, "---\nname: "+name+"\n") {
			t.Errorf("skill %s source header = %q", name, firstLine(catalog[i].Source))
		}
		if strings.Contains(catalog[i].Source, "\r") {
			t.Errorf("skill %s source must use LF line endings", name)
		}
	}
}

func firstLine(text string) string {
	if idx := strings.IndexByte(text, '\n'); idx >= 0 {
		return text[:idx]
	}
	return text
}

func TestSkillMetadataValidationMessages(t *testing.T) {
	cases := map[string]string{
		"not a skill": "Skill 需要包含 name、description 的 YAML 头部",
		"---\nname: Bad_Name\ndescription: x\n---\n\nbody": "Skill 名称仅支持小写字母、数字和连字符，最多 64 个字符",
		"---\nname: ok\ndescription: \"\"\n---\n\nbody":    "请提供 1 至 1024 字符的 Skill 描述",
		"---\nname: ok\ndescription: desc\n---\n\n   ":     "Skill 正文不能为空",
		"---\nname: [\ndescription: x\n---\n\nbody":        "Skill 的 YAML 头部格式错误",
	}
	for source, want := range cases {
		if _, _, err := parseSkillMetadata(source); err == nil || err.Error() != want {
			t.Errorf("metadata(%q) error=%v want %q", source, err, want)
		}
	}
}

func TestSkillSaveDeleteRestoreAndLimits(t *testing.T) {
	dir := t.TempDir()
	store := NewSkillStore(dir)
	source := "---\nname: local-rule\r\ndescription: Test rule\r\n---\r\n\r\nKeep verified metadata.\r\n"
	saved, err := store.Save(source)
	if err != nil {
		t.Fatalf("save skill: %v", err)
	}
	wantSource := strings.ReplaceAll(source, "\r\n", "\n")
	if saved.Source != wantSource || saved.Kind != "custom" || saved.Description != "Test rule" {
		t.Fatalf("saved = %+v", saved)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "ai-skills.json"))
	if err != nil || !strings.Contains(string(raw), `"local-rule"`) {
		t.Fatalf("ai-skills.json = %s (%v)", raw, err)
	}
	got, err := store.Read("local-rule")
	if err != nil || got.Source != wantSource {
		t.Fatalf("read = %+v (%v)", got, err)
	}
	edited := strings.ReplaceAll(wantSource, "Keep verified metadata.", "Preserve existing fields.")
	if _, err := store.Save(edited); err != nil {
		t.Fatalf("edit skill: %v", err)
	}
	got, _ = store.Read("local-rule")
	if !strings.Contains(got.Source, "Preserve existing") {
		t.Fatalf("edited source = %q", got.Source)
	}
	if err := store.Delete("local-rule"); err != nil {
		t.Fatalf("delete custom: %v", err)
	}
	if _, err := store.Read("local-rule"); err == nil || err.Error() != "Skill 不存在或已删除" {
		t.Fatalf("read deleted error = %v", err)
	}
	// Deleting a built-in hides it until restore-defaults.
	if err := store.Delete("javsp-scrape"); err != nil {
		t.Fatalf("delete built-in: %v", err)
	}
	for _, item := range store.Catalog() {
		if item.Name == "javsp-scrape" {
			t.Fatal("disabled built-in still listed")
		}
	}
	if err := store.RestoreDefaults(); err != nil {
		t.Fatalf("restore defaults: %v", err)
	}
	found := false
	for _, item := range store.Catalog() {
		if item.Name == "javsp-scrape" {
			found = true
		}
	}
	if !found {
		t.Fatal("restore-defaults did not restore javsp-scrape")
	}
}

func TestSkillCustomLimit(t *testing.T) {
	store := NewSkillStore(t.TempDir())
	for i := 0; i < 30; i++ {
		name := "skill-" + string(rune('a'+i%26)) + "-" + itoa(i)
		source := "---\nname: " + name + "\ndescription: x\n---\n\nbody\n"
		if _, err := store.Save(source); err != nil {
			t.Fatalf("save %d: %v", i, err)
		}
	}
	extra := "---\nname: overflow\ndescription: x\n---\n\nbody\n"
	if _, err := store.Save(extra); err == nil || err.Error() != "自定义 Skills 最多 30 项，总内容不能超过 200000 字符" {
		t.Fatalf("31st skill error = %v", err)
	}
}
