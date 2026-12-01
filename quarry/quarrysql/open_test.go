//go:build unit

package quarrysql_test

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/internal/providertest"
	"github.com/ashtonian/pkg/quarry/quarryprovider"
	"github.com/ashtonian/pkg/quarry/quarrysql"
)

type note struct {
	ID   string `json:"id"   db:"id"   quarry:"filter,sort"`
	Body string `json:"body" db:"body" quarry:"filter,patch"`
}

// The defaults open an in-memory database that resources run on, so a
// service starts with no setting given.
func TestOpen_DefaultsRunInMemory(t *testing.T) {
	opened, err := quarrysql.Open(t.Context(), providertest.Defaults[quarrysql.Config](t))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, opened.Close()) })
	assert.Equal(t, quarrysql.Name, opened.Provider().Name())
	require.NoError(t, opened.Ping(t.Context()))

	db := opened.DB()
	_, err = db.ExecContext(t.Context(), `CREATE TABLE notes (id TEXT PRIMARY KEY, body TEXT NOT NULL)`)
	require.NoError(t, err)
	_, err = db.ExecContext(t.Context(), `INSERT INTO notes VALUES ('n1', 'first')`)
	require.NoError(t, err)
	notes := quarry.MustNew[note](opened.Provider(), "notes")
	patch, err := notes.ParseMergePatch([]byte(`{"body":"edited"}`))
	require.NoError(t, err)
	res, err := notes.Update(t.Context(), patch, quarry.ByID("n1"), quarry.Scope{})
	require.NoError(t, err)
	require.Len(t, res.Changed, 1)
	page, err := notes.List(t.Context(), nil, quarry.Scope{})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	assert.Equal(t, "edited", page.Items[0].Body, "the one connection keeps the in-memory database")
}

// The settle and catalog timeouts' default tags are quarry's defaults, so
// configuration and New agree.
func TestConfig_DefaultsMatchTheProvider(t *testing.T) {
	defaults := providertest.Defaults[quarrysql.Config](t)
	assert.Equal(t, quarry.DefaultSettleTimeout, defaults.SettleTimeout)
	assert.Equal(t, quarry.DefaultCatalogTimeout, defaults.CatalogTimeout)
	assert.False(t, defaults.SkipCatalogCheck)
	assert.False(t, defaults.NoForeignKeys)
}

// Open's connections enforce the schema's foreign keys, which carry out a
// has-many's OnDelete, unless no_foreign_keys says otherwise.
func TestOpen_EnforcesForeignKeys(t *testing.T) {
	for _, tc := range []struct {
		name          string
		noForeignKeys bool
		want          string
	}{
		{name: "by default", want: "FOREIGN KEY constraint failed"},
		{name: "no_foreign_keys", noForeignKeys: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := providertest.Defaults[quarrysql.Config](t)
			cfg.NoForeignKeys = tc.noForeignKeys
			opened, err := quarrysql.Open(t.Context(), cfg)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, opened.Close()) })
			db := opened.DB()
			_, err = db.ExecContext(t.Context(), `CREATE TABLE owners (id TEXT PRIMARY KEY)`)
			require.NoError(t, err)
			_, err = db.ExecContext(t.Context(), `CREATE TABLE kids (id TEXT PRIMARY KEY, owner_id TEXT NOT NULL REFERENCES owners (id))`)
			require.NoError(t, err)
			_, err = db.ExecContext(t.Context(), `INSERT INTO kids VALUES ('k1', 'none')`)
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.want)
		})
	}
}

// quarryprovider opens the SQLite provider by its name, and refuses another
// name, naming the one the binary links.
func TestChoice_OpensByName(t *testing.T) {
	cfg := providertest.Defaults[quarrysql.Config](t)
	opened, err := quarryprovider.Open(t.Context(), quarrysql.Name, quarrysql.Choice(cfg))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, opened.Close()) })
	db, ok := opened.(*quarrysql.Database)
	require.True(t, ok, "the opened database is the provider's own, for its handle")
	require.NoError(t, db.DB().PingContext(t.Context()))

	_, err = quarryprovider.Open(t.Context(), "postgres", quarrysql.Choice(cfg))
	require.EqualError(t, err, `quarryprovider: provider: "postgres": this binary links sqlite`)
}

