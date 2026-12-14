//go:build unit

package pgxconn

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sent is what a transaction's COMMIT or ROLLBACK saw of the context it was
// sent under, read as it was sent.
type sent struct {
	err     error
	bounded bool
	value   any
}

// requestKey is a value the caller's context carries.
type requestKey struct{}

// settleTx is a pgx.Tx whose COMMIT and ROLLBACK record their context.
type settleTx struct {
	pgx.Tx
	got *sent
}

func (s settleTx) Commit(ctx context.Context) error {
	s.record(ctx)
	return nil
}

func (s settleTx) Rollback(ctx context.Context) error {
	s.record(ctx)
	return nil
}

func (s settleTx) record(ctx context.Context) {
	_, bounded := ctx.Deadline()
	err := ctx.Err()
	value := ctx.Value(requestKey{})
	*s.got = sent{err: err, bounded: bounded, value: value}
}

// A transaction the provider began (DB.Begin) commits and rolls back past
// its caller's cancellation, keeping the caller's values, within the settle
// timeout; the application's (NewTx) under the context it gives.
func TestTransaction_SettlesAsItsOwnerDoes(t *testing.T) {
	tests := []struct {
		name   string
		settle time.Duration
		end    func(transaction, context.Context) error
		want   sent
	}{
		{"the provider's commit", time.Minute, transaction.Commit, sent{bounded: true, value: "request"}},
		{"the provider's rollback", time.Minute, transaction.Rollback, sent{bounded: true, value: "request"}},
		{"the application's commit", 0, transaction.Commit, sent{err: context.Canceled, value: "request"}},
		{"the application's rollback", 0, transaction.Rollback, sent{err: context.Canceled, value: "request"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got sent
			tx := transaction{tx: settleTx{got: &got}, settle: tt.settle}
			request := context.WithValue(t.Context(), requestKey{}, "request")
			ctx, cancel := context.WithCancel(request)
			cancel()
			err := tt.end(tx, ctx)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}
