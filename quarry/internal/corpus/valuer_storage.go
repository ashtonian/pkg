//go:build integration

package corpus

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/patch"
)

// The cases of a storage tag on the column of a struct or map type that
// writes itself (driver.Valuer). storage:"jsonb", "json" or "text" says how
// the column holds JSON, so, as quarry.ColumnType to a JSON type does, it
// declares that the column holds the value's JSON, for which neither Value
// nor Scan is called: the column takes merges, operations below it and
// filters, sorts and facets on its members. The same column without the tag
// holds what Value writes, and each of them is refused.

// textTaggedRow holds a struct and a map writing JSON, and a struct and a
// map writing other text, each tagged storage:"text".
type textTaggedRow struct {
	ID    string        `json:"id"    db:"id"    quarry:"filter"`
	Point filteredPoint `json:"point" db:"point" quarry:"filter,patch" storage:"text"`
	Place filteredPlace `json:"place" db:"place" quarry:"filter,patch" storage:"text"`
	Tags  ruleTagsJSON  `json:"tags"  db:"tags"  quarry:"filter,patch" storage:"text"`
	Pairs ruleTagsText  `json:"pairs" db:"pairs" quarry:"filter,patch" storage:"text"`
}

// jsonTaggedRow is textTaggedRow tagged storage:"json".
type jsonTaggedRow struct {
	ID    string        `json:"id"    db:"id"    quarry:"filter"`
	Point filteredPoint `json:"point" db:"point" quarry:"filter,patch" storage:"json"`
	Place filteredPlace `json:"place" db:"place" quarry:"filter,patch" storage:"json"`
	Tags  ruleTagsJSON  `json:"tags"  db:"tags"  quarry:"filter,patch" storage:"json"`
	Pairs ruleTagsText  `json:"pairs" db:"pairs" quarry:"filter,patch" storage:"json"`
}

// jsonbTaggedRow is textTaggedRow tagged storage:"jsonb".
type jsonbTaggedRow struct {
	ID    string        `json:"id"    db:"id"    quarry:"filter"`
	Point filteredPoint `json:"point" db:"point" quarry:"filter,patch" storage:"jsonb"`
	Place filteredPlace `json:"place" db:"place" quarry:"filter,patch" storage:"jsonb"`
	Tags  ruleTagsJSON  `json:"tags"  db:"tags"  quarry:"filter,patch" storage:"jsonb"`
	Pairs ruleTagsText  `json:"pairs" db:"pairs" quarry:"filter,patch" storage:"jsonb"`
}

// untaggedRow is textTaggedRow without a storage tag.
type untaggedRow struct {
	ID    string        `json:"id"    db:"id"    quarry:"filter"`
	Point filteredPoint `json:"point" db:"point" quarry:"filter,patch"`
	Place filteredPlace `json:"place" db:"place" quarry:"filter,patch"`
	Tags  ruleTagsJSON  `json:"tags"  db:"tags"  quarry:"filter,patch"`
	Pairs ruleTagsText  `json:"pairs" db:"pairs" quarry:"filter,patch"`
}

// taggedColumns are the tagged rows' columns of types that write
// themselves, and each type as a refusal names it.
func taggedColumns() []filteredColumn {
	columns := []filteredColumn{{"point", "filteredPoint"}, {"place", "filteredPlace"}, {"tags", "ruleTagsJSON"}, {"pairs", "ruleTagsText"}}
	return columns
}

// taggedTable is a table of the tagged rows named name, each column of a
// type that writes itself declared as documents is.
func taggedTable(name string, documents sqlColumn) sqlTable {
	columns := []sqlColumn{column[string]("id").required()}
	for _, c := range taggedColumns() {
		d := documents
		d.name = c.column
		columns = append(columns, d)
	}
	table := sqlTable{name: name, key: []string{"id"}, columns: columns}
	return table
}

