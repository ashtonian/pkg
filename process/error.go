package process

import (
	"errors"
	"strings"
)

// Reason is why a run failed. The set is closed and small, so it can label a
// metric.
type Reason string

const (
	// ReasonStart is a command that did not start.
	ReasonStart Reason = "start"
	// ReasonExit is a nonzero exit, or an end by a signal Run did not send.
	ReasonExit Reason = "exit"
	// ReasonTimeout is the supervisor's timeout or the caller's deadline.
	ReasonTimeout Reason = "timeout"
	// ReasonCanceled is the cancellation of the caller's context.
	ReasonCanceled Reason = "canceled"
	// ReasonOutputLimit is a stream over the supervisor's cap.
	ReasonOutputLimit Reason = "output_limit"
	// ReasonOutput is a failed write to the Command's Output.
	ReasonOutput Reason = "output"
	// ReasonLingering is output that a process the command left still held
	// after the grace period. The command itself succeeded.
	ReasonLingering Reason = "lingering"
	// ReasonSupervision is a failure to watch the command or to clean up after
	// it, with none of the above.
	ReasonSupervision Reason = "supervision"
)

// Error is a run that failed. errors.Is and errors.As reach every cause: a
// command the timeout stopped matches both [context.DeadlineExceeded] and
// *[exec.ExitError].
type Error struct {
	// Name is the Command's Name.
	Name string
	// Reason is what made the run fail. A run that failed in several ways has
	// the one that came first: a command stopped for its output, which then
	// exits by that signal, has ReasonOutputLimit.
	Reason Reason
	// Err joins every cause, the Reason's first.
	Err error
}

// Error is the causes on one line.
func (e *Error) Error() string {
	causes := strings.ReplaceAll(e.Err.Error(), "\n", "; ")
	text := "execute " + e.Name + ": " + causes
	return text
}

// Unwrap returns Err.
func (e *Error) Unwrap() error { return e.Err }

// cause is one way a run failed, nil when it did not fail that way.
type cause struct {
	reason Reason
	err    error
}

// failure is the *Error of a run of name with these causes, in the order that
// decides its Reason. It is nil when none has an error.
func failure(name string, causes ...cause) error {
	var reason Reason
	var errs []error
	for _, c := range causes {
		if c.err == nil {
			continue
		}
		if reason == "" {
			reason = c.reason
		}
		errs = append(errs, c.err)
	}
	if reason == "" {
		return nil
	}
	joined := errors.Join(errs...)
	failed := &Error{Name: name, Reason: reason, Err: joined}
	return failed
}
