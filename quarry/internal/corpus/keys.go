//go:build integration

package corpus

import (
	"database/sql"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/dbtest"
)

// keyedItem is a row of the tables catalogHoldsTheKey declares a key of.
type keyedItem struct {
	ID   string `json:"id"   db:"id"   quarry:"filter,sort"`
	At   string `json:"at"   db:"at"   quarry:"filter,sort,facet"`
	Name string `json:"name" db:"name" quarry:"filter,patch"`
}

// catalogHoldsTheKey: a SQL provider's check takes a key that holds every
// column of its table's primary key, or of a unique constraint over every
// row whose columns are all NOT NULL, and refuses any other with a
// *DeclarationError naming the key and the unique indexes it found: part of
// a key, a nullable, partial or expression index, no index at all, and a
// view. UnverifiedKey and SkipCatalogCheck judge no key.
func catalogHoldsTheKey(t *testing.T, engine Engine) {
	// named is a unique index of a clause as a refusal names it: SQLite
	// keeps no name of one.
	named := func(b sqlBackend, name, columns string) string {
		if b.engine == SQLite {
			return columns
		}
		described := name + " " + columns
		return described
	}
	tests := []struct {
		name string
		// ddl creates the relation named by %s, and only the kinds of
		// engine that have what it creates.
		ddl  []string
		only []Kind
		opts []quarry.ResourceOption
		// want are the unique indexes a refusal names, by engine; nil for
		// a key the check takes.
		want func(b sqlBackend, table string) string
	}{
		{name: "primary", ddl: []string{"CREATE TABLE %s (id TEXT PRIMARY KEY, at TEXT NOT NULL, name TEXT)"}},
		{
			name: "primary_wide", ddl: []string{"CREATE TABLE %s (id TEXT, at TEXT, name TEXT, PRIMARY KEY (at, id))"},
			opts: []quarry.ResourceOption{quarry.PrimaryKey("id", "at")},
		},
		{
			name: "superset", ddl: []string{"CREATE TABLE %s (id TEXT PRIMARY KEY, at TEXT NOT NULL, name TEXT)"},
			opts: []quarry.ResourceOption{quarry.PrimaryKey("at", "id")},
		},
		{name: "constraint", ddl: []string{"CREATE TABLE %s (id TEXT NOT NULL UNIQUE, at TEXT NOT NULL, name TEXT)"}},
		{name: "index", ddl: []string{"CREATE TABLE %s (id TEXT NOT NULL, at TEXT NOT NULL, name TEXT)", "CREATE UNIQUE INDEX %s_id ON %s (id)"}},
		{name: "rowid", only: []Kind{SQLite}, ddl: []string{"CREATE TABLE %s (id INTEGER PRIMARY KEY, at TEXT NOT NULL, name TEXT)"}},
		{name: "without_rowid", only: []Kind{SQLite}, ddl: []string{"CREATE TABLE %s (ID TEXT PRIMARY KEY, at TEXT NOT NULL, name TEXT) WITHOUT ROWID"}},
		{
			name: "partitioned", only: []Kind{Postgres},
			ddl:  []string{"CREATE TABLE %s (id TEXT, at TEXT, name TEXT, PRIMARY KEY (id, at)) PARTITION BY LIST (at)"},
			opts: []quarry.ResourceOption{quarry.PrimaryKey("id", "at")},
		},
		{
			name: "partitioned_part", only: []Kind{Postgres},
			ddl: []string{"CREATE TABLE %s (id TEXT, at TEXT, name TEXT, PRIMARY KEY (id, at)) PARTITION BY LIST (at)"},
			want: func(_ sqlBackend, table string) string {
				held := table + "_pkey (id, at), the key"
				return held
			},
		},
		{
			name: "partitioned_part", only: []Kind{Cockroach},
			ddl: []string{"CREATE TABLE %s (id TEXT, at TEXT, name TEXT, PRIMARY KEY (at, id)) PARTITION BY LIST (at) (PARTITION old VALUES IN ('a'), PARTITION rest VALUES IN (DEFAULT))"},
			want: func(_ sqlBackend, table string) string {
				held := table + "_pkey (at, id), the key"
				return held
			},
		},
		{
			name: "part", ddl: []string{"CREATE TABLE %s (id TEXT, at TEXT, name TEXT, PRIMARY KEY (id, at))"},
			want: func(b sqlBackend, table string) string {
				held := named(b, table+"_pkey", "(id, at)") + ", the key"
				return held
			},
		},
		{
			name: "nullable", ddl: []string{"CREATE TABLE %s (at TEXT PRIMARY KEY, id TEXT, name TEXT)", "CREATE UNIQUE INDEX %s_id ON %s (id)"},
			want: func(b sqlBackend, table string) string {
				key := named(b, table+"_pkey", "(at)") + ", the key"
				held := table + "_id (id) (id may be NULL), " + key
				return held
			},
		},
		{
			name: "partial", ddl: []string{
				"CREATE TABLE %s (at TEXT PRIMARY KEY, id TEXT NOT NULL, name TEXT)",
				"CREATE UNIQUE INDEX %s_id ON %s (id) WHERE name IS NULL", "CREATE UNIQUE INDEX %s_named ON %s (id) WHERE name <> 'x'",
			},
			want: func(b sqlBackend, table string) string {
				key := named(b, table+"_pkey", "(at)") + ", the key"
				partial := table + "_id (id) where name IS NULL"
				held := partial + ", " + key
				if b.engine == SQLite {
					// SQLite's partial indexes are read after the others.
					held = key + ", " + partial
				}
				return held
			},
		},
		{
			name: "expression", ddl: []string{"CREATE TABLE %s (at TEXT PRIMARY KEY, id TEXT NOT NULL, name TEXT)", "CREATE UNIQUE INDEX %s_id ON %s (lower(id))"},
			want: func(b sqlBackend, table string) string {
				held := named(b, table+"_pkey", "(at)") + ", the key"
				return held
			},
		},
		{
			name: "none", ddl: []string{"CREATE TABLE %s (id TEXT NOT NULL, at TEXT NOT NULL, name TEXT)"},
			want: func(b sqlBackend, table string) string {
				if b.engine == Cockroach {
					// CockroachDB keys a table declared without a key by
					// a hidden column of its own.
					held := table + "_pkey (rowid), the key"
					return held
				}
				return ""
			},
		},
		{
			name: "view", ddl: []string{"CREATE TABLE %s_rows (id TEXT PRIMARY KEY, at TEXT NOT NULL, name TEXT)", "CREATE VIEW %s AS SELECT id, at, name FROM %s_rows"},
			want: func(sqlBackend, string) string { return "" },
		},
	}
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		for _, tt := range tests {
			runs := sqlCase{only: tt.only}
			if !runs.runsOn(b.engine) {
				continue
			}
			t.Run(tt.name, func(t *testing.T) {
				table := "ck_" + tt.name
				checked := func(b sqlBackend, opts ...quarry.ResourceOption) error {
					p, db := b.open(t)
					createKeyed(t, db, table, tt.ddl)
					declared := make([]quarry.Option, 0, len(tt.opts)+len(opts))
					for _, opt := range append(append([]quarry.ResourceOption{}, tt.opts...), opts...) {
						declared = append(declared, opt)
					}
					quarry.MustNew[keyedItem](p, table, declared...)
					err := p.Check(t.Context())
					return err
				}
				err := checked(b)
				if tt.want == nil {
					require.NoError(t, err)
					return
				}
				database := "no primary key or unique constraint of its holds (id) unique"
				held := tt.want(b, table)
				if held != "" {
					database += "; it holds " + held
				}
				database += "; declare a key it holds unique, or UnverifiedKey for a resource that only reads"
				refusal := &quarry.DeclarationError{Resource: table, Table: table, Declared: `PrimaryKey("id") (the default)`, Database: database}
				require.EqualError(t, err, refusal.Error())

				require.NoError(t, checked(b, quarry.UnverifiedKey()))
				require.NoError(t, checked(b.with(skipCatalogCheck())), "SkipCatalogCheck judges no constraint")
			})
		}
	})
}