// Open's database begins every transaction IMMEDIATE, the application's
// own on DB() included, so a second writer waits for the first rather than
// committing between an update's read and its write.
func TestOpen_BeginsTransactionsImmediate(t *testing.T) {
	cfg := providertest.Defaults[quarrysql.Config](t)
	cfg.DSN = filepath.Join(t.TempDir(), "app.db")
	cfg.MaxOpenConns = 2
	cfg.BusyTimeout = 0
	opened, err := quarrysql.Open(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, opened.Close()) })

	first, err := opened.DB().BeginTx(t.Context(), nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = first.Rollback() })
	_, err = opened.DB().BeginTx(t.Context(), nil)
	require.ErrorContains(t, err, "database is locked", "the first transaction took the write lock as it began")
}

func TestOpen_RefusesNamingTheSetting(t *testing.T) {
	const secret = "s3cret"
	for _, tc := range []struct {
		name string
		edit func(*quarrysql.Config)
		want string
	}{
		{"no DSN", func(c *quarrysql.Config) { c.DSN = "" }, "quarrysql: dsn: empty"},
		{"no settle timeout", func(c *quarrysql.Config) { c.SettleTimeout = 0 }, "quarrysql: settle_timeout: 0s: must be positive"},
		{"no catalog timeout", func(c *quarrysql.Config) { c.CatalogTimeout = 0 }, "quarrysql: catalog_timeout: 0s: must be positive"},
		{"a PostgreSQL DSN", func(c *quarrysql.Config) { c.DSN = "postgres://app:" + secret + "@db/app" }, "quarrysql: dsn: a postgres connection string"},
		{"a bare file name", func(c *quarrysql.Config) { c.DSN = "app.db" }, "quarrysql: dsn: quarry: unsupported DSN"},
		{"a sqlite:// URL", func(c *quarrysql.Config) { c.DSN = "sqlite:///data/app.db" }, "quarrysql: dsn: a sqlite:// URL"},
		{"an extended-length path", func(c *quarrysql.Config) { c.DSN = `\\?\C:\data\app.db` }, "quarrysql: dsn: an extended-length path"},
		{"the DSN's write mode", func(c *quarrysql.Config) { c.DSN = "./app.db?_txlock=deferred" }, "quarrysql: dsn: _txlock: Open sets it"},
		{"the DSN's busy timeout", func(c *quarrysql.Config) { c.DSN = "./app.db?_busy_timeout=1" }, "quarrysql: dsn: _busy_timeout: Open sets it (the busy_timeout setting)"},
		{"the DSN's busy timeout alias", func(c *quarrysql.Config) { c.DSN = "./app.db?_timeout=1" }, "quarrysql: dsn: _timeout: Open sets it"},
		{"the DSN's foreign keys", func(c *quarrysql.Config) { c.DSN = "./app.db?_pragma=journal_mode(WAL)&_pragma=FOREIGN_KEYS(0)" }, "quarrysql: dsn: _pragma=foreign_keys: Open sets it (the no_foreign_keys setting)"},
		{"a malformed parameter", func(c *quarrysql.Config) { c.DSN = "./app.db?x=%zz" + secret }, "quarrysql: dsn: its parameters are no URL query"},
		{"no connection", func(c *quarrysql.Config) { c.MaxOpenConns = 0 }, "quarrysql: max_open_conns: 0: must be at least 1"},
		{"a negative busy timeout", func(c *quarrysql.Config) { c.BusyTimeout = -time.Second }, "quarrysql: busy_timeout: -1s: must not be negative"},
		{"connections to a private in-memory database", func(c *quarrysql.Config) { c.MaxOpenConns = 2 }, "quarrysql: max_open_conns: 2: the DSN names an in-memory database without cache=shared"},
		{"connections to a private in-memory URI", func(c *quarrysql.Config) {
			c.DSN = "file:app?mode=memory"
			c.MaxOpenConns = 2
		}, "an in-memory database without cache=shared"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := providertest.Defaults[quarrysql.Config](t)
			tc.edit(&cfg)
			opened, err := quarrysql.Open(t.Context(), cfg)
			require.ErrorContains(t, err, tc.want)
			assert.Nil(t, opened)
			assert.NotContains(t, err.Error(), secret, "an error never quotes the DSN")
		})
	}
}

// A file: URI to a shared in-memory database is one database on every
// connection, so it opens with several.
func TestOpen_SharedInMemoryOnSeveralConnections(t *testing.T) {
	cfg := providertest.Defaults[quarrysql.Config](t)
	cfg.DSN = "file:" + strings.ReplaceAll(t.Name(), "/", "_") + "?mode=memory&cache=shared"
	cfg.MaxOpenConns = 2
	opened, err := quarrysql.Open(t.Context(), cfg)
	require.NoError(t, err)
	require.NoError(t, opened.Close())
}
