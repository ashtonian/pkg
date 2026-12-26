package onepassword

import (
	"errors"
	"fmt"
)

// ErrNotRunnable reports that the op executable could not be started. The error
// that matches it names the executable and also matches the reason:
// exec.ErrNotFound for a name not in PATH, fs.ErrNotExist for a path that is
// not there, or fs.ErrPermission for a file that may not be executed.
var ErrNotRunnable = errors.New("op could not be started")

// ErrExit reports that op ran and ended without success, as it does when it is
// not signed in or may not read the vault. The error that matches it is an
// [*ExitError].
var ErrExit = errors.New("op ended without success")

// ExitError is the error behind [ErrExit]. It holds op's exit code alone: what
// op wrote can contain secrets.
type ExitError struct {
	code int
}

// ExitCode returns op's exit code, or -1 when a signal ended it.
func (e *ExitError) ExitCode() int {
	return e.code
}

// Error names the exit code.
func (e *ExitError) Error() string {
	if e.code < 0 {
		return "op was ended by a signal"
	}
	message := fmt.Sprintf("op exited with status %d", e.code)
	return message
}

// Is matches [ErrExit].
func (e *ExitError) Is(target error) bool {
	matched := target == ErrExit
	return matched
}
