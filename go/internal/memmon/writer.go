package memmon

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// WriterConfig configures the rotating JSONL log. Zero values take the
// package defaults (1 MiB per file, 3 backups, 8 KiB per line), giving a hard
// ceiling of 4 MiB for the whole log family.
type WriterConfig struct {
	Path         string
	MaxFileBytes int
	MaxBackups   int
	MaxLineBytes int
}

// Writer appends bounded JSONL lines and rotates the file by size and count.
// All operations are safe for concurrent use. Failures (permissions, full
// disk) are returned to the caller and never block or crash the service.
type Writer struct {
	path         string
	maxFileBytes int
	maxBackups   int
	maxLineBytes int
	mu           sync.Mutex
}

// NewWriter builds a Writer, filling zero caps with the package defaults.
func NewWriter(cfg WriterConfig) *Writer {
	if cfg.MaxFileBytes <= 0 {
		cfg.MaxFileBytes = MaxFileBytes
	}
	if cfg.MaxBackups <= 0 {
		cfg.MaxBackups = MaxBackups
	}
	if cfg.MaxLineBytes <= 0 {
		cfg.MaxLineBytes = MaxLineBytes
	}
	return &Writer{
		path:         cfg.Path,
		maxFileBytes: cfg.MaxFileBytes,
		maxBackups:   cfg.MaxBackups,
		maxLineBytes: cfg.MaxLineBytes,
	}
}

// Path returns the current log file path.
func (w *Writer) Path() string { return w.path }

// FileName returns the log basename (safe to show in the admin API).
func (w *Writer) FileName() string { return filepath.Base(w.path) }

// MaxFileBytes / MaxBackups / MaxLineBytes / MaxTotalBytes expose the
// effective caps for the admin status payload.
func (w *Writer) MaxFileBytes() int  { return w.maxFileBytes }
func (w *Writer) MaxBackups() int    { return w.maxBackups }
func (w *Writer) MaxLineBytes() int  { return w.maxLineBytes }
func (w *Writer) MaxTotalBytes() int { return w.maxFileBytes * (w.maxBackups + 1) }

func (w *Writer) backupPath(index int) string {
	return w.path + "." + strconv.Itoa(index)
}

