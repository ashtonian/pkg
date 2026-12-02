//go:build unit

package quarrycrdb

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/backend"
)

// clock is a RetryPolicy's jitter and sleep under a test's control: the
// jitter answers pick of each bound it is given, and the sleep records the
// waits without waiting.
type clock struct {
	pick   func(bound time.Duration) time.Duration
	bounds []time.Duration
	slept  []time.Duration
}

func (c *clock) jitter(bound time.Duration) time.Duration {
	c.bounds = append(c.bounds, bound)
	jitter := c.pick(bound)
	return jitter
}

func (c *clock) sleep(_ context.Context, d time.Duration) error {
	c.slept = append(c.slept, d)
	return nil
}

// on is p waiting on c.
func (c *clock) on(p RetryPolicy) RetryPolicy {
	p.Jitter, p.Sleep = c.jitter, c.sleep
	return p
}

func longest(bound time.Duration) time.Duration { return bound }

func serializationFailure() error {
	err := fmt.Errorf("quarry: accounts: owner: %w: restart transaction", quarry.ErrSerialization)
	return err
}

// firstAttempt is an update's request as the executor hands the policy its
// first attempt.
func firstAttempt() backend.Request {
	attempt := (*backend.Observing)(nil).Request("accounts", core.OperationUpdate)
	return attempt
}

// outcome is an attempt's result as the transport reports it
// (pgxconn.Attempt).
type outcome struct {
	again bool
	err   error
}

// A transaction runs again after each attempt the transport says may run
// again, up to its attempts, each retry the request with its attempt's
// number; never after one it says may not, a serialization failure
// included, as an update's commit whose outcome is unknown carries.
func TestRetryPolicy_RunsAgainWhileTheTransportSaysItMay(t *testing.T) {
	serialization := serializationFailure()
	refused := errors.New("quarry: accounts: owner: check violation")
	unknownSerialization := fmt.Errorf("quarry: accounts: commit: %w: %w", quarry.ErrCommitUnknown, serialization)
	for _, tc := range []struct {
		name     string
		results  []outcome
		want     error
		wantText string
	}{
		{"the first attempt succeeding", []outcome{{false, nil}}, nil, ""},
		{"an attempt after two failures succeeding", []outcome{{true, serialization}, {true, serialization}, {false, nil}}, nil, ""},
		{"a failure that may not run again", []outcome{{true, serialization}, {false, refused}}, refused, refused.Error()},
		{"a serialization failure that may not run again", []outcome{{false, unknownSerialization}}, unknownSerialization, unknownSerialization.Error()},
		{"every attempt failing", []outcome{{true, serialization}, {true, serialization}, {true, serialization}}, serialization, "quarrycrdb: 3 attempts: " + serialization.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &clock{pick: longest}
			policy := c.on(RetryPolicy{MaxAttempts: 3, Backoff: time.Millisecond, MaxBackoff: time.Millisecond})
			attempts := 0
			op := firstAttempt()
			err := policy.run(t.Context(), op, func(attempt backend.Request) (bool, error) {
				attempts++
				want := op
				want.Attempt = attempts
				assert.Equal(t, want, attempt, "each attempt is the request, numbered")
				result := tc.results[attempts-1]
				return result.again, result.err
			})
			assert.Equal(t, len(tc.results), attempts)
			assert.Len(t, c.slept, attempts-1, "a wait before each retry")
			if tc.want == nil {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, tc.want)
			assert.EqualError(t, err, tc.wantText)
		})
	}
}

// A single attempt is never run again: its failure is returned as it is.
func TestRetryPolicy_OneAttemptRetriesNothing(t *testing.T) {
	serialization := serializationFailure()
	c := &clock{pick: longest}
	attempts := 0
	err := c.on(RetryPolicy{MaxAttempts: 1, Backoff: time.Hour, MaxBackoff: time.Hour}).run(t.Context(), firstAttempt(), func(backend.Request) (bool, error) {
		attempts++
		return true, serialization
	})
	assert.Same(t, serialization, err)
	assert.Equal(t, 1, attempts)
	assert.Empty(t, c.bounds)
}

// Each wait is the jitter's pick within that attempt's bound, which starts
// at Backoff and doubles up to MaxBackoff: a pick of the bound waits exactly
// the bound, a pick of zero waits not at all, and a pick outside the range
// is held to it.
func TestRetryPolicy_WaitsTheJittersPickWithinEachBound(t *testing.T) {
	bounds := []time.Duration{10 * time.Millisecond, 20 * time.Millisecond, 40 * time.Millisecond, 50 * time.Millisecond, 50 * time.Millisecond}
	for _, tc := range []struct {
		name  string
		pick  func(time.Duration) time.Duration
		slept []time.Duration
	}{
		{"the bound", longest, bounds},
		{"zero", func(time.Duration) time.Duration { return 0 }, nil},
		{"a quarter of the bound", func(b time.Duration) time.Duration {
			duration := b / 4
			return duration
		}, []time.Duration{2500 * time.Microsecond, 5 * time.Millisecond, 10 * time.Millisecond, 12500 * time.Microsecond, 12500 * time.Microsecond}},
		{"past the bound", func(b time.Duration) time.Duration {
			duration := 2 * b
			return duration
		}, bounds},
		{"below zero", func(time.Duration) time.Duration { return -time.Second }, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &clock{pick: tc.pick}
			policy := c.on(RetryPolicy{MaxAttempts: 6, Backoff: 10 * time.Millisecond, MaxBackoff: 50 * time.Millisecond})
			attempts := 0
			err := policy.run(t.Context(), firstAttempt(), func(backend.Request) (bool, error) {
				attempts++
				err := serializationFailure()
				return true, err
			})
			require.ErrorIs(t, err, quarry.ErrSerialization)
			assert.Equal(t, 6, attempts)
			assert.Equal(t, bounds, c.bounds, "each attempt's bound")
			assert.Equal(t, tc.slept, c.slept)
		})
	}
}

