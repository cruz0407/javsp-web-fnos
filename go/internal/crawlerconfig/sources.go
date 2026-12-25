// Package crawlerconfig owns the crawler source registry, same-name version
// resolution, custom crawler files, copy-chain capabilities and the frozen
// /api/crawler-config* + /api/crawlers + /api/copy-crawlers HTTP surface.
//
// Parity source: javsp_web/crawler_resolution.py, javsp_web/copy_crawlers.py,
// javsp_web/server.py (crawler routes) and vendor/JavSP/javsp/crawler_sources.py.
// No path or credential is ever returned to the browser: only basenames, short
// SHA-256 fingerprints and safe Chinese reasons.
package crawlerconfig

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// crawlerNameRE is the frozen crawler name pattern ([a-z][a-z0-9_]*).
var crawlerNameRE = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// RetiredCrawlerOrder is RETIRED_CRAWLERS in declaration order (the order the
// API returns in "retired_crawlers").
var RetiredCrawlerOrder = []string{"javbus", "javdb", "airav", "jav321"}

// RetiredCrawlers mirrors crawler_sources.RETIRED_CRAWLERS (old name -> fix).
var RetiredCrawlers = map[string]string{
	"javbus": "jabusfix",
	"javdb":  "javdbfix",
	"airav":  "airavfix",
	"jav321": "jav321fix",
}

// OptionalFixCrawlers mirrors crawler_sources.OPTIONAL_FIX_CRAWLERS.
var OptionalFixCrawlers = map[string]bool{"airavfix": true, "javlibfix": true, "missavfix": true}

// supportModules mirrors crawler_sources._SUPPORT_MODULES: shared helpers that
// are never listed as crawler sources.
var supportModules = map[string]bool{
	"base": true, "exceptions": true, "health": true, "mirrors": true,
	"parsing": true, "proxyfree": true, "translate": true,
}

// ValidCrawlerName reports whether name matches the frozen crawler pattern.
func ValidCrawlerName(name string) bool { return crawlerNameRE.MatchString(name) }

// CrawlerSite mirrors crawler_sources.crawler_site: javlibfix shares javlib's
// site so a selection keeps only the first of the pair.
func CrawlerSite(name string) string {
	if name == "javlibfix" {
		return "javlib"
	}
	return name
}

// BuiltInPaths mirrors crawler_sources.built_in_paths: every *.py directly in
// directory whose stem is a valid, non-retired, non-support module name.
func BuiltInPaths(directory string) map[string]string {
	root := strings.TrimSpace(directory)
	if root == "" {
		return map[string]string{}
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return map[string]string{}
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	result := map[string]string{}
	for _, name := range names {
		if !strings.HasSuffix(name, ".py") {
			continue
		}
		stem := strings.TrimSuffix(name, ".py")
		if !ValidCrawlerName(stem) || RetiredCrawlers[stem] != "" || supportModules[stem] {
			continue
		}
		path := filepath.Join(root, name)
		info, err := os.Stat(path)
		if err != nil || info.IsDir() {
			continue
		}
		result[stem] = path
	}
	return result
}

// CustomPaths mirrors crawler_sources.custom_paths: user crawlers directly in
// the data/crawlers directory; symlinks pointing elsewhere are excluded.
func CustomPaths(directory string) map[string]string {
	root := strings.TrimSpace(directory)
	if root == "" {
		return map[string]string{}
	}
	resolvedRoot := canonicalDir(root)
	entries, err := os.ReadDir(root)
	if err != nil {
		return map[string]string{}
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	result := map[string]string{}
	for _, name := range names {
		if !strings.HasSuffix(name, ".py") {
			continue
		}
		stem := strings.TrimSuffix(name, ".py")
		if !ValidCrawlerName(stem) || RetiredCrawlers[stem] != "" {
			continue
		}
		path := filepath.Join(root, name)
		info, err := os.Stat(path)
		if err != nil || info.IsDir() {
			continue
		}
		resolved := canonicalPath(path)
		if filepath.Dir(resolved) != resolvedRoot {
			continue
		}
		result[stem] = path
	}
	return result
}

// canonicalDir resolves a directory path like pathlib.Path.resolve(strict=False).
func canonicalDir(path string) string {
	absolute, err := filepath.Abs(path)
	if err != nil {
		absolute = path
	}
	if resolved, err := filepath.EvalSymlinks(absolute); err == nil {
		return resolved
	}
	// The directory may not exist yet: resolve the parent and re-join.
	parent := filepath.Dir(absolute)
	if resolved, err := filepath.EvalSymlinks(parent); err == nil {
		return filepath.Join(resolved, filepath.Base(absolute))
	}
	return absolute
}

// canonicalPath resolves a file path like pathlib.Path.resolve(strict=False).
func canonicalPath(path string) string {
	absolute, err := filepath.Abs(path)
	if err != nil {
		absolute = path
	}
	if resolved, err := filepath.EvalSymlinks(absolute); err == nil {
		return resolved
	}
	parent := filepath.Dir(absolute)
	if resolved, err := filepath.EvalSymlinks(parent); err == nil {
		return filepath.Join(resolved, filepath.Base(absolute))
	}
	return absolute
}
