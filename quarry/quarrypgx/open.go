package quarrypgx

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/dialect"
	"github.com/ashtonian/pkg/quarry/internal/pgxconn"
	"github.com/ashtonian/pkg/quarry/quarryprovider"
)

// Config sets up the PostgreSQL pool Open opens. Its tags are
// github.com/ashtonian/pkg/config's: loaded through config, a zero setting
// takes its default. The DSN has none and no validate tag, so an
// application that links this provider beside another loads without one
// when configuration chooses the other; Open refuses it empty. The pool's
// limits are the embedded pool settings (max_conns, min_conns,
// max_conn_lifetime and the rest), keys of this Config's own in
// configuration and set by assignment in code (cfg.MaxConns = 20), so the
// DSN sets no pool_* parameter. Reader opens a reader handle's pool with
// limits of its own (Reader) when its DSN is set. Open checks every
// setting whichever way the Config was built.
type Config struct {
	DSN                  string        `koanf:"dsn" sensitive:"true" desc:"PostgreSQL connection string: a postgres:// URL or a keyword/value string; required when the application runs on PostgreSQL"`
	SettleTimeout        time.Duration `koanf:"settle_timeout" default:"10s" validate:"gt=0" desc:"Bound on each statement that settles a transaction past the caller's cancellation: a write's commit, rollback and savepoint release, the commit and rollback of a transaction the provider began (Provider.Begin, Provider.Transact), and a failed one-snapshot list's rollback"`
	CatalogTimeout       time.Duration `koanf:"catalog_timeout" default:"5s" validate:"gt=0" desc:"Bound on each read of the database's catalog that checks what the resources declare of their columns, unique constraints and has-many rules (Provider.Check, or a resource's first request), and its only bound: the read answers every request waiting on it"`
	SkipCatalogCheck     bool          `koanf:"skip_catalog_check" default:"false" desc:"Read no constraint from the catalog, for a role that cannot inspect the schema's indexes: no declared unique constraint or has-many rule is checked, and a violation of the key is not told from one of another unique constraint (SkipCatalogCheck)"`
	Collation            string        `koanf:"collation" default:"pg_c_utf8" validate:"oneof=pg_c_utf8 C" desc:"Code-point collation string sorts and ranges compile under: pg_c_utf8 (PostgreSQL 17+) or C (PostgreSQL 14 to 16)"`
	ContainmentMaxValues int           `koanf:"containment_max_values" default:"0" desc:"Largest $in set a jsonb path compares by containment; 0 is filter.DefaultContainmentMaxValues, negative compares none"`
	MaxAttempts          int           `koanf:"max_attempts" default:"1" validate:"min=1" desc:"Most times a write or a one-snapshot list in a transaction of its own, or a Provider.Transact function, runs, its first attempt included: again after a serialization failure (40001) or a deadlock (40P01), and a list after a COMMIT whose outcome is unknown too; 1 never retries"`
	RetryBackoff         time.Duration `koanf:"retry_backoff" default:"10ms" validate:"gt=0" desc:"Bound on the random wait before a retried write's or one-snapshot list's second attempt; each later bound doubles"`
	RetryBackoffMax      time.Duration `koanf:"retry_backoff_max" default:"1s" validate:"gt=0" desc:"Largest bound on the wait between a retried write's or one-snapshot list's attempts; at least retry_backoff"`
	pgxconn.PoolSettings `koanf:",squash"`
	// Reader is the pool of a read replica the reads outside a transaction
	// run on (Reader): reader.dsn, and its own limits, reader.max_conns
	// and the rest, set by assignment in code (cfg.Reader.DSN = …).
	Reader pgxconn.ReaderSettings `koanf:"reader"`
}

// Database is the provider Open opened and the pools under it: Provider,
// the provider to build resources on (quarry.New); Pool, for the
// application's own SQL on it (its schema, its own statements, a
// transaction it shares with quarry through Tx); Reader, the reader
// handle's pool, nil without one; Ping, a readiness probe of both; and
// Close, which closes them once the work on them is done, waiting for every
// connection in use to be released.
type Database struct {
	pgxconn.Pools
	provider *quarry.Provider
}

// Provider is the provider to build resources on (quarry.New).
func (d *Database) Provider() *quarry.Provider { return d.provider }

// Choice is the PostgreSQL provider opened from cfg and opts (Open), for
// quarryprovider.Open to choose among the providers a binary links.
func Choice(cfg Config, opts ...Option) quarryprovider.Choice {
	choice := quarryprovider.Choice{Name: Name, Open: func(ctx context.Context) (quarryprovider.Database, error) {
		db, err := Open(ctx, cfg, opts...)
		if err != nil {
			return nil, err
		}
		return db, nil
	}}
	return choice
}

