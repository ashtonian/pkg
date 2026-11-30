//go:build integration

package quarrysql

import (
	"context"
	"database/sql"

	"github.com/ashtonian/pkg/quarry/internal/backend"
)

// NewBackend is the backend.Provider New opens over db, for the corpus,
// which wraps it in the provider its resources run on.
func NewBackend(ctx context.Context, db *sql.DB, opts ...Option) (backend.Provider, error) {
	p, err := newBackend(ctx, db, MinSQLiteVersion, opts)
	return p, err
}
