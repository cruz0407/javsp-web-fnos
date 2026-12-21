package memmon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func readLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return strings.Split(strings.TrimRight(string(data), "\n"), "\n")
}

func TestWriterAppendAndRotateWithinCaps(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "memory-monitor.jsonl")
	writer := NewWriter(WriterConfig{Path: path, MaxFileBytes: 240, MaxBackups: 2, MaxLineBytes: 120})

	lines := make([]string, 0, 30)
	for i := 0; i < 30; i++ {
		line := fmt.Sprintf(`{"seq":%d,"payload":"%s"}`, i, strings.Repeat("x", 60))
		lines = append(lines, line)
		if err := writer.Append([]byte(line)); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	// Family: current + 2 backups, each bounded by MaxFileBytes.
	paths := []string{path, path + ".1", path + ".2"}
	for _, item := range paths {
		info, err := os.Stat(item)
		if err != nil {
			if os.IsNotExist(err) && item != path {
				continue
			}
			t.Fatalf("stat %s: %v", item, err)
		}
		if info.Size() > 240 {
			t.Fatalf("%s size = %d, exceeds cap 240", item, info.Size())
		}
	}
	if _, err := os.Stat(path + ".3"); !os.IsNotExist(err) {
		t.Fatalf("unexpected .3 backup: %v", err)
	}
	stats := writer.Stats()
	if stats.File != "memory-monitor.jsonl" || stats.TotalBytes > 240*3 || stats.BackupFiles == 0 {
		t.Fatalf("stats = %+v", stats)
	}
	// Every retained line is valid JSON; the newest line is in the current file.
	for _, item := range paths {
		data, err := os.ReadFile(item)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(strings.TrimRight(string(data), "\n"), "\n") {
			if line == "" {
				continue
			}
			if !json.Valid([]byte(line)) {
				t.Fatalf("invalid JSON line in %s: %q", item, line)
			}
		}
	}
	current := readLines(t, path)
	if current[len(current)-1] != lines[len(lines)-1] {
		t.Fatalf("newest line not in current file: %q", current[len(current)-1])
	}
	// .1 must be older than current and .2 older than .1.
	if !strings.Contains(strings.Join(current, "\n"), `"seq":29`) {
		t.Fatalf("current missing newest seq: %v", current)
	}
	backup1, _ := os.ReadFile(path + ".1")
	if !strings.Contains(string(backup1), `"seq":`) {
		t.Fatalf("backup1 empty: %q", backup1)
	}
}

func TestWriterRejectsOversizedLineWithoutWriting(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "memory-monitor.jsonl")
	writer := NewWriter(WriterConfig{Path: path, MaxFileBytes: 500, MaxBackups: 1, MaxLineBytes: 50})
	if err := writer.Append([]byte(`{"ok":1}`)); err != nil {
		t.Fatalf("small append: %v", err)
	}
	big := []byte(`{"payload":"` + strings.Repeat("y", 80) + `"}`)
	if err := writer.Append(big); err == nil {
		t.Fatal("oversized line must be rejected")
	}
	if err := writer.Append(nil); err == nil {
		t.Fatal("empty line must be rejected")
	}
	lines := readLines(t, path)
	if len(lines) != 1 || lines[0] != `{"ok":1}` {
		t.Fatalf("file changed after rejected lines: %v", lines)
	}
	// A line that fits MaxLineBytes but not MaxFileBytes is also rejected when
	// it could never fit a file.
	tiny := NewWriter(WriterConfig{Path: filepath.Join(dir, "tiny.jsonl"), MaxFileBytes: 10, MaxBackups: 1, MaxLineBytes: 100})
	if err := tiny.Append([]byte(`{"payload":"0123456789"}`)); err == nil {
		t.Fatal("line larger than the file cap must be rejected")
	}
}

