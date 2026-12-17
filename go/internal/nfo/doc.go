// Package nfo implements the Go equivalent of vendor/JavSP/javsp/nfo.py:
// lxml-compatible NFO serialization (field order, escaping, UTF-8 declaration
// and pretty-print indentation) plus the atomic_text fsync+rename writer.
//
// The package is intentionally standalone and side-effect free: it does not
// wire into the task pipeline (the Python writer remains the default until the
// P4 wire switch) and does not depend on any other internal package.
package nfo
