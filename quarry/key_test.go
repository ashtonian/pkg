//go:build unit

package quarry_test

import (
	"testing"
	"time"
	"uuid"

	googleuuid "github.com/google/uuid"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
)

// keyTextRow has a column of each scalar type a key's text is read as.
type keyTextRow struct {
	S   string          `json:"s"   db:"s"`
	I8  int8            `json:"i8"  db:"i8"`
	I64 int64           `json:"i64" db:"i64"`
	U16 uint16          `json:"u16" db:"u16"`
	U64 uint64          `json:"u64" db:"u64"`
	F32 float32         `json:"f32" db:"f32"`
	F64 float64         `json:"f64" db:"f64"`
	B   bool            `json:"b"   db:"b"`
	U   uuid.UUID       `json:"u"   db:"u"`
	TS  time.Time       `json:"ts"  db:"ts"`
	D   core.Date       `json:"d"   db:"d"`
	Dec decimal.Decimal `json:"dec" db:"dec"`
	Qty int             `json:"qty" db:"qty" quarry:"patch"`
}

// ParseKey reads each column's text by the column's type and normalizes the
// key as ByKey does. A text its column cannot hold, U+0000 and invalid UTF-8
// included, and an integer beyond the int64 every provider stores, is the
// request's ErrNoSuchKey naming the column; another number of texts than
// columns is the caller's ErrKeyInvalid.
func TestResource_ParseKey(t *testing.T) {
	tests := []struct {
		name    string
		key     []string
		texts   []string
		want    quarry.Key
		wantErr string
		// callers marks the caller's mistake (ErrKeyInvalid) rather than
		// the request's (ErrNoSuchKey).
		callers bool
	}{
		{name: "string", key: []string{"s"}, texts: []string{"a/b c"}, want: quarry.Key{"a/b c"}},
		{name: "negative int64", key: []string{"i64"}, texts: []string{"-42"}, want: quarry.Key{int64(-42)}},
		{name: "largest stored uint64", key: []string{"u64"}, texts: []string{"9223372036854775807"}, want: quarry.Key{uint64(9223372036854775807)}},
		{name: "leading zeros", key: []string{"i64"}, texts: []string{"007"}, want: quarry.Key{int64(7)}},
		{name: "float64", key: []string{"f64"}, texts: []string{"1e3"}, want: quarry.Key{float64(1000)}},
		{name: "float32 at its precision", key: []string{"f32"}, texts: []string{"0.1"}, want: quarry.Key{float64(float32(0.1))}},
		{name: "bool", key: []string{"b"}, texts: []string{"true"}, want: quarry.Key{true}},
		{name: "bool as ParseBool reads it", key: []string{"b"}, texts: []string{"0"}, want: quarry.Key{false}},
		{name: "uuid canonical", key: []string{"u"}, texts: []string{"0198A3C2-7A1E-7C00-8000-000000000001"}, want: quarry.Key{"0198a3c2-7a1e-7c00-8000-000000000001"}},
		{name: "timestamp canonical", key: []string{"ts"}, texts: []string{"2026-01-02T05:04:05+02:00"}, want: quarry.Key{"2026-01-02T03:04:05.000000000Z"}},
		{name: "date", key: []string{"d"}, texts: []string{"2028-02-29"}, want: quarry.Key{"2028-02-29"}},
		{name: "decimal", key: []string{"dec"}, texts: []string{"10.25"}, want: quarry.Key{"10.25"}},
		{name: "composite", key: []string{"s", "i64"}, texts: []string{"w1", "42"}, want: quarry.Key{"w1", int64(42)}},

		{name: "int8 overflow", key: []string{"i8"}, texts: []string{"128"}, wantErr: "key column i8: 128 overflows int8"},
		{name: "uint64 overflow", key: []string{"u64"}, texts: []string{"18446744073709551616"}, wantErr: "key column u64: 18446744073709551616 overflows uint64"},
		{name: "uint64 beyond storage", key: []string{"u64"}, texts: []string{"9223372036854775808"}, wantErr: "key column u64: integer beyond the 64-bit signed range every provider stores: 9223372036854775808"},
		{name: "negative unsigned", key: []string{"u16"}, texts: []string{"-1"}, wantErr: "key column u16: -1 is negative"},
		{name: "plus sign", key: []string{"i64"}, texts: []string{"+5"}, wantErr: `key column i64: "+5" is not a decimal integer`},
		{name: "exponent integer", key: []string{"i64"}, texts: []string{"1e3"}, wantErr: `key column i64: "1e3" is not a decimal integer`},
		{name: "empty integer", key: []string{"i64"}, texts: []string{""}, wantErr: `key column i64: "" is not a decimal integer`},
		{name: "NaN", key: []string{"f64"}, texts: []string{"NaN"}, wantErr: "key column f64:"},
		{name: "hexadecimal float", key: []string{"f64"}, texts: []string{"0x1p-2"}, wantErr: "key column f64:"},
		{name: "not a bool", key: []string{"b"}, texts: []string{"yes"}, wantErr: `key column b: "yes" is not true or false`},
		{name: "not a uuid", key: []string{"u"}, texts: []string{"nope"}, wantErr: "key column u: invalid UUID"},
		{name: "not a date", key: []string{"d"}, texts: []string{"2027-02-29"}, wantErr: "key column d:"},
		{name: "composite column", key: []string{"s", "i64"}, texts: []string{"w1", "x"}, wantErr: `key column i64: "x" is not a decimal integer`},
		{name: "U+0000", key: []string{"s"}, texts: []string{"a\x00b"}, wantErr: "key column s: invalid text: it holds U+0000"},
		{name: "invalid UTF-8", key: []string{"s", "i64"}, texts: []string{"a\xff", "1"}, wantErr: "key column s: invalid text: it is not valid UTF-8"},
		{name: "too few texts", key: []string{"s", "i64"}, texts: []string{"w1"}, wantErr: "1 texts for the 2 key columns (s, i64)", callers: true},
		{name: "too many texts", key: []string{"s"}, texts: []string{"w1", "a"}, wantErr: "2 texts for the 1 key columns (s)", callers: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, err := quarry.New[keyTextRow](onPostgres, "key_text_rows", quarry.PrimaryKey(tt.key...))
			require.NoError(t, err)
			got, err := r.ParseKey(tt.texts...)
			if tt.wantErr != "" {
				want, not := quarry.ErrNoSuchKey, quarry.ErrKeyInvalid
				if tt.callers {
					want, not = not, want
				}
				require.ErrorIs(t, err, want)
				require.NotErrorIs(t, err, not)
				require.ErrorContains(t, err, "quarry: key_text_rows: ")
				assert.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

// A key ParseKey reads from text targets the row the same key's values
// target through ByKey.
func TestResource_ParseKeyTargetsAsByKey(t *testing.T) {
	r, err := quarry.New[keyTextRow](onPostgres, "key_text_rows", quarry.PrimaryKey("s", "i64"))
	require.NoError(t, err)
	p, err := r.ParseMergePatch([]byte(`{"qty":7}`))
	require.NoError(t, err)
	parsed, err := r.ParseKey("w1", "42")
	require.NoError(t, err)

	fromText, err := r.BuildUpdate(p, quarry.ByKey(parsed), quarry.Scope{})
	require.NoError(t, err)
	fromValues, err := r.BuildUpdate(p, quarry.ByKey(quarry.Key{"w1", 42}), quarry.Scope{})
	require.NoError(t, err)
	assert.Equal(t, ownerOf(t, fromValues), ownerOf(t, fromText))
}

// A key field takes equality, the range operators and $in, those its type
// takes: a key of a type without an order, such as an inet, offers no
// range.
func TestKeyField_OperatorsFollowItsType(t *testing.T) {
	ordered := []filter.FilterOperator{filter.OpEq, filter.OpGt, filter.OpLt, filter.OpGte, filter.OpLte, filter.OpIn}
	unordered := []filter.FilterOperator{filter.OpEq, filter.OpIn}
	tests := []struct {
		name string
		ops  func(t *testing.T) []filter.FilterOperator
		want []filter.FilterOperator
	}{
		{"string", keyOperators[struct {
			ID string `json:"id" db:"id"`
		}], ordered},
		{"int", keyOperators[struct {
			ID int64 `json:"id" db:"id"`
		}], ordered},
		{"decimal", keyOperators[struct {
			ID decimal.Decimal `json:"id" db:"id"`
		}], ordered},
		{"timestamp", keyOperators[struct {
			ID time.Time `json:"id" db:"id"`
		}], ordered},
		{"uuid", keyOperators[struct {
			ID googleuuid.UUID `json:"id" db:"id"`
		}], ordered},
		{"bool", keyOperators[struct {
			ID bool `json:"id" db:"id"`
		}], unordered},
		{"inet", keyOperators[struct {
			ID core.Inet `json:"id" db:"id"`
		}], unordered},
		{"cidr", keyOperators[struct {
			ID core.CIDR `json:"id" db:"id"`
		}], unordered},
		{"macaddr", keyOperators[struct {
			ID core.MACAddr `json:"id" db:"id"`
		}], unordered},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.ops(t))
		})
	}
}

// keyOperators are the operators the key field of a resource of T takes.
func keyOperators[T any](t *testing.T) []filter.FilterOperator {
	r, err := quarry.New[T](onSQLite, "keyed")
	require.NoError(t, err)
	key, ok := r.FilterSchema().RequestField("id")
	require.True(t, ok)
	return key.AllowedOperators
}

type inetKeyed struct {
	ID   core.Inet `json:"id"   db:"id"`
	Name string    `json:"name" db:"name" quarry:"filter"`
}

// An inet key's $gt is refused as the field's operator: SQLite would
// compare its text (10.0.0.10 < 10.0.0.9) and PostgreSQL its address.
func TestKeyField_RefusesAnUnorderedTypesRange(t *testing.T) {
	r, err := quarry.New[inetKeyed](onSQLite, "inet_keyed")
	require.NoError(t, err)
	_, err = r.ParseListInput(quarry.ListInput{Filter: `{"id":{"$gt":"10.0.0.9"}}`})
	var pe *core.Error
	require.ErrorAs(t, err, &pe)
	assert.Equal(t, filter.ECodeInvalidOperator.String(), pe.Code)
	_, err = r.ParseListInput(quarry.ListInput{FieldFilters: map[string][]string{"id_gt": {"10.0.0.9"}}})
	require.ErrorAs(t, err, &pe)
	assert.Equal(t, filter.ECodeInvalidOperator.String(), pe.Code)
	_, err = r.ParseListInput(quarry.ListInput{Filter: `{"id":{"$in":["10.0.0.9","10.0.0.10"]}}`})
	require.NoError(t, err, "an inet key keeps equality and $in")
}

type stockRow struct {
	WarehouseID string     `json:"warehouse_id" db:"warehouse_id" quarry:"filter,sort"`
	SKU         string     `json:"sku"          db:"sku"          quarry:"filter,sort"`
	TenantID    string     `json:"tenant_id"    db:"tenant_id"`
	Qty         int64      `json:"qty"          db:"qty"          quarry:"filter,sort,patch"`
	CountedAt   time.Time  `json:"counted_at"   db:"counted_at"`
	DeletedAt   *time.Time `json:"deleted_at"   db:"deleted_at"`
}

func stockRows(t *testing.T, p *quarry.Provider) *quarry.Resource[stockRow] {
	t.Helper()
	r, err := quarry.New[stockRow](p, "stock_rows", quarry.PrimaryKey("warehouse_id", "sku"),
		quarry.TenantColumn("tenant_id"), quarry.DeletedColumn("deleted_at"))
	require.NoError(t, err)
	return r
}

// The key's columns are declared once, each a column T reads as it is
// stored; the tenant column may be one of them.
func TestPrimaryKey_RefusesBadKeys(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts []quarry.Option
		want string
	}{
		{"no column", []quarry.Option{quarry.PrimaryKey()}, "the key names no column"},
		{"repeated", []quarry.Option{quarry.PrimaryKey("sku", "sku")}, `key column "sku" is listed twice`},
		{"unknown", []quarry.Option{quarry.PrimaryKey("warehouse_id", "bin")}, `key column "bin" is not a column of quarry_test.stockRow`},
		{"computed", []quarry.Option{quarry.PrimaryKey("warehouse_id", "sku"), quarry.ReadExpr("sku", quarry.SQL("'x'"))}, `computed column "sku"`},
		{"unread", []quarry.Option{quarry.PrimaryKey("warehouse_id", "sku"), quarry.ReadColumns("warehouse_id", "qty")}, `the read columns omit the key column "sku"`},
		{"soft-delete column", []quarry.Option{quarry.PrimaryKey("warehouse_id", "sku"), quarry.DeletedColumn("sku")}, `deleted column "sku" is a key column`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := quarry.New[stockRow](onSQLite, "stock_rows", tc.opts...)
			assert.ErrorContains(t, err, tc.want)
		})
	}
	type documentKeyed struct {
		ID   string         `json:"id"   db:"id"`
		Spec map[string]any `json:"spec" db:"spec"`
	}
	_, err := quarry.New[documentKeyed](onSQLite, "documents", quarry.PrimaryKey("id", "spec"))
	require.ErrorContains(t, err, `key column "spec" is json; a key column is a scalar`)
	type intervalKeyed struct {
		Retention core.Interval `json:"retention" db:"retention"`
	}
	for _, p := range []*quarry.Provider{onSQLite, onPostgres} {
		_, err = quarry.New[intervalKeyed](p, "retentions", quarry.PrimaryKey("retention"))
		require.ErrorIs(t, err, core.ErrIntervalKey, p.Name())
		require.ErrorContains(t, err, `key column "retention" is interval`)
	}
	_, err = quarry.New[stockRow](onSQLite, "stock_rows", quarry.PrimaryKey("warehouse_id", "counted_at"))
	require.NoError(t, err, "a timestamp is a key column")
	r, err := quarry.New[stockRow](onSQLite, "stock_rows", quarry.PrimaryKey("tenant_id", "sku"), quarry.TenantColumn("tenant_id"))
	require.NoError(t, err, "the tenant column is a key column")
	assert.Equal(t, []string{"tenant_id", "sku"}, r.PrimaryKeyColumns())
}

