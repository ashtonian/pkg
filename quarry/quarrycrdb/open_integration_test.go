//go:build integration

package quarrycrdb_test

import (
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/internal/pgxconn"
	"github.com/ashtonian/pkg/quarry/internal/pgxconn/pgxtest"
	"github.com/ashtonian/pkg/quarry/internal/providertest"
	"github.com/ashtonian/pkg/quarry/quarrycrdb"
	"github.com/ashtonian/pkg/quarry/quarrycrdb/internal/crdbtest"
	"github.com/ashtonian/pkg/quarry/quarryprovider"
)

// configOn is the Config its default tags give, on dsn.
func configOn(t *testing.T, dsn string) quarrycrdb.Config {
	t.Helper()
	cfg := providertest.Defaults[quarrycrdb.Config](t)
	cfg.DSN = dsn
	return cfg
}

// cockroachDSN is the ledger's schema as a cockroach:// URL, which names
// the schema as its search_path startup parameter.
func (l *ledger) cockroachDSN(t *testing.T) string {
	t.Helper()
	dsn := l.config.ConnString()
	scheme, rest, ok := strings.Cut(dsn, "://")
	require.True(t, ok, "the test server's DSN is a URL")
	require.Contains(t, []string{"postgres", "postgresql"}, scheme)
	sep := "?"
	if strings.Contains(rest, "?") {
		sep = "&"
	}
	cockroachDSN := "cockroach://" + rest + sep + "search_path=" + url.QueryEscape(l.config.ConnConfig.RuntimeParams["search_path"])
	return cockroachDSN
}

// Open reads a cockroach:// URL, opens a pool with the configured limits,
// which resources run on, and quarryprovider opens it by the provider's
// name.
func TestOpen_PoolRunsResources(t *testing.T) {
	l := newLedger(t)
	cfg := configOn(t, l.cockroachDSN(t))
	cfg.MaxConns = 3
	cfg.MaxConnIdleTime = time.Minute
	chosen, err := quarryprovider.Open(crdbtest.Context(t), quarrycrdb.Name, quarrycrdb.Choice(cfg))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, chosen.Close()) })
	opened, ok := chosen.(*quarrycrdb.Database)
	require.True(t, ok, "the opened database is the provider's own, for its pool")
	assert.Equal(t, quarrycrdb.Name, opened.Provider().Name())
	pool := opened.Pool()
	assert.Equal(t, int32(3), pool.Config().MaxConns)
	assert.Equal(t, time.Minute, pool.Config().MaxConnIdleTime)
	assert.Equal(t, cfg.ConnectTimeout, pool.Config().ConnConfig.ConnectTimeout)
	assert.Equal(t, cfg.MaxConnLifetimeJitter, pool.Config().MaxConnLifetimeJitter)
	require.NoError(t, opened.Ping(t.Context()))

	r := quarry.MustNew[account](opened.Provider(), "accounts")
	p, err := r.ParseMergePatch([]byte(`{"balance":11}`))
	require.NoError(t, err)
	res, err := r.Update(t.Context(), p, quarry.ByID("a"), quarry.Scope{})
	require.NoError(t, err)
	require.Len(t, res.Changed, 1)
	page, err := r.List(t.Context(), nil, quarry.Scope{})
	require.NoError(t, err)
	assert.Equal(t, []account{{ID: "a", Balance: 11, Version: 1}, {ID: "b", Balance: 20, Version: 1}}, page.Items)
}

