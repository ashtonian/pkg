//go:build integration

package pgtest

import (
	"context"
	"crypto/rand"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// PgBouncerTransactionDSNEnv and PgBouncerStatementDSNEnv name PgBouncer
// servers in pool_mode transaction and statement, each a DSN pgx reads
// whose database is replaced by the test's. Each pools PostgresDSNEnv's
// server and serves every database on it under its own name (a "*" entry
// in [databases]). A test that asks for one whose variable is unset skips,
// unless RequirePgBouncerEnv is 1. `make parse-postgres-up` starts both
// beside the PostgreSQL server and prints the exports.
const (
	PgBouncerTransactionDSNEnv = "PARSE_PGBOUNCER_TRANSACTION_DSN"
	PgBouncerStatementDSNEnv   = "PARSE_PGBOUNCER_STATEMENT_DSN"
)

// RequirePgBouncerEnv set to 1 makes an unset PgBouncer DSN variable fail
// the test that asks for it instead of skipping it: the CI job that starts
// PgBouncer cannot pass with no statement sent through it.
const RequirePgBouncerEnv = "PARSE_REQUIRE_PGBOUNCER"

// PgBouncerDatabase is a database of its own for one test on the
// PostgreSQL server, dropped at cleanup: Direct reaches it on the server,
// and Bouncer through PgBouncer.
type PgBouncerDatabase struct {
	Direct  *pgxpool.Config
	Bouncer *pgxpool.Config
}

// PgBouncer creates a database for the test on PostgresDSNEnv's server and
// returns configs that reach it directly and through the PgBouncer dsnEnv
// names. It is a database rather than the schema the other helpers give:
// the schema reaches a connection as its search_path startup parameter,
// which PgBouncer forwards only where it tracks it (PostgreSQL 18 and
// later) and refuses elsewhere.
func PgBouncer(t testing.TB, dsnEnv string) PgBouncerDatabase {
	t.Helper()
	dsn := os.Getenv(dsnEnv)
	if dsn == "" {
		getenv := os.Getenv(RequirePgBouncerEnv)
		if getenv == "1" {
			t.Fatalf("pgtest: %s is unset and %s=1 requires PgBouncer", dsnEnv, RequirePgBouncerEnv)
		}
		t.Skipf("pgtest: set %s to run PgBouncer tests", dsnEnv)
	}
	bouncer, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("pgtest: %s: %v", dsnEnv, err)
	}
	postgresServer.requireSet(t)
	base, err := postgresServer.ready()
	if err != nil {
		t.Fatalf("pgtest: %s server: %v", postgresServer.dsnEnv, err)
	}

	name := "t_" + strings.ToLower(rand.Text())
	limit := Timeout(t)
	ctx, cancel := context.WithTimeout(t.Context(), limit)
	defer cancel()
	err = exec(ctx, base.ConnConfig, "CREATE DATABASE "+name)
	if err != nil {
		t.Fatalf("pgtest: create database: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		defer cancel()
		// FORCE ends the server connections PgBouncer still holds to it.
		err := exec(ctx, base.ConnConfig, "DROP DATABASE "+name+" WITH (FORCE)")
		if err != nil {
			t.Logf("pgtest: drop database %s: %v", name, err)
		}
	})

	direct := base.Copy()
	direct.ConnConfig.Database = name
	bouncer.ConnConfig.Database = name
	db := PgBouncerDatabase{Direct: direct, Bouncer: bouncer}
	return db
}
