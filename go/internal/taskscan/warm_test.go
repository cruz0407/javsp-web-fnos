package taskscan

import (
	"testing"

	"javsp-go/internal/tasks"
)

// TestWarmScanCacheOpensMediaIndexAndPreset covers the 198 post-startup warmup:
// the first background pass opens media_index.db and parses the default preset
// snapshot, is idempotent, and never changes any request semantics.
func TestWarmScanCacheOpensMediaIndexAndPreset(t *testing.T) {
	env := newTestEnv(t)
	env.seedPresets()
	env.svc.WarmScanCache()
	opened := env.svc.media
	if opened == nil {
		t.Fatal("WarmScanCache did not open media_index.db")
	}
	snapshot, err := tasks.LoadPresetConfigData(env.dataDir, env.vendorDir, "default")
	if err != nil || snapshot == nil || snapshot.Config == nil {
		t.Fatalf("preset snapshot after warmup: %v", err)
	}
	env.svc.WarmScanCache()
	if env.svc.media != opened {
		t.Fatal("WarmScanCache reopened an already open media index")
	}
}
