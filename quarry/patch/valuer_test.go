//go:build unit

package patch_test

import (
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/patchtest"
	"github.com/ashtonian/pkg/quarry/patch"
)

// amount is a column type in the shape of decimal.Decimal: its JSON form is a
// quoted number and the driver stores Value().
type amount struct{ text string }

func (a *amount) UnmarshalJSON(b []byte) error {
	a.text = strings.Trim(string(b), `"`)
	return nil
}

func (a amount) MarshalJSON() ([]byte, error) {
	data := []byte(`"` + a.text + `"`)
	return data, nil
}

func (a amount) Value() (driver.Value, error) { return a.text, nil }

// A patch to a column whose Go type is a database value binds that value,
// not its JSON form: the quoted "200" a decimal encodes to reached a NUMERIC
// column as the string "\"200\"" (PostgreSQL refused it; SQLite stored it).
// PostgreSQL binds the Valuer, which pgx reads; SQLite binds the value it
// stores (core.StorageValue), which database/sql passes on as it is.
func TestPatch_ADatabaseValueColumnBindsTheValue(t *testing.T) {
	type Limit struct {
		ID  string `json:"id"`
		Max amount `json:"max_value" db:"max_value" quarry:"patch" patch_ops:"replace"`
	}
	schema, err := patch.GeneratePatchSchema[Limit](core.NewSchemaGenerator())
	require.NoError(t, err)

	parsed, err := patch.ParseMergePatch([]byte(`{"max_value":"200"}`), schema, nil)
	require.NoError(t, err)
	require.Len(t, parsed.Operations, 1)
	assert.Equal(t, amount{text: "200"}, parsed.Operations[0].Value)

	for _, dialect := range []filter.Dialect{filter.PostgresDialect{}, filter.SQLiteDialect{}} {
		built, err := patch.BuildPatchSQL(parsed, dialect)
		require.NoError(t, err)
		require.Len(t, built.Args, 1, dialect.Name())
		v, err := driver.DefaultParameterConverter.ConvertValue(built.Args[0])
		require.NoError(t, err)
		assert.Equal(t, "200", v, dialect.Name())
	}
}

// A column of an sql.Null type holds NULL as the type's zero value: its path
// accepts null and remove, SQL writes NULL, and Apply stores the zero value,
// so a row cleared in Go reads as one cleared in the database.
// remove is refused, by sentinel, for a type whose column holds no NULL.
func TestGeneratePatchSchema_RemoveNeedsATypeThatHoldsNull(t *testing.T) {
	type unclearable struct {
		ID   string `json:"id"`
		Name string `json:"name" db:"name" quarry:"patch" patch_ops:"replace,remove"`
	}
	_, err := patch.GeneratePatchSchema[unclearable](core.NewSchemaGenerator())
	require.ErrorIs(t, err, patch.ErrRemoveNeedsNull)
	require.ErrorContains(t, err, "field Name: patch operation remove requires a type that holds null")
	require.ErrorContains(t, err, "got string")
}

func TestPatch_AnSQLNullColumnClearsToNull(t *testing.T) {
	type Ranked struct {
		ID    string        `json:"id"`
		Score sql.NullInt64 `json:"score" db:"score" quarry:"patch" patch_ops:"replace,remove"`
	}
	gen := core.NewSchemaGenerator()
	schema, err := patch.GeneratePatchSchema[Ranked](gen)
	require.NoError(t, err)
	path, ok := schema.Path("/score")
	require.True(t, ok)
	assert.True(t, path.Nullable())

	applier, err := patch.NewApplier[Ranked](gen, nil)
	require.NoError(t, err)
	merge, err := patch.ParseMergePatch([]byte(`{"score":null}`), schema, nil)
	require.NoError(t, err)
	remove, err := patch.NewParser(schema, nil).Parse([]byte(`[{"op":"remove","path":"/score"}]`))
	require.NoError(t, err)
	for body, parsed := range map[string]*patch.ParsedPatch{"merge null": merge, "remove": remove} {
		for _, dialect := range []filter.Dialect{filter.PostgresDialect{}, filter.SQLiteDialect{}} {
			built, err := patch.BuildPatchSQL(parsed, dialect)
			require.NoError(t, err, body)
			assert.Equal(t, `"score" = NULL`, built.SetClause, "%s %s", dialect.Name(), body)
			assert.Empty(t, built.Args, "%s %s", dialect.Name(), body)
		}
		got, err := applier.Apply(parsed, Ranked{ID: "a", Score: sql.NullInt64{Int64: 3, Valid: true}})
		require.NoError(t, err, body)
		assert.Equal(t, sql.NullInt64{}, got.Score, body)
	}
}

