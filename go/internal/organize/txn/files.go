package txn

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// pathExists mirrors os.path.exists (follows symlinks; dangling links false).
func pathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// pathLexists mirrors os.path.lexists.
func pathLexists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func pathIsSymlink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

func pathIsDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func pathIsRegular(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// sameFile mirrors os.path.samefile while preserving the stat error when one
// side is missing (Python's samefile raises OSError).
func sameFile(a, b string) (bool, error) {
	ai, err := os.Stat(a)
	if err != nil {
		return false, err
	}
	bi, err := os.Stat(b)
	if err != nil {
		return false, err
	}
	return os.SameFile(ai, bi), nil
}

// unlinkStrict mirrors Path.unlink(): missing files and directories are errors.
func unlinkStrict(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return &os.PathError{Op: "unlink", Path: path, Err: fmt.Errorf("is a directory")}
	}
	return os.Remove(path)
}

// unlinkMissingOK mirrors Path.unlink(missing_ok=True): missing paths are
// ignored, directories are still errors (unlike os.Remove on an empty dir).
func unlinkMissingOK(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if info.IsDir() {
		return &os.PathError{Op: "unlink", Path: path, Err: fmt.Errorf("is a directory")}
	}
	return os.Remove(path)
}

// absPath mirrors Path(path).absolute(): relative paths are anchored at cwd.
func absPath(path string) (string, error) {
	if path == "" {
		path = "."
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.Clean(abs), nil
}

// resolvePath mirrors pathlib.Path.resolve(strict=False): resolve symlinks in
// the deepest existing ancestor and append remaining components.
func resolvePath(path string) (string, error) {
	if path == "" {
		path = "."
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	cur := filepath.Clean(abs)
	var tail []string
	for {
		resolved, evalErr := filepath.EvalSymlinks(cur)
		if evalErr == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return filepath.Clean(resolved), nil
		}
		if !errors.Is(evalErr, fs.ErrNotExist) {
			return "", evalErr
		}
		if _, lerr := os.Lstat(cur); lerr == nil {
			return "", evalErr
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			for i := len(tail) - 1; i >= 0; i-- {
				abs = filepath.Join(abs, tail[i])
			}
			return filepath.Clean(abs), nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

// pathInside mirrors Path.is_relative_to: lexical containment (equal counts).
func pathInside(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// pathlibSuffix mirrors pathlib.PurePath.suffix (distinct from os.path.splitext
// for leading dots and trailing dots).
func pathlibSuffix(path string) string {
	base := filepath.Base(path)
	if base == "." || base == string(filepath.Separator) {
		return ""
	}
	idx := strings.LastIndexByte(base, '.')
	if idx <= 0 || idx == len(base)-1 {
		return ""
	}
	return base[idx:]
}

// copy2File mirrors shutil.copy2 + the explicit fsync done by _prepare after a
// cross-device copy: data, permissions and mtime are copied, then the file is
// opened read-write and fsynced.
func copy2File(src, dst string, info os.FileInfo) (err error) {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm())
	if err != nil {
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(dst)
		}
	}()
	if _, err = io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err = out.Sync(); err != nil {
		_ = out.Close()
		return err
	}
	if err = out.Close(); err != nil {
		return err
	}
	if err = os.Chtimes(dst, info.ModTime(), info.ModTime()); err != nil {
		return err
	}
	// Python reopens staged with r+b and calls os.fsync after copy2.
	syncFile, err := os.OpenFile(dst, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	if err = syncFile.Sync(); err != nil {
		_ = syncFile.Close()
		return err
	}
	if err = syncFile.Close(); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// pathMtime is a small helper for tests and error formatting.
func pathMtime(path string) (time.Time, error) {
	info, err := os.Stat(path)
	if err != nil {
		return time.Time{}, err
	}
	return info.ModTime(), nil
}

// pathIsFile mirrors Path.is_file (follows symlinks; regular files only).
func pathIsFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}
