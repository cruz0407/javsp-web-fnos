// Package txn implements the durable, recoverable output transaction layer of
// vendor/JavSP/javsp/organization.py (OrganizationTransaction, MovieTransaction)
// and vendor/JavSP/javsp/transaction_recovery.py (inspect, recover).
//
// It reuses the naming, conflict and exclusive directory-lock surface from the
// parent internal/organize package (P4b1) and persists journals under
// ".javsp-txn-*/journal.json" with atomic fsync+rename writes.
//
// The package is not wired into the task pipeline; the Python organizer remains
// the default until the P4-wire switch.
package txn