// A test reads a nullable wrapper column as the column holds it, its value
// or null, as the replace after it writes it.
func TestPatch_ATestReadsAWrapperColumnsValue(t *testing.T) {
	gen := core.NewSchemaGenerator()
	schema, err := patch.GeneratePatchSchema[patchtest.RankedVisit](gen)
	require.NoError(t, err)
	applier, err := patch.NewApplier[patchtest.RankedVisit](gen, nil)
	require.NoError(t, err)
	seen := patchtest.RankedVisit{ID: 1, Score: sql.NullInt64{Int64: 3, Valid: true}, SeenAt: sql.NullTime{Time: patchtest.RankedSeen(), Valid: true}}
	unseen := patchtest.RankedVisit{ID: 1, Score: sql.NullInt64{Int64: 3, Valid: true}}
	rescored := sql.NullInt64{Int64: 8, Valid: true}
	for _, tt := range []struct {
		name   string
		target patchtest.RankedVisit
		test   string
		holds  bool
	}{
		{"a score that holds", seen, `{"op":"test","path":"/score","value":3}`, true},
		{"a score that does not", seen, `{"op":"test","path":"/score","value":4}`, false},
		{"a time that holds", seen, `{"op":"test","path":"/seen_at","value":"2026-03-04T05:06:07Z"}`, true},
		{"a NULL time", unseen, `{"op":"test","path":"/seen_at","value":null}`, true},
		{"a time that is not NULL", seen, `{"op":"test","path":"/seen_at","value":null}`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			parsed, err := patch.NewParser(schema, nil).Parse([]byte(`[` + tt.test + `,{"op":"replace","path":"/score","value":8}]`))
			require.NoError(t, err)
			got, err := applier.Apply(parsed, tt.target)
			if !tt.holds {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			want := tt.target
			want.Score = rescored
			assert.Equal(t, want, got)
		})
	}
}

// annotated holds documents of nullable wrappers: notes of sql.NullString,
// which encoding/json writes as its fields even when NULL, and rates of
// decimal.NullDecimal, whose own JSON writes NULL as null.
type annotated struct {
	ID    string                `json:"id"    db:"id"`
	Notes []sql.NullString      `json:"notes" db:"notes" quarry:"patch" patch_ops:"replace,array_append"`
	Rates []decimal.NullDecimal `json:"rates" db:"rates" quarry:"patch"`
}

// Inside a document, null is what encoding/json writes: an element takes
// null only where its type writes NULL as null, so a patch stores what the
// application's own write of the document stores.
func TestPatch_ADocumentElementTakesNullAsJSONWritesIt(t *testing.T) {
	schema, err := patch.GeneratePatchSchema[annotated](core.NewSchemaGenerator())
	require.NoError(t, err)
	written, err := json.Marshal(annotated{Notes: []sql.NullString{{}}, Rates: []decimal.NullDecimal{{}}})
	require.NoError(t, err)
	assert.JSONEq(t, `{"id":"","notes":[{"String":"","Valid":false}],"rates":[null]}`, string(written), "the application's own write")
	for _, tt := range []struct {
		name string
		body string
		want []any
	}{
		{"a NULL decimal is null", `[{"op":"replace","path":"/rates","value":[null,"1.5"]}]`, []any{nil, "1.5"}},
		{"an sql.NullString is its fields", `[{"op":"replace","path":"/notes","value":[{"String":"","Valid":false}]}]`, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			parsed, err := patch.NewParser(schema, nil).Parse([]byte(tt.body))
			require.NoError(t, err)
			if tt.want != nil {
				got, err := json.Marshal(parsed.Operations[0].Value)
				require.NoError(t, err)
				want, err := json.Marshal(tt.want)
				require.NoError(t, err)
				assert.JSONEq(t, string(want), string(got))
			}
		})
	}
	for _, body := range []string{
		`[{"op":"replace","path":"/notes","value":[null]}]`,
		`[{"op":"array_append","path":"/notes","value":null}]`,
	} {
		_, err := patch.NewParser(schema, nil).Parse([]byte(body))
		assert.ErrorContains(t, err, "null is not valid for sql.NullString", body)
	}
}

