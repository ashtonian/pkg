//go:build integration

package pgtest

import (
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// PgBouncerTransactionDSNEnv and PgBouncerStatementDSNEnv name PgBouncer
// servers in pool_mode transaction and statement, each a DSN pgx reads
// whose database is replaced by the test's. Each pools PostgresDSNEnv's
// server and serves every database on it under its own name (a "*" entry
// in [databases]). A test that asks for one whose variable is unset skips,
// unless RequirePgBouncerEnv is 1. `make quarry-postgres-up` starts both
// beside the PostgreSQL server and prints the exports.
const (
	PgBouncerTransactionDSNEnv = "QUARRY_PGBOUNCER_TRANSACTION_DSN"
	PgBouncerStatementDSNEnv   = "QUARRY_PGBOUNCER_STATEMENT_DSN"
)

// RequirePgBouncerEnv set to 1 makes an unset PgBouncer DSN variable fail
// the test that asks for it instead of skipping it: the CI job that starts
// PgBouncer cannot pass with no statement sent through it.
const RequirePgBouncerEnv = "QUARRY_REQUIRE_PGBOUNCER"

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
	direct := postgresServer.Database(t)
	bouncer.ConnConfig.Database = direct.ConnConfig.Database
	db := PgBouncerDatabase{Direct: direct, Bouncer: bouncer}
	return db
}
