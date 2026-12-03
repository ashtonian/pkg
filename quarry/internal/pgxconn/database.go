package pgxconn

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ashtonian/pkg/quarry"
)

// Database is a provider opened on a pool of its own and the pool under
// it, with the reader handle's pool when one was opened: what both pgx
// providers' Open returns, their Database embedding it.
type Database struct {
	provider *quarry.Provider
	pool     *pgxpool.Pool
	// reader is the reader handle's pool; nil for none.
	reader *pgxpool.Pool
	// name is the provider package's, which its errors start with.
	name string
}

// Open opens a pool from config, and one from readerConfig when it is set
// (nil for no reader handle), and the provider newProvider opens on them,
// for the provider package name; reader is nil without a readerConfig. A
// pool that fails to open, or a provider newProvider refuses, closes the
// pools opened.
func Open(ctx context.Context, name string, config, readerConfig *pgxpool.Config, newProvider func(ctx context.Context, pool, reader *pgxpool.Pool) (*quarry.Provider, error)) (Database, error) {
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		err = fmt.Errorf("%s: opening the pool: %w", name, err)
		return Database{}, err
	}
	var reader *pgxpool.Pool
	if readerConfig != nil {
		reader, err = pgxpool.NewWithConfig(ctx, readerConfig)
		if err != nil {
			pool.Close()
			err = fmt.Errorf("%s: opening the reader's pool: %w", name, err)
			return Database{}, err
		}
	}
	p, err := newProvider(ctx, pool, reader)
	if err != nil {
		pool.Close()
		if reader != nil {
			reader.Close()
		}
		return Database{}, err
	}
	opened := Database{provider: p, pool: pool, reader: reader, name: name}
	return opened, nil
}

// Provider is the provider to build resources on (quarry.New).
func (d Database) Provider() *quarry.Provider { return d.provider }

// Pool is the pool, for the application's own SQL on it: its schema, its
// own statements, a transaction it shares with quarry.
func (d Database) Pool() *pgxpool.Pool { return d.pool }

// Reader is the reader handle's pool, for the application's own reads
// there; nil when none was opened.
func (d Database) Reader() *pgxpool.Pool { return d.reader }

// Ping checks that the database answers, and its reader when one was
// opened, for a readiness probe.
func (d Database) Ping(ctx context.Context) error {
	err := d.pool.Ping(ctx)
	if err != nil {
		err = fmt.Errorf("%s: pinging the database: %w", d.name, err)
		return err
	}
	if d.reader == nil {
		return nil
	}
	err = d.reader.Ping(ctx)
	if err != nil {
		err = fmt.Errorf("%s: pinging the reader: %w", d.name, err)
		return err
	}
	return nil
}

// Close closes the pools once the work on them is done; it waits for every
// connection in use to be released.
func (d Database) Close() error {
	d.pool.Close()
	if d.reader != nil {
		d.reader.Close()
	}
	return nil
}
