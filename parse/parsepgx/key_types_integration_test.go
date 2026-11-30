//go:build integration

package parsepgx_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/parse"
	"github.com/ashtonian/pkg/parse/filter"
	"github.com/ashtonian/pkg/parse/parsepgx/internal/pgtest"
)

// The rows of the key type matrix, each keyed by values of one type K: an
// owner's children (a has-many, and a belongs-to back), targets (a
// many-to-many through kt_pairs) and labels (keys alone in kt_labels), and
// grid rows keyed by two columns, with labels of their own
// (kt_grid_labels).
type ktOwner[K comparable] struct {
	ID       K      `json:"id"        db:"id"        parse:"filter,sort"`
	TenantID string `json:"tenant_id" db:"tenant_id"`
	Labels   []K    `json:"labels"    db:"-"         parse:"filter,include,patch" relation:"kt_labels,owner_id,label,id,tenant_id"`
}

type ktChild[K comparable] struct {
	ID       K      `json:"id"        db:"id"        parse:"filter,sort"`
	OwnerID  K      `json:"owner_id"  db:"owner_id"  parse:"filter"`
	TenantID string `json:"tenant_id" db:"tenant_id"`
}

type ktTarget[K comparable] struct {
	ID       K      `json:"id"        db:"id"        parse:"filter,sort"`
	TenantID string `json:"tenant_id" db:"tenant_id"`
}

type ktGrid[K comparable] struct {
	A        K      `json:"a"         db:"a"         parse:"filter,sort"`
	B        K      `json:"b"         db:"b"         parse:"filter,sort"`
	TenantID string `json:"tenant_id" db:"tenant_id"`
	Qty      int64  `json:"qty"       db:"qty"       parse:"patch"`
	Labels   []K    `json:"labels"    db:"-"         parse:"filter,include,patch" relation:"kt_grid_labels,a+b,label,a+b,tenant_id"`
}

// keyType is a key column type of the matrix: the SQL type of the key
// columns, the statements that create it, and the key value of each
// number. An unordered type is one COLLATE refuses, an enum: parse orders
// a string key by code point wherever it orders one (a list's page, an
// include's owners and targets, the rows an update locks), so only the
// statements that order no key run over it.
type keyType[K comparable] struct {
	column    string
	unordered bool
	create    []string
	key       func(n int) K
}

// tables are the matrix's tables. Each pair table holds a NOT NULL domain
// column its pairs leave to its default, and every tenant column is a NOT
// NULL domain.
func (kt keyType[K]) tables() []string {
	key := kt.column
	tables := []string{
		`CREATE DOMAIN kt_tenant AS text NOT NULL`,
		`CREATE DOMAIN kt_note AS text NOT NULL`,
		`CREATE TABLE kt_owners (id ` + key + ` PRIMARY KEY, tenant_id kt_tenant)`,
		`CREATE TABLE kt_children (id ` + key + ` PRIMARY KEY, owner_id ` + key + ` NOT NULL, tenant_id kt_tenant)`,
		`CREATE INDEX ON kt_children (owner_id, id)`,
		`CREATE TABLE kt_targets (id ` + key + ` PRIMARY KEY, tenant_id kt_tenant)`,
		`CREATE TABLE kt_pairs (owner_id ` + key + `, target_id ` + key + `, tenant_id kt_tenant, note kt_note DEFAULT 'kept',
			PRIMARY KEY (owner_id, target_id))`,
		`CREATE TABLE kt_labels (owner_id ` + key + `, label ` + key + `, tenant_id kt_tenant, note kt_note DEFAULT 'kept',
			PRIMARY KEY (owner_id, label))`,
		`CREATE TABLE kt_grid (a ` + key + `, b ` + key + `, tenant_id kt_tenant, qty bigint NOT NULL, PRIMARY KEY (a, b))`,
		`CREATE TABLE kt_grid_labels (a ` + key + `, b ` + key + `, label ` + key + `, tenant_id kt_tenant, note kt_note DEFAULT 'kept',
			PRIMARY KEY (a, b, label))`,
	}
	return tables
}

// ktResources are the matrix's resources on one provider.
type ktResources[K comparable] struct {
	owners   *parse.Resource[ktOwner[K]]
	children *parse.Resource[ktChild[K]]
	grid     *parse.Resource[ktGrid[K]]
}

