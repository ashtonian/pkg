//go:build integration

package quarrycrdb_test

import (
	"crypto/rand"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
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

// regionalDatabase is a pool on a database of its own in the server's
// region, where a table may be REGIONAL BY ROW.
func regionalDatabase(t *testing.T) *pgxpool.Pool {
	t.Helper()
	config := crdbtest.PoolConfig(t)
	name := "regional_" + strings.ToLower(rand.Text())
	server, err := pgx.ConnectConfig(crdbtest.Context(t), config.ConnConfig.Copy())
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := server.Exec(crdbtest.Context(t), "DROP DATABASE IF EXISTS "+name+" CASCADE")
		assert.NoError(t, err)
		assert.NoError(t, server.Close(crdbtest.Context(t)))
	})
	var region string
	err = server.QueryRow(crdbtest.Context(t), "SELECT gateway_region()").Scan(&region)
	require.NoError(t, err, "the test node declares a region (tools/db-up.sh)")
	_, err = server.Exec(crdbtest.Context(t), "CREATE DATABASE "+name+" PRIMARY REGION "+pgx.Identifier{region}.Sanitize())
	require.NoError(t, err)
	config.ConnConfig.Database = name
	delete(config.ConnConfig.RuntimeParams, "search_path")
	pool, err := pgxpool.NewWithConfig(crdbtest.Context(t), config)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool
}

// A REGIONAL BY ROW table's key is unique across regions where CockroachDB
// put the region before it, and only within one where the table declares
// the region in the key itself: two regions then hold the same id.
func TestCheck_ProvesAKeyAcrossRegionsOnlyWhereCockroachDBHoldsIt(t *testing.T) {
	pool := regionalDatabase(t)
	for _, tt := range []struct {
		table, ddl string
		// held is the key the refusal of PrimaryKey("id") names, "" for a
		// table whose key is id.
		held string
	}{
		{table: "implicit_parts", ddl: `(id STRING PRIMARY KEY, sku STRING NOT NULL) LOCALITY REGIONAL BY ROW`},
		{table: "named_region_parts", ddl: `(id STRING PRIMARY KEY, region crdb_internal_region NOT NULL, sku STRING NOT NULL) LOCALITY REGIONAL BY ROW AS region`},
		{
			table: "region_key_parts", held: "region, id",
			ddl: `(id STRING NOT NULL, region crdb_internal_region NOT NULL, sku STRING NOT NULL,
				CONSTRAINT region_key_parts_pkey PRIMARY KEY (region, id)) LOCALITY REGIONAL BY ROW AS region`,
		},
		{
			table: "shard_key_parts", held: "shard, id",
			ddl: `(id STRING NOT NULL, shard INT NOT NULL, sku STRING NOT NULL, CONSTRAINT shard_key_parts_pkey PRIMARY KEY (shard, id))`,
		},
	} {
		t.Run(tt.table, func(t *testing.T) {
			_, err := pool.Exec(crdbtest.Context(t), "CREATE TABLE "+tt.table+" "+tt.ddl)
			require.NoError(t, err)
			provider, _ := crdbtest.ProviderOn(t, pool)
			quarry.MustNew[regionalPart](provider, tt.table)
			err = provider.Check(crdbtest.Context(t))
			if tt.held == "" {
				require.NoError(t, err)
				return
			}
			require.EqualError(t, err, `quarry: `+tt.table+`: declares PrimaryKey("id") (the default), which table `+tt.table+
				` does not hold: no primary key or unique constraint of its holds (id) unique; it holds `+tt.table+`_pkey (`+tt.held+
				`), the key; declare a key it holds unique, or UnverifiedKey for a resource that only reads`)
		})
	}
}

// regionalPart is a row of a REGIONAL BY ROW table, its region unread.
type regionalPart struct {
	ID  string `json:"id"  db:"id"`
	SKU string `json:"sku" db:"sku"`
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
