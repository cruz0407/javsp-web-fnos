//go:build !linux

package mediatime

import (
	"os"
	"path/filepath"
)

func openTrusted(p string) (*os.File, error) {
	real, e := filepath.EvalSymlinks(p)
	if e != nil {
		return nil, e
	}
	if canonical(real) != canonical(p) {
		return nil, os.ErrPermission
	}
	return os.Open(p)
}
