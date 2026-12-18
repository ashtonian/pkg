//go:build integration

package corpus

import (
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/client"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
)

// The cases of a filter, a sort or a facet that reads inside a column of a
// struct, map or list type that writes itself (driver.Valuer): the column
// holds what Value writes, which need not be JSON or an array, so the
// database reads nothing inside it. A request that would is refused before
// any statement, unless the column is declared JSON or holds a native
// array, and the schema document offers none of it.

// filteredPoint is a struct that writes its column as JSON, its member x
// tagged to filter, sort and facet by where it is a document.
type filteredPoint struct {
	X int `json:"x" quarry:"filter,sort,facet"`
	Y int `json:"y"`
}

func (p filteredPoint) Value() (driver.Value, error) {
	value, err := rulePointJSON(p).Value()
	return value, err
}

func (p *filteredPoint) Scan(src any) error {
	err := (*rulePointJSON)(p).Scan(src)
	return err
}

// filteredPlace is filteredPoint writing its column as "x:y".
type filteredPlace struct {
	X int `json:"x" quarry:"filter,sort,facet"`
	Y int `json:"y"`
}

func (p filteredPlace) Value() (driver.Value, error) {
	value, err := rulePointText(p).Value()
	return value, err
}

func (p *filteredPlace) Scan(src any) error {
	err := (*rulePointText)(p).Scan(src)
	return err
}

// filteredStop is a list element whose city is tagged to filter by.
type filteredStop struct {
	City string `json:"city" quarry:"filter"`
	Zip  string `json:"zip"`
}

// filteredStops is a list of stops that writes its column as JSON.
type filteredStops []filteredStop

func (l filteredStops) Value() (driver.Value, error) {
	data, err := json.Marshal([]filteredStop(l))
	text := string(data)
	return text, err
}

func (l *filteredStops) Scan(src any) error {
	text, err := scannedText(src)
	if err != nil {
		return err
	}
	var stops []filteredStop
	err = json.Unmarshal([]byte(text), &stops)
	*l = stops
	return err
}

// filteredRoute is a list of stops that writes its column as
// "city/zip;city/zip".
type filteredRoute []filteredStop

func (l filteredRoute) Value() (driver.Value, error) {
	stops := make(ruleStopsText, len(l))
	for i, s := range l {
		stops[i] = ruleAddress(s)
	}
	value, err := stops.Value()
	return value, err
}

func (l *filteredRoute) Scan(src any) error {
	var stops ruleStopsText
	err := stops.Scan(src)
	route := make(filteredRoute, len(stops))
	for i, s := range stops {
		route[i] = filteredStop(s)
	}
	*l = route
	return err
}

// filteredRow is a row of a table holding a column of each kind of type
// that writes itself, and a struct its storage tag declares a string.
type filteredRow struct {
	ID    string        `json:"id"    db:"id"    quarry:"filter"`
	Point filteredPoint `json:"point" db:"point" quarry:"filter,patch" filter_ops:"null"`
	Place filteredPlace `json:"place" db:"place" quarry:"filter,patch" filter_ops:"null"`
	Tags  ruleTagsJSON  `json:"tags"  db:"tags"  quarry:"filter,patch"`
	Pairs ruleTagsText  `json:"pairs" db:"pairs" quarry:"filter,patch"`
	Stops filteredStops `json:"stops" db:"stops" quarry:"filter,patch"`
	Route filteredRoute `json:"route" db:"route" quarry:"filter,patch"`
	Lines rowLines      `json:"lines" db:"lines" quarry:"filter,facet,patch"`
	Words rowWords      `json:"words" db:"words" quarry:"filter,facet,patch"`
	Label rulePointText `json:"label" db:"label" quarry:"filter,patch" storage:"scalar:string"`
}

// filteredColumn is a column of filteredRow and its type, as a refusal
// names it.
type filteredColumn struct{ column, typeName string }

// filteredDocuments are filteredRow's document columns.
func filteredDocuments() []filteredColumn {
	documents := []filteredColumn{
		{"point", "filteredPoint"}, {"place", "filteredPlace"}, {"tags", "ruleTagsJSON"},
		{"pairs", "ruleTagsText"}, {"stops", "filteredStops"}, {"route", "filteredRoute"},
	}
	return documents
}

