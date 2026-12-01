package quarrycrdb

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/internal/dialect"
	"github.com/ashtonian/pkg/quarry/internal/pgxconn"
	"github.com/ashtonian/pkg/quarry/quarryprovider"
)

// Config sets up the CockroachDB pool Open opens. Its tags are
// github.com/ashtonian/pkg/config's: loaded through config, a zero setting
// takes its default. The DSN has none and no validate tag, so an
// application that links this provider beside another loads without one
// when configuration chooses the other; Open refuses it empty. The pool's
// limits are the embedded pool settings (max_conns, min_conns,
// max_conn_lifetime and the rest), keys of this Config's own in
// configuration and set by assignment in code (cfg.MaxConns = 20), so the
// DSN sets no pool_* parameter. Open checks every setting whichever way the
// Config was built.
type Config struct {
	DSN                   string        `koanf:"dsn" sensitive:"true" desc:"CockroachDB connection string: a postgresql://, cockroach://, cockroachdb:// or crdb:// URL, or a keyword/value string; required when the application runs on CockroachDB"`
	SettleTimeout         time.Duration `koanf:"settle_timeout" default:"10s" validate:"gt=0" desc:"Bound on each statement that settles a transaction past the caller's cancellation: an update's commit, rollback and savepoint release, and a failed one-snapshot list's rollback"`
	CatalogTimeout        time.Duration `koanf:"catalog_timeout" default:"5s" validate:"gt=0" desc:"Bound on each read of the database's catalog that checks what the resources declare of their columns, unique constraints and has-many rules (Provider.Check, or a resource's first request), and its only bound: the read answers every request waiting on it"`
	SkipCatalogCheck      bool          `koanf:"skip_catalog_check" default:"false" desc:"Read no constraint from the catalog, for a role that cannot inspect the schema's indexes: no declared unique constraint or has-many rule is checked, and a violation of the key is not told from one of another unique constraint (SkipCatalogCheck)"`
	ContainmentMaxValues  int           `koanf:"containment_max_values" default:"0" desc:"Largest $in set a JSONB path compares in a form an inverted index serves; 0 is filter.DefaultContainmentMaxValues, negative compares none"`
	MaxAttempts           int           `koanf:"max_attempts" default:"5" validate:"min=1" desc:"Most times an update or a one-snapshot list in a transaction of its own, or a Provider.Transact function, runs, its first attempt included: again after a serialization failure (40001), and a list after a COMMIT whose outcome is unknown too; 1 never retries"`
	RetryBackoff          time.Duration `koanf:"retry_backoff" default:"10ms" validate:"gt=0" desc:"Bound on the random wait before a retried update's or one-snapshot list's second attempt; each later bound doubles"`
	RetryBackoffMax       time.Duration `koanf:"retry_backoff_max" default:"1s" validate:"gt=0" desc:"Largest bound on the wait between a retried update's or one-snapshot list's attempts; at least retry_backoff"`
	FollowerReadStaleness time.Duration `koanf:"follower_read_staleness" default:"0s" validate:"gte=0" desc:"How far in the past Database.FollowerRead reads, truncated to whole microseconds and at least 1us; 0 is follower_read_timestamp(), the newest time every replica serves"`
	pgxconn.PoolSettings  `koanf:",squash"`
}

// Database is the provider Open opened and the pool under it: Provider, the
// provider to build resources on (quarry.New); Pool, for the
// application's own SQL on it (its schema, its own statements, a
// transaction it shares with quarry through Tx); FollowerRead; Ping, a
// readiness probe; and Close, which closes the pool once the work on it is
// done, waiting for every connection in use to be released.
type Database struct {
	pgxconn.Database
	staleness time.Duration
}

// FollowerRead begins a follower read on the pool at the configured
// staleness (FollowerRead, Config.FollowerReadStaleness).
func (d *Database) FollowerRead(ctx context.Context) (*quarry.Tx, error) {
	followerRead, err := FollowerRead(ctx, d.Pool(), d.staleness)
	return followerRead, err
}

// Choice is the CockroachDB provider opened from cfg and opts (Open), for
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

