//go:build integration

package quarrypgx_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/quarrypgx"
	"github.com/ashtonian/pkg/quarry/quarrypgx/internal/pgtest"
)

// provenItem is a row of the tables TestCheck_HoldsTheKeyToWhatPostgreSQLVouchesFor
// declares a key of.
type provenItem struct {
	ID string `json:"id" db:"id"`
	At string `json:"at" db:"at"`
}

// notNullNotValid is the first server_version_num whose NOT NULL may be
// added NOT VALID.
const notNullNotValid = 180000

// Check proves a key by PostgreSQL's unique indexes over plain columns that
// PostgreSQL vouches for: an INCLUDE column is none of the key's, an index
// that is not valid holds nothing over the rows stored, and a NOT NULL added
// NOT VALID leaves the NULLs the table holds. A materialized view's columns
// are never NOT NULL, so its unique index proves none.
func TestCheck_HoldsTheKeyToWhatPostgreSQLVouchesFor(t *testing.T) {
	const advice = "; declare a key it holds unique, or UnverifiedKey for a resource that only reads"
	for _, tt := range []struct {
		name string
		// since is the first server_version_num that runs ddl, 0 for any.
		since int
		ddl   string
		// held are the unique indexes the refusal names; "" for a key the
		// check takes.
		held string
	}{
		{name: "an index with an INCLUDE column", ddl: `CREATE TABLE proven (id text NOT NULL, at text); CREATE UNIQUE INDEX proven_id ON proven (id) INCLUDE (at)`},
		{name: "a deferrable constraint", ddl: `CREATE TABLE proven (id text NOT NULL, at text, CONSTRAINT proven_id UNIQUE (id) DEFERRABLE INITIALLY DEFERRED)`},
		{
			name: "an index no partition holds yet",
			ddl: `CREATE TABLE proven (id text NOT NULL, at text) PARTITION BY LIST (id); CREATE TABLE proven_a PARTITION OF proven FOR VALUES IN ('a');
				CREATE UNIQUE INDEX proven_id ON ONLY proven (id)`,
			held: "proven_id (id) (not a valid index)",
		},
		{
			name: "a NOT NULL that is not valid", since: notNullNotValid,
			ddl:  `CREATE TABLE proven (id text CONSTRAINT proven_id UNIQUE, at text); ALTER TABLE proven ADD CONSTRAINT proven_id_held NOT NULL id NOT VALID`,
			held: "proven_id (id) (id may be NULL)",
		},
		{
			name: "a NOT NULL validated since", since: notNullNotValid,
			ddl: `CREATE TABLE proven (id text CONSTRAINT proven_id UNIQUE, at text); ALTER TABLE proven ADD CONSTRAINT proven_id_held NOT NULL id NOT VALID;
				ALTER TABLE proven VALIDATE CONSTRAINT proven_id_held`,
		},
		{
			name: "a materialized view",
			ddl:  `CREATE TABLE proven_rows (id text PRIMARY KEY, at text); CREATE MATERIALIZED VIEW proven AS SELECT * FROM proven_rows; CREATE UNIQUE INDEX proven_id ON proven (id)`,
			held: "proven_id (id) (id may be NULL)",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pool := pgtest.PostgresPool(t)
			ctx := pgtest.Context(t)
			var version int
			require.NoError(t, pool.QueryRow(ctx, `SELECT current_setting('server_version_num')::int`).Scan(&version))
			if version < tt.since {
				t.Skipf("PostgreSQL %d does not run the case's statements", version)
			}
			_, err := pool.Exec(ctx, tt.ddl)
			require.NoError(t, err)
			provider, err := quarrypgx.New(ctx, pool)
			require.NoError(t, err)
			quarry.MustNew[provenItem](provider, "proven")
			err = provider.Check(ctx)
			if tt.held == "" {
				require.NoError(t, err)
				return
			}
			require.EqualError(t, err, `quarry: proven: declares PrimaryKey("id") (the default), which table proven does not hold: no primary key or unique constraint of its holds (id) unique; it holds `+tt.held+advice)
		})
	}
}
