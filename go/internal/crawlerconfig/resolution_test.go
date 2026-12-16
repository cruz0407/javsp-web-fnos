package crawlerconfig

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func writeCrawlerFile(t *testing.T, path, marker string, plot bool) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	body := "def parse_data(movie):\n"
	if plot {
		body += "    movie.plot = '" + marker + "'\n"
	} else {
		body += "    movie.title = '" + marker + "'\n"
	}
	body += "    movie.marker = '" + marker + "'\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	return path
}

func TestSourceSupportsCopyASTScanParity(t *testing.T) {
	cases := []struct {
		name   string
		source string
		want   bool
	}{
		{"plot attribute", "def parse_data(movie):\n    movie.plot = '简介'\n", true},
		{"plot attribute spaced", "movie . plot = ''\n", true},
		{"plot string constant (setattr)", "setattr(movie, 'plot', '简介')\n", true},
		{"plot double-quoted constant", "movie.__dict__['plot'] = 'x'\n", true},
		{"plot dict key", "values = {'plot': 'x'}\n", true},
		{"docstring constant", "'''plot'''\n", true},
		{"escaped constant", "x = 'pl\\x6ft'\n", true},
		{"title only", "def parse_data(movie):\n    movie.title = '标题'\n", false},
		{"attribute inside string literal", "x = 'movie.plot'\n", false},
		{"attribute inside comment", "# movie.plot = 'x'\n", false},
		{"plot as function name", "def plot(movie):\n    pass\n", false},
		{"plot in larger string", "x = 'plot value'\n", false},
		{"f-string with plot text", "x = f'{value}plot'\n", false},
		{"f-string plot literal part", "x = f'plot'\n", true},
		{"unterminated string", "x = 'plot\n", false},
		{"empty source", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := SourceSupportsCopy([]byte(tc.source)); got != tc.want {
				t.Fatalf("SourceSupportsCopy(%q) = %v, want %v", tc.source, got, tc.want)
			}
		})
	}
}

type resolutionFixture struct {
	built      map[string]string
	custom     map[string]string
	builtPath  string
	customPath string
	digest     string
}

func newResolutionFixture(t *testing.T) resolutionFixture {
	t.Helper()
	root := t.TempDir()
	builtPath := writeCrawlerFile(t, filepath.Join(root, "built", "javdbfix.py"), "built-in", true)
	customPath := writeCrawlerFile(t, filepath.Join(root, "custom", "javdbfix.py"), "custom", true)
	return resolutionFixture{
		built: map[string]string{"javdbfix": builtPath}, custom: map[string]string{"javdbfix": customPath},
		builtPath: builtPath, customPath: customPath, digest: FileSHA256(customPath),
	}
}

func TestResolveSourceLegacyDistributionFollowsBundled(t *testing.T) {
	fixture := newResolutionFixture(t)
	previous := LegacyDistributionSHA256["javdbfix"]
	LegacyDistributionSHA256["javdbfix"] = map[string]bool{fixture.digest: true}
	t.Cleanup(func() { LegacyDistributionSHA256["javdbfix"] = previous })
	result := ResolveSource("javdbfix", fixture.built, fixture.custom, nil, nil)
	if result.Choice != ChoiceBuiltIn {
		t.Fatalf("choice = %q", result.Choice)
	}
	if result.Origin != "legacy_distributed" {
		t.Fatalf("origin = %q", result.Origin)
	}
	if !result.Available {
		t.Fatalf("available = false")
	}
	if !contains(result.Warning, "旧版") {
		t.Fatalf("warning = %q", result.Warning)
	}
}

func TestResolveSourceUnverifiableConflictDefaultsToBuiltIn(t *testing.T) {
	fixture := newResolutionFixture(t)
	result := ResolveSource("javdbfix", fixture.built, fixture.custom, nil, nil)
	if result.Choice != ChoiceBuiltIn || result.Origin != "default_built_in" {
		t.Fatalf("choice=%q origin=%q", result.Choice, result.Origin)
	}
	if !result.Available || result.EffectivePath != fixture.builtPath {
		t.Fatalf("available=%v path=%q", result.Available, result.EffectivePath)
	}
	if !contains(result.Warning, "内置") {
		t.Fatalf("warning = %q", result.Warning)
	}
}

