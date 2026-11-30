package pgxconn

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ashtonian/pkg/parse"
)

// Database is a provider opened on a pool of its own and the pool under
// it: what both pgx providers' Open returns, their Database embedding it.
type Database struct {
	provider *parse.Provider
	pool     *pgxpool.Pool
	// name is the provider package's, which its errors start with.
	name string
}

// Open opens a pool from config and the provider newProvider opens on it,
// for the provider package name. A provider newProvider refuses closes the
// pool.
func Open(ctx context.Context, name string, config *pgxpool.Config, newProvider func(context.Context, *pgxpool.Pool) (*parse.Provider, error)) (Database, error) {
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		err = fmt.Errorf("%s: opening the pool: %w", name, err)
		return Database{}, err
	}
	p, err := newProvider(ctx, pool)
	if err != nil {
		pool.Close()
		return Database{}, err
	}
	opened := Database{provider: p, pool: pool, name: name}
	return opened, nil
}

// Provider is the provider to build resources on (parse.NewResource).
func (d Database) Provider() *parse.Provider { return d.provider }

// Pool is the pool, for the application's own SQL on it: its schema, its
// own statements, a transaction it shares with parse.
func (d Database) Pool() *pgxpool.Pool { return d.pool }

// Ping checks that the database answers, for a readiness probe.
func (d Database) Ping(ctx context.Context) error {
	err := d.pool.Ping(ctx)
	if err != nil {
		err = fmt.Errorf("%s: pinging the database: %w", d.name, err)
		return err
	}
	return nil
}

// Close closes the pool once the work on it is done; it waits for every
// connection in use to be released.
func (d Database) Close() error {
	d.pool.Close()
	return nil
}
