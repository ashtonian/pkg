package pgxconn

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Pools are the pool a provider was opened on and the reader handle's pool
// when one was opened: what both pgx providers' Database holds beside the
// provider.
type Pools struct {
	pool *pgxpool.Pool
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
func Open[P any](ctx context.Context, name string, config, readerConfig *pgxpool.Config, newProvider func(ctx context.Context, pool, reader *pgxpool.Pool) (P, error)) (Pools, P, error) {
	var none P
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		err = fmt.Errorf("%s: opening the pool: %w", name, err)
		return Pools{}, none, err
	}
	var reader *pgxpool.Pool
	if readerConfig != nil {
		reader, err = pgxpool.NewWithConfig(ctx, readerConfig)
		if err != nil {
			pool.Close()
			err = fmt.Errorf("%s: opening the reader's pool: %w", name, err)
			return Pools{}, none, err
		}
	}
	p, err := newProvider(ctx, pool, reader)
	if err != nil {
		pool.Close()
		if reader != nil {
			reader.Close()
		}
		return Pools{}, none, err
	}
	opened := Pools{pool: pool, reader: reader, name: name}
	return opened, p, nil
}

// Pool is the pool, for the application's own SQL on it: its schema, its
// own statements, a transaction it shares with quarry.
func (d Pools) Pool() *pgxpool.Pool { return d.pool }

// Reader is the reader handle's pool, for the application's own reads
// there; nil when none was opened.
func (d Pools) Reader() *pgxpool.Pool { return d.reader }

// Ping checks that the database answers, and its reader when one was
// opened, for a readiness probe.
func (d Pools) Ping(ctx context.Context) error {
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
func (d Pools) Close() error {
	d.pool.Close()
	if d.reader != nil {
		d.reader.Close()
	}
	return nil
}
