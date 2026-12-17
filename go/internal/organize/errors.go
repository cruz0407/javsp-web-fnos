package organize

import "fmt"

// InvalidPolicyError mirrors ValueError('Invalid existing file policy').
type InvalidPolicyError struct{ Policy string }

func (e *InvalidPolicyError) Error() string { return "Invalid existing file policy" }

// FileExistsError mirrors the FileExistsError / ValueError paths raised by
// Movie.prepare_organization and OrganizationTransaction.
type FileExistsError struct {
	Path    string
	Message string
}

func (e *FileExistsError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return "File exists: " + e.Path
}

// LockedError mirrors organization.RecoveryRequired when the exclusive lock
// already exists.
type LockedError struct{ Path string }

func (e *LockedError) Error() string {
	return "目标目录正在整理或上次异常退出，请检查锁文件：" + e.Path
}

// RecoveryRequiredError is returned when an in-process rollback could not
// restore every path. P4b2 attaches the durable journal to this state.
type RecoveryRequiredError struct {
	Message string
	Cause   error
}

func (e *RecoveryRequiredError) Error() string { return e.Message }
func (e *RecoveryRequiredError) Unwrap() error { return e.Cause }

func invalidPolicyError(policy string) error { return &InvalidPolicyError{Policy: policy} }

func fileExists(path, message string) error { return &FileExistsError{Path: path, Message: message} }

func recoveryError(cause error, format string, args ...any) error {
	return &RecoveryRequiredError{Message: fmt.Sprintf(format, args...), Cause: cause}
}