func TestResolveSourceNonExplicitOldCustomDecisionRecomputed(t *testing.T) {
	fixture := newResolutionFixture(t)
	result := ResolveSource("javdbfix", fixture.built, fixture.custom, nil,
		map[string]any{"choice": "custom", "explicit": false, "origin": "preserved_current"})
	if result.Choice != ChoiceBuiltIn || result.Origin != "default_built_in" {
		t.Fatalf("choice=%q origin=%q", result.Choice, result.Origin)
	}
	if !result.Available || !contains(result.Warning, "内置") {
		t.Fatalf("available=%v warning=%q", result.Available, result.Warning)
	}
}

func TestResolveSourceExplicitChoiceWinsAndMissingVersionDoesNotFallBack(t *testing.T) {
	fixture := newResolutionFixture(t)
	explicitCustom := map[string]any{"choice": "custom", "explicit": true}
	if got := ResolveSource("javdbfix", fixture.built, fixture.custom, nil, explicitCustom); got.Choice != ChoiceCustom {
		t.Fatalf("explicit custom choice = %q", got.Choice)
	}
	if err := os.Remove(fixture.customPath); err != nil {
		t.Fatalf("remove: %v", err)
	}
	missing := ResolveSource("javdbfix", fixture.built, fixture.custom, nil, explicitCustom)
	if missing.Available || !contains(missing.Reason, "不存在") || missing.Choice != ChoiceCustom {
		t.Fatalf("missing custom: available=%v reason=%q choice=%q", missing.Available, missing.Reason, missing.Choice)
	}
	onlyBuiltIn := ResolveSource("javdbfix", fixture.built, map[string]string{}, nil, explicitCustom)
	if onlyBuiltIn.Available || !contains(onlyBuiltIn.Reason, "不存在") || onlyBuiltIn.Choice != ChoiceCustom {
		t.Fatalf("only built-in: available=%v reason=%q choice=%q", onlyBuiltIn.Available, onlyBuiltIn.Reason, onlyBuiltIn.Choice)
	}
	onlyCustom := SourceChoiceMap([]string{"javdbfix"}, map[string]string{}, fixture.custom, nil,
		map[string]map[string]any{"javdbfix": {"choice": ChoiceBuiltIn, "explicit": true}})
	if !reflect.DeepEqual(onlyCustom, map[string]string{"javdbfix": ChoiceBuiltIn}) {
		t.Fatalf("source choice map = %v", onlyCustom)
	}
}

func TestResolveSourceDisabledBuiltInFallsBackOnlyAutomatic(t *testing.T) {
	fixture := newResolutionFixture(t)
	disabled := map[string]bool{"javdbfix": true}
	automatic := ResolveSource("javdbfix", fixture.built, fixture.custom, disabled, nil)
	if automatic.Choice != ChoiceCustom || automatic.Origin != "auto_custom_built_in_unavailable" {
		t.Fatalf("automatic choice=%q origin=%q", automatic.Choice, automatic.Origin)
	}
	explicit := ResolveSource("javdbfix", fixture.built, fixture.custom, disabled,
		map[string]any{"choice": ChoiceBuiltIn, "explicit": true})
	if explicit.Available || !contains(explicit.Reason, "停用") {
		t.Fatalf("explicit built-in: available=%v reason=%q", explicit.Available, explicit.Reason)
	}
	migrated := ResolveSource("javdbfix", fixture.built, fixture.custom, disabled,
		map[string]any{"choice": ChoiceBuiltIn, "explicit": false})
	if migrated.Choice != ChoiceCustom || migrated.Origin != "auto_custom_built_in_unavailable" {
		t.Fatalf("migrated choice=%q origin=%q", migrated.Choice, migrated.Origin)
	}
}

func contains(haystack, needle string) bool {
	return len(haystack) >= len(needle) && (haystack == needle || indexOf(haystack, needle) >= 0)
}

func indexOf(haystack, needle string) int {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return i
		}
	}
	return -1
}
