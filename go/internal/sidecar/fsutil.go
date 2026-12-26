package sidecar

import (
	"os"
	"path/filepath"
)

// WriteFileAtomic writes data to a temp sibling, fsyncs it, renames it over
// path and fsyncs the directory when the platform supports it.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Chmod(tmpName, perm); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if dirFile, err := os.Open(dir); err == nil {
		_ = dirFile.Sync()
		_ = dirFile.Close()
	}
	return nil
}

// ReadJSONFile returns json contents or fallback on read/parse errors,
// mirroring storage._read_json.
func ReadJSONFile(path string, fallback any) any {
	data, err := os.ReadFile(path)
	if err != nil {
		return fallback
	}
	value, err := decodeJSON(data)
	if err != nil {
		return fallback
	}
	return value
}
func dirOf(path string) string { return filepath.Dir(path) }
