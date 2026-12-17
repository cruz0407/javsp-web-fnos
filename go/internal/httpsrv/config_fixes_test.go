package httpsrv

import (
	"testing"
)

// TestParseYAMLAcceptsPyYAMLUnindentedSequences covers the B4c fix: PyYAML's
// safe_dump writes block sequences at the same column as their parent key
// ("key:\n- item"); ParseYAML now re-indents those runs so a YAML preset
// produced by the Python side parses here too.
func TestParseYAMLAcceptsPyYAMLUnindentedSequences(t *testing.T) {
	content := "crawler:\n  selection:\n    normal:\n    - javbus\n    - javdb\n    - jav321\n  required_keys:\n  - cover\n  - title\n"
	parsed, err := ParseYAML(content)
	if err != nil {
		t.Fatalf("ParseYAML: %v", err)
	}
	root, ok := parsed.(*OrderedMap)
	if !ok {
		t.Fatalf("type %T", parsed)
	}
	crawler := root.Map("crawler")
	if crawler == nil {
		t.Fatalf("crawler missing: %v", parsed)
	}
	selection := crawler.Map("selection")
	if selection == nil {
		t.Fatalf("selection missing")
	}
	normal := selection.List("normal")
	if len(normal) != 3 || normal[0] != "javbus" || normal[2] != "jav321" {
		t.Fatalf("normal=%v", normal)
	}
	required := crawler.List("required_keys")
	if len(required) != 2 || required[0] != "cover" || required[1] != "title" {
		t.Fatalf("required_keys=%v", required)
	}

	// Nested maps inside unindented list items need another pass.
	nested := "crawler:\n  selection:\n    normal:\n    - name: javbus\n      list:\n      - javbus\n      - javbus_mirror\n"
	parsed, err = ParseYAML(nested)
	if err != nil {
		t.Fatalf("nested ParseYAML: %v", err)
	}
	root = parsed.(*OrderedMap)
	items := root.Map("crawler").Map("selection").List("normal")
	if len(items) != 1 {
		t.Fatalf("normal=%v", items)
	}
	item, ok := items[0].(*OrderedMap)
	if !ok {
		t.Fatalf("item type %T", items[0])
	}
	if item.String("name") != "javbus" {
		t.Fatalf("item=%v", item.String("name"))
	}
	if list := item.List("list"); len(list) != 2 || list[1] != "javbus_mirror" {
		t.Fatalf("nested list=%v", item.List("list"))
	}

	// The already-indented form (Go's DumpYAML) keeps working.
	indented := "scanner:\n  ignored_id_pattern:\n    - '^FC2'\n    - '^XXX'\n"
	parsed, err = ParseYAML(indented)
	if err != nil {
		t.Fatalf("indented ParseYAML: %v", err)
	}
	if list := parsed.(*OrderedMap).Map("scanner").List("ignored_id_pattern"); len(list) != 2 {
		t.Fatalf("indented list=%v", list)
	}

	// Error coordinates still point at the original line (normalization never
	// adds or removes lines).
	bad := "crawler:\n  selection:\n    normal:\n    - javbus\n  broken: [a,,b]\n"
	if _, err = ParseYAML(bad); err == nil {
		t.Fatal("malformed flow list accepted")
	} else if err.Line != 5 {
		t.Fatalf("error line=%d want 5 (%v)", err.Line, err)
	}
}

// TestValidateConfigDataCopywritingRule covers the second B4c fix: the
// pydantic-level copywriting rule (translate requires fetch) now lives in the
// shared validator instead of only in the presets package. The rule is checked
// against the real vendor config tree so the required groups are present.
func TestValidateConfigDataCopywritingRule(t *testing.T) {
	base := loadVendorConfig(t)
	if err := ValidateConfigData(base); err != nil {
		// A translate=true/fetch=false vendor default would already fail here;
		// make the precondition explicit so a vendor change is noticed.
		t.Fatalf("vendor config rejected: %v", err)
	}

	withCopywriting := func(fetch, translate bool) *OrderedMap {
		copied := base.Clone()
		copywriting := base.Map("copywriting")
		if copywriting == nil {
			t.Fatal("vendor config has no copywriting group")
		}
		updated := copywriting.Clone().Set("fetch", fetch).Set("translate", translate)
		copied.Set("copywriting", updated)
		return copied
	}

	if err := ValidateConfigData(withCopywriting(false, false)); err != nil {
		t.Fatalf("translate=false rejected: %v", err)
	}
	if err := ValidateConfigData(withCopywriting(true, true)); err != nil {
		t.Fatalf("translate+fetch rejected: %v", err)
	}
	err := ValidateConfigData(withCopywriting(false, true))
	if err == nil {
		t.Fatal("translate without fetch accepted")
	}
	const want = "配置校验失败: 配置：翻译影片简介前请先启用抓取 DMM/FANZA 日文简介"
	if err.Error() != want {
		t.Fatalf("error=%q want %q", err.Error(), want)
	}
}