// filteredLists are filteredRow's columns of lists of scalars.
func filteredLists() []filteredColumn {
	lists := []filteredColumn{{"lines", "rowLines"}, {"words", "rowWords"}}
	return lists
}

// filteredRead is a request that reads inside a column, and the refusal
// of it where the column holds the text its type writes.
type filteredRead struct {
	name   string
	query  url.Values
	column string
	// code is the refusal's code, and list reports a refusal when the list
	// is compiled, where the catalog says whether a list's column is a
	// native array, rather than when it parses.
	code core.Code
	list bool
	// undeclaredOp reports an operator the field does not declare, which a
	// column declared JSON refuses too, without naming a declaration.
	undeclaredOp bool
}

// filteredReads are the requests that read inside filteredRow's columns.
func filteredReads() []filteredRead {
	where := func(f string) url.Values {
		query := url.Values{filter.ParamFilter: {f}}
		return query
	}
	reads := []filteredRead{
		{name: "a struct's $eq", query: where(`{"point":{"$eq":{"x":1,"y":2}}}`), column: "point", code: filter.ECodeInvalidOperator, undeclaredOp: true},
		{name: "a struct's $contains of text", query: where(`{"place":{"$contains":{"x":1}}}`), column: "place", code: filter.ECodeInvalidOperator, undeclaredOp: true},
		{name: "a struct's member", query: where(`{"point.x":{"$eq":1}}`), column: "point", code: filter.ECodeUnknownField},
		{name: "a struct's member as a parameter", query: url.Values{"point.x": {"1"}}, column: "point", code: filter.ECodeUnknownField},
		{name: "a text struct's member", query: where(`{"place.x":1}`), column: "place", code: filter.ECodeUnknownField},
		{name: "a sort by a struct's member", query: url.Values{filter.ParamSort: {"-point.x"}}, column: "point", code: filter.ECodeSortFieldNotAllowed},
		{name: "a sort by a text struct's member", query: url.Values{filter.ParamSort: {"place.x"}}, column: "place", code: filter.ECodeSortFieldNotAllowed},
		{name: "a facet of a struct's member", query: url.Values{filter.ParamFacets: {"point.x"}}, column: "point", code: filter.ECodeUnknownField},
		{name: "a map's $contains", query: where(`{"tags":{"$contains":{"k":"v"}}}`), column: "tags", code: filter.ECodeInvalidOperator},
		{name: "a map's $has_key", query: where(`{"tags":{"$has_key":"k"}}`), column: "tags", code: filter.ECodeInvalidOperator},
		{name: "a map's $eq", query: where(`{"tags":{"k":"v"}}`), column: "tags", code: filter.ECodeInvalidOperator},
		{name: "a map's $ne", query: where(`{"tags":{"$ne":{"k":"w"}}}`), column: "tags", code: filter.ECodeInvalidOperator},
		{name: "a text map's $contains", query: where(`{"pairs":{"$contains":{"k":"v"}}}`), column: "pairs", code: filter.ECodeInvalidOperator},
		{name: "a text map's $has_key", query: where(`{"pairs":{"$has_key":"k"}}`), column: "pairs", code: filter.ECodeInvalidOperator},
		{name: "a list's $contains", query: where(`{"stops":{"$contains":[{"city":"c"}]}}`), column: "stops", code: filter.ECodeInvalidOperator},
		{name: "a list's $some", query: where(`{"stops":{"$some":{"city":"c"}}}`), column: "stops", code: filter.ECodeInvalidOperator},
		{name: "a list's $every", query: where(`{"stops":{"$every":{"city":"c"}}}`), column: "stops", code: filter.ECodeInvalidOperator},
		{name: "a list's $none", query: where(`{"stops":{"$none":{"city":"x"}}}`), column: "stops", code: filter.ECodeInvalidOperator},
		{name: "a text list's $some", query: where(`{"route":{"$some":{"city":"c"}}}`), column: "route", code: filter.ECodeInvalidOperator},
		{name: "a text list's $eq", query: where(`{"route":{"$eq":[{"city":"c","zip":"z"}]}}`), column: "route", code: filter.ECodeInvalidOperator},
	}
	for _, list := range filteredLists() {
		c := list.column
		reads = append(reads,
			filteredRead{name: c + "'s $contains", query: where(`{"` + c + `":{"$contains":["x"]}}`), column: c, code: filter.ECodeInvalidOperator, list: true},
			filteredRead{name: c + "'s $some", query: where(`{"` + c + `":{"$some":{"$eq":"y"}}}`), column: c, code: filter.ECodeInvalidOperator, list: true},
			filteredRead{name: c + "'s $every", query: where(`{"` + c + `":{"$every":{"$in":["x","y"]}}}`), column: c, code: filter.ECodeInvalidOperator, list: true},
			filteredRead{name: c + "'s $none", query: where(`{"` + c + `":{"$none":{"$eq":"q"}}}`), column: c, code: filter.ECodeInvalidOperator, list: true},
			filteredRead{name: "a facet of " + c, query: url.Values{filter.ParamFacets: {c}}, column: c, code: filter.ECodeUnknownField, list: true},
		)
	}
	return reads
}

