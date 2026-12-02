//go:build unit

package quarrypgx_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/internal/providertest"
	"github.com/ashtonian/pkg/quarry/quarrypgx"
	"github.com/ashtonian/pkg/quarry/quarryprovider"
)

// The default tags are the provider's defaults, so configuration and New
// agree: one attempt, so a serialization failure reaches the caller unless
// the application asks for more.
func TestConfig_DefaultsMatchTheProvider(t *testing.T) {
	defaults := providertest.Defaults[quarrypgx.Config](t)
	assert.Equal(t, quarry.DefaultSettleTimeout, defaults.SettleTimeout)
	assert.Equal(t, quarry.DefaultCatalogTimeout, defaults.CatalogTimeout)
	assert.False(t, defaults.SkipCatalogCheck)
	assert.Equal(t, quarrypgx.DefaultMaxAttempts, defaults.MaxAttempts)
	assert.Equal(t, 1, defaults.MaxAttempts, "never run again by default")
	assert.Equal(t, quarry.DefaultRetryBackoff, defaults.RetryBackoff)
	assert.Equal(t, quarry.DefaultRetryBackoffMax, defaults.RetryBackoffMax)
	assert.Empty(t, defaults.Reader.DSN, "no reader by default")
	assert.Equal(t, defaults.PoolSettings, defaults.Reader.PoolSettings, "a reader's limits default to the writer's")
}

// Open refuses every setting it checks before it connects, naming it.
func TestOpen_RefusesNamingTheSetting(t *testing.T) {
	const secret = "s3cret"
	for _, tc := range []struct {
		name string
		edit func(*quarrypgx.Config)
		want string
	}{
		{"no DSN", func(c *quarrypgx.Config) { c.DSN = "" }, "quarrypgx: dsn: empty"},
		{"no settle timeout", func(c *quarrypgx.Config) { c.SettleTimeout = 0 }, "quarrypgx: settle_timeout: 0s: must be positive"},
		{"no catalog timeout", func(c *quarrypgx.Config) { c.CatalogTimeout = 0 }, "quarrypgx: catalog_timeout: 0s: must be positive"},
		{"no attempt", func(c *quarrypgx.Config) { c.MaxAttempts = 0 }, "quarrypgx: max_attempts: 0: must be at least 1"},
		{"no backoff", func(c *quarrypgx.Config) { c.RetryBackoff = 0 }, "quarrypgx: retry_backoff: 0s: must be positive"},
		{"a backoff bound below the backoff", func(c *quarrypgx.Config) { c.RetryBackoffMax = c.RetryBackoff / 2 }, "quarrypgx: retry_backoff_max: 5ms: must be at least retry_backoff (10ms)"},
		{"a SQLite DSN", func(c *quarrypgx.Config) { c.DSN = "./app.db" }, "quarrypgx: dsn: a sqlite connection string"},
		{"CockroachDB", func(c *quarrypgx.Config) { c.DSN = "cockroach://root:" + secret + "@db:26257/app" }, "quarrypgx: dsn: a cockroachdb connection string; open CockroachDB with quarrycrdb"},
		{"no PostgreSQL connection string", func(c *quarrypgx.Config) { c.DSN = "host=db port=notaport password=" + secret }, "quarrypgx: dsn: not a PostgreSQL connection string pgx reads"},
		{"the DSN's pool size", func(c *quarrypgx.Config) { c.DSN = "postgres://app:" + secret + "@db/app?pool_max_conns=50" }, "quarrypgx: dsn: pool_max_conns: the pool is set by the max_conns, min_conns and other pool settings"},
		{"another collation", func(c *quarrypgx.Config) { c.Collation = "en_US" }, `quarrypgx: collation: "en_US": want pg_c_utf8 or C`},
		{"no connection", func(c *quarrypgx.Config) { c.MaxConns = 0 }, "quarrypgx: max_conns: 0: must be at least 1"},
		{"more idle connections than the pool holds", func(c *quarrypgx.Config) { c.MinConns = 11 }, "quarrypgx: min_conns: 11: must be from 0 to max_conns (10)"},
		{"connections that never expire", func(c *quarrypgx.Config) { c.MaxConnLifetime = 0 }, "quarrypgx: max_conn_lifetime: 0s: must be positive"},
		{"a lifetime jitter that shortens it", func(c *quarrypgx.Config) { c.MaxConnLifetimeJitter = -time.Second }, "quarrypgx: max_conn_lifetime_jitter: -1s: must not be negative"},
		{"connections never idle out", func(c *quarrypgx.Config) { c.MaxConnIdleTime = 0 }, "quarrypgx: max_conn_idle_time: 0s: must be positive"},
		{"no health check", func(c *quarrypgx.Config) { c.HealthCheckPeriod = 0 }, "quarrypgx: health_check_period: 0s: must be positive"},
		{"no connect timeout", func(c *quarrypgx.Config) { c.ConnectTimeout = 0 }, "quarrypgx: connect_timeout: 0s: must be positive"},
		{"a CockroachDB reader", func(c *quarrypgx.Config) { c.Reader.DSN = "cockroach://root:" + secret + "@replica:26257/app" }, "quarrypgx: reader.dsn: a cockroachdb connection string; open CockroachDB with quarrycrdb"},
		{"a reader pgx does not read", func(c *quarrypgx.Config) { c.Reader.DSN = "host=replica port=notaport password=" + secret }, "quarrypgx: reader.dsn: not a PostgreSQL connection string pgx reads"},
		{"the reader DSN's pool size", func(c *quarrypgx.Config) {
			c.Reader.DSN = "postgres://app:" + secret + "@replica/app?pool_max_conns=50"
		}, "quarrypgx: reader.dsn: pool_max_conns: the pool is set by the reader.max_conns, reader.min_conns and other pool settings"},
		{"no reader connection", func(c *quarrypgx.Config) { c.Reader.MaxConns = 0 }, "quarrypgx: reader.max_conns: 0: must be at least 1"},
		{"more idle reader connections than its pool holds", func(c *quarrypgx.Config) { c.Reader.MinConns = 11 }, "quarrypgx: reader.min_conns: 11: must be from 0 to reader.max_conns (10)"},
		{"no reader connect timeout", func(c *quarrypgx.Config) { c.Reader.ConnectTimeout = 0 }, "quarrypgx: reader.connect_timeout: 0s: must be positive"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := configOn(t, "postgres://app:"+secret+"@db/app")
			cfg.Reader.DSN = "postgres://app:" + secret + "@replica/app"
			tc.edit(&cfg)
			opened, err := quarrypgx.Open(t.Context(), cfg)
			require.ErrorContains(t, err, tc.want)
			assert.Nil(t, opened)
			assert.NotContains(t, err.Error(), secret, "an error never quotes the DSN")
		})
	}
}

// quarryprovider refuses a name the binary does not link, naming the ones
// it does, before any connection is made.
func TestChoice_RefusesAnotherName(t *testing.T) {
	_, err := quarryprovider.Open(t.Context(), "sqlite", quarrypgx.Choice(configOn(t, "postgres://db/app")))
	require.EqualError(t, err, `quarryprovider: provider: "sqlite": this binary links postgres`)
}
