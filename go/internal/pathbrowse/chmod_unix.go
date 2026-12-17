//go:build !windows

package pathbrowse

import "os"

// chmodPrivate mirrors path_history._write_all's os.chmod(temp, 0o600).
func chmodPrivate(path string) error {
	return os.Chmod(path, 0o600)
}
