package sidecar

import (
	"os"
	"testing"
)

// TestHealthSnapshotKnownSources locks G1: the snapshot lists the full known
// registry (include_inactive=true) while the summary counts total=known and the
// remaining fields over active rows only.
func TestHealthSnapshotKnownSources(t *testing.T) {
	svc, _ := newTestHealth(t)
	svc.NoteCrawlerEvent(crawlerEvent("javdbfix", "failed", "timeout", "超时"))
	svc.NoteCrawlerEvent(crawlerEvent("javdbfix", "failed", "timeout", "超时"))
	known := []string{"airavfix", "avsox", "fc2", "javdbfix"}
	active := []string{"fc2", "javdbfix"}

	snap := svc.HealthSnapshot(known, active, true)
	rows, _ := snap.Get("sources")
	list := rows.([]any)
	if len(list) != len(known) {
		t.Fatalf("include_inactive=true must list all known sources: %d", len(list))
	}
	summaryRaw, _ := snap.Get("summary")
	summary := summaryRaw.(HealthSummary)
	if summary.Total != 4 {
		t.Fatalf("summary.total = %d want 4 (full registry)", summary.Total)
	}
	if summary.Active != 2 {
		t.Fatalf("summary.active = %d want 2", summary.Active)
	}
	// tripped counts only active rows (javdbfix is active+open).
	if summary.Tripped != 1 {
		t.Fatalf("summary.tripped = %d want 1", summary.Tripped)
	}
	// rows sorted by (severity, source); active flag set per selection.
	bySource := map[string]HealthView{}
	for _, raw := range list {
		row := raw.(HealthView)
		bySource[row.Source] = row
	}
	if !bySource["javdbfix"].Active || bySource["avsox"].Active {
		t.Fatalf("active flags wrong: javdbfix=%v avsox=%v", bySource["javdbfix"].Active, bySource["avsox"].Active)
	}

	// include_inactive=false lists only active rows.
	snapActive := svc.HealthSnapshot(known, active, false)
	rowsA, _ := snapActive.Get("sources")
	if len(rowsA.([]any)) != 2 {
		t.Fatalf("include_inactive=false must list active only: %d", len(rowsA.([]any)))
	}
}

// TestHealthResetAll locks G3: reset_all drops state and rebuilds defaults
// (settings back to DEFAULT_SETTINGS, sources unchecked).
func TestHealthResetAll(t *testing.T) {
	svc, dir := newTestHealth(t)
	svc.UpdateHealthSettings(map[string]any{"auto_probe_enabled": false, "probe_timeout_seconds": 99})
	svc.NoteCrawlerEvent(crawlerEvent("javdbfix", "failed", "timeout", "超时"))
	svc.ResetAll()
	settings := svc.HealthSettings()
	if !settings.AutoProbeEnabled || settings.ProbeTimeoutSeconds != 20 {
		t.Fatalf("reset_all must restore default settings: %+v", settings)
	}
	if len(svc.StateSources()) != 0 {
		t.Fatalf("reset_all must clear state sources: %v", svc.StateSources())
	}
	// state file removed
	if _, err := os.ReadFile(dir + "/" + HealthStateFile); err == nil {
		t.Fatalf("state file must be removed")
	}
}
