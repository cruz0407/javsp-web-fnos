// Package organize mirrors the file-organization surface of
// vendor/JavSP/javsp/datatype.py (Movie.organization_paths,
// organization_conflicts, prepare_organization, rename_files) and the
// non-journal parts of vendor/JavSP/javsp/organization.py (exclusive directory
// lock, manual artwork markers, atomic publication/rollback).
//
// Transaction journal/recovery (".javsp-txn-*/journal.json",
// transaction_recovery.py) is intentionally deferred to P4b2. The package is
// not wired into the task pipeline; the Python organizer remains the default.
package organize
