package provider

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"javsp-go/internal/crawlerconfig"
)

type fakeProvider struct {
	name string
}

func (f *fakeProvider) Name() string { return f.name }
func (f *fakeProvider) Site() string { return crawlerconfig.CrawlerSite(f.name) }
func (f *fakeProvider) Parse(ctx context.Context, m *MovieInfo) error {
	m.Title = StrPtr("parsed")
	return nil
}

func TestBuiltInNamesMatchCrawlerConfigManifest(t *testing.T) {
	vendorWeb := filepath.Join("..", "..", "..", "vendor", "JavSP", "javsp", "web")
	fromDisk := BuiltInNamesFromDisk(vendorWeb)
	if len(fromDisk) != 20 {
		t.Fatalf("disk built-ins = %d (%v), want 20", len(fromDisk), fromDisk)
	}
	if !reflect.DeepEqual(BuiltInNames, fromDisk) {
		t.Fatalf("BuiltInNames drifted from crawlerconfig manifest\ngot:  %v\nwant: %v", BuiltInNames, fromDisk)
	}
	if crawlerconfig.CrawlerSite("javlibfix") != "javlib" {
		t.Fatal("same-site collapse broken")
	}
}

func TestRegistryExplicitRegistration(t *testing.T) {
	reg := NewRegistry()
	if len(reg.Names()) != 0 {
		t.Fatal("fresh registry must not auto-register built-ins (explicit RegisterAll only)")
	}
	calls := 0
	err := reg.RegisterAll(
		NamedFactory{Name: "jav321fix", Factory: func(Deps) (Provider, error) {
			calls++
			return &fakeProvider{name: "jav321fix"}, nil
		}},
		NamedFactory{Name: "airavfix", Factory: func(Deps) (Provider, error) {
			return &fakeProvider{name: "airavfix"}, nil
		}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(reg.Names(), []string{"airavfix", "jav321fix"}) {
		t.Fatalf("Names = %v", reg.Names())
	}
	reg.SetDeps(Deps{})
	got, err := reg.Get("jav321fix")
	if err != nil || got.Name() != "jav321fix" {
		t.Fatalf("Get = %v, %v", got, err)
	}
	if calls != 1 {
		t.Fatalf("factory calls = %d, want 1 (cached)", calls)
	}
	// Range is sorted and stops when fn returns false.
	var visited []string
	if err := reg.Range(func(name string, p Provider) bool {
		visited = append(visited, name+":"+p.Name())
		return len(visited) < 2
	}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(visited, []string{"airavfix:airavfix", "jav321fix:jav321fix"}) {
		t.Fatalf("Range visited = %v", visited)
	}
	// Duplicate / invalid / retired names fail.
	if err := reg.Register("airavfix", func(Deps) (Provider, error) { return nil, nil }); err == nil {
		t.Fatal("duplicate registration accepted")
	}
	if err := reg.Register("BadName", func(Deps) (Provider, error) { return nil, nil }); err == nil {
		t.Fatal("invalid name accepted")
	}
	if err := reg.Register("javbus", func(Deps) (Provider, error) { return nil, nil }); err == nil {
		t.Fatal("retired name accepted")
	}
	// Atomic RegisterAll: nothing registered when one entry is invalid.
	before := reg.Names()
	if err := reg.RegisterAll(
		NamedFactory{Name: "avsox", Factory: func(Deps) (Provider, error) { return &fakeProvider{name: "avsox"}, nil }},
		NamedFactory{Name: "avsox", Factory: func(Deps) (Provider, error) { return &fakeProvider{name: "avsox"}, nil }},
	); err == nil {
		t.Fatal("duplicate RegisterAll accepted")
	}
	if !reflect.DeepEqual(reg.Names(), before) {
		t.Fatal("failed RegisterAll partially registered entries")
	}
	// RegisterProvider static path.
	static := NewRegistry()
	if err := static.RegisterProvider(&fakeProvider{name: "avwiki"}); err != nil {
		t.Fatal(err)
	}
	if _, err := static.Get("avwiki"); err != nil {
		t.Fatal(err)
	}
}

func TestMigrateSelectionMatchesPythonSemantics(t *testing.T) {
	builtIns := map[string]string{
		"javlibfix": "x", "javlib": "x", "airavfix": "x", "jav321fix": "x",
		"jabusfix": "x", "dl_getchu": "x",
	}
	opts := ResolveOptions{BuiltIns: builtIns, Custom: map[string]string{}, Disabled: map[string]bool{}}
	groups := []SelectionGroup{
		{Group: "normal", Names: []string{"javbus", "javlibfix", "javlib", "airavfix", "airavfix", "avsox", "javdb"}},
		{Group: "getchu", Names: []string{"dl_getchu"}},
	}
	migrated, warnings := MigrateSelection(groups, opts)
	if !reflect.DeepEqual(migrated[0].Names, []string{"jabusfix", "javlibfix", "airavfix"}) {
		t.Fatalf("normal = %v", migrated[0].Names)
	}
	if !reflect.DeepEqual(migrated[1].Names, []string{"dl_getchu"}) {
		t.Fatalf("getchu = %v", migrated[1].Names)
	}
	expectedWarnings := []string{
		"爬虫 javdb 已退役，替代来源 javdbfix 不可用，已跳过。",
		"爬虫 javlib 与 javlibfix 使用同一站点，已保留排序靠前的 javlibfix。",
	}
	if !reflect.DeepEqual(warnings, expectedWarnings) {
		t.Fatalf("warnings = %v, want %v", warnings, expectedWarnings)
	}
	// Explicit built_in choice disables custom fallback; custom choice requires file.
	withCustom := ResolveOptions{
		BuiltIns: builtIns,
		Custom:   map[string]string{"airavfix": "custom.py"},
		Disabled: map[string]bool{"airavfix": true},
	}
	migrated, _ = MigrateSelection([]SelectionGroup{{Group: "normal", Names: []string{"airavfix"}}}, withCustom)
	if !reflect.DeepEqual(migrated[0].Names, []string{"airavfix"}) {
		t.Fatalf("disabled built-in with custom fallback = %v", migrated[0].Names)
	}
	explicitBuiltIn := withCustom
	explicitBuiltIn.Choices = map[string]string{"airavfix": "built_in"}
	migrated, _ = MigrateSelection([]SelectionGroup{{Group: "normal", Names: []string{"airavfix"}}}, explicitBuiltIn)
	if len(migrated[0].Names) != 0 {
		t.Fatalf("explicit disabled built_in should drop source, got %v", migrated[0].Names)
	}
	// Map convenience preserves group order.
	selection, _ := MigrateSelectionMap(map[string][]string{
		"normal": {"javbus"}, "getchu": {"dl_getchu"},
	}, []string{"normal", "getchu"}, opts)
	if !reflect.DeepEqual(selection["normal"], []string{"jabusfix"}) {
		t.Fatalf("map migration = %v", selection)
	}
	tmp := t.TempDir()
	builtFile := filepath.Join(tmp, "built.py")
	customFile := filepath.Join(tmp, "custom.py")
	_ = os.WriteFile(builtFile, []byte("def parse_data(movie): pass\n"), 0o644)
	_ = os.WriteFile(customFile, []byte("def parse_data(movie):\n    pass\n"), 0o644)
	files := ResolveOptions{
		BuiltIns: map[string]string{"airavfix": builtFile},
		Custom:   map[string]string{"airavfix": customFile},
		Disabled: map[string]bool{"airavfix": true},
	}
	res := ResolveSource("airavfix", files)
	if res.Choice != crawlerconfig.ChoiceCustom || !res.Available {
		t.Fatalf("ResolveSource wrapper = %+v", res)
	}
	if !strings.Contains(res.Warning, "内置版本已停用或缺失") {
		t.Fatalf("unexpected warning: %q", res.Warning)
	}
	enabled := files
	enabled.Disabled = map[string]bool{}
	res = ResolveSource("airavfix", enabled)
	if res.Choice != crawlerconfig.ChoiceBuiltIn || res.Origin != "default_built_in" {
		t.Fatalf("default built-in resolution = %+v", res)
	}
}
