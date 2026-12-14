//go:build integration

package quarrysql

import (
	"context"
	"database/sql"

	"github.com/ashtonian/pkg/quarry/internal/sqlexec"
)

// NewBackend is the sqlexec.Config New opens the provider from over db, for the corpus,
// which opens the provider its resources run on from it.
func NewBackend(ctx context.Context, db *sql.DB, opts ...Option) (sqlexec.Config, error) {
	p, err := newBackend(ctx, db, MinSQLiteVersion, opts)
	return p, err
}
