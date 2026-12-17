package presets

import (
	"fmt"
	"path/filepath"
	"strings"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/crawlerconfig"
)

// crawlerContext mirrors server._crawler_decisions_context: the resolved
// built-in/custom crawler files, the disabled set and the stored same-name
// version decisions (after ensure_same_name_decisions ran).
type crawlerContext struct {
	builtIns  map[string]string
	custom    map[string]string
	disabled  map[string]bool
	decisions map[string]map[string]any
}

func (s *Service) crawlerContext() crawlerContext {
	store := crawlerconfig.NewStore(s.deps.DataDir, nil)
	builtIns := crawlerconfig.BuiltInPaths(filepath.Join(s.deps.VendorDir, "javsp", "web"))
	custom := crawlerconfig.CustomPaths(filepath.Join(s.deps.DataDir, CrawlersDirName))
	disabled := store.DisabledBuiltIns()
	store.EnsureSameNameDecisions(builtIns, custom, disabled, s.deps.ResetBreaker)
	return crawlerContext{
		builtIns:  builtIns,
		custom:    custom,
		disabled:  disabled,
		decisions: store.SameNameChoices(),
	}
}

// crawlerAvailable mirrors crawler_sources._available.
func crawlerAvailable(name string, builtIns, custom map[string]string, disabled map[string]bool, choices map[string]string) bool {
	switch choices[name] {
	case "built_in":
		return builtIns[name] != "" && !disabled[name]
	case "custom":
		return custom[name] != ""
	}
	return custom[name] != "" || (builtIns[name] != "" && !disabled[name])
}

// migrateSelection mirrors crawler_sources.migrate_selection: retired names
// are replaced in place, unavailable entries dropped, and same-site duplicates
// collapsed keeping the first one.
func migrateSelection(selection *pyjson.OrderedMap, builtIns, custom map[string]string, disabled map[string]bool, choices map[string]string) (*pyjson.OrderedMap, []string) {
	result := pyjson.NewOrderedMap()
	warnings := map[string]bool{}
	warningOrder := []string{}
	addWarning := func(message string) {
		if !warnings[message] {
			warnings[message] = true
			warningOrder = append(warningOrder, message)
		}
	}
	for _, group := range selection.Keys() {
		value, _ := selection.Get(group)
		names, isList := value.([]any)
		if !isList {
			result.Set(group, value)
			continue
		}
		selected := []any{}
		seen := map[string]bool{}
		sites := map[string]string{}
		for _, raw := range names {
			text, isText := raw.(string)
			if !isText {
				// Leave malformed entries to config validation.
				selected = append(selected, raw)
				continue
			}
			name := strings.TrimSpace(text)
			if replacement, retired := crawlerconfig.RetiredCrawlers[name]; retired {
				if !crawlerAvailable(replacement, builtIns, custom, disabled, choices) {
					addWarning(fmt.Sprintf("爬虫 %s 已退役，替代来源 %s 不可用，已跳过。", name, replacement))
					continue
				}
				name = replacement
			}
			if seen[name] || !crawlerAvailable(name, builtIns, custom, disabled, choices) {
				continue
			}
			site := crawlerconfig.CrawlerSite(name)
			if previous, taken := sites[site]; taken {
				addWarning(fmt.Sprintf("爬虫 %s 与 %s 使用同一站点，已保留排序靠前的 %s。", name, previous, previous))
				continue
			}
			sites[site] = name
			selected = append(selected, name)
			seen[name] = true
		}
		result.Set(group, selected)
	}
	sortStrings(warningOrder)
	return result, warningOrder
}

// migrationWarnings mirrors crawler_resolution.migration_warnings.
func migrationWarnings(selection *pyjson.OrderedMap, names []string, builtIns, custom map[string]string, disabled map[string]bool, decisions map[string]map[string]any) []string {
	groupByName := map[string][]string{}
	for _, group := range selection.Keys() {
		value, _ := selection.Get(group)
		list, isList := value.([]any)
		if !isList {
			continue
		}
		for _, raw := range list {
			text, isText := raw.(string)
			if !isText || strings.TrimSpace(text) == "" {
				continue
			}
			trimmed := strings.TrimSpace(text)
			groupByName[trimmed] = append(groupByName[trimmed], group)
		}
	}
	warnings := []string{}
	for _, name := range names {
		groups, known := groupByName[name]
		if !known {
			continue
		}
		resolution := crawlerconfig.ResolveSource(name, builtIns, custom, disabled, decisions[name])
		if resolution.Available {
			continue
		}
		reason := resolution.Reason
		if reason == "" {
			reason = "不可用"
		}
		warnings = append(warnings, fmt.Sprintf("爬虫 %s 选择的版本不可用（%s），已在 %s 中跳过。",
			name, reason, strings.Join(groups, "、")))
	}
	return warnings
}

