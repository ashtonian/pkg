//go:build integration

package quarrysql_test

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/internal/corpus"
	"github.com/ashtonian/pkg/quarry/internal/sqlexec"
	"github.com/ashtonian/pkg/quarry/quarrysql"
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
	engine := corpus.Engine{Kind: corpus.SQLite, Open: openCorpusDB, CallerTx: callerTx}
	return engine
}

// openCorpusDB opens a fresh in-memory SQLite database as v asks, or a
// database file in WAL mode with a query_only reader for v.Reader, and the
// parts of the provider on it (sqlexec.Config).
func openCorpusDB(t testing.TB, v corpus.Variant) (sqlexec.Config, *sql.DB) {
	t.Helper()
	require.False(t, v.PostGIS || len(v.SessionParams) > 0, "SQLite has no PostGIS server or session parameters")
	require.False(t, v.Hooked && v.Reader, "a hooked database is in memory, which no reader shares")
	var db *sql.DB
	opts := []quarrysql.Option{quarrysql.SettleTimeout(v.Settle), quarrysql.Observer(v.Observer)}
	switch {
	case v.Reader:
		var reader *sql.DB
		db, reader = quarrysql.ReaderFileDB(t)
		opts = append(opts, quarrysql.Reader(reader))
	case v.Hooked:
		db = quarrysql.HookedMemoryDB(t)
	default:
		db = quarrysql.MemoryDB(t)
	}
	if v.CatalogTimeout > 0 {
		opts = append(opts, quarrysql.CatalogTimeout(v.CatalogTimeout))
	}
	if v.SkipCatalogCheck {
		opts = append(opts, quarrysql.SkipCatalogCheck())
	}
	if v.RequireTenancy {
		opts = append(opts, quarrysql.RequireTenancy())
	}
	p, err := quarrysql.NewBackend(t.Context(), db, opts...)
	require.NoError(t, err)
	return p, db
}

// callerTx runs fn in a *sql.Tx begun on conn, through quarrysql.Tx, and
// rolls it back unless fn settled it.
func callerTx(ctx context.Context, conn *sql.Conn, fn func(tx *quarry.Tx, query func(stmt string) ([]string, error)) error) (err error) {
	sqlTx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	tx := quarrysql.Tx(sqlTx)
	defer func() { err = errors.Join(err, tx.Rollback(context.WithoutCancel(ctx))) }()
	err = fn(tx, func(stmt string) ([]string, error) {
		query, queryTextErr := queryText(ctx, sqlTx, stmt)
		return query, queryTextErr
	})
	return err
}

// queryText is the first column of stmt's rows as text.
func queryText(ctx context.Context, tx *sql.Tx, stmt string) (out []string, err error) {
	rows, err := tx.QueryContext(ctx, stmt)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var s string
		err = rows.Scan(&s)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	err = rows.Err()
	return out, err
}