// filteredTable is a table of filteredRow named name, its documents held
// as text or as JSON, and its lists as text or as native arrays.
func filteredTable(name string, documents, lists sqlColumn) sqlTable {
	columns := []sqlColumn{column[string]("id").required()}
	for _, d := range filteredDocuments() {
		c := documents
		c.name = d.column
		columns = append(columns, c)
	}
	for _, l := range filteredLists() {
		c := lists
		c.name = l.column
		columns = append(columns, c)
	}
	columns = append(columns, column[string]("label"))
	table := sqlTable{name: name, key: []string{"id"}, columns: columns}
	return table
}

// filteredSeed is the row each case's table holds.
func filteredSeed() filteredRow {
	stops := []filteredStop{{City: "c", Zip: "z"}}
	seed := filteredRow{
		ID: "a", Point: filteredPoint{X: 1, Y: 2}, Place: filteredPlace{X: 1, Y: 2}, Tags: ruleTagsJSON{"k": "v"}, Pairs: ruleTagsText{"k": "v"},
		Stops: stops, Route: stops, Lines: rowLines{"x", "y"}, Words: rowWords{"x", "y"}, Label: rulePointText{X: 1, Y: 2},
	}
	return seed
}

// listed is r's list for query, run in full: its rows and facets.
func listed(t *testing.T, r *quarry.Resource[filteredRow], query url.Values) (*filter.Page[filteredRow], error) {
	t.Helper()
	req, err := r.ParseList(query)
	if err != nil {
		return nil, err
	}
	page, err := r.List(t.Context(), req, quarry.Scope{})
	return page, err
}

// refusedReading holds err to read's refusal of a column of typeName that
// holds the text its type writes: its code, and the declaration that would
// let the database read inside it. No statement reached the database.
func refusedReading(t *testing.T, err error, read filteredRead, typeName string) {
	t.Helper()
	var failed *quarry.StatementError
	require.NotErrorAs(t, err, &failed)
	refusal, ok := errors.AsType[*core.Error](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, read.code.String(), refusal.Code)
	assert.Contains(t, refusal.Message, fmt.Sprintf("column %q holds whatever text corpus.%s's Value method writes", read.column, typeName))
	remedy := fmt.Sprintf("quarry.ColumnType(%q, core.SQLJSONB)", read.column)
	if read.list {
		remedy = fmt.Sprintf("quarry.ColumnType(%q, core.SQLTextArray)", read.column)
	}
	assert.Contains(t, refusal.Message, remedy)
}

// typeOf is the type filteredRow's column column holds, as a refusal names
// it.
func typeOf(column string) string {
	for _, c := range slices.Concat(filteredDocuments(), filteredLists()) {
		if c.column == column {
			return c.typeName
		}
	}
	return ""
}

