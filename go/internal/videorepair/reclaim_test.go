package videorepair

import (
	"context"
	"testing"
	"time"
)

func TestJobReclaimsAfterExit(t *testing.T) {
	for _, tc := range []struct {
		stage, status string
		failure       Code
	}{
		{"cleanup", "success", ""}, {"verified", "success_retained", ""}, {"build", "failed", CodeDecodeError}, {"verify", "failed", CodePayloadChanged}, {"cancel", "cancelled", ""}, {"stop", "interrupted", ""}, {"restore", "rolled_back", ""},
	} {
		t.Run(tc.stage, func(t *testing.T) {
			store, err := OpenStore(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			now := time.Now().UTC().Format(time.RFC3339)
			batch := &BatchRecord{ID: "b_1", ActorID: "a", RequestID: "r1", PayloadHash: "h", CreatedAt: now, OrderMode: "selected", Schedule: "now"}
			job := &JobRecord{ID: "j_1", BatchID: batch.ID, FilmID: "f", SourceKey: "s", RelativeName: "a.mp4", Status: "running", Stage: tc.stage, Version: 1, CreatedAt: now, UpdatedAt: now}
			if err := store.CreateBatchAndJobs(batch, []*JobRecord{job}); err != nil {
				t.Fatal(err)
			}
			m := &Manager{store: store, clock: time.Now, progress: map[string]*JobProgress{job.ID: {}}}
			parent, cancel := context.WithCancel(context.Background())
			defer cancel()
			released, returned, calls := false, false, 0
			if !m.startJobTask(parent, job.ID, func() { released = true }, func(ctx context.Context) {
				defer func() { returned = true }()
				if tc.failure != "" {
					m.failJob(job.ID, tc.failure, "test", tc.status)
					return
				}
				if tc.status == "cancelled" || tc.status == "interrupted" {
					cancel()
					<-ctx.Done()
				}
				m.finishJob(job.ID, tc.status, nil)
			}, func() {
				calls++
				if !returned || !released || m.runCancel != nil || m.progress[job.ID] != nil {
					t.Error("reclaim ran before job cleanup")
				}
				if saved, err := store.GetJob(job.ID); err != nil || saved == nil || saved.Status != tc.status || saved.FinishedAt == "" {
					t.Error("reclaim ran before terminal status was published")
				}
			}) {
				t.Fatal("job not started")
			}
			m.wg.Wait()
			if calls != 1 {
				t.Fatalf("reclaim calls: %d", calls)
			}
		})
	}
}
