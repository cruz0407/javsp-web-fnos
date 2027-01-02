//go:build !linux

package mediatime

// birthTimeNS reports no birth time on platforms without a reliable file
// creation time; callers fall back to the file's modification time.
func birthTimeNS(path string) (int64, bool) {
	return 0, false
}