// Open opens the reader's pool beside the writer's, with limits of its own:
// the provider writes on the writer, and reads on a reader whose sessions
// refuse every write; Ping covers both pools, and Close closes both.
func TestOpen_OpensTheReadersPool(t *testing.T) {
	ctx := crdbtest.Context(t)
	l := newLedger(t)
	dsn := l.cockroachDSN(t)
	cfg := configOn(t, dsn)
	cfg.Reader.DSN = dsn + "&default_transaction_read_only=on"
	cfg.Reader.MaxConns = 2
	opened, err := quarrycrdb.Open(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, opened.Close()) })
	reader := opened.Reader()
	require.NotNil(t, reader)
	assert.NotSame(t, opened.Pool(), reader)
	assert.Equal(t, int32(2), reader.Config().MaxConns, "the reader's limits are its own")
	assert.Equal(t, int32(10), opened.Pool().Config().MaxConns)
	require.NoError(t, opened.Ping(ctx))

	r := quarry.MustNew[account](opened.Provider(), "accounts")
	p, err := r.ParseMergePatch([]byte(`{"balance":11}`))
	require.NoError(t, err)
	_, err = r.Update(ctx, p, quarry.ByID("a"), quarry.Scope{})
	require.NoError(t, err, "the update runs on the writer")
	page, err := r.List(ctx, nil, quarry.Scope{}, quarry.Primary())
	require.NoError(t, err)
	assert.Equal(t, []account{{ID: "a", Balance: 11, Version: 1}, {ID: "b", Balance: 20, Version: 1}}, page.Items)
	_, err = r.List(ctx, nil, quarry.Scope{})
	require.NoError(t, err, "the reader reads")
	_, err = reader.Exec(ctx, `UPDATE accounts SET balance = 0`)
	require.ErrorContains(t, err, "read-only", "the reader's sessions write nothing")

	require.NoError(t, opened.Close())
	require.Error(t, reader.Ping(ctx), "Close closed the reader's pool")
}

// The server's version() names CockroachDB first, the product the provider
// checks for (pgxconn.ServerProduct).
func TestServerProduct_IsCockroachDB(t *testing.T) {
	product, err := pgxconn.ServerProduct(crdbtest.Context(t), crdbtest.Pool(t))
	require.NoError(t, err)
	assert.Equal(t, pgxconn.ProductCockroachDB, product)
}

// postgres is the PostgreSQL test server, which the provider refuses.
var postgres = pgxtest.NewServer(pgxtest.PostgresDSNEnv, pgxtest.RequirePostgresEnv, nil) //nolint:gochecknoglobals // one setup per test process for the server

// New, and Open through it, refuse a PostgreSQL server, which answers the
// same protocol and would run the provider's SQL with other results,
// naming the provider that opens it, as a writer or a reader. The test runs where both servers are
// set (make test-quarry-cross-server).
func TestNew_RefusesAPostgreSQLServer(t *testing.T) {
	const refusal = "quarrycrdb: the server is PostgreSQL, not CockroachDB; open it with quarrypgx"
	_, err := quarrycrdb.New(crdbtest.Context(t), postgres.Pool(t))
	require.EqualError(t, err, refusal)
	opened, err := quarrycrdb.Open(crdbtest.Context(t), configOn(t, os.Getenv(pgxtest.PostgresDSNEnv)))
	require.EqualError(t, err, refusal)
	assert.Nil(t, opened)

	const readerRefusal = "quarrycrdb: reader: the server is PostgreSQL, not CockroachDB; open it with quarrypgx"
	_, err = quarrycrdb.New(crdbtest.Context(t), crdbtest.Pool(t), quarrycrdb.Reader(postgres.Pool(t)))
	require.EqualError(t, err, readerRefusal)
	cfg := configOn(t, newLedger(t).cockroachDSN(t))
	cfg.Reader.DSN = os.Getenv(pgxtest.PostgresDSNEnv)
	opened, err = quarrycrdb.Open(crdbtest.Context(t), cfg)
	require.EqualError(t, err, readerRefusal)
	assert.Nil(t, opened)
}

// A follower read reads one snapshot, taken staleness before it began: a
// row written since is not seen, by any statement in it.
func TestFollowerRead_ReadsOneSnapshot(t *testing.T) {
	l := newLedger(t)
	r := accounts(t, l.pool)
	ctx := crdbtest.Context(t)
	// A microsecond: the rows the ledger wrote were committed before the
	// read began, so its snapshot holds them.
	tx, err := quarrycrdb.FollowerRead(ctx, l.pool, time.Microsecond)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	_, err = l.pool.Exec(ctx, `INSERT INTO accounts (id, balance) VALUES ('c', 30)`)
	require.NoError(t, err)

	scoped, err := r.In(tx)
	require.NoError(t, err)
	for range 2 {
		page, err := scoped.List(ctx, nil, quarry.Scope{})
		require.NoError(t, err)
		assert.Equal(t, []account{{ID: "a", Balance: 10, Version: 1}, {ID: "b", Balance: 20, Version: 1}}, page.Items, "the row written since is not seen")
	}
	page, err := r.List(ctx, nil, quarry.Scope{})
	require.NoError(t, err)
	assert.Len(t, page.Items, 3, "a read outside it sees the row")
}