// Open opens a pool on the database cfg.DSN names, with the limits cfg
// sets, one on cfg.Reader.DSN's with its own when it is set, and the
// provider on them (New, Reader) under ctx, configured by cfg and then by
// opts, such as Observer. It refuses, naming the setting, an empty DSN,
// one of another database or one pgx does not read, a DSN that sets the
// pool's limits, and a setting out of its range. Errors never quote a
// DSN.
func Open(ctx context.Context, cfg Config, opts ...Option) (*Database, error) {
	collation, err := collationNamed(cfg.Collation)
	if err != nil {
		return nil, err
	}
	poolConfig, err := cfg.pool()
	if err != nil {
		return nil, err
	}
	var readerConfig *pgxpool.Config
	if cfg.Reader.DSN != "" {
		readerConfig, err = poolFor(cfg.Reader.DSN, cfg.Reader.PoolSettings, pgxconn.ReaderPrefix)
		if err != nil {
			return nil, err
		}
	}
	retry := quarry.RetryPolicy{MaxAttempts: cfg.MaxAttempts, Backoff: cfg.RetryBackoff, MaxBackoff: cfg.RetryBackoffMax}
	configured := []Option{
		Collation(collation),
		ContainmentMaxValues(cfg.ContainmentMaxValues),
		SettleTimeout(cfg.SettleTimeout),
		CatalogTimeout(cfg.CatalogTimeout),
		Retries(retry),
	}
	if cfg.SkipCatalogCheck {
		configured = append(configured, SkipCatalogCheck())
	}
	pools, provider, err := pgxconn.Open(ctx, "quarrypgx", poolConfig, readerConfig, func(ctx context.Context, pool, reader *pgxpool.Pool) (*quarry.Provider, error) {
		all := slices.Clone(configured)
		if reader != nil {
			all = append(all, Reader(reader))
		}
		all = append(all, opts...)
		provider, newErr := New(ctx, pool, all...)
		return provider, newErr
	})
	if err != nil {
		return nil, err
	}
	opened := &Database{Pools: pools, provider: provider}
	return opened, nil
}

// collationNamed is the collation Config.Collation names.
func collationNamed(name string) (filter.PostgresCollation, error) {
	switch name {
	case "pg_c_utf8":
		return filter.CollationPgCUTF8, nil
	case "C":
		return filter.CollationC, nil
	}
	err := fmt.Errorf("quarrypgx: collation: %q: want pg_c_utf8 or C", name)
	return 0, err
}

// pool is the pool configuration for cfg.DSN with cfg's limits. A DSN pgx
// cannot read is refused without pgx's error, which quotes it.
func (cfg Config) pool() (*pgxpool.Config, error) {
	switch {
	case cfg.DSN == "":
		err := errors.New("quarrypgx: dsn: empty")
		return nil, err
	case cfg.SettleTimeout <= 0:
		err := fmt.Errorf("quarrypgx: settle_timeout: %s: must be positive", cfg.SettleTimeout)
		return nil, err
	case cfg.CatalogTimeout <= 0:
		err := fmt.Errorf("quarrypgx: catalog_timeout: %s: must be positive", cfg.CatalogTimeout)
		return nil, err
	case cfg.MaxAttempts < 1:
		err := fmt.Errorf("quarrypgx: max_attempts: %d: must be at least 1", cfg.MaxAttempts)
		return nil, err
	case cfg.RetryBackoff <= 0:
		err := fmt.Errorf("quarrypgx: retry_backoff: %s: must be positive", cfg.RetryBackoff)
		return nil, err
	case cfg.RetryBackoffMax < cfg.RetryBackoff:
		err := fmt.Errorf("quarrypgx: retry_backoff_max: %s: must be at least retry_backoff (%s)", cfg.RetryBackoffMax, cfg.RetryBackoff)
		return nil, err
	}
	poolConfig, err := poolFor(cfg.DSN, cfg.PoolSettings, "")
	return poolConfig, err
}

// poolFor is the pool configuration for dsn with settings, each named in a
// refusal by its configuration key under prefix (pgxconn.PoolConfig).
func poolFor(dsn string, settings pgxconn.PoolSettings, prefix string) (*pgxpool.Config, error) {
	kind, kindErr := dialect.KindOfDSN(dsn)
	switch {
	case kindErr == nil && kind == dialect.KindCockroach:
		err := fmt.Errorf("quarrypgx: %sdsn: a %s connection string; open CockroachDB with quarrycrdb", prefix, kind)
		return nil, err
	case kindErr == nil && kind != dialect.KindPostgres:
		err := fmt.Errorf("quarrypgx: %sdsn: a %s connection string", prefix, kind)
		return nil, err
	}
	// A URL of another scheme is refused as KindOfDSN names it; pgx reads
	// the keyword/value form, which KindOfDSN does not judge.
	_, isURL := dialect.URLScheme(dsn)
	if isURL && kindErr != nil {
		err := fmt.Errorf("quarrypgx: %sdsn: %w", prefix, kindErr)
		return nil, err
	}
	poolConfig, err := pgxconn.PoolConfig(dsn, settings, prefix)
	if err != nil {
		err = fmt.Errorf("quarrypgx: %w", err)
		return nil, err
	}
	return poolConfig, nil
}
