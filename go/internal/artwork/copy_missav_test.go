package artwork

import "testing"

func TestMissavFixCopySourceLabel(t *testing.T) {
	if got := copySourceLabel("missavfix"); got != "MissAV（修复版）" {
		t.Fatalf("copySourceLabel(missavfix) = %q", got)
	}
}
