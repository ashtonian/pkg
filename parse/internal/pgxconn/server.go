package pgxconn

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The products ServerProduct names.
const (
	ProductPostgreSQL  = "PostgreSQL"
	ProductCockroachDB = "CockroachDB"
)

// ServerProduct is the database product pool's server runs: version()'s
// first word, ProductPostgreSQL or ProductCockroachDB for the two the pgx
// providers compile for. The two answer one protocol, and either would run
// the other's SQL with other results, so each provider refuses the other's
// server when it opens.
func ServerProduct(ctx context.Context, pool *pgxpool.Pool) (string, error) {
	var version string
	err := pool.QueryRow(ctx, "SELECT version()").Scan(&version)
	if err != nil {
		return "", fmt.Errorf("reading the server's version: %w", err)
	}
	product, _, _ := strings.Cut(version, " ")
	return product, nil
}