// Append writes one complete JSON object as a single JSONL line. Lines larger
// than MaxLineBytes (or MaxFileBytes) are rejected instead of being truncated,
// so the file always contains valid, bounded JSONL records.
func (w *Writer) Append(line []byte) error {
	if w == nil || w.path == "" {
		return errors.New("memory-monitor writer is not configured")
	}
	if len(line) == 0 {
		return errors.New("empty log line")
	}
	if len(line) > w.maxLineBytes {
		return fmt.Errorf("log line exceeds %d bytes", w.maxLineBytes)
	}
	if len(line)+1 > w.maxFileBytes {
		return fmt.Errorf("log line exceeds file cap %d bytes", w.maxFileBytes)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if dir := filepath.Dir(w.path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	size := int64(0)
	if info, err := os.Stat(w.path); err == nil {
		size = info.Size()
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if size > 0 && size+int64(len(line))+1 > int64(w.maxFileBytes) {
		if err := w.rotateLocked(); err != nil {
			return err
		}
	}
	file, err := os.OpenFile(w.path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	payload := make([]byte, 0, len(line)+1)
	payload = append(payload, line...)
	payload = append(payload, '\n')
	if _, err := file.Write(payload); err != nil {
		return err
	}
	return nil
}

// rotateLocked shifts .N backups and moves the current file to .1. The caller
// holds w.mu.
func (w *Writer) rotateLocked() error {
	if w.maxBackups <= 0 {
		if err := os.Remove(w.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := os.Remove(w.backupPath(w.maxBackups)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for index := w.maxBackups - 1; index >= 1; index-- {
		src := w.backupPath(index)
		dst := w.backupPath(index + 1)
		if err := os.Rename(src, dst); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if err := os.Rename(w.path, w.backupPath(1)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// Clear removes the fixed log family (current + configured backups) under the
// writer mutex and reports how many files/bytes/lines were removed. It never
// touches any other file in the directory.
func (w *Writer) Clear() (files int, bytes int64, lines int, err error) {
	if w == nil || w.path == "" {
		return 0, 0, 0, nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	paths := make([]string, 0, w.maxBackups+1)
	paths = append(paths, w.path)
	for index := 1; index <= w.maxBackups; index++ {
		paths = append(paths, w.backupPath(index))
	}
	var firstErr error
	for _, path := range paths {
		info, statErr := os.Stat(path)
		if statErr != nil {
			if errors.Is(statErr, fs.ErrNotExist) {
				continue
			}
			if firstErr == nil {
				firstErr = statErr
			}
			continue
		}
		if data, readErr := os.ReadFile(path); readErr == nil {
			for _, line := range strings.Split(string(data), "\n") {
				if strings.TrimSpace(line) != "" {
					lines++
				}
			}
		}
		if removeErr := os.Remove(path); removeErr != nil && !errors.Is(removeErr, fs.ErrNotExist) {
			if firstErr == nil {
				firstErr = removeErr
			}
			continue
		}
		files++
		bytes += info.Size()
	}
	return files, bytes, lines, firstErr
}

// Stats returns the on-disk log family sizes (basename only, no paths).
func (w *Writer) Stats() HistoryStats {
	stats := HistoryStats{File: w.FileName()}
	if w == nil || w.path == "" {
		return stats
	}
	if info, err := os.Stat(w.path); err == nil {
		stats.FileExists = true
		stats.CurrentBytes = info.Size()
		stats.TotalBytes += info.Size()
	}
	for index := 1; index <= w.maxBackups; index++ {
		if info, err := os.Stat(w.backupPath(index)); err == nil {
			stats.BackupFiles++
			stats.TotalBytes += info.Size()
		}
	}
	return stats
}

// readTail reads at most maxBytes from the end of path, dropping a partial
// first line when the start was cut. It returns the lines found and the read
// error (if any); a missing file yields (nil, nil).
func readTail(path string, maxBytes int64) ([]string, error) {
	file, err := os.Open(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	startedMidLine := false
	if info.Size() > maxBytes {
		if _, err := file.Seek(info.Size()-maxBytes, io.SeekStart); err != nil {
			return nil, err
		}
		startedMidLine = true
	}
	data, err := io.ReadAll(io.LimitReader(file, maxBytes))
	if err != nil {
		return nil, err
	}
	text := string(data)
	if startedMidLine {
		if index := strings.IndexByte(text, '\n'); index >= 0 {
			text = text[index+1:]
		} else {
			text = ""
		}
	}
	if text == "" {
		return nil, nil
	}
	rawLines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	lines := make([]string, 0, len(rawLines))
	for _, line := range rawLines {
		line = strings.TrimSpace(line)
		if line == "" || len(line) > MaxLineBytes*2 {
			// Skip blank or implausibly long lines (external corruption).
			continue
		}
		lines = append(lines, line)
	}
	return lines, nil
}

// readAllLines returns the log lines oldest -> newest across the rotated
// family. A read error on one file still returns the lines from the others.
func (w *Writer) readAllLines() ([]string, error) {
	if w == nil || w.path == "" {
		return nil, nil
	}
	maxBytes := int64(w.maxFileBytes) + int64(w.maxLineBytes) + 1
	var out []string
	var firstErr error
	paths := make([]string, 0, w.maxBackups+1)
	for index := w.maxBackups; index >= 1; index-- {
		paths = append(paths, w.backupPath(index))
	}
	paths = append(paths, w.path)
	for _, path := range paths {
		lines, err := readTail(path, maxBytes)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		out = append(out, lines...)
	}
	return out, firstErr
}

// RecentLines returns up to limit most recent lines in chronological order and
// whether older lines existed.
func (w *Writer) RecentLines(limit int) ([]string, bool, error) {
	lines, err := w.readAllLines()
	if err != nil && len(lines) == 0 {
		return nil, false, err
	}
	truncated := false
	if limit > 0 && len(lines) > limit {
		truncated = true
		lines = lines[len(lines)-limit:]
	}
	if lines == nil {
		lines = []string{}
	}
	return lines, truncated, err
}

// Export returns at most maxLines newest lines whose total size fits in
// maxBytes, as chronological JSONL bytes. Any cut sets truncated.
func (w *Writer) Export(maxLines, maxBytes int) ([]byte, int, bool, error) {
	lines, err := w.readAllLines()
	if err != nil && len(lines) == 0 {
		return nil, 0, false, err
	}
	truncated := false
	if maxLines > 0 && len(lines) > maxLines {
		truncated = true
		lines = lines[len(lines)-maxLines:]
	}
	if maxBytes > 0 {
		total := 0
		start := len(lines)
		for index := len(lines) - 1; index >= 0; index-- {
			size := len(lines[index]) + 1
			if total+size > maxBytes {
				truncated = true
				break
			}
			total += size
			start = index
		}
		if start > 0 {
			lines = lines[start:]
		}
	}
	if len(lines) == 0 {
		return []byte{}, 0, truncated, err
	}
	body := strings.Join(lines, "\n") + "\n"
	return []byte(body), len(lines), truncated, err
}
