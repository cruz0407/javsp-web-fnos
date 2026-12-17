package txn

import (
	"fmt"

	"javsp-go/internal/organize"
)

// RecoveryRequiredError is the durable recovery/rollback error type exported by
// the parent organize package. When a rollback or recovery cannot finish, the
// journal and backups are preserved so a later recover call can retry.
type RecoveryRequiredError = organize.RecoveryRequiredError

// FileExistsError mirrors Python FileExistsError raised by transaction methods.
type FileExistsError = organize.FileExistsError

// InvalidPolicyError mirrors Movie.prepare_organization's policy error.
type InvalidPolicyError = organize.InvalidPolicyError

// ValueError mirrors Python ValueError paths (duplicate targets, invalid
// targets, malformed journals and missing explicit stopped confirmation).
type ValueError struct{ Message string }

func (e *ValueError) Error() string { return e.Message }

func valueError(format string, args ...any) error {
	return &ValueError{Message: fmt.Sprintf(format, args...)}
}

func fileExists(path, message string) error {
	return &organize.FileExistsError{Path: path, Message: message}
}

func recoveryError(cause error, format string, args ...any) error {
	return &organize.RecoveryRequiredError{Message: fmt.Sprintf(format, args...), Cause: cause}
}

func recoveryMessage(message string) error {
	return &organize.RecoveryRequiredError{Message: message}
}
