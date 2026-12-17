//go:build windows

package organize

import (
	"errors"
	"syscall"
)

func isLinkFallbackError(err error) bool {
	return errors.Is(err, syscall.EXDEV) ||
		errors.Is(err, syscall.EPERM) ||
		errors.Is(err, syscall.EACCES)
}