func TestCompositeKey_ReadsAndDeclaresTheKey(t *testing.T) {
	r := stockRows(t, onSQLite)
	assert.Equal(t, []string{"warehouse_id", "sku"}, r.PrimaryKeyColumns())
	assert.Equal(t, []string{"warehouse_id", "sku"}, r.FilterSchema().PrimaryKey)
	for _, item := range []any{stockRow{WarehouseID: "w1", SKU: "a"}, &stockRow{WarehouseID: "w1", SKU: "a"}} {
		key, err := r.Key(item)
		require.NoError(t, err)
		assert.Equal(t, quarry.Key{"w1", "a"}, key)
	}
	reg := quarry.NewSchemaRegistry()
	require.NoError(t, quarry.RegisterResource(reg, r))
	assert.Equal(t, []string{"warehouse_id", "sku"}, reg.SchemaFor("stock_rows").Key)
	for _, name := range []string{"warehouse_id", "sku"} {
		assert.Contains(t, reg.SchemaFor("stock_rows").Filter.Fields, name, "every key column is a request field")
	}
}

// One key is an AND of the columns' equalities, several one bound set; a
// key of another length than the key's is ErrKeyInvalid, stating both.
func TestCompositeKey_UpdateTargets(t *testing.T) {
	r := stockRows(t, onPostgres)
	p, err := r.ParseMergePatch([]byte(`{"qty":7}`))
	require.NoError(t, err)
	scope := quarry.Scope{Tenant: "t1"}

	plan, err := r.BuildUpdate(p, quarry.ByKey(quarry.Key{"w1", "a"}), scope)
	require.NoError(t, err)
	assert.Contains(t, ownerOf(t, plan).SQL, `WHERE (("stock_rows"."tenant_id" = $2 AND "stock_rows"."deleted_at" IS NULL) AND ("stock_rows"."warehouse_id" = $3 AND "stock_rows"."sku" = $4))`)
	assert.Equal(t, []any{"7", "t1", "w1", "a"}, ownerOf(t, plan).Args)

	plan, err = r.BuildUpdate(p, quarry.ByKeys(quarry.Key{"w1", "a"}, quarry.Key{"w2", "b"}), scope)
	require.NoError(t, err)
	require.NotNil(t, plan.Lock, "several rows are locked in key order first")
	owner := ownerOf(t, plan, quarry.Key{"w1", "a"}, quarry.Key{"w2", "b"})
	assert.Contains(t, owner.SQL, `("stock_rows"."warehouse_id", "stock_rows"."sku") IN (SELECT "k"."warehouse_id", "k"."sku" FROM `+
		`unnest(COALESCE($3, ARRAY[(NULL::"stock_rows")."warehouse_id"]), COALESCE($4, ARRAY[(NULL::"stock_rows")."sku"])) AS "k"("warehouse_id", "sku"))`)
	assert.Len(t, owner.Args, 6, "each set, the target's and the locked rows', binds a parameter per key column however many keys it holds")

	for _, tc := range []struct {
		name   string
		target quarry.Target
		want   string
	}{
		{"ByID", quarry.ByID("w1"), "1 values for the 2 key columns (warehouse_id, sku)"},
		{"ByIDs", quarry.ByIDs("w1", "w2"), "target key 0: not a value of the key column's type: 1 values for the 2 key columns (warehouse_id, sku)"},
		{"long key", quarry.ByKey(quarry.Key{"w1", "a", "x"}), "3 values for the 2 key columns"},
		{"mistyped column", quarry.ByKey(quarry.Key{"w1", 5}), "key column sku: expected string"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := r.BuildUpdate(p, tc.target, scope)
			require.ErrorIs(t, err, quarry.ErrKeyInvalid)
			assert.ErrorContains(t, err, tc.want)
		})
	}
	_, err = r.BuildUpdate(p, quarry.ByKeys(), scope)
	assert.ErrorIs(t, err, quarry.ErrNoTarget)
}

