package fnos

import (
	"bufio"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

// codedError mimics modernc.org/sqlite's *sqlite.Error for error-classification
// tests without having to provoke every SQLite failure.
type codedError int

func (e codedError) Error() string { return fmt.Sprintf("sqlite error code %d", int(e)) }
func (e codedError) Code() int     { return int(e) }

func fileBytes(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir %s: %v", dir, err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

// TestTrimDBWALWriterHelper is the child process for the read-only WAL tests.
// It opens the trim database read-write, switches it to WAL, optionally
// creates the schema, inserts a marker row and then keeps the connection open
// (holding the -shm locks) until stdin is closed. Another process therefore
// looks like the fnOS app writing /trim/db while the mount is read-only.
func TestTrimDBWALWriterHelper(t *testing.T) {
	if os.Getenv("TRIMDB_WAL_WRITER") != "1" {
		return
	}
	path := os.Getenv("TRIMDB_WAL_WRITER_DB")
	writer, err := sql.Open("sqlite", path)
	if err != nil {
		fmt.Println("ERR", err)
		os.Exit(1)
	}
	fail := func(err error) {
		fmt.Println("ERR", err)
		os.Exit(1)
	}
	if _, err := writer.Exec("PRAGMA journal_mode=WAL"); err != nil {
		fail(err)
	}
	if os.Getenv("TRIMDB_WAL_WRITER_SCHEMA") == "create" {
		createTrimDB(t, path)
		if _, err := writer.Exec("INSERT INTO item (guid, type, path, title) VALUES ('0123456789abcdef0123456789abcdef', 'Movie', '/host/ABC-123/ABC-123.mp4', 'ABC-123')"); err != nil {
			fail(err)
		}
	}
	// Keep writing small rows so the WAL and its shared-memory index stay
	// active while the parent reads.
	if _, err := writer.Exec("INSERT OR REPLACE INTO item_tag (item_guid, tag, type) VALUES ('writer', 'ready', 'Genre')"); err != nil {
		fail(err)
	}
	fmt.Println("READY")
	stop := make(chan struct{})
	go func() {
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
		close(stop)
	}()
	if os.Getenv("TRIMDB_WAL_WRITER_MODE") != "loop" {
		<-stop
		_ = writer.Close()
		return
	}
	for i := 0; ; i++ {
		select {
		case <-stop:
			_ = writer.Close()
			return
		default:
		}
		_, _ = writer.Exec("INSERT OR REPLACE INTO item_tag (item_guid, tag, type) VALUES ('writer', ?, 'Genre')", "frame-"+strconv.Itoa(i))
	}
}

// startWALWriter launches the child writer and waits until it reports READY.
// loop keeps committing WAL frames while the reader works; otherwise the child
// only holds the -shm locks. The returned stop function closes stdin and
// reaps the child.
func startWALWriter(t *testing.T, dbPath string, createSchema, loop bool) func() {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=TestTrimDBWALWriterHelper$")
	cmd.Env = append(os.Environ(), "TRIMDB_WAL_WRITER=1", "TRIMDB_WAL_WRITER_DB="+dbPath)
	if createSchema {
		cmd.Env = append(cmd.Env, "TRIMDB_WAL_WRITER_SCHEMA=create")
	}
	if loop {
		cmd.Env = append(cmd.Env, "TRIMDB_WAL_WRITER_MODE=loop")
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("writer stdin: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("writer stdout: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start wal writer: %v", err)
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
			t.Fatalf("wal writer failed: %s", line)
		}
	}
	stop()
	t.Fatalf("wal writer exited before READY: %v", scanner.Err())
	return stop
}

// ---------------------------------------------------------------------------
// DSN parity with javsp_web/fnos_bridge/database.py connect()
// ---------------------------------------------------------------------------

func TestSQLiteFileDSNMatchesPythonConnect(t *testing.T) {
	absolute := func(p string) string {
		abs, err := filepath.Abs(p)
		if err != nil {
			t.Fatal(err)
		}
		return filepath.ToSlash(abs)
	}
	cases := []struct{ path, mode string }{
		{"/trim/db/trimmedia.db", "ro"},
		{"/trim/db/trimmedia.db", "rw"},
		{filepath.Join("weird dir", "db #1%x&y.db"), "ro"},
		{filepath.Join("飞牛影视", "trimmedia.db"), "ro"},
	}
	for _, c := range cases {
		got := sqliteFileDSN(c.path, c.mode)
		want := "file:" + (&url.URL{Path: absolute(c.path)}).EscapedPath() + "?mode=" + c.mode
		if got != want {
			t.Errorf("sqliteFileDSN(%q, %q) = %q, want %q", c.path, c.mode, got, want)
		}
		if strings.Count(got, "?") != 1 || !strings.HasSuffix(got, "?mode="+c.mode) {
			t.Errorf("DSN %q must carry exactly one query string (?mode=%s)", got, c.mode)
		}
		if strings.Contains(got, " ") || strings.Contains(got, "#") {
			t.Errorf("DSN %q must percent-escape spaces and '#'", got)
		}
	}
	// A directory with space, '#' and '%' must round-trip through SQLite.
	dir := filepath.Join(t.TempDir(), "trim #1%x")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dir, "trimmedia.db")
	createTrimDB(t, dbPath)
	db, err := OpenTrimDB(TrimDBConfig{Path: dbPath, ImgRoot: dir, PathMap: map[string]string{}, ReadOnly: true})
	if err != nil {
		t.Fatalf("read-only open with escaped URI path: %v", err)
	}
	if _, err := db.QueryInt("SELECT COUNT(*) FROM item"); err != nil {
		t.Fatalf("query on escaped URI path: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

// ---------------------------------------------------------------------------
// read-only open semantics
// ---------------------------------------------------------------------------

func TestOpenTrimDBReadOnlyMirrorsPythonConnect(t *testing.T) {
	f := newFixture(t)
	f.addItem("guid-1", "Movie", "/host/ABC-123/ABC-123.mp4", "ABC-123")
	writer, err := sql.Open("sqlite", f.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if _, err := writer.Exec("PRAGMA journal_mode=WAL"); err != nil {
		t.Fatal(err)
	}
	// Committed row that lives only in the WAL while the writer stays open.
	if _, err := writer.Exec("INSERT INTO item (guid, type, path, title) VALUES ('wal-row', 'Movie', '/host/WAL-001/WAL-001.mp4', 'WAL 标题')"); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(f.dbPath + suffix); err != nil {
			t.Fatalf("WAL mode must leave %s behind: %v", suffix, err)
		}
	}
	beforeDB := fileBytes(t, f.dbPath)
	beforeNames := dirNames(t, f.root)

	db, err := OpenTrimDB(TrimDBConfig{Path: f.dbPath, ImgRoot: f.img, PathMap: f.settings.PathMap, ReadOnly: true})
	if err != nil {
		t.Fatalf("read-only open on WAL database: %v", err)
	}
	// database.connect(): trusted_schema=OFF, query_only=ON, timeout=3.
	for pragma, want := range map[string]int64{"query_only": 1, "trusted_schema": 0, "busy_timeout": 3000} {
		got, err := db.QueryInt("PRAGMA " + pragma)
		if err != nil {
			t.Fatalf("PRAGMA %s: %v", pragma, err)
		}
		if got != want {
			t.Errorf("PRAGMA %s = %d, want %d", pragma, got, want)
		}
	}
	rows, err := db.QueryMaps("SELECT guid, path, title FROM item WHERE type IN ('Movie', 'Episode') AND path = ? LIMIT 2", "/host/WAL-001/WAL-001.mp4")
	if err != nil {
		t.Fatalf("query WAL row: %v", err)
	}
	if len(rows) != 1 || pythonStr(rows[0]["title"]) != "WAL 标题" {
		t.Fatalf("WAL rows = %v", rows)
	}
	// A read-only handle must refuse writes instead of touching /trim/db.
	if _, err := db.ExecResult("INSERT INTO item (guid, type, path, title) VALUES ('ro-write', 'Movie', '/x', 'x')"); err == nil {
		t.Fatal("read-only handle accepted an INSERT")
	}
	if _, err := db.ExecResult("UPDATE item SET title='x' WHERE guid='guid-1'"); err == nil {
		t.Fatal("read-only handle accepted an UPDATE")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if after := fileBytes(t, f.dbPath); string(after) != string(beforeDB) {
		t.Error("read-only handle modified the database file")
	}
	if afterNames := dirNames(t, f.root); strings.Join(afterNames, ",") != strings.Join(beforeNames, ",") {
		t.Errorf("read-only handle created files: before=%v after=%v", beforeNames, afterNames)
	}
	// The writer's row is untouched and the refused write left nothing behind.
	var count int
	if err := writer.QueryRow("SELECT COUNT(*) FROM item WHERE guid='ro-write'").Scan(&count); err != nil || count != 0 {
		t.Errorf("refused write reached the database: count=%d err=%v", count, err)
	}
}

// TestOpenTrimDBReadOnlyStableWhileWriterUpdatesWAL mirrors the NAS symptom:
// fnOS keeps committing to WAL/shm while playback opens the read-only handle
// and queries 20 times in a row.
func TestOpenTrimDBReadOnlyStableWhileWriterUpdatesWAL(t *testing.T) {
	f := newFixture(t)
	f.addItem("guid-1", "Movie", "/host/ABC-123/ABC-123.mp4", "ABC-123")
	writer, err := sql.Open("sqlite", f.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Exec("PRAGMA journal_mode=WAL"); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Exec("PRAGMA busy_timeout=3000"); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			tag := "标签-" + strconv.Itoa(i%64)
			_, _ = writer.Exec("INSERT OR REPLACE INTO item_tag (item_guid, tag, type) VALUES ('guid-1', ?, 'Genre')", tag)
			_, _ = writer.Exec("UPDATE item SET title = ? WHERE guid='guid-1'", "ABC-123-"+strconv.Itoa(i))
		}
	}()
	defer func() {
		close(stop)
		wg.Wait()
		_ = writer.Close()
	}()
	for round := 0; round < 20; round++ {
		db, err := OpenTrimDB(TrimDBConfig{Path: f.dbPath, ImgRoot: f.img, PathMap: f.settings.PathMap, ReadOnly: true})
		if err != nil {
			t.Fatalf("round %d: read-only open: %v", round, err)
		}
		rows, err := db.QueryMaps("SELECT guid, path, title FROM item WHERE type IN ('Movie', 'Episode') AND path = ? LIMIT 2", "/host/ABC-123/ABC-123.mp4")
		_ = db.Close()
		if err != nil {
			t.Fatalf("round %d: playback lookup: %v", round, err)
		}
		if len(rows) != 1 || pythonStr(rows[0]["guid"]) != "guid-1" {
			t.Fatalf("round %d: rows = %v", round, rows)
		}
	}
}

// TestOpenTrimDBReadOnlyOnReadOnlyDirectoryWithWAL simulates /trim/db:ro: the
// trimmedia.db plus its -wal and -shm are read-only and the directory itself
// is not writable, so SQLite can neither create the -shm nor checkpoint.
func TestOpenTrimDBReadOnlyOnReadOnlyDirectoryWithWAL(t *testing.T) {
	f := newFixture(t)
	f.addItem("guid-1", "Movie", "/host/ABC-123/ABC-123.mp4", "ABC-123")
	writer, err := sql.Open("sqlite", f.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Exec("PRAGMA journal_mode=WAL"); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Exec("INSERT INTO item (guid, type, path, title) VALUES ('wal-row', 'Movie', '/host/WAL-001/WAL-001.mp4', 'WAL 标题')"); err != nil {
		t.Fatal(err)
	}
	roDir := filepath.Join(f.root, "ro-db")
	if err := os.MkdirAll(roDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		source := fileBytes(t, f.dbPath+suffix)
		if err := os.WriteFile(filepath.Join(roDir, filepath.Base(f.dbPath)+suffix), source, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	_ = writer.Close()
	roDB := filepath.Join(roDir, filepath.Base(f.dbPath))
	// Read-only mount: every file 0444 and the directory 0555.
	var cleanup []func()
	for _, name := range []string{filepath.Base(roDB), filepath.Base(roDB) + "-wal", filepath.Base(roDB) + "-shm"} {
		path := filepath.Join(roDir, name)
		if err := os.Chmod(path, 0o444); err != nil {
			t.Fatal(err)
		}
		cleanup = append(cleanup, func() { _ = os.Chmod(path, 0o644) })
	}
	if err := os.Chmod(roDir, 0o555); err != nil {
		t.Fatal(err)
	}
	cleanup = append(cleanup, func() { _ = os.Chmod(roDir, 0o755) })
	defer func() {
		for i := len(cleanup) - 1; i >= 0; i-- {
			cleanup[i]()
		}
	}()
	// Whether the OS enforces the read-only directory (Linux non-root does,
	// Windows and root do not); the read-only files are enforced everywhere.
	dirEnforced := true
	if err := os.WriteFile(filepath.Join(roDir, "probe.tmp"), []byte("x"), 0o644); err == nil {
		dirEnforced = false
		_ = os.Remove(filepath.Join(roDir, "probe.tmp"))
		t.Log("directory permissions are not enforced in this environment; -wal/-shm remain read-only")
	}
	beforeShm := fileBytes(t, roDB+"-shm")
	beforeWAL := fileBytes(t, roDB+"-wal")
	beforeNames := dirNames(t, roDir)

	db, err := OpenTrimDB(TrimDBConfig{Path: roDB, ImgRoot: f.img, PathMap: f.settings.PathMap, ReadOnly: true})
	if err != nil {
		t.Fatalf("read-only open on read-only mount: %v", err)
	}
	rows, err := db.QueryMaps("SELECT guid, title FROM item WHERE guid = ?", "wal-row")
	if err != nil {
		t.Fatalf("read-only lookup on read-only mount: %v", err)
	}
	if len(rows) != 1 || pythonStr(rows[0]["title"]) != "WAL 标题" {
		t.Fatalf("rows = %v", rows)
	}
	if _, err := db.ExecResult("INSERT INTO item (guid, type, path, title) VALUES ('ro-write', 'Movie', '/x', 'x')"); err == nil {
		t.Fatal("read-only handle accepted an INSERT on a read-only database")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if string(fileBytes(t, roDB+"-shm")) != string(beforeShm) || string(fileBytes(t, roDB+"-wal")) != string(beforeWAL) {
		t.Error("read-only handle modified -wal/-shm")
	}
	if afterNames := dirNames(t, roDir); strings.Join(afterNames, ",") != strings.Join(beforeNames, ",") {
		t.Errorf("read-only handle changed the directory: before=%v after=%v", beforeNames, afterNames)
	}
	if dirEnforced {
		// Nothing may have been created next to the database (no -shm, no
		// journal) while it was read-only.
		for _, name := range beforeNames {
			if strings.HasSuffix(name, ".db-journal") {
				t.Errorf("unexpected journal file %q", name)
			}
		}
	}
}

// ---------------------------------------------------------------------------
// transient read-only WAL errors
// ---------------------------------------------------------------------------

func TestTransientReadOnlyErrorClassification(t *testing.T) {
	for _, code := range []int{sqliteReadOnlyRecovery, sqliteReadOnlyCantLock, sqliteReadOnly, sqliteBusy, sqliteLocked} {
		if !transientReadOnlyError(codedError(code)) {
			t.Errorf("code %d must be classified as a transient read-only WAL error", code)
		}
	}
	for _, code := range []int{1, 11, 19, 20, 26} {
		if transientReadOnlyError(codedError(code)) {
			t.Errorf("code %d must not be retried", code)
		}
	}
	if transientReadOnlyError(errors.New("plain")) {
		t.Error("a plain error must not be classified as a transient SQLite error")
	}
	if transientReadOnlyError(nil) {
		t.Error("nil must not be classified as a transient SQLite error")
	}
}

func TestRetryReadOnlyTransientWALErrors(t *testing.T) {
	// A read-only handle retries a spurious SQLITE_READONLY_RECOVERY until the
	// writer finishes rewriting the wal-index header.
	var attempts []int
	db := &TrimDB{readOnly: true, readRetryHook: func(attempt int) { attempts = append(attempts, attempt) }}
	calls := 0
	err := db.retryRead(func() error {
		calls++
		if calls <= 2 {
			return codedError(sqliteReadOnlyRecovery)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("transient read-only error must heal: %v", err)
	}
	if calls != 3 || len(attempts) != 2 || attempts[0] != 1 || attempts[1] != 2 {
		t.Errorf("calls=%d attempts=%v, want 3 calls with hooks 1,2", calls, attempts)
	}
	// Retries are bounded.
	attempts = nil
	calls = 0
	err = db.retryRead(func() error {
		calls++
		return codedError(sqliteReadOnlyRecovery)
	})
	if err == nil || calls != trimReadRetries+1 || len(attempts) != trimReadRetries {
		t.Errorf("bounded retries: err=%v calls=%d attempts=%d", err, calls, len(attempts))
	}
	// Non-transient errors surface on the first attempt.
	attempts = nil
	calls = 0
	err = db.retryRead(func() error {
		calls++
		return codedError(11)
	})
	if err == nil || calls != 1 || len(attempts) != 0 {
		t.Errorf("non-transient error must not be retried: err=%v calls=%d attempts=%d", err, calls, len(attempts))
	}
	// Write handles never retry, so real failures surface immediately.
	writeDB := &TrimDB{readRetryHook: func(int) { t.Error("write handle must not retry") }}
	calls = 0
	err = writeDB.retryRead(func() error {
		calls++
		return codedError(sqliteReadOnlyRecovery)
	})
	if err == nil || calls != 1 {
		t.Errorf("write handle: err=%v calls=%d", err, calls)
	}
}

// TestReadOnlyRetryHealsDirtyWalIndexHeader reproduces the NAS failure: an
// external (child-process) writer keeps the -shm locked while the mount is
// read-only, and the reader catches the wal-index header mid-update. SQLite
// 3.46.0 returns a spurious SQLITE_READONLY_RECOVERY ("attempt to write a
// readonly database", code 264) that the read-only handle must retry away.
func TestReadOnlyRetryHealsDirtyWalIndexHeader(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "trimmedia.db")
	shmPath := dbPath + "-shm"
	stop := startWALWriter(t, dbPath, true, false)
	// Make the -shm read-only so the reader follows the read-only mount path
	// (SQLite opens the -shm O_RDONLY and maps the wal-index read-only).
	if err := os.Chmod(shmPath, 0o444); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(shmPath, 0o644) }()

	// The dirty-header window is short, so capture and restore the wal-index
	// header from the retry hook to make the race deterministic.
	header := make([]byte, 48)
	readHeader := func() {
		f, err := os.Open(shmPath)
		if err != nil {
			t.Fatalf("open shm: %v", err)
		}
		defer f.Close()
		if _, err := f.ReadAt(header, 0); err != nil {
			t.Fatalf("read shm header: %v", err)
		}
	}
	writeHeader := func(data []byte) {
		// The test process owns the chmod; the reader already holds its own
		// O_RDONLY descriptor, so this does not change how it opened the -shm.
		if err := os.Chmod(shmPath, 0o644); err != nil {
			t.Fatalf("chmod shm rw: %v", err)
		}
		defer func() { _ = os.Chmod(shmPath, 0o444) }()
		f, err := os.OpenFile(shmPath, os.O_RDWR, 0)
		if err != nil {
			t.Fatalf("open shm rw: %v", err)
		}
		defer f.Close()
		if _, err := f.WriteAt(data, 0); err != nil {
			t.Fatalf("write shm header: %v", err)
		}
	}
	readHeader()
	healed := false
	db, err := OpenTrimDB(TrimDBConfig{
		Path: dbPath, ImgRoot: dir, PathMap: map[string]string{}, ReadOnly: true,
		ReadRetryHook: func(attempt int) {
			if !healed {
				writeHeader(header)
				healed = true
			}
		},
	})
	if err != nil {
		t.Fatalf("read-only open: %v", err)
	}
	defer db.Close()
	rows, err := db.QueryMaps("SELECT guid, title FROM item WHERE path = ?", "/host/ABC-123/ABC-123.mp4")
	if err != nil || len(rows) != 1 {
		t.Fatalf("baseline read: rows=%v err=%v", rows, err)
	}

	// Tear the two wal-index header copies apart (the writer's second copy is
	// left intact) so the next header read is dirty.
	corrupt := make([]byte, len(header))
	copy(corrupt, header)
	corrupt[0] ^= 0xff
	writeHeader(corrupt)

	rows, err = db.QueryMaps("SELECT guid, title FROM item WHERE path = ?", "/host/ABC-123/ABC-123.mp4")
	if err != nil {
		t.Fatalf("read-only handle did not retry the spurious SQLITE_READONLY_RECOVERY: %v", err)
	}
	if len(rows) != 1 || pythonStr(rows[0]["title"]) != "ABC-123" {
		t.Fatalf("rows after retry = %v", rows)
	}
	if !healed {
		t.Log("the -shm stayed writable for the reader (privileged/Windows directory); the dirty header was recovered without a retry")
	}
	stop()
}
