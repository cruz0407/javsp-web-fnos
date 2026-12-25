package crawlerconfig

import (
	"reflect"
	"testing"
)

func TestMissavFixRegistrationAndCopyAlias(t *testing.T) {
	if !OptionalFixCrawlers["missavfix"] {
		t.Fatal("missavfix must be an optional fix crawler")
	}
	if got := SourceLabel("missavfix"); got != "MissAV（修复版）" {
		t.Fatalf("SourceLabel(missavfix) = %q", got)
	}
	if got := CopySourceAliases["missav"]; got != "missavfix" {
		t.Fatalf("CopySourceAliases[missav] = %q", got)
	}
	got := ResolveCopyCrawlers([]any{"missav", "dmm", "missavfix", ""})
	want := []string{"missavfix", "dmm"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ResolveCopyCrawlers = %#v, want %#v", got, want)
	}
	if got := ResolveCopyCrawlers(nil); !reflect.DeepEqual(got, []string{"dmm", "jav321"}) {
		t.Fatalf("default copy crawlers changed: %#v", got)
	}
}
