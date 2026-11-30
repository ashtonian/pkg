package pgxconn

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The products the pgx providers compile for, as ServerProduct names them.
const (
	ProductPostgreSQL  = "PostgreSQL"
	ProductCockroachDB = "CockroachDB"
)

// ServerProduct is the database product pool's server runs: version()'s
// first word, ProductPostgreSQL or ProductCockroachDB for the two the pgx
// providers compile for.
func ServerProduct(ctx context.Context, pool *pgxpool.Pool) (string, error) {
	var version string
	err := pool.QueryRow(ctx, "SELECT version()").Scan(&version)
	if err != nil {
		err = fmt.Errorf("reading the server's version: %w", err)
		return "", err
	}
	product, _, _ := strings.Cut(version, " ")
	return product, nil
}

// CheckServer reads the product of pool's server for the provider package
// name, which compiles for want, and refuses the product the other pgx
// provider compiles for, naming the package that opens it: the two answer
// one protocol, and either would run the other's SQL with other results.
// Any other product is returned for the provider to judge.
func CheckServer(ctx context.Context, pool *pgxpool.Pool, name, want string) (string, error) {
	product, err := ServerProduct(ctx, pool)
	if err != nil {
		err = fmt.Errorf("%s: %w", name, err)
		return "", err
	}
	err = checkProduct(name, want, product)
	return product, err
}

// checkProduct refuses, for the provider package name compiling for want, a
// product another pgx provider compiles for.
func checkProduct(name, want, product string) error {
	other := providerFor(product)
	if product == want || other == "" {
		return nil
	}
	err := fmt.Errorf("%s: the server is %s, not %s; open it with %s", name, product, want, other)
	return err
}

// providerFor is the pgx provider package that compiles for product, ""
// for none.
func providerFor(product string) string {
	switch product {
	case ProductPostgreSQL:
		return "quarrypgx"
	case ProductCockroachDB:
		return "quarrycrdb"
	}
	return ""
}
