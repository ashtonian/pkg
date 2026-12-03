//go:build integration

package quarrycrdb

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ashtonian/pkg/quarry/internal/backend"
)

// NewBackend is the backend.Provider New opens over pool, for the corpus,
// which wraps it in the provider its resources run on.
func NewBackend(ctx context.Context, pool *pgxpool.Pool, opts ...Option) (backend.Provider, error) {
	p, err := newBackend(ctx, pool, opts)
	return p, err
}

// BeginFollowerRead begins FollowerRead's transaction as the backend.Tx a
// provider's database joins (backend.DB.Join), for a test of a write no
// resource sends yet.
func BeginFollowerRead(ctx context.Context, pool *pgxpool.Pool, staleness time.Duration) (backend.Tx, error) {
	tx, err := beginFollowerRead(ctx, pool, staleness)
	if err != nil {
		return nil, err
	}
	return tx, nil
}