// A filter, a sort or a facet that reads inside a column of a type that
// writes itself is refused before any statement, unless the column is
// declared JSON or holds a native array: when the request parses for a
// document, whose column holds the text by its declaration, and when the
// list is compiled for a list of scalars, whose column the catalog may
// declare a native array. The NULL tests read the column whole and work,
// as does a struct its storage tag declares a string. The schema document
// offers what the column takes and no more, and a declaration of what it
// refuses fails the resource.
func valuersFiltersOnMembersOnlyAsJSON(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		provider, db := b.open(t)
		text := filteredTable("fv_text", column[string](""), column[string](""))
		held := filteredTable("fv_held", column[map[string]any](""), column[[]string](""))
		b.create(t, db, text, held)
		seed := func(t *testing.T, r *quarry.Resource[filteredRow]) {
			t.Helper()
			req, err := r.ServerCreate(filteredSeed())
			require.NoError(t, err)
			_, err = r.Create(t.Context(), []*quarry.CreateRequest{req}, quarry.Scope{})
			require.NoError(t, err)
		}
		undeclared, err := quarry.New[filteredRow](provider, "fv_text", quarry.ClientKeys())
		require.NoError(t, err)
		seed(t, undeclared)
		var declarations []quarry.Option
		for _, d := range filteredDocuments() {
			declarations = append(declarations, quarry.ColumnType(d.column, core.SQLJSONB))
		}
		for _, l := range filteredLists() {
			declarations = append(declarations, quarry.ColumnType(l.column, core.SQLTextArray))
		}
		declared, err := quarry.New[filteredRow](provider, "fv_held", append(declarations, quarry.ClientKeys())...)
		require.NoError(t, err)
		seed(t, declared)

		t.Run("refused where the column holds the text its type writes", func(t *testing.T) {
			for _, read := range filteredReads() {
				t.Run(read.name, func(t *testing.T) {
					req, err := undeclared.ParseList(read.query)
					if read.list {
						require.NoError(t, err, "the catalog decides a list's column")
						_, err = undeclared.List(t.Context(), req, quarry.Scope{})
					}
					refusedReading(t, err, read, typeOf(read.column))
				})
			}
		})
		t.Run("taken where the column is declared JSON or a native array", func(t *testing.T) {
			for _, read := range filteredReads() {
				t.Run(read.name, func(t *testing.T) {
					page, err := listed(t, declared, read.query)
					if read.undeclaredOp {
						refusal, ok := errors.AsType[*core.Error](err)
						require.True(t, ok, "%v", err)
						assert.Equal(t, read.code.String(), refusal.Code)
						assert.NotContains(t, refusal.Message, "ColumnType")
						return
					}
					require.NoError(t, err)
					assert.Len(t, page.Items, 1, "each read names what the row holds, or a $ne or $none what it does not")
				})
			}
		})
		t.Run("the NULL tests and a struct stored as a string read the column whole", func(t *testing.T) {
			for _, f := range []string{
				`{"point":{"$null":false}}`, `{"place":{"$not_null":true}}`, `{"tags":{"$exists":true}}`, `{"pairs":{"$null":false}}`,
				`{"stops":{"$not_null":true}}`, `{"route":{"$null":false}}`, `{"lines":{"$not_null":true}}`, `{"words":{"$exists":true}}`,
				`{"label":"1:2"}`, `{"label":{"$in":["1:2","3:4"]}}`, `{"label":{"$like":"1:%"}}`,
			} {
				for _, r := range []*quarry.Resource[filteredRow]{undeclared, declared} {
					page, err := listed(t, r, url.Values{filter.ParamFilter: {f}})
					require.NoError(t, err, f)
					assert.Len(t, page.Items, 1, f)
				}
			}
		})
		t.Run("the schema document offers what the column takes", func(t *testing.T) {
			registry := quarry.NewSchemaRegistry()
			require.NoError(t, quarry.RegisterResource(registry, undeclared))
			require.NoError(t, quarry.RegisterResource(registry, declared))
			opaque, open := registry.SchemaFor("fv_text"), registry.SchemaFor("fv_held")
			for _, d := range filteredDocuments() {
				assert.ElementsMatch(t, []string{"null", "not_null", "exists"}, opaque.Filter.Fields[d.column].Operators, d.column)
				assert.Contains(t, open.Filter.Fields[d.column].Operators, "not_null", d.column)
			}
			assert.ElementsMatch(t, []string{"eq", "ne", "contains", "has_key", "null", "not_null", "exists"}, open.Filter.Fields["tags"].Operators)
			assert.Subset(t, open.Filter.Fields["stops"].Operators, []string{"contains", "some", "none", "every"})
			assert.Empty(t, opaque.Filter.Fields["stops"].Elements)
			assert.Contains(t, open.Filter.Fields["stops"].Elements, "city")
			assert.Nil(t, opaque.Sort, "its only sort keys are members of documents")
			for _, member := range []string{"point.x", "place.x"} {
				assert.NotContains(t, opaque.Filter.Fields, member)
				assert.Contains(t, open.Filter.Fields, member)
				assert.True(t, open.Filter.Fields[member].Facetable, member)
				assert.Contains(t, open.Sort.Fields, member)
			}
			// A list's column holds its elements where the catalog declares
			// it a native array, which a request reads before it compiles.
			for _, l := range filteredLists() {
				for _, doc := range []*client.Schema{opaque, open} {
					assert.Subset(t, doc.Filter.Fields[l.column].Operators, []string{"contains", "some", "none", "every"}, l.column)
					assert.True(t, doc.Filter.Fields[l.column].Facetable, l.column)
				}
			}
		})
		t.Run("a declaration of what the column refuses fails the resource", func(t *testing.T) {
			type opsRow struct {
				ID    string        `json:"id"    db:"id"    quarry:"filter"`
				Place rulePointText `json:"place" db:"place" quarry:"filter" filter_ops:"eq,null"`
			}
			type pathsRow struct {
				ID    string       `json:"id"    db:"id"    quarry:"filter"`
				Pairs ruleTagsText `json:"pairs" db:"pairs" quarry:"filter" paths:"k:string:sort"`
			}
			type elementsRow struct {
				ID    string        `json:"id"    db:"id"    quarry:"filter"`
				Route ruleStopsText `json:"route" db:"route" quarry:"filter" elements:"city:string"`
			}
			for _, tc := range []struct {
				column string
				build  func(opts ...quarry.Option) error
			}{
				{"place", func(opts ...quarry.Option) error {
					_, err := quarry.New[opsRow](provider, "fv_text", opts...)
					return err
				}},
				{"pairs", func(opts ...quarry.Option) error {
					_, err := quarry.New[pathsRow](provider, "fv_text", opts...)
					return err
				}},
				{"route", func(opts ...quarry.Option) error {
					_, err := quarry.New[elementsRow](provider, "fv_text", opts...)
					return err
				}},
			} {
				err := tc.build()
				require.Error(t, err, tc.column)
				assert.Contains(t, err.Error(), fmt.Sprintf("quarry.ColumnType(%q, core.SQLJSONB)", tc.column))
				err = tc.build(quarry.ColumnType(tc.column, core.SQLJSONB))
				require.NoError(t, err, tc.column)
			}
			_, err := undeclared.WithPaths(filter.PathDecl{Path: "tags.k", Type: core.FieldTypeString})
			require.Error(t, err)
			assert.Contains(t, err.Error(), `quarry.ColumnType("tags", core.SQLJSONB)`)
			_, err = declared.WithPaths(filter.PathDecl{Path: "tags.k", Type: core.FieldTypeString})
			assert.NoError(t, err)
		})
		if !b.postgresFamily() {
			return // SQLite has no native array, and declares no column a type
		}
		t.Run("the catalog's native array holds a list's elements, and declares no document JSON", func(t *testing.T) {
			type heldRow struct {
				ID    string        `json:"id"    db:"id"    quarry:"filter"`
				Point filteredPoint `json:"point" db:"point" quarry:"filter,patch"`
				Tags  ruleTagsJSON  `json:"tags"  db:"tags"  quarry:"filter,patch"`
				Lines rowLines      `json:"lines" db:"lines" quarry:"filter,facet,patch"`
				Words rowWords      `json:"words" db:"words" quarry:"filter,facet,patch"`
			}
			r, err := quarry.New[heldRow](provider, "fv_held")
			require.NoError(t, err)
			for _, read := range filteredReads() {
				if read.column != "point" && read.column != "tags" && !read.list {
					continue
				}
				t.Run(read.name, func(t *testing.T) {
					req, err := r.ParseList(read.query)
					if !read.list {
						refusedReading(t, err, read, typeOf(read.column))
						return
					}
					require.NoError(t, err)
					page, err := r.List(t.Context(), req, quarry.Scope{})
					require.NoError(t, err)
					assert.Len(t, page.Items, 1)
				})
			}
		})
	})
}
