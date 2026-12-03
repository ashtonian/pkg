//go:build unit

package quarry_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
)

// A policy out of range is refused, naming its field; the defaults' waits
// are in range at any number of attempts.
func TestRetryPolicy_RefusesOutOfRange(t *testing.T) {
	for _, tc := range []struct {
		policy quarry.RetryPolicy
		want   string
	}{
		{quarry.RetryPolicy{MaxAttempts: 0, Backoff: time.Millisecond, MaxBackoff: time.Second}, "retry max attempts 0: must be at least 1"},
		{quarry.RetryPolicy{MaxAttempts: 1, Backoff: 0, MaxBackoff: time.Second}, "retry backoff 0s: must be positive"},
		{quarry.RetryPolicy{MaxAttempts: 1, Backoff: -time.Second, MaxBackoff: time.Second}, "retry backoff -1s: must be positive"},
		{quarry.RetryPolicy{MaxAttempts: 1, Backoff: time.Second, MaxBackoff: time.Millisecond}, "retry backoff max 1ms: must be at least the backoff (1s)"},
	} {
		require.EqualError(t, tc.policy.Check(), tc.want)
	}
	for _, attempts := range []int{1, 5} {
		policy := quarry.RetryPolicy{MaxAttempts: attempts, Backoff: quarry.DefaultRetryBackoff, MaxBackoff: quarry.DefaultRetryBackoffMax}
		require.NoError(t, policy.Check())
	}
}
