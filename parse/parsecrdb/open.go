package parsecrdb

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ashtonian/pkg/parse"
	"github.com/ashtonian/pkg/parse/internal/dialect"
	"github.com/ashtonian/pkg/parse/internal/pgxconn"
	"github.com/ashtonian/pkg/parse/parseprovider"
)

// Config sets up the CockroachDB pool Open opens. Its tags are
// github.com/ashtonian/pkg/config's: loaded through config, a zero setting
// takes its default. The DSN has none and no validate tag, so an
// application that links this provider beside another loads without one
// when configuration chooses the other; Open refuses it empty. The pool's
// limits are these settings, so the DSN sets no pool_* parameter. Open
// checks every setting whichever way the Config was built.
type Config struct {
	DSN                   string        `koanf:"dsn" sensitive:"true" desc:"CockroachDB connection string: a postgresql://, cockroach://, cockroachdb:// or crdb:// URL, or a keyword/value string; required when the application runs on CockroachDB"`
	SettleTimeout         time.Duration `koanf:"settle_timeout" default:"10s" validate:"gt=0" desc:"Bound on each statement that settles an update's transaction (commit, rollback, savepoint release)"`
	ContainmentMaxValues  int           `koanf:"containment_max_values" default:"0" desc:"Largest $in set a JSONB path compares in a form an inverted index serves; 0 is filter.DefaultContainmentMaxValues, negative compares none"`
	MaxAttempts           int           `koanf:"max_attempts" default:"5" validate:"min=1" desc:"Most times an update in a transaction of its own runs after serialization failures (40001), its first attempt included; 1 never retries"`
	RetryBackoff          time.Duration `koanf:"retry_backoff" default:"10ms" validate:"gt=0" desc:"Bound on the random wait before an update's second attempt; each later bound doubles"`
	RetryBackoffMax       time.Duration `koanf:"retry_backoff_max" default:"1s" validate:"gt=0" desc:"Largest bound on the wait between an update's attempts; at least retry_backoff"`
	FollowerReadStaleness time.Duration `koanf:"follower_read_staleness" default:"0s" validate:"gte=0" desc:"How far in the past Database.FollowerRead reads; 0 is follower_read_timestamp(), the newest time every replica serves"`
	MaxConns              int32         `koanf:"max_conns" default:"10" validate:"min=1" desc:"Most connections the pool opens"`
	MinConns              int32         `koanf:"min_conns" default:"0" validate:"min=0" desc:"Connections the pool keeps open while idle; at most max_conns"`
	MaxConnLifetime       time.Duration `koanf:"max_conn_lifetime" default:"1h" validate:"gt=0" desc:"Age at which the pool closes a connection once it is released"`
	MaxConnIdleTime       time.Duration `koanf:"max_conn_idle_time" default:"30m" validate:"gt=0" desc:"Idle time after which the pool closes a connection"`
	HealthCheckPeriod     time.Duration `koanf:"health_check_period" default:"1m" validate:"gt=0" desc:"How often the pool checks idle connections and closes expired ones"`
	ConnectTimeout        time.Duration `koanf:"connect_timeout" default:"5s" validate:"gt=0" desc:"Bound on opening one connection, its TLS and authentication included"`
}

// Database is the provider Open opened and the pool under it.
type Database struct {
	provider  *parse.Provider
	pool      *pgxpool.Pool
	staleness time.Duration
}

// Provider is the provider to build resources on (parse.NewResource).
func (d *Database) Provider() *parse.Provider { return d.provider }

// Pool is the pool, for the application's own SQL on it: its schema, its
// own statements, a transaction it shares with parse (Tx).
func (d *Database) Pool() *pgxpool.Pool { return d.pool }

// FollowerRead begins a follower read on the pool at the configured
// staleness (FollowerRead, Config.FollowerReadStaleness).
func (d *Database) FollowerRead(ctx context.Context) (*parse.Tx, error) {
	return FollowerRead(ctx, d.pool, d.staleness)
}

// Ping checks that the database answers, for a readiness probe.
func (d *Database) Ping(ctx context.Context) error {
	err := d.pool.Ping(ctx)
	if err != nil {
		return fmt.Errorf("parsecrdb: pinging the database: %w", err)
	}
	return nil
}

// Close closes the pool once the work on it is done; it waits for every
// connection in use to be released.
func (d *Database) Close() error {
	d.pool.Close()
	return nil
}