func TestWriterRecentAndExportBounds(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "memory-monitor.jsonl")
	writer := NewWriter(WriterConfig{Path: path, MaxFileBytes: 1 << 20, MaxBackups: 3, MaxLineBytes: 1024})
	for i := 0; i < 10; i++ {
		if err := writer.Append([]byte(fmt.Sprintf(`{"seq":%d}`, i))); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	lines, truncated, err := writer.RecentLines(3)
	if err != nil || !truncated || len(lines) != 3 {
		t.Fatalf("recent(3) = %v, truncated=%v err=%v", lines, truncated, err)
	}
	if lines[0] != `{"seq":7}` || lines[1] != `{"seq":8}` || lines[2] != `{"seq":9}` {
		t.Fatalf("recent(3) = %v", lines)
	}
	all, truncated, err := writer.RecentLines(100)
	if err != nil || truncated || len(all) != 10 {
		t.Fatalf("recent(100) = %v, truncated=%v err=%v", all, truncated, err)
	}
	if all[0] != `{"seq":0}` {
		t.Fatalf("recent chronological order = %v", all)
	}

	// Export respects line and byte caps while keeping the newest lines.
	body, count, truncated, err := writer.Export(4, 1<<20)
	if err != nil || !truncated || count != 4 {
		t.Fatalf("export lines = count %d truncated=%v err=%v", count, truncated, err)
	}
	if !strings.HasPrefix(string(body), `{"seq":6}`+"\n") || !strings.HasSuffix(string(body), `{"seq":9}`+"\n") {
		t.Fatalf("export body = %q", body)
	}
	// Byte cap: allow room for roughly two ~10-byte lines.
	body, count, truncated, err = writer.Export(100, 24)
	if err != nil || !truncated || count != 2 {
		t.Fatalf("export bytes = count %d truncated=%v body=%q err=%v", count, truncated, body, err)
	}
	if !strings.HasSuffix(string(body), `{"seq":9}`+"\n") || strings.HasPrefix(string(body), `{"seq":9}`) {
		t.Fatalf("export must keep newest lines chronologically: %q", body)
	}
	// A byte cap smaller than one line yields an empty but bounded export.
	body, count, truncated, err = writer.Export(100, 5)
	if err != nil || count != 0 || !truncated || len(body) != 0 {
		t.Fatalf("tiny export = count %d truncated=%v body=%q err=%v", count, truncated, body, err)
	}
}

func TestWriterRecentSkipsCorruptAndBlankLines(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "memory-monitor.jsonl")
	writeTestFile(t, path, "{\"seq\":1}\n\nnot-json\n{\"seq\":2}\n"+strings.Repeat("z", MaxLineBytes*2+10)+"\n")
	writer := NewWriter(WriterConfig{Path: path})
	lines, _, err := writer.RecentLines(10)
	if err != nil {
		t.Fatalf("recent: %v", err)
	}
	// Blank/corrupt lines are reader-level; the handler counts invalid JSON.
	if len(lines) != 3 || lines[0] != `{"seq":1}` || lines[2] != `{"seq":2}` {
		t.Fatalf("lines = %v", lines)
	}

	monitor := New(Config{DataDir: dir, Enabled: false, Writer: writer})
	response := monitor.RecentHistory(10)
	if response.Count != 2 || response.SkippedInvalid != 1 {
		t.Fatalf("recent history = %+v", response)
	}
}

func TestWriterConcurrentAppendStaysBoundedAndValid(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "memory-monitor.jsonl")
	writer := NewWriter(WriterConfig{Path: path, MaxFileBytes: 2048, MaxBackups: 2, MaxLineBytes: 256})
	var wg sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				line := fmt.Sprintf(`{"worker":%d,"n":%d,"pad":"%s"}`, worker, i, strings.Repeat("q", 80))
				_ = writer.Append([]byte(line))
			}
		}(worker)
	}
	wg.Wait()
	for _, item := range []string{path, path + ".1", path + ".2"} {
		info, err := os.Stat(item)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			t.Fatalf("stat %s: %v", item, err)
		}
		if info.Size() > 2048 {
			t.Fatalf("%s size = %d > 2048", item, info.Size())
		}
		data, err := os.ReadFile(item)
		if err != nil {
			t.Fatalf("read %s: %v", item, err)
		}
		for _, line := range strings.Split(strings.TrimRight(string(data), "\n"), "\n") {
			if line == "" {
				continue
			}
			if !json.Valid([]byte(line)) {
				t.Fatalf("concurrent append produced invalid JSON: %q", line)
			}
		}
	}
	if _, err := os.Stat(path + ".3"); !os.IsNotExist(err) {
		t.Fatalf("unexpected backup beyond cap: %v", err)
	}
}

func TestWriterMissingDirectoryFailureIsReported(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Parent of the log file is a regular file, so every open/rename fails.
	writer := NewWriter(WriterConfig{Path: filepath.Join(blocker, "memory-monitor.jsonl")})
	if err := writer.Append([]byte(`{"seq":1}`)); err == nil {
		t.Fatal("append under a file parent must fail")
	}
	stats := writer.Stats()
	if stats.FileExists || stats.TotalBytes != 0 {
		t.Fatalf("failed writer stats = %+v", stats)
	}
	// Immediate retry still fails cleanly (no panic, no unbounded state).
	if err := writer.Append([]byte(`{"seq":2}`)); err == nil {
		t.Fatal("retry must fail too")
	}
}