// createKeyed runs the statements ddl, each %s the relation's name.
func createKeyed(t *testing.T, db *sql.DB, table string, ddl []string) {
	t.Helper()
	for _, stmt := range ddl {
		dbtest.Exec(t, db, strings.ReplaceAll(stmt, "%s", table))
	}
}

// unverifiedKeyOnlyReads: a resource declared UnverifiedKey lists, counts,
// facets and gets a view's rows, and refuses every write with
// ErrKeyUnverified before any statement reaches the database.
func unverifiedKeyOnlyReads(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		recorder := &stageRecorder{}
		p, db := b.with(observing(recorder)).open(t)
		createKeyed(t, db, "uk_items", []string{
			"CREATE TABLE %s_rows (id TEXT PRIMARY KEY, at TEXT NOT NULL, name TEXT)",
			"INSERT INTO %s_rows VALUES ('a', 'x', 'one'), ('b', 'x', 'two'), ('c', 'y', 'three')",
			"CREATE VIEW %s AS SELECT id, at, name FROM %s_rows",
		})
		items := quarry.MustNew[keyedItem](p, "uk_items", quarry.UnverifiedKey())
		require.NoError(t, p.Check(t.Context()))

		list, err := items.ParseList(url.Values{"at": {"x"}, filter.ParamIncludeTotal: {"exact"}})
		require.NoError(t, err)
		page, err := items.List(t.Context(), list, quarry.Scope{})
		require.NoError(t, err)
		require.NotNil(t, page.PageInfo.TotalCount)
		assert.EqualValues(t, 2, *page.PageInfo.TotalCount)
		assert.Equal(t, []keyedItem{{ID: "a", At: "x", Name: "one"}, {ID: "b", At: "x", Name: "two"}}, page.Items)
		faceted, err := items.ParseFacets(url.Values{filter.ParamFacets: {"at"}})
		require.NoError(t, err)
		facets, err := items.Facets(t.Context(), faceted, quarry.Scope{})
		require.NoError(t, err)
		assert.Len(t, facets, 1)
		row, err := items.Get(t.Context(), nil, quarry.Key{"c"}, quarry.Scope{})
		require.NoError(t, err)
		assert.Equal(t, "three", row.Item.Name)

		patched, err := items.ParseMergePatch([]byte(`{"name":"changed"}`))
		require.NoError(t, err)
		created, err := items.ServerCreate(keyedItem{ID: "d", At: "y", Name: "four"})
		require.NoError(t, err)
		replaced, err := items.ServerReplace(keyedItem{ID: "a", At: "x", Name: "changed"})
		require.NoError(t, err)
		recorder.take(t)
		byA := quarry.ByID("a")
		for name, write := range map[string]func() error{
			"create": func() error {
				_, err := items.Create(t.Context(), []*quarry.CreateRequest{created}, quarry.Scope{})
				return err
			},
			"upsert": func() error {
				_, err := items.Create(t.Context(), []*quarry.CreateRequest{created}, quarry.Scope{}, quarry.OnConflict(quarry.KeyConflict, quarry.SkipExisting()))
				return err
			},
			"update": func() error {
				_, err := items.Update(t.Context(), patched, byA, quarry.Scope{})
				return err
			},
			"update batch": func() error {
				_, err := items.UpdateBatch(t.Context(), []quarry.RowUpdate{{Key: quarry.Key{"a"}, Patch: patched}}, quarry.Scope{})
				return err
			},
			"replace": func() error {
				_, err := items.Replace(t.Context(), replaced, quarry.Key{"a"}, quarry.Scope{})
				return err
			},
			"delete": func() error {
				_, err := items.Delete(t.Context(), byA, quarry.Scope{})
				return err
			},
			"built create": func() error {
				_, err := items.BuildCreate(t.Context(), []*quarry.CreateRequest{created}, quarry.Scope{})
				return err
			},
			"built update": func() error {
				_, err := items.BuildUpdate(patched, byA, quarry.Scope{})
				return err
			},
			"built delete": func() error {
				_, err := items.BuildDelete(byA, quarry.Scope{})
				return err
			},
		} {
			require.ErrorIs(t, write(), quarry.ErrKeyUnverified, name)
		}
		assert.Empty(t, recorder.take(t), "a refused write sends nothing")
	})
}

