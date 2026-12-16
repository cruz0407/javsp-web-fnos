package discovery

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// seamProvider is a minimal RankingProvider used to prove the exported
// RegisterProvider seam wires a provider feed into ranking reads.
type seamProvider struct {
	sources []map[string]any
	items   map[string][]any
	errs    map[string]error
	calls   []string
}

func (f *seamProvider) Sources() []map[string]any { return f.sources }

func (f *seamProvider) Fetch(source, period string) (any, error) {
	f.calls = append(f.calls, source+"/"+period)
	if err, ok := f.errs[source+"/"+period]; ok {
		return nil, err
	}
	return f.items[source+"/"+period], nil
}

func (f *seamProvider) URL(source, period string) string {
	return "https://provider.example.invalid/" + source + "/" + period
}

// TestRegisterProviderJoinsRankingReads covers the seam B2 asked for: a
// registered provider's sources appear in Sources(), are addressable through
// SourcePeriods/ChartURL/Get and store their rows in the shared cache file.
func TestRegisterProviderJoinsRankingReads(t *testing.T) {
	cache := NewRankingCache(filepath.Join(t.TempDir(), "rankings-cache.json"), nil)
	if got := len(cache.Sources()); got != len(SourceInfos) {
		t.Fatalf("built-in sources=%d want %d", got, len(SourceInfos))
	}

	provider := &seamProvider{
		sources: []map[string]any{
			{"id": "javranking_award", "name": "JavRanking · 受赏作品", "periods": []string{"all"}, "default_period": "all"},
			// Duplicate built-in ids must not be listed twice.
			{"id": "javdb", "name": "duplicate"},
		},
		items: map[string][]any{
			"javranking_award/all": {map[string]any{"code": "ABC-001", "title": "受赏片"}},
		},
	}
	cache.RegisterProvider(provider)
	cache.RegisterProvider(nil)

	sources := cache.Sources()
	if len(sources) != len(SourceInfos)+1 {
		t.Fatalf("sources=%d want %d (provider source deduplicated)", len(sources), len(SourceInfos)+1)
	}
	last := sources[len(sources)-1]
	if last["id"] != "javranking_award" {
		t.Fatalf("provider source not appended: %v", last)
	}

	if periods := cache.SourcePeriods("javranking_award"); len(periods) != 1 || periods[0] != "all" {
		t.Fatalf("provider periods=%v", periods)
	}
	if url := cache.ChartURL("javranking_award", "all"); url != "https://provider.example.invalid/javranking_award/all" {
		t.Fatalf("provider url=%q", url)
	}

	chart, err := cache.Get("javranking_award", nil, true)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if chart["source"] != "javranking_award" || chart["period"] != "all" {
		t.Fatalf("chart=%v", chart)
	}
	items, _ := chart["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("chart items=%v", chart["items"])
	}
	if len(provider.calls) == 0 || provider.calls[0] != "javranking_award/all" {
		t.Fatalf("provider fetch calls=%v", provider.calls)
	}

	// An unsupported period is still a selection error (422 class).
	if _, err := cache.Get("javranking_award", strPtr("daily"), false); err == nil || !IsSelectionError(err) {
		t.Fatalf("unsupported period err=%v want selection error", err)
	}

	// A provider returning no recognizable rows surfaces the not_indexed code.
	empty := &seamProvider{
		sources: []map[string]any{{"id": "javranking_empty", "name": "空榜", "periods": []string{"all"}}},
		items:   map[string][]any{"javranking_empty/all": {}},
	}
	cache.RegisterProvider(empty)
	if _, err := cache.Get("javranking_empty", nil, true); err == nil {
		t.Fatal("empty provider chart accepted")
	} else if !strings.Contains(err.Error(), "未返回可识别") {
		t.Fatalf("empty provider err=%v", err)
	}

	// A provider failure keeps the frozen SourceError code for the challenge path.
	broken := &seamProvider{
		sources: []map[string]any{{"id": "javranking_broken", "name": "失败榜", "periods": []string{"all"}}},
		errs:    map[string]error{"javranking_broken/all": errors.New("boom")},
	}
	cache.RegisterProvider(broken)
	if _, err := cache.Get("javranking_broken", nil, true); err == nil {
		t.Fatal("provider failure ignored")
	}
}

func strPtr(value string) *string { return &value }
