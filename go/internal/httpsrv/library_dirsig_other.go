//go:build !linux

package httpsrv

import "os"

// dirSignatureOf falls back to mtime+size where the platform stat layout is
// not Linux (Windows dev/CI). The directory mtime still moves for any entry
// added, removed, renamed or replaced inside it, which is what the snapshot
// cache keys on.
func dirSignatureOf(info os.FileInfo) dirSignature {
	return dirSignature{mtimeNs: info.ModTime().UnixNano(), size: info.Size()}
}