// Open opens a pool on the cluster cfg.DSN names, with the limits cfg sets,
// and the provider on it (New) under ctx, configured by cfg and then by
// opts, such as Observer. It refuses, naming the setting, an empty DSN, one
// of another database or one pgx does not read, a DSN that sets the pool's
// limits, and a setting out of its range. Errors never quote the DSN.
func Open(ctx context.Context, cfg Config, opts ...Option) (*Database, error) {
	retry := RetryPolicy{MaxAttempts: cfg.MaxAttempts, Backoff: cfg.RetryBackoff, MaxBackoff: cfg.RetryBackoffMax}
	poolConfig, err := cfg.pool()
	if err != nil {
		return nil, err
	}
	configured := []Option{
		ContainmentMaxValues(cfg.ContainmentMaxValues),
		SettleTimeout(cfg.SettleTimeout),
		CatalogTimeout(cfg.CatalogTimeout),
		Retries(retry),
	}
	if cfg.SkipCatalogCheck {
		configured = append(configured, SkipCatalogCheck())
	}
	db, err := pgxconn.Open(ctx, "quarrycrdb", poolConfig, func(ctx context.Context, pool *pgxpool.Pool) (*quarry.Provider, error) {
		provider, newErr := New(ctx, pool, append(configured, opts...)...)
		return provider, newErr
	})
	if err != nil {
		return nil, err
	}
	opened := &Database{Database: db, staleness: cfg.FollowerReadStaleness}
	return opened, nil
}

// pool is the pool configuration for cfg.DSN with cfg's limits, a
// cockroach://, cockroachdb:// or crdb:// URL read as the postgresql:// URL
// pgx reads. It checks the settings the pool does not, naming each by its
// key.
func (cfg Config) pool() (*pgxpool.Config, error) {
	switch {
	case cfg.DSN == "":
		err := errors.New("quarrycrdb: dsn: empty")
		return nil, err
	case cfg.SettleTimeout <= 0:
		err := fmt.Errorf("quarrycrdb: settle_timeout: %s: must be positive", cfg.SettleTimeout)
		return nil, err
	case cfg.CatalogTimeout <= 0:
		err := fmt.Errorf("quarrycrdb: catalog_timeout: %s: must be positive", cfg.CatalogTimeout)
		return nil, err
	case cfg.MaxAttempts < 1:
		err := fmt.Errorf("quarrycrdb: max_attempts: %d: must be at least 1", cfg.MaxAttempts)
		return nil, err
	case cfg.RetryBackoff <= 0:
		err := fmt.Errorf("quarrycrdb: retry_backoff: %s: must be positive", cfg.RetryBackoff)
		return nil, err
	case cfg.RetryBackoffMax < cfg.RetryBackoff:
		err := fmt.Errorf("quarrycrdb: retry_backoff_max: %s: must be at least retry_backoff (%s)", cfg.RetryBackoffMax, cfg.RetryBackoff)
		return nil, err
	case cfg.FollowerReadStaleness < 0:
		err := fmt.Errorf("quarrycrdb: follower_read_staleness: %s: must not be negative", cfg.FollowerReadStaleness)
		return nil, err
	}
	dsn := cfg.DSN
	kind, kindErr := dialect.KindOfDSN(dsn)
	scheme, isURL := dialect.URLScheme(dsn)
	switch {
	case kindErr == nil && kind == dialect.KindSQLite:
		err := fmt.Errorf("quarrycrdb: dsn: a %s connection string", kind)
		return nil, err
	case kindErr == nil && kind == dialect.KindCockroach:
		// pgx reads PostgreSQL's schemes alone; CockroachDB's are the same
		// URL under its own name.
		dsn = "postgresql" + dsn[len(scheme):]
	case isURL && kindErr != nil:
		// A URL of another scheme is refused as KindOfDSN names it; pgx
		// reads the keyword/value form, which KindOfDSN does not judge.
		err := fmt.Errorf("quarrycrdb: dsn: %w", kindErr)
		return nil, err
	}
	poolConfig, err := pgxconn.PoolConfig(dsn, cfg.PoolSettings)
	if err != nil {
		err = fmt.Errorf("quarrycrdb: %w", err)
		return nil, err
	}
	return poolConfig, nil
}
