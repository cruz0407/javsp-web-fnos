//go:build !linux && !windows

package mediatime

import "os"

func platform(*os.File) (identity, error) { return identity{}, nil }
