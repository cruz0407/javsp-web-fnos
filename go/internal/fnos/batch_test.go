package fnos

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRunFlushesSuccessInFifties verifies the 50-row success batch writer: a
// full sync of 55 films persists every entry, clears pending, and completes the
// batch summary with the exact counts.
func TestRunFlushesSuccessInFifties(t *testing.T) {
	f := newFixture(t)
	const movies = 55
	for index := 0; index < movies; index++ {
		name := fmt.Sprintf("M%03d", index)
		folder := filepath.Join(f.media, name)
		if err := os.MkdirAll(folder, 0o755); err != nil {
			t.Fatal(err)
		}
		writeBytes(t, filepath.Join(folder, name+".mp4"), []byte("video-"+name))
		content := strings.Replace(testNFO, "测试标题", "标题 "+name, 1)
		content = strings.Replace(content, "ABC-000", "M-"+name, 1)
		writeFile(t, filepath.Join(folder, "movie.nfo"), content)
		f.addItem("guid-"+name, "Video", "/host/"+name+"/"+name+".mp4", "旧 "+name)
	}
	summary := f.baseline()
	if summary.Found != movies || summary.Updated != movies || summary.Failed != 0 {
		t.Fatalf("summary = found %d updated %d failed %d, want %d/%d/0", summary.Found, summary.Updated, summary.Failed, movies, movies)
	}
	state := NewState(f.data)
	entries, err := state.Entries()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != movies {
		t.Fatalf("entries = %d, want %d (all 50+batches flushed)", len(entries), movies)
	}
	if count, _ := state.PendingCount(); count != 0 {
		t.Errorf("pending = %d, want 0", count)
	}
	stats, _ := state.Stats()
	if stats.LastBatch == nil || stats.LastBatch["status"] != "completed" ||
		stats.LastBatch["total"] != movies || stats.LastBatch["updated"] != movies {
		t.Errorf("last batch = %+v", stats.LastBatch)
	}
	// Incremental afterwards: all 55 unchanged, no walk, one audit rotation
	// batch of at most 8 films.
	next := RunOnce(f.settings, nil, RunOptions{Mode: "manual"})
	if next.Found != 0 || next.Unchanged != movies {
		t.Errorf("incremental after batch = found %d unchanged %d, want 0/%d", next.Found, next.Unchanged, movies)
	}
	if next.ThumbAudit.Checked > AUDIT_BATCH_LIMIT {
		t.Errorf("incremental audit checked %d films, want <= %d", next.ThumbAudit.Checked, AUDIT_BATCH_LIMIT)
	}
}
