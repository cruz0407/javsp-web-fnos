//go:build windows

package nfo

// syncDirectory mirrors organization.py::sync_directory, which is a no-op on
// Windows (os.name == 'nt').
func syncDirectory(string) error { return nil }