// Choice is the CockroachDB provider opened from cfg, for parseprovider.Open
// to choose among the providers a binary links.
func Choice(cfg Config) parseprovider.Choice {
	choice := parseprovider.Choice{Name: Name, Open: func(ctx context.Context) (parseprovider.Database, error) {
		db, err := Open(ctx, cfg)
		if err != nil {
			return nil, err
		}
		return db, nil
	}}
	return choice
}

// Open opens a pool on the cluster cfg.DSN names, with the limits cfg sets,
// and the provider on it (New) under ctx. It refuses, naming the setting, an
// empty DSN, one of another database or one pgx does not read, a DSN that
// sets the pool's limits, and a setting out of its range. Errors never quote
// the DSN.
func Open(ctx context.Context, cfg Config) (*Database, error) {
	retry := RetryPolicy{MaxAttempts: cfg.MaxAttempts, Backoff: cfg.RetryBackoff, MaxBackoff: cfg.RetryBackoffMax}
	poolConfig, err := cfg.pool()
	if err != nil {
		return nil, err
	}
	pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		return nil, fmt.Errorf("parsecrdb: opening the pool: %w", err)
	}
	p, err := New(ctx, pool,
		ContainmentMaxValues(cfg.ContainmentMaxValues),
		SettleTimeout(cfg.SettleTimeout),
		Retries(retry))
	if err != nil {
		pool.Close()
		return nil, err
	}
	opened := &Database{provider: p, pool: pool, staleness: cfg.FollowerReadStaleness}
	return opened, nil
}

// pool is the pool configuration for cfg.DSN with cfg's limits, a
// cockroach://, cockroachdb:// or crdb:// URL read as the postgresql:// URL
// pgx reads. It checks the settings the pool does not, naming each by its
// key.
func (cfg Config) pool() (*pgxpool.Config, error) {
	switch {
	case cfg.DSN == "":
		return nil, errors.New("parsecrdb: dsn: empty")
	case cfg.SettleTimeout <= 0:
		return nil, fmt.Errorf("parsecrdb: settle_timeout: %s: must be positive", cfg.SettleTimeout)
	case cfg.MaxAttempts < 1:
		return nil, fmt.Errorf("parsecrdb: max_attempts: %d: must be at least 1", cfg.MaxAttempts)
	case cfg.RetryBackoff <= 0:
		return nil, fmt.Errorf("parsecrdb: retry_backoff: %s: must be positive", cfg.RetryBackoff)
	case cfg.RetryBackoffMax < cfg.RetryBackoff:
		return nil, fmt.Errorf("parsecrdb: retry_backoff_max: %s: must be at least retry_backoff (%s)", cfg.RetryBackoffMax, cfg.RetryBackoff)
	case cfg.FollowerReadStaleness < 0:
		return nil, fmt.Errorf("parsecrdb: follower_read_staleness: %s: must not be negative", cfg.FollowerReadStaleness)
	}
	dsn := cfg.DSN
	kind, kindErr := dialect.KindOfDSN(dsn)
	scheme, isURL := dialect.URLScheme(dsn)
	switch {
	case kindErr == nil && kind == dialect.KindSQLite:
		return nil, fmt.Errorf("parsecrdb: dsn: a %s connection string", kind)
	case kindErr == nil && kind == dialect.KindCockroach:
		// pgx reads PostgreSQL's schemes alone; CockroachDB's are the same
		// URL under its own name.
		dsn = "postgresql" + dsn[len(scheme):]
	case isURL && kindErr != nil:
		// A URL of another scheme is refused as KindOfDSN names it; pgx
		// reads the keyword/value form, which KindOfDSN does not judge.
		return nil, fmt.Errorf("parsecrdb: dsn: %w", kindErr)
	}
	poolConfig, err := pgxconn.PoolConfig(dsn, pgxconn.Limits{
		MaxConns:          cfg.MaxConns,
		MinConns:          cfg.MinConns,
		MaxConnLifetime:   cfg.MaxConnLifetime,
		MaxConnIdleTime:   cfg.MaxConnIdleTime,
		HealthCheckPeriod: cfg.HealthCheckPeriod,
		ConnectTimeout:    cfg.ConnectTimeout,
	})
	if err != nil {
		return nil, fmt.Errorf("parsecrdb: %w", err)
	}
	return poolConfig, nil
}