// instant is a struct that stores a time, as pgtype.Timestamptz does.
type instant struct{ at time.Time }

func (i *instant) UnmarshalText(text []byte) error {
	err := i.at.UnmarshalText(text)
	return err
}

func (i instant) MarshalText() ([]byte, error) {
	text, err := i.at.MarshalText()
	return text, err
}

func (i instant) Value() (driver.Value, error) { return i.at, nil }

// label is a struct that stores text of its own.
type label struct{ text string }

func (l *label) UnmarshalText(text []byte) error {
	l.text = string(text)
	return nil
}

func (l label) MarshalText() ([]byte, error) {
	text := []byte(l.text)
	return text, nil
}

func (l label) Value() (driver.Value, error) { return l.text, nil }

// What a type writes itself is no document to Apply: text that reads as
// JSON is compared as text, and text that does not, or a time, is no error.
func TestApply_ComparesWhatATypeWritesItself(t *testing.T) {
	type Row struct {
		ID    string  `json:"id"`
		Label label   `json:"label" db:"label" quarry:"patch" patch_ops:"replace"`
		At    instant `json:"at" db:"at" quarry:"patch" patch_ops:"replace"`
	}
	schema, err := patch.GeneratePatchSchema[Row](core.NewSchemaGenerator())
	require.NoError(t, err)
	noon := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, body string
		stored     any
		changed    bool
	}{
		{"the text stored", `{"label":"1.10"}`, "1.10", false},
		{"text that reads as the same number", `{"label":"1.10"}`, "1.1", true},
		{"text that reads as the same document", `{"label":"{\"b\":1,\"a\":2}"}`, `{"a":2,"b":1}`, true},
		{"text that is no JSON", `{"label":"v1"}`, "v2", true},
		{"the instant stored", `{"at":"2026-01-02T12:00:00Z"}`, noon, false},
		{"another instant", `{"at":"2026-01-02T12:00:01Z"}`, noon, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parsed, err := patch.ParseMergePatch([]byte(tc.body), schema, nil)
			require.NoError(t, err)
			update, err := patch.ComposePatch(parsed)
			require.NoError(t, err)
			write, err := update.Apply(func(string) (any, bool) { return tc.stored, true })
			require.NoError(t, err)
			assert.Equal(t, tc.changed, write.Changed)
		})
	}
}

// joined and pointerJoined are lists that write themselves as one text, the
// second through its pointer, and lettered one of a type that refuses some
// texts.
type (
	joined        []string
	pointerJoined []string
	lettered      []letter
	letter        string
)

func (j joined) Value() (driver.Value, error) {
	text := strings.Join(j, ",")
	return text, nil
}

func (p *pointerJoined) Value() (driver.Value, error) {
	text := strings.Join(*p, ";")
	return text, nil
}

func (l lettered) Value() (driver.Value, error) {
	text := fmt.Sprint(len(l))
	return text, nil
}

func (l *letter) UnmarshalText(text []byte) error {
	if len(text) != 1 {
		err := fmt.Errorf("%q is no letter", text)
		return err
	}
	*l = letter(text)
	return nil
}

// pairs is a map that writes itself as text.
type pairs map[string]int

