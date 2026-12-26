package tasks

import (
	"reflect"
	"testing"
)

func TestMissavFixCopySourceLabel(t *testing.T) {
	if got := copySourceLabels["missavfix"]; got != "MissAV（修复版）" {
		t.Fatalf("copySourceLabels[missavfix] = %q", got)
	}
}

func TestResolveCopyCrawlersUnifiesMissavAlias(t *testing.T) {
	cases := []struct {
		value any
		want  []string
	}{
		{[]any{"missav", "dmm", "missavfix", ""}, []string{"missavfix", "dmm"}},
		{[]string{"missavfix", "missav", "dmm"}, []string{"missavfix", "dmm"}},
		{"missav", []string{"missavfix"}},
	}
	for _, tc := range cases {
		if got := ResolveCopyCrawlers(tc.value); !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("ResolveCopyCrawlers(%v) = %v, want %v", tc.value, got, tc.want)
		}
	}
	config := map[string]any{"copywriting": map[string]any{"copy_crawlers": []any{"missav", "missavfix"}}}
	if got := CopyCrawlerNames(config); !reflect.DeepEqual(got, []string{"missavfix"}) {
		t.Fatalf("CopyCrawlerNames = %v, want [missavfix]", got)
	}
	if got := CopySourceSummary(config); got != "MissAV（修复版）" {
		t.Fatalf("CopySourceSummary = %q, want MissAV（修复版）", got)
	}
}