// belowTaggedColumns lets a JSON Patch name a path below each tagged
// column.
func belowTaggedColumns() quarry.Option {
	customize := quarry.CustomizeSchemas(func(s quarry.Schemas) error {
		for _, c := range taggedColumns() {
			ops := []patch.PatchOp{patch.PatchOpAdd, patch.PatchOpReplace, patch.PatchOpRemove, patch.PatchOpTest}
			err := s.Patch.AddPath(core.FormatPointer(c.column, "**"), &patch.PathSchema{AllowedOps: ops, DataType: core.FieldTypeAny, SQLColumn: c.column})
			if err != nil {
				return err
			}
		}
		return nil
	})
	return customize
}

// taggedTexts are what table's row a holds in each tagged column, each one
// that is JSON in encoding/json's spelling.
func taggedTexts(t *testing.T, b sqlBackend, db *sql.DB, table string) map[string]string {
	t.Helper()
	texts := map[string]string{}
	for _, c := range taggedColumns() {
		var text sql.NullString
		query := "SELECT CAST(" + c.column + " AS TEXT) FROM " + table + " WHERE id = " + b.dialect.Placeholder(1)
		require.NoError(t, db.QueryRowContext(t.Context(), query, "a").Scan(&text))
		if text.Valid {
			texts[c.column] = text.String
		}
	}
	normalized := normalizedTexts(t, texts)
	return normalized
}

// valuersStorageTagsDeclareJSON holds a storage tag on the column of a
// struct or map type that writes itself to a JSON declaration, in a column
// of text tagged storage:"text", of json tagged storage:"json" (PostgreSQL
// and CockroachDB, which has no other json) and of jsonb tagged
// storage:"jsonb": every write stores the value's JSON, a read decodes it,
// and the column takes a merge, operations below it and filters, sorts and
// facets on its members, which its schema document offers. The same
// columns untagged hold what Value writes, and each is refused, naming the
// tag beside quarry.ColumnType.
func valuersStorageTagsDeclareJSON(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		provider, db := b.open(t)
		text := taggedTable("sv_text", column[string](""))
		jsonb := taggedTable("sv_jsonb", column[map[string]any](""))
		untagged := taggedTable("sv_untagged", column[string](""))
		jsonTable := taggedTable("sv_json", column[map[string]any]("").holding(Postgres, "JSON"))
		tables := []sqlTable{text, jsonb, untagged}
		if b.postgresFamily() {
			tables = append(tables, jsonTable)
		}
		b.create(t, db, tables...)
		t.Run(`storage:"text" in a column of text`, func(t *testing.T) {
			checkTaggedJSON[textTaggedRow](t, b, provider, db, text.name)
		})
		t.Run(`storage:"jsonb" in a column of jsonb`, func(t *testing.T) {
			checkTaggedJSON[jsonbTaggedRow](t, b, provider, db, jsonb.name)
		})
		if b.postgresFamily() {
			t.Run(`storage:"json" in a column of json`, func(t *testing.T) {
				checkTaggedJSON[jsonTaggedRow](t, b, provider, db, jsonTable.name)
			})
		}
		t.Run("untagged, refused", func(t *testing.T) {
			checkUntaggedRefused(t, provider, untagged.name)
		})
	})
}

