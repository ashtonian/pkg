//go:build integration

package quarrypgx_test

import (
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/internal/pgxconn"
	"github.com/ashtonian/pkg/quarry/internal/pgxconn/pgxtest"
	"github.com/ashtonian/pkg/quarry/quarrypgx"
	"github.com/ashtonian/pkg/quarry/quarrypgx/internal/pgtest"
	"github.com/ashtonian/pkg/quarry/quarryprovider"
)

type note struct {
	ID   string `json:"id"   db:"id"   quarry:"filter,sort"`
	Body string `json:"body" db:"body" quarry:"filter,patch"`
}

// serverDSN is the test server's DSN on a fresh schema, which the DSN names
// as its search_path startup parameter.
func serverDSN(t *testing.T) string {
	t.Helper()
	config := pgtest.PostgresPoolConfig(t)
	dsn := config.ConnString()
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	s := dsn + sep + "search_path=" + url.QueryEscape(config.ConnConfig.RuntimeParams["search_path"])
	return s
}

// Open opens a pool with the configured limits, which resources run on, and
// quarryprovider opens it by the provider's name.
func TestOpen_PoolRunsResources(t *testing.T) {
	cfg := configOn(t, serverDSN(t))
	cfg.MaxConns = 3
	cfg.MaxConnIdleTime = time.Minute
	chosen, err := quarryprovider.Open(pgtest.Context(t), quarrypgx.Name, quarrypgx.Choice(cfg))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, chosen.Close()) })
	opened, ok := chosen.(*quarrypgx.Database)
	require.True(t, ok, "the opened database is the provider's own, for its pool")
	assert.Equal(t, quarrypgx.Name, opened.Provider().Name())
	pool := opened.Pool()
	assert.Equal(t, int32(3), pool.Config().MaxConns)
	assert.Equal(t, time.Minute, pool.Config().MaxConnIdleTime)
	assert.Equal(t, cfg.ConnectTimeout, pool.Config().ConnConfig.ConnectTimeout)
	assert.Equal(t, cfg.MaxConnLifetimeJitter, pool.Config().MaxConnLifetimeJitter)
	require.NoError(t, opened.Ping(t.Context()))

	_, err = pool.Exec(t.Context(), `CREATE TABLE notes (id text PRIMARY KEY, body text NOT NULL)`)
	require.NoError(t, err)
	_, err = pool.Exec(t.Context(), `INSERT INTO notes VALUES ('n1', 'first')`)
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
	assert.Equal(t, "edited", page.Items[0].Body)
}

// The server's version() names PostgreSQL first, the product the provider
// checks for (pgxconn.ServerProduct).
func TestServerProduct_IsPostgreSQL(t *testing.T) {
	pool, err := pgxpool.NewWithConfig(pgtest.Context(t), pgtest.PostgresPoolConfig(t))
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	product, err := pgxconn.ServerProduct(pgtest.Context(t), pool)
	require.NoError(t, err)
	assert.Equal(t, pgxconn.ProductPostgreSQL, product)
}

// cockroach is the CockroachDB test server, which the provider refuses.
var cockroach = pgxtest.NewServer(pgxtest.CockroachDSNEnv, pgxtest.RequireCockroachEnv, nil) //nolint:gochecknoglobals // one setup per test process for the server

// New, and Open through it, refuse a CockroachDB server, which answers
// PostgreSQL's protocol and would run the provider's SQL with other
// results, naming the provider that opens it. The test runs where both
// servers are set (make test-quarry-cross-server).
func TestNew_RefusesACockroachDBServer(t *testing.T) {
	const refusal = "quarrypgx: the server is CockroachDB, not PostgreSQL; open it with quarrycrdb"
	_, err := quarrypgx.New(pgtest.Context(t), cockroach.Pool(t))
	require.EqualError(t, err, refusal)
	opened, err := quarrypgx.Open(pgtest.Context(t), configOn(t, os.Getenv(pgxtest.CockroachDSNEnv)))
	require.EqualError(t, err, refusal)
	assert.Nil(t, opened)
}
