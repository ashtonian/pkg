//go:build integration

package parsepgx_test

import (
	"database/sql"
	"flag"
	"maps"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/parse"
	"github.com/ashtonian/pkg/parse/internal/corpus"
	"github.com/ashtonian/pkg/parse/internal/pgxconn/pgxtest"
	"github.com/ashtonian/pkg/parse/parsepgx"
	"github.com/ashtonian/pkg/parse/parsepgx/internal/pgtest"
)

// TestMain registers -update, with which the corpus's fixture cases
// (SDKWire) and its workload (TestWorkload) rewrite parse's testdata from
// what this provider serves and answers instead of comparing it.
func TestMain(m *testing.M) {
	flag.Bool("update", false, "rewrite parse's testdata/sdk_wire.json and testdata/workload.json from what this provider serves and answers")
	flag.Parse()
	os.Exit(m.Run())
}

func TestCorpus(t *testing.T) {
	corpus.Run(t, corpusEngine())
}

// corpusEngine is this provider as the corpus and its workload run it.
func corpusEngine() corpus.Engine {
	callerTx := pgxtest.CallerTx(parsepgx.Tx)
	engine := corpus.Engine{Kind: corpus.Postgres, Open: openCorpusDB, CallerTx: callerTx, SimpleQuery: pgxtest.SimpleQuery}
	return engine
}

// openCorpusDB opens a fresh schema of the PostgreSQL test server, or of the
// PostGIS one, on a pool of up to v's connections, each starting with v's
// session parameters, and the provider on it with v's dialect settings.
func openCorpusDB(t testing.TB, v corpus.Variant) (*parse.Provider, *sql.DB) {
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
	opts := []parsepgx.Option{
		parsepgx.Collation(v.Collation), parsepgx.ContainmentMaxValues(v.ContainmentMaxValues), parsepgx.SettleTimeout(v.Settle),
		parsepgx.Observer(v.Observer),
	}
	if v.CatalogTimeout > 0 {
		opts = append(opts, parsepgx.CatalogTimeout(v.CatalogTimeout))
	}
	providerOn, db := pgtest.ProviderOn(t, pool, opts...)
	return providerOn, db
}
