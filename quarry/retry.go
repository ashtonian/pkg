package quarry

import (
	"context"
	"fmt"
	"time"
)

// The default waits of a RetryPolicy, which the PostgreSQL and CockroachDB
// providers take when they are given none (quarrypgx.Retries,
// quarrycrdb.Retries, and each Config's retry_backoff and
// retry_backoff_max).
const (
	DefaultRetryBackoff    = 10 * time.Millisecond
	DefaultRetryBackoffMax = time.Second
)

// RetryPolicy bounds how a provider runs a transaction of its own again
// after the database aborted it to keep transactions serializable or to
// break a deadlock (ErrSerialization), and a one-snapshot list's
// (OneSnapshot) after a COMMIT whose outcome is unknown too: a write's in a
// transaction of its own, a one-snapshot list's, and a function
// Provider.Transact runs. Such a transaction kept nothing, so another run
// may succeed. A write's unknown COMMIT (ErrCommitUnknown) is never run
// again, as the write may have been applied, nor is one write in a
// transaction the application holds (Resource.In): the transaction is the
// unit, which Provider.Transact runs again whole. Before the second
// attempt the provider waits a random time from zero to Backoff, and each
// later bound doubles up to MaxBackoff (full jitter), so transactions that
// conflicted spread out instead of meeting again. A request whose context
// has ended runs no further attempt, and a wait ends early when the context
// does.
//
// The PostgreSQL and CockroachDB providers take one (quarrypgx.Retries,
// quarrycrdb.Retries). CockroachDB's runs a transaction up to
// quarrycrdb.DefaultMaxAttempts times by default, as SERIALIZABLE aborts
// conflicting transactions as a matter of course; PostgreSQL's runs each
// once (quarrypgx.DefaultMaxAttempts), returning the abort to the caller,
// unless the application asks for more.
type RetryPolicy struct {
	// MaxAttempts is the most times a transaction runs, its first included:
	// 1 never runs it again.
	MaxAttempts int
	// Backoff bounds the first wait and MaxBackoff every wait; both
	// positive, MaxBackoff at least Backoff.
	Backoff    time.Duration
	MaxBackoff time.Duration
	// Jitter picks each wait from zero to the bound it is given; nil is
	// math/rand/v2's N, uniform. A wait outside that range is held to it.
	// Concurrent requests call it at once.
	Jitter func(bound time.Duration) time.Duration
	// Sleep waits d, positive, or until ctx ends, returning ctx's cause; nil
	// waits on a timer. A wait of zero sleeps not at all.
	Sleep func(ctx context.Context, d time.Duration) error
}

// Check refuses a policy out of range, naming the field. A provider
// refuses such a policy before it sends any statement.
func (p RetryPolicy) Check() error {
	switch {
	case p.MaxAttempts < 1:
		err := fmt.Errorf("retry max attempts %d: must be at least 1", p.MaxAttempts)
		return err
	case p.Backoff <= 0:
		err := fmt.Errorf("retry backoff %s: must be positive", p.Backoff)
		return err
	case p.MaxBackoff < p.Backoff:
		err := fmt.Errorf("retry backoff max %s: must be at least the backoff (%s)", p.MaxBackoff, p.Backoff)
		return err
	}
	return nil
}
