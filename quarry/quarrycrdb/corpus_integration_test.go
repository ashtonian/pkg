//go:build integration

package quarrycrdb_test

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"maps"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/corpus"
	"github.com/ashtonian/pkg/quarry/internal/pgxconn/pgxtest"
	"github.com/ashtonian/pkg/quarry/internal/sqlexec"
	"github.com/ashtonian/pkg/quarry/quarrycrdb"
	"github.com/ashtonian/pkg/quarry/quarrycrdb/internal/crdbtest"
)

// TestMain registers -update, with which the corpus's fixture cases
// (SDKWire) and its workload (TestWorkload) rewrite quarry's testdata from
// what this provider serves and answers instead of comparing it.
func TestMain(m *testing.M) {
	flag.Bool("update", false, "rewrite quarry's testdata/sdk_wire.json and testdata/workload.json from what this provider serves and answers")
	flag.Parse()
	os.Exit(m.Run())
}

func TestCorpus(t *testing.T) {
	corpus.Run(t, corpusEngine())
}

// corpusEngine is this provider as the corpus and its workload run it.
func corpusEngine() corpus.Engine {
	callerTx := pgxtest.CallerTx(quarrycrdb.Tx)
	engine := corpus.Engine{
		Kind: corpus.Cockroach, Open: openCorpusDB, CallerTx: callerTx, SimpleQuery: pgxtest.SimpleQuery,
		ReadCatalog: readCorpusCatalog,
	}
	return engine
}

// readCorpusCatalog reads the catalog of every table of conn's schema, on
// conn, a database/sql connection on pgx's stdlib driver, as an
// application compiling for filter.CockroachDialect itself reads it
// (quarrycrdb.ReadCatalog).
func readCorpusCatalog(ctx context.Context, conn *sql.Conn) (core.Catalog, error) {
	tables, err := corpusTables(ctx, conn)
	if err != nil {
		return nil, err
	}
	var catalog core.Catalog
	err = conn.Raw(func(driverConn any) error {
		c, ok := driverConn.(*stdlib.Conn)
		if !ok {
			notPgx := fmt.Errorf("not a pgx stdlib connection: %T", driverConn)
			return notPgx
		}
		var err error
		catalog, err = quarrycrdb.ReadCatalog(ctx, c.Conn(), tables...)
		return err
	})
	if err != nil {
		return nil, err
	}
	return catalog, nil
}

// corpusTables names the tables and views of conn's current schema, which
// a case's fixtures create.
func corpusTables(ctx context.Context, conn *sql.Conn) ([]string, error) {
	rows, err := conn.QueryContext(ctx, `SELECT table_name FROM information_schema.tables WHERE table_schema = current_schema()`)
	if err != nil {
		err = fmt.Errorf("listing the schema's tables: %w", err)
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var tables []string
	for rows.Next() {
		var table string
		err = rows.Scan(&table)
		if err != nil {
			return nil, err
		}
		tables = append(tables, table)
	}
	err = rows.Err()
	if err != nil {
		return nil, err
	}
	return tables, nil
}

// readOnlyPool is a pool on the cluster and database config names whose
// sessions refuse every write (default_transaction_read_only), as a
// standby's do, closed at test cleanup.
func readOnlyPool(t testing.TB, config *pgxpool.Config) *pgxpool.Pool {
	t.Helper()
	readOnly := config.Copy()
	readOnly.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	pool, err := pgxpool.NewWithConfig(crdbtest.Context(t), readOnly)
	require.NoError(t, err)
	t.Cleanup(func() { pgxtest.ClosePool(t, pool) })
	return pool
}

// openCorpusDB opens a fresh schema of the CockroachDB test server, on a
// pool of up to v's connections, each starting with v's session parameters,
// and the parts of the provider on it (sqlexec.Config) with v's settings. CockroachDB's
// spatial functions are built in, so a PostGIS case runs on the same
// server.
func openCorpusDB(t testing.TB, v corpus.Variant) (sqlexec.Config, *sql.DB) {
	t.Helper()
	config := crdbtest.PoolConfig(t)
	if v.QueryExecMode != "" {
		modeConfig, err := pgx.ParseConfig("default_query_exec_mode=" + v.QueryExecMode)
		require.NoError(t, err)
		config.ConnConfig.DefaultQueryExecMode = modeConfig.DefaultQueryExecMode
	}
	maps.Copy(config.ConnConfig.RuntimeParams, v.SessionParams)
	if v.MaxConns > 0 {
		config.MaxConns = v.MaxConns
	}
	pool, err := pgxpool.NewWithConfig(crdbtest.Context(t), config)
	require.NoError(t, err)
	t.Cleanup(func() { pgxtest.ClosePool(t, pool) })
	opts := []quarrycrdb.Option{
		quarrycrdb.ContainmentMaxValues(v.ContainmentMaxValues), quarrycrdb.SettleTimeout(v.Settle),
		quarrycrdb.Observer(v.Observer),
	}
	if v.CatalogTimeout > 0 {
		opts = append(opts, quarrycrdb.CatalogTimeout(v.CatalogTimeout))
	}
	if v.SkipCatalogCheck {
		opts = append(opts, quarrycrdb.SkipCatalogCheck())
	}
	if v.RequireTenancy {
		opts = append(opts, quarrycrdb.RequireTenancy())
	}
	if v.Reader {
		reader := readOnlyPool(t, config)
		opts = append(opts, quarrycrdb.Reader(reader))
	}
	p, err := quarrycrdb.NewBackend(crdbtest.Context(t), pool, opts...)
	require.NoError(t, err)
	db := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	return p, db
}