// The configured staleness is how far back Database.FollowerRead reads: an
// hour ago, the ledger's table did not exist, nor, on a server started since,
// its database.
func TestDatabase_FollowerReadReadsAtTheConfiguredStaleness(t *testing.T) {
	l := newLedger(t)
	cfg := configOn(t, l.cockroachDSN(t))
	cfg.FollowerReadStaleness = time.Hour
	opened, err := quarrycrdb.Open(crdbtest.Context(t), cfg)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, opened.Close()) })
	ctx := crdbtest.Context(t)
	tx, err := opened.FollowerRead(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	scoped, err := quarry.MustNew[account](opened.Provider(), "accounts").In(tx)
	require.NoError(t, err)

	_, err = scoped.List(ctx, nil, quarry.Scope{})
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	require.True(t, ok, "%v", err)
	assert.Contains(t, []string{"42P01", "3D000"}, pgErr.Code, "undefined_table or invalid_catalog_name: %s", pgErr.Message)
}

// An update and an update batch in a follower read, at either staleness,
// are refused before anything is sent, as the capability the read lacks;
// the transaction stays usable for reads.
func TestFollowerRead_RefusesWrites(t *testing.T) {
	for _, staleness := range []time.Duration{0, time.Microsecond} {
		t.Run(staleness.String(), func(t *testing.T) {
			l := newLedger(t)
			r := accounts(t, l.pool)
			ctx := crdbtest.Context(t)
			tx, err := quarrycrdb.FollowerRead(ctx, l.pool, staleness)
			require.NoError(t, err)
			t.Cleanup(func() { _ = tx.Rollback(ctx) })
			scoped, err := r.In(tx)
			require.NoError(t, err)
			update := balancePatch(t, scoped, 5)
			update.Key = quarry.Key{"a"}

			_, err = scoped.Update(ctx, update.Patch, quarry.ByID("a"), quarry.Scope{})
			requireFollowerRefusal(t, err)
			_, err = scoped.UpdateBatch(ctx, []quarry.RowUpdate{update}, quarry.Scope{})
			requireFollowerRefusal(t, err)
			balance, version := l.balance(t, "a")
			assert.Equal(t, int64(10), balance)
			assert.Equal(t, int64(1), version)
			require.NoError(t, tx.Commit(ctx), "a read-only transaction commits")
		})
	}
}

// No resource sends an insert or a delete yet, so the follower read's
// executor is asked for them directly: each is refused before anything
// reaches the database.
func TestFollowerRead_RefusesInsertsAndDeletes(t *testing.T) {
	l := newLedger(t)
	ctx := crdbtest.Context(t)
	p, err := quarrycrdb.NewBackend(ctx, l.pool)
	require.NoError(t, err)
	tx, err := quarrycrdb.BeginFollowerRead(ctx, l.pool, 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	exec, err := p.DB.Join(tx)
	require.NoError(t, err)
	res := &backend.Resource{Table: "accounts", Key: []string{"id"}}

	insert := backend.InsertRequest{Resource: res, Columns: []string{"id", "balance"}, Rows: [][]any{{"c", int64(30)}}}
	err = exec.Insert(ctx, insert, nil)
	requireFollowerRefusal(t, err)
	remove := backend.DeleteRequest{Resource: res, Keys: []core.Key{{"a"}}}
	err = exec.Delete(ctx, remove, nil)
	requireFollowerRefusal(t, err)
	var held int64
	require.NoError(t, l.pool.QueryRow(ctx, `SELECT count(*) FROM accounts`).Scan(&held))
	assert.Equal(t, int64(2), held, "nothing was inserted or deleted")
	require.NoError(t, tx.Commit(ctx), "a read-only transaction commits")
}

func requireFollowerRefusal(t *testing.T, err error) {
	t.Helper()
	require.ErrorIs(t, err, quarry.ErrUnsupported)
	unsupported, ok := errors.AsType[*quarry.UnsupportedError](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, quarrycrdb.Name, unsupported.Provider)
	assert.Equal(t, "writes in a follower read", unsupported.Capability)
	assert.EqualError(t, err, "quarry: accounts: "+unsupported.Error())
}

// A negative staleness reads the future, which no follower read can.
func TestFollowerRead_RefusesANegativeStaleness(t *testing.T) {
	l := newLedger(t)
	_, err := quarrycrdb.FollowerRead(crdbtest.Context(t), l.pool, -time.Second)
	require.EqualError(t, err, "quarrycrdb: follower read staleness -1s: must not be negative")
}