func (p pairs) Value() (driver.Value, error) {
	text := fmt.Sprintf("%d pairs", len(p))
	return text, nil
}

// listing is a row of lists, and a map, that write themselves.
type listing struct {
	ID      string           `json:"id"`
	Words   joined           `json:"words"   db:"words"   quarry:"patch"`
	Marks   pointerJoined    `json:"marks"   db:"marks"   quarry:"patch"`
	Maybe   *joined          `json:"maybe"   db:"maybe"   quarry:"patch"`
	Null    sql.Null[joined] `json:"null"    db:"null"    quarry:"patch"`
	Letters lettered         `json:"letters" db:"letters" quarry:"patch"`
	Pairs   pairs            `json:"pairs"   db:"pairs"   quarry:"patch"`
}

// A column written whole takes what its type writes of the value all the
// patch's operations make, on every store: the operations fold over its
// elements and members first. A column that clears to NULL calls no Value.
func TestPatch_AColumnTakesWhatItsTypeWrites(t *testing.T) {
	schema, err := patch.GeneratePatchSchema[listing](core.NewSchemaGenerator())
	require.NoError(t, err)
	require.NoError(t, schema.AddPath("/pairs/*", &patch.PathSchema{AllowedOps: []patch.PatchOp{patch.PatchOpAdd}, DataType: core.FieldTypeAny, SQLColumn: "pairs"}))
	applier, err := patch.NewApplier[listing](core.NewSchemaGenerator(), nil)
	require.NoError(t, err)
	for _, tt := range []struct {
		name, body string
		stored     any
		want       listing
	}{
		{"a list", `[{"op":"replace","path":"/words","value":["a","b"]}]`, "a,b", listing{Words: joined{"a", "b"}}},
		{"a list whose pointer writes it", `[{"op":"replace","path":"/marks","value":["a","b"]}]`, "a;b", listing{Marks: pointerJoined{"a", "b"}}},
		{"a nullable list", `[{"op":"replace","path":"/maybe","value":["a"]}]`, "a", listing{Maybe: &joined{"a"}}},
		{"a wrapped list", `[{"op":"replace","path":"/null","value":["a"]}]`, "a", listing{Null: sql.Null[joined]{V: joined{"a"}, Valid: true}}},
		{"no elements", `[{"op":"replace","path":"/marks","value":[]}]`, "", listing{Marks: pointerJoined{}}},
		{"a removed list", `[{"op":"remove","path":"/marks"}]`, "", listing{Marks: pointerJoined{}}},
		{"a removed nullable list", `[{"op":"remove","path":"/maybe"}]`, nil, listing{}},
		{"elements appended to a whole write", `[{"op":"replace","path":"/words","value":["a"]},{"op":"array_append","path":"/words","value":"b"}]`, "a,b", listing{Words: joined{"a", "b"}}},
		{"elements appended to a clear", `[{"op":"remove","path":"/marks"},{"op":"array_append","path":"/marks","value":"b"}]`, "b", listing{Marks: pointerJoined{"b"}}},
		{"members added to a whole write", `[{"op":"replace","path":"/pairs","value":{"a":1}},{"op":"add","path":"/pairs/b","value":2}]`, "2 pairs", listing{Pairs: pairs{"a": 1, "b": 2}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			parsed, err := patch.NewParser(schema, nil).Parse([]byte(tt.body))
			require.NoError(t, err)
			update, err := patch.ComposePatch(parsed)
			require.NoError(t, err)
			write, err := update.Apply(func(string) (any, bool) { return nil, true })
			require.NoError(t, err)
			assert.Equal(t, []any{tt.stored}, write.Values)
			for _, dialect := range []filter.Dialect{filter.PostgresDialect{}, filter.SQLiteDialect{}} {
				built, err := patch.BuildPatchSQL(parsed, dialect)
				require.NoError(t, err)
				if tt.stored == nil {
					assert.Empty(t, built.Args, dialect.Name())
					continue
				}
				require.Len(t, built.Args, 1, dialect.Name())
				bound, err := driver.DefaultParameterConverter.ConvertValue(built.Args[0])
				require.NoError(t, err)
				assert.Equal(t, tt.stored, bound, dialect.Name())
			}
			got, err := applier.Apply(parsed, listing{})
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
			composed, err := applier.Rows().Apply(update, reflect.ValueOf(listing{}), patch.RowReads{})
			require.NoError(t, err)
			assert.Equal(t, tt.want, composed.Interface())
		})
	}
}

