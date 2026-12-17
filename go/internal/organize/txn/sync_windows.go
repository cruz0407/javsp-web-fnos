//go:build windows

package txn

// syncDirectory mirrors organization.py::sync_directory (no-op on Windows).
func syncDirectory(string) error { return nil }