// getRefusesARepeatedKey: a get whose scope reaches two rows of a key is
// ErrKeyRepeated, naming the resource and the key, wherever the second row
// falls among the rows of the keys it names, and never one of them; a
// scope that reaches one of the rows reads it. It holds for a resource
// declared UnverifiedKey and for one on a provider that checks no key.
func getRefusesARepeatedKey(t *testing.T, engine Engine) {
	tests := []struct {
		name, table string
		backend     []sqlBackendOption
		opts        []quarry.Option
		// batch is the error of a get of a and b, whose second row of b
		// is one past the keys.
		batch string
	}{
		{"an unverified key", "rk_items", nil, []quarry.Option{quarry.UnverifiedKey()}, "key b"},
		{"a key no check read", "rk_items_rows", []sqlBackendOption{skipCatalogCheck()}, nil, "one of 2 keys"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runOn(t, engine, func(t *testing.T, b sqlBackend) {
				p, db := b.open(t)
				createKeyed(t, db, "rk_items", []string{
					"CREATE TABLE %s_rows (id TEXT NOT NULL, at TEXT NOT NULL, name TEXT, PRIMARY KEY (id, at))",
					"INSERT INTO %s_rows VALUES ('a', 'x', 'one'), ('b', 'x', 'two'), ('b', 'y', 'three'), ('c', 'y', 'four')",
					"CREATE VIEW %s AS SELECT id, at, name FROM %s_rows",
				})
				items := quarry.MustNew[keyedItem](p, tt.table, append(tt.opts, quarry.PageSize(2, 2))...)
				refusal := func(keys string) string {
					text := "quarry: " + tt.table + ": " + keys + ": more than one row has the key"
					return text
				}
				_, err := items.Get(t.Context(), nil, quarry.Key{"b"}, quarry.Scope{})
				require.ErrorIs(t, err, quarry.ErrKeyRepeated)
				require.EqualError(t, err, refusal("key b"))
				masked, err := items.ParseGet(url.Values{filter.ParamFields: {"name"}})
				require.NoError(t, err)
				_, err = items.GetPartial(t.Context(), masked, quarry.Key{"b"}, quarry.Scope{})
				require.EqualError(t, err, refusal("key b"))
				found, err := items.Exists(t.Context(), quarry.Key{"b"}, quarry.Scope{})
				require.NoError(t, err)
				assert.True(t, found)

				_, err = items.GetMany(t.Context(), nil, []quarry.Key{{"b"}, {"missing"}}, quarry.Scope{})
				require.EqualError(t, err, refusal("key b"))
				_, err = items.GetMany(t.Context(), nil, []quarry.Key{{"a"}, {"b"}}, quarry.Scope{})
				require.EqualError(t, err, refusal(tt.batch))
				many, err := items.GetMany(t.Context(), nil, []quarry.Key{{"c"}, {"a"}}, quarry.Scope{})
				require.NoError(t, err)
				assert.Equal(t, []keyedItem{{ID: "c", At: "y", Name: "four"}, {ID: "a", At: "x", Name: "one"}}, many.Found)

				within := quarry.MustNew[keyedItem](p, tt.table, append(tt.opts, quarry.TenantColumn("at"))...)
				row, err := within.Get(t.Context(), nil, quarry.Key{"b"}, quarry.Scope{Tenant: "y"})
				require.NoError(t, err)
				assert.Equal(t, "three", row.Item.Name)
			}, tt.backend...)
		})
	}
}