// A native array keeps the elements, as the path or the catalog declares it.
func TestPatch_ANativeArrayTakesTheElements(t *testing.T) {
	declared, err := patch.GeneratePatchSchema[listing](core.NewSchemaGenerator(core.WithColumnTypes(map[string]core.SQLType{"words": core.SQLTextArray})))
	require.NoError(t, err)
	undeclared, err := patch.GeneratePatchSchema[listing](core.NewSchemaGenerator())
	require.NoError(t, err)
	catalog := patch.WithCatalogColumns(map[string]core.CatalogColumn{"words": {Type: "text[]", Base: "text[]"}})
	for _, tt := range []struct {
		name   string
		schema *patch.PatchSchema
		opts   []patch.PatchSQLOption
	}{
		{"declared", declared, nil},
		{"in the catalog", undeclared, []patch.PatchSQLOption{catalog}},
	} {
		for body, want := range map[string]struct {
			bound, stored string
		}{
			`{"words":["a","b"]}`: {"{a,b}", `["a","b"]`},
			`{"words":null}`:      {"{}", `[]`},
		} {
			t.Run(tt.name+", "+body, func(t *testing.T) {
				parsed, err := patch.ParseMergePatch([]byte(body), tt.schema, nil)
				require.NoError(t, err)
				built, err := patch.BuildPatchSQL(parsed, filter.PostgresDialect{}, tt.opts...)
				require.NoError(t, err)
				assert.Equal(t, []any{want.bound}, built.Args)
				update, err := patch.ComposePatch(parsed, tt.opts...)
				require.NoError(t, err)
				write, err := update.Apply(func(string) (any, bool) { return nil, true })
				require.NoError(t, err)
				assert.Equal(t, []any{want.stored}, write.Values)
			})
		}
	}
	parsed, err := patch.ParseMergePatch([]byte(`{"words":["a"]}`), undeclared, nil)
	require.NoError(t, err)
	update, err := patch.ComposePatch(parsed)
	require.NoError(t, err)
	_, err = update.SQL(filter.PostgresDialect{}, catalog)
	assert.ErrorContains(t, err, "takes no composition option")
}

// Elements the list's type cannot hold have no text for it to write: the
// patch is refused as a request's, naming the path.
func TestPatch_AListItsTypeCannotHoldIsRefused(t *testing.T) {
	schema, err := patch.GeneratePatchSchema[listing](core.NewSchemaGenerator())
	require.NoError(t, err)
	parsed, err := patch.ParseMergePatch([]byte(`{"letters":["a","bc"]}`), schema, nil)
	require.NoError(t, err)
	_, err = patch.ComposePatch(parsed)
	coded, ok := errors.AsType[*core.Error](err)
	require.True(t, ok, "%v", err)
	assert.EqualValues(t, patch.ECodePatchValueInvalid, coded.Code)
	assert.ErrorContains(t, err, "invalid value for path '/letters': value does not fit patch_test.lettered")
}

// A Go value is the list a pointer to it holds.
func TestParseMergePatchMap_TakesAPointerToAList(t *testing.T) {
	type noted struct {
		Notes *[]string `json:"notes" db:"notes" quarry:"patch"`
	}
	schema, err := patch.GeneratePatchSchema[noted](core.NewSchemaGenerator())
	require.NoError(t, err)
	parsed, err := patch.ParseMergePatchMap(map[string]any{"notes": &[]string{"a"}}, schema, nil)
	require.NoError(t, err)
	assert.Equal(t, []any{"a"}, parsed.Operations[0].Value)
}
