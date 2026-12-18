package artwork

import (
	"bufio"
	"database/sql"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"javsp-go/internal/fnos"
)

// TestArtworkTrimDBWALWriterHelper is the child process for
// TestPlaybackTwentyTimesStableOnReadOnlyWALTrimDB: it opens the trim database
// read-write, puts it in WAL mode and keeps committing tiny writes through its
// own descriptors (the fnOS app writing /trim/db) until stdin is closed.
func TestArtworkTrimDBWALWriterHelper(t *testing.T) {
	if os.Getenv("ARTWORK_TRIM_WRITER") != "1" {
		return
	}
	db, err := sql.Open("sqlite", os.Getenv("ARTWORK_TRIM_WRITER_DB"))
	if err != nil {
		fmt.Println("ERR", err)
		os.Exit(1)
	}
	fail := func(err error) {
		fmt.Println("ERR", err)
		os.Exit(1)
	}
	if _, err := db.Exec("PRAGMA journal_mode=WAL"); err != nil {
		fail(err)
	}
	// Attach the -wal/-shm while the files are still writable.
	if _, err := db.Exec("INSERT OR REPLACE INTO item_tag (item_guid, tag, type) VALUES ('writer', 'ready', 'Genre')"); err != nil {
		fail(err)
	}
	fmt.Println("READY")
	stop := make(chan struct{})
	go func() {
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
		close(stop)
	}()
	for i := 0; ; i++ {
		select {
		case <-stop:
			_ = db.Close()
			return
		default:
		}
		_, _ = db.Exec("INSERT OR REPLACE INTO item_tag (item_guid, tag, type) VALUES ('writer', ?, 'Genre')", "frame-"+strconv.Itoa(i))
	}
}

// startArtworkTrimWriter launches the child writer and waits until it reports
// READY (so -wal/-shm exist and are held by another process).
func startArtworkTrimWriter(t *testing.T, dbPath string) func() {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=TestArtworkTrimDBWALWriterHelper$")
	cmd.Env = append(os.Environ(), "ARTWORK_TRIM_WRITER=1", "ARTWORK_TRIM_WRITER_DB="+dbPath)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		_ = stdin.Close()
		_ = cmd.Wait()
	}
	t.Cleanup(stop)
	scanner := bufio.NewScanner(stdout)
	for scanner.Scan() {
		line := scanner.Text()
		if line == "READY" {
			return stop
		}
		if strings.HasPrefix(line, "ERR") {
			stop()
			t.Fatalf("trim writer failed: %s", line)
		}
	}
	stop()
	t.Fatalf("trim writer exited before READY: %v", scanner.Err())
	return stop
}

// TestPlaybackTwentyTimesStableOnReadOnlyWALTrimDB mirrors the NAS case: /trim/db
// is read-only (the trimmedia.db plus its -wal/-shm are read-only files) while
// fnOS keeps writing WAL/shm. /api/tasks/{id}/playback must answer 200 with the
// 飞牛影视 link on every one of 20 consecutive requests.
func TestPlaybackTwentyTimesStableOnReadOnlyWALTrimDB(t *testing.T) {
	f := newTestFixture(t)
	trimDir := filepath.Join(f.dir, "trim-db")
	if err := os.MkdirAll(trimDir, 0o755); err != nil {
		t.Fatal(err)
	}
	trimDB := filepath.Join(trimDir, "trimmedia.db")
	guid := "0123456789abcdef0123456789abcdef"
	hostVideo := filepath.ToSlash(f.video)
	createPlaybackTrimDB(t, trimDB, guid, hostVideo)

	stopWriter := startArtworkTrimWriter(t, trimDB)
	// Read-only mount: the reader process cannot write any of the three files.
	files := []string{trimDB, trimDB + "-wal", trimDB + "-shm"}
	var restorePerms []func()
	for _, path := range files {
		if err := os.Chmod(path, 0o444); err != nil {
			t.Fatal(err)
		}
		restorePerms = append(restorePerms, func() { _ = os.Chmod(path, 0o644) })
	}
	defer func() {
		for i := len(restorePerms) - 1; i >= 0; i-- {
			restorePerms[i]()
		}
	}()

	oldDataDir := fnos.DataDir
	fnos.SetDataDir(filepath.Join(f.dir, "fnos-data"))
	defer fnos.SetDataDir(oldDataDir)
	t.Setenv("JAVSP_FNOS_TRIM_DB", trimDB)
	t.Setenv("JAVSP_FNOS_TRIM_IMG_DIR", filepath.Join(f.dir, "trim-img"))
	t.Setenv("JAVSP_FNOS_WEB_URL", "http://fnos.example")

	for round := 0; round < 20; round++ {
		rec := f.request(t, "GET", "/api/tasks/task-1/playback", nil, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("playback round %d status=%d body=%s", round, rec.Code, rec.Body.String())
		}
		links := asList(decodeJSONBody(t, rec)["links"])
		if len(links) != 1 {
			t.Fatalf("playback round %d links=%v", round, links)
		}
		link := asMap(links[0])
		if stringOf(link["name"]) != "飞牛影视" || stringOf(link["url"]) != "http://fnos.example/v/video/"+guid {
			t.Fatalf("playback round %d link=%v", round, link)
		}
	}
	stopWriter()
	// Playback must never leave backup or journal files next to the database.
	entries, err := os.ReadDir(trimDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		switch {
		case strings.HasSuffix(entry.Name(), ".bak"), strings.HasSuffix(entry.Name(), "-journal"):
			t.Errorf("playback created %q next to the read-only trim database", entry.Name())
		case entry.Name() == "trimmedia.db", entry.Name() == "trimmedia.db-wal", entry.Name() == "trimmedia.db-shm":
		default:
			t.Errorf("unexpected file %q in the trim database directory", entry.Name())
		}
	}
}

// createPlaybackTrimDB builds the minimal trimmedia schema playback's
// loadColumns expects (item/person/item_person/item_tag) plus one Movie row
// matching the fixture video's host path.
func createPlaybackTrimDB(t *testing.T, path, guid, video string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	statements := []string{
		"CREATE TABLE item (guid TEXT, type TEXT, path TEXT, title TEXT)",
		"CREATE TABLE person (guid TEXT, lan TEXT, name TEXT)",
		"CREATE TABLE item_person (item_guid TEXT, person_guid TEXT, role TEXT, job TEXT)",
		"CREATE TABLE item_tag (item_guid TEXT, tag TEXT, type TEXT)",
	}
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec("INSERT INTO item (guid, type, path, title) VALUES (?, 'Movie', ?, 'ABC-123')", guid, video); err != nil {
		t.Fatal(err)
	}
}
