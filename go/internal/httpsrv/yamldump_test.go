package httpsrv

import (
	"testing"

	"javsp-go/internal/contracts/pyjson"
)

// TestDumpYAMLMatchesPyYAML locks the D3 fix: DumpYAML must byte-match
// yaml.safe_dump(value, allow_unicode=True, sort_keys=False). Goldens were
// generated with PyYAML (the SafeLoader/emitter algorithm ported in yamldump.go).
func TestDumpYAMLMatchesPyYAML(t *testing.T) {
	cases := []struct{ json, yaml string }{
		{"{\"network\": {\"proxy\": \"http://127.0.0.1:7890\", \"timeout\": \"PT20S\", \"retry\": 1, \"flaresolverr_enabled\": false}}", "network:\n  proxy: http://127.0.0.1:7890\n  timeout: PT20S\n  retry: 1\n  flaresolverr_enabled: false\n"},
		{"{\"crawler\": {\"selection\": {\"censored\": [\"javdbfix\", \"javbus\"], \"uncensored\": [\"fc2\"]}, \"sleep_after_scraping\": \"PT0S\"}}", "crawler:\n  selection:\n    censored:\n    - javdbfix\n    - javbus\n    uncensored:\n    - fc2\n  sleep_after_scraping: PT0S\n"},
		{"{\"scanner\": {\"input_directory\": null, \"manual\": false}}", "scanner:\n  input_directory: null\n  manual: false\n"},
		{"{\"translator\": {\"translation_engines\": [{\"name\": \"bing\", \"enabled\": true}, {\"name\": \"google\", \"enabled\": false}]}}", "translator:\n  translation_engines:\n  - name: bing\n    enabled: true\n  - name: google\n    enabled: false\n"},
		{"{\"a\": \"https://javdb.com/search?q=test&f=all\", \"d\": \"\", \"e\": \"true\", \"f\": \"123\", \"g\": \"null\", \"h\": \"yes\", \"k\": \"1.5\", \"l\": \"2024-01-01\"}", "a: https://javdb.com/search?q=test&f=all\nd: ''\ne: 'true'\nf: '123'\ng: 'null'\nh: 'yes'\nk: '1.5'\nl: '2024-01-01'\n"},
		{"{\"long\": \"this is a very long string that should fold at spaces because it exceeds the eighty column width limit set by pyyaml emitter\"}", "long: this is a very long string that should fold at spaces because it exceeds the\n  eighty column width limit set by pyyaml emitter\n"},
		{"{\"quote\": \"it's a test\", \"colon\": \"key: value\", \"hash\": \"a # comment\", \"special\": \"tab\\there\", \"multi\": \"line1\\nline2\"}", "quote: it's a test\ncolon: 'key: value'\nhash: 'a # comment'\nspecial: \"tab\\there\"\nmulti: 'line1\n\n  line2'\n"},
		{"{\"empty_map\": {}, \"empty_list\": [], \"list_of_maps\": [{\"id\": 1, \"name\": \"a\"}, {\"id\": 2, \"name\": \"b\"}]}", "empty_map: {}\nempty_list: []\nlist_of_maps:\n- id: 1\n  name: a\n- id: 2\n  name: b\n"},
		{"{\"nums\": {\"i\": 42, \"f\": 1.5, \"neg\": -3}}", "nums:\n  i: 42\n  f: 1.5\n  neg: -3\n"},
		{"{\"mixed\": [\"str\", 1, true, null, {\"k\": \"v\"}, [\"nested\", \"list\"]]}", "mixed:\n- str\n- 1\n- true\n- null\n- k: v\n- - nested\n  - list\n"},
		{"{\"a\\nb\": {\"x\": 1, \"y\": 2}}", "? 'a\n\n  b'\n: x: 1\n  y: 2\n"},
		{"{\"word word word word word word word word word word word word word word word word word word word word word word word word word \": 1}", "? 'word word word word word word word word word word word word word word word word\n  word word word word word word word word word '\n: 1\n"},
		{"{\"nested\": {\"deep\": {\"word word word word word word word word word word word word word word word word word word word word word word word word word word word word word word \": \"v\"}}}", "nested:\n  deep:\n    ? 'word word word word word word word word word word word word word word word\n      word word word word word word word word word word word word word word word '\n    : v\n"},
	}
	for i, c := range cases {
		parsed, err := pyjson.ParseJSON([]byte(c.json))
		if err != nil { t.Fatalf("case %d parse: %v", i, err) }
		if got := DumpYAML(parsed); got != c.yaml {
			t.Errorf("case %d:\n--- got ---\n%s\n--- want ---\n%s", i, got, c.yaml)
		}
	}
}