func newKeyTypeResources[K comparable](p *parse.Provider) ktResources[K] {
	tenant := parse.TenantColumn("tenant_id")
	owners := parse.MustResource[ktOwner[K]](p, "kt_owners", tenant)
	children := parse.MustResource[ktChild[K]](p, "kt_children", tenant)
	targets := parse.MustResource[ktTarget[K]](p, "kt_targets", tenant)
	grid := parse.MustResource[ktGrid[K]](p, "kt_grid", tenant, parse.PrimaryKey("a", "b"))
	owners.MustRelate("children", parse.HasMany(children, "owner_id", parse.Indexed(), parse.Includable(), parse.Expandable()))
	owners.MustRelate("targets", parse.ManyToMany(targets,
		parse.Junction{Table: "kt_pairs", Source: []string{"owner_id"}, Target: []string{"target_id"}, Tenant: "tenant_id"},
		parse.Indexed(), parse.Includable(), parse.Writable(), parse.Expandable()))
	children.MustRelate("owner", parse.BelongsTo(owners, "owner_id", parse.Expandable()))
	resources := ktResources[K]{owners: owners, children: children, grid: grid}
	return resources
}

// statementLog holds every statement a pool's connections send, with its
// arguments (pgx.QueryTracer, pgx.BatchTracer).
type statementLog struct {
	mu         sync.Mutex
	statements []loggedStatement
}

type loggedStatement struct {
	sql  string
	args []any
}

func (l *statementLog) add(query string, args []any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.statements = append(l.statements, loggedStatement{sql: query, args: slices.Clone(args)})
}

func (l *statementLog) taken() []loggedStatement {
	l.mu.Lock()
	defer l.mu.Unlock()
	taken := slices.Clone(l.statements)
	return taken
}

func (l *statementLog) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	l.add(data.SQL, data.Args)
	return ctx
}

func (*statementLog) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (*statementLog) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (l *statementLog) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	l.add(data.SQL, data.Args)
}

func (*statementLog) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// replay runs statements again on db in one transaction it rolls back; a
// transaction's own control statements are skipped.
func replay(t *testing.T, ctx context.Context, db *sql.DB, statements []loggedStatement) {
	t.Helper()
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	ran := 0
	for _, s := range statements {
		verb, _, _ := strings.Cut(strings.TrimSpace(s.sql), " ")
		lower := strings.ToLower(verb)
		switch lower {
		case "begin", "commit", "rollback", "savepoint", "release":
			continue
		}
		_, err := tx.ExecContext(ctx, s.sql, s.args...)
		require.NoError(t, err, s.sql)
		ran++
	}
	assert.NotZero(t, ran, "statements replayed")
}

// The key parameters of every relation statement take their columns' own
// types, which pgx may hold no codec for (an enum's, a domain's,
// citext's): over keys of each type, in every execution mode, each
// relation kind includes and expands, a list expands a belongs-to, a
// patch writes pairs with and without a target table, and an update
// targets keys of two columns and writes their pairs, which a list
// includes. Every statement the provider sent runs again through
// database/sql (pgx's stdlib) in the same mode.
func TestKeyTypes_EveryExecMode(t *testing.T) {
	uuidKey := func(n int) uuid.UUID {
		uuidKey := uuid.MustParse(fmt.Sprintf("00000000-0000-0000-0000-%012d", n))
		return uuidKey
	}
	enumLabels := make([]string, 50)
	for i := range enumLabels {
		enumLabels[i] = fmt.Sprintf("'k%02d'", i)
	}
	t.Run("uuid", func(t *testing.T) { keyTypeMatrix(t, keyType[uuid.UUID]{column: "uuid", key: uuidKey}) })
	t.Run("uuid NOT NULL domain", func(t *testing.T) {
		keyTypeMatrix(t, keyType[uuid.UUID]{column: "kt_id", create: []string{`CREATE DOMAIN kt_id AS uuid NOT NULL`}, key: uuidKey})
	})
	t.Run("enum", func(t *testing.T) {
		keyTypeMatrix(t, keyType[string]{column: "kt_key", unordered: true, create: []string{`CREATE TYPE kt_key AS ENUM (` + strings.Join(enumLabels, ", ") + `)`},
			key: func(n int) string {
				key := fmt.Sprintf("k%02d", n)
				return key
			}})
	})
	t.Run("citext", func(t *testing.T) {
		keyTypeMatrix(t, keyType[string]{column: "citext", create: []string{`CREATE EXTENSION IF NOT EXISTS citext SCHEMA public`},
			key: func(n int) string {
				key := fmt.Sprintf("Key-%02d", n)
				return key
			}})
	})
	t.Run("varchar", func(t *testing.T) {
		keyTypeMatrix(t, keyType[string]{column: "varchar(40)", key: func(n int) string {
			key := fmt.Sprintf("v%02d", n)
			return key
		}})
	})
	t.Run("int2", func(t *testing.T) {
		keyTypeMatrix(t, keyType[int16]{column: "int2", key: func(n int) int16 {
			key := int16(n)
			return key
		}})
	})
}

