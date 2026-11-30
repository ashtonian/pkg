//go:build integration

package quarrypgx_test

import (
	"database/sql"
	"flag"
	"maps"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/internal/corpus"
	"github.com/ashtonian/pkg/quarry/internal/pgxconn/pgxtest"
	"github.com/ashtonian/pkg/quarry/quarrypgx"
	"github.com/ashtonian/pkg/quarry/quarrypgx/internal/pgtest"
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
	callerTx := pgxtest.CallerTx(quarrypgx.Tx)
	engine := corpus.Engine{Kind: corpus.Postgres, Open: openCorpusDB, CallerTx: callerTx, SimpleQuery: pgxtest.SimpleQuery}
	return engine
}

// openCorpusDB opens a fresh schema of the PostgreSQL test server, or of the
// PostGIS one, on a pool of up to v's connections, each starting with v's
// session parameters, and the backend of the provider on it with v's
// settings.
func openCorpusDB(t testing.TB, v corpus.Variant) (backend.Provider, *sql.DB) {
	t.Helper()
	var config *pgxpool.Config
	if v.PostGIS {
		config = pgtest.PostGISPoolConfig(t)
	} else {
		config = pgtest.PostgresPoolConfig(t)
	}
	maps.Copy(config.ConnConfig.RuntimeParams, v.SessionParams)
	if v.MaxConns > 0 {
		config.MaxConns = v.MaxConns
	}
	pool, err := pgxpool.NewWithConfig(pgtest.Context(t), config)
	require.NoError(t, err)
	t.Cleanup(func() { pgxtest.ClosePool(t, pool) })
	opts := []quarrypgx.Option{
		quarrypgx.Collation(v.Collation), quarrypgx.ContainmentMaxValues(v.ContainmentMaxValues), quarrypgx.SettleTimeout(v.Settle),
		quarrypgx.Observer(v.Observer),
	}
	if v.CatalogTimeout > 0 {
		opts = append(opts, quarrypgx.CatalogTimeout(v.CatalogTimeout))
	}
	if v.SkipCatalogCheck {
		opts = append(opts, quarrypgx.SkipCatalogCheck())
	}
	p, err := quarrypgx.NewBackend(pgtest.Context(t), pool, opts...)
	require.NoError(t, err)
	db := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	return p, db
}
