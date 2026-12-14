//go:build integration

package quarrycrdb

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ashtonian/pkg/quarry/internal/backend"
)

// NewBackend is the backend.Provider New opens over pool, for the corpus,
// which wraps it in the provider its resources run on.
func NewBackend(ctx context.Context, pool *pgxpool.Pool, opts ...Option) (backend.Provider, error) {
	p, err := newBackend(ctx, pool, opts)
	return p, err
}
