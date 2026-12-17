//go:build linux

package httpsrv

import (
	"os"
	"syscall"
)

// dirSignatureOf captures the kernel's directory state. On Linux the inode's
// mtime, ctime, size, inode and device all take part: creating, removing,
// renaming or replacing an entry inside the directory moves its mtime/ctime,
// so an unchanged signature means the entry set did not change.
func dirSignatureOf(info os.FileInfo) dirSignature {
	sig := dirSignature{mtimeNs: info.ModTime().UnixNano(), size: info.Size()}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st != nil {
		sig.ctimeNs = st.Ctim.Nano()
		sig.ino = st.Ino
		sig.dev = uint64(st.Dev)
	}
	return sig
}