// An update whose context has ended runs no further attempt: the run
// refuses to wait, saying why, with the failure it was to retry under it,
// and neither picks nor sleeps a wait.
func TestRetryPolicy_AnEndedContextStartsNoAttempt(t *testing.T) {
	serialization := serializationFailure()
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(errors.New("shutting down"))
	c := &clock{pick: func(time.Duration) time.Duration { return 0 }}
	attempts := 0
	err := c.on(RetryPolicy{MaxAttempts: 5, Backoff: time.Millisecond, MaxBackoff: time.Millisecond}).run(ctx, firstAttempt(), func(backend.Request) (bool, error) {
		attempts++
		return true, serialization
	})
	require.ErrorIs(t, err, quarry.ErrSerialization)
	require.EqualError(t, err, "quarrycrdb: waiting to retry after attempt 1: shutting down: "+serialization.Error())
	assert.Equal(t, 1, attempts)
	assert.Empty(t, c.bounds, "no wait is picked")
	assert.Empty(t, c.slept)
}

// A context that ends during a wait ends the update there: the sleep's
// error is the run's, after the attempts that ran.
func TestRetryPolicy_WaitEndsWithTheContext(t *testing.T) {
	serialization := serializationFailure()
	ctx, cancel := context.WithCancelCause(t.Context())
	sleeps := 0
	policy := RetryPolicy{MaxAttempts: 5, Backoff: time.Millisecond, MaxBackoff: time.Millisecond,
		Jitter: func(bound time.Duration) time.Duration { return bound },
		Sleep: func(ctx context.Context, _ time.Duration) error {
			sleeps++
			if sleeps < 2 {
				return nil
			}
			cancel(errors.New("shutting down"))
			err := context.Cause(ctx)
			return err
		},
	}
	attempts := 0
	err := policy.run(ctx, firstAttempt(), func(backend.Request) (bool, error) {
		attempts++
		return true, serialization
	})
	require.EqualError(t, err, "quarrycrdb: waiting to retry after attempt 2: shutting down: "+serialization.Error())
	assert.Equal(t, 2, attempts)
}

// The default sleep ends with the context, saying why, and otherwise once
// the wait has passed.
func TestSleepOnTimer_EndsWithTheContext(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(errors.New("shutting down"))
	require.EqualError(t, sleepOnTimer(ctx, time.Hour), "shutting down")
	require.NoError(t, sleepOnTimer(t.Context(), time.Nanosecond))
}

// The bound on each wait starts at Backoff and doubles up to MaxBackoff,
// however many attempts the policy allows.
func TestRetryPolicy_BoundDoublesToItsMaximum(t *testing.T) {
	policy := RetryPolicy{MaxAttempts: 1000, Backoff: 10 * time.Millisecond, MaxBackoff: 50 * time.Millisecond}
	for attempt, want := range map[int]time.Duration{1: 10 * time.Millisecond, 2: 20 * time.Millisecond, 3: 40 * time.Millisecond, 4: 50 * time.Millisecond, 999: 50 * time.Millisecond} {
		assert.Equal(t, want, policy.bound(attempt), "after attempt %d", attempt)
	}
	widest := RetryPolicy{MaxAttempts: 100, Backoff: time.Nanosecond, MaxBackoff: time.Duration(1<<63 - 1)}
	assert.Equal(t, widest.MaxBackoff, widest.bound(99), "no bound overflows")
}

// A policy out of range is refused, naming its field.
func TestRetryPolicy_RefusesOutOfRange(t *testing.T) {
	for _, tc := range []struct {
		policy RetryPolicy
		want   string
	}{
		{RetryPolicy{MaxAttempts: 0, Backoff: time.Millisecond, MaxBackoff: time.Second}, "quarrycrdb: retry max attempts 0: must be at least 1"},
		{RetryPolicy{MaxAttempts: 1, Backoff: 0, MaxBackoff: time.Second}, "quarrycrdb: retry backoff 0s: must be positive"},
		{RetryPolicy{MaxAttempts: 1, Backoff: time.Second, MaxBackoff: time.Millisecond}, "quarrycrdb: retry backoff max 1ms: must be at least the backoff (1s)"},
	} {
		require.EqualError(t, tc.policy.check(), tc.want)
	}
	require.NoError(t, RetryPolicy{MaxAttempts: DefaultMaxAttempts, Backoff: DefaultRetryBackoff, MaxBackoff: DefaultRetryBackoffMax}.check())
}
