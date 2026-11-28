//go:build unit

package parsecrdb

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/parse"
)

// An update runs again after a serialization failure alone, up to its
// attempts, each retry first discarding what the aborted attempt kept;
// never after another failure, a commit whose outcome is unknown included.
func TestRetryPolicy_RunsAgainAfterSerializationFailures(t *testing.T) {
	serialization := fmt.Errorf("parse: accounts: owner: %w: restart transaction", parse.ErrSerialization)
	refused := errors.New("parse: accounts: owner: check violation")
	// A 40003 at COMMIT: the update may have been applied, so running it
	// again could apply it twice.
	unknown := fmt.Errorf("parse: accounts: commit: %w: result is ambiguous", parse.ErrCommitUnknown)
	policy := RetryPolicy{MaxAttempts: 3, Backoff: time.Nanosecond, MaxBackoff: time.Nanosecond}
	for _, tc := range []struct {
		name     string
		results  []error
		want     error
		wantText string
	}{
		{"the first attempt succeeding", []error{nil}, nil, ""},
		{"an attempt after two failures succeeding", []error{serialization, serialization, nil}, nil, ""},
		{"another failure", []error{serialization, refused}, refused, refused.Error()},
		{"a commit whose outcome is unknown", []error{serialization, unknown}, unknown, unknown.Error()},
		{"every attempt failing", []error{serialization, serialization, serialization}, serialization, "parsecrdb: 3 attempts: " + serialization.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attempts, retries := 0, 0
			err := policy.run(t.Context(), func() { retries++ }, func() error {
				attempts++
				return tc.results[attempts-1]
			})
			assert.Equal(t, len(tc.results), attempts)
			assert.Equal(t, attempts-1, retries, "a retry before each attempt after the first")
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
	serialization := fmt.Errorf("%w: restart transaction", parse.ErrSerialization)
	attempts := 0
	err := RetryPolicy{MaxAttempts: 1, Backoff: time.Hour, MaxBackoff: time.Hour}.run(t.Context(), func() {}, func() error {
		attempts++
		return serialization
	})
	assert.Same(t, serialization, err)
	assert.Equal(t, 1, attempts)
}

// A context that ends during a wait ends the update at once, saying why,
// with the failure it was to retry under it.
func TestRetryPolicy_WaitEndsWithTheContext(t *testing.T) {
	serialization := fmt.Errorf("%w: restart transaction", parse.ErrSerialization)
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(errors.New("shutting down"))
	attempts := 0
	err := RetryPolicy{MaxAttempts: 5, Backoff: time.Hour, MaxBackoff: time.Hour}.run(ctx, func() {}, func() error {
		attempts++
		return serialization
	})
	require.ErrorIs(t, err, parse.ErrSerialization)
	require.EqualError(t, err, "parsecrdb: waiting to retry after attempt 1: shutting down: "+serialization.Error())
	assert.Equal(t, 1, attempts)
}

// The bound on each wait starts at Backoff and doubles up to MaxBackoff,
// however many attempts the policy allows.
func TestRetryPolicy_WaitDoublesToItsBound(t *testing.T) {
	policy := RetryPolicy{MaxAttempts: 1000, Backoff: 10 * time.Millisecond, MaxBackoff: 50 * time.Millisecond}
	for attempt, want := range map[int]time.Duration{1: 10 * time.Millisecond, 2: 20 * time.Millisecond, 3: 40 * time.Millisecond, 4: 50 * time.Millisecond, 999: 50 * time.Millisecond} {
		assert.Equal(t, want, policy.wait(attempt), "after attempt %d", attempt)
	}
	longest := RetryPolicy{MaxAttempts: 100, Backoff: time.Nanosecond, MaxBackoff: time.Duration(1<<63 - 1)}
	assert.Equal(t, longest.MaxBackoff, longest.wait(99), "no bound overflows")
}

// A policy out of range is refused, naming its field.
func TestRetryPolicy_RefusesOutOfRange(t *testing.T) {
	for _, tc := range []struct {
		policy RetryPolicy
		want   string
	}{
		{RetryPolicy{MaxAttempts: 0, Backoff: time.Millisecond, MaxBackoff: time.Second}, "parsecrdb: retry max attempts 0: must be at least 1"},
		{RetryPolicy{MaxAttempts: 1, Backoff: 0, MaxBackoff: time.Second}, "parsecrdb: retry backoff 0s: must be positive"},
		{RetryPolicy{MaxAttempts: 1, Backoff: time.Second, MaxBackoff: time.Millisecond}, "parsecrdb: retry backoff max 1ms: must be at least the backoff (1s)"},
	} {
		require.EqualError(t, tc.policy.check(), tc.want)
	}
	require.NoError(t, RetryPolicy{MaxAttempts: DefaultMaxAttempts, Backoff: DefaultRetryBackoff, MaxBackoff: DefaultRetryBackoffMax}.check())
}
