//go:build !linux

package tasks

import "os"

var platformHeaderHint func(*os.File) error // nil: no supported per-open hint
