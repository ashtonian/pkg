//go:build integration

package quarrycrdb_test

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/internal/pgxconn"
	"github.com/ashtonian/pkg/quarry/quarrycrdb/internal/crdbtest"
)

// part is a row of a table whose indexes CockroachDB adds columns to.
type part struct {
	ID     string `json:"id"     db:"id"`
	Region string `json:"region" db:"region"`
	SKU    string `json:"sku"    db:"sku"`
}

// implicitTables creates two tables of parts whose unique indexes
// CockroachDB lists with a column of its own before theirs: a
// hash-sharded index's shard, and the partitioning column of an implicitly
// partitioned table, whose indexes are laid out as a REGIONAL BY ROW
// table's are, without the cluster regions one needs.
func implicitTables(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	for _, stmt := range []string{
		`CREATE TABLE sharded_parts (id STRING PRIMARY KEY USING HASH, region STRING NOT NULL, sku STRING NOT NULL,
			UNIQUE INDEX sharded_parts_sku (sku) USING HASH)`,
		`SET experimental_enable_implicit_column_partitioning = true;
		CREATE TABLE regional_parts (id STRING PRIMARY KEY, region STRING NOT NULL, sku STRING NOT NULL,
			UNIQUE INDEX regional_parts_sku (sku))
			PARTITION ALL BY LIST (region) (PARTITION east VALUES IN ('east'), PARTITION rest VALUES IN (DEFAULT))`,
	} {
		_, err := pool.Exec(crdbtest.Context(t), stmt)
		require.NoError(t, err, stmt)
	}
}

// Check reads a unique index as it was declared, without the columns
// CockroachDB put before its own.
func TestCheck_ReadsAUniqueIndexAsItWasDeclared(t *testing.T) {
	pool := crdbtest.Pool(t)
	implicitTables(t, pool)
	for _, table := range []string{"sharded_parts", "regional_parts"} {
		t.Run(table, func(t *testing.T) {
			provider, _ := crdbtest.ProviderOn(t, pool)
			quarry.MustNew[part](provider, table, quarry.Unique(table+"_sku", "sku"))
			require.NoError(t, provider.Check(crdbtest.Context(t)))

			provider, _ = crdbtest.ProviderOn(t, pool)
			quarry.MustNew[part](provider, table, quarry.Unique(table+"_sku", "region"))
			require.EqualError(t, provider.Check(crdbtest.Context(t)), `quarry: `+table+`: declares Unique("`+table+`_sku", "region"), which table `+table+` does not hold: its unique index `+table+`_sku is over (sku)`)
		})
	}
}

// Check proves a key by a hash-sharded or an implicitly partitioned table's
// primary key and unique indexes as they were declared: CockroachDB holds
// the declared columns unique across its shards and partitions.
func TestCheck_ProvesAKeyCockroachDBAddsColumnsTo(t *testing.T) {
	pool := crdbtest.Pool(t)
	implicitTables(t, pool)
	for _, table := range []string{"sharded_parts", "regional_parts"} {
		for _, key := range []string{"id", "sku"} {
			t.Run(table+" by "+key, func(t *testing.T) {
				provider, _ := crdbtest.ProviderOn(t, pool)
				quarry.MustNew[part](provider, table, quarry.PrimaryKey(key))
				require.NoError(t, provider.Check(crdbtest.Context(t)))
			})
		}
	}
	_, err := pool.Exec(crdbtest.Context(t), `INSERT INTO regional_parts VALUES ('p1', 'east', 's1')`)
	require.NoError(t, err)
	_, err = pool.Exec(crdbtest.Context(t), `INSERT INTO regional_parts VALUES ('p1', 'west', 's2')`)
	require.ErrorContains(t, err, "regional_parts_pkey", "a key is unique across partitions")
}

// The constraints' read names the indexes it found in one pass of
// pg_class. CockroachDB answers a lookup there by an index's oid by walking
// every table, so a lookup per index outlasts the catalog timeout on a
// database of a few hundred tables, however few of them a resource names.
func TestConstraintsRead_LooksUpNoIndexByItsOID(t *testing.T) {
	pool := crdbtest.Pool(t)
	implicitTables(t, pool)
	tables := `ARRAY['sharded_parts', 'regional_parts']`
	statement := strings.NewReplacer("$1", tables, "$2", tables).Replace(pgxconn.CockroachDBConstraints)
	rows, err := pool.Query(crdbtest.Context(t), "EXPLAIN "+statement)
	require.NoError(t, err)
	defer rows.Close()
	var plan strings.Builder
	for rows.Next() {
		var line string
		require.NoError(t, rows.Scan(&line))
		plan.WriteString(line + "\n")
	}
	require.NoError(t, rows.Err())
	require.Contains(t, plan.String(), "pg_index", "the plan of the read")
	assert.NotContains(t, plan.String(), "pg_class_oid_idx")
}
