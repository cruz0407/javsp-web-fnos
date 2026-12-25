package tasks

import "testing"

func TestMissavFixCopySourceLabel(t *testing.T) {
	if got := copySourceLabels["missavfix"]; got != "MissAV（修复版）" {
		t.Fatalf("copySourceLabels[missavfix] = %q", got)
	}
}
