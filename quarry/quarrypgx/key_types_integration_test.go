//go:build integration

package quarrypgx_test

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

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
	"github.com/ashtonian/pkg/quarry/quarrypgx/internal/pgtest"
)

// The rows of the key type matrix, each keyed by values of one type K: an
// owner's children (a has-many, and a belongs-to back), targets (a
// many-to-many through kt_pairs) and labels (keys alone in kt_labels), and
// grid rows keyed by two columns, with labels of their own
// (kt_grid_labels).
type ktOwner[K comparable] struct {
	ID       K      `json:"id"        db:"id"        quarry:"filter,sort"`
	TenantID string `json:"tenant_id" db:"tenant_id"`
	Labels   []K    `json:"labels"    db:"-"         quarry:"filter,include,patch" relation:"kt_labels,owner_id,label,id,tenant_id"`
}

type ktChild[K comparable] struct {
	ID       K      `json:"id"        db:"id"        quarry:"filter,sort"`
	OwnerID  K      `json:"owner_id"  db:"owner_id"  quarry:"filter"`
	TenantID string `json:"tenant_id" db:"tenant_id"`
}

type ktTarget[K comparable] struct {
	ID       K      `json:"id"        db:"id"        quarry:"filter,sort"`
	TenantID string `json:"tenant_id" db:"tenant_id"`
}

type ktGrid[K comparable] struct {
	A        K      `json:"a"         db:"a"         quarry:"filter,sort"`
	B        K      `json:"b"         db:"b"         quarry:"filter,sort"`
	TenantID string `json:"tenant_id" db:"tenant_id"`
	Qty      int64  `json:"qty"       db:"qty"       quarry:"patch"`
	Labels   []K    `json:"labels"    db:"-"         quarry:"filter,include,patch" relation:"kt_grid_labels,a+b,label,a+b,tenant_id"`
}

func (g ktGrid[K]) changed() string {
	changed := fmt.Sprintf("%v/%v %d", g.A, g.B, g.Qty)
	return changed
}

// ktEnumLabels are the labels of the enum kt_key, in the order it declares
// them: the keys the matrix names (keyTypeMatrix's k), as the enum rows'
// tags list them.
const ktEnumLabels = "k01,k02,k03,k10,k11,k12,k20,k21,k22,k30,k31,k32,k40,k41,k42,k43,k44,k45"

// The rows of the matrix over enum keys: ktOwner's and its kin's, each key
// column declared the database enum kt_key, its labels listed as
// ktEnumLabels lists them, as the catalog check requires of a column the
// database declares an enum.
type ktEnumOwner struct {
	ID       string   `json:"id"        db:"id"        quarry:"filter,sort" storage:"enum" enum:"k01,k02,k03,k10,k11,k12,k20,k21,k22,k30,k31,k32,k40,k41,k42,k43,k44,k45"`
	TenantID string   `json:"tenant_id" db:"tenant_id"`
	Labels   []string `json:"labels"    db:"-"         quarry:"filter,include,patch" relation:"kt_labels,owner_id,label,id,tenant_id" storage:"enum" enum:"k01,k02,k03,k10,k11,k12,k20,k21,k22,k30,k31,k32,k40,k41,k42,k43,k44,k45"`
}

type ktEnumChild struct {
	ID       string `json:"id"        db:"id"        quarry:"filter,sort" storage:"enum" enum:"k01,k02,k03,k10,k11,k12,k20,k21,k22,k30,k31,k32,k40,k41,k42,k43,k44,k45"`
	OwnerID  string `json:"owner_id"  db:"owner_id"  quarry:"filter" storage:"enum" enum:"k01,k02,k03,k10,k11,k12,k20,k21,k22,k30,k31,k32,k40,k41,k42,k43,k44,k45"`
	TenantID string `json:"tenant_id" db:"tenant_id"`
}

type ktEnumTarget struct {
	ID       string `json:"id"        db:"id"        quarry:"filter,sort" storage:"enum" enum:"k01,k02,k03,k10,k11,k12,k20,k21,k22,k30,k31,k32,k40,k41,k42,k43,k44,k45"`
	TenantID string `json:"tenant_id" db:"tenant_id"`
}

