package tasks

import (
	"testing"

	"javsp-go/internal/contracts"
)

func TestProgressOperationEventsMapToStructuredOperations(t *testing.T) {
	type call struct {
		kind   string
		fields map[string]any
	}
	var calls []call
	manager := &Manager{cfg: ManagerConfig{OnOperation: func(kind string, fields map[string]any) {
		calls = append(calls, call{kind: kind, fields: fields})
	}}}
	task := Task{"id": "task-1", "task_type": "scrape"}
	manager.recordProgressOperation(task, contracts.IPCEvent{
		Stage: "images",
		Raw:   map[string]any{"stage": "images", "kind": "fanart", "status": "completed", "done": float64(2), "total": float64(3), "current": float64(2)},
	})
	manager.recordProgressOperation(task, contracts.IPCEvent{
		Stage: "image_processing",
		Raw:   map[string]any{"stage": "image_processing", "kind": "stills", "status": "completed", "count": float64(2), "failed": float64(0)},
	})
	manager.recordProgressOperation(task, contracts.IPCEvent{
		Stage: "resource_release",
		Raw: map[string]any{
			"stage": "resource_release", "operation": "stills_processing",
			"supported": true, "attempted": float64(2), "released": float64(2),
			"bytes": float64(4096), "path": "/media/secret.jpg", "title": "Secret",
		},
	})
	if len(calls) != 3 {
		t.Fatalf("calls = %+v", calls)
	}
	if calls[0].kind != "image_download" || calls[0].fields["task_id"] != "task-1" || calls[0].fields["kind"] != "fanart" {
		t.Fatalf("image call = %+v", calls[0])
	}
	if calls[1].kind != "image_processing" || calls[1].fields["kind"] != "stills" {
		t.Fatalf("processing call = %+v", calls[1])
	}
	if calls[2].kind != "file_release" || calls[2].fields["operation"] != "stills_processing" || calls[2].fields["released"] != float64(2) {
		t.Fatalf("release call = %+v", calls[2])
	}
	for key := range calls[2].fields {
		if key == "path" || key == "title" {
			t.Fatalf("unexpected sensitive field forwarded: %v", calls[2].fields)
		}
	}
}