// sameSelection mirrors Python dict equality for the {group: [names]} map.
func sameSelection(left, right *pyjson.OrderedMap) bool {
	if left == nil || right == nil {
		return left == right
	}
	if left.Len() != right.Len() {
		return false
	}
	for _, key := range left.Keys() {
		leftValue, hasLeft := left.Get(key)
		rightValue, hasRight := right.Get(key)
		if !hasLeft || !hasRight {
			return false
		}
		leftList, leftIsList := leftValue.([]any)
		rightList, rightIsList := rightValue.([]any)
		if leftIsList != rightIsList {
			return false
		}
		if !leftIsList {
			if fmt.Sprint(leftValue) != fmt.Sprint(rightValue) {
				return false
			}
			continue
		}
		if len(leftList) != len(rightList) {
			return false
		}
		for index := range leftList {
			if fmt.Sprint(leftList[index]) != fmt.Sprint(rightList[index]) {
				return false
			}
		}
	}
	return true
}

// effectiveCrawlerSelection mirrors storage.effective_crawler_selection: it
// migrates retired crawler names, drops unavailable ones, collapses same-site
// duplicates and reports the warnings. The second return value is true when
// the selection changed.
func (s *Service) effectiveCrawlerSelection(config *pyjson.OrderedMap) (*pyjson.OrderedMap, []string, bool) {
	if config == nil {
		return config, []string{}, false
	}
	crawlerValue, _ := config.Get("crawler")
	crawler, isMap := crawlerValue.(*pyjson.OrderedMap)
	if !isMap || crawler == nil {
		return config, []string{}, false
	}
	selectionValue, _ := crawler.Get("selection")
	selection, isSelection := selectionValue.(*pyjson.OrderedMap)
	if !isSelection || selection == nil {
		return config, []string{}, false
	}
	store := crawlerconfig.NewStore(s.deps.DataDir, nil)
	builtIns := crawlerconfig.BuiltInPaths(filepath.Join(s.deps.VendorDir, "javsp", "web"))
	custom := crawlerconfig.CustomPaths(filepath.Join(s.deps.DataDir, CrawlersDirName))
	disabled := store.DisabledBuiltIns()
	names := []string{}
	for _, group := range selection.Keys() {
		listValue, _ := selection.Get(group)
		list, isList := listValue.([]any)
		if !isList {
			continue
		}
		for _, value := range list {
			if text := strings.TrimSpace(pyStr(value)); text != "" {
				names = append(names, text)
			}
		}
	}
	if copywritingValue, ok := config.Get("copywriting"); ok {
		if copywriting, isCopyMap := copywritingValue.(*pyjson.OrderedMap); isCopyMap && copywriting != nil {
			if copyValue, has := copywriting.Get("copy_crawlers"); has {
				if list, isList := copyValue.([]any); isList {
					for _, value := range list {
						if text := strings.TrimSpace(pyStr(value)); text != "" {
							names = append(names, text)
						}
					}
				}
			}
		}
	}
	for index, name := range names {
		if replacement, retired := crawlerconfig.RetiredCrawlers[name]; retired {
			names[index] = replacement
		}
	}
	warnings := store.EnsureSameNameDecisions(builtIns, custom, disabled, s.deps.ResetBreaker)
	decisions := store.SameNameChoices()
	choices := crawlerconfig.SourceChoiceMap(names, builtIns, custom, disabled, decisions)
	filtered, migrateMessages := migrateSelection(selection, builtIns, custom, disabled, choices)
	warnings = append(warnings, migrateMessages...)
	warnings = append(warnings, migrationWarnings(selection, names, builtIns, custom, disabled, decisions)...)
	warnings = dedupeStrings(warnings)
	if sameSelection(filtered, selection) {
		return config, warnings, false
	}
	updatedCrawler := pyjson.NewOrderedMap()
	for _, key := range crawler.Keys() {
		value, _ := crawler.Get(key)
		if key == "selection" {
			updatedCrawler.Set("selection", filtered)
			continue
		}
		updatedCrawler.Set(key, value)
	}
	if !updatedCrawler.Has("selection") {
		updatedCrawler.Set("selection", filtered)
	}
	updated := pyjson.NewOrderedMap()
	for _, key := range config.Keys() {
		value, _ := config.Get(key)
		if key == "crawler" {
			updated.Set("crawler", updatedCrawler)
			continue
		}
		updated.Set(key, value)
	}
	return updated, warnings, true
}

func sortStrings(items []string) {
	for i := 1; i < len(items); i++ {
		for j := i; j > 0 && items[j] < items[j-1]; j-- {
			items[j], items[j-1] = items[j-1], items[j]
		}
	}
}
