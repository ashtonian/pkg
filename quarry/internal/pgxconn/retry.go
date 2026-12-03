package pgxconn

import (
	"context"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/internal/backend"
)

// Retrying is the Retry that runs a transaction of the database's own
// under policy, which the provider has checked (quarry.RetryPolicy.Check).
// A run that ran out of attempts, or whose context ended before another,
// says so under prefix, the provider's package name
// ("quarrycrdb: 5 attempts: …").
func Retrying(prefix string, policy quarry.RetryPolicy) Retry {
	r := retrying{prefix: prefix, policy: policy}
	retry := Retry(r.run)
	return retry
}

type retrying struct {
	prefix string
	policy quarry.RetryPolicy
}

// run runs attempt until it succeeds, fails in a way the transport says
// another attempt cannot mend (Attempt), or has run MaxAttempts times,
// waiting out the backoff between attempts (pause). Each attempt is op's
// copy with its number as Attempt, so its stages report it and the
// executor discards what the aborted one kept.
func (r retrying) run(ctx context.Context, op backend.Request, attempt Attempt) error {
	for n := 1; ; n++ {
		op.Attempt = n
		again, err := attempt(op)
		if !again {
			return err
		}
		if n >= r.policy.MaxAttempts {
			if n == 1 {
				return err
			}
			err = fmt.Errorf("%s: %d attempts: %w", r.prefix, n, err)
			return err
		}
		paused := r.pause(ctx, n)
		if paused != nil {
			err = fmt.Errorf("%s: waiting to retry after attempt %d: %w: %w", r.prefix, n, paused, err)
			return err
		}
	}
}

// pause waits after attempt n for a time Jitter picks within its bound
// (bound), and refuses to wait, with ctx's cause, once ctx has ended, so no
// attempt starts on an ended context.
func (r retrying) pause(ctx context.Context, n int) error {
	err := ctx.Err()
	if err != nil {
		err = context.Cause(ctx)
		return err
	}
	limit := bound(r.policy, n)
	jitter := r.policy.Jitter
	if jitter == nil {
		jitter = rand.N[time.Duration]
	}
	d := min(max(jitter(limit), 0), limit)
	if d == 0 {
		return nil
	}
	sleep := r.policy.Sleep
	if sleep == nil {
		sleep = sleepOnTimer
	}
	err = sleep(ctx, d)
	return err
}

// sleepOnTimer waits d, or until ctx ends, returning ctx's cause.
func sleepOnTimer(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		err := context.Cause(ctx)
		return err
	case <-timer.C:
		return nil
	}
}

// bound bounds p's random wait after attempt n: Backoff after the first,
// doubled after each one since, at most MaxBackoff. The doubling stops at
// MaxBackoff, so no bound overflows.
func bound(p quarry.RetryPolicy, n int) time.Duration {
	limit := p.Backoff
	for range n - 1 {
		if limit >= p.MaxBackoff/2 {
			return p.MaxBackoff
		}
		limit *= 2
	}
	duration := min(limit, p.MaxBackoff)
	return duration
}