type ktEnumGrid struct {
	A        string   `json:"a"         db:"a"         quarry:"filter,sort" storage:"enum" enum:"k01,k02,k03,k10,k11,k12,k20,k21,k22,k30,k31,k32,k40,k41,k42,k43,k44,k45"`
	B        string   `json:"b"         db:"b"         quarry:"filter,sort" storage:"enum" enum:"k01,k02,k03,k10,k11,k12,k20,k21,k22,k30,k31,k32,k40,k41,k42,k43,k44,k45"`
	TenantID string   `json:"tenant_id" db:"tenant_id"`
	Qty      int64    `json:"qty"       db:"qty"       quarry:"patch"`
	Labels   []string `json:"labels"    db:"-"         quarry:"filter,include,patch" relation:"kt_grid_labels,a+b,label,a+b,tenant_id" storage:"enum" enum:"k01,k02,k03,k10,k11,k12,k20,k21,k22,k30,k31,k32,k40,k41,k42,k43,k44,k45"`
}

func (g ktEnumGrid) changed() string {
	changed := fmt.Sprintf("%s/%s %d", g.A, g.B, g.Qty)
	return changed
}

// ktGridRow is a grid row as an update returns it, written "a/b qty".
type ktGridRow interface {
	changed() string
}

// keyType is a key column type of the matrix: the SQL type of the key
// columns, the statements that create it, and the key value of each
// number.
type keyType[K comparable] struct {
	column string
	create []string
	key    func(n int) K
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

// ktResources are the matrix's resources on one provider, of owner rows O,
// child rows C and grid rows G.
type ktResources[O, C, G any] struct {
	owners   *quarry.Resource[O]
	children *quarry.Resource[C]
	grid     *quarry.Resource[G]
}

func newKeyTypeResources[O, C, T, G any](t *testing.T, p *quarry.Provider) ktResources[O, C, G] {
	t.Helper()
	tenant := quarry.TenantColumn("tenant_id")
	owners := quarry.MustDefine[O]("kt_owners", tenant)
	children := quarry.MustDefine[C]("kt_children", tenant)
	targets := quarry.MustDefine[T]("kt_targets", tenant)
	model := quarry.MustModel(
		quarry.Related(owners, "children", quarry.HasMany(children, "owner_id", quarry.Indexed(), quarry.Includable(), quarry.Expandable(), quarry.OnDelete(quarry.Orphan))),
		quarry.Related(owners, "targets", quarry.ManyToMany(targets,
			quarry.Junction{Table: "kt_pairs", Source: []string{"owner_id"}, Target: []string{"target_id"}, Tenant: "tenant_id"},
			quarry.Indexed(), quarry.Includable(), quarry.Writable(), quarry.Expandable())),
		quarry.Related(children, "owner", quarry.BelongsTo(owners, "owner_id", quarry.Expandable(), quarry.Unenforced())),
	)
	bound := quarrytest.BindModel(t, model, p)
	grid := quarry.MustNew[G](p, "kt_grid", tenant, quarry.PrimaryKey("a", "b"))
	resources := ktResources[O, C, G]{owners: quarry.Of(bound, owners), children: quarry.Of(bound, children), grid: grid}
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
	labels := strings.Split(ktEnumLabels, ",")
	quoted := make([]string, len(labels))
	for i, label := range labels {
		quoted[i] = "'" + label + "'"
	}
	t.Run("uuid", func(t *testing.T) { keyTypeMatrix(t, keyType[uuid.UUID]{column: "uuid", key: uuidKey}) })
	t.Run("uuid NOT NULL domain", func(t *testing.T) {
		keyTypeMatrix(t, keyType[uuid.UUID]{column: "kt_id", create: []string{`CREATE DOMAIN kt_id AS uuid NOT NULL`}, key: uuidKey})
	})
	t.Run("enum", func(t *testing.T) {
		enum := keyType[string]{column: "kt_key", create: []string{`CREATE TYPE kt_key AS ENUM (` + strings.Join(quoted, ", ") + `)`},
			key: func(n int) string {
				key := fmt.Sprintf("k%02d", n)
				return key
			}}
		keyTypeMatrixOf[string, ktEnumOwner, ktEnumChild, ktEnumTarget, ktEnumGrid](t, enum)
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

// keyTypeMatrix runs the matrix over keys of kt's type, of the rows
// ktOwner and its kin hold.
func keyTypeMatrix[K comparable](t *testing.T, kt keyType[K]) {
	keyTypeMatrixOf[K, ktOwner[K], ktChild[K], ktTarget[K], ktGrid[K]](t, kt)
}

// keyTypeMatrixOf runs the matrix over keys of kt's type, of owner rows O,
// child rows C, target rows T and grid rows G: ktOwner and its kin, or rows
// declaring their key columns as the database does (ktEnumOwner).
func keyTypeMatrixOf[K comparable, O, C, T any, G ktGridRow](t *testing.T, kt keyType[K]) {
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
	scope := quarry.Scope{Tenant: "t1"}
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
			r := newKeyTypeResources[O, C, T, G](t, provider(t, ctx, pool))

			owners, err := r.owners.List(ctx, listRequest(t, r.owners, "sort=id&include=children,targets,labels&expand=children,targets"), scope)
			require.NoError(t, err)
			assert.Equal(t, map[string]map[string][]string{
				"children": {text(1): {text(10), text(11)}, text(2): {text(12)}},
				"targets":  {text(1): {text(20), text(21)}, text(2): {text(21)}},
				"labels":   {text(1): {text(30)}, text(2): {text(31)}},
			}, owners.Relations)
			assert.Equal(t, []string{text(10), text(11), text(12)}, expandedKeys[C](t, owners, "children"))
			assert.Equal(t, []string{text(20), text(21)}, expandedKeys[T](t, owners, "targets"))

			children, err := r.children.List(ctx, listRequest(t, r.children, "sort=id&expand=owner"), scope)
			require.NoError(t, err)
			assert.Equal(t, []string{text(1), text(2)}, expandedKeys[O](t, children, "owner"))

			change, err := json.Marshal(map[string][]K{"labels": {k(30), k(32)}, "targets": {k(22)}})
			require.NoError(t, err)
			_, err = r.owners.Update(ctx, mergePatch(t, r.owners, string(change)), quarry.ByIDs(k(1)), scope)
			require.NoError(t, err)
			assert.Equal(t, []string{text(30) + " kept", text(32) + " kept"}, pairsOf(t, "kt_labels", "label", k(1)), "the pair table's note takes its default")
			assert.Equal(t, []string{text(22) + " kept"}, pairsOf(t, "kt_pairs", "target_id", k(1)))
			restore, err := json.Marshal(map[string][]K{"labels": {k(30)}, "targets": {k(20), k(21)}})
			require.NoError(t, err)
			_, err = r.owners.Update(ctx, mergePatch(t, r.owners, string(restore)), quarry.ByIDs(k(1)), scope)
			require.NoError(t, err)

			keys := []quarry.Key{{k(40), k(41)}, {k(42), k(43)}}
			want := []string{text(40) + "/" + text(41) + " 7", text(42) + "/" + text(43) + " 7"}
			wantLabels := []string{text(40) + "/" + text(41) + " " + text(44) + " kept", text(40) + "/" + text(43) + " " + text(45) + " kept", text(42) + "/" + text(43) + " " + text(44) + " kept"}
			gridChange, err := json.Marshal(map[string]any{"qty": 7, "labels": []K{k(44)}})
			require.NoError(t, err)
			updated, err := r.grid.Update(ctx, mergePatch(t, r.grid, string(gridChange)), quarry.ByKeys(keys...), scope)
			require.NoError(t, err)
			got := make([]string, len(updated.Changed))
			for i, row := range updated.Changed {
				got[i] = row.changed()
			}
			assert.ElementsMatch(t, want, got)
			rows, err := setup.Query(ctx, `SELECT a::text || '/' || b::text || ' ' || label::text || ' ' || note FROM kt_grid_labels ORDER BY 1`)
			require.NoError(t, err)
			gridLabels, err := pgx.CollectRows(rows, pgx.RowTo[string])
			require.NoError(t, err)
			assert.Equal(t, wantLabels, gridLabels, "pairs of a key of two columns, the note at its default")
			grid, err := r.grid.List(ctx, listRequest(t, r.grid, "sort=a,b&include=labels"), scope)
			require.NoError(t, err)
			gridKey := func(a, b int) string {
				encoded, err := json.Marshal([]string{text(a), text(b)})
				require.NoError(t, err)
				gridKey := string(encoded)
				return gridKey
			}
			assert.Equal(t, map[string]map[string][]string{
				"labels": {gridKey(40, 41): {text(44)}, gridKey(40, 43): {text(45)}, gridKey(42, 43): {text(44)}},
			}, grid.Relations, "owners of a key of two columns")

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
	rows, err := quarry.ExpandedRows[U](page, relation)
	require.NoError(t, err)
	keys := slices.Sorted(maps.Keys(rows))
	return keys
}
