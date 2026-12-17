//go:build windows

package pathbrowse

// chmodPrivate is a no-op on Windows: POSIX mode bits do not exist there
// (path_history's own permission test skips on non-POSIX hosts).
func chmodPrivate(path string) error { return nil }
