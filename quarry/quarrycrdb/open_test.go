//go:build unit

package quarrycrdb

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/internal/providertest"
	"github.com/ashtonian/pkg/quarry/quarryprovider"
)

// configOn is the Config its default tags give, on dsn.
func configOn(t *testing.T, dsn string) Config {
	t.Helper()
	cfg := providertest.Defaults[Config](t)
	cfg.DSN = dsn
	return cfg
}

// The default tags are the provider's defaults, so configuration and New
// agree.
func TestConfig_DefaultsMatchTheProvider(t *testing.T) {
	cfg := providertest.Defaults[Config](t)
	assert.Equal(t, quarry.DefaultSettleTimeout, cfg.SettleTimeout)
	assert.Equal(t, quarry.DefaultCatalogTimeout, cfg.CatalogTimeout)
	assert.False(t, cfg.SkipCatalogCheck)
	assert.Equal(t, DefaultMaxAttempts, cfg.MaxAttempts)
	assert.Equal(t, quarry.DefaultRetryBackoff, cfg.RetryBackoff)
	assert.Equal(t, quarry.DefaultRetryBackoffMax, cfg.RetryBackoffMax)
	assert.Zero(t, cfg.FollowerReadStaleness, "follower_read_timestamp()")
}

// CockroachDB's URL schemes are the postgresql:// URL pgx reads, and the
// keyword/value form is read as it is.
func TestConfig_ReadsCockroachDBsSchemes(t *testing.T) {
	for _, dsn := range []string{
		"postgresql://app@db.example.com:26257/shop?sslmode=disable",
		"postgres://app@db.example.com:26257/shop?sslmode=disable",
		"cockroach://app@db.example.com:26257/shop?sslmode=disable",
		"cockroachdb://app@db.example.com:26257/shop?sslmode=disable",
		"crdb://app@db.example.com:26257/shop?sslmode=disable",
		"host=db.example.com port=26257 user=app dbname=shop sslmode=disable",
	} {
		t.Run(dsn, func(t *testing.T) {
			pool, err := configOn(t, dsn).pool()
			require.NoError(t, err)
			assert.Equal(t, "db.example.com", pool.ConnConfig.Host)
			assert.Equal(t, uint16(26257), pool.ConnConfig.Port)
			assert.Equal(t, "app", pool.ConnConfig.User)
			assert.Equal(t, "shop", pool.ConnConfig.Database)
			assert.Equal(t, int32(10), pool.MaxConns, "the pool's limits are the settings'")
			assert.Equal(t, 5*time.Minute, pool.MaxConnLifetimeJitter, "connections opened together close apart")
		})
	}
}

// Open refuses every setting it checks before it connects, naming it, and
// never quotes the DSN.
func TestOpen_RefusesNamingTheSetting(t *testing.T) {
	const secret = "s3cret"
	for _, tc := range []struct {
		name string
		edit func(*Config)
		want string
	}{
		{"no DSN", func(c *Config) { c.DSN = "" }, "quarrycrdb: dsn: empty"},
		{"a SQLite DSN", func(c *Config) { c.DSN = "./app.db" }, "quarrycrdb: dsn: a sqlite connection string"},
		{"another scheme", func(c *Config) { c.DSN = "mysql://app:" + secret + "@db/app" }, `quarrycrdb: dsn: quarry: unsupported DSN: scheme "mysql"`},
		{"no connection string pgx reads", func(c *Config) { c.DSN = "host=db port=notaport password=" + secret }, "quarrycrdb: dsn: not a PostgreSQL connection string pgx reads"},
		{"the DSN's pool size", func(c *Config) { c.DSN = "cockroach://app:" + secret + "@db/app?pool_max_conns=50" }, "quarrycrdb: dsn: pool_max_conns: the pool is set by the max_conns, min_conns and other pool settings"},
		{"no settle timeout", func(c *Config) { c.SettleTimeout = 0 }, "quarrycrdb: settle_timeout: 0s: must be positive"},
		{"no catalog timeout", func(c *Config) { c.CatalogTimeout = 0 }, "quarrycrdb: catalog_timeout: 0s: must be positive"},
		{"no attempt", func(c *Config) { c.MaxAttempts = 0 }, "quarrycrdb: max_attempts: 0: must be at least 1"},
		{"no backoff", func(c *Config) { c.RetryBackoff = 0 }, "quarrycrdb: retry_backoff: 0s: must be positive"},
		{"a backoff bound below the backoff", func(c *Config) { c.RetryBackoffMax = c.RetryBackoff / 2 }, "quarrycrdb: retry_backoff_max: 5ms: must be at least retry_backoff (10ms)"},
		{"a follower read in the future", func(c *Config) { c.FollowerReadStaleness = -1 }, "quarrycrdb: follower_read_staleness: -1ns: must not be negative"},
		{"no connection", func(c *Config) { c.MaxConns = 0 }, "quarrycrdb: max_conns: 0: must be at least 1"},
		{"more idle connections than the pool holds", func(c *Config) { c.MinConns = 11 }, "quarrycrdb: min_conns: 11: must be from 0 to max_conns (10)"},
		{"connections that never expire", func(c *Config) { c.MaxConnLifetime = 0 }, "quarrycrdb: max_conn_lifetime: 0s: must be positive"},
		{"a lifetime jitter that shortens it", func(c *Config) { c.MaxConnLifetimeJitter = -time.Second }, "quarrycrdb: max_conn_lifetime_jitter: -1s: must not be negative"},
		{"connections never idle out", func(c *Config) { c.MaxConnIdleTime = 0 }, "quarrycrdb: max_conn_idle_time: 0s: must be positive"},
		{"no health check", func(c *Config) { c.HealthCheckPeriod = 0 }, "quarrycrdb: health_check_period: 0s: must be positive"},
		{"no connect timeout", func(c *Config) { c.ConnectTimeout = 0 }, "quarrycrdb: connect_timeout: 0s: must be positive"},
		{"a reader of another database", func(c *Config) { c.Reader.DSN = "./app.db" }, "quarrycrdb: reader.dsn: a sqlite connection string"},
		{"a reader of another scheme", func(c *Config) { c.Reader.DSN = "mysql://app:" + secret + "@db/app" }, `quarrycrdb: reader.dsn: quarry: unsupported DSN: scheme "mysql"`},
		{"the reader DSN's pool size", func(c *Config) { c.Reader.DSN = "cockroach://app:" + secret + "@replica/app?pool_max_conns=50" }, "quarrycrdb: reader.dsn: pool_max_conns: the pool is set by the reader.max_conns, reader.min_conns and other pool settings"},
		{"no reader connection", func(c *Config) { c.Reader.MaxConns = 0 }, "quarrycrdb: reader.max_conns: 0: must be at least 1"},
		{"more idle reader connections than its pool holds", func(c *Config) { c.Reader.MinConns = 11 }, "quarrycrdb: reader.min_conns: 11: must be from 0 to reader.max_conns (10)"},
		{"reader connections that never expire", func(c *Config) { c.Reader.MaxConnLifetime = 0 }, "quarrycrdb: reader.max_conn_lifetime: 0s: must be positive"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := configOn(t, "cockroach://app:"+secret+"@db:26257/app")
			cfg.Reader.DSN = "cockroach://app:" + secret + "@replica:26257/app"
			tc.edit(&cfg)
			opened, err := Open(t.Context(), cfg)
			require.ErrorContains(t, err, tc.want)
			assert.Nil(t, opened)
			assert.NotContains(t, err.Error(), secret, "an error never quotes the DSN")
		})
	}
}