// A batch locks its rows in key order, whatever order its rows were given
// in, and a key given twice is refused. The rows each update reaches are
// the corpus's CompositeKeyUpdates.
func TestCompositeKey_BatchLocksRowsInKeyOrder(t *testing.T) {
	scope := quarry.Scope{Tenant: "t1"}
	r := stockRows(t, onSQLite)
	seven, err := r.ParseMergePatch([]byte(`{"qty":7}`))
	require.NoError(t, err)
	one, err := r.ParseMergePatch([]byte(`{"qty":1}`))
	require.NoError(t, err)
	rows := []quarry.RowUpdate{{Key: quarry.Key{"w2", "a"}, Patch: one}, {Key: quarry.Key{"w1", "b"}, Patch: seven}}
	batch, err := r.BuildUpdateBatch(rows, scope)
	require.NoError(t, err)
	require.Len(t, batch.Chunks, 1)
	assert.Equal(t, []quarry.Key{{"w1", "b"}, {"w2", "a"}}, batch.Chunks[0].Keys, "rows lock in key order")
	assert.Contains(t, batch.Chunks[0].Current.SQL, `ORDER BY "stock_rows"."warehouse_id" COLLATE BINARY, "stock_rows"."sku" COLLATE BINARY`)

	_, err = r.BuildUpdateBatch([]quarry.RowUpdate{{Key: quarry.Key{"w1", "b"}, Patch: one}, {Key: quarry.Key{"w1", "b"}, Patch: seven}}, scope)
	assert.ErrorContains(t, err, "update batch row 1 key: duplicate key")
}
