//go:build integration

package quarrycrdb

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ashtonian/pkg/quarry/internal/sqlexec"
)

// NewBackend is the sqlexec.Config New opens the provider from over pool, for the corpus,
// which opens the provider its resources run on from it.
func NewBackend(ctx context.Context, pool *pgxpool.Pool, opts ...Option) (sqlexec.Config, error) {
	p, err := newBackend(ctx, pool, opts)
	return p, err
}