// New refuses a nil pool, a settle timeout that is not positive, a retry
// policy out of range, and a nil reader or one on its own pool before it
// sends any statement, so none needs a server.
func TestNew_RefusesBeforeAnyStatement(t *testing.T) {
	_, err := New(t.Context(), nil)
	require.EqualError(t, err, "quarrycrdb: nil pool")

	// The pool connects lazily: nothing here dials the address.
	cfg, err := pgxpool.ParseConfig("postgresql://root@192.0.2.1:26257/quarry")
	require.NoError(t, err)
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	_, err = New(t.Context(), pool, SettleTimeout(0))
	require.EqualError(t, err, "quarrycrdb: settle timeout 0s: must be positive")
	_, err = New(t.Context(), pool, CatalogTimeout(0))
	require.EqualError(t, err, "quarrycrdb: catalog timeout 0s: must be positive")
	_, err = New(t.Context(), pool, Retries(quarry.RetryPolicy{MaxAttempts: 0, Backoff: time.Millisecond, MaxBackoff: time.Second}))
	require.EqualError(t, err, "quarrycrdb: retry max attempts 0: must be at least 1")
	_, err = New(t.Context(), pool, Reader(nil))
	require.EqualError(t, err, "quarrycrdb: reader: nil pool")
	_, err = New(t.Context(), pool, Reader(pool))
	require.EqualError(t, err, "quarrycrdb: reader: the writer's pool; pass a replica's, or no reader")
}

// The reader's pool takes its own limits, and its DSN is read as the
// writer's is.
func TestConfig_ReaderPoolTakesItsOwnLimits(t *testing.T) {
	cfg := configOn(t, "cockroach://app@db.example.com:26257/shop")
	assert.Empty(t, cfg.Reader.DSN, "no reader by default")
	assert.Equal(t, cfg.PoolSettings, cfg.Reader.PoolSettings, "a reader's limits default to the writer's")
	cfg.Reader.MaxConns = 40
	readerConfig, err := poolFor("crdb://app@replica.example.com:26257/shop", cfg.Reader.PoolSettings, "reader.")
	require.NoError(t, err)
	assert.Equal(t, "replica.example.com", readerConfig.ConnConfig.Host)
	assert.Equal(t, int32(40), readerConfig.MaxConns)
}

// quarryprovider refuses a name the binary does not link, naming the ones
// it does, before any connection is made.
func TestChoice_RefusesAnotherName(t *testing.T) {
	_, err := quarryprovider.Open(t.Context(), "postgres", Choice(configOn(t, "cockroach://db:26257/app")))
	require.EqualError(t, err, `quarryprovider: provider: "postgres": this binary links cockroachdb`)
}

// The provider runs on CockroachDB alone: a product quarry does not know is
// refused too (pgxconn.CheckServer refuses PostgreSQL).
func TestOnlyCockroachDB_RefusesAnotherProduct(t *testing.T) {
	require.NoError(t, onlyCockroachDB("quarrycrdb", "CockroachDB"))
	require.EqualError(t, onlyCockroachDB("quarrycrdb", "MySQL"), `quarrycrdb: the server is "MySQL", not CockroachDB`)
	require.EqualError(t, onlyCockroachDB("quarrycrdb: reader", "MySQL"), `quarrycrdb: reader: the server is "MySQL", not CockroachDB`)
}