// checkTaggedJSON holds table's columns, of types that write themselves
// that T's storage tags declare JSON, to what a column declared JSON does.
func checkTaggedJSON[T any](t *testing.T, b sqlBackend, provider *quarry.Provider, db *sql.DB, table string) {
	t.Helper()
	r, err := quarry.New[T](provider, table, quarry.ClientKeys(), belowTaggedColumns())
	require.NoError(t, err)
	created, err := r.ParseCreate([]byte(`{"id":"a","point":{"x":1,"y":2},"place":{"x":1,"y":2},"tags":{"k":"v"},"pairs":{"k":"v"}}`))
	require.NoError(t, err)
	_, err = r.Create(t.Context(), []*quarry.CreateRequest{created}, quarry.Scope{})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"point": `{"x":1,"y":2}`, "place": `{"x":1,"y":2}`, "tags": `{"k":"v"}`, "pairs": `{"k":"v"}`},
		taggedTexts(t, b, db, table), "a create stores the value's JSON, not what Value writes")

	update := func(t *testing.T, body string, merge bool) {
		t.Helper()
		parse := r.ParsePatch
		if merge {
			parse = r.ParseMergePatch
		}
		p, err := parse([]byte(body))
		require.NoError(t, err, body)
		_, err = r.Update(t.Context(), p, quarry.ByID("a"), quarry.Scope{})
		require.NoError(t, err, body)
	}
	read := func(t *testing.T) string {
		t.Helper()
		got, err := r.Get(t.Context(), nil, quarry.Key{"a"}, quarry.Scope{})
		require.NoError(t, err)
		item, err := json.Marshal(got.Item)
		require.NoError(t, err)
		text := string(item)
		return text
	}
	t.Run("a merge and operations below the column", func(t *testing.T) {
		update(t, `{"point":{"y":7},"place":{"x":5},"tags":{"n":"m"},"pairs":{"n":"m"}}`, true)
		assert.JSONEq(t, `{"id":"a","point":{"x":1,"y":7},"place":{"x":5,"y":2},"tags":{"k":"v","n":"m"},"pairs":{"k":"v","n":"m"}}`, read(t))
		update(t, `[{"op":"replace","path":"/point/x","value":3},{"op":"replace","path":"/place/y","value":9},`+
			`{"op":"remove","path":"/tags/k"},{"op":"remove","path":"/pairs/k"},{"op":"add","path":"/pairs/q","value":"r"}]`, false)
		assert.JSONEq(t, `{"id":"a","point":{"x":3,"y":7},"place":{"x":5,"y":9},"tags":{"n":"m"},"pairs":{"n":"m","q":"r"}}`, read(t))
		assert.Equal(t, map[string]string{"point": `{"x":3,"y":7}`, "place": `{"x":5,"y":9}`, "tags": `{"n":"m"}`, "pairs": `{"n":"m","q":"r"}`},
			taggedTexts(t, b, db, table))
	})
	t.Run("filters, a sort and a facet on its members", func(t *testing.T) {
		for _, tc := range []struct {
			query url.Values
			rows  int
		}{
			{url.Values{filter.ParamFilter: {`{"point.x":3}`}}, 1},
			{url.Values{"place.x": {"5"}}, 1},
			{url.Values{filter.ParamFilter: {`{"place.x":{"$gt":5}}`}}, 0},
			{url.Values{filter.ParamFilter: {`{"tags":{"$has_key":"n"}}`}}, 1},
			{url.Values{filter.ParamFilter: {`{"tags":{"$has_key":"k"}}`}}, 0},
			{url.Values{filter.ParamFilter: {`{"pairs":{"$contains":{"q":"r"}}}`}}, 1},
			{url.Values{filter.ParamSort: {"-place.x"}}, 1},
			{url.Values{filter.ParamFacets: {"point.x"}}, 1},
		} {
			req, err := r.ParseList(tc.query)
			require.NoError(t, err, tc.query)
			page, err := r.List(t.Context(), req, quarry.Scope{})
			require.NoError(t, err, tc.query)
			assert.Len(t, page.Items, tc.rows, tc.query)
			facet, faceted := tc.query[filter.ParamFacets]
			if faceted {
				assert.Equal(t, []filter.FacetBucket{{Key: "3", Count: 1}}, page.Facets[facet[0]])
			}
		}
	})
	t.Run("the schema document offers its members", func(t *testing.T) {
		registry := quarry.NewSchemaRegistry()
		require.NoError(t, quarry.RegisterResource(registry, r))
		doc := registry.SchemaFor(table)
		require.NotNil(t, doc.Sort, "its sort keys are members of its documents")
		for _, member := range []string{"point.x", "place.x"} {
			assert.Contains(t, doc.Filter.Fields, member)
			assert.True(t, doc.Filter.Fields[member].Facetable, member)
			assert.Contains(t, doc.Sort.Fields, member)
		}
		for _, c := range []string{"tags", "pairs"} {
			assert.Subset(t, doc.Filter.Fields[c].Operators, []string{"contains", "has_key"}, c)
		}
	})
	t.Run("an upsert and a replace store the value's JSON", func(t *testing.T) {
		upserted, err := r.ParseCreate([]byte(`{"id":"a","place":{"x":4,"y":4},"pairs":{"u":"v"}}`))
		require.NoError(t, err)
		_, err = r.Create(t.Context(), []*quarry.CreateRequest{upserted}, quarry.Scope{}, quarry.OnConflict(quarry.KeyConflict, quarry.MergeExisting()))
		require.NoError(t, err)
		assert.Equal(t, map[string]string{"point": `{"x":3,"y":7}`, "place": `{"x":4,"y":4}`, "tags": `{"n":"m"}`, "pairs": `{"u":"v"}`},
			taggedTexts(t, b, db, table))
		replaced, err := r.ParseReplace([]byte(`{"point":{"x":8,"y":8},"place":{"x":9,"y":9},"tags":{"t":"u"},"pairs":{"w":"x"}}`))
		require.NoError(t, err)
		_, err = r.Replace(t.Context(), replaced, quarry.Key{"a"}, quarry.Scope{})
		require.NoError(t, err)
		assert.Equal(t, map[string]string{"point": `{"x":8,"y":8}`, "place": `{"x":9,"y":9}`, "tags": `{"t":"u"}`, "pairs": `{"w":"x"}`},
			taggedTexts(t, b, db, table))
		assert.JSONEq(t, `{"id":"a","point":{"x":8,"y":8},"place":{"x":9,"y":9},"tags":{"t":"u"},"pairs":{"w":"x"}}`, read(t))
	})
}

