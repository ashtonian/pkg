package reload

import (
	"context"
	"errors"
	"time"

	"github.com/ashtonian/pkg/config/internal/cfgerr"
)

// The errors a reload adds to config's. ErrFailed wraps the category of what
// failed; a [NewFunc] loader's own error is wrapped as the loader
// returned it. The others stand alone, and an ended context is reported as its
// own error.
var (
	// ErrFailed wraps every reload that ran the pipeline and failed; the
	// previous config stays live. The failure's own category is wrapped too.
	ErrFailed = errors.New("config reload")
	// ErrApply reports a config some [Applier] did not apply. After a
	// reload the config is published and live, and the appliers that failed
	// are called again on the next one; it does NOT wrap ErrFailed, which
	// means the reload published nothing. On a reloader's first load nothing
	// is published and the reloader is not built ([ApplyError].Initial), and
	// the appliers that applied it are to be rolled back. An [ApplyError]
	// carries it, naming the appliers that failed and those that applied.
	ErrApply = cfgerr.ErrApply
	// ErrTimeout reports an automatic reload that its deadline
	// ([WithReloadTimeout]) ended before it published a config, and a
	// reload that found a provider still in the read an earlier one gave up
	// on. The previous config stays live and the error wraps ErrFailed. It
	// matches context.DeadlineExceeded too.
	ErrTimeout = cfgerr.ErrTimeout
	// ErrInProgress reports a manual Reload that found another reload
	// in flight. No pipeline ran and nothing failed, so it does NOT wrap
	// ErrFailed: a burst of operator requests must not read as failures.
	ErrInProgress = errors.New("configuration reload already in progress")
	// ErrStopped reports a call after Stop. It does NOT wrap ErrFailed.
	ErrStopped = errors.New("configuration reloader is stopped")
	// ErrRunning reports a Run called while another Run of the same
	// Reloader runs. It does NOT wrap ErrFailed.
	ErrRunning = errors.New("configuration reloader is already running")
)

// overdueError is the cause of a context the reload deadline ended. It is
// not [ErrTimeout], which says the config stayed: the appliers of a config
// already published run on the same context.
type overdueError struct{ after time.Duration }

func (e *overdueError) Error() string {
	text := "the reload deadline of " + e.after.String() + " passed"
	return text
}

// Is reports the ending as the deadline's it is, to code that asks a
// context's cause why it ended.
func (*overdueError) Is(target error) bool {
	matches := target == context.DeadlineExceeded
	return matches
}
