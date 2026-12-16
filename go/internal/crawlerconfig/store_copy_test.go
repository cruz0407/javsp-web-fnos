package crawlerconfig

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"javsp-go/internal/tasks"
)

func newTestStore(t *testing.T) (*Store, string) {
	t.Helper()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(filepath.Join(dataDir, tasks.DirCrawlers), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	return NewStore(dataDir, tasks.NewDataStore(dataDir)), root
}

func TestEnsureSameNameDecisionsAutoThenStable(t *testing.T) {
	store, root := newTestStore(t)
	builtPath := writeCrawlerFile(t, filepath.Join(root, "built", "javdbfix.py"), "built-in", true)
	customPath := writeCrawlerFile(t, filepath.Join(root, "custom", "javdbfix.py"), "custom", true)
	built := map[string]string{"javdbfix": builtPath}
	custom := map[string]string{"javdbfix": customPath}
	var resets []string
	reset := func(name string) { resets = append(resets, name) }

	warnings := store.EnsureSameNameDecisions(built, custom, nil, reset)
	if len(warnings) == 0 {
		t.Fatalf("expected a same-name warning")
	}
	if len(resets) != 1 || resets[0] != "javdbfix" {
		t.Fatalf("reset calls = %v", resets)
	}
	store.EnsureSameNameDecisions(built, custom, nil, reset)
	if len(resets) != 1 {
		t.Fatalf("second pass must not reset again: %v", resets)
	}
	choices := store.SameNameChoices()
	decision := choices["javdbfix"]
	if decision["choice"] != ChoiceBuiltIn || decision["explicit"] != false || decision["origin"] != "default_built_in" {
		t.Fatalf("decision = %v", decision)
	}
	if decision["built_in_sha256"] != FileSHA256(builtPath) {
		t.Fatalf("built_in_sha256 = %v", decision["built_in_sha256"])
	}
}

func TestEnsureSameNameDecisionsMigratesPersistedNonExplicitCustom(t *testing.T) {
	store, root := newTestStore(t)
	builtPath := writeCrawlerFile(t, filepath.Join(root, "built", "javdbfix.py"), "built-in", true)
	customPath := writeCrawlerFile(t, filepath.Join(root, "custom", "javdbfix.py"), "custom", true)
	built := map[string]string{"javdbfix": builtPath}
	custom := map[string]string{"javdbfix": customPath}
	if err := store.SaveSameNameChoice("javdbfix", map[string]any{
		"choice": "custom", "explicit": false, "origin": "preserved_current",
		"custom_sha256": FileSHA256(customPath),
	}); err != nil {
		t.Fatalf("save: %v", err)
	}
	var resets []string
	reset := func(name string) { resets = append(resets, name) }
	store.EnsureSameNameDecisions(built, custom, nil, reset)
	if len(resets) != 1 || resets[0] != "javdbfix" {
		t.Fatalf("reset calls = %v", resets)
	}
	store.EnsureSameNameDecisions(built, custom, nil, reset)
	if len(resets) != 1 {
		t.Fatalf("second pass must not reset: %v", resets)
	}
	decision := store.SameNameChoices()["javdbfix"]
	if decision["choice"] != ChoiceBuiltIn || decision["origin"] != "default_built_in" {
		t.Fatalf("decision = %v", decision)
	}
}

func TestEnsureSameNameDecisionsExplicitPreservedAndUpgradeResets(t *testing.T) {
	store, root := newTestStore(t)
	builtPath := writeCrawlerFile(t, filepath.Join(root, "built", "javdbfix.py"), "built-in", true)
	customPath := writeCrawlerFile(t, filepath.Join(root, "custom", "javdbfix.py"), "custom", true)
	built := map[string]string{"javdbfix": builtPath}
	custom := map[string]string{"javdbfix": customPath}
	if err := store.SaveSameNameChoice("javdbfix", map[string]any{
		"choice": ChoiceBuiltIn, "explicit": true, "origin": "explicit",
	}); err != nil {
		t.Fatalf("save: %v", err)
	}
	var resets []string
	reset := func(name string) { resets = append(resets, name) }
	store.EnsureSameNameDecisions(built, custom, nil, reset)
	if len(resets) != 0 {
		t.Fatalf("explicit first fill must not reset: %v", resets)
	}
	first := store.SameNameChoices()["javdbfix"]
	if first["explicit"] != true || first["effective_sha256"] != FileSHA256(builtPath) {
		t.Fatalf("first = %v", first)
	}
	writeCrawlerFile(t, builtPath, "built-in-v2", true)
	store.EnsureSameNameDecisions(built, custom, nil, reset)
	if len(resets) != 1 || resets[0] != "javdbfix" {
		t.Fatalf("upgrade reset calls = %v", resets)
	}
	store.EnsureSameNameDecisions(built, custom, nil, reset)
	if len(resets) != 1 {
		t.Fatalf("repeat pass must not reset: %v", resets)
	}
	updated := store.SameNameChoices()["javdbfix"]
	if updated["choice"] != ChoiceBuiltIn || updated["explicit"] != true || updated["effective_sha256"] != FileSHA256(builtPath) {
		t.Fatalf("updated = %v", updated)
	}
}

func TestListCopySourcesCatalogParity(t *testing.T) {
	root := t.TempDir()
	customDir := filepath.Join(root, "crawlers")
	plotPath := writeCrawlerFile(t, filepath.Join(customDir, "plot_custom.py"), "简介", true)
	titlePath := writeCrawlerFile(t, filepath.Join(customDir, "title_only.py"), "标题", false)
	custom := map[string]string{"plot_custom": plotPath, "title_only": titlePath}
	builtIns := map[string]string{
		"airavfix":  writeCrawlerFile(t, filepath.Join(root, "airavfix.py"), "内置标题", false),
		"jav321fix": writeCrawlerFile(t, filepath.Join(root, "jav321fix.py"), "内置简介", true),
		"javlibfix": writeCrawlerFile(t, filepath.Join(root, "javlibfix.py"), "内置标题", false),
		"fanza":     writeCrawlerFile(t, filepath.Join(root, "fanza.py"), "内置简介", true),
	}
	disabled := map[string]bool{"airavfix": true, "javlibfix": true}
	entries := ListCopySources(builtIns, custom, disabled, nil)
	byName := map[string]copySourceEntry{}
	for _, entry := range entries {
		byName[entry.Name] = entry
	}
	if byName["dmm"].Kind != "legacy" || byName["dmm"].Label != "DMM/FANZA" {
		t.Fatalf("dmm = %+v", byName["dmm"])
	}
	if byName["jav321"].Kind != "legacy" {
		t.Fatalf("jav321 = %+v", byName["jav321"])
	}
	if !byName["jav321fix"].Available || !byName["jav321fix"].CopyCapable || byName["jav321fix"].Kind != "fix" {
		t.Fatalf("jav321fix = %+v", byName["jav321fix"])
	}
	if byName["airavfix"].Available || !contains(byName["airavfix"].Reason, "停用") {
		t.Fatalf("airavfix = %+v", byName["airavfix"])
	}
	if !byName["plot_custom"].CopyCapable || byName["title_only"].CopyCapable {
		t.Fatalf("custom copy capable mismatch")
	}
	if byName["title_only"].Kind != "custom" {
		t.Fatalf("title_only kind = %q", byName["title_only"].Kind)
	}
	if byName["javlibfix"].CopyCapable {
		t.Fatalf("javlibfix must not be copy capable")
	}
	// Legacy entries come first, in declaration order.
	if entries[0].Name != "dmm" || entries[1].Name != "jav321" {
		t.Fatalf("legacy order = %v", entries[:2])
	}
}

func TestResolveCopyCrawlersDefaultsAndOrder(t *testing.T) {
	if got := ResolveCopyCrawlers(nil); !equalStrings(got, []string{"dmm", "jav321"}) {
		t.Fatalf("nil = %v", got)
	}
	if got := ResolveCopyCrawlers([]any{"airavfix", "dmm", "airavfix", "", 3}); !equalStrings(got, []string{"airavfix", "dmm"}) {
		t.Fatalf("list = %v", got)
	}
	if got := ResolveCopyCrawlers([]any{}); len(got) != 0 {
		t.Fatalf("empty = %v", got)
	}
	if got := ResolveCopyCrawlers("fanza"); !equalStrings(got, []string{"fanza"}) {
		t.Fatalf("string = %v", got)
	}
	if got := ResolveCopyCrawlers(42); !equalStrings(got, []string{"dmm", "jav321"}) {
		t.Fatalf("number = %v", got)
	}
}

func TestDescribeCopySourcesWarningsAndAllUnavailable(t *testing.T) {
	root := t.TempDir()
	customDir := filepath.Join(root, "crawlers")
	plotPath := writeCrawlerFile(t, filepath.Join(customDir, "plot_custom.py"), "简介", true)
	titlePath := writeCrawlerFile(t, filepath.Join(customDir, "title_only.py"), "标题", false)
	custom := map[string]string{"plot_custom": plotPath, "title_only": titlePath}
	builtIns := map[string]string{
		"javdbfix": writeCrawlerFile(t, filepath.Join(root, "javdbfix.py"), "built-in", true),
	}
	described := DescribeCopySources([]any{"dmm", "title_only", "missing"}, builtIns, custom, nil, nil)
	if len(described.Details) != 3 {
		t.Fatalf("details = %d", len(described.Details))
	}
	first := described.Details[0]
	if first.Name != "dmm" || first.Effective != "legacy" || first.Versions != nil {
		t.Fatalf("legacy detail = %+v", first)
	}
	if described.AllUnavailable {
		t.Fatalf("plot_custom is available? all_unavailable should be false only when nothing available: %+v", described)
	}
	none := DescribeCopySources([]any{"title_only", "missing"}, builtIns, custom, nil, nil)
	if !none.AllUnavailable {
		t.Fatalf("all_unavailable = false, details=%+v", none.Details)
	}
	joined, _ := json.Marshal(none.Warnings)
	if !contains(string(joined), "不可用") || !contains(string(joined), "未写入 plot") {
		t.Fatalf("warnings = %s", joined)
	}
}

func equalStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}