// checkUntaggedRefused holds the same columns without a storage tag, over
// table, to what the database can do with the text Value writes: a merge
// into each, an operation below each and a filter on its members are
// refused before any statement, naming both declarations under which the
// column holds the value's JSON.
func checkUntaggedRefused(t *testing.T, provider *quarry.Provider, table string) {
	t.Helper()
	r, err := quarry.New[untaggedRow](provider, table, quarry.ClientKeys(), belowTaggedColumns())
	require.NoError(t, err)
	refused := func(t *testing.T, err error, code core.Code, c filteredColumn) {
		t.Helper()
		var failed *quarry.StatementError
		require.NotErrorAs(t, err, &failed)
		refusal, ok := errors.AsType[*core.Error](err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, code.String(), refusal.Code)
		assert.Contains(t, refusal.Message, fmt.Sprintf("column %q holds whatever text corpus.%s's Value method writes", c.column, c.typeName))
		assert.Contains(t, refusal.Message, fmt.Sprintf("quarry.ColumnType(%q, core.SQLJSONB)", c.column))
		assert.Contains(t, refusal.Message, `storage:"text"`)
		assert.Contains(t, refusal.Message, `storage:"json"`)
	}
	members := map[string]string{"point": `{"x":5}`, "place": `{"x":5}`, "tags": `{"k":"v"}`, "pairs": `{"k":"v"}`}
	for _, c := range taggedColumns() {
		t.Run(c.column, func(t *testing.T) {
			_, err := r.ParseMergePatch([]byte(`{"` + c.column + `":` + members[c.column] + `}`))
			refused(t, err, patch.ECodePatchValueInvalid, c)
			_, err = r.ParsePatch([]byte(`[{"op":"replace","path":"/` + c.column + `/x","value":5}]`))
			refused(t, err, patch.ECodePatchValueInvalid, c)
		})
	}
	for _, tc := range []struct {
		query url.Values
		code  core.Code
		c     filteredColumn
	}{
		{url.Values{filter.ParamFilter: {`{"point.x":1}`}}, filter.ECodeUnknownField, taggedColumns()[0]},
		{url.Values{"place.x": {"1"}}, filter.ECodeUnknownField, taggedColumns()[1]},
		{url.Values{filter.ParamFilter: {`{"tags":{"$has_key":"k"}}`}}, filter.ECodeInvalidOperator, taggedColumns()[2]},
		{url.Values{filter.ParamFilter: {`{"pairs":{"$contains":{"k":"v"}}}`}}, filter.ECodeInvalidOperator, taggedColumns()[3]},
	} {
		_, err := r.ParseList(tc.query)
		refused(t, err, tc.code, tc.c)
	}
}