func keyTypeMatrix[K comparable](t *testing.T, kt keyType[K]) {
	ctx := testContext(t)
	config := pgtest.PostgresPoolConfig(t)
	setup := openPool(t, ctx, config, pgx.QueryExecModeCacheStatement)
	k := kt.key
	text := func(n int) string {
		text := fmt.Sprint(k(n))
		return text
	}
	seed := []struct {
		sql  string
		rows [][]any
	}{
		{`INSERT INTO kt_owners VALUES ($1, 't1')`, [][]any{{k(1)}, {k(2)}, {k(3)}}},
		{`INSERT INTO kt_children VALUES ($1, $2, 't1')`, [][]any{{k(10), k(1)}, {k(11), k(1)}, {k(12), k(2)}}},
		{`INSERT INTO kt_targets VALUES ($1, 't1')`, [][]any{{k(20)}, {k(21)}, {k(22)}}},
		{`INSERT INTO kt_pairs (owner_id, target_id, tenant_id) VALUES ($1, $2, 't1')`, [][]any{{k(1), k(20)}, {k(1), k(21)}, {k(2), k(21)}}},
		{`INSERT INTO kt_labels (owner_id, label, tenant_id) VALUES ($1, $2, 't1')`, [][]any{{k(1), k(30)}, {k(2), k(31)}}},
		{`INSERT INTO kt_grid VALUES ($1, $2, 't1', 0)`, [][]any{{k(40), k(41)}, {k(42), k(43)}, {k(40), k(43)}}},
		{`INSERT INTO kt_grid_labels (a, b, label, tenant_id) VALUES ($1, $2, $3, 't1')`, [][]any{{k(40), k(41), k(45)}, {k(40), k(43), k(45)}}},
	}
	for _, stmt := range append(slices.Clone(kt.create), kt.tables()...) {
		_, err := setup.Exec(ctx, stmt)
		require.NoError(t, err, stmt)
	}
	for _, s := range seed {
		for _, row := range s.rows {
			_, err := setup.Exec(ctx, s.sql, row...)
			require.NoError(t, err, s.sql)
		}
	}
	scope := parse.Scope{Tenant: "t1"}
	pairsOf := func(t *testing.T, table, column string, owner K) []string {
		t.Helper()
		rows, err := setup.Query(ctx, `SELECT `+column+`::text || ' ' || note FROM `+table+` WHERE owner_id = $1 ORDER BY 1`, owner)
		require.NoError(t, err)
		out, err := pgx.CollectRows(rows, pgx.RowTo[string])
		require.NoError(t, err)
		return out
	}

	for name, mode := range execModes() {
		t.Run(name, func(t *testing.T) {
			var log statementLog
			pool := openPool(t, ctx, config, mode, func(cfg *pgxpool.Config) { cfg.ConnConfig.Tracer = &log })
			r := newKeyTypeResources[K](provider(t, ctx, pool))

			if !kt.unordered {
				owners, err := r.owners.List(ctx, listRequest(t, r.owners, "sort=id&include=children,targets,labels&expand=children,targets"), scope)
				require.NoError(t, err)
				assert.Equal(t, map[string]map[string][]string{
					"children": {text(1): {text(10), text(11)}, text(2): {text(12)}},
					"targets":  {text(1): {text(20), text(21)}, text(2): {text(21)}},
					"labels":   {text(1): {text(30)}, text(2): {text(31)}},
				}, owners.Relations)
				assert.Equal(t, []string{text(10), text(11), text(12)}, expandedKeys[ktChild[K]](t, owners, "children"))
				assert.Equal(t, []string{text(20), text(21)}, expandedKeys[ktTarget[K]](t, owners, "targets"))

				children, err := r.children.List(ctx, listRequest(t, r.children, "sort=id&expand=owner"), scope)
				require.NoError(t, err)
				assert.Equal(t, []string{text(1), text(2)}, expandedKeys[ktOwner[K]](t, children, "owner"))
			}

			change, err := json.Marshal(map[string][]K{"labels": {k(30), k(32)}, "targets": {k(22)}})
			require.NoError(t, err)
			_, err = r.owners.Update(ctx, mergePatch(t, r.owners, string(change)), parse.ByIDs(k(1)), scope)
			require.NoError(t, err)
			assert.Equal(t, []string{text(30) + " kept", text(32) + " kept"}, pairsOf(t, "kt_labels", "label", k(1)), "the pair table's note takes its default")
			assert.Equal(t, []string{text(22) + " kept"}, pairsOf(t, "kt_pairs", "target_id", k(1)))
			restore, err := json.Marshal(map[string][]K{"labels": {k(30)}, "targets": {k(20), k(21)}})
			require.NoError(t, err)
			_, err = r.owners.Update(ctx, mergePatch(t, r.owners, string(restore)), parse.ByIDs(k(1)), scope)
			require.NoError(t, err)

			keys := []parse.Key{{k(40), k(41)}, {k(42), k(43)}}
			want := []string{text(40) + "/" + text(41) + " 7", text(42) + "/" + text(43) + " 7"}
			wantLabels := []string{text(40) + "/" + text(41) + " " + text(44) + " kept", text(40) + "/" + text(43) + " " + text(45) + " kept", text(42) + "/" + text(43) + " " + text(44) + " kept"}
			if kt.unordered {
				// Several keys' rows are locked in key order.
				keys, want = keys[:1], want[:1]
				wantLabels = wantLabels[:2]
			}
			gridChange, err := json.Marshal(map[string]any{"qty": 7, "labels": []K{k(44)}})
			require.NoError(t, err)
			updated, err := r.grid.Update(ctx, mergePatch(t, r.grid, string(gridChange)), parse.ByKeys(keys...), scope)
			require.NoError(t, err)
			got := make([]string, len(updated.Changed))
			for i, row := range updated.Changed {
				got[i] = fmt.Sprintf("%v/%v %d", row.A, row.B, row.Qty)
			}
			assert.ElementsMatch(t, want, got)
			rows, err := setup.Query(ctx, `SELECT a::text || '/' || b::text || ' ' || label::text || ' ' || note FROM kt_grid_labels ORDER BY 1`)
			require.NoError(t, err)
			gridLabels, err := pgx.CollectRows(rows, pgx.RowTo[string])
			require.NoError(t, err)
			assert.Equal(t, wantLabels, gridLabels, "pairs of a key of two columns, the note at its default")
			if !kt.unordered {
				grid, err := r.grid.List(ctx, listRequest(t, r.grid, "sort=a,b&include=labels"), scope)
				require.NoError(t, err)
				gridKey := func(a, b int) string {
					text, err := json.Marshal([]string{text(a), text(b)})
					require.NoError(t, err)
					gridKey := string(text)
					return gridKey
				}
				assert.Equal(t, map[string]map[string][]string{
					"labels": {gridKey(40, 41): {text(44)}, gridKey(40, 43): {text(45)}, gridKey(42, 43): {text(44)}},
				}, grid.Relations, "owners of a key of two columns")
			}

			replayed := openPool(t, ctx, config, mode)
			db := stdlib.OpenDBFromPool(replayed)
			t.Cleanup(func() { _ = db.Close() })
			replay(t, ctx, db, log.taken())
		})
	}
}

// expandedKeys are the keys of the rows page expands for relation, in
// code-point order.
func expandedKeys[U, T any](t *testing.T, page *filter.Page[T], relation string) []string {
	t.Helper()
	rows, err := parse.ExpandedRows[U](page, relation)
	require.NoError(t, err)
	keys := slices.Sorted(maps.Keys(rows))
	return keys
}
