package tasks

import (
	"context"
	"testing"
)

// TestHistoricalPairedPreviewChildHiddenFromTopLevelAndReconciled covers 257
// compatibility for pre-existing (207-era) paired preview rows: they are no
// longer top-level workbench rows/selection items/metrics nor gap plan
// children (L-1), stay available via Record/Reconcile for audit, and a failed
// child can be marked reconciled by its primary task without changing its
// original status/error.
func TestHistoricalPairedPreviewChildHiddenFromTopLevelAndReconciled(t *testing.T) {
	store, temp := openTestStore(t)
	ctx := context.Background()
	primary := storeTestItem(temp, "primary-1", TaskSucceeded, map[string]any{
		"task_type": "scrape", "batch_id": "batch-old", "source": "manual",
	})
	pairedFail := storeTestItem(temp, "preview-old-fail", TaskFailed, map[string]any{
		"task_type": "preview", "batch_id": "batch-old", "source": "manual",
		"parallel_preview_of": "primary-1", "error": "无法读取视频信息：文件不可解码",
	})
	pairedOK := storeTestItem(temp, "preview-old-ok", TaskSucceeded, map[string]any{
		"task_type": "preview", "batch_id": "batch-old", "source": "manual",
		"parallel_preview_of": "primary-1",
	})
	normalFail := storeTestItem(temp, "normal-fail", TaskFailed, map[string]any{
		"task_type": "copy", "source": "manual", "error": "x",
	})
	if err := store.Replace(ctx, []Task{primary, pairedFail, pairedOK, normalFail}); err != nil {
		t.Fatal(err)
	}

	page, err := store.Page(ctx, TaskFilters{View: "manual", Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	items := page["items"].([]map[string]any)
	if len(items) != 2 {
		t.Fatalf("top-level items=%v (paired historical children must be hidden)", items)
	}
	for _, item := range items {
		if item["id"] == "preview-old-fail" || item["id"] == "preview-old-ok" {
			t.Fatalf("paired preview child leaked into top-level page: %v", item)
		}
	}
	metrics := page["metrics"].(map[string]any)
	if anyInt(metrics["total"]) != 2 || anyInt(metrics["failed"]) != 1 || anyInt(metrics["succeeded"]) != 1 {
		t.Fatalf("metrics must exclude paired preview children: %v", metrics)
	}

	selection, err := store.Selection(ctx, "all", "", "all", "")
	if err != nil {
		t.Fatal(err)
	}
	selItems := selection["items"].([]map[string]any)
	if len(selItems) != 2 {
		t.Fatalf("selection=%v", selItems)
	}
	for _, item := range selItems {
		id, _ := item["id"].(string)
		if id == "preview-old-fail" || id == "preview-old-ok" {
			t.Fatalf("paired preview child leaked into selection: %v", item)
		}
	}

	children, err := store.Children(ctx, "batch-old")
	if err != nil {
		t.Fatal(err)
	}
	if len(children) != 1 || children[0]["id"] != "primary-1" {
		t.Fatalf("gap child listing must hide historical paired preview children (L-1): %v", children)
	}
	// The paired rows themselves stay in the store for audit/reconciliation.
	for _, id := range []string{"preview-old-fail", "preview-old-ok"} {
		if rec, err := store.Record(ctx, id, false); err != nil || rec == nil {
			t.Fatalf("historical paired row %s must remain auditable: rec=%v err=%v", id, rec, err)
		}
	}

	changed, err := store.ReconcilePairedPreviewChildren(ctx, "primary-1", "主任务已生成预览图")
	if err != nil || changed != 1 {
		t.Fatalf("reconcile changed=%d err=%v", changed, err)
	}
	reconciled, err := store.Record(ctx, "preview-old-fail", true)
	if err != nil || reconciled == nil {
		t.Fatalf("record: %v %v", reconciled, err)
	}
	if reconciled.Status() != TaskFailed || reconciled.String("error") != "无法读取视频信息：文件不可解码" {
		t.Fatalf("reconciliation must preserve status/error audit: %v", reconciled)
	}
	if reconciled.String("preview_reconciled_by") != "primary-1" || reconciled.String("preview_reconciled_reason") != "主任务已生成预览图" {
		t.Fatalf("reconciled fields missing: %v", reconciled)
	}
	// Idempotent: no second change.
	if again, err := store.ReconcilePairedPreviewChildren(ctx, "primary-1", "主任务已生成预览图"); err != nil || again != 0 {
		t.Fatalf("second reconcile changed=%d err=%v", again, err)
	}
}
