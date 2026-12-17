package provider

import (
	"encoding/json"
	"os"
	"sort"
	"strings"

	"javsp-go/internal/crawlerconfig"
)

// SelectionGroup is one crawler.selection group with preserved order.
type SelectionGroup struct {
	Group string
	Names []string
}

// ResolveOptions carries crawlerconfig source resolution inputs.
type ResolveOptions struct {
	BuiltIns  map[string]string
	Custom    map[string]string
	Disabled  map[string]bool
	Choices   map[string]string
	Decisions map[string]map[string]any
}

// SourceChoicesFromEnv mirrors crawler_sources.source_choices
// (JAVSP_WEB_SOURCE_CHOICES JSON object, only built_in/custom values).
func SourceChoicesFromEnv() map[string]string {
	raw := strings.TrimSpace(os.Getenv("JAVSP_WEB_SOURCE_CHOICES"))
	result := map[string]string{}
	if raw == "" {
		return result
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return result
	}
	for name, value := range parsed {
		text, ok := value.(string)
		if !ok || (text != crawlerconfig.ChoiceBuiltIn && text != crawlerconfig.ChoiceCustom) {
			continue
		}
		result[name] = text
	}
	return result
}

// DisabledFromEnv mirrors import_crawlers reading
// JAVSP_WEB_DISABLED_BUILT_INS (JSON array).
func DisabledFromEnv() map[string]bool {
	result := map[string]bool{}
	raw := strings.TrimSpace(os.Getenv("JAVSP_WEB_DISABLED_BUILT_INS"))
	if raw == "" {
		return result
	}
	var names []string
	if err := json.Unmarshal([]byte(raw), &names); err != nil {
		return result
	}
	for _, name := range names {
		result[name] = true
	}
	return result
}

func resolveAvailable(name string, opts ResolveOptions, choices map[string]string) bool {
	choice := choices[name]
	_, hasCustom := opts.Custom[name]
	_, hasBuiltIn := opts.BuiltIns[name]
	switch choice {
	case crawlerconfig.ChoiceBuiltIn:
		return hasBuiltIn && !opts.Disabled[name]
	case crawlerconfig.ChoiceCustom:
		return hasCustom
	}
	return hasCustom || (hasBuiltIn && !opts.Disabled[name])
}

// MigrateSelection mirrors crawler_sources.migrate_selection: retired names
// are replaced in place, unavailable names are dropped, duplicates are removed,
// and same-site crawlers keep only the first (javlibfix/javlib -> javlib).
// Warnings are unique and sorted, exactly like Python's sorted(warnings).
func MigrateSelection(groups []SelectionGroup, opts ResolveOptions) ([]SelectionGroup, []string) {
	choices := opts.Choices
	if choices == nil {
		choices = SourceChoicesFromEnv()
	}
	result := make([]SelectionGroup, 0, len(groups))
	warnings := map[string]bool{}
	for _, group := range groups {
		selected := make([]string, 0, len(group.Names))
		seen := map[string]bool{}
		sites := map[string]string{}
		for _, rawName := range group.Names {
			name := strings.TrimSpace(rawName)
			if replacement, retired := crawlerconfig.RetiredCrawlers[name]; retired {
				if !resolveAvailable(replacement, opts, choices) {
					warnings["爬虫 "+name+" 已退役，替代来源 "+replacement+" 不可用，已跳过。"] = true
					continue
				}
				name = replacement
			}
			if seen[name] || !resolveAvailable(name, opts, choices) {
				continue
			}
			site := crawlerconfig.CrawlerSite(name)
			if existing, ok := sites[site]; ok {
				warnings["爬虫 "+name+" 与 "+existing+" 使用同一站点，已保留排序靠前的 "+existing+"。"] = true
				continue
			}
			sites[site] = name
			selected = append(selected, name)
			seen[name] = true
		}
		result = append(result, SelectionGroup{Group: group.Group, Names: selected})
	}
	warningList := make([]string, 0, len(warnings))
	for warning := range warnings {
		warningList = append(warningList, warning)
	}
	sort.Strings(warningList)
	return result, warningList
}

// MigrateSelectionMap is the ordered-map convenience form: order preserves
// config.yml group order; groups not listed in order are appended sorted.
func MigrateSelectionMap(selection map[string][]string, order []string, opts ResolveOptions) (map[string][]string, []string) {
	groups := make([]SelectionGroup, 0, len(selection))
	seen := map[string]bool{}
	for _, group := range order {
		names, ok := selection[group]
		if !ok {
			continue
		}
		groups = append(groups, SelectionGroup{Group: group, Names: names})
		seen[group] = true
	}
	extras := make([]string, 0)
	for group := range selection {
		if !seen[group] {
			extras = append(extras, group)
		}
	}
	sort.Strings(extras)
	for _, group := range extras {
		groups = append(groups, SelectionGroup{Group: group, Names: selection[group]})
	}
	migrated, warnings := MigrateSelection(groups, opts)
	result := map[string][]string{}
	for _, group := range migrated {
		result[group.Group] = group.Names
	}
	return result, warnings
}

// ResolveSource is a thin wrapper over crawlerconfig.ResolveSource (same-name
// built-in/custom decisions, explicit choices, legacy distribution checks).
func ResolveSource(name string, opts ResolveOptions) crawlerconfig.Resolution {
	var decision map[string]any
	if opts.Decisions != nil {
		decision = opts.Decisions[name]
	}
	return crawlerconfig.ResolveSource(name, opts.BuiltIns, opts.Custom, opts.Disabled, decision)
}

// SourceChoiceMap mirrors crawlerconfig.SourceChoiceMap.
func SourceChoiceMap(names []string, opts ResolveOptions) map[string]string {
	return crawlerconfig.SourceChoiceMap(names, opts.BuiltIns, opts.Custom, opts.Disabled, opts.Decisions)
}
