package tasks

import (
	"context"
	"javsp-go/internal/mediatime"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestV2LossNeverRecreatesLibraryHistory(t *testing.T) {
	s, d := openTestStore(t)
	p := filepath.Join(d, "movie.mp4")
	writeOverviewVideo(t, p, time.Now())
	insertOverviewFixture(t, s, overviewFixtureOptions{id: "film", video: p, createdAt: "2027-01-01T00:00:00Z"})
	if k := s.MediaTimes().Resolve(nil, []string{p}); !k.Known {
		t.Fatal(k)
	}
	if e := s.Close(); e != nil {
		t.Fatal(e)
	}
	if e := os.Remove(filepath.Join(d, mediatime.DurableFileName)); e != nil {
		t.Fatal(e)
	}
	cold, e := OpenTaskStore(d)
	if e != nil {
		t.Fatal(e)
	}
	defer cold.Close()
	ids, total, _ := overviewIDs(t, cold, TaskFilters{Sort: "added_at"})
	if total != 1 || strings.Join(ids, ",") != "film" || cold.MediaTimes().Exists() || cold.MediaTimes().Settled() {
		t.Fatal(ids, total)
	}
}
func TestV2LegacySnapshotAfterListClear(t *testing.T) {
	s, d := openTestStore(t)
	p := filepath.Join(d, "film.mp4")
	writeOverviewVideo(t, p, time.Now())
	ctx := context.Background()
	film := storeTestItem(d, "film", TaskSucceeded, map[string]any{"input_directory": p, "file_name": "film.mp4", "finished_at": "2025-01-02T00:00:00Z"})
	if e := s.Upsert(ctx, film); e != nil {
		t.Fatal(e)
	}
	if _, e := s.db.Exec(`DELETE FROM tasks;DELETE FROM task_store_meta WHERE key='media_time_v2_seen'`); e != nil {
		t.Fatal(e)
	}
	s.Close()
	if e := os.Remove(filepath.Join(d, mediatime.DurableFileName)); e != nil {
		t.Fatal(e)
	}
	cold, e := OpenTaskStore(d)
	if e != nil {
		t.Fatal(e)
	}
	defer cold.Close()
	var count int
	if e = cold.db.QueryRow(`SELECT count(*) FROM task_store_meta WHERE key='media_time_v2_seen'`).Scan(&count); e != nil || count != 1 {
		t.Fatal(count, e)
	}
	if got := cold.MediaTimes().Resolve(ctx, []string{p}); !got.Known {
		t.Fatal(got)
	}
